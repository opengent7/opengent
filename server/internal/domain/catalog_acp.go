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

const (
	AgentKindBuiltin = "builtin"
	AgentKindACP     = "acp"
)

type ACPSpec struct {
	RegistryID string   `json:"registry_id"`
	NPMPackage string   `json:"npm_package,omitempty"`
	Args       []string `json:"args"`
	// auth_required 时唯一允许的认证方式（仅限 API Key，禁个人订阅登录）。
	AuthMethodID      string `json:"auth_method_id"`
	ModelProviderType string `json:"model_provider_type"`
	Wrapper           string `json:"wrapper"`
}

type BinaryPackage struct {
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Command string `json:"command"`
}

type AgentPackages struct {
	NPM       string                   `json:"npm,omitempty"`
	Integrity string                   `json:"integrity,omitempty"`
	Binary    map[string]BinaryPackage `json:"binary,omitempty"`
}

func (p AgentPackages) Empty() bool {
	return p.NPM == "" && p.Integrity == "" && len(p.Binary) == 0
}

var BinaryPlatforms = []string{"linux-x64", "linux-arm64"}

var (
	ErrPackagesRequired          = errors.New("ACP agent versions must pin packages (npm with integrity, or binary with sha256)")
	ErrPackagesNotAllowed        = errors.New("builtin agents are preinstalled in the runtime image; packages are not accepted")
	ErrPackagesAmbiguous         = errors.New("packages must specify exactly one of npm or binary")
	ErrInvalidNPMSpec            = errors.New("npm must be <package>@<version> matching the agent's package and this version")
	ErrInvalidIntegrity          = errors.New("integrity must be the npm dist.integrity value, sha512-<base64>")
	ErrInvalidBinaryPlatform     = errors.New("binary platform must be linux-x64 or linux-arm64")
	ErrInvalidBinaryURL          = errors.New("binary url must be an absolute https URL")
	ErrInvalidSHA256             = errors.New("sha256 must be 64 lowercase hex characters")
	ErrInvalidBinaryCommand      = errors.New("command must be a relative path inside the archive")
	ErrPinnedVersionNotPublished = errors.New("only a published version can be pinned")
	ErrACPEnabledByDefault       = errors.New("ACP agents are enabled per tenant and cannot be enabled by default")
)

var (
	npmNamePattern   = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)
	integrityPattern = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)
	sha256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// npm 须精确匹配包名与版本号，拒绝范围与标签以保证可复现。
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

type AgentVersionRef struct {
	ID      string
	Version string
	Status  string
	Channel string
}

// 要求 versions 按创建时间倒序；固定版本被拉黑返回空串，不自动降级。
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

func TenantAgentEnabled(kind string, configured, enabled bool) bool {
	if kind != AgentKindACP {
		return true
	}
	return configured && enabled
}

const RuntimeFeatureACPPrefix = "acp:"

var ACPRuntimeFeatures = []string{RuntimeFeatureACPPrefix + "qwen-code"}

func ACPRuntimeFeature(key string) string { return RuntimeFeatureACPPrefix + key }

const (
	ACPSkipRuntimeUnsupported   = "runtime_unsupported"
	ACPSkipNoVersion            = "no_version"
	ACPSkipModelProviderMissing = "model_provider_missing"
)

type ACPDeliveryInput struct {
	Key                  string
	Enabled              bool
	RuntimeFeatures      []string
	Version              string
	Packages             AgentPackages
	RequiredProviderType string
	ProviderTypes        []string
}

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
