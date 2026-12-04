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

// 品牌与安全策略的校验错误。
var (
	// ErrInvalidDisplayName 表示用户显示名称超过字符数上限。
	ErrInvalidDisplayName = errors.New("display_name must be at most 100 characters")
	// ErrInvalidPrimaryColor 表示品牌主色不是六位十六进制颜色值。
	ErrInvalidPrimaryColor = errors.New("primary_color must be #rrggbb")
	// ErrInvalidBrandImage 表示品牌图片格式不受支持或与声明类型不一致。
	ErrInvalidBrandImage = errors.New("image must be PNG, JPEG or WebP and match content_type")
	// ErrBrandImageTooLarge 表示品牌图片超过上传大小限制。
	ErrBrandImageTooLarge = errors.New("image must be at most 256 KiB")
)

// MaxBrandImageBytes 是品牌素材的大小上限。
const MaxBrandImageBytes = 256 << 10

var primaryColorRE = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Branding 是租户或平台的品牌（需求文档 §6.8.5、§10.4）。空字段表示不设置（继承上一级）。
type Branding struct {
	DisplayName      string `json:"display_name,omitempty"`
	PrimaryColor     string `json:"primary_color,omitempty"`
	LogoLightAssetID string `json:"logo_light_asset_id,omitempty"`
	LogoDarkAssetID  string `json:"logo_dark_asset_id,omitempty"`
}

// ParseBranding 解析存储的品牌 JSON。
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

// Normalize 去掉显示名首尾空白、主色统一为小写并校验。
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

