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

// 出站规则的校验错误（需求文档 §8.6.7）。
var (
	// ErrEgressRuleInvalid 表示出站规则的字段或组合不合法。
	ErrEgressRuleInvalid = errors.New("invalid egress rule")
	// ErrEgressMetadata 表示规则试图放行禁止访问的云元数据地址。
	ErrEgressMetadata = errors.New("cloud metadata addresses can never be allowed")
)

// 出站规则字段上限（与 openapi EgressRuleInput、EgressRuleRequestInput、EgressRuleApproval 一致；按字符计）。
const (
	// MaxEgressRuleDomainLength 是出站域名规则的字符数上限。
	MaxEgressRuleDomainLength = 253
	// MaxEgressRuleCIDRLength 是出站 CIDR 字符串的字符数上限。
	MaxEgressRuleCIDRLength = 64
	// MaxEgressRulePorts 是单条出站规则允许指定的端口数上限。
	MaxEgressRulePorts = 32
	// MaxEgressRuleDescriptionLength 是出站规则说明的字符数上限。
	MaxEgressRuleDescriptionLength = 500
)

// EgressFieldError 表示规则的某个字段超出上限；API 以 details.field 返回字段名。
type EgressFieldError struct {
	Field string
	Max   int
}

// Error 描述超限字段与上限，供 HTTP 层映射为本地化字段错误。
func (e *EgressFieldError) Error() string {
	if e.Field == "ports" {
		return fmt.Sprintf("%v: at most %d ports", ErrEgressRuleInvalid, e.Max)
	}
	return fmt.Sprintf("%v: %s must be at most %d characters", ErrEgressRuleInvalid, e.Field, e.Max)
}

// Unwrap 使 errors.Is(err, ErrEgressRuleInvalid) 成立。
func (e *EgressFieldError) Unwrap() error { return ErrEgressRuleInvalid }

// ValidateEgressRuleDescription 校验规则说明的长度（按字符计）。
func ValidateEgressRuleDescription(desc string) error {
	if utf8.RuneCountInString(desc) > MaxEgressRuleDescriptionLength {
		return &EgressFieldError{Field: "description", Max: MaxEgressRuleDescriptionLength}
	}
	return nil
}

// EgressRule 是一条出站规则：域名（精确或 `*.` 通配）或 CIDR，端口（空为 80、443），允许或拒绝，可选到期时间。
type EgressRule struct {
	Domain    string
	CIDR      string
	Ports     []int32
	Action    string
	ExpiresAt *time.Time
	// Platform 标记平台自己的端点（注册服务、凭据代换、对象存储）：其域名可以解析到内网地址（egress.Rule.Platform）。
	Platform bool
}

// Normalize 规范化并校验规则：域名转小写，CIDR 取网络地址；云元数据地址的允许规则被拒绝。
// 写入路径（新增规则、提交与批准申请）都经过这里，字段上限也在这里校验；已存的规则读取时不再校验。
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

