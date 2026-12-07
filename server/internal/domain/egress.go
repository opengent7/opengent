package domain

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

var (
	ErrEgressRuleInvalid = errors.New("invalid egress rule")
	ErrEgressMetadata    = errors.New("cloud metadata addresses can never be allowed")
)

// 按字符计，须与 OpenAPI schema 一致。
const (
	MaxEgressRuleDomainLength      = 253
	MaxEgressRuleCIDRLength        = 64
	MaxEgressRulePorts             = 32
	MaxEgressRuleDescriptionLength = 500
)

type EgressFieldError struct {
	Field string
	Max   int
}

func (e *EgressFieldError) Error() string {
	if e.Field == "ports" {
		return fmt.Sprintf("%v: at most %d ports", ErrEgressRuleInvalid, e.Max)
	}
	return fmt.Sprintf("%v: %s must be at most %d characters", ErrEgressRuleInvalid, e.Field, e.Max)
}

func (e *EgressFieldError) Unwrap() error { return ErrEgressRuleInvalid }

func ValidateEgressRuleDescription(desc string) error {
	if utf8.RuneCountInString(desc) > MaxEgressRuleDescriptionLength {
		return &EgressFieldError{Field: "description", Max: MaxEgressRuleDescriptionLength}
	}
	return nil
}

type EgressRule struct {
	Domain    string
	CIDR      string
	Ports     []int32
	Action    string
	ExpiresAt *time.Time
	// 仅标记平台自有端点，允许其域名解析到内网地址。
	Platform bool
}

// 仅用于写入路径校验（含字段上限与元数据地址拒绝）；已存规则读取不重检上限。
func (r EgressRule) Normalize() (EgressRule, error) {
	r.Domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(r.Domain)), ".")
	r.CIDR = strings.TrimSpace(r.CIDR)
	switch {
	case utf8.RuneCountInString(r.Domain) > MaxEgressRuleDomainLength:
		return r, &EgressFieldError{Field: "domain", Max: MaxEgressRuleDomainLength}
	case utf8.RuneCountInString(r.CIDR) > MaxEgressRuleCIDRLength:
		return r, &EgressFieldError{Field: "cidr", Max: MaxEgressRuleCIDRLength}
	case len(r.Ports) > MaxEgressRulePorts:
		return r, &EgressFieldError{Field: "ports", Max: MaxEgressRulePorts}
	}
	pr, err := r.Proxy()
	if err != nil {
		return r, err
	}
	if pr.CIDR.IsValid() {
		r.CIDR = pr.CIDR.String()
	}
	slices.Sort(r.Ports)
	r.Ports = slices.Compact(r.Ports)
	return r, nil
}

func parseCanonicalPrefix(raw string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(raw)
	if err != nil {
		a, aerr := netip.ParseAddr(raw)
		if aerr != nil {
			return netip.Prefix{}, err
		}
		p = netip.PrefixFrom(a.WithZone(""), a.BitLen())
	}
	return egress.CanonicalPrefix(p), nil
}

func (r EgressRule) Proxy() (egress.Rule, error) {
	out := egress.Rule{Domain: r.Domain, Action: r.Action, Platform: r.Platform}
	if r.CIDR != "" {
		p, err := parseCanonicalPrefix(r.CIDR)
		if err != nil {
			return out, fmt.Errorf("%w: cidr %q", ErrEgressRuleInvalid, r.CIDR)
		}
		out.CIDR = p
	}
	for _, port := range r.Ports {
		if port < 1 || port > 65535 {
			return out, fmt.Errorf("%w: port %d", ErrEgressRuleInvalid, port)
		}
		out.Ports = append(out.Ports, uint16(port))
	}
	if r.ExpiresAt != nil {
		out.ExpiresAt = r.ExpiresAt.UTC()
	}
	if err := out.Validate(); err != nil {
		if strings.Contains(err.Error(), "metadata") {
			return out, ErrEgressMetadata
		}
		return out, fmt.Errorf("%w: %w", ErrEgressRuleInvalid, err)
	}
	return out, nil
}

func (r EgressRule) Private() bool {
	p, err := r.Proxy()
	if err != nil || !p.CIDR.IsValid() || r.Action != egress.ActionAllow {
		return false
	}
	return egress.OverlapsPrivate(p.CIDR)
}