// AssetIDs 返回品牌引用的素材 ID。
func (b Branding) AssetIDs() []string {
	var out []string
	for _, id := range []string{b.LogoLightAssetID, b.LogoDarkAssetID} {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// JSON 返回存储用的 JSON。
func (b Branding) JSON() []byte {
	raw, _ := json.Marshal(b) // 只含字符串字段，不会失败
	return raw
}

// SecurityPolicy 是租户安全策略（需求文档 §6.8.5）。出站策略与 Break-glass 审批方式随对应功能加入。
type SecurityPolicy struct {
	MinSandboxLevel         string `json:"min_sandbox_level"`
	AllowMemberCapabilities bool   `json:"allow_member_capabilities"`
	// AllowDirectModelKeys 允许模型供应商以直接注入方式使用 Key（D-057）；默认允许，关闭后只能代换。
	AllowDirectModelKeys bool `json:"allow_direct_model_keys"`
	// BreakGlassApproval 是受控访问的审批方式（需求文档 §7.3）：notify（默认，立即生效并通知所有者）或 owner_approval。
	BreakGlassApproval string `json:"break_glass_approval"`
	// AllowMCPEndpoint 允许实例所有者把实例作为 MCP 端点供外部 Agent 使用（M6 M，D-073）；默认关闭。
	AllowMCPEndpoint bool `json:"allow_mcp_endpoint"`
	// InstanceModelGateway 让实例内的 Agent 经模型网关使用租户已发布的路由组（M6 L、D-123）；默认开启。部署也要开启模型网关
	// （model_gateway.enabled），见 InstanceModelSourceFor；关闭时回退到单连接模型供应商（兼容模式）。
	InstanceModelGateway bool `json:"instance_model_gateway"`
	// AllowModelVirtualKeys 允许成员与服务账号签发模型网关虚拟 Key（实例外调用方，P1）；默认关闭，由租户管理员开启。关闭时
	// 不能签发与轮换，已签发的 Key 在网关被拒绝（保留，重新开启后恢复，过期与吊销的除外）。
	AllowModelVirtualKeys bool `json:"allow_model_virtual_keys"`
	// ModelVirtualKeyMaxTTLDays 是虚拟 Key 有效期的上限（1–365 天，默认 90）。
	ModelVirtualKeyMaxTTLDays int `json:"model_virtual_key_max_ttl_days"`
	// ModelKeySwitches 是模型 API Key 的签发人范围与每人上限（D-084 第 151 项），见 model_gateway_switches.go。
	ModelKeySwitches
	// ModelContinuationSwitches 是模型网关有状态 continuation 的可选行为（第 191 项），见 model_gateway_switches.go。
	ModelContinuationSwitches
	// ModelRestartSwitches 是模型变更需要重启时的处理（第 219、220、239 项），见 model_gateway_restart.go。
	ModelRestartSwitches
	// BackendCostSwitches 是外部后端实际费用的记录（第 202 项），见 llm_backend_cost.go。
	BackendCostSwitches
	// ModelGatewayLoopGuard 开启模型网关回复死循环检测（D-122，默认 false）。
	ModelGatewayLoopGuard bool `json:"model_gateway_loop_guard"`
	// ModelGatewayStreamContinuation 开启模型网关跨协议流中断有界续写（D-122，默认 false）。
	ModelGatewayStreamContinuation bool `json:"model_gateway_stream_continuation"`
	// ModelGatewayPIIMasking 开启模型网关纯内存规则 PII 脱敏回填（D-122，默认 false；与 D-085 continuation 互斥）。
	ModelGatewayPIIMasking bool `json:"model_gateway_pii_masking"`
	// ModelGatewayContentRouting 开启模型网关内容路由与决策模型（D-122，默认 false；与 D-085 continuation 互斥）。
	ModelGatewayContentRouting bool `json:"model_gateway_content_routing"`
	// RuntimeSwitches 是实例与 Runtime 的可选行为（产品负责人 2026-10-24），见 policy_switches.go。
	RuntimeSwitches
	// SandboxSwitches 是沙箱实例的可选行为（D-084，第 145 项），见 sandbox_switches.go。
	SandboxSwitches
	// VisibilitySwitches 是出站规则与机器的可见范围（第 197、198 项），见 visibility_switches.go。
	VisibilitySwitches
}

// InstanceModelSource 是实例启动配置的模型来源（M6 L）。
type InstanceModelSource string

const (
	// ModelSourceProviders 表示租户策略关闭，使用"模型供应商与密钥"（代换 / 直接注入）。
	ModelSourceProviders InstanceModelSource = "providers"
	// ModelSourceGateway 表示只下发项目可用的已发布路由组网关条目，没有路由组的协议不下发模型。
	ModelSourceGateway InstanceModelSource = "gateway"
	// ModelSourceNone 表示策略开启但部署未开启模型网关或 Runtime Agent 不能经回环端点转发，不下发任何模型。
	ModelSourceNone InstanceModelSource = "none"
)

// InstanceModelSourceFor 决定实例的模型来源（产品负责人 2026-10-22 决定"只走模型网关"）：租户策略 instance_model_gateway
// 开启后实例只经模型网关取模型，不回退到模型供应商（不下发、不解密其 Key）；部署开关与 Runtime 能力（凭据代换就绪且支持
// 网关条目）任一不满足时不下发模型。策略关闭时行为不变。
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

// CapabilitiesManagedOnly 判定实例是否处于"仅托管条目"模式（PRD §9.8，M5 P2）：租户关闭 allow_member_capabilities 时为真。
// Runtime Agent 同步计划的 managed_only 与实例条目列表的 managed_only 都用它计算，两者保持一致；目前没有项目或实例级覆盖。
func (p SecurityPolicy) CapabilitiesManagedOnly() bool { return !p.AllowMemberCapabilities }

// DefaultSecurityPolicy 是未设置时的策略：最低沙箱等级 standard，允许成员自行添加 Skill / MCP（§9.8 默认允许），
// 实例默认经内置模型网关使用已发布的路由组（D-123）。
func DefaultSecurityPolicy() SecurityPolicy {
	return SecurityPolicy{
		MinSandboxLevel: "standard", AllowMemberCapabilities: true, AllowDirectModelKeys: true, BreakGlassApproval: BreakGlassNotify,
		InstanceModelGateway: true, ModelVirtualKeyMaxTTLDays: VirtualKeyDefaultMaxTTLDays, RuntimeSwitches: DefaultRuntimeSwitches(),
		SandboxSwitches:           DefaultSandboxSwitches(),
		ModelKeySwitches:          DefaultModelKeySwitches(),
		ModelContinuationSwitches: DefaultModelContinuationSwitches(),
		ModelRestartSwitches:      DefaultModelRestartSwitches(),
	}
}

// ParseSecurityPolicy 解析存储的策略，缺少的字段取默认值。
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
	return p, nil
}

// Validate 校验策略。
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
	return ValidateSandboxLevel(p.MinSandboxLevel)
}

// JSON 返回存储用的 JSON。
func (p SecurityPolicy) JSON() []byte {
	raw, _ := json.Marshal(p) // 只含基本类型字段（各开关结构体的字段内嵌展开），不会失败
	return raw
}

// ErrInvalidPreferences 表示界面偏好取值不在允许范围内。
var ErrInvalidPreferences = errors.New("theme must be light, dark or system; color_theme must be one of the built-in themes")

// ColorThemes 是内置的色彩主题（AGENTS.md §4.4），zinc 为默认。
var ColorThemes = []string{"zinc", "slate", "blue", "violet", "green", "orange"}

// Preferences 是用户的界面偏好（需求文档 §10.4）。空字段表示未设置（明暗跟随系统、色彩主题为 zinc）。
type Preferences struct {
	Theme      string `json:"theme,omitempty"`
	ColorTheme string `json:"color_theme,omitempty"`
}

// ParsePreferences 解析存储的偏好，忽略未知字段。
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

// Overlay 用 o 中设置了的项覆盖 p。
func (p Preferences) Overlay(o Preferences) Preferences {
	if o.Theme != "" {
		p.Theme = o.Theme
	}
	if o.ColorTheme != "" {
		p.ColorTheme = o.ColorTheme
	}
	return p
}

// Validate 校验偏好取值。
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

// JSON 返回存储用的 JSON。
func (p Preferences) JSON() []byte {
	raw, _ := json.Marshal(p) // 只含字符串字段，不会失败
	return raw
}
