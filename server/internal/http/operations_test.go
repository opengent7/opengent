package http

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/api"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/http/opmeta"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func loadSpecMetadataFromSpec() (specMetadata, error) {
	return loadSpecMetadataFromSpecWithLimits(nil)
}

func loadSpecMetadataFromSpecWithLimits(exactLimits map[string]int64) (specMetadata, error) {
	spec, err := gen.GetSpec()
	if err != nil {
		return specMetadata{}, fmt.Errorf("load embedded spec: %w", err)
	}
	if spec.Paths != nil {
		const maxExactFloatInt64 = int64(1) << 53
		for path, item := range spec.Paths.Map() {
			if item == nil {
				continue
			}
			ginP := opmeta.BaseURL + opmeta.GinPath(path)
			for method, op := range item.Operations() {
				if op == nil {
					continue
				}
				route := method + " " + ginP
				if exact, ok := exactLimits[route]; ok && exact > maxExactFloatInt64 {
					op.Extensions["x-max-body-bytes"] = exact
				}
			}
		}
	}
	meta, err := opmeta.ExtractFromSpec(spec)
	if err != nil {
		return specMetadata{}, err
	}
	return specMetadataFromOpMeta(meta), nil
}

func specMetadataFromOpMeta(meta opmeta.SpecMetadata) specMetadata {
	ops := make(map[string]operation, len(meta.Ops))
	for name, op := range meta.Ops {
		ops[name] = operation{
			id:            op.ID,
			route:         op.Route,
			public:        op.Public,
			tenant:        op.Tenant,
			write:         op.Write,
			resourceType:  op.ResourceType,
			resourceParam: op.ResourceParam,
		}
	}
	return specMetadata{ops: ops, limits: maps.Clone(meta.Limits)}
}

func TestGeneratedSpecMetadataMatchesOpenAPI(t *testing.T) {
	fromYAML, err := opmeta.LoadFromYAML(api.OpenAPIYAML)
	if err != nil {
		t.Fatalf("opmeta.LoadFromYAML: %v", err)
	}
	yamlMeta := specMetadataFromOpMeta(fromYAML)
	if len(yamlMeta.ops) == 0 {
		t.Fatal("YAML OpenAPI spec produced zero operations")
	}
	if len(yamlMeta.limits) == 0 {
		t.Fatal("YAML OpenAPI spec produced zero x-max-body-bytes limits")
	}

	gotOps, err := loadOperations()
	if err != nil {
		t.Fatalf("loadOperations: %v", err)
	}
	gotLimits, err := bodyLimits()
	if err != nil {
		t.Fatalf("bodyLimits: %v", err)
	}

	if !reflect.DeepEqual(gotOps, yamlMeta.ops) {
		for _, name := range slices.Sorted(maps.Keys(yamlMeta.ops)) {
			got, ok := gotOps[name]
			if !ok {
				t.Errorf("generated operations missing %q (run `make gen`)", name)
			} else if got != yamlMeta.ops[name] {
				t.Errorf("generated operation %q = %+v, live = %+v (run `make gen`)", name, got, yamlMeta.ops[name])
			}
		}
		for _, name := range slices.Sorted(maps.Keys(gotOps)) {
			if _, ok := yamlMeta.ops[name]; !ok {
				t.Errorf("generated operations has stale %q (run `make gen`)", name)
			}
		}
		t.Fatalf("generatedOperations in operations_gen.go drifted from server/api/openapi.yaml (got %d ops, live %d ops); run `make gen`", len(gotOps), len(yamlMeta.ops))
	}

	if !reflect.DeepEqual(gotLimits, yamlMeta.limits) {
		t.Fatalf("generatedBodyLimits in operations_gen.go drifted from server/api/openapi.yaml;\ngot:  %v\nlive: %v\nrun `make gen`", gotLimits, yamlMeta.limits)
	}

	live, err := loadSpecMetadataFromSpecWithLimits(fromYAML.Limits)
	if err != nil {
		t.Fatalf("loadSpecMetadataFromSpec: %v", err)
	}
	if !reflect.DeepEqual(yamlMeta, live) {
		t.Fatalf("opmeta.LoadFromYAML(api.OpenAPIYAML) diverged from gen.GetSpec() + opmeta.ExtractFromSpec")
	}
}

