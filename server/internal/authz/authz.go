// Package authz 判定调用者能否对租户与项目执行某个动作（需求文档 §3.2）。
//
// 规则：
//   - 不是租户成员（且不是超级管理员）、或看不到该项目时，返回 NOT_FOUND，不泄露资源是否存在；
//   - 能看到资源但角色不足时，返回 PERMISSION_DENIED。
//
// 超级管理员在任一租户中按租户管理员处理；租户管理员能看到并管理本租户全部项目；
// 其他租户角色只能看到自己所属的项目，并按项目角色授权。
package authz

import (
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// 租户角色，与 memberships.role 一致。
const (
	// TenantAdmin 表示管理本租户全部项目与资源的角色。
	TenantAdmin = "tenant_admin"
	// Member 表示仅按项目成员关系获得权限的租户角色。
	Member = "member"
	// Auditor 表示可读取审计与用量记录的租户角色。
	Auditor = "auditor"
)

// 项目角色，与 project_members.role 一致。
const (
	// ProjectAdmin 表示管理指定项目成员和资源的角色。
	ProjectAdmin = "project_admin"
	// ProjectMember 表示在所属项目内使用实例的角色。
	ProjectMember = "project_member"
)

// Principal 是调用者在当前租户中的身份。
type Principal struct {
	UserID     string
	SuperAdmin bool
	// TenantRole 为空表示不是该租户的成员。
	TenantRole string
}

// effectiveTenantRole 返回授权时使用的租户角色：超级管理员视为租户管理员。
func (p Principal) effectiveTenantRole() string {
	if p.SuperAdmin {
		return TenantAdmin
	}
	return p.TenantRole
}

// TenantAction 是租户级动作。
type TenantAction string

// 租户级动作。
const (
	// TenantRead 允许读取当前租户的基本信息。
	TenantRead TenantAction = "tenant.read"
	// TenantUpdate 允许维护当前租户的配置。
	TenantUpdate TenantAction = "tenant.update"
	// ProjectListAll 表示能看到租户内全部项目；没有该权限时只能看到自己所属的项目。
	ProjectListAll TenantAction = "project.list_all"
	// ProjectCreate 允许在当前租户内创建项目。
	ProjectCreate TenantAction = "project.create"
	// MemberList 是查看租户成员目录：项目管理员需要从租户成员中挑选项目成员，因此所有租户角色都可以查看。
	MemberList TenantAction = "member.list"
	// MemberManage 包括邀请、修改角色、停用成员与管理邀请。
	MemberManage TenantAction = "member.manage"
	// SSOManage 是查看与修改租户 OIDC 配置。
	SSOManage TenantAction = "sso.manage"
	// TargetManage 是接入、修改、删除机器，调整可见范围与节点运维（需求文档 §3.2：项目管理员不能接入机器、不能改变分配）。
	TargetManage TenantAction = "target.manage"
	// TargetListAll 表示能看到租户内全部机器；没有该权限时只能看到所属项目可用的机器。
	TargetListAll TenantAction = "target.list_all"
	// InstanceListAll 表示能看到租户内全部实例；没有该权限时只能看到自己的实例与所管理项目中的实例。
	InstanceListAll TenantAction = "instance.list_all"
	// ModelProviderManage 是维护模型供应商与其 API Key（需求文档 §10.2.9）。
	ModelProviderManage TenantAction = "model_provider.manage"
	// InstanceClassManage 是维护实例规格（需求文档 §10.2.6）。
	InstanceClassManage TenantAction = "instance_class.manage"
	// QuotaManage 是查看租户配额概览、维护成员默认配额、项目配额与单个成员的配额（需求文档 §10.2.8）。
	QuotaManage TenantAction = "quota.manage"
	// AuditRead 是查看租户审计日志（租户管理员与审计员，需求文档 §3.2）。
	AuditRead TenantAction = "audit.read"
	// LifecyclePolicyManage 是维护租户、执行目标、实例规格层的生命周期策略与查看全部策略（需求文档 §10.2.7）。
	LifecyclePolicyManage TenantAction = "lifecycle_policy.manage"
	// EgressManage 是维护租户级出站规则、内置预设与审批项目申请（需求文档 §8.6.7）。
	EgressManage TenantAction = "egress.manage"
	// SecretManage 维护租户级密钥（需求文档 §6.5）。
	SecretManage TenantAction = "secret.manage"
	// CapabilityManage 维护租户公用的 Skill、MCP 与 Agent 插件（需求文档 §9.8）。
	CapabilityManage TenantAction = "capability.manage"
	// UsageRead 查看租户用量汇总（概览趋势图，需求文档 §10.2.1）。
	UsageRead TenantAction = "usage.read"
	// ServiceAccountManage 管理服务账号与其 API Key（需求文档 §10.2.16）。
	ServiceAccountManage TenantAction = "service_account.manage"
	// AgentManage 查看与修改租户的 Agent 启用与固定版本（需求文档 §9.5"租户默认"，M6 A1）。
	AgentManage TenantAction = "agent.manage"
	// ModelGatewayManage 维护模型网关的自有供应商配置、外部连接、账户与模型目录（plan-model-gateway-plugins.md §5.5）。
	ModelGatewayManage TenantAction = "model_gateway.manage"
	// ModelGatewayPolicyRead 读取租户级模型网关声明式策略规则及运行干跑模拟（D-127，租户管理员与审计员只读）。
	ModelGatewayPolicyRead TenantAction = "model_gateway_policy.read"
	// ModelGatewayPolicyManage 维护租户级模型网关声明式策略规则（D-127，仅租户管理员）。
	ModelGatewayPolicyManage TenantAction = "model_gateway_policy.manage"
	// RouteGroupManage 维护与发布模型网关路由组（§5.5）。项目管理员只读已发布路由组待 §11 确认，确认前只开放租户管理员。
	RouteGroupManage TenantAction = "model_route_group.manage"
	// ModelVirtualKeyManage 是查看与吊销本租户全部模型网关虚拟 Key（P1）。
	ModelVirtualKeyManage TenantAction = "model_virtual_key.manage"
	// ModelUsageRead 查看全租户的 LLM 用量聚合（plan-model-gateway-plugins.md §5.5、§11 第 5 项）：租户管理员与审计员（只读）。
	// 项目管理员按 ProjectReadModelUsage 看所管理项目的聚合；成员只经 /me 看自己的用量。费用随可见范围返回。
	ModelUsageRead TenantAction = "model_usage.read"
	// CustomImageManage 维护租户公用的自定义镜像与全部镜像的构建（PRD §9.6，plan-custom-images.md 3.1）。
	CustomImageManage TenantAction = "custom_image.manage"
	// CustomImageApprove 审批项目自用镜像的修订（第 37 项：项目管理员提交，租户管理员审批）。
	CustomImageApprove TenantAction = "custom_image.approve"
	// TenantChangeStatus 允许超级管理员暂停或恢复租户（需求文档 §6.8.2、§6.8.4）。
	TenantChangeStatus TenantAction = "tenant.change_status"
	// TenantCancelDeletion 允许租户管理员在删除宽限期内撤销本租户的删除。
	TenantCancelDeletion TenantAction = "tenant.cancel_deletion"
	// TenantSetPlan 允许超级管理员调整租户套餐。
	TenantSetPlan TenantAction = "tenant.set_plan"
)

// superAdminOnly 是只有超级管理员能执行的租户级动作；租户内角色一律 403。
var superAdminOnly = map[TenantAction]bool{TenantChangeStatus: true, TenantSetPlan: true}

var tenantRules = map[TenantAction]map[string]bool{
	TenantRead:           {TenantAdmin: true, Member: true, Auditor: true},
	TenantUpdate:         {TenantAdmin: true},
	TenantCancelDeletion: {TenantAdmin: true},
	ProjectListAll:       {TenantAdmin: true},
	ProjectCreate:        {TenantAdmin: true},
	MemberList:           {TenantAdmin: true, Member: true, Auditor: true},
	MemberManage:         {TenantAdmin: true},
	SSOManage:            {TenantAdmin: true},
	TargetManage:         {TenantAdmin: true},
	TargetListAll:        {TenantAdmin: true},

	InstanceListAll:          {TenantAdmin: true},
	ModelProviderManage:      {TenantAdmin: true},
	InstanceClassManage:      {TenantAdmin: true},
	QuotaManage:              {TenantAdmin: true},
	AuditRead:                {TenantAdmin: true, Auditor: true},
	LifecyclePolicyManage:    {TenantAdmin: true},
	EgressManage:             {TenantAdmin: true},
	SecretManage:             {TenantAdmin: true},
	CapabilityManage:         {TenantAdmin: true},
	UsageRead:                {TenantAdmin: true},
	ServiceAccountManage:     {TenantAdmin: true},
	AgentManage:              {TenantAdmin: true},
	ModelGatewayManage:       {TenantAdmin: true},
	ModelGatewayPolicyRead:   {TenantAdmin: true, Auditor: true},
	ModelGatewayPolicyManage: {TenantAdmin: true},
	RouteGroupManage:         {TenantAdmin: true},
	ModelVirtualKeyManage:    {TenantAdmin: true},
	ModelUsageRead:           {TenantAdmin: true, Auditor: true},
	CustomImageManage:        {TenantAdmin: true},
	CustomImageApprove:       {TenantAdmin: true},
}

// CanTenant 判定租户级动作。
func CanTenant(p Principal, a TenantAction) error {
	role := p.effectiveTenantRole()
	if role == "" {
		return errs.NotFound("tenant")
	}
	if superAdminOnly[a] {
		if p.SuperAdmin {
			return nil
		}
		return denied(string(a))
	}
	if !tenantRules[a][role] {
		return denied(string(a))
	}
	return nil
}

// ProjectAction 是项目级动作。
type ProjectAction string

// 项目级动作。
const (
	// ProjectRead 允许读取所属项目的基本信息。
	ProjectRead ProjectAction = "project.read"
	// ProjectUpdate 允许维护项目配置。
	ProjectUpdate ProjectAction = "project.update"
	// ProjectManageMembers 允许维护项目成员及其角色。
	ProjectManageMembers ProjectAction = "project.manage_members"
	// ProjectArchive 将项目归档权限限定给租户管理员。
	ProjectArchive ProjectAction = "project.archive"
	// ProjectDelete 将项目删除权限限定给租户管理员。
	ProjectDelete ProjectAction = "project.delete"
	// ProjectCreateInstance 允许成员在所属项目创建实例。
	ProjectCreateInstance ProjectAction = "project.create_instance"
	// ProjectManageSecrets 维护项目级密钥（需求文档 §6.5、§10.2.15）。
	ProjectManageSecrets ProjectAction = "project.manage_secrets"
	// ProjectManageCapabilities 维护项目自用的 Skill / MCP 与本项目的下发方式（需求文档 §9.8）。
	ProjectManageCapabilities ProjectAction = "project.manage_capabilities"
	// ProjectReadModelUsage 查看本项目的 LLM 用量聚合（费用随项目范围返回）。
	ProjectReadModelUsage ProjectAction = "project.read_model_usage"
	// ProjectManageCustomImages 维护本项目的项目自用镜像（修订需要租户管理员审批，plan-custom-images.md 3.1）。
	ProjectManageCustomImages ProjectAction = "project.manage_custom_images"
)

// projectRules 定义项目动作所需的项目角色；租户管理员允许执行表内的全部动作。
var projectRules = map[ProjectAction]map[string]bool{
	ProjectRead:               {ProjectAdmin: true, ProjectMember: true},
	ProjectUpdate:             {ProjectAdmin: true},
	ProjectManageMembers:      {ProjectAdmin: true},
	ProjectArchive:            {},
	ProjectDelete:             {},
	ProjectCreateInstance:     {ProjectAdmin: true, ProjectMember: true},
	ProjectManageSecrets:      {ProjectAdmin: true},
	ProjectManageCapabilities: {ProjectAdmin: true},
	ProjectReadModelUsage:     {ProjectAdmin: true},
	ProjectManageCustomImages: {ProjectAdmin: true},
}

// CanProject 判定项目级动作。projectRole 为调用者在该项目中的角色，不是项目成员时为空。
func CanProject(p Principal, projectRole string, a ProjectAction) error {
	switch p.effectiveTenantRole() {
	case "":
		return errs.NotFound("project")
	case TenantAdmin:
		if _, known := projectRules[a]; !known {
			return denied(string(a))
		}
		return nil
	}
	if projectRole == "" {
		return errs.NotFound("project")
	}
	if !projectRules[a][projectRole] {
		return denied(string(a))
	}
	return nil
}

// CanChooseCustomImage 判定能否在创建实例或 :upgrade 时显式选择自定义镜像（plan-custom-images.md 3.1）：项目允许成员
// 选择（memberChoice）时能在项目中创建实例的成员都可以；否则只有项目管理员与租户管理员。
func CanChooseCustomImage(p Principal, projectRole string, memberChoice bool) error {
	if err := CanProject(p, projectRole, ProjectCreateInstance); err != nil {
		return err
	}
	if memberChoice {
		return nil
	}
	if err := CanProject(p, projectRole, ProjectUpdate); err != nil {
		return errs.New(errs.CodePermissionDenied, "the project does not allow members to choose an image").
			WithDetails(map[string]any{"field": "custom_image_id", "reason": "member_image_choice_disabled"})
	}
	return nil
}

// CanChooseStandardImage 判定能否在创建实例时显式选择平台标准镜像（不使用项目 / 租户默认镜像，第 77 项）：项目管理员与
// 租户管理员总是可以（与选择自定义镜像相同）；项目成员要求项目同时允许选择镜像（memberChoice）与选择标准镜像（standardChoice）。
func CanChooseStandardImage(p Principal, projectRole string, memberChoice, standardChoice bool) error {
	if err := CanProject(p, projectRole, ProjectCreateInstance); err != nil {
		return err
	}
	if memberChoice && standardChoice {
		return nil
	}
	if err := CanProject(p, projectRole, ProjectUpdate); err != nil {
		return errs.New(errs.CodePermissionDenied, "the project does not allow members to choose the standard image").
			WithDetails(map[string]any{"field": "use_standard_image", "reason": "standard_image_choice_disabled"})
	}
	return nil
}

func denied(action string) error {
	return errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": action})
}

// PlatformAction 是不属于任何租户的平台级动作。
type PlatformAction string

// 平台级动作，只允许超级管理员。
const (
	// PlatformListTenants 允许超级管理员查看全部租户。
	PlatformListTenants PlatformAction = "platform.list_tenants"
	// PlatformCreateTenant 允许超级管理员创建租户。
	PlatformCreateTenant PlatformAction = "platform.create_tenant"
	// PlatformListPlans 允许超级管理员查看平台套餐。
	PlatformListPlans PlatformAction = "platform.list_plans"
	// PlatformManageCatalog 是维护 Agent 目录与 Runtime 版本（需求文档 §9.5"职责划分"）。
	PlatformManageCatalog PlatformAction = "platform.manage_catalog"
	// PlatformReadAudit 是跨租户查询审计日志（需求文档 §10.2.14）。
	PlatformReadAudit PlatformAction = "platform.read_audit"
	// PlatformManageSettings 是修改系统设置与平台品牌素材（需求文档 §10.2.12）。
	PlatformManageSettings PlatformAction = "platform.manage_settings"
	// PlatformManagePlans 是修改套餐。
	PlatformManagePlans PlatformAction = "platform.manage_plans"
	// PlatformListAll 是跨租户列出项目与用户（需求文档 §10.2.14）。
	PlatformListAll PlatformAction = "platform.list_all"
	// PlatformEnterTenantView 是以超级管理员身份进入租户视图。
	PlatformEnterTenantView PlatformAction = "platform.enter_tenant_view"
	// PlatformManagePool 是把平台资源池的机器分配给租户或套餐（M6 R）。
	PlatformManagePool PlatformAction = "platform.manage_pool"
	// PlatformOverview 是查看跨租户的平台概览统计与底层组件状态（需求文档 §10.2.14）。
	PlatformOverview PlatformAction = "platform.overview"
)

// CanPlatform 判定平台级动作。平台资源的存在不是秘密，因此非超级管理员返回 403 而不是 404。
func CanPlatform(p Principal, a PlatformAction) error {
	if !p.SuperAdmin {
		return denied(string(a))
	}
	return nil
}

// CanInstance 判定对实例的访问（需求文档 §3.2）：项目管理员与租户管理员可以查看并管理项目内任意实例的生命周期
// （admin 为 true）；所有者在仍是项目成员时可以管理自己的实例；其他人一律 NOT_FOUND，不泄露实例是否存在。
// 进入实例（:connect、经 Gateway 访问）另有"成员私有"规则，不由本函数放行。
func CanInstance(p Principal, projectRole string, owner bool) (admin bool, err error) {
	switch {
	case p.effectiveTenantRole() == "":
		return false, errs.NotFound("instance")
	case p.effectiveTenantRole() == TenantAdmin, projectRole == ProjectAdmin:
		return true, nil
	case owner && projectRole != "":
		return false, nil
	}
	return false, errs.NotFound("instance")
}
