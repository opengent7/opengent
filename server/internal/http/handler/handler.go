package handler

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

type Pinger interface {
	Ping(ctx context.Context) error
}

type AuthService interface {
	SSORoute(ctx context.Context, email string) (service.SSORouteView, error)
	Login(ctx context.Context, in service.LoginInput) (*service.Tokens, error)
	Refresh(ctx context.Context, refreshToken, expectedSID string) (*service.Tokens, error)
	Logout(ctx context.Context, refreshToken, expectedSID string) error
	CreateAPIToken(ctx context.Context, id auth.Identity, in service.CreateAPITokenInput) (service.APITokenView, string, error)
	ListAPITokens(ctx context.Context, id auth.Identity) ([]service.APITokenView, error)
	RevokeAPIToken(ctx context.Context, id auth.Identity, tokenID string) error
	ChangePassword(ctx context.Context, id auth.Identity, current, next string) error
	ListSessions(ctx context.Context, id auth.Identity) ([]service.Session, error)
	RevokeSession(ctx context.Context, id auth.Identity, sessionID string) error
	CreateNativeAuthorization(ctx context.Context, id auth.Identity, in service.NativeAuthorizationInput) (*service.NativeAuthorization, error)
	ExchangeNativeAuthorization(ctx context.Context, in service.NativeTokenInput) (*service.Tokens, error)
}

type MeService interface {
	Get(ctx context.Context, id auth.Identity) (*service.Me, error)
	Update(ctx context.Context, id auth.Identity, in service.MeUpdate) (*service.Me, error)
}

type TenantService interface {
	Get(ctx context.Context) (*service.TenantView, error)
	Update(ctx context.Context, in service.TenantUpdate) (*service.TenantView, error)
	List(ctx context.Context, in service.TenantListInput) (*service.TenantPage, error)
	Create(ctx context.Context, in service.CreateTenantInput) (*service.CreateTenantResult, error)
	ChangeStatus(ctx context.Context, op, reason string) (*service.TenantView, error)
	SetPlan(ctx context.Context, planID string, overrides domain.Quotas) (*service.TenantView, error)
	ListPlans(ctx context.Context) ([]service.PlanView, error)
	SetBranding(ctx context.Context, b domain.Branding) (*service.TenantView, error)
	SetSecurityPolicy(ctx context.Context, p domain.SecurityPolicy, opt service.SecurityPolicyOptions) (*service.TenantView, error)
	CreateBrandAsset(ctx context.Context, contentType string, data []byte) (*service.BrandAsset, error)
	SelfServicePlans(ctx context.Context) ([]service.PlanView, error)
	ChangePlan(ctx context.Context, planID string) (*service.TenantView, error)
}

type PlatformService interface {
	Overview(ctx context.Context, days int, tz string, now time.Time) (*service.PlatformOverviewView, error)
	Settings(ctx context.Context) (*service.SystemSettings, error)
	UpdateSettings(ctx context.Context, in service.SystemSettingsUpdate) (*service.SystemSettings, error)
	UpdateRuntimeVerificationSettings(ctx context.Context, v *service.VerificationSettings) (*service.SystemSettings, error)
	GetImageBuildSettings(ctx context.Context) (domain.ImageBuildSettings, error)
	UpdateImageBuildSettings(ctx context.Context, apply func(*domain.ImageBuildSettings)) (domain.ImageBuildSettings, error)
	GetRelaySettings(ctx context.Context) (service.RelaySettingsView, error)
	UpdateRelaySettings(ctx context.Context, in domain.RelaySettings) (service.RelaySettingsView, error)
	GetSandboxDriverSettings(ctx context.Context) (service.SandboxDriverSettingsView, error)
	UpdateSandboxDriverSettings(ctx context.Context, in domain.SandboxDriverSettings) (service.SandboxDriverSettingsView, error)
	ListRelayCertRenewals(ctx context.Context, openOnly bool, pageSize int, pageToken string) (*service.RelayCertRenewalPage, error)
	DecideRelayCertRenewal(ctx context.Context, id string, approve bool) (service.RelayCertRenewalView, error)
	PublicBranding(ctx context.Context) (domain.Branding, string, error)
	CreateBrandAsset(ctx context.Context, contentType string, data []byte) (*service.BrandAsset, error)
	UpdatePlan(ctx context.Context, planID string, in service.PlanUpdate) (service.PlanView, error)
	ListProjects(ctx context.Context, tenantID, status, query string, pageSize int, pageToken string) (*service.PlatformProjectPage, error)
	ListUsers(ctx context.Context, query, status string, isSuperAdmin *bool, pageSize int, pageToken string) (*service.PlatformUserPage, error)
	ListImageBuilds(ctx context.Context, f service.PlatformImageBuildFilter, pageSize int, pageToken string) (*service.PlatformImageBuildPage, error)
	EnterTenantView(ctx context.Context) error
	ListDesktopReleases(ctx context.Context, channel string, pageSize int, pageToken string) (*service.DesktopReleasePage, error)
	CreateDesktopRelease(ctx context.Context, in domain.DesktopRelease) (service.DesktopReleaseView, error)
	DesktopReleasePolicy(ctx context.Context) ([]service.DesktopPolicyView, error)
	UpdateDesktopReleasePolicy(ctx context.Context, channel string, in domain.DesktopChannelPolicy) (service.DesktopPolicyView, error)
	ListPoolGrants(ctx context.Context, targetID string) ([]service.PoolGrant, error)
	CreatePoolGrant(ctx context.Context, in service.CreatePoolGrantInput) (*service.PoolGrant, error)
	DeletePoolGrant(ctx context.Context, grantID string) error
	GetSecretEnvSettings(ctx context.Context) (domain.SecretEnvSettings, error)
	UpdateSecretEnvSettings(ctx context.Context, in domain.SecretEnvSettings) (domain.SecretEnvSettings, error)
	GetInstanceLogSettings(ctx context.Context) (domain.InstanceLogSettings, error)
	UpdateInstanceLogSettings(ctx context.Context, in domain.InstanceLogSettings) (domain.InstanceLogSettings, error)
	GetSandboxInstanceSettings(ctx context.Context) (domain.SandboxInstanceSettings, error)
	UpdateSandboxInstanceSettings(ctx context.Context, in service.SandboxInstanceSettingsInput) (domain.SandboxInstanceSettings, error)
	GetModelGatewaySettings(ctx context.Context) (domain.ModelGatewaySettings, error)
	UpdateModelGatewaySettings(ctx context.Context, in service.ModelGatewaySettingsUpdate) (domain.ModelGatewaySettings, error)
}

