package runtimeagent

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/snapshot"
)

type Config struct {
	ForwardAddr string
	ControlAddr string
	RuntimeAddr string
	CA          *x509.Certificate
	Init        InitClient
	Version     string
	Logger      *slog.Logger
	AgentUID    int
	ProcRoot    string
	EgressProxy string
	ObjectProxy string
	// 写入 Agent 进程 HTTP(S)_PROXY：OpenSandbox 截走 53 端口、E2B 禁改 DNS，须经本地 CONNECT 入口。
	AgentProxy           string
	ModelAddr            string
	CredentialEndpoint   string
	CredentialServerName string
	AgentPackagesRoot    string
	ManifestPath         string
	// 可选覆盖真实 CLI 二进制探测目录（默认 /usr/local/bin，供单测隔离宿主机二进制）。
	RealBinDir string
}

type Agent struct {
	cfg      Config
	activity *activityReader
	drain    *drainer
	access   *accessManager
	tls      *tls.Config
	fwd      net.Listener
	ctl      net.Listener
	mdl      net.Listener
	http     *http.Server

	applyMu              sync.Mutex
	runEnv               map[string]string
	baseEnv              map[string]string
	pkgEnv               map[string]string
	modelSubstituted     bool
	capEnvKeys           map[string]struct{}
	provider             *capsync.CodexProvider
	capBaseline          *capabilityBaseline
	applied              *ConfigRequest
	appliedOrigACP       []adapter.ACPAgent
	appliedFiles         []oginit.File
	appliedPlan          capsync.Plan
	hasAppliedPlan       bool
	appliedManagedPolicy string
	trimmedSettings      string

	jobs snapshotJobs

	identity atomic.Pointer[Identity]

	acp           atomic.Pointer[[]ACPAgentStatus]
	cliOverrides  atomic.Pointer[[]ACPAgentStatus]
	agentPackages atomic.Pointer[[]AgentPackageStatus]

	manifest      *domain.RuntimeManifest
	manifestError string

	idePort      atomic.Int32
	previewMu    sync.Mutex
	previewConns map[int]int

	objOnce sync.Once
	objHTTP *http.Client
}

func (a *Agent) SetIdentity(id *Identity) { a.identity.Store(id) }

func New(cfg Config) (*Agent, error) {
	if cfg.CA == nil {
		return nil, errors.New("platform CA is required")
	}
	cert, err := selfSigned()
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(cfg.CA)
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = "/proc"
	}
	reader := &activityReader{
		init: cfg.Init, runtimeAddr: cfg.RuntimeAddr, procRoot: cfg.ProcRoot, agentUID: max(cfg.AgentUID, -1),
		cpuSampleWindow: defaultCPUSampleWindow,
		client:          &http.Client{Timeout: 5 * time.Second},
	}
	drain := &drainer{
		init: cfg.Init, runtimeAddr: cfg.RuntimeAddr, timeout: DrainTimeout,
		client: &http.Client{Timeout: DrainTimeout + 10*time.Second},
	}
	access := newAccessManager(cfg.Init, cfg.RuntimeAddr)
	manifest, manifestErrCode, manifestErr := loadRuntimeManifest(cfg.ManifestPath)
	if manifestErr != nil && cfg.Logger != nil {
		cfg.Logger.Warn("ignore invalid runtime manifest", "error_class", manifestErrCode, "error", manifestErr)
	}
	return &Agent{cfg: cfg, activity: reader, drain: drain, access: access, manifest: manifest, manifestError: manifestErrCode, tls: &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool,
	}}, nil
}

func (a *Agent) Listen() error {
	var err error
	fwd := a.tls.Clone()
	fwd.NextProtos = []string{PreviewALPN}
	if a.fwd, err = tls.Listen("tcp", a.cfg.ForwardAddr, fwd); err != nil {
		return fmt.Errorf("listen forward %s: %w", a.cfg.ForwardAddr, err)
	}
	if a.ctl, err = tls.Listen("tcp", a.cfg.ControlAddr, a.tls); err != nil {
		_ = a.fwd.Close()
		return fmt.Errorf("listen control %s: %w", a.cfg.ControlAddr, err)
	}
	if a.cfg.CredentialEndpoint != "" && a.cfg.ModelAddr != "" {
		if a.mdl, err = net.Listen("tcp", a.cfg.ModelAddr); err != nil {
			_ = a.fwd.Close()
			_ = a.ctl.Close()
			return fmt.Errorf("listen model endpoint %s: %w", a.cfg.ModelAddr, err)
		}
	}
	return nil
}

func (a *Agent) Addrs() (forward, control string) {
	return a.fwd.Addr().String(), a.ctl.Addr().String()
}

