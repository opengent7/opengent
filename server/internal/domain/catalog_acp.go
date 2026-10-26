package domain

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

// Agent 的种类（M6 A1，D-074）：builtin 是 T3 原生 Provider（Claude Code、Codex 等），acp 是经 T3 acpRegistry 驱动、
// 以 source=local 启动的经审核 ACP Agent。
const (
	// AgentKindBuiltin 标记平台内置的 Agent。
	AgentKindBuiltin = "builtin"
	// AgentKindACP 标记通过 ACP 协议接入的 Agent。
	AgentKindACP = "acp"
)

// ACPSpec 是 ACP 条目的启动与认证约定（agent_definitions.acp），由迁移预置，接口只读。
type ACPSpec struct {
	// RegistryID 是 ACP 注册表中的 id，也是 T3 Provider 实例配置中的 agentId。
	RegistryID string `json:"registry_id"`
	// NPMPackage 是 npm 分发的包名；版本制品的 npm 规格必须是这个包。
	NPMPackage string `json:"npm_package,omitempty"`
	// Args 是 ACP 启动参数（以注册表条目为准，例如 --acp）。
	Args []string `json:"args"`
	// AuthMethodID 是会话遇到 auth_required 时唯一允许使用的认证方式（API Key 方式，R8）。
	AuthMethodID string `json:"auth_method_id"`
	// ModelProviderType 是所需的模型供应商类型（model_providers.type）；租户没有该类型的供应商时实例中不出现该 Agent。
	ModelProviderType string `json:"model_provider_type"`
	// Wrapper 是 Runtime 镜像中 /opt/opengent/bin 下的包装脚本名。
	Wrapper string `json:"wrapper"`
}

// BinaryPackage 是某个平台的二进制制品。
type BinaryPackage struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	// Command 是解压后可执行文件的相对路径。
	Command string `json:"command"`
}

// AgentPackages 是 ACP 版本固定的制品（agent_versions.packages），npm 与 binary 二选一。
//   - npm：NPM 为精确的 "<包名>@<版本>"，Integrity 为 npm registry 的 dist.integrity（sha512）。
//   - binary：按平台（linux-x64 / linux-arm64）记录下载地址、必填的 sha256 与命令路径。
type AgentPackages struct {
	NPM       string                   `json:"npm,omitempty"`
	Integrity string                   `json:"integrity,omitempty"`
	Binary    map[string]BinaryPackage `json:"binary,omitempty"`
}

// Empty 表示没有填写任何制品。
func (p AgentPackages) Empty() bool {
	return p.NPM == "" && p.Integrity == "" && len(p.Binary) == 0
}

// BinaryPlatforms 是 binary 制品支持的平台。
var BinaryPlatforms = []string{"linux-x64", "linux-arm64"}

// 制品与租户启用规则错误。
var (
	// ErrPackagesRequired 表示 ACP Agent 版本缺少固定版本与校验摘要的包定义。
	ErrPackagesRequired = errors.New("ACP agent versions must pin packages (npm with integrity, or binary with sha256)")
	// ErrPackagesNotAllowed 表示内置 Agent 不接受 ACP 包定义。
	ErrPackagesNotAllowed = errors.New("builtin agents are preinstalled in the runtime image; packages are not accepted")
	// ErrPackagesAmbiguous 表示包定义未在 npm 与 binary 之间选择唯一来源。
	ErrPackagesAmbiguous = errors.New("packages must specify exactly one of npm or binary")
	// ErrInvalidNPMSpec 表示 npm 包名或版本与 Agent 版本定义不匹配。
	ErrInvalidNPMSpec = errors.New("npm must be <package>@<version> matching the agent's package and this version")
	// ErrInvalidIntegrity 表示 npm 完整性摘要不是有效的 SHA-512 SRI 值。
	ErrInvalidIntegrity = errors.New("integrity must be the npm dist.integrity value, sha512-<base64>")
	// ErrInvalidBinaryPlatform 表示二进制包的平台不受支持。
	ErrInvalidBinaryPlatform = errors.New("binary platform must be linux-x64 or linux-arm64")
	// ErrInvalidBinaryURL 表示二进制包地址不是绝对 HTTPS URL。
	ErrInvalidBinaryURL = errors.New("binary url must be an absolute https URL")
	// ErrInvalidSHA256 表示摘要不是 64 位小写十六进制 SHA-256。
	ErrInvalidSHA256 = errors.New("sha256 must be 64 lowercase hex characters")
	// ErrInvalidBinaryCommand 表示启动命令不是压缩包内的安全相对路径。
	ErrInvalidBinaryCommand = errors.New("command must be a relative path inside the archive")
	// ErrPinnedVersionNotPublished 表示只能固定已发布的 Agent 版本。
	ErrPinnedVersionNotPublished = errors.New("only a published version can be pinned")
	// ErrACPEnabledByDefault 表示 ACP Agent 必须由租户逐项启用，不能全局默认启用。
	ErrACPEnabledByDefault = errors.New("ACP agents are enabled per tenant and cannot be enabled by default")
)