func TestLoadOperationsAndBodyLimitsReturnDefensiveCopies(t *testing.T) {
	ops1, err := loadOperations()
	if err != nil {
		t.Fatalf("loadOperations: %v", err)
	}
	origCount := len(ops1)
	origHealth := ops1["GetHealth"]
	ops1["GetHealth"] = operation{id: "mutated"}
	ops1["InjectedOp"] = operation{id: "injected"}
	delete(ops1, "Login")

	ops2, err := loadOperations()
	if err != nil {
		t.Fatalf("second loadOperations: %v", err)
	}
	if len(ops2) != origCount {
		t.Fatalf("ops count mutated: got %d, want %d", len(ops2), origCount)
	}
	if ops2["GetHealth"] != origHealth {
		t.Fatalf("GetHealth mutated: got %+v, want %+v", ops2["GetHealth"], origHealth)
	}
	if _, ok := ops2["InjectedOp"]; ok {
		t.Fatal("InjectedOp leaked into precompiled operations")
	}
	if _, ok := ops2["Login"]; !ok {
		t.Fatal("Login deletion leaked into precompiled operations")
	}

	limits1, err := bodyLimits()
	if err != nil {
		t.Fatalf("bodyLimits: %v", err)
	}
	origLimitCount := len(limits1)
	var sampleRoute string
	var sampleLimit int64
	for route, lim := range limits1 {
		sampleRoute, sampleLimit = route, lim
		break
	}
	limits1[sampleRoute] = 1
	limits1["POST /api/v1/injected"] = 999

	limits2, err := bodyLimits()
	if err != nil {
		t.Fatalf("second bodyLimits: %v", err)
	}
	if len(limits2) != origLimitCount || limits2[sampleRoute] != sampleLimit {
		t.Fatalf("bodyLimits mutation leaked: got %v", limits2)
	}
	if _, ok := limits2["POST /api/v1/injected"]; ok {
		t.Fatal("injected limit leaked into precompiled bodyLimits")
	}
}

func TestHTTPProductionFilesDoNotParseOpenAPISpec(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	forbiddenImports := map[string]bool{
		"github.com/getkin/kin-openapi/openapi3":   true,
		"github.com/opengent7/opengent/server/api": true,
	}
	forbiddenCalls := map[string]map[string]bool{
		"gen":    {"GetSpec": true},
		"opmeta": {"ExtractFromSpec": true, "LoadFromYAML": true, "RewriteActionPaths": true},
	}

	fset := token.NewFileSet()
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		pkgAliases := map[string]string{}
		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote import %s: %v", name, imp.Path.Value, err)
			}
			if forbiddenImports[importPath] {
				t.Errorf("%s imports forbidden runtime OpenAPI package %q", name, importPath)
			}
			alias := filepath.Base(importPath)
			if imp.Name != nil && imp.Name.Name == "." &&
				(importPath == "github.com/opengent7/opengent/server/internal/http/gen" ||
					importPath == "github.com/opengent7/opengent/server/internal/http/opmeta") {
				t.Errorf("%s uses disallowed dot import for %q", name, importPath)
			}
			if imp.Name != nil && imp.Name.Name != "_" && imp.Name.Name != "." {
				alias = imp.Name.Name
			}
			switch importPath {
			case "github.com/opengent7/opengent/server/internal/http/gen":
				pkgAliases[alias] = "gen"
			case "github.com/opengent7/opengent/server/internal/http/opmeta":
				pkgAliases[alias] = "opmeta"
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			canonical, ok := pkgAliases[ident.Name]
			if !ok {
				return true
			}
			if forbiddenCalls[canonical][sel.Sel.Name] {
				pos := fset.Position(sel.Pos())
				t.Errorf("%s:%d references %s.%s in production code; startup must use precompiled operations_gen.go",
					name, pos.Line, canonical, sel.Sel.Name)
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("expected to inspect at least one non-test Go file in internal/http")
	}
}

