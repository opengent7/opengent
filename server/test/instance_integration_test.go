//go:build integration

// 实例与生命周期（M1a 任务 B5）的集成测试：真实的控制面、River 任务队列、Gateway 的 NodeControlService 与
// Tunnel Hub，节点与实例内的 Runtime Agent 用替身模拟（不依赖 Docker）。真实 Docker 节点上的端到端流程见
// instance_docker_integration_test.go。
package test

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// lifecyclePlatform 是控制面 + Gateway（Hub 与 NodeControlService）+ 运行中的生命周期控制器。
type lifecyclePlatform struct {
	*nodePlatform
	c *client
	w world
}

// startLifecyclePlatform 组装与生产一致的链路：控制面经 tunnel.control_addr 访问 Gateway 的 NodeControlService。
func startLifecyclePlatform(t *testing.T, mutate ...func(*config.Server)) *lifecyclePlatform {
	t.Helper()
	controlLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	enrollListen := "127.0.0.1:0"
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Tunnel.ControlAddr = controlLis.Addr().String()
		cfg.HTTP.EnvDomain, cfg.HTTP.EnvScheme = "env.opengent.test", "https"
		cfg.HTTP.PreviewDomain = previewDomain
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.Lifecycle.StopGrace = 2 * time.Second
		cfg.Lifecycle.ReadyTimeout = 30 * time.Second
		cfg.Lifecycle.EnsureTimeout = 30 * time.Second
		for _, m := range mutate {
			m(cfg)
		}
		if cfg.Tunnel.EnrollListenAddr != "" {
			enrollListen = cfg.Tunnel.EnrollListenAddr
		}
	})
	np := startNodePlatformListen(t, built, built.Nodes, enrollListen)
	cert, err := built.CA.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(cert, built.CA))...)
	(&tunnel.ControlServer{Nodes: np.hub, Logger: discard}).Register(gs)
	go func() { _ = gs.Serve(controlLis) }()
	t.Cleanup(gs.Stop)
	startLifecycleWorkers(t, built)
	return &lifecyclePlatform{nodePlatform: np, c: c, w: setupWorld(t, c)}
}

func startLifecycleWorkers(t *testing.T, built *app.Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	if err := built.Lifecycle.Runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = built.Lifecycle.Runner.Stop(stopCtx)
		cancel()
	})
}

// useDefaultRuntime 登记并设为默认的 Runtime 版本（平台级，超级管理员）。
func useDefaultRuntime(t *testing.T, c *client, super, image string) string {
	t.Helper()
	version := "test-" + ids.New(ids.RuntimeVersion)[4:16]
	r := c.do(http.MethodPost, "/runtimes", map[string]any{"version": version, "image": image, "t3_version": "test"}, bearer(super))
	expect(t, r, http.StatusCreated, "")
	id := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+id+":publish", nil, bearer(super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+id+":set-default", runtimeTestOverride(), bearer(super)), http.StatusOK, "")
	return id
}

func fakeDigestImage() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return "registry.test/opengent/runtime@sha256:" + hex.EncodeToString(b)
}

// fakeNode 模拟 Node Agent：按指令改变"容器"状态并回报结果；7444 端口连到模拟的 Runtime Agent。
type fakeNode struct {
	agent   *tunnel.Agent
	runtime string
	rt      *fakeRuntime
	// forward 是模拟的 Runtime Agent 转发端口（7443）地址；为空表示不提供。
	forward      string
	closeForward func()
	failEnsure   atomic.Bool
	// ensureErrorCode overrides the fake provider failure code. Access under mu.
	ensureErrorCode string
	stopGrace       atomic.Int32
	// egress 是最近收到的出站策略。
	egress atomic.Pointer[tunnelv1.EgressPolicy]
	// nodeSettings 是最近收到的节点设置（镜像回收阈值，自定义镜像开关第 78 项）。
	nodeSettings atomic.Pointer[tunnelv1.NodeSettings]
	mu           sync.Mutex
	state        map[string]string
	ensures      map[string]int
	deletes      map[string]int
	lastEnsure   *tunnelv1.EnsureInstance
	// sandboxRuntimes 非空时覆盖节点上报的沙箱运行时（默认只有 runc）。
	sandboxRuntimes []string
}

func (f *fakeNode) HandleControl(ctx context.Context, msg *tunnelv1.ControlMessage) {
	var (
		opID, instanceID, state string
		ok                      = true
	)
	if p := msg.GetEgressPolicy(); p != nil {
		f.egress.Store(p)
		return
	}
	if ns := msg.GetNodeSettings(); ns != nil {
		f.nodeSettings.Store(ns)
		return
	}
	f.mu.Lock()
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.ControlMessage_Ensure:
		opID, instanceID, state = m.Ensure.GetOperationId(), m.Ensure.GetInstanceId(), "running"
		f.ensures[instanceID]++
		f.lastEnsure = m.Ensure
		if f.failEnsure.Load() {
			ok, state = false, "missing"
		}
	case *tunnelv1.ControlMessage_Stop:
		if f.rt != nil {
			f.rt.drainingAtStop.Store(f.rt.draining.Load())
			f.rt.recordEvent("node_stop")
			f.rt.recordDrainTrace("node_stop")
		}
		f.stopGrace.Store(m.Stop.GraceSeconds)
		opID, instanceID, state = m.Stop.GetOperationId(), m.Stop.GetInstanceId(), "stopped"
	case *tunnelv1.ControlMessage_Delete:
		opID, instanceID, state = m.Delete.GetOperationId(), m.Delete.GetInstanceId(), "missing"
		f.deletes[instanceID]++
	default:
		f.mu.Unlock()
		return
	}
	f.state[instanceID] = state
	f.mu.Unlock()
	if state == "stopped" && f.closeForward != nil {
		f.closeForward()
	}
	go func() {
		res := &tunnelv1.OperationResult{OperationId: opID, Ok: ok}
		if !ok {
			f.mu.Lock()
			res.ErrorCode = f.ensureErrorCode
			f.mu.Unlock()
			if res.ErrorCode == "" {
				res.ErrorCode = "IMAGE_PULL_FAILED"
			}
			res.Message = "ensure failed"
		}
		_ = f.agent.Send(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: res}})
		_ = f.agent.Send(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: &tunnelv1.InstanceStatus{
			InstanceId: instanceID, State: state,
		}}})
	}()
}

func (f *fakeNode) count(m map[string]int, id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return m[id]
}

