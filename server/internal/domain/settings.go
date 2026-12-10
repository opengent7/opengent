package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidDisplayName  = errors.New("display_name must be at most 100 characters")
	ErrInvalidPrimaryColor = errors.New("primary_color must be #rrggbb")
	ErrInvalidBrandImage   = errors.New("image must be PNG, JPEG or WebP and match content_type")
	ErrBrandImageTooLarge  = errors.New("image must be at most 256 KiB")
)

const MaxBrandImageBytes = 256 << 10

var primaryColorRE = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

type Branding struct {
	DisplayName      string `json:"display_name,omitempty"`
	PrimaryColor     string `json:"primary_color,omitempty"`
	LogoLightAssetID string `json:"logo_light_asset_id,omitempty"`
	LogoDarkAssetID  string `json:"logo_dark_asset_id,omitempty"`
}

func ParseBranding(raw []byte) (Branding, error) {
	var b Branding
	if len(raw) == 0 {
		return b, nil
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return b, fmt.Errorf("parse branding: %w", err)
	}
	return b, nil
}

func (b Branding) Normalize() (Branding, error) {
	b.DisplayName = strings.TrimSpace(b.DisplayName)
	if utf8.RuneCountInString(b.DisplayName) > MaxNameLength {
		return b, ErrInvalidDisplayName
	}
	if b.PrimaryColor != "" {
		if !primaryColorRE.MatchString(b.PrimaryColor) {
			return b, ErrInvalidPrimaryColor
		}
		b.PrimaryColor = strings.ToLower(b.PrimaryColor)
	}
	return b, nil
}

