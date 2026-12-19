package runtimeagent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

func setupHotReloadAgent(t *testing.T, managedPolicy bool) (*Agent, *hotReloadInit) {
	t.Helper()
	init := &hotReloadInit{managedPolicy: managedPolicy}
	a := newModelAgent(t, &init.fakeInit)
	a.cfg.Init = init
	start := ConfigRequest{
		Env:              map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "1"},
		ModelGatewayOnly: true,
		EntryModelEnv:    true,
		ModelProviders:   []adapter.ModelProvider{gatewayEntry(adapter.GatewayAnthropic, "claude-a")},
	}
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusOK {
		t.Fatalf("putConfig: %d %s", rec.Code, rec.Body)
	}
	return a, init
}

func TestPutModelsAndTrimPreserveMountedPkgEnv(t *testing.T) {
	a, init := setupHotReloadAgent(t, false)
	a.pkgEnv = map[string]string{"OPENGENT_AGENT_HOME_CLAUDE_CODE": "/opt/opengent/agents/claude-code/2.0.0"}
	a.runEnv["OPENGENT_AGENT_HOME_CLAUDE_CODE"] = "/opt/opengent/agents/claude-code/2.0.0"

	rec := callJSON(t, a.putModels, ModelsRequest{
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a", "claude-b"),
		},
	})
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("putModels with pkgEnv forced restart: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if init.last().Op != oginit.OpSyncModels {
		t.Fatalf("expected OpSyncModels, got %q", init.last().Op)
	}
}

func TestHotInstallFirstACPAgentWithManagedPolicyEnabled(t *testing.T) {
	a, init := setupHotReloadAgent(t, true)
	qwen := qwenAgent()

	rec := callJSON(t, a.putModels, ModelsRequest{
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a"),
			gatewayEntry(adapter.GatewayChat, "qwen3-coder"),
		},
		ACPAgentsSet: true,
		ACPAgents:    []adapter.ACPAgent{qwen},
	})
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("hot-enable first ACP with managedPolicy=true: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if init.acpInstalls != 1 {
		t.Fatalf("expected 1 OpInstallACP call, got %d", init.acpInstalls)
	}

	rec = callJSON(t, a.putModels, ModelsRequest{
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a"),
		},
		ACPAgentsSet: true,
		ACPAgents:    nil,
	})
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("hot-disable last ACP with managedPolicy=true: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPutModelsHotSyncsPiModelsFileWithoutRestart(t *testing.T) {
	init := &hotReloadInit{managedPolicy: true}
	a := newModelAgent(t, &init.fakeInit)
	a.cfg.Init = init
	policies := []adapter.DriverPolicy{
		{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
		{Driver: domain.ProviderDriverPi, Protocol: adapter.GatewayChat},
	}
	start := ConfigRequest{
		Env:                  map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "1"},
		ModelGatewayOnly:     true,
		EntryModelEnv:        true,
		DriverPolicyEnforced: true,
		DriverPolicies:       policies,
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a"),
			gatewayEntry(adapter.GatewayChat, "pi-model-0"),
		},
	}
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusOK {
		t.Fatalf("putConfig: %d %s", rec.Code, rec.Body)
	}
	rec := callJSON(t, a.putModels, ModelsRequest{
		DriverPolicyEnforced: true,
		DriverPolicies:       policies,
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a"),
			gatewayEntry(adapter.GatewayChat, "pi-model-1"),
		},
	})
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.RestartRequired {
		t.Fatalf("hot-sync Pi models forced restart: status=%d body=%s", rec.Code, rec.Body.String())
	}
	last := init.last()
	if last.Op != oginit.OpSyncModels {
		t.Fatalf("expected OpSyncModels, got %q", last.Op)
	}
	if err := oginit.ValidModelSettingsFiles(last.Files); err != nil {
		t.Fatalf("ValidModelSettingsFiles rejected hot-synced files: %v", err)
	}
	foundPi := false
	for _, f := range last.Files {
		if f.Path == domain.PiModelsFilePath && strings.Contains(f.Content, "pi-model-1") {
			foundPi = true
		}
	}
	if !foundPi {
		t.Fatalf("expected %s in OpSyncModels files, got %+v", domain.PiModelsFilePath, last.Files)
	}
}

