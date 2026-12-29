package opmeta

import (
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"gopkg.in/yaml.v3"

	"github.com/opengent7/opengent/server/internal/http/actionpath"
)

const (
	BaseURL      = "/api/v1"
	TenantHeader = "X-OpenGent-Tenant"
)

type TenantSource int

const (
	TenantNone TenantSource = iota
	TenantFromHeader
	TenantFromPath
)

func (s TenantSource) GoIdent() (string, error) {
	switch s {
	case TenantNone:
		return "tenantNone", nil
	case TenantFromHeader:
		return "tenantFromHeader", nil
	case TenantFromPath:
		return "tenantFromPath", nil
	default:
		return "", fmt.Errorf("unknown tenant source: %d", s)
	}
}

type Operation struct {
	ID            string
	Route         string
	Public        bool
	Tenant        TenantSource
	Write         bool
	ResourceType  string
	ResourceParam string
}

type SpecMetadata struct {
	Ops    map[string]Operation
	Limits map[string]int64
}

func LoadFromYAML(raw []byte) (SpecMetadata, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return SpecMetadata{}, fmt.Errorf("load OpenAPI spec: empty document")
	}
	doc, err := openapi3.NewLoader().LoadFromData(raw)
	if err != nil {
		return SpecMetadata{}, fmt.Errorf("load OpenAPI spec: %w", err)
	}
	if err := RewriteActionPaths(doc); err != nil {
		return SpecMetadata{}, err
	}
	rawLimits, err := extractRawMaxBodyBytes(raw)
	if err != nil {
		return SpecMetadata{}, err
	}
	applyRawMaxBodyBytes(doc, rawLimits)
	return ExtractFromSpec(doc)
}

type pathMethodKey struct {
	path   string
	method string
}

func extractRawMaxBodyBytes(raw []byte) (map[pathMethodKey]int64, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("load OpenAPI spec: %w", err)
	}
	root := derefYAMLNode(&doc)
	if root == nil || root.Kind != yaml.MappingNode {
		return nil, nil
	}
	pathsNode := yamlMapLookup(root, "paths")
	if pathsNode == nil || pathsNode.Kind != yaml.MappingNode {
		return nil, nil
	}
	out := make(map[pathMethodKey]int64)
	for i := 0; i+1 < len(pathsNode.Content); i += 2 {
		rawPath := pathsNode.Content[i].Value
		itemNode := derefYAMLNode(pathsNode.Content[i+1])
		if itemNode == nil || itemNode.Kind != yaml.MappingNode {
			continue
		}
		internalPath := actionpath.ToInternal(rawPath)
		for j := 0; j+1 < len(itemNode.Content); j += 2 {
			method := strings.ToUpper(itemNode.Content[j].Value)
			if !isOpenAPIHTTPMethod(method) {
				continue
			}
			opNode := derefYAMLNode(itemNode.Content[j+1])
			if opNode == nil || opNode.Kind != yaml.MappingNode {
				continue
			}
			extNode := yamlMapLookup(opNode, "x-max-body-bytes")
			if extNode == nil {
				continue
			}
			val, err := parseMaxBodyBytesYAMLNode(extNode)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, internalPath, err)
			}
			out[pathMethodKey{path: internalPath, method: method}] = val
		}
	}
	return out, nil
}

func applyRawMaxBodyBytes(doc *openapi3.T, rawLimits map[pathMethodKey]int64) {
	if doc == nil || doc.Paths == nil || len(rawLimits) == 0 {
		return
	}
	for key, val := range rawLimits {
		item := doc.Paths.Value(key.path)
		if item == nil {
			continue
		}
		op := item.GetOperation(key.method)
		if op == nil {
			continue
		}
		if op.Extensions == nil {
			op.Extensions = make(map[string]any, 1)
		}
		op.Extensions["x-max-body-bytes"] = val
	}
}

func derefYAMLNode(n *yaml.Node) *yaml.Node {
	for n != nil {
		switch n.Kind {
		case yaml.DocumentNode:
			if len(n.Content) == 0 {
				return nil
			}
			n = n.Content[0]
		case yaml.AliasNode:
			n = n.Alias
		default:
			return n
		}
	}
	return nil
}

func yamlMapLookup(m *yaml.Node, key string) *yaml.Node {
	m = derefYAMLNode(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	var merged []*yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		v := m.Content[i+1]
		if k.Tag == "!!merge" && k.Value == "<<" {
			merged = append(merged, v)
			continue
		}
		if k.Value == key {
			return derefYAMLNode(v)
		}
	}
	for _, mv := range merged {
		mv = derefYAMLNode(mv)
		if mv == nil {
			continue
		}
		switch mv.Kind {
		case yaml.MappingNode:
			if found := yamlMapLookup(mv, key); found != nil {
				return found
			}
		case yaml.SequenceNode:
			for _, elem := range mv.Content {
				if found := yamlMapLookup(elem, key); found != nil {
					return found
				}
			}
		}
	}
	return nil
}

func isOpenAPIHTTPMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodPut, http.MethodPost, http.MethodDelete,
		http.MethodOptions, http.MethodHead, http.MethodPatch, http.MethodTrace, http.MethodConnect:
		return true
	default:
		return false
	}
}

func parseMaxBodyBytesYAMLNode(n *yaml.Node) (int64, error) {
	n = derefYAMLNode(n)
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
		return 0, fmt.Errorf("x-max-body-bytes must be a positive integer")
	}
	var v int64
	if err := n.Decode(&v); err != nil || v <= 0 {
		return 0, fmt.Errorf("x-max-body-bytes must be a positive integer")
	}
	return v, nil
}

func RewriteActionPaths(doc *openapi3.T) error {
	if doc == nil {
		return fmt.Errorf("rewrite action paths: nil OpenAPI spec")
	}
	if doc.Paths == nil {
		return nil
	}
	pathMap := doc.Paths.Map()
	rewritten := openapi3.NewPathsWithCapacity(len(pathMap))
	rewritten.Extensions = doc.Paths.Extensions
	for _, path := range slices.Sorted(maps.Keys(pathMap)) {
		internalPath := actionpath.ToInternal(path)
		if rewritten.Value(internalPath) != nil {
			return fmt.Errorf("rewrite action paths: duplicate internal path %q", internalPath)
		}
		rewritten.Set(internalPath, pathMap[path])
	}
	doc.Paths = rewritten
	return nil
}

func ExtractFromSpec(spec *openapi3.T) (SpecMetadata, error) {
	if spec == nil {
		return SpecMetadata{}, fmt.Errorf("extract spec metadata: nil OpenAPI spec")
	}
	ops := map[string]Operation{}
	limits := map[string]int64{}
	if spec.Paths == nil {
		return SpecMetadata{Ops: ops, Limits: limits}, nil
	}
	pathMap := spec.Paths.Map()
	for _, path := range slices.Sorted(maps.Keys(pathMap)) {
		item := pathMap[path]
		if item == nil {
			continue
		}
		ginP := BaseURL + GinPath(path)
		itemOps := item.Operations()
		for _, method := range slices.Sorted(maps.Keys(itemOps)) {
			op := itemOps[method]
			if op == nil {
				continue
			}
			if op.OperationID == "" {
				return SpecMetadata{}, fmt.Errorf("%s %s: missing operationId", method, path)
			}
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			if _, exists := ops[name]; exists {
				return SpecMetadata{}, fmt.Errorf("%s %s: duplicate operationId %q", method, path, name)
			}
			route := method + " " + ginP
			o := Operation{
				ID:     strings.ToLower(op.OperationID[:1]) + op.OperationID[1:],
				Route:  route,
				Public: op.Security != nil && len(*op.Security) == 0,
				Write:  method != http.MethodGet && method != http.MethodHead,
			}
			if len(op.Tags) > 0 {
				o.ResourceType = AuditResourceType(op.Tags[0], name)
			}
			params := make(openapi3.Parameters, 0, len(item.Parameters)+len(op.Parameters))
			params = append(params, item.Parameters...)
			params = append(params, op.Parameters...)
			for _, p := range params {
				if p == nil || p.Value == nil {
					return SpecMetadata{}, fmt.Errorf("%s %s: unresolved parameter reference", method, path)
				}
				switch {
				case p.Value.In == openapi3.ParameterInHeader && strings.EqualFold(p.Value.Name, TenantHeader):
					o.Tenant = TenantFromHeader
				case p.Value.In == openapi3.ParameterInPath && p.Value.Name == "tenant":
					o.Tenant = TenantFromPath
				}
				if p.Value.In == openapi3.ParameterInPath {
					o.ResourceParam = p.Value.Name
				}
			}
			o.ResourceParam = AuditResourceParam(name, o.ResourceParam)
			ops[name] = o
			if raw, ok := op.Extensions["x-max-body-bytes"]; ok {
				limit, err := parseMaxBodyBytes(raw)
				if err != nil {
					return SpecMetadata{}, fmt.Errorf("%s %s: %w", method, path, err)
				}
				limits[route] = limit
			}
		}
	}
	return SpecMetadata{Ops: ops, Limits: limits}, nil
}

