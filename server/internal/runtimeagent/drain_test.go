package runtimeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// drainInit 模拟 og-init 的状态查询、排空状态追踪与排空会话签发。
type drainInit struct {
	running   bool
	tokens    atomic.Int32
	drain     oginit.DrainTracker
	failDrain bool
}

func (d *drainInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	switch req.Op {
	case oginit.OpStartRuntime:
		if _, err := d.drain.StartRun(req.RunOpID); err != nil {
			return &oginit.Response{Error: err.Error()}, err
		}
		d.running = true
		return &oginit.Response{OK: true}, nil
	case oginit.OpDrainState:
		if d.failDrain {
			return nil, errors.New("init.sock unavailable")
		}
		if req.Drain == nil {
			return &oginit.Response{Error: "drain command is required"}, nil
		}
		resp := d.drain.Handle(*req.Drain, d.running)
		return &resp, nil
	case oginit.OpStatus:
		return &oginit.Response{OK: true, Status: &oginit.Status{RuntimeRunning: d.running, RunOpID: d.drain.RunOpID()}}, nil
	case oginit.OpIssueDrainSession:
		return &oginit.Response{OK: true, Token: fmt.Sprintf("drain-%d", d.tokens.Add(1))}, nil
	}
	return &oginit.Response{Error: "unexpected op " + req.Op}, fmt.Errorf("unexpected op %s", req.Op)
}

func drainAgent(init InitClient, t3 *httptest.Server) *Agent {
	addr := "127.0.0.1:1"
	client := http.DefaultClient
	if t3 != nil {
		addr, client = strings.TrimPrefix(t3.URL, "http://"), t3.Client()
	}
	return &Agent{
		cfg:   Config{Init: init, Logger: quiet},
		drain: &drainer{init: init, runtimeAddr: addr, client: client, timeout: 5 * time.Second},
	}
}

func callDrain(a *Agent) (int, DrainResult) {
	rec := httptest.NewRecorder()
	a.drainRuntime(rec, httptest.NewRequest(http.MethodPost, "/v1/drain", nil))
	var out DrainResult
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestDrainUsesDrainSessionAndRenewsIt(t *testing.T) {
	var calls atomic.Int32
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/api/opengent/drain" || r.URL.Query().Get("timeoutMs") != "5000" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		// 第一个会话视为已吊销：Runtime Agent 必须重新签发一次。
		if r.Header.Get("Authorization") != "Bearer drain-2" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"draining":true,"settled":false,"runningEffects":1,"effectsDue":true}`)
	}))
	defer t3.Close()
	init := &drainInit{running: true}
	a := drainAgent(init, t3)

	code, res := callDrain(a)
	want := DrainResult{Settled: false, RuntimeRunning: true, RunningEffects: 1, EffectsDue: true}
	if code != http.StatusOK || res != want {
		t.Fatalf("drain: %d %+v", code, res)
	}
	if init.tokens.Load() != 2 || calls.Load() != 2 {
		t.Fatalf("session renewal: tokens %d, calls %d", init.tokens.Load(), calls.Load())
	}
	if code, _ := callDrain(a); code != http.StatusOK || init.tokens.Load() != 2 {
		t.Fatalf("the drain session must be reused: %d tokens %d", code, init.tokens.Load())
	}
}

func TestDrainResults(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer failing.Close()
	tests := []struct {
		name     string
		running  bool
		t3       *httptest.Server
		wantCode int
		want     DrainResult
	}{
		{name: "stopped runtime has nothing to drain", running: false, wantCode: http.StatusOK, want: DrainResult{Settled: true}},
		{name: "runtime error is reported", running: true, t3: failing, wantCode: http.StatusBadGateway},
		{name: "unreachable runtime is reported", running: true, wantCode: http.StatusBadGateway},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, res := callDrain(drainAgent(&drainInit{running: tt.running}, tt.t3))
			if code != tt.wantCode || res != tt.want {
				t.Fatalf("drain: %d %+v", code, res)
			}
		})
	}
}

func TestDrainEndpointIsPlatformOnly(t *testing.T) {
	h := start(t)
	pc, nc := h.platformCert(t), h.nodeCert(t)
	if code := do(t, h.http(&nc), http.MethodPost, "https://"+h.ctl+"/v1/drain", nil); code != http.StatusForbidden {
		t.Fatalf("node certificate must be rejected: %d", code)
	}
	// 测试中的 T3 尚未启动（没有下发配置）：无需排空。
	if code := do(t, h.http(&pc), http.MethodPost, "https://"+h.ctl+"/v1/drain", nil); code != http.StatusOK {
		t.Fatalf("platform drain: %d", code)
	}
	if code := do(t, h.http(&nc), http.MethodDelete, "https://"+h.ctl+"/v1/drain", nil); code != http.StatusForbidden {
		t.Fatalf("node certificate must be rejected on undrain: %d", code)
	}
	if code := do(t, h.http(&pc), http.MethodDelete, "https://"+h.ctl+"/v1/drain", nil); code != http.StatusNoContent {
		t.Fatalf("platform undrain: %d", code)
	}
}

func TestUndrainUsesDrainSessionAndHandlesErrors(t *testing.T) {
	var calls atomic.Int32
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodDelete || r.URL.Path != "/api/opengent/drain" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer drain-2" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"draining":false}`)
	}))
	defer t3.Close()
	init := &drainInit{running: true}
	a := drainAgent(init, t3)

	rec := httptest.NewRecorder()
	a.undrainRuntime(rec, httptest.NewRequest(http.MethodDelete, "/v1/drain", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("undrain status = %d, want 204", rec.Code)
	}
	if init.tokens.Load() != 2 || calls.Load() != 2 {
		t.Fatalf("undrain session renewal: tokens=%d calls=%d", init.tokens.Load(), calls.Load())
	}

	// 已停止的 Runtime 直接返回 204；T3 返回 500 或不可达时返回 502。
	stopped := httptest.NewRecorder()
	drainAgent(&drainInit{running: false}, nil).undrainRuntime(stopped, httptest.NewRequest(http.MethodDelete, "/v1/drain", nil))
	if stopped.Code != http.StatusNoContent {
		t.Fatalf("stopped undrain status = %d, want 204", stopped.Code)
	}
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer failing.Close()
	failRec := httptest.NewRecorder()
	drainAgent(&drainInit{running: true}, failing).undrainRuntime(failRec, httptest.NewRequest(http.MethodDelete, "/v1/drain", nil))
	if failRec.Code != http.StatusBadGateway {
		t.Fatalf("failing undrain status = %d, want 502", failRec.Code)
	}
}

