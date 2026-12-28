package http

import (
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

const TenantHeader = "X-OpenGent-Tenant"

type tenantSource int

const (
	tenantNone tenantSource = iota
	tenantFromHeader
	tenantFromPath
)

type operation struct {
	id            string
	route         string
	public        bool
	tenant        tenantSource
	write         bool
	resourceType  string
	resourceParam string
}

type specMetadata struct {
	ops    map[string]operation
	limits map[string]int64
}

var cachedSpecMetadata = sync.OnceValues(loadSpecMetadata)

func loadSpecMetadata() (specMetadata, error) {
	spec, err := gen.GetSpec()
	if err != nil {
		return specMetadata{}, fmt.Errorf("load embedded spec: %w", err)
	}
	ops := map[string]operation{}
	limits := map[string]int64{}
	for path, item := range spec.Paths.Map() {
		ginP := BaseURL + ginPath(path)
		for method, op := range item.Operations() {
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			route := method + " " + ginP
			o := operation{
				id:     strings.ToLower(op.OperationID[:1]) + op.OperationID[1:],
				route:  route,
				public: op.Security != nil && len(*op.Security) == 0,
				write:  method != http.MethodGet && method != http.MethodHead,
			}
			if len(op.Tags) > 0 {
				o.resourceType = auditResourceType(op.Tags[0], name)
			}
			for _, p := range append(append(openapi3.Parameters{}, item.Parameters...), op.Parameters...) {
				switch {
				case p.Value.In == openapi3.ParameterInHeader && strings.EqualFold(p.Value.Name, TenantHeader):
					o.tenant = tenantFromHeader
				case p.Value.In == openapi3.ParameterInPath && p.Value.Name == "tenant":
					o.tenant = tenantFromPath
				}
				if p.Value.In == openapi3.ParameterInPath {
					o.resourceParam = p.Value.Name
				}
			}
			o.resourceParam = auditResourceParam(name, o.resourceParam)
			ops[name] = o
			if raw, ok := op.Extensions["x-max-body-bytes"]; ok {
				n, ok := raw.(float64)
				if !ok || n <= 0 {
					return specMetadata{}, fmt.Errorf("%s %s: x-max-body-bytes must be a positive number", method, path)
				}
				limits[route] = int64(n)
			}
		}
	}
	return specMetadata{ops: ops, limits: limits}, nil
}

func loadOperations() (map[string]operation, error) {
	m, err := cachedSpecMetadata()
	if err != nil {
		return nil, err
	}
	return m.ops, nil
}

func bodyLimits() (map[string]int64, error) {
	m, err := cachedSpecMetadata()
	if err != nil {
		return nil, err
	}
	return m.limits, nil
}

func ginPath(p string) string {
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

func auditResourceParam(operationID, fallback string) string {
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

func auditResourceType(tag, operationID string) string {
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
