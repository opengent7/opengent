package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// Agent 制品的下发（PRD §9.5、§9.7，plan-execution-runtime.md 6.1）：平台开关、版本解析与兼容性判断。

// Agent CLI 来源（平台设置 agent_packages.cli_source，待确认第 243 项）。
const (
	// AgentCLISourceImage 沿用 Runtime 镜像预装的 CLI（默认）。
	AgentCLISourceImage = "image"
	// AgentCLISourcePackage 在实例启动、唤醒、重启时挂载按版本解析出的制品；任何一步失败都退回镜像 CLI。
	AgentCLISourcePackage = "package"
)

// AgentPackageSettings 是 Agent 制品的平台设置（platform_settings.agent_packages，缺省键取默认值）。默认值保持已确认的行为，
// 其余做法是管理员开关（待确认第 243、248、250–252、262 项）。
type AgentPackageSettings struct {
	CLISource string `json:"cli_source"`
	// AutoFetchOnPublish 为真时，发布版本时如果还没有就绪的制品就自动拉取（待确认第 252 项，默认关）。
	AutoFetchOnPublish bool `json:"auto_fetch_on_publish"`
	// AllowTenantOverride 为真时租户可以在自己的 Agent 制品策略中覆盖 Agent CLI 来源（第 243 项，默认关：只有平台开关）。
	AllowTenantOverride bool `json:"allow_tenant_override"`
	// StartWait 是节点上还没有缓存时启动等待下载的方式（第 248 项）：bounded（默认，最多 StartWaitSeconds）、always（一直等到
	// 下载完成）、never（从不等待，下次启动生效）。
	StartWait        string `json:"start_wait"`
	StartWaitSeconds int    `json:"start_wait_seconds"`
	// CompatibleFallback 为真时，解析出的版本与 Runtime 不兼容就在通道中选用满足约束的最新发布版本（第 250 项，默认关：使用
	// 镜像 CLI 并告警）。租户可以在策略中覆盖。
	CompatibleFallback bool `json:"compatible_fallback"`
	// GCUnreferencedObjects 为真时周期任务删除对象存储中不再被任何制品记录引用的制品对象（第 251 项，默认关：不回收）。
	GCUnreferencedObjects bool `json:"gc_unreferenced_objects"`
	// FetchVerifiedOnly 为真时只允许对已验证（verified、published、deprecated）的版本拉取或上传制品（第 252 项，默认关）。
	FetchVerifiedOnly bool `json:"fetch_verified_only"`
	// FailOnNoncompliantImage 为真时，镜像结构不合规（制品挂载点越出 rootfs，SSH 节点）让实例启动失败（第 262 项，默认关：
	// 跳过该制品，使用镜像 CLI）。
	FailOnNoncompliantImage bool `json:"fail_on_noncompliant_image"`
}

// 启动等待下载的方式（第 248 项）。
const (
	AgentPackageStartWaitBounded = "bounded"
	AgentPackageStartWaitAlways  = "always"
	AgentPackageStartWaitNever   = "never"
)

// 有限等待的默认值与范围（秒）。
const (
	DefaultAgentPackageStartWaitSeconds = 180
	MinAgentPackageStartWaitSeconds     = 10
	MaxAgentPackageStartWaitSeconds     = 1800
)

// 设置的校验错误。
var (
	ErrInvalidAgentPackageStartWait        = errors.New("start_wait must be bounded, always or never")
	ErrInvalidAgentPackageStartWaitSeconds = fmt.Errorf("start_wait_seconds must be between %d and %d", MinAgentPackageStartWaitSeconds, MaxAgentPackageStartWaitSeconds)
)

// ErrInvalidAgentCLISource 是未知的 Agent CLI 来源。
var ErrInvalidAgentCLISource = errors.New("cli_source must be image or package")

// ParseAgentPackageSettings 解析平台设置；空值与缺省键取默认值（image，不自动拉取）。
func ParseAgentPackageSettings(raw []byte) (AgentPackageSettings, error) {
	var s AgentPackageSettings
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &s); err != nil {
			return s, fmt.Errorf("decode agent package settings: %w", err)
		}
	}
	return s.withDefaults(), s.withDefaults().Validate()
}