// startFakeRuntimeAgent 模拟实例内 Runtime Agent 的控制 API：只接受平台 CA 签发的客户端证书。
// fakeRuntime 记录下发的配置。
type fakeRuntime struct {
	selfcheckFails atomic.Bool
	configs        atomic.Int32
	mu             sync.Mutex
	last           runtimeagent.ConfigRequest
	// activity 是 GET /v1/activity 的响应；为 nil 时为"已知且空闲"。
	activity atomic.Pointer[runtimeagent.Activity]
	// pushes 是 PUT /v1/capabilities 收到的推送次数；lastCaps 为最近一次。
	pushes           atomic.Int32
	failCapabilities atomic.Bool
	capsRestart      atomic.Bool
	lastCaps         runtimeagent.Capabilities
	// unmanagedCapabilities is consumed once by the next managed-only config or capability push.
	unmanagedCapabilities []string
	revokeCalls           atomic.Int32
	revokeFailures        atomic.Int32
	// pairingLabels / revokeLabels 记录受控访问（M5 B1）配对与按标签吊销的标签；legacyPairing 模拟忽略请求范围的旧版
	// Runtime Agent（总是签发成员凭据）。
	pairingLabels []string
	revokeLabels  []string
	legacyPairing atomic.Bool
	events        []string
	// drainFails 让 POST /v1/drain 返回 502（排空失败时停止仍要继续；能力条件排空则放弃重启并解除排空）。
	drainFails         atomic.Bool
	drainUnsettled     atomic.Bool
	noUndrain          atomic.Bool
	draining           atomic.Bool
	drainingAtStop     atomic.Bool
	undrains           atomic.Int32
	undrainFailures    atomic.Int32
	drainHolders       map[string]struct{}
	drainUnconditional bool
	runOpID            string
	drainTrace         []string
	onAfterCapsPush    func()
	onDrain            func(holder string)
	onUndrainEntry     func(holder string)
	onUndrainHeld      func(holder string)
	// snapshotFails 让快照任务失败；jobs 记录最近的快照 / 恢复任务（"snapshot" / "restore" → 快照 ID），lastSnapshot
	// 是最近一次快照请求。
	snapshotFails           atomic.Bool
	restoreFails            atomic.Bool
	restoreUnknown          atomic.Bool
	legacyRestoreCapability atomic.Bool
	legacyRestoreCompletion atomic.Bool
	// credentialProxy 是 GET /v1/status 报告的模型凭据代换状态（ready / pending；空表示旧版 Runtime，D-057）。
	credentialProxy atomic.Value
	// acpInstallFails 让 PUT /v1/config 报告下发的 ACP Agent 安装失败（M6 A2）。
	acpInstallFails atomic.Bool
	// agentPackagesMissing 让 PUT /v1/config 报告期望的 Agent 制品没有挂载（PRD §9.7）。
	agentPackagesMissing atomic.Bool
	jobs                 map[string]string
	lastSnapshot         runtimeagent.SnapshotRequest
	// ideStarts 是 POST /v1/ide 的次数（M6 C17）；ideFails 让启动失败。
	ideStarts atomic.Int32
	ideFails  atomic.Bool
	// ideOptions 让 GET /v1/status 报告支持租户的 IDE 设置；lastIDE 是最近一次 POST /v1/ide 的请求体。
	ideOptions atomic.Bool
	lastIDE    runtimeagent.IDEOptions
	// noLogs 模拟没有 GET /v1/logs 的旧版 Runtime Agent；lastLogTail 是最近一次请求的行数。
	noLogs      atomic.Bool
	lastLogTail atomic.Int32
	// modelGateway / mcpGateway 让 GET /v1/status 报告模型网关与远程 MCP Gateway 代理能力；modelsRestart 让 PUT /v1/models 返回 restart_required。
	modelGateway  atomic.Bool
	mcpGateway    atomic.Bool
	modelsRestart atomic.Bool
	models        []runtimeagent.ModelsRequest
}

func (r *fakeRuntime) modelPushes() []runtimeagent.ModelsRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.models)
}

func (r *fakeRuntime) recordEvent(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *fakeRuntime) eventSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func (r *fakeRuntime) recordDrainTrace(entry string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drainTrace = append(r.drainTrace, entry)
}

func (r *fakeRuntime) drainTraceSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.drainTrace)
}

func (r *fakeRuntime) lastCapabilities() runtimeagent.Capabilities {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastCaps
}

func (r *fakeRuntime) setUnmanagedCapabilities(names []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unmanagedCapabilities = slices.Clone(names)
}

func (r *fakeRuntime) lastConfig() runtimeagent.ConfigRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

