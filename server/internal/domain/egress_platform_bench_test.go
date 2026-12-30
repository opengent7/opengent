package domain

import (
	"fmt"
	"strconv"
	"testing"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/provider"
)

func buildAllowRules(n int) []egress.Rule {
	rules := make([]egress.Rule, n)
	for i := range n {
		rules[i] = egress.Rule{
			Domain: fmt.Sprintf("svc-%05d.tenant-%03d.example.com", i, i%100),
			Action: egress.ActionAllow,
		}
	}
	return rules
}

func buildAllowRulesWildcardAndApex(n int) []egress.Rule {
	rules := make([]egress.Rule, n)
	for i := range n {
		if i%2 == 0 {
			rules[i] = egress.Rule{
				Domain: fmt.Sprintf("*.svc-%05d.example.com", i),
				Action: egress.ActionAllow,
			}
		} else {
			rules[i] = egress.Rule{
				Domain: fmt.Sprintf("svc-%05d.example.com", i-1),
				Action: egress.ActionAllow,
			}
		}
	}
	return rules
}

func buildAllowXDenyDisjoint(nAllow, nDeny int) []egress.Rule {
	rules := make([]egress.Rule, 0, nAllow+nDeny)
	for i := range nAllow {
		if i%4 == 0 {
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("*.allow-%05d.allowed.example", i),
				Action: egress.ActionAllow,
			})
		} else {
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("host-%05d.allow-%04d.allowed.example", i, i%500),
				Action: egress.ActionAllow,
			})
		}
	}
	for j := range nDeny {
		if j%4 == 0 {
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("*.deny-%05d.blocked.invalid", j),
				Action: egress.ActionDeny,
			})
		} else {
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("host-%05d.deny-%04d.blocked.invalid", j, j%500),
				Action: egress.ActionDeny,
			})
		}
	}
	return rules
}

func buildAllowXDenyBadConditions(nAllow, nDeny int) []egress.Rule {
	rules := make([]egress.Rule, 0, nAllow+nDeny)
	for i := range nAllow {
		switch i % 5 {
		case 0:
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("*.grp-%04d.corp.example.com", i%200),
				Ports:  []uint16{443},
				Action: egress.ActionAllow,
			})
		case 1:
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("*.grp-%04d.corp.example.com", (i-1)%200),
				Ports:  []uint16{80, 443},
				Action: egress.ActionAllow,
			})
		case 2:
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("app-%05d.env-%02d.grp-%04d.corp.example.com", i, i%10, i%200),
				Action: egress.ActionAllow,
			})
		case 3:
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("pkg-%05d.registry.example.org", i),
				Ports:  []uint16{443},
				Action: egress.ActionAllow,
			})
		default:
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("grp-%04d.corp.example.com", i%200),
				Action: egress.ActionAllow,
			})
		}
	}
	for j := range nDeny {
		switch j % 5 {
		case 0:
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("bad-%05d.grp-%04d.corp.example.com", j, j%200),
				Ports:  []uint16{443},
				Action: egress.ActionDeny,
			})
		case 1:
			rules = append(rules, egress.Rule{
				Domain: "*.corp.example.com",
				Ports:  []uint16{443},
				Action: egress.ActionDeny,
			})
		case 2:
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("*.env-%02d.grp-%04d.corp.example.com", j%10, j%200),
				Action: egress.ActionDeny,
			})
		case 3:
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("other-%05d.blocked.example.net", j),
				Action: egress.ActionDeny,
			})
		default:
			rules = append(rules, egress.Rule{
				Domain: fmt.Sprintf("pkg-%05d.registry.example.org", j),
				Action: egress.ActionDeny,
			})
		}
	}
	return rules
}

func BenchmarkTranslatePlatformEgress_AllowOnly(b *testing.B) {
	for _, n := range []int{100, 1000, 5000} {
		b.Run("N="+strconv.Itoa(n), func(b *testing.B) {
			rules := buildAllowRules(n)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out, _, err := TranslatePlatformEgress(rules, platformAddrs, specE2B)
				if err != nil || len(out.AllowDomains) != n {
					b.Fatalf("unexpected result: err=%v len=%d", err, len(out.AllowDomains))
				}
			}
		})
	}
}

func BenchmarkTranslatePlatformEgress_AllowOnly_DaytonaApex(b *testing.B) {
	spec := provider.EgressSpec{
		Domains: true, Wildcards: true, WildcardIncludesApex: true, PlainHTTP: true, PrivateDenied: true,
	}
	for _, n := range []int{100, 1000, 5000} {
		b.Run("N="+strconv.Itoa(n), func(b *testing.B) {
			rules := buildAllowRulesWildcardAndApex(n)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out, _, err := TranslatePlatformEgress(rules, platformAddrs, spec)
				if err != nil || len(out.AllowDomains) != n {
					b.Fatalf("unexpected result: err=%v len=%d", err, len(out.AllowDomains))
				}
			}
		})
	}
}

func BenchmarkTranslatePlatformEgress_AllowXDeny_Disjoint(b *testing.B) {
	for _, size := range []int{1000, 5000} {
		b.Run(fmt.Sprintf("%dx%d", size, size), func(b *testing.B) {
			rules := buildAllowXDenyDisjoint(size, size)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out, _, err := TranslatePlatformEgress(rules, platformAddrs, specE2B)
				if err != nil || len(out.AllowDomains) != size {
					b.Fatalf("unexpected result: err=%v len=%d", err, len(out.AllowDomains))
				}
			}
		})
	}
}

func BenchmarkTranslatePlatformEgress_AllowXDeny_BadConditions(b *testing.B) {
	for _, size := range []int{1000, 5000} {
		b.Run(fmt.Sprintf("%dx%d_Full", size, size), func(b *testing.B) {
			rules := buildAllowXDenyBadConditions(size, size)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out, _, err := TranslatePlatformEgress(rules, platformAddrs, specFull)
				if err != nil || len(out.AllowDomains) == 0 {
					b.Fatalf("unexpected result: err=%v len=%d", err, len(out.AllowDomains))
				}
			}
		})
		b.Run(fmt.Sprintf("%dx%d_E2B", size, size), func(b *testing.B) {
			rules := buildAllowXDenyBadConditions(size, size)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				_, _, err := TranslatePlatformEgress(rules, platformAddrs, specE2B)
				if err != nil {
					b.Fatalf("unexpected err=%v", err)
				}
			}
		})
	}
}
