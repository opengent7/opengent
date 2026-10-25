package domain

import (
	"errors"
	"fmt"
	"time"
)

// 项目状态，与 projects.status 的 CHECK 约束一致。
const (
	ProjectActive   = "active"
	ProjectArchived = "archived"
)

// 项目、成员与邀请规则错误。
var (
	ErrInvalidProjectSlug        = errors.New("slug must be 1-63 characters of lowercase letters, digits and hyphens, starting with a letter or digit")
	ErrInvalidProjectTransition  = errors.New("project status does not allow this operation")
	ErrInvalidRole               = errors.New("invalid role")
	ErrLastTenantAdmin           = errors.New("the tenant must keep at least one active tenant admin")
	ErrInvitationExpired         = errors.New("invitation has expired")
	ErrInvitationUsed            = errors.New("invitation has already been accepted or revoked")
	ErrTooManyInvitationProjects = fmt.Errorf("an invitation can name at most %d projects", MaxInvitationProjects)
)

// InvitationTTL 是邀请链接有效期（需求文档 §6.8.3）。
const InvitationTTL = 7 * 24 * time.Hour

// MaxInvitationProjects 是一次邀请可指定的项目数上限（与 openapi InviteMemberRequest.project_ids 的 maxItems 一致）。
const MaxInvitationProjects = 50

// ValidateInvitationProjects 校验邀请指定的项目数（按请求中的条目计，去重之前）。
func ValidateInvitationProjects(projectIDs []string) error {
	if len(projectIDs) > MaxInvitationProjects {
		return ErrTooManyInvitationProjects
	}
	return nil
}

// ValidateProjectSlug 校验项目 slug（与 projects.slug 的 CHECK 约束一致）。
func ValidateProjectSlug(slug string) error {
	if len(slug) < 1 || len(slug) > 63 {
		return ErrInvalidProjectSlug
	}
	for i, r := range slug {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r == '-' && i > 0)
		if !ok {
			return ErrInvalidProjectSlug
		}
	}
	return nil
}

// NextProjectStatus 返回归档（archive）或恢复（unarchive）后的状态（需求文档 §6.8.6）。
func NextProjectStatus(current, op string) (string, error) {
	switch {
	case op == "archive" && current == ProjectActive:
		return ProjectArchived, nil
	case op == "unarchive" && current == ProjectArchived:
		return ProjectActive, nil
	}
	return "", ErrInvalidProjectTransition
}

// ValidateTenantRole 校验租户角色。
func ValidateTenantRole(role string) error {
	switch role {
	case "tenant_admin", "member", "auditor":
		return nil
	}
	return ErrInvalidRole
}

// ValidateProjectRole 校验项目角色。
func ValidateProjectRole(role string) error {
	switch role {
	case "project_admin", "project_member":
		return nil
	}
	return ErrInvalidRole
}

// CheckTenantAdminChange 保证租户始终至少有一个有效的租户管理员：
// 当被修改的成员当前是有效的租户管理员、修改后不再是，且他是最后一个时拒绝。
func CheckTenantAdminChange(activeAdmins int64, curRole, curStatus, newRole, newStatus string) error {
	wasAdmin := curRole == "tenant_admin" && curStatus == "active"
	isAdmin := newRole == "tenant_admin" && newStatus == "active"
	if wasAdmin && !isAdmin && activeAdmins <= 1 {
		return ErrLastTenantAdmin
	}
	return nil
}

// CheckInvitationUsable 判断邀请能否被接受。
func CheckInvitationUsable(expiresAt time.Time, accepted, revoked bool, now time.Time) error {
	if accepted || revoked {
		return ErrInvitationUsed
	}
	if !expiresAt.After(now) {
		return ErrInvitationExpired
	}
	return nil
}
