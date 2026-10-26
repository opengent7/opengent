package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

// 实例与 Runtime 的可选行为（产品负责人 2026-10-24：已确认的默认做法在有合理替代时改为管理员开关，默认值保持原行为；
// AGENTS.md §3.6 的安全红线不做成开关）。取值保存在租户安全策略中（tenants.security_policy），安全策略只有租户一级，
// 没有项目覆盖。
const (
	// IDETerminalProxyOnly：IDE（code-server）终端只带出站代理变量（默认，待确认第 29 项①）。
	IDETerminalProxyOnly = "proxy_only"
	// IDETerminalInheritT3：IDE 继承 T3 的环境（平台下发的模型配置与绑定的 env 密钥），终端里能直接使用平台模型。
	IDETerminalInheritT3 = "inherit_t3"

	// IDEMarketplaceDefault：code-server 默认的扩展市场 Open VSX（默认，待确认第 29 项③）。
	IDEMarketplaceDefault = "default"
	// IDEMarketplaceDisabled：不提供扩展市场（扩展视图不能搜索与安装；本地 VSIX 仍可安装，不是安全边界）。
	IDEMarketplaceDisabled = "disabled"
	// IDEMarketplaceCustom：租户配置的 Open VSX 兼容市场（IDEExtensionGalleryURL）。
	IDEMarketplaceCustom = "custom"

	// RebuildFallbackAuto：Failed 沙箱做不出重建前快照时自动从最近快照恢复到新卷（默认，D-079，待确认第 30 项）。
	RebuildFallbackAuto = "auto_restore_latest"
	// RebuildFallbackConfirm：不自动回退，成员再次发起重建并带 confirm_snapshot_fallback 后才从历史快照恢复。
	RebuildFallbackConfirm = "require_confirmation"

	// UnroutedAllowMemberKeys：只走模型网关时，没有路由组的协议不算平台托管，成员可以绑定自带 Key（默认，待确认第 31 项）。
	UnroutedAllowMemberKeys = "allow_member_keys"
	// UnroutedBlockAll：只走模型网关时全部模型变量都视为托管，一律不能绑定、不注入。
	UnroutedBlockAll = "block_all"
)

// MaxGalleryURLLength 是自定义扩展市场地址的长度上限。
const MaxGalleryURLLength = 2048

// 开关的校验错误。
var (
	// ErrInvalidRuntimeSwitch 表示实例 Runtime 开关配置不合法。
	ErrInvalidRuntimeSwitch = errors.New("invalid instance runtime setting")
	// ErrInvalidGalleryURL 表示扩展市场地址不是无凭据、查询参数与片段的 HTTPS URL。
	ErrInvalidGalleryURL = errors.New("ide_extension_gallery_url must be an https URL without credentials, query or fragment")
)

// RuntimeSwitches 是租户安全策略中实例与 Runtime 的可选行为。空值表示默认值（旧版本保存的策略没有这些键）。
type RuntimeSwitches struct {
	IDETerminalEnv           string `json:"ide_terminal_env"`
	IDEExtensionMarketplace  string `json:"ide_extension_marketplace"`
	IDEExtensionGalleryURL   string `json:"ide_extension_gallery_url,omitempty"`
	RebuildSnapshotFallback  string `json:"rebuild_snapshot_fallback"`
	ModelGatewayUnroutedKeys string `json:"model_gateway_unrouted_keys"`
}

// DefaultRuntimeSwitches 是未设置时的取值：与开关出现之前的行为相同。
func DefaultRuntimeSwitches() RuntimeSwitches {
	return RuntimeSwitches{
		IDETerminalEnv: IDETerminalProxyOnly, IDEExtensionMarketplace: IDEMarketplaceDefault,
		RebuildSnapshotFallback: RebuildFallbackAuto, ModelGatewayUnroutedKeys: UnroutedAllowMemberKeys,
	}
}