func (a *Agent) Serve(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/config", a.platformOnly(a.putConfig))
	mux.HandleFunc("PUT /v1/capabilities", a.platformOnly(a.putCapabilities))
	mux.HandleFunc("PUT /v1/models", a.platformOnly(a.putModels))
	mux.HandleFunc("GET /v1/selfcheck", a.platformOnly(a.selfCheck))
	mux.HandleFunc("POST /v1/run-verify", a.platformOnly(a.runVerify))
	mux.HandleFunc("GET /v1/logs", a.platformOnly(a.logs))
	mux.HandleFunc("POST /v1/pairing", a.platformOnly(a.issuePairing))
	mux.HandleFunc("POST /v1/sessions:revoke", a.platformOnly(a.revokeSessions))
	mux.HandleFunc("GET /v1/status", a.status)
	mux.HandleFunc("GET /v1/activity", a.platformOnly(a.getActivity))
	mux.HandleFunc("POST /v1/drain", a.platformOnly(a.drainRuntime))
	mux.HandleFunc("POST /v1/drain-if-idle", a.platformOnly(a.drainIfIdleRuntime))
	mux.HandleFunc("DELETE /v1/drain", a.platformOnly(a.undrainRuntime))
	mux.HandleFunc("POST /v1/ide", a.platformOnly(a.startIDE))
	mux.HandleFunc("POST /v1/snapshot", a.platformOnly(a.startSnapshot))
	mux.HandleFunc("GET /v1/snapshot", a.platformOnly(a.jobStatus("snapshot")))
	mux.HandleFunc("POST /v1/restore", a.platformOnly(a.startRestore))
	mux.HandleFunc("GET /v1/restore", a.platformOnly(a.jobStatus("restore")))
	a.http = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	errc := make(chan error, 3)
	go func() { errc <- a.http.Serve(a.ctl) }()
	go func() { errc <- a.forward(ctx) }()
	var model *http.Server
	if a.mdl != nil {
		// 流式响应可能持续很久，不设写超时。
		model = &http.Server{Handler: &modelProxy{a: a}, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
		go func() { errc <- model.Serve(a.mdl) }()
	}
	a.cfg.Logger.Info("runtime agent listening", "forward", a.fwd.Addr().String(), "control", a.ctl.Addr().String())
	select {
	case <-ctx.Done():
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			return err
		}
	}
	_ = a.fwd.Close()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if model != nil {
		_ = model.Shutdown(sctx)
	}
	return a.http.Shutdown(sctx)
}

var runtimePipeBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 32*1024)
		return &b
	},
}

func (a *Agent) forward(ctx context.Context) error {
	var tempDelay time.Duration
	for {
		c, err := a.fwd.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			// 瞬时 Accept 错误（如 EMFILE/ECONNABORTED）退避重试，避免整进程退出。
			if tempDelay == 0 {
				tempDelay = 5 * time.Millisecond
			} else {
				tempDelay = min(tempDelay*2, time.Second)
			}
			if a.cfg.Logger != nil {
				a.cfg.Logger.Warn("forward listener accept error, retrying", "error", err, "delay", tempDelay)
			}
			timer := time.NewTimer(tempDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			continue
		}
		tempDelay = 0
		go a.pipe(ctx, c)
	}
}

func (a *Agent) pipe(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()
	// 先完成握手（校验客户端证书），未通过的连接不碰 T3。
	target := a.cfg.RuntimeAddr
	if tc, ok := c.(*tls.Conn); ok {
		hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := tc.HandshakeContext(hctx)
		cancel()
		if err != nil {
			return
		}
		if cs := tc.ConnectionState(); cs.NegotiatedProtocol == PreviewALPN {
			if target, err = a.previewTarget(cs); err != nil {
				a.cfg.Logger.Warn("preview refused", "error", err)
				return
			}
			port := addrPort(target)
			if idePort := int(a.idePort.Load()); idePort != 0 && port == idePort && a.drain.isDraining() {
				a.cfg.Logger.Info("refusing new IDE preview connection while runtime is draining", "port", port)
				return
			}
			defer a.trackPreview(port)()
		}
	}
	var d net.Dialer
	up, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		if target != a.cfg.RuntimeAddr {
			a.cfg.Logger.Debug("preview target is not listening", "error", err)
			return
		}
		a.cfg.Logger.Warn("runtime is not reachable", "error", err)
		return
	}
	defer func() { _ = up.Close() }()
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		bufp := runtimePipeBufPool.Get().(*[]byte)
		defer runtimePipeBufPool.Put(bufp)
		_, _ = io.CopyBuffer(dst, src, *bufp)
		done <- struct{}{}
	}
	go cp(up, c)
	go cp(c, up)
	var finished int
	select {
	case <-done:
		finished = 1
	case <-ctx.Done():
	}
	_ = c.Close()
	_ = up.Close()
	for finished < 2 {
		<-done
		finished++
	}
}

func (a *Agent) platformOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isPlatformClient(r.TLS) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "platform client certificate required"})
			return
		}
		h(w, r)
	}
}

func isPlatformClient(cs *tls.ConnectionState) bool {
	if cs == nil || len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) == 0 {
		return false
	}
	for _, u := range cs.VerifiedChains[0][0].URIs {
		if u.Scheme == "opengent" && u.Host == "platform" && strings.TrimPrefix(u.Path, "/") != "" {
			return true
		}
	}
	return false
}