func parseMaxBodyBytes(raw any) (int64, error) {
	const maxExactFloatInt64 = float64(int64(1) << 53)
	switch v := raw.(type) {
	case int64:
		if v <= 0 {
			return 0, fmt.Errorf("x-max-body-bytes must be a positive integer")
		}
		return v, nil
	case int:
		if v <= 0 {
			return 0, fmt.Errorf("x-max-body-bytes must be a positive integer")
		}
		return int64(v), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || math.Trunc(v) != v || v > maxExactFloatInt64 {
			return 0, fmt.Errorf("x-max-body-bytes must be a positive integer")
		}
		return int64(v), nil
	default:
		return 0, fmt.Errorf("x-max-body-bytes must be a positive integer")
	}
}

func GinPath(p string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(p, '{')
		if i < 0 {
			b.WriteString(p)
			return b.String()
		}
		j := strings.IndexByte(p[i:], '}')
		if j < 0 {
			b.WriteString(p)
			return b.String()
		}
		b.WriteString(p[:i] + ":" + p[i+1:i+j])
		p = p[i+j+1:]
	}
}

func AuditResourceParam(operationID, fallback string) string {
	switch operationID {
	case "ApproveCustomImageRevision", "RejectCustomImageRevision":
		return "custom_image"
	case "UpdateProjectMember", "RemoveProjectMember":
		return "project"
	case "RevokeServiceAccountKey":
		return "service_account"
	case "ApproveAgentPluginVersion":
		return "plugin"
	case "DestroyTargetReclaimablePlacement":
		return "target"
	default:
		return fallback
	}
}