// lenient 把已保存的取值规范化，读取已保存的策略时不报错（滚动升级窗口或回退后，较新版本写入的值本版本也要能读取，与
// ParseQuotas、ParseImagePolicy 相同）：缺少的键取默认值；不认识的取值取最保守的选项（终端只带代理、不提供扩展市场、
// 重建需要确认、模型变量一律托管），不因为看不懂而放宽；custom 市场的地址不合法时同样不提供市场。
func (r RuntimeSwitches) lenient() RuntimeSwitches {
	d := DefaultRuntimeSwitches()
	switch r.IDETerminalEnv {
	case "":
		r.IDETerminalEnv = d.IDETerminalEnv
	case IDETerminalProxyOnly, IDETerminalInheritT3:
	default:
		r.IDETerminalEnv = IDETerminalProxyOnly
	}
	switch r.IDEExtensionMarketplace {
	case "":
		r.IDEExtensionMarketplace = d.IDEExtensionMarketplace
	case IDEMarketplaceDefault, IDEMarketplaceDisabled:
	case IDEMarketplaceCustom:
		if _, err := NormalizeGalleryURL(r.IDEExtensionGalleryURL); err != nil {
			r.IDEExtensionMarketplace = IDEMarketplaceDisabled
		}
	default:
		r.IDEExtensionMarketplace = IDEMarketplaceDisabled
	}
	switch r.RebuildSnapshotFallback {
	case "":
		r.RebuildSnapshotFallback = d.RebuildSnapshotFallback
	case RebuildFallbackAuto, RebuildFallbackConfirm:
	default:
		r.RebuildSnapshotFallback = RebuildFallbackConfirm
	}
	switch r.ModelGatewayUnroutedKeys {
	case "":
		r.ModelGatewayUnroutedKeys = d.ModelGatewayUnroutedKeys
	case UnroutedAllowMemberKeys, UnroutedBlockAll:
	default:
		r.ModelGatewayUnroutedKeys = UnroutedBlockAll
	}
	return r
}

// switchErr 返回带字段名的校验错误（errors.Is(err, ErrInvalidRuntimeSwitch) 成立）。
func switchErr(field, msg string) error {
	return fmt.Errorf("%w: %s %s", ErrInvalidRuntimeSwitch, field, msg)
}

// RuntimeSwitchField 返回校验错误对应的字段名（INVALID_ARGUMENT 的 details.field）；不是开关的错误时返回空。
func RuntimeSwitchField(err error) string {
	if errors.Is(err, ErrInvalidGalleryURL) {
		return "ide_extension_gallery_url"
	}
	if !errors.Is(err, ErrInvalidRuntimeSwitch) {
		return ""
	}
	_, rest, _ := strings.Cut(err.Error(), ": ")
	field, _, _ := strings.Cut(rest, " ")
	return field
}

// Validate 校验 API 输入（空值表示默认值）：取值必须是已知的；custom 市场必须有合法的地址，地址不为空时也必须合法。
func (r RuntimeSwitches) Validate() error {
	if r.IDETerminalEnv != "" && r.IDETerminalEnv != IDETerminalProxyOnly && r.IDETerminalEnv != IDETerminalInheritT3 {
		return switchErr("ide_terminal_env", "must be proxy_only or inherit_t3")
	}
	switch r.IDEExtensionMarketplace {
	case "", IDEMarketplaceDefault, IDEMarketplaceDisabled, IDEMarketplaceCustom:
	default:
		return switchErr("ide_extension_marketplace", "must be default, disabled or custom")
	}
	if r.IDEExtensionGalleryURL != "" || r.IDEExtensionMarketplace == IDEMarketplaceCustom {
		if _, err := NormalizeGalleryURL(r.IDEExtensionGalleryURL); err != nil {
			return err
		}
	}
	if r.RebuildSnapshotFallback != "" && r.RebuildSnapshotFallback != RebuildFallbackAuto && r.RebuildSnapshotFallback != RebuildFallbackConfirm {
		return switchErr("rebuild_snapshot_fallback", "must be auto_restore_latest or require_confirmation")
	}
	if r.ModelGatewayUnroutedKeys != "" && r.ModelGatewayUnroutedKeys != UnroutedAllowMemberKeys && r.ModelGatewayUnroutedKeys != UnroutedBlockAll {
		return switchErr("model_gateway_unrouted_keys", "must be allow_member_keys or block_all")
	}
	return nil
}

