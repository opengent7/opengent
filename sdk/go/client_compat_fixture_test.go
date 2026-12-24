package opengent

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/sdk/go/gen"
)

type baselineOnlyClient struct{ gen.ClientInterface }

type previewResponse = struct {
	ExpiresAt time.Time `json:"expires_at"`
	Url       string    `json:"url"` //nolint:revive // Must match the published anonymous OpenPreview response type exactly.
}

var (
	_ gen.ClientInterface                      = baselineOnlyClient{}
	_ gen.ClientInterfaceExtended              = (*gen.Client)(nil)
	_ gen.ClientInterfaceExtended              = (*gen.ClientWithResponses)(nil)
	_ gen.ClientWithResponsesInterfaceExtended = (*gen.ClientWithResponses)(nil)

	_ func(context.Context, gen.InstancePath, ...gen.RequestEditorFn) (*gen.ConnectResponse, error)                             = (*InstancesResource)(nil).Connect
	_ func(context.Context, gen.InstancePath, *gen.ConnectInstanceParams, ...gen.RequestEditorFn) (*gen.ConnectResponse, error) = (*InstancesResource)(nil).ConnectWithOptions
	_ func(context.Context, string, ...gen.RequestEditorFn) (*gen.ConnectResponse, error)                                       = (*BreakGlassResource)(nil).ConnectGrant
	_ func(context.Context, string, *gen.ConnectBreakGlassGrantParams, ...gen.RequestEditorFn) (*gen.ConnectResponse, error)    = (*BreakGlassResource)(nil).ConnectGrantWithOptions

	_ func(context.Context, gen.InstancePath, ...gen.RequestEditorFn) (*gen.InstanceContentAccess, error)                                                                 = (*InstancesResource)(nil).GetContentAccess
	_ func(context.Context, gen.InstancePath, *gen.GetInstanceContentAccessParams, ...gen.RequestEditorFn) (*gen.InstanceContentAccess, error)                            = (*InstancesResource)(nil).GetContentAccessWithOptions
	_ func(context.Context, gen.InstancePath, ...gen.RequestEditorFn) (*gen.GatewayTicket, error)                                                                         = (*InstancesResource)(nil).CreateGatewayTicket
	_ func(context.Context, gen.InstancePath, *gen.CreateGatewayTicketParams, ...gen.RequestEditorFn) (*gen.GatewayTicket, error)                                         = (*InstancesResource)(nil).CreateGatewayTicketWithOptions
	_ func(context.Context, gen.InstancePath, gen.CreateMcpConnectionJSONRequestBody, ...gen.RequestEditorFn) (*gen.McpConnection, error)                                 = (*InstancesResource)(nil).CreateMcpConnection
	_ func(context.Context, gen.InstancePath, *gen.CreateMcpConnectionParams, gen.CreateMcpConnectionJSONRequestBody, ...gen.RequestEditorFn) (*gen.McpConnection, error) = (*InstancesResource)(nil).CreateMcpConnectionWithOptions
	_ func(context.Context, gen.InstancePath, ...gen.RequestEditorFn) (*gen.InstanceIde, error)                                                                           = (*InstancesResource)(nil).OpenIde
	_ func(context.Context, gen.InstancePath, *gen.OpenInstanceIdeParams, ...gen.RequestEditorFn) (*gen.InstanceIde, error)                                               = (*InstancesResource)(nil).OpenIdeWithOptions
	_ func(context.Context, gen.InstancePath, gen.OpenInstancePreviewJSONRequestBody, ...gen.RequestEditorFn) (*previewResponse, error)                                   = (*InstancesResource)(nil).OpenPreview
	_ func(context.Context, gen.InstancePath, *gen.OpenInstancePreviewParams, gen.OpenInstancePreviewJSONRequestBody, ...gen.RequestEditorFn) (*previewResponse, error)   = (*InstancesResource)(nil).OpenPreviewWithOptions
)

func TestPublishedGoClientInterfacesPreserved(t *testing.T) {
	rawT := reflect.TypeFor[gen.ClientInterface]()
	respT := reflect.TypeFor[gen.ClientWithResponsesInterface]()
	wantRaw := make(map[string]string, 520)
	wantResp := make(map[string]string, 520)

	for line := range strings.Lines(strings.TrimSpace(baselineClientMethods)) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, middle, _ := strings.Cut(line, " ")
		params := "context.Context, ...gen.RequestEditorFn"
		if middle != "" {
			params = "context.Context, " + middle + ", ...gen.RequestEditorFn"
		}
		wantRaw[name] = "func(" + params + ") (*http.Response, error)"
		base := strings.TrimSuffix(name, "WithBody")
		wantResp[name+"WithResponse"] = "func(" + params + ") (*gen." + base + "Resp, error)"
	}
	if len(wantRaw) != 520 {
		t.Fatalf("baseline table count = %d, want 520", len(wantRaw))
	}

	assertInterfaceMatches(t, "gen.ClientInterface", rawT, wantRaw)
	assertInterfaceMatches(t, "gen.ClientWithResponsesInterface", respT, wantResp)

	if got := reflect.TypeFor[gen.ClientInterfaceExtended]().NumMethod(); got <= len(wantRaw) {
		t.Fatalf("gen.ClientInterfaceExtended method count = %d, expected extended methods", got)
	}
	if got := reflect.TypeFor[gen.ClientWithResponsesInterfaceExtended]().NumMethod(); got <= len(wantResp) {
		t.Fatalf("gen.ClientWithResponsesInterfaceExtended method count = %d, expected extended methods", got)
	}

	wrapped := &gen.ClientWithResponses{ClientInterface: baselineOnlyClient{}}
	if _, err := wrapped.CreateGatewayMcpServerWithResponse(context.Background(), nil, gen.CreateGatewayMcpServerJSONRequestBody{}); err == nil {
		t.Fatalf("expected error when calling extended op on baseline ClientInterface implementation")
	}
}

func assertInterfaceMatches(t *testing.T, label string, iface reflect.Type, want map[string]string) {
	t.Helper()
	if got := iface.NumMethod(); got != len(want) {
		t.Errorf("%s method count = %d, want published baseline %d", label, got, len(want))
	}
	seen := make(map[string]bool, iface.NumMethod())
	for i := range iface.NumMethod() {
		m := iface.Method(i)
		seen[m.Name] = true
		wantSig, ok := want[m.Name]
		if !ok {
			t.Errorf("%s: unexpected method %s (breaks external implementations of published interface)", label, m.Name)
			continue
		}
		if gotSig := m.Type.String(); gotSig != wantSig {
			t.Errorf("%s.%s signature changed:\n got: %s\nwant: %s", label, m.Name, gotSig, wantSig)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("%s: missing published baseline method %s", label, name)
		}
	}
}

