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

	// Dry-run must not send network traffic or leak token.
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

	// Manifest file + version override + --no-auto-verify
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

	// Validation and plane isolation guards.
	if err := runPlaneCommandIO(c, env, planePlatform, []string{"runtime", "register", "--from-image", "repo/runtime:latest"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "--from-image") {
		t.Fatalf("expected digest validation error, got %v", err)
	}
	if err := runPlaneCommandIO(c, env, planeTenant, []string{"runtime", "register", "--from-image", digestRef}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "platform command") {
		t.Fatalf("expected tenant plane rejection, got %v", err)
	}
}