type ProjectService interface {
	List(ctx context.Context, pageSize int, pageToken string) (*service.ProjectPage, error)
	Stats(ctx context.Context, projectID string) (memberCount, instanceCount int64, err error)
	Get(ctx context.Context, projectID string) (service.ProjectView, string, error)
	GetWithStats(ctx context.Context, projectID string) (service.ProjectWithStats, error)
	Update(ctx context.Context, projectID string, in service.ProjectUpdate) (service.ProjectView, error)
	Create(ctx context.Context, in service.CreateProjectInput) (service.ProjectView, error)
	ChangeStatus(ctx context.Context, projectID, op string) (service.ProjectView, error)
	Delete(ctx context.Context, projectID string) error
	ListMembers(ctx context.Context, projectID, query string, userIDs []string, pageSize int, pageToken string) (*service.ProjectMemberPage, error)
	AddMember(ctx context.Context, projectID, userID, role string) (*service.ProjectMember, error)
	UpdateMemberRole(ctx context.Context, projectID, userID, role string) error
	RemoveMember(ctx context.Context, projectID, userID string) error
	GetLLMBudget(ctx context.Context, projectID string) (service.ProjectLLMBudgetView, error)
	UpdateLLMBudget(ctx context.Context, projectID string, in service.UpdateProjectLLMBudgetInput) (service.ProjectLLMBudgetView, error)
}

type MemberService interface {
	List(ctx context.Context, query string, userIDs []string, pageSize int, pageToken string) (*service.MemberPage, error)
	Invite(ctx context.Context, in service.InviteInput) (*service.InviteResult, error)
	Update(ctx context.Context, userID string, in service.MemberUpdate) (*service.TenantMember, error)
	ListInvitations(ctx context.Context) ([]service.InvitationView, error)
	RevokeInvitation(ctx context.Context, invitationID string) error
	Preview(ctx context.Context, token string) (*service.InvitationPreview, error)
	Accept(ctx context.Context, in service.AcceptInput) (*service.AcceptResult, error)
}

type API struct {
	InstanceClientVersionHeader bool
	DB                          Pinger
	Auth                        AuthService
	Me                          MeService
	Tenants                     TenantService
	Projects                    ProjectService
	Members                     MemberService
	Catalog                     *service.CatalogService
	ProviderPolicies            *service.ProviderPolicyService
	T3Policies                  *service.T3PolicyService
	RuntimeRollouts             *service.RuntimeRolloutService
	RuntimeVerifications        *service.RuntimeVerificationService
	Notifications               *service.NotificationService
	SSO                         *service.SSOService
	TenantDomains               *service.TenantDomainService
	Targets                     *service.TargetService
	MultiCloud                  *service.MultiCloudService
	Instances                   InstanceService
	TenantExport                *service.TenantExportService
	TenantDeletion              *service.TenantDeletionService
	Signups                     *service.SignupService
	BreakGlass                  *service.BreakGlassService
	MCP                         *service.MCPEndpointService
	ServiceAccounts             *service.SAService
	InstanceClasses             *service.InstanceClassService
	Quotas                      *service.QuotaService
	AuditLogs                   *service.AuditLogService
	BrandAssets                 *service.BrandAssetService
	Platform                    PlatformService
	Events                      *service.EventService
	LifecyclePolicies           *service.LifecyclePolicyService
	Egress                      *service.EgressService
	EgressRequests              EgressRequestService
	EgressBlocks                *service.EgressService
	ModelProviders              *service.ModelProviderService
	ModelGateway                ModelGatewayService
	ModelRouteGroups            *service.ModelRouteGroupService
	ModelGatewayPlugins         *service.ModelGatewayPluginService
	ProviderPlugins             *service.ModelGatewayProviderPluginService
	ModelGatewayPolicies        *service.ModelGatewayPolicyService
	ModelVirtualKeys            *service.ModelVirtualKeyService
	Evals                       *eval.Service
	Secrets                     *service.SecretService
	Snapshots                   *service.SnapshotService
	Capabilities                *service.CapabilityService
	CustomImages                *service.CustomImageService
	Registry                    *service.RegistryService
	Usage                       *service.UsageService
	LLMUsage                    *service.LLMUsageService
	Alerts                      *service.AlertService
	OTLPExporters               *service.OTLPExporterService
	SystemStatus                *service.SystemStatusService
	PublicURL                   string
	Clock                       interface{ Now() time.Time }
	Translator                  *i18n.Translator
}