// Env 与 ModelProviders API Key 仅进进程环境，严禁落盘。
type ConfigRequest struct {
	RunOpID string            `json:"run_op_id,omitempty"`
	Env     map[string]string `json:"env"`
	Files   []oginit.File     `json:"files"`
	// 租户策略强制仅走模型网关，不得回退未下发的旧供应商。
	ModelGatewayOnly        bool                    `json:"model_gateway_only,omitempty"`
	ModelGatewayUnavailable bool                    `json:"-"`
	ModelProviders          []adapter.ModelProvider `json:"model_providers,omitempty"`
	// 为 true 时按 DriverPolicies 精确启用网关型 Provider（空切片表示租户禁用了全部驱动）；为 false 时沿用默认 claudeAgent + codex。
	DriverPolicyEnforced bool                   `json:"driver_policy_enforced,omitempty"`
	DriverPolicies       []adapter.DriverPolicy `json:"driver_policies,omitempty"`
	// 为 true 时生成并由 og-init 写入只读 T3Code ManagedPolicy（D-131 Phase 3）；旧版 Runtime 不置位以平滑回退。
	ManagedPolicy bool `json:"managed_policy,omitempty"`
	// 为 true 时将模型网关环境变量下沉至 T3 settings.json 的条目级 environment，支持协议热增减与运行中 ACP 安装（plan §6.6）。
	EntryModelEnv bool   `json:"entry_model_env,omitempty"`
	ModelBaseURL  string `json:"-"`
	// 经平台与租户 D-129 双层开关同时放行的个人订阅登录驱动白名单（仅包含有效且允许个人登录的驱动）。
	PersonalLoginDrivers []string `json:"personal_login_drivers,omitempty"`
	Secrets              []Secret `json:"secrets,omitempty"`
	// nil 表示移除全部托管条目。
	Capabilities *Capabilities         `json:"capabilities,omitempty"`
	ACPAgents    []adapter.ACPAgent    `json:"acp_agents,omitempty"`
	CLIOverrides []adapter.CLIOverride `json:"cli_overrides,omitempty"`
	// 控制面查库异常时置 true 以保留实例内既有 CLI 覆盖；正常下发及 N-1 控制面回滚时均为 false，始终同步并清理已撤回覆盖。
	PreserveCLIOverrides bool               `json:"preserve_cli_overrides,omitempty"`
	AgentPackages        []AgentPackage     `json:"agent_packages,omitempty"`
	AgentPackageSkips    []AgentPackageSkip `json:"-"`
	// 内存保留型唤醒允许在配置未变且 T3 健康时复用既有热进程并解除排空。
	AllowWarm bool `json:"allow_warm,omitempty"`
	// 实例本机解析出的已安装 CLI 集合（镜像清单 ∪ 就绪通道 C 覆盖 ∪ 就绪旧版包）；nil 表示旧版无清单镜像不做过滤（D-143）。
	InstalledCLIs map[string]bool `json:"-"`
}

const MaxConfigBytes = 160 << 20

type SyncResult struct {
	RestartRequired         bool                     `json:"restart_required"`
	SecurityRestartRequired bool                     `json:"security_restart_required,omitempty"`
	ModelsTrimmed           bool                     `json:"models_trimmed,omitempty"`
	Warnings                []string                 `json:"warnings,omitempty"`
	Removed                 []string                 `json:"removed,omitempty"`
	ScrubbedSubscriptions   []string                 `json:"scrubbed_subscriptions,omitempty"`
	ACPAgents               []ACPAgentStatus         `json:"acp_agents,omitempty"`
	CLIOverrides            []ACPAgentStatus         `json:"cli_overrides,omitempty"`
	AgentPackages           []AgentPackageStatus     `json:"agent_packages,omitempty"`
	Manifest                *domain.RuntimeManifest  `json:"manifest,omitempty"`
	ManifestError           string                   `json:"manifest_error,omitempty"`
	Timings                 *oginit.ConfigureTimings `json:"timings,omitempty"`
}

// 部分失败仍返回已完成清理结果，防重试丢失审计记录。
func writeSyncError(w http.ResponseWriter, err error, res SyncResult) {
	writeJSON(w, http.StatusUnprocessableEntity, struct {
		SyncResult
		Error string `json:"error"`
	}{SyncResult: res, Error: err.Error()})
}

type Secret struct {
	FileName string `json:"file_name"`
	EnvName  string `json:"env_name,omitempty"`
	Value    string `json:"value"`
}