func TestDrainHolderIsolationAndUnconditionalLock(t *testing.T) {
	var posts, deletes atomic.Int32
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			posts.Add(1)
			_, _ = io.WriteString(w, `{"draining":true,"settled":true}`)
		case http.MethodDelete:
			deletes.Add(1)
			_, _ = io.WriteString(w, `{"draining":false}`)
		default:
			http.Error(w, "bad method", http.StatusMethodNotAllowed)
		}
	}))
	defer t3.Close()
	a := drainAgent(&drainInit{running: true}, t3)

	// 两个并发能力同步任务分别以 h1 / h2 持有条件排空门闸：释放 h2 绝不能解除 T3 排空，直到 h1 也释放。
	rec1 := httptest.NewRecorder()
	a.drainRuntime(rec1, httptest.NewRequest(http.MethodPost, "/v1/drain?holder=h1", nil))
	rec2 := httptest.NewRecorder()
	a.drainRuntime(rec2, httptest.NewRequest(http.MethodPost, "/v1/drain?holder=h2", nil))
	if rec1.Code != http.StatusOK || rec2.Code != http.StatusOK || posts.Load() != 2 {
		t.Fatalf("scoped drains: %d/%d posts=%d", rec1.Code, rec2.Code, posts.Load())
	}

	u2 := httptest.NewRecorder()
	a.undrainRuntime(u2, httptest.NewRequest(http.MethodDelete, "/v1/drain?holder=h2", nil))
	if u2.Code != http.StatusNoContent || deletes.Load() != 0 {
		t.Fatalf("releasing non-final holder must keep T3 drained: code=%d deletes=%d", u2.Code, deletes.Load())
	}

	u1 := httptest.NewRecorder()
	a.undrainRuntime(u1, httptest.NewRequest(http.MethodDelete, "/v1/drain?holder=h1", nil))
	if u1.Code != http.StatusNoContent || deletes.Load() != 1 {
		t.Fatalf("releasing final holder must undrain T3 once: code=%d deletes=%d", u1.Code, deletes.Load())
	}

	// 一旦无条件停止排空（无 holder）生效，任意条件排空持有者的释放都不得解除 T3 排空。
	uncond := httptest.NewRecorder()
	a.drainRuntime(uncond, httptest.NewRequest(http.MethodPost, "/v1/drain", nil))
	scoped := httptest.NewRecorder()
	a.drainRuntime(scoped, httptest.NewRequest(http.MethodPost, "/v1/drain?holder=h3", nil))
	u3 := httptest.NewRecorder()
	a.undrainRuntime(u3, httptest.NewRequest(http.MethodDelete, "/v1/drain?holder=h3", nil))
	if uncond.Code != http.StatusOK || scoped.Code != http.StatusOK || u3.Code != http.StatusNoContent || deletes.Load() != 1 {
		t.Fatalf("scoped undrain must not release unconditional stop drain: deletes=%d", deletes.Load())
	}
}