func TestNewHandlerColdPathDoesNotParseOpenAPI(t *testing.T) {
	const coldProbeEnv = "OPENGENT_TEST_COLD_NEW_HANDLER_PROBE"
	if os.Getenv(coldProbeEnv) != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable: %v", err)
		}
		cmd := exec.Command(exe, "-test.run=^TestNewHandlerColdPathDoesNotParseOpenAPI$", "-test.count=1")
		cmd.Env = append(os.Environ(), coldProbeEnv+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cold-process NewHandler probe failed: %v\n%s", err, out)
		}
		return
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tr := i18n.MustNew()
	opts := Options{
		Authenticator: stubAuth{id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}},
		Tenants:       stubTenants{scope: tenant.Scope{TenantID: "tnt_1", Role: "tenant_admin"}},
		Translator:    tr,
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	h, err := NewHandler(logger, &handler.API{}, opts)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	allocCount := after.Mallocs - before.Mallocs
	allocBytes := after.TotalAlloc - before.TotalAlloc
	if allocCount > 100_000 || allocBytes > 16<<20 {
		t.Fatalf("cold first NewHandler allocated %d objects / %d bytes (want <= 100000 objects and <= 16 MiB; OpenAPI YAML parsing allocates ~1.57M objects / ~105 MiB)",
			allocCount, allocBytes)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/livez", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/livez status = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/v1/projects status = %d, want 401", rec.Code)
	}

	oversized := bytes.Repeat([]byte("a"), 16385)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/model-gateway/pii:test", bytes.NewReader(oversized))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set(TenantHeader, "tnt_1")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST /api/v1/model-gateway/pii:test (>16384B) status = %d, want 413 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestAuditResourceType(t *testing.T) {
	if got := opmeta.AuditResourceType("break-glass", "ApproveBreakGlassGrant"); got != "break_glass" {
		t.Fatalf("break-glass resource type = %q, want break_glass", got)
	}
	if got := opmeta.AuditResourceType("instance-classes", "CreateInstanceClass"); got != "instance_class" {
		t.Fatalf("instance-classes resource type = %q, want instance_class", got)
	}
	ops, err := loadOperations()
	if err != nil {
		t.Fatal(err)
	}
	for name, op := range ops {
		if !op.write {
			continue
		}
		if op.resourceType == "" {
			t.Errorf("write operation %s has empty audit resourceType", name)
		}
		if op.resourceType == "break_glas" || op.resourceType == "instance_classe" {
			t.Errorf("write operation %s has truncated audit resourceType %q", name, op.resourceType)
		}
		if op.resourceType == "custom_image" && (op.resourceParam == "build" || op.resourceParam == "revision") {
			t.Errorf("write operation %s mixes resourceType custom_image with sub-resource param %q", name, op.resourceParam)
		}
		if op.resourceType == "project" && op.resourceParam == "user" {
			t.Errorf("write operation %s mixes resourceType project with user param", name)
		}
	}
	wantOps := map[string]struct {
		resourceType  string
		resourceParam string
	}{
		"CancelCustomImageBuild":                {"custom_image_build", "build"},
		"WaiveCustomImageBuildScan":             {"custom_image_build", "build"},
		"RescanCustomImageBuild":                {"custom_image_build", "build"},
		"ApproveCustomImageRevision":            {"custom_image", "custom_image"},
		"RejectCustomImageRevision":             {"custom_image", "custom_image"},
		"UpdateProjectMember":                   {"project", "project"},
		"RemoveProjectMember":                   {"project", "project"},
		"UpdateModelGatewayProvider":            {"model_gateway_provider", "provider"},
		"UpdateAlertChannel":                    {"alert_channel", "channel"},
		"UpdateTenantOtlpExporter":              {"otlp_exporter", "exporter"},
		"ApproveModelGatewayProviderPluginEval": {"model_gateway_provider_plugin", "plugin"},
		"InstallModelGatewayProviderPlugin":     {"model_gateway_provider_plugin", ""},
		"EnableModelGatewayPlugin":              {"model_gateway_plugin", "plugin"},
		"AllowModelGatewayPlugin":               {"model_gateway_plugin", "plugin"},
	}
	for name, want := range wantOps {
		op, ok := ops[name]
		if !ok {
			t.Fatalf("missing OpenAPI operation %q", name)
		}
		if op.resourceType != want.resourceType || op.resourceParam != want.resourceParam {
			t.Errorf("%s = (%q, %q), want (%q, %q)", name, op.resourceType, op.resourceParam, want.resourceType, want.resourceParam)
		}
	}
}

