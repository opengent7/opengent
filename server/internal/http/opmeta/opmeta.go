package opmeta

import (
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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
	if err := applyRawMaxBodyBytes(doc, rawLimits); err != nil {
		return SpecMetadata{}, err
	}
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
	rootEntries, err := yamlEffectiveMap(root)
	if err != nil {
		return nil, fmt.Errorf("load OpenAPI spec: %w", err)
	}
	pathsNode := derefYAMLNode(rootEntries["paths"])
	if pathsNode == nil || pathsNode.Kind != yaml.MappingNode {
		return nil, nil
	}
	pathEntries, err := yamlEffectiveMap(pathsNode)
	if err != nil {
		return nil, fmt.Errorf("load OpenAPI spec: paths: %w", err)
	}
	out := make(map[pathMethodKey]int64)
	for _, rawPath := range slices.Sorted(maps.Keys(pathEntries)) {
		itemNode, err := resolveLocalRefYAMLNode(root, pathEntries[rawPath], 0)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rawPath, err)
		}
		if itemNode == nil || itemNode.Kind != yaml.MappingNode {
			continue
		}
		internalPath := actionpath.ToInternal(rawPath)
		itemEntries, err := yamlEffectiveMap(itemNode)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", internalPath, err)
		}
		for _, rawMethod := range slices.Sorted(maps.Keys(itemEntries)) {
			method := strings.ToUpper(rawMethod)
			if !isOpenAPIHTTPMethod(method) {
				continue
			}
			opNode := derefYAMLNode(itemEntries[rawMethod])
			if opNode == nil || opNode.Kind != yaml.MappingNode {
				continue
			}
			opEntries, err := yamlEffectiveMap(opNode)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, internalPath, err)
			}
			extNode, ok := opEntries["x-max-body-bytes"]
			if !ok {
				continue
			}
			val, err := parseMaxBodyBytesYAMLNode(extNode)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, internalPath, err)
			}
			key := pathMethodKey{path: internalPath, method: method}
			if _, dup := out[key]; dup {
				return nil, fmt.Errorf("%s %s: duplicate x-max-body-bytes definition", method, internalPath)
			}
			out[key] = val
		}
	}
	return out, nil
}

func applyRawMaxBodyBytes(doc *openapi3.T, rawLimits map[pathMethodKey]int64) error {
	if doc == nil || doc.Paths == nil {
		return nil
	}
	pathMap := doc.Paths.Map()
	for _, path := range slices.Sorted(maps.Keys(pathMap)) {
		item := pathMap[path]
		if item == nil {
			continue
		}
		itemOps := item.Operations()
		for _, method := range slices.Sorted(maps.Keys(itemOps)) {
			op := itemOps[method]
			if op == nil {
				continue
			}
			if _, hasExt := op.Extensions["x-max-body-bytes"]; !hasExt {
				continue
			}
			exact, ok := rawLimits[pathMethodKey{path: path, method: method}]
			if !ok {
				return fmt.Errorf("%s %s: unable to extract exact raw integer for x-max-body-bytes", method, path)
			}
			op.Extensions["x-max-body-bytes"] = exact
		}
	}
	return nil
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

func yamlEffectiveMap(m *yaml.Node) (map[string]*yaml.Node, error) {
	return yamlEffectiveMapDepth(m, 0)
}

func yamlEffectiveMapDepth(m *yaml.Node, depth int) (map[string]*yaml.Node, error) {
	if depth > 32 {
		return nil, fmt.Errorf("YAML merge nesting exceeds limit")
	}
	m = derefYAMLNode(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil
	}
	out := make(map[string]*yaml.Node, len(m.Content)/2)
	var merged []*yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := derefYAMLNode(m.Content[i])
		v := m.Content[i+1]
		if k == nil || k.Kind != yaml.ScalarNode {
			continue
		}
		if k.Tag == "!!merge" && k.Value == "<<" {
			merged = append(merged, v)
			continue
		}
		if _, dup := out[k.Value]; dup {
			return nil, fmt.Errorf("duplicate mapping key %q", k.Value)
		}
		out[k.Value] = derefYAMLNode(v)
	}
	for _, mv := range merged {
		mv = derefYAMLNode(mv)
		if mv == nil {
			continue
		}
		switch mv.Kind {
		case yaml.MappingNode:
			sub, err := yamlEffectiveMapDepth(mv, depth+1)
			if err != nil {
				return nil, err
			}
			for k, v := range sub {
				if _, exists := out[k]; !exists {
					out[k] = v
				}
			}
		case yaml.SequenceNode:
			for _, elem := range mv.Content {
				sub, err := yamlEffectiveMapDepth(elem, depth+1)
				if err != nil {
					return nil, err
				}
				for k, v := range sub {
					if _, exists := out[k]; !exists {
						out[k] = v
					}
				}
			}
		}
	}
	return out, nil
}

func resolveLocalRefYAMLNode(root, n *yaml.Node, depth int) (*yaml.Node, error) {
	if depth > 16 {
		return nil, fmt.Errorf("$ref nesting exceeds limit")
	}
	n = derefYAMLNode(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return n, nil
	}
	entries, err := yamlEffectiveMap(n)
	if err != nil {
		return nil, err
	}
	refNode, ok := entries["$ref"]
	if !ok || refNode == nil || refNode.Kind != yaml.ScalarNode || !strings.HasPrefix(refNode.Value, "#") {
		return n, nil
	}
	parsedURL, err := url.Parse(refNode.Value)
	if err != nil {
		return nil, fmt.Errorf("parse $ref %q: %w", refNode.Value, err)
	}
	fragment := parsedURL.Fragment
	if !strings.HasPrefix(fragment, "/") {
		return nil, fmt.Errorf("invalid local $ref fragment %q", refNode.Value)
	}
	target, err := lookupJSONPointerYAMLNode(root, fragment[1:])
	if err != nil || target == nil {
		return nil, err
	}
	return resolveLocalRefYAMLNode(root, target, depth+1)
}

func lookupJSONPointerYAMLNode(root *yaml.Node, pointer string) (*yaml.Node, error) {
	cur := derefYAMLNode(root)
	if pointer == "" {
		return cur, nil
	}
	for _, rawSeg := range strings.Split(pointer, "/") {
		seg := strings.ReplaceAll(strings.ReplaceAll(rawSeg, "~1", "/"), "~0", "~")
		if cur == nil {
			return nil, nil
		}
		switch cur.Kind {
		case yaml.MappingNode:
			entries, err := yamlEffectiveMap(cur)
			if err != nil {
				return nil, err
			}
			cur = derefYAMLNode(entries[seg])
		case yaml.SequenceNode:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(cur.Content) {
				return nil, nil
			}
			cur = derefYAMLNode(cur.Content[idx])
		default:
			return nil, nil
		}
	}
	return cur, nil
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
		"UpdateModelGatewaySettings", "UpdateRelaySettings", "UpdateRuntimeRegistrationSettings", "UpdateRuntimeVerificationSettings",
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