func TestDrainRunOpIDFencingRejectsStaleRound(t *testing.T) {
	var posts, deletes atomic.Int32
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			posts.Add(1)
			_, _ = io.WriteString(w, `{"draining":true,"settled":true}`)
		case http.MethodDelete:
			deletes.Add(1)
			_, _ = io.WriteString(w, `{"draining":false}`)
		default:
			http.Error(w, "bad method", http.StatusMethodNotAllowed)
		}
	}))
	defer t3.Close()
	init := &drainInit{running: true}
	a := drainAgent(init, t3)

	// 1) 未配置 run_op_id 前，携带具体 run_op_id 的排空请求必须被原子拒绝（409），绝不触碰 T3；
	// 且运行中实例在 run_op_id 未知时收到带 run_op_id 的 DELETE 必须返回可重试 502，绝不伪造 204 确认释放。
	staleBeforeConfig := httptest.NewRecorder()
	a.drainRuntime(staleBeforeConfig, httptest.NewRequest(http.MethodPost, "/v1/drain?holder=h1&run_op_id=op_r1", nil))
	if staleBeforeConfig.Code != http.StatusConflict || posts.Load() != 0 {
		t.Fatalf("drain before config with run_op_id must return 409 without calling T3: code=%d posts=%d", staleBeforeConfig.Code, posts.Load())
	}
	unknownUndrain := httptest.NewRecorder()
	a.undrainRuntime(unknownUndrain, httptest.NewRequest(http.MethodDelete, "/v1/drain?holder=h1&run_op_id=op_r1", nil))
	if unknownUndrain.Code != http.StatusBadGateway || deletes.Load() != 0 {
		t.Fatalf("undrain with unknown run_op_id while running must return retryable 502 (never 204): code=%d deletes=%d", unknownUndrain.Code, deletes.Load())
	}

	// 2) 进入轮次 op_r1 后，匹配 run_op_id 的排空成功；切到 op_r2 后，旧轮次 op_r1 的排空被拒绝（409），新轮次不受影响。
	init.drain.ResetForRun("op_r1")
	okR1 := httptest.NewRecorder()
	a.drainRuntime(okR1, httptest.NewRequest(http.MethodPost, "/v1/drain?holder=h1&run_op_id=op_r1", nil))
	if okR1.Code != http.StatusOK || posts.Load() != 1 {
		t.Fatalf("matching run_op_id drain failed: code=%d posts=%d", okR1.Code, posts.Load())
	}

	init.drain.ResetForRun("op_r2")
	staleR1 := httptest.NewRecorder()
	a.drainRuntime(staleR1, httptest.NewRequest(http.MethodPost, "/v1/drain?holder=h1_late&run_op_id=op_r1", nil))
	if staleR1.Code != http.StatusConflict || posts.Load() != 1 {
		t.Fatalf("stale run_op_id drain must return 409 without draining new round: code=%d posts=%d", staleR1.Code, posts.Load())
	}

	// 3) 新轮次 op_r2 已排空时，旧轮次 op_r1 的 DELETE /v1/drain 返回 204 但绝不能解除 op_r2 的门闸。
	okR2 := httptest.NewRecorder()
	a.drainRuntime(okR2, httptest.NewRequest(http.MethodPost, "/v1/drain?holder=h2&run_op_id=op_r2", nil))
	if okR2.Code != http.StatusOK || posts.Load() != 2 {
		t.Fatalf("op_r2 drain failed: code=%d posts=%d", okR2.Code, posts.Load())
	}
	staleUndrain := httptest.NewRecorder()
	a.undrainRuntime(staleUndrain, httptest.NewRequest(http.MethodDelete, "/v1/drain?holder=h2&run_op_id=op_r1", nil))
	if staleUndrain.Code != http.StatusNoContent || deletes.Load() != 0 {
		t.Fatalf("stale run_op_id undrain must not release new round gate: code=%d deletes=%d", staleUndrain.Code, deletes.Load())
	}
	okUndrain := httptest.NewRecorder()
	a.undrainRuntime(okUndrain, httptest.NewRequest(http.MethodDelete, "/v1/drain?holder=h2&run_op_id=op_r2", nil))
	if okUndrain.Code != http.StatusNoContent || deletes.Load() != 1 {
		t.Fatalf("matching run_op_id undrain must release gate: code=%d deletes=%d", okUndrain.Code, deletes.Load())
	}
}

