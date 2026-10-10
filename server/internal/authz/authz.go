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
	TenantAdmin = "tenant_admin"
	Member      = "member"
	Auditor     = "auditor"
)

// 项目角色，与 project_members.role 一致。
const (
	ProjectAdmin  = "project_admin"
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
	TenantRead   TenantAction = "tenant.read"
	TenantUpdate TenantAction = "tenant.update"
	// ProjectListAll 表示能看到租户内全部项目；没有该权限时只能看到自己所属的项目。
	ProjectListAll TenantAction = "project.list_all"
	ProjectCreate  TenantAction = "project.create"
)

var tenantRules = map[TenantAction]map[string]bool{
	TenantRead:     {TenantAdmin: true, Member: true, Auditor: true},
	TenantUpdate:   {TenantAdmin: true},
	ProjectListAll: {TenantAdmin: true},
	ProjectCreate:  {TenantAdmin: true},
}

// CanTenant 判定租户级动作。
func CanTenant(p Principal, a TenantAction) error {
	role := p.effectiveTenantRole()
	if role == "" {
		return errs.NotFound("tenant")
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
	ProjectRead           ProjectAction = "project.read"
	ProjectUpdate         ProjectAction = "project.update"
	ProjectManageMembers  ProjectAction = "project.manage_members"
	ProjectArchive        ProjectAction = "project.archive"
	ProjectCreateInstance ProjectAction = "project.create_instance"
)

// 项目动作所需的项目角色；租户管理员不受此表限制（除 tenantAdminOnly 外都允许）。
var projectRules = map[ProjectAction]map[string]bool{
	ProjectRead:           {ProjectAdmin: true, ProjectMember: true},
	ProjectUpdate:         {ProjectAdmin: true},
	ProjectManageMembers:  {ProjectAdmin: true},
	ProjectArchive:        {},
	ProjectCreateInstance: {ProjectAdmin: true, ProjectMember: true},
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

func denied(action string) error {
	return errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": action})
}
