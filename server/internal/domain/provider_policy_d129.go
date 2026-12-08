package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// EnvPersonalLoginDrivers 由 og-init 注入并受平台保留（禁止成员密钥与 settings.json 覆盖），
	// 保存本实例经平台与租户 D-129 双层开关同时放行的个人订阅登录驱动白名单（逗号分隔）。
	EnvPersonalLoginDrivers = "OPENGENT_PERSONAL_LOGIN_DRIVERS"

	ProviderRequestModeGateway       = "gateway"
	ProviderRequestModePersonalLogin = "personal_login"

	ProviderRequestStatusPending  = "pending"
	ProviderRequestStatusApproved = "approved"
	ProviderRequestStatusRejected = "rejected"

	MaxProviderRequestReasonLength = 1000
)

var (
	ErrInvalidPersonalLoginDriver    = errors.New("driver does not support personal subscription login")
	ErrPersonalLoginPlatformDisabled = errors.New("platform personal provider login master switch is disabled")
	ErrPersonalLoginDriverNotAllowed = errors.New("driver is not in the platform personal login allowlist")
	ErrInvalidProviderRequestMode    = errors.New("requested_mode must be gateway or personal_login")
	ErrInvalidProviderRequestReason  = errors.New("reason is required and must be at most 1000 characters")
	ErrInvalidProviderRequestStatus  = errors.New("status must be pending, approved, or rejected")
	ErrMemberProviderRequestsOff     = errors.New("member provider requests are disabled by tenant policy")
)

// PlatformProviderPolicy 平台级 D-129 个人订阅登录总闸门（存 platform_settings.provider_policy JSONB）。
// 下限覆盖：当 AllowPersonalProviderLogin 为 false 时，所有租户均视为关闭。
type PlatformProviderPolicy struct {
	AllowPersonalProviderLogin  bool     `json:"allow_personal_provider_login"`
	AllowedPersonalLoginDrivers []string `json:"allowed_personal_login_drivers"`
}

func DefaultPlatformProviderPolicy() PlatformProviderPolicy {
	return PlatformProviderPolicy{
		AllowPersonalProviderLogin:  false,
		AllowedPersonalLoginDrivers: []string{},
	}
}

func ParsePlatformProviderPolicy(raw []byte) (PlatformProviderPolicy, error) {
	p := DefaultPlatformProviderPolicy()
	if len(raw) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("parse platform provider policy: %w", err)
	}
	p.AllowedPersonalLoginDrivers = CanonicalPersonalLoginDriversLenient(p.AllowedPersonalLoginDrivers)
	return p, nil
}

func (p PlatformProviderPolicy) NormalizeAndValidate() (PlatformProviderPolicy, error) {
	drivers, err := ValidatePersonalLoginDrivers(p.AllowedPersonalLoginDrivers)
	if err != nil {
		return p, err
	}
	p.AllowedPersonalLoginDrivers = drivers
	return p, nil
}

func (p PlatformProviderPolicy) JSON() []byte {
	if p.AllowedPersonalLoginDrivers == nil {
		p.AllowedPersonalLoginDrivers = []string{}
	}
	raw, _ := json.Marshal(p)
	return raw
}

// ProviderPolicySwitches 租户级 D-129 与自助申请开关（嵌入 tenants.security_policy）。
type ProviderPolicySwitches struct {
	AllowPersonalProviderLogin  bool     `json:"allow_personal_provider_login"`
	PersonalLoginDrivers        []string `json:"personal_login_drivers,omitempty"`
	AllowMemberProviderRequests bool     `json:"allow_member_provider_requests"`
}

func DefaultProviderPolicySwitches() ProviderPolicySwitches {
	return ProviderPolicySwitches{
		AllowPersonalProviderLogin:  false,
		PersonalLoginDrivers:        []string{},
		AllowMemberProviderRequests: true,
	}
}

func (s ProviderPolicySwitches) lenient() ProviderPolicySwitches {
	s.PersonalLoginDrivers = CanonicalPersonalLoginDriversLenient(s.PersonalLoginDrivers)
	return s
}

func (s ProviderPolicySwitches) Validate() error {
	_, err := ValidatePersonalLoginDrivers(s.PersonalLoginDrivers)
	return err
}