type drainTestCapAgent struct {
	directCapabilityAgent
	tokens atomic.Int32
}

func (a *drainTestCapAgent) IssueSession(context.Context, []string, string, string) (string, error) {
	return fmt.Sprintf("drain-tok-%d", a.tokens.Add(1)), nil
}

// TestDrainStateSurvivesRuntimeAgentRestart 复现 og-init 单独重启 runtime-agent 而 T3 保持存活的场景（D-126 P2 回归）：
// 全新启动的 runtime-agent 从 og-init 恢复当前 run_op_id 与活跃 holder 集合，绝不伪造 204，能真正向 T3 发送 DELETE 释放门闸。
func TestDrainStateSurvivesRuntimeAgentRestart(t *testing.T) {
	var t3Draining atomic.Bool
	var t3Posts, t3Deletes atomic.Int32
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			t3Posts.Add(1)
			t3Draining.Store(true)
			_, _ = io.WriteString(w, `{"draining":true,"settled":true}`)
		case http.MethodDelete:
			t3Deletes.Add(1)
			t3Draining.Store(false)
			_, _ = io.WriteString(w, `{"draining":false}`)
		default:
			http.Error(w, "bad method", http.StatusMethodNotAllowed)
		}
	}))
	defer t3.Close()

	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	pc, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	rt := &directRuntime{}
	capAgent := &drainTestCapAgent{}
	initSrv := &oginit.Server{Runtime: rt, Agent: capAgent, Logger: quiet}
	sharedInit := directInit{server: initSrv}

	idDir := t.TempDir()
	startAgent := func() (*Client, func()) {
		a, err := New(Config{
			ForwardAddr:        "127.0.0.1:0",
			ControlAddr:        "127.0.0.1:0",
			ModelAddr:          "127.0.0.1:0",
			CredentialEndpoint: "credentials.test:443",
			RuntimeAddr:        strings.TrimPrefix(t3.URL, "http://"),
			CA:                 ca.Certificate(),
			Init:               sharedInit,
			Logger:             quiet,
		})
		if err != nil {
			t.Fatal(err)
		}
		a.SetIdentity(&Identity{dir: idDir})
		if err := a.Listen(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = a.Serve(ctx)
		}()
		_, ctlAddr := a.Addrs()
		cl := &Client{
			Cert: pc,
			Dial: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", ctlAddr)
			},
		}
		return cl, func() { cancel(); <-done }
	}

	// 1) Agent #1 启动 T3（op_run_1），下发带直连密钥头的远程 MCP、密钥驱动的 NO_PROXY stdio MCP 与模型网关 Codex 供应商，并登记排空持有者 h1。
	const secretNoProxy = "secret-internal-host-999.corp"
	initialCaps := Capabilities{
		Revision: 10,
		MCP: []MCPPayload{
			{
				ID:        "mcp_dir_1",
				Name:      "linear",
				Kind:      "remote",
				URL:       "https://mcp.linear.example/mcp",
				Transport: "streamable_http",
				Headers:   []MCPValue{{Name: "Authorization", Value: "Bearer secret-v1", Secret: true}},
			},
			{
				ID:      "mcp_stdio_noproxy",
				Name:    "proxy-helper",
				Kind:    "stdio",
				Command: "helper",
				Env:     []MCPValue{{Name: "NO_PROXY", Value: secretNoProxy, Secret: true}},
			},
		},
	}
	cl1, stop1 := startAgent()
	if err := cl1.PutConfig(context.Background(), ConfigRequest{
		RunOpID:          "op_run_1",
		ModelGatewayOnly: true,
		ModelProviders: []adapter.ModelProvider{{
			Type: "openai", Gateway: adapter.GatewayResponses, BaseURL: "https://api.openai.example/v1", APIKey: "sk-test",
			Models: []adapter.Model{{Slug: "old-model", Name: "Old Model"}},
		}},
		Capabilities: &initialCaps,
	}); err != nil {
		t.Fatalf("agent #1 PutConfig: %v", err)
	}
	// 验证 og-init 内存基线及 OpCapabilityBaseline 响应绝不含明文秘密（含密钥支持的 NO_PROXY 值，P2 回归）。
	rawBaseResp, err := sharedInit.Do(context.Background(), oginit.Request{Op: oginit.OpCapabilityBaseline})
	if err != nil || rawBaseResp == nil || !rawBaseResp.OK || len(rawBaseResp.CapabilityBaseline) == 0 {
		t.Fatalf("OpCapabilityBaseline failed: resp=%+v err=%v", rawBaseResp, err)
	}
	if strings.Contains(string(rawBaseResp.CapabilityBaseline), secretNoProxy) || strings.Contains(string(rawBaseResp.CapabilityBaseline), "secret-v1") {
		t.Fatalf("OpCapabilityBaseline leaked plaintext secret into init.sock response: %s", string(rawBaseResp.CapabilityBaseline))
	}
	// 在 Agent #1 上通过 PUT /v1/models 热更新 Codex 默认模型（old-model -> new-model），
	// 验证后续能力热同步在当前 Agent #1 与重启后的新 Agent #2 上均携带 new-model（绝不回滚为 old-model，P2 回归）。
	modelRes, err := cl1.PutModels(context.Background(), ModelsRequest{
		ModelProviders: []adapter.ModelProvider{{
			Type: "openai", Gateway: adapter.GatewayResponses, BaseURL: "https://api.openai.example/v1", APIKey: "sk-test",
			Models: []adapter.Model{{Slug: "new-model", Name: "New Model"}},
		}},
	})
	if err != nil || modelRes.RestartRequired {
		t.Fatalf("agent #1 PutModels(new-model) = (%+v, %v), want restart_required=false", modelRes, err)
	}
	sameCapsLive := initialCaps
	sameCapsLive.Revision = 11
	if liveRes, err := cl1.PutCapabilities(context.Background(), sameCapsLive); err != nil || liveRes.RestartRequired {
		t.Fatalf("agent #1 PutCapabilities after PutModels = (%+v, %v), want restart_required=false", liveRes, err)
	}
	if capAgent.plan.CodexProvider == nil || capAgent.plan.CodexProvider.Model != "new-model" {
		t.Fatalf("agent #1 capability sync after PutModels restored stale Codex model: got %+v, want new-model", capAgent.plan.CodexProvider)
	}
	if res, err := cl1.DrainFor(context.Background(), "cap:op_run_1:h1", "op_run_1"); err != nil || !res.Settled || !t3Draining.Load() {
		t.Fatalf("agent #1 DrainFor: res=%+v err=%v draining=%v", res, err, t3Draining.Load())
	}

	// 2) 停止 Agent #1，保留 og-init 与存活 T3，拉起内存全新的 Agent #2。
	stop1()
	cl2, stop2 := startAgent()
	defer stop2()

	// 2a) Agent #2 仍拒绝旧轮次 op_run_0 的排空（409）。
	if _, err := cl2.DrainFor(context.Background(), "cap:op_run_0:stale", "op_run_0"); !errors.Is(err, ErrStaleRunOp) {
		t.Fatalf("restarted agent #2 stale DrainFor err=%v, want ErrStaleRunOp", err)
	}
	// 2b) Agent #2 记得 h1 仍持有门闸：新增并释放 h2 绝不能提前解除 T3 排空。
	if _, err := cl2.DrainFor(context.Background(), "cap:op_run_1:h2", "op_run_1"); err != nil {
		t.Fatalf("restarted agent #2 h2 DrainFor: %v", err)
	}
	if err := cl2.UndrainFor(context.Background(), "cap:op_run_1:h2", "op_run_1"); err != nil {
		t.Fatalf("restarted agent #2 h2 UndrainFor: %v", err)
	}
	if !t3Draining.Load() || t3Deletes.Load() != 0 {
		t.Fatalf("releasing h2 on restarted agent must preserve h1 gate: draining=%v deletes=%d", t3Draining.Load(), t3Deletes.Load())
	}
	// 2c) 释放最后一个持有者 h1 时，Agent #2 必须把 DELETE 送达存活 T3 并打开排空门闸。
	if err := cl2.UndrainFor(context.Background(), "cap:op_run_1:h1", "op_run_1"); err != nil {
		t.Fatalf("restarted agent #2 h1 UndrainFor: %v", err)
	}
	if t3Draining.Load() || t3Deletes.Load() != 1 {
		t.Fatalf("restarted agent #2 must undrain live T3 once: draining=%v deletes=%d", t3Draining.Load(), t3Deletes.Load())
	}

	// 2d) Agent #2 必须从 og-init 内存基线恢复能力热同步判定（绝不返回 409 the runtime has not been configured yet）：
	// 未变更直连凭据与密钥 NO_PROXY 时 restart_required=false 且保留热更新后的 new-model CodexProvider；
	// 移除直连凭据时精确报告 restart_required=true（P2 回归）。
	sameCaps := initialCaps
	sameCaps.Revision = 12
	sameRes, err := cl2.PutCapabilities(context.Background(), sameCaps)
	if err != nil {
		t.Fatalf("restarted agent #2 PutCapabilities (unchanged) must succeed, got: %v", err)
	}
	if sameRes.RestartRequired {
		t.Fatalf("unchanged capabilities after runtime-agent restart must not require restart: %+v", sameRes)
	}
	if capAgent.plan.CodexProvider == nil || capAgent.plan.CodexProvider.Model != "new-model" {
		t.Fatalf("restarted agent #2 must preserve updated CodexProvider=new-model in synced plan, got %+v", capAgent.plan.CodexProvider)
	}
	removedCaps := Capabilities{Revision: 13}
	removedRes, err := cl2.PutCapabilities(context.Background(), removedCaps)
	if err != nil {
		t.Fatalf("restarted agent #2 PutCapabilities (removed secret) must succeed, got: %v", err)
	}
	if !removedRes.RestartRequired {
		t.Fatalf("removing direct MCP secret after runtime-agent restart must report restart_required=true: %+v", removedRes)
	}

	// 3) init.sock 不可达时必须返回可重试 502，绝不能伪造 204 确认释放。
	failAgent := drainAgent(&drainInit{running: true, failDrain: true}, t3)
	rec := httptest.NewRecorder()
	failAgent.undrainRuntime(rec, httptest.NewRequest(http.MethodDelete, "/v1/drain?holder=h1&run_op_id=op_run_1", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("init.sock failure on undrain must return 502, got %d", rec.Code)
	}
}

