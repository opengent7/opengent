package opmeta

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func TestTenantSourceGoIdent(t *testing.T) {
	tests := []struct {
		name    string
		src     TenantSource
		want    string
		wantErr bool
	}{
		{name: "none", src: TenantNone, want: "tenantNone"},
		{name: "header", src: TenantFromHeader, want: "tenantFromHeader"},
		{name: "path", src: TenantFromPath, want: "tenantFromPath"},
		{name: "invalid_negative", src: TenantSource(-1), wantErr: true},
		{name: "invalid_out_of_range", src: TenantSource(99), wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.src.GoIdent()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("GoIdent(%d) = %q, want error", tc.src, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("GoIdent(%d) error: %v", tc.src, err)
			}
			if got != tc.want {
				t.Fatalf("GoIdent(%d) = %q, want %q", tc.src, got, tc.want)
			}
		})
	}
}

func TestGinPath(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "", want: ""},
		{in: "/health", want: "/health"},
		{in: "/projects/{project}", want: "/projects/:project"},
		{in: "/projects/{project}/instances/{instance}", want: "/projects/:project/instances/:instance"},
		{in: "/instances/{instance}/_actions/wake", want: "/instances/:instance/_actions/wake"},
		{in: "/unclosed/{param", want: "/unclosed/{param"},
		{in: "/empty/{}", want: "/empty/:"},
	}
	for _, tc := range tests {
		if got := GinPath(tc.in); got != tc.want {
			t.Errorf("GinPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAuditResourceParamAndType(t *testing.T) {
	paramTests := []struct {
		opID     string
		fallback string
		want     string
	}{
		{opID: "ApproveCustomImageRevision", fallback: "revision", want: "custom_image"},
		{opID: "RejectCustomImageRevision", fallback: "revision", want: "custom_image"},
		{opID: "UpdateProjectMember", fallback: "user", want: "project"},
		{opID: "RemoveProjectMember", fallback: "user", want: "project"},
		{opID: "RevokeServiceAccountKey", fallback: "key", want: "service_account"},
		{opID: "ApproveAgentPluginVersion", fallback: "version", want: "plugin"},
		{opID: "DestroyTargetReclaimablePlacement", fallback: "placement", want: "target"},
		{opID: "GetProject", fallback: "project", want: "project"},
		{opID: "ListProjects", fallback: "", want: ""},
	}
	for _, tc := range paramTests {
		if got := AuditResourceParam(tc.opID, tc.fallback); got != tc.want {
			t.Errorf("AuditResourceParam(%q, %q) = %q, want %q", tc.opID, tc.fallback, got, tc.want)
		}
	}

	typeTests := []struct {
		tag  string
		opID string
		want string
	}{
		{tag: "break-glass", opID: "ApproveBreakGlassGrant", want: "break_glass"},
		{tag: "instance-classes", opID: "CreateInstanceClass", want: "instance_class"},
		{tag: "egress", opID: "CreateEgressRule", want: "egress_rule"},
		{tag: "egress", opID: "ApproveEgressRuleRequest", want: "egress_rule_request"},
		{tag: "egress", opID: "SetEgressPreset", want: "egress_preset"},
		{tag: "domains", opID: "CreateTenantDomain", want: "tenant_domain"},
		{tag: "me", opID: "UpdateMe", want: "user"},
		{tag: "capabilities", opID: "ListCapabilities", want: "capability"},
		{tag: "lifecycle-policies", opID: "SetLifecyclePolicy", want: "lifecycle_policy"},
		{tag: "model-gateway-policies", opID: "CreateModelGatewayPolicy", want: "model_gateway_policy"},
		{tag: "projects", opID: "CreateProject", want: "project"},
		{tag: "custom-images", opID: "CancelCustomImageBuild", want: "custom_image_build"},
		{tag: "settings", opID: "UpdateSystemSettings", want: "system_settings"},
		{tag: "settings", opID: "UpdatePlatformT3Policy", want: "platform_settings"},
	}
	for _, tc := range typeTests {
		if got := AuditResourceType(tc.tag, tc.opID); got != tc.want {
			t.Errorf("AuditResourceType(%q, %q) = %q, want %q", tc.tag, tc.opID, got, tc.want)
		}
	}
}

func TestLoadFromYAMLAndExtractBoundaryMatrix(t *testing.T) {
	t.Run("valid spec covers public, auth, write, read, header/path tenant, action path, tags, and body limits", func(t *testing.T) {
		yamlSpec := `openapi: 3.0.3
info:
  title: test
  version: "1.0"
security:
  - bearerAuth: []
paths:
  /health:
    get:
      operationId: getHealth
      security: []
      responses:
        "200":
          description: ok
    head:
      operationId: headHealth
      security: []
      responses:
        "200":
          description: ok
  /tenants/{tenant}:suspend:
    parameters:
      - name: tenant
        in: path
        required: true
        schema:
          type: string
    post:
      operationId: suspendTenant
      tags: [tenants]
      x-max-body-bytes: 16384
      responses:
        "200":
          description: ok
  /projects/{project}/members/{user}:
    parameters:
      - name: x-opengent-tenant
        in: header
        required: true
        schema:
          type: string
      - name: project
        in: path
        required: true
        schema:
          type: string
    patch:
      operationId: updateProjectMember
      tags: [projects]
      parameters:
        - name: user
          in: path
          required: true
          schema:
            type: string
      responses:
        "200":
          description: ok
  /instances/{instance}/files:
    parameters:
      - name: X-OpenGent-Tenant
        in: header
        required: true
        schema:
          type: string
      - name: instance
        in: path
        required: true
        schema:
          type: string
    put:
      operationId: uploadFile
      tags: [instances]
      x-max-body-bytes: 1073741824
      responses:
        "200":
          description: ok
components:
  securitySchemes:
    bearerAuth:
      type: http
      scheme: bearer
`
		got, err := LoadFromYAML([]byte(yamlSpec))
		if err != nil {
			t.Fatalf("LoadFromYAML: %v", err)
		}
		want := SpecMetadata{
			Ops: map[string]Operation{
				"GetHealth": {
					ID:     "getHealth",
					Route:  "GET /api/v1/health",
					Public: true,
					Tenant: TenantNone,
					Write:  false,
				},
				"HeadHealth": {
					ID:     "headHealth",
					Route:  "HEAD /api/v1/health",
					Public: true,
					Tenant: TenantNone,
					Write:  false,
				},
				"SuspendTenant": {
					ID:            "suspendTenant",
					Route:         "POST /api/v1/tenants/:tenant/_actions/suspend",
					Public:        false,
					Tenant:        TenantFromPath,
					Write:         true,
					ResourceType:  "tenant",
					ResourceParam: "tenant",
				},
				"UpdateProjectMember": {
					ID:            "updateProjectMember",
					Route:         "PATCH /api/v1/projects/:project/members/:user",
					Public:        false,
					Tenant:        TenantFromHeader,
					Write:         true,
					ResourceType:  "project",
					ResourceParam: "project",
				},
				"UploadFile": {
					ID:            "uploadFile",
					Route:         "PUT /api/v1/instances/:instance/files",
					Public:        false,
					Tenant:        TenantFromHeader,
					Write:         true,
					ResourceType:  "instance",
					ResourceParam: "instance",
				},
			},
			Limits: map[string]int64{
				"POST /api/v1/tenants/:tenant/_actions/suspend": 16384,
				"PUT /api/v1/instances/:instance/files":         1073741824,
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("LoadFromYAML mismatch:\ngot:  %+v\nwant: %+v", got, want)
		}
	})

	t.Run("parameter precedence follows item parameters then operation parameters", func(t *testing.T) {
		yamlSpec := `openapi: 3.0.3
info:
  title: test
  version: "1.0"
paths:
  /tenants/{tenant}/items/{item}:
    parameters:
      - name: tenant
        in: path
        required: true
        schema:
          type: string
      - name: item
        in: path
        required: true
        schema:
          type: string
    post:
      operationId: touchTenantItem
      parameters:
        - name: X-OpenGent-Tenant
          in: header
          required: false
          schema:
            type: string
      responses:
        "200":
          description: ok
`
		got, err := LoadFromYAML([]byte(yamlSpec))
		if err != nil {
			t.Fatalf("LoadFromYAML: %v", err)
		}
		op := got.Ops["TouchTenantItem"]
		if op.Tenant != TenantFromHeader || op.ResourceParam != "item" {
			t.Fatalf("unexpected precedence result: %+v", op)
		}
	})

	invalidYAML := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{name: "empty_document", yaml: "   \n", wantSub: "empty document"},
		{name: "malformed_yaml", yaml: "paths: [", wantSub: "load OpenAPI spec"},
		{
			name: "missing_operation_id",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /x:
    get:
      responses: {"200": {description: ok}}
`,
			wantSub: "missing operationId",
		},
		{
			name: "duplicate_operation_id",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /a:
    get:
      operationId: sameOp
      responses: {"200": {description: ok}}
  /b:
    post:
      operationId: SameOp
      responses: {"200": {description: ok}}
`,
			wantSub: "duplicate operationId",
		},
		{
			name: "action_path_collision",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /items/{item}:wake:
    post:
      operationId: wakeA
      responses: {"200": {description: ok}}
  /items/{item}/_actions/wake:
    post:
      operationId: wakeB
      responses: {"200": {description: ok}}
`,
			wantSub: "duplicate internal path",
		},
		{
			name: "zero_body_limit",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /x:
    post:
      operationId: postX
      x-max-body-bytes: 0
      responses: {"200": {description: ok}}
`,
			wantSub: "x-max-body-bytes",
		},
		{
			name: "negative_body_limit",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /x:
    post:
      operationId: postX
      x-max-body-bytes: -10
      responses: {"200": {description: ok}}
`,
			wantSub: "x-max-body-bytes",
		},
		{
			name: "fractional_body_limit",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /x:
    post:
      operationId: postX
      x-max-body-bytes: 12.5
      responses: {"200": {description: ok}}
`,
			wantSub: "x-max-body-bytes",
		},
		{
			name: "string_body_limit",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /x:
    post:
      operationId: postX
      x-max-body-bytes: "1024"
      responses: {"200": {description: ok}}
`,
			wantSub: "x-max-body-bytes",
		},
		{
			name: "tiny_fractional_body_limit",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /x:
    post:
      operationId: postX
      x-max-body-bytes: 16384.000000000001
      responses: {"200": {description: ok}}
`,
			wantSub: "x-max-body-bytes",
		},
		{
			name: "int64_max_plus_one_body_limit",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /x:
    post:
      operationId: postX
      x-max-body-bytes: 9223372036854775808
      responses: {"200": {description: ok}}
`,
			wantSub: "x-max-body-bytes",
		},
		{
			name: "overflow_body_limit",
			yaml: `openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /x:
    post:
      operationId: postX
      x-max-body-bytes: 1e30
      responses: {"200": {description: ok}}
`,
			wantSub: "x-max-body-bytes",
		},
	}
	for _, tc := range invalidYAML {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadFromYAML([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("LoadFromYAML error = %v, want substring %q", err, tc.wantSub)
			}
		})
	}

	t.Run("preserves exact int64 precision above float64 safe integer range", func(t *testing.T) {
		yamlSpec := `openapi: 3.0.3
info: {title: t, version: "1"}
x-limit-anchor: &anchorLimit 9007199254740993
paths:
  /above-f64:
    post:
      operationId: postAboveF64
      x-max-body-bytes: 9007199254740993
      responses: {"200": {description: ok}}
  /max-int64:
    post:
      operationId: postMaxInt64
      x-max-body-bytes: 9223372036854775807
      responses: {"200": {description: ok}}
  /aliased:
    post:
      operationId: postAliased
      x-max-body-bytes: *anchorLimit
      responses: {"200": {description: ok}}
`
		got, err := LoadFromYAML([]byte(yamlSpec))
		if err != nil {
			t.Fatalf("LoadFromYAML: %v", err)
		}
		wantLimits := map[string]int64{
			"POST /api/v1/above-f64": 9007199254740993,
			"POST /api/v1/max-int64": math.MaxInt64,
			"POST /api/v1/aliased":   9007199254740993,
		}
		if !reflect.DeepEqual(got.Limits, wantLimits) {
			t.Fatalf("Limits = %v, want %v", got.Limits, wantLimits)
		}
	})

	t.Run("handles YAML merges at paths/item/op levels, alias keys, local refs, and rejects JSON duplicate keys", func(t *testing.T) {
		yamlSpec := `openapi: 3.0.3
info: {title: t, version: "1"}
x-ext-key: &extKey x-max-body-bytes
x-path-item: &mergedItem
  post:
    operationId: postMergedItem
    x-max-body-bytes: 9007199254740993
    responses: {"200": {description: ok}}
x-paths-map: &mergedPaths
  /from-paths-merge:
    post:
      operationId: postFromPathsMerge
      *extKey: 9223372036854775807
      responses: {"200": {description: ok}}
components:
  x-shared-paths:
    uploadRef:
      post:
        operationId: postRefItem
        x-max-body-bytes: 9007199254740993
        responses: {"200": {description: ok}}
paths:
  <<: *mergedPaths
  /from-item-merge:
    <<: *mergedItem
  /from-ref:
    $ref: "#/components/x-shared-paths/uploadRef"
`
		got, err := LoadFromYAML([]byte(yamlSpec))
		if err != nil {
			t.Fatalf("LoadFromYAML(merges/alias/ref): %v", err)
		}
		wantLimits := map[string]int64{
			"POST /api/v1/from-paths-merge": math.MaxInt64,
			"POST /api/v1/from-item-merge":  9007199254740993,
			"POST /api/v1/from-ref":         9007199254740993,
		}
		if !reflect.DeepEqual(got.Limits, wantLimits) {
			t.Fatalf("Limits = %v, want %v", got.Limits, wantLimits)
		}

		badCases := []struct {
			name string
			raw  string
		}{
			{
				name: "merged_item_tiny_fractional",
				raw: `openapi: 3.0.3
info: {title: t, version: "1"}
x-p: &p
  post:
    operationId: postBad
    x-max-body-bytes: 16384.000000000001
    responses: {"200": {description: ok}}
paths:
  /bad:
    <<: *p
`,
			},
			{
				name: "alias_key_tiny_fractional",
				raw: `openapi: 3.0.3
info: {title: t, version: "1"}
x-k: &k x-max-body-bytes
paths:
  /bad:
    post:
      operationId: postBad
      *k: 16384.000000000001
      responses: {"200": {description: ok}}
`,
			},
			{
				name: "json_duplicate_limit_keys_int_and_float",
				raw:  `{"openapi":"3.0.3","info":{"title":"t","version":"1"},"paths":{"/test":{"post":{"operationId":"test","responses":{"200":{"description":"ok"}},"x-max-body-bytes":123,"x-max-body-bytes":1.5}}}}`,
			},
			{
				name: "json_duplicate_limit_keys_two_ints",
				raw:  `{"openapi":"3.0.3","info":{"title":"t","version":"1"},"paths":{"/test":{"post":{"operationId":"test","responses":{"200":{"description":"ok"}},"x-max-body-bytes":123,"x-max-body-bytes":456}}}}`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := LoadFromYAML([]byte(tc.raw)); err == nil {
					t.Fatalf("LoadFromYAML(%s) succeeded, want error", tc.name)
				}
			})
		}

		validJSON := `{"openapi":"3.0.3","info":{"title":"t","version":"1"},"paths":{"/json-upload":{"post":{"operationId":"jsonUpload","responses":{"200":{"description":"ok"}},"x-max-body-bytes":9007199254740993}}}}`
		gotJSON, err := LoadFromYAML([]byte(validJSON))
		if err != nil {
			t.Fatalf("LoadFromYAML(validJSON): %v", err)
		}
		if gotJSON.Limits["POST /api/v1/json-upload"] != 9007199254740993 {
			t.Fatalf("validJSON limit = %d, want 9007199254740993", gotJSON.Limits["POST /api/v1/json-upload"])
		}

		percentAndSeqSpec := `openapi: 3.0.3
info: {title: t, version: "1"}
components:
  x-items:
    "%75pload":
      post:
        operationId: other
        responses: {"200": {description: ok}}
        x-max-body-bytes: 123
    upload:
      post:
        operationId: upload
        responses: {"200": {description: ok}}
        x-max-body-bytes: 9007199254740993
  x-seq-items:
    - post:
        operationId: seqUpload
        responses: {"200": {description: ok}}
        x-max-body-bytes: 9223372036854775807
paths:
  /u:
    $ref: "#/components/x-items/%75pload"
  /s:
    $ref: "#/components/x-seq-items/0"
`
		gotRef, err := LoadFromYAML([]byte(percentAndSeqSpec))
		if err != nil {
			t.Fatalf("LoadFromYAML(percent+seq ref): %v", err)
		}
		if gotRef.Limits["POST /api/v1/u"] != 9007199254740993 {
			t.Fatalf("percent-encoded ref limit = %d, want 9007199254740993", gotRef.Limits["POST /api/v1/u"])
		}
		if gotRef.Limits["POST /api/v1/s"] != math.MaxInt64 {
			t.Fatalf("sequence-index ref limit = %d, want %d", gotRef.Limits["POST /api/v1/s"], int64(math.MaxInt64))
		}

		percentCollisionBadSpec := `openapi: 3.0.3
info: {title: t, version: "1"}
components:
  x-items:
    "%75pload":
      post:
        operationId: other
        responses: {"200": {description: ok}}
        x-max-body-bytes: 123
    upload:
      post:
        operationId: upload
        responses: {"200": {description: ok}}
        x-max-body-bytes: 16384.000000000001
paths:
  /u:
    $ref: "#/components/x-items/%75pload"
`
		if _, err := LoadFromYAML([]byte(percentCollisionBadSpec)); err == nil {
			t.Fatal("percent-encoded ref pointing to fractional limit succeeded, want error")
		}
	})
}

func TestExtractFromSpecStructuralEdgeCases(t *testing.T) {
	if _, err := ExtractFromSpec(nil); err == nil {
		t.Fatal("ExtractFromSpec(nil) succeeded, want error")
	}
	if err := RewriteActionPaths(nil); err == nil {
		t.Fatal("RewriteActionPaths(nil) succeeded, want error")
	}

	emptyMeta, err := ExtractFromSpec(&openapi3.T{})
	if err != nil {
		t.Fatalf("ExtractFromSpec(empty): %v", err)
	}
	if len(emptyMeta.Ops) != 0 || len(emptyMeta.Limits) != 0 {
		t.Fatalf("expected empty metadata, got %+v", emptyMeta)
	}

	unresolved := &openapi3.T{Paths: openapi3.NewPaths()}
	unresolved.Paths.Set("/broken", &openapi3.PathItem{
		Get: &openapi3.Operation{
			OperationID: "getBroken",
			Parameters:  openapi3.Parameters{{Ref: "#/components/parameters/Missing"}},
		},
	})
	if _, err := ExtractFromSpec(unresolved); err == nil || !strings.Contains(err.Error(), "unresolved parameter") {
		t.Fatalf("unresolved param err = %v, want unresolved parameter error", err)
	}

	for _, bad := range []any{math.NaN(), math.Inf(1), math.Inf(-1), float64(int64(1)<<53) + 2, float64(uint64(1) << 63), int64(0), int64(-1), int(0), "1024"} {
		if _, err := parseMaxBodyBytes(bad); err == nil {
			t.Errorf("parseMaxBodyBytes(%v) succeeded, want error", bad)
		}
	}
	for _, good := range []struct {
		in   any
		want int64
	}{
		{in: int64(1024), want: 1024},
		{in: int64(9007199254740993), want: 9007199254740993},
		{in: int64(math.MaxInt64), want: math.MaxInt64},
		{in: int(4096), want: 4096},
		{in: float64(1 << 53), want: 1 << 53},
	} {
		got, err := parseMaxBodyBytes(good.in)
		if err != nil || got != good.want {
			t.Errorf("parseMaxBodyBytes(%v) = (%d, %v), want (%d, nil)", good.in, got, err, good.want)
		}
	}
}
