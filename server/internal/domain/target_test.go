package domain

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestTargetValidation(t *testing.T) {
	for typ, ok := range map[string]bool{"docker": true, "kubernetes": true, "ssh": true, "lambda": false} {
		if (ValidateTargetType(typ) == nil) != ok {
			t.Errorf("target type %s: want accepted=%v", typ, ok)
		}
	}
	for l, ok := range map[string]bool{"standard": true, "gvisor": true, "kata": true, "runc": false} {
		if (ValidateSandboxLevel(l) == nil) != ok {
			t.Errorf("sandbox %s", l)
		}
	}
	cases := []struct {
		mode string
		ids  []string
		ok   bool
	}{
		{"tenant", nil, true}, {"projects", []string{"p"}, true}, {"projects", nil, false}, {"public", nil, false},
	}
	for _, c := range cases {
		if (ValidateVisibility(c.mode, c.ids) == nil) != c.ok {
			t.Errorf("visibility %s %v", c.mode, c.ids)
		}
	}
}

func TestRegisteredSandboxOptionsUseDescriptorWhitelist(t *testing.T) {
	desc := SandboxDriverDescriptor{
		Driver:      "acme-v2",
		Hostings:    []string{SandboxSelfHosted},
		OptionSpecs: []SandboxDriverOptionSpec{{Key: "workspace", Storage: SandboxOptionStorageExtraOptions, Required: true, Addressing: true, MaxLength: 64}},
	}
	if err := ValidateSandboxExtraOptionsWithDescriptor(desc, map[string]string{"workspace": "team-7"}); err != nil {
		t.Fatalf("valid registered option rejected: %v", err)
	}
	for _, opts := range []map[string]string{
		{},
		{"workspace": strings.Repeat("a", 65)},
		{"unknown": "value"},
	} {
		if err := ValidateSandboxExtraOptionsWithDescriptor(desc, opts); err == nil {
			t.Fatalf("invalid options accepted: %#v", opts)
		}
	}
}

func TestNodeAndTargetStatus(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	fresh, edge, stale := now.Add(-time.Minute), now.Add(-NodeOfflineGrace), now.Add(-NodeOfflineGrace-time.Second)
	cases := []struct {
		hb   *time.Time
		want string
	}{{nil, NodePending}, {&fresh, NodeReady}, {&edge, NodeReady}, {&stale, NodeNotReady}}
	for _, c := range cases {
		if got := NodeStatus(c.hb, now); got != c.want {
			t.Errorf("heartbeat %v: got %s, want %s", c.hb, got, c.want)
		}
	}
	tcases := []struct {
		nodes []NodeView
		want  string
	}{
		{nil, TargetPending},
		{[]NodeView{{NodeReady, false}}, TargetReady},
		{[]NodeView{{NodeReady, true}, {NodeNotReady, false}}, TargetNotReady},
		{[]NodeView{{NodePending, false}, {NodeReady, false}}, TargetReady},
	}
	for _, c := range tcases {
		if got := TargetStatus(c.nodes); got != c.want {
			t.Errorf("%v: got %s, want %s", c.nodes, got, c.want)
		}
	}
}

func TestAPITargetStatus(t *testing.T) {
	for _, tc := range []struct {
		nodes   string
		healthy bool
		want    string
	}{
		{TargetReady, true, TargetReady},
		{TargetReady, false, TargetNotReady},
		{TargetPending, false, TargetPending},
		{TargetNotReady, true, TargetNotReady},
	} {
		if got := APITargetStatus(tc.nodes, tc.healthy); got != tc.want {
			t.Errorf("APITargetStatus(%s, %v) = %s, want %s", tc.nodes, tc.healthy, got, tc.want)
		}
	}
}