func TestAuthenticatedWritesDeclareIdempotency(t *testing.T) {
	spec, err := cachedTestSpec()
	if err != nil {
		t.Fatal(err)
	}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			if method == "GET" || method == "HEAD" || (op.Security != nil && len(*op.Security) == 0) {
				continue
			}
			found := false
			for _, p := range append(item.Parameters, op.Parameters...) {
				if p.Value.Name == "Idempotency-Key" && p.Value.In == "header" {
					found = true
				}
			}
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			if credentialResponseOperations[name] {
				if found {
					t.Errorf("%s %s returns a credential and must not declare Idempotency-Key", method, path)
				}
				continue
			}
			if !found {
				t.Errorf("%s %s missing Idempotency-Key", method, path)
			}
		}
	}
}

func TestOpenAPIAuditClassificationInvariants(t *testing.T) {
	ops, err := loadOperations()
	if err != nil {
		t.Fatal(err)
	}

	documentedSelfAudited := map[string]string{
		"Login":                        "service audits login success/failure with lockout protection",
		"RefreshToken":                 "service audits refresh/reuse detection directly",
		"Logout":                       "service audits session revocation directly",
		"ExchangeNativeAuthorization":  "service audits native PKCE token exchange directly",
		"PreviewInvitation":            "read-like anonymous invitation preview",
		"GetOIDCVerificationInfo":      "read-like anonymous OIDC verification info",
		"CompleteOIDCLogin":            "service audits SSO v2 login completion and failures directly",
		"AcceptInvitation":             "service audits invitation acceptance directly",
		"VerifyOIDCEmail":              "service audits OIDC email verification directly",
		"Signup":                       "service audits public signup with rate-limit protection",
		"VerifySignup":                 "service audits signup verification directly",
		"RenderCustomImageSpec":        "stateless pure-render dry-run preview (no DB mutation)",
		"EvaluateModelGatewayPolicies": "stateless policy simulation preview (no DB mutation)",
		"PreviewDeleteInstances":       "stateless batch delete impact dry-run preview (no DB mutation)",
		"SimulateModelGatewayRouting":  "stateless model gateway routing dry-run simulation (no DB mutation)",
		"PreviewTenantT3Policy":        "stateless template policy preview or service-audited sensitive instance policy preview",
	}

	for opName := range selfAudited {
		if _, ok := ops[opName]; !ok {
			t.Errorf("selfAudited references nonexistent OpenAPI operation %q", opName)
		}
		if reason := strings.TrimSpace(documentedSelfAudited[opName]); reason == "" {
			t.Errorf("selfAudited operation %q lacks explicit exemption rationale in TestOpenAPIAuditClassificationInvariants", opName)
		}
	}
	for opName := range documentedSelfAudited {
		if !selfAudited[opName] {
			t.Errorf("stale documentedSelfAudited entry %q is no longer in selfAudited", opName)
		}
	}

	for opName, op := range ops {
		if !op.write || selfAudited[opName] {
			continue
		}
		if op.id == "" {
			t.Errorf("write operation %s has empty camelCase audit action id", opName)
		}
		if op.resourceType == "" {
			t.Errorf("write operation %s has empty audit resourceType", opName)
		}
	}
}

