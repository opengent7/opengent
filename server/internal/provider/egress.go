package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// 描述平台原生出站表达能力；无法精确表达的规则只能向更窄翻译并报告损失。
type EgressSpec struct {
	Domains bool
	// WildcardIncludesApex 表示通配同时匹配顶级域（如 Daytona）。
	Wildcards            bool
	WildcardIncludesApex bool
	// 域名规则可匹配的端口（如 E2B 仅 80/443）；nil 表示任意端口（按 SNI），平台均不能按规则限端口。
	DomainPorts []uint16
	// 为 false 时域名规则仅匹配带 SNI 的 TLS，不放行明文 HTTP（如 Vercel）。
	PlainHTTP bool
	IPv6      bool
	// DenyOverridesAllow 表示拒绝优先于含域名在内的所有放行（如 Vercel subnets.deny）。
	DenyCIDRs          bool
	DenyDomains        bool
	DenyOverridesAllow bool
	// 平台无条件拒绝私网/链路本地/元数据地址（含域名解析）；须与 DenyCIDRs+DenyOverridesAllow 二选一满足，否则禁用 platform。
	PrivateDenied bool
	// 列出域名时平台自动放行公共解析器（如 E2B 的 8.8.8.8），存在 DNS 外传风险。
	OpenResolver bool
	MaxRules     int
	MaxDomains   int
}

type NativeEgress struct {
	Platform     []string `json:"platform"`
	AllowDomains []string `json:"allow_domains"`
	DenyCIDRs    []string `json:"deny_cidrs"`
	DenyDomains  []string `json:"deny_domains"`
	// 仅放行平台地址的最小策略（收紧失败时的回退）。
	Minimal bool `json:"minimal,omitempty"`
}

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
	raw, _ := json.Marshal(norm)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// 报告是否收紧了出站；收紧失败须在 60s 内回退至最小策略，仅放宽失败时重试。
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