// TestOldControlPlaneBootGeneratesVerifiableBootDrainRunID 验证旧控制面（如 f9d5b303）省略 run_op_id 启动新版 Runtime 时，
// og-init 自动生成唯一 boot:* 轮次并通过 GET /v1/status 透出，使新版控制面能够核验排空并隔离跨重启旧请求（D-126 P1 回归）。
func TestOldControlPlaneBootGeneratesVerifiableBootDrainRunID(t *testing.T) {
	var t3Draining atomic.Bool
	var t3Posts, t3Deletes atomic.Int32
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			t3Posts.Add(1)
			t3Draining.Store(true)
			_, _ = io.WriteString(w, `{"draining":true,"settled":true}`)
		case http.MethodDelete:
			t3Deletes.Add(1)
			t3Draining.Store(false)
			_, _ = io.WriteString(w, `{"draining":false}`)
		}
	}))
	defer t3.Close()

	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	pc, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	initSrv := &oginit.Server{Runtime: &directRuntime{}, Agent: &drainTestCapAgent{}, Logger: quiet}
	a, err := New(Config{
		ForwardAddr: "127.0.0.1:0",
		ControlAddr: "127.0.0.1:0",
		RuntimeAddr: strings.TrimPrefix(t3.URL, "http://"),
		CA:          ca.Certificate(),
		Init:        directInit{server: initSrv},
		Logger:      quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.Serve(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	_, ctlAddr := a.Addrs()
	cl := &Client{
		Cert: pc,
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ctlAddr)
		},
	}

	// 1) 模拟 f9d5b303 旧控制面：PUT /v1/config 不带 RunOpID。
	if err := cl.PutConfig(context.Background(), ConfigRequest{}); err != nil {
		t.Fatalf("legacy PutConfig without RunOpID: %v", err)
	}
	st1, err := cl.Status(context.Background())
	if err != nil {
		t.Fatalf("Status after legacy PutConfig: %v", err)
	}
	if !strings.HasPrefix(st1.DrainRunID, oginit.BootRunPrefix) {
		t.Fatalf("expected boot:* DrainRunID from legacy PutConfig, got %q", st1.DrainRunID)
	}
	// 携带该 boot:* 围栏执行条件排空与释放必须成功（绝不返回 409）。
	if res, err := cl.DrainFor(context.Background(), "cap:"+st1.DrainRunID+":1", st1.DrainRunID); err != nil || !res.RuntimeRunning || !res.Settled || !t3Draining.Load() {
		t.Fatalf("DrainFor with boot:* DrainRunID failed: res=%+v err=%v draining=%v", res, err, t3Draining.Load())
	}
	if err := cl.UndrainFor(context.Background(), "cap:"+st1.DrainRunID+":1", st1.DrainRunID); err != nil || t3Draining.Load() || t3Deletes.Load() != 1 {
		t.Fatalf("UndrainFor with boot:* DrainRunID failed: err=%v draining=%v deletes=%d", err, t3Draining.Load(), t3Deletes.Load())
	}

	// 2) 再次以旧控制面重启（省略 RunOpID）：生成新的 boot:* 轮次，旧 boot:* 排空必须被 409 拒绝且不触碰新 T3。
	if err := cl.PutConfig(context.Background(), ConfigRequest{}); err != nil {
		t.Fatalf("second legacy PutConfig: %v", err)
	}
	st2, err := cl.Status(context.Background())
	if err != nil {
		t.Fatalf("Status after second legacy PutConfig: %v", err)
	}
	if !strings.HasPrefix(st2.DrainRunID, oginit.BootRunPrefix) || st2.DrainRunID == st1.DrainRunID {
		t.Fatalf("expected fresh boot:* DrainRunID on restart: first=%q second=%q", st1.DrainRunID, st2.DrainRunID)
	}
	beforeStalePosts := t3Posts.Load()
	if _, err := cl.DrainFor(context.Background(), "cap:"+st1.DrainRunID+":late", st1.DrainRunID); !errors.Is(err, ErrStaleRunOp) {
		t.Fatalf("stale boot:* DrainFor err=%v, want ErrStaleRunOp", err)
	}
	if t3Posts.Load() != beforeStalePosts || t3Draining.Load() {
		t.Fatalf("stale boot:* drain must not touch restarted T3: posts=%d->%d draining=%v", beforeStalePosts, t3Posts.Load(), t3Draining.Load())
	}

	// 3) 随机源不可用时，buildCapabilityBaseline 必须 fail closed 返回错误，绝不生成全零盐值。
	origBaseRand := baselineRandReader
	baselineRandReader = errRandReader{err: errors.New("no entropy")}
	t.Cleanup(func() { baselineRandReader = origBaseRand })
	if _, err := buildCapabilityBaseline(map[string]string{"K": "V"}, nil, nil, false, nil, nil, false); err == nil {
		t.Fatal("buildCapabilityBaseline must fail closed when entropy source fails")
	}
}