func startFakeRuntimeAgent(t *testing.T, np *nodePlatform) (string, *fakeRuntime) {
	t.Helper()
	rt := &fakeRuntime{}
	configs := &rt.configs
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/config", func(w http.ResponseWriter, r *http.Request) {
		var req runtimeagent.ConfigRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad config", http.StatusBadRequest)
			return
		}
		rt.mu.Lock()
		rt.last = req
		if req.RunOpID != "" {
			rt.runOpID = req.RunOpID
		} else {
			rt.runOpID = "boot:" + ids.New(ids.Operation)
		}
		rt.drainHolders = nil
		rt.drainUnconditional = false
		rt.draining.Store(false)
		rt.events = append(rt.events, "config")
		rt.drainTrace = append(rt.drainTrace, "config")
		var result runtimeagent.SyncResult
		if req.Capabilities != nil && req.Capabilities.ManagedOnly {
			result.Removed = rt.unmanagedCapabilities
			rt.unmanagedCapabilities = nil
		}
		if rt.acpInstallFails.Load() {
			for _, a := range req.ACPAgents {
				result.ACPAgents = append(result.ACPAgents, runtimeagent.ACPAgentStatus{
					Key: a.Key, Version: a.Version, State: runtimeagent.ACPInstallFailed, Error: "integrity mismatch",
				})
			}
		}
		if rt.agentPackagesMissing.Load() {
			for _, p := range req.AgentPackages {
				result.AgentPackages = append(result.AgentPackages, runtimeagent.AgentPackageStatus{
					Key: p.Key, Version: p.Version, State: runtimeagent.AgentPackageMissing, Error: "the package is not mounted",
				})
			}
		}
		rt.mu.Unlock()
		configs.Add(1)
		if len(result.Removed) > 0 || len(result.ACPAgents) > 0 || len(result.AgentPackages) > 0 {
			_ = json.NewEncoder(w).Encode(result)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT /v1/capabilities", func(w http.ResponseWriter, r *http.Request) {
		if rt.failCapabilities.Load() {
			http.Error(w, "temporary capability failure", http.StatusServiceUnavailable)
			return
		}
		var caps runtimeagent.Capabilities
		if json.NewDecoder(r.Body).Decode(&caps) != nil {
			http.Error(w, "bad capabilities", http.StatusBadRequest)
			return
		}
		rt.mu.Lock()
		rt.lastCaps = caps
		result := runtimeagent.SyncResult{RestartRequired: rt.capsRestart.Load()}
		if caps.ManagedOnly {
			result.Removed = rt.unmanagedCapabilities
			rt.unmanagedCapabilities = nil
		}
		afterHook := rt.onAfterCapsPush
		rt.mu.Unlock()
		rt.pushes.Add(1)
		_ = json.NewEncoder(w).Encode(result)
		if afterHook != nil {
			afterHook()
		}
	})
	mux.HandleFunc("POST /v1/pairing", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Scopes []string `json:"scopes"`
			Label  string   `json:"label"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		scopes := make([]string, 12)
		for i := range scopes {
			scopes[i] = "member:" + strconv.Itoa(i)
		}
		if req.Label != "" && !rt.legacyPairing.Load() {
			scopes = req.Scopes
			rt.mu.Lock()
			rt.pairingLabels = append(rt.pairingLabels, req.Label)
			rt.mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(runtimeagent.Pairing{
			ID: "pair-1", Credential: "PAIRING-SECRET-" + ids.New(ids.Session)[4:12], Scopes: scopes,
			ExpiresAt: "2026-10-11T08:05:00Z",
		})
	})
	mux.HandleFunc("GET /v1/activity", func(w http.ResponseWriter, _ *http.Request) {
		a := runtimeagent.Activity{Known: true}
		if p := rt.activity.Load(); p != nil {
			a = *p
		}
		_ = json.NewEncoder(w).Encode(a)
	})
	mux.HandleFunc("GET /v1/selfcheck", func(w http.ResponseWriter, _ *http.Request) {
		checks := []runtimeagent.Check{{Name: "t3", Status: "pass", Detail: "1.0.0"}, {Name: "codex", Status: "pass", Detail: "1.0.0"}, {Name: "claude", Status: "skip", Detail: "not installed"}, {Name: "home_writable", Status: "pass", Detail: "writable"}, {Name: "runtime_running", Status: "pass", Detail: "running"}}
		if rt.selfcheckFails.Load() {
			checks[0].Status = "fail"
			checks[0].Detail = "version command failed"
		}
		_ = json.NewEncoder(w).Encode(checks)
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		cp, _ := rt.credentialProxy.Load().(string)
		protocol := runtimeagent.RestoreProtocolStagedV1
		if rt.legacyRestoreCapability.Load() {
			protocol = ""
		}
		rt.mu.Lock()
		curRunOpID := rt.runOpID
		rt.mu.Unlock()
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
			Ready: configs.Load() > 0, RuntimeRunning: configs.Load() > 0, CredentialProxy: cp, RestoreProtocol: protocol,
			IDEOptions: rt.ideOptions.Load(), ModelGateway: rt.modelGateway.Load(), MCPGateway: rt.mcpGateway.Load(),
			Undrain: !rt.noUndrain.Load(), DrainRunID: curRunOpID,
		})
	})
	mux.HandleFunc("PUT /v1/models", func(w http.ResponseWriter, r *http.Request) {
		var req runtimeagent.ModelsRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad models", http.StatusBadRequest)
			return
		}
		rt.mu.Lock()
		rt.models = append(rt.models, req)
		rt.mu.Unlock()
		res := runtimeagent.SyncResult{RestartRequired: rt.modelsRestart.Load()}
		res.ModelsTrimmed = res.RestartRequired && req.ApplyRemovals
		_ = json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("POST /v1/ide", func(w http.ResponseWriter, r *http.Request) {
		var opts runtimeagent.IDEOptions
		_ = json.NewDecoder(r.Body).Decode(&opts)
		rt.mu.Lock()
		rt.lastIDE = opts
		rt.mu.Unlock()
		if rt.ideFails.Load() {
			http.Error(w, `{"error":"the IDE could not be started"}`, http.StatusBadGateway)
			return
		}
		n := rt.ideStarts.Add(1)
		_ = json.NewEncoder(w).Encode(runtimeagent.IDEStatus{Running: true, Port: 13337, Started: n == 1})
	})
	mux.HandleFunc("GET /v1/logs", func(w http.ResponseWriter, r *http.Request) {
		if rt.noLogs.Load() {
			http.NotFound(w, r)
			return
		}
		tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
		rt.lastLogTail.Store(int32(tail)) //nolint:gosec // 测试值
		_ = json.NewEncoder(w).Encode(runtimeagent.LogTail{
			Lines: []string{
				`{"level":"INFO","msg":"process started","component":"og-init"}`, `{"level":"INFO","msg":"runtime ready"}`,
				// 第 228 项：格式已知的令牌，平台设置 redact_secrets 开启时被替换。
				`{"level":"WARN","msg":"retry","authorization":"Bearer ` + fakeLogToken + `"}`,
			},
		})
	})
	mux.HandleFunc("POST /v1/drain", func(w http.ResponseWriter, r *http.Request) {
		holder := strings.TrimSpace(r.URL.Query().Get("holder"))
		runOpID := strings.TrimSpace(r.URL.Query().Get("run_op_id"))
		rt.mu.Lock()
		if runOpID != "" && rt.runOpID != runOpID {
			rt.drainTrace = append(rt.drainTrace, "drain_stale:"+holder)
			rt.mu.Unlock()
			http.Error(w, "stale runtime run operation", http.StatusConflict)
			return
		}
		rt.events = append(rt.events, "drain")
		rt.drainTrace = append(rt.drainTrace, "drain:"+holder)
		if holder == "" {
			rt.drainUnconditional = true
		} else {
			if rt.drainHolders == nil {
				rt.drainHolders = map[string]struct{}{}
			}
			rt.drainHolders[holder] = struct{}{}
		}
		rt.draining.Store(true)
		hook := rt.onDrain
		rt.mu.Unlock()
		if hook != nil {
			hook(holder)
		}
		if rt.drainFails.Load() {
			if holder != "" {
				rt.mu.Lock()
				delete(rt.drainHolders, holder)
				rt.mu.Unlock()
			}
			http.Error(w, "drain failed", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: !rt.drainUnsettled.Load(), RuntimeRunning: true})
	})
	mux.HandleFunc("DELETE /v1/drain", func(w http.ResponseWriter, r *http.Request) {
		if rt.noUndrain.Load() {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		holder := strings.TrimSpace(r.URL.Query().Get("holder"))
		runOpID := strings.TrimSpace(r.URL.Query().Get("run_op_id"))
		rt.mu.Lock()
		if runOpID != "" && rt.runOpID != runOpID {
			rt.drainTrace = append(rt.drainTrace, "undrain_stale:"+holder)
			rt.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		entryHook := rt.onUndrainEntry
		rt.mu.Unlock()
		if entryHook != nil {
			entryHook(holder)
		}
		if remaining := rt.undrainFailures.Add(-1); remaining >= 0 {
			rt.recordEvent("undrain_503")
			rt.recordDrainTrace("undrain_503:" + holder)
			http.Error(w, "temporary undrain failure", http.StatusServiceUnavailable)
			return
		}
		rt.mu.Lock()
		if holder == "" {
			rt.drainHolders = nil
			rt.drainUnconditional = false
		} else {
			delete(rt.drainHolders, holder)
		}
		stillHeld := rt.drainUnconditional || len(rt.drainHolders) > 0
		if !stillHeld {
			rt.draining.Store(false)
		}
		rt.mu.Unlock()
		if stillHeld {
			rt.recordEvent("undrain_held")
			rt.recordDrainTrace("undrain_held:" + holder)
			rt.mu.Lock()
			heldHook := rt.onUndrainHeld
			rt.mu.Unlock()
			if heldHook != nil {
				heldHook(holder)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		rt.recordEvent("undrain")
		rt.recordDrainTrace("undrain:" + holder)
		rt.undrains.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/sessions:revoke", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Label string `json:"label"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Label != "" {
			rt.mu.Lock()
			rt.revokeLabels = append(rt.revokeLabels, req.Label)
			rt.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
			return
		}
		rt.recordEvent("revoke")
		rt.revokeCalls.Add(1)
		if remaining := rt.revokeFailures.Add(-1); remaining >= 0 {
			http.Error(w, "temporary revoke failure", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
	})
	// 快照与恢复（M2 S4）：任务立即完成。
	for _, kind := range []string{"snapshot", "restore"} {
		mux.HandleFunc("POST /v1/"+kind, func(w http.ResponseWriter, r *http.Request) {
			var req runtimeagent.SnapshotRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.SnapshotID == "" || len(req.Key) != 32 || len(req.URLs) == 0 {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			rt.recordEvent(kind)
			rt.mu.Lock()
			if rt.jobs == nil {
				rt.jobs = map[string]string{}
			}
			rt.jobs[kind] = req.SnapshotID
			if kind == "snapshot" {
				rt.lastSnapshot = req
			}
			rt.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		})
		mux.HandleFunc("GET /v1/"+kind, func(w http.ResponseWriter, _ *http.Request) {
			rt.mu.Lock()
			id := rt.jobs[kind]
			rt.mu.Unlock()
			if id == "" {
				http.Error(w, "no job", http.StatusNotFound)
				return
			}
			st := runtimeagent.JobStatus{SnapshotID: id, State: runtimeagent.JobSucceeded, Segments: 1, Bytes: 100}
			if kind == "snapshot" && rt.snapshotFails.Load() {
				st = runtimeagent.JobStatus{SnapshotID: id, State: runtimeagent.JobFailed, Error: "pack volumes: disk read error"}
			}
			if kind == "restore" && rt.restoreFails.Load() {
				st = runtimeagent.JobStatus{SnapshotID: id, State: runtimeagent.JobFailed, Error: "restore interrupted after writing part of the workspace"}
			}
			if kind == "restore" && rt.restoreUnknown.Load() {
				st.State = "unknown"
			}
			if kind == "restore" && st.State == runtimeagent.JobSucceeded && !rt.legacyRestoreCompletion.Load() {
				st.RestoreProtocol = runtimeagent.RestoreProtocolStagedV1
			}
			_ = json.NewEncoder(w).Encode(st)
		})
	}
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: np.built.CA.Pool()}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String(), rt
}

