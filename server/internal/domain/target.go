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

// NodeOfflineGrace 是节点断线后保持 Ready 的宽限期（需求文档 §7.5 node_offline_grace，默认 2 分钟）。
// 期间实例保持原状态，不触发重建。
const NodeOfflineGrace = 2 * time.Minute

// 节点与目标状态（按心跳计算，不存储）。
const (
	// NodePending 表示节点已注册但尚未连接隧道。
	NodePending = "pending"
	// NodeReady 表示节点在离线宽限期内报告过心跳。
	NodeReady = "ready"
	// NodeNotReady 表示节点已超过离线宽限期未报告心跳。
	NodeNotReady = "not_ready"
)

// 目标与节点规则错误。
var (
	// ErrUnsupportedTargetType 表示执行目标类型不受支持。
	ErrUnsupportedTargetType = errors.New("target type must be docker, kubernetes, ssh or sandbox")
	// ErrInvalidSandboxLevel 表示沙箱等级不受支持。
	ErrInvalidSandboxLevel = errors.New("sandbox level must be standard, gvisor or kata")
	// ErrInvalidVisibility 表示执行目标可见范围或项目分配不合法。
	ErrInvalidVisibility = errors.New("visibility must be tenant or projects; projects requires at least one project")
	// ErrTargetHasNodes 表示删除执行目标前必须先移除其全部节点。
	ErrTargetHasNodes = errors.New("remove all nodes before deleting the target")
)

// ValidateTargetType 校验目标类型：Docker、K8s / K3s（M2 K2）、沙箱平台（M2 U5）与 SSH 主机（M4 S4，D-065）。
func ValidateTargetType(t string) error {
	switch t {
	case "docker", "kubernetes", "sandbox", "ssh":
		return nil
	}
	return ErrUnsupportedTargetType
}

// 沙箱平台目标的驱动与托管方式（需求文档 §8.8.2）。
const (
	// SandboxDriverOpenSandbox 标记 OpenSandbox 平台驱动。
	SandboxDriverOpenSandbox = "opensandbox"
	// SandboxDriverE2B 标记 E2B 平台驱动。
	SandboxDriverE2B = "e2b"
	// SandboxDriverVercel 与 SandboxDriverDaytona 是 M7 的 SaaS 驱动（plan-m7-sandbox-drivers.md）：枚举先行（M7-1），驱动通过
	// 一致性测试后才注册，此前创建这两种目标返回"驱动不可用"。
	SandboxDriverVercel = "vercel"
	// SandboxDriverDaytona 标记 Daytona 平台驱动。
	SandboxDriverDaytona = "daytona"
	// SandboxSelfHosted 表示沙箱平台由用户自行托管。
	SandboxSelfHosted = "self-hosted"
	// SandboxSaaS 表示沙箱平台使用托管 SaaS 服务。
	SandboxSaaS = "saas"
	// SandboxEgressSandbox：平台在创建沙箱时下发只放行平台地址的网络策略（默认）；SandboxEgressCluster：平台不下发，
	// 由管理员在集群中限制（只用于自托管的 OpenSandbox，例如其 gVisor 运行时不支持网络策略）。
	SandboxEgressSandbox = "sandbox"
	// SandboxEgressCluster 表示由集群侧执行 OpenSandbox 出站策略。
	SandboxEgressCluster = "cluster"
)

// SandboxTarget 是沙箱平台目标的配置。
type SandboxTarget struct {
	Driver, Hosting, Endpoint, Region, DataProcessor string
	MaxConcurrency                                   int32
	// Acknowledged 表示租户管理员确认数据进入第三方平台（SaaS 必须为 true，§8.8.4）。
	Acknowledged bool
	// SandboxURL 是 E2B 协议平台的沙箱流量入口（自托管时为 client-proxy；为空时按平台约定推导）。
	SandboxURL string
	// EgressPolicy 是实例出站的网络层限制由谁执行（SandboxEgressSandbox / SandboxEgressCluster，空视为前者）。
	EgressPolicy string
	// PlatformEntry 是实例访问平台的入口（PlatformEntryDirect / PlatformEntryRelay，空视为前者；D-080）。
	PlatformEntry string
	// PlatformEntryMigration 是修改入口后已有实例的处理（PlatformEntryKeepUntilRebuild / PlatformEntryRebuildOnNextWake，空视为前者）。
	PlatformEntryMigration string
	// Options 是按驱动校验的非机密选项（ValidateSandboxOptions；M7-1）。
	Options map[string]string
	// Settings 是创建时指定的可修改设置（D-083，省略的项为默认值；SandboxTargetSettings）。
	Settings SandboxTargetSettingsPatch
}

