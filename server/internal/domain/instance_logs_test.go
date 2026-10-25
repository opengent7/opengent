package domain

import (
	"slices"
	"strings"
	"testing"
	"time"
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
		{"two secrets", fake("ghp_", 36) + " " + fake("ogt_", 32), RedactedMarker + " " + RedactedMarker, 2},
		{"og-ph placeholder is not a secret", "ANTHROPIC_API_KEY=og-ph-anthropic", "", 0},
		// 第 333 项
		{"url-encoded key", "GET /x?key%3D" + fake("sk-ant-api03-", 40) + "&y=1", "GET /x?key%3D" + RedactedMarker + "&y=1", 1},
		{"url-encoded github token", "u=a%2F" + fake("ghp_", 36), "u=a%2F" + RedactedMarker, 1},
		{"authorization token scheme", "Authorization: Token " + fake("", 32), "Authorization: Token " + RedactedMarker, 1},
		{"authorization without scheme", `"Authorization": "` + fake("", 40) + `"`, `"Authorization": "` + RedactedMarker + `"`, 1},
		{"authorization short value", "Authorization: none", "", 0},
		{"aws secret env", "AWS_SECRET_ACCESS_KEY=" + fake("", 40), "AWS_SECRET_ACCESS_KEY=" + RedactedMarker, 1},
		{"aws secret credentials file", "aws_secret_access_key = " + fake("", 36) + "/+==", "aws_secret_access_key = " + RedactedMarker, 1},
		{
			"aws secret json", `{"AccessKeyId":"ASIA` + strings.Repeat("Q", 16) + `","SecretAccessKey":"` + fake("", 40) + `"}`,
			`{"AccessKeyId":"` + RedactedMarker + `","SecretAccessKey":"` + RedactedMarker + `"}`, 2,
		},
		{"password assignment", "connect db_password=hunter2hunter2 host=db", "connect db_password=" + RedactedMarker + " host=db", 1},
		{"password query", "/login?user=a&password=s3cr3t&next=/", "/login?user=a&password=" + RedactedMarker + "&next=/", 1},
		{"password json", `{"user":"a","password":"p\"w d"}`, `{"user":"a","password":"` + RedactedMarker + `"}`, 1},
		{"client secret json", `{"client_secret": "` + fake("", 24) + `"}`, `{"client_secret": "` + RedactedMarker + `"}`, 1},
		{"api-key flag", "run --api-key=" + fake("", 20), "run --api-key=" + RedactedMarker, 1},
		{"api key with known token counted once", "OPENAI_API_KEY=" + fake("sk-proj-", 48), "OPENAI_API_KEY=" + RedactedMarker, 1},
		{"password word is not an assignment", "invalid password: too short", "", 0},
		{"empty json password", `{"password":""}`, "", 0},
		{
			"pem block on one line", `{"key":"-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA\n-----END RSA PRIVATE KEY-----\n","x":1}`,
			`{"key":"` + RedactedMarker + `\n","x":1}`, 1,
		},
		{"pem header", "-----BEGIN OPENSSH PRIVATE KEY-----", RedactedMarker, 1},
		{"public key is kept", "-----BEGIN PUBLIC KEY-----", "", 0},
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

func TestRedactLinesPEMBlock(t *testing.T) {
	lines := []string{
		"loading key",
		"-----BEGIN PRIVATE KEY-----",
		fake("", 64),
		fake("", 64),
		"-----END PRIVATE KEY----- token " + fake("ghp_", 36),
		"after the key",
		`prefix -----BEGIN EC PRIVATE KEY----- ` + fake("", 20),
		fake("", 64),
		"-----END EC PRIVATE KEY-----",
	}
	n := RedactLines(lines)
	want := []string{
		"loading key", RedactedMarker, RedactedMarker, RedactedMarker, RedactedMarker + " token " + RedactedMarker,
		"after the key", "prefix " + RedactedMarker, RedactedMarker, RedactedMarker,
	}
	if !slices.Equal(lines, want) || n != 3 {
		t.Fatalf("RedactLines = %q, %d; want %q, 3", lines, n, want)
	}
	plain := []string{"a", "b"}
	if n := RedactLines(plain); n != 0 || !slices.Equal(plain, []string{"a", "b"}) {
		t.Fatalf("plain lines changed: %q %d", plain, n)
	}
}

// TestRedactSecretsLargeInput: the patterns are RE2 (linear time); inputs built to hurt backtracking engines
// (long runs of almost-matching prefixes, unterminated PEM blocks, long assignment values) stay fast.
func TestRedactSecretsLargeInput(t *testing.T) {
	const size = 256 << 10
	inputs := map[string]string{
		"near-miss prefixes": strings.Repeat("sk-a ghp_ eyJa.eyJ AKIA %3D", size/27),
		"assignments":        strings.Repeat("password=", size/9),
		"long value":         "password=" + strings.Repeat("x", size),
		"open pem":           "-----BEGIN PRIVATE KEY-----" + strings.Repeat("A", size),
		"authorization":      strings.Repeat("Authorization: Token a ", size/23),
		"json escapes":       `"password":"` + strings.Repeat(`\"`, size/3),
		"plain":              strings.Repeat("the quick brown fox jumps over the lazy dog ", size/44),
	}
	for name, in := range inputs {
		start := time.Now()
		RedactSecrets(in)
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s: %d bytes took %s", name, len(in), d)
		}
	}
	lines := make([]string, 2000)
	for i := range lines {
		lines[i] = strings.Repeat("password=x sk-a ", 128)
	}
	start := time.Now()
	RedactLines(lines)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("2000 lines took %s", d)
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
