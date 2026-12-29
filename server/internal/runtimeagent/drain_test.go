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
		a.SetIdentity(testActiveIdentity(t, idDir))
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
	if _, err := cl1.PutConfigWithResult(context.Background(), ConfigRequest{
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
	rawBaseResp, err := sharedInit.Do(context.Background(), oginit.Request{Op: oginit.OpCapabilityBaseline})
	if err != nil || rawBaseResp == nil || !rawBaseResp.OK || len(rawBaseResp.CapabilityBaseline) == 0 {
		t.Fatalf("OpCapabilityBaseline failed: resp=%+v err=%v", rawBaseResp, err)
	}
	if strings.Contains(string(rawBaseResp.CapabilityBaseline), secretNoProxy) || strings.Contains(string(rawBaseResp.CapabilityBaseline), "secret-v1") {
		t.Fatalf("OpCapabilityBaseline leaked plaintext secret into init.sock response: %s", string(rawBaseResp.CapabilityBaseline))
	}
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

	stop1()
	cl2, stop2 := startAgent()
	defer stop2()

	if _, err := cl2.DrainFor(context.Background(), "cap:op_run_0:stale", "op_run_0"); !errors.Is(err, ErrStaleRunOp) {
		t.Fatalf("restarted agent #2 stale DrainFor err=%v, want ErrStaleRunOp", err)
	}
	if _, err := cl2.DrainFor(context.Background(), "cap:op_run_1:h2", "op_run_1"); err != nil {
		t.Fatalf("restarted agent #2 h2 DrainFor: %v", err)
	}
	if err := cl2.UndrainFor(context.Background(), "cap:op_run_1:h2", "op_run_1"); err != nil {
		t.Fatalf("restarted agent #2 h2 UndrainFor: %v", err)
	}
	if !t3Draining.Load() || t3Deletes.Load() != 0 {
		t.Fatalf("releasing h2 on restarted agent must preserve h1 gate: draining=%v deletes=%d", t3Draining.Load(), t3Deletes.Load())
	}
	if err := cl2.UndrainFor(context.Background(), "cap:op_run_1:h1", "op_run_1"); err != nil {
		t.Fatalf("restarted agent #2 h1 UndrainFor: %v", err)
	}
	if t3Draining.Load() || t3Deletes.Load() != 1 {
		t.Fatalf("restarted agent #2 must undrain live T3 once: draining=%v deletes=%d", t3Draining.Load(), t3Deletes.Load())
	}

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

	failAgent := drainAgent(&drainInit{running: true, failDrain: true}, t3)
	rec := httptest.NewRecorder()
	failAgent.undrainRuntime(rec, httptest.NewRequest(http.MethodDelete, "/v1/drain?holder=h1&run_op_id=op_run_1", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("init.sock failure on undrain must return 502, got %d", rec.Code)
	}
}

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

	if _, err := cl.PutConfigWithResult(context.Background(), ConfigRequest{}); err != nil {
		t.Fatalf("legacy PutConfig without RunOpID: %v", err)
	}
	st1, err := cl.Status(context.Background())
	if err != nil {
		t.Fatalf("Status after legacy PutConfig: %v", err)
	}
	if !strings.HasPrefix(st1.DrainRunID, oginit.BootRunPrefix) {
		t.Fatalf("expected boot:* DrainRunID from legacy PutConfig, got %q", st1.DrainRunID)
	}
	if res, err := cl.DrainFor(context.Background(), "cap:"+st1.DrainRunID+":1", st1.DrainRunID); err != nil || !res.RuntimeRunning || !res.Settled || !t3Draining.Load() {
		t.Fatalf("DrainFor with boot:* DrainRunID failed: res=%+v err=%v draining=%v", res, err, t3Draining.Load())
	}
	if err := cl.UndrainFor(context.Background(), "cap:"+st1.DrainRunID+":1", st1.DrainRunID); err != nil || t3Draining.Load() || t3Deletes.Load() != 1 {
		t.Fatalf("UndrainFor with boot:* DrainRunID failed: err=%v draining=%v deletes=%d", err, t3Draining.Load(), t3Deletes.Load())
	}

	if _, err := cl.PutConfigWithResult(context.Background(), ConfigRequest{}); err != nil {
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

	origBaseRand := baselineRandReader
	baselineRandReader = errRandReader{err: errors.New("no entropy")}
	t.Cleanup(func() { baselineRandReader = origBaseRand })
	if _, err := buildCapabilityBaseline(map[string]string{"K": "V"}, nil, nil, false, nil, nil, nil, false); err == nil {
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
	if _, err := client.PutConfigWithResult(context.Background(), ConfigRequest{RunOpID: "op_boot_2"}); err != nil {
		t.Fatalf("put config with run_op_id: %v", err)
	}
	if _, err := client.DrainFor(context.Background(), "cap:op_boot_1:old", "op_boot_1"); !errors.Is(err, ErrStaleRunOp) {
		t.Fatalf("stale DrainFor err = %v, want ErrStaleRunOp", err)
	}
	if posts.Load() != 0 {
		t.Fatalf("stale DrainFor must not contact T3: posts=%d", posts.Load())
	}
	res, err := client.DrainFor(context.Background(), "cap:op_boot_2:cur", "op_boot_2")
	if err != nil || !res.Settled || posts.Load() != 1 {
		t.Fatalf("matching DrainFor = (%+v, %v) posts=%d, want settled=true posts=1", res, err, posts.Load())
	}
	if err := client.UndrainFor(context.Background(), "cap:op_boot_2:cur", "op_boot_2"); err != nil || deletes.Load() != 1 {
		t.Fatalf("matching UndrainFor: err=%v deletes=%d", err, deletes.Load())
	}
}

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

	if _, err := cl.PutConfigWithResult(context.Background(), ConfigRequest{RunOpID: "op_hold_1"}); err != nil {
		t.Fatalf("PutConfig: %v", err)
	}
	if _, err := cl.DrainFor(context.Background(), "holder-a", "op_hold_1"); err != nil {
		t.Fatalf("holder-a initial DrainFor: %v", err)
	}
	if _, err := cl.DrainFor(context.Background(), "holder-b", "op_hold_1"); err != nil {
		t.Fatalf("holder-b initial DrainFor: %v", err)
	}
	failPost.Store(true)
	if _, err := cl.DrainFor(context.Background(), "holder-a", "op_hold_1"); err == nil {
		t.Fatal("holder-a reverify under 503 must return error")
	}
	if _, err := cl.DrainFor(context.Background(), "holder-c-fresh", "op_hold_1"); err == nil {
		t.Fatal("holder-c-fresh initial drain under 503 must return error")
	}
	failPost.Store(false)

	if err := cl.UndrainFor(context.Background(), "holder-b", "op_hold_1"); err != nil {
		t.Fatalf("holder-b UndrainFor: %v", err)
	}
	if got := deletes.Load(); got != 0 {
		t.Fatalf("releasing holder-b while holder-a still holds gate sent %d DELETEs to T3, want 0", got)
	}

	if err := cl.UndrainFor(context.Background(), "holder-a", "op_hold_1"); err != nil {
		t.Fatalf("holder-a UndrainFor: %v", err)
	}
	if got := deletes.Load(); got != 1 {
		t.Fatalf("releasing last holder-a sent %d DELETEs to T3, want 1", got)
	}
}