func (b Branding) AssetIDs() []string {
	var out []string
	for _, id := range []string{b.LogoLightAssetID, b.LogoDarkAssetID} {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

func (b Branding) JSON() []byte {
	raw, _ := json.Marshal(b)
	return raw
}

type SecurityPolicy struct {
	MinSandboxLevel         string `json:"min_sandbox_level"`
	AllowMemberCapabilities bool   `json:"allow_member_capabilities"`
	AllowDirectModelKeys    bool   `json:"allow_direct_model_keys"`
	BreakGlassApproval      string `json:"break_glass_approval"`
	AllowMCPEndpoint        bool   `json:"allow_mcp_endpoint"`
	InstanceModelGateway    bool   `json:"instance_model_gateway"`
	// 关闭时拒用已有 Key 但不吊销/删记录，重开后恢复。
	AllowModelVirtualKeys     bool `json:"allow_model_virtual_keys"`
	ModelVirtualKeyMaxTTLDays int  `json:"model_virtual_key_max_ttl_days"`
	ModelKeySwitches
	ModelContinuationSwitches
	ModelRestartSwitches
	BackendCostSwitches
	ModelGatewayLoopGuard          bool `json:"model_gateway_loop_guard"`
	ModelGatewayStreamContinuation bool `json:"model_gateway_stream_continuation"`
	// 纯内存规则 PII 脱敏回填，与有状态 continuation 互斥。
	ModelGatewayPIIMasking bool              `json:"model_gateway_pii_masking"`
	ModelGatewayPIIConfig  *PIIMaskingConfig `json:"model_gateway_pii_config,omitempty"`
	// 与有状态 continuation 互斥。
	ModelGatewayContentRouting bool `json:"model_gateway_content_routing"`
	ModelGatewayRoutingDefaults
	RuntimeSwitches
	SandboxSwitches
	VisibilitySwitches
	ProviderPolicySwitches
	ModelGatewayD129Switches
	// D-134: Skill 安全扫描发现 high 风险时的处置动作（warn 默认仅告警，block 阻断发布与实例下发）。
	SkillScanHighAction string `json:"skill_scan_high_action,omitempty"`
	// D-134: stdio MCP Server 静态安全扫描发现 high 风险时的独立处置动作（warn 默认仅告警，block 阻断保存与实例下发）。
	MCPStdioScanHighAction string `json:"mcp_stdio_scan_high_action,omitempty"`
}

const (
	SkillScanHighWarn  = "warn"
	SkillScanHighBlock = "block"
)

var (
	ErrInvalidSkillScanHighAction    = errors.New("skill_scan_high_action must be warn or block")
	ErrInvalidMCPStdioScanHighAction = errors.New("mcp_stdio_scan_high_action must be warn or block")
)

func (p SecurityPolicy) EffectiveSkillScanHighAction() string {
	if p.SkillScanHighAction == SkillScanHighBlock {
		return SkillScanHighBlock
	}
	return SkillScanHighWarn
}

func (p SecurityPolicy) BlocksHighRiskSkills() bool {
	return p.SkillScanHighAction == SkillScanHighBlock
}

func (p SecurityPolicy) EffectiveMCPStdioScanHighAction() string {
	if p.MCPStdioScanHighAction == SkillScanHighBlock {
		return SkillScanHighBlock
	}
	return SkillScanHighWarn
}

func (p SecurityPolicy) BlocksHighRiskStdioMCP() bool {
	return p.MCPStdioScanHighAction == SkillScanHighBlock
}

type InstanceModelSource string

const (
	ModelSourceProviders InstanceModelSource = "providers"
	ModelSourceGateway   InstanceModelSource = "gateway"
	ModelSourceNone      InstanceModelSource = "none"
)

// 开启 instance_model_gateway 后严格 fail closed（不回退模型供应商、不解密其 Key），未就绪返回 ModelSourceNone。
func InstanceModelSourceFor(p SecurityPolicy, deploymentEnabled, runtimeReady bool) InstanceModelSource {
	switch {
	case !p.InstanceModelGateway:
		return ModelSourceProviders
	case deploymentEnabled && runtimeReady:
		return ModelSourceGateway
	default:
		return ModelSourceNone
	}
}

func (p SecurityPolicy) CapabilitiesManagedOnly() bool { return !p.AllowMemberCapabilities }

func DefaultSecurityPolicy() SecurityPolicy {
	return SecurityPolicy{
		MinSandboxLevel: "standard", AllowMemberCapabilities: true, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassNotify,
		InstanceModelGateway: true, ModelVirtualKeyMaxTTLDays: VirtualKeyDefaultMaxTTLDays, RuntimeSwitches: DefaultRuntimeSwitches(),
		SandboxSwitches:             DefaultSandboxSwitches(),
		ModelKeySwitches:            DefaultModelKeySwitches(),
		ModelContinuationSwitches:   DefaultModelContinuationSwitches(),
		ModelRestartSwitches:        DefaultModelRestartSwitches(),
		ModelGatewayRoutingDefaults: DefaultModelGatewayRoutingDefaults(),
		ProviderPolicySwitches:      DefaultProviderPolicySwitches(),
		SkillScanHighAction:         SkillScanHighWarn,
		MCPStdioScanHighAction:      SkillScanHighWarn,
	}
}

func ParseSecurityPolicy(raw []byte) (SecurityPolicy, error) {
	p := DefaultSecurityPolicy()
	if len(raw) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("parse security policy: %w", err)
	}
	if p.MinSandboxLevel == "" {
		p.MinSandboxLevel = "standard"
	}
	if p.ModelVirtualKeyMaxTTLDays < 1 || p.ModelVirtualKeyMaxTTLDays > VirtualKeyTTLLimitDays {
		p.ModelVirtualKeyMaxTTLDays = VirtualKeyDefaultMaxTTLDays
	}
	p.RuntimeSwitches = p.RuntimeSwitches.lenient()
	p.SandboxSwitches = p.normalized()
	p.ModelKeySwitches = p.ModelKeySwitches.lenient()
	p.ModelContinuationSwitches = p.ModelContinuationSwitches.lenient()
	p.ModelRestartSwitches = p.ModelRestartSwitches.lenient()
	p.ModelGatewayRoutingDefaults = p.ModelGatewayRoutingDefaults.lenient()
	p.ProviderPolicySwitches = p.ProviderPolicySwitches.lenient()
	if p.SkillScanHighAction != SkillScanHighBlock {
		p.SkillScanHighAction = SkillScanHighWarn
	}
	if p.MCPStdioScanHighAction != SkillScanHighBlock {
		p.MCPStdioScanHighAction = SkillScanHighWarn
	}
	return p, nil
}

func (p SecurityPolicy) Validate() error {
	if p.BreakGlassApproval != BreakGlassNotify && p.BreakGlassApproval != BreakGlassOwnerApproval {
		return ErrInvalidBreakGlassApproval
	}
	if p.ModelVirtualKeyMaxTTLDays != 0 && (p.ModelVirtualKeyMaxTTLDays < 1 || p.ModelVirtualKeyMaxTTLDays > VirtualKeyTTLLimitDays) {
		return ErrVirtualKeyMaxTTL
	}
	if err := p.RuntimeSwitches.Validate(); err != nil {
		return err
	}
	if err := ValidateSandboxUpgradeApply(p.SandboxUpgradeApply); err != nil {
		return err
	}
	if err := p.ModelKeySwitches.Validate(); err != nil {
		return err
	}
	if err := p.ModelContinuationSwitches.Validate(); err != nil {
		return err
	}
	if err := p.ModelRestartSwitches.Validate(); err != nil {
		return err
	}
	if err := p.ModelGatewayRoutingDefaults.Validate(); err != nil {
		return err
	}
	if err := p.ProviderPolicySwitches.Validate(); err != nil {
		return err
	}
	if p.ModelGatewayPIIConfig != nil {
		if _, err := p.ModelGatewayPIIConfig.NormalizeAndValidate(); err != nil {
			return err
		}
	}
	if p.SkillScanHighAction != "" && p.SkillScanHighAction != SkillScanHighWarn && p.SkillScanHighAction != SkillScanHighBlock {
		return ErrInvalidSkillScanHighAction
	}
	if p.MCPStdioScanHighAction != "" && p.MCPStdioScanHighAction != SkillScanHighWarn && p.MCPStdioScanHighAction != SkillScanHighBlock {
		return ErrInvalidMCPStdioScanHighAction
	}
	return ValidateSandboxLevel(p.MinSandboxLevel)
}

func (p SecurityPolicy) JSON() []byte {
	raw, _ := json.Marshal(p)
	return raw
}

var ErrInvalidPreferences = errors.New("theme must be light, dark or system; color_theme must be one of the built-in themes")

var ColorThemes = []string{"zinc", "slate", "blue", "violet", "green", "orange"}

type Preferences struct {
	Theme      string `json:"theme,omitempty"`
	ColorTheme string `json:"color_theme,omitempty"`
}

func ParsePreferences(raw []byte) (Preferences, error) {
	var p Preferences
	if len(raw) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("parse preferences: %w", err)
	}
	return p, nil
}

func (p Preferences) Overlay(o Preferences) Preferences {
	if o.Theme != "" {
		p.Theme = o.Theme
	}
	if o.ColorTheme != "" {
		p.ColorTheme = o.ColorTheme
	}
	return p
}

func (p Preferences) Validate() error {
	switch p.Theme {
	case "", "light", "dark", "system":
	default:
		return ErrInvalidPreferences
	}
	if p.ColorTheme != "" && !slices.Contains(ColorThemes, p.ColorTheme) {
		return ErrInvalidPreferences
	}
	return nil
}

func (p Preferences) JSON() []byte {
	raw, _ := json.Marshal(p)
	return raw
}