func TestPublicAuthEndpointsDeclareRateLimitResponse(t *testing.T) {
	spec, err := cachedTestSpec()
	if err != nil {
		t.Fatal(err)
	}
	rateLimited429 := map[string]bool{
		"getSSORoute":                 true,
		"login":                       true,
		"getOIDCVerificationInfo":     true,
		"verifyOIDCEmail":             true,
		"completeOIDCLogin":           true,
		"refreshToken":                true,
		"logout":                      true,
		"signup":                      true,
		"verifySignup":                true,
		"previewInvitation":           true,
		"acceptInvitation":            true,
		"exchangeNativeAuthorization": true,
		"oidcCallback":                true,
		"completeMcpOAuthCallback":    true,
		"issueRegistryToken":          true,
	}
	rateLimitedRedirect := map[string]bool{
		"oidcAuthorize": true,
	}
	nonAuthPublicReads := map[string]string{
		"getHealth":               "health check probe",
		"getSignupOptions":        "static deployment signup mode read",
		"getBrandAsset":           "immutable public brand asset read",
		"getDesktopReleasePolicy": "public desktop update manifest read",
		"getPublicBranding":       "public login-page branding read",
	}

	seen := map[string]bool{}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			if op.Security == nil || len(*op.Security) != 0 {
				continue
			}
			id := strings.ToLower(op.OperationID[:1]) + op.OperationID[1:]
			seen[id] = true
			switch {
			case rateLimited429[id]:
				if op.Responses == nil || op.Responses.Value("429") == nil {
					t.Errorf("public auth operation %s (%s %s) must declare a 429 Error response in openapi.yaml", id, method, path)
				}
			case rateLimitedRedirect[id]:
				if op.Responses == nil || op.Responses.Value("302") == nil {
					t.Errorf("public redirect auth operation %s (%s %s) must declare 302 response", id, method, path)
				}
			case nonAuthPublicReads[id] != "":
			default:
				t.Errorf("unclassified public operation %s (%s %s): add rate limiting + 429 response or document non-auth exemption in TestPublicAuthEndpointsDeclareRateLimitResponse", id, method, path)
			}
		}
	}
	for id := range rateLimited429 {
		if !seen[id] {
			t.Errorf("stale rateLimited429 entry %q", id)
		}
	}
	for id := range rateLimitedRedirect {
		if !seen[id] {
			t.Errorf("stale rateLimitedRedirect entry %q", id)
		}
	}
	for id := range nonAuthPublicReads {
		if !seen[id] {
			t.Errorf("stale nonAuthPublicReads entry %q", id)
		}
	}
}

func TestAuditResourceTypeMatchesServiceAuditEntries(t *testing.T) {
	ops, err := loadOperations()
	if err != nil {
		t.Fatal(err)
	}
	byAction := map[string]struct {
		name string
		op   operation
	}{}
	for name, op := range ops {
		if !op.write || selfAudited[name] {
			continue
		}
		byAction[op.id] = struct {
			name string
			op   operation
		}{name: name, op: op}
	}

	recorded := map[string]map[string]bool{}
	addRecorded := func(action, resourceType string) {
		if action == "" || resourceType == "" {
			return
		}
		if recorded[action] == nil {
			recorded[action] = map[string]bool{}
		}
		recorded[action][resourceType] = true
	}

	dirs := []string{
		filepath.Join("..", "service"),
		filepath.Join("..", "eval"),
	}
	fset := token.NewFileSet()
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, filepath.Join(dir, ent.Name()), nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", ent.Name(), err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CompositeLit:
					sel, ok := node.Type.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Entry" {
						return true
					}
					var action, resType string
					for _, elt := range node.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						ident, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						lit, ok := kv.Value.(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							continue
						}
						val, err := strconv.Unquote(lit.Value)
						if err != nil {
							continue
						}
						switch ident.Name {
						case "Action":
							action = val
						case "ResourceType":
							resType = val
						}
					}
					addRecorded(action, resType)
				case *ast.CallExpr:
					sel, ok := node.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "recordAudit" || len(node.Args) < 6 {
						return true
					}
					actionLit, ok1 := node.Args[4].(*ast.BasicLit)
					resLit, ok2 := node.Args[5].(*ast.BasicLit)
					if !ok1 || !ok2 || actionLit.Kind != token.STRING || resLit.Kind != token.STRING {
						return true
					}
					action, err1 := strconv.Unquote(actionLit.Value)
					resType, err2 := strconv.Unquote(resLit.Value)
					if err1 == nil && err2 == nil {
						addRecorded(action, resType)
					}
				}
				return true
			})
		}
	}

	if len(recorded) < 50 {
		t.Fatalf("expected >= 50 service/eval audit actions, scanned %d", len(recorded))
	}

	intentionalDifferences := map[string]string{
		"revokeBreakGlassGrant":  "break_glass",
		"connectBreakGlassGrant": "break_glass",
	}

	for action, types := range recorded {
		meta, ok := byAction[action]
		if !ok {
			continue
		}
		if wantHTTP, exempted := intentionalDifferences[action]; exempted && meta.op.resourceType == wantHTTP {
			continue
		}
		if types[meta.op.resourceType] {
			continue
		}
		want := make([]string, 0, len(types))
		for rt := range types {
			want = append(want, rt)
		}
		slices.Sort(want)
		t.Errorf("operation %s (action %q): HTTP failure-audit resourceType=%q does not match service audit ResourceType %v",
			meta.name, action, meta.op.resourceType, want)
	}
}

