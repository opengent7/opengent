package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// T3 Code ProviderDriverKind 权威常量，须与 t3code/apps/server/src/policy/managedProviders.ts 的 KNOWN_DRIVERS 1:1 对齐。
const (
	ProviderDriverCodex       = "codex"
	ProviderDriverClaudeAgent = "claudeAgent"
	ProviderDriverAntigravity = "antigravity"
	ProviderDriverCursor      = "cursor"
	ProviderDriverFx          = "fx"
	ProviderDriverKiro        = "kiro"
	ProviderDriverMuse        = "muse"
	ProviderDriverOpenCode    = "opencode"
	ProviderDriverPi          = "pi"
	ProviderDriverACPRegistry = "acpRegistry"
)

const (
	ProviderCategoryGateway     = "gateway"
	ProviderCategoryACP         = "acp"
	ProviderCategoryHybrid      = "hybrid"
	ProviderCategoryAccountOnly = "account_only"
)

const (
	ProviderModeGateway       = "gateway"
	ProviderModePersonalLogin = "personal_login"
	ProviderModeDisabled      = "disabled"
)

type ProviderDefinition struct {
	Driver                string
	DisplayName           string
	Category              string
	AgentKey              string
	SupportedProtocols    []string
	DefaultProtocol       string
	PreinstalledByDefault bool
	DefaultEnabled        bool
	WrapperPath           string
	LockFields            []string
	SupportsPersonalLogin bool
	// GVisorSupported 标记该驱动在强制 gVisor（L2+）的平台资源池上是否兼容（PRD §8.6.2 / §18.1）。
	GVisorSupported bool
}

