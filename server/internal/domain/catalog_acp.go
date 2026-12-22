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
	RegistryID        string   `json:"registry_id"`
	NPMPackage        string   `json:"npm_package,omitempty"`
	Args              []string `json:"args"`
	AuthMethodID      string   `json:"auth_method_id"`
	ModelProviderType string   `json:"model_provider_type"`
	Wrapper           string   `json:"wrapper"`
}

func (s ACPSpec) DefaultProtocol() string {
	return ACPGatewayProtocol(s.ModelProviderType)
}

func (s ACPSpec) SupportedProtocols() []string {
	if proto := s.DefaultProtocol(); proto != "" {
		return []string{proto}
	}
	return nil
}

type ACPDefinition struct {
	Key               string
	DisplayName       string
	RegistryID        string
	NPMPackage        string
	Args              []string
	AuthMethodID      string
	ModelProviderType string
	Wrapper           string
	EnvBaseURL        string
	EnvAPIKey         string
	EnvModel          string
}

func (d ACPDefinition) EnvNames() []string {
	out := make([]string, 0, 3)
	for _, k := range []string{d.EnvBaseURL, d.EnvAPIKey, d.EnvModel} {
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

func (d ACPDefinition) ModelID(model string) string {
	authMethod := d.AuthMethodID
	if authMethod == "" {
		authMethod = "openai"
	}
	return "$runtime|" + authMethod + "|" + model + "(" + authMethod + ")"
}

//nolint:gosec // EnvAPIKey stores environment variable name, not a credential.
var acpCatalog = []ACPDefinition{
	{
		Key:               QwenCodeKey,
		DisplayName:       "Qwen Code",
		RegistryID:        QwenCodeKey,
		NPMPackage:        "@qwen-code/qwen-code",
		Args:              []string{"--acp"},
		AuthMethodID:      "openai",
		ModelProviderType: "openai",
		Wrapper:           "/opt/opengent/bin/qwen",
		EnvBaseURL:        "OPENGENT_QWEN_BASE_URL",
		EnvAPIKey:         "OPENGENT_QWEN_API_KEY",
		EnvModel:          "OPENGENT_QWEN_MODEL",
	},
}

func cloneACPDefinition(d ACPDefinition) ACPDefinition {
	d.Args = slices.Clone(d.Args)
	return d
}

func ACPCatalog() []ACPDefinition {
	out := make([]ACPDefinition, len(acpCatalog))
	for i, d := range acpCatalog {
		out[i] = cloneACPDefinition(d)
	}
	return out
}

func LookupACPDefinition(key string) (ACPDefinition, bool) {
	k := strings.TrimSpace(key)
	if k == "" {
		return ACPDefinition{}, false
	}
	for _, d := range acpCatalog {
		if d.Key == k || d.RegistryID == k {
			return cloneACPDefinition(d), true
		}
	}
	return ACPDefinition{}, false
}

func ACPGatewayProtocol(providerType string) string {
	if strings.TrimSpace(providerType) == "anthropic" {
		return GatewayProtocolAnthropic
	}
	return GatewayProtocolChat
}

type BinaryPackage struct {
	URL     string `json:"url"`
	SHA256  string `json:"sha256,omitempty"`
	SHA512  string `json:"sha512,omitempty"`
	Command string `json:"command"`
}

type PlatformNPMPackage struct {
	NPM       string `json:"npm"`
	Integrity string `json:"integrity"`
}

type AgentPackages struct {
	NPM              string                          `json:"npm,omitempty"`
	Integrity        string                          `json:"integrity,omitempty"`
	PlatformPackages map[string][]PlatformNPMPackage `json:"platform_packages,omitempty"`
	Binary           map[string]BinaryPackage        `json:"binary,omitempty"`
}

func (p AgentPackages) Empty() bool {
	return p.NPM == "" && p.Integrity == "" && len(p.PlatformPackages) == 0 && len(p.Binary) == 0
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
	ErrInvalidSHA256             = errors.New("sha256 (64 lowercase hex) or sha512 (128 lowercase hex) is required")
	ErrInvalidSHA512             = errors.New("sha512 must be 128 lowercase hex characters")
	ErrAgentNPMNotAllowed        = errors.New("this agent only accepts binary packages")
	ErrInvalidBinaryCommand      = errors.New("command must be a relative path inside the archive")
	ErrInvalidPlatformPackage    = errors.New("platform_packages must map linux-x64 or linux-arm64 to valid <package>@<version> entries with sha512 integrity")
	ErrPinnedVersionNotPublished = errors.New("only a published version can be pinned")
	ErrACPEnabledByDefault       = errors.New("ACP agents are enabled per tenant and cannot be enabled by default")
)

var (
	npmNamePattern   = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)
	integrityPattern = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)
	sha256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sha512HexPattern = regexp.MustCompile(`^[0-9a-f]{128}$`)
)

func NormalizeAgentPackages(kind string, spec *ACPSpec, version string, in AgentPackages) (AgentPackages, error) {
	npmPkg := ""
	if spec != nil {
		npmPkg = spec.NPMPackage
	}
	return NormalizeAgentPackagesForSource(kind, npmPkg, version, in)
}