func TestStreamingUploadsExemptFromBufferedIdempotency(t *testing.T) {
	spec, err := cachedTestSpec()
	if err != nil {
		t.Fatal(err)
	}
	ops, err := loadOperations()
	if err != nil {
		t.Fatal(err)
	}
	for name := range streamingIdempotentOperations {
		if _, ok := ops[name]; !ok {
			t.Errorf("stale streamingIdempotentOperations entry %q", name)
		}
	}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			if method == http.MethodGet || method == http.MethodHead || op.RequestBody == nil || op.RequestBody.Value == nil {
				continue
			}
			if op.RequestBody.Value.Content.Get("application/octet-stream") == nil {
				continue
			}
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			if !streamingIdempotentOperations[name] && !credentialResponseOperations[name] && !transientProbeOperations[name] {
				t.Errorf("%s %s (%s) accepts application/octet-stream and must be exempt from buffered idempotencyWrites", method, path, name)
			}
		}
	}
}

func TestValidateMCPDeliveryModeCoversGatewayRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ops, err := loadOperations()
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, opName := range []string{
		"CreateMcpServer",
		"UpdateMcpServer",
		"UpdateMcpServerConfig",
		"CreateGatewayMcpServer",
		"UpdateGatewayMcpServer",
	} {
		op, ok := ops[opName]
		if !ok {
			t.Fatalf("missing operation %s", opName)
		}
		method, path, ok := strings.Cut(op.route, " ")
		if !ok {
			t.Fatalf("unexpected route %q for %s", op.route, opName)
		}
		r := gin.New()
		r.Use(validateMCPDeliveryModeJSON(ops, logger, func(c *gin.Context, _ *slog.Logger, e *errs.Error) {
			c.AbortWithStatusJSON(e.Status(), e.ToBody(""))
		}))
		r.Handle(method, path, func(c *gin.Context) {
			c.Status(http.StatusOK)
		})

		reqPath := strings.NewReplacer(":mcp", "mcp_1", ":id", "mcp_1").Replace(path)
		for _, tc := range []struct {
			name string
			body string
			want int
		}{
			{"null_delivery_mode", `{"delivery_mode":null}`, http.StatusBadRequest},
			{"nested_delivery_mode", `{"remote":{"url":"https://example.com","delivery_mode":"gateway"}}`, http.StatusBadRequest},
			{"valid_body", `{"name":"ok","remote":{"url":"https://example.com"}}`, http.StatusOK},
		} {
			req := httptest.NewRequest(method, reqPath, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Errorf("%s %s: status=%d, want %d (body=%s)", opName, tc.name, w.Code, tc.want, w.Body.String())
			}
		}
	}
}