var (
	ErrUnknownProviderDriver       = errors.New("unknown provider driver")
	ErrProviderACPKeyRequired      = errors.New("acp_key is required when driver is acpRegistry")
	ErrProviderACPKeyNotAllowed    = errors.New("acp_key is only allowed when driver is acpRegistry")
	ErrInvalidProviderACPKey       = errors.New("acp_key must be 1-64 lowercase letters, digits, or '-' starting with a letter or digit")
	ErrUnsupportedProviderProtocol = errors.New("route_protocol_override is not supported by this provider driver")
	ErrProviderGatewayNotSupported = errors.New("this provider driver does not support model gateway mode")
	ErrInvalidProviderDefaultModel = errors.New("default_model must be at most 128 printable characters")
	providerACPKeyPattern          = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	providerCatalog                = []ProviderDefinition{
		{
			Driver:                ProviderDriverClaudeAgent,
			DisplayName:           "Claude Code",
			Category:              ProviderCategoryGateway,
			AgentKey:              "claude-code",
			SupportedProtocols:    []string{GatewayProtocolAnthropic},
			DefaultProtocol:       GatewayProtocolAnthropic,
			PreinstalledByDefault: true,
			DefaultEnabled:        true,
			WrapperPath:           "/opt/opengent/bin/claude",
			LockFields: []string{
				"config.binaryPath",
				"config.launchArgs",
				"config.homePath",
				"environment.ANTHROPIC_BASE_URL",
				"environment.ANTHROPIC_AUTH_TOKEN",
				"environment.ANTHROPIC_API_KEY",
			},
			SupportsPersonalLogin: true,
			GVisorSupported:       true,
		},
		{
			Driver:                ProviderDriverCodex,
			DisplayName:           "Codex",
			Category:              ProviderCategoryGateway,
			AgentKey:              "codex",
			SupportedProtocols:    []string{GatewayProtocolResponses},
			DefaultProtocol:       GatewayProtocolResponses,
			PreinstalledByDefault: true,
			DefaultEnabled:        true,
			WrapperPath:           "/opt/opengent/bin/codex",
			LockFields: []string{
				"config.setupMode",
				"config.binaryPath",
				"config.launchArgs",
				"config.homePath",
				"config.shadowHomePath",
				"environment.OPENAI_API_KEY",
				"environment.OPENAI_BASE_URL",
			},
			SupportsPersonalLogin: true,
			GVisorSupported:       true,
		},
		{
			Driver:                ProviderDriverOpenCode,
			DisplayName:           "OpenCode",
			Category:              ProviderCategoryGateway,
			AgentKey:              "opencode",
			SupportedProtocols:    []string{GatewayProtocolAnthropic, GatewayProtocolChat},
			DefaultProtocol:       GatewayProtocolAnthropic,
			PreinstalledByDefault: true,
			DefaultEnabled:        false,
			WrapperPath:           "/opt/opengent/bin/opencode",
			LockFields: []string{
				"config.serverUrl",
				"config.binaryPath",
				"environment.OPENCODE_CONFIG_CONTENT",
				"environment.OPENGENT_OPENCODE_API_KEY",
			},
			SupportsPersonalLogin: true,
			GVisorSupported:       true,
		},
		{
			Driver:                ProviderDriverPi,
			DisplayName:           "Pi",
			Category:              ProviderCategoryGateway,
			AgentKey:              "pi",
			SupportedProtocols:    []string{GatewayProtocolAnthropic, GatewayProtocolChat},
			DefaultProtocol:       GatewayProtocolAnthropic,
			PreinstalledByDefault: true,
			DefaultEnabled:        false,
			WrapperPath:           "/opt/opengent/bin/pi",
			LockFields: []string{
				"config.binaryPath",
				"config.launchArgs",
				"environment.OPENGENT_PI_API_KEY",
			},
			SupportsPersonalLogin: true,
			GVisorSupported:       true,
		},
		{
			Driver:                ProviderDriverACPRegistry,
			DisplayName:           "ACP Registry",
			Category:              ProviderCategoryACP,
			AgentKey:              "",
			SupportedProtocols:    []string{GatewayProtocolChat, GatewayProtocolAnthropic},
			DefaultProtocol:       GatewayProtocolChat,
			PreinstalledByDefault: false,
			DefaultEnabled:        false,
			WrapperPath:           "",
			LockFields: []string{
				"config.source",
				"config.commandPath",
				"config.commandArgs",
				"config.allowInstall",
				"config.allowRegistryFetch",
			},
			SupportsPersonalLogin: false,
			GVisorSupported:       true,
		},
		{
			Driver:                ProviderDriverAntigravity,
			DisplayName:           "Antigravity",
			Category:              ProviderCategoryHybrid,
			AgentKey:              "antigravity",
			SupportedProtocols:    nil,
			DefaultProtocol:       "",
			PreinstalledByDefault: true,
			DefaultEnabled:        false,
			WrapperPath:           "/opt/opengent/bin/agy",
			LockFields:            []string{"config.binaryPath"},
			SupportsPersonalLogin: true,
		},
		{
			Driver:                ProviderDriverCursor,
			DisplayName:           "Cursor",
			Category:              ProviderCategoryAccountOnly,
			AgentKey:              "",
			SupportedProtocols:    nil,
			DefaultProtocol:       "",
			PreinstalledByDefault: false,
			DefaultEnabled:        false,
			WrapperPath:           "",
			LockFields:            []string{"config.binaryPath"},
			SupportsPersonalLogin: true,
		},
		{
			Driver:                ProviderDriverKiro,
			DisplayName:           "Kiro",
			Category:              ProviderCategoryAccountOnly,
			AgentKey:              "",
			SupportedProtocols:    nil,
			DefaultProtocol:       "",
			PreinstalledByDefault: false,
			DefaultEnabled:        false,
			WrapperPath:           "",
			LockFields:            []string{"config.binaryPath"},
			SupportsPersonalLogin: true,
		},
		{
			Driver:                ProviderDriverFx,
			DisplayName:           "FX",
			Category:              ProviderCategoryAccountOnly,
			AgentKey:              "",
			SupportedProtocols:    nil,
			DefaultProtocol:       "",
			PreinstalledByDefault: false,
			DefaultEnabled:        false,
			WrapperPath:           "",
			LockFields:            []string{"config.binaryPath"},
			SupportsPersonalLogin: true,
		},
		{
			Driver:                ProviderDriverMuse,
			DisplayName:           "Muse",
			Category:              ProviderCategoryAccountOnly,
			AgentKey:              "",
			SupportedProtocols:    nil,
			DefaultProtocol:       "",
			PreinstalledByDefault: false,
			DefaultEnabled:        false,
			WrapperPath:           "",
			LockFields:            []string{"config.binaryPath"},
			SupportsPersonalLogin: true,
		},
	}
)

