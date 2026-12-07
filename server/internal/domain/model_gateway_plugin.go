package domain

import (
	"errors"
	"slices"
)

// 模型网关插件目录（plan-model-gateway-plugins.md §6.1、§8）：插件随 Gateway 编译注册（modelgateway/catalog），平台级的
// 允许 / 禁止由超级管理员设置（model_gateway_plugins.platform_status），租户级的启用 / 停用由租户管理员设置
// （tenant_model_gateway_plugins.status；没有记录时取 GatewayPluginDefaultStatus）。
const (
	// GatewayPluginAllowed 表示平台允许租户使用该网关插件。
	GatewayPluginAllowed = "allowed"
	// GatewayPluginDenied 表示平台禁止使用该网关插件。
	GatewayPluginDenied = "denied"

	// GatewayPluginEnabled 表示租户已启用该网关插件。
	GatewayPluginEnabled = "enabled"
	// GatewayPluginDisabled 表示租户已停用该网关插件。
	GatewayPluginDisabled = "disabled"
)

// GatewayPluginIDs 是五个插件在 model_gateway_plugins 中的固定资源 ID（各部署相同）。
var GatewayPluginIDs = map[string]string{
	GatewayPluginOpenGent:    "mgp_00000000000000000000000001",
	GatewayPluginCLIProxyAPI: "mgp_00000000000000000000000002",
	GatewayPluginNewAPI:      "mgp_00000000000000000000000003",
	GatewayPluginSub2API:     "mgp_00000000000000000000000004",
	GatewayPluginLiteLLM:     "mgp_00000000000000000000000005",
}

// 插件不可用、能力不可用的原因（API 的 reason 字段与日志）。
const (
	// GatewayPluginReasonPlatformDenied：超级管理员在平台上禁止了该插件。
	GatewayPluginReasonPlatformDenied = "platform_denied"
	// GatewayPluginReasonTenantDisabled：租户没有启用该插件（或已停用）。
	GatewayPluginReasonTenantDisabled = "tenant_disabled"
	// GatewayPluginReasonNotVerified：manifest 声明了该能力，但锁定版本上没有验收（兼容性记录的 verified_capabilities）。
	GatewayPluginReasonNotVerified = "not_verified"
	// GatewayPluginReasonDigestMismatch：本进程启动时该插件的 manifest 摘要与构建期记录不一致，部署配置
	// model_gateway.plugin_digest_mismatch=disable_plugin 让进程照常启动、该插件对所有租户停用（D-084 第 92 项）。
	GatewayPluginReasonDigestMismatch = "digest_mismatch"
)

// 能力的状态（与 modelgateway 的 CapabilitySupported / CapabilityUnsupported 同值）。
const (
	// GatewayCapabilitySupported 表示插件支持该能力。
	GatewayCapabilitySupported = "supported"
	// GatewayCapabilityUnsupported 表示插件不支持该能力。
	GatewayCapabilityUnsupported = "unsupported"
)

// ErrGatewayPluginDisabled 表示插件对当前租户不可用（租户未启用或平台禁止）：不能新建 / 修改该插件的连接，新请求不经过它。
var ErrGatewayPluginDisabled = errors.New("model gateway plugin is not enabled for the tenant")

// ErrGatewayPluginNotAllowed 表示平台禁止了该插件：租户不能启用。
var ErrGatewayPluginNotAllowed = errors.New("model gateway plugin is denied by the platform")

// GatewayPluginDefaultStatus 是平台没有给出（或给出不认识的）租户默认值时插件的状态：自有内核默认启用（随平台发布、无需外部
// 部署）；外部 connector 默认停用，需要租户管理员确认后启用（迁移为已有连接的租户写入了 enabled，保持原有行为）。超级管理员
// 可以按插件修改租户默认值（model_gateway_plugins.tenant_default_status，D-084 第 91 项），迁移按本函数回填。
func GatewayPluginDefaultStatus(kind string) string {
	if kind == GatewayKindNative {
		return GatewayPluginEnabled
	}
	return GatewayPluginDisabled
}