func AuditResourceType(tag, operationID string) string {
	switch operationID {
	case "CreateRuntimeRollout", "ListRuntimeRollouts", "GetRuntimeRollout", "PauseRuntimeRollout", "ResumeRuntimeRollout", "CancelRuntimeRollout", "PromoteRuntimeRollout", "RollbackRuntimeRollout":
		return "runtime_rollout"
	case "RefreshToken", "Logout", "ListMySessions", "RevokeMySession":
		return "session"
	case "ListTargetNodes", "DeleteTargetNode", "CordonNode", "UncordonNode", "DrainNode":
		return "node"
	case "ListCapabilityAssignments", "SetCapabilityAssignment":
		return "capability_assignment"
	case "ListInstanceCapabilities", "SetInstanceCapabilities":
		return "instance"
	case "GetOperation", "CancelOperation":
		return "operation"
	case "ListMyNotifications", "MarkNotificationRead", "MarkAllNotificationsRead":
		return "notification"
	case "CreateMyAPIToken", "RevokeMyAPIToken":
		return "api_token"
	case "CreateNativeAuthorization":
		return "user"
	case "ApproveSignupRequest", "RejectSignupRequest":
		return "signup_request"
	case "CreateRuntimeCliOverride", "DeleteRuntimeCliOverride", "BlockRuntimeCliOverride":
		return "runtime_cli_override"
	case "EnterTenantView", "SetMemberQuotaDefaults", "UpdateModelProviderSettings", "TestModelGatewayPiiMasking", "UpdateTenantAgentPackagePolicy", "GetTenantT3Policy", "UpdateTenantT3Policy", "PreviewTenantT3Policy":
		return "tenant"
	case "SetProjectQuota":
		return "project"
	case "SetMemberQuota":
		return "user"
	case "SetInstanceSecretBindings":
		return "instance"
	case "RevokeInvitation", "InviteTenantMember":
		return "invitation"
	case "UpdateTenantMember", "DisableTenantMember":
		return "user"
	case "CreateBreakGlassGrant", "CreateInstanceShare":
		return "instance"
	case "ListEvalSuites", "CreateEvalSuite", "GetEvalSuite", "SetEvalSuiteCapture":
		return "eval_suite"
	case "ListEvalRuns", "StartEvalRun", "GetEvalRun", "FinishEvalRun":
		return "eval_run"
	case "ClaimEvalTrial", "GetEvalTrial", "DriveEvalTrial", "CompleteEvalTrial", "ListEvalTrialPayloads":
		return "eval_trial"
	case "ListEvalRecordedFixtures", "CreateEvalRecordedFixture", "ApproveEvalRecordedFixture":
		return "eval_recorded_fixture"
	case "UpdatePlan":
		return "plan"
	case "CreateRuntime", "RegisterRuntimeFromImage", "SetDefaultRuntime", "PublishRuntime", "DeprecateRuntime", "BlockRuntime":
		return "runtime_version"
	case "VerifyRuntime":
		return "runtime_verification"
	case "CreateAgentVersion", "PublishAgentVersion", "DeprecateAgentVersion", "BlockAgentVersion", "VerifyAgentVersion", "FetchAgentArtifacts", "UploadAgentArtifact":
		return "agent_version"
	case "UpdateDesktopReleasePolicy":
		return "desktop_channel_policy"
	case "ListTenantAgents", "UpdateTenantAgent", "UpgradeTenantAgentInstances":
		return "tenant_agent"
	case "ListTenantProviders", "UpdateTenantProvider":
		return "tenant_provider"
	case "ListProviderRequests", "CreateProviderRequest", "ApproveProviderRequest", "RejectProviderRequest":
		return "provider_enable_request"
	case "UpdateSystemSettings":
		return "system_settings"
	case "GetPlatformProviderPolicy", "UpdatePlatformProviderPolicy",
		"GetPlatformT3Policy", "UpdatePlatformT3Policy",
		"UpdateAgentPackageSettings", "UpdateImageBuildSettings", "UpdateInstanceLogSettings",
		"UpdateModelGatewaySettings", "UpdateRelaySettings", "UpdateRuntimeRegistrationSettings",
		"UpdateSandboxDriverSettings", "UpdateSandboxInstanceSettings", "UpdateSecretEnvSettings",
		"GetMultiCloudRollout", "UpdateMultiCloudRollout", "ResolveMultiCloudTransition", "ClearMultiCloudFreshCreateGrant":
		return "platform_settings"
	case "GetCustomImageBuild", "CancelCustomImageBuild", "GetCustomImageBuildScan", "WaiveCustomImageBuildScan", "RescanCustomImageBuild", "GetCustomImageBuildLogs":
		return "custom_image_build"
	case "CreateModelGatewayProvider", "GetModelGatewayProvider", "UpdateModelGatewayProvider", "DeleteModelGatewayProvider", "TestModelGatewayProvider", "CheckModelGatewayProviderManagement", "SyncModelGatewayProviderBackendCosts", "SyncModelGatewayProviderModels", "RotateModelGatewayProviderInferenceKey":
		return "model_gateway_provider"
	case "CreateModelGatewayAccount", "GetModelGatewayAccount", "UpdateModelGatewayAccount", "DeleteModelGatewayAccount", "CompleteModelGatewayDeviceSigninCallback", "RefreshModelGatewayAccountUsage":
		return "model_gateway_account"
	case "StartModelGatewayDeviceSignin", "CancelModelGatewayDeviceSignin":
		return "model_gateway_subscription_signin"
	case "CreateModelCatalogEntry", "GetModelCatalogEntry", "UpdateModelCatalogEntry", "DeleteModelCatalogEntry":
		return "model_catalog_entry"
	case "ListAlertChannels", "CreateAlertChannel", "GetAlertChannel", "UpdateAlertChannel", "DeleteAlertChannel", "TestAlertChannel", "ListAlertDeliveries":
		return "alert_channel"
	case "ListTenantOtlpExporters", "CreateTenantOtlpExporter", "GetTenantOtlpExporter", "UpdateTenantOtlpExporter", "DeleteTenantOtlpExporter", "TestTenantOtlpExporter":
		return "otlp_exporter"
	case "ListModelGatewayProviderPluginCatalog", "ListModelGatewayProviderPlugins", "InstallModelGatewayProviderPlugin", "GetModelGatewayProviderPlugin", "UpdateModelGatewayProviderPlugin", "DeleteModelGatewayProviderPlugin", "SyncModelGatewayProviderPlugin", "ApproveModelGatewayProviderPluginEval", "RevokeModelGatewayProviderPluginEval", "CreateProviderFromMagpiePlugin", "StartModelGatewayProviderPluginOAuth", "FinishModelGatewayProviderPluginOAuth", "AddModelGatewayProviderPluginAPIKey":
		return "model_gateway_provider_plugin"
	}
	switch tag {
	case "egress":
		if strings.Contains(operationID, "Request") {
			return "egress_rule_request"
		}
		if strings.Contains(operationID, "Preset") {
			return "egress_preset"
		}
		return "egress_rule"
	case "domains":
		return "tenant_domain"
	case "me":
		return "user"
	case "capabilities":
		return "capability"
	case "lifecycle-policies":
		return "lifecycle_policy"
	case "model-gateway-policies":
		return "model_gateway_policy"
	case "break-glass":
		return "break_glass"
	case "instance-classes":
		return "instance_class"
	}
	return strings.ReplaceAll(strings.TrimSuffix(tag, "s"), "-", "_")
}