func cloneProviderDefinition(d ProviderDefinition) ProviderDefinition {
	d.SupportedProtocols = slices.Clone(d.SupportedProtocols)
	d.LockFields = slices.Clone(d.LockFields)
	return d
}

func ProviderCatalog() []ProviderDefinition {
	out := make([]ProviderDefinition, len(providerCatalog))
	for i, d := range providerCatalog {
		out[i] = cloneProviderDefinition(d)
	}
	return out
}

func KnownProviderDrivers() []string {
	out := make([]string, len(providerCatalog))
	for i, d := range providerCatalog {
		out[i] = d.Driver
	}
	return out
}

func LookupProviderDefinition(driver string) (ProviderDefinition, bool) {
	for _, d := range providerCatalog {
		if d.Driver == driver {
			return cloneProviderDefinition(d), true
		}
	}
	return ProviderDefinition{}, false
}

// ProviderSupportsGVisor 返回该驱动是否兼容平台资源池强制 gVisor 沙箱（PRD §8.6.2 / §18.1）。
func ProviderSupportsGVisor(driver string) bool {
	def, ok := LookupProviderDefinition(driver)
	return ok && def.GVisorSupported
}

// GVisorUnsupportedDrivers 返回在平台资源池强制 gVisor 沙箱上自动禁用的驱动列表。
func GVisorUnsupportedDrivers() []string {
	var out []string
	for _, d := range providerCatalog {
		if !d.GVisorSupported {
			out = append(out, d.Driver)
		}
	}
	return out
}

// ProviderDriverForAgentKey 将旧版 agent_key 映射到统一的 (driver, acpKey)。
func ProviderDriverForAgentKey(agentKey string) (driver, acpKey string, ok bool) {
	key := strings.TrimSpace(agentKey)
	for _, d := range providerCatalog {
		if d.AgentKey != "" && d.AgentKey == key {
			return d.Driver, "", true
		}
	}
	if key == "qwen-code" {
		return ProviderDriverACPRegistry, key, true
	}
	return "", "", false
}

func AgentKeyForProvider(driver, acpKey string) string {
	if driver == ProviderDriverACPRegistry {
		return strings.TrimSpace(acpKey)
	}
	if d, ok := LookupProviderDefinition(driver); ok {
		return d.AgentKey
	}
	return ""
}

// SelectableRuntimeCLIs 返回默认预装在完整版 Runtime 镜像中、可按需勾选的 CLI key 列表（字典序，D-143）。
func SelectableRuntimeCLIs() []string {
	var keys []string
	for _, d := range providerCatalog {
		if d.PreinstalledByDefault && d.AgentKey != "" && !slices.Contains(keys, d.AgentKey) {
			keys = append(keys, d.AgentKey)
		}
	}
	slices.Sort(keys)
	return keys
}

