// Package handler 实现 OpenAPI 生成的 StrictServerInterface。
//
// handler 只做参数到服务调用的转换与响应映射，业务判断在 service 层（AGENTS.md §3.2）。
package handler

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// Pinger 用于健康检查。
type Pinger interface {
	Ping(ctx context.Context) error
}

// AuthService 是认证相关接口依赖的用例（*service.AuthService 满足该接口）。
type AuthService interface {
	SSORoute(ctx context.Context, email string) (service.SSORouteView, error)
	Login(ctx context.Context, in service.LoginInput) (*service.Tokens, error)
	Refresh(ctx context.Context, refreshToken string) (*service.Tokens, error)
	Logout(ctx context.Context, refreshToken string) error
	CreateAPIToken(ctx context.Context, id auth.Identity, in service.CreateAPITokenInput) (service.APITokenView, string, error)
	ListAPITokens(ctx context.Context, id auth.Identity) ([]service.APITokenView, error)
	RevokeAPIToken(ctx context.Context, id auth.Identity, tokenID string) error
	ChangePassword(ctx context.Context, id auth.Identity, current, next string) error
	ListSessions(ctx context.Context, id auth.Identity) ([]service.Session, error)
	RevokeSession(ctx context.Context, id auth.Identity, sessionID string) error
	CreateNativeAuthorization(ctx context.Context, id auth.Identity, in service.NativeAuthorizationInput) (*service.NativeAuthorization, error)
	ExchangeNativeAuthorization(ctx context.Context, in service.NativeTokenInput) (*service.Tokens, error)
}

// BreakGlassService 是受控访问接口依赖的用例（*service.BreakGlassService 满足该接口）。
type BreakGlassService interface {
	Create(ctx context.Context, instanceID string, req domain.BreakGlassRequest) (service.BreakGlassGrantView, error)
	CreateShare(ctx context.Context, instanceID string, req domain.ShareRequest) (service.BreakGlassGrantView, error)
	List(ctx context.Context, f service.BreakGlassFilter, pageSize int, pageToken string) (*service.BreakGlassPage, error)
	Get(ctx context.Context, grantID string) (service.BreakGlassGrantView, error)
	Approve(ctx context.Context, grantID string) (service.BreakGlassGrantView, error)
	Deny(ctx context.Context, grantID string) (service.BreakGlassGrantView, error)
	Revoke(ctx context.Context, grantID string) (service.BreakGlassGrantView, error)
	Connect(ctx context.Context, grantID string) (*service.ConnectResult, error)
}

// SAService 是服务账号接口依赖的用例（*service.SAService 满足该接口）。
type SAService interface {
	List(ctx context.Context) ([]service.SAView, error)
	Get(ctx context.Context, id string) (service.SAView, error)
	Create(ctx context.Context, in service.SAInput) (service.SAView, error)
	Update(ctx context.Context, id string, in service.SAInput) (service.SAView, error)
	ListKeys(ctx context.Context, id string) ([]service.APITokenView, error)
	CreateKey(ctx context.Context, id string, in service.SAKeyInput) (service.APITokenView, string, error)
	RevokeKey(ctx context.Context, id, keyID string) error
}

// MeService 是当前用户视图依赖的用例（*service.MeService 满足该接口）。
type MeService interface {
	Get(ctx context.Context, id auth.Identity) (*service.Me, error)
	Update(ctx context.Context, id auth.Identity, in service.MeUpdate) (*service.Me, error)
}

// TenantService 是租户接口依赖的用例；当前租户取自 context（租户中间件写入）。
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

