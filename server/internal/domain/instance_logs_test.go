package domain

import (
	"math/rand/v2"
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

// largeRedactInputs are inputs built to hurt backtracking engines (long runs of almost-matching prefixes, unterminated PEM
// blocks, long assignment values), with the expected output and replacement count.
func largeRedactInputs() []struct {
	name, in, want string
	n              int
} {
	const size = 256 << 10
	return []struct {
		name, in, want string
		n              int
	}{
		{"near-miss prefixes", strings.Repeat("sk-a ghp_ eyJa.eyJ AKIA %3D", size/27), "", 0},
		{"assignments", strings.Repeat("password=", size/9), "password=" + RedactedMarker, 1},
		{"long value", "password=" + strings.Repeat("x", size), "password=" + RedactedMarker, 1},
		{"open pem", "-----BEGIN PRIVATE KEY-----" + strings.Repeat("A", size), RedactedMarker, 1},
		{"authorization", strings.Repeat("Authorization: Token a ", size/23), "", 0},
		{"json escapes", `"password":"` + strings.Repeat(`\"`, size/3), `"password":"` + RedactedMarker, 1},
		{"plain", strings.Repeat("the quick brown fox jumps over the lazy dog ", size/44), "", 0},
	}
}

// manyRedactLines are 2000 log lines of 2 KiB, each with 128 assignments to redact and 128 near-miss sk- prefixes.
func manyRedactLines() []string {
	lines := make([]string, 2000)
	for i := range lines {
		lines[i] = strings.Repeat("password=x sk-a ", 128)
	}
	return lines
}

// TestRedactSecretsLargeInput: the patterns are RE2 (linear time) and only run on the parts of a line that can match, so
// adversarial inputs stay correct and fast. The time bound is deliberately generous (a loaded CI host must not fail it);
// BenchmarkRedactSecrets measures throughput.
func TestRedactSecretsLargeInput(t *testing.T) {
	start := time.Now()
	for _, c := range largeRedactInputs() {
		got, n := RedactSecrets(c.in)
		want := c.want
		if want == "" {
			want = c.in
		}
		if got != want || n != c.n {
			t.Errorf("%s: got %d bytes, %d replacements; want %q, %d", c.name, len(got), n, want, c.n)
		}
	}
	lines := manyRedactLines()
	if n := RedactLines(lines); n != len(lines)*128 {
		t.Errorf("2000 lines: %d replacements, want %d", n, len(lines)*128)
	}
	if want := strings.Repeat("password="+RedactedMarker+" sk-a ", 128); lines[0] != want || lines[len(lines)-1] != want {
		t.Errorf("2000 lines: got %q", lines[0])
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("large inputs took %s", d)
	}
}

// BenchmarkRedactSecrets reports throughput (MB/s) for the adversarial inputs, many lines full of matches, and typical runtime
// log lines (mostly without secrets).
func BenchmarkRedactSecrets(b *testing.B) {
	for _, c := range largeRedactInputs() {
		b.Run(strings.ReplaceAll(c.name, " ", "-"), func(b *testing.B) {
			b.SetBytes(int64(len(c.in)))
			for b.Loop() {
				RedactSecrets(c.in)
			}
		})
	}
	benchLines := func(name string, lines []string) {
		size := 0
		for _, l := range lines {
			size += len(l)
		}
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(size))
			buf := make([]string, len(lines))
			for b.Loop() {
				copy(buf, lines)
				RedactLines(buf)
			}
		})
	}
	benchLines("many-matches", manyRedactLines())
	typical := []string{
		`{"time":"2026-10-26T09:30:00.123Z","level":"INFO","msg":"runtime ready","instance_id":"ins_01j9z3k6x8q2w5e7r9t1y3u5i7","port":3773}`,
		`{"time":"2026-10-26T09:30:01.456Z","level":"DEBUG","msg":"http request","method":"GET","path":"/api/v1/sessions?limit=50","status":200,"duration_ms":3}`,
		`{"time":"2026-10-26T09:30:02.789Z","level":"WARN","msg":"provider retry","provider":"anthropic","attempt":2,"error":"upstream returned 529 overloaded"}`,
		`2026-10-26T09:30:03Z INFO og-init: started process pid=42 user=dev cmd="/opt/opengent/runtime/bin/t3 serve --port 3773"`,
		`2026-10-26T09:30:04Z INFO sync: skills=3 mcp_servers=2 plugins=1 took=120ms`,
		`{"time":"2026-10-26T09:30:05Z","level":"INFO","msg":"agent env","ANTHROPIC_API_KEY":"og-ph-anthropic","base_url":"https://gw.example.com/v1"}`,
		`{"time":"2026-10-26T09:30:06Z","level":"ERROR","msg":"git clone failed","url":"https://user:` + fake("", 20) + `@git.example.com/repo.git"}`,
		`2026-10-26T09:30:07Z DEBUG headers authorization="Bearer ` + fake("", 32) + `" accept=application/json`,
	}
	lines := make([]string, 0, 1000)
	for i := range 1000 {
		lines = append(lines, typical[i%len(typical)])
	}
	benchLines("typical-log", lines)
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

// referenceRedactSecrets is the plain algorithm: every pattern runs over the whole line. RedactSecrets must give the same
// result; anchors, stop bytes and segments only skip work.
// hits (if not nil) counts the replacements per pattern.
func referenceRedactSecrets(line string, hits []int) (string, int) {
	n := 0
	for i, p := range logSecretPatterns {
		locs := p.re.FindAllStringSubmatchIndex(line, -1)
		if locs == nil {
			continue
		}
		if hits != nil {
			hits[i] += len(locs)
		}
		var b strings.Builder
		last := 0
		for _, loc := range locs {
			from, to := loc[0], loc[1]
			if len(loc) >= 6 {
				from, to = loc[4], loc[5]
			}
			if from < 0 || strings.HasPrefix(line[from:to], placeholderPrefix) {
				continue
			}
			b.WriteString(line[last:from])
			b.WriteString(RedactedMarker)
			last = to
			n++
		}
		b.WriteString(line[last:])
		line = b.String()
	}
	return line, n
}

