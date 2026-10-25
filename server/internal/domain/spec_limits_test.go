package domain

import (
	"errors"
	"strings"
	"testing"
)

// 这些上限与 openapi.yaml 中的 maxItems / maxLength 一致；长度按字符计，多字节字符算一个字符。

func TestValidateInvitationProjects(t *testing.T) {
	ids := func(n int) []string { return make([]string, n) }
	for _, tc := range []struct {
		name string
		in   []string
		want error
	}{
		{"none", nil, nil},
		{"at limit", ids(MaxInvitationProjects), nil},
		{"over limit", ids(MaxInvitationProjects + 1), ErrTooManyInvitationProjects},
	} {
		if err := ValidateInvitationProjects(tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestValidateEgressRuleDescription(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		ok   bool
	}{
		{"empty", "", true},
		{"ascii at limit", strings.Repeat("a", 500), true},
		{"ascii over limit", strings.Repeat("a", 501), false},
		// 500 个汉字是 1500 字节，按字符计仍在上限内。
		{"multibyte at limit", strings.Repeat("规", 500), true},
		{"multibyte over limit", strings.Repeat("规", 501), false},
	} {
		err := ValidateEgressRuleDescription(tc.in)
		if tc.ok != (err == nil) {
			t.Errorf("%s: err = %v", tc.name, err)
			continue
		}
		var fe *EgressFieldError
		if err != nil && (!errors.As(err, &fe) || fe.Field != "description" || !errors.Is(err, ErrEgressRuleInvalid)) {
			t.Errorf("%s: err = %#v, want description field error", tc.name, err)
		}
	}
}

func TestEgressRuleNormalizeLimits(t *testing.T) {
	ports := func(n int) []int32 {
		out := make([]int32, n)
		for i := range out {
			out[i] = int32(1000 + i) //nolint:gosec // 测试中的小整数
		}
		return out
	}
	// 253 个字符的合法域名：三个 63 字符的标签 + 一个 61 字符的标签。
	label := func(c string, n int) string { return strings.Repeat(c, n) }
	domain253 := label("a", 63) + "." + label("b", 63) + "." + label("c", 63) + "." + label("d", 61)
	for _, tc := range []struct {
		name  string
		in    EgressRule
		field string // 为空表示通过
	}{
		{"ports at limit", EgressRule{Domain: "example.com", Action: "allow", Ports: ports(MaxEgressRulePorts)}, ""},
		{"ports over limit", EgressRule{Domain: "example.com", Action: "allow", Ports: ports(MaxEgressRulePorts + 1)}, "ports"},
		// 上限按请求中的条目计，即使去重后不超过。
		{"duplicate ports over limit", EgressRule{Domain: "example.com", Action: "allow", Ports: make([]int32, MaxEgressRulePorts+1)}, "ports"},
		{"domain at limit", EgressRule{Domain: domain253, Action: "allow"}, ""},
		{"wildcard over limit", EgressRule{Domain: "*." + domain253, Action: "allow"}, "domain"},
		{"cidr over limit", EgressRule{CIDR: strings.Repeat("1", MaxEgressRuleCIDRLength+1), Action: "allow"}, "cidr"},
	} {
		_, err := tc.in.Normalize()
		if tc.field == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", tc.name, err)
			}
			continue
		}
		var fe *EgressFieldError
		if !errors.As(err, &fe) || fe.Field != tc.field {
			t.Errorf("%s: err = %v, want field %s", tc.name, err, tc.field)
		}
	}
}

func TestSandboxTargetLabelLimits(t *testing.T) {
	saas := SandboxTarget{Driver: "e2b", Hosting: "saas", Endpoint: "https://api.e2b.dev", Region: "us-west", DataProcessor: "E2B Inc.", MaxConcurrency: 20, Acknowledged: true}
	for _, tc := range []struct {
		name         string
		region, proc string
		want         error
	}{
		{"region at limit", strings.Repeat("r", 100), "p", nil},
		{"region over limit", strings.Repeat("r", 101), "p", ErrSandboxRegionTooLong},
		{"multibyte region at limit", strings.Repeat("华", 100), "p", nil},
		{"multibyte region over limit", strings.Repeat("华", 101), "p", ErrSandboxRegionTooLong},
		{"processor at limit", "r", strings.Repeat("p", 200), nil},
		{"processor over limit", "r", strings.Repeat("p", 201), ErrSandboxProcessorTooLong},
		{"multibyte processor at limit", "r", strings.Repeat("云", 200), nil},
		{"multibyte processor over limit", "r", strings.Repeat("云", 201), ErrSandboxProcessorTooLong},
	} {
		s := saas
		s.Region, s.DataProcessor = tc.region, tc.proc
		if err := s.Validate(); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}
