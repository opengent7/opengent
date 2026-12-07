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

const (
	IDETerminalProxyOnly = "proxy_only"
	IDETerminalInheritT3 = "inherit_t3"

	IDEMarketplaceDefault = "default"
	// 仅禁用扩展市场搜索/安装（仍可装本地 VSIX，非安全边界）。
	IDEMarketplaceDisabled = "disabled"
	IDEMarketplaceCustom   = "custom"

	RebuildFallbackAuto    = "auto_restore_latest"
	RebuildFallbackConfirm = "require_confirmation"

	UnroutedAllowMemberKeys = "allow_member_keys"
	UnroutedBlockAll        = "block_all"
)

const MaxGalleryURLLength = 2048

var (
	ErrInvalidRuntimeSwitch = errors.New("invalid instance runtime setting")
	ErrInvalidGalleryURL    = errors.New("ide_extension_gallery_url must be an https URL without credentials, query or fragment")
)

type RuntimeSwitches struct {
	IDETerminalEnv           string `json:"ide_terminal_env"`
	IDEExtensionMarketplace  string `json:"ide_extension_marketplace"`
	IDEExtensionGalleryURL   string `json:"ide_extension_gallery_url,omitempty"`
	RebuildSnapshotFallback  string `json:"rebuild_snapshot_fallback"`
	ModelGatewayUnroutedKeys string `json:"model_gateway_unrouted_keys"`
}

func DefaultRuntimeSwitches() RuntimeSwitches {
	return RuntimeSwitches{
		IDETerminalEnv: IDETerminalProxyOnly, IDEExtensionMarketplace: IDEMarketplaceDefault,
		RebuildSnapshotFallback: RebuildFallbackAuto, ModelGatewayUnroutedKeys: UnroutedAllowMemberKeys,
	}
}

// 滚动升级宽松读取：未知取值一律取最保守选项（fail closed），非法 custom 市场地址退回禁用。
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

func switchErr(field, msg string) error {
	return fmt.Errorf("%w: %s %s", ErrInvalidRuntimeSwitch, field, msg)
}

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

func (r RuntimeSwitches) IDEDefaults() bool {
	return r.IDETerminalEnv != IDETerminalInheritT3 && (r.IDEExtensionMarketplace == "" || r.IDEExtensionMarketplace == IDEMarketplaceDefault)
}

func (r RuntimeSwitches) SnapshotFallbackAllowed(confirmed bool) bool {
	return confirmed || r.RebuildSnapshotFallback != RebuildFallbackConfirm
}

func (p SecurityPolicy) AllModelEnvManaged() bool {
	return p.InstanceModelGateway && p.ModelGatewayUnroutedKeys == UnroutedBlockAll
}

var ModelProviderTypes = []string{"anthropic", "openai"}

// 仅白名单内 T3CODE_ 变量可放行给 env 密钥（防覆盖鉴权/平台模式）；Runtime Agent 仍会剥离个人订阅参数。
var BindableT3EnvCandidates = []string{"T3CODE_CODEX_LAUNCH_ARGS"}

var ErrInvalidSecretEnvSettings = errors.New("bindable_t3code_env_names may only contain the listed candidates")

type SecretEnvSettings struct {
	BindableT3CodeEnvNames []string `json:"bindable_t3code_env_names"`
}

// 滚动回退时忽略未知键与未收录候选名（fail closed，不放行不认识的变量）。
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

func (s SecretEnvSettings) JSON() []byte {
	raw, _ := json.Marshal(s)
	return raw
}

func ReservedT3EnvName(name string, allowed []string) bool {
	return strings.HasPrefix(name, "T3CODE_") && (!slices.Contains(allowed, name) || !slices.Contains(BindableT3EnvCandidates, name))
}
