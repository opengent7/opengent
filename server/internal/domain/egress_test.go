package domain

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestEgressRuleNormalize(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   EgressRule
		want EgressRule
		err  error
	}{
		{"domain lowercased", EgressRule{Domain: " API.Example.com. ", Action: "allow"}, EgressRule{Domain: "api.example.com", Action: "allow"}, nil},
		{"wildcard", EgressRule{Domain: "*.github.com", Action: "allow", Ports: []int32{443, 443, 22}}, EgressRule{Domain: "*.github.com", Action: "allow", Ports: []int32{22, 443}}, nil},
		{"cidr masked", EgressRule{CIDR: "10.1.2.3/16", Action: "allow", Ports: []int32{5432}}, EgressRule{CIDR: "10.1.0.0/16", Action: "allow", Ports: []int32{5432}}, nil},
		{"single ip", EgressRule{CIDR: "203.0.113.9", Action: "deny"}, EgressRule{CIDR: "203.0.113.9/32", Action: "deny"}, nil},
		{"metadata allow", EgressRule{CIDR: "169.254.169.254/32", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"Oracle metadata allow", EgressRule{CIDR: "192.0.0.192", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"mapped Oracle metadata allow", EgressRule{CIDR: "::ffff:192.0.0.192/128", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"Tencent metadata normalized", EgressRule{Domain: " Metadata.TencentYun.Com. ", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"Tencent wildcard normalized", EgressRule{Domain: " *.TencentYun.Com. ", Action: "allow"}, EgressRule{Domain: "*.tencentyun.com", Action: "allow"}, nil},
		{"TLD wildcard", EgressRule{Domain: "*.COM", Action: "allow"}, EgressRule{Domain: "*.com", Action: "allow"}, nil},
		{"metadata subdomain wildcard", EgressRule{Domain: "*.Metadata.TencentYun.Com.", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"GCP short metadata normalized", EgressRule{Domain: " METADATA. ", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"everything allow", EgressRule{CIDR: "0.0.0.0/0", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"metadata deny ok", EgressRule{CIDR: "169.254.169.254/32", Action: "deny"}, EgressRule{CIDR: "169.254.169.254/32", Action: "deny"}, nil},
		{"both", EgressRule{Domain: "a.com", CIDR: "10.0.0.0/8", Action: "allow"}, EgressRule{}, ErrEgressRuleInvalid},
		{"bad port", EgressRule{Domain: "a.com", Action: "allow", Ports: []int32{70000}}, EgressRule{}, ErrEgressRuleInvalid},
		{"bad action", EgressRule{Domain: "a.com", Action: "maybe"}, EgressRule{}, ErrEgressRuleInvalid},
		{"bad cidr", EgressRule{CIDR: "10.0.0.0/40", Action: "allow"}, EgressRule{}, ErrEgressRuleInvalid},
	} {
		got, err := tc.in.Normalize()
		if !errors.Is(err, tc.err) {
			t.Errorf("%s: err %v, want %v", tc.name, err, tc.err)
			continue
		}
		if err == nil && (got.Domain != tc.want.Domain || got.CIDR != tc.want.CIDR || len(got.Ports) != len(tc.want.Ports)) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if !(EgressRule{CIDR: "10.0.0.0/8", Action: "allow"}).Private() || (EgressRule{CIDR: "203.0.113.0/24", Action: "allow"}).Private() {
		t.Error("Private")
	}
}

func TestEgressRuleCoveredBy(t *testing.T) {
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	soon := now.Add(time.Hour)
	later := now.Add(2 * time.Hour)
	tenant := []EgressRule{
		{Domain: "*.example.com", Action: "allow"},
		{Domain: "git.corp.test", Action: "allow", Ports: []int32{22, 443}},
		{CIDR: "10.20.0.0/16", Action: "allow", Ports: []int32{5432}},
		{Domain: "old.test", Action: "allow", ExpiresAt: &past},
		{Domain: "temporary.test", Action: "allow", ExpiresAt: &soon},
		{Domain: "evil.example.com", Action: "deny"},
	}
	for _, tc := range []struct {
		name string
		r    EgressRule
		want bool
	}{
		{"subdomain under wildcard", EgressRule{Domain: "api.example.com", Action: "allow"}, true},
		{"narrower wildcard", EgressRule{Domain: "*.api.example.com", Action: "allow"}, true},
		{"wildcard does not cover apex", EgressRule{Domain: "example.com", Action: "allow"}, false},
		{"exact with port subset", EgressRule{Domain: "git.corp.test", Action: "allow", Ports: []int32{22}}, true},
		{"port not covered", EgressRule{Domain: "git.corp.test", Action: "allow", Ports: []int32{80}}, false},
		{"cidr inside", EgressRule{CIDR: "10.20.3.0/24", Action: "allow", Ports: []int32{5432}}, true},
		{"cidr wider", EgressRule{CIDR: "10.0.0.0/8", Action: "allow", Ports: []int32{5432}}, false},
		{"expired tenant rule", EgressRule{Domain: "old.test", Action: "allow"}, false},
		{"shorter expiry", EgressRule{Domain: "temporary.test", Action: "allow", ExpiresAt: &soon}, true},
		{"later expiry", EgressRule{Domain: "temporary.test", Action: "allow", ExpiresAt: &later}, false},
		{"permanent over temporary", EgressRule{Domain: "temporary.test", Action: "allow"}, false},
		{"deny never needs approval", EgressRule{Domain: "anything.test", Action: "deny"}, true},
		{"uncovered", EgressRule{Domain: "pypi.org", Action: "allow"}, false},
	} {
		if got := tc.r.CoveredBy(tenant, now); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestBuildEgressPolicy(t *testing.T) {
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	p := BuildEgressPolicy([]EgressRule{
		{Domain: "api.example.com", Action: "allow"},
		{Domain: "old.test", Action: "allow", ExpiresAt: &past},
		{CIDR: "10.0.0.0/8", Action: "deny"},
	}, []string{"github.com", "github.com", ""}, now)
	if len(p.Rules) != 3 || p.Rules[0].Domain != "github.com" {
		t.Fatalf("policy: %+v", p.Rules)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if !p.DomainAllowed("api.example.com", 443, now) || p.DomainAllowed("old.test", 443, now) {
		t.Fatal("expired rules must not be delivered")
	}
	for _, tc := range []struct {
		providerType string
		baseURL      string
		want         string
	}{
		{ModelProviderAnthropic, "", "api.anthropic.com"},
		{ModelProviderOpenAI, "", "api.openai.com"},
		{ModelProviderOpenAI, "https://API.Example.com/v1", "api.example.com"},
		{ModelProviderOpenAI, "http://10.0.0.5:8080", ""},
		{"unknown", "", ""},
	} {
		if got := ModelProviderDomain(tc.providerType, tc.baseURL); got != tc.want {
			t.Errorf("ModelProviderDomain(%q, %q) = %q, want %q", tc.providerType, tc.baseURL, got, tc.want)
		}
	}
	for _, preset := range EgressPresets {
		for _, d := range preset.Domains {
			if _, err := (EgressRule{Domain: d, Action: "allow"}).Normalize(); err != nil {
				t.Errorf("preset %s domain %s: %v", preset.Key, d, err)
			}
		}
	}
}

func TestCapabilityEgressTargets(t *testing.T) {
	now := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		url    string
		want   EgressTarget
		parsed bool
	}{
		{"https://MCP.Example.com/x", EgressTarget{"mcp.example.com", 443}, true},
		{"https://mcp.example.com:8443/x", EgressTarget{"mcp.example.com", 8443}, true},
		{"https://10.0.0.1/x", EgressTarget{}, false},
		{"::bad", EgressTarget{}, false},
	}
	for _, c := range cases {
		got, ok := RemoteTarget(c.url)
		if ok != c.parsed || got != c.want {
			t.Errorf("%s: %+v %v", c.url, got, ok)
		}
	}
	past := now.Add(-time.Hour)
	rules := []EgressRule{
		{Domain: "*.example.com", Action: "allow"},
		{Domain: "api.example.org", Ports: []int32{8443}, Action: "allow"},
		{Domain: "evil.example.com", Action: "deny"},
		{Domain: "old.example.net", Action: "allow", ExpiresAt: &past},
	}
	statuses := []struct {
		t    EgressTarget
		want string
	}{
		{EgressTarget{"mcp.example.com", 443}, EgressAllowed},
		{EgressTarget{"mcp.example.com", 8443}, EgressMissing},
		{EgressTarget{"api.example.org", 8443}, EgressAllowed},
		{EgressTarget{"evil.example.com", 443}, EgressDenied},
		{EgressTarget{"old.example.net", 443}, EgressMissing},
		{EgressTarget{"github.com", 443}, EgressMissing},
	}
	for _, c := range statuses {
		if got := EgressTargetStatus(c.t, rules, now); got != c.want {
			t.Errorf("%+v: got %s, want %s", c.t, got, c.want)
		}
	}
	if got := EgressTargetStatus(EgressTarget{"github.com", 443}, PresetRules([]string{"github.com"}), now); got != EgressAllowed {
		t.Errorf("preset: %s", got)
	}
}

func TestObjectStoreEgressRules(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		secure   bool
		want     []string // domain 或 cidr + ":" + 端口
	}{
		{"oss-cn-hangzhou.aliyuncs.com", true, []string{"oss-cn-hangzhou.aliyuncs.com:443", "snaps.oss-cn-hangzhou.aliyuncs.com:443"}},
		{"MinIO.internal:9000", false, []string{"minio.internal:9000", "snaps.minio.internal:9000"}},
		{"10.0.0.5:9000", false, []string{"10.0.0.5/32:9000"}},
		{"169.254.169.254", false, nil},
		{"bad:port", true, nil},
	} {
		var got []string
		for _, r := range ObjectStoreEgressRules(tc.endpoint, tc.secure, "snaps") {
			n, err := r.Normalize()
			if err != nil {
				t.Fatalf("%s: %v", tc.endpoint, err)
			}
			for _, p := range n.Ports {
				target := n.Domain
				if n.CIDR != "" {
					target = n.CIDR
				}
				got = append(got, target+":"+strconv.Itoa(int(p)))
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.endpoint, got, tc.want)
		}
	}
}

func TestPlatformEndpointEgressRules(t *testing.T) {
	for addr, want := range map[string]string{
		"enroll.opengent.example:7445": "enroll.opengent.example|:7445",
		"10.1.2.3:7445":                "|10.1.2.3/32:7445",
		"169.254.169.254:80":           "",
		"no-port":                      "",
	} {
		got := ""
		for _, r := range PlatformEndpointEgressRules(addr) {
			n, err := r.Normalize()
			if err != nil {
				t.Fatal(err)
			}
			got = n.Domain + "|" + n.CIDR + ":" + strconv.Itoa(int(n.Ports[0]))
			// 只有域名形式的平台端点需要解析到内网地址的例外；IP 字面量已由 CIDR 规则显式放行。
			if r.Platform != (n.Domain != "") {
				t.Errorf("%s: platform = %v", addr, r.Platform)
			}
			if p, err := r.Proxy(); err != nil || p.Platform != r.Platform {
				t.Errorf("%s: proxy rule %+v %v", addr, p, err)
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
}

func TestModelProviderDelivery(t *testing.T) {
	for _, tc := range []struct {
		mode                         string
		canSubstitute, directAllowed bool
		want                         string
	}{
		{CredentialSubstitute, true, true, DeliverSubstitute},
		{CredentialSubstitute, true, false, DeliverSubstitute},
		// 旧版 Runtime 或平台未配置代换端点：允许时退回直接注入，否则不下发。
		{CredentialSubstitute, false, true, DeliverDirect},
		{CredentialSubstitute, false, false, DeliverNone},
		// 直接注入是管理员的显式选择；不允许时（策略关闭、目标不能做用户隔离）改为代换。
		{CredentialDirect, true, true, DeliverDirect},
		{CredentialDirect, true, false, DeliverSubstitute},
		{CredentialDirect, false, true, DeliverDirect},
		{CredentialDirect, false, false, DeliverNone},
	} {
		if got := ModelProviderDelivery(tc.mode, tc.canSubstitute, tc.directAllowed); got != tc.want {
			t.Errorf("%s substitute=%v direct=%v: %s, want %s", tc.mode, tc.canSubstitute, tc.directAllowed, got, tc.want)
		}
	}
	if ModelProviderReachedDirectly(CredentialSubstitute, true) || !ModelProviderReachedDirectly(CredentialSubstitute, false) ||
		!ModelProviderReachedDirectly(CredentialDirect, true) {
		t.Error("only providers that may be reached directly belong in the model provider preset")
	}
	if ValidateCredentialMode("proxy") == nil || ValidateCredentialMode(CredentialDirect) != nil {
		t.Error("credential mode validation")
	}
}

func TestEgressTargetStatusTemporaryRule(t *testing.T) {
	now := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)
	rules := []EgressRule{{Domain: "mcp.example.com", Action: "allow", ExpiresAt: &expires}}
	target := EgressTarget{Domain: "mcp.example.com", Port: 443}
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"before expiry", now, EgressAllowed},
		{"at expiry", expires, EgressMissing},
		{"after expiry", expires.Add(time.Second), EgressMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EgressTargetStatus(target, rules, tc.at); got != tc.want {
				t.Errorf("EgressTargetStatus = %s, want %s", got, tc.want)
			}
		})
	}
	if target.Rule().CoveredBy(rules, now) {
		t.Fatal("a temporary allow must not authorize a permanent rule")
	}
	rules = append(rules, EgressRule{Domain: "mcp.example.com", Action: "deny", ExpiresAt: &expires})
	if got := EgressTargetStatus(target, rules, now); got != EgressDenied {
		t.Errorf("temporary deny must take priority, got %s", got)
	}
}
