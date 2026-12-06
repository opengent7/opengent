package runtimeagent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

// drainInit 模拟 og-init 的状态查询与排空会话签发。
type drainInit struct {
	running bool
	tokens  atomic.Int32
}

func (d *drainInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	switch req.Op {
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
