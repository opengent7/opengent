package domain

import (
	"errors"
	"net/url"
	"strings"
)

type RoleMapping struct {
	Group string `json:"group"`
	Role  string `json:"role"`
}

var (
	ErrInvalidIssuer   = errors.New("issuer must be an absolute https URL (http is allowed only for localhost)")
	ErrNoRoleMatched   = errors.New("no role mapping matched and no default role is configured")
	ErrInvalidMappings = errors.New("role mappings must have a non-empty group and a valid role")
)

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

// 仅接受单斜杠站内相对路径，防登录开放重定向。
func SafeReturnTo(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || len(p) > 1024 ||
		strings.IndexFunc(p, func(r rune) bool { return r <= 0x1f || r == 0x7f || r == '\\' }) >= 0 {
		return "/"
	}
	return p
}
