package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// EgressSpec 描述沙箱平台的原生出站策略能表达什么（M7-6，plan-m7-sandbox-drivers.md 第五节 5.2、5.3）。出站规则按它翻译为
// 平台策略（domain.TranslatePlatformEgress）：不能精确表达的规则只能翻译得更窄，损失逐条报告。
type EgressSpec struct {
	// Domains 表示可以按域名放行。
	Domains bool
	// Wildcards 表示支持 `*.x.com` 通配；WildcardIncludesApex 表示通配同时匹配顶级的 x.com（Daytona）。
	Wildcards            bool
	WildcardIncludesApex bool
	// DomainPorts 是域名规则能匹配的端口（E2B 只在 80 / 443 上按 Host / SNI 判定）；nil 表示任意端口（按 SNI）。平台的域名
	// 规则都不能限定端口。
	DomainPorts []uint16
	// PlainHTTP 表示域名规则也匹配明文 HTTP（按 Host）；为 false 时只有带 SNI 的 TLS 连接能通过（Vercel）。
	PlainHTTP bool
	// IPv6 表示 CIDR 规则可以是 IPv6。
	IPv6 bool
	// DenyCIDRs 表示有 CIDR 拒绝规则；DenyDomains 表示有域名拒绝规则；DenyOverridesAllow 表示拒绝优先于所有放行（含域名放行），
	// 因此可以从放行中"挖洞"（Vercel 的 subnets.deny）。
	DenyCIDRs          bool
	DenyDomains        bool
	DenyOverridesAllow bool
	// PrivateDenied 表示平台在任何放行之下都拒绝私有、链路本地与元数据地址（E2B，D-062）：放行域名解析到这些地址时连接
	// 仍被拒绝。与 DenyCIDRs + DenyOverridesAllow 二者至少满足其一，否则红线无法保证，不能使用 platform 方式。
	PrivateDenied bool
	// OpenResolver 表示列出域名时平台自动完全放行一个公共解析器（E2B 的 8.8.8.8）：实例可以经 DNS 查询外传少量数据。
	OpenResolver bool
	// MaxRules 是策略总条数上限（含平台地址与拒绝规则），MaxDomains 是域名条数上限；0 表示不限。
	MaxRules   int
	MaxDomains int
}

// NativeEgress 是翻译后下发到沙箱平台的出站策略：默认拒绝，只放行 Platform 与 AllowDomains，DenyCIDRs / DenyDomains 优先。
// 字段都已规范化、去重并排序，Digest 稳定。
type NativeEgress struct {
	// Platform 是平台地址（host:port：注册服务、Tunnel Hub、凭据代换端点），驱动按自己的方式放行（E2B 解析为 IP 并固定到
	// /etc/hosts），任何翻译结果都包含它们。
	Platform []string `json:"platform"`
	// AllowDomains 是放行的域名（精确或 `*.` 通配，语义按平台）。
	AllowDomains []string `json:"allow_domains"`
	// DenyCIDRs 是拒绝的网段（平台支持且拒绝优先时总是包含红线网段）。
	DenyCIDRs []string `json:"deny_cidrs"`
	// DenyDomains 是拒绝的域名（只有 EgressSpec.DenyDomains 的平台）。
	DenyDomains []string `json:"deny_domains"`
	// Minimal 表示这是只放行平台地址的最小策略（收紧失败时的回退）。
	Minimal bool `json:"minimal,omitempty"`
}

// Digest 返回策略内容的摘要（判断是否需要重新下发）。
func (p NativeEgress) Digest() string {
	norm := p
	for _, s := range []*[]string{&norm.Platform, &norm.AllowDomains, &norm.DenyCIDRs, &norm.DenyDomains} {
		v := slices.Clone(*s)
		slices.Sort(v)
		*s = slices.Compact(v)
		if *s == nil {
			*s = []string{}
		}
	}
	// NativeEgress 只有字符串切片与布尔字段，不存在 JSON 无法编码的值或自定义编码器。
	raw, _ := json.Marshal(norm)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// Tightens 报告从 old 换成 p 是否收紧了出站（去掉了某个放行，或增加了某个拒绝）：收紧必须在 60 秒内生效，失败时回退到
// 最小策略；只放宽的变更失败时只重试。
func (p NativeEgress) Tightens(old NativeEgress) bool {
	missing := func(from, in []string) bool {
		for _, v := range from {
			if !slices.Contains(in, v) {
				return true
			}
		}
		return false
	}
	return missing(old.Platform, p.Platform) || missing(old.AllowDomains, p.AllowDomains) ||
		missing(p.DenyCIDRs, old.DenyCIDRs) || missing(p.DenyDomains, old.DenyDomains)
}