// Proxy 转换为出站代理的规则并校验。
func (r EgressRule) Proxy() (egress.Rule, error) {
	out := egress.Rule{Domain: r.Domain, Action: r.Action, Platform: r.Platform}
	if r.CIDR != "" {
		p, err := netip.ParsePrefix(r.CIDR)
		if err != nil {
			a, aerr := netip.ParseAddr(r.CIDR)
			if aerr != nil {
				return out, fmt.Errorf("%w: cidr %q", ErrEgressRuleInvalid, r.CIDR)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		out.CIDR = p.Masked()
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

// Private 报告规则是否放行私有地址段（审批与界面需要高亮风险，需求文档 §8.6.7）。
func (r EgressRule) Private() bool {
	p, err := r.Proxy()
	if err != nil || !p.CIDR.IsValid() || r.Action != egress.ActionAllow {
		return false
	}
	return egress.IsPrivate(p.CIDR.Addr()) || p.CIDR.Bits() < 8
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

// CoveredBy 报告允许规则 r 是否已被 allows 中的某条（生效中的）允许规则完全覆盖：项目管理员添加这类规则不需要审批。
// 域名规则被相同域名或覆盖它的通配规则覆盖；CIDR 规则被包含它的 CIDR 规则覆盖；端口必须是子集。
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
			rp, err1 := netip.ParsePrefix(r.CIDR)
			ap, err2 := netip.ParsePrefix(a.CIDR)
			if err1 == nil && err2 == nil && ap.Bits() <= rp.Bits() && ap.Contains(rp.Addr()) {
				return true
			}
		}
	}
	return false
}

// domainCovers 报告模式 cover 是否覆盖模式 d（d 也可以是通配）。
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

// EgressPreset 是内置的出站预设（需求文档 §8.6.7"内置预设"），租户管理员可逐项启用或停用，默认全部启用。
type EgressPreset struct {
	Key     string
	Domains []string
}

// PresetModelProviders 是根据租户已配置的模型供应商动态生成的预设。
const PresetModelProviders = "model_providers"

// PresetAgentPackages 是根据租户已启用的 ACP Agent 动态生成的预设（D-074）：实例启动时安装固定版本的制品所需的
// npm 源或二进制下载地址，不依赖租户是否开启 package_managers。
const PresetAgentPackages = "agent_packages"

// EgressPresets 是内置预设（模型供应商与 Agent 制品的域名在运行时生成）。
var EgressPresets = []EgressPreset{
	{Key: PresetModelProviders},
	{Key: PresetAgentPackages},
	// Agent 服务端点暂时只放行 opengent.com（2026-10-12 确认）；Agent 自身的遥测与登录端点不在默认白名单中，
	// 模型调用经"模型供应商"预设放行。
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

// EgressPresetKnown 报告预设是否存在。
func EgressPresetKnown(key string) bool {
	return slices.ContainsFunc(EgressPresets, func(p EgressPreset) bool { return p.Key == key })
}

// 模型供应商的凭据使用方式（D-057）。
const (
	// CredentialSubstitute 表示模型凭据优先经 Gateway 代换使用。
	CredentialSubstitute = "substitute"
	// CredentialDirect 表示模型凭据优先直接注入实例。
	CredentialDirect = "direct"
)

// ErrCredentialMode 表示凭据使用方式不是 substitute 或 direct。
var ErrCredentialMode = errors.New("credential_mode must be substitute or direct")

// ValidateCredentialMode 校验凭据使用方式。
func ValidateCredentialMode(m string) error {
	if m != CredentialSubstitute && m != CredentialDirect {
		return ErrCredentialMode
	}
	return nil
}

// 模型供应商下发到实例的方式。
const (
	// DeliverSubstitute 表示只向实例下发代换所需的占位凭据。
	DeliverSubstitute = "substitute"
	// DeliverDirect 表示向实例直接注入模型凭据。
	DeliverDirect = "direct"
	// DeliverNone 表示当前条件不允许下发模型凭据。
	DeliverNone = "none"
)

// ModelProviderDelivery 决定供应商如何下发（D-057）。canSubstitute：实例的 Runtime Agent 报告代换就绪；directAllowed：租户策略
// 允许直接注入且目标能做用户隔离。直接注入方式的供应商在允许时直接注入（管理员的显式选择），否则代换；代换方式的供应商
// 能代换时代换，否则在允许直接注入时退回直接注入（旧版 Runtime、平台未配置代换端点）。都不满足时不下发。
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

// ModelProviderReachedDirectly 报告实例是否可能直接访问供应商地址（因此需要出现在"模型供应商"出站预设中）：直接注入方式，
// 或平台没有凭据代换端点（代换方式也只能退回直接注入）。代换方式下实例只访问 Gateway。
func ModelProviderReachedDirectly(mode string, substitution bool) bool {
	return mode == CredentialDirect || !substitution
}

// ModelProviderDomain 返回模型供应商实际访问的域名（无效时返回空字符串）。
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
		return "" // IP 地址形式的供应商需要显式的 CIDR 规则
	}
	return strings.ToLower(u.Hostname())
}

// BuildEgressPolicy 合并租户规则、项目规则与启用的预设，生成出站代理的策略（拒绝优先由代理保证）。
// 过期的规则不下发。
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

// ObjectStoreEgressRules 返回实例访问平台对象存储所需的允许规则（快照直传，M2 S4）。endpoint 为 host[:port]；
// 预签名地址可能是路径风格（endpoint）或虚拟主机风格（bucket.endpoint），两者都放行。IP 字面量的端点用单地址 CIDR 规则
// 放行；域名形式的端点标为平台端点（可以解析到内网地址）。endpoint 无效时返回 nil。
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

// PlatformEndpointEgressRules 返回实例访问平台端点（host:port，例如实例注册服务，M2 V1）所需的允许规则；IP 字面量按单
// 地址 CIDR 放行，域名标为平台端点（私有部署常用解析到内网地址的主机名）。地址无效或是云元数据地址时返回 nil。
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
		if egress.IsMetadata(a) {
			return nil
		}
		return []EgressRule{{CIDR: a.String(), Ports: []int32{port}, Action: egress.ActionAllow}}
	}
	return []EgressRule{{Domain: host, Ports: []int32{port}, Action: egress.ActionAllow, Platform: true}}
}

// EgressTarget 是 MCP Server 或 Agent 插件需要访问的远程域名与端口（M1b S3）。
type EgressTarget struct {
	Domain string
	Port   int32
}

// 出站白名单中目标的状态。
const (
	// EgressAllowed 表示远程目标当前被生效的出站规则允许。
	EgressAllowed = "allowed"
	// EgressPending 表示远程目标的放行申请正在等待审批。
	EgressPending = "pending"
	// EgressMissing 表示远程目标尚无适用的放行规则。
	EgressMissing = "missing"
	// EgressDenied 表示远程目标被生效的拒绝规则阻止。
	EgressDenied = "denied"
)

// RemoteTarget 从远程 MCP 的地址取出域名与端口（缺省 443）。IP 字面量与无效地址返回 false。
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

// Rule 返回放行该目标的规则。
func (t EgressTarget) Rule() EgressRule {
	return EgressRule{Domain: t.Domain, Ports: []int32{t.Port}, Action: egress.ActionAllow}
}

// EgressTargetStatus 判断目标在规则中的状态：被生效中的拒绝规则覆盖为 denied（拒绝优先），被允许规则覆盖为 allowed，否则 missing。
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

// PresetRules 把启用的预设域名转换为允许规则（端口 80、443），用于判断目标是否已被预设放行。
func PresetRules(domains []string) []EgressRule {
	out := make([]EgressRule, 0, len(domains))
	for _, d := range domains {
		out = append(out, EgressRule{Domain: d, Action: egress.ActionAllow})
	}
	return out
}