var (
	npmNamePattern   = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)
	integrityPattern = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)
	sha256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// NormalizeAgentPackages 校验并规范化版本制品。builtin 不接受制品；acp 必须固定 npm（含 integrity）或 binary（含 sha256），
// npm 规格必须是条目的包名加上本版本号（不接受范围与标签，保证安装结果可复现）。
func NormalizeAgentPackages(kind string, spec *ACPSpec, version string, in AgentPackages) (AgentPackages, error) {
	if kind != AgentKindACP {
		if !in.Empty() {
			return AgentPackages{}, ErrPackagesNotAllowed
		}
		return AgentPackages{}, nil
	}
	if in.Empty() {
		return AgentPackages{}, ErrPackagesRequired
	}
	hasNPM := in.NPM != "" || in.Integrity != ""
	if hasNPM == (len(in.Binary) > 0) {
		return AgentPackages{}, ErrPackagesAmbiguous
	}
	if hasNPM {
		npm := strings.TrimSpace(in.NPM)
		at := strings.LastIndex(npm, "@")
		if at <= 0 || npm[at+1:] != version || !npmNamePattern.MatchString(npm[:at]) {
			return AgentPackages{}, ErrInvalidNPMSpec
		}
		if spec != nil && spec.NPMPackage != "" && npm[:at] != spec.NPMPackage {
			return AgentPackages{}, ErrInvalidNPMSpec
		}
		integrity := strings.TrimSpace(in.Integrity)
		if !integrityPattern.MatchString(integrity) {
			return AgentPackages{}, ErrInvalidIntegrity
		}
		return AgentPackages{NPM: npm, Integrity: integrity}, nil
	}
	out := AgentPackages{Binary: map[string]BinaryPackage{}}
	for platform, b := range in.Binary {
		if !slices.Contains(BinaryPlatforms, platform) {
			return AgentPackages{}, fmt.Errorf("%w: %q", ErrInvalidBinaryPlatform, platform)
		}
		u, err := url.Parse(strings.TrimSpace(b.URL))
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || egress.CheckURL(u) != nil {
			return AgentPackages{}, fmt.Errorf("%w (%s)", ErrInvalidBinaryURL, platform)
		}
		sum := strings.TrimSpace(b.SHA256)
		if !sha256Pattern.MatchString(sum) {
			return AgentPackages{}, fmt.Errorf("%w (%s)", ErrInvalidSHA256, platform)
		}
		cmd := strings.TrimSpace(b.Command)
		if !validRelativePath(cmd) {
			return AgentPackages{}, fmt.Errorf("%w (%s)", ErrInvalidBinaryCommand, platform)
		}
		out.Binary[platform] = BinaryPackage{URL: u.String(), SHA256: sum, Command: cmd}
	}
	return out, nil
}