// PlatformService 是平台管理接口依赖的用例（超级管理员）。
type PlatformService interface {
	Overview(ctx context.Context, days int, tz string, now time.Time) (*service.PlatformOverviewView, error)
	Settings(ctx context.Context) (*service.SystemSettings, error)
	UpdateSettings(ctx context.Context, in service.SystemSettingsUpdate) (*service.SystemSettings, error)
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
	ListProjects(ctx context.Context, tenantID, query string, pageSize int, pageToken string) (*service.PlatformProjectPage, error)
	ListUsers(ctx context.Context, query string, pageSize int, pageToken string) (*service.PlatformUserPage, error)
	ListImageBuilds(ctx context.Context, f service.PlatformImageBuildFilter, pageSize int, pageToken string) (*service.PlatformImageBuildPage, error)
	EnterTenantView(ctx context.Context) error
	ListDesktopReleases(ctx context.Context, channel string, pageSize int, pageToken string) (*service.DesktopReleasePage, error)
	CreateDesktopRelease(ctx context.Context, in domain.DesktopRelease) (service.DesktopReleaseView, error)
	DesktopReleasePolicy(ctx context.Context) ([]service.DesktopPolicyView, error)
	UpdateDesktopReleasePolicy(ctx context.Context, channel string, in domain.DesktopChannelPolicy) (service.DesktopPolicyView, error)
	ListPoolGrants(ctx context.Context, targetID string) ([]service.PoolGrant, error)
	CreatePoolGrant(ctx context.Context, in service.CreatePoolGrantInput) (*service.PoolGrant, error)
	DeletePoolGrant(ctx context.Context, grantID string) error
	// 平台放行的 T3CODE_ 密钥变量名（待确认第 46 项）。
	GetSecretEnvSettings(ctx context.Context) (domain.SecretEnvSettings, error)
	UpdateSecretEnvSettings(ctx context.Context, in domain.SecretEnvSettings) (domain.SecretEnvSettings, error)
	GetInstanceLogSettings(ctx context.Context) (domain.InstanceLogSettings, error)
	UpdateInstanceLogSettings(ctx context.Context, in domain.InstanceLogSettings) (domain.InstanceLogSettings, error)
	// 平台的沙箱实例设置（D-084，确认事项 106、137）。
	GetSandboxInstanceSettings(ctx context.Context) (domain.SandboxInstanceSettings, error)
	UpdateSandboxInstanceSettings(ctx context.Context, in service.SandboxInstanceSettingsInput) (domain.SandboxInstanceSettings, error)
	// 模型网关的平台设置（D-084 第 148、150、152、155 项）。
	GetModelGatewaySettings(ctx context.Context) (domain.ModelGatewaySettings, error)
	UpdateModelGatewaySettings(ctx context.Context, in service.ModelGatewaySettingsUpdate) (domain.ModelGatewaySettings, error)
}

// BrandAssetService 是公开读取品牌素材的用例。
type BrandAssetService interface {
	Get(ctx context.Context, id string) (service.BrandAssetContent, error)
}

// ProjectService 是项目接口依赖的用例。
type ProjectService interface {
	List(ctx context.Context, pageSize int, pageToken string) (*service.ProjectPage, error)
	Stats(ctx context.Context, projectID string) (memberCount, instanceCount int64, err error)
	Get(ctx context.Context, projectID string) (service.ProjectView, string, error)
	Update(ctx context.Context, projectID string, in service.ProjectUpdate) (service.ProjectView, error)
	Create(ctx context.Context, in service.CreateProjectInput) (service.ProjectView, error)
	ChangeStatus(ctx context.Context, projectID, op string) (service.ProjectView, error)
	Delete(ctx context.Context, projectID string) error
	ListMembers(ctx context.Context, projectID, query string, pageSize int, pageToken string) (*service.ProjectMemberPage, error)
	AddMember(ctx context.Context, projectID, userID, role string) (*service.ProjectMember, error)
	UpdateMemberRole(ctx context.Context, projectID, userID, role string) error
	RemoveMember(ctx context.Context, projectID, userID string) error
}