func (a *Agent) putConfig(w http.ResponseWriter, r *http.Request) {
	totalStart := time.Now()
	timings := &oginit.ConfigureTimings{}
	var req ConfigRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxConfigBytes)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid config"})
		return
	}
	providers, substituted, err := a.substituteProviders(req.ModelProviders)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	req.ModelProviders = providers
	caps, mcpProxied, err := a.substituteMCPCapabilities(req.Capabilities)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	req.Capabilities = caps
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	// 先生成基线随机盐，确保熵源故障时在调用 OpInstallACP 或改动状态前 fail closed。
	baselineNonce, err := newBaselineNonce()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "build capability baseline"})
		return
	}
	// 在展开与启动前由本机权威判定 ManagedPolicy 能力与当前运行轮次（不信任控制面缓存的 /v1/status，避免瞬时读取失败导致静默无策略运行；D-131 R2）。
	managedPolicy, statusRunOpID, err := a.resolveInitStatus(r.Context())
	if err != nil {
		a.cfg.Logger.Warn("check managed policy capability", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	req.ManagedPolicy = managedPolicy
	req.ModelBaseURL = a.modelBaseURL()
	origACPAgents := slices.Clone(req.ACPAgents)
	sameAppliedInstall := a.applied != nil &&
		slices.EqualFunc(origACPAgents, a.appliedOrigACP, equalACPAgent) &&
		slices.EqualFunc(req.CLIOverrides, a.applied.CLIOverrides, equalCLIOverride) &&
		req.PreserveCLIOverrides == a.applied.PreserveCLIOverrides
	sameRunAdopt := req.RunOpID != "" && req.RunOpID == statusRunOpID
	allowWarm := req.AllowWarm && (sameAppliedInstall || (a.applied == nil && sameRunAdopt))
	skipInstallCalls := req.AllowWarm && sameAppliedInstall && len(origACPAgents) == 0 && len(req.CLIOverrides) == 0 && len(a.applied.CLIOverrides) == 0
	var acpStatuses []ACPAgentStatus
	if skipInstallCalls {
		req.ACPAgents = nil
	} else {
		acpStart := time.Now()
		req.ACPAgents, acpStatuses = a.installACPAgents(r.Context(), origACPAgents, req.Env)
		timings.ACPInstallMS = oginit.MSPtr(time.Since(acpStart))
	}
	ex, err := Expand(req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	root := a.cfg.AgentPackagesRoot
	if root == "" {
		root = DefaultAgentPackagesRoot
	}
	pkgEnv, pkgStatuses := checkAgentPackages(root, binaryPlatform(), req.AgentPackages)
	for _, st := range pkgStatuses {
		if st.State != AgentPackageReady {
			a.cfg.Logger.Warn("agent package not available; using the CLI in the image", "agent", st.Key, "version", st.Version, "error", st.Error)
		}
	}
	if a.drain != nil {
		unlockDrain, err := a.drain.acquireOp(r.Context())
		if err != nil {
			writeJSON(w, http.StatusRequestTimeout, map[string]string{"error": "cancelled waiting for drain lock"})
			return
		}
		defer unlockDrain()
	}
	var (
		cliStatuses []ACPAgentStatus
		cliElapsed  time.Duration
		cliSynced   bool
	)
	if !skipInstallCalls {
		// 在 Expand 与 drain 锁通过后再同步通道 C CLI 覆盖，避免非法配置或超时取消提前改写磁盘（D-131 Y6）。
		cliStart := time.Now()
		cliStatuses = a.syncCLIOverrides(r.Context(), req.CLIOverrides, !req.PreserveCLIOverrides, req.Env)
		cliElapsed += time.Since(cliStart)
		cliSynced = true
	}
	if installedCLIs := a.resolveInstalledCLIs(r.Context(), cliStatuses, pkgStatuses, req.PreserveCLIOverrides); installedCLIs != nil {
		req.InstalledCLIs = installedCLIs
		ex, err = Expand(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	acpStatuses = markACPConfigured(acpStatuses, ex.ACPAgents)
	a.finalizeProcessEnv(ex.Env, pkgEnv, substituted || mcpProxied || req.EntryModelEnv)
	secrets := make([]oginit.SecretFile, 0, len(req.Secrets))
	for _, s := range req.Secrets {
		secrets = append(secrets, oginit.SecretFile{Name: s.FileName, Content: s.Value})
	}
	plan, err := json.Marshal(ex.Plan)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encode plan"})
		return
	}
	baseline := buildCapabilityBaselineWithNonce(baselineNonce, ex.Env, ex.BaseEnv, pkgEnv, substituted || req.EntryModelEnv, ex.CapEnvKeys, ex.Plan.CodexProvider, true)
	rawBaseline, err := json.Marshal(baseline)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encode capability baseline"})
		return
	}
	startReq := oginit.Request{
		Op:                   oginit.OpStartRuntime,
		RunOpID:              req.RunOpID,
		Env:                  ex.Env,
		Files:                ex.Files,
		Secrets:              secrets,
		Capabilities:         plan,
		CapabilityBaseline:   rawBaseline,
		ManagedPolicy:        ex.ManagedPolicy,
		PersonalLoginDrivers: ex.PersonalLoginDrivers,
		AllowWarm:            allowWarm,
	}
	resp, err := a.cfg.Init.Do(r.Context(), startReq)
	if err == nil && resp != nil && resp.OK && !resp.Stale && !resp.Warm && skipInstallCalls {
		// og-init 因配置摘要变化执行了冷重启：补做一次空 CLI 覆盖同步以确保清理任何残留。
		cliStart := time.Now()
		cliStatuses = a.syncCLIOverrides(r.Context(), req.CLIOverrides, !req.PreserveCLIOverrides, req.Env)
		cliElapsed += time.Since(cliStart)
		cliSynced = true
	}
	var warmRemoved, warmScrubbed []string
	if err == nil && resp != nil && resp.OK && !resp.Stale && resp.Warm {
		if werr := a.verifyAndUndrainWarmRuntime(r.Context()); werr != nil {
			a.cfg.Logger.Warn("warm runtime undrain or readiness check failed; falling back to cold restart", "error", werr)
			warmRemoved = slices.Clone(resp.Removed)
			warmScrubbed = slices.Clone(resp.ScrubbedSubscriptions)
			if skipInstallCalls {
				cliStart := time.Now()
				cliStatuses = a.syncCLIOverrides(r.Context(), req.CLIOverrides, !req.PreserveCLIOverrides, req.Env)
				cliElapsed += time.Since(cliStart)
				cliSynced = true
			}
			startReq.AllowWarm = false
			resp, err = a.cfg.Init.Do(r.Context(), startReq)
		}
	}
	if cliSynced {
		timings.CLIOverrideMS = oginit.MSPtr(cliElapsed)
	}
	res := SyncResult{Warnings: ex.Warnings, ACPAgents: acpStatuses, CLIOverrides: cliStatuses, AgentPackages: pkgStatuses}
	if resp != nil {
		res.Warnings = append(res.Warnings, resp.Warnings...)
		res.Removed = mergeUniqueStrings(warmRemoved, resp.Removed)
		res.ScrubbedSubscriptions = mergeUniqueStrings(warmScrubbed, resp.ScrubbedSubscriptions)
		if resp.Timings != nil {
			timings.ScrubMS = resp.Timings.ScrubMS
			timings.FilesSecretsMS = resp.Timings.FilesSecretsMS
			timings.CapSyncMS = resp.Timings.CapSyncMS
			timings.StartRuntimeMS = resp.Timings.StartRuntimeMS
		}
	} else {
		res.Removed = warmRemoved
		res.ScrubbedSubscriptions = warmScrubbed
	}
	timings.TotalMS = oginit.MSPtr(time.Since(totalStart))
	res.Timings = timings
	if err != nil {
		a.cfg.Logger.Warn("apply config", "error", err)
		writeSyncError(w, err, res)
		return
	}
	if resp.Stale {
		a.cfg.Logger.Info("skipped stale runtime config", "revision", ex.Plan.Revision)
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime configuration"})
		return
	}
	if a.drain != nil {
		a.drain.setDraining(false)
	}
	a.acp.Store(&acpStatuses)
	storedCLIStatuses := cliStatuses
	if req.PreserveCLIOverrides {
		storedCLIStatuses = mergePreservedCLIOverrides(a.cliOverrides.Load(), cliStatuses)
	}
	a.cliOverrides.Store(&storedCLIStatuses)
	a.agentPackages.Store(&pkgStatuses)
	a.runEnv, a.baseEnv, a.pkgEnv, a.modelSubstituted, a.capEnvKeys, a.provider = ex.Env, ex.BaseEnv, pkgEnv, substituted || req.EntryModelEnv, ex.CapEnvKeys, ex.Plan.CodexProvider
	a.capBaseline = &baseline
	a.appliedOrigACP = origACPAgents
	a.appliedPlan, a.hasAppliedPlan = ex.Plan, true
	a.applied, a.appliedFiles, a.appliedManagedPolicy, a.trimmedSettings = &req, ex.Files, domain.ManagedPolicyDigest(ex.ManagedPolicy), ""
	a.logWarnings(res.Warnings)
	a.cfg.Logger.Info("config applied", "env_keys", len(ex.Env), "files", len(ex.Files), "model_providers", len(req.ModelProviders),
		"secrets", len(req.Secrets), "skills", len(ex.Plan.Skills), "mcp", len(ex.Plan.MCP), "plugins", len(ex.Plan.Plugins),
		"acp_agents", len(ex.ACPAgents))
	writeJSON(w, http.StatusOK, res)
}

// resolveInstalledCLIs 结合镜像只读清单、已就绪的通道 C / 旧版包覆盖及 /usr/local/bin 真实二进制（支持租户经 spec.npm 在 base 上自装 CLI），
// 返回本机可用 CLI 集合（D-143）。若为旧版无清单镜像（a.manifest == nil），返回 nil 以保持原有不过滤行为。
func (a *Agent) resolveInstalledCLIs(ctx context.Context, cliStatuses []ACPAgentStatus, pkgStatuses []AgentPackageStatus, reusePrevOverrides bool) map[string]bool {
	if a.manifest == nil {
		return nil
	}
	installed := make(map[string]bool, len(a.manifest.CLIs)+len(cliStatuses)+len(pkgStatuses))
	for key := range a.manifest.CLIs {
		installed[key] = true
	}
	if reusePrevOverrides {
		if prev := a.cliOverrides.Load(); prev != nil {
			for _, st := range *prev {
				if st.State == ACPReady && st.Key != "" {
					installed[st.Key] = true
				}
			}
		}
		// runtime-agent 以 UID 10002 运行，无权直接 stat 0700 的 /home/agent；
		// 须经 og-init（以 agent UID 重入）枚举持久卷上既有的通道 C CLI 覆盖。
		if a.cfg.Init != nil {
			resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpListCLIOverrides})
			if err != nil {
				a.cfg.Logger.Warn("list preserved cli overrides via og-init", "error", err)
			} else if resp != nil && resp.OK {
				for _, key := range resp.InstalledCLIOverrides {
					if key != "" {
						installed[key] = true
					}
				}
			}
		}
	}
	for _, st := range cliStatuses {
		if st.State == ACPReady && st.Key != "" {
			installed[st.Key] = true
		}
	}
	for _, st := range pkgStatuses {
		if st.State == AgentPackageReady && st.Key != "" {
			installed[st.Key] = true
		}
	}
	realBinDir := a.cfg.RealBinDir
	if realBinDir == "" {
		realBinDir = "/usr/local/bin"
	}
	for _, def := range domain.ProviderCatalog() {
		if !def.PreinstalledByDefault || def.AgentKey == "" || def.WrapperPath == "" || installed[def.AgentKey] {
			continue
		}
		candidate := filepath.Join(realBinDir, filepath.Base(def.WrapperPath))
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 { //nolint:gosec // 仅探测固定目录与受控 providerCatalog 二进制名
			installed[def.AgentKey] = true
		}
	}
	return installed
}