// runFakeNode 注册并运行一个模拟节点（8 核 16 GiB）。
func (np *nodePlatform) runFakeNode(token string, f *fakeNode) string {
	np.t.Helper()
	info := &tunnelv1.NodeInfo{
		Hostname: "fake-node", AgentVersion: "0.1.0-test", Os: "linux", Arch: "amd64", SandboxRuntimes: []string{"runc"},
		CgroupVersion: "2", Capacity: &tunnelv1.Resources{CpuMillis: 8000, MemoryBytes: 16 << 30, DiskBytes: 200 << 30},
		DurableStopAck: true,
	}
	if f.sandboxRuntimes != nil {
		info.SandboxRuntimes = f.sandboxRuntimes
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e, err := tunnel.Enroll(ctx, np.enrollAddr, "localhost", tunnel.CertificateFingerprint(np.built.CA.Certificate()), token, info)
	if err != nil {
		np.t.Fatalf("enroll: %v", err)
	}
	f.state, f.ensures, f.deletes = map[string]string{}, map[string]int{}, map[string]int{}
	f.agent = tunnel.NewAgent(tunnel.AgentConfig{
		Address: np.hubAddr, ServerName: "localhost", CA: e.CA, Certs: tunnel.NewMemoryCertStore(e.Cert),
		Node: func() *tunnelv1.NodeInfo { return info },
		Heartbeat: func() *tunnelv1.Heartbeat {
			return &tunnelv1.Heartbeat{HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1}}
		},
		Handler: f,
		Dial: func(ctx context.Context, _ string, port uint32) (net.Conn, error) {
			addr := f.runtime
			if port == 7443 && f.forward != "" {
				addr = f.forward
			} else if port != runtimeagent.ControlPort {
				return nil, fmt.Errorf("port %d is not served", port)
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
		Backoff: tunnel.Backoff{Initial: 50 * time.Millisecond, Max: 300 * time.Millisecond},
		Logger:  discard,
	})
	actx, acancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = f.agent.Run(actx); close(done) }()
	np.t.Cleanup(func() { acancel(); <-done })
	return e.NodeID
}

// setupFakeNode 接入一台机器并运行模拟节点，等待节点 Ready。
func (lp *lifecyclePlatform) setupFakeNode(t *testing.T) (*fakeNode, string, string) {
	t.Helper()
	h := tenantHeader(lp.w.slugA)
	target := lp.c.do(http.MethodPost, "/targets", map[string]any{"name": "docker-" + ids.New(ids.Target)[4:12], "type": "docker"}, bearer(lp.w.adminA), h).str("id")
	f, nodeID := lp.setupFakeNodeForTarget(t, target)
	return f, target, nodeID
}

// setupFakeNodeForTarget 在已有目标中再接入一台机器并等待 Ready。
func (lp *lifecyclePlatform) setupFakeNodeForTarget(t *testing.T, target string) (*fakeNode, string) {
	t.Helper()
	h := tenantHeader(lp.w.slugA)
	token := lp.c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(lp.w.adminA), h).str("token")
	f := &fakeNode{}
	f.runtime, f.rt = startFakeRuntimeAgent(t, lp.nodePlatform)
	nodeID := lp.runFakeNode(token, f)
	eventually(t, "node ready", func() bool {
		items, _ := lp.c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(lp.w.adminA), h).body["items"].([]any)
		return slices.ContainsFunc(items, func(item any) bool {
			node, _ := item.(map[string]any)
			return node["id"] == nodeID && node["status"] == "ready"
		})
	})
	return f, nodeID
}

func (lp *lifecyclePlatform) instance(token, id string) response {
	return lp.c.do(http.MethodGet, "/instances/"+id, nil, bearer(token), tenantHeader(lp.w.slugA))
}

