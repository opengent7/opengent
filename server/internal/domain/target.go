package domain

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

const NodeOfflineGrace = 2 * time.Minute

const (
	NodePending  = "pending"
	NodeReady    = "ready"
	NodeNotReady = "not_ready"
)

var (
	ErrUnsupportedTargetType = errors.New("target type must be docker, kubernetes, ssh or sandbox")
	ErrInvalidSandboxLevel   = errors.New("sandbox level must be standard, gvisor or kata")
	ErrInvalidVisibility     = errors.New("visibility must be tenant or projects; projects requires at least one project")
	ErrTargetHasNodes        = errors.New("remove all nodes before deleting the target")
)

func ValidateTargetType(t string) error {
	switch t {
	case "docker", "kubernetes", "sandbox", "ssh":
		return nil
	}
	return ErrUnsupportedTargetType
}

const (
	SandboxDriverOpenSandbox = "opensandbox"
	SandboxDriverE2B         = "e2b"
	SandboxDriverCubeSandbox = "cubesandbox"
	SandboxDriverSpace       = "space"
	SandboxDriverVercel      = "vercel"
	SandboxDriverDaytona     = "daytona"
	SandboxSelfHosted        = "self-hosted"
	SandboxSaaS              = "saas"
	SandboxEgressSandbox     = "sandbox"
	SandboxEgressCluster     = "cluster"
)

func SandboxUsesTrafficURL(driver string) bool {
	d, ok := LookupSandboxDriverDescriptor(driver)
	return ok && d.UsesTrafficURL
}

type SandboxTarget struct {
	Driver, Hosting, Endpoint, Region, DataProcessor string
	MaxConcurrency                                   int32
	Acknowledged                                     bool
	SandboxURL                                       string
	EgressPolicy                                     string
	PlatformEntry                                    string
	PlatformEntryMigration                           string
	Options                                          map[string]string
	Settings                                         SandboxTargetSettingsPatch
}

func (t SandboxTarget) ResolvedSettings() SandboxTargetSettings {
	s, err := DefaultSandboxTargetSettings().Apply(t.Driver, t.Settings)
	if err != nil {
		return DefaultSandboxTargetSettings()
	}
	return s
}

const (
	PlatformEntryDirect = "direct"
	PlatformEntryRelay  = "relay"
)

var ErrInvalidPlatformEntry = errors.New("platform_entry must be direct or relay")

func ValidatePlatformEntry(e string) error {
	switch e {
	case "", PlatformEntryDirect, PlatformEntryRelay:
		return nil
	}
	return ErrInvalidPlatformEntry
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func NonPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !ip.IsValid() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() || cgnat.Contains(ip)
}

var (
	ErrInvalidSandboxDriver     = errors.New("driver must be opensandbox, e2b, cubesandbox, space, vercel or daytona")
	ErrInvalidSandboxHosting    = errors.New("hosting must be self-hosted or saas; opensandbox, cubesandbox and space are self-hosted only; vercel and daytona are saas only")
	ErrSandboxSaaSPlainHTTP     = errors.New("vercel and daytona endpoints must use https")
	ErrInvalidSandboxEndpoint   = errors.New("endpoint must be an http(s) URL without credentials, query parameters, or fragments")
	ErrSandboxSaaSLabels        = errors.New("saas hosting requires region and data_processor, and acknowledge_data_processing must be true")
	ErrInvalidConcurrency       = errors.New("max_concurrency must be between 1 and 10000")
	ErrInvalidSandboxURL        = errors.New("sandbox_url must be an http(s) URL without credentials, query parameters, or fragments and is only used by e2b, cubesandbox or space")
	ErrSandboxPlainHTTP         = errors.New("e2b, cubesandbox and space platforms must use https unless reached at a private IP address")
	ErrInvalidEgressPolicy      = errors.New("egress_policy must be sandbox or cluster; cluster is only for opensandbox")
	ErrSandboxRegionTooLong     = fmt.Errorf("region must be at most %d characters", MaxSandboxRegionLength)
	ErrSandboxProcessorTooLong  = fmt.Errorf("data_processor must be at most %d characters", MaxSandboxDataProcessorLength)
	ErrSandboxEndpointForbidden = fmt.Errorf("endpoint must not point to a cloud metadata, link-local or reserved address: %w", egress.ErrForbiddenDestination)
	ErrSandboxURLForbidden      = fmt.Errorf("sandbox_url must not point to a cloud metadata, link-local or reserved address: %w", egress.ErrForbiddenDestination)
)

const (
	MaxSandboxRegionLength        = 100
	MaxSandboxDataProcessorLength = 200
)

func SandboxHostings(driver string) []string {
	d, ok := LookupSandboxDriverDescriptor(driver)
	if !ok {
		return nil
	}
	return d.Hostings
}

var sandboxOptionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)

var sandboxAddressingOptionSpecs = map[string]map[string]bool{
	SandboxDriverVercel:  {"team_id": true, "project_id": true, "region": false},
	SandboxDriverDaytona: {"region": false},
}

func sandboxOptionSpecFor(driver string) (map[string]bool, bool) {
	desc, ok := LookupSandboxDriverDescriptor(driver)
	if !ok {
		return nil, false
	}
	spec := map[string]bool{}
	if desc.SupportsSessionCap {
		spec[SandboxOptionSessionCap] = false
	}
	for k, required := range sandboxAddressingOptionSpecs[driver] {
		spec[k] = required
	}
	return spec, true
}

var ErrInvalidSandboxOptions = errors.New("invalid sandbox options")

const SandboxOptionSessionCap = "session_cap"

const MaxSandboxSessionCap = 720 * time.Hour

