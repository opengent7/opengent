// Package runtimeagent 是实例内的 Runtime Agent（以 og-runtime 身份运行，需求文档 §7.3、§8.2；D-011）。
//
//   - 转发端口（默认 :7443，mTLS）：把入站连接转到沙箱内 T3 Runtime 的 127.0.0.1:3773。gVisor 下宿主侧访问不到
//     沙箱内回环，入站因此一律经 Runtime Agent；T3 本身只监听回环。
//   - 控制端口（默认 :7444，mTLS + HTTP）：平台经隧道下发配置（PUT /v1/config）、运行中更新模型网关的模型列表（PUT /v1/models）、代签配对凭据（POST /v1/pairing）、
//     吊销会话（POST /v1/sessions:revoke）、查询就绪状态（GET /v1/status）、按需启动 code-server（POST /v1/ide，M6 C17）。
//     签发、启动与写入家目录都委托 og-init。
//
// 两个端口都只接受平台 CA 签发的客户端证书；配置、签发与吊销只允许平台组件（opengent://platform/*），
// 节点证书只能查询状态。Runtime Agent 不执行任何 agent 用户可控的文件。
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/snapshot"
)

// Config 是 Runtime Agent 的配置。
type Config struct {
	ForwardAddr string
	ControlAddr string
	// RuntimeAddr 是 T3 Runtime 的监听地址（沙箱内回环）。
	RuntimeAddr string
	// CA 是平台内部 CA，用于校验客户端证书。
	CA      *x509.Certificate
	Init    InitClient
	Version string
	Logger  *slog.Logger
	// AgentUID 是运行 T3 与终端的用户（统计终端前台进程只看该用户）；0 或负数表示不按用户过滤。
	AgentUID int
	// ProcRoot 是 /proc 的路径（测试可替换），默认 /proc。
	ProcRoot string
	// EgressProxy 是实例的出站代理（http://host:3128）；快照上传与下载对象存储、访问凭据代换端点时经它访问。为空时直连。
	EgressProxy string
	// ObjectProxy 是访问对象存储（快照）的代理，为空时用 EgressProxy。实例主动隧道的实例没有出站代理，经本地的
	// CONNECT 入口（D-061）把对象存储的流量交给 Gateway。
	ObjectProxy string
	// AgentProxy 是 Agent 进程（T3、终端、Agent CLI）的代理，写入 HTTPS_PROXY / HTTP_PROXY。实例主动隧道的实例经它
	// 使用本地 CONNECT 入口：沙箱里实例的 DNS 不一定能指向 Runtime Agent（OpenSandbox 的出站组件截走 53 端口，E2B 不能改
	// DNS），透明入口因此收不到连接。为空时不设置。
	AgentProxy string
	// ModelAddr 是本地模型端点的回环监听地址（D-057）；CredentialEndpoint 是 Gateway 凭据代换端点（host:port），
	// CredentialServerName 是其证书名。CredentialEndpoint 为空表示不使用代换。
	ModelAddr            string
	CredentialEndpoint   string
	CredentialServerName string
	// AgentPackagesRoot 是 Agent 制品的挂载根目录，默认 DefaultAgentPackagesRoot（测试可替换）。
	AgentPackagesRoot string
}

