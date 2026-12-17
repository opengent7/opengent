package http

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestBodyLimits(t *testing.T) {
	limits, err := bodyLimits()
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{
		"POST /api/v1/skills/:skill/versions",
		"POST /api/v1/skills/_actions/probe",
		"POST /api/v1/skills/_actions/import",
		"POST /api/v1/agent-plugins/:plugin/versions",
	} {
		if limits[route] < 10<<20 {
			t.Fatalf("%s must allow 10 MiB packages: %v", route, limits)
		}
	}
	if _, ok := limits["POST /api/v1/skills"]; ok {
		t.Fatal("other operations use the default limit")
	}
	if got := ginPath("/a/{x}/b/{y_z}/_actions/c"); got != "/a/:x/b/:y_z/_actions/c" {
		t.Fatalf("gin path: %s", got)
	}
}

func TestAuditResourceType(t *testing.T) {
	if got := auditResourceType("break-glass", "ApproveBreakGlassGrant"); got != "break_glass" {
		t.Fatalf("break-glass resource type = %q, want break_glass", got)
	}
	if got := auditResourceType("instance-classes", "CreateInstanceClass"); got != "instance_class" {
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
	spec, err := gen.GetSpec()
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

// TestOpenAPIAuditClassificationInvariants enforces Track C2: every selfAudited exemption must
// match an actual OpenAPI operation with an explicit justification, and every audited write
// operation must resolve to a non-empty camelCase action ID and non-empty resourceType.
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

// TestPublicAuthEndpointsDeclareRateLimitResponse enforces AUTH-02 at Layer 2/3:
// every public (security: []) OpenAPI operation must be classified either as a
// rate-limited auth/credential boundary (declaring a 429 response, except browser
// redirect oidcAuthorize which redirects with sso_error=rate_limited) or as an
// explicitly exempted public read/probe endpoint.
func TestPublicAuthEndpointsDeclareRateLimitResponse(t *testing.T) {
	spec, err := gen.GetSpec()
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

// TestAuditResourceTypeMatchesServiceAuditEntries enforces that failure-audit
// resource types inferred by HTTP middleware match the service/eval success-audit
// resource types for every write OpenAPI operation whose action ID matches.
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

	// Grant-scoped break-glass routes carry a grant ID in the HTTP path, so HTTP
	// failure-audit uses resourceType="break_glass" before the grant is resolved
	// to its target instance (success audit logs resourceType="instance" with grant_id).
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

// TestStreamingUploadsExemptFromBufferedIdempotency enforces that binary
// octet-stream write endpoints are never buffered in memory by idempotencyWrites.
func TestStreamingUploadsExemptFromBufferedIdempotency(t *testing.T) {
	spec, err := gen.GetSpec()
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

// TestValidateMCPDeliveryModeCoversGatewayRoutes verifies that both direct and
// gateway MCP write routes reject explicit null or nested remote.delivery_mode.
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
