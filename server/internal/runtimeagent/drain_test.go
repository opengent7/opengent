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
)

// drainInit 模拟 og-init 的状态查询与排空会话签发。
type drainInit struct {
	running bool
	tokens  atomic.Int32
}

func (d *drainInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	switch req.Op {
	case oginit.OpStartRuntime:
		d.running = true
		return &oginit.Response{OK: true}, nil
	case oginit.OpStatus:
		return &oginit.Response{OK: true, Status: &oginit.Status{RuntimeRunning: d.running}}, nil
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
	a := drainAgent(&drainInit{running: true}, t3)

	// 1) 未配置 run_op_id 前，携带具体 run_op_id 的排空请求必须被原子拒绝（409），绝不触碰 T3。
	staleBeforeConfig := httptest.NewRecorder()
	a.drainRuntime(staleBeforeConfig, httptest.NewRequest(http.MethodPost, "/v1/drain?holder=h1&run_op_id=op_r1", nil))
	if staleBeforeConfig.Code != http.StatusConflict || posts.Load() != 0 {
		t.Fatalf("drain before config with run_op_id must return 409 without calling T3: code=%d posts=%d", staleBeforeConfig.Code, posts.Load())
	}

	// 2) 进入轮次 op_r1 后，匹配 run_op_id 的排空成功；切到 op_r2 后，旧轮次 op_r1 的排空被拒绝（409），新轮次不受影响。
	a.drain.setRunOpID("op_r1")
	okR1 := httptest.NewRecorder()
	a.drainRuntime(okR1, httptest.NewRequest(http.MethodPost, "/v1/drain?holder=h1&run_op_id=op_r1", nil))
	if okR1.Code != http.StatusOK || posts.Load() != 1 {
		t.Fatalf("matching run_op_id drain failed: code=%d posts=%d", okR1.Code, posts.Load())
	}

	a.drain.setRunOpID("op_r2")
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
