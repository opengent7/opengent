package http

import (
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/http/gen"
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
