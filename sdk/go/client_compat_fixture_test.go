// Code generated from baseline f9d5b303 interface signatures to verify Go SDK interface backwards compatibility. DO NOT EDIT.
package opengent

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/opengent7/opengent/sdk/go/gen"
)

// baselineRawClient implements the exact 520-method f9d5b303 gen.ClientInterface without any Phase 3 methods.
type baselineRawClient struct{}

func (*baselineRawClient) GetTenantAgentPackagePolicy(ctx context.Context, params *gen.GetTenantAgentPackagePolicyParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenantAgentPackagePolicyWithBody(ctx context.Context, params *gen.UpdateTenantAgentPackagePolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenantAgentPackagePolicy(ctx context.Context, params *gen.UpdateTenantAgentPackagePolicyParams, body gen.UpdateTenantAgentPackagePolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListAgentPlugins(ctx context.Context, params *gen.ListAgentPluginsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateAgentPluginWithBody(ctx context.Context, params *gen.CreateAgentPluginParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateAgentPlugin(ctx context.Context, params *gen.CreateAgentPluginParams, body gen.CreateAgentPluginJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteAgentPlugin(ctx context.Context, plugin string, params *gen.DeleteAgentPluginParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetAgentPlugin(ctx context.Context, plugin string, params *gen.GetAgentPluginParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateAgentPluginWithBody(ctx context.Context, plugin string, params *gen.UpdateAgentPluginParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateAgentPlugin(ctx context.Context, plugin string, params *gen.UpdateAgentPluginParams, body gen.UpdateAgentPluginJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetAgentPluginEgress(ctx context.Context, plugin string, params *gen.GetAgentPluginEgressParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) AllowAgentPluginEgressWithBody(ctx context.Context, plugin string, params *gen.AllowAgentPluginEgressParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) AllowAgentPluginEgress(ctx context.Context, plugin string, params *gen.AllowAgentPluginEgressParams, body gen.AllowAgentPluginEgressJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListAgentPluginVersions(ctx context.Context, plugin string, params *gen.ListAgentPluginVersionsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateAgentPluginVersionWithBody(ctx context.Context, plugin string, params *gen.CreateAgentPluginVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateAgentPluginVersion(ctx context.Context, plugin string, params *gen.CreateAgentPluginVersionParams, body gen.CreateAgentPluginVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ApproveAgentPluginVersionWithBody(ctx context.Context, plugin string, version string, params *gen.ApproveAgentPluginVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ApproveAgentPluginVersion(ctx context.Context, plugin string, version string, params *gen.ApproveAgentPluginVersionParams, body gen.ApproveAgentPluginVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListAgents(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetAgent(ctx context.Context, agent string, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateAgentWithBody(ctx context.Context, agent string, params *gen.UpdateAgentParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateAgent(ctx context.Context, agent string, params *gen.UpdateAgentParams, body gen.UpdateAgentJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListAgentVersions(ctx context.Context, agent string, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateAgentVersionWithBody(ctx context.Context, agent string, params *gen.CreateAgentVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateAgentVersion(ctx context.Context, agent string, params *gen.CreateAgentVersionParams, body gen.CreateAgentVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UploadAgentArtifactWithBody(ctx context.Context, agent string, version string, platform string, params *gen.UploadAgentArtifactParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) BlockAgentVersionWithBody(ctx context.Context, agent string, version string, params *gen.BlockAgentVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) BlockAgentVersion(ctx context.Context, agent string, version string, params *gen.BlockAgentVersionParams, body gen.BlockAgentVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeprecateAgentVersion(ctx context.Context, agent string, version string, params *gen.DeprecateAgentVersionParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) FetchAgentArtifactsWithBody(ctx context.Context, agent string, version string, params *gen.FetchAgentArtifactsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) FetchAgentArtifacts(ctx context.Context, agent string, version string, params *gen.FetchAgentArtifactsParams, body gen.FetchAgentArtifactsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PublishAgentVersionWithBody(ctx context.Context, agent string, version string, params *gen.PublishAgentVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PublishAgentVersion(ctx context.Context, agent string, version string, params *gen.PublishAgentVersionParams, body gen.PublishAgentVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) VerifyAgentVersion(ctx context.Context, agent string, version string, params *gen.VerifyAgentVersionParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListAuditLogs(ctx context.Context, params *gen.ListAuditLogsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) LoginWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) Login(ctx context.Context, body gen.LoginJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) LogoutWithBody(ctx context.Context, params *gen.LogoutParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) Logout(ctx context.Context, params *gen.LogoutParams, body gen.LogoutJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateNativeAuthorizationWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateNativeAuthorization(ctx context.Context, body gen.CreateNativeAuthorizationJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ExchangeNativeAuthorizationWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ExchangeNativeAuthorization(ctx context.Context, body gen.ExchangeNativeAuthorizationJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) OidcAuthorize(ctx context.Context, tenantSlug string, params *gen.OidcAuthorizeParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) OidcCallback(ctx context.Context, tenantSlug string, params *gen.OidcCallbackParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetOIDCVerificationInfoWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetOIDCVerificationInfo(ctx context.Context, body gen.GetOIDCVerificationInfoJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) VerifyOIDCEmailWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) VerifyOIDCEmail(ctx context.Context, body gen.VerifyOIDCEmailJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RefreshTokenWithBody(ctx context.Context, params *gen.RefreshTokenParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RefreshToken(ctx context.Context, params *gen.RefreshTokenParams, body gen.RefreshTokenJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SignupWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) Signup(ctx context.Context, body gen.SignupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSignupOptions(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) VerifySignupWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) VerifySignup(ctx context.Context, body gen.VerifySignupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSSORoute(ctx context.Context, params *gen.GetSSORouteParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetBrandAsset(ctx context.Context, asset string, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetPublicBranding(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListBreakGlassGrants(ctx context.Context, params *gen.ListBreakGlassGrantsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetBreakGlassGrant(ctx context.Context, grant string, params *gen.GetBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ApproveBreakGlassGrant(ctx context.Context, grant string, params *gen.ApproveBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ConnectBreakGlassGrant(ctx context.Context, grant string, params *gen.ConnectBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DenyBreakGlassGrant(ctx context.Context, grant string, params *gen.DenyBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RevokeBreakGlassGrant(ctx context.Context, grant string, params *gen.RevokeBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListCapabilityAssignments(ctx context.Context, params *gen.ListCapabilityAssignmentsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetCapabilityAssignmentWithBody(ctx context.Context, params *gen.SetCapabilityAssignmentParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetCapabilityAssignment(ctx context.Context, params *gen.SetCapabilityAssignmentParams, body gen.SetCapabilityAssignmentJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetCustomImageBuild(ctx context.Context, build string, params *gen.GetCustomImageBuildParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetCustomImageBuildLogs(ctx context.Context, build string, params *gen.GetCustomImageBuildLogsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetCustomImageBuildScan(ctx context.Context, build string, params *gen.GetCustomImageBuildScanParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CancelCustomImageBuild(ctx context.Context, build string, params *gen.CancelCustomImageBuildParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RescanCustomImageBuild(ctx context.Context, build string, params *gen.RescanCustomImageBuildParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) WaiveCustomImageBuildScanWithBody(ctx context.Context, build string, params *gen.WaiveCustomImageBuildScanParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) WaiveCustomImageBuildScan(ctx context.Context, build string, params *gen.WaiveCustomImageBuildScanParams, body gen.WaiveCustomImageBuildScanJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListCustomImages(ctx context.Context, params *gen.ListCustomImagesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateCustomImageWithBody(ctx context.Context, params *gen.CreateCustomImageParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateCustomImage(ctx context.Context, params *gen.CreateCustomImageParams, body gen.CreateCustomImageJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteCustomImage(ctx context.Context, customImage string, params *gen.DeleteCustomImageParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetCustomImage(ctx context.Context, customImage string, params *gen.GetCustomImageParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateCustomImageWithBody(ctx context.Context, customImage string, params *gen.UpdateCustomImageParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateCustomImage(ctx context.Context, customImage string, params *gen.UpdateCustomImageParams, body gen.UpdateCustomImageJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListCustomImageBuilds(ctx context.Context, customImage string, params *gen.ListCustomImageBuildsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListCustomImageRevisions(ctx context.Context, customImage string, params *gen.ListCustomImageRevisionsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateCustomImageRevisionWithBody(ctx context.Context, customImage string, params *gen.CreateCustomImageRevisionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateCustomImageRevision(ctx context.Context, customImage string, params *gen.CreateCustomImageRevisionParams, body gen.CreateCustomImageRevisionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetCustomImageRevision(ctx context.Context, customImage string, revision int, params *gen.GetCustomImageRevisionParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ApproveCustomImageRevision(ctx context.Context, customImage string, revision int, params *gen.ApproveCustomImageRevisionParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RejectCustomImageRevisionWithBody(ctx context.Context, customImage string, revision int, params *gen.RejectCustomImageRevisionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RejectCustomImageRevision(ctx context.Context, customImage string, revision int, params *gen.RejectCustomImageRevisionParams, body gen.RejectCustomImageRevisionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) BuildCustomImageWithBody(ctx context.Context, customImage string, params *gen.BuildCustomImageParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) BuildCustomImage(ctx context.Context, customImage string, params *gen.BuildCustomImageParams, body gen.BuildCustomImageJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeprecateCustomImage(ctx context.Context, customImage string, params *gen.DeprecateCustomImageParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PublishCustomImageWithBody(ctx context.Context, customImage string, params *gen.PublishCustomImageParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PublishCustomImage(ctx context.Context, customImage string, params *gen.PublishCustomImageParams, body gen.PublishCustomImageJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RenderCustomImageSpecWithBody(ctx context.Context, params *gen.RenderCustomImageSpecParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RenderCustomImageSpec(ctx context.Context, params *gen.RenderCustomImageSpecParams, body gen.RenderCustomImageSpecJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListDesktopReleases(ctx context.Context, params *gen.ListDesktopReleasesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateDesktopReleaseWithBody(ctx context.Context, params *gen.CreateDesktopReleaseParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateDesktopRelease(ctx context.Context, params *gen.CreateDesktopReleaseParams, body gen.CreateDesktopReleaseJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetDesktopReleasePolicy(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateDesktopReleasePolicyWithBody(ctx context.Context, channel gen.DesktopChannel, params *gen.UpdateDesktopReleasePolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateDesktopReleasePolicy(ctx context.Context, channel gen.DesktopChannel, params *gen.UpdateDesktopReleasePolicyParams, body gen.UpdateDesktopReleasePolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListEgressBlocks(ctx context.Context, params *gen.ListEgressBlocksParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListEgressPresets(ctx context.Context, params *gen.ListEgressPresetsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetEgressPresetWithBody(ctx context.Context, preset gen.SetEgressPresetParamsPreset, params *gen.SetEgressPresetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetEgressPreset(ctx context.Context, preset gen.SetEgressPresetParamsPreset, params *gen.SetEgressPresetParams, body gen.SetEgressPresetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListEgressRuleRequests(ctx context.Context, params *gen.ListEgressRuleRequestsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateEgressRuleRequestWithBody(ctx context.Context, params *gen.CreateEgressRuleRequestParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateEgressRuleRequest(ctx context.Context, params *gen.CreateEgressRuleRequestParams, body gen.CreateEgressRuleRequestJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ApproveEgressRuleRequestWithBody(ctx context.Context, egressRequest string, params *gen.ApproveEgressRuleRequestParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ApproveEgressRuleRequest(ctx context.Context, egressRequest string, params *gen.ApproveEgressRuleRequestParams, body gen.ApproveEgressRuleRequestJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RejectEgressRuleRequestWithBody(ctx context.Context, egressRequest string, params *gen.RejectEgressRuleRequestParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RejectEgressRuleRequest(ctx context.Context, egressRequest string, params *gen.RejectEgressRuleRequestParams, body gen.RejectEgressRuleRequestJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListEgressRules(ctx context.Context, params *gen.ListEgressRulesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateEgressRuleWithBody(ctx context.Context, params *gen.CreateEgressRuleParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateEgressRule(ctx context.Context, params *gen.CreateEgressRuleParams, body gen.CreateEgressRuleJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteEgressRule(ctx context.Context, rule string, params *gen.DeleteEgressRuleParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) StreamEvents(ctx context.Context, params *gen.StreamEventsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetHealth(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListInstanceClasses(ctx context.Context, params *gen.ListInstanceClassesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateInstanceClassWithBody(ctx context.Context, params *gen.CreateInstanceClassParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateInstanceClass(ctx context.Context, params *gen.CreateInstanceClassParams, body gen.CreateInstanceClassJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteInstanceClass(ctx context.Context, class string, params *gen.DeleteInstanceClassParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateInstanceClassWithBody(ctx context.Context, class string, params *gen.UpdateInstanceClassParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateInstanceClass(ctx context.Context, class string, params *gen.UpdateInstanceClassParams, body gen.UpdateInstanceClassJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetInstanceStats(ctx context.Context, params *gen.GetInstanceStatsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListInstances(ctx context.Context, params *gen.ListInstancesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateInstanceWithBody(ctx context.Context, params *gen.CreateInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateInstance(ctx context.Context, params *gen.CreateInstanceParams, body gen.CreateInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteInstance(ctx context.Context, instance gen.InstancePath, params *gen.DeleteInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetInstance(ctx context.Context, instance gen.InstancePath, params *gen.GetInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateInstanceWithBody(ctx context.Context, instance gen.InstancePath, params *gen.UpdateInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateInstance(ctx context.Context, instance gen.InstancePath, params *gen.UpdateInstanceParams, body gen.UpdateInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetInstanceAgentVersions(ctx context.Context, instance gen.InstancePath, params *gen.GetInstanceAgentVersionsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetInstanceAgentVersionsWithBody(ctx context.Context, instance gen.InstancePath, params *gen.SetInstanceAgentVersionsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetInstanceAgentVersions(ctx context.Context, instance gen.InstancePath, params *gen.SetInstanceAgentVersionsParams, body gen.SetInstanceAgentVersionsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateBreakGlassGrantWithBody(ctx context.Context, instance gen.InstancePath, params *gen.CreateBreakGlassGrantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateBreakGlassGrant(ctx context.Context, instance gen.InstancePath, params *gen.CreateBreakGlassGrantParams, body gen.CreateBreakGlassGrantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListInstanceCapabilities(ctx context.Context, instance string, params *gen.ListInstanceCapabilitiesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetInstanceCapabilitiesWithBody(ctx context.Context, instance string, params *gen.SetInstanceCapabilitiesParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetInstanceCapabilities(ctx context.Context, instance string, params *gen.SetInstanceCapabilitiesParams, body gen.SetInstanceCapabilitiesJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListInstanceEvents(ctx context.Context, instance gen.InstancePath, params *gen.ListInstanceEventsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateGatewayTicket(ctx context.Context, instance gen.InstancePath, params *gen.CreateGatewayTicketParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetInstanceLogs(ctx context.Context, instance gen.InstancePath, params *gen.GetInstanceLogsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListInstanceOperations(ctx context.Context, instance gen.InstancePath, params *gen.ListInstanceOperationsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) OpenInstancePreviewWithBody(ctx context.Context, instance gen.InstancePath, params *gen.OpenInstancePreviewParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) OpenInstancePreview(ctx context.Context, instance gen.InstancePath, params *gen.OpenInstancePreviewParams, body gen.OpenInstancePreviewJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListInstanceSecretBindings(ctx context.Context, instance string, params *gen.ListInstanceSecretBindingsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetInstanceSecretBindingsWithBody(ctx context.Context, instance string, params *gen.SetInstanceSecretBindingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetInstanceSecretBindings(ctx context.Context, instance string, params *gen.SetInstanceSecretBindingsParams, body gen.SetInstanceSecretBindingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateInstanceShareWithBody(ctx context.Context, instance gen.InstancePath, params *gen.CreateInstanceShareParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateInstanceShare(ctx context.Context, instance gen.InstancePath, params *gen.CreateInstanceShareParams, body gen.CreateInstanceShareJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListInstanceSnapshots(ctx context.Context, instance gen.InstancePath, params *gen.ListInstanceSnapshotsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteInstanceSnapshot(ctx context.Context, instance gen.InstancePath, snapshot string, params *gen.DeleteInstanceSnapshotParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetInstanceSnapshot(ctx context.Context, instance gen.InstancePath, snapshot string, params *gen.GetInstanceSnapshotParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ArchiveInstanceWithBody(ctx context.Context, instance gen.InstancePath, params *gen.ArchiveInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ArchiveInstance(ctx context.Context, instance gen.InstancePath, params *gen.ArchiveInstanceParams, body gen.ArchiveInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ConnectInstance(ctx context.Context, instance gen.InstancePath, params *gen.ConnectInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) HibernateInstance(ctx context.Context, instance gen.InstancePath, params *gen.HibernateInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) KeepInstanceAwakeWithBody(ctx context.Context, instance gen.InstancePath, params *gen.KeepInstanceAwakeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) KeepInstanceAwake(ctx context.Context, instance gen.InstancePath, params *gen.KeepInstanceAwakeParams, body gen.KeepInstanceAwakeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateMcpConnectionWithBody(ctx context.Context, instance gen.InstancePath, params *gen.CreateMcpConnectionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateMcpConnection(ctx context.Context, instance gen.InstancePath, params *gen.CreateMcpConnectionParams, body gen.CreateMcpConnectionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) OpenInstanceIde(ctx context.Context, instance gen.InstancePath, params *gen.OpenInstanceIdeParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PinInstance(ctx context.Context, instance gen.InstancePath, params *gen.PinInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RebuildInstanceWithBody(ctx context.Context, instance gen.InstancePath, params *gen.RebuildInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RebuildInstance(ctx context.Context, instance gen.InstancePath, params *gen.RebuildInstanceParams, body gen.RebuildInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RestartInstance(ctx context.Context, instance gen.InstancePath, params *gen.RestartInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RestoreInstanceWithBody(ctx context.Context, instance gen.InstancePath, params *gen.RestoreInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RestoreInstance(ctx context.Context, instance gen.InstancePath, params *gen.RestoreInstanceParams, body gen.RestoreInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RetryInstance(ctx context.Context, instance gen.InstancePath, params *gen.RetryInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RevokeInstanceSessions(ctx context.Context, instance gen.InstancePath, params *gen.RevokeInstanceSessionsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SnapshotInstance(ctx context.Context, instance gen.InstancePath, params *gen.SnapshotInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) StartInstance(ctx context.Context, instance gen.InstancePath, params *gen.StartInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) StopInstance(ctx context.Context, instance gen.InstancePath, params *gen.StopInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) TransferInstanceWithBody(ctx context.Context, instance gen.InstancePath, params *gen.TransferInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) TransferInstance(ctx context.Context, instance gen.InstancePath, params *gen.TransferInstanceParams, body gen.TransferInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UndeleteInstance(ctx context.Context, instance gen.InstancePath, params *gen.UndeleteInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UnpinInstance(ctx context.Context, instance gen.InstancePath, params *gen.UnpinInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpgradeInstanceWithBody(ctx context.Context, instance gen.InstancePath, params *gen.UpgradeInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpgradeInstance(ctx context.Context, instance gen.InstancePath, params *gen.UpgradeInstanceParams, body gen.UpgradeInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) WakeInstance(ctx context.Context, instance gen.InstancePath, params *gen.WakeInstanceParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) AcceptInvitationWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) AcceptInvitation(ctx context.Context, body gen.AcceptInvitationJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PreviewInvitationWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PreviewInvitation(ctx context.Context, body gen.PreviewInvitationJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListLifecyclePolicies(ctx context.Context, params *gen.ListLifecyclePoliciesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteLifecyclePolicy(ctx context.Context, level gen.LifecyclePolicyLevel, scopeId string, params *gen.DeleteLifecyclePolicyParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetLifecyclePolicy(ctx context.Context, level gen.LifecyclePolicyLevel, scopeId string, params *gen.GetLifecyclePolicyParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetLifecyclePolicyWithBody(ctx context.Context, level gen.LifecyclePolicyLevel, scopeId string, params *gen.SetLifecyclePolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetLifecyclePolicy(ctx context.Context, level gen.LifecyclePolicyLevel, scopeId string, params *gen.SetLifecyclePolicyParams, body gen.SetLifecyclePolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetEffectiveLifecyclePolicy(ctx context.Context, params *gen.GetEffectiveLifecyclePolicyParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListMcpServers(ctx context.Context, params *gen.ListMcpServersParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateMcpServerWithBody(ctx context.Context, params *gen.CreateMcpServerParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateMcpServer(ctx context.Context, params *gen.CreateMcpServerParams, body gen.CreateMcpServerJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteMcpServer(ctx context.Context, mcpServer string, params *gen.DeleteMcpServerParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetMcpServer(ctx context.Context, mcpServer string, params *gen.GetMcpServerParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateMcpServerWithBody(ctx context.Context, mcpServer string, params *gen.UpdateMcpServerParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateMcpServer(ctx context.Context, mcpServer string, params *gen.UpdateMcpServerParams, body gen.UpdateMcpServerJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetMcpServerEgress(ctx context.Context, mcpServer string, params *gen.GetMcpServerEgressParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) AllowMcpServerEgressWithBody(ctx context.Context, mcpServer string, params *gen.AllowMcpServerEgressParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) AllowMcpServerEgress(ctx context.Context, mcpServer string, params *gen.AllowMcpServerEgressParams, body gen.AllowMcpServerEgressJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetMe(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateMeWithBody(ctx context.Context, params *gen.UpdateMeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateMe(ctx context.Context, params *gen.UpdateMeParams, body gen.UpdateMeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListMyAPITokens(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateMyAPITokenWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateMyAPIToken(ctx context.Context, body gen.CreateMyAPITokenJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RevokeMyAPIToken(ctx context.Context, token string, params *gen.RevokeMyAPITokenParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetMyLlmUsage(ctx context.Context, params *gen.GetMyLlmUsageParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListMyLlmUsageRequests(ctx context.Context, params *gen.ListMyLlmUsageRequestsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListMyModelKeys(ctx context.Context, params *gen.ListMyModelKeysParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateMyModelKeyWithBody(ctx context.Context, params *gen.CreateMyModelKeyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateMyModelKey(ctx context.Context, params *gen.CreateMyModelKeyParams, body gen.CreateMyModelKeyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListMyModelKeyModels(ctx context.Context, params *gen.ListMyModelKeyModelsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RevokeMyModelKey(ctx context.Context, key gen.ModelVirtualKeyPath, params *gen.RevokeMyModelKeyParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RotateMyModelKeyWithBody(ctx context.Context, key gen.ModelVirtualKeyPath, params *gen.RotateMyModelKeyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RotateMyModelKey(ctx context.Context, key gen.ModelVirtualKeyPath, params *gen.RotateMyModelKeyParams, body gen.RotateMyModelKeyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListMyNotifications(ctx context.Context, params *gen.ListMyNotificationsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) MarkNotificationRead(ctx context.Context, notification string, params *gen.MarkNotificationReadParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) MarkAllNotificationsRead(ctx context.Context, params *gen.MarkAllNotificationsReadParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ChangeMyPasswordWithBody(ctx context.Context, params *gen.ChangeMyPasswordParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ChangeMyPassword(ctx context.Context, params *gen.ChangeMyPasswordParams, body gen.ChangeMyPasswordJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListMySessions(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RevokeMySession(ctx context.Context, session string, params *gen.RevokeMySessionParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayOperation(ctx context.Context, operation string, params *gen.GetModelGatewayOperationParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelGatewayPlugins(ctx context.Context, params *gen.ListModelGatewayPluginsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DisableModelGatewayPlugin(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.DisableModelGatewayPluginParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) EnableModelGatewayPlugin(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.EnableModelGatewayPluginParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelGatewayPresets(ctx context.Context, params *gen.ListModelGatewayPresetsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelGatewayProviders(ctx context.Context, params *gen.ListModelGatewayProvidersParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelGatewayProviderWithBody(ctx context.Context, params *gen.CreateModelGatewayProviderParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelGatewayProvider(ctx context.Context, params *gen.CreateModelGatewayProviderParams, body gen.CreateModelGatewayProviderJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteModelGatewayProvider(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.DeleteModelGatewayProviderParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayProvider(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelGatewayProviderWithBody(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.UpdateModelGatewayProviderParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelGatewayProvider(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.UpdateModelGatewayProviderParams, body gen.UpdateModelGatewayProviderJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelGatewayAccounts(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.ListModelGatewayAccountsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelGatewayAccountWithBody(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CreateModelGatewayAccountParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelGatewayAccount(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CreateModelGatewayAccountParams, body gen.CreateModelGatewayAccountJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteModelGatewayAccount(ctx context.Context, provider gen.ModelGatewayProviderPath, account string, params *gen.DeleteModelGatewayAccountParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayAccount(ctx context.Context, provider gen.ModelGatewayProviderPath, account string, params *gen.GetModelGatewayAccountParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelGatewayAccountWithBody(ctx context.Context, provider gen.ModelGatewayProviderPath, account string, params *gen.UpdateModelGatewayAccountParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelGatewayAccount(ctx context.Context, provider gen.ModelGatewayProviderPath, account string, params *gen.UpdateModelGatewayAccountParams, body gen.UpdateModelGatewayAccountJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayProviderCapabilities(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderCapabilitiesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayProviderExternalAccounts(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalAccountsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayProviderExternalPricing(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalPricingParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayProviderExternalQuota(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalQuotaParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayProviderExternalRoutes(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalRoutesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayProviderExternalUsage(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalUsageParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayProviderModelSync(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderModelSyncParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelCatalogEntries(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.ListModelCatalogEntriesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelCatalogEntryWithBody(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CreateModelCatalogEntryParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelCatalogEntry(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CreateModelCatalogEntryParams, body gen.CreateModelCatalogEntryJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteModelCatalogEntry(ctx context.Context, provider gen.ModelGatewayProviderPath, model string, params *gen.DeleteModelCatalogEntryParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelCatalogEntry(ctx context.Context, provider gen.ModelGatewayProviderPath, model string, params *gen.GetModelCatalogEntryParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelCatalogEntryWithBody(ctx context.Context, provider gen.ModelGatewayProviderPath, model string, params *gen.UpdateModelCatalogEntryParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelCatalogEntry(ctx context.Context, provider gen.ModelGatewayProviderPath, model string, params *gen.UpdateModelCatalogEntryParams, body gen.UpdateModelCatalogEntryJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelGatewayProviderOperations(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.ListModelGatewayProviderOperationsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewayProviderReconciliation(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderReconciliationParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelGatewayProviderUpstreamModels(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.ListModelGatewayProviderUpstreamModelsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CheckModelGatewayProviderManagement(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CheckModelGatewayProviderManagementParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RotateModelGatewayProviderInferenceKey(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.RotateModelGatewayProviderInferenceKeyParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SyncModelGatewayProviderBackendCostsWithBody(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.SyncModelGatewayProviderBackendCostsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SyncModelGatewayProviderBackendCosts(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.SyncModelGatewayProviderBackendCostsParams, body gen.SyncModelGatewayProviderBackendCostsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SyncModelGatewayProviderModels(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.SyncModelGatewayProviderModelsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) TestModelGatewayProvider(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.TestModelGatewayProviderParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DetectModelGatewayProtocolsWithBody(ctx context.Context, params *gen.DetectModelGatewayProtocolsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DetectModelGatewayProtocols(ctx context.Context, params *gen.DetectModelGatewayProtocolsParams, body gen.DetectModelGatewayProtocolsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) FetchModelGatewayUpstreamModelsWithBody(ctx context.Context, params *gen.FetchModelGatewayUpstreamModelsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) FetchModelGatewayUpstreamModels(ctx context.Context, params *gen.FetchModelGatewayUpstreamModelsParams, body gen.FetchModelGatewayUpstreamModelsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelVirtualKeys(ctx context.Context, params *gen.ListModelVirtualKeysParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RevokeModelVirtualKey(ctx context.Context, key gen.ModelVirtualKeyPath, params *gen.RevokeModelVirtualKeyParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelProviderSettings(ctx context.Context, params *gen.GetModelProviderSettingsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelProviderSettingsWithBody(ctx context.Context, params *gen.UpdateModelProviderSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelProviderSettings(ctx context.Context, params *gen.UpdateModelProviderSettingsParams, body gen.UpdateModelProviderSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelProviders(ctx context.Context, params *gen.ListModelProvidersParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelProviderWithBody(ctx context.Context, params *gen.CreateModelProviderParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelProvider(ctx context.Context, params *gen.CreateModelProviderParams, body gen.CreateModelProviderJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteModelProvider(ctx context.Context, provider string, params *gen.DeleteModelProviderParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelProvider(ctx context.Context, provider string, params *gen.GetModelProviderParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelProviderWithBody(ctx context.Context, provider string, params *gen.UpdateModelProviderParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelProvider(ctx context.Context, provider string, params *gen.UpdateModelProviderParams, body gen.UpdateModelProviderJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) TestModelProvider(ctx context.Context, provider string, params *gen.TestModelProviderParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelRouteGroups(ctx context.Context, params *gen.ListModelRouteGroupsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelRouteGroupWithBody(ctx context.Context, params *gen.CreateModelRouteGroupParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateModelRouteGroup(ctx context.Context, params *gen.CreateModelRouteGroupParams, body gen.CreateModelRouteGroupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteModelRouteGroup(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.DeleteModelRouteGroupParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelRouteGroup(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.GetModelRouteGroupParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelRouteGroupWithBody(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.UpdateModelRouteGroupParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelRouteGroup(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.UpdateModelRouteGroupParams, body gen.UpdateModelRouteGroupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelRouteGroupHealth(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.GetModelRouteGroupHealthParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListModelRouteGroupRevisions(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.ListModelRouteGroupRevisionsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelRouteGroupRevision(ctx context.Context, routeGroup gen.ModelRouteGroupPath, revision string, params *gen.GetModelRouteGroupRevisionParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PublishModelRouteGroupWithBody(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.PublishModelRouteGroupParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PublishModelRouteGroup(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.PublishModelRouteGroupParams, body gen.PublishModelRouteGroupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ResetModelRouteGroupCooldownWithBody(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.ResetModelRouteGroupCooldownParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ResetModelRouteGroupCooldown(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.ResetModelRouteGroupCooldownParams, body gen.ResetModelRouteGroupCooldownJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListOperations(ctx context.Context, params *gen.ListOperationsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetOperation(ctx context.Context, operation string, params *gen.GetOperationParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CancelOperation(ctx context.Context, operation string, params *gen.CancelOperationParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListPlans(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdatePlanWithBody(ctx context.Context, plan string, params *gen.UpdatePlanParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdatePlan(ctx context.Context, plan string, params *gen.UpdatePlanParams, body gen.UpdatePlanJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetAgentPackageSettings(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateAgentPackageSettingsWithBody(ctx context.Context, params *gen.UpdateAgentPackageSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateAgentPackageSettings(ctx context.Context, params *gen.UpdateAgentPackageSettingsParams, body gen.UpdateAgentPackageSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListPlatformAuditLogs(ctx context.Context, params *gen.ListPlatformAuditLogsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreatePlatformBrandAssetWithBody(ctx context.Context, params *gen.CreatePlatformBrandAssetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreatePlatformBrandAsset(ctx context.Context, params *gen.CreatePlatformBrandAssetParams, body gen.CreatePlatformBrandAssetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetImageBuildSettings(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateImageBuildSettingsWithBody(ctx context.Context, params *gen.UpdateImageBuildSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateImageBuildSettings(ctx context.Context, params *gen.UpdateImageBuildSettingsParams, body gen.UpdateImageBuildSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListPlatformImageBuilds(ctx context.Context, params *gen.ListPlatformImageBuildsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetInstanceLogSettings(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateInstanceLogSettingsWithBody(ctx context.Context, params *gen.UpdateInstanceLogSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateInstanceLogSettings(ctx context.Context, params *gen.UpdateInstanceLogSettingsParams, body gen.UpdateInstanceLogSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetModelGatewaySettings(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelGatewaySettingsWithBody(ctx context.Context, params *gen.UpdateModelGatewaySettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateModelGatewaySettings(ctx context.Context, params *gen.UpdateModelGatewaySettingsParams, body gen.UpdateModelGatewaySettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListPlatformModelGatewayPlugins(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) AllowModelGatewayPlugin(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.AllowModelGatewayPluginParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DenyModelGatewayPlugin(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.DenyModelGatewayPluginParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetModelGatewayPluginDedicatedManagementWithBody(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.SetModelGatewayPluginDedicatedManagementParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetModelGatewayPluginDedicatedManagement(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.SetModelGatewayPluginDedicatedManagementParams, body gen.SetModelGatewayPluginDedicatedManagementJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetModelGatewayPluginTenantDefaultWithBody(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.SetModelGatewayPluginTenantDefaultParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetModelGatewayPluginTenantDefault(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.SetModelGatewayPluginTenantDefaultParams, body gen.SetModelGatewayPluginTenantDefaultJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetPlatformOverview(ctx context.Context, params *gen.GetPlatformOverviewParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListPlatformProjects(ctx context.Context, params *gen.ListPlatformProjectsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListRelayCertRenewals(ctx context.Context, params *gen.ListRelayCertRenewalsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ApproveRelayCertRenewal(ctx context.Context, renewal string, params *gen.ApproveRelayCertRenewalParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RejectRelayCertRenewal(ctx context.Context, renewal string, params *gen.RejectRelayCertRenewalParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetRelaySettings(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateRelaySettingsWithBody(ctx context.Context, params *gen.UpdateRelaySettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateRelaySettings(ctx context.Context, params *gen.UpdateRelaySettingsParams, body gen.UpdateRelaySettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSandboxDriverSettings(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSandboxDriverSettingsWithBody(ctx context.Context, params *gen.UpdateSandboxDriverSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSandboxDriverSettings(ctx context.Context, params *gen.UpdateSandboxDriverSettingsParams, body gen.UpdateSandboxDriverSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSandboxInstanceSettings(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSandboxInstanceSettingsWithBody(ctx context.Context, params *gen.UpdateSandboxInstanceSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSandboxInstanceSettings(ctx context.Context, params *gen.UpdateSandboxInstanceSettingsParams, body gen.UpdateSandboxInstanceSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSecretEnvSettings(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSecretEnvSettingsWithBody(ctx context.Context, params *gen.UpdateSecretEnvSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSecretEnvSettings(ctx context.Context, params *gen.UpdateSecretEnvSettingsParams, body gen.UpdateSecretEnvSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListPlatformUsers(ctx context.Context, params *gen.ListPlatformUsersParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListPoolGrants(ctx context.Context, params *gen.ListPoolGrantsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreatePoolGrantWithBody(ctx context.Context, params *gen.CreatePoolGrantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreatePoolGrant(ctx context.Context, params *gen.CreatePoolGrantParams, body gen.CreatePoolGrantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeletePoolGrant(ctx context.Context, poolGrant string, params *gen.DeletePoolGrantParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListProjects(ctx context.Context, params *gen.ListProjectsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateProjectWithBody(ctx context.Context, params *gen.CreateProjectParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateProject(ctx context.Context, params *gen.CreateProjectParams, body gen.CreateProjectJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteProject(ctx context.Context, project string, params *gen.DeleteProjectParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetProject(ctx context.Context, project string, params *gen.GetProjectParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateProjectWithBody(ctx context.Context, project string, params *gen.UpdateProjectParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateProject(ctx context.Context, project string, params *gen.UpdateProjectParams, body gen.UpdateProjectJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListProjectImages(ctx context.Context, project string, params *gen.ListProjectImagesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListProjectMembers(ctx context.Context, project gen.ProjectPath, params *gen.ListProjectMembersParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) AddProjectMemberWithBody(ctx context.Context, project gen.ProjectPath, params *gen.AddProjectMemberParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) AddProjectMember(ctx context.Context, project gen.ProjectPath, params *gen.AddProjectMemberParams, body gen.AddProjectMemberJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RemoveProjectMember(ctx context.Context, project gen.ProjectPath, user gen.UserPath, params *gen.RemoveProjectMemberParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateProjectMemberWithBody(ctx context.Context, project gen.ProjectPath, user gen.UserPath, params *gen.UpdateProjectMemberParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateProjectMember(ctx context.Context, project gen.ProjectPath, user gen.UserPath, params *gen.UpdateProjectMemberParams, body gen.UpdateProjectMemberJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetProjectQuota(ctx context.Context, project gen.ProjectPath, params *gen.GetProjectQuotaParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetProjectQuotaWithBody(ctx context.Context, project gen.ProjectPath, params *gen.SetProjectQuotaParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetProjectQuota(ctx context.Context, project gen.ProjectPath, params *gen.SetProjectQuotaParams, body gen.SetProjectQuotaJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ArchiveProject(ctx context.Context, project gen.ProjectPath, params *gen.ArchiveProjectParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UnarchiveProject(ctx context.Context, project gen.ProjectPath, params *gen.UnarchiveProjectParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetTenantQuota(ctx context.Context, params *gen.GetTenantQuotaParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetMemberQuotaDefaultsWithBody(ctx context.Context, params *gen.SetMemberQuotaDefaultsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetMemberQuotaDefaults(ctx context.Context, params *gen.SetMemberQuotaDefaultsParams, body gen.SetMemberQuotaDefaultsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) IssueRegistryToken(ctx context.Context, params *gen.IssueRegistryTokenParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListRuntimeRollouts(ctx context.Context, params *gen.ListRuntimeRolloutsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateRuntimeRolloutWithBody(ctx context.Context, params *gen.CreateRuntimeRolloutParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateRuntimeRollout(ctx context.Context, params *gen.CreateRuntimeRolloutParams, body gen.CreateRuntimeRolloutJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetRuntimeRollout(ctx context.Context, rollout string, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CancelRuntimeRollout(ctx context.Context, rollout string, params *gen.CancelRuntimeRolloutParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PauseRuntimeRollout(ctx context.Context, rollout string, params *gen.PauseRuntimeRolloutParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PromoteRuntimeRolloutWithBody(ctx context.Context, rollout string, params *gen.PromoteRuntimeRolloutParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PromoteRuntimeRollout(ctx context.Context, rollout string, params *gen.PromoteRuntimeRolloutParams, body gen.PromoteRuntimeRolloutJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ResumeRuntimeRollout(ctx context.Context, rollout string, params *gen.ResumeRuntimeRolloutParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListRuntimes(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateRuntimeWithBody(ctx context.Context, params *gen.CreateRuntimeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateRuntime(ctx context.Context, params *gen.CreateRuntimeParams, body gen.CreateRuntimeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListRuntimeVerifications(ctx context.Context, runtimeVersion string, params *gen.ListRuntimeVerificationsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) BlockRuntimeWithBody(ctx context.Context, runtimeVersion string, params *gen.BlockRuntimeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) BlockRuntime(ctx context.Context, runtimeVersion string, params *gen.BlockRuntimeParams, body gen.BlockRuntimeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeprecateRuntime(ctx context.Context, runtimeVersion string, params *gen.DeprecateRuntimeParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PublishRuntime(ctx context.Context, runtimeVersion string, params *gen.PublishRuntimeParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetDefaultRuntimeWithBody(ctx context.Context, runtimeVersion string, params *gen.SetDefaultRuntimeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetDefaultRuntime(ctx context.Context, runtimeVersion string, params *gen.SetDefaultRuntimeParams, body gen.SetDefaultRuntimeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) VerifyRuntime(ctx context.Context, runtimeVersion string, params *gen.VerifyRuntimeParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListSandboxDrivers(ctx context.Context, params *gen.ListSandboxDriversParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListSecrets(ctx context.Context, params *gen.ListSecretsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateSecretWithBody(ctx context.Context, params *gen.CreateSecretParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateSecret(ctx context.Context, params *gen.CreateSecretParams, body gen.CreateSecretJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteSecret(ctx context.Context, secret string, params *gen.DeleteSecretParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSecret(ctx context.Context, secret string, params *gen.GetSecretParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSecretWithBody(ctx context.Context, secret string, params *gen.UpdateSecretParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSecret(ctx context.Context, secret string, params *gen.UpdateSecretParams, body gen.UpdateSecretJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListServiceAccounts(ctx context.Context, params *gen.ListServiceAccountsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateServiceAccountWithBody(ctx context.Context, params *gen.CreateServiceAccountParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateServiceAccount(ctx context.Context, params *gen.CreateServiceAccountParams, body gen.CreateServiceAccountJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetServiceAccount(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.GetServiceAccountParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateServiceAccountWithBody(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.UpdateServiceAccountParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateServiceAccount(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.UpdateServiceAccountParams, body gen.UpdateServiceAccountJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListServiceAccountKeys(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.ListServiceAccountKeysParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateServiceAccountKeyWithBody(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.CreateServiceAccountKeyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateServiceAccountKey(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.CreateServiceAccountKeyParams, body gen.CreateServiceAccountKeyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RevokeServiceAccountKey(ctx context.Context, serviceAccount gen.ServiceAccountPath, key string, params *gen.RevokeServiceAccountKeyParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSystemSettings(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSystemSettingsWithBody(ctx context.Context, params *gen.UpdateSystemSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSystemSettings(ctx context.Context, params *gen.UpdateSystemSettingsParams, body gen.UpdateSystemSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListSignupRequests(ctx context.Context, params *gen.ListSignupRequestsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ApproveSignupRequest(ctx context.Context, signupRequest string, params *gen.ApproveSignupRequestParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RejectSignupRequestWithBody(ctx context.Context, signupRequest string, params *gen.RejectSignupRequestParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RejectSignupRequest(ctx context.Context, signupRequest string, params *gen.RejectSignupRequestParams, body gen.RejectSignupRequestJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListSkills(ctx context.Context, params *gen.ListSkillsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateSkillWithBody(ctx context.Context, params *gen.CreateSkillParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateSkill(ctx context.Context, params *gen.CreateSkillParams, body gen.CreateSkillJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteSkill(ctx context.Context, skill string, params *gen.DeleteSkillParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSkill(ctx context.Context, skill string, params *gen.GetSkillParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSkillWithBody(ctx context.Context, skill string, params *gen.UpdateSkillParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateSkill(ctx context.Context, skill string, params *gen.UpdateSkillParams, body gen.UpdateSkillJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListSkillVersions(ctx context.Context, skill string, params *gen.ListSkillVersionsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateSkillVersionWithBody(ctx context.Context, skill string, params *gen.CreateSkillVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateSkillVersion(ctx context.Context, skill string, params *gen.CreateSkillVersionParams, body gen.CreateSkillVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSystemStatus(ctx context.Context, params *gen.GetSystemStatusParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListTargets(ctx context.Context, params *gen.ListTargetsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateTargetWithBody(ctx context.Context, params *gen.CreateTargetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateTarget(ctx context.Context, params *gen.CreateTargetParams, body gen.CreateTargetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteTarget(ctx context.Context, target string, params *gen.DeleteTargetParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetTarget(ctx context.Context, target string, params *gen.GetTargetParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTargetWithBody(ctx context.Context, target string, params *gen.UpdateTargetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTarget(ctx context.Context, target string, params *gen.UpdateTargetParams, body gen.UpdateTargetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetTargetEgressTranslation(ctx context.Context, target string, params *gen.GetTargetEgressTranslationParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetTargetK8sCredential(ctx context.Context, target string, params *gen.GetTargetK8sCredentialParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTargetK8sCredentialWithBody(ctx context.Context, target string, params *gen.SetTargetK8sCredentialParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTargetK8sCredential(ctx context.Context, target string, params *gen.SetTargetK8sCredentialParams, body gen.SetTargetK8sCredentialJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) VerifyTargetK8sCredential(ctx context.Context, target string, params *gen.VerifyTargetK8sCredentialParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetTargetK8sRbac(ctx context.Context, target string, params *gen.GetTargetK8sRbacParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListTargetNodes(ctx context.Context, target string, params *gen.ListTargetNodesParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteTargetNode(ctx context.Context, target string, node string, params *gen.DeleteTargetNodeParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CordonNode(ctx context.Context, target string, node string, params *gen.CordonNodeParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DrainNode(ctx context.Context, target string, node string, params *gen.DrainNodeParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UncordonNode(ctx context.Context, target string, node string, params *gen.UncordonNodeParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateRegistrationToken(ctx context.Context, target string, params *gen.CreateRegistrationTokenParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetTargetSandboxCredential(ctx context.Context, target string, params *gen.GetTargetSandboxCredentialParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTargetSandboxCredentialWithBody(ctx context.Context, target string, params *gen.SetTargetSandboxCredentialParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTargetSandboxCredential(ctx context.Context, target string, params *gen.SetTargetSandboxCredentialParams, body gen.SetTargetSandboxCredentialJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) VerifyTargetSandboxCredential(ctx context.Context, target string, params *gen.VerifyTargetSandboxCredentialParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateSSHInstallWithBody(ctx context.Context, target string, params *gen.CreateSSHInstallParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateSSHInstall(ctx context.Context, target string, params *gen.CreateSSHInstallParams, body gen.CreateSSHInstallJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetSSHInstall(ctx context.Context, target string, install string, params *gen.GetSSHInstallParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTargetVisibilityWithBody(ctx context.Context, target string, params *gen.SetTargetVisibilityParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTargetVisibility(ctx context.Context, target string, params *gen.SetTargetVisibilityParams, body gen.SetTargetVisibilityJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ReapplyTargetSandboxEgress(ctx context.Context, target string, params *gen.ReapplyTargetSandboxEgressParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListTenantAgents(ctx context.Context, params *gen.ListTenantAgentsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenantAgentWithBody(ctx context.Context, agent string, params *gen.UpdateTenantAgentParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenantAgent(ctx context.Context, agent string, params *gen.UpdateTenantAgentParams, body gen.UpdateTenantAgentJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListTenantDomains(ctx context.Context, params *gen.ListTenantDomainsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateTenantDomainWithBody(ctx context.Context, params *gen.CreateTenantDomainParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateTenantDomain(ctx context.Context, params *gen.CreateTenantDomainParams, body gen.CreateTenantDomainJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteTenantDomain(ctx context.Context, id string, params *gen.DeleteTenantDomainParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenantDomainWithBody(ctx context.Context, id string, params *gen.UpdateTenantDomainParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenantDomain(ctx context.Context, id string, params *gen.UpdateTenantDomainParams, body gen.UpdateTenantDomainJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) VerifyTenantDomain(ctx context.Context, id string, params *gen.VerifyTenantDomainParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListTenants(ctx context.Context, params *gen.ListTenantsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateTenantWithBody(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateTenant(ctx context.Context, body gen.CreateTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetTenant(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenantWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.UpdateTenantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenant(ctx context.Context, tenant gen.TenantPath, params *gen.UpdateTenantParams, body gen.UpdateTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListAvailablePlans(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateTenantBrandAssetWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.CreateTenantBrandAssetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) CreateTenantBrandAsset(ctx context.Context, tenant gen.TenantPath, params *gen.CreateTenantBrandAssetParams, body gen.CreateTenantBrandAssetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTenantBrandingWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantBrandingParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTenantBranding(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantBrandingParams, body gen.SetTenantBrandingJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ExportTenantData(ctx context.Context, tenant gen.TenantPath, params *gen.ExportTenantDataParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetTenantImagePolicy(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTenantImagePolicyWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantImagePolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTenantImagePolicy(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantImagePolicyParams, body gen.SetTenantImagePolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListInvitations(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RevokeInvitation(ctx context.Context, tenant gen.TenantPath, invitation string, params *gen.RevokeInvitationParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListTenantMembers(ctx context.Context, tenant gen.TenantPath, params *gen.ListTenantMembersParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) InviteTenantMemberWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.InviteTenantMemberParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) InviteTenantMember(ctx context.Context, tenant gen.TenantPath, params *gen.InviteTenantMemberParams, body gen.InviteTenantMemberJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DisableTenantMember(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.DisableTenantMemberParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenantMemberWithBody(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.UpdateTenantMemberParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) UpdateTenantMember(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.UpdateTenantMemberParams, body gen.UpdateTenantMemberJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetMemberQuota(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetMemberQuotaWithBody(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.SetMemberQuotaParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetMemberQuota(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.SetMemberQuotaParams, body gen.SetMemberQuotaJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTenantPlanWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantPlanParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTenantPlan(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantPlanParams, body gen.SetTenantPlanJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTenantSecurityPolicyWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantSecurityPolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SetTenantSecurityPolicy(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantSecurityPolicyParams, body gen.SetTenantSecurityPolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetTenantSSO(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PutTenantSSOWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.PutTenantSSOParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) PutTenantSSO(ctx context.Context, tenant gen.TenantPath, params *gen.PutTenantSSOParams, body gen.PutTenantSSOJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) TestTenantSSO(ctx context.Context, tenant gen.TenantPath, params *gen.TestTenantSSOParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ChangeTenantPlanWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.ChangeTenantPlanParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ChangeTenantPlan(ctx context.Context, tenant gen.TenantPath, params *gen.ChangeTenantPlanParams, body gen.ChangeTenantPlanJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteTenantWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.DeleteTenantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) DeleteTenant(ctx context.Context, tenant gen.TenantPath, params *gen.DeleteTenantParams, body gen.DeleteTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) EnterTenantView(ctx context.Context, tenant gen.TenantPath, params *gen.EnterTenantViewParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) RestoreTenant(ctx context.Context, tenant gen.TenantPath, params *gen.RestoreTenantParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ResumeTenantWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.ResumeTenantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ResumeTenant(ctx context.Context, tenant gen.TenantPath, params *gen.ResumeTenantParams, body gen.ResumeTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SuspendTenantWithBody(ctx context.Context, tenant gen.TenantPath, params *gen.SuspendTenantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) SuspendTenant(ctx context.Context, tenant gen.TenantPath, params *gen.SuspendTenantParams, body gen.SuspendTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetDailyUsage(ctx context.Context, params *gen.GetDailyUsageParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetLlmUsageOverview(ctx context.Context, params *gen.GetLlmUsageOverviewParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListLlmUsageBackendCosts(ctx context.Context, params *gen.ListLlmUsageBackendCostsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetLlmUsageReport(ctx context.Context, params *gen.GetLlmUsageReportParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ExportLlmUsageReport(ctx context.Context, params *gen.ExportLlmUsageReportParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ListLlmUsageRequests(ctx context.Context, params *gen.ListLlmUsageRequestsParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) GetUsageReport(ctx context.Context, params *gen.GetUsageReportParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}
func (*baselineRawClient) ExportUsageReport(ctx context.Context, params *gen.ExportUsageReportParams, reqEditors ...gen.RequestEditorFn) (*http.Response, error) {
	return nil, nil
}

// baselineRespClient implements the exact 520-method f9d5b303 gen.ClientWithResponsesInterface without any Phase 3 methods.
type baselineRespClient struct{}

func (*baselineRespClient) GetTenantAgentPackagePolicyWithResponse(ctx context.Context, params *gen.GetTenantAgentPackagePolicyParams, reqEditors ...gen.RequestEditorFn) (*gen.GetTenantAgentPackagePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantAgentPackagePolicyWithBodyWithResponse(ctx context.Context, params *gen.UpdateTenantAgentPackagePolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantAgentPackagePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantAgentPackagePolicyWithResponse(ctx context.Context, params *gen.UpdateTenantAgentPackagePolicyParams, body gen.UpdateTenantAgentPackagePolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantAgentPackagePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListAgentPluginsWithResponse(ctx context.Context, params *gen.ListAgentPluginsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListAgentPluginsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateAgentPluginWithBodyWithResponse(ctx context.Context, params *gen.CreateAgentPluginParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateAgentPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateAgentPluginWithResponse(ctx context.Context, params *gen.CreateAgentPluginParams, body gen.CreateAgentPluginJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateAgentPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteAgentPluginWithResponse(ctx context.Context, plugin string, params *gen.DeleteAgentPluginParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteAgentPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetAgentPluginWithResponse(ctx context.Context, plugin string, params *gen.GetAgentPluginParams, reqEditors ...gen.RequestEditorFn) (*gen.GetAgentPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateAgentPluginWithBodyWithResponse(ctx context.Context, plugin string, params *gen.UpdateAgentPluginParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateAgentPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateAgentPluginWithResponse(ctx context.Context, plugin string, params *gen.UpdateAgentPluginParams, body gen.UpdateAgentPluginJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateAgentPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetAgentPluginEgressWithResponse(ctx context.Context, plugin string, params *gen.GetAgentPluginEgressParams, reqEditors ...gen.RequestEditorFn) (*gen.GetAgentPluginEgressResp, error) {
	return nil, nil
}
func (*baselineRespClient) AllowAgentPluginEgressWithBodyWithResponse(ctx context.Context, plugin string, params *gen.AllowAgentPluginEgressParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.AllowAgentPluginEgressResp, error) {
	return nil, nil
}
func (*baselineRespClient) AllowAgentPluginEgressWithResponse(ctx context.Context, plugin string, params *gen.AllowAgentPluginEgressParams, body gen.AllowAgentPluginEgressJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.AllowAgentPluginEgressResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListAgentPluginVersionsWithResponse(ctx context.Context, plugin string, params *gen.ListAgentPluginVersionsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListAgentPluginVersionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateAgentPluginVersionWithBodyWithResponse(ctx context.Context, plugin string, params *gen.CreateAgentPluginVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateAgentPluginVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateAgentPluginVersionWithResponse(ctx context.Context, plugin string, params *gen.CreateAgentPluginVersionParams, body gen.CreateAgentPluginVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateAgentPluginVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) ApproveAgentPluginVersionWithBodyWithResponse(ctx context.Context, plugin string, version string, params *gen.ApproveAgentPluginVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.ApproveAgentPluginVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) ApproveAgentPluginVersionWithResponse(ctx context.Context, plugin string, version string, params *gen.ApproveAgentPluginVersionParams, body gen.ApproveAgentPluginVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.ApproveAgentPluginVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListAgentsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.ListAgentsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetAgentWithResponse(ctx context.Context, agent string, reqEditors ...gen.RequestEditorFn) (*gen.GetAgentResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateAgentWithBodyWithResponse(ctx context.Context, agent string, params *gen.UpdateAgentParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateAgentResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateAgentWithResponse(ctx context.Context, agent string, params *gen.UpdateAgentParams, body gen.UpdateAgentJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateAgentResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListAgentVersionsWithResponse(ctx context.Context, agent string, reqEditors ...gen.RequestEditorFn) (*gen.ListAgentVersionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateAgentVersionWithBodyWithResponse(ctx context.Context, agent string, params *gen.CreateAgentVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateAgentVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateAgentVersionWithResponse(ctx context.Context, agent string, params *gen.CreateAgentVersionParams, body gen.CreateAgentVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateAgentVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) UploadAgentArtifactWithBodyWithResponse(ctx context.Context, agent string, version string, platform string, params *gen.UploadAgentArtifactParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UploadAgentArtifactResp, error) {
	return nil, nil
}
func (*baselineRespClient) BlockAgentVersionWithBodyWithResponse(ctx context.Context, agent string, version string, params *gen.BlockAgentVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.BlockAgentVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) BlockAgentVersionWithResponse(ctx context.Context, agent string, version string, params *gen.BlockAgentVersionParams, body gen.BlockAgentVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.BlockAgentVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeprecateAgentVersionWithResponse(ctx context.Context, agent string, version string, params *gen.DeprecateAgentVersionParams, reqEditors ...gen.RequestEditorFn) (*gen.DeprecateAgentVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) FetchAgentArtifactsWithBodyWithResponse(ctx context.Context, agent string, version string, params *gen.FetchAgentArtifactsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.FetchAgentArtifactsResp, error) {
	return nil, nil
}
func (*baselineRespClient) FetchAgentArtifactsWithResponse(ctx context.Context, agent string, version string, params *gen.FetchAgentArtifactsParams, body gen.FetchAgentArtifactsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.FetchAgentArtifactsResp, error) {
	return nil, nil
}
func (*baselineRespClient) PublishAgentVersionWithBodyWithResponse(ctx context.Context, agent string, version string, params *gen.PublishAgentVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.PublishAgentVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) PublishAgentVersionWithResponse(ctx context.Context, agent string, version string, params *gen.PublishAgentVersionParams, body gen.PublishAgentVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.PublishAgentVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) VerifyAgentVersionWithResponse(ctx context.Context, agent string, version string, params *gen.VerifyAgentVersionParams, reqEditors ...gen.RequestEditorFn) (*gen.VerifyAgentVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListAuditLogsWithResponse(ctx context.Context, params *gen.ListAuditLogsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListAuditLogsResp, error) {
	return nil, nil
}
func (*baselineRespClient) LoginWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.LoginResp, error) {
	return nil, nil
}
func (*baselineRespClient) LoginWithResponse(ctx context.Context, body gen.LoginJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.LoginResp, error) {
	return nil, nil
}
func (*baselineRespClient) LogoutWithBodyWithResponse(ctx context.Context, params *gen.LogoutParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.LogoutResp, error) {
	return nil, nil
}
func (*baselineRespClient) LogoutWithResponse(ctx context.Context, params *gen.LogoutParams, body gen.LogoutJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.LogoutResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateNativeAuthorizationWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateNativeAuthorizationResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateNativeAuthorizationWithResponse(ctx context.Context, body gen.CreateNativeAuthorizationJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateNativeAuthorizationResp, error) {
	return nil, nil
}
func (*baselineRespClient) ExchangeNativeAuthorizationWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.ExchangeNativeAuthorizationResp, error) {
	return nil, nil
}
func (*baselineRespClient) ExchangeNativeAuthorizationWithResponse(ctx context.Context, body gen.ExchangeNativeAuthorizationJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.ExchangeNativeAuthorizationResp, error) {
	return nil, nil
}
func (*baselineRespClient) OidcAuthorizeWithResponse(ctx context.Context, tenantSlug string, params *gen.OidcAuthorizeParams, reqEditors ...gen.RequestEditorFn) (*gen.OidcAuthorizeResp, error) {
	return nil, nil
}
func (*baselineRespClient) OidcCallbackWithResponse(ctx context.Context, tenantSlug string, params *gen.OidcCallbackParams, reqEditors ...gen.RequestEditorFn) (*gen.OidcCallbackResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetOIDCVerificationInfoWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.GetOIDCVerificationInfoResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetOIDCVerificationInfoWithResponse(ctx context.Context, body gen.GetOIDCVerificationInfoJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.GetOIDCVerificationInfoResp, error) {
	return nil, nil
}
func (*baselineRespClient) VerifyOIDCEmailWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.VerifyOIDCEmailResp, error) {
	return nil, nil
}
func (*baselineRespClient) VerifyOIDCEmailWithResponse(ctx context.Context, body gen.VerifyOIDCEmailJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.VerifyOIDCEmailResp, error) {
	return nil, nil
}
func (*baselineRespClient) RefreshTokenWithBodyWithResponse(ctx context.Context, params *gen.RefreshTokenParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.RefreshTokenResp, error) {
	return nil, nil
}
func (*baselineRespClient) RefreshTokenWithResponse(ctx context.Context, params *gen.RefreshTokenParams, body gen.RefreshTokenJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.RefreshTokenResp, error) {
	return nil, nil
}
func (*baselineRespClient) SignupWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SignupResp, error) {
	return nil, nil
}
func (*baselineRespClient) SignupWithResponse(ctx context.Context, body gen.SignupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SignupResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSignupOptionsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetSignupOptionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) VerifySignupWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.VerifySignupResp, error) {
	return nil, nil
}
func (*baselineRespClient) VerifySignupWithResponse(ctx context.Context, body gen.VerifySignupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.VerifySignupResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSSORouteWithResponse(ctx context.Context, params *gen.GetSSORouteParams, reqEditors ...gen.RequestEditorFn) (*gen.GetSSORouteResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetBrandAssetWithResponse(ctx context.Context, asset string, reqEditors ...gen.RequestEditorFn) (*gen.GetBrandAssetResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetPublicBrandingWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetPublicBrandingResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListBreakGlassGrantsWithResponse(ctx context.Context, params *gen.ListBreakGlassGrantsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListBreakGlassGrantsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetBreakGlassGrantWithResponse(ctx context.Context, grant string, params *gen.GetBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*gen.GetBreakGlassGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) ApproveBreakGlassGrantWithResponse(ctx context.Context, grant string, params *gen.ApproveBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*gen.ApproveBreakGlassGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) ConnectBreakGlassGrantWithResponse(ctx context.Context, grant string, params *gen.ConnectBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*gen.ConnectBreakGlassGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) DenyBreakGlassGrantWithResponse(ctx context.Context, grant string, params *gen.DenyBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*gen.DenyBreakGlassGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) RevokeBreakGlassGrantWithResponse(ctx context.Context, grant string, params *gen.RevokeBreakGlassGrantParams, reqEditors ...gen.RequestEditorFn) (*gen.RevokeBreakGlassGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListCapabilityAssignmentsWithResponse(ctx context.Context, params *gen.ListCapabilityAssignmentsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListCapabilityAssignmentsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetCapabilityAssignmentWithBodyWithResponse(ctx context.Context, params *gen.SetCapabilityAssignmentParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetCapabilityAssignmentResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetCapabilityAssignmentWithResponse(ctx context.Context, params *gen.SetCapabilityAssignmentParams, body gen.SetCapabilityAssignmentJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetCapabilityAssignmentResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetCustomImageBuildWithResponse(ctx context.Context, build string, params *gen.GetCustomImageBuildParams, reqEditors ...gen.RequestEditorFn) (*gen.GetCustomImageBuildResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetCustomImageBuildLogsWithResponse(ctx context.Context, build string, params *gen.GetCustomImageBuildLogsParams, reqEditors ...gen.RequestEditorFn) (*gen.GetCustomImageBuildLogsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetCustomImageBuildScanWithResponse(ctx context.Context, build string, params *gen.GetCustomImageBuildScanParams, reqEditors ...gen.RequestEditorFn) (*gen.GetCustomImageBuildScanResp, error) {
	return nil, nil
}
func (*baselineRespClient) CancelCustomImageBuildWithResponse(ctx context.Context, build string, params *gen.CancelCustomImageBuildParams, reqEditors ...gen.RequestEditorFn) (*gen.CancelCustomImageBuildResp, error) {
	return nil, nil
}
func (*baselineRespClient) RescanCustomImageBuildWithResponse(ctx context.Context, build string, params *gen.RescanCustomImageBuildParams, reqEditors ...gen.RequestEditorFn) (*gen.RescanCustomImageBuildResp, error) {
	return nil, nil
}
func (*baselineRespClient) WaiveCustomImageBuildScanWithBodyWithResponse(ctx context.Context, build string, params *gen.WaiveCustomImageBuildScanParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.WaiveCustomImageBuildScanResp, error) {
	return nil, nil
}
func (*baselineRespClient) WaiveCustomImageBuildScanWithResponse(ctx context.Context, build string, params *gen.WaiveCustomImageBuildScanParams, body gen.WaiveCustomImageBuildScanJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.WaiveCustomImageBuildScanResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListCustomImagesWithResponse(ctx context.Context, params *gen.ListCustomImagesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListCustomImagesResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateCustomImageWithBodyWithResponse(ctx context.Context, params *gen.CreateCustomImageParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateCustomImageWithResponse(ctx context.Context, params *gen.CreateCustomImageParams, body gen.CreateCustomImageJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteCustomImageWithResponse(ctx context.Context, customImage string, params *gen.DeleteCustomImageParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetCustomImageWithResponse(ctx context.Context, customImage string, params *gen.GetCustomImageParams, reqEditors ...gen.RequestEditorFn) (*gen.GetCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateCustomImageWithBodyWithResponse(ctx context.Context, customImage string, params *gen.UpdateCustomImageParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateCustomImageWithResponse(ctx context.Context, customImage string, params *gen.UpdateCustomImageParams, body gen.UpdateCustomImageJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListCustomImageBuildsWithResponse(ctx context.Context, customImage string, params *gen.ListCustomImageBuildsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListCustomImageBuildsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListCustomImageRevisionsWithResponse(ctx context.Context, customImage string, params *gen.ListCustomImageRevisionsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListCustomImageRevisionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateCustomImageRevisionWithBodyWithResponse(ctx context.Context, customImage string, params *gen.CreateCustomImageRevisionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateCustomImageRevisionResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateCustomImageRevisionWithResponse(ctx context.Context, customImage string, params *gen.CreateCustomImageRevisionParams, body gen.CreateCustomImageRevisionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateCustomImageRevisionResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetCustomImageRevisionWithResponse(ctx context.Context, customImage string, revision int, params *gen.GetCustomImageRevisionParams, reqEditors ...gen.RequestEditorFn) (*gen.GetCustomImageRevisionResp, error) {
	return nil, nil
}
func (*baselineRespClient) ApproveCustomImageRevisionWithResponse(ctx context.Context, customImage string, revision int, params *gen.ApproveCustomImageRevisionParams, reqEditors ...gen.RequestEditorFn) (*gen.ApproveCustomImageRevisionResp, error) {
	return nil, nil
}
func (*baselineRespClient) RejectCustomImageRevisionWithBodyWithResponse(ctx context.Context, customImage string, revision int, params *gen.RejectCustomImageRevisionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.RejectCustomImageRevisionResp, error) {
	return nil, nil
}
func (*baselineRespClient) RejectCustomImageRevisionWithResponse(ctx context.Context, customImage string, revision int, params *gen.RejectCustomImageRevisionParams, body gen.RejectCustomImageRevisionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.RejectCustomImageRevisionResp, error) {
	return nil, nil
}
func (*baselineRespClient) BuildCustomImageWithBodyWithResponse(ctx context.Context, customImage string, params *gen.BuildCustomImageParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.BuildCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) BuildCustomImageWithResponse(ctx context.Context, customImage string, params *gen.BuildCustomImageParams, body gen.BuildCustomImageJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.BuildCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeprecateCustomImageWithResponse(ctx context.Context, customImage string, params *gen.DeprecateCustomImageParams, reqEditors ...gen.RequestEditorFn) (*gen.DeprecateCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) PublishCustomImageWithBodyWithResponse(ctx context.Context, customImage string, params *gen.PublishCustomImageParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.PublishCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) PublishCustomImageWithResponse(ctx context.Context, customImage string, params *gen.PublishCustomImageParams, body gen.PublishCustomImageJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.PublishCustomImageResp, error) {
	return nil, nil
}
func (*baselineRespClient) RenderCustomImageSpecWithBodyWithResponse(ctx context.Context, params *gen.RenderCustomImageSpecParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.RenderCustomImageSpecResp, error) {
	return nil, nil
}
func (*baselineRespClient) RenderCustomImageSpecWithResponse(ctx context.Context, params *gen.RenderCustomImageSpecParams, body gen.RenderCustomImageSpecJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.RenderCustomImageSpecResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListDesktopReleasesWithResponse(ctx context.Context, params *gen.ListDesktopReleasesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListDesktopReleasesResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateDesktopReleaseWithBodyWithResponse(ctx context.Context, params *gen.CreateDesktopReleaseParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateDesktopReleaseResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateDesktopReleaseWithResponse(ctx context.Context, params *gen.CreateDesktopReleaseParams, body gen.CreateDesktopReleaseJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateDesktopReleaseResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetDesktopReleasePolicyWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetDesktopReleasePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateDesktopReleasePolicyWithBodyWithResponse(ctx context.Context, channel gen.DesktopChannel, params *gen.UpdateDesktopReleasePolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateDesktopReleasePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateDesktopReleasePolicyWithResponse(ctx context.Context, channel gen.DesktopChannel, params *gen.UpdateDesktopReleasePolicyParams, body gen.UpdateDesktopReleasePolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateDesktopReleasePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListEgressBlocksWithResponse(ctx context.Context, params *gen.ListEgressBlocksParams, reqEditors ...gen.RequestEditorFn) (*gen.ListEgressBlocksResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListEgressPresetsWithResponse(ctx context.Context, params *gen.ListEgressPresetsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListEgressPresetsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetEgressPresetWithBodyWithResponse(ctx context.Context, preset gen.SetEgressPresetParamsPreset, params *gen.SetEgressPresetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetEgressPresetResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetEgressPresetWithResponse(ctx context.Context, preset gen.SetEgressPresetParamsPreset, params *gen.SetEgressPresetParams, body gen.SetEgressPresetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetEgressPresetResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListEgressRuleRequestsWithResponse(ctx context.Context, params *gen.ListEgressRuleRequestsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListEgressRuleRequestsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateEgressRuleRequestWithBodyWithResponse(ctx context.Context, params *gen.CreateEgressRuleRequestParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateEgressRuleRequestResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateEgressRuleRequestWithResponse(ctx context.Context, params *gen.CreateEgressRuleRequestParams, body gen.CreateEgressRuleRequestJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateEgressRuleRequestResp, error) {
	return nil, nil
}
func (*baselineRespClient) ApproveEgressRuleRequestWithBodyWithResponse(ctx context.Context, egressRequest string, params *gen.ApproveEgressRuleRequestParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.ApproveEgressRuleRequestResp, error) {
	return nil, nil
}
func (*baselineRespClient) ApproveEgressRuleRequestWithResponse(ctx context.Context, egressRequest string, params *gen.ApproveEgressRuleRequestParams, body gen.ApproveEgressRuleRequestJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.ApproveEgressRuleRequestResp, error) {
	return nil, nil
}
func (*baselineRespClient) RejectEgressRuleRequestWithBodyWithResponse(ctx context.Context, egressRequest string, params *gen.RejectEgressRuleRequestParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.RejectEgressRuleRequestResp, error) {
	return nil, nil
}
func (*baselineRespClient) RejectEgressRuleRequestWithResponse(ctx context.Context, egressRequest string, params *gen.RejectEgressRuleRequestParams, body gen.RejectEgressRuleRequestJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.RejectEgressRuleRequestResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListEgressRulesWithResponse(ctx context.Context, params *gen.ListEgressRulesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListEgressRulesResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateEgressRuleWithBodyWithResponse(ctx context.Context, params *gen.CreateEgressRuleParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateEgressRuleResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateEgressRuleWithResponse(ctx context.Context, params *gen.CreateEgressRuleParams, body gen.CreateEgressRuleJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateEgressRuleResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteEgressRuleWithResponse(ctx context.Context, rule string, params *gen.DeleteEgressRuleParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteEgressRuleResp, error) {
	return nil, nil
}
func (*baselineRespClient) StreamEventsWithResponse(ctx context.Context, params *gen.StreamEventsParams, reqEditors ...gen.RequestEditorFn) (*gen.StreamEventsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetHealthWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetHealthResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListInstanceClassesWithResponse(ctx context.Context, params *gen.ListInstanceClassesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListInstanceClassesResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateInstanceClassWithBodyWithResponse(ctx context.Context, params *gen.CreateInstanceClassParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateInstanceClassResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateInstanceClassWithResponse(ctx context.Context, params *gen.CreateInstanceClassParams, body gen.CreateInstanceClassJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateInstanceClassResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteInstanceClassWithResponse(ctx context.Context, class string, params *gen.DeleteInstanceClassParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteInstanceClassResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateInstanceClassWithBodyWithResponse(ctx context.Context, class string, params *gen.UpdateInstanceClassParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateInstanceClassResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateInstanceClassWithResponse(ctx context.Context, class string, params *gen.UpdateInstanceClassParams, body gen.UpdateInstanceClassJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateInstanceClassResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetInstanceStatsWithResponse(ctx context.Context, params *gen.GetInstanceStatsParams, reqEditors ...gen.RequestEditorFn) (*gen.GetInstanceStatsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListInstancesWithResponse(ctx context.Context, params *gen.ListInstancesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListInstancesResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateInstanceWithBodyWithResponse(ctx context.Context, params *gen.CreateInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateInstanceWithResponse(ctx context.Context, params *gen.CreateInstanceParams, body gen.CreateInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.DeleteInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.GetInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.GetInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateInstanceWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.UpdateInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.UpdateInstanceParams, body gen.UpdateInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetInstanceAgentVersionsWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.GetInstanceAgentVersionsParams, reqEditors ...gen.RequestEditorFn) (*gen.GetInstanceAgentVersionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetInstanceAgentVersionsWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.SetInstanceAgentVersionsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetInstanceAgentVersionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetInstanceAgentVersionsWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.SetInstanceAgentVersionsParams, body gen.SetInstanceAgentVersionsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetInstanceAgentVersionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateBreakGlassGrantWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.CreateBreakGlassGrantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateBreakGlassGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateBreakGlassGrantWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.CreateBreakGlassGrantParams, body gen.CreateBreakGlassGrantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateBreakGlassGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListInstanceCapabilitiesWithResponse(ctx context.Context, instance string, params *gen.ListInstanceCapabilitiesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListInstanceCapabilitiesResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetInstanceCapabilitiesWithBodyWithResponse(ctx context.Context, instance string, params *gen.SetInstanceCapabilitiesParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetInstanceCapabilitiesResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetInstanceCapabilitiesWithResponse(ctx context.Context, instance string, params *gen.SetInstanceCapabilitiesParams, body gen.SetInstanceCapabilitiesJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetInstanceCapabilitiesResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListInstanceEventsWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.ListInstanceEventsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListInstanceEventsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateGatewayTicketWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.CreateGatewayTicketParams, reqEditors ...gen.RequestEditorFn) (*gen.CreateGatewayTicketResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetInstanceLogsWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.GetInstanceLogsParams, reqEditors ...gen.RequestEditorFn) (*gen.GetInstanceLogsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListInstanceOperationsWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.ListInstanceOperationsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListInstanceOperationsResp, error) {
	return nil, nil
}
func (*baselineRespClient) OpenInstancePreviewWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.OpenInstancePreviewParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.OpenInstancePreviewResp, error) {
	return nil, nil
}
func (*baselineRespClient) OpenInstancePreviewWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.OpenInstancePreviewParams, body gen.OpenInstancePreviewJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.OpenInstancePreviewResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListInstanceSecretBindingsWithResponse(ctx context.Context, instance string, params *gen.ListInstanceSecretBindingsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListInstanceSecretBindingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetInstanceSecretBindingsWithBodyWithResponse(ctx context.Context, instance string, params *gen.SetInstanceSecretBindingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetInstanceSecretBindingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetInstanceSecretBindingsWithResponse(ctx context.Context, instance string, params *gen.SetInstanceSecretBindingsParams, body gen.SetInstanceSecretBindingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetInstanceSecretBindingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateInstanceShareWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.CreateInstanceShareParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateInstanceShareResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateInstanceShareWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.CreateInstanceShareParams, body gen.CreateInstanceShareJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateInstanceShareResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListInstanceSnapshotsWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.ListInstanceSnapshotsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListInstanceSnapshotsResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteInstanceSnapshotWithResponse(ctx context.Context, instance gen.InstancePath, snapshot string, params *gen.DeleteInstanceSnapshotParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteInstanceSnapshotResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetInstanceSnapshotWithResponse(ctx context.Context, instance gen.InstancePath, snapshot string, params *gen.GetInstanceSnapshotParams, reqEditors ...gen.RequestEditorFn) (*gen.GetInstanceSnapshotResp, error) {
	return nil, nil
}
func (*baselineRespClient) ArchiveInstanceWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.ArchiveInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.ArchiveInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) ArchiveInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.ArchiveInstanceParams, body gen.ArchiveInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.ArchiveInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) ConnectInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.ConnectInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.ConnectInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) HibernateInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.HibernateInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.HibernateInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) KeepInstanceAwakeWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.KeepInstanceAwakeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.KeepInstanceAwakeResp, error) {
	return nil, nil
}
func (*baselineRespClient) KeepInstanceAwakeWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.KeepInstanceAwakeParams, body gen.KeepInstanceAwakeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.KeepInstanceAwakeResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateMcpConnectionWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.CreateMcpConnectionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateMcpConnectionResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateMcpConnectionWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.CreateMcpConnectionParams, body gen.CreateMcpConnectionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateMcpConnectionResp, error) {
	return nil, nil
}
func (*baselineRespClient) OpenInstanceIdeWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.OpenInstanceIdeParams, reqEditors ...gen.RequestEditorFn) (*gen.OpenInstanceIdeResp, error) {
	return nil, nil
}
func (*baselineRespClient) PinInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.PinInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.PinInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) RebuildInstanceWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.RebuildInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.RebuildInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) RebuildInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.RebuildInstanceParams, body gen.RebuildInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.RebuildInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) RestartInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.RestartInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.RestartInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) RestoreInstanceWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.RestoreInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.RestoreInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) RestoreInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.RestoreInstanceParams, body gen.RestoreInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.RestoreInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) RetryInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.RetryInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.RetryInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) RevokeInstanceSessionsWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.RevokeInstanceSessionsParams, reqEditors ...gen.RequestEditorFn) (*gen.RevokeInstanceSessionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SnapshotInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.SnapshotInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.SnapshotInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) StartInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.StartInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.StartInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) StopInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.StopInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.StopInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) TransferInstanceWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.TransferInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.TransferInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) TransferInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.TransferInstanceParams, body gen.TransferInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.TransferInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) UndeleteInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.UndeleteInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.UndeleteInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) UnpinInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.UnpinInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.UnpinInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpgradeInstanceWithBodyWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.UpgradeInstanceParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpgradeInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpgradeInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.UpgradeInstanceParams, body gen.UpgradeInstanceJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpgradeInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) WakeInstanceWithResponse(ctx context.Context, instance gen.InstancePath, params *gen.WakeInstanceParams, reqEditors ...gen.RequestEditorFn) (*gen.WakeInstanceResp, error) {
	return nil, nil
}
func (*baselineRespClient) AcceptInvitationWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.AcceptInvitationResp, error) {
	return nil, nil
}
func (*baselineRespClient) AcceptInvitationWithResponse(ctx context.Context, body gen.AcceptInvitationJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.AcceptInvitationResp, error) {
	return nil, nil
}
func (*baselineRespClient) PreviewInvitationWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.PreviewInvitationResp, error) {
	return nil, nil
}
func (*baselineRespClient) PreviewInvitationWithResponse(ctx context.Context, body gen.PreviewInvitationJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.PreviewInvitationResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListLifecyclePoliciesWithResponse(ctx context.Context, params *gen.ListLifecyclePoliciesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListLifecyclePoliciesResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteLifecyclePolicyWithResponse(ctx context.Context, level gen.LifecyclePolicyLevel, scopeId string, params *gen.DeleteLifecyclePolicyParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteLifecyclePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetLifecyclePolicyWithResponse(ctx context.Context, level gen.LifecyclePolicyLevel, scopeId string, params *gen.GetLifecyclePolicyParams, reqEditors ...gen.RequestEditorFn) (*gen.GetLifecyclePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetLifecyclePolicyWithBodyWithResponse(ctx context.Context, level gen.LifecyclePolicyLevel, scopeId string, params *gen.SetLifecyclePolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetLifecyclePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetLifecyclePolicyWithResponse(ctx context.Context, level gen.LifecyclePolicyLevel, scopeId string, params *gen.SetLifecyclePolicyParams, body gen.SetLifecyclePolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetLifecyclePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetEffectiveLifecyclePolicyWithResponse(ctx context.Context, params *gen.GetEffectiveLifecyclePolicyParams, reqEditors ...gen.RequestEditorFn) (*gen.GetEffectiveLifecyclePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListMcpServersWithResponse(ctx context.Context, params *gen.ListMcpServersParams, reqEditors ...gen.RequestEditorFn) (*gen.ListMcpServersResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateMcpServerWithBodyWithResponse(ctx context.Context, params *gen.CreateMcpServerParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateMcpServerResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateMcpServerWithResponse(ctx context.Context, params *gen.CreateMcpServerParams, body gen.CreateMcpServerJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateMcpServerResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteMcpServerWithResponse(ctx context.Context, mcpServer string, params *gen.DeleteMcpServerParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteMcpServerResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetMcpServerWithResponse(ctx context.Context, mcpServer string, params *gen.GetMcpServerParams, reqEditors ...gen.RequestEditorFn) (*gen.GetMcpServerResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateMcpServerWithBodyWithResponse(ctx context.Context, mcpServer string, params *gen.UpdateMcpServerParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateMcpServerResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateMcpServerWithResponse(ctx context.Context, mcpServer string, params *gen.UpdateMcpServerParams, body gen.UpdateMcpServerJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateMcpServerResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetMcpServerEgressWithResponse(ctx context.Context, mcpServer string, params *gen.GetMcpServerEgressParams, reqEditors ...gen.RequestEditorFn) (*gen.GetMcpServerEgressResp, error) {
	return nil, nil
}
func (*baselineRespClient) AllowMcpServerEgressWithBodyWithResponse(ctx context.Context, mcpServer string, params *gen.AllowMcpServerEgressParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.AllowMcpServerEgressResp, error) {
	return nil, nil
}
func (*baselineRespClient) AllowMcpServerEgressWithResponse(ctx context.Context, mcpServer string, params *gen.AllowMcpServerEgressParams, body gen.AllowMcpServerEgressJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.AllowMcpServerEgressResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetMeWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetMeResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateMeWithBodyWithResponse(ctx context.Context, params *gen.UpdateMeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateMeResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateMeWithResponse(ctx context.Context, params *gen.UpdateMeParams, body gen.UpdateMeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateMeResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListMyAPITokensWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.ListMyAPITokensResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateMyAPITokenWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateMyAPITokenResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateMyAPITokenWithResponse(ctx context.Context, body gen.CreateMyAPITokenJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateMyAPITokenResp, error) {
	return nil, nil
}
func (*baselineRespClient) RevokeMyAPITokenWithResponse(ctx context.Context, token string, params *gen.RevokeMyAPITokenParams, reqEditors ...gen.RequestEditorFn) (*gen.RevokeMyAPITokenResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetMyLlmUsageWithResponse(ctx context.Context, params *gen.GetMyLlmUsageParams, reqEditors ...gen.RequestEditorFn) (*gen.GetMyLlmUsageResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListMyLlmUsageRequestsWithResponse(ctx context.Context, params *gen.ListMyLlmUsageRequestsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListMyLlmUsageRequestsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListMyModelKeysWithResponse(ctx context.Context, params *gen.ListMyModelKeysParams, reqEditors ...gen.RequestEditorFn) (*gen.ListMyModelKeysResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateMyModelKeyWithBodyWithResponse(ctx context.Context, params *gen.CreateMyModelKeyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateMyModelKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateMyModelKeyWithResponse(ctx context.Context, params *gen.CreateMyModelKeyParams, body gen.CreateMyModelKeyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateMyModelKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListMyModelKeyModelsWithResponse(ctx context.Context, params *gen.ListMyModelKeyModelsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListMyModelKeyModelsResp, error) {
	return nil, nil
}
func (*baselineRespClient) RevokeMyModelKeyWithResponse(ctx context.Context, key gen.ModelVirtualKeyPath, params *gen.RevokeMyModelKeyParams, reqEditors ...gen.RequestEditorFn) (*gen.RevokeMyModelKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) RotateMyModelKeyWithBodyWithResponse(ctx context.Context, key gen.ModelVirtualKeyPath, params *gen.RotateMyModelKeyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.RotateMyModelKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) RotateMyModelKeyWithResponse(ctx context.Context, key gen.ModelVirtualKeyPath, params *gen.RotateMyModelKeyParams, body gen.RotateMyModelKeyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.RotateMyModelKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListMyNotificationsWithResponse(ctx context.Context, params *gen.ListMyNotificationsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListMyNotificationsResp, error) {
	return nil, nil
}
func (*baselineRespClient) MarkNotificationReadWithResponse(ctx context.Context, notification string, params *gen.MarkNotificationReadParams, reqEditors ...gen.RequestEditorFn) (*gen.MarkNotificationReadResp, error) {
	return nil, nil
}
func (*baselineRespClient) MarkAllNotificationsReadWithResponse(ctx context.Context, params *gen.MarkAllNotificationsReadParams, reqEditors ...gen.RequestEditorFn) (*gen.MarkAllNotificationsReadResp, error) {
	return nil, nil
}
func (*baselineRespClient) ChangeMyPasswordWithBodyWithResponse(ctx context.Context, params *gen.ChangeMyPasswordParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.ChangeMyPasswordResp, error) {
	return nil, nil
}
func (*baselineRespClient) ChangeMyPasswordWithResponse(ctx context.Context, params *gen.ChangeMyPasswordParams, body gen.ChangeMyPasswordJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.ChangeMyPasswordResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListMySessionsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.ListMySessionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) RevokeMySessionWithResponse(ctx context.Context, session string, params *gen.RevokeMySessionParams, reqEditors ...gen.RequestEditorFn) (*gen.RevokeMySessionResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayOperationWithResponse(ctx context.Context, operation string, params *gen.GetModelGatewayOperationParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayOperationResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelGatewayPluginsWithResponse(ctx context.Context, params *gen.ListModelGatewayPluginsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelGatewayPluginsResp, error) {
	return nil, nil
}
func (*baselineRespClient) DisableModelGatewayPluginWithResponse(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.DisableModelGatewayPluginParams, reqEditors ...gen.RequestEditorFn) (*gen.DisableModelGatewayPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) EnableModelGatewayPluginWithResponse(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.EnableModelGatewayPluginParams, reqEditors ...gen.RequestEditorFn) (*gen.EnableModelGatewayPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelGatewayPresetsWithResponse(ctx context.Context, params *gen.ListModelGatewayPresetsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelGatewayPresetsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelGatewayProvidersWithResponse(ctx context.Context, params *gen.ListModelGatewayProvidersParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelGatewayProvidersResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelGatewayProviderWithBodyWithResponse(ctx context.Context, params *gen.CreateModelGatewayProviderParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelGatewayProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelGatewayProviderWithResponse(ctx context.Context, params *gen.CreateModelGatewayProviderParams, body gen.CreateModelGatewayProviderJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelGatewayProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteModelGatewayProviderWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.DeleteModelGatewayProviderParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteModelGatewayProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayProviderWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelGatewayProviderWithBodyWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.UpdateModelGatewayProviderParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelGatewayProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelGatewayProviderWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.UpdateModelGatewayProviderParams, body gen.UpdateModelGatewayProviderJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelGatewayProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelGatewayAccountsWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.ListModelGatewayAccountsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelGatewayAccountsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelGatewayAccountWithBodyWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CreateModelGatewayAccountParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelGatewayAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelGatewayAccountWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CreateModelGatewayAccountParams, body gen.CreateModelGatewayAccountJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelGatewayAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteModelGatewayAccountWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, account string, params *gen.DeleteModelGatewayAccountParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteModelGatewayAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayAccountWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, account string, params *gen.GetModelGatewayAccountParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelGatewayAccountWithBodyWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, account string, params *gen.UpdateModelGatewayAccountParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelGatewayAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelGatewayAccountWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, account string, params *gen.UpdateModelGatewayAccountParams, body gen.UpdateModelGatewayAccountJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelGatewayAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayProviderCapabilitiesWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderCapabilitiesParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayProviderCapabilitiesResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayProviderExternalAccountsWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalAccountsParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayProviderExternalAccountsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayProviderExternalPricingWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalPricingParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayProviderExternalPricingResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayProviderExternalQuotaWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalQuotaParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayProviderExternalQuotaResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayProviderExternalRoutesWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalRoutesParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayProviderExternalRoutesResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayProviderExternalUsageWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderExternalUsageParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayProviderExternalUsageResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayProviderModelSyncWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderModelSyncParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayProviderModelSyncResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelCatalogEntriesWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.ListModelCatalogEntriesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelCatalogEntriesResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelCatalogEntryWithBodyWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CreateModelCatalogEntryParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelCatalogEntryResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelCatalogEntryWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CreateModelCatalogEntryParams, body gen.CreateModelCatalogEntryJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelCatalogEntryResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteModelCatalogEntryWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, model string, params *gen.DeleteModelCatalogEntryParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteModelCatalogEntryResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelCatalogEntryWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, model string, params *gen.GetModelCatalogEntryParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelCatalogEntryResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelCatalogEntryWithBodyWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, model string, params *gen.UpdateModelCatalogEntryParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelCatalogEntryResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelCatalogEntryWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, model string, params *gen.UpdateModelCatalogEntryParams, body gen.UpdateModelCatalogEntryJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelCatalogEntryResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelGatewayProviderOperationsWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.ListModelGatewayProviderOperationsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelGatewayProviderOperationsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewayProviderReconciliationWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.GetModelGatewayProviderReconciliationParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewayProviderReconciliationResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelGatewayProviderUpstreamModelsWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.ListModelGatewayProviderUpstreamModelsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelGatewayProviderUpstreamModelsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CheckModelGatewayProviderManagementWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.CheckModelGatewayProviderManagementParams, reqEditors ...gen.RequestEditorFn) (*gen.CheckModelGatewayProviderManagementResp, error) {
	return nil, nil
}
func (*baselineRespClient) RotateModelGatewayProviderInferenceKeyWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.RotateModelGatewayProviderInferenceKeyParams, reqEditors ...gen.RequestEditorFn) (*gen.RotateModelGatewayProviderInferenceKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) SyncModelGatewayProviderBackendCostsWithBodyWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.SyncModelGatewayProviderBackendCostsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SyncModelGatewayProviderBackendCostsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SyncModelGatewayProviderBackendCostsWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.SyncModelGatewayProviderBackendCostsParams, body gen.SyncModelGatewayProviderBackendCostsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SyncModelGatewayProviderBackendCostsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SyncModelGatewayProviderModelsWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.SyncModelGatewayProviderModelsParams, reqEditors ...gen.RequestEditorFn) (*gen.SyncModelGatewayProviderModelsResp, error) {
	return nil, nil
}
func (*baselineRespClient) TestModelGatewayProviderWithResponse(ctx context.Context, provider gen.ModelGatewayProviderPath, params *gen.TestModelGatewayProviderParams, reqEditors ...gen.RequestEditorFn) (*gen.TestModelGatewayProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) DetectModelGatewayProtocolsWithBodyWithResponse(ctx context.Context, params *gen.DetectModelGatewayProtocolsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.DetectModelGatewayProtocolsResp, error) {
	return nil, nil
}
func (*baselineRespClient) DetectModelGatewayProtocolsWithResponse(ctx context.Context, params *gen.DetectModelGatewayProtocolsParams, body gen.DetectModelGatewayProtocolsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.DetectModelGatewayProtocolsResp, error) {
	return nil, nil
}
func (*baselineRespClient) FetchModelGatewayUpstreamModelsWithBodyWithResponse(ctx context.Context, params *gen.FetchModelGatewayUpstreamModelsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.FetchModelGatewayUpstreamModelsResp, error) {
	return nil, nil
}
func (*baselineRespClient) FetchModelGatewayUpstreamModelsWithResponse(ctx context.Context, params *gen.FetchModelGatewayUpstreamModelsParams, body gen.FetchModelGatewayUpstreamModelsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.FetchModelGatewayUpstreamModelsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelVirtualKeysWithResponse(ctx context.Context, params *gen.ListModelVirtualKeysParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelVirtualKeysResp, error) {
	return nil, nil
}
func (*baselineRespClient) RevokeModelVirtualKeyWithResponse(ctx context.Context, key gen.ModelVirtualKeyPath, params *gen.RevokeModelVirtualKeyParams, reqEditors ...gen.RequestEditorFn) (*gen.RevokeModelVirtualKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelProviderSettingsWithResponse(ctx context.Context, params *gen.GetModelProviderSettingsParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelProviderSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelProviderSettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateModelProviderSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelProviderSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelProviderSettingsWithResponse(ctx context.Context, params *gen.UpdateModelProviderSettingsParams, body gen.UpdateModelProviderSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelProviderSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelProvidersWithResponse(ctx context.Context, params *gen.ListModelProvidersParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelProvidersResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelProviderWithBodyWithResponse(ctx context.Context, params *gen.CreateModelProviderParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelProviderWithResponse(ctx context.Context, params *gen.CreateModelProviderParams, body gen.CreateModelProviderJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteModelProviderWithResponse(ctx context.Context, provider string, params *gen.DeleteModelProviderParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteModelProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelProviderWithResponse(ctx context.Context, provider string, params *gen.GetModelProviderParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelProviderWithBodyWithResponse(ctx context.Context, provider string, params *gen.UpdateModelProviderParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelProviderWithResponse(ctx context.Context, provider string, params *gen.UpdateModelProviderParams, body gen.UpdateModelProviderJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) TestModelProviderWithResponse(ctx context.Context, provider string, params *gen.TestModelProviderParams, reqEditors ...gen.RequestEditorFn) (*gen.TestModelProviderResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelRouteGroupsWithResponse(ctx context.Context, params *gen.ListModelRouteGroupsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelRouteGroupsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelRouteGroupWithBodyWithResponse(ctx context.Context, params *gen.CreateModelRouteGroupParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelRouteGroupResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateModelRouteGroupWithResponse(ctx context.Context, params *gen.CreateModelRouteGroupParams, body gen.CreateModelRouteGroupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateModelRouteGroupResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteModelRouteGroupWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.DeleteModelRouteGroupParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteModelRouteGroupResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelRouteGroupWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.GetModelRouteGroupParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelRouteGroupResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelRouteGroupWithBodyWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.UpdateModelRouteGroupParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelRouteGroupResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelRouteGroupWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.UpdateModelRouteGroupParams, body gen.UpdateModelRouteGroupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelRouteGroupResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelRouteGroupHealthWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.GetModelRouteGroupHealthParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelRouteGroupHealthResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListModelRouteGroupRevisionsWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.ListModelRouteGroupRevisionsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListModelRouteGroupRevisionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelRouteGroupRevisionWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, revision string, params *gen.GetModelRouteGroupRevisionParams, reqEditors ...gen.RequestEditorFn) (*gen.GetModelRouteGroupRevisionResp, error) {
	return nil, nil
}
func (*baselineRespClient) PublishModelRouteGroupWithBodyWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.PublishModelRouteGroupParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.PublishModelRouteGroupResp, error) {
	return nil, nil
}
func (*baselineRespClient) PublishModelRouteGroupWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.PublishModelRouteGroupParams, body gen.PublishModelRouteGroupJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.PublishModelRouteGroupResp, error) {
	return nil, nil
}
func (*baselineRespClient) ResetModelRouteGroupCooldownWithBodyWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.ResetModelRouteGroupCooldownParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.ResetModelRouteGroupCooldownResp, error) {
	return nil, nil
}
func (*baselineRespClient) ResetModelRouteGroupCooldownWithResponse(ctx context.Context, routeGroup gen.ModelRouteGroupPath, params *gen.ResetModelRouteGroupCooldownParams, body gen.ResetModelRouteGroupCooldownJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.ResetModelRouteGroupCooldownResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListOperationsWithResponse(ctx context.Context, params *gen.ListOperationsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListOperationsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetOperationWithResponse(ctx context.Context, operation string, params *gen.GetOperationParams, reqEditors ...gen.RequestEditorFn) (*gen.GetOperationResp, error) {
	return nil, nil
}
func (*baselineRespClient) CancelOperationWithResponse(ctx context.Context, operation string, params *gen.CancelOperationParams, reqEditors ...gen.RequestEditorFn) (*gen.CancelOperationResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListPlansWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.ListPlansResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdatePlanWithBodyWithResponse(ctx context.Context, plan string, params *gen.UpdatePlanParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdatePlanResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdatePlanWithResponse(ctx context.Context, plan string, params *gen.UpdatePlanParams, body gen.UpdatePlanJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdatePlanResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetAgentPackageSettingsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetAgentPackageSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateAgentPackageSettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateAgentPackageSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateAgentPackageSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateAgentPackageSettingsWithResponse(ctx context.Context, params *gen.UpdateAgentPackageSettingsParams, body gen.UpdateAgentPackageSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateAgentPackageSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListPlatformAuditLogsWithResponse(ctx context.Context, params *gen.ListPlatformAuditLogsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListPlatformAuditLogsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreatePlatformBrandAssetWithBodyWithResponse(ctx context.Context, params *gen.CreatePlatformBrandAssetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreatePlatformBrandAssetResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreatePlatformBrandAssetWithResponse(ctx context.Context, params *gen.CreatePlatformBrandAssetParams, body gen.CreatePlatformBrandAssetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreatePlatformBrandAssetResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetImageBuildSettingsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetImageBuildSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateImageBuildSettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateImageBuildSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateImageBuildSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateImageBuildSettingsWithResponse(ctx context.Context, params *gen.UpdateImageBuildSettingsParams, body gen.UpdateImageBuildSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateImageBuildSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListPlatformImageBuildsWithResponse(ctx context.Context, params *gen.ListPlatformImageBuildsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListPlatformImageBuildsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetInstanceLogSettingsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetInstanceLogSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateInstanceLogSettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateInstanceLogSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateInstanceLogSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateInstanceLogSettingsWithResponse(ctx context.Context, params *gen.UpdateInstanceLogSettingsParams, body gen.UpdateInstanceLogSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateInstanceLogSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetModelGatewaySettingsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetModelGatewaySettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelGatewaySettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateModelGatewaySettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelGatewaySettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateModelGatewaySettingsWithResponse(ctx context.Context, params *gen.UpdateModelGatewaySettingsParams, body gen.UpdateModelGatewaySettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateModelGatewaySettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListPlatformModelGatewayPluginsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.ListPlatformModelGatewayPluginsResp, error) {
	return nil, nil
}
func (*baselineRespClient) AllowModelGatewayPluginWithResponse(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.AllowModelGatewayPluginParams, reqEditors ...gen.RequestEditorFn) (*gen.AllowModelGatewayPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) DenyModelGatewayPluginWithResponse(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.DenyModelGatewayPluginParams, reqEditors ...gen.RequestEditorFn) (*gen.DenyModelGatewayPluginResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetModelGatewayPluginDedicatedManagementWithBodyWithResponse(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.SetModelGatewayPluginDedicatedManagementParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetModelGatewayPluginDedicatedManagementResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetModelGatewayPluginDedicatedManagementWithResponse(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.SetModelGatewayPluginDedicatedManagementParams, body gen.SetModelGatewayPluginDedicatedManagementJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetModelGatewayPluginDedicatedManagementResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetModelGatewayPluginTenantDefaultWithBodyWithResponse(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.SetModelGatewayPluginTenantDefaultParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetModelGatewayPluginTenantDefaultResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetModelGatewayPluginTenantDefaultWithResponse(ctx context.Context, plugin gen.ModelGatewayPluginPath, params *gen.SetModelGatewayPluginTenantDefaultParams, body gen.SetModelGatewayPluginTenantDefaultJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetModelGatewayPluginTenantDefaultResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetPlatformOverviewWithResponse(ctx context.Context, params *gen.GetPlatformOverviewParams, reqEditors ...gen.RequestEditorFn) (*gen.GetPlatformOverviewResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListPlatformProjectsWithResponse(ctx context.Context, params *gen.ListPlatformProjectsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListPlatformProjectsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListRelayCertRenewalsWithResponse(ctx context.Context, params *gen.ListRelayCertRenewalsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListRelayCertRenewalsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ApproveRelayCertRenewalWithResponse(ctx context.Context, renewal string, params *gen.ApproveRelayCertRenewalParams, reqEditors ...gen.RequestEditorFn) (*gen.ApproveRelayCertRenewalResp, error) {
	return nil, nil
}
func (*baselineRespClient) RejectRelayCertRenewalWithResponse(ctx context.Context, renewal string, params *gen.RejectRelayCertRenewalParams, reqEditors ...gen.RequestEditorFn) (*gen.RejectRelayCertRenewalResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetRelaySettingsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetRelaySettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateRelaySettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateRelaySettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateRelaySettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateRelaySettingsWithResponse(ctx context.Context, params *gen.UpdateRelaySettingsParams, body gen.UpdateRelaySettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateRelaySettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSandboxDriverSettingsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetSandboxDriverSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSandboxDriverSettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateSandboxDriverSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSandboxDriverSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSandboxDriverSettingsWithResponse(ctx context.Context, params *gen.UpdateSandboxDriverSettingsParams, body gen.UpdateSandboxDriverSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSandboxDriverSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSandboxInstanceSettingsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetSandboxInstanceSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSandboxInstanceSettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateSandboxInstanceSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSandboxInstanceSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSandboxInstanceSettingsWithResponse(ctx context.Context, params *gen.UpdateSandboxInstanceSettingsParams, body gen.UpdateSandboxInstanceSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSandboxInstanceSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSecretEnvSettingsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetSecretEnvSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSecretEnvSettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateSecretEnvSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSecretEnvSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSecretEnvSettingsWithResponse(ctx context.Context, params *gen.UpdateSecretEnvSettingsParams, body gen.UpdateSecretEnvSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSecretEnvSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListPlatformUsersWithResponse(ctx context.Context, params *gen.ListPlatformUsersParams, reqEditors ...gen.RequestEditorFn) (*gen.ListPlatformUsersResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListPoolGrantsWithResponse(ctx context.Context, params *gen.ListPoolGrantsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListPoolGrantsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreatePoolGrantWithBodyWithResponse(ctx context.Context, params *gen.CreatePoolGrantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreatePoolGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreatePoolGrantWithResponse(ctx context.Context, params *gen.CreatePoolGrantParams, body gen.CreatePoolGrantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreatePoolGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeletePoolGrantWithResponse(ctx context.Context, poolGrant string, params *gen.DeletePoolGrantParams, reqEditors ...gen.RequestEditorFn) (*gen.DeletePoolGrantResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListProjectsWithResponse(ctx context.Context, params *gen.ListProjectsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListProjectsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateProjectWithBodyWithResponse(ctx context.Context, params *gen.CreateProjectParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateProjectResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateProjectWithResponse(ctx context.Context, params *gen.CreateProjectParams, body gen.CreateProjectJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateProjectResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteProjectWithResponse(ctx context.Context, project string, params *gen.DeleteProjectParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteProjectResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetProjectWithResponse(ctx context.Context, project string, params *gen.GetProjectParams, reqEditors ...gen.RequestEditorFn) (*gen.GetProjectResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateProjectWithBodyWithResponse(ctx context.Context, project string, params *gen.UpdateProjectParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateProjectResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateProjectWithResponse(ctx context.Context, project string, params *gen.UpdateProjectParams, body gen.UpdateProjectJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateProjectResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListProjectImagesWithResponse(ctx context.Context, project string, params *gen.ListProjectImagesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListProjectImagesResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListProjectMembersWithResponse(ctx context.Context, project gen.ProjectPath, params *gen.ListProjectMembersParams, reqEditors ...gen.RequestEditorFn) (*gen.ListProjectMembersResp, error) {
	return nil, nil
}
func (*baselineRespClient) AddProjectMemberWithBodyWithResponse(ctx context.Context, project gen.ProjectPath, params *gen.AddProjectMemberParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.AddProjectMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) AddProjectMemberWithResponse(ctx context.Context, project gen.ProjectPath, params *gen.AddProjectMemberParams, body gen.AddProjectMemberJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.AddProjectMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) RemoveProjectMemberWithResponse(ctx context.Context, project gen.ProjectPath, user gen.UserPath, params *gen.RemoveProjectMemberParams, reqEditors ...gen.RequestEditorFn) (*gen.RemoveProjectMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateProjectMemberWithBodyWithResponse(ctx context.Context, project gen.ProjectPath, user gen.UserPath, params *gen.UpdateProjectMemberParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateProjectMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateProjectMemberWithResponse(ctx context.Context, project gen.ProjectPath, user gen.UserPath, params *gen.UpdateProjectMemberParams, body gen.UpdateProjectMemberJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateProjectMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetProjectQuotaWithResponse(ctx context.Context, project gen.ProjectPath, params *gen.GetProjectQuotaParams, reqEditors ...gen.RequestEditorFn) (*gen.GetProjectQuotaResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetProjectQuotaWithBodyWithResponse(ctx context.Context, project gen.ProjectPath, params *gen.SetProjectQuotaParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetProjectQuotaResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetProjectQuotaWithResponse(ctx context.Context, project gen.ProjectPath, params *gen.SetProjectQuotaParams, body gen.SetProjectQuotaJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetProjectQuotaResp, error) {
	return nil, nil
}
func (*baselineRespClient) ArchiveProjectWithResponse(ctx context.Context, project gen.ProjectPath, params *gen.ArchiveProjectParams, reqEditors ...gen.RequestEditorFn) (*gen.ArchiveProjectResp, error) {
	return nil, nil
}
func (*baselineRespClient) UnarchiveProjectWithResponse(ctx context.Context, project gen.ProjectPath, params *gen.UnarchiveProjectParams, reqEditors ...gen.RequestEditorFn) (*gen.UnarchiveProjectResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetTenantQuotaWithResponse(ctx context.Context, params *gen.GetTenantQuotaParams, reqEditors ...gen.RequestEditorFn) (*gen.GetTenantQuotaResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetMemberQuotaDefaultsWithBodyWithResponse(ctx context.Context, params *gen.SetMemberQuotaDefaultsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetMemberQuotaDefaultsResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetMemberQuotaDefaultsWithResponse(ctx context.Context, params *gen.SetMemberQuotaDefaultsParams, body gen.SetMemberQuotaDefaultsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetMemberQuotaDefaultsResp, error) {
	return nil, nil
}
func (*baselineRespClient) IssueRegistryTokenWithResponse(ctx context.Context, params *gen.IssueRegistryTokenParams, reqEditors ...gen.RequestEditorFn) (*gen.IssueRegistryTokenResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListRuntimeRolloutsWithResponse(ctx context.Context, params *gen.ListRuntimeRolloutsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListRuntimeRolloutsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateRuntimeRolloutWithBodyWithResponse(ctx context.Context, params *gen.CreateRuntimeRolloutParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateRuntimeRolloutResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateRuntimeRolloutWithResponse(ctx context.Context, params *gen.CreateRuntimeRolloutParams, body gen.CreateRuntimeRolloutJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateRuntimeRolloutResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetRuntimeRolloutWithResponse(ctx context.Context, rollout string, reqEditors ...gen.RequestEditorFn) (*gen.GetRuntimeRolloutResp, error) {
	return nil, nil
}
func (*baselineRespClient) CancelRuntimeRolloutWithResponse(ctx context.Context, rollout string, params *gen.CancelRuntimeRolloutParams, reqEditors ...gen.RequestEditorFn) (*gen.CancelRuntimeRolloutResp, error) {
	return nil, nil
}
func (*baselineRespClient) PauseRuntimeRolloutWithResponse(ctx context.Context, rollout string, params *gen.PauseRuntimeRolloutParams, reqEditors ...gen.RequestEditorFn) (*gen.PauseRuntimeRolloutResp, error) {
	return nil, nil
}
func (*baselineRespClient) PromoteRuntimeRolloutWithBodyWithResponse(ctx context.Context, rollout string, params *gen.PromoteRuntimeRolloutParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.PromoteRuntimeRolloutResp, error) {
	return nil, nil
}
func (*baselineRespClient) PromoteRuntimeRolloutWithResponse(ctx context.Context, rollout string, params *gen.PromoteRuntimeRolloutParams, body gen.PromoteRuntimeRolloutJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.PromoteRuntimeRolloutResp, error) {
	return nil, nil
}
func (*baselineRespClient) ResumeRuntimeRolloutWithResponse(ctx context.Context, rollout string, params *gen.ResumeRuntimeRolloutParams, reqEditors ...gen.RequestEditorFn) (*gen.ResumeRuntimeRolloutResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListRuntimesWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.ListRuntimesResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateRuntimeWithBodyWithResponse(ctx context.Context, params *gen.CreateRuntimeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateRuntimeResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateRuntimeWithResponse(ctx context.Context, params *gen.CreateRuntimeParams, body gen.CreateRuntimeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateRuntimeResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListRuntimeVerificationsWithResponse(ctx context.Context, runtimeVersion string, params *gen.ListRuntimeVerificationsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListRuntimeVerificationsResp, error) {
	return nil, nil
}
func (*baselineRespClient) BlockRuntimeWithBodyWithResponse(ctx context.Context, runtimeVersion string, params *gen.BlockRuntimeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.BlockRuntimeResp, error) {
	return nil, nil
}
func (*baselineRespClient) BlockRuntimeWithResponse(ctx context.Context, runtimeVersion string, params *gen.BlockRuntimeParams, body gen.BlockRuntimeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.BlockRuntimeResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeprecateRuntimeWithResponse(ctx context.Context, runtimeVersion string, params *gen.DeprecateRuntimeParams, reqEditors ...gen.RequestEditorFn) (*gen.DeprecateRuntimeResp, error) {
	return nil, nil
}
func (*baselineRespClient) PublishRuntimeWithResponse(ctx context.Context, runtimeVersion string, params *gen.PublishRuntimeParams, reqEditors ...gen.RequestEditorFn) (*gen.PublishRuntimeResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetDefaultRuntimeWithBodyWithResponse(ctx context.Context, runtimeVersion string, params *gen.SetDefaultRuntimeParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetDefaultRuntimeResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetDefaultRuntimeWithResponse(ctx context.Context, runtimeVersion string, params *gen.SetDefaultRuntimeParams, body gen.SetDefaultRuntimeJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetDefaultRuntimeResp, error) {
	return nil, nil
}
func (*baselineRespClient) VerifyRuntimeWithResponse(ctx context.Context, runtimeVersion string, params *gen.VerifyRuntimeParams, reqEditors ...gen.RequestEditorFn) (*gen.VerifyRuntimeResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListSandboxDriversWithResponse(ctx context.Context, params *gen.ListSandboxDriversParams, reqEditors ...gen.RequestEditorFn) (*gen.ListSandboxDriversResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListSecretsWithResponse(ctx context.Context, params *gen.ListSecretsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListSecretsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateSecretWithBodyWithResponse(ctx context.Context, params *gen.CreateSecretParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateSecretResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateSecretWithResponse(ctx context.Context, params *gen.CreateSecretParams, body gen.CreateSecretJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateSecretResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteSecretWithResponse(ctx context.Context, secret string, params *gen.DeleteSecretParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteSecretResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSecretWithResponse(ctx context.Context, secret string, params *gen.GetSecretParams, reqEditors ...gen.RequestEditorFn) (*gen.GetSecretResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSecretWithBodyWithResponse(ctx context.Context, secret string, params *gen.UpdateSecretParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSecretResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSecretWithResponse(ctx context.Context, secret string, params *gen.UpdateSecretParams, body gen.UpdateSecretJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSecretResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListServiceAccountsWithResponse(ctx context.Context, params *gen.ListServiceAccountsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListServiceAccountsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateServiceAccountWithBodyWithResponse(ctx context.Context, params *gen.CreateServiceAccountParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateServiceAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateServiceAccountWithResponse(ctx context.Context, params *gen.CreateServiceAccountParams, body gen.CreateServiceAccountJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateServiceAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetServiceAccountWithResponse(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.GetServiceAccountParams, reqEditors ...gen.RequestEditorFn) (*gen.GetServiceAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateServiceAccountWithBodyWithResponse(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.UpdateServiceAccountParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateServiceAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateServiceAccountWithResponse(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.UpdateServiceAccountParams, body gen.UpdateServiceAccountJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateServiceAccountResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListServiceAccountKeysWithResponse(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.ListServiceAccountKeysParams, reqEditors ...gen.RequestEditorFn) (*gen.ListServiceAccountKeysResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateServiceAccountKeyWithBodyWithResponse(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.CreateServiceAccountKeyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateServiceAccountKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateServiceAccountKeyWithResponse(ctx context.Context, serviceAccount gen.ServiceAccountPath, params *gen.CreateServiceAccountKeyParams, body gen.CreateServiceAccountKeyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateServiceAccountKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) RevokeServiceAccountKeyWithResponse(ctx context.Context, serviceAccount gen.ServiceAccountPath, key string, params *gen.RevokeServiceAccountKeyParams, reqEditors ...gen.RequestEditorFn) (*gen.RevokeServiceAccountKeyResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSystemSettingsWithResponse(ctx context.Context, reqEditors ...gen.RequestEditorFn) (*gen.GetSystemSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSystemSettingsWithBodyWithResponse(ctx context.Context, params *gen.UpdateSystemSettingsParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSystemSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSystemSettingsWithResponse(ctx context.Context, params *gen.UpdateSystemSettingsParams, body gen.UpdateSystemSettingsJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSystemSettingsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListSignupRequestsWithResponse(ctx context.Context, params *gen.ListSignupRequestsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListSignupRequestsResp, error) {
	return nil, nil
}
func (*baselineRespClient) ApproveSignupRequestWithResponse(ctx context.Context, signupRequest string, params *gen.ApproveSignupRequestParams, reqEditors ...gen.RequestEditorFn) (*gen.ApproveSignupRequestResp, error) {
	return nil, nil
}
func (*baselineRespClient) RejectSignupRequestWithBodyWithResponse(ctx context.Context, signupRequest string, params *gen.RejectSignupRequestParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.RejectSignupRequestResp, error) {
	return nil, nil
}
func (*baselineRespClient) RejectSignupRequestWithResponse(ctx context.Context, signupRequest string, params *gen.RejectSignupRequestParams, body gen.RejectSignupRequestJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.RejectSignupRequestResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListSkillsWithResponse(ctx context.Context, params *gen.ListSkillsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListSkillsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateSkillWithBodyWithResponse(ctx context.Context, params *gen.CreateSkillParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateSkillResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateSkillWithResponse(ctx context.Context, params *gen.CreateSkillParams, body gen.CreateSkillJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateSkillResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteSkillWithResponse(ctx context.Context, skill string, params *gen.DeleteSkillParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteSkillResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSkillWithResponse(ctx context.Context, skill string, params *gen.GetSkillParams, reqEditors ...gen.RequestEditorFn) (*gen.GetSkillResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSkillWithBodyWithResponse(ctx context.Context, skill string, params *gen.UpdateSkillParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSkillResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateSkillWithResponse(ctx context.Context, skill string, params *gen.UpdateSkillParams, body gen.UpdateSkillJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateSkillResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListSkillVersionsWithResponse(ctx context.Context, skill string, params *gen.ListSkillVersionsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListSkillVersionsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateSkillVersionWithBodyWithResponse(ctx context.Context, skill string, params *gen.CreateSkillVersionParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateSkillVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateSkillVersionWithResponse(ctx context.Context, skill string, params *gen.CreateSkillVersionParams, body gen.CreateSkillVersionJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateSkillVersionResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSystemStatusWithResponse(ctx context.Context, params *gen.GetSystemStatusParams, reqEditors ...gen.RequestEditorFn) (*gen.GetSystemStatusResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListTargetsWithResponse(ctx context.Context, params *gen.ListTargetsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListTargetsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateTargetWithBodyWithResponse(ctx context.Context, params *gen.CreateTargetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateTargetResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateTargetWithResponse(ctx context.Context, params *gen.CreateTargetParams, body gen.CreateTargetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateTargetResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteTargetWithResponse(ctx context.Context, target string, params *gen.DeleteTargetParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteTargetResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetTargetWithResponse(ctx context.Context, target string, params *gen.GetTargetParams, reqEditors ...gen.RequestEditorFn) (*gen.GetTargetResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTargetWithBodyWithResponse(ctx context.Context, target string, params *gen.UpdateTargetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTargetResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTargetWithResponse(ctx context.Context, target string, params *gen.UpdateTargetParams, body gen.UpdateTargetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTargetResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetTargetEgressTranslationWithResponse(ctx context.Context, target string, params *gen.GetTargetEgressTranslationParams, reqEditors ...gen.RequestEditorFn) (*gen.GetTargetEgressTranslationResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetTargetK8sCredentialWithResponse(ctx context.Context, target string, params *gen.GetTargetK8sCredentialParams, reqEditors ...gen.RequestEditorFn) (*gen.GetTargetK8sCredentialResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTargetK8sCredentialWithBodyWithResponse(ctx context.Context, target string, params *gen.SetTargetK8sCredentialParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetTargetK8sCredentialResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTargetK8sCredentialWithResponse(ctx context.Context, target string, params *gen.SetTargetK8sCredentialParams, body gen.SetTargetK8sCredentialJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetTargetK8sCredentialResp, error) {
	return nil, nil
}
func (*baselineRespClient) VerifyTargetK8sCredentialWithResponse(ctx context.Context, target string, params *gen.VerifyTargetK8sCredentialParams, reqEditors ...gen.RequestEditorFn) (*gen.VerifyTargetK8sCredentialResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetTargetK8sRbacWithResponse(ctx context.Context, target string, params *gen.GetTargetK8sRbacParams, reqEditors ...gen.RequestEditorFn) (*gen.GetTargetK8sRbacResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListTargetNodesWithResponse(ctx context.Context, target string, params *gen.ListTargetNodesParams, reqEditors ...gen.RequestEditorFn) (*gen.ListTargetNodesResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteTargetNodeWithResponse(ctx context.Context, target string, node string, params *gen.DeleteTargetNodeParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteTargetNodeResp, error) {
	return nil, nil
}
func (*baselineRespClient) CordonNodeWithResponse(ctx context.Context, target string, node string, params *gen.CordonNodeParams, reqEditors ...gen.RequestEditorFn) (*gen.CordonNodeResp, error) {
	return nil, nil
}
func (*baselineRespClient) DrainNodeWithResponse(ctx context.Context, target string, node string, params *gen.DrainNodeParams, reqEditors ...gen.RequestEditorFn) (*gen.DrainNodeResp, error) {
	return nil, nil
}
func (*baselineRespClient) UncordonNodeWithResponse(ctx context.Context, target string, node string, params *gen.UncordonNodeParams, reqEditors ...gen.RequestEditorFn) (*gen.UncordonNodeResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateRegistrationTokenWithResponse(ctx context.Context, target string, params *gen.CreateRegistrationTokenParams, reqEditors ...gen.RequestEditorFn) (*gen.CreateRegistrationTokenResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetTargetSandboxCredentialWithResponse(ctx context.Context, target string, params *gen.GetTargetSandboxCredentialParams, reqEditors ...gen.RequestEditorFn) (*gen.GetTargetSandboxCredentialResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTargetSandboxCredentialWithBodyWithResponse(ctx context.Context, target string, params *gen.SetTargetSandboxCredentialParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetTargetSandboxCredentialResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTargetSandboxCredentialWithResponse(ctx context.Context, target string, params *gen.SetTargetSandboxCredentialParams, body gen.SetTargetSandboxCredentialJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetTargetSandboxCredentialResp, error) {
	return nil, nil
}
func (*baselineRespClient) VerifyTargetSandboxCredentialWithResponse(ctx context.Context, target string, params *gen.VerifyTargetSandboxCredentialParams, reqEditors ...gen.RequestEditorFn) (*gen.VerifyTargetSandboxCredentialResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateSSHInstallWithBodyWithResponse(ctx context.Context, target string, params *gen.CreateSSHInstallParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateSSHInstallResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateSSHInstallWithResponse(ctx context.Context, target string, params *gen.CreateSSHInstallParams, body gen.CreateSSHInstallJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateSSHInstallResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetSSHInstallWithResponse(ctx context.Context, target string, install string, params *gen.GetSSHInstallParams, reqEditors ...gen.RequestEditorFn) (*gen.GetSSHInstallResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTargetVisibilityWithBodyWithResponse(ctx context.Context, target string, params *gen.SetTargetVisibilityParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetTargetVisibilityResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTargetVisibilityWithResponse(ctx context.Context, target string, params *gen.SetTargetVisibilityParams, body gen.SetTargetVisibilityJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetTargetVisibilityResp, error) {
	return nil, nil
}
func (*baselineRespClient) ReapplyTargetSandboxEgressWithResponse(ctx context.Context, target string, params *gen.ReapplyTargetSandboxEgressParams, reqEditors ...gen.RequestEditorFn) (*gen.ReapplyTargetSandboxEgressResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListTenantAgentsWithResponse(ctx context.Context, params *gen.ListTenantAgentsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListTenantAgentsResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantAgentWithBodyWithResponse(ctx context.Context, agent string, params *gen.UpdateTenantAgentParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantAgentResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantAgentWithResponse(ctx context.Context, agent string, params *gen.UpdateTenantAgentParams, body gen.UpdateTenantAgentJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantAgentResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListTenantDomainsWithResponse(ctx context.Context, params *gen.ListTenantDomainsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListTenantDomainsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateTenantDomainWithBodyWithResponse(ctx context.Context, params *gen.CreateTenantDomainParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateTenantDomainResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateTenantDomainWithResponse(ctx context.Context, params *gen.CreateTenantDomainParams, body gen.CreateTenantDomainJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateTenantDomainResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteTenantDomainWithResponse(ctx context.Context, id string, params *gen.DeleteTenantDomainParams, reqEditors ...gen.RequestEditorFn) (*gen.DeleteTenantDomainResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantDomainWithBodyWithResponse(ctx context.Context, id string, params *gen.UpdateTenantDomainParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantDomainResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantDomainWithResponse(ctx context.Context, id string, params *gen.UpdateTenantDomainParams, body gen.UpdateTenantDomainJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantDomainResp, error) {
	return nil, nil
}
func (*baselineRespClient) VerifyTenantDomainWithResponse(ctx context.Context, id string, params *gen.VerifyTenantDomainParams, reqEditors ...gen.RequestEditorFn) (*gen.VerifyTenantDomainResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListTenantsWithResponse(ctx context.Context, params *gen.ListTenantsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListTenantsResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateTenantWithBodyWithResponse(ctx context.Context, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateTenantWithResponse(ctx context.Context, body gen.CreateTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetTenantWithResponse(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*gen.GetTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.UpdateTenantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.UpdateTenantParams, body gen.UpdateTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListAvailablePlansWithResponse(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*gen.ListAvailablePlansResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateTenantBrandAssetWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.CreateTenantBrandAssetParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.CreateTenantBrandAssetResp, error) {
	return nil, nil
}
func (*baselineRespClient) CreateTenantBrandAssetWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.CreateTenantBrandAssetParams, body gen.CreateTenantBrandAssetJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.CreateTenantBrandAssetResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTenantBrandingWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantBrandingParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetTenantBrandingResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTenantBrandingWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantBrandingParams, body gen.SetTenantBrandingJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetTenantBrandingResp, error) {
	return nil, nil
}
func (*baselineRespClient) ExportTenantDataWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.ExportTenantDataParams, reqEditors ...gen.RequestEditorFn) (*gen.ExportTenantDataResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetTenantImagePolicyWithResponse(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*gen.GetTenantImagePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTenantImagePolicyWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantImagePolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetTenantImagePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTenantImagePolicyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantImagePolicyParams, body gen.SetTenantImagePolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetTenantImagePolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListInvitationsWithResponse(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*gen.ListInvitationsResp, error) {
	return nil, nil
}
func (*baselineRespClient) RevokeInvitationWithResponse(ctx context.Context, tenant gen.TenantPath, invitation string, params *gen.RevokeInvitationParams, reqEditors ...gen.RequestEditorFn) (*gen.RevokeInvitationResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListTenantMembersWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.ListTenantMembersParams, reqEditors ...gen.RequestEditorFn) (*gen.ListTenantMembersResp, error) {
	return nil, nil
}
func (*baselineRespClient) InviteTenantMemberWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.InviteTenantMemberParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.InviteTenantMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) InviteTenantMemberWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.InviteTenantMemberParams, body gen.InviteTenantMemberJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.InviteTenantMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) DisableTenantMemberWithResponse(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.DisableTenantMemberParams, reqEditors ...gen.RequestEditorFn) (*gen.DisableTenantMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantMemberWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.UpdateTenantMemberParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) UpdateTenantMemberWithResponse(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.UpdateTenantMemberParams, body gen.UpdateTenantMemberJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.UpdateTenantMemberResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetMemberQuotaWithResponse(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, reqEditors ...gen.RequestEditorFn) (*gen.GetMemberQuotaResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetMemberQuotaWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.SetMemberQuotaParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetMemberQuotaResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetMemberQuotaWithResponse(ctx context.Context, tenant gen.TenantPath, user gen.UserPath, params *gen.SetMemberQuotaParams, body gen.SetMemberQuotaJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetMemberQuotaResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTenantPlanWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantPlanParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetTenantPlanResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTenantPlanWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantPlanParams, body gen.SetTenantPlanJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetTenantPlanResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTenantSecurityPolicyWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantSecurityPolicyParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SetTenantSecurityPolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) SetTenantSecurityPolicyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SetTenantSecurityPolicyParams, body gen.SetTenantSecurityPolicyJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SetTenantSecurityPolicyResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetTenantSSOWithResponse(ctx context.Context, tenant gen.TenantPath, reqEditors ...gen.RequestEditorFn) (*gen.GetTenantSSOResp, error) {
	return nil, nil
}
func (*baselineRespClient) PutTenantSSOWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.PutTenantSSOParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.PutTenantSSOResp, error) {
	return nil, nil
}
func (*baselineRespClient) PutTenantSSOWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.PutTenantSSOParams, body gen.PutTenantSSOJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.PutTenantSSOResp, error) {
	return nil, nil
}
func (*baselineRespClient) TestTenantSSOWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.TestTenantSSOParams, reqEditors ...gen.RequestEditorFn) (*gen.TestTenantSSOResp, error) {
	return nil, nil
}
func (*baselineRespClient) ChangeTenantPlanWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.ChangeTenantPlanParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.ChangeTenantPlanResp, error) {
	return nil, nil
}
func (*baselineRespClient) ChangeTenantPlanWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.ChangeTenantPlanParams, body gen.ChangeTenantPlanJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.ChangeTenantPlanResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteTenantWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.DeleteTenantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.DeleteTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) DeleteTenantWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.DeleteTenantParams, body gen.DeleteTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.DeleteTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) EnterTenantViewWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.EnterTenantViewParams, reqEditors ...gen.RequestEditorFn) (*gen.EnterTenantViewResp, error) {
	return nil, nil
}
func (*baselineRespClient) RestoreTenantWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.RestoreTenantParams, reqEditors ...gen.RequestEditorFn) (*gen.RestoreTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) ResumeTenantWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.ResumeTenantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.ResumeTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) ResumeTenantWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.ResumeTenantParams, body gen.ResumeTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.ResumeTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) SuspendTenantWithBodyWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SuspendTenantParams, contentType string, body io.Reader, reqEditors ...gen.RequestEditorFn) (*gen.SuspendTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) SuspendTenantWithResponse(ctx context.Context, tenant gen.TenantPath, params *gen.SuspendTenantParams, body gen.SuspendTenantJSONRequestBody, reqEditors ...gen.RequestEditorFn) (*gen.SuspendTenantResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetDailyUsageWithResponse(ctx context.Context, params *gen.GetDailyUsageParams, reqEditors ...gen.RequestEditorFn) (*gen.GetDailyUsageResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetLlmUsageOverviewWithResponse(ctx context.Context, params *gen.GetLlmUsageOverviewParams, reqEditors ...gen.RequestEditorFn) (*gen.GetLlmUsageOverviewResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListLlmUsageBackendCostsWithResponse(ctx context.Context, params *gen.ListLlmUsageBackendCostsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListLlmUsageBackendCostsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetLlmUsageReportWithResponse(ctx context.Context, params *gen.GetLlmUsageReportParams, reqEditors ...gen.RequestEditorFn) (*gen.GetLlmUsageReportResp, error) {
	return nil, nil
}
func (*baselineRespClient) ExportLlmUsageReportWithResponse(ctx context.Context, params *gen.ExportLlmUsageReportParams, reqEditors ...gen.RequestEditorFn) (*gen.ExportLlmUsageReportResp, error) {
	return nil, nil
}
func (*baselineRespClient) ListLlmUsageRequestsWithResponse(ctx context.Context, params *gen.ListLlmUsageRequestsParams, reqEditors ...gen.RequestEditorFn) (*gen.ListLlmUsageRequestsResp, error) {
	return nil, nil
}
func (*baselineRespClient) GetUsageReportWithResponse(ctx context.Context, params *gen.GetUsageReportParams, reqEditors ...gen.RequestEditorFn) (*gen.GetUsageReportResp, error) {
	return nil, nil
}
func (*baselineRespClient) ExportUsageReportWithResponse(ctx context.Context, params *gen.ExportUsageReportParams, reqEditors ...gen.RequestEditorFn) (*gen.ExportUsageReportResp, error) {
	return nil, nil
}

var (
	_ gen.ClientInterface                      = (*baselineRawClient)(nil)
	_ gen.ClientWithResponsesInterface         = (*baselineRespClient)(nil)
	_ gen.ClientInterfaceExtended              = (*gen.Client)(nil)
	_ gen.ClientInterfaceExtended              = (*gen.ClientWithResponses)(nil)
	_ gen.ClientWithResponsesInterfaceExtended = (*gen.ClientWithResponses)(nil)
)

func TestPublishedGoClientInterfacesPreserved(t *testing.T) {
	if got := reflect.TypeOf((*gen.ClientInterface)(nil)).Elem().NumMethod(); got != 520 {
		t.Fatalf("gen.ClientInterface method count = %d, want published baseline 520", got)
	}
	if got := reflect.TypeOf((*gen.ClientWithResponsesInterface)(nil)).Elem().NumMethod(); got != 520 {
		t.Fatalf("gen.ClientWithResponsesInterface method count = %d, want published baseline 520", got)
	}
	if got := reflect.TypeOf((*gen.ClientInterfaceExtended)(nil)).Elem().NumMethod(); got <= 520 {
		t.Fatalf("gen.ClientInterfaceExtended method count = %d, expected extended methods", got)
	}
	if got := reflect.TypeOf((*gen.ClientWithResponsesInterfaceExtended)(nil)).Elem().NumMethod(); got <= 520 {
		t.Fatalf("gen.ClientWithResponsesInterfaceExtended method count = %d, expected extended methods", got)
	}
	// Wrapping a baseline ClientInterface in ClientWithResponses must return a clean error (never panic) on extended ops.
	wrapped := &gen.ClientWithResponses{ClientInterface: &baselineRawClient{}}
	if _, err := wrapped.CreateGatewayMcpServerWithResponse(context.Background(), nil, gen.CreateGatewayMcpServerJSONRequestBody{}); err == nil {
		t.Fatalf("expected error when calling extended op on baseline ClientInterface implementation")
	}
}
