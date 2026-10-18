package domain

import (
	"errors"
	"testing"
	"time"
)

func TestTargetValidation(t *testing.T) {
	for typ, ok := range map[string]bool{"docker": true, "kubernetes": true, "ssh": false, "lambda": false} {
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
		{"unknown driver", func(s *SandboxTarget) { s.Driver = "vercel" }, ok, ErrInvalidSandboxDriver},
		{"opensandbox as saas", func(s *SandboxTarget) { s.Hosting = "saas" }, ok, ErrInvalidSandboxHosting},
		{"saas without acknowledgement", func(s *SandboxTarget) { s.Acknowledged = false }, saas, ErrSandboxSaaSLabels},
		{"saas without region", func(s *SandboxTarget) { s.Region = " " }, saas, ErrSandboxSaaSLabels},
		{"saas without processor", func(s *SandboxTarget) { s.DataProcessor = "" }, saas, ErrSandboxSaaSLabels},
		{"endpoint with credentials", func(s *SandboxTarget) { s.Endpoint = "https://user:pw@api.e2b.dev" }, saas, ErrInvalidSandboxEndpoint},
		{"endpoint without scheme", func(s *SandboxTarget) { s.Endpoint = "10.0.0.5:8090" }, ok, ErrInvalidSandboxEndpoint},
		{"zero concurrency", func(s *SandboxTarget) { s.MaxConcurrency = 0 }, ok, ErrInvalidConcurrency},
		{"e2b embed over private http", func(s *SandboxTarget) {
			s.Hosting, s.Endpoint, s.SandboxURL = "self-hosted", "http://192.168.31.234:3000", "http://192.168.31.234:3002"
		}, saas, nil},
		{"e2b over public http", func(s *SandboxTarget) { s.Endpoint = "http://api.e2b.dev" }, saas, ErrSandboxPlainHTTP},
		{"e2b sandbox url over public http", func(s *SandboxTarget) { s.SandboxURL = "http://sandbox.example.com" }, saas, ErrSandboxPlainHTTP},
		{"e2b over loopback http", func(s *SandboxTarget) { s.Hosting, s.Endpoint = "self-hosted", "http://127.0.0.1:3000" }, saas, nil},
		{"sandbox url for opensandbox", func(s *SandboxTarget) { s.SandboxURL = "http://10.0.0.5:3002" }, ok, ErrInvalidSandboxURL},
		{"sandbox url without scheme", func(s *SandboxTarget) { s.SandboxURL = "10.0.0.5:3002" }, saas, ErrInvalidSandboxURL},
		{"cluster egress for opensandbox", func(s *SandboxTarget) { s.EgressPolicy = SandboxEgressCluster }, ok, nil},
		{"sandbox egress for e2b", func(s *SandboxTarget) { s.EgressPolicy = SandboxEgressSandbox }, saas, nil},
		{"cluster egress for e2b", func(s *SandboxTarget) { s.EgressPolicy = SandboxEgressCluster }, saas, ErrInvalidEgressPolicy},
		{"unknown egress policy", func(s *SandboxTarget) { s.EgressPolicy = "none" }, ok, ErrInvalidEgressPolicy},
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