var defaultTranslator = sync.OnceValue(i18n.MustNew)

func (a *API) translator() *i18n.Translator {
	if a.Translator != nil {
		return a.Translator
	}
	return defaultTranslator()
}

func (a *API) now() time.Time {
	if a.Clock != nil {
		return a.Clock.Now()
	}
	return time.Now().UTC()
}

var _ gen.StrictServerInterface = (*API)(nil)

func (a *API) GetHealth(ctx context.Context, _ gen.GetHealthRequestObject) (gen.GetHealthResponseObject, error) {
	if err := a.DB.Ping(ctx); err != nil {
		return nil, errs.Wrap(errs.CodeUnavailable, "database unavailable", err)
	}
	return gen.GetHealth200JSONResponse{Status: "ok"}, nil
}

func identity(ctx context.Context) (auth.Identity, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return auth.Identity{}, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	return id, nil
}

var errInvalidBody = errs.New(errs.CodeInvalidArgument, "request body is required")

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func ptr[T any](v T) *T { return &v }

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func optBool(v bool) *bool {
	if !v {
		return nil
	}
	return &v
}

func optPos[T ~int | ~int32 | ~int64](v T) *T {
	if v <= 0 {
		return nil
	}
	return &v
}

func optEnum[T ~string](s string) *T {
	if s == "" {
		return nil
	}
	v := T(s)
	return &v
}

func strPtr[T ~string](v *T) *string {
	if v == nil {
		return nil
	}
	s := string(*v)
	return &s
}

func enumStr[T ~string](v *T) string {
	if v == nil {
		return ""
	}
	return string(*v)
}

func strs[T ~string](in []T) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = string(v)
	}
	return out
}

func strsPtr[T ~string](in *[]T) *[]string {
	if in == nil {
		return nil
	}
	out := strs(*in)
	return &out
}

func typed[T ~string](in []string) []T {
	out := make([]T, len(in))
	for i, v := range in {
		out[i] = T(v)
	}
	return out
}

func optTyped[T ~string](in []string) *[]T {
	if len(in) == 0 {
		return nil
	}
	out := typed[T](in)
	return &out
}

func optSlice[T any](s []T) *[]T {
	if len(s) == 0 {
		return nil
	}
	return &s
}

func optSliceClone[T any](s []T) *[]T {
	if len(s) == 0 {
		return nil
	}
	c := slices.Clone(s)
	return &c
}

func optNonNilSlice[T any](s []T) *[]T {
	if s == nil {
		return nil
	}
	return &s
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func mapSlice[A, B any](in []A, fn func(A) B) []B {
	out := make([]B, len(in))
	for i, v := range in {
		out[i] = fn(v)
	}
	return out
}

func mapSliceErr[A, B any](in []A, fn func(A) (B, error)) ([]B, error) {
	out := make([]B, len(in))
	for i, v := range in {
		var err error
		if out[i], err = fn(v); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func pageParams(size *int, token *string) (int, string) {
	return deref(size), deref(token)
}

func optDate(d *openapi_types.Date) *time.Time {
	if d == nil {
		return nil
	}
	return &d.Time
}

func optDateVal(d *openapi_types.Date) time.Time {
	if d == nil {
		return time.Time{}
	}
	return d.Time
}

func optUTC(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func recast[T any](v any) (T, error) {
	var out T
	b, err := json.Marshal(v)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(b, &out)
	return out, err
}

func remarshalPtr[T, S any](in *S) (*T, error) {
	if in == nil {
		return nil, nil
	}
	v, err := recast[T](in)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func requireBody[B, R any](b *B, fn func(*B) (R, error)) (R, error) {
	if b == nil {
		var zero R
		return zero, errInvalidBody
	}
	return fn(b)
}

func requireBodyErr[B any](b *B, fn func(*B) error) error {
	if b == nil {
		return errInvalidBody
	}
	return fn(b)
}