type errRandReader struct{ err error }

func (e errRandReader) Read([]byte) (int, error) { return 0, e.err }

func TestPutConfigRotatesRunOpIDAndClientMapsStaleDrain(t *testing.T) {
	var posts, deletes atomic.Int32
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			posts.Add(1)
			_, _ = io.WriteString(w, `{"draining":true,"settled":true}`)
		case http.MethodDelete:
			deletes.Add(1)
			_, _ = io.WriteString(w, `{"draining":false}`)
		}
	}))
	defer t3.Close()
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(Config{
		ForwardAddr: "127.0.0.1:0",
		ControlAddr: "127.0.0.1:0",
		RuntimeAddr: strings.TrimPrefix(t3.URL, "http://"),
		CA:          ca.Certificate(),
		Init:        &drainInit{},
		Logger:      quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	_, ctlAddr := a.Addrs()
	pc, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{
		Cert: pc,
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ctlAddr)
		},
	}
	// 通过 PUT /v1/config 下发 run_op_id=op_boot_2，随后携带旧 run_op_id=op_boot_1 的 DrainFor 必须收到 ErrStaleRunOp，且绝不触碰 T3。
	if err := client.PutConfig(context.Background(), ConfigRequest{RunOpID: "op_boot_2"}); err != nil {
		t.Fatalf("put config with run_op_id: %v", err)
	}
	if _, err := client.DrainFor(context.Background(), "cap:op_boot_1:old", "op_boot_1"); !errors.Is(err, ErrStaleRunOp) {
		t.Fatalf("stale DrainFor err = %v, want ErrStaleRunOp", err)
	}
	if posts.Load() != 0 {
		t.Fatalf("stale DrainFor must not contact T3: posts=%d", posts.Load())
	}
	// 匹配的 run_op_id 正常排空并可由匹配的 UndrainFor 释放。
	res, err := client.DrainFor(context.Background(), "cap:op_boot_2:cur", "op_boot_2")
	if err != nil || !res.Settled || posts.Load() != 1 {
		t.Fatalf("matching DrainFor = (%+v, %v) posts=%d, want settled=true posts=1", res, err, posts.Load())
	}
	if err := client.UndrainFor(context.Background(), "cap:op_boot_2:cur", "op_boot_2"); err != nil || deletes.Load() != 1 {
		t.Fatalf("matching UndrainFor: err=%v deletes=%d", err, deletes.Load())
	}
}