// withDefaults 填入缺省键的默认值。
func (s AgentPackageSettings) withDefaults() AgentPackageSettings {
	if s.CLISource == "" {
		s.CLISource = AgentCLISourceImage
	}
	if s.StartWait == "" {
		s.StartWait = AgentPackageStartWaitBounded
	}
	if s.StartWaitSeconds == 0 {
		s.StartWaitSeconds = DefaultAgentPackageStartWaitSeconds
	}
	return s
}

// Validate 校验设置。
func (s AgentPackageSettings) Validate() error {
	if s.CLISource != AgentCLISourceImage && s.CLISource != AgentCLISourcePackage {
		return ErrInvalidAgentCLISource
	}
	if !slices.Contains([]string{AgentPackageStartWaitBounded, AgentPackageStartWaitAlways, AgentPackageStartWaitNever}, s.StartWait) {
		return ErrInvalidAgentPackageStartWait
	}
	if s.StartWaitSeconds < MinAgentPackageStartWaitSeconds || s.StartWaitSeconds > MaxAgentPackageStartWaitSeconds {
		return ErrInvalidAgentPackageStartWaitSeconds
	}
	return nil
}

// AgentPackageSettingsUpdate 是修改平台设置的参数：nil 表示保持当前值（新增的开关在旧客户端整体替换时不被重置）。
type AgentPackageSettingsUpdate struct {
	CLISource               string
	AutoFetchOnPublish      bool
	AllowTenantOverride     *bool
	StartWait               *string
	StartWaitSeconds        *int
	CompatibleFallback      *bool
	GCUnreferencedObjects   *bool
	FetchVerifiedOnly       *bool
	FailOnNoncompliantImage *bool
}

// Apply 返回在 prev 上应用修改后的设置（未校验）。
func (u AgentPackageSettingsUpdate) Apply(prev AgentPackageSettings) AgentPackageSettings {
	out := prev
	out.CLISource, out.AutoFetchOnPublish = u.CLISource, u.AutoFetchOnPublish
	set := func(dst *bool, v *bool) {
		if v != nil {
			*dst = *v
		}
	}
	set(&out.AllowTenantOverride, u.AllowTenantOverride)
	set(&out.CompatibleFallback, u.CompatibleFallback)
	set(&out.GCUnreferencedObjects, u.GCUnreferencedObjects)
	set(&out.FetchVerifiedOnly, u.FetchVerifiedOnly)
	set(&out.FailOnNoncompliantImage, u.FailOnNoncompliantImage)
	if u.StartWait != nil {
		out.StartWait = *u.StartWait
	}
	if u.StartWaitSeconds != nil {
		out.StartWaitSeconds = *u.StartWaitSeconds
	}
	return out
}

// PackageMode 报告实例是否改用制品。
func (s AgentPackageSettings) PackageMode() bool { return s.CLISource == AgentCLISourcePackage }

// ErrAgentPackagesNeedObjectStorage 表示部署没有配置对象存储，不能把 Agent CLI 来源改为 package（待确认第 276 项）：制品的
// 拉取、上传与下发都需要对象存储，否则开关不起作用。
var ErrAgentPackagesNeedObjectStorage = errors.New("agent packages need object storage, which is not configured in this deployment")

// AgentPackagesIneffectiveNoObjectStorage 是开关为 package 却不起作用的原因：部署没有配置对象存储（例如设置之后去掉了配置）。
const AgentPackagesIneffectiveNoObjectStorage = "object_storage_not_configured"

// CheckChange 校验从 prev 改为 s 是否允许（第 276 项）：没有对象存储时不能改为 package；已经是 package 时（对象存储是之后
// 去掉的）仍可保存其他设置，由 Effective 提示不起作用。
func (s AgentPackageSettings) CheckChange(prev AgentPackageSettings, objectStorage bool) error {
	if s.PackageMode() && !prev.PackageMode() && !objectStorage {
		return ErrAgentPackagesNeedObjectStorage
	}
	return nil
}