func TestPutModelsRejectsStaleCodexCapabilitySync(t *testing.T) {
	a, init := setupHotReloadAgent(t, false)
	init.staleNextSyncCap = true
	prevProvider := a.provider
	rec := callJSON(t, a.putModels, ModelsRequest{
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a"),
			gatewayEntry(adapter.GatewayResponses, "gpt-5"),
		},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on stale codex capability sync, got %d body=%s", rec.Code, rec.Body.String())
	}
	if a.provider != prevProvider {
		t.Fatalf("a.provider must not advance when OpSyncCapabilities returned Stale=true")
	}
}

func TestDrainRollbackUndrainsT3AndDrainIfIdleRequiresHolder(t *testing.T) {
	var (
		mu       sync.Mutex
		undrains int
	)
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/opengent/drain":
			http.Error(w, "internal error", http.StatusInternalServerError)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/opengent/drain":
			mu.Lock()
			undrains++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer t3.Close()

	tracker := &oginit.DrainTracker{}
	_, _ = tracker.StartRun("op_1")
	init := stubInitFunc(func(_ context.Context, req oginit.Request) (*oginit.Response, error) {
		switch req.Op {
		case oginit.OpDrainState:
			resp := tracker.Handle(*req.Drain, true)
			return &resp, nil
		case oginit.OpIssueDrainSession:
			return &oginit.Response{OK: true, Token: "tok"}, nil
		default:
			return &oginit.Response{OK: true}, nil
		}
	})
	dr := &drainer{
		init:        init,
		runtimeAddr: strings.TrimPrefix(t3.URL, "http://"),
		client:      t3.Client(),
		timeout:     time.Second,
	}

	if _, err := dr.drain(t.Context(), "h1", "op_1"); err == nil {
		t.Fatal("expected drain error on HTTP 500")
	}
	mu.Lock()
	gotUndrains := undrains
	mu.Unlock()
	if gotUndrains != 1 {
		t.Fatalf("expected rollbackHolder to undrain T3 once, got %d", gotUndrains)
	}
	if dr.isDraining() {
		t.Fatal("drainer must clear local draining flag after rollback")
	}

	if _, err := dr.drainIfIdle(t.Context(), "", "op_1", nil, nil); err == nil {
		t.Fatal("drainIfIdle must reject empty holder")
	}
}

func TestActivityDetectsDetachedJobUnderOpenShellAndNilInitGuard(t *testing.T) {
	reader := &activityReader{}
	if _, err := reader.readerToken(t.Context(), false); err == nil {
		t.Fatal("expected error when r.init is nil")
	}

	root := t.TempDir()
	writeProc := func(pid int, comm string, state byte, ppid, ttyNr int) {
		dir := filepath.Join(root, jsonInt(pid))
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		stat := jsonInt(pid) + " (" + comm + ") " + string(state) + " " + jsonInt(ppid) + " " + jsonInt(pid) + " " + jsonInt(pid) + " " + jsonInt(ttyNr) + " 0 0 0 0 0 0 10 10 0 0 20 0 1 0 0 0 0"
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeProc(10, "t3", 'S', 1, 0)
	writeProc(20, "bash", 'S', 10, 34816)
	writeProc(30, "worker", 'R', 20, 0)

	r := &activityReader{procRoot: root, agentUID: -1}
	n, err := r.terminalProcesses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("expected CPU-active detached job under open shell to be counted (got %d, want 1)", n)
	}
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

type stubInitFunc func(ctx context.Context, req oginit.Request) (*oginit.Response, error)

func (f stubInitFunc) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	return f(ctx, req)
}