// Agent 是 Runtime Agent。
type Agent struct {
	cfg      Config
	activity *activityReader
	drain    *drainer
	tls      *tls.Config
	fwd      net.Listener
	ctl      net.Listener
	mdl      net.Listener
	http     *http.Server

	// 最近一次启动 T3 时的环境、非能力基线环境、能力密钥变量集合与 Codex 供应商：同步 Skill / MCP / 插件时不重启 T3，
	// 按与启动相同的优先级计算有效能力环境变量，据此判断是否新增、变更或移除了能力环境变量。
	applyMu          sync.Mutex
	runEnv           map[string]string
	baseEnv          map[string]string
	pkgEnv           map[string]string
	modelSubstituted bool
	capEnvKeys       map[string]struct{}
	provider         *capsync.CodexProvider
	capBaseline      *capabilityBaseline
	// applied 与 appliedFiles 是最近一次启动 T3 的配置（已代换、只含安装成功的 ACP Agent）与展开后的文件，运行中更新模型
	// 列表（PUT /v1/models）时据此重新展开并判断是否只需改 T3 设置。
	applied      *ConfigRequest
	appliedFiles []oginit.File
	// trimmedSettings 是最近一次去掉被移除协议的模型时写入的设置补丁（第 239 项），相同的补丁不重复写入；启动与热更新时清空。
	trimmedSettings string

	// jobs 是快照与恢复任务（M2 S3）。
	jobs snapshotJobs

	// identity 是实例证书（M2 V1）；兑换完成前为 nil。
	identity atomic.Pointer[Identity]

	// acp 是最近一次下发的 ACP Agent 状态（M6 A2），GET /v1/status 报告。
	acp atomic.Pointer[[]ACPAgentStatus]
	// agentPackages 是最近一次下发的 Agent 制品的核对结果，GET /v1/status 报告。
	agentPackages atomic.Pointer[[]AgentPackageStatus]

	// idePort 是最近一次启动的 code-server 端口（M6 C17）；previewConns 是正在转发的预览连接数（按目标端口，previewMu 保护）。
	idePort      atomic.Int32
	previewMu    sync.Mutex
	previewConns map[int]int

	// objHTTP 是访问对象存储的客户端，首次使用时创建并复用，让各分段请求共享连接池。
	objOnce sync.Once
	objHTTP *http.Client
}

// SetIdentity 记录兑换到的实例证书（访问模型凭据代换端点时使用，D-057）。
func (a *Agent) SetIdentity(id *Identity) { a.identity.Store(id) }

// New 创建 Agent：生成本进程的服务端证书，并只信任平台 CA 签发的客户端证书。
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
		client: &http.Client{Timeout: 5 * time.Second},
	}
	drain := &drainer{
		init: cfg.Init, runtimeAddr: cfg.RuntimeAddr, timeout: DrainTimeout,
		client: &http.Client{Timeout: DrainTimeout + 10*time.Second},
	}
	return &Agent{cfg: cfg, activity: reader, drain: drain, tls: &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool,
	}}, nil
}

// Listen 打开两个监听端口（测试中可用 :0 后读取地址）。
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

// Addrs 返回实际监听地址。
func (a *Agent) Addrs() (forward, control string) {
	return a.fwd.Addr().String(), a.ctl.Addr().String()
}