func (a *Agent) putCapabilities(w http.ResponseWriter, r *http.Request) {
	var caps Capabilities
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxConfigBytes)).Decode(&caps); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid capabilities"})
		return
	}
	subCaps, mcpProxied, err := a.substituteMCPCapabilities(&caps)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	baseline := a.resolveCapabilityBaseline(r.Context())
	if baseline == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the runtime has not been configured yet"})
		return
	}
	res := SyncResult{}
	plan, need, newCapKeys := capabilityPlanAgainstBaseline(subCaps, baseline, mcpProxied, func(format string, args ...any) {
		res.Warnings = append(res.Warnings, fmt.Sprintf(format, args...))
	})
	if baseline.ApplyFinalize {
		// 与启动共用 finalizeProcessEnv，防 stdio MCP 因 NO_PROXY 差异误报 restart_required。
		a.finalizeProcessEnv(need, baseline.PkgEnv, baseline.ModelSubstituted || mcpProxied)
	}
	res.RestartRequired = baselineNeedsRestart(baseline, need, newCapKeys, mcpProxied)
	raw, err := json.Marshal(plan)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encode plan"})
		return
	}
	resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpSyncCapabilities, Capabilities: raw})
	if resp != nil {
		res.Warnings = append(res.Warnings, resp.Warnings...)
		res.Removed = resp.Removed
	}
	if err != nil {
		a.cfg.Logger.Warn("sync capabilities", "error", err)
		writeSyncError(w, err, res)
		return
	}
	if resp != nil && resp.Stale {
		a.cfg.Logger.Info("skipped stale capability sync", "revision", plan.Revision)
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime capabilities"})
		return
	}
	a.appliedPlan, a.hasAppliedPlan = plan, true
	a.logWarnings(res.Warnings)
	a.cfg.Logger.Info("capabilities synced", "skills", len(plan.Skills), "mcp", len(plan.MCP), "plugins", len(plan.Plugins),
		"restart_required", res.RestartRequired)
	writeJSON(w, http.StatusOK, res)
}

