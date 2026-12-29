package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestOpsCatalogCoversAllAdminOperations(t *testing.T) {
	cat, err := loadOpsCatalog()
	if err != nil {
		t.Fatalf("loadOpsCatalog: %v", err)
	}
	if len(cat.unclassified) > 0 {
		t.Fatalf("unclassified OpenAPI operations: %v", cat.unclassified)
	}
	if len(cat.platform) < 80 {
		t.Fatalf("expected >=80 platform ops, got %d", len(cat.platform))
	}
	if len(cat.tenant) < 230 {
		t.Fatalf("expected >=230 tenant ops, got %d", len(cat.tenant))
	}

	for _, plane := range []opsPlane{planePlatform, planeTenant} {
		for id, op := range cat.byPlane(plane) {
			if strings.Contains(op.Path, "/_actions/") {
				t.Errorf("%s op %s still contains internal _actions path: %s", plane, id, op.Path)
			}
			if domainDescriptions[plane][op.Domain] == "" {
				t.Errorf("%s op %s uses undocumented domain %q", plane, id, op.Domain)
			}
		}
	}

	for _, alias := range poolTargetAliases {
		op, ok := cat.platform[alias]
		if !ok {
			t.Errorf("missing platform pool alias %q", alias)
			continue
		}
		if op.TenantBind != tenantBindPool || op.Domain != "pool" {
			t.Errorf("pool op %s: domain=%q bind=%v", alias, op.Domain, op.TenantBind)
		}
	}

	for id := range highRiskOps {
		_, inP := cat.platform[id]
		_, inT := cat.tenant[id]
		if !inP && !inT {
			t.Errorf("highRiskOps contains unknown operation %q", id)
		}
	}

	authSrc, err := os.ReadFile(filepath.Join("..", "..", "internal", "http", "auth.go"))
	if err != nil {
		t.Fatalf("read internal/http/auth.go: %v", err)
	}
	blockRe := regexp.MustCompile(`(?s)var sessionOnlyOperations = map\[string\]bool\{(.*?)\}`)
	match := blockRe.FindSubmatch(authSrc)
	if len(match) < 2 {
		t.Fatal("could not locate sessionOnlyOperations in internal/http/auth.go")
	}
	keyRe := regexp.MustCompile(`"([A-Za-z0-9]+)"\s*:\s*true`)
	wantSessionOnly := map[string]bool{}
	for _, m := range keyRe.FindAllSubmatch(match[1], -1) {
		wantSessionOnly[lowerFirst(string(m[1]))] = true
	}
	for k := range wantSessionOnly {
		if !sessionOnlyOps[k] {
			t.Errorf("sessionOnlyOps missing backend session-only op %q", k)
		}
	}
	for k := range sessionOnlyOps {
		if !wantSessionOnly[k] {
			t.Errorf("sessionOnlyOps has extra op %q not in internal/http/auth.go", k)
		}
	}
}