func TestSandboxTargetValidation(t *testing.T) {
	ok := SandboxTarget{Driver: "opensandbox", Hosting: "self-hosted", Endpoint: "http://10.0.0.5:8090", MaxConcurrency: 4}
	saas := SandboxTarget{Driver: "e2b", Hosting: "saas", Endpoint: "https://api.e2b.dev", Region: "us-west", DataProcessor: "E2B Inc.", MaxConcurrency: 20, Acknowledged: true}
	for _, tc := range []struct {
		name   string
		mutate func(*SandboxTarget)
		base   SandboxTarget
		want   error
	}{
		{"self-hosted opensandbox", nil, ok, nil},
		{"saas e2b", nil, saas, nil},
		{"self-hosted e2b", func(s *SandboxTarget) { s.Hosting = "self-hosted" }, saas, nil},
		{"self-hosted cubesandbox", func(s *SandboxTarget) {
			s.Driver, s.Hosting, s.Endpoint, s.SandboxURL = "cubesandbox", "self-hosted", "http://10.0.0.5:80", "http://10.0.0.5:80"
		}, saas, nil},
		{"cubesandbox as saas", func(s *SandboxTarget) { s.Driver = "cubesandbox" }, saas, ErrInvalidSandboxHosting},
		{"cubesandbox over public http", func(s *SandboxTarget) {
			s.Driver, s.Hosting, s.Endpoint = "cubesandbox", "self-hosted", "http://cube.example.com"
		}, saas, ErrSandboxPlainHTTP},
		{"self-hosted space", func(s *SandboxTarget) {
			s.Driver, s.Hosting, s.Endpoint, s.SandboxURL = "space", "self-hosted", "http://10.0.0.5:8080", "http://10.0.0.5:8090"
		}, saas, nil},
		{"space as saas", func(s *SandboxTarget) { s.Driver = "space" }, saas, ErrInvalidSandboxHosting},
		{"space over public http", func(s *SandboxTarget) {
			s.Driver, s.Hosting, s.Endpoint, s.SandboxURL = "space", "self-hosted", "http://10.0.0.5:8080", "http://space.example.com:8090"
		}, saas, ErrSandboxPlainHTTP},
		{"unknown driver", func(s *SandboxTarget) { s.Driver = "modal" }, ok, ErrInvalidSandboxDriver},
		{"vercel saas", func(s *SandboxTarget) {
			s.Driver, s.Endpoint, s.Options = "vercel", "https://api.vercel.com", map[string]string{"team_id": "team_abc", "project_id": "prj_def"}
		}, saas, nil},
		{"vercel self-hosted", func(s *SandboxTarget) {
			s.Driver, s.Hosting, s.Endpoint, s.Options = "vercel", "self-hosted", "https://api.vercel.com", map[string]string{"team_id": "t", "project_id": "p"}
		}, saas, ErrInvalidSandboxHosting},
		{"vercel without project", func(s *SandboxTarget) {
			s.Driver, s.Endpoint, s.Options = "vercel", "https://api.vercel.com", map[string]string{"team_id": "team_abc"}
		}, saas, ErrInvalidSandboxOptions},
		{"vercel with region", func(s *SandboxTarget) {
			s.Driver, s.Endpoint, s.Options = "vercel", "https://api.vercel.com", map[string]string{"team_id": "t", "project_id": "p", "region": "fra1"}
		}, saas, nil},
		{"vercel with an unknown option", func(s *SandboxTarget) {
			s.Driver, s.Endpoint, s.Options = "vercel", "https://api.vercel.com", map[string]string{"team_id": "t", "project_id": "p", "token": "x"}
		}, saas, ErrInvalidSandboxOptions},
		{"vercel over http", func(s *SandboxTarget) {
			s.Driver, s.Endpoint, s.Options = "vercel", "http://10.0.0.5", map[string]string{"team_id": "t", "project_id": "p"}
		}, saas, ErrSandboxSaaSPlainHTTP},
		{"daytona without region", func(s *SandboxTarget) { s.Driver, s.Endpoint = "daytona", "https://app.daytona.io/api" }, saas, nil},
		{"daytona with region", func(s *SandboxTarget) {
			s.Driver, s.Endpoint, s.Options = "daytona", "https://app.daytona.io/api", map[string]string{"region": "eu"}
		}, saas, nil},
		{"daytona with a vercel option", func(s *SandboxTarget) {
			s.Driver, s.Endpoint, s.Options = "daytona", "https://app.daytona.io/api", map[string]string{"team_id": "t"}
		}, saas, ErrInvalidSandboxOptions},
		{"options for e2b", func(s *SandboxTarget) { s.Options = map[string]string{"region": "us"} }, saas, ErrInvalidSandboxOptions},
		{"empty options for opensandbox", func(s *SandboxTarget) { s.Options = map[string]string{} }, ok, nil},
		{"option value with a newline", func(s *SandboxTarget) {
			s.Driver, s.Endpoint, s.Options = "daytona", "https://app.daytona.io/api", map[string]string{"region": "eu\nx"}
		}, saas, ErrInvalidSandboxOptions},
		{"opensandbox as saas", func(s *SandboxTarget) { s.Hosting = "saas" }, ok, ErrInvalidSandboxHosting},
		{"saas without acknowledgement", func(s *SandboxTarget) { s.Acknowledged = false }, saas, ErrSandboxSaaSLabels},
		{"saas without region", func(s *SandboxTarget) { s.Region = " " }, saas, ErrSandboxSaaSLabels},
		{"saas without processor", func(s *SandboxTarget) { s.DataProcessor = "" }, saas, ErrSandboxSaaSLabels},
		{"endpoint with credentials", func(s *SandboxTarget) { s.Endpoint = "https://user:pw@api.e2b.dev" }, saas, ErrInvalidSandboxEndpoint},
		{"endpoint with query", func(s *SandboxTarget) { s.Endpoint = "https://api.e2b.dev/v1?api_key=sk-1" }, saas, ErrInvalidSandboxEndpoint},
		{"endpoint with fragment", func(s *SandboxTarget) { s.Endpoint = "https://api.e2b.dev/v1#frag" }, saas, ErrInvalidSandboxEndpoint},
		{"endpoint with valid path", func(s *SandboxTarget) { s.Endpoint = "https://proxy.example.com/e2b/v1" }, saas, nil},
		{"endpoint without scheme", func(s *SandboxTarget) { s.Endpoint = "10.0.0.5:8090" }, ok, ErrInvalidSandboxEndpoint},
		{"zero concurrency", func(s *SandboxTarget) { s.MaxConcurrency = 0 }, ok, ErrInvalidConcurrency},
		{"e2b embed over private http", func(s *SandboxTarget) {
			s.Hosting, s.Endpoint, s.SandboxURL = "self-hosted", "http://192.168.31.234:3000", "http://192.168.31.234:3002"
		}, saas, nil},
		{"e2b sandbox url with query", func(s *SandboxTarget) {
			s.Hosting, s.Endpoint, s.SandboxURL = "self-hosted", "http://192.168.31.234:3000", "http://192.168.31.234:3002?token=x"
		}, saas, ErrInvalidSandboxURL},
		{"e2b sandbox url with fragment", func(s *SandboxTarget) {
			s.Hosting, s.Endpoint, s.SandboxURL = "self-hosted", "http://192.168.31.234:3000", "http://192.168.31.234:3002#x"
		}, saas, ErrInvalidSandboxURL},
		{"e2b over public http", func(s *SandboxTarget) { s.Endpoint = "http://api.e2b.dev" }, saas, ErrSandboxPlainHTTP},
		{"e2b sandbox url over public http", func(s *SandboxTarget) { s.SandboxURL = "http://sandbox.example.com" }, saas, ErrSandboxPlainHTTP},
		{"e2b over loopback http", func(s *SandboxTarget) { s.Hosting, s.Endpoint = "self-hosted", "http://127.0.0.1:3000" }, saas, nil},
		{"endpoint at cloud metadata", func(s *SandboxTarget) { s.Endpoint = "http://169.254.169.254:8090" }, ok, ErrSandboxEndpointForbidden},
		{"endpoint at a metadata host name", func(s *SandboxTarget) { s.Endpoint = "http://metadata.google.internal" }, ok, ErrSandboxEndpointForbidden},
		{"endpoint at mapped link-local", func(s *SandboxTarget) { s.Endpoint = "https://[::ffff:169.254.1.1]" }, saas, ErrSandboxEndpointForbidden},
		{"e2b sandbox url at decimal metadata", func(s *SandboxTarget) {
			s.Hosting, s.Endpoint, s.SandboxURL = "self-hosted", "http://192.168.31.234:3000", "http://2852039166:3002"
		}, saas, ErrSandboxURLForbidden},
		{"sandbox url for opensandbox", func(s *SandboxTarget) { s.SandboxURL = "http://10.0.0.5:3002" }, ok, ErrInvalidSandboxURL},
		{"sandbox url without scheme", func(s *SandboxTarget) { s.SandboxURL = "10.0.0.5:3002" }, saas, ErrInvalidSandboxURL},
		{"cluster egress for opensandbox", func(s *SandboxTarget) { s.EgressPolicy = SandboxEgressCluster }, ok, nil},
		{"sandbox egress for e2b", func(s *SandboxTarget) { s.EgressPolicy = SandboxEgressSandbox }, saas, nil},
		{"cluster egress for e2b", func(s *SandboxTarget) { s.EgressPolicy = SandboxEgressCluster }, saas, ErrInvalidEgressPolicy},
		{"unknown egress policy", func(s *SandboxTarget) { s.EgressPolicy = "none" }, ok, ErrInvalidEgressPolicy},
		{"relay entry for e2b", func(s *SandboxTarget) { s.PlatformEntry = PlatformEntryRelay }, saas, nil},
		{"relay entry for opensandbox", func(s *SandboxTarget) { s.PlatformEntry = PlatformEntryRelay }, ok, nil},
		{"direct entry", func(s *SandboxTarget) { s.PlatformEntry = PlatformEntryDirect }, ok, nil},
		{"unknown entry", func(s *SandboxTarget) { s.PlatformEntry = "sni" }, saas, ErrInvalidPlatformEntry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.base
			if tc.mutate != nil {
				tc.mutate(&s)
			}
			if err := s.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		cred, healthy bool
		want          string
	}{{false, false, TargetPending}, {true, true, TargetReady}, {true, false, TargetNotReady}} {
		if got := SandboxTargetStatus(tc.cred, tc.healthy); got != tc.want {
			t.Errorf("SandboxTargetStatus(%v, %v) = %s", tc.cred, tc.healthy, got)
		}
	}
}

func TestNonPublicIP(t *testing.T) {
	for addr, want := range map[string]bool{
		"10.1.6.6": true, "192.168.31.234": true, "172.16.0.1": true, "127.0.0.1": true, "169.254.169.254": true,
		"100.64.0.1": true, "0.0.0.0": true, "::1": true, "fd00::1": true, "fe80::1": true, "::ffff:10.0.0.1": true,
		"8.8.8.8": false, "203.0.113.10": false, "100.128.0.1": false, "2001:4860:4860::8888": false,
	} {
		if got := NonPublicIP(netip.MustParseAddr(addr)); got != want {
			t.Errorf("NonPublicIP(%s) = %v, want %v", addr, got, want)
		}
	}
	if !NonPublicIP(netip.Addr{}) {
		t.Error("the zero address must not be public")
	}
	for _, e := range []string{"", PlatformEntryDirect, PlatformEntryRelay} {
		if err := ValidatePlatformEntry(e); err != nil {
			t.Errorf("ValidatePlatformEntry(%q) = %v", e, err)
		}
	}
	if !errors.Is(ValidatePlatformEntry("Relay"), ErrInvalidPlatformEntry) {
		t.Error("platform entries are case sensitive")
	}
}

func TestSandboxHostingsAndOptions(t *testing.T) {
	for driver, want := range map[string][]string{
		"opensandbox": {"self-hosted"}, "e2b": {"self-hosted", "saas"},
		"cubesandbox": {"self-hosted"}, "space": {"self-hosted"},
		"vercel": {"saas"}, "daytona": {"saas"}, "modal": nil,
	} {
		got := SandboxHostings(driver)
		if len(got) != len(want) {
			t.Fatalf("SandboxHostings(%s) = %v, want %v", driver, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("SandboxHostings(%s) = %v, want %v", driver, got, want)
			}
		}
	}
	for _, tc := range []struct {
		driver string
		opts   map[string]string
		ok     bool
	}{
		{"vercel", map[string]string{"team_id": "team_1", "project_id": "prj_1"}, true},
		{"vercel", map[string]string{"team_id": "team_1", "project_id": "prj_1", "token": "x"}, false},
		{"vercel", map[string]string{"team_id": "", "project_id": "prj_1"}, false},
		{"vercel", map[string]string{"team_id": "team 1", "project_id": "prj_1"}, false},
		{"daytona", nil, true},
		{"daytona", map[string]string{"region": "us"}, true},
		{"daytona", map[string]string{"region": string(make([]byte, 101))}, false},
		{"e2b", nil, true},
		{"e2b", map[string]string{"session_cap": "0"}, true},
		{"e2b", map[string]string{"session_cap": "24h"}, true},
		{"e2b", map[string]string{"session_cap": "1h30m"}, true},
		{"e2b", map[string]string{"session_cap": "720h"}, true},
		{"e2b", map[string]string{"session_cap": "721h"}, false},
		{"e2b", map[string]string{"session_cap": "30s"}, false},
		{"e2b", map[string]string{"session_cap": "-1h"}, false},
		{"e2b", map[string]string{"session_cap": "24"}, false},
		{"e2b", map[string]string{"session_cap": "day"}, false},
		{"e2b", map[string]string{"region": "us"}, false},
		{"cubesandbox", nil, true},
		{"cubesandbox", map[string]string{"session_cap": "6h"}, true},
		{"cubesandbox", map[string]string{"region": "us"}, false},
		{"space", nil, true},
		{"space", map[string]string{"session_cap": "4h"}, true},
		{"space", map[string]string{"region": "us"}, false},
		{"vercel", map[string]string{"team_id": "team_1", "project_id": "prj_1", "session_cap": "1h"}, false},
		{"opensandbox", map[string]string{"session_cap": "1h"}, false},
		{"opensandbox", map[string]string{"x": "y"}, false},
		{"modal", nil, false},
	} {
		if err := ValidateSandboxOptions(tc.driver, tc.opts); (err == nil) != tc.ok {
			t.Errorf("ValidateSandboxOptions(%s, %v) = %v, want ok=%v", tc.driver, tc.opts, err, tc.ok)
		}
	}
}

func TestSandboxDriverDescriptorConsistencyAndPoolRedLine(t *testing.T) {
	all := AllSandboxDriverDescriptors()
	if len(all) < 6 {
		t.Fatalf("expected all 6 built-in sandbox descriptors, got %d", len(all))
	}
	for _, desc := range all {
		if desc.DisplayName == "" {
			t.Errorf("descriptor %q missing DisplayName", desc.Driver)
		}
		gotHostings := SandboxHostings(desc.Driver)
		if len(gotHostings) != len(desc.Hostings) {
			t.Errorf("SandboxHostings(%q) = %v, want %v", desc.Driver, gotHostings, desc.Hostings)
		}
		if SandboxUsesTrafficURL(desc.Driver) != desc.UsesTrafficURL {
			t.Errorf("SandboxUsesTrafficURL(%q) = %v, want %v", desc.Driver, SandboxUsesTrafficURL(desc.Driver), desc.UsesTrafficURL)
		}
		if desc.SupportsSessionCap {
			if err := ValidateSandboxOptions(desc.Driver, map[string]string{SandboxOptionSessionCap: "2h"}); err != nil {
				t.Errorf("driver %q SupportsSessionCap=true rejected session_cap: %v", desc.Driver, err)
			}
		}
	}
	if err := ValidatePoolTarget("sandbox", ""); err == nil {
		t.Fatal("platform-pool must reject sandbox targets")
	}
	if err := ValidatePoolTarget("kubernetes", "api"); err == nil {
		t.Fatal("platform-pool must reject kubernetes Mode B (api) targets")
	}
	if err := ValidatePoolTarget("ssh", "agent"); err == nil {
		t.Fatal("platform-pool must reject ssh targets")
	}
	if err := ValidatePoolTarget("docker", "agent"); err != nil {
		t.Fatalf("platform-pool must allow docker agent targets: %v", err)
	}
	if err := ValidatePoolTarget("kubernetes", "agent"); err != nil {
		t.Fatalf("platform-pool must allow kubernetes Mode A (agent) targets: %v", err)
	}
	if got := PoolSandboxLevel("standard"); got != "gvisor" {
		t.Fatalf("PoolSandboxLevel(standard) = %q, want gvisor", got)
	}
}