func (a *Agent) resolveCapabilityBaseline(ctx context.Context) *capabilityBaseline {
	if a.capBaseline != nil {
		return a.capBaseline
	}
	if a.runEnv != nil {
		b, err := buildCapabilityBaseline(a.runEnv, a.baseEnv, a.pkgEnv, a.modelSubstituted, a.capEnvKeys, a.provider, a.applied != nil)
		if err != nil {
			return nil
		}
		return &b
	}
	if a.cfg.Init == nil {
		return nil
	}
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpCapabilityBaseline})
	if err != nil || resp == nil || !resp.OK || len(resp.CapabilityBaseline) == 0 {
		return nil
	}
	var restored capabilityBaseline
	if err := json.Unmarshal(resp.CapabilityBaseline, &restored); err != nil || restored.Nonce == "" {
		return nil
	}
	a.capBaseline = &restored
	return a.capBaseline
}

func (a *Agent) logWarnings(ws []string) {
	for _, w := range ws {
		a.cfg.Logger.Warn("capability sync", "warning", w)
	}
}

// 由 runtime-agent 直接向 og-init 核对 ManagedPolicy 能力与当前运行轮次，确保瞬时状态故障或镜像声明冲突时 fail closed（D-131 R2）。
func (a *Agent) resolveInitStatus(ctx context.Context) (managedPolicy bool, runOpID string, err error) {
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpStatus})
	if err != nil || resp == nil || !resp.OK || resp.Status == nil {
		if err != nil {
			return false, "", fmt.Errorf("check managed policy status: %w", err)
		}
		return false, "", errors.New("check managed policy status: unavailable")
	}
	if resp.Status.ManagedPolicy {
		return true, resp.Status.RunOpID, nil
	}
	if a.manifest != nil && domain.RuntimeSupportsManagedPolicy(a.manifest.Features) {
		return false, "", errors.New("runtime manifest declares managed_policy but og-init reports it unavailable")
	}
	return false, resp.Status.RunOpID, nil
}

func mergeUniqueStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, v := range list {
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

type pairingRequest struct {
	Scopes []string `json:"scopes,omitempty"`
	Label  string   `json:"label,omitempty"`
}

// 无请求体时兼容旧版控制面，按成员凭据处理。
func readPairingRequest(w http.ResponseWriter, r *http.Request) (pairingRequest, bool) {
	var req pairingRequest
	if r.ContentLength == 0 {
		return req, true
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return req, false
	}
	return req, true
}

func (a *Agent) accessClient() *accessManager {
	if a.access != nil {
		return a.access
	}
	return newAccessManager(a.cfg.Init, a.cfg.RuntimeAddr)
}

func (a *Agent) issuePairing(w http.ResponseWriter, r *http.Request) {
	pr, ok := readPairingRequest(w, r)
	if !ok {
		return
	}
	p, err := a.accessClient().issuePairing(r.Context(), pr.Scopes, pr.Label)
	if err != nil || p == nil {
		a.cfg.Logger.Warn("issue pairing", "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "pairing failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": p.ID, "credential": p.Credential, "scopes": p.Scopes, "expires_at": p.ExpiresAt})
}

func (a *Agent) revokeSessions(w http.ResponseWriter, r *http.Request) {
	pr, ok := readPairingRequest(w, r)
	if !ok {
		return
	}
	revoked, err := a.accessClient().revokeSessions(r.Context(), pr.Label)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "revoke failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"revoked": revoked})
}

func (a *Agent) getActivity(w http.ResponseWriter, r *http.Request) {
	act := a.activity.read(r.Context())
	if port := int(a.idePort.Load()); port != 0 {
		act.IDEConnections = a.previewConnections(port)
	}
	a.activity.recordLocalWork(&act)
	writeJSON(w, http.StatusOK, act)
}

func (a *Agent) trackPreview(port int) func() {
	a.previewMu.Lock()
	if a.previewConns == nil {
		a.previewConns = map[int]int{}
	}
	a.previewConns[port]++
	a.previewMu.Unlock()
	return func() {
		a.previewMu.Lock()
		closedLastIDE := false
		if a.previewConns[port]--; a.previewConns[port] <= 0 {
			delete(a.previewConns, port)
			if idePort := int(a.idePort.Load()); idePort != 0 && port == idePort {
				closedLastIDE = true
			}
		}
		a.previewMu.Unlock()
		if closedLastIDE && a.activity != nil {
			a.activity.noteLocalWorkEnded(time.Now().UTC())
		}
	}
}

func (a *Agent) previewConnections(port int) int {
	a.previewMu.Lock()
	defer a.previewMu.Unlock()
	return a.previewConns[port]
}

type StatusResponse struct {
	Ready           bool   `json:"ready"`
	RuntimeRunning  bool   `json:"runtime_running"`
	Restarts        int    `json:"restarts"`
	RunRestarts     int    `json:"run_restarts,omitempty"`
	LastExitCode    *int   `json:"last_exit_code,omitempty"`
	Version         string `json:"version"`
	Identity        bool   `json:"identity"`
	CredentialProxy string `json:"credential_proxy,omitempty"`
	ModelGateway    bool   `json:"model_gateway,omitempty"`
	MCPGateway      bool   `json:"mcp_gateway,omitempty"`
	Undrain         bool   `json:"undrain,omitempty"`
	DrainRunID      string `json:"drain_run_id,omitempty"`
	// 旧版不报告时，非默认 IDE 策略禁止打开。
	IDEOptions bool `json:"ide_options,omitempty"`
	// 仅连接的 og-init 具备只读 /etc/t3code/policy.json 写入能力时声明（D-131 Phase 3）。
	ManagedPolicy bool `json:"managed_policy,omitempty"`
	// 声明支持条目级环境变量热同步（协议热增减与运行中 ACP 安装，plan §6.6）。
	ProviderHotReload bool `json:"provider_hot_reload,omitempty"`
	// 旧版不报告时控制面默认仅用格式 1。
	SnapshotFormats []int `json:"snapshot_formats,omitempty"`
	// 仅连接的 og-init 支持 staged restore 时声明。
	RestoreProtocol string                  `json:"restore_protocol,omitempty"`
	ACPAgents       []ACPAgentStatus        `json:"acp_agents,omitempty"`
	CLIOverrides    []ACPAgentStatus        `json:"cli_overrides,omitempty"`
	AgentPackages   []AgentPackageStatus    `json:"agent_packages,omitempty"`
	Manifest        *domain.RuntimeManifest `json:"manifest,omitempty"`
	ManifestError   string                  `json:"manifest_error,omitempty"`
}

func (a *Agent) status(w http.ResponseWriter, r *http.Request) {
	out := StatusResponse{
		Version: a.cfg.Version, Identity: a.identity.Load() != nil, CredentialProxy: a.credentialProxyState(),
		ModelGateway:      a.cfg.CredentialEndpoint != "" && a.mdl != nil,
		MCPGateway:        a.cfg.CredentialEndpoint != "" && a.mdl != nil,
		ProviderHotReload: a.cfg.CredentialEndpoint != "" && a.mdl != nil,
		Undrain:           true, IDEOptions: true,
		SnapshotFormats: []int{snapshot.FormatV1, snapshot.FormatV2},
	}
	if acp := a.acp.Load(); acp != nil {
		out.ACPAgents = *acp
	}
	if clis := a.cliOverrides.Load(); clis != nil {
		out.CLIOverrides = *clis
	}
	if pkgs := a.agentPackages.Load(); pkgs != nil {
		out.AgentPackages = *pkgs
	}
	if a.manifest != nil {
		m := a.manifest.Clone()
		out.Manifest = &m
	} else if a.manifestError != "" {
		out.ManifestError = a.manifestError
	}
	if resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpStatus}); err == nil && resp != nil && resp.OK && resp.Status != nil {
		out.RuntimeRunning, out.Restarts, out.DrainRunID = resp.Status.RuntimeRunning, resp.Status.Restarts, resp.Status.RunOpID
		out.RunRestarts = resp.Status.RunRestarts
		if resp.Status.LastExitCode != nil {
			code := *resp.Status.LastExitCode
			out.LastExitCode = &code
		}
		out.ManagedPolicy = resp.Status.ManagedPolicy
		if _, ok := a.cfg.Init.(VolumeStreamer); ok && resp.Status.RestoreProtocol == RestoreProtocolStagedV1 {
			out.RestoreProtocol = RestoreProtocolStagedV1
		}
	}
	if out.RuntimeRunning {
		out.Ready = a.runtimeAnswers()
	}
	writeJSON(w, http.StatusOK, out)
}

// 就绪探测读写超时（默认 2s，测试可缩短）。
var readinessProbeTimeout = 2 * time.Second

// T3 先监听再初始化（实测约 10s），须发出 HTTP 请求收到非 503 才算就绪，否则 :connect 超时。
// 探测非静态路由 /.well-known/t3/desktop-readiness：启动前由 rejectRequestsUntilServing 返 503，
// 就绪后即使用于平台模式的 Runtime 镜像已裁剪 /opt/t3/client 仍稳定返回 404（非 503）。
func (a *Agent) runtimeAnswers() bool {
	c, err := net.DialTimeout("tcp", a.cfg.RuntimeAddr, time.Second)
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(readinessProbeTimeout))
	if _, err := io.WriteString(c, "GET /.well-known/t3/desktop-readiness HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		return false
	}
	// T3 returns 503 until handlers attach (rejectRequestsUntilServing); not ready yet.
	// Strictly require HTTP/1.0 or HTTP/1.1 with a 3-digit 2xx-4xx status code (reject 1xx, 5xx, and malformed lines).
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return false
	}
	status := strings.Fields(line)
	if len(status) < 2 || (status[0] != "HTTP/1.1" && status[0] != "HTTP/1.0") || len(status[1]) != 3 {
		return false
	}
	code, err := strconv.Atoi(status[1])
	return err == nil && code >= 200 && code < 500
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// 自签名服务端证书；安全边界在客户端 mTLS 校验与隧道路径。
func selfSigned() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "opengent-runtime-agent"},
		NotBefore: time.Now().Add(-5 * time.Minute), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

