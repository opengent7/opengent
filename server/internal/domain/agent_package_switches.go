package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Agent 制品的租户策略与解析开关（待确认第 243、249、250、252 项，2026-10-25 确认）：默认值保持已确认的行为。

// 租户 Agent CLI 来源（第 243 项）：inherit（默认）跟随平台；image / package 只在平台允许租户覆盖时生效。
const (
	TenantAgentCLISourceInherit = "inherit"
)

// 租户对"不兼容时回退到通道中兼容的版本"（第 250 项）的覆盖：inherit（默认）跟随平台。
const (
	TenantCompatibleFallbackInherit  = "inherit"
	TenantCompatibleFallbackEnabled  = "enabled"
	TenantCompatibleFallbackDisabled = "disabled"
)

// TenantAgentPackagePolicy 是租户的 Agent 制品策略（tenants.agent_package_policy，缺省键取默认值）。
type TenantAgentPackagePolicy struct {
	// CLISource 覆盖平台的 Agent CLI 来源：inherit（默认）、image、package。平台不允许覆盖时视为 inherit。
	CLISource string `json:"cli_source"`
	// MemberVersionChoice 为真时成员可以为自己的实例选择已发布的版本（第 249 项，PRD §9.5"成员选择"，默认关）。
	MemberVersionChoice bool `json:"member_version_choice"`
	// CompatibleFallback 覆盖平台的 compatible_fallback：inherit（默认）、enabled、disabled。
	CompatibleFallback string `json:"compatible_fallback"`
}

// 租户策略的校验错误。
var (
	ErrInvalidTenantAgentCLISource        = errors.New("cli_source must be inherit, image or package")
	ErrInvalidTenantCompatibleFallback    = errors.New("compatible_fallback must be inherit, enabled or disabled")
	ErrTenantAgentCLISourceNotOverridable = errors.New("the platform does not allow tenants to override the Agent CLI source")
)

// ParseTenantAgentPackagePolicy 解析租户策略；空值与缺省键取默认值。
func ParseTenantAgentPackagePolicy(raw []byte) (TenantAgentPackagePolicy, error) {
	var p TenantAgentPackagePolicy
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return p, fmt.Errorf("decode tenant agent package policy: %w", err)
		}
	}
	p = p.withDefaults()
	return p, p.Validate()
}

func (p TenantAgentPackagePolicy) withDefaults() TenantAgentPackagePolicy {
	if p.CLISource == "" {
		p.CLISource = TenantAgentCLISourceInherit
	}
	if p.CompatibleFallback == "" {
		p.CompatibleFallback = TenantCompatibleFallbackInherit
	}
	return p
}

// Validate 校验租户策略。
func (p TenantAgentPackagePolicy) Validate() error {
	if !slices.Contains([]string{TenantAgentCLISourceInherit, AgentCLISourceImage, AgentCLISourcePackage}, p.CLISource) {
		return ErrInvalidTenantAgentCLISource
	}
	if !slices.Contains([]string{TenantCompatibleFallbackInherit, TenantCompatibleFallbackEnabled, TenantCompatibleFallbackDisabled}, p.CompatibleFallback) {
		return ErrInvalidTenantCompatibleFallback
	}
	return nil
}

// JSON 返回存储用的 JSON。
func (p TenantAgentPackagePolicy) JSON() []byte {
	raw, _ := json.Marshal(p) // 只含字符串与布尔字段，不会失败
	return raw
}

// TenantAgentPackagePolicyUpdate 是修改租户策略的参数；nil 表示不修改。
type TenantAgentPackagePolicyUpdate struct {
	CLISource           *string
	MemberVersionChoice *bool
	CompatibleFallback  *string
}

// Apply 返回在 prev 上应用修改后的策略（未校验）。
func (u TenantAgentPackagePolicyUpdate) Apply(prev TenantAgentPackagePolicy) TenantAgentPackagePolicy {
	out := prev
	if u.CLISource != nil {
		out.CLISource = *u.CLISource
	}
	if u.MemberVersionChoice != nil {
		out.MemberVersionChoice = *u.MemberVersionChoice
	}
	if u.CompatibleFallback != nil {
		out.CompatibleFallback = *u.CompatibleFallback
	}
	return out.withDefaults()
}