// ResolvedSettings 返回创建时的设置（默认值叠加 Settings；Validate 之后调用）。
func (t SandboxTarget) ResolvedSettings() SandboxTargetSettings {
	s, err := DefaultSandboxTargetSettings().Apply(t.Driver, t.Settings)
	if err != nil {
		return DefaultSandboxTargetSettings()
	}
	return s
}

// 沙箱目标的平台入口（D-080）：实例访问注册服务、Tunnel Hub 与凭据代换端点时使用平台公布的地址，或部署配置的公网中继地址。
const (
	// PlatformEntryDirect 表示实例直接访问平台入口。
	PlatformEntryDirect = "direct"
	// PlatformEntryRelay 表示实例通过公共中继访问平台入口。
	PlatformEntryRelay = "relay"
)

// ErrInvalidPlatformEntry 表示平台入口取值无效。
var ErrInvalidPlatformEntry = errors.New("platform_entry must be direct or relay")

// ValidatePlatformEntry 校验平台入口（空视为 direct）。
func ValidatePlatformEntry(e string) error {
	switch e {
	case "", PlatformEntryDirect, PlatformEntryRelay:
		return nil
	}
	return ErrInvalidPlatformEntry
}

// cgnat 是运营商级 NAT 地址段（RFC 6598），公网沙箱平台同样无法访问。
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// NonPublicIP 报告公网沙箱平台（例如 E2B 云，固定拒绝私有与本地地址段，D-062）无法访问的地址：私有、回环、链路本地、
// 未指定、组播、CGNAT 与 IPv6 唯一本地地址。
func NonPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !ip.IsValid() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() || cgnat.Contains(ip)
}

// 沙箱目标的校验错误。
var (
	// ErrInvalidSandboxDriver 表示沙箱平台驱动不受支持。
	ErrInvalidSandboxDriver = errors.New("driver must be opensandbox, e2b, vercel or daytona")
	// ErrInvalidSandboxHosting 表示驱动与托管方式的组合不受支持。
	ErrInvalidSandboxHosting = errors.New("hosting must be self-hosted or saas; opensandbox is self-hosted only; vercel and daytona are saas only")
	// ErrSandboxSaaSPlainHTTP 表示所选 SaaS 平台的端点必须使用 HTTPS。
	ErrSandboxSaaSPlainHTTP = errors.New("vercel and daytona endpoints must use https")
	// ErrInvalidSandboxEndpoint 表示沙箱平台端点不是无凭据的 HTTP(S) URL。
	ErrInvalidSandboxEndpoint = errors.New("endpoint must be an http(s) URL without credentials")
	// ErrSandboxSaaSLabels 表示 SaaS 目标缺少区域、数据处理者或数据处理确认。
	ErrSandboxSaaSLabels = errors.New("saas hosting requires region and data_processor, and acknowledge_data_processing must be true")
	// ErrInvalidConcurrency 表示沙箱目标并发上限不在允许范围内。
	ErrInvalidConcurrency = errors.New("max_concurrency must be between 1 and 10000")
	// ErrInvalidSandboxURL 表示 E2B 沙箱地址不合法或被用于其他驱动。
	ErrInvalidSandboxURL = errors.New("sandbox_url must be an http(s) URL without credentials and is only used by e2b")
	// ErrSandboxPlainHTTP 表示 E2B 平台使用明文 HTTP 且未通过私有 IP 访问。
	ErrSandboxPlainHTTP = errors.New("e2b platforms must use https unless reached at a private IP address")
	// ErrInvalidEgressPolicy 表示沙箱出站策略类型与驱动不匹配。
	ErrInvalidEgressPolicy = errors.New("egress_policy must be sandbox or cluster; cluster is only for opensandbox")
	// ErrSandboxRegionTooLong 表示沙箱区域标识超过字符数上限。
	ErrSandboxRegionTooLong = fmt.Errorf("region must be at most %d characters", MaxSandboxRegionLength)
	// ErrSandboxProcessorTooLong 表示数据处理者名称超过字符数上限。
	ErrSandboxProcessorTooLong = fmt.Errorf("data_processor must be at most %d characters", MaxSandboxDataProcessorLength)
	// ErrSandboxEndpointForbidden 与 ErrSandboxURLForbidden 表示地址指向红线目标（云元数据、链路本地等，AGENTS.md §3.6），
	// 包装 egress.ErrForbiddenDestination。私有与回环地址照常允许（自托管平台）。
	ErrSandboxEndpointForbidden = fmt.Errorf("endpoint must not point to a cloud metadata, link-local or reserved address: %w", egress.ErrForbiddenDestination)
	// ErrSandboxURLForbidden 表示沙箱地址指向云元数据、链路本地或保留地址。
	ErrSandboxURLForbidden = fmt.Errorf("sandbox_url must not point to a cloud metadata, link-local or reserved address: %w", egress.ErrForbiddenDestination)
)