func (a *Agent) logs(w http.ResponseWriter, r *http.Request) {
	tail := 0
	if v := r.URL.Query().Get("tail"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > oginit.LogTailMax {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tail"})
			return
		}
		tail = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpLogs, Tail: tail})
	if err != nil || resp == nil || !resp.OK || resp.Logs == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "logs are not available"})
		return
	}
	writeJSON(w, http.StatusOK, resp.Logs)
}

// SelfCheckTimeout 须大于 oginit.SelfCheckTimeout（75s），避免外层 HTTP 处理提前取消子进程自检。
const SelfCheckTimeout = 80 * time.Second

func (a *Agent) selfCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), SelfCheckTimeout)
	defer cancel()
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpSelfCheck})
	if err != nil || resp == nil || !resp.OK {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "selfcheck failed"})
		return
	}
	writeJSON(w, http.StatusOK, resp.Checks)
}

func equalACPAgent(a, b adapter.ACPAgent) bool {
	return reflect.DeepEqual(a, b)
}

func equalCLIOverride(a, b adapter.CLIOverride) bool {
	return reflect.DeepEqual(a, b)
}

func (a *Agent) verifyAndUndrainWarmRuntime(ctx context.Context) error {
	if a.drain != nil {
		if err := a.drain.undrainLocked(ctx); err != nil {
			return err
		}
	}
	if !a.runtimeAnswers() {
		return errors.New("warm runtime did not answer readiness probe")
	}
	return nil
}
