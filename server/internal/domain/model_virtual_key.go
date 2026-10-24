package domain

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// 模型网关虚拟 Key（P1，plan-model-gateway-plugins.md §5.3、§11 第 9 项）的规则：有效期、名称、模型名模式与路由组限制、
// 状态，以及网关鉴权第二段的拒绝原因。令牌的格式与哈希比较在 auth 包。
const (
	// VirtualKeyDefaultTTLDays 是签发与轮换时未指定有效期的默认天数（不超过租户策略的上限）。
	VirtualKeyDefaultTTLDays = 30
	// VirtualKeyDefaultMaxTTLDays 是租户策略 model_virtual_key_max_ttl_days 的默认值。
	VirtualKeyDefaultMaxTTLDays = 90
	// VirtualKeyTTLLimitDays 是策略上限可以设置的最大值（与个人 API Token 相同）。
	VirtualKeyTTLLimitDays = 365
	// MaxVirtualKeysPerMember 是成员在一个租户内同时有效（未吊销、未过期）的 Key 数上限的默认值（租户策略
	// model_virtual_key_member_limit，D-084 第 151 项）。
	MaxVirtualKeysPerMember = 20
	// maxVirtualKeyRestrictions 是模型名模式与路由组限制各自的条数上限。
	maxVirtualKeyRestrictions = 20
)

// 虚拟 Key 的状态（由吊销与过期时间计算，不单独存储）。
const (
	VirtualKeyActive  = "active"
	VirtualKeyExpired = "expired"
	VirtualKeyRevoked = "revoked"
)

// 吊销原因（model_virtual_keys.revoked_reason）。
const (
	VirtualKeyRevokedByOwner        = "owner"
	VirtualKeyRevokedByTenantAdmin  = "tenant_admin"
	VirtualKeyRevokedProjectRemoval = "project_member_removed"
	VirtualKeyRevokedMemberDisabled = "member_disabled"
	VirtualKeyRevokedProjectArchive = "project_archived"
	// VirtualKeyRevokedScopeReduced 是服务账号的 scope 被收窄（失去任一 scope）时吊销其 Key。
	VirtualKeyRevokedScopeReduced = "scope_reduced"
)

// 网关鉴权第二段的拒绝原因（写入 model_virtual_key_events.reason 与日志；对调用方一律是同一个认证失败）。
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

// 虚拟 Key 规则的错误。
var (
	ErrVirtualKeyTTL      = errors.New("ttl_days must be within the tenant's maximum")
	ErrVirtualKeyName     = errors.New("name must be at most 100 characters without control characters")
	ErrVirtualKeyPatterns = fmt.Errorf("model_patterns must be at most %d valid patterns of 1-128 characters", maxVirtualKeyRestrictions)
	ErrVirtualKeyGroups   = fmt.Errorf("route_group_ids must be at most %d route group IDs", maxVirtualKeyRestrictions)
	ErrVirtualKeyMaxTTL   = fmt.Errorf("model_virtual_key_max_ttl_days must be between 1 and %d", VirtualKeyTTLLimitDays)
)

// VirtualKeyTTLDays 返回签发或轮换使用的有效期天数：未指定时为默认 30 天与策略上限中的较小者；指定时必须在 1 到策略上限之间。
// 有效期是必填的语义（不存在永不过期的 Key）。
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

// NormalizeVirtualKeyName 去掉首尾空白并校验长度与字符。
func NormalizeVirtualKeyName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if len([]rune(name)) > 100 || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", ErrVirtualKeyName
	}
	return name, nil
}

// NormalizeModelPatterns 校验并去重模型名模式（path.Match 语法，例如 `claude-*`）；空列表表示不限制。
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

// NormalizeRouteGroupIDs 去重路由组限制；空列表表示不限制。是否属于本租户由 service 校验。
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

// VirtualKeyAllowsModel 报告 Key 的模型名模式是否允许请求的模型 slug（没有模式时允许全部）。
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

// VirtualKeyAllowsRouteGroup 报告 Key 的路由组限制是否允许解析出的路由组（没有限制时允许全部）。
func VirtualKeyAllowsRouteGroup(groups []string, routeGroupID string) bool {
	return len(groups) == 0 || slices.Contains(groups, routeGroupID)
}

// VirtualKeyStatusAt 返回 Key 在 now 时的状态：吊销优先于过期。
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

// VirtualKeyAuthState 是网关鉴权第二段在租户作用域内重读到的状态（plan §5.3）：Key 本身、租户策略、租户 / 项目 / 成员状态
// 与可选的绑定实例。secret 比较在调用方完成（SecretMatches）。
type VirtualKeyAuthState struct {
	SecretMatches    bool
	Revoked          bool
	ExpiresAt        time.Time
	PolicyEnabled    bool
	TenantStatus     string
	ProjectStatus    string
	UserStatus       string
	MembershipStatus string
	InProject        bool
	// InstanceID 为空表示没有绑定实例；否则 InstanceFound 等字段是该实例的当前状态。
	InstanceID        string
	InstanceFound     bool
	InstanceState     string
	InstanceOwnerID   string
	InstanceProjectID string
	UserID            string
	ProjectID         string
}

// DenyReason 返回拒绝原因；全部通过时为空字符串。secret 先比较：错误的 secret 不能借此探测 Key 的其他状态（对调用方都是
// 同一个认证失败，原因只进入事件与日志）。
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

// instanceUsable 报告绑定的实例是否仍存在、属于 Key 的成员与项目且不在删除流程中（不要求实例在运行：调用方在实例之外）。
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