// 沙箱目标标注字段的上限（与 openapi SandboxTargetInput 一致；按字符计）。
const (
	// MaxSandboxRegionLength 是沙箱区域标识的字符数上限。
	MaxSandboxRegionLength = 100
	// MaxSandboxDataProcessorLength 是数据处理者名称的字符数上限。
	MaxSandboxDataProcessorLength = 200
)

// SandboxHostings 返回驱动支持的托管方式。
func SandboxHostings(driver string) []string {
	switch driver {
	case SandboxDriverOpenSandbox:
		return []string{SandboxSelfHosted}
	case SandboxDriverE2B:
		return []string{SandboxSelfHosted, SandboxSaaS}
	case SandboxDriverVercel, SandboxDriverDaytona:
		return []string{SandboxSaaS}
	}
	return nil
}

// sandboxOptionRE 是驱动选项值允许的字符（平台的 team / project ID、区域名）。
var sandboxOptionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)

// sandboxOptionSpecs 是每个驱动接受的非机密选项：键 → 是否必填（M7-1，plan-m7-sandbox-drivers.md 第四节第 3 点）。
// Vercel 的 Access Token 覆盖整个 team，沙箱按 team + project 寻址，region 为空时使用项目的默认区域（再其次 iad1，M7-4）；
// Daytona 的 region 为空时使用组织默认区域。
// E2B 的 session_cap 可选（ParseSandboxSessionCap）：为空时 SaaS（E2B 云）按部署配置 sandbox.e2b_session_cap、自托管不限。
// opensandbox 没有选项（它的设置是独立的列：egress_policy；e2b 的 sandbox_url 同样是独立的列）。
var sandboxOptionSpecs = map[string]map[string]bool{
	SandboxDriverOpenSandbox: {},
	SandboxDriverE2B:         {SandboxOptionSessionCap: false},
	SandboxDriverVercel:      {"team_id": true, "project_id": true, "region": false},
	SandboxDriverDaytona:     {"region": false},
}

// ErrInvalidSandboxOptions 表示驱动选项不符合该驱动的要求。
var ErrInvalidSandboxOptions = errors.New("invalid sandbox options")

// SandboxOptionSessionCap 是 e2b 目标的单次运行上限选项（M7-5，用户待确认第 136 项）：覆盖按托管方式的默认值（SaaS 为
// 部署配置 sandbox.e2b_session_cap，自托管不限）。
const SandboxOptionSessionCap = "session_cap"

// MaxSandboxSessionCap 是 session_cap 允许的最大值（30 天）。
const MaxSandboxSessionCap = 720 * time.Hour

// ParseSandboxSessionCap 解析 session_cap：Go 时长（例如 24h、90m、1h30m），0 表示平台不限时长（不做计划内重启），
// 否则在 1 分钟到 720 小时之间。是否长于部署的重启窗口由服务层另外校验。
func ParseSandboxSessionCap(v string) (time.Duration, error) {
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || (d > 0 && d < time.Minute) || d > MaxSandboxSessionCap {
		return 0, fmt.Errorf("%w: option %s must be 0 (no cap) or a duration between 1m and 720h, such as 24h or 90m",
			ErrInvalidSandboxOptions, SandboxOptionSessionCap)
	}
	return d, nil
}