// redactFragments build random lines around every pattern's anchors, separators and the characters the fast path treats
// specially (stop bytes, quotes around "=", ſ / K that fold to ASCII letters, non-ASCII, markers and placeholders).
var redactFragments = []string{
	"password", "PassWord", "passwd", "passphrase", "secret", "client_secret", "SECRET", "secret_access_key", "secret-access-key",
	"AWS_SECRET_ACCESS_KEY", "aws_secretaccesskey", "SecretAccessKey", "api_key", "api-key", "apikey", "API_KEY", "x.api", "access_token",
	"auth_token", "refresh_token", "private_key", "private-key", "authorization", "Authorization", "AUTHORIZATION", "bearer", "Bearer",
	"basic", "BASIC", "Token", "Digest", "_authToken", "token", "pa\u017fsword", "ba\u017fic", "private_\u212aey", "secret_access_\u212aey",
	"sk-", "sk-ant-api03-", "ghp_", "gho_", "github_pat_", "glpat-", "AKIA", "ASIA", "AIza", "xoxb-", "hf_", "eyJ", ".eyJ", "ogvk.",
	"ogt_", "ogsa_", "ogv_", "npm_", "og-ph-", "og-ph-x", "https://", "postgres://", "x://", "-----BEGIN RSA PRIVATE KEY-----",
	"-----END RSA PRIVATE KEY-----", "-----BEGIN PUBLIC KEY-----", "PRIVATE KEY-----", RedactedMarker,
	"=", " = ", "  =", "=  ", ":", ": ", `"`, `'`, `":"`, `": "`, `"="`, ` "`, " ", "  ", "\t", "\n", "\r", "\f", "\v", "&", ",", ";",
	`"password":"`, `{"client_secret": "`, `"Authorization": "`, `"SecretAccessKey":"`, `"paſsword":"`, "_authToken=", "Bearer ",
	"Basic ", "Authorization: Token ", "aws_secret_access_key = ", "%3D", "%2F", "%", "@", "/", ".", "-", "_", "\\", `\"`, "\\\n", "[", "]", "{", "}", "~", "+", "=", "==", "é", "中文", "\xff", "\xc5",
}

func randomRedactLine(r *rand.Rand) string {
	var b strings.Builder
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	word := func(set string, n int) string {
		w := make([]byte, n)
		for i := range w {
			w[i] = set[r.IntN(len(set))]
		}
		return string(w)
	}
	for range 1 + r.IntN(14) {
		switch r.IntN(5) {
		case 4: // fixed-shape secrets (sometimes one character short or long)
			d := r.IntN(3) - 1
			shapes := []string{
				"AKIA" + word(alphabet[:26]+alphabet[52:], 16+d),
				"npm_" + word(alphabet, 36+d),
				"eyJ" + word(alphabet, 8+d) + ".eyJ" + word(alphabet, 9) + "." + word(alphabet+"_-", 8+d),
				"ogvk." + word(alphabet, 1+r.IntN(4)) + "." + word(alphabet, 20+d),
				word(alphabet[26:52], 1+r.IntN(5)) + "://" + word(alphabet, r.IntN(4)) + ":" + word(alphabet+"%:", r.IntN(6)) + "@",
			}
			b.WriteString(shapes[r.IntN(len(shapes))])
		case 0, 1:
			b.WriteString(redactFragments[r.IntN(len(redactFragments))])
		case 2:
			sets := []string{alphabet, alphabet[:26] + alphabet[52:], alphabet + "_-", alphabet + "/+="}
			b.WriteString(word(sets[r.IntN(len(sets))], r.IntN(48)))
		default:
			b.WriteString(fake("", 1+r.IntN(44)))
		}
	}
	return b.String()
}

func TestRedactSecretsMatchesReference(t *testing.T) {
	r := rand.New(rand.NewPCG(228, 333)) //nolint:gosec // G404: deterministic test input
	iterations := 30000
	if testing.Short() {
		iterations = 3000
	}
	matched := 0
	hits := make([]int, len(logSecretPatterns))
	for range iterations {
		line := randomRedactLine(r)
		got, n := RedactSecrets(line)
		want, wn := referenceRedactSecrets(line, hits)
		if got != want || n != wn {
			t.Fatalf("RedactSecrets(%q) = %q, %d; reference %q, %d", line, got, n, want, wn)
		}
		if n > 0 {
			matched++
		}
	}
	// The generator must actually exercise the patterns.
	if matched < iterations/10 {
		t.Fatalf("only %d of %d random lines had a secret", matched, iterations)
	}
	for i, h := range hits {
		if h == 0 {
			t.Errorf("pattern %d (%s) never matched a random line", i, logSecretPatterns[i].re)
		}
	}
	t.Logf("matches per pattern: %v", hits)
}

func FuzzRedactSecrets(f *testing.F) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic seed corpus
	for range 200 {
		f.Add(randomRedactLine(r))
	}
	f.Fuzz(func(t *testing.T, line string) {
		got, n := RedactSecrets(line)
		want, wn := referenceRedactSecrets(line, nil)
		if got != want || n != wn {
			t.Fatalf("RedactSecrets(%q) = %q, %d; reference %q, %d", line, got, n, want, wn)
		}
	})
}