func ParseSandboxSessionCap(v string) (time.Duration, error) {
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || (d > 0 && d < time.Minute) || d > MaxSandboxSessionCap {
		return 0, fmt.Errorf("%w: option %s must be 0 (no cap) or a duration between 1m and 720h, such as 24h or 90m",
			ErrInvalidSandboxOptions, SandboxOptionSessionCap)
	}
	return d, nil
}

func ValidateSandboxOptions(driver string, opts map[string]string) error {
	spec, ok := sandboxOptionSpecFor(driver)
	if !ok {
		return ErrInvalidSandboxDriver
	}
	for k, v := range opts {
		if _, ok := spec[k]; !ok {
			return fmt.Errorf("%w: %s does not accept option %q", ErrInvalidSandboxOptions, driver, k)
		}
		if !sandboxOptionRE.MatchString(v) {
			return fmt.Errorf("%w: option %s must be 1-100 letters, digits, '_', '.' or '-'", ErrInvalidSandboxOptions, k)
		}
		if k == SandboxOptionSessionCap {
			if _, err := ParseSandboxSessionCap(v); err != nil {
				return err
			}
		}
	}
	for k, required := range spec {
		if required && opts[k] == "" {
			return fmt.Errorf("%w: %s requires option %s", ErrInvalidSandboxOptions, driver, k)
		}
	}
	return nil
}

func (t SandboxTarget) Validate() error {
	desc, ok := LookupSandboxDriverDescriptor(t.Driver)
	if !ok {
		return ErrInvalidSandboxDriver
	}
	if !slices.Contains(desc.Hostings, t.Hosting) {
		return ErrInvalidSandboxHosting
	}
	u, err := url.Parse(t.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || len(t.Endpoint) > 500 {
		return ErrInvalidSandboxEndpoint
	}
	if t.SandboxURL != "" {
		su, err := url.Parse(t.SandboxURL)
		if !desc.UsesTrafficURL || err != nil || (su.Scheme != "http" && su.Scheme != "https") || su.Host == "" || su.User != nil || su.RawQuery != "" || su.ForceQuery || su.Fragment != "" || len(t.SandboxURL) > 500 {
			return ErrInvalidSandboxURL
		}
		if egress.CheckURL(su) != nil {
			return ErrSandboxURLForbidden
		}
	}
	if egress.CheckURL(u) != nil {
		return ErrSandboxEndpointForbidden
	}
	// external: Self-hosted E2B Embed, CubeSandbox, and SPACE expose HTTP-only endpoints.
	if desc.PrivateHTTPAllowed && (!secureOrPrivate(t.Endpoint) || !secureOrPrivate(t.SandboxURL)) {
		return ErrSandboxPlainHTTP
	}
	if desc.SaaSRequiresHTTPS && u.Scheme != "https" {
		return ErrSandboxSaaSPlainHTTP
	}
	if err := ValidateSandboxOptions(t.Driver, t.Options); err != nil {
		return err
	}
	if _, err := DefaultSandboxTargetSettings().Apply(t.Driver, t.Settings); err != nil {
		return err
	}
	if utf8.RuneCountInString(t.Region) > MaxSandboxRegionLength {
		return ErrSandboxRegionTooLong
	}
	if utf8.RuneCountInString(t.DataProcessor) > MaxSandboxDataProcessorLength {
		return ErrSandboxProcessorTooLong
	}
	if t.Hosting == SandboxSaaS && (strings.TrimSpace(t.Region) == "" || strings.TrimSpace(t.DataProcessor) == "" || !t.Acknowledged) {
		return ErrSandboxSaaSLabels
	}
	if t.MaxConcurrency < 1 || t.MaxConcurrency > 10000 {
		return ErrInvalidConcurrency
	}
	switch t.EgressPolicy {
	case "", SandboxEgressSandbox:
	case SandboxEgressCluster:
		if !desc.AllowsClusterEgress {
			return ErrInvalidEgressPolicy
		}
	default:
		return ErrInvalidEgressPolicy
	}
	if err := ValidatePlatformEntryMigration(t.PlatformEntryMigration); err != nil {
		return err
	}
	return ValidatePlatformEntry(t.PlatformEntry)
}

func secureOrPrivate(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && (ip.IsPrivate() || ip.IsLoopback())
}

func SandboxTargetStatus(hasCredential, healthy bool) string {
	switch {
	case !hasCredential:
		return TargetPending
	case healthy:
		return TargetReady
	}
	return TargetNotReady
}

func ValidateSandboxLevel(l string) error {
	switch l {
	case "standard", "gvisor", "kata":
		return nil
	}
	return ErrInvalidSandboxLevel
}

func ValidateVisibility(mode string, projectIDs []string) error {
	switch {
	case mode == "tenant":
		return nil
	case mode == "projects" && len(projectIDs) > 0 && len(projectIDs) <= 200:
		return nil
	}
	return ErrInvalidVisibility
}

func NodeStatus(lastHeartbeat *time.Time, now time.Time) string {
	switch {
	case lastHeartbeat == nil:
		return NodePending
	case now.Sub(*lastHeartbeat) <= NodeOfflineGrace:
		return NodeReady
	}
	return NodeNotReady
}

const (
	TargetPending  = "pending"
	TargetReady    = "ready"
	TargetNotReady = "not_ready"
)

type NodeView struct {
	Status   string
	Cordoned bool
}

func TargetStatus(nodes []NodeView) string {
	if len(nodes) == 0 {
		return TargetPending
	}
	for _, n := range nodes {
		if n.Status == NodeReady && !n.Cordoned {
			return TargetReady
		}
	}
	return TargetNotReady
}

func APITargetStatus(nodesStatus string, credentialHealthy bool) string {
	if !credentialHealthy && nodesStatus == TargetReady {
		return TargetNotReady
	}
	return nodesStatus
}