func NormalizeAgentPackagesForDefinition(kind, expectedNPMPkg string, binaryOnly bool, version string, in AgentPackages) (AgentPackages, error) {
	if binaryOnly && (in.NPM != "" || in.Integrity != "" || len(in.PlatformPackages) > 0) {
		return AgentPackages{}, ErrAgentNPMNotAllowed
	}
	return NormalizeAgentPackagesForSource(kind, expectedNPMPkg, version, in)
}

func NormalizeAgentPackagesForSource(kind, expectedNPMPkg, version string, in AgentPackages) (AgentPackages, error) {
	if in.Empty() {
		if kind == AgentKindACP {
			return AgentPackages{}, ErrPackagesRequired
		}
		return AgentPackages{}, nil
	}
	hasNPM := in.NPM != "" || in.Integrity != "" || len(in.PlatformPackages) > 0
	if hasNPM == (len(in.Binary) > 0) {
		return AgentPackages{}, ErrPackagesAmbiguous
	}
	if hasNPM {
		npm := strings.TrimSpace(in.NPM)
		at := strings.LastIndex(npm, "@")
		if at <= 0 || npm[at+1:] != version || !npmNamePattern.MatchString(npm[:at]) {
			return AgentPackages{}, ErrInvalidNPMSpec
		}
		if expectedNPMPkg != "" && npm[:at] != expectedNPMPkg {
			return AgentPackages{}, ErrInvalidNPMSpec
		}
		integrity := strings.TrimSpace(in.Integrity)
		if !integrityPattern.MatchString(integrity) {
			return AgentPackages{}, ErrInvalidIntegrity
		}
		out := AgentPackages{NPM: npm, Integrity: integrity}
		if len(in.PlatformPackages) > 0 {
			ppOut := make(map[string][]PlatformNPMPackage, len(in.PlatformPackages))
			for platform, items := range in.PlatformPackages {
				if !slices.Contains(BinaryPlatforms, platform) {
					return AgentPackages{}, fmt.Errorf("%w: %q", ErrInvalidPlatformPackage, platform)
				}
				if len(items) == 0 {
					continue
				}
				if len(items) > 8 {
					return AgentPackages{}, ErrInvalidPlatformPackage
				}
				normItems := make([]PlatformNPMPackage, 0, len(items))
				for _, item := range items {
					specStr := strings.TrimSpace(item.NPM)
					pAt := strings.LastIndex(specStr, "@")
					if pAt <= 0 || !npmNamePattern.MatchString(specStr[:pAt]) || ValidateVersion(specStr[pAt+1:]) != nil {
						return AgentPackages{}, ErrInvalidPlatformPackage
					}
					pInt := strings.TrimSpace(item.Integrity)
					if !integrityPattern.MatchString(pInt) {
						return AgentPackages{}, ErrInvalidPlatformPackage
					}
					normItems = append(normItems, PlatformNPMPackage{NPM: specStr, Integrity: pInt})
				}
				ppOut[platform] = normItems
			}
			if len(ppOut) > 0 {
				out.PlatformPackages = ppOut
			}
		}
		return out, nil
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
		sum256 := strings.TrimSpace(b.SHA256)
		sum512 := strings.TrimSpace(b.SHA512)
		if sum256 == "" && sum512 == "" {
			return AgentPackages{}, fmt.Errorf("%w (%s)", ErrInvalidSHA256, platform)
		}
		if sum256 != "" && !sha256Pattern.MatchString(sum256) {
			return AgentPackages{}, fmt.Errorf("%w (%s)", ErrInvalidSHA256, platform)
		}
		if sum512 != "" && !sha512HexPattern.MatchString(sum512) {
			return AgentPackages{}, fmt.Errorf("%w (%s)", ErrInvalidSHA512, platform)
		}
		cmd := strings.TrimSpace(b.Command)
		if !validRelativePath(cmd) {
			return AgentPackages{}, fmt.Errorf("%w (%s)", ErrInvalidBinaryCommand, platform)
		}
		out.Binary[platform] = BinaryPackage{URL: u.String(), SHA256: sum256, SHA512: sum512, Command: cmd}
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

func EffectiveAgentVersion(versions []AgentVersionRef, pinnedID string) string {
	if pinnedID != "" {
		for _, v := range versions {
			if v.ID == pinnedID {
				if v.Status == AgentVersionPublished {
					return v.Version
				}
				return ""
			}
		}
		return ""
	}
	var best string
	for _, v := range versions {
		if v.Status != AgentVersionPublished || v.Channel != "stable" {
			continue
		}
		if best == "" || CompareAgentVersionStringsDesc(v.Version, best) < 0 {
			best = v.Version
		}
	}
	return best
}

func TenantAgentEnabled(kind string, configured, enabled bool) bool {
	if kind != AgentKindACP {
		return true
	}
	return configured && enabled
}

const RuntimeFeatureACPPrefix = "acp:"

var ACPRuntimeFeatures = buildACPRuntimeFeatures()

func buildACPRuntimeFeatures() []string {
	out := make([]string, 0, len(acpCatalog))
	for _, d := range acpCatalog {
		out = append(out, ACPRuntimeFeature(d.Key))
	}
	return out
}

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