// MemberService 是租户成员与邀请接口依赖的用例。
type MemberService interface {
	List(ctx context.Context, query string, userIDs []string, pageSize int, pageToken string) (*service.MemberPage, error)
	Invite(ctx context.Context, in service.InviteInput) (*service.InviteResult, error)
	Update(ctx context.Context, userID string, in service.MemberUpdate) (*service.TenantMember, error)
	ListInvitations(ctx context.Context) ([]service.InvitationView, error)
	RevokeInvitation(ctx context.Context, invitationID string) error
	Preview(ctx context.Context, token string) (*service.InvitationPreview, error)
	Accept(ctx context.Context, in service.AcceptInput) (*service.AcceptResult, error)
}

// CatalogService 是 Agent 目录与 Runtime 版本接口依赖的用例。
type CatalogService interface {
	ListAgents(ctx context.Context) ([]service.AgentView, error)
	GetAgent(ctx context.Context, ref string) (service.AgentView, error)
	UpdateAgent(ctx context.Context, ref string, in service.AgentUpdate) (service.AgentView, error)
	ListAgentVersions(ctx context.Context, ref string) ([]service.AgentVersionView, error)
	CreateAgentVersion(ctx context.Context, ref string, in service.CreateAgentVersionInput) (*service.AgentVersionView, error)
	ListTenantAgents(ctx context.Context) ([]service.TenantAgentView, error)
	UpdateTenantAgent(ctx context.Context, ref string, in service.TenantAgentUpdate) (service.TenantAgentView, error)
	ChangeAgentVersion(ctx context.Context, ref, version string, in service.AgentVersionOp) (*service.AgentVersionView, error)
	FetchAgentArtifacts(ctx context.Context, ref, version string, platforms []string, force bool) (*service.AgentVersionView, error)
	UploadAgentArtifact(ctx context.Context, ref, version, platform string, body io.Reader) (*service.AgentArtifactView, error)
	GetAgentPackageSettings(ctx context.Context) (service.AgentPackageSettingsView, error)
	UpdateAgentPackageSettings(ctx context.Context, in domain.AgentPackageSettingsUpdate) (service.AgentPackageSettingsView, error)
	GetTenantAgentPackagePolicy(ctx context.Context) (service.TenantAgentPackagePolicyView, error)
	UpdateTenantAgentPackagePolicy(ctx context.Context, in domain.TenantAgentPackagePolicyUpdate) (service.TenantAgentPackagePolicyView, error)
	ListRuntimes(ctx context.Context) ([]service.RuntimeVersionView, error)
	CreateRuntime(ctx context.Context, in service.CreateRuntimeInput) (service.RuntimeVersionView, error)
	ChangeRuntime(ctx context.Context, ref, op, reason string, force ...bool) (service.RuntimeVersionView, error)
}

// NotificationService 是站内通知接口依赖的用例。
type NotificationService interface {
	List(ctx context.Context, id auth.Identity, unreadOnly bool, pageSize int, pageToken string) (*service.NotificationPage, error)
	MarkRead(ctx context.Context, id auth.Identity, notificationID string) error
	MarkAllRead(ctx context.Context, id auth.Identity) error
}

// TenantDomainService is the tenant DNS ownership management boundary.
type TenantDomainService interface {
	List(ctx context.Context, pageSize int, pageToken string) (*service.TenantDomainPage, error)
	Create(ctx context.Context, name string) (service.TenantDomainView, error)
	Verify(ctx context.Context, id string) (service.TenantDomainView, error)
	Update(ctx context.Context, id string, autoJoin, requireSSO *bool) (service.TenantDomainView, error)
	Delete(ctx context.Context, id string) error
}

// SSOService 是租户 OIDC 接口依赖的用例。
type SSOService interface {
	OIDCVerificationInfo(ctx context.Context, token string) (*service.OIDCVerificationInfo, error)
	VerifyEmail(ctx context.Context, token string) (*service.OIDCVerificationResult, error)
	Get(ctx context.Context) (*service.SSOConfig, error)
	Put(ctx context.Context, in service.SSOConfigInput) (*service.SSOConfig, error)
	Test(ctx context.Context) (*service.SSOTestResult, error)
	Authorize(ctx context.Context, slug, returnTo, userAgent string) (string, error)
	Callback(ctx context.Context, slug, code, state, idpError string) (*service.CallbackResult, error)
}

