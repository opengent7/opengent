package runtimeagent

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

func TestExpandD129PersonalLoginDriversIsolationAndManagedPolicy(t *testing.T) {
	// 1. Untrusted env and member secrets cannot spoof OPENGENT_PERSONAL_LOGIN_DRIVERS.
	ex, err := Expand(ConfigRequest{
		Env: map[string]string{
			domain.EnvPersonalLoginDrivers: "claudeAgent,codex",
			"NORMAL_VAR":                   "ok",
		},
		Secrets: []Secret{
			{FileName: "spoof", EnvName: domain.EnvPersonalLoginDrivers, Value: "antigravity"},
		},
		ManagedPolicy: true,
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if _, exists := ex.Env[domain.EnvPersonalLoginDrivers]; exists {
		t.Fatalf("OPENGENT_PERSONAL_LOGIN_DRIVERS must never be spoofable via Env or Secrets, got %q", ex.Env[domain.EnvPersonalLoginDrivers])
	}
	if ex.Env["NORMAL_VAR"] != "ok" {
		t.Fatalf("expected NORMAL_VAR=ok, got %q", ex.Env["NORMAL_VAR"])
	}
	if !slices.ContainsFunc(ex.Warnings, func(w string) bool { return strings.Contains(w, domain.EnvPersonalLoginDrivers) }) {
		t.Fatalf("expected warning about blocked secret for %s, got %v", domain.EnvPersonalLoginDrivers, ex.Warnings)
	}

	// 2. Leniently drops unknown future drivers & acpRegistry without failing boot (D-131 H2).
	exLenient, err := Expand(ConfigRequest{
		PersonalLoginDrivers: []string{"futureDriver2027", domain.ProviderDriverACPRegistry, domain.ProviderDriverAntigravity},
	})
	if err != nil {
		t.Fatalf("Expand should ignore unknown future drivers leniently: %v", err)
	}
	if !slices.Equal(exLenient.PersonalLoginDrivers, []string{domain.ProviderDriverAntigravity}) {
		t.Fatalf("lenient PersonalLoginDrivers = %v, want [antigravity]", exLenient.PersonalLoginDrivers)
	}
	if exLenient.Env[domain.EnvPersonalLoginDrivers] != domain.ProviderDriverAntigravity {
		t.Fatalf("lenient env = %q, want antigravity", exLenient.Env[domain.EnvPersonalLoginDrivers])
	}

	// 3. Valid PersonalLoginDrivers enables antigravity alongside gateway claudeAgent,
	// injects OPENGENT_PERSONAL_LOGIN_DRIVERS, and pins binaryPath in ManagedPolicy.
	ex2, err := Expand(ConfigRequest{
		ModelGatewayOnly:     true,
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
		},
		ModelProviders: []adapter.ModelProvider{
			{Gateway: adapter.GatewayAnthropic, Type: "anthropic", BaseURL: "http://127.0.0.1:7447/m/anthropic", APIKey: "og-ph-test", Models: []adapter.Model{{Slug: "claude-sonnet"}}},
		},
		PersonalLoginDrivers: []string{domain.ProviderDriverAntigravity},
		ManagedPolicy:        true,
	})
	if err != nil {
		t.Fatalf("Expand with D-129 antigravity: %v", err)
	}
	if got := ex2.Env[domain.EnvPersonalLoginDrivers]; got != domain.ProviderDriverAntigravity {
		t.Fatalf("%s = %q, want %q", domain.EnvPersonalLoginDrivers, got, domain.ProviderDriverAntigravity)
	}
	if !slices.Equal(ex2.PersonalLoginDrivers, []string{domain.ProviderDriverAntigravity}) {
		t.Fatalf("PersonalLoginDrivers = %v", ex2.PersonalLoginDrivers)
	}

	settings, _ := splitSettingsFile(ex2.Files)
	if settings == nil {
		t.Fatal("expected settings.json in Expanded.Files")
	}
	var parsedSettings struct {
		ProviderInstances map[string]map[string]any `json:"providerInstances"`
	}
	if err := json.Unmarshal([]byte(settings.Content), &parsedSettings); err != nil {
		t.Fatalf("parse settings.json: %v", err)
	}
	if _, ok := parsedSettings.ProviderInstances[domain.ProviderDriverAntigravity]; !ok {
		t.Fatalf("expected antigravity entry in providerInstances, got %v", parsedSettings.ProviderInstances)
	}
	if _, ok := parsedSettings.ProviderInstances[domain.ProviderDriverClaudeAgent]; !ok {
		t.Fatalf("expected claudeAgent entry in providerInstances")
	}

	var doc domain.ManagedPolicyDocument
	if err := json.Unmarshal(ex2.ManagedPolicy, &doc); err != nil {
		t.Fatalf("parse managed policy: %v", err)
	}
	if err := domain.ValidateManagedPolicyDocument(doc); err != nil {
		t.Fatalf("ValidateManagedPolicyDocument: %v", err)
	}
	allowed := doc.Limits.Providers.AllowedDrivers
	if !slices.Contains(allowed, domain.ProviderDriverClaudeAgent) || !slices.Contains(allowed, domain.ProviderDriverAntigravity) {
		t.Fatalf("allowedDrivers = %v, want claudeAgent and antigravity", allowed)
	}
	agyInst, ok := doc.Limits.Providers.Instances[domain.ProviderDriverAntigravity]
	if !ok {
		t.Fatalf("expected locked ManagedPolicy instance for antigravity")
	}
	if !agyInst.Locked || agyInst.BinaryPath != "/opt/opengent/bin/agy" {
		t.Fatalf("antigravity binaryPath must remain pinned: %+v", agyInst)
	}
	if !slices.Contains(agyInst.Environment, domain.ManagedProviderEnvVar{Name: domain.EnvPersonalLoginDrivers, Value: domain.ProviderDriverAntigravity}) {
		t.Fatalf("expected OPENGENT_PERSONAL_LOGIN_DRIVERS pinned in ManagedPolicy env, got %+v", agyInst.Environment)
	}
}

func TestPutModelsPersonalLoginTightenTriggersOpSyncAndSecurityRestart(t *testing.T) {
	init := &fakeInit{}
	a := newModelAgent(t, init)

	start := ConfigRequest{
		Env:                  map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "1"},
		ModelGatewayOnly:     true,
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
		},
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "claude-a"),
		},
		PersonalLoginDrivers: []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverAntigravity},
	}
	if rec := callJSON(t, a.putConfig, start); rec.Code != http.StatusNoContent {
		t.Fatalf("putConfig: %d %s", rec.Code, rec.Body)
	}

	// Expanding personal login allowlist reports RestartRequired=true, SecurityRestartRequired=false, and does NOT call OpSyncPersonalLogin.
	beforeExpand := init.count()
	recExpand := callJSON(t, a.putModels, ModelsRequest{
		ModelProviders:         []adapter.ModelProvider{gatewayEntry(adapter.GatewayAnthropic, "claude-a")},
		DriverPolicyEnforced:   true,
		DriverPolicies:         start.DriverPolicies,
		PersonalLoginPolicySet: true,
		PersonalLoginDrivers:   []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverAntigravity, domain.ProviderDriverCodex},
	})
	var resExpand SyncResult
	if err := json.Unmarshal(recExpand.Body.Bytes(), &resExpand); err != nil || recExpand.Code != http.StatusOK {
		t.Fatalf("putModels expand: %d %s", recExpand.Code, recExpand.Body)
	}
	if !resExpand.RestartRequired || resExpand.SecurityRestartRequired {
		t.Fatalf("expand result = %+v, want RestartRequired=true SecurityRestartRequired=false", resExpand)
	}
	if init.count() != beforeExpand {
		t.Fatalf("expand must not invoke OpSyncPersonalLogin, got %d new init calls", init.count()-beforeExpand)
	}

	// Shrinking personal login allowlist (removing claudeAgent) MUST immediately call OpSyncPersonalLogin and set SecurityRestartRequired=true (D-131 B1).
	beforeTighten := init.count()
	recTighten := callJSON(t, a.putModels, ModelsRequest{
		ModelProviders:         []adapter.ModelProvider{gatewayEntry(adapter.GatewayAnthropic, "claude-a")},
		DriverPolicyEnforced:   true,
		DriverPolicies:         start.DriverPolicies,
		PersonalLoginPolicySet: true,
		PersonalLoginDrivers:   []string{domain.ProviderDriverAntigravity},
	})
	var resTighten SyncResult
	if err := json.Unmarshal(recTighten.Body.Bytes(), &resTighten); err != nil || recTighten.Code != http.StatusOK {
		t.Fatalf("putModels tighten: %d %s", recTighten.Code, recTighten.Body)
	}
	if !resTighten.RestartRequired || !resTighten.SecurityRestartRequired {
		t.Fatalf("tighten result = %+v, want RestartRequired=true SecurityRestartRequired=true", resTighten)
	}
	if init.count() != beforeTighten+1 {
		t.Fatalf("expected 1 OpSyncPersonalLogin call, got %d", init.count()-beforeTighten)
	}
	lastReq := init.last()
	if lastReq.Op != oginit.OpSyncPersonalLogin || !slices.Equal(lastReq.PersonalLoginDrivers, []string{domain.ProviderDriverAntigravity}) {
		t.Fatalf("unexpected og-init tighten request: %+v", lastReq)
	}
}