// NormalizeSelectedRuntimeCLIs 校验并规范化自定义镜像勾选的 Runtime Provider CLI 集合（去重、字典序，空切片返回非 nil []string{}）。
func NormalizeSelectedRuntimeCLIs(raw []string) ([]string, error) {
	allowed := SelectableRuntimeCLIs()
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		key := strings.TrimSpace(item)
		if key == "" || !slices.Contains(allowed, key) {
			return nil, fmt.Errorf("%w: unsupported runtime provider %q", ErrInvalidRuntimeCLIKey, item)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	slices.Sort(out)
	return out, nil
}

// RuntimeVariantKey 由已规范化的 CLI key 集合生成稳定变体标识：空集合 -> "base"，全量预装 -> "full"，其余按 '+' 拼接。
func RuntimeVariantKey(selected []string) string {
	if len(selected) == 0 {
		return RuntimeVariantBase
	}
	sorted := slices.Clone(selected)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	if slices.Equal(sorted, SelectableRuntimeCLIs()) {
		return RuntimeVariantFull
	}
	return strings.Join(sorted, "+")
}

func ValidateTenantProviderKey(driver, acpKey string) (ProviderDefinition, error) {
	def, ok := LookupProviderDefinition(strings.TrimSpace(driver))
	if !ok {
		return ProviderDefinition{}, fmt.Errorf("%w: %q", ErrUnknownProviderDriver, driver)
	}
	acpKey = strings.TrimSpace(acpKey)
	if def.Driver == ProviderDriverACPRegistry {
		if acpKey == "" {
			return ProviderDefinition{}, ErrProviderACPKeyRequired
		}
		if !providerACPKeyPattern.MatchString(acpKey) {
			return ProviderDefinition{}, ErrInvalidProviderACPKey
		}
		return def, nil
	}
	if acpKey != "" {
		return ProviderDefinition{}, ErrProviderACPKeyNotAllowed
	}
	return def, nil
}

func ValidateTenantProviderUpdate(def ProviderDefinition, acpKey string, enabled bool, routeProtocolOverride, defaultModel string) error {
	return ValidateTenantProviderUpdateWithPolicy(def, acpKey, enabled, routeProtocolOverride, defaultModel, false)
}

func ValidateTenantProviderUpdateWithPolicy(def ProviderDefinition, acpKey string, enabled bool, routeProtocolOverride, defaultModel string, personalLoginAllowed bool) error {
	return ValidateTenantProviderChange(def, acpKey, false, enabled, routeProtocolOverride, defaultModel, personalLoginAllowed)
}

func ValidateTenantProviderChange(def ProviderDefinition, acpKey string, wasEnabled, enabled bool, routeProtocolOverride, defaultModel string, personalLoginAllowed bool) error {
	if _, err := ValidateTenantProviderKey(def.Driver, acpKey); err != nil {
		return err
	}
	proto := strings.TrimSpace(routeProtocolOverride)
	if proto != "" {
		allowed := def.SupportedProtocols
		if def.Driver == ProviderDriverACPRegistry && acpKey == "qwen-code" {
			allowed = []string{GatewayProtocolChat}
		}
		if !slices.Contains(allowed, proto) {
			return fmt.Errorf("%w: %q", ErrUnsupportedProviderProtocol, proto)
		}
	}
	if enabled && !wasEnabled && len(def.SupportedProtocols) == 0 && !personalLoginAllowed {
		return ErrProviderGatewayNotSupported
	}
	model := strings.TrimSpace(defaultModel)
	if len(model) > 128 {
		return ErrInvalidProviderDefaultModel
	}
	for _, r := range model {
		if r < 0x20 || r == 0x7f {
			return ErrInvalidProviderDefaultModel
		}
	}
	return nil
}

// ResolveProviderProtocol 按租户覆盖 -> 默认协议 -> 首个可用协议解析生效的模型网关协议。
func ResolveProviderProtocol(def ProviderDefinition, override string, availableProtocols []string) string {
	if override != "" && slices.Contains(def.SupportedProtocols, override) {
		return override
	}
	if def.DefaultProtocol != "" && (len(availableProtocols) == 0 || slices.Contains(availableProtocols, def.DefaultProtocol)) {
		return def.DefaultProtocol
	}
	for _, proto := range def.SupportedProtocols {
		if slices.Contains(availableProtocols, proto) {
			return proto
		}
	}
	return def.DefaultProtocol
}