// CheckChange 校验从 prev 改为 p 是否允许：把 Agent CLI 来源改为 image / package 要求平台允许租户覆盖；改为 package
// 还要求部署配置了对象存储（与平台开关相同，第 276 项）。保持原值（例如平台之后收回了覆盖权）不受限制。
func (p TenantAgentPackagePolicy) CheckChange(prev TenantAgentPackagePolicy, platform AgentPackageSettings, objectStorage bool) error {
	if p.CLISource == prev.CLISource || p.CLISource == TenantAgentCLISourceInherit {
		return nil
	}
	if !platform.AllowTenantOverride {
		return ErrTenantAgentCLISourceNotOverridable
	}
	if p.CLISource == AgentCLISourcePackage && !objectStorage {
		return ErrAgentPackagesNeedObjectStorage
	}
	return nil
}

// EffectiveAgentCLISource 返回租户实例实际使用的 Agent CLI 来源（第 243 项）：平台允许覆盖且租户选择了 image / package 时
// 取租户的选择，否则取平台设置。
func EffectiveAgentCLISource(platform AgentPackageSettings, tenant TenantAgentPackagePolicy) string {
	if platform.AllowTenantOverride && (tenant.CLISource == AgentCLISourceImage || tenant.CLISource == AgentCLISourcePackage) {
		return tenant.CLISource
	}
	return platform.CLISource
}

// EffectiveCompatibleFallback 返回租户是否在不兼容时回退到通道中兼容的版本（第 250 项）：租户覆盖优先，否则取平台设置。
func EffectiveCompatibleFallback(platform AgentPackageSettings, tenant TenantAgentPackagePolicy) bool {
	switch tenant.CompatibleFallback {
	case TenantCompatibleFallbackEnabled:
		return true
	case TenantCompatibleFallbackDisabled:
		return false
	}
	return platform.CompatibleFallback
}

// ---------- 成员选择版本（第 249 项） ----------

// MaxMemberAgentVersions 是实例上成员选择版本的条目上限（每个可以改用制品的内置 Agent 一项）。
var MaxMemberAgentVersions = len(AgentPackageAgents)

var memberAgentVersionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)

// 成员选择版本的校验错误。
var (
	ErrMemberAgentVersionAgent   = errors.New("only claude-code and codex accept a member version choice")
	ErrMemberAgentVersionInvalid = errors.New("version must be a version number of at most 64 characters")
	ErrMemberVersionChoiceOff    = errors.New("the tenant does not let members choose agent versions")
)