// TargetService 是机器与节点接口依赖的用例。
type TargetService interface {
	List(ctx context.Context, projectID string) ([]*service.TargetView, error)
	Get(ctx context.Context, targetID string) (*service.TargetView, error)
	Create(ctx context.Context, in service.CreateTargetInput) (*service.TargetView, error)
	Update(ctx context.Context, targetID string, in service.TargetUpdate) (*service.TargetView, error)
	Delete(ctx context.Context, targetID string) error
	SetVisibility(ctx context.Context, targetID, mode string, projectIDs []string) (*service.TargetView, error)
	CreateRegistrationToken(ctx context.Context, targetID string) (*service.RegistrationToken, error)
	StartSSHInstall(ctx context.Context, targetID string, in service.SSHInstallInput) (service.SSHInstallView, error)
	GetSSHInstall(ctx context.Context, targetID, installID string) (service.SSHInstallView, error)
	ListNodes(ctx context.Context, targetID string) ([]service.NodeInfo, error)
	SetNodeScheduling(ctx context.Context, targetID, nodeID, op string) (*service.NodeInfo, error)
	DeleteNode(ctx context.Context, targetID, nodeID string) error
	SetK8sCredential(ctx context.Context, targetID string, in service.K8sCredentialInput) (*service.K8sCredentialView, error)
	GetK8sCredential(ctx context.Context, targetID string) (*service.K8sCredentialView, error)
	VerifyK8sCredential(ctx context.Context, targetID string) (*service.K8sCredentialView, error)
	ListSandboxDrivers(ctx context.Context) ([]service.SandboxDriverView, error)
	// RelayAvailable 报告沙箱目标能否选择公网中继入口（D-080）。
	RelayAvailable() bool
	// RelaySelectable 报告当前调用者能否选择公网中继入口（中继设置 platform_entry_chooser）。
	RelaySelectable(ctx context.Context) (bool, error)
	SetSandboxCredential(ctx context.Context, targetID, apiKey string) (*service.SandboxCredentialView, error)
	GetSandboxCredential(ctx context.Context, targetID string) (*service.SandboxCredentialView, error)
	VerifySandboxCredential(ctx context.Context, targetID string) (*service.SandboxCredentialView, error)
	EgressTranslation(ctx context.Context, targetID, projectID string) (*service.EgressTranslationView, error)
	// ReapplySandboxEgress 对沙箱目标上已有的沙箱重新下发 tunnel 方式的出站规则（确认事项 106）。
	ReapplySandboxEgress(ctx context.Context, targetID string) (*service.EgressReapplyView, error)
	K8sRBACManifest(ctx context.Context, targetID string) (string, error)
}

// MCPEndpointService 是 handler 需要的 MCP 端点能力（M6 M）。
type MCPEndpointService interface {
	CreateConnection(ctx context.Context, instanceID string, in service.MCPConnectionInput) (*service.MCPConnection, error)
}