// Effective 报告设置是否实际生效；不生效时返回原因（AgentPackagesIneffective*）。image 总是生效。
func (s AgentPackageSettings) Effective(objectStorage bool) (bool, string) {
	if s.PackageMode() && !objectStorage {
		return false, AgentPackagesIneffectiveNoObjectStorage
	}
	return true, ""
}

// RuntimeFeatureAgentPackages 表示 Runtime 镜像的包装脚本支持制品（OPENGENT_AGENT_HOME_<KEY>），控制面只给声明了它的
// Runtime 下发制品；旧镜像一律使用镜像 CLI。
const RuntimeFeatureAgentPackages = "agent-packages"

// AgentPackageAgents 是声明 agent-packages 的 Runtime 镜像中带有包装脚本、可以改用制品的内置 Agent。
var AgentPackageAgents = []string{"claude-code", "codex"}

// TargetSupportsAgentPackages 报告执行目标能否挂载制品：Docker 与 SSH 节点用节点缓存只读挂载（待确认第 246 项）；K8s
// 与沙箱平台不支持，实例使用镜像 CLI（第 247 项）。
func TargetSupportsAgentPackages(targetType string) bool {
	return targetType == "docker" || targetType == "ssh"
}

// AgentPackageEnvName 返回包装脚本读取的制品目录变量名，例如 claude-code → OPENGENT_AGENT_HOME_CLAUDE_CODE。
func AgentPackageEnvName(agent string) string {
	return "OPENGENT_AGENT_HOME_" + strings.ToUpper(strings.ReplaceAll(agent, "-", "_"))
}

// 制品没有用上的原因（实例警告 agent_package_unavailable 的 reason）。
const (
	// AgentPackageNoVersion：没有可用的发布版本（租户通道上没有发布版本，固定的版本不存在）。
	AgentPackageNoVersion = "no_version"
	// AgentPackageIncompatible：解析出的版本与实例的 Runtime 版本不兼容。
	AgentPackageIncompatible = "incompatible"
	// AgentPackageNotFetched：解析出的版本还没有就绪的制品。
	AgentPackageNotFetched = "not_fetched"
	// AgentPackageNotInstalled：节点没有把制品挂进实例（下载、校验失败或超时、节点平台没有制品），Runtime Agent 报告缺失。
	AgentPackageNotInstalled = "not_installed"
)

// AgentPackageSkipWarns 报告没有改用制品时是否发出实例警告（待确认第 271 项）：只有确实期望使用制品——解析出了发布版本
// （不兼容、未拉取、节点没有挂载），或租户固定了版本——而没有用上时才提示；这个 Agent 没有任何可用的发布版本且租户没有
// 固定版本（no_version）时静默使用镜像 CLI，避免刚开启制品、还没有发布版本的平台每次启动都提示。
func AgentPackageSkipWarns(reason string, tenantPinned bool) bool {
	return reason != AgentPackageNoVersion || tenantPinned
}

// BuiltinAgentVersion 返回租户对内置 Agent 实际使用的版本（待确认第 249 项）：固定的版本已发布或已弃用时使用它；固定的版本
// 被拉黑或不存在时退回通道推荐版本（PRD §9.5"拉黑后强制升级到推荐版本"）；否则取租户通道（stable / beta）上最新发布的
// 版本，beta 通道没有发布版本时取 stable。versions 按创建时间倒序。没有可用版本时返回零值。
func BuiltinAgentVersion(versions []AgentVersionRef, pinnedID, channel string) AgentVersionRef {
	if pinnedID != "" {
		for _, v := range versions {
			if v.ID == pinnedID && (v.Status == AgentVersionPublished || v.Status == AgentVersionDeprecated) {
				return v
			}
		}
	}
	pick := func(ch string) (AgentVersionRef, bool) {
		for _, v := range versions {
			if v.Status == AgentVersionPublished && v.Channel == ch {
				return v, true
			}
		}
		return AgentVersionRef{}, false
	}
	if channel == "beta" {
		if v, ok := pick("beta"); ok {
			return v
		}
	}
	v, _ := pick("stable")
	return v
}

