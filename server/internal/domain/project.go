package domain

import (
	"errors"
	"fmt"
	"time"
)

const (
	ProjectActive    = "active"
	ProjectArchived  = "archived"
	MembershipActive = "active"
)

var (
	ErrInvalidProjectSlug        = errors.New("slug must be 1-63 characters of lowercase letters, digits and hyphens, starting with a letter or digit")
	ErrInvalidProjectTransition  = errors.New("project status does not allow this operation")
	ErrInvalidRole               = errors.New("invalid role")
	ErrLastTenantAdmin           = errors.New("the tenant must keep at least one active tenant admin")
	ErrInvitationExpired         = errors.New("invitation has expired")
	ErrInvitationUsed            = errors.New("invitation has already been accepted or revoked")
	ErrTooManyInvitationProjects = fmt.Errorf("an invitation can name at most %d projects", MaxInvitationProjects)
)

const InvitationTTL = 7 * 24 * time.Hour

const MaxInvitationProjects = 50

// 在去重前按请求原始条目数校验。
func ValidateInvitationProjects(projectIDs []string) error {
	if len(projectIDs) > MaxInvitationProjects {
		return ErrTooManyInvitationProjects
	}
	return nil
}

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

func NextProjectStatus(current, op string) (string, error) {
	switch {
	case op == "archive" && current == ProjectActive:
		return ProjectArchived, nil
	case op == "unarchive" && current == ProjectArchived:
		return ProjectActive, nil
	}
	return "", ErrInvalidProjectTransition
}

func ValidateTenantRole(role string) error {
	switch role {
	case "tenant_admin", "member", "auditor":
		return nil
	}
	return ErrInvalidRole
}

func ValidateProjectRole(role string) error {
	switch role {
	case "project_admin", "project_member":
		return nil
	}
	return ErrInvalidRole
}

func CheckTenantAdminChange(activeAdmins int64, curRole, curStatus, newRole, newStatus string) error {
	wasAdmin := curRole == "tenant_admin" && curStatus == "active"
	isAdmin := newRole == "tenant_admin" && newStatus == "active"
	if wasAdmin && !isAdmin && activeAdmins <= 1 {
		return ErrLastTenantAdmin
	}
	return nil
}

func CheckInvitationUsable(expiresAt time.Time, accepted, revoked bool, now time.Time) error {
	if accepted || revoked {
		return ErrInvitationUsed
	}
	if !expiresAt.After(now) {
		return ErrInvitationExpired
	}
	return nil
}