// ValidatePersonalLoginDrivers 校验并去重返回按官方目录排序的个人订阅登录驱动列表；
// 拒绝未知驱动与不支持个人登录的驱动（例如 acpRegistry）。
func ValidatePersonalLoginDrivers(drivers []string) ([]string, error) {
	seen := make(map[string]bool, len(drivers))
	for _, raw := range drivers {
		d := strings.TrimSpace(raw)
		if d == "" {
			return nil, fmt.Errorf("%w: %q", ErrUnknownProviderDriver, raw)
		}
		def, ok := LookupProviderDefinition(d)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownProviderDriver, d)
		}
		if !def.SupportsPersonalLogin {
			return nil, fmt.Errorf("%w: %q", ErrInvalidPersonalLoginDriver, d)
		}
		seen[def.Driver] = true
	}
	out := make([]string, 0, len(seen))
	for _, def := range providerCatalog {
		if seen[def.Driver] {
			out = append(out, def.Driver)
		}
	}
	return out, nil
}

// CanonicalPersonalLoginDriversLenient 宽松规范化驱动列表（丢弃未知驱动与不支持个人登录的 acpRegistry），
// 供 Runtime 侧（og-init / runtime-agent）向前兼容未来控制面新增驱动，同时保证不放行非法项（D-131 H2）。
func CanonicalPersonalLoginDriversLenient(drivers []string) []string {
	seen := make(map[string]bool, len(drivers))
	for _, raw := range drivers {
		d := strings.TrimSpace(raw)
		def, ok := LookupProviderDefinition(d)
		if ok && def.SupportsPersonalLogin && def.Driver != ProviderDriverACPRegistry {
			seen[def.Driver] = true
		}
	}
	out := make([]string, 0, len(seen))
	for _, def := range providerCatalog {
		if seen[def.Driver] {
			out = append(out, def.Driver)
		}
	}
	return out
}

// PersonalLoginDriversShrank 判断新白名单相比旧白名单是否移除了至少一个曾放行的驱动（安全收紧判定，D-131 B1）。
func PersonalLoginDriversShrank(prev, next []string) bool {
	nextSet := make(map[string]bool, len(next))
	for _, d := range CanonicalPersonalLoginDriversLenient(next) {
		nextSet[d] = true
	}
	for _, d := range CanonicalPersonalLoginDriversLenient(prev) {
		if !nextSet[d] {
			return true
		}
	}
	return false
}

// EffectivePersonalLoginDrivers 按 D-129 下限覆盖语义计算租户实际生效的个人订阅登录驱动白名单。
func EffectivePersonalLoginDrivers(platform PlatformProviderPolicy, tenant ProviderPolicySwitches) []string {
	if !platform.AllowPersonalProviderLogin || !tenant.AllowPersonalProviderLogin {
		return nil
	}
	platSet := make(map[string]bool, len(platform.AllowedPersonalLoginDrivers))
	for _, d := range platform.AllowedPersonalLoginDrivers {
		if def, ok := LookupProviderDefinition(d); ok && def.SupportsPersonalLogin {
			platSet[def.Driver] = true
		}
	}
	tenSet := make(map[string]bool, len(tenant.PersonalLoginDrivers))
	for _, d := range tenant.PersonalLoginDrivers {
		if platSet[d] {
			tenSet[d] = true
		}
	}
	if len(tenSet) == 0 {
		return nil
	}
	out := make([]string, 0, len(tenSet))
	for _, def := range providerCatalog {
		if tenSet[def.Driver] {
			out = append(out, def.Driver)
		}
	}
	return out
}

// ValidateTenantPersonalLoginAgainstPlatform 校验租户拟启用的个人订阅开关与驱动子集是否符合平台总闸门。
func ValidateTenantPersonalLoginAgainstPlatform(platform PlatformProviderPolicy, tenant ProviderPolicySwitches) error {
	drivers, err := ValidatePersonalLoginDrivers(tenant.PersonalLoginDrivers)
	if err != nil {
		return err
	}
	if !tenant.AllowPersonalProviderLogin && len(drivers) == 0 {
		return nil
	}
	if !platform.AllowPersonalProviderLogin {
		return ErrPersonalLoginPlatformDisabled
	}
	for _, d := range drivers {
		if !slices.Contains(platform.AllowedPersonalLoginDrivers, d) {
			return fmt.Errorf("%w: %q", ErrPersonalLoginDriverNotAllowed, d)
		}
	}
	return nil
}