// Serve 运行直到 ctx 取消。
func (a *Agent) Serve(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/config", a.platformOnly(a.putConfig))
	mux.HandleFunc("PUT /v1/capabilities", a.platformOnly(a.putCapabilities))
	mux.HandleFunc("PUT /v1/models", a.platformOnly(a.putModels))
	mux.HandleFunc("GET /v1/selfcheck", a.platformOnly(a.selfCheck))
	mux.HandleFunc("GET /v1/logs", a.platformOnly(a.logs))
	mux.HandleFunc("POST /v1/pairing", a.platformOnly(a.issuePairing))
	mux.HandleFunc("POST /v1/sessions:revoke", a.platformOnly(a.revokeSessions))
	mux.HandleFunc("GET /v1/status", a.status)
	mux.HandleFunc("GET /v1/activity", a.platformOnly(a.getActivity))
	mux.HandleFunc("POST /v1/drain", a.platformOnly(a.drainRuntime))
	mux.HandleFunc("DELETE /v1/drain", a.platformOnly(a.undrainRuntime))
	mux.HandleFunc("POST /v1/ide", a.platformOnly(a.startIDE))
	mux.HandleFunc("POST /v1/snapshot", a.platformOnly(a.startSnapshot))
	mux.HandleFunc("GET /v1/snapshot", a.platformOnly(a.jobStatus("snapshot")))
	mux.HandleFunc("POST /v1/restore", a.platformOnly(a.startRestore))
	mux.HandleFunc("GET /v1/restore", a.platformOnly(a.jobStatus("restore")))
	a.http = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 3)
	go func() { errc <- a.http.Serve(a.ctl) }()
	go func() { errc <- a.forward(ctx) }()
	var model *http.Server
	if a.mdl != nil {
		// 流式响应可能持续很久，不设写超时。
		model = &http.Server{Handler: &modelProxy{a: a}, ReadHeaderTimeout: 30 * time.Second}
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

// forward 接受转发端口上的连接，转到 T3 Runtime。
func (a *Agent) forward(ctx context.Context) error {
	for {
		c, err := a.fwd.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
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
			defer a.trackPreview(addrPort(target))()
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
	go func() { _, _ = io.Copy(up, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// platformOnly 只允许平台组件（控制面、Gateway）的客户端证书调用。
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

// ConfigRequest 是平台下发的期望配置（PUT /v1/config）。env 与模型供应商中可含 API Key，只经 og-init 进入
// T3 进程环境，不写入文件。
type ConfigRequest struct {
	// RunOpID 是本次启动 / 重启 / 唤醒操作的 ID（与控制面 agent_instances.environment_id_run_op_id 对应），
	// 用于在 POST/DELETE /v1/drain 时原子校验启动轮次，阻止迟到的旧轮次同步排空新启动的实例（D-126）。
	RunOpID string            `json:"run_op_id,omitempty"`
	Env     map[string]string `json:"env"`
	Files   []oginit.File     `json:"files"`
	// ModelGatewayOnly 表示租户策略开启了“只走模型网关”：Runtime 不得把未下发的旧模型供应商作为回退来源。
	ModelGatewayOnly bool `json:"model_gateway_only,omitempty"`
	// ModelGatewayUnavailable 只在控制面内使用（不下发）：网关专用模式下部署或 Runtime 不能经模型网关，所有协议都没有模型，
	// 供 ACP Agent 的 no_model_route 警告区分原因。
	ModelGatewayUnavailable bool `json:"-"`
	// ModelProviders 由适配层转换为各 Agent 的环境变量、配置文件与 T3 模型列表（任务 B6）。
	ModelProviders []adapter.ModelProvider `json:"model_providers,omitempty"`
	// Secrets 是实例绑定的密钥（G4）：写入 tmpfs 中的密钥文件，env 类型同时注入环境变量。
	Secrets []Secret `json:"secrets,omitempty"`
	// Capabilities 是实例启用的 Skill、MCP 与 Agent 插件（S2）；nil 表示没有（托管条目全部移除）。
	Capabilities *Capabilities `json:"capabilities,omitempty"`
	// ACPAgents 是租户启用、下发到实例的经审核 ACP Agent（M6 A2，D-074）：Runtime Agent 先经 og-init 安装固定的制品，
	// 安装成功的才写入 T3 设置；失败不阻止实例启动，结果见 SyncResult.ACPAgents 与 GET /v1/status。
	ACPAgents []adapter.ACPAgent `json:"acp_agents,omitempty"`
	// AgentPackages 是节点应已挂载到 /opt/opengent/agents/{agent}/{version} 的 Agent 制品（PRD §9.7）：Runtime Agent 核对
	// 清单后为 T3 进程设置 OPENGENT_AGENT_HOME_<KEY>，包装脚本据此执行制品中的 CLI；缺失时包装脚本使用镜像中的 CLI。
	AgentPackages []AgentPackage `json:"agent_packages,omitempty"`
	// AgentPackageSkips 只在控制面内使用（不下发）：没有改用制品的 Agent 与原因，供实例警告。
	AgentPackageSkips []AgentPackageSkip `json:"-"`
}

// MaxConfigBytes 是下发配置的上限（含 Skill 与插件包）。
const MaxConfigBytes = 160 << 20

// SyncResult 是同步 Skill、MCP 与插件的结果。RestartRequired 表示新的条目需要 T3 进程环境中还没有的变量（例如新绑定的
// MCP 密钥），重启实例后生效。
type SyncResult struct {
	RestartRequired bool `json:"restart_required"`
	// ModelsTrimmed 表示需要重启的模型变更中被移除协议的模型已经从运行中的列表去掉（PUT /v1/models 带 apply_removals，第 239 项）。
	ModelsTrimmed bool     `json:"models_trimmed,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
	Removed       []string `json:"removed,omitempty"`
	// ACPAgents 是启动时下发的 ACP Agent 的安装与配置结果（M6 A2；只在 PUT /v1/config 中出现）。
	ACPAgents []ACPAgentStatus `json:"acp_agents,omitempty"`
	// AgentPackages 是期望的 Agent 制品的核对结果（只在 PUT /v1/config 中出现）。
	AgentPackages []AgentPackageStatus `json:"agent_packages,omitempty"`
}

// writeSyncError 保留已完成清理的结果，避免部分失败后的重试丢失审计信息。
func writeSyncError(w http.ResponseWriter, err error, res SyncResult) {
	writeJSON(w, http.StatusUnprocessableEntity, struct {
		SyncResult
		Error string `json:"error"`
	}{SyncResult: res, Error: err.Error()})
}

// Secret 是一个下发到实例的密钥。
type Secret struct {
	FileName string `json:"file_name"`
	EnvName  string `json:"env_name,omitempty"`
	Value    string `json:"value"`
}

func (a *Agent) putConfig(w http.ResponseWriter, r *http.Request) {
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
	// 在调用任何外部安装器（OpInstallACP）或更新运行状态前先生成基线随机盐，确保熵源故障时 fail closed 且零副作用（D-126）。
	baselineNonce, err := newBaselineNonce()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "build capability baseline"})
		return
	}
	// ACP Agent（M6 A2）先安装，只有安装成功的写入 T3 设置；失败不阻止启动。
	var acpStatuses []ACPAgentStatus
	req.ACPAgents, acpStatuses = a.installACPAgents(r.Context(), req.ACPAgents, req.Env)
	ex, err := Expand(req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	acpStatuses = markACPConfigured(acpStatuses, ex.ACPAgents)
	// Agent 制品（PRD §9.7）：核对节点挂载的制品，通过的由包装脚本使用；缺失时包装脚本使用镜像中的 CLI。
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
	a.finalizeProcessEnv(ex.Env, pkgEnv, substituted || mcpProxied)
	secrets := make([]oginit.SecretFile, 0, len(req.Secrets))
	for _, s := range req.Secrets {
		secrets = append(secrets, oginit.SecretFile{Name: s.FileName, Content: s.Value})
	}
	plan, err := json.Marshal(ex.Plan)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encode plan"})
		return
	}
	baseline := buildCapabilityBaselineWithNonce(baselineNonce, ex.Env, ex.BaseEnv, pkgEnv, substituted, ex.CapEnvKeys, ex.Plan.CodexProvider, true)
	rawBaseline, err := json.Marshal(baseline)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encode capability baseline"})
		return
	}
	if a.drain != nil {
		unlockDrain, err := a.drain.acquireOp(r.Context())
		if err != nil {
			writeJSON(w, http.StatusRequestTimeout, map[string]string{"error": "cancelled waiting for drain lock"})
			return
		}
		defer unlockDrain()
	}
	resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{
		Op:                 oginit.OpStartRuntime,
		RunOpID:            req.RunOpID,
		Env:                ex.Env,
		Files:              ex.Files,
		Secrets:            secrets,
		Capabilities:       plan,
		CapabilityBaseline: rawBaseline,
	})
	res := SyncResult{Warnings: ex.Warnings, ACPAgents: acpStatuses, AgentPackages: pkgStatuses}
	if resp != nil {
		res.Warnings = append(res.Warnings, resp.Warnings...)
		res.Removed = resp.Removed
	}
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
	a.acp.Store(&acpStatuses)
	a.agentPackages.Store(&pkgStatuses)
	a.runEnv, a.baseEnv, a.pkgEnv, a.modelSubstituted, a.capEnvKeys, a.provider = ex.Env, ex.BaseEnv, pkgEnv, substituted, ex.CapEnvKeys, ex.Plan.CodexProvider
	a.capBaseline = &baseline
	a.applied, a.appliedFiles, a.trimmedSettings = &req, ex.Files, ""
	a.logWarnings(res.Warnings)
	a.cfg.Logger.Info("config applied", "env_keys", len(ex.Env), "files", len(ex.Files), "model_providers", len(req.ModelProviders),
		"secrets", len(req.Secrets), "skills", len(ex.Plan.Skills), "mcp", len(ex.Plan.MCP), "plugins", len(ex.Plan.Plugins),
		"acp_agents", len(ex.ACPAgents))
	if len(res.Removed) > 0 || len(res.ACPAgents) > 0 || len(res.AgentPackages) > 0 {
		writeJSON(w, http.StatusOK, res)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// putCapabilities 同步 Skill、MCP 与插件而不重启 T3（需求文档 §9.8"收到变更通知时同步"）：文件立即更新，Agent 在下一次
// 会话加载时生效；需要新的环境变量时返回 restart_required。T3 还没有启动过时返回 409（等待实例启动时的完整配置）。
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
		// 与启动配置共用同一最终进程环境计算（含 pkgEnv、AgentProxy 与 NO_PROXY 回环追加），
		// 避免 stdio MCP 提供 NO_PROXY=example.com 等变量在未变更时与启动展开结果不一致而误报重启（D-126）。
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

// pairingRequest 是 POST /v1/pairing 与 /v1/sessions:revoke 的可选请求体：受控访问（Break-glass）的范围与标签。
type pairingRequest struct {
	Scopes []string `json:"scopes,omitempty"`
	Label  string   `json:"label,omitempty"`
}

// readPairingRequest 读取可选的请求体；没有请求体时为成员凭据（旧版控制面）。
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

func (a *Agent) issuePairing(w http.ResponseWriter, r *http.Request) {
	pr, ok := readPairingRequest(w, r)
	if !ok {
		return
	}
	resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpIssuePairing, Scopes: pr.Scopes, Label: pr.Label})
	if err != nil || resp.Pairing == nil {
		a.cfg.Logger.Warn("issue pairing", "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "pairing failed"})
		return
	}
	// 凭据只出现在响应体中，不写日志。
	p := resp.Pairing
	writeJSON(w, http.StatusOK, map[string]any{"id": p.ID, "credential": p.Credential, "scopes": p.Scopes, "expires_at": p.ExpiresAt})
}

func (a *Agent) revokeSessions(w http.ResponseWriter, r *http.Request) {
	pr, ok := readPairingRequest(w, r)
	if !ok {
		return
	}
	resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpRevokeSessions, Label: pr.Label})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "revoke failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"revoked": resp.Revoked})
}

// getActivity 返回活跃度（只对平台组件开放：编排状态的细节不对实例内进程公开）。
func (a *Agent) getActivity(w http.ResponseWriter, r *http.Request) {
	act := a.activity.read(r.Context())
	if port := int(a.idePort.Load()); port != 0 {
		act.IDEConnections = a.previewConnections(port)
	}
	writeJSON(w, http.StatusOK, act)
}

// trackPreview 记录一条转发中的预览连接，返回结束时调用的函数。
func (a *Agent) trackPreview(port int) func() {
	a.previewMu.Lock()
	if a.previewConns == nil {
		a.previewConns = map[int]int{}
	}
	a.previewConns[port]++
	a.previewMu.Unlock()
	return func() {
		a.previewMu.Lock()
		defer a.previewMu.Unlock()
		if a.previewConns[port]--; a.previewConns[port] <= 0 {
			delete(a.previewConns, port)
		}
	}
}

// previewConnections 返回转发到该端口的预览连接数。
func (a *Agent) previewConnections(port int) int {
	a.previewMu.Lock()
	defer a.previewMu.Unlock()
	return a.previewConns[port]
}

// StatusResponse 是 GET /v1/status 的响应：ready 表示 T3 Runtime 已在回环端口接受连接。
type StatusResponse struct {
	Ready          bool   `json:"ready"`
	RuntimeRunning bool   `json:"runtime_running"`
	Restarts       int    `json:"restarts"`
	Version        string `json:"version"`
	// Identity 表示实例已持有实例证书（M2 V1）。
	Identity bool `json:"identity"`
	// CredentialProxy 是模型凭据代换的就绪状态（ready / pending；平台未配置代换时为空，D-057）。
	CredentialProxy string `json:"credential_proxy,omitempty"`
	// ModelGateway 表示本 Runtime Agent 能把模型网关条目（adapter.ModelProvider.Gateway）指向回环端点的 `/m/{protocol}`
	// （M6 L）；与代换端点同时配置。旧版不报告，控制面不下发网关条目。
	ModelGateway bool `json:"model_gateway,omitempty"`
	// MCPGateway 表示本 Runtime Agent 能把 Gateway 代理型远程 MCP 指向回环端点的 `/mcp/{mcp_id}`（D-126）。
	MCPGateway bool `json:"mcp_gateway,omitempty"`
	// Undrain 表示本 Runtime Agent 支持 DELETE /v1/drain，用于能力自动重启的条件排空与释放门闸（D-126）。
	Undrain bool `json:"undrain,omitempty"`
	// DrainRunID 是当前存活 T3 在 og-init 中绑定的排空围栏 ID（op_* 或旧控制面启动时由 og-init 生成的 boot:*，D-126）。
	DrainRunID string `json:"drain_run_id,omitempty"`
	// IDEOptions 表示 POST /v1/ide 接受租户安全策略的 IDE 设置（终端环境、扩展市场，产品负责人 2026-10-24）；旧版不报告，
	// 设置不是默认值时控制面不打开 IDE。
	IDEOptions bool `json:"ide_options,omitempty"`
	// SnapshotFormats 是支持的快照格式（M2 S6；旧版 Runtime 不报告，只支持格式 1）。
	SnapshotFormats []int `json:"snapshot_formats,omitempty"`
	// RestoreProtocol is advertised only when the connected og-init supports safe staged restores.
	RestoreProtocol string `json:"restore_protocol,omitempty"`
	// ACPAgents 是最近一次下发的 ACP Agent 的安装与配置结果（M6 A2）。
	ACPAgents []ACPAgentStatus `json:"acp_agents,omitempty"`
	// AgentPackages 是最近一次下发的 Agent 制品的核对结果（PRD §9.7）。
	AgentPackages []AgentPackageStatus `json:"agent_packages,omitempty"`
}

func (a *Agent) status(w http.ResponseWriter, r *http.Request) {
	out := StatusResponse{
		Version: a.cfg.Version, Identity: a.identity.Load() != nil, CredentialProxy: a.credentialProxyState(),
		ModelGateway: a.cfg.CredentialEndpoint != "" && a.mdl != nil,
		MCPGateway:   a.cfg.CredentialEndpoint != "" && a.mdl != nil, Undrain: true, IDEOptions: true,
		SnapshotFormats: []int{snapshot.FormatV1, snapshot.FormatV2},
	}
	if acp := a.acp.Load(); acp != nil {
		out.ACPAgents = *acp
	}
	if pkgs := a.agentPackages.Load(); pkgs != nil {
		out.AgentPackages = *pkgs
	}
	if resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpStatus}); err == nil && resp != nil && resp.OK && resp.Status != nil {
		out.RuntimeRunning, out.Restarts, out.DrainRunID = resp.Status.RuntimeRunning, resp.Status.Restarts, resp.Status.RunOpID
		if _, ok := a.cfg.Init.(VolumeStreamer); ok && resp.Status.RestoreProtocol == RestoreProtocolStagedV1 {
			out.RestoreProtocol = RestoreProtocolStagedV1
		}
	}
	if out.RuntimeRunning {
		out.Ready = a.runtimeAnswers()
	}
	writeJSON(w, http.StatusOK, out)
}

// runtimeAnswers 判断 T3 Runtime 是否已能响应请求：发送一个 HTTP 请求并在短时间内收到任何响应字节。
// 只检查端口可连接是不够的：T3 先开始监听，首个请求要等内部初始化完成（真实主机上实测约 10 秒），
// 此时报告就绪会让随后的 :connect 超时。
func (a *Agent) runtimeAnswers() bool {
	c, err := net.DialTimeout("tcp", a.cfg.RuntimeAddr, time.Second)
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		return false
	}
	// T3 listens before its handlers attach and answers 503 until then (upstream
	// rejectRequestsUntilServing); that is not ready yet.
	line, _ := bufio.NewReader(c).ReadString('\n')
	status := strings.Fields(line)
	return line != "" && (len(status) < 2 || status[1] != "503")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// selfSigned 生成本进程的服务端证书（ECDSA P-256，30 天）。M1a 中客户端不校验它（D-020）：
// 安全边界是 Runtime Agent 对客户端证书的校验；实例证书由平台签发在后续阶段提供。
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

// logs 返回实例系统日志缓冲中最近的行（GET /v1/logs?tail=N，只接受平台证书）：og-init、Runtime Agent 与 T3 写到标准
// 输出的系统日志，不含会话内容（R12）。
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

func (a *Agent) selfCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 50*time.Second)
	defer cancel()
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpSelfCheck})
	if err != nil || resp == nil || !resp.OK {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "selfcheck failed"})
		return
	}
	writeJSON(w, http.StatusOK, resp.Checks)
}