func ruleActive(r EgressRule, now time.Time) bool {
	return r.ExpiresAt == nil || now.Before(*r.ExpiresAt)
}

func effectivePorts(ports []int32) []int32 {
	if len(ports) == 0 {
		return []int32{80, 443}
	}
	return ports
}

// 项目管理员添加被已有允许规则覆盖的规则免审批；非允许规则恒返回 true。
func (r EgressRule) CoveredBy(allows []EgressRule, now time.Time) bool {
	if r.Action != egress.ActionAllow {
		return true
	}
	want := effectivePorts(r.Ports)
	for _, a := range allows {
		if a.Action != egress.ActionAllow || !ruleActive(a, now) {
			continue
		}
		if a.ExpiresAt != nil && (r.ExpiresAt == nil || r.ExpiresAt.After(*a.ExpiresAt)) {
			continue
		}
		have := effectivePorts(a.Ports)
		if !subset(want, have) {
			continue
		}
		if r.Domain != "" && a.Domain != "" && domainCovers(a.Domain, r.Domain) {
			return true
		}
		if r.CIDR != "" && a.CIDR != "" {
			rp, err1 := parseCanonicalPrefix(r.CIDR)
			ap, err2 := parseCanonicalPrefix(a.CIDR)
			if err1 == nil && err2 == nil && ap.Bits() <= rp.Bits() && ap.Contains(rp.Addr()) {
				return true
			}
		}
	}
	return false
}

func domainCovers(cover, d string) bool {
	if cover == d {
		return true
	}
	suffix, ok := strings.CutPrefix(cover, "*.")
	if !ok {
		return false
	}
	return strings.HasSuffix(strings.TrimPrefix(d, "*."), "."+suffix)
}

func subset(a, b []int32) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

type EgressPreset struct {
	Key     string
	Domains []string
}

const PresetModelProviders = "model_providers"

const PresetAgentPackages = "agent_packages"

var EgressPresets = []EgressPreset{
	{Key: PresetModelProviders},
	{Key: PresetAgentPackages},
	// 仅放行 opengent.com，严禁加入 Agent 遥测/登录端点（模型调用走 model_providers）。
	{Key: "agent_endpoints", Domains: []string{"opengent.com", "*.opengent.com"}},
	{Key: "git_hosting", Domains: []string{
		"github.com", "*.github.com", "*.githubusercontent.com", "gitlab.com", "*.gitlab.com", "bitbucket.org", "*.bitbucket.org",
	}},
	{Key: "package_managers", Domains: []string{
		"registry.npmjs.org", "registry.yarnpkg.com", "pypi.org", "files.pythonhosted.org", "proxy.golang.org", "sum.golang.org",
		"storage.googleapis.com", "crates.io", "static.crates.io", "index.crates.io", "repo1.maven.org", "repo.maven.apache.org",
	}},
	{Key: "system_sources", Domains: []string{"deb.debian.org", "security.debian.org", "dl-cdn.alpinelinux.org"}},
}

func EgressPresetKnown(key string) bool {
	return slices.ContainsFunc(EgressPresets, func(p EgressPreset) bool { return p.Key == key })
}

const (
	CredentialSubstitute = "substitute"
	CredentialDirect     = "direct"
)

var ErrCredentialMode = errors.New("credential_mode must be substitute or direct")

func ValidateCredentialMode(m string) error {
	if m != CredentialSubstitute && m != CredentialDirect {
		return ErrCredentialMode
	}
	return nil
}

const (
	DeliverSubstitute = "substitute"
	DeliverDirect     = "direct"
	DeliverNone       = "none"
)

// substitute 仅在允许直注且目标支持用户隔离时回退直注，否则不下发。
func ModelProviderDelivery(mode string, canSubstitute, directAllowed bool) string {
	preferDirect := mode == CredentialDirect
	switch {
	case preferDirect && directAllowed:
		return DeliverDirect
	case canSubstitute:
		return DeliverSubstitute
	case directAllowed:
		return DeliverDirect
	}
	return DeliverNone
}

func ModelProviderReachedDirectly(mode string, substitution bool) bool {
	return mode == CredentialDirect || !substitution
}