// TestDrainReverifyFailurePreservesExistingHolder 覆盖 v29 P1-2：
// A、B 均已成功取得同一轮次的排空权后，A 再次复核遇到 T3 返回 503 时绝不可通过回滚删除 A 先前已持有的门闸；
// 随后释放 B 时 T3 仍须保持排空（0 次 DELETE），直到 A 也释放才发出 1 次 DELETE。
func TestDrainReverifyFailurePreservesExistingHolder(t *testing.T) {
	var failPost atomic.Bool
	var deletes atomic.Int32
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			if failPost.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, `{"draining":true,"settled":true}`)
		case http.MethodDelete:
			deletes.Add(1)
			_, _ = io.WriteString(w, `{"draining":false}`)
		}
	}))
	defer t3.Close()

	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	pc, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	initSrv := &oginit.Server{Runtime: &directRuntime{}, Agent: &drainTestCapAgent{}, Logger: quiet}
	a, err := New(Config{
		ForwardAddr: "127.0.0.1:0",
		ControlAddr: "127.0.0.1:0",
		RuntimeAddr: strings.TrimPrefix(t3.URL, "http://"),
		CA:          ca.Certificate(),
		Init:        directInit{server: initSrv},
		Logger:      quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.Serve(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	_, ctlAddr := a.Addrs()
	cl := &Client{
		Cert: pc,
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ctlAddr)
		},
	}

	if err := cl.PutConfig(context.Background(), ConfigRequest{RunOpID: "op_hold_1"}); err != nil {
		t.Fatalf("PutConfig: %v", err)
	}
	// A 和 B 先后成功取得同一轮次的排空权。
	if _, err := cl.DrainFor(context.Background(), "holder-a", "op_hold_1"); err != nil {
		t.Fatalf("holder-a initial DrainFor: %v", err)
	}
	if _, err := cl.DrainFor(context.Background(), "holder-b", "op_hold_1"); err != nil {
		t.Fatalf("holder-b initial DrainFor: %v", err)
	}
	// A 复核时 T3 返回 503：必须报错但绝不可删除 A 先前已持有的记录。
	failPost.Store(true)
	if _, err := cl.DrainFor(context.Background(), "holder-a", "op_hold_1"); err == nil {
		t.Fatal("holder-a reverify under 503 must return error")
	}
	// 同时验证全新持有者 C 在 503 失败时仍会正确回滚（不会泄漏持有权）。
	if _, err := cl.DrainFor(context.Background(), "holder-c-fresh", "op_hold_1"); err == nil {
		t.Fatal("holder-c-fresh initial drain under 503 must return error")
	}
	failPost.Store(false)

	// 释放 B：A 仍持有门闸，绝不可向 T3 发出 DELETE。
	if err := cl.UndrainFor(context.Background(), "holder-b", "op_hold_1"); err != nil {
		t.Fatalf("holder-b UndrainFor: %v", err)
	}
	if got := deletes.Load(); got != 0 {
		t.Fatalf("releasing holder-b while holder-a still holds gate sent %d DELETEs to T3, want 0", got)
	}

	// 释放 A：由于 holder-c-fresh 已正确回滚，此时无其他持有者，应正好发出 1 次 DELETE。
	if err := cl.UndrainFor(context.Background(), "holder-a", "op_hold_1"); err != nil {
		t.Fatalf("holder-a UndrainFor: %v", err)
	}
	if got := deletes.Load(); got != 1 {
		t.Fatalf("releasing last holder-a sent %d DELETEs to T3, want 1", got)
	}
}
