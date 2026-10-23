package domain

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

// NodeOfflineGrace 是节点断线后保持 Ready 的宽限期（需求文档 §7.5 node_offline_grace，默认 2 分钟）。
// 期间实例保持原状态，不触发重建。
const NodeOfflineGrace = 2 * time.Minute

// 节点与目标状态（按心跳计算，不存储）。
const (
	NodePending  = "pending"   // 已注册，尚未连上隧道
	NodeReady    = "ready"     // 宽限期内有心跳
	NodeNotReady = "not_ready" // 超过宽限期没有心跳
)

// 目标与节点规则错误。
var (
	ErrUnsupportedTargetType = errors.New("target type must be docker, kubernetes, ssh or sandbox")
	ErrInvalidSandboxLevel   = errors.New("sandbox level must be standard, gvisor or kata")
	ErrInvalidVisibility     = errors.New("visibility must be tenant or projects; projects requires at least one project")
	ErrTargetHasNodes        = errors.New("remove all nodes before deleting the target")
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
	SandboxDriverOpenSandbox = "opensandbox"
	SandboxDriverE2B         = "e2b"
	SandboxSelfHosted        = "self-hosted"
	SandboxSaaS              = "saas"
	// SandboxEgressSandbox：平台在创建沙箱时下发只放行平台地址的网络策略（默认）；SandboxEgressCluster：平台不下发，
	// 由管理员在集群中限制（只用于自托管的 OpenSandbox，例如其 gVisor 运行时不支持网络策略）。
	SandboxEgressSandbox = "sandbox"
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
}

// 沙箱目标的平台入口（D-080）：实例访问注册服务、Tunnel Hub 与凭据代换端点时使用平台公布的地址，或部署配置的公网中继地址。
const (
	PlatformEntryDirect = "direct"
	PlatformEntryRelay  = "relay"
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
	ErrInvalidSandboxDriver   = errors.New("driver must be opensandbox or e2b")
	ErrInvalidSandboxHosting  = errors.New("hosting must be self-hosted or saas; opensandbox is self-hosted only")
	ErrInvalidSandboxEndpoint = errors.New("endpoint must be an http(s) URL without credentials")
	ErrSandboxSaaSLabels      = errors.New("saas hosting requires region and data_processor, and acknowledge_data_processing must be true")
	ErrInvalidConcurrency     = errors.New("max_concurrency must be between 1 and 10000")
	ErrInvalidSandboxURL      = errors.New("sandbox_url must be an http(s) URL without credentials and is only used by e2b")
	ErrSandboxPlainHTTP       = errors.New("e2b platforms must use https unless reached at a private IP address")
	ErrInvalidEgressPolicy    = errors.New("egress_policy must be sandbox or cluster; cluster is only for opensandbox")
)

// SandboxHostings 返回驱动支持的托管方式。
func SandboxHostings(driver string) []string {
	switch driver {
	case SandboxDriverOpenSandbox:
		return []string{SandboxSelfHosted}
	case SandboxDriverE2B:
		return []string{SandboxSelfHosted, SandboxSaaS}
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
	}
	// E2B Embed 只提供 HTTP：平台 API Key 与 envd 令牌只允许经内网明文传输（与 K8s 直连禁止跳过 TLS 一致）。
	if t.Driver == SandboxDriverE2B && (!secureOrPrivate(t.Endpoint) || !secureOrPrivate(t.SandboxURL)) {
		return ErrSandboxPlainHTTP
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
	TargetPending  = "pending"   // 还没有节点注册
	TargetReady    = "ready"     // 至少一个 Ready 且未封锁的节点（可调度）
	TargetNotReady = "not_ready" // 有节点，但没有可调度的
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