// versionOf 解析版本号（忽略 rt- 等字母前缀，例如 rt-1.3.0 → 1.3.0）。
func versionOf(v string) (*semver.Version, error) {
	v = strings.TrimSpace(v)
	if i := strings.IndexFunc(v, func(r rune) bool { return r >= '0' && r <= '9' }); i > 0 && strings.HasSuffix(v[:i], "-") {
		v = v[i:]
	}
	return semver.NewVersion(v)
}

// constraintOf 解析版本约束（忽略其中的 rt- 前缀）。
func constraintOf(c string) (*semver.Constraints, error) {
	return semver.NewConstraint(strings.ReplaceAll(strings.TrimSpace(c), "rt-", ""))
}

// AgentVersionCompatible 判断 Agent 版本与 Runtime 版本是否兼容（待确认第 250 项）：Agent 版本的 compatibleRuntime 约束
// Runtime 版本，Runtime 的 agentConstraint（agent_constraints[<agent>]）约束 Agent 版本。空约束不限制；约束或版本无法解析时
// 视为不兼容。
func AgentVersionCompatible(agentVersion, compatibleRuntime, runtimeVersion, agentConstraint string) bool {
	check := func(constraint, version string) bool {
		if strings.TrimSpace(constraint) == "" {
			return true
		}
		c, err := constraintOf(constraint)
		if err != nil {
			return false
		}
		v, err := versionOf(version)
		if err != nil {
			return false
		}
		return c.Check(v)
	}
	return check(compatibleRuntime, runtimeVersion) && check(agentConstraint, agentVersion)
}

// AgentPackagePlanInput 是解析一个内置 Agent 的制品所需的事实。
type AgentPackagePlanInput struct {
	// Version 是租户实际使用的版本（BuiltinAgentVersion），ID 为空表示没有。
	Version           AgentVersionRef
	CompatibleRuntime string
	RuntimeVersion    string
	AgentConstraint   string
	// ReadyPlatforms 是该版本已就绪制品的平台。
	ReadyPlatforms []string
}

// PlanAgentPackage 判断 Agent 能否改用制品；不能时返回原因（AgentPackage*）。判断顺序：版本 → 兼容性 → 制品。
func PlanAgentPackage(in AgentPackagePlanInput) (bool, string) {
	switch {
	case in.Version.ID == "":
		return false, AgentPackageNoVersion
	case !AgentVersionCompatible(in.Version.Version, in.CompatibleRuntime, in.RuntimeVersion, in.AgentConstraint):
		return false, AgentPackageIncompatible
	case len(in.ReadyPlatforms) == 0:
		return false, AgentPackageNotFetched
	}
	return true, ""
}

// ErrTenantAgentBuiltinEnable 表示内置 Agent 不能停用（恒为启用）。
var ErrTenantAgentBuiltinEnable = errors.New("builtin agents are always enabled; they can only be pinned to a version or follow a channel")

// ValidateTenantAgentUpdate 校验租户对 Agent 的修改：内置 Agent 不能启用 / 停用，但可以固定版本与选择通道（制品模式下生效）；
// 固定的版本必须已发布（pinnedStatus 为空表示不固定）。
func ValidateTenantAgentUpdate(kind string, enabledChanged bool, pinnedStatus, channel string) error {
	if kind != AgentKindACP && enabledChanged {
		return ErrTenantAgentBuiltinEnable
	}
	if kind == AgentKindACP && channel != "" {
		return errors.New("ACP agents follow the stable channel; pin a version instead")
	}
	if channel != "" && !slices.Contains([]string{"stable", "beta"}, channel) {
		return ErrInvalidChannel
	}
	if pinnedStatus != "" && pinnedStatus != AgentVersionPublished {
		return ErrPinnedVersionNotPublished
	}
	return nil
}