// GatewayPluginState 是一个插件对一个租户的状态。TenantStatus 为空表示租户没有设置过（取 TenantDefault，平台没有给出时取
// GatewayPluginDefaultStatus）。IntegrityFailed 表示本进程启动时该插件的摘要校验失败（只在 disable_plugin 模式下出现）。
type GatewayPluginState struct {
	Kind            string
	PlatformStatus  string
	TenantDefault   string
	TenantStatus    string
	IntegrityFailed bool
}

// DefaultStatus 返回租户没有设置过时的状态：平台的租户默认值，没有或不认识时为 GatewayPluginDefaultStatus。
func (s GatewayPluginState) DefaultStatus() string {
	if ValidGatewayPluginTenantStatus(s.TenantDefault) {
		return s.TenantDefault
	}
	return GatewayPluginDefaultStatus(s.Kind)
}

// TenantStatusOrDefault 返回租户的设置，没有设置时返回默认值。
func (s GatewayPluginState) TenantStatusOrDefault() string {
	if s.TenantStatus == "" {
		return s.DefaultStatus()
	}
	return s.TenantStatus
}

// Available 判定租户能否使用插件（新请求、新建 / 修改连接）：摘要校验通过、平台允许且租户启用。不可用时给出原因，摘要不一致
// 优先，其次平台禁止。
func (s GatewayPluginState) Available() (bool, string) {
	switch {
	case s.IntegrityFailed:
		return false, GatewayPluginReasonDigestMismatch
	case s.PlatformStatus != GatewayPluginAllowed:
		return false, GatewayPluginReasonPlatformDenied
	case s.TenantStatusOrDefault() != GatewayPluginEnabled:
		return false, GatewayPluginReasonTenantDisabled
	}
	return true, ""
}

// CheckAvailable 是 Available 的错误形式：平台禁止与摘要不一致为 ErrGatewayPluginNotAllowed（对所有租户不可用），租户未启用
// 为 ErrGatewayPluginDisabled。
func (s GatewayPluginState) CheckAvailable() error {
	switch ok, reason := s.Available(); {
	case ok:
		return nil
	case reason == GatewayPluginReasonPlatformDenied || reason == GatewayPluginReasonDigestMismatch:
		return ErrGatewayPluginNotAllowed
	default:
		return ErrGatewayPluginDisabled
	}
}

// CanEnable 判定租户能否启用插件：只有平台允许（且摘要校验通过）的插件可以启用。停用总是允许（幂等）。
func (s GatewayPluginState) CanEnable() error {
	if s.PlatformStatus != GatewayPluginAllowed || s.IntegrityFailed {
		return ErrGatewayPluginNotAllowed
	}
	return nil
}

// ValidGatewayPluginPlatformStatus 判定平台状态的取值。
func ValidGatewayPluginPlatformStatus(v string) bool {
	return v == GatewayPluginAllowed || v == GatewayPluginDenied
}

// ValidGatewayPluginTenantStatus 判定租户状态的取值。
func ValidGatewayPluginTenantStatus(v string) bool {
	return v == GatewayPluginEnabled || v == GatewayPluginDisabled
}

// GatewayCapability 是一项能力对租户的有效状态。
type GatewayCapability struct {
	Name   string
	Status string
	// Reason 在 unsupported 时给出原因（GatewayPluginReason*），supported 时为空。
	Reason string
}

// EffectiveGatewayCapabilities 计算插件对租户的有效能力（plan §6.1）：有效 = manifest 声明 ∩ 锁定版本已验证 ∩ 租户可用。
// declared 是 manifest 声明的全部能力（capabilities 与 optional_capabilities），按声明顺序返回每一项；未验证的为
// unsupported / not_verified（不以空列表伪装成功），已验证但插件对租户不可用的为 unsupported / 插件不可用的原因。
// verified 中没有声明的能力被忽略。
func EffectiveGatewayCapabilities(declared, verified []string, state GatewayPluginState) []GatewayCapability {
	available, reason := state.Available()
	out := make([]GatewayCapability, 0, len(declared))
	seen := map[string]bool{}
	for _, c := range declared {
		if seen[c] {
			continue
		}
		seen[c] = true
		item := GatewayCapability{Name: c, Status: GatewayCapabilityUnsupported}
		switch {
		case !slices.Contains(verified, c):
			item.Reason = GatewayPluginReasonNotVerified
		case !available:
			item.Reason = reason
		default:
			item.Status = GatewayCapabilitySupported
		}
		out = append(out, item)
	}
	return out
}