// NormalizeGalleryURL 校验自定义扩展市场的根地址并去掉末尾的斜杠：https、有主机名，不带用户信息、查询参数与片段，
// 主机不是回环地址，也不是红线地址（egress.ForbiddenHost：云元数据地址与主机名、链路本地、未指定与组播）。扩展下载仍按实例的出站
// 规则访问。
func NormalizeGalleryURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > MaxGalleryURLLength || strings.ContainsAny(raw, " \t\r\n\\{}") {
		return "", ErrInvalidGalleryURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.Opaque != "" {
		return "", ErrInvalidGalleryURL
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "", ErrInvalidGalleryURL
	}
	if ip := net.ParseIP(host); (ip != nil && ip.IsLoopback()) || egress.ForbiddenHost(host) {
		return "", ErrInvalidGalleryURL
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// IDEDefaults 表示 IDE 的两项设置都是默认值（旧版 Runtime Agent 也能满足）。
func (r RuntimeSwitches) IDEDefaults() bool {
	return r.IDETerminalEnv != IDETerminalInheritT3 && (r.IDEExtensionMarketplace == "" || r.IDEExtensionMarketplace == IDEMarketplaceDefault)
}

// SnapshotFallbackAllowed 判断这次重建在做不出重建前快照时能否从历史快照恢复：默认策略自动回退；要求确认时只有请求显式
// 确认（confirm_snapshot_fallback）才回退。
func (r RuntimeSwitches) SnapshotFallbackAllowed(confirmed bool) bool {
	return confirmed || r.RebuildSnapshotFallback != RebuildFallbackConfirm
}

// AllModelEnvManaged 判断只走模型网关时是否把全部模型变量视为托管（block_all）。策略关闭模型网关时不生效。
func (p SecurityPolicy) AllModelEnvManaged() bool {
	return p.InstanceModelGateway && p.ModelGatewayUnroutedKeys == UnroutedBlockAll
}

// ModelProviderTypes 是模型变量对应的全部供应商类型（ModelEnvType 的取值）。
var ModelProviderTypes = []string{"anthropic", "openai"}

// BindableT3EnvCandidates 是超级管理员可以放行给 env 密钥使用的 T3CODE_ 变量名（待确认第 46 项）。T3CODE_ 前缀默认保留：
// 其中有 T3 的鉴权（T3CODE_DEV_AUTH_TOKEN）、监听地址、遥测上报地址与请求头、平台模式与平台托管配置等，放行任意名字会绕过
// 平台设置，因此只接受逐个评估过的名字。T3CODE_CODEX_LAUNCH_ARGS 只改变 Codex 的启动参数；启用 ChatGPT Token Sharing（个人订阅）
// 的参数仍由 Runtime Agent 丢弃（codex.TokenSharingLaunchArgs）。
var BindableT3EnvCandidates = []string{"T3CODE_CODEX_LAUNCH_ARGS"}

// ErrInvalidSecretEnvSettings 表示放行的变量名不在候选列表中。
var ErrInvalidSecretEnvSettings = errors.New("bindable_t3code_env_names may only contain the listed candidates")

// SecretEnvSettings 是平台的密钥环境变量设置（platform_settings.secret_env）。
type SecretEnvSettings struct {
	// BindableT3CodeEnvNames 是放行给 env 密钥的 T3CODE_ 变量名（默认空），只能取 BindableT3EnvCandidates 中的值。
	BindableT3CodeEnvNames []string `json:"bindable_t3code_env_names"`
}

// ParseSecretEnvSettings 读取已保存的设置：忽略未知键与不在候选列表中的名字（较新版本可能增加候选，回退后本版本不放行
// 它不认识的变量）；空输入为默认值。
func ParseSecretEnvSettings(raw []byte) (SecretEnvSettings, error) {
	s := SecretEnvSettings{BindableT3CodeEnvNames: []string{}}
	if len(bytes.TrimSpace(raw)) == 0 {
		return s, nil
	}
	var in SecretEnvSettings
	if err := json.Unmarshal(raw, &in); err != nil {
		return s, fmt.Errorf("parse secret env settings: %w", err)
	}
	for _, n := range in.BindableT3CodeEnvNames {
		if slices.Contains(BindableT3EnvCandidates, n) && !slices.Contains(s.BindableT3CodeEnvNames, n) {
			s.BindableT3CodeEnvNames = append(s.BindableT3CodeEnvNames, n)
		}
	}
	slices.Sort(s.BindableT3CodeEnvNames)
	return s, nil
}

// Normalize 校验 API 输入：每个名字都必须在候选列表中；去重并排序。
func (s SecretEnvSettings) Normalize() (SecretEnvSettings, error) {
	out := SecretEnvSettings{BindableT3CodeEnvNames: []string{}}
	for _, n := range s.BindableT3CodeEnvNames {
		if !slices.Contains(BindableT3EnvCandidates, n) {
			return out, fmt.Errorf("%w: %q", ErrInvalidSecretEnvSettings, n)
		}
		if !slices.Contains(out.BindableT3CodeEnvNames, n) {
			out.BindableT3CodeEnvNames = append(out.BindableT3CodeEnvNames, n)
		}
	}
	slices.Sort(out.BindableT3CodeEnvNames)
	return out, nil
}

// JSON 返回存储用的 JSON。
func (s SecretEnvSettings) JSON() []byte {
	raw, _ := json.Marshal(s) // 只含字符串切片，不会失败
	return raw
}

// ReservedT3EnvName 判断 env 密钥的变量名是否使用保留的 T3CODE_ 前缀而没有被放行（allowed 为平台放行的名字）。
func ReservedT3EnvName(name string, allowed []string) bool {
	return strings.HasPrefix(name, "T3CODE_") && (!slices.Contains(allowed, name) || !slices.Contains(BindableT3EnvCandidates, name))
}