func ModelProviderDomain(providerType, baseURL string) string {
	if baseURL == "" {
		switch providerType {
		case ModelProviderAnthropic:
			return "api.anthropic.com"
		case ModelProviderOpenAI:
			return "api.openai.com"
		default:
			return ""
		}
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	if _, err := netip.ParseAddr(u.Hostname()); err == nil {
		return "" // IP 供应商须配显式 CIDR 规则
	}
	return strings.ToLower(u.Hostname())
}

func BuildEgressPolicy(rules []EgressRule, presetDomains []string, now time.Time) egress.Policy {
	var out egress.Policy
	seen := map[string]bool{}
	for _, d := range presetDomains {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out.Rules = append(out.Rules, egress.Rule{Domain: d, Action: egress.ActionAllow, Ports: []uint16{80, 443}})
	}
	for _, r := range rules {
		if !ruleActive(r, now) {
			continue
		}
		if p, err := r.Proxy(); err == nil {
			out.Rules = append(out.Rules, p)
		}
	}
	return out
}

// 同时放行 path-style 与 virtual-host-style（bucket.endpoint），域名标 Platform 以允许解析内网。
func ObjectStoreEgressRules(endpoint string, secure bool, bucket string) []EgressRule {
	scheme := "http://"
	port := int32(80)
	if secure {
		scheme, port = "https://", 443
	}
	u, err := url.Parse(scheme + endpoint)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return nil
		}
		port = int32(n) //nolint:gosec // n <= 65535
	}
	host := strings.ToLower(u.Hostname())
	rules := hostRules(host, port)
	if _, err := netip.ParseAddr(host); err != nil && rules != nil && bucket != "" {
		rules = append(rules, EgressRule{Domain: strings.ToLower(bucket) + "." + host, Ports: []int32{port}, Action: egress.ActionAllow, Platform: true})
	}
	return rules
}

func PlatformEndpointEgressRules(addr string) []EgressRule {
	host, p, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return nil
	}
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil || n == 0 {
		return nil
	}
	return hostRules(strings.ToLower(host), int32(n)) //nolint:gosec // n <= 65535
}

func hostRules(host string, port int32) []EgressRule {
	if a, err := netip.ParseAddr(host); err == nil {
		a = a.WithZone("").Unmap()
		if egress.IsMetadata(a) {
			return nil
		}
		return []EgressRule{{CIDR: a.String(), Ports: []int32{port}, Action: egress.ActionAllow}}
	}
	return []EgressRule{{Domain: host, Ports: []int32{port}, Action: egress.ActionAllow, Platform: true}}
}

type EgressTarget struct {
	Domain string
	Port   int32
}

const (
	EgressAllowed = "allowed"
	EgressPending = "pending"
	EgressMissing = "missing"
	EgressDenied  = "denied"
)

func RemoteTarget(rawURL string) (EgressTarget, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return EgressTarget{}, false
	}
	host := strings.ToLower(u.Hostname())
	if _, err := netip.ParseAddr(host); err == nil {
		return EgressTarget{}, false
	}
	port := int32(443)
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return EgressTarget{}, false
		}
		port = int32(n) //nolint:gosec // n <= 65535
	}
	return EgressTarget{Domain: host, Port: port}, true
}

func (t EgressTarget) Rule() EgressRule {
	return EgressRule{Domain: t.Domain, Ports: []int32{t.Port}, Action: egress.ActionAllow}
}

func EgressTargetStatus(t EgressTarget, rules []EgressRule, now time.Time) string {
	for _, r := range rules {
		if r.Action == egress.ActionDeny && ruleActive(r, now) && r.Domain != "" && domainCovers(r.Domain, t.Domain) &&
			slices.Contains(effectivePorts(r.Ports), t.Port) {
			return EgressDenied
		}
	}
	target := t.Rule()
	// 这里只判断当前是否可达，不要求临时允许规则覆盖一个永久授权。
	target.ExpiresAt = &now
	if target.CoveredBy(rules, now) {
		return EgressAllowed
	}
	return EgressMissing
}

func PresetRules(domains []string) []EgressRule {
	out := make([]EgressRule, 0, len(domains))
	for _, d := range domains {
		out = append(out, EgressRule{Domain: d, Action: egress.ActionAllow})
	}
	return out
}
