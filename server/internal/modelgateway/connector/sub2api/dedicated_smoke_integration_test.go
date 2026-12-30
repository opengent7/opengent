//go:build integration

package sub2api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/conntest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestRealSub2APIDedicatedSmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_SUB2API_SMOKE_URL")
	if raw == "" {
		t.Skip("OPENGENT_SUB2API_SMOKE_URL is not set (real Sub2API smoke)")
	}
	listen := envOr("OPENGENT_SUB2API_SMOKE_UPSTREAM", "0.0.0.0:18432")
	upstreamURL := envOr("OPENGENT_SUB2API_SMOKE_UPSTREAM_URL", "http://host.docker.internal:18432")
	const upstreamKey = "sk-upstream-S2A-DED-SMOKE-FAKE"
	sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{upstreamKey}, Models: []string{"upstream-claude"}, Addr: listen})
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	env := smokeSetupFull(ctx, t, raw, upstreamURL, upstreamKey)
	adminKey := regenerateAdminKey(ctx, t, raw, env.token)
	conn := sub2api.New(connector.Options{})
	b := conntest.RequestBody(wire.Anthropic, false)
	meta, _ := meter.ReadRequestMeta(b)
	res, err := conn.Call(ctx, modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Anthropic, Model: "smoke-claude", Credential: modelgateway.Credential{Value: env.key}},
		Protocol: wire.Anthropic, Path: conntest.ProtocolPath(wire.Anthropic), Body: b, Meta: meta, RequestID: "lrq_DED_SMOKE", AttemptID: "lat_DED_SMOKE",
	}, httptest.NewRecorder())
	if err != nil || res.StatusCode != http.StatusOK || res.BackendTraceID == "" {
		t.Fatalf("inference call: %+v %v", res, err)
	}
	t.Logf("backend trace ID %s", res.BackendTraceID)
	target := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: adminKey}, ScopeRef: env.group}

	id, err := conn.ProbeScope(ctx, target)
	t.Logf("probe: %+v", id)
	if err != nil || id.ID != env.group || !id.Privileged {
		t.Fatalf("probe %+v %v", id, err)
	}
	missing := target
	missing.ScopeRef = "999999"
	if id, err := conn.ProbeScope(ctx, missing); err != nil || id.ID != "" {
		t.Fatalf("missing group %+v %v", id, err)
	}
	accts, err := conn.ListAccounts(ctx, target)
	t.Logf("accounts: %+v", accts)
	if err != nil || len(accts.Accounts) != 1 || accts.Accounts[0].Provider != "anthropic" || !strings.Contains(accts.Accounts[0].Label, "***") ||
		len(accts.Warnings) != 0 {
		t.Fatalf("accounts %+v %v", accts, err)
	}
	rt, err := conn.ReadRoutes(ctx, target)
	t.Logf("routes: %+v", rt)
	if err != nil || len(rt.Groups) != 1 || !strings.HasPrefix(rt.Groups[0].Name, "og-smoke-") || rt.Groups[0].Ratio != "1" {
		t.Fatalf("routes %+v %v", rt, err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	var reqs modelgateway.BackendRequests
	for i := 0; i < 20; i++ {
		reqs, err = conn.ReadRequests(ctx, target, modelgateway.UsageRange{From: today.AddDate(0, 0, -1), To: today, RequestID: res.BackendTraceID})
		if err != nil || len(reqs.Requests) > 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Logf("requests: %+v", reqs)
	if err != nil || len(reqs.Requests) != 1 || reqs.Requests[0].RequestID != res.BackendTraceID || reqs.Requests[0].Model == "" ||
		len(reqs.Requests[0].Costs) != 2 || reqs.Requests[0].AccountID != accts.Accounts[0].ID {
		t.Fatalf("requests %+v %v", reqs, err)
	}
	conntest.SmokeReconcile(t, func(rr modelgateway.ReconcileRange) (modelgateway.BackendRequests, error) {
		return conn.ReadReconciliation(ctx, target, rr)
	}, res.BackendTraceID, true)
	out, _ := json.Marshal([]any{accts, rt, reqs})
	if strings.Contains(string(out), adminKey) || strings.Contains(string(out), env.key) || strings.Contains(string(out), "client:") {
		t.Fatalf("a key or the raw request ID reached the results: %s", out)
	}
	wrong := target
	wrong.Credential.Value = "admin-WRONG-DED-SMOKE"
	if _, err := conn.ListAccounts(ctx, wrong); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("wrong admin key: %v", err)
	}
}

func regenerateAdminKey(ctx context.Context, t *testing.T, base, token string) string {
	t.Helper()
	post := func(path string, body []byte) (int, []byte) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+path, bytes.NewReader(body)) //nolint:gosec
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req) //nolint:gosec // the smoke URL comes from the operator's environment
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}
	status, raw := post("/api/v1/admin/settings/admin-api-key/regenerate", []byte("{}"))
	if status == http.StatusForbidden {
		// external: Sub2API 0.2.33+ disabled creating new legacy global admin keys; use scoped admin key API.
		status, raw = post("/api/v1/admin/settings/admin-api-keys", []byte(`{"name":"og-smoke","enabled":true,"confirm_full_access":true,"policy":{"full_access":true}}`))
	}
	var out struct {
		Code int `json:"code"`
		Data struct {
			Key string `json:"key"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Code != 0 || out.Data.Key == "" {
		t.Fatalf("regenerate admin key: %d %s", status, raw)
	}
	return out.Data.Key
}
