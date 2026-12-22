package runtimeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

type recordingInit struct {
	status     oginit.Status
	statusErr  error
	cliResults []oginit.ACPInstallResult
	requests   []oginit.Request
}

func (r *recordingInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	r.requests = append(r.requests, req)
	if req.Op == oginit.OpStatus {
		if r.statusErr != nil {
			return nil, r.statusErr
		}
		st := r.status
		return &oginit.Response{OK: true, Status: &st}, nil
	}
	if req.Op == oginit.OpInstallCLI {
		return &oginit.Response{OK: true, CLI: r.cliResults}, nil
	}
	return &oginit.Response{OK: true}, nil
}

func TestExpandManagedPolicyOmitsSecretsAndRespectsDrivers(t *testing.T) {
	ex, err := Expand(ConfigRequest{
		ManagedPolicy:        true,
		ModelGatewayOnly:     true,
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
			{Driver: domain.ProviderDriverOpenCode, Protocol: adapter.GatewayAnthropic},
		},
		ModelProviders: []adapter.ModelProvider{
			{
				Gateway: adapter.GatewayAnthropic,
				Type:    "anthropic",
				BaseURL: "http://127.0.0.1:7447/m/anthropic",
				APIKey:  "og-ph-secret-placeholder-never-in-policy",
				Models:  []adapter.Model{{Slug: "claude-opus-5", Name: "Claude Opus 5"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if len(ex.ManagedPolicy) == 0 {
		t.Fatal("expected ManagedPolicy JSON")
	}
	if strings.Contains(string(ex.ManagedPolicy), "og-ph-secret") {
		t.Fatalf("ManagedPolicy leaked placeholder secret: %s", ex.ManagedPolicy)
	}
	if err := domain.ValidateManagedPolicyJSON(ex.ManagedPolicy); err != nil {
		t.Fatalf("ValidateManagedPolicyJSON: %v\n%s", err, ex.ManagedPolicy)
	}
	var doc domain.ManagedPolicyDocument
	if err := json.Unmarshal(ex.ManagedPolicy, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Limits == nil || doc.Limits.Providers == nil {
		t.Fatalf("missing limits.providers: %+v", doc)
	}
	wantDrivers := []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverOpenCode}
	if len(doc.Limits.Providers.AllowedDrivers) != len(wantDrivers) ||
		doc.Limits.Providers.AllowedDrivers[0] != wantDrivers[0] ||
		doc.Limits.Providers.AllowedDrivers[1] != wantDrivers[1] {
		t.Fatalf("allowedDrivers = %v, want %v", doc.Limits.Providers.AllowedDrivers, wantDrivers)
	}
	if _, ok := doc.Limits.Providers.Instances[domain.ProviderDriverCodex]; ok {
		t.Fatal("disabled codex must not be in limits.providers.instances")
	}
	if doc.Limits.Providers.Instances[domain.ProviderDriverOpenCode].BinaryPath != "/opt/opengent/bin/opencode" {
		t.Fatalf("unexpected opencode pin: %+v", doc.Limits.Providers.Instances[domain.ProviderDriverOpenCode])
	}

	exOff, err := Expand(ConfigRequest{
		ManagedPolicy: false,
		ModelProviders: []adapter.ModelProvider{
			{Gateway: adapter.GatewayAnthropic, Type: "anthropic", BaseURL: "http://127.0.0.1:7447/m/anthropic", APIKey: "og-ph-1", Models: []adapter.Model{{Slug: "m1"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(exOff.ManagedPolicy) != 0 {
		t.Fatalf("expected empty ManagedPolicy when disabled, got %s", exOff.ManagedPolicy)
	}
}

func TestPutConfigAndPutModelsManagedPolicyRestartDetection(t *testing.T) {
	init := &recordingInit{status: oginit.Status{RuntimeRunning: true, ManagedPolicy: true}}
	a := &Agent{cfg: Config{
		Init:               init,
		Logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		CredentialEndpoint: "credentials.test:443",
	}}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	a.mdl = lis
	a.SetIdentity(testActiveIdentity(t, t.TempDir()))

	rec := httptest.NewRecorder()
	a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	var st StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.ManagedPolicy {
		t.Fatalf("expected StatusResponse.ManagedPolicy=true, got %+v", st)
	}

	cfgReq := ConfigRequest{
		ModelGatewayOnly:     true,
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
		},
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "m1"),
		},
	}
	body, _ := json.Marshal(cfgReq)
	rec = httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
	if rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("putConfig status = %d: %s", rec.Code, rec.Body.String())
	}
	var startReq *oginit.Request
	for i := range init.requests {
		if init.requests[i].Op == oginit.OpStartRuntime {
			startReq = &init.requests[i]
		}
	}
	if startReq == nil || len(startReq.ManagedPolicy) == 0 {
		t.Fatalf("expected OpStartRuntime with ManagedPolicy, got %+v", init.requests)
	}
	if strings.Contains(string(startReq.ManagedPolicy), "og-ph-") {
		t.Fatalf("ManagedPolicy must never contain placeholder credentials: %s", startReq.ManagedPolicy)
	}

	modelsSame := ModelsRequest{
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
		},
		ModelProviders: []adapter.ModelProvider{
			gatewayEntry(adapter.GatewayAnthropic, "m1", "m2"),
		},
	}
	body, _ = json.Marshal(modelsSame)
	rec = httptest.NewRecorder()
	a.putModels(rec, httptest.NewRequest(http.MethodPut, "/v1/models", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("putModels same driver status = %d: %s", rec.Code, rec.Body.String())
	}
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.RestartRequired {
		t.Fatalf("adding model on same driver must not require restart: %+v", res)
	}

	modelsDisabled := ModelsRequest{
		ApplyRemovals:        true,
		DriverPolicyEnforced: true,
		DriverPolicies:       []adapter.DriverPolicy{},
		ModelProviders:       []adapter.ModelProvider{},
	}
	body, _ = json.Marshal(modelsDisabled)
	rec = httptest.NewRecorder()
	a.putModels(rec, httptest.NewRequest(http.MethodPut, "/v1/models", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("putModels disable status = %d: %s", rec.Code, rec.Body.String())
	}
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.RestartRequired || !res.ModelsTrimmed {
		t.Fatalf("disabling driver must trigger restart_required and models_trimmed, got %+v", res)
	}
}

func TestPutConfigManagedPolicyFailClosedOnStatusErrorOrManifestMismatch(t *testing.T) {
	errInit := &recordingInit{statusErr: context.DeadlineExceeded}
	a := &Agent{cfg: Config{Init: errInit, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	rec := httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("transient OpStatus failure status = %d, want 503 (%s)", rec.Code, rec.Body.String())
	}
	for _, r := range errInit.requests {
		if r.Op == oginit.OpStartRuntime {
			t.Fatal("OpStartRuntime must not be called when OpStatus fails")
		}
	}

	mismatchInit := &recordingInit{status: oginit.Status{ManagedPolicy: false}}
	a2 := &Agent{
		cfg:      Config{Init: mismatchInit, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		manifest: &domain.RuntimeManifest{Schema: 1, Version: "v1", T3Version: "0.1.15", Features: []string{domain.RuntimeFeatureManagedPolicy}},
	}
	rec = httptest.NewRecorder()
	a2.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("manifest mismatch status = %d, want 503 (%s)", rec.Code, rec.Body.String())
	}
	for _, r := range mismatchInit.requests {
		if r.Op == oginit.OpStartRuntime {
			t.Fatal("OpStartRuntime must not be called when manifest declares managed_policy but og-init disagrees")
		}
	}
}

func TestExpandAndPutConfigIntersectWithInstalledCLIs(t *testing.T) {
	req := ConfigRequest{
		ManagedPolicy:        true,
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
			{Driver: domain.ProviderDriverCodex, Protocol: adapter.GatewayResponses},
		},
		PersonalLoginDrivers: []string{domain.ProviderDriverAntigravity, domain.ProviderDriverCodex},
		ModelProviders: []adapter.ModelProvider{
			{Type: "anthropic", Gateway: adapter.GatewayAnthropic, BaseURL: "http://127.0.0.1:7447/m/anthropic", APIKey: "tok", Models: []adapter.Model{{Slug: "claude-sonnet-4", Name: "Claude Sonnet 4"}}},
			{Type: "openai", Gateway: adapter.GatewayResponses, BaseURL: "http://127.0.0.1:7447/m/responses", APIKey: "tok", Models: []adapter.Model{{Slug: "gpt-5", Name: "GPT-5"}}},
		},
		InstalledCLIs: map[string]bool{"codex": true},
	}
	ex, err := Expand(req)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	var doc domain.ManagedPolicyDocument
	if err := json.Unmarshal(ex.ManagedPolicy, &doc); err != nil {
		t.Fatalf("unmarshal policy: %v", err)
	}
	if doc.Limits == nil || doc.Limits.Providers == nil {
		t.Fatalf("expected Providers in ManagedPolicy, got %s", ex.ManagedPolicy)
	}
	if len(doc.Limits.Providers.AllowedDrivers) != 1 || doc.Limits.Providers.AllowedDrivers[0] != domain.ProviderDriverCodex {
		t.Fatalf("AllowedDrivers = %v, want [codex]", doc.Limits.Providers.AllowedDrivers)
	}
	if _, hasClaude := doc.Limits.Providers.Instances[domain.ProviderDriverClaudeAgent]; hasClaude {
		t.Fatalf("uninstalled claudeAgent must not be pinned in ManagedPolicy instances: %s", ex.ManagedPolicy)
	}
	if len(ex.Warnings) < 2 {
		t.Fatalf("expected missing-CLI warnings for claudeAgent and antigravity, got %v", ex.Warnings)
	}

	req.InstalledCLIs = map[string]bool{}
	exBase, err := Expand(req)
	if err != nil {
		t.Fatalf("Expand(base): %v", err)
	}
	var baseDoc domain.ManagedPolicyDocument
	if err := json.Unmarshal(exBase.ManagedPolicy, &baseDoc); err != nil {
		t.Fatalf("unmarshal base policy: %v", err)
	}
	if baseDoc.Limits == nil || baseDoc.Limits.Providers == nil {
		t.Fatalf("0-CLI base with enabled tenant drivers must keep Limits.Providers fail-closed, got %s", exBase.ManagedPolicy)
	}
	wantFallback := []string{domain.ProviderDriverAntigravity, domain.ProviderDriverClaudeAgent, domain.ProviderDriverCodex}
	if !slices.Equal(baseDoc.Limits.Providers.AllowedDrivers, wantFallback) {
		t.Fatalf("fallback AllowedDrivers = %v, want %v", baseDoc.Limits.Providers.AllowedDrivers, wantFallback)
	}

	realBinDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(realBinDir, "claude"), []byte("#!/bin/sh\necho 2.1.300\n"), 0o755); err != nil { //nolint:gosec // 测试用临时可执行文件
		t.Fatal(err)
	}
	init := &recordingInit{
		status: oginit.Status{ManagedPolicy: true},
		cliResults: []oginit.ACPInstallResult{
			{Key: "codex", Version: "0.163.0", OK: true},
		},
	}
	a := &Agent{
		cfg: Config{
			Init:               init,
			Logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
			CredentialEndpoint: "credentials.test:443",
			RealBinDir:         realBinDir,
		},
		manifest: &domain.RuntimeManifest{Schema: 1, Version: "v0.2.0", T3Version: "0.1.15", Features: []string{domain.RuntimeFeatureManagedPolicy}, CLIs: map[string]string{}},
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	a.mdl = lis
	a.SetIdentity(testActiveIdentity(t, t.TempDir()))
	body, _ := json.Marshal(ConfigRequest{
		DriverPolicyEnforced: true,
		DriverPolicies: []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
			{Driver: domain.ProviderDriverCodex, Protocol: adapter.GatewayResponses},
			{Driver: domain.ProviderDriverOpenCode, Protocol: adapter.GatewayAnthropic},
		},
		ModelProviders: []adapter.ModelProvider{
			{Type: "anthropic", Gateway: adapter.GatewayAnthropic, BaseURL: "http://127.0.0.1:7447/m/anthropic", APIKey: "tok", Models: []adapter.Model{{Slug: "claude-sonnet-4", Name: "Claude Sonnet 4"}}},
			{Type: "openai", Gateway: adapter.GatewayResponses, BaseURL: "http://127.0.0.1:7447/m/responses", APIKey: "tok", Models: []adapter.Model{{Slug: "gpt-5", Name: "GPT-5"}}},
		},
		CLIOverrides: []adapter.CLIOverride{{
			Driver: domain.ProviderDriverCodex, Key: "codex", Version: "0.163.0", Bin: "codex",
			Package: adapter.ACPPackage{
				Binary: map[string]adapter.ACPBinaryArtifact{
					binaryPlatform(): {URL: "https://example.com/codex.tgz", SHA256: strings.Repeat("a", 64), Command: "bin/codex"},
				},
			},
		}},
	})
	rec := httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
	if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("putConfig status = %d: %s", rec.Code, rec.Body.String())
	}
	var startPolicy domain.ManagedPolicyDocument
	for _, r := range init.requests {
		if r.Op == oginit.OpStartRuntime {
			if err := json.Unmarshal(r.ManagedPolicy, &startPolicy); err != nil {
				t.Fatalf("unmarshal start policy: %v", err)
			}
		}
	}
	wantCombined := []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverCodex}
	if startPolicy.Limits == nil || startPolicy.Limits.Providers == nil || !slices.Equal(startPolicy.Limits.Providers.AllowedDrivers, wantCombined) {
		t.Fatalf("putConfig with tenant-installed claude + Channel C codex should enable %v (excluding opencode), got %+v", wantCombined, startPolicy.Limits)
	}
}

func TestExpandTenantT3PolicyAndStatusTelemetryForwarding(t *testing.T) {
	eff := domain.EffectiveT3Policy{
		Organization:           "Acme Corp",
		SupportURL:             "https://help.acme.example/t3",
		MaxRuntimeMode:         domain.T3RuntimeModeAuto,
		Clients:                []string{domain.T3PolicyClientDesktop, domain.T3PolicyClientRemote},
		WebhookTasks:           false,
		PreviewTunnel:          true,
		WorktreeLayoutCommands: false,
		LinkedEnvironments:     false,
		ManagedSettings: map[string]domain.T3ManagedSettingRule{
			"defaultRuntimeMode":     {Value: domain.T3RuntimeModeAuto, Locked: true},
			"workflowsEnabled":       {Value: false, Locked: true},
			"pullRequestMergeMethod": {Value: "squash", Locked: false},
		},
	}
	rawPol, err := json.Marshal(eff)
	if err != nil {
		t.Fatal(err)
	}

	ex, err := Expand(ConfigRequest{
		ManagedPolicy:  true,
		TenantT3Policy: rawPol,
		Capabilities: &Capabilities{
			ManagedOnly: false,
			MCP: []MCPPayload{
				{
					ID: "mcp_gh", Name: "github", Kind: "remote",
					URL: "http://127.0.0.1:7447/mcp/mcp_gh", Transport: "streamable_http", GatewayProxy: true,
					Headers: []MCPValue{{Name: "Authorization", Value: "Bearer og-ph-secret-never-leak", Secret: true}},
				},
				{
					ID: "mcp_db", Name: "db", Kind: "stdio", Command: "npx", Args: []string{"-y", "@acme/db@1.0.0"},
					Env: []MCPValue{
						{Name: "DB_TOKEN", Value: "super-secret-db-token", Secret: true},
						{Name: "DB_MODE", Value: "ro"},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if strings.Contains(string(ex.ManagedPolicy), "og-ph-secret") || strings.Contains(string(ex.ManagedPolicy), "super-secret-db-token") {
		t.Fatalf("ManagedPolicy leaked secret value: %s", ex.ManagedPolicy)
	}
	if err := domain.ValidateManagedPolicyJSON(ex.ManagedPolicy); err != nil {
		t.Fatalf("ValidateManagedPolicyJSON: %v", err)
	}
	var doc domain.ManagedPolicyDocument
	if err := json.Unmarshal(ex.ManagedPolicy, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Organization != "Acme Corp" || doc.SupportURL != "https://help.acme.example/t3" {
		t.Fatalf("unexpected doc org/supportUrl: %+v", doc)
	}
	if doc.Limits == nil || doc.Limits.MaxRuntimeMode != domain.T3RuntimeModeAuto ||
		!slices.Equal(doc.Limits.Clients, []string{domain.T3PolicyClientDesktop, domain.T3PolicyClientRemote}) ||
		doc.Limits.LinkedEnvironments == nil || *doc.Limits.LinkedEnvironments ||
		doc.Limits.WebhookTasks == nil || *doc.Limits.WebhookTasks ||
		doc.Limits.PreviewTunnel == nil || !*doc.Limits.PreviewTunnel ||
		doc.Limits.WorktreeLayoutCommands == nil || *doc.Limits.WorktreeLayoutCommands {
		t.Fatalf("unexpected doc limits: %+v", doc.Limits)
	}
	if !doc.Settings["mcpServers.github.transport"].Locked || !doc.Settings["mcpServers.db.transport"].Locked {
		t.Fatalf("expected locked mcpServers transport settings: %+v", doc.Settings)
	}
	if !doc.Settings["workflowsEnabled"].Locked || doc.Settings["pullRequestMergeMethod"].Value != "squash" {
		t.Fatalf("expected merged whitelisted settings: %+v", doc.Settings)
	}

	if _, err := Expand(ConfigRequest{ManagedPolicy: true, TenantT3Policy: json.RawMessage(`{"organization":""}`)}); err == nil {
		t.Fatal("expected invalid TenantT3Policy to fail Expand")
	}

	wantDigest := domain.ManagedPolicyDigest(ex.ManagedPolicy)
	init := &recordingInit{
		status: oginit.Status{
			RuntimeRunning:         true,
			ManagedPolicy:          true,
			RunOpID:                "op_run_1",
			AppliedPolicyRunOpID:   "op_run_1",
			OgInitBootEpoch:        "ogb_01testepoch00000000000000",
			ObservedConfigSeq:      7,
			CurrentProcessBootID:   3,
			ObservedProcessBootID:  3,
			ObservedRunOpID:        "op_run_1",
			VerifiedMigrationState: domain.T3MigrationStatePostReady,
			RecordedMigrations:     []oginit.T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 2, Name: "threads"}},
			WorkspaceDiskBytes:     123456,
			AgentHomeDiskBytes:     789012,
		},
	}
	a := &Agent{cfg: Config{
		Init:   init,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	a.applied = &ConfigRequest{ManagedPolicy: true}
	a.appliedManagedPolicy = wantDigest

	rec := httptest.NewRecorder()
	a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var st StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.WorkspaceDiskBytes != 123456 ||
		st.AgentHomeDiskBytes != 789012 ||
		st.AppliedPolicyRunOpID != "op_run_1" ||
		st.ManagedPolicyDigest != wantDigest ||
		st.OgInitBootEpoch != "ogb_01testepoch00000000000000" ||
		st.ObservedConfigSeq != 7 ||
		st.CurrentProcessBootID != 3 ||
		st.ObservedProcessBootID != 3 ||
		st.ObservedRunOpID != "op_run_1" ||
		st.VerifiedMigrationState != domain.T3MigrationStatePostReady ||
		len(st.RecordedMigrations) != 2 || st.RecordedMigrations[1].Name != "threads" {
		t.Fatalf("status telemetry forwarding mismatch: %+v", st)
	}
}
