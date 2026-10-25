package domain

import (
	"errors"
	"net/url"
	"strings"
)

// RoleMapping 把身份提供方的组映射到租户角色（需求文档 §6.2"组声明映射到角色"）。
type RoleMapping struct {
	Group string `json:"group"`
	Role  string `json:"role"`
}

// SSO 规则错误。
var (
	// ErrInvalidIssuer 表示 OIDC 颁发者地址不合法，HTTP 仅允许 localhost。
	ErrInvalidIssuer = errors.New("issuer must be an absolute https URL (http is allowed only for localhost)")
	// ErrNoRoleMatched 表示 SSO 组未匹配角色且没有配置默认角色。
	ErrNoRoleMatched = errors.New("no role mapping matched and no default role is configured")
	// ErrInvalidMappings 表示 SSO 角色映射缺少组名或包含无效角色。
	ErrInvalidMappings = errors.New("role mappings must have a non-empty group and a valid role")
)

// ValidateIssuer 校验 Issuer：必须是 https，本机地址允许 http（本地开发与测试 IdP）。
func ValidateIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return ErrInvalidIssuer
	}
	host := u.Hostname()
	if u.Scheme == "https" || (u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")) {
		return nil
	}
	return ErrInvalidIssuer
}

// ValidateRoleMappings 校验映射表（最多 50 条）。
func ValidateRoleMappings(ms []RoleMapping) error {
	if len(ms) > 50 {
		return ErrInvalidMappings
	}
	for _, m := range ms {
		if strings.TrimSpace(m.Group) == "" || ValidateTenantRole(m.Role) != nil {
			return ErrInvalidMappings
		}
	}
	return nil
}

// MapRole 按顺序取第一条与用户所在组匹配的映射；都不匹配时使用 defaultRole，为空则拒绝。
func MapRole(groups []string, mappings []RoleMapping, defaultRole string) (string, error) {
	in := make(map[string]bool, len(groups))
	for _, g := range groups {
		in[g] = true
	}
	for _, m := range mappings {
		if in[m.Group] {
			return m.Role, nil
		}
	}
	if defaultRole != "" {
		return defaultRole, nil
	}
	return "", ErrNoRoleMatched
}

// GroupsFromClaim 从 ID Token 声明中取出组列表，兼容字符串数组与单个字符串。
func GroupsFromClaim(v any) []string {
	switch g := v.(type) {
	case []any:
		out := make([]string, 0, len(g))
		for _, x := range g {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return g
	case string:
		return []string{g}
	}
	return nil
}

// SafeReturnTo 只接受站内相对路径（以单个 / 开头），防止登录完成后跳转到外部站点（开放重定向）。
func SafeReturnTo(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || len(p) > 1024 ||
		strings.IndexFunc(p, func(r rune) bool { return r <= 0x1f || r == 0x7f || r == '\\' }) >= 0 {
		return "/"
	}
	return p
}