// FormatPersonalLoginDriversEnv 将白名单驱动格式化为 OPENGENT_PERSONAL_LOGIN_DRIVERS 环境变量值。
func FormatPersonalLoginDriversEnv(drivers []string) string {
	norm := CanonicalPersonalLoginDriversLenient(drivers)
	return strings.Join(norm, ",")
}

// ParsePersonalLoginDriversEnv 解析 OPENGENT_PERSONAL_LOGIN_DRIVERS 环境变量，忽略非法项。
func ParsePersonalLoginDriversEnv(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return CanonicalPersonalLoginDriversLenient(strings.Split(raw, ","))
}

// ValidateProviderRequestMode 校验 Provider 启用申请模式。
func ValidateProviderRequestMode(mode string) (string, error) {
	m := strings.TrimSpace(mode)
	switch m {
	case ProviderRequestModeGateway, ProviderRequestModePersonalLogin:
		return m, nil
	default:
		return "", ErrInvalidProviderRequestMode
	}
}

// ValidateProviderRequestStatus 校验 Provider 启用申请状态过滤值。
func ValidateProviderRequestStatus(status string) (string, error) {
	s := strings.TrimSpace(status)
	switch s {
	case "", ProviderRequestStatusPending, ProviderRequestStatusApproved, ProviderRequestStatusRejected:
		return s, nil
	default:
		return "", ErrInvalidProviderRequestStatus
	}
}

// ValidateProviderRequestReason 校验申请或拒绝理由。
func ValidateProviderRequestReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if r == "" || utf8.RuneCountInString(r) > MaxProviderRequestReasonLength {
		return "", ErrInvalidProviderRequestReason
	}
	return r, nil
}

// providerPersonalLoginEgressDomains 内置各支持个人订阅登录的驱动所需官方认证与 API 域名预设（HTTPS 443）。
var providerPersonalLoginEgressDomains = map[string][]string{
	ProviderDriverClaudeAgent: {
		"api.anthropic.com",
		"claude.ai",
		"console.anthropic.com",
	},
	ProviderDriverCodex: {
		"api.openai.com",
		"auth.openai.com",
		"chatgpt.com",
	},
	ProviderDriverOpenCode: {
		"api.anthropic.com",
		"api.openai.com",
		"opencode.ai",
	},
	ProviderDriverPi: {
		"api.anthropic.com",
		"api.openai.com",
	},
	ProviderDriverAntigravity: {
		"oauth2.googleapis.com",
		"accounts.google.com",
		"generativelanguage.googleapis.com",
		"cloudcode-pa.googleapis.com",
	},
	ProviderDriverCursor: {
		"api2.cursor.sh",
		"cursor.com",
		"authenticator.cursor.sh",
	},
	ProviderDriverKiro: {
		"prod.us-east-1.auth.desktop.kiro.dev",
		"oidc.us-east-1.amazonaws.com",
		"codewhisperer.us-east-1.amazonaws.com",
	},
}

// ProviderPersonalLoginEgressDomains 返回指定驱动的官方个人订阅认证/API 域名预设列表副本。
func ProviderPersonalLoginEgressDomains(driver string) []string {
	domains := providerPersonalLoginEgressDomains[strings.TrimSpace(driver)]
	if len(domains) == 0 {
		return nil
	}
	return slices.Clone(domains)
}

// ProviderPersonalLoginEgressRules 返回指定驱动的规范化出站放行规则列表（HTTPS 443）。
func ProviderPersonalLoginEgressRules(driver string) []EgressRule {
	domains := ProviderPersonalLoginEgressDomains(driver)
	if len(domains) == 0 {
		return nil
	}
	rules := make([]EgressRule, 0, len(domains))
	for _, d := range domains {
		r, err := (EgressRule{
			Domain: d,
			Ports:  []int32{443},
			Action: "allow",
		}).Normalize()
		if err == nil {
			rules = append(rules, r)
		}
	}
	return rules
}
