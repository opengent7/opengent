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
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

type recordingInit struct {
	status    oginit.Status
	statusErr error
	requests  []oginit.Request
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

	// Disabled when ManagedPolicy=false (N-1 runtime fallback).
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
	a.SetIdentity(&Identity{dir: t.TempDir()})

	// GET /v1/status exposes ManagedPolicy from og-init.
	rec := httptest.NewRecorder()
	a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	var st StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.ManagedPolicy {
		t.Fatalf("expected StatusResponse.ManagedPolicy=true, got %+v", st)
	}

	// PUT /v1/config derives ManagedPolicy locally from og-init OpStatus even when the request omits it (R2).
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

	// PUT /v1/models adding a model to the SAME driver keeps ManagedPolicy unchanged -> NO restart!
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

	// PUT /v1/models disabling claudeAgent changes ManagedPolicy -> RestartRequired=true and trims models!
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
	// 1. Transient OpStatus error -> 503 fail-closed (never starts T3 unmanaged, R2).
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

	// 2. Runtime manifest declares managed_policy while og-init reports unavailable -> 503 fail-closed (R2).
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
