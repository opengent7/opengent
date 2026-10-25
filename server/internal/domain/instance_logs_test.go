package domain

import (
	"strings"
	"testing"
)

// 测试用的假密钥在运行时拼接，避免仓库中出现看起来像真实密钥的字面量。
func fake(prefix string, n int) string { return prefix + strings.Repeat("A1b2", n/4+1)[:n] }

func TestRedactSecrets(t *testing.T) {
	cases := []struct {
		name, in, want string
		n              int
	}{
		{"plain system log", `{"level":"INFO","msg":"runtime ready","instance_id":"ins_01j9z3k6x8q2w5e7r9t1y3u5i7"}`, "", 0},
		{"sha256 digest", "image sha256:" + strings.Repeat("ab", 32), "", 0},
		{"anthropic key", "key=" + fake("sk-ant-api03-", 40), "key=" + RedactedMarker, 1},
		{"openai project key", fake("sk-proj-", 48) + " rejected", RedactedMarker + " rejected", 1},
		{"short sk- word", "use sk-learn", "", 0},
		{"github token", "token " + fake("ghp_", 36), "token " + RedactedMarker, 1},
		{"github fine-grained", fake("github_pat_", 60), RedactedMarker, 1},
		{"aws access key", "AKIA" + strings.Repeat("Q", 16), RedactedMarker, 1},
		{"google api key", fake("AIza", 35), RedactedMarker, 1},
		{"slack token", fake("xoxb-", 24), RedactedMarker, 1},
		{"jwt", "jwt " + fake("eyJ", 20) + "." + fake("eyJ", 20) + "." + fake("", 20), "jwt " + RedactedMarker, 1},
		{"opengent api token", fake("ogt_", 32), RedactedMarker, 1},
		{"opengent service account key", fake("ogsa_", 32), RedactedMarker, 1},
		{"opengent model key", "ogvk.mvk_01j9z3k6x8q2w5e7r9t1y3u5i7." + fake("", 43), RedactedMarker, 1},
		{"bearer keeps the scheme", `"authorization":"Bearer ` + fake("", 24) + `"`, `"authorization":"Bearer ` + RedactedMarker + `"`, 1},
		{"bearer with known token counted once", "Bearer " + fake("ogt_", 32), "Bearer " + RedactedMarker, 1},
		{"url password", "dial https://user:" + fake("", 12) + "@db.example.com/x", "dial https://user:" + RedactedMarker + "@db.example.com/x", 1},
		{"npmrc auth token", "//registry.npmjs.org/:_authToken=" + fake("", 20), "//registry.npmjs.org/:_authToken=" + RedactedMarker, 1},
		{"pem header", "-----BEGIN OPENSSH PRIVATE KEY-----", RedactedMarker, 1},
		{"two secrets", fake("ghp_", 36) + " " + fake("ogt_", 32), RedactedMarker + " " + RedactedMarker, 2},
		{"og-ph placeholder is not a secret", "ANTHROPIC_API_KEY=og-ph-anthropic", "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, n := RedactSecrets(c.in)
			want := c.want
			if want == "" {
				want = c.in
			}
			if got != want || n != c.n {
				t.Fatalf("RedactSecrets(%q) = %q, %d; want %q, %d", c.in, got, n, want, c.n)
			}
		})
	}
}

func TestInstanceLogSettings(t *testing.T) {
	s, err := ParseInstanceLogSettings(nil)
	if err != nil || s.RedactSecrets {
		t.Fatalf("default: %+v %v", s, err)
	}
	if s, err = ParseInstanceLogSettings([]byte(`{}`)); err != nil || s.RedactSecrets {
		t.Fatalf("empty: %+v %v", s, err)
	}
	if s, err = ParseInstanceLogSettings(InstanceLogSettings{RedactSecrets: true}.JSON()); err != nil || !s.RedactSecrets {
		t.Fatalf("round trip: %+v %v", s, err)
	}
	if _, err = ParseInstanceLogSettings([]byte(`[`)); err == nil {
		t.Fatal("invalid JSON must fail")
	}
}

func TestVisibilitySwitchesInSecurityPolicy(t *testing.T) {
	p, err := ParseSecurityPolicy([]byte(`{"min_sandbox_level":"standard"}`))
	if err != nil || p.HideTenantEgressRules || p.TargetsRequireProjectMembership {
		t.Fatalf("defaults: %+v %v", p.VisibilitySwitches, err)
	}
	p.HideTenantEgressRules, p.TargetsRequireProjectMembership = true, true
	got, err := ParseSecurityPolicy(p.JSON())
	if err != nil || got.VisibilitySwitches != p.VisibilitySwitches {
		t.Fatalf("round trip: %+v %v", got.VisibilitySwitches, err)
	}
	if !strings.Contains(string(p.JSON()), `"hide_tenant_egress_rules":true`) {
		t.Fatalf("stored keys: %s", p.JSON())
	}
}
