package authz

import (
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

const (
	TenantAdmin = "tenant_admin"
	Member      = "member"
	Auditor     = "auditor"
)

const (
	ProjectAdmin  = "project_admin"
	ProjectMember = "project_member"
)

type Principal struct {
	UserID     string
	SuperAdmin bool
	TenantRole string
}

func (p Principal) effectiveTenantRole() string {
	if p.SuperAdmin {
		return TenantAdmin
	}
	return p.TenantRole
}

type TenantAction string

const (
	TenantRead     TenantAction = "tenant.read"
	TenantUpdate   TenantAction = "tenant.update"
	ProjectListAll TenantAction = "project.list_all"
	ProjectCreate  TenantAction = "project.create"
	// 所有租户角色皆可查看成员目录，供项目管理员挑选项目成员。
	MemberList               TenantAction = "member.list"
	MemberManage             TenantAction = "member.manage"
	SSOManage                TenantAction = "sso.manage"
	TargetManage             TenantAction = "target.manage"
	TargetListAll            TenantAction = "target.list_all"
	InstanceListAll          TenantAction = "instance.list_all"
	ModelProviderManage      TenantAction = "model_provider.manage"
	InstanceClassManage      TenantAction = "instance_class.manage"
	QuotaManage              TenantAction = "quota.manage"
	AuditRead                TenantAction = "audit.read"
	LifecyclePolicyManage    TenantAction = "lifecycle_policy.manage"
	EgressManage             TenantAction = "egress.manage"
	SecretManage             TenantAction = "secret.manage"
	CapabilityManage         TenantAction = "capability.manage"
	UsageRead                TenantAction = "usage.read"
	ServiceAccountManage     TenantAction = "service_account.manage"
	AgentManage              TenantAction = "agent.manage"
	ModelGatewayManage       TenantAction = "model_gateway.manage"
	ModelGatewayPolicyRead   TenantAction = "model_gateway_policy.read"
	ModelGatewayPolicyManage TenantAction = "model_gateway_policy.manage"
	RouteGroupManage         TenantAction = "model_route_group.manage"
	ModelVirtualKeyManage    TenantAction = "model_virtual_key.manage"
	ModelUsageRead           TenantAction = "model_usage.read"
	CustomImageManage        TenantAction = "custom_image.manage"
	CustomImageApprove       TenantAction = "custom_image.approve"
	EvalManage               TenantAction = "eval.manage"
	TenantChangeStatus       TenantAction = "tenant.change_status"
	TenantCancelDeletion     TenantAction = "tenant.cancel_deletion"
	TenantSetPlan            TenantAction = "tenant.set_plan"
)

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
	EvalManage:               {TenantAdmin: true},
	CustomImageManage:        {TenantAdmin: true},
	CustomImageApprove:       {TenantAdmin: true},
}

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

type ProjectAction string

const (
	ProjectRead               ProjectAction = "project.read"
	ProjectUpdate             ProjectAction = "project.update"
	ProjectManageMembers      ProjectAction = "project.manage_members"
	ProjectArchive            ProjectAction = "project.archive"
	ProjectDelete             ProjectAction = "project.delete"
	ProjectCreateInstance     ProjectAction = "project.create_instance"
	ProjectManageSecrets      ProjectAction = "project.manage_secrets"
	ProjectManageCapabilities ProjectAction = "project.manage_capabilities"
	ProjectReadModelUsage     ProjectAction = "project.read_model_usage"
	ProjectManageCustomImages ProjectAction = "project.manage_custom_images"
)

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

type PlatformAction string

const (
	PlatformListTenants     PlatformAction = "platform.list_tenants"
	PlatformCreateTenant    PlatformAction = "platform.create_tenant"
	PlatformListPlans       PlatformAction = "platform.list_plans"
	PlatformManageCatalog   PlatformAction = "platform.manage_catalog"
	PlatformReadAudit       PlatformAction = "platform.read_audit"
	PlatformManageSettings  PlatformAction = "platform.manage_settings"
	PlatformManagePlans     PlatformAction = "platform.manage_plans"
	PlatformListAll         PlatformAction = "platform.list_all"
	PlatformEnterTenantView PlatformAction = "platform.enter_tenant_view"
	PlatformManagePool      PlatformAction = "platform.manage_pool"
	PlatformOverview        PlatformAction = "platform.overview"
)

// 平台资源无需防存在性枚举，非超管返回 403 而非 404。
func CanPlatform(p Principal, a PlatformAction) error {
	if !p.SuperAdmin {
		return denied(string(a))
	}
	return nil
}

// 仅判定生命周期管理权限；进入实例另受成员私有规则约束。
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