// ValidateSandboxOptions 按驱动校验非机密选项：只接受该驱动定义的键，值为 1–100 个字母、数字、下划线、点或连字符，必填项
// 不能缺。选项不得用来存放凭据（凭据只经 setTargetSandboxCredential 写入）。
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

// Validate 校验沙箱目标配置（需求文档 §8.8.3、§8.8.4）。
func (t SandboxTarget) Validate() error {
	hostings := SandboxHostings(t.Driver)
	if hostings == nil {
		return ErrInvalidSandboxDriver
	}
	if !slices.Contains(hostings, t.Hosting) {
		return ErrInvalidSandboxHosting
	}
	u, err := url.Parse(t.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || len(t.Endpoint) > 500 {
		return ErrInvalidSandboxEndpoint
	}
	if t.SandboxURL != "" {
		su, err := url.Parse(t.SandboxURL)
		if t.Driver != SandboxDriverE2B || err != nil || (su.Scheme != "http" && su.Scheme != "https") || su.Host == "" || su.User != nil || len(t.SandboxURL) > 500 {
			return ErrInvalidSandboxURL
		}
		if egress.CheckURL(su) != nil {
			return ErrSandboxURLForbidden
		}
	}
	if egress.CheckURL(u) != nil {
		return ErrSandboxEndpointForbidden
	}
	// E2B Embed 只提供 HTTP：平台 API Key 与 envd 令牌只允许经内网明文传输（与 K8s 直连禁止跳过 TLS 一致）。
	if t.Driver == SandboxDriverE2B && (!secureOrPrivate(t.Endpoint) || !secureOrPrivate(t.SandboxURL)) {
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

// secureOrPrivate 判断地址是 https，或者是私有 / 回环 IP 上的 http（空地址视为满足）。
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

// SandboxTargetStatus 汇总沙箱目标的状态：没有节点，按平台凭据判断——尚未填写为 pending，最近一次校验通过为 ready。
func SandboxTargetStatus(hasCredential, healthy bool) string {
	switch {
	case !hasCredential:
		return TargetPending
	case healthy:
		return TargetReady
	}
	return TargetNotReady
}

// ValidateSandboxLevel 校验沙箱等级（需求文档 §8.6.2）。
func ValidateSandboxLevel(l string) error {
	switch l {
	case "standard", "gvisor", "kata":
		return nil
	}
	return ErrInvalidSandboxLevel
}

// ValidateVisibility 校验可见范围：tenant 表示租户共享；projects 必须指定至少一个项目。
func ValidateVisibility(mode string, projectIDs []string) error {
	switch {
	case mode == "tenant":
		return nil
	case mode == "projects" && len(projectIDs) > 0 && len(projectIDs) <= 200:
		return nil
	}
	return ErrInvalidVisibility
}

// NodeStatus 按最后心跳时间计算节点状态。
func NodeStatus(lastHeartbeat *time.Time, now time.Time) string {
	switch {
	case lastHeartbeat == nil:
		return NodePending
	case now.Sub(*lastHeartbeat) <= NodeOfflineGrace:
		return NodeReady
	}
	return NodeNotReady
}

// 目标状态。
const (
	// TargetPending 表示执行目标尚无已注册节点。
	TargetPending = "pending"
	// TargetReady 表示执行目标至少有一个就绪且未封锁的可调度节点。
	TargetReady = "ready"
	// TargetNotReady 表示执行目标已有节点但没有可调度节点。
	TargetNotReady = "not_ready"
)

// NodeView 是计算目标状态所需的节点信息。
type NodeView struct {
	Status   string
	Cordoned bool
}

// TargetStatus 由节点汇总目标状态。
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

// APITargetStatus 叠加模式 B 的凭据健康（需求文档 §8.3.1；M2 B3）：凭据失效时控制面无法调和，节点（隧道组件）仍在线也显示
// NotReady 且不调度；已运行的实例不受影响。
func APITargetStatus(nodesStatus string, credentialHealthy bool) string {
	if !credentialHealthy && nodesStatus == TargetReady {
		return TargetNotReady
	}
	return nodesStatus
}
