package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
)

const (
	AgentCLISourceImage   = "image"
	AgentCLISourcePackage = "package"
	AgentCLISourceManaged = "managed"
)

type AgentPackageSettings struct {
	CLISource               string `json:"cli_source"`
	AutoFetchOnPublish      bool   `json:"auto_fetch_on_publish"`
	AllowTenantOverride     bool   `json:"allow_tenant_override"`
	StartWait               string `json:"start_wait"`
	StartWaitSeconds        int    `json:"start_wait_seconds"`
	CompatibleFallback      bool   `json:"compatible_fallback"`
	GCUnreferencedObjects   bool   `json:"gc_unreferenced_objects"`
	FetchVerifiedOnly       bool   `json:"fetch_verified_only"`
	FailOnNoncompliantImage bool   `json:"fail_on_noncompliant_image"`
}

const (
	AgentPackageStartWaitBounded = "bounded"
	AgentPackageStartWaitAlways  = "always"
	AgentPackageStartWaitNever   = "never"
)

const (
	DefaultAgentPackageStartWaitSeconds = 180
	MinAgentPackageStartWaitSeconds     = 10
	MaxAgentPackageStartWaitSeconds     = 1800
)

var (
	ErrInvalidAgentPackageStartWait        = errors.New("start_wait must be bounded, always or never")
	ErrInvalidAgentPackageStartWaitSeconds = fmt.Errorf("start_wait_seconds must be between %d and %d", MinAgentPackageStartWaitSeconds, MaxAgentPackageStartWaitSeconds)
)

var ErrInvalidAgentCLISource = errors.New("cli_source must be image, managed or package")

func ParseAgentPackageSettings(raw []byte) (AgentPackageSettings, error) {
	var s AgentPackageSettings
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &s); err != nil {
			return s, fmt.Errorf("decode agent package settings: %w", err)
		}
	}
	return s.withDefaults(), s.withDefaults().Validate()
}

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

func (s AgentPackageSettings) Validate() error {
	if s.CLISource != AgentCLISourceImage && s.CLISource != AgentCLISourcePackage && s.CLISource != AgentCLISourceManaged {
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

func (s AgentPackageSettings) PackageMode() bool { return s.CLISource == AgentCLISourcePackage }

func (s AgentPackageSettings) ManagedMode() bool { return s.CLISource == AgentCLISourceManaged }

var ErrAgentPackagesNeedObjectStorage = errors.New("agent packages need object storage, which is not configured in this deployment")

const AgentPackagesIneffectiveNoObjectStorage = "object_storage_not_configured"

func (s AgentPackageSettings) CheckChange(prev AgentPackageSettings, objectStorage bool) error {
	if s.PackageMode() && !prev.PackageMode() && !objectStorage {
		return ErrAgentPackagesNeedObjectStorage
	}
	return nil
}

func (s AgentPackageSettings) Effective(objectStorage bool) (bool, string) {
	if s.PackageMode() && !objectStorage {
		return false, AgentPackagesIneffectiveNoObjectStorage
	}
	return true, ""
}

const RuntimeFeatureAgentPackages = "agent-packages"

var AgentPackageAgents = []string{"claude-code", "codex"}

func TargetSupportsAgentPackages(targetType string) bool {
	return targetType == "docker" || targetType == "ssh"
}

func AgentPackageEnvName(agent string) string {
	return "OPENGENT_AGENT_HOME_" + strings.ToUpper(strings.ReplaceAll(agent, "-", "_"))
}

const (
	AgentPackageNoVersion    = "no_version"
	AgentPackageIncompatible = "incompatible"
	AgentPackageNotFetched   = "not_fetched"
	AgentPackageNotInstalled = "not_installed"
)

func AgentPackageSkipWarns(reason string, tenantPinned bool) bool {
	return reason != AgentPackageNoVersion || tenantPinned
}

func BuiltinAgentVersion(versions []AgentVersionRef, pinnedID, channel string) AgentVersionRef {
	if pinnedID != "" {
		for _, v := range versions {
			if v.ID == pinnedID && v.Status == AgentVersionPublished {
				return v
			}
		}
	}
	pick := func(ch string) (AgentVersionRef, bool) {
		var best AgentVersionRef
		found := false
		for _, v := range versions {
			if v.Status != AgentVersionPublished || v.Channel != ch {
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

func versionOf(v string) (*semver.Version, error) {
	v = strings.TrimSpace(v)
	if i := strings.IndexFunc(v, func(r rune) bool { return r >= '0' && r <= '9' }); i > 0 && strings.HasSuffix(v[:i], "-") {
		v = v[i:]
	}
	return semver.NewVersion(v)
}

var runtimeOperandPrefix = regexp.MustCompile(`(^|[\s,=<>~^]|\|\|)rt-(v?[0-9xX*])`)

func constraintOf(c string) (*semver.Constraints, error) {
	return semver.NewConstraint(runtimeOperandPrefix.ReplaceAllString(strings.TrimSpace(c), "$1$2"))
}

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

type AgentPackagePlanInput struct {
	Version           AgentVersionRef
	CompatibleRuntime string
	RuntimeVersion    string
	AgentConstraint   string
	ReadyPlatforms    []string
}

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

var ErrTenantAgentBuiltinEnable = errors.New("builtin agents are always enabled; they can only be pinned to a version or follow a channel")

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
