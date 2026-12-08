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

// 节点断线宽限期内保持 Ready，实例不触发重建。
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
	// cluster 模式仅限自托管 OpenSandbox（如其 gVisor 不支持网络策略），由集群侧自行限制出站。
	SandboxEgressSandbox = "sandbox"
	SandboxEgressCluster = "cluster"
)

// SandboxUsesTrafficURL 标识支持 sandbox_url 沙箱流量入口且受 HTTPS/私网 HTTP 约束的驱动。
func SandboxUsesTrafficURL(driver string) bool {
	return driver == SandboxDriverE2B || driver == SandboxDriverCubeSandbox || driver == SandboxDriverSpace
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
	ErrInvalidSandboxDriver    = errors.New("driver must be opensandbox, e2b, cubesandbox, space, vercel or daytona")
	ErrInvalidSandboxHosting   = errors.New("hosting must be self-hosted or saas; opensandbox, cubesandbox and space are self-hosted only; vercel and daytona are saas only")
	ErrSandboxSaaSPlainHTTP    = errors.New("vercel and daytona endpoints must use https")
	ErrInvalidSandboxEndpoint  = errors.New("endpoint must be an http(s) URL without credentials, query parameters, or fragments")
	ErrSandboxSaaSLabels       = errors.New("saas hosting requires region and data_processor, and acknowledge_data_processing must be true")
	ErrInvalidConcurrency      = errors.New("max_concurrency must be between 1 and 10000")
	ErrInvalidSandboxURL       = errors.New("sandbox_url must be an http(s) URL without credentials, query parameters, or fragments and is only used by e2b, cubesandbox or space")
	ErrSandboxPlainHTTP        = errors.New("e2b, cubesandbox and space platforms must use https unless reached at a private IP address")
	ErrInvalidEgressPolicy     = errors.New("egress_policy must be sandbox or cluster; cluster is only for opensandbox")
	ErrSandboxRegionTooLong    = fmt.Errorf("region must be at most %d characters", MaxSandboxRegionLength)
	ErrSandboxProcessorTooLong = fmt.Errorf("data_processor must be at most %d characters", MaxSandboxDataProcessorLength)
	// 自托管平台的私有与回环地址刻意放行，仅拒红线地址。
	ErrSandboxEndpointForbidden = fmt.Errorf("endpoint must not point to a cloud metadata, link-local or reserved address: %w", egress.ErrForbiddenDestination)
	ErrSandboxURLForbidden      = fmt.Errorf("sandbox_url must not point to a cloud metadata, link-local or reserved address: %w", egress.ErrForbiddenDestination)
)

const (
	MaxSandboxRegionLength        = 100
	MaxSandboxDataProcessorLength = 200
)

func SandboxHostings(driver string) []string {
	switch driver {
	case SandboxDriverOpenSandbox, SandboxDriverCubeSandbox, SandboxDriverSpace:
		return []string{SandboxSelfHosted}
	case SandboxDriverE2B:
		return []string{SandboxSelfHosted, SandboxSaaS}
	case SandboxDriverVercel, SandboxDriverDaytona:
		return []string{SandboxSaaS}
	}
	return nil
}

var sandboxOptionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)

var sandboxOptionSpecs = map[string]map[string]bool{
	SandboxDriverOpenSandbox: {},
	SandboxDriverE2B:         {SandboxOptionSessionCap: false},
	SandboxDriverCubeSandbox: {SandboxOptionSessionCap: false},
	SandboxDriverSpace:       {SandboxOptionSessionCap: false},
	SandboxDriverVercel:      {"team_id": true, "project_id": true, "region": false},
	SandboxDriverDaytona:     {"region": false},
}

var ErrInvalidSandboxOptions = errors.New("invalid sandbox options")

const SandboxOptionSessionCap = "session_cap"

const MaxSandboxSessionCap = 720 * time.Hour

// 0 表示不限时长（不做计划内重启）；是否长于部署重启窗口由服务层另行校验。
func ParseSandboxSessionCap(v string) (time.Duration, error) {
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || (d > 0 && d < time.Minute) || d > MaxSandboxSessionCap {
		return 0, fmt.Errorf("%w: option %s must be 0 (no cap) or a duration between 1m and 720h, such as 24h or 90m",
			ErrInvalidSandboxOptions, SandboxOptionSessionCap)
	}
	return d, nil
}

// 仅限非机密选项，凭据严禁写入此处（须走 setTargetSandboxCredential）。
func ValidateSandboxOptions(driver string, opts map[string]string) error {
	spec, ok := sandboxOptionSpecs[driver]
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
	hostings := SandboxHostings(t.Driver)
	if hostings == nil {
		return ErrInvalidSandboxDriver
	}
	if !slices.Contains(hostings, t.Hosting) {
		return ErrInvalidSandboxHosting
	}
	u, err := url.Parse(t.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || len(t.Endpoint) > 500 {
		return ErrInvalidSandboxEndpoint
	}
	if t.SandboxURL != "" {
		su, err := url.Parse(t.SandboxURL)
		if !SandboxUsesTrafficURL(t.Driver) || err != nil || (su.Scheme != "http" && su.Scheme != "https") || su.Host == "" || su.User != nil || su.RawQuery != "" || su.ForceQuery || su.Fragment != "" || len(t.SandboxURL) > 500 {
			return ErrInvalidSandboxURL
		}
		if egress.CheckURL(su) != nil {
			return ErrSandboxURLForbidden
		}
	}
	if egress.CheckURL(u) != nil {
		return ErrSandboxEndpointForbidden
	}
	// E2B Embed / CubeSandbox / SPACE 自托管仅提供 HTTP，API Key 与 envd 令牌仅允许经内网明文传输。
	if SandboxUsesTrafficURL(t.Driver) && (!secureOrPrivate(t.Endpoint) || !secureOrPrivate(t.SandboxURL)) {
		return ErrSandboxPlainHTTP
	}
	if (t.Driver == SandboxDriverVercel || t.Driver == SandboxDriverDaytona) && u.Scheme != "https" {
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
		if t.Driver != SandboxDriverOpenSandbox {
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