func validRelativePath(p string) bool {
	if p == "" || len(p) > 256 || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	clean := path.Clean(p)
	return clean == p && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

// AgentVersionRef 是计算生效版本所需的版本字段。
type AgentVersionRef struct {
	ID      string
	Version string
	Status  string
	Channel string
}

// EffectiveAgentVersion 返回租户实际使用的版本：固定了版本时使用固定版本（被拉黑后对所有租户强制失效，§9.5，返回空），
// 否则使用 stable 通道最新发布的版本。versions 按创建时间倒序。没有可用版本时返回空字符串。
func EffectiveAgentVersion(versions []AgentVersionRef, pinnedID string) string {
	if pinnedID != "" {
		for _, v := range versions {
			if v.ID == pinnedID {
				if v.Status == AgentVersionPublished || v.Status == AgentVersionDeprecated {
					return v.Version
				}
				return ""
			}
		}
		return ""
	}
	for _, v := range versions {
		if v.Status == AgentVersionPublished && v.Channel == "stable" {
			return v.Version
		}
	}
	return ""
}

// TenantAgentEnabled 返回租户是否启用了 Agent：没有记录时内置 Agent 视为启用、ACP Agent 视为未启用。
func TenantAgentEnabled(kind string, configured, enabled bool) bool {
	if kind != AgentKindACP {
		return true
	}
	return configured && enabled
}

// RuntimeFeatureACPPrefix 是 ACP Agent 的 Runtime 能力前缀：镜像带有 acp:<key> 时才包含该 Agent 的包装脚本与适配器
// （D-074，plan-m6-p2.md 第八节第 3 条），控制面只给声明了该能力的 Runtime 下发。
const RuntimeFeatureACPPrefix = "acp:"

// ACPRuntimeFeatures 是已有适配器的 ACP Agent 的 Runtime 能力。Gemini CLI 需要 gemini 供应商类型，在 M6 A4 加入。
var ACPRuntimeFeatures = []string{RuntimeFeatureACPPrefix + "qwen-code"}

// ACPRuntimeFeature 返回 ACP Agent 对应的 Runtime 能力。
func ACPRuntimeFeature(key string) string { return RuntimeFeatureACPPrefix + key }

// ACP Agent 不下发到实例的原因（实例事件 instance.warning 的 reason）。未启用的 Agent 不报告原因。
const (
	// ACPSkipRuntimeUnsupported：实例的 Runtime 版本没有声明 acp:<key>（旧镜像没有包装脚本与适配器）。
	ACPSkipRuntimeUnsupported = "runtime_unsupported"
	// ACPSkipNoVersion：没有可用的发布版本（未发布、固定的版本被拉黑），或版本没有登记制品。
	ACPSkipNoVersion = "no_version"
	// ACPSkipModelProviderMissing：本项目没有可下发的所需类型的模型供应商（未配置、限定了项目或不能下发）。
	ACPSkipModelProviderMissing = "model_provider_missing"
)

// ACPDeliveryInput 是判断一个 ACP Agent 是否下发到实例所需的事实。
type ACPDeliveryInput struct {
	Key     string
	Enabled bool
	// RuntimeFeatures 是实例 Runtime 版本声明的能力。
	RuntimeFeatures []string
	// Version 是租户的生效版本（EffectiveAgentVersion），空表示没有。
	Version  string
	Packages AgentPackages
	// RequiredProviderType 是条目所需的模型供应商类型；ProviderTypes 是本次实际下发到实例的供应商类型。
	RequiredProviderType string
	ProviderTypes        []string
}

// ACPDelivery 判断 ACP Agent 是否下发到实例；不下发时返回原因（未启用时原因为空，不需要提示）。
// 判断顺序：启用 → Runtime 能力 → 生效版本与制品 → 模型供应商。
func ACPDelivery(in ACPDeliveryInput) (bool, string) {
	switch {
	case !in.Enabled:
		return false, ""
	case !slices.Contains(in.RuntimeFeatures, ACPRuntimeFeature(in.Key)):
		return false, ACPSkipRuntimeUnsupported
	case in.Version == "" || in.Packages.Empty():
		return false, ACPSkipNoVersion
	case in.RequiredProviderType == "" || !slices.Contains(in.ProviderTypes, in.RequiredProviderType):
		return false, ACPSkipModelProviderMissing
	}
	return true, ""
}

// AgentPackageDomains 返回安装制品需要访问的域名（出站预设 agent_packages）：npm 制品经 registry（平台配置的 npm 源），
// binary 制品经各平台下载地址的主机。
func AgentPackageDomains(p AgentPackages, npmRegistry string) []string {
	var out []string
	add := func(raw string) {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return
		}
		if h := strings.ToLower(u.Hostname()); !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	if p.NPM != "" {
		add(npmRegistry)
	}
	for _, platform := range BinaryPlatforms {
		if b, ok := p.Binary[platform]; ok {
			add(b.URL)
		}
	}
	return out
}