// API 是平台 API 的实现。
type API struct {
	DB       Pinger
	Auth     AuthService
	Me       MeService
	Tenants  TenantService
	Projects ProjectService
	Members  MemberService
	Catalog  CatalogService
	// RuntimeRollouts manages platform Runtime release plans.
	RuntimeRollouts      RuntimeRolloutService
	RuntimeVerifications *service.RuntimeVerificationService
	// Notifications 是站内通知。
	Notifications NotificationService
	SSO           SSOService
	TenantDomains TenantDomainService
	Targets       TargetService
	Instances     InstanceService
	// TenantExport 是租户数据导出（M5 T2）。
	TenantExport TenantExportService
	// TenantDeletion 是租户删除（M5 T1）。
	TenantDeletion TenantDeletionService
	// Signups 是租户自助注册（M5 T4）。
	Signups SignupService
	// BreakGlass 是受控访问（M5 B1）。
	BreakGlass BreakGlassService
	// MCP 是实例的 MCP 端点（M6 M，D-073）。
	MCP MCPEndpointService
	// ServiceAccounts 是服务账号与其 API Key（M5 A2）。
	ServiceAccounts SAService
	// InstanceClasses 是实例规格。
	InstanceClasses InstanceClassService
	// Quotas 是三级配额。
	Quotas QuotaService
	// AuditLogs 是审计查询。
	AuditLogs AuditLogService
	// BrandAssets 是公开的品牌素材读取。
	BrandAssets BrandAssetService
	// Platform 是平台管理（系统设置、套餐、跨租户列表）。
	Platform PlatformService
	// Events 是实例事件流。
	Events EventService
	// LifecyclePolicies 是生命周期策略。
	LifecyclePolicies LifecyclePolicyService
	// Egress 是出站规则与预设。
	Egress EgressService
	// EgressRequests 是出站放行申请与审批。
	EgressRequests EgressRequestService
	// EgressBlocks 是出站拦截记录。
	EgressBlocks EgressBlockService
	// ModelProviders 是模型供应商。
	ModelProviders ModelProviderService
	// ModelGateway 是模型网关的供应商配置、外部连接、账户与模型目录（M6 L）。
	ModelGateway ModelGatewayService
	// ModelRouteGroups 是模型网关路由组（M6 L）。
	ModelRouteGroups ModelRouteGroupService
	// ModelGatewayPlugins 是模型网关插件目录（平台允许 / 禁止与租户启用，M6 L 阶段 5）。
	ModelGatewayPlugins ModelGatewayPluginService
	// ModelVirtualKeys 是模型网关虚拟 Key（实例外调用方，P1）。
	ModelVirtualKeys ModelVirtualKeyService
	// Secrets 是三作用域密钥与实例绑定。
	Secrets SecretService
	// Snapshots 是实例快照（M2 S2）。
	Snapshots SnapshotService
	// Capabilities 是 Skill、MCP 与 Agent 插件。
	Capabilities CapabilityService
	// CustomImages 是自定义镜像（PRD §9.6，D-081）。
	CustomImages CustomImageService
	// Registry 是平台内置镜像仓库的 token 接口（自定义镜像 CI2）。
	Registry RegistryService
	// Usage 是用量汇总查询。
	Usage UsageService
	// LLMUsage 是 LLM 用量与估算费用查询（M6 L 阶段 3）。
	LLMUsage LLMUsageService
	// SystemStatus 是租户概览的系统状态汇总。
	SystemStatus SystemStatusService
	// PublicURL 是用户访问平台的地址，SSO 登录完成后据此跳转。
	PublicURL string
	// Clock 用于计算令牌剩余有效期。
	Clock interface{ Now() time.Time }
	// Translator 本地化响应中的说明文字（K8s 凭据告警等）；为 nil 时使用内置文案。
	Translator *i18n.Translator
}

// defaultTranslator 是未注入 Translator 时使用的内置文案（只加载一次）。
var defaultTranslator = sync.OnceValue(i18n.MustNew)

func (a *API) translator() *i18n.Translator {
	if a.Translator != nil {
		return a.Translator
	}
	return defaultTranslator()
}

var _ gen.StrictServerInterface = (*API)(nil)

// GetHealth 返回服务健康状态；数据库不可达时返回 UNAVAILABLE。
func (a *API) GetHealth(ctx context.Context, _ gen.GetHealthRequestObject) (gen.GetHealthResponseObject, error) {
	if err := a.DB.Ping(ctx); err != nil {
		return nil, errs.Wrap(errs.CodeUnavailable, "database unavailable", err)
	}
	return gen.GetHealth200JSONResponse{Status: "ok"}, nil
}

// identity 返回认证中间件写入的调用者身份。
func identity(ctx context.Context) (auth.Identity, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return auth.Identity{}, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	return id, nil
}

var errInvalidBody = errs.New(errs.CodeInvalidArgument, "request body is required")
