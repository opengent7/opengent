package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	ProviderPluginStatusInstalled = "installed"
	ProviderPluginStatusReady     = "ready"
	ProviderPluginStatusDisabled  = "disabled"
	ProviderPluginStatusError     = "error"
)

const (
	// MagpiePluginSentinelBaseURL 是插件自主路由时的逻辑占位地址（上游请求由插件 loader().fetch 改写并经宿主 SSRF 校验发往真实目标）。
	MagpiePluginSentinelBaseURL = "https://magpie-plugin.opengent.invalid"
)

var (
	ErrInvalidProviderPlugin = errors.New("invalid magpie provider plugin")

	npmSpecRE      = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*(@[A-Za-z0-9._^~+-]+)?$`)
	npmScopeWildRE = regexp.MustCompile(`^@[a-z0-9][a-z0-9._-]*/\*$`)
	ghSpecRE       = regexp.MustCompile(`^github:[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(#[A-Za-z0-9._/-]+)?$`)
	ghOwnerWildRE  = regexp.MustCompile(`^github:[A-Za-z0-9_.-]+/\*$`)
	optKeyRE       = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)
)

const MaxProviderPluginAllowedSpecs = 128

// unapprovedSubscriptionPluginBases 列出尚未完成逐供应商产品/条款授权的社区订阅认证插件（D-095 / D-099 / D-142）。
// 这些包不会被通配符（* / @scope/*）意外放行，也不在默认离线目录推荐；仅当平台管理员在白名单中显式逐项列出具体包名时才允许。
var unapprovedSubscriptionPluginBases = map[string]struct{}{
	"@magpie-community/opencode-copilot-auth": {},
	"@magpie-community/opencode-cursor-auth":  {},
	"@magpie-community/opencode-kiro-auth":    {},
	"@magpie-community/opencode-qoder-auth":   {},
	"@magpie-community/opencode-trae-auth":    {},
	"@magpie-community/opencode-factory-auth": {},
}

// IsUnapprovedSubscriptionPluginSpec 判断插件 spec 是否属于未经官方逐供应商授权的社区订阅认证插件。
func IsUnapprovedSubscriptionPluginSpec(spec string) bool {
	s, err := ValidateMagpiePluginSpec(spec)
	if err != nil {
		return false
	}
	_, ok := unapprovedSubscriptionPluginBases[strings.ToLower(MagpiePluginSpecBase(s))]
	return ok
}

// MagpiePluginSpecBase 去除版本号或 git ref 后缀，返回用于白名单匹配的规范基础包名（如 @scope/pkg、pkg 或 github:owner/repo）。
func MagpiePluginSpecBase(spec string) string {
	s := strings.TrimSpace(spec)
	if strings.HasPrefix(s, "github:") {
		if idx := strings.IndexByte(s, '#'); idx > 0 {
			s = s[:idx]
		}
		return strings.ToLower(s)
	}
	if strings.HasPrefix(s, "@") {
		if slash := strings.IndexByte(s, '/'); slash > 0 {
			if at := strings.IndexByte(s[slash+1:], '@'); at > 0 {
				return s[:slash+1+at]
			}
		}
		return s
	}
	if at := strings.IndexByte(s, '@'); at > 0 {
		return s[:at]
	}
	return s
}

func magpiePluginSpecHasPin(spec string) bool {
	s := strings.TrimSpace(spec)
	if strings.HasPrefix(s, "github:") {
		return strings.ContainsRune(s, '#')
	}
	if strings.HasPrefix(s, "@") {
		if slash := strings.IndexByte(s, '/'); slash > 0 {
			return strings.ContainsRune(s[slash+1:], '@')
		}
		return false
	}
	return strings.ContainsRune(s, '@')
}

// NormalizeProviderPluginAllowedSpecs 校验并去重平台级 Magpie 插件 spec 白名单。
// 支持精确 spec/包名（@scope/pkg、@scope/pkg@1.2.3、pkg、github:owner/repo[#ref]）、作用域通配（@scope/*、github:owner/*）或显式 "*"。
// 安全规则：对于 github: 白名单条目，若未在白名单中显式固定 #ref，仅允许安装默认分支（拒绝租户注入 #<fork-sha> 绕过审计）。
func NormalizeProviderPluginAllowedSpecs(in []string) ([]string, error) {
	if len(in) == 0 {
		return []string{}, nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if len(out) >= MaxProviderPluginAllowedSpecs {
			return nil, fmt.Errorf("%w: at most %d allowed plugin specs are supported", ErrInvalidProviderPlugin, MaxProviderPluginAllowedSpecs)
		}
		if s != "*" && !npmScopeWildRE.MatchString(s) && !ghOwnerWildRE.MatchString(s) {
			valid, err := ValidateMagpiePluginSpec(s)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid allowlist entry %q", ErrInvalidProviderPlugin, s)
			}
			s = valid
		}
		key := s
		if strings.HasPrefix(strings.ToLower(s), "github:") {
			key = strings.ToLower(s)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out, nil
}

// MagpiePluginSpecAllowed 判断指定插件 spec 是否命中平台白名单；白名单为空时严格默认拒绝（fail-closed）。
// 未经逐供应商授权的社区订阅认证插件不受通配符（* / @scope/* / github:owner/*）放行，必须由管理员在白名单中显式逐项指定。
func MagpiePluginSpecAllowed(spec string, allowlist []string) bool {
	s, err := ValidateMagpiePluginSpec(spec)
	if err != nil || len(allowlist) == 0 {
		return false
	}
	base := MagpiePluginSpecBase(s)
	requireExplicit := IsUnapprovedSubscriptionPluginSpec(s)
	lowerSpec := s
	if strings.HasPrefix(strings.ToLower(s), "github:") {
		lowerSpec = strings.ToLower(s)
	}
	for _, raw := range allowlist {
		pat := strings.TrimSpace(raw)
		if pat == "" {
			continue
		}
		if pat == "*" {
			if requireExplicit {
				continue
			}
			return true
		}
		if npmScopeWildRE.MatchString(pat) {
			if requireExplicit {
				continue
			}
			prefix := strings.TrimSuffix(pat, "*") // "@scope/"
			if strings.HasPrefix(base, prefix) {
				return true
			}
			continue
		}
		if ghOwnerWildRE.MatchString(pat) {
			if requireExplicit {
				continue
			}
			// Disallow tenant-supplied #ref (e.g. fork commits) under wildcard github:owner/* entries.
			if magpiePluginSpecHasPin(s) {
				continue
			}
			prefix := strings.ToLower(strings.TrimSuffix(pat, "*")) // "github:owner/"
			if strings.HasPrefix(base, prefix) {
				return true
			}
			continue
		}
		if magpiePluginSpecHasPin(pat) {
			pNorm := pat
			if strings.HasPrefix(strings.ToLower(pat), "github:") {
				pNorm = strings.ToLower(pat)
			}
			if lowerSpec == pNorm {
				return true
			}
			continue
		}
		// Unpinned github:owner/repo allowlist entries only permit default branch (reject tenant #ref / fork SHA injection).
		if strings.HasPrefix(base, "github:") && magpiePluginSpecHasPin(s) {
			continue
		}
		if base == MagpiePluginSpecBase(pat) {
			return true
		}
	}
	return false
}

// ValidateMagpiePluginSpec 校验 Magpie / OpenCode v1 供应商插件安装标识（仅允许 npm 包或 github:owner/repo[#ref]，拒绝路径穿越与命令注入字符）。
func ValidateMagpiePluginSpec(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 200 {
		return "", fmt.Errorf("%w: spec must be 1-200 characters", ErrInvalidProviderPlugin)
	}
	if strings.Contains(s, "..") || strings.ContainsAny(s, " \t\r\n;|&$`<>\\") {
		return "", fmt.Errorf("%w: spec contains forbidden characters", ErrInvalidProviderPlugin)
	}
	if strings.HasPrefix(s, "github:") {
		if !ghSpecRE.MatchString(s) {
			return "", fmt.Errorf("%w: github spec must match github:owner/repo[#ref]", ErrInvalidProviderPlugin)
		}
		return s, nil
	}
	if !npmSpecRE.MatchString(s) {
		return "", fmt.Errorf("%w: spec must be a valid npm package name or github:owner/repo", ErrInvalidProviderPlugin)
	}
	return s, nil
}

// ValidateMagpiePluginOptions 校验租户提交的插件开关值（key 须满足 [a-z0-9_-]{1,40}，上限 32 项）。
func ValidateMagpiePluginOptions(in map[string]bool) (map[string]bool, error) {
	if len(in) == 0 {
		return map[string]bool{}, nil
	}
	if len(in) > 32 {
		return nil, fmt.Errorf("%w: at most 32 plugin options allowed", ErrInvalidProviderPlugin)
	}
	out := make(map[string]bool, len(in))
	for k, v := range in {
		k = strings.TrimSpace(k)
		if !optKeyRE.MatchString(k) {
			return nil, fmt.Errorf("%w: invalid option key %q", ErrInvalidProviderPlugin, k)
		}
		out[k] = v
	}
	return out, nil
}

// InferProtocolFromPluginNPM 根据 OpenCode / AI SDK npm 包名推断上游 wire 协议。
func InferProtocolFromPluginNPM(npm string) string {
	s := strings.ToLower(strings.TrimSpace(npm))
	switch {
	case strings.Contains(s, "anthropic"):
		return GatewayProtocolAnthropic
	case strings.Contains(s, "google"):
		return GatewayProtocolGemini
	case s == "@ai-sdk/openai":
		return GatewayProtocolResponses
	default:
		return GatewayProtocolChat
	}
}

type PluginAuthPrompt struct {
	Type        string   `json:"type"`
	Key         string   `json:"key"`
	Message     string   `json:"message"`
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []string `json:"options,omitempty"`
}

type PluginAuthMethod struct {
	Type        string             `json:"type"`
	Label       string             `json:"label"`
	Labels      map[string]string  `json:"labels,omitempty"`
	Placeholder string             `json:"placeholder,omitempty"`
	Keyless     bool               `json:"keyless,omitempty"`
	KeyAsked    bool               `json:"key_asked,omitempty"`
	Prompts     []PluginAuthPrompt `json:"prompts,omitempty"`
}

type PluginOptionSchema struct {
	Key           string            `json:"key"`
	Label         string            `json:"label"`
	Description   string            `json:"description,omitempty"`
	Default       bool              `json:"default,omitempty"`
	Confirm       string            `json:"confirm,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
	Descriptions  map[string]string `json:"descriptions,omitempty"`
	Confirms      map[string]string `json:"confirms,omitempty"`
	FiltersModels bool              `json:"filters_models,omitempty"`
	Placement     string            `json:"placement,omitempty"`
}

type PluginDiscoveredModel struct {
	ID        string   `json:"id"`
	Name      string   `json:"name,omitempty"`
	NPM       string   `json:"npm,omitempty"`
	URL       string   `json:"url,omitempty"`
	APIID     string   `json:"api_id,omitempty"`
	Context   int64    `json:"context,omitempty"`
	Input     int64    `json:"input,omitempty"`
	Output    int64    `json:"output,omitempty"`
	Reasoning bool     `json:"reasoning,omitempty"`
	Image     bool     `json:"image,omitempty"`
	Free      bool     `json:"free,omitempty"`
	Variants  []string `json:"variants,omitempty"`
	Protocols []string `json:"protocols,omitempty"`
}

type PluginCapabilities struct {
	Usage          bool `json:"usage,omitempty"`
	Checkin        bool `json:"checkin,omitempty"`
	Renews         bool `json:"renews,omitempty"`
	Rotating       bool `json:"rotating,omitempty"`
	Searches       bool `json:"searches,omitempty"`
	Passthrough    bool `json:"passthrough,omitempty"`
	MaxConcurrency int  `json:"max_concurrency,omitempty"`
	MaxAccounts    int  `json:"max_accounts,omitempty"`
}

type MagpieProviderPlugin struct {
	ID                  string                  `json:"id"`
	TenantID            string                  `json:"tenant_id"`
	Spec                string                  `json:"spec"`
	PackageName         string                  `json:"package_name"`
	ResolvedVersion     string                  `json:"resolved_version"`
	PackageDigest       string                  `json:"package_digest"`
	ProviderID          string                  `json:"provider_id"`
	DisplayName         string                  `json:"display_name"`
	Website             string                  `json:"website"`
	DefaultNPM          string                  `json:"default_npm"`
	DefaultAPIURL       string                  `json:"default_api_url"`
	Status              string                  `json:"status"`
	LastError           string                  `json:"last_error"`
	AuthMethods         []PluginAuthMethod      `json:"auth_methods"`
	PluginOptionsSchema []PluginOptionSchema    `json:"plugin_options_schema"`
	PluginOptions       map[string]bool         `json:"plugin_options"`
	DiscoveredModels    []PluginDiscoveredModel `json:"discovered_models"`
	Capabilities        PluginCapabilities      `json:"capabilities"`
	InstalledAt         time.Time               `json:"installed_at"`
	SyncedAt            *time.Time              `json:"synced_at,omitempty"`
	UpdatedAt           time.Time               `json:"updated_at"`
}

type MagpiePluginCatalogEntry struct {
	Spec        string `json:"spec"`
	Package     string `json:"package"`
	Repo        string `json:"repo"`
	Name        string `json:"name"`
	Description string `json:"description"`
	ProviderID  string `json:"provider_id,omitempty"`
	Stars       int    `json:"stars,omitempty"`
	Version     string `json:"version,omitempty"`
	Website     string `json:"website,omitempty"`
	Installed   bool   `json:"installed"`
	Allowed     bool   `json:"allowed"`
	PluginID    string `json:"plugin_id,omitempty"`
}

func MustJSONOr(v any, fallback string) []byte {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return []byte(fallback)
	}
	return raw
}