const baselineClientMethods = `
AcceptInvitation gen.AcceptInvitationRequest
AcceptInvitationWithBody string, io.Reader
AddProjectMember string, *gen.AddProjectMemberParams, gen.AddProjectMemberRequest
AddProjectMemberWithBody string, *gen.AddProjectMemberParams, string, io.Reader
AllowAgentPluginEgress string, *gen.AllowAgentPluginEgressParams, gen.AllowCapabilityEgressRequest
AllowAgentPluginEgressWithBody string, *gen.AllowAgentPluginEgressParams, string, io.Reader
AllowMcpServerEgress string, *gen.AllowMcpServerEgressParams, gen.AllowCapabilityEgressRequest
AllowMcpServerEgressWithBody string, *gen.AllowMcpServerEgressParams, string, io.Reader
AllowModelGatewayPlugin string, *gen.AllowModelGatewayPluginParams
ApproveAgentPluginVersion string, string, *gen.ApproveAgentPluginVersionParams, gen.ApproveAgentPluginVersionRequest
ApproveAgentPluginVersionWithBody string, string, *gen.ApproveAgentPluginVersionParams, string, io.Reader
ApproveBreakGlassGrant string, *gen.ApproveBreakGlassGrantParams
ApproveCustomImageRevision string, int, *gen.ApproveCustomImageRevisionParams
ApproveEgressRuleRequest string, *gen.ApproveEgressRuleRequestParams, gen.EgressRuleApproval
ApproveEgressRuleRequestWithBody string, *gen.ApproveEgressRuleRequestParams, string, io.Reader
ApproveRelayCertRenewal string, *gen.ApproveRelayCertRenewalParams
ApproveSignupRequest string, *gen.ApproveSignupRequestParams
ArchiveInstance string, *gen.ArchiveInstanceParams, gen.ArchiveInstanceRequest
ArchiveInstanceWithBody string, *gen.ArchiveInstanceParams, string, io.Reader
ArchiveProject string, *gen.ArchiveProjectParams
BlockAgentVersion string, string, *gen.BlockAgentVersionParams, gen.BlockRequest
BlockAgentVersionWithBody string, string, *gen.BlockAgentVersionParams, string, io.Reader
BlockRuntime string, *gen.BlockRuntimeParams, gen.BlockRequest
BlockRuntimeWithBody string, *gen.BlockRuntimeParams, string, io.Reader
BuildCustomImage string, *gen.BuildCustomImageParams, gen.BuildCustomImageRequest
BuildCustomImageWithBody string, *gen.BuildCustomImageParams, string, io.Reader
CancelCustomImageBuild string, *gen.CancelCustomImageBuildParams
CancelOperation string, *gen.CancelOperationParams
CancelRuntimeRollout string, *gen.CancelRuntimeRolloutParams
ChangeMyPassword *gen.ChangeMyPasswordParams, gen.ChangePasswordRequest
ChangeMyPasswordWithBody *gen.ChangeMyPasswordParams, string, io.Reader
ChangeTenantPlan string, *gen.ChangeTenantPlanParams, gen.ChangeTenantPlanJSONRequestBody
ChangeTenantPlanWithBody string, *gen.ChangeTenantPlanParams, string, io.Reader
CheckModelGatewayProviderManagement string, *gen.CheckModelGatewayProviderManagementParams
ConnectBreakGlassGrant string, *gen.ConnectBreakGlassGrantParams
ConnectInstance string, *gen.ConnectInstanceParams
CordonNode string, string, *gen.CordonNodeParams
CreateAgentPlugin *gen.CreateAgentPluginParams, gen.CreateAgentPluginRequest
CreateAgentPluginVersion string, *gen.CreateAgentPluginVersionParams, gen.GitPackageSource
CreateAgentPluginVersionWithBody string, *gen.CreateAgentPluginVersionParams, string, io.Reader
CreateAgentPluginWithBody *gen.CreateAgentPluginParams, string, io.Reader
CreateAgentVersion string, *gen.CreateAgentVersionParams, gen.CreateAgentVersionRequest
CreateAgentVersionWithBody string, *gen.CreateAgentVersionParams, string, io.Reader
CreateBreakGlassGrant string, *gen.CreateBreakGlassGrantParams, gen.CreateBreakGlassGrantRequest
CreateBreakGlassGrantWithBody string, *gen.CreateBreakGlassGrantParams, string, io.Reader
CreateCustomImage *gen.CreateCustomImageParams, gen.CreateCustomImageRequest
CreateCustomImageRevision string, *gen.CreateCustomImageRevisionParams, gen.CreateCustomImageRevisionRequest
CreateCustomImageRevisionWithBody string, *gen.CreateCustomImageRevisionParams, string, io.Reader
CreateCustomImageWithBody *gen.CreateCustomImageParams, string, io.Reader
CreateDesktopRelease *gen.CreateDesktopReleaseParams, gen.CreateDesktopReleaseRequest
CreateDesktopReleaseWithBody *gen.CreateDesktopReleaseParams, string, io.Reader
CreateEgressRule *gen.CreateEgressRuleParams, gen.EgressRuleInput
CreateEgressRuleRequest *gen.CreateEgressRuleRequestParams, gen.EgressRuleRequestInput
CreateEgressRuleRequestWithBody *gen.CreateEgressRuleRequestParams, string, io.Reader
CreateEgressRuleWithBody *gen.CreateEgressRuleParams, string, io.Reader
CreateGatewayTicket string, *gen.CreateGatewayTicketParams
CreateInstance *gen.CreateInstanceParams, gen.CreateInstanceRequest
CreateInstanceClass *gen.CreateInstanceClassParams, gen.InstanceClassInput
CreateInstanceClassWithBody *gen.CreateInstanceClassParams, string, io.Reader
CreateInstanceShare string, *gen.CreateInstanceShareParams, gen.CreateInstanceShareRequest
CreateInstanceShareWithBody string, *gen.CreateInstanceShareParams, string, io.Reader
CreateInstanceWithBody *gen.CreateInstanceParams, string, io.Reader
CreateMcpConnection string, *gen.CreateMcpConnectionParams, gen.CreateMcpConnectionRequest
CreateMcpConnectionWithBody string, *gen.CreateMcpConnectionParams, string, io.Reader
CreateMcpServer *gen.CreateMcpServerParams, gen.CreateMcpServerRequest
CreateMcpServerWithBody *gen.CreateMcpServerParams, string, io.Reader
CreateModelCatalogEntry string, *gen.CreateModelCatalogEntryParams, gen.CreateModelCatalogEntryRequest
CreateModelCatalogEntryWithBody string, *gen.CreateModelCatalogEntryParams, string, io.Reader
CreateModelGatewayAccount string, *gen.CreateModelGatewayAccountParams, gen.CreateModelGatewayAccountRequest
CreateModelGatewayAccountWithBody string, *gen.CreateModelGatewayAccountParams, string, io.Reader
CreateModelGatewayProvider *gen.CreateModelGatewayProviderParams, gen.CreateModelGatewayProviderRequest
CreateModelGatewayProviderWithBody *gen.CreateModelGatewayProviderParams, string, io.Reader
CreateModelProvider *gen.CreateModelProviderParams, gen.CreateModelProviderRequest
CreateModelProviderWithBody *gen.CreateModelProviderParams, string, io.Reader
CreateModelRouteGroup *gen.CreateModelRouteGroupParams, gen.CreateModelRouteGroupRequest
CreateModelRouteGroupWithBody *gen.CreateModelRouteGroupParams, string, io.Reader
CreateMyAPIToken gen.CreateApiTokenRequest
CreateMyAPITokenWithBody string, io.Reader
CreateMyModelKey *gen.CreateMyModelKeyParams, gen.CreateModelVirtualKeyRequest
CreateMyModelKeyWithBody *gen.CreateMyModelKeyParams, string, io.Reader
CreateNativeAuthorization gen.NativeAuthorizationRequest
CreateNativeAuthorizationWithBody string, io.Reader
CreatePlatformBrandAsset *gen.CreatePlatformBrandAssetParams, gen.BrandAssetUpload
CreatePlatformBrandAssetWithBody *gen.CreatePlatformBrandAssetParams, string, io.Reader
CreatePoolGrant *gen.CreatePoolGrantParams, gen.CreatePoolGrantRequest
CreatePoolGrantWithBody *gen.CreatePoolGrantParams, string, io.Reader
CreateProject *gen.CreateProjectParams, gen.CreateProjectRequest
CreateProjectWithBody *gen.CreateProjectParams, string, io.Reader
CreateRegistrationToken string, *gen.CreateRegistrationTokenParams
CreateRuntime *gen.CreateRuntimeParams, gen.CreateRuntimeRequest
CreateRuntimeRollout *gen.CreateRuntimeRolloutParams, gen.CreateRuntimeRolloutRequest
CreateRuntimeRolloutWithBody *gen.CreateRuntimeRolloutParams, string, io.Reader
CreateRuntimeWithBody *gen.CreateRuntimeParams, string, io.Reader
CreateSSHInstall string, *gen.CreateSSHInstallParams, gen.SSHInstallRequest
CreateSSHInstallWithBody string, *gen.CreateSSHInstallParams, string, io.Reader
CreateSecret *gen.CreateSecretParams, gen.CreateSecretRequest
CreateSecretWithBody *gen.CreateSecretParams, string, io.Reader
CreateServiceAccount *gen.CreateServiceAccountParams, gen.CreateServiceAccountRequest
CreateServiceAccountKey string, *gen.CreateServiceAccountKeyParams, gen.CreateServiceAccountKeyRequest
CreateServiceAccountKeyWithBody string, *gen.CreateServiceAccountKeyParams, string, io.Reader
CreateServiceAccountWithBody *gen.CreateServiceAccountParams, string, io.Reader
CreateSkill *gen.CreateSkillParams, gen.CreateSkillRequest
CreateSkillVersion string, *gen.CreateSkillVersionParams, gen.GitPackageSource
CreateSkillVersionWithBody string, *gen.CreateSkillVersionParams, string, io.Reader
CreateSkillWithBody *gen.CreateSkillParams, string, io.Reader
CreateTarget *gen.CreateTargetParams, gen.CreateTargetRequest
CreateTargetWithBody *gen.CreateTargetParams, string, io.Reader
CreateTenant gen.CreateTenantRequest
CreateTenantBrandAsset string, *gen.CreateTenantBrandAssetParams, gen.BrandAssetUpload
CreateTenantBrandAssetWithBody string, *gen.CreateTenantBrandAssetParams, string, io.Reader
CreateTenantDomain *gen.CreateTenantDomainParams, gen.CreateTenantDomainJSONRequestBody
CreateTenantDomainWithBody *gen.CreateTenantDomainParams, string, io.Reader
CreateTenantWithBody string, io.Reader
DeleteAgentPlugin string, *gen.DeleteAgentPluginParams
DeleteCustomImage string, *gen.DeleteCustomImageParams
DeleteEgressRule string, *gen.DeleteEgressRuleParams
DeleteInstance string, *gen.DeleteInstanceParams
DeleteInstanceClass string, *gen.DeleteInstanceClassParams
DeleteInstanceSnapshot string, string, *gen.DeleteInstanceSnapshotParams
DeleteLifecyclePolicy gen.LifecyclePolicyLevel, string, *gen.DeleteLifecyclePolicyParams
DeleteMcpServer string, *gen.DeleteMcpServerParams
DeleteModelCatalogEntry string, string, *gen.DeleteModelCatalogEntryParams
DeleteModelGatewayAccount string, string, *gen.DeleteModelGatewayAccountParams
DeleteModelGatewayProvider string, *gen.DeleteModelGatewayProviderParams
DeleteModelProvider string, *gen.DeleteModelProviderParams
DeleteModelRouteGroup string, *gen.DeleteModelRouteGroupParams
DeletePoolGrant string, *gen.DeletePoolGrantParams
DeleteProject string, *gen.DeleteProjectParams
DeleteSecret string, *gen.DeleteSecretParams
DeleteSkill string, *gen.DeleteSkillParams
DeleteTarget string, *gen.DeleteTargetParams
DeleteTargetNode string, string, *gen.DeleteTargetNodeParams
DeleteTenant string, *gen.DeleteTenantParams, gen.DeleteTenantRequest
DeleteTenantDomain string, *gen.DeleteTenantDomainParams
DeleteTenantWithBody string, *gen.DeleteTenantParams, string, io.Reader
DenyBreakGlassGrant string, *gen.DenyBreakGlassGrantParams
DenyModelGatewayPlugin string, *gen.DenyModelGatewayPluginParams
DeprecateAgentVersion string, string, *gen.DeprecateAgentVersionParams
DeprecateCustomImage string, *gen.DeprecateCustomImageParams
DeprecateRuntime string, *gen.DeprecateRuntimeParams
DetectModelGatewayProtocols *gen.DetectModelGatewayProtocolsParams, gen.DetectModelGatewayProtocolsRequest
DetectModelGatewayProtocolsWithBody *gen.DetectModelGatewayProtocolsParams, string, io.Reader
DisableModelGatewayPlugin string, *gen.DisableModelGatewayPluginParams
DisableTenantMember string, string, *gen.DisableTenantMemberParams
DrainNode string, string, *gen.DrainNodeParams
EnableModelGatewayPlugin string, *gen.EnableModelGatewayPluginParams
EnterTenantView string, *gen.EnterTenantViewParams
ExchangeNativeAuthorization gen.NativeTokenRequest
ExchangeNativeAuthorizationWithBody string, io.Reader
ExportLlmUsageReport *gen.ExportLlmUsageReportParams
ExportTenantData string, *gen.ExportTenantDataParams
ExportUsageReport *gen.ExportUsageReportParams
FetchAgentArtifacts string, string, *gen.FetchAgentArtifactsParams, gen.FetchAgentArtifactsRequest
FetchAgentArtifactsWithBody string, string, *gen.FetchAgentArtifactsParams, string, io.Reader
FetchModelGatewayUpstreamModels *gen.FetchModelGatewayUpstreamModelsParams, gen.FetchModelGatewayUpstreamModelsRequest
FetchModelGatewayUpstreamModelsWithBody *gen.FetchModelGatewayUpstreamModelsParams, string, io.Reader
GetAgent string
GetAgentPackageSettings
GetAgentPlugin string, *gen.GetAgentPluginParams
GetAgentPluginEgress string, *gen.GetAgentPluginEgressParams
GetBrandAsset string
GetBreakGlassGrant string, *gen.GetBreakGlassGrantParams
GetCustomImage string, *gen.GetCustomImageParams
GetCustomImageBuild string, *gen.GetCustomImageBuildParams
GetCustomImageBuildLogs string, *gen.GetCustomImageBuildLogsParams
GetCustomImageBuildScan string, *gen.GetCustomImageBuildScanParams
GetCustomImageRevision string, int, *gen.GetCustomImageRevisionParams
GetDailyUsage *gen.GetDailyUsageParams
GetDesktopReleasePolicy
GetEffectiveLifecyclePolicy *gen.GetEffectiveLifecyclePolicyParams
GetHealth
GetImageBuildSettings
GetInstance string, *gen.GetInstanceParams
GetInstanceAgentVersions string, *gen.GetInstanceAgentVersionsParams
GetInstanceLogSettings
GetInstanceLogs string, *gen.GetInstanceLogsParams
GetInstanceSnapshot string, string, *gen.GetInstanceSnapshotParams
GetInstanceStats *gen.GetInstanceStatsParams
GetLifecyclePolicy gen.LifecyclePolicyLevel, string, *gen.GetLifecyclePolicyParams
GetLlmUsageOverview *gen.GetLlmUsageOverviewParams
GetLlmUsageReport *gen.GetLlmUsageReportParams
GetMcpServer string, *gen.GetMcpServerParams
GetMcpServerEgress string, *gen.GetMcpServerEgressParams
GetMe
GetMemberQuota string, string
GetModelCatalogEntry string, string, *gen.GetModelCatalogEntryParams
GetModelGatewayAccount string, string, *gen.GetModelGatewayAccountParams
GetModelGatewayOperation string, *gen.GetModelGatewayOperationParams
GetModelGatewayProvider string, *gen.GetModelGatewayProviderParams
GetModelGatewayProviderCapabilities string, *gen.GetModelGatewayProviderCapabilitiesParams
GetModelGatewayProviderExternalAccounts string, *gen.GetModelGatewayProviderExternalAccountsParams
GetModelGatewayProviderExternalPricing string, *gen.GetModelGatewayProviderExternalPricingParams
GetModelGatewayProviderExternalQuota string, *gen.GetModelGatewayProviderExternalQuotaParams
GetModelGatewayProviderExternalRoutes string, *gen.GetModelGatewayProviderExternalRoutesParams
GetModelGatewayProviderExternalUsage string, *gen.GetModelGatewayProviderExternalUsageParams
GetModelGatewayProviderModelSync string, *gen.GetModelGatewayProviderModelSyncParams
GetModelGatewayProviderReconciliation string, *gen.GetModelGatewayProviderReconciliationParams
GetModelGatewaySettings
GetModelProvider string, *gen.GetModelProviderParams
GetModelProviderSettings *gen.GetModelProviderSettingsParams
GetModelRouteGroup string, *gen.GetModelRouteGroupParams
GetModelRouteGroupHealth string, *gen.GetModelRouteGroupHealthParams
GetModelRouteGroupRevision string, string, *gen.GetModelRouteGroupRevisionParams
GetMyLlmUsage *gen.GetMyLlmUsageParams
GetOIDCVerificationInfo gen.OIDCVerificationTokenRequest
GetOIDCVerificationInfoWithBody string, io.Reader
GetOperation string, *gen.GetOperationParams
GetPlatformOverview *gen.GetPlatformOverviewParams
GetProject string, *gen.GetProjectParams
GetProjectQuota string, *gen.GetProjectQuotaParams
GetPublicBranding
GetRelaySettings
GetRuntimeRollout string
GetSSHInstall string, string, *gen.GetSSHInstallParams
GetSSORoute *gen.GetSSORouteParams
GetSandboxDriverSettings
GetSandboxInstanceSettings
GetSecret string, *gen.GetSecretParams
GetSecretEnvSettings
GetServiceAccount string, *gen.GetServiceAccountParams
GetSignupOptions
GetSkill string, *gen.GetSkillParams
GetSystemSettings
GetSystemStatus *gen.GetSystemStatusParams
GetTarget string, *gen.GetTargetParams
GetTargetEgressTranslation string, *gen.GetTargetEgressTranslationParams
GetTargetK8sCredential string, *gen.GetTargetK8sCredentialParams
GetTargetK8sRbac string, *gen.GetTargetK8sRbacParams
GetTargetSandboxCredential string, *gen.GetTargetSandboxCredentialParams
GetTenant string
GetTenantAgentPackagePolicy *gen.GetTenantAgentPackagePolicyParams
GetTenantImagePolicy string
GetTenantQuota *gen.GetTenantQuotaParams
GetTenantSSO string
GetUsageReport *gen.GetUsageReportParams
HibernateInstance string, *gen.HibernateInstanceParams
InviteTenantMember string, *gen.InviteTenantMemberParams, gen.InviteMemberRequest
InviteTenantMemberWithBody string, *gen.InviteTenantMemberParams, string, io.Reader
IssueRegistryToken *gen.IssueRegistryTokenParams
KeepInstanceAwake string, *gen.KeepInstanceAwakeParams, gen.KeepAwakeRequest
KeepInstanceAwakeWithBody string, *gen.KeepInstanceAwakeParams, string, io.Reader
ListAgentPluginVersions string, *gen.ListAgentPluginVersionsParams
ListAgentPlugins *gen.ListAgentPluginsParams
ListAgentVersions string
ListAgents
ListAuditLogs *gen.ListAuditLogsParams
ListAvailablePlans string
ListBreakGlassGrants *gen.ListBreakGlassGrantsParams
ListCapabilityAssignments *gen.ListCapabilityAssignmentsParams
ListCustomImageBuilds string, *gen.ListCustomImageBuildsParams
ListCustomImageRevisions string, *gen.ListCustomImageRevisionsParams
ListCustomImages *gen.ListCustomImagesParams
ListDesktopReleases *gen.ListDesktopReleasesParams
ListEgressBlocks *gen.ListEgressBlocksParams
ListEgressPresets *gen.ListEgressPresetsParams
ListEgressRuleRequests *gen.ListEgressRuleRequestsParams
ListEgressRules *gen.ListEgressRulesParams
ListInstanceCapabilities string, *gen.ListInstanceCapabilitiesParams
ListInstanceClasses *gen.ListInstanceClassesParams
ListInstanceEvents string, *gen.ListInstanceEventsParams
ListInstanceOperations string, *gen.ListInstanceOperationsParams
ListInstanceSecretBindings string, *gen.ListInstanceSecretBindingsParams
ListInstanceSnapshots string, *gen.ListInstanceSnapshotsParams
ListInstances *gen.ListInstancesParams
ListInvitations string
ListLifecyclePolicies *gen.ListLifecyclePoliciesParams
ListLlmUsageBackendCosts *gen.ListLlmUsageBackendCostsParams
ListLlmUsageRequests *gen.ListLlmUsageRequestsParams
ListMcpServers *gen.ListMcpServersParams
ListModelCatalogEntries string, *gen.ListModelCatalogEntriesParams
ListModelGatewayAccounts string, *gen.ListModelGatewayAccountsParams
ListModelGatewayPlugins *gen.ListModelGatewayPluginsParams
ListModelGatewayPresets *gen.ListModelGatewayPresetsParams
ListModelGatewayProviderOperations string, *gen.ListModelGatewayProviderOperationsParams
ListModelGatewayProviderUpstreamModels string, *gen.ListModelGatewayProviderUpstreamModelsParams
ListModelGatewayProviders *gen.ListModelGatewayProvidersParams
ListModelProviders *gen.ListModelProvidersParams
ListModelRouteGroupRevisions string, *gen.ListModelRouteGroupRevisionsParams
ListModelRouteGroups *gen.ListModelRouteGroupsParams
ListModelVirtualKeys *gen.ListModelVirtualKeysParams
ListMyAPITokens
ListMyLlmUsageRequests *gen.ListMyLlmUsageRequestsParams
ListMyModelKeyModels *gen.ListMyModelKeyModelsParams
ListMyModelKeys *gen.ListMyModelKeysParams
ListMyNotifications *gen.ListMyNotificationsParams
ListMySessions
ListOperations *gen.ListOperationsParams
ListPlans
ListPlatformAuditLogs *gen.ListPlatformAuditLogsParams
ListPlatformImageBuilds *gen.ListPlatformImageBuildsParams
ListPlatformModelGatewayPlugins
ListPlatformProjects *gen.ListPlatformProjectsParams
ListPlatformUsers *gen.ListPlatformUsersParams
ListPoolGrants *gen.ListPoolGrantsParams
ListProjectImages string, *gen.ListProjectImagesParams
ListProjectMembers string, *gen.ListProjectMembersParams
ListProjects *gen.ListProjectsParams
ListRelayCertRenewals *gen.ListRelayCertRenewalsParams
ListRuntimeRollouts *gen.ListRuntimeRolloutsParams
ListRuntimeVerifications string, *gen.ListRuntimeVerificationsParams
ListRuntimes
ListSandboxDrivers *gen.ListSandboxDriversParams
ListSecrets *gen.ListSecretsParams
ListServiceAccountKeys string, *gen.ListServiceAccountKeysParams
ListServiceAccounts *gen.ListServiceAccountsParams
ListSignupRequests *gen.ListSignupRequestsParams
ListSkillVersions string, *gen.ListSkillVersionsParams
ListSkills *gen.ListSkillsParams
ListTargetNodes string, *gen.ListTargetNodesParams
ListTargets *gen.ListTargetsParams
ListTenantAgents *gen.ListTenantAgentsParams
ListTenantDomains *gen.ListTenantDomainsParams
ListTenantMembers string, *gen.ListTenantMembersParams
ListTenants *gen.ListTenantsParams
Login gen.LoginRequest
LoginWithBody string, io.Reader
Logout *gen.LogoutParams, gen.RefreshRequest
LogoutWithBody *gen.LogoutParams, string, io.Reader
MarkAllNotificationsRead *gen.MarkAllNotificationsReadParams
MarkNotificationRead string, *gen.MarkNotificationReadParams
OidcAuthorize string, *gen.OidcAuthorizeParams
OidcCallback string, *gen.OidcCallbackParams
OpenInstanceIde string, *gen.OpenInstanceIdeParams
OpenInstancePreview string, *gen.OpenInstancePreviewParams, gen.OpenInstancePreviewJSONRequestBody
OpenInstancePreviewWithBody string, *gen.OpenInstancePreviewParams, string, io.Reader
PauseRuntimeRollout string, *gen.PauseRuntimeRolloutParams
PinInstance string, *gen.PinInstanceParams
PreviewInvitation gen.InvitationTokenRequest
PreviewInvitationWithBody string, io.Reader
PromoteRuntimeRollout string, *gen.PromoteRuntimeRolloutParams, gen.PromoteRuntimeRolloutRequest
PromoteRuntimeRolloutWithBody string, *gen.PromoteRuntimeRolloutParams, string, io.Reader
PublishAgentVersion string, string, *gen.PublishAgentVersionParams, gen.PublishAgentVersionRequest
PublishAgentVersionWithBody string, string, *gen.PublishAgentVersionParams, string, io.Reader
PublishCustomImage string, *gen.PublishCustomImageParams, gen.PublishCustomImageRequest
PublishCustomImageWithBody string, *gen.PublishCustomImageParams, string, io.Reader
PublishModelRouteGroup string, *gen.PublishModelRouteGroupParams, gen.PublishModelRouteGroupRequest
PublishModelRouteGroupWithBody string, *gen.PublishModelRouteGroupParams, string, io.Reader
PublishRuntime string, *gen.PublishRuntimeParams
PutTenantSSO string, *gen.PutTenantSSOParams, gen.SSOConfigInput
PutTenantSSOWithBody string, *gen.PutTenantSSOParams, string, io.Reader
ReapplyTargetSandboxEgress string, *gen.ReapplyTargetSandboxEgressParams
RebuildInstance string, *gen.RebuildInstanceParams, gen.RebuildInstanceRequest
RebuildInstanceWithBody string, *gen.RebuildInstanceParams, string, io.Reader
RefreshToken *gen.RefreshTokenParams, gen.RefreshRequest
RefreshTokenWithBody *gen.RefreshTokenParams, string, io.Reader
RejectCustomImageRevision string, int, *gen.RejectCustomImageRevisionParams, gen.RejectCustomImageRevisionRequest
RejectCustomImageRevisionWithBody string, int, *gen.RejectCustomImageRevisionParams, string, io.Reader
RejectEgressRuleRequest string, *gen.RejectEgressRuleRequestParams, gen.EgressRuleRejection
RejectEgressRuleRequestWithBody string, *gen.RejectEgressRuleRequestParams, string, io.Reader
RejectRelayCertRenewal string, *gen.RejectRelayCertRenewalParams
RejectSignupRequest string, *gen.RejectSignupRequestParams, gen.RejectSignupRequestJSONRequestBody
RejectSignupRequestWithBody string, *gen.RejectSignupRequestParams, string, io.Reader
RemoveProjectMember string, string, *gen.RemoveProjectMemberParams
RenderCustomImageSpec *gen.RenderCustomImageSpecParams, gen.RenderCustomImageSpecRequest
RenderCustomImageSpecWithBody *gen.RenderCustomImageSpecParams, string, io.Reader
RescanCustomImageBuild string, *gen.RescanCustomImageBuildParams
ResetModelRouteGroupCooldown string, *gen.ResetModelRouteGroupCooldownParams, gen.ResetModelRouteGroupCooldownRequest
ResetModelRouteGroupCooldownWithBody string, *gen.ResetModelRouteGroupCooldownParams, string, io.Reader
RestartInstance string, *gen.RestartInstanceParams
RestoreInstance string, *gen.RestoreInstanceParams, gen.RestoreInstanceRequest
RestoreInstanceWithBody string, *gen.RestoreInstanceParams, string, io.Reader
RestoreTenant string, *gen.RestoreTenantParams
ResumeRuntimeRollout string, *gen.ResumeRuntimeRolloutParams
ResumeTenant string, *gen.ResumeTenantParams, gen.TenantStatusChange
ResumeTenantWithBody string, *gen.ResumeTenantParams, string, io.Reader
RetryInstance string, *gen.RetryInstanceParams
RevokeBreakGlassGrant string, *gen.RevokeBreakGlassGrantParams
RevokeInstanceSessions string, *gen.RevokeInstanceSessionsParams
RevokeInvitation string, string, *gen.RevokeInvitationParams
RevokeModelVirtualKey string, *gen.RevokeModelVirtualKeyParams
RevokeMyAPIToken string, *gen.RevokeMyAPITokenParams
RevokeMyModelKey string, *gen.RevokeMyModelKeyParams
RevokeMySession string, *gen.RevokeMySessionParams
RevokeServiceAccountKey string, string, *gen.RevokeServiceAccountKeyParams
RotateModelGatewayProviderInferenceKey string, *gen.RotateModelGatewayProviderInferenceKeyParams
RotateMyModelKey string, *gen.RotateMyModelKeyParams, gen.RotateModelVirtualKeyRequest
RotateMyModelKeyWithBody string, *gen.RotateMyModelKeyParams, string, io.Reader
SetCapabilityAssignment *gen.SetCapabilityAssignmentParams, gen.SetCapabilityAssignmentRequest
SetCapabilityAssignmentWithBody *gen.SetCapabilityAssignmentParams, string, io.Reader
SetDefaultRuntime string, *gen.SetDefaultRuntimeParams, gen.RuntimeVerificationOverride
SetDefaultRuntimeWithBody string, *gen.SetDefaultRuntimeParams, string, io.Reader
SetEgressPreset gen.SetEgressPresetParamsPreset, *gen.SetEgressPresetParams, gen.SetEgressPresetJSONRequestBody
SetEgressPresetWithBody gen.SetEgressPresetParamsPreset, *gen.SetEgressPresetParams, string, io.Reader
SetInstanceAgentVersions string, *gen.SetInstanceAgentVersionsParams, gen.SetInstanceAgentVersionsRequest
SetInstanceAgentVersionsWithBody string, *gen.SetInstanceAgentVersionsParams, string, io.Reader
SetInstanceCapabilities string, *gen.SetInstanceCapabilitiesParams, gen.SetInstanceCapabilitiesRequest
SetInstanceCapabilitiesWithBody string, *gen.SetInstanceCapabilitiesParams, string, io.Reader
SetInstanceSecretBindings string, *gen.SetInstanceSecretBindingsParams, gen.SetSecretBindingsRequest
SetInstanceSecretBindingsWithBody string, *gen.SetInstanceSecretBindingsParams, string, io.Reader
SetLifecyclePolicy gen.LifecyclePolicyLevel, string, *gen.SetLifecyclePolicyParams, gen.LifecycleSettings
SetLifecyclePolicyWithBody gen.LifecyclePolicyLevel, string, *gen.SetLifecyclePolicyParams, string, io.Reader
SetMemberQuota string, string, *gen.SetMemberQuotaParams, gen.QuotaLimits
SetMemberQuotaDefaults *gen.SetMemberQuotaDefaultsParams, gen.QuotaLimits
SetMemberQuotaDefaultsWithBody *gen.SetMemberQuotaDefaultsParams, string, io.Reader
SetMemberQuotaWithBody string, string, *gen.SetMemberQuotaParams, string, io.Reader
SetModelGatewayPluginDedicatedManagement string, *gen.SetModelGatewayPluginDedicatedManagementParams, gen.ModelGatewayPluginDedicatedManagementRequest
SetModelGatewayPluginDedicatedManagementWithBody string, *gen.SetModelGatewayPluginDedicatedManagementParams, string, io.Reader
SetModelGatewayPluginTenantDefault string, *gen.SetModelGatewayPluginTenantDefaultParams, gen.ModelGatewayPluginTenantDefaultRequest
SetModelGatewayPluginTenantDefaultWithBody string, *gen.SetModelGatewayPluginTenantDefaultParams, string, io.Reader
SetProjectQuota string, *gen.SetProjectQuotaParams, gen.QuotaLimits
SetProjectQuotaWithBody string, *gen.SetProjectQuotaParams, string, io.Reader
SetTargetK8sCredential string, *gen.SetTargetK8sCredentialParams, gen.K8sCredentialInput
SetTargetK8sCredentialWithBody string, *gen.SetTargetK8sCredentialParams, string, io.Reader
SetTargetSandboxCredential string, *gen.SetTargetSandboxCredentialParams, gen.SandboxCredentialInput
SetTargetSandboxCredentialWithBody string, *gen.SetTargetSandboxCredentialParams, string, io.Reader
SetTargetVisibility string, *gen.SetTargetVisibilityParams, gen.SetTargetVisibilityRequest
SetTargetVisibilityWithBody string, *gen.SetTargetVisibilityParams, string, io.Reader
SetTenantBranding string, *gen.SetTenantBrandingParams, gen.Branding
SetTenantBrandingWithBody string, *gen.SetTenantBrandingParams, string, io.Reader
SetTenantImagePolicy string, *gen.SetTenantImagePolicyParams, gen.TenantImagePolicy
SetTenantImagePolicyWithBody string, *gen.SetTenantImagePolicyParams, string, io.Reader
SetTenantPlan string, *gen.SetTenantPlanParams, gen.SetTenantPlanRequest
SetTenantPlanWithBody string, *gen.SetTenantPlanParams, string, io.Reader
SetTenantSecurityPolicy string, *gen.SetTenantSecurityPolicyParams, gen.TenantSecurityPolicy
SetTenantSecurityPolicyWithBody string, *gen.SetTenantSecurityPolicyParams, string, io.Reader
Signup gen.SignupRequest
SignupWithBody string, io.Reader
SnapshotInstance string, *gen.SnapshotInstanceParams
StartInstance string, *gen.StartInstanceParams
StopInstance string, *gen.StopInstanceParams
StreamEvents *gen.StreamEventsParams
SuspendTenant string, *gen.SuspendTenantParams, gen.TenantStatusChange
SuspendTenantWithBody string, *gen.SuspendTenantParams, string, io.Reader
SyncModelGatewayProviderBackendCosts string, *gen.SyncModelGatewayProviderBackendCostsParams, gen.SyncBackendCostsRequest
SyncModelGatewayProviderBackendCostsWithBody string, *gen.SyncModelGatewayProviderBackendCostsParams, string, io.Reader
SyncModelGatewayProviderModels string, *gen.SyncModelGatewayProviderModelsParams
TestModelGatewayProvider string, *gen.TestModelGatewayProviderParams
TestModelProvider string, *gen.TestModelProviderParams
TestTenantSSO string, *gen.TestTenantSSOParams
TransferInstance string, *gen.TransferInstanceParams, gen.TransferInstanceRequest
TransferInstanceWithBody string, *gen.TransferInstanceParams, string, io.Reader
UnarchiveProject string, *gen.UnarchiveProjectParams
UncordonNode string, string, *gen.UncordonNodeParams
UndeleteInstance string, *gen.UndeleteInstanceParams
UnpinInstance string, *gen.UnpinInstanceParams
UpdateAgent string, *gen.UpdateAgentParams, gen.UpdateAgentRequest
UpdateAgentPackageSettings *gen.UpdateAgentPackageSettingsParams, gen.AgentPackageSettings
UpdateAgentPackageSettingsWithBody *gen.UpdateAgentPackageSettingsParams, string, io.Reader
UpdateAgentPlugin string, *gen.UpdateAgentPluginParams, gen.UpdateAgentPluginRequest
UpdateAgentPluginWithBody string, *gen.UpdateAgentPluginParams, string, io.Reader
UpdateAgentWithBody string, *gen.UpdateAgentParams, string, io.Reader
UpdateCustomImage string, *gen.UpdateCustomImageParams, gen.UpdateCustomImageRequest
UpdateCustomImageWithBody string, *gen.UpdateCustomImageParams, string, io.Reader
UpdateDesktopReleasePolicy gen.DesktopChannel, *gen.UpdateDesktopReleasePolicyParams, gen.DesktopChannelPolicyUpdate
UpdateDesktopReleasePolicyWithBody gen.DesktopChannel, *gen.UpdateDesktopReleasePolicyParams, string, io.Reader
UpdateImageBuildSettings *gen.UpdateImageBuildSettingsParams, gen.ImageBuildSettings
UpdateImageBuildSettingsWithBody *gen.UpdateImageBuildSettingsParams, string, io.Reader
UpdateInstance string, *gen.UpdateInstanceParams, gen.UpdateInstanceRequest
UpdateInstanceClass string, *gen.UpdateInstanceClassParams, gen.InstanceClassInput
UpdateInstanceClassWithBody string, *gen.UpdateInstanceClassParams, string, io.Reader
UpdateInstanceLogSettings *gen.UpdateInstanceLogSettingsParams, gen.InstanceLogSettings
UpdateInstanceLogSettingsWithBody *gen.UpdateInstanceLogSettingsParams, string, io.Reader
UpdateInstanceWithBody string, *gen.UpdateInstanceParams, string, io.Reader
UpdateMcpServer string, *gen.UpdateMcpServerParams, gen.UpdateMcpServerRequest
UpdateMcpServerWithBody string, *gen.UpdateMcpServerParams, string, io.Reader
UpdateMe *gen.UpdateMeParams, gen.UpdateMeRequest
UpdateMeWithBody *gen.UpdateMeParams, string, io.Reader
UpdateModelCatalogEntry string, string, *gen.UpdateModelCatalogEntryParams, gen.UpdateModelCatalogEntryRequest
UpdateModelCatalogEntryWithBody string, string, *gen.UpdateModelCatalogEntryParams, string, io.Reader
UpdateModelGatewayAccount string, string, *gen.UpdateModelGatewayAccountParams, gen.UpdateModelGatewayAccountRequest
UpdateModelGatewayAccountWithBody string, string, *gen.UpdateModelGatewayAccountParams, string, io.Reader
UpdateModelGatewayProvider string, *gen.UpdateModelGatewayProviderParams, gen.UpdateModelGatewayProviderRequest
UpdateModelGatewayProviderWithBody string, *gen.UpdateModelGatewayProviderParams, string, io.Reader
UpdateModelGatewaySettings *gen.UpdateModelGatewaySettingsParams, gen.ModelGatewaySettingsUpdate
UpdateModelGatewaySettingsWithBody *gen.UpdateModelGatewaySettingsParams, string, io.Reader
UpdateModelProvider string, *gen.UpdateModelProviderParams, gen.UpdateModelProviderRequest
UpdateModelProviderSettings *gen.UpdateModelProviderSettingsParams, gen.ModelProviderSettingsUpdate
UpdateModelProviderSettingsWithBody *gen.UpdateModelProviderSettingsParams, string, io.Reader
UpdateModelProviderWithBody string, *gen.UpdateModelProviderParams, string, io.Reader
UpdateModelRouteGroup string, *gen.UpdateModelRouteGroupParams, gen.UpdateModelRouteGroupRequest
UpdateModelRouteGroupWithBody string, *gen.UpdateModelRouteGroupParams, string, io.Reader
UpdatePlan string, *gen.UpdatePlanParams, gen.PlanUpdate
UpdatePlanWithBody string, *gen.UpdatePlanParams, string, io.Reader
UpdateProject string, *gen.UpdateProjectParams, gen.ProjectUpdate
UpdateProjectMember string, string, *gen.UpdateProjectMemberParams, gen.UpdateProjectMemberRequest
UpdateProjectMemberWithBody string, string, *gen.UpdateProjectMemberParams, string, io.Reader
UpdateProjectWithBody string, *gen.UpdateProjectParams, string, io.Reader
UpdateRelaySettings *gen.UpdateRelaySettingsParams, gen.RelaySettings
UpdateRelaySettingsWithBody *gen.UpdateRelaySettingsParams, string, io.Reader
UpdateSandboxDriverSettings *gen.UpdateSandboxDriverSettingsParams, gen.SandboxDriverSettings
UpdateSandboxDriverSettingsWithBody *gen.UpdateSandboxDriverSettingsParams, string, io.Reader
UpdateSandboxInstanceSettings *gen.UpdateSandboxInstanceSettingsParams, gen.SandboxInstanceSettingsUpdate
UpdateSandboxInstanceSettingsWithBody *gen.UpdateSandboxInstanceSettingsParams, string, io.Reader
UpdateSecret string, *gen.UpdateSecretParams, gen.UpdateSecretRequest
UpdateSecretEnvSettings *gen.UpdateSecretEnvSettingsParams, gen.SecretEnvSettingsUpdate
UpdateSecretEnvSettingsWithBody *gen.UpdateSecretEnvSettingsParams, string, io.Reader
UpdateSecretWithBody string, *gen.UpdateSecretParams, string, io.Reader
UpdateServiceAccount string, *gen.UpdateServiceAccountParams, gen.UpdateServiceAccountRequest
UpdateServiceAccountWithBody string, *gen.UpdateServiceAccountParams, string, io.Reader
UpdateSkill string, *gen.UpdateSkillParams, gen.UpdateSkillRequest
UpdateSkillWithBody string, *gen.UpdateSkillParams, string, io.Reader
UpdateSystemSettings *gen.UpdateSystemSettingsParams, gen.SystemSettingsUpdate
UpdateSystemSettingsWithBody *gen.UpdateSystemSettingsParams, string, io.Reader
UpdateTarget string, *gen.UpdateTargetParams, gen.UpdateTargetRequest
UpdateTargetWithBody string, *gen.UpdateTargetParams, string, io.Reader
UpdateTenant string, *gen.UpdateTenantParams, gen.TenantUpdate
UpdateTenantAgent string, *gen.UpdateTenantAgentParams, gen.UpdateTenantAgentRequest
UpdateTenantAgentPackagePolicy *gen.UpdateTenantAgentPackagePolicyParams, gen.UpdateTenantAgentPackagePolicyRequest
UpdateTenantAgentPackagePolicyWithBody *gen.UpdateTenantAgentPackagePolicyParams, string, io.Reader
UpdateTenantAgentWithBody string, *gen.UpdateTenantAgentParams, string, io.Reader
UpdateTenantDomain string, *gen.UpdateTenantDomainParams, gen.UpdateTenantDomainJSONRequestBody
UpdateTenantDomainWithBody string, *gen.UpdateTenantDomainParams, string, io.Reader
UpdateTenantMember string, string, *gen.UpdateTenantMemberParams, gen.UpdateMemberRequest
UpdateTenantMemberWithBody string, string, *gen.UpdateTenantMemberParams, string, io.Reader
UpdateTenantWithBody string, *gen.UpdateTenantParams, string, io.Reader
UpgradeInstance string, *gen.UpgradeInstanceParams, gen.UpgradeInstanceRequest
UpgradeInstanceWithBody string, *gen.UpgradeInstanceParams, string, io.Reader
UploadAgentArtifactWithBody string, string, string, *gen.UploadAgentArtifactParams, string, io.Reader
VerifyAgentVersion string, string, *gen.VerifyAgentVersionParams
VerifyOIDCEmail gen.OIDCVerificationTokenRequest
VerifyOIDCEmailWithBody string, io.Reader
VerifyRuntime string, *gen.VerifyRuntimeParams
VerifySignup gen.VerifySignupJSONRequestBody
VerifySignupWithBody string, io.Reader
VerifyTargetK8sCredential string, *gen.VerifyTargetK8sCredentialParams
VerifyTargetSandboxCredential string, *gen.VerifyTargetSandboxCredentialParams
VerifyTenantDomain string, *gen.VerifyTenantDomainParams
WaiveCustomImageBuildScan string, *gen.WaiveCustomImageBuildScanParams, gen.WaiveCustomImageBuildScanRequest
WaiveCustomImageBuildScanWithBody string, *gen.WaiveCustomImageBuildScanParams, string, io.Reader
WakeInstance string, *gen.WakeInstanceParams
`