func TestDualTokenStrictIsolation(t *testing.T) {
	envOnlyTenant := config.OGCTLEntrypoint{
		BaseURL:     "http://localhost:8080",
		APIKey:      "ogt_legacy_key",
		TenantToken: "ogsa_tenant_key",
		Tenant:      "acme",
	}
	if _, err := resolvePlatformAuth(envOnlyTenant, ""); err == nil || !strings.Contains(err.Error(), "OPENGENT_PLATFORM_TOKEN") {
		t.Fatalf("expected missing OPENGENT_PLATFORM_TOKEN error, got %v", err)
	}

	envSAOnPlatform := config.OGCTLEntrypoint{PlatformToken: "ogsa_not_for_platform"}
	if _, err := resolvePlatformAuth(envSAOnPlatform, ""); err == nil || !strings.Contains(err.Error(), "service account") {
		t.Fatalf("expected service account rejection on platform plane, got %v", err)
	}

	envOnlyPlatform := config.OGCTLEntrypoint{
		BaseURL:       "http://localhost:8080",
		APIKey:        "ogt_legacy_key",
		PlatformToken: "ogt_super_admin",
		Tenant:        "acme",
	}
	if _, err := resolveTenantAuth(envOnlyPlatform, "acme", ""); err == nil || !strings.Contains(err.Error(), "OPENGENT_TENANT_TOKEN") {
		t.Fatalf("expected missing OPENGENT_TENANT_TOKEN error, got %v", err)
	}

	envSame := config.OGCTLEntrypoint{
		PlatformToken: "ogt_shared_secret",
		TenantToken:   "ogt_shared_secret",
		Tenant:        "acme",
	}
	if _, err := resolvePlatformAuth(envSame, ""); err == nil || !strings.Contains(err.Error(), "distinct") {
		t.Fatalf("platform should reject identical tokens, got %v", err)
	}
	if _, err := resolveTenantAuth(envSame, "acme", ""); err == nil || !strings.Contains(err.Error(), "distinct") {
		t.Fatalf("tenant should reject identical tokens, got %v", err)
	}

	envTenant := config.OGCTLEntrypoint{TenantToken: "ogsa_acme_123456"}
	for _, reserved := range []string{ids.PoolTenant, "platform-pool", "Platform-Pool"} {
		if _, err := resolveTenantAuth(envTenant, reserved, ""); err == nil || !strings.Contains(err.Error(), "platform shared pool") {
			t.Fatalf("tenant should reject reserved pool %q, got %v", reserved, err)
		}
	}

	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte("ogt_from_file_12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ac, err := resolvePlatformAuth(config.OGCTLEntrypoint{}, tokFile)
	if err != nil || ac.Token != "ogt_from_file_12345" || ac.TokenKind != "personal_api_token" {
		t.Fatalf("resolvePlatformAuth(--token-file) = %+v, %v", ac, err)
	}
}

func TestPlaneCrossCallAndSafetyGuards(t *testing.T) {
	env := config.OGCTLEntrypoint{
		BaseURL:       "http://unused.invalid",
		PlatformToken: "ogt_plat_secret_9999",
		TenantToken:   "ogsa_tnt_secret_1111",
		Tenant:        "acme",
	}
	c := newClient(env.BaseURL)

	var out bytes.Buffer
	if err := runPlaneCommandIO(c, env, planePlatform, []string{"call", "createProject"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "ogctl tenant") {
		t.Fatalf("expected cross-plane rejection for createProject, got %v", err)
	}
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"call", "approveSignupRequest"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "ogctl platform") {
		t.Fatalf("expected cross-plane rejection for approveSignupRequest, got %v", err)
	}

	if err := runPlaneCommandIO(c, env, planePlatform, []string{"call", "deleteTenant", "-p", "tenant=acme", "--yes"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "interactive login session") {
		t.Fatalf("expected session-only error for deleteTenant, got %v", err)
	}
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"call", "createServiceAccount", "-d", `{"name":"bot"}`, "--yes"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "interactive login session") {
		t.Fatalf("expected session-only error for createServiceAccount, got %v", err)
	}

	if err := runPlaneCommandIO(c, env, planePlatform, []string{"call", "suspendTenant", "-p", "tenant=acme", "-d", `{"reason":"overdue"}`}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("expected --yes requirement for suspendTenant, got %v", err)
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planePlatform, []string{"call", "suspendTenant", "-p", "tenant=acme", "-d", `{"reason":"overdue"}`, "--dry-run"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("dry-run suspendTenant failed: %v", err)
	}
	if strings.Contains(out.String(), "ogt_plat_secret_9999") {
		t.Fatalf("dry-run leaked full platform token: %s", out.String())
	}
	if !strings.Contains(out.String(), "/api/v1/tenants/acme:suspend") {
		t.Fatalf("dry-run missing external action path: %s", out.String())
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planeTenant, []string{
		"call", "createSecret",
		"-d", `{"scope":"tenant","name":"gh","type":"env","env_name":"GH_TOKEN","value":"ghp_super_secret_value"}`,
		"--dry-run",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("dry-run createSecret failed: %v", err)
	}
	if strings.Contains(out.String(), "ghp_super_secret_value") {
		t.Fatalf("dry-run leaked secret value: %s", out.String())
	}
	if !strings.Contains(out.String(), `"[REDACTED]"`) || !strings.Contains(out.String(), `"GH_TOKEN"`) {
		t.Fatalf("dry-run secret preview unexpected: %s", out.String())
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planeTenant, []string{
		"call", "createModelGatewayProvider",
		"-d", `{"plugin_key":"cliproxyapi","name":"cpa","inference_base_url":"https://cpa.example.com","inference_api_key":"sk-inf-secret","management_api_key":"sk-mgmt-secret"}`,
		"--dry-run",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("dry-run createModelGatewayProvider failed: %v", err)
	}
	if strings.Contains(out.String(), "sk-inf-secret") || strings.Contains(out.String(), "sk-mgmt-secret") {
		t.Fatalf("dry-run leaked provider API keys: %s", out.String())
	}

	if err := runPlaneCommandIO(c, env, planeTenant, []string{"call", "deleteModelGatewayPolicy", "-p", "policy=mgp_1"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("expected --yes requirement for deleteModelGatewayPolicy, got %v", err)
	}
	out.Reset()
	if err := runPlaneCommandIO(c, env, planeTenant, []string{
		"call", "evaluateModelGatewayPolicies",
		"-d", `{"model":"claude-sonnet-4","headers":{"x-env":"prod"},"value":"keep-non-secret"}`,
		"--dry-run",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("dry-run evaluateModelGatewayPolicies failed: %v", err)
	}
	if !strings.Contains(out.String(), "/api/v1/model-gateway/policies:evaluate") || !strings.Contains(out.String(), "keep-non-secret") {
		t.Fatalf("unexpected evaluateModelGatewayPolicies dry-run: %s", out.String())
	}

	if err := runPlaneCommandIO(c, env, planeTenant, []string{"call", "listTenantMembers", "--tenant", "acme", "-p", "tenant=other"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("expected conflicting tenant param error, got %v", err)
	}

	if err := runPlaneCommandIO(c, env, planePlatform, []string{"call", "listTenants", "-p", "bogus_filter=1"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "unknown parameter") {
		t.Fatalf("expected unknown parameter error, got %v", err)
	}
}

func TestOpsExecutionPoolPaginationUploadDownloadAndWait(t *testing.T) {
	var idemSeen []string
	var createProjectAttempts atomic.Int32
	var waitPolls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/targets":
			if got := r.Header.Get("X-OpenGent-Tenant"); got != ids.PoolTenant {
				t.Errorf("pool target header = %q, want %q", got, ids.PoolTenant)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer ogt_platform_tok_1234" {
				t.Errorf("platform auth = %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"items":[{"id":"tgt_pool1"}]}`)

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tenants":
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("page_token") == "" {
				_, _ = io.WriteString(w, `{"items":[{"id":"tnt_1"}],"next_page_token":"p2","total":2}`)
			} else {
				_, _ = io.WriteString(w, `{"items":[{"id":"tnt_2"}],"total":2}`)
			}

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects":
			if r.Header.Get("X-OpenGent-Tenant") != "acme" || r.Header.Get("Authorization") != "Bearer ogsa_tenant_tok_5678" {
				t.Errorf("unexpected tenant headers: tenant=%q auth=%q", r.Header.Get("X-OpenGent-Tenant"), r.Header.Get("Authorization"))
			}
			idemSeen = append(idemSeen, r.Header.Get("Idempotency-Key"))
			if createProjectAttempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":{"code":"UNAVAILABLE","message":"retry"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"prj_1","name":"demo"}`)

		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/agents/claude-code/versions/1.0.0/artifacts/linux-amd64":
			if r.Header.Get("Content-Type") != "application/gzip" {
				t.Errorf("upload Content-Type = %q", r.Header.Get("Content-Type"))
			}
			raw, _ := io.ReadAll(r.Body)
			if string(raw) != "fake-tgz-bytes" {
				t.Errorf("upload bytes = %q", string(raw))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"platform":"linux-amd64","status":"ready"}`)

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tenants/acme/export":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = io.WriteString(w, "PK\x03\x04zipdata")

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/instances/ins_1:start":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"operation":{"id":"op_123","status":"queued"}}`)

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/operations/op_123":
			w.Header().Set("Content-Type", "application/json")
			if waitPolls.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"id":"op_123","status":"running"}`)
			} else {
				_, _ = io.WriteString(w, `{"id":"op_123","status":"succeeded"}`)
			}

		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	env := config.OGCTLEntrypoint{
		BaseURL:       srv.URL,
		PlatformToken: "ogt_platform_tok_1234",
		TenantToken:   "ogsa_tenant_tok_5678",
		Tenant:        "acme",
	}
	c := newClient(srv.URL)

	var out bytes.Buffer
	if err := runPlaneCommandIO(c, env, planePlatform, []string{"call", "listPoolTargets"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("listPoolTargets: %v", err)
	}
	if !strings.Contains(out.String(), "tgt_pool1") {
		t.Fatalf("unexpected listPoolTargets output: %s", out.String())
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planePlatform, []string{"call", "listTenants", "--all-pages"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("listTenants --all-pages: %v", err)
	}
	var paged map[string]any
	if err := json.Unmarshal(out.Bytes(), &paged); err != nil {
		t.Fatalf("decode paged: %v", err)
	}
	items, _ := paged["items"].([]any)
	if len(items) != 2 || paged["pages_fetched"].(float64) != 2 {
		t.Fatalf("unexpected paged result: %+v", paged)
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"call", "createProject", "-d", `{"name":"demo","slug":"demo"}`}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("createProject: %v", err)
	}
	if len(idemSeen) != 2 || idemSeen[0] == "" || idemSeen[0] != idemSeen[1] {
		t.Fatalf("expected identical non-empty Idempotency-Key across retry, got %v", idemSeen)
	}

	tgz := filepath.Join(t.TempDir(), "agent.tgz")
	if err := os.WriteFile(tgz, []byte("fake-tgz-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runPlaneCommandIO(c, env, planePlatform, []string{
		"call", "uploadAgentArtifact",
		"-p", "agent=claude-code", "-p", "version=1.0.0", "-p", "platform=linux-amd64",
		"--file", tgz,
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("uploadAgentArtifact: %v", err)
	}

	if err := runPlaneCommandIO(c, env, planeTenant, []string{"call", "exportTenantData"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "--out") {
		t.Fatalf("expected --out requirement for binary export, got %v", err)
	}
	zipOut := filepath.Join(t.TempDir(), "export.zip")
	out.Reset()
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"call", "exportTenantData", "--out", zipOut}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("exportTenantData --out: %v", err)
	}
	gotZip, err := os.ReadFile(zipOut)
	if err != nil || string(gotZip) != "PK\x03\x04zipdata" {
		t.Fatalf("downloaded zip = %q, err=%v", string(gotZip), err)
	}

	cat, _ := loadOpsCatalog()
	ac, _ := resolveTenantAuth(env, "acme", "")
	out.Reset()
	err = executeCall(c, ac, cat.tenant["startInstance"], callOptions{
		Params:       []string{"instance=ins_1"},
		Wait:         true,
		WaitTimeout:  5 * time.Second,
		WaitInterval: 10 * time.Millisecond,
	}, strings.NewReader(""), &out)
	if err != nil {
		t.Fatalf("startInstance --wait: %v", err)
	}
	if !strings.Contains(out.String(), `"status": "succeeded"`) {
		t.Fatalf("expected final succeeded operation in output: %s", out.String())
	}
}

func TestDoctorAndDiscoveryCommands(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		authHdr := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/api/v1/healthz":
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		case "/api/v1/me":
			if strings.Contains(authHdr, "ogt_super") {
				_, _ = io.WriteString(w, `{"user":{"id":"usr_1","email":"root@example.com","name":"Root","is_super_admin":true},"tenants":[]}`)
			} else {
				_, _ = io.WriteString(w, `{"user":{"id":"sa_1","email":"","name":"ops-bot","is_super_admin":false},"tenants":[{"id":"tnt_1","slug":"acme","role":"tenant_admin","status":"active"}]}`)
			}
		case "/api/v1/platform/overview":
			_, _ = io.WriteString(w, `{"tenants":{"total":3}}`)
		case "/api/v1/tenants/acme":
			_, _ = io.WriteString(w, `{"id":"tnt_1","slug":"acme","name":"Acme","status":"active"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	env := config.OGCTLEntrypoint{
		BaseURL:       srv.URL,
		PlatformToken: "ogt_super_secret_1234",
		TenantToken:   "ogsa_acme_secret_5678",
		Tenant:        "acme",
	}

	var out bytes.Buffer
	if err := runPlaneCommandIO(c, env, planePlatform, []string{"doctor"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("platform doctor: %v", err)
	}
	if !strings.Contains(out.String(), `"platform_access": "ok"`) {
		t.Fatalf("unexpected platform doctor: %s", out.String())
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"doctor"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("tenant doctor: %v", err)
	}
	if !strings.Contains(out.String(), `"token_kind": "service_account"`) || !strings.Contains(out.String(), `"tenant_role": "tenant_admin"`) || strings.Contains(out.String(), `"warnings"`) {
		t.Fatalf("unexpected tenant doctor: %s", out.String())
	}

	envWarn := config.OGCTLEntrypoint{
		BaseURL:     srv.URL,
		TenantToken: "ogt_super_other_9999",
		Tenant:      "acme",
	}
	out.Reset()
	if err := runPlaneCommandIO(c, envWarn, planeTenant, []string{"doctor"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("tenant doctor warn case: %v", err)
	}
	if !strings.Contains(out.String(), `"warnings"`) {
		t.Fatalf("expected super_admin warning in tenant doctor: %s", out.String())
	}

	for _, tc := range []struct {
		plane opsPlane
		args  []string
		want  string
	}{
		{planePlatform, []string{"domains"}, "runtimes"},
		{planePlatform, []string{"ops", "pool"}, "listPoolTargets"},
		{planePlatform, []string{"ops", "runtimes"}, "registerRuntimeFromImage"},
		{planePlatform, []string{"ops", "runtimes"}, "updateRuntimeRegistrationSettings"},
		{planePlatform, []string{"describe", "createTenant"}, `"slug"`},
		{planeTenant, []string{"domains"}, "custom-images"},
		{planeTenant, []string{"ops", "egress"}, "approveEgressRuleRequest"},
		{planeTenant, []string{"describe", "createProject"}, `"name"`},
	} {
		out.Reset()
		if err := runPlaneCommandIO(c, env, tc.plane, tc.args, strings.NewReader(""), &out); err != nil {
			t.Fatalf("%s %v: %v", tc.plane, tc.args, err)
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("%s %v output missing %q:\n%s", tc.plane, tc.args, tc.want, out.String())
		}
	}
}

func TestPlatformRuntimeRegisterCommand(t *testing.T) {
	const digestRef = "registry.example.com/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	cat, err := loadOpsCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		"registerRuntimeFromImage",
		"getRuntimeRegistrationSettings",
		"updateRuntimeRegistrationSettings",
		"listRuntimeCliOverrides",
		"createRuntimeCliOverride",
		"blockRuntimeCliOverride",
		"deleteRuntimeCliOverride",
	} {
		op, ok := cat.platform[id]
		if !ok {
			t.Fatalf("missing platform op %s", id)
		}
		if op.Domain != "runtimes" {
			t.Fatalf("%s domain = %q, want runtimes", id, op.Domain)
		}
	}
	for _, id := range []string{
		"updateRuntimeRegistrationSettings",
		"createRuntimeCliOverride",
		"blockRuntimeCliOverride",
		"deleteRuntimeCliOverride",
		"updatePlatformProviderPolicy",
	} {
		if cat.platform[id].Risk != riskHigh {
			t.Fatalf("%s risk = %q, want high", id, cat.platform[id].Risk)
		}
	}
	for _, id := range []string{"getPlatformProviderPolicy", "updatePlatformProviderPolicy"} {
		op, ok := cat.platform[id]
		if !ok || op.Domain != "agents" {
			t.Fatalf("%s platform placement = %+v (ok=%v), want domain agents", id, op, ok)
		}
	}
	for _, id := range []string{"listProviderRequests", "createProviderRequest", "approveProviderRequest", "rejectProviderRequest"} {
		op, ok := cat.tenant[id]
		if !ok || op.Domain != "agents" {
			t.Fatalf("%s tenant placement = %+v (ok=%v), want domain agents", id, op, ok)
		}
	}
	for _, id := range []string{"approveProviderRequest", "rejectProviderRequest"} {
		if cat.tenant[id].Risk != riskHigh {
			t.Fatalf("%s risk = %q, want high", id, cat.tenant[id].Risk)
		}
	}

	var (
		gotCount atomic.Int32
		gotPath  string
		gotIdem  string
		gotAuth  string
		gotBody  map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCount.Add(1)
		gotPath = r.URL.Path
		gotIdem = r.Header.Get("Idempotency-Key")
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"created":true,"verification_id":"rvf_1","runtime":{"id":"rtv_1","version":"v1.2.3","image":"`+digestRef+`","t3_version":"0.1.15","features":["trusted_issuer"],"status":"testing"}}`)
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	env := config.OGCTLEntrypoint{
		BaseURL:       srv.URL,
		PlatformToken: "ogt_plat_secret_9999",
		TenantToken:   "ogsa_tnt_secret_1111",
		Tenant:        "acme",
	}

	var out bytes.Buffer
	if err := runPlaneCommandIO(c, env, planePlatform, []string{"runtime", "register", "--from-image", digestRef, "--dry-run"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if gotCount.Load() != 0 {
		t.Fatalf("dry-run sent %d requests", gotCount.Load())
	}
	if strings.Contains(out.String(), "ogt_plat_secret_9999") {
		t.Fatalf("dry-run leaked platform token: %s", out.String())
	}

	manifestPath := filepath.Join(t.TempDir(), "runtime.json")
	if err := os.WriteFile(manifestPath, []byte(`{"schema":1,"version":"v0.1.15","t3_version":"0.1.15","features":["trusted_issuer"],"clis":{"claude-code":"2.1.300"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runPlaneCommandIO(c, env, planePlatform, []string{
		"runtime", "register",
		"--from-image", digestRef,
		"--manifest-file", manifestPath,
		"--version", "v1.2.3",
		"--no-auto-verify",
		"--idempotency-key", "ci-run-42",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("runtime register: %v", err)
	}
	if gotPath != "/api/v1/runtimes:register-from-image" || gotIdem != "ci-run-42" || gotAuth != "Bearer ogt_plat_secret_9999" {
		t.Fatalf("unexpected request metadata: path=%q idem=%q auth=%q", gotPath, gotIdem, gotAuth)
	}
	if gotBody["image"] != digestRef || gotBody["version"] != "v1.2.3" || gotBody["auto_verify"] != false {
		t.Fatalf("unexpected request body: %#v", gotBody)
	}
	manifestMap, _ := gotBody["manifest"].(map[string]any)
	if manifestMap["t3_version"] != "0.1.15" {
		t.Fatalf("expected embedded manifest in request body: %#v", gotBody)
	}
	if !strings.Contains(out.String(), `"verification_id": "rvf_1"`) {
		t.Fatalf("unexpected output: %s", out.String())
	}

	if err := runPlaneCommandIO(c, env, planePlatform, []string{"runtime", "register", "--from-image", "repo/runtime:latest"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "--from-image") {
		t.Fatalf("expected digest validation error, got %v", err)
	}
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"runtime", "register", "--from-image", digestRef}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "platform command") {
		t.Fatalf("expected tenant plane rejection, got %v", err)
	}
}

func TestMultiCloudAndReclaimableCommands(t *testing.T) {
	cat, err := loadOpsCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		"updateMultiCloudRollout",
		"resolveMultiCloudTransition",
		"clearMultiCloudFreshCreateGrant",
	} {
		if cat.platform[id].Risk != riskHigh {
			t.Fatalf("platform op %s risk = %q, want high", id, cat.platform[id].Risk)
		}
	}
	for _, id := range []string{
		"destroyTargetReclaimablePlacement",
		"migrateInstanceTarget",
	} {
		if cat.tenant[id].Risk != riskHigh {
			t.Fatalf("tenant op %s risk = %q, want high", id, cat.tenant[id].Risk)
		}
	}

	var (
		putCount     atomic.Int32
		gotPutBody   map[string]any
		gotPutIdem   string
		gotPutAuth   string
		migratePolls atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/platform/multi-cloud-rollout":
			if r.Header.Get("Authorization") != "Bearer ogt_plat_secret_9999" {
				t.Errorf("unexpected platform status auth: %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"rollout":"upgrading","quarantined_drivers":["daytona"],"transition_ledger_installed_at":"2026-12-27T12:00:00Z","blockers":{"open_intents":0,"open_placements":0,"open_orphan_cleanups":0,"open_migrations":0,"open_node_leases":0,"unreconciled_transitions":1,"pending_snapshot_cleanups":0,"open_unbound_n1_tokens":0,"open_bound_or_revoked_n_tokens":0}}`)

		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/platform/multi-cloud-rollout":
			putCount.Add(1)
			gotPutIdem = r.Header.Get("Idempotency-Key")
			gotPutAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&gotPutBody)
			_, _ = io.WriteString(w, `{"rollout":"draining","quarantined_drivers":["e2b","vercel"],"transition_ledger_installed_at":"2026-12-27T12:00:00Z","blockers":{"open_intents":0,"open_placements":0,"open_orphan_cleanups":0,"open_migrations":0,"open_node_leases":0,"unreconciled_transitions":0,"pending_snapshot_cleanups":0,"open_unbound_n1_tokens":0,"open_bound_or_revoked_n_tokens":0}}`)

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/targets":
			if r.Header.Get("X-OpenGent-Tenant") != "acme" {
				t.Errorf("unexpected tenant header on listTargets: %q", r.Header.Get("X-OpenGent-Tenant"))
			}
			_, _ = io.WriteString(w, `{"items":[{"id":"tgt_own","name":"own","pool":false},{"id":"tgt_pool","name":"shared","pool":true}]}`)

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/targets/tgt_own/reclaimable-placements":
			if r.Header.Get("X-OpenGent-Tenant") != "acme" {
				t.Errorf("unexpected tenant header on reclaimable: %q", r.Header.Get("X-OpenGent-Tenant"))
			}
			_, _ = io.WriteString(w, `{"items":[{"resource_kind":"placement","resource_id":"plm_1","instance_id":"ins_1","target_id":"tgt_own","original_project_id":"prj_1","reclaim_kind":"d079_manual_recovery_volumes","state":"retired_awaiting_recovery_release","data_generation":2,"created_at":"2026-12-27T10:00:00Z"}]}`)

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/instances/ins_1:migrate-target":
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"migration_id":"mig_1","operation_id":"op_mig1","instance_id":"ins_1","source_target_id":"tgt_src","destination_target_id":"tgt_dst","activation_mode":"online","rpo_mode":"fresh_capture","phase":"freeze_and_capture"}`)

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/operations/op_mig1":
			if migratePolls.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"id":"op_mig1","status":"running"}`)
			} else {
				_, _ = io.WriteString(w, `{"id":"op_mig1","status":"succeeded"}`)
			}

		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	env := config.OGCTLEntrypoint{
		BaseURL:       srv.URL,
		PlatformToken: "ogt_plat_secret_9999",
		TenantToken:   "ogsa_tnt_secret_1111",
		Tenant:        "acme",
	}

	var out bytes.Buffer
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"multi-cloud", "status"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "platform command") {
		t.Fatalf("expected platform command error on tenant plane, got %v", err)
	}
	if err := runPlaneCommandIO(c, env, planePlatform, []string{"reclaimable", "--target", "tgt_own"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "tenant command") {
		t.Fatalf("expected tenant command error on platform plane, got %v", err)
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planePlatform, []string{"multi-cloud", "status"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("multi-cloud status: %v", err)
	}
	if !strings.Contains(out.String(), `"rollout": "upgrading"`) || !strings.Contains(out.String(), `"unreconciled_transitions": 1`) {
		t.Fatalf("unexpected status output: %s", out.String())
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"multi-cloud", "update", "--reason", "x"}, "at least one"},
		{[]string{"multi-cloud", "update", "--rollout", "upgrading"}, "--reason"},
		{[]string{"multi-cloud", "update", "--rollout", "bogus", "--reason", "x"}, "invalid --rollout"},
		{[]string{"multi-cloud", "update", "--quarantine-drivers", "BAD_KEY", "--reason", "x"}, "invalid driver key"},
		{[]string{"multi-cloud", "update", "--quarantine-drivers", "e2b", "--clear-quarantine", "--reason", "x"}, "cannot specify both"},
	} {
		out.Reset()
		if err := runPlaneCommandIO(c, env, planePlatform, tc.args, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("update %v: want error containing %q, got %v", tc.args, tc.want, err)
		}
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planePlatform, []string{
		"multi-cloud", "update",
		"--rollout", "draining",
		"--quarantine-drivers", "vercel,e2b,vercel",
		"--reason", "incident drill",
		"--dry-run",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("multi-cloud update --dry-run: %v", err)
	}
	if putCount.Load() != 0 {
		t.Fatalf("dry-run sent %d PUT requests", putCount.Load())
	}
	if strings.Contains(out.String(), "ogt_plat_secret_9999") {
		t.Fatalf("dry-run leaked full platform token: %s", out.String())
	}
	if !strings.Contains(out.String(), `"dry_run": true`) || !strings.Contains(out.String(), `"session_only": true`) || !strings.Contains(out.String(), `"warning"`) {
		t.Fatalf("unexpected dry-run output: %s", out.String())
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planePlatform, []string{
		"multi-cloud", "update", "--rollout", "draining", "--reason", "no yes",
	}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("expected --yes requirement, got %v", err)
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planePlatform, []string{
		"multi-cloud", "update", "--rollout", "draining", "--reason", "with api token", "--yes",
	}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "interactive login session") {
		t.Fatalf("expected session-only rejection with API token, got %v", err)
	}
	if putCount.Load() != 0 {
		t.Fatalf("API token update should not hit server, got %d requests", putCount.Load())
	}

	sessionEnv := env
	sessionEnv.PlatformToken = "ses_interactive_token_123456"
	out.Reset()
	if err := runPlaneCommandIO(c, sessionEnv, planePlatform, []string{
		"multi-cloud", "update",
		"--rollout", "draining",
		"--quarantine-drivers", "vercel, e2b",
		"--reason", "planned drain",
		"--idempotency-key", "mc-update-1",
		"--yes",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("multi-cloud update with session token: %v", err)
	}
	if putCount.Load() != 1 || gotPutIdem != "mc-update-1" || gotPutAuth != "Bearer ses_interactive_token_123456" {
		t.Fatalf("unexpected PUT metadata: count=%d idem=%q auth=%q", putCount.Load(), gotPutIdem, gotPutAuth)
	}
	if gotPutBody["rollout"] != "draining" || gotPutBody["reason"] != "planned drain" {
		t.Fatalf("unexpected PUT body: %#v", gotPutBody)
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"reclaimable", "--target", "tgt_own"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("tenant reclaimable --target: %v", err)
	}
	if !strings.Contains(out.String(), `"resource_id": "plm_1"`) {
		t.Fatalf("unexpected reclaimable output: %s", out.String())
	}

	out.Reset()
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"reclaimable", "list", "--all-targets"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("tenant reclaimable --all-targets: %v", err)
	}
	var agg map[string]any
	if err := json.Unmarshal(out.Bytes(), &agg); err != nil {
		t.Fatalf("decode reclaimable aggregate: %v", err)
	}
	if agg["targets_checked"].(float64) != 1 || agg["total"].(float64) != 1 {
		t.Fatalf("unexpected reclaimable aggregate: %+v", agg)
	}

	ac, _ := resolveTenantAuth(env, "acme", "")
	out.Reset()
	if err := executeCall(c, ac, cat.tenant["migrateInstanceTarget"], callOptions{
		Params:       []string{"instance=ins_1"},
		Data:         `{"destination_target_id":"tgt_dst","activation_mode":"online"}`,
		Yes:          true,
		Wait:         true,
		WaitTimeout:  5 * time.Second,
		WaitInterval: 10 * time.Millisecond,
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("migrateInstanceTarget --wait: %v", err)
	}
	if !strings.Contains(out.String(), `"status": "succeeded"`) {
		t.Fatalf("expected polled operation_final succeeded, got: %s", out.String())
	}
}

func TestSessionOnlyAllowlistAndRolloutReasonMatrix(t *testing.T) {
	var hitCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"rollout":"upgrading","quarantined_drivers":[],"transition_ledger_installed_at":"2026-12-27T12:00:00Z","blockers":{"open_intents":0,"open_placements":0,"open_orphan_cleanups":0,"open_migrations":0,"open_node_leases":0,"unreconciled_transitions":0,"pending_snapshot_cleanups":0,"open_unbound_n1_tokens":0,"open_bound_or_revoked_n_tokens":0}}`)
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	jwtToken := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c3JfMSJ9.sig"

	for _, tc := range []struct {
		name  string
		plane opsPlane
		token string
		args  []string
	}{
		{
			name:  "jwt blocked on createServiceAccountKey",
			plane: planeTenant,
			token: jwtToken,
			args:  []string{"call", "createServiceAccountKey", "-p", "service_account=sa_1", "-d", `{"name":"ci"}`, "--yes"},
		},
		{
			name:  "opaque session blocked on createServiceAccountKey",
			plane: planeTenant,
			token: "ses_human_session_1234",
			args:  []string{"call", "createServiceAccountKey", "-p", "service_account=sa_1", "-d", `{"name":"ci"}`, "--yes"},
		},
		{
			name:  "jwt blocked on deleteTenant",
			plane: planePlatform,
			token: jwtToken,
			args:  []string{"call", "deleteTenant", "-p", "tenant=acme", "-d", `{"confirm_slug":"acme"}`, "--yes"},
		},
		{
			name:  "jwt blocked on createBreakGlassGrant",
			plane: planeTenant,
			token: jwtToken,
			args:  []string{"call", "createBreakGlassGrant", "-p", "instance=ins_1", "-d", `{"reason":"debug","duration_minutes":15}`},
		},
		{
			name:  "api token blocked on updateMultiCloudRollout",
			plane: planePlatform,
			token: "ogt_plat_api_token_1234",
			args:  []string{"call", "updateMultiCloudRollout", "-d", `{"rollout":"upgrading","reason":"start"}`, "--yes"},
		},
		{
			name:  "service account blocked on destroyTargetReclaimablePlacement",
			plane: planeTenant,
			token: "ogsa_tnt_key_1234",
			args:  []string{"call", "destroyTargetReclaimablePlacement", "-p", "target=tgt_1", "-p", "resource=plm_1", "-d", `{"resource_kind":"placement","reclaim_kind":"byoc_vm","verification_note":"ok"}`, "--yes"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := config.OGCTLEntrypoint{BaseURL: srv.URL, Tenant: "acme"}
			if tc.plane == planePlatform {
				env.PlatformToken = tc.token
			} else {
				env.TenantToken = tc.token
			}
			var out bytes.Buffer
			err := runPlaneCommandIO(c, env, tc.plane, tc.args, strings.NewReader(""), &out)
			if err == nil || !strings.Contains(err.Error(), "interactive login session") {
				t.Fatalf("%s: want interactive login session error, got %v", tc.name, err)
			}
		})
	}
	if hitCount.Load() != 0 {
		t.Fatalf("blocked session-only calls must never hit server, got %d", hitCount.Load())
	}

	sessionEnv := config.OGCTLEntrypoint{BaseURL: srv.URL, PlatformToken: jwtToken}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing body", []string{"call", "updateMultiCloudRollout", "--dry-run"}},
		{"missing reason", []string{"call", "updateMultiCloudRollout", "-d", `{"rollout":"upgrading"}`, "--dry-run"}},
		{"blank reason", []string{"call", "updateMultiCloudRollout", "-d", `{"rollout":"upgrading","reason":"   "}`, "--dry-run"}},
		{"non-string reason", []string{"call", "updateMultiCloudRollout", "-d", `{"rollout":"upgrading","reason":123}`, "--yes"}},
		{"null reason", []string{"call", "updateMultiCloudRollout", "-d", `{"rollout":"upgrading","reason":null}`, "--yes"}},
		{"array body", []string{"call", "updateMultiCloudRollout", "-d", `[]`, "--yes"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runPlaneCommandIO(c, sessionEnv, planePlatform, tc.args, strings.NewReader(""), &out)
			if err == nil || !strings.Contains(err.Error(), "reason") {
				t.Fatalf("%s: want reason validation error, got %v", tc.name, err)
			}
		})
	}

	var out bytes.Buffer
	if err := runPlaneCommandIO(c, sessionEnv, planePlatform, []string{
		"call", "updateMultiCloudRollout",
		"-d", `{"rollout":"upgrading","reason":"authorized rollout"}`,
		"--yes",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("valid session call updateMultiCloudRollout failed: %v", err)
	}
	if hitCount.Load() != 1 {
		t.Fatalf("expected 1 server hit for valid updateMultiCloudRollout, got %d", hitCount.Load())
	}
}

func TestTenantReclaimableAllTargetsFailureAndMalformedResponses(t *testing.T) {
	mode := "partial"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/targets":
			switch mode {
			case "bad_targets":
				_, _ = io.WriteString(w, `{"items":"not-an-array"}`)
			default:
				_, _ = io.WriteString(w, `{"items":[{"id":"tgt_ok","pool":false},{"id":"tgt_fail","pool":false}]}`)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/targets/tgt_ok/reclaimable-placements":
			switch mode {
			case "all_fail":
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error":{"code":"PERMISSION_DENIED","message":"denied"}}`)
			case "bad_items":
				_, _ = io.WriteString(w, `{"items":{"bad":true}}`)
			default:
				_, _ = io.WriteString(w, `{"items":[{"resource_id":"plm_ok"}]}`)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/targets/tgt_fail/reclaimable-placements":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":"PERMISSION_DENIED","message":"denied"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	env := config.OGCTLEntrypoint{
		BaseURL:     srv.URL,
		TenantToken: "ogsa_tnt_secret_1111",
		Tenant:      "acme",
	}

	var out bytes.Buffer
	mode = "partial"
	err := runPlaneCommandIO(c, env, planeTenant, []string{"reclaimable", "--all-targets"}, strings.NewReader(""), &out)
	if err == nil || !strings.Contains(err.Error(), "1 of 2") {
		t.Fatalf("partial failure: want non-nil error reporting 1 of 2, got %v", err)
	}
	if !strings.Contains(out.String(), `"plm_ok"`) || !strings.Contains(out.String(), `"errors"`) {
		t.Fatalf("partial failure should preserve items and errors in stdout: %s", out.String())
	}

	out.Reset()
	mode = "all_fail"
	err = runPlaneCommandIO(c, env, planeTenant, []string{"reclaimable", "--all-targets"}, strings.NewReader(""), &out)
	if err == nil || !strings.Contains(err.Error(), "2 of 2") {
		t.Fatalf("total failure: want non-nil error reporting 2 of 2, got %v", err)
	}

	out.Reset()
	mode = "bad_items"
	err = runPlaneCommandIO(c, env, planeTenant, []string{"reclaimable", "--all-targets"}, strings.NewReader(""), &out)
	if err == nil || !strings.Contains(out.String(), "missing items array") {
		t.Fatalf("malformed reclaimable items: want error & diagnostic, got err=%v out=%s", err, out.String())
	}

	out.Reset()
	mode = "bad_targets"
	err = runPlaneCommandIO(c, env, planeTenant, []string{"reclaimable", "--all-targets"}, strings.NewReader(""), &out)
	if err == nil || !strings.Contains(err.Error(), "missing items array") {
		t.Fatalf("malformed listTargets: want missing items array error, got %v", err)
	}
}

func TestHighRiskCLIRejectsUnexpectedPositionalArgs(t *testing.T) {
	var hitCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	platformEnv := config.OGCTLEntrypoint{
		BaseURL:       srv.URL,
		PlatformToken: "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c3JfMSJ9.sig",
	}
	tenantEnv := config.OGCTLEntrypoint{
		BaseURL:     srv.URL,
		TenantToken: "ogsa_tnt_secret_1111",
		Tenant:      "acme",
	}

	for _, tc := range []struct {
		name  string
		plane opsPlane
		env   config.OGCTLEntrypoint
		args  []string
	}{
		{
			name:  "multi-cloud update unquoted multi-word reason with trailing dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "planned", "maintenance", "--dry-run"},
		},
		{
			name:  "multi-cloud update trailing positional arg",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "planned maintenance", "extra"},
		},
		{
			name:  "multi-cloud status trailing positional arg",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "status", "extra"},
		},
		{
			name:  "generic call stray positional arg before trailing dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"call", "updateMultiCloudRollout", "--yes", "-d", `{"rollout":"draining","reason":"ok"}`, "extra", "--dry-run"},
		},
		{
			name:  "generic call flags before op with trailing args and dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"call", "--yes", "updateMultiCloudRollout", "-d", `{"rollout":"draining","reason":"ok"}`, "--dry-run"},
		},
		{
			name:  "tenant reclaimable all-targets trailing positional arg",
			plane: planeTenant,
			env:   tenantEnv,
			args:  []string{"reclaimable", "--all-targets", "extra"},
		},
		{
			name:  "tenant reclaimable target flag with extra positional arg",
			plane: planeTenant,
			env:   tenantEnv,
			args:  []string{"reclaimable", "--target", "tgt_1", "extra"},
		},
		{
			name:  "tenant reclaimable positional target with trailing flag",
			plane: planeTenant,
			env:   tenantEnv,
			args:  []string{"reclaimable", "tgt_1", "--compact"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runPlaneCommandIO(c, tc.env, tc.plane, tc.args, strings.NewReader(""), &out)
			if err == nil || !strings.Contains(err.Error(), "unexpected positional arguments") {
				t.Fatalf("%s: want unexpected positional arguments error, got %v (stdout=%s)", tc.name, err, out.String())
			}
		})
	}

	var dryOut bytes.Buffer
	if err := runPlaneCommandIO(c, platformEnv, planePlatform, []string{"call", "--dry-run", "getMultiCloudRollout"}, strings.NewReader(""), &dryOut); err != nil {
		t.Fatalf("flag before op with no trailing args should remain valid: %v", err)
	}
	if hitCount.Load() != 0 {
		t.Fatalf("rejected positional args and dry-run must send 0 HTTP requests, got %d", hitCount.Load())
	}
}

func TestHighRiskCLIDryRunIntegrityAndNoSecretEcho(t *testing.T) {
	var hitCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"rollout":"draining","quarantined_drivers":[],"transition_ledger_installed_at":"2026-12-27T12:00:00Z","blockers":{"open_intents":0,"open_placements":0,"open_orphan_cleanups":0,"open_migrations":0,"open_node_leases":0,"unreconciled_transitions":0,"pending_snapshot_cleanups":0,"open_unbound_n1_tokens":0,"open_bound_or_revoked_n_tokens":0}}`)
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	platformEnv := config.OGCTLEntrypoint{
		BaseURL:       srv.URL,
		PlatformToken: "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c3JfMSJ9.sig",
	}
	tenantEnv := config.OGCTLEntrypoint{
		BaseURL:     srv.URL,
		TenantToken: "ogsa_tnt_secret_1111",
		Tenant:      "acme",
	}

	for _, tc := range []struct {
		name  string
		plane opsPlane
		env   config.OGCTLEntrypoint
		args  []string
	}{
		{
			name:  "multi-cloud update reason consumes --dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "--dry-run"},
		},
		{
			name:  "multi-cloud update reason consumes -dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "-dry-run"},
		},
		{
			name:  "multi-cloud update reason consumes --dry-run=true",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "--dry-run=true"},
		},
		{
			name:  "multi-cloud update idempotency-key consumes --dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "ok", "--idempotency-key", "--dry-run"},
		},
		{
			name:  "multi-cloud update token-file consumes --dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "ok", "--token-file", "--dry-run"},
		},
		{
			name:  "generic call idempotency-key consumes --dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"call", "updateMultiCloudRollout", "-d", `{"rollout":"draining","reason":"ok"}`, "--yes", "--idempotency-key", "--dry-run"},
		},
		{
			name:  "multi-cloud update reason consumes -- then idempotency-key consumes --dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "--", "--idempotency-key", "--dry-run"},
		},
		{
			name:  "multi-cloud update reason consumes -- then idempotency-key consumes -dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "--", "--idempotency-key", "-dry-run"},
		},
		{
			name:  "multi-cloud update reason consumes -- then idempotency-key consumes --dry-run=true",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "--", "--idempotency-key", "--dry-run=true"},
		},
		{
			name:  "multi-cloud update reason consumes -- then idempotency-key consumes --dry-run=1",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "--", "--idempotency-key", "--dry-run=1"},
		},
		{
			name:  "generic call idempotency-key consumes -- then out consumes --dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"call", "updateMultiCloudRollout", "-d", `{"rollout":"draining","reason":"ok"}`, "--yes", "--idempotency-key", "--", "--out", "--dry-run"},
		},
		{
			name:  "generic call idempotency-key consumes -- then out consumes --dry-run=1",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"call", "updateMultiCloudRollout", "-d", `{"rollout":"draining","reason":"ok"}`, "--yes", "--idempotency-key", "--", "--out", "--dry-run=1"},
		},
		{
			name:  "generic call out consumes --dry-run",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"call", "updateMultiCloudRollout", "-d", `{"rollout":"draining","reason":"ok"}`, "--yes", "--out", "--dry-run"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runPlaneCommandIO(c, tc.env, tc.plane, tc.args, strings.NewReader(""), &out)
			if err == nil || !strings.Contains(err.Error(), "standalone --dry-run") {
				t.Fatalf("%s: want standalone --dry-run integrity error, got %v (stdout=%s)", tc.name, err, out.String())
			}
		})
	}

	const canarySecret = "sk-canary-secret-never-echo-98765"
	for _, tc := range []struct {
		name  string
		plane opsPlane
		env   config.OGCTLEntrypoint
		args  []string
	}{
		{
			name:  "generic call extra arg before sensitive json body",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"call", "updateMultiCloudRollout", "stray", "-d", `{"api_key":"` + canarySecret + `","reason":"ok"}`, "--yes"},
		},
		{
			name:  "multi-cloud update extra arg containing sensitive value",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason", "planned", canarySecret, "--dry-run"},
		},
		{
			name:  "multi-cloud status extra arg containing sensitive value",
			plane: planePlatform,
			env:   platformEnv,
			args:  []string{"multi-cloud", "status", canarySecret},
		},
		{
			name:  "tenant reclaimable extra arg containing sensitive value",
			plane: planeTenant,
			env:   tenantEnv,
			args:  []string{"reclaimable", "--all-targets", canarySecret},
		},
		{
			name:  "tenant wait extra arg containing sensitive value",
			plane: planeTenant,
			env:   tenantEnv,
			args:  []string{"wait", "op_1", canarySecret},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runPlaneCommandIO(c, tc.env, tc.plane, tc.args, strings.NewReader(""), &out)
			if err == nil {
				t.Fatalf("%s: expected error for unexpected positional arguments", tc.name)
			}
			if strings.Contains(err.Error(), canarySecret) || strings.Contains(out.String(), canarySecret) {
				t.Fatalf("%s: error or stdout echoed sensitive input: err=%v stdout=%s", tc.name, err, out.String())
			}
		})
	}

	if hitCount.Load() != 0 {
		t.Fatalf("swallowed --dry-run and positional-arg rejections must send 0 HTTP requests, got %d", hitCount.Load())
	}

	var out bytes.Buffer
	if err := runPlaneCommandIO(c, platformEnv, planePlatform, []string{
		"call", "--dry-run", "--", "getMultiCloudRollout",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("real -- terminator before operationId with --dry-run should be accepted: %v", err)
	}
	if hitCount.Load() != 0 {
		t.Fatalf("dry-run with real -- terminator must send 0 HTTP requests, got %d", hitCount.Load())
	}

	out.Reset()
	if err := runPlaneCommandIO(c, platformEnv, planePlatform, []string{
		"multi-cloud", "update", "--rollout", "draining", "--yes", "--reason=--dry-run", "--",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("explicit --reason=--dry-run syntax with trailing -- terminator should be accepted: %v", err)
	}
	out.Reset()
	if err := runPlaneCommandIO(c, platformEnv, planePlatform, []string{
		"call", "updateMultiCloudRollout", "-d", `{"rollout":"draining","reason":"ok"}`, "--yes", "--idempotency-key=--dry-run",
	}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("explicit --idempotency-key=--dry-run syntax should be accepted: %v", err)
	}
	if hitCount.Load() != 2 {
		t.Fatalf("expected 2 valid --flag=value requests, got %d", hitCount.Load())
	}
}
