package domain

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

const (
	VirtualKeyDefaultTTLDays    = 30
	VirtualKeyDefaultMaxTTLDays = 90
	VirtualKeyTTLLimitDays      = 365
	MaxVirtualKeysPerMember     = 20
	maxVirtualKeyRestrictions   = 20
)

const (
	VirtualKeyActive  = "active"
	VirtualKeyExpired = "expired"
	VirtualKeyRevoked = "revoked"
)

const (
	VirtualKeyRevokedByOwner        = "owner"
	VirtualKeyRevokedByTenantAdmin  = "tenant_admin"
	VirtualKeyRevokedProjectRemoval = "project_member_removed"
	VirtualKeyRevokedMemberDisabled = "member_disabled"
	VirtualKeyRevokedProjectArchive = "project_archived"
	VirtualKeyRevokedScopeReduced   = "scope_reduced"
)

// 仅写入事件与日志，对调用方一律返回相同认证失败（防枚举）。
const (
	VirtualKeyDenySecret            = "secret_mismatch"
	VirtualKeyDenyRevoked           = "revoked"
	VirtualKeyDenyExpired           = "expired"
	VirtualKeyDenyPolicy            = "policy_disabled"
	VirtualKeyDenyTenant            = "tenant_inactive"
	VirtualKeyDenyProject           = "project_inactive"
	VirtualKeyDenyMember            = "member_inactive"
	VirtualKeyDenyNotProjectMember  = "not_project_member"
	VirtualKeyDenyInstance          = "instance_unavailable"
	VirtualKeyDenyMalformedOrAbsent = "unknown_key"
)

var (
	ErrVirtualKeyTTL      = errors.New("ttl_days must be within the tenant's maximum")
	ErrVirtualKeyName     = errors.New("name must be at most 100 characters without control characters")
	ErrVirtualKeyPatterns = fmt.Errorf("model_patterns must be at most %d valid patterns of 1-128 characters", maxVirtualKeyRestrictions)
	ErrVirtualKeyGroups   = fmt.Errorf("route_group_ids must be at most %d route group IDs", maxVirtualKeyRestrictions)
	ErrVirtualKeyMaxTTL   = fmt.Errorf("model_virtual_key_max_ttl_days must be between 1 and %d", VirtualKeyTTLLimitDays)
)

func VirtualKeyTTLDays(requested *int, policyMax int) (int, error) {
	if policyMax < 1 || policyMax > VirtualKeyTTLLimitDays {
		policyMax = VirtualKeyDefaultMaxTTLDays
	}
	if requested == nil {
		return min(VirtualKeyDefaultTTLDays, policyMax), nil
	}
	if *requested < 1 || *requested > policyMax {
		return 0, ErrVirtualKeyTTL
	}
	return *requested, nil
}

func NormalizeVirtualKeyName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if len([]rune(name)) > 100 || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", ErrVirtualKeyName
	}
	return name, nil
}

func NormalizeModelPatterns(patterns []string) ([]string, error) {
	out := []string{}
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" || len(p) > 128 || strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, ErrVirtualKeyPatterns
		}
		if _, err := path.Match(p, ""); err != nil {
			return nil, ErrVirtualKeyPatterns
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) > maxVirtualKeyRestrictions {
		return nil, ErrVirtualKeyPatterns
	}
	return out, nil
}

// 仅去重校验格式，路由组是否属本租户须由 service 层校验。
func NormalizeRouteGroupIDs(ids []string) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || len(id) > 64 {
			return nil, ErrVirtualKeyGroups
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) > maxVirtualKeyRestrictions {
		return nil, ErrVirtualKeyGroups
	}
	return out, nil
}

func VirtualKeyAllowsModel(patterns []string, model string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, p := range patterns {
		if ok, err := path.Match(p, model); err == nil && ok {
			return true
		}
	}
	return false
}

func VirtualKeyAllowsRouteGroup(groups []string, routeGroupID string) bool {
	return len(groups) == 0 || slices.Contains(groups, routeGroupID)
}

func VirtualKeyStatusAt(expiresAt time.Time, revoked bool, now time.Time) string {
	switch {
	case revoked:
		return VirtualKeyRevoked
	case !now.Before(expiresAt):
		return VirtualKeyExpired
	default:
		return VirtualKeyActive
	}
}

type VirtualKeyAuthState struct {
	SecretMatches     bool
	Revoked           bool
	ExpiresAt         time.Time
	PolicyEnabled     bool
	TenantStatus      string
	ProjectStatus     string
	UserStatus        string
	MembershipStatus  string
	InProject         bool
	InstanceID        string
	InstanceFound     bool
	InstanceState     string
	InstanceOwnerID   string
	InstanceProjectID string
	UserID            string
	ProjectID         string
}

// 必须先校验 secret，防止凭错误 secret 探测 Key 其他状态（返回原因仅记事件与日志）。
func (s VirtualKeyAuthState) DenyReason(now time.Time) string {
	switch {
	case !s.SecretMatches:
		return VirtualKeyDenySecret
	case s.Revoked:
		return VirtualKeyDenyRevoked
	case !now.Before(s.ExpiresAt):
		return VirtualKeyDenyExpired
	case !s.PolicyEnabled:
		return VirtualKeyDenyPolicy
	case s.TenantStatus != "active":
		return VirtualKeyDenyTenant
	case s.ProjectStatus != ProjectActive:
		return VirtualKeyDenyProject
	case s.UserStatus != "active" || s.MembershipStatus != "active":
		return VirtualKeyDenyMember
	case !s.InProject:
		return VirtualKeyDenyNotProjectMember
	case s.InstanceID != "" && !s.instanceUsable():
		return VirtualKeyDenyInstance
	}
	return ""
}

// 刻意不要求实例处于运行态（调用方在实例之外），仅核对归属且未删除。
func (s VirtualKeyAuthState) instanceUsable() bool {
	if !s.InstanceFound || s.InstanceOwnerID != s.UserID || s.InstanceProjectID != s.ProjectID {
		return false
	}
	switch InstanceState(s.InstanceState) {
	case StateDeletePending, StateDeleting, StatePurged:
		return false
	}
	return true
}