// NormalizeMemberAgentVersions 校验成员为实例选择的版本：键是可以改用制品的内置 Agent，值是版本号；空值表示不选择（删除该项）。
// 返回去掉空值后的结果。
func NormalizeMemberAgentVersions(in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range in {
		if !slices.Contains(AgentPackageAgents, k) {
			return nil, fmt.Errorf("%w: %q", ErrMemberAgentVersionAgent, k)
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if !memberAgentVersionPattern.MatchString(v) {
			return nil, fmt.Errorf("%w: %q", ErrMemberAgentVersionInvalid, v)
		}
		out[k] = v
	}
	return out, nil
}

// ParseMemberAgentVersions 解析实例存储的成员选择（agent_instances.agent_versions）；无法解析时返回空。
func ParseMemberAgentVersions(raw []byte) map[string]string {
	out := map[string]string{}
	if len(raw) == 0 {
		return out
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return out
	}
	maps.Copy(out, m)
	return out
}

// MemberAgentVersionUsable 报告成员选择的版本能否使用：已发布（选择时）或之后被弃用；被拉黑或不存在时不能使用。
func MemberAgentVersionUsable(status string) bool {
	return status == AgentVersionPublished || status == AgentVersionDeprecated
}

// ResolveBuiltinAgentVersion 返回实例对内置 Agent 实际使用的版本（第 249 项）：成员选择了可用的版本时使用它，否则按租户的
// 固定版本与通道（BuiltinAgentVersion）。memberVersion 为空表示没有选择或租户不允许成员选择。
func ResolveBuiltinAgentVersion(versions []AgentVersionRef, memberVersion, pinnedID, channel string) AgentVersionRef {
	if memberVersion != "" {
		for _, v := range versions {
			if v.Version == memberVersion && MemberAgentVersionUsable(v.Status) {
				return v
			}
		}
	}
	return BuiltinAgentVersion(versions, pinnedID, channel)
}

// CompatibleChannelVersion 返回通道中满足 compatible 的最新发布版本（第 250 项）：beta 通道没有兼容的版本时取 stable，与
// BuiltinAgentVersion 的通道规则一致。versions 按创建时间倒序。没有时返回零值。
func CompatibleChannelVersion(versions []AgentVersionRef, channel string, compatible func(AgentVersionRef) bool) AgentVersionRef {
	pick := func(ch string) (AgentVersionRef, bool) {
		for _, v := range versions {
			if v.Status == AgentVersionPublished && v.Channel == ch && compatible(v) {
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

// ---------- 只允许为已验证的版本拉取制品（第 252 项） ----------

// ErrArtifactVersionUnverified 表示平台开关 fetch_verified_only 打开时版本还没有通过验证。
var ErrArtifactVersionUnverified = errors.New("only verified versions can get artifacts on this platform (fetch_verified_only)")

// CheckArtifactVerified 校验版本能否拉取或上传制品：开关打开时要求 verified、published 或 deprecated。
func CheckArtifactVerified(status string, verifiedOnly bool) error {
	if verifiedOnly && !slices.Contains([]string{AgentVersionVerified, AgentVersionPublished, AgentVersionDeprecated}, status) {
		return ErrArtifactVersionUnverified
	}
	return nil
}

// ---------- 成员选择版本的界面数据（第 249、321 项） ----------

// 成员的版本选择对实例不起作用的原因（getInstanceAgentVersions 的 not_applied_reason）。
const (
	// MemberVersionNotAppliedImage：实例使用镜像中的 CLI（Agent CLI 来源为 image，或部署没有配置对象存储）。
	MemberVersionNotAppliedImage = "cli_source_image"
	// MemberVersionNotAppliedRuntime：实例的 Runtime 版本没有声明 agent-packages。
	MemberVersionNotAppliedRuntime = "runtime_unsupported"
	// MemberVersionNotAppliedTarget：机器不能挂载制品（K8s、沙箱平台）。
	MemberVersionNotAppliedTarget = "target_unsupported"
)

// MemberVersionNotApplied 返回成员的版本选择对实例不起作用的原因，起作用时返回空串。判断顺序与制品解析
// （AgentPackageDelivery.resolve）一致：Agent CLI 来源、Runtime 特性、目标类型。
func MemberVersionNotApplied(cliSource string, objectStorage bool, runtimeFeatures []string, targetType string) string {
	switch {
	case cliSource != AgentCLISourcePackage || !objectStorage:
		return MemberVersionNotAppliedImage
	case !slices.Contains(runtimeFeatures, RuntimeFeatureAgentPackages):
		return MemberVersionNotAppliedRuntime
	case !TargetSupportsAgentPackages(targetType):
		return MemberVersionNotAppliedTarget
	}
	return ""
}

// MemberAgentVersionOptions 返回成员可以选择的版本：已发布并满足 compatible（与实例下次启动的 Runtime 兼容），保持
// versions 的顺序（按创建时间倒序）。
func MemberAgentVersionOptions(versions []AgentVersionRef, compatible func(AgentVersionRef) bool) []AgentVersionRef {
	out := []AgentVersionRef{}
	for _, v := range versions {
		if v.Status == AgentVersionPublished && compatible(v) {
			out = append(out, v)
		}
	}
	return out
}