// waitState 等待实例进入指定状态（长于控制器的轮询间隔与重试退避）。
func (lp *lifecyclePlatform) waitState(t *testing.T, id, state string) response {
	t.Helper()
	var last response
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		last = lp.instance(lp.w.adminA, id)
		if last.str("state") == state {
			return last
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("instance %s did not reach %s: %v", id, state, last.body)
	return last
}

// instanceCertSerial 返回控制面登记的实例证书序列号（M2 V1）。
func (lp *lifecyclePlatform) instanceCertSerial(t *testing.T, id string) string {
	t.Helper()
	var serial string
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT tunnel_cert_serial FROM agent_instances WHERE id = $1`, id).Scan(&serial)
	}); err != nil {
		t.Fatal(err)
	}
	return serial
}

func opOf(r response) map[string]any {
	op, _ := r.body["operation"].(map[string]any)
	return op
}

func instOf(r response) map[string]any {
	inst, _ := r.body["instance"].(map[string]any)
	return inst
}

func TestInstanceLifecycle(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	image := fakeDigestImage()
	runtimeID := useDefaultRuntime(t, c, w.super, image)
	f, target, nodeID := lp.setupFakeNode(t)

	// 创建：202，状态 pending，操作 pending；控制器调度到唯一节点并推进到 running。
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "dev", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)
	id := inst["id"].(string)
	if inst["state"] != "pending" || opOf(r)["type"] != "create" || opOf(r)["status"] != "pending" ||
		inst["instance_class"] != "standard-2c4g" || inst["runtime_version_id"] != runtimeID {
		t.Fatalf("unexpected create response: %v", r.body)
	}
	createOp := opOf(r)["id"].(string)
	running := lp.waitState(t, id, "running")
	if running.str("node_id") != nodeID || running.str("target_id") != target {
		t.Fatalf("instance must be placed on the node: %v", running.body)
	}
	op := c.do(http.MethodGet, "/operations/"+createOp, nil, bearer(w.memberA), h)
	expect(t, op, http.StatusOK, "")
	if op.str("status") != "succeeded" || op.str("finished_at") == "" {
		t.Fatalf("create operation: %v", op.body)
	}
	// 下发给节点的规格：镜像固定 digest、规格资源、注入平台 CA。
	f.mu.Lock()
	e := f.lastEnsure
	f.mu.Unlock()
	if e.GetImage() != image || e.GetLimits().GetCpuMillis() != 2000 || e.GetEnv()["OPENGENT_PLATFORM_CA"] == "" || e.GetTenantId() != w.tenantA {
		t.Fatalf("unexpected EnsureInstance: %v", e)
	}
	if auditCount(t, "createInstance", id, "success") != 1 {
		t.Fatal("createInstance must be audited")
	}

	// 可见性：所有者、项目管理员视角的租户管理员可见；同租户非项目成员与其他租户 404。
	expect(t, lp.instance(w.memberA, id), http.StatusOK, "")
	expect(t, lp.instance(w.auditorA, id), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/operations/"+createOp, nil, bearer(w.auditorA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/operations/"+createOp, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	mine := c.do(http.MethodGet, "/instances", nil, bearer(w.memberA), h)
	expect(t, mine, http.StatusOK, "")
	if len(mine.body["items"].([]any)) != 1 {
		t.Fatalf("member must see own instance: %v", mine.body)
	}
	if items := c.do(http.MethodGet, "/instances", nil, bearer(w.adminA), h).body["items"].([]any); len(items) != 0 {
		t.Fatalf("scope=mine must only list own instances: %v", items)
	}
	if items := c.do(http.MethodGet, "/instances?scope=tenant", nil, bearer(w.adminA), h).body["items"].([]any); len(items) != 1 {
		t.Fatalf("tenant admin must see all instances with scope=tenant: %v", items)
	}
	if items := c.do(http.MethodGet, "/instances?scope=tenant", nil, bearer(w.memberB), tenantHeader(w.slugB)).body["items"].([]any); len(items) != 0 {
		t.Fatalf("cross-tenant listing must be empty: %v", items)
	}
	// 筛选：状态（可重复）、所有者、机器、名称搜索（% 与 _ 按字面匹配）。
	count := func(query string) int {
		r := c.do(http.MethodGet, "/instances?scope=tenant&"+query, nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		return len(r.body["items"].([]any))
	}
	name, owner := inst["name"].(string), inst["owner_id"].(string)
	for query, want := range map[string]int{
		"state=running":                  1,
		"state=stopped&state=hibernated": 0,
		"owner_id=" + owner:              1,
		"owner_id=usr_none":              0,
		"target_id=" + target:            1,
		"target_id=tgt_none":             0,
		"q=" + strings.ToUpper(name[:3]): 1,
		"q=%25":                          0,
		"state=running&q=" + name + "&owner_id=" + owner: 1,
	} {
		if got := count(query); got != want {
			t.Fatalf("filter %q: got %d instances, want %d", query, got, want)
		}
	}
	expect(t, c.do(http.MethodGet, "/instances?scope=tenant&state=bogus", nil, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 状态矩阵：运行中不能 start；操作进行中不能再变更。
	expect(t, c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h), http.StatusConflict, "INVALID_STATE")
	r = c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "stopping" || opOf(r)["type"] != "stop" {
		t.Fatalf("stop response: %v", r.body)
	}
	if got := c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h); got.status != http.StatusConflict {
		t.Fatalf("start during stop must conflict: %v", got.body)
	}
	lp.waitState(t, id, "stopped")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.auditorA), h), http.StatusNotFound, "NOT_FOUND")

	// 启动：再次 Ensure 与下发配置。
	r = c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	if f.count(f.ensures, id) != 2 {
		t.Fatalf("start must ensure the container again, got %d", f.count(f.ensures, id))
	}

	// 删除：释放计算资源进入宽限期，可撤销。成员不能立即删除。
	expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodDelete, "/instances/"+id, nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	deleteAfter, _ := time.Parse(time.RFC3339, instOf(r)["delete_after"].(string))
	if instOf(r)["state"] != "delete_pending" || time.Until(deleteAfter) < 23*time.Hour {
		t.Fatalf("delete must enter the 24h grace period: %v", r.body)
	}
	deleteOp := opOf(r)["id"].(string)
	eventually(t, "compute released", func() bool {
		return c.do(http.MethodGet, "/operations/"+deleteOp, nil, bearer(w.memberA), h).str("status") == "succeeded"
	})
	f.mu.Lock()
	stopped := f.state[id]
	f.mu.Unlock()
	if stopped != "stopped" {
		t.Fatalf("delete must stop the container first, got %q", stopped)
	}
	r = c.do(http.MethodPost, "/instances/"+id+":undelete", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "stopped" || opOf(r)["status"] != "succeeded" || instOf(r)["delete_after"] != nil {
		t.Fatalf("undelete: %v", r.body)
	}
	if f.count(f.deletes, id) != 0 {
		t.Fatal("undeleted instance must not be purged")
	}

	// 管理员立即删除：释放后立即清除容器与卷，实例不再可见。
	r = c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
	if f.count(f.deletes, id) != 1 {
		t.Fatalf("purge must delete the container and volumes once, got %d", f.count(f.deletes, id))
	}
	if op := c.do(http.MethodGet, "/operations/"+opOf(r)["id"].(string), nil, bearer(w.adminA), h); op.str("status") != "succeeded" {
		t.Fatalf("operation of a purged instance stays readable: %v", op.body)
	}
	for _, action := range []string{"startInstance", "stopInstance", "deleteInstance", "undeleteInstance"} {
		if auditCount(t, action, id, "success") == 0 {
			t.Fatalf("%s must be audited", action)
		}
	}
	if auditCount(t, "purgeInstance", id, "success") != 1 {
		t.Fatal("purge must be audited as a system action")
	}
}

func TestInstanceCreateRules(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	create := func(token, project, name string, opts ...opt) response {
		return c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": project}, append([]opt{bearer(token), h}, opts...)...)
	}

	// 没有默认 Runtime 版本时无法创建。
	if _, err := db.DB().ExecContext(context.Background(), `UPDATE runtime_versions SET is_default = false`); err != nil {
		t.Fatal(err)
	}
	expect(t, create(w.memberA, w.p1, "x"), http.StatusConflict, "INVALID_STATE")
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, target, _ := lp.setupFakeNode(t)

	// 项目不可见（不是成员、其他租户的项目）：404；非项目成员 404；未知规格 400。
	expect(t, create(w.memberA, w.p3, "x"), http.StatusNotFound, "NOT_FOUND")
	expect(t, create(w.memberA, w.pB, "x"), http.StatusNotFound, "NOT_FOUND")
	expect(t, create(w.auditorA, w.p1, "x"), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "x", "project_id": w.p1}, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "x", "project_id": w.p1, "instance_class": "huge"}, bearer(w.memberA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	// 指定不可用的机器：404。
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "x", "project_id": w.p1, "target_id": ids.New(ids.Target)}, bearer(w.memberA), h),
		http.StatusNotFound, "NOT_FOUND")

	// Idempotency-Key：重复请求返回同一操作，不重复创建。
	key := func(k string) opt { return func(r *http.Request) { r.Header.Set("Idempotency-Key", k) } }
	responses := make(chan response, 2)
	for range 2 {
		go func() { responses <- create(w.memberA, w.p1, "one", key("create-one")) }()
	}
	first, again := <-responses, <-responses
	expect(t, first, http.StatusAccepted, "")
	expect(t, again, http.StatusAccepted, "")
	if opOf(first)["id"] != opOf(again)["id"] || instOf(first)["id"] != instOf(again)["id"] {
		t.Fatalf("idempotent create must return the same operation: %v vs %v", first.body, again.body)
	}
	expect(t, create(w.memberA, w.p1, "different", key("create-one")), http.StatusConflict, "CONFLICT")
	// 同名实例冲突。
	expect(t, create(w.memberA, w.p1, "one"), http.StatusConflict, "CONFLICT")

	// 成员配额：默认最多 2 个同时运行（需求文档 §6.6）。
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "two", "project_id": w.p1, "target_id": target}, bearer(w.memberA), h),
		http.StatusAccepted, "")
	r := create(w.memberA, w.p2, "three")
	expect(t, r, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	details, _ := r.body["error"].(map[string]any)["details"].(map[string]any)
	if details["quota"] != "running_instances" || details["scope"] != "member" {
		t.Fatalf("quota details: %v", r.body)
	}

	// 项目归档：已有实例转 Stopped，不能再创建或启动。
	one := instOf(first)["id"].(string)
	lp.waitState(t, one, "running")
	expect(t, c.do(http.MethodPost, "/projects/"+w.p1+":archive", nil, bearer(w.adminA), h), http.StatusOK, "")
	lp.waitState(t, one, "stopped")
	expect(t, create(w.memberA, w.p1, "four"), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, "/instances/"+one+":start", nil, bearer(w.memberA), h), http.StatusConflict, "INVALID_STATE")
	// 项目内仍有实例时不能删除项目。
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1, nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
}

func TestInstanceFailureAndRetry(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, target, nodeID := lp.setupFakeNode(t)

	// 节点创建失败：重发 3 次后实例 Failed，记录原因。
	f.failEnsure.Store(true)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "flaky", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	failed := lp.waitState(t, id, "failed")
	if failed.str("status_reason") != "NODE_OPERATION_FAILED" || f.count(f.ensures, id) != 3 {
		t.Fatalf("failure: %v, ensures %d", failed.body, f.count(f.ensures, id))
	}
	op := c.do(http.MethodGet, "/operations/"+opOf(r)["id"].(string), nil, bearer(w.memberA), h)
	if op.str("status") != "failed" || op.str("error_code") != "NODE_OPERATION_FAILED" {
		t.Fatalf("failed operation: %v", op.body)
	}

	// 原节点不可用时，重试不能迁移到同一目标中的另一台机器（本地卷仍在原节点）。
	f.failEnsure.Store(false)
	other, otherNodeID := lp.setupFakeNodeForTarget(t, target)
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/nodes/"+nodeID+":cordon", nil, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":retry", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, id, "failed"); got.str("node_id") != nodeID || got.str("status_reason") != "NO_CAPACITY" {
		t.Fatalf("retry must stay on original node: %v", got.body)
	}
	if other.count(other.ensures, id) != 0 {
		t.Fatalf("retry was sent to replacement node %s", otherNodeID)
	}

	// 原节点恢复后，重试回到原节点并运行。
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/nodes/"+nodeID+":uncordon", nil, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":retry", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, id, "running"); got.str("node_id") != nodeID || got.str("status_reason") != "" {
		t.Fatalf("retry after node recovery: %v", got.body)
	}

	// 创建卷后即使节点没有回报实际状态，调度历史也要阻止 node_id 丢失后的误迁移。
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET state = 'failed', node_id = NULL, actual_state = '', status_reason = '', status_message = ''
			WHERE tenant_id = $1 AND id = $2`, w.tenantA, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	otherEnsures := other.count(other.ensures, id)
	expect(t, c.do(http.MethodPost, "/instances/"+id+":retry", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, id, "failed"); got.str("node_id") != "" || got.str("status_reason") != "NODE_REMOVED" {
		t.Fatalf("retry with missing placement record: %v", got.body)
	}
	if other.count(other.ensures, id) != otherEnsures {
		t.Fatal("instance with placement history migrated to replacement node")
	}

	// 没有可用节点：封锁唯一节点后新建的实例 Failed（NO_CAPACITY）。
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/nodes/"+nodeID+":cordon", nil, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/nodes/"+otherNodeID+":cordon", nil, bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "nowhere", "project_id": w.p2}, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	if got := lp.waitState(t, instOf(r)["id"].(string), "failed"); got.str("status_reason") != "NO_CAPACITY" {
		t.Fatalf("no capacity: %v", got.body)
	}

	// 完全未放置的实例可在机器接入后重新调度。
	emptyTarget := c.do(http.MethodPost, "/targets", map[string]any{"name": "empty", "type": "docker"}, bearer(w.adminA), h).str("id")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "late-node", "project_id": w.p2, "target_id": emptyTarget}, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	unplacedID := instOf(r)["id"].(string)
	if got := lp.waitState(t, unplacedID, "failed"); got.str("node_id") != "" || got.str("status_reason") != "NO_CAPACITY" {
		t.Fatalf("unplaced failure: %v", got.body)
	}
	_, lateNodeID := lp.setupFakeNodeForTarget(t, emptyTarget)
	expect(t, c.do(http.MethodPost, "/instances/"+unplacedID+":retry", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, unplacedID, "running"); got.str("node_id") != lateNodeID {
		t.Fatalf("unplaced retry: %v", got.body)
	}
}

func TestInstanceClassAllowedTargetTypesConstrainSchedulingAndRetry(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, targetID, _ := lp.setupFakeNode(t)

	// Seed the built-in classes, then emulate a future class that only permits
	// SSH targets. The current release cannot create SSH targets through the API,
	// but scheduling must still enforce the persisted class contract.
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	setAllowedTargetType := func(targetType string) {
		t.Helper()
		ctx := context.Background()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			result, err := tx.Exec(ctx, `
				UPDATE instance_classes
				SET allowed_target_types = ARRAY[$2::text], updated_at = now()
				WHERE tenant_id = $1 AND key = 'standard-2c4g'`, w.tenantA, targetType)
			if err != nil {
				return err
			}
			if result.RowsAffected() != 1 {
				return fmt.Errorf("updated %d instance classes, want 1", result.RowsAffected())
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	setAllowedTargetType("ssh")

	// A caller-selected target is rejected synchronously, before an instance or
	// lifecycle operation is created.
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{
		"name": "explicit-wrong-type", "project_id": w.p1, "target_id": targetID,
	}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// Automatic placement and retries use the same rule. Restoring compatibility
	// lets the same unplaced instance retry successfully.
	r := c.do(http.MethodPost, "/instances", map[string]any{
		"name": "scheduled-by-type", "project_id": w.p1,
	}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	if got := lp.waitState(t, id, "failed"); got.str("status_reason") != "NO_CAPACITY" || got.str("target_id") != "" {
		t.Fatalf("incompatible target was scheduled: %v", got.body)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":retry", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, id, "failed"); got.str("status_reason") != "NO_CAPACITY" || got.str("target_id") != "" {
		t.Fatalf("retry ignored allowed_target_types: %v", got.body)
	}

	setAllowedTargetType("docker")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":retry", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, id, "running"); got.str("target_id") != targetID {
		t.Fatalf("compatible target was not scheduled after retry: %v", got.body)
	}

	// After a class is deleted, an unplaced instance fails with an explicit
	// reason, while a placed instance can still retry on its original node.
	ctx := context.Background()
	scoped := func(sql string, args ...any) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	scoped(`
		INSERT INTO instance_classes (id, tenant_id, key, name, cpu_millis, memory_bytes, disk_bytes, allowed_target_types)
		VALUES ('icl_doomed_ssh', $1, 'doomed-ssh', 'Doomed SSH', 1000, 1073741824, 1073741824, '{ssh}'),
		       ('icl_doomed_docker', $1, 'doomed-docker', 'Doomed Docker', 1000, 1073741824, 1073741824, '{docker}')`, w.tenantA)
	r = c.do(http.MethodPost, "/instances", map[string]any{
		"name": "unplaced-deleted-class", "project_id": w.p1, "instance_class": "doomed-ssh",
	}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	unplaced := instOf(r)["id"].(string)
	if got := lp.waitState(t, unplaced, "failed"); got.str("status_reason") != "NO_CAPACITY" {
		t.Fatalf("ssh-only class was scheduled: %v", got.body)
	}
	r = c.do(http.MethodPost, "/instances", map[string]any{
		"name": "placed-deleted-class", "project_id": w.p1, "instance_class": "doomed-docker",
	}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	placed := instOf(r)["id"].(string)
	placedNode := lp.waitState(t, placed, "running").str("node_id")
	scoped(`UPDATE agent_instances SET state = 'failed' WHERE tenant_id = $1 AND id = $2`, w.tenantA, placed)
	scoped(`DELETE FROM instance_classes WHERE tenant_id = $1 AND key LIKE 'doomed-%'`, w.tenantA)

	expect(t, c.do(http.MethodPost, "/instances/"+unplaced+":retry", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, unplaced, "failed"); got.str("status_reason") != "INSTANCE_CLASS_DELETED" {
		t.Fatalf("unplaced instance with deleted class: %v", got.body)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+placed+":retry", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, placed, "running"); got.str("node_id") != placedNode {
		t.Fatalf("placed instance with deleted class did not return to its node: %v", got.body)
	}
}

func TestPolicyStopsInstances(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)
	create := func(project, name string) string {
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": project}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		return instOf(r)["id"].(string)
	}
	inP1, inP2 := create(w.p1, "a"), create(w.p2, "b")
	lp.waitState(t, inP1, "running")
	lp.waitState(t, inP2, "running")

	// 移出项目：该成员在该项目中的实例转 Stopped，其他项目不受影响。
	memberID := mustUserID(t, c, w.memberA)
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+memberID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	if got := lp.waitState(t, inP1, "stopped"); got.str("desired_state") != "stopped" {
		t.Fatalf("removed member's instance: %v", got.body)
	}
	if lp.instance(w.adminA, inP2).str("state") != "running" {
		t.Fatal("instances in other projects keep running")
	}
	// 被移出的所有者不能再操作该实例（管理员仍可以）。
	expect(t, c.do(http.MethodPost, "/instances/"+inP1+":start", nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")

	// 停用租户：全部实例转 Stopped（停用期间租户 API 不可访问，直接查库）；恢复后保持 Stopped。
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":suspend", map[string]any{"reason": "test"}, bearer(w.super)), http.StatusOK, "")
	eventually(t, "instances stopped after suspension", func() bool { return instanceStateInDB(t, inP2) == "stopped" })
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":resume", map[string]any{}, bearer(w.super)), http.StatusOK, "")
	time.Sleep(2 * time.Second)
	if lp.instance(w.adminA, inP2).str("state") != "stopped" {
		t.Fatal("instances stay stopped after the tenant is resumed")
	}
}

func TestStoppedInstanceConsumesPendingSessionRevocationBeforeRestart(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "stopped-revoke", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	// 普通停止不撤销会话；随后移出项目时实例已经离线，只持久化待撤销版本。
	expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	if f.rt.revokeCalls.Load() != 0 {
		t.Fatal("ordinary stop must not revoke runtime sessions")
	}
	memberID := mustUserID(t, c, w.memberA)
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+memberID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	if version := instanceSessionRevokeVersionInDB(t, id); version == 0 {
		t.Fatal("removing the owner of a stopped instance must persist a pending session revocation")
	}
	baseline := len(f.rt.eventSnapshot())

	expect(t, c.do(http.MethodPost, "/projects/"+w.p1+"/members", map[string]any{
		"user_id": memberID, "role": "project_member",
	}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")

	events := f.rt.eventSnapshot()
	if len(events) < baseline+2 || events[baseline] != "revoke" || events[baseline+1] != "config" {
		t.Fatalf("restart must revoke persisted sessions before configuring T3: baseline=%d events=%v", baseline, events)
	}
	if version := instanceSessionRevokeVersionInDB(t, id); version != 0 {
		t.Fatalf("successful pre-start revocation did not clear version: %d", version)
	}
}

func TestAuthorizationDrivenStopKeepsPendingRevocationWhenRuntimeUnavailable(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "offline-revoke", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	// Runtime 撤销连续失败时停止仍要有界完成，同时保留版本供下一次启动清理。
	f.rt.revokeFailures.Store(3)
	memberID := mustUserID(t, c, w.memberA)
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+memberID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	lp.waitState(t, id, "stopped")
	if calls := f.rt.revokeCalls.Load(); calls != 3 {
		t.Fatalf("pre-stop revocation attempts = %d, want 3", calls)
	}
	if version := instanceSessionRevokeVersionInDB(t, id); version == 0 {
		t.Fatal("failed pre-stop revocation must remain pending")
	}
	baseline := len(f.rt.eventSnapshot())

	// 权限恢复后重启不能直接复用旧会话：先成功撤销，再配置并暴露 T3。
	expect(t, c.do(http.MethodPost, "/projects/"+w.p1+"/members", map[string]any{
		"user_id": memberID, "role": "project_member",
	}, bearer(w.adminA), h), http.StatusCreated, "")
	f.rt.revokeFailures.Store(0)
	expect(t, c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	events := f.rt.eventSnapshot()
	if len(events) < baseline+2 || events[baseline] != "revoke" || events[baseline+1] != "config" {
		t.Fatalf("recovery must revoke before configuring T3: baseline=%d events=%v", baseline, events)
	}
	if version := instanceSessionRevokeVersionInDB(t, id); version != 0 {
		t.Fatalf("successful recovery did not clear pending version: %d", version)
	}
}

func TestSessionRevocationVersionCASPreservesConcurrentMark(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "revoke-cas", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	stale := markInstanceSessionRevokeInDB(t, w.tenantA, id)
	current := markInstanceSessionRevokeInDB(t, w.tenantA, id)
	if stale == 0 || current <= stale {
		t.Fatalf("revocation versions did not advance: stale=%d current=%d", stale, current)
	}
	if rows := clearInstanceSessionRevokeInDB(t, w.tenantA, id, stale); rows != 0 {
		t.Fatalf("stale revocation result cleared a newer authorization change: rows=%d", rows)
	}
	if got := instanceSessionRevokeVersionInDB(t, id); got != current {
		t.Fatalf("newer revocation version was overwritten: got=%d want=%d", got, current)
	}
	if rows := clearInstanceSessionRevokeInDB(t, w.tenantA, id, current); rows != 1 {
		t.Fatalf("current revocation result did not clear its version: rows=%d", rows)
	}
}

// instanceStateInDB 在平台作用域中直接读取实例状态。
func instanceStateInDB(t *testing.T, id string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM agent_instances WHERE id = $1`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func instanceSessionRevokeVersionInDB(t *testing.T, id string) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var version int64
	if err := tx.QueryRowContext(ctx, `SELECT session_revoke_version FROM agent_instances WHERE id = $1`, id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

func markInstanceSessionRevokeInDB(t *testing.T, tenantID, instanceID string) int64 {
	t.Helper()
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.MarkInstanceSessionRevokePending(ctx, sqlc.MarkInstanceSessionRevokePendingParams{
			TenantID: tenantID, ID: instanceID,
		})
	}); err != nil {
		t.Fatal(err)
	}
	return instanceSessionRevokeVersionInDB(t, instanceID)
}

func clearInstanceSessionRevokeInDB(t *testing.T, tenantID, instanceID string, version int64) int64 {
	t.Helper()
	ctx := context.Background()
	var rows int64
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		rows, err = q.ClearInstanceSessionRevokePending(ctx, sqlc.ClearInstanceSessionRevokePendingParams{
			TenantID: tenantID, ID: instanceID, SessionRevokeVersion: version,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestInstanceRename(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)
	create := func(name string) string {
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		return instOf(r)["id"].(string)
	}
	rename := func(token, id, name string, opts ...opt) response {
		return c.do(http.MethodPatch, "/instances/"+id, map[string]any{"name": name}, append([]opt{bearer(token), h}, opts...)...)
	}
	one, two := create("one"), create("two")

	// 所有者可以重命名；结果与之后的读取一致。
	r := rename(w.memberA, one, "payments-api")
	expect(t, r, http.StatusOK, "")
	if r.body["name"] != "payments-api" || r.body["id"] != one {
		t.Fatalf("renamed instance: %v", r.body)
	}
	if got := c.do(http.MethodGet, "/instances/"+one, nil, bearer(w.memberA), h); got.body["name"] != "payments-api" {
		t.Fatalf("get after rename: %v", got.body)
	}
	// 同名冲突；非法名称。
	expect(t, rename(w.memberA, two, "payments-api"), http.StatusConflict, "CONFLICT")
	expect(t, rename(w.memberA, two, ""), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, rename(w.memberA, two, strings.Repeat("x", 200)), http.StatusBadRequest, "INVALID_ARGUMENT")
	// 租户管理员可以修改；其他成员与其他租户 404（成员私有）。
	expect(t, rename(w.adminA, two, "renamed-by-admin"), http.StatusOK, "")
	expect(t, rename(w.auditorA, one, "x"), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/instances/"+one, map[string]any{"name": "x"}, bearer(w.memberB), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
}

// TestStopAndHibernateDrainRuntimeFirst 验证休眠 / 停止前先让 Runtime 排空，再让节点停止容器；排空失败时照常停止（M3 R6）。
func TestStopAndHibernateDrainRuntimeFirst(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "drain-first", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	drainedThenStopped := func(events []string) bool {
		drainAt, stopAt := slices.Index(events, "drain"), slices.Index(events, "node_stop")
		return drainAt >= 0 && stopAt > drainAt
	}
	baseline := len(f.rt.eventSnapshot())
	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	if events := f.rt.eventSnapshot()[baseline:]; !drainedThenStopped(events) {
		t.Fatalf("hibernate must drain the runtime before the node stops it: %v", events)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	f.rt.drainFails.Store(true)
	baseline = len(f.rt.eventSnapshot())
	expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	if events := f.rt.eventSnapshot()[baseline:]; !drainedThenStopped(events) {
		t.Fatalf("a failed drain must not block the stop: %v", events)
	}
}

func runtimeTestOverride() map[string]any {
	return map[string]any{"force": true, "reason": "Integration fixture uses a fake Runtime"}
}
