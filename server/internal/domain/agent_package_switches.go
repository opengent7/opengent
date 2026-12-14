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

const (
	TenantAgentCLISourceInherit = "inherit"
)

const (
	TenantCompatibleFallbackInherit  = "inherit"
	TenantCompatibleFallbackEnabled  = "enabled"
	TenantCompatibleFallbackDisabled = "disabled"
)

type TenantAgentPackagePolicy struct {
	CLISource           string `json:"cli_source"`
	MemberVersionChoice bool   `json:"member_version_choice"`
	CompatibleFallback  string `json:"compatible_fallback"`
}

var (
	ErrInvalidTenantAgentCLISource        = errors.New("cli_source must be inherit, image, managed or package")
	ErrInvalidTenantCompatibleFallback    = errors.New("compatible_fallback must be inherit, enabled or disabled")
	ErrTenantAgentCLISourceNotOverridable = errors.New("the platform does not allow tenants to override the Agent CLI source")
)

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

func (p TenantAgentPackagePolicy) Validate() error {
	if !slices.Contains([]string{TenantAgentCLISourceInherit, AgentCLISourceImage, AgentCLISourceManaged, AgentCLISourcePackage}, p.CLISource) {
		return ErrInvalidTenantAgentCLISource
	}
	if !slices.Contains([]string{TenantCompatibleFallbackInherit, TenantCompatibleFallbackEnabled, TenantCompatibleFallbackDisabled}, p.CompatibleFallback) {
		return ErrInvalidTenantCompatibleFallback
	}
	return nil
}

func (p TenantAgentPackagePolicy) JSON() []byte {
	raw, _ := json.Marshal(p)
	return raw
}

type TenantAgentPackagePolicyUpdate struct {
	CLISource           *string
	MemberVersionChoice *bool
	CompatibleFallback  *string
}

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

// 保持原值或切回 inherit 不受平台收回覆盖权及对象存储限制。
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

func EffectiveAgentCLISource(platform AgentPackageSettings, tenant TenantAgentPackagePolicy) string {
	if platform.AllowTenantOverride && (tenant.CLISource == AgentCLISourceImage || tenant.CLISource == AgentCLISourceManaged || tenant.CLISource == AgentCLISourcePackage) {
		return tenant.CLISource
	}
	return platform.CLISource
}

func EffectiveCompatibleFallback(platform AgentPackageSettings, tenant TenantAgentPackagePolicy) bool {
	switch tenant.CompatibleFallback {
	case TenantCompatibleFallbackEnabled:
		return true
	case TenantCompatibleFallbackDisabled:
		return false
	}
	return platform.CompatibleFallback
}

var memberAgentVersionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)

var (
	ErrMemberAgentVersionAgent   = errors.New("this agent does not accept a member version choice")
	ErrMemberAgentVersionInvalid = errors.New("version must be a version number of at most 64 characters")
	ErrMemberVersionChoiceOff    = errors.New("the tenant does not let members choose agent versions")
)

var ManagedBuiltinAgentKeys = []string{"claude-code", "codex", "opencode", "pi", "antigravity"}

func NormalizeMemberAgentVersions(in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range in {
		if !slices.Contains(ManagedBuiltinAgentKeys, k) {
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

func MemberAgentVersionUsable(status string) bool {
	return status == AgentVersionPublished
}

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

// 按 semver 版本号取通道中兼容的最大已发布版本（D-146）；beta 无兼容发布时回退 stable。
func CompatibleChannelVersion(versions []AgentVersionRef, channel string, compatible func(AgentVersionRef) bool) AgentVersionRef {
	pick := func(ch string) (AgentVersionRef, bool) {
		var best AgentVersionRef
		found := false
		for _, v := range versions {
			if v.Status != AgentVersionPublished || v.Channel != ch || !compatible(v) {
				continue
			}
			if !found || CompareAgentVersionStringsDesc(v.Version, best.Version) < 0 {
				best, found = v, true
			}
		}
		return best, found
	}
	if channel == "beta" {
		if v, ok := pick("beta"); ok {
			return v
		}
	}
	v, _ := pick("stable")
	return v
}

var ErrArtifactVersionUnverified = errors.New("only verified versions can get artifacts on this platform (fetch_verified_only)")

func CheckArtifactVerified(status string, verifiedOnly bool) error {
	if verifiedOnly && !slices.Contains([]string{AgentVersionVerified, AgentVersionPublished, AgentVersionDeprecated}, status) {
		return ErrArtifactVersionUnverified
	}
	return nil
}

const (
	MemberVersionNotAppliedImage   = "cli_source_image"
	MemberVersionNotAppliedRuntime = "runtime_unsupported"
	MemberVersionNotAppliedTarget  = "target_unsupported"
)

// 判断顺序须与 AgentPackageDelivery / CLIOverrideDelivery 一致；空串表示生效。
// cli_source=managed 经通道 C 安装，适用于全部执行目标与 Runtime。
func MemberVersionNotApplied(cliSource string, objectStorage bool, runtimeFeatures []string, targetType string) string {
	if cliSource == AgentCLISourceManaged {
		return ""
	}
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

func MemberAgentVersionOptions(versions []AgentVersionRef, compatible func(AgentVersionRef) bool) []AgentVersionRef {
	out := []AgentVersionRef{}
	for _, v := range versions {
		if v.Status == AgentVersionPublished && compatible(v) {
			out = append(out, v)
		}
	}
	return out
}
