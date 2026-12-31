package eval

import (
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestEffectiveEvalBodyCaptureIndependentOfMemberBodyCapture(t *testing.T) {
	platOff := domain.DefaultModelGatewaySettings()
	platOn := platOff
	platOn.AllowBodyCapture = true

	tenOnlyMember := domain.ModelGatewayD129Switches{ModelGatewayBodyCapture: true, EvalBodyCapture: false}
	tenOnlyEval := domain.ModelGatewayD129Switches{ModelGatewayBodyCapture: false, EvalBodyCapture: true}

	if domain.EffectiveEvalBodyCapture(platOff, tenOnlyEval, true) {
		t.Fatal("eval capture must stay off when platform allow_body_capture=false")
	}
	if domain.EffectiveEvalBodyCapture(platOn, tenOnlyMember, true) {
		t.Fatal("model_gateway_body_capture must NOT implicitly enable eval_body_capture")
	}
	if domain.EffectiveEvalBodyCapture(platOn, tenOnlyEval, false) {
		t.Fatal("eval capture must stay off when suite capture_enabled=false")
	}
	if !domain.EffectiveEvalBodyCapture(platOn, tenOnlyEval, true) {
		t.Fatal("eval capture must be true when all 3 gates are enabled even with model_gateway_body_capture=false")
	}
}

func TestScrubEvalPayloadSecretsAndFixtureScanner(t *testing.T) {
	markers := []string{
		"OPENGENT_SYNTH_SECRET_99887766",
		"sk-proj-SYNTHETIC1234567890ABC",
		"ghp_0123456789abcdef0123456789abcdef",
		"AKIAIOSFODNN7EXAMPLE",
		"Bearer very_secret_token_value_12345",
		"ogk_virtualkeysecret123456",
		"og_gw=secretcookievalue",
		"ogt_personaltoken1234567890",
		"ogsa_serviceaccount12345678",
		"ogr_refreshtoken1234567890",
		"ogi_invitetoken1234567890",
		"ogn_nativetoken1234567890",
		"ogvk.keyid1.secretpayload1234567890",
		"github_pat_11ABCDEFG01234567890_abcdef0123456789",
		"glpat-0123456789abcdef0123",
		"xoxb-123456789012-abcdef",
		"AIzaSyA0123456789abcdefghijklmnopqrstuv",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyXzEifQ.signaturepayload123456",
	}
	joined := "payload " + strings.Join(markers, " | ") + " end"

	findings := ScanSecretsForFixture([]RecordedFixtureTurn{{Index: 0, RequestBody: joined, ResponseBody: "ok"}})
	if len(findings) < 14 {
		t.Fatalf("expected at least 14 distinct secret rule findings, got %d (%+v)", len(findings), findings)
	}
	for _, f := range findings {
		for _, m := range markers {
			if strings.Contains(f.Rule, m) || strings.Contains(f.Field, m) {
				t.Fatalf("secret finding leaked raw marker %q: %+v", m, f)
			}
		}
	}

	scrubbed := ScrubEvalPayloadSecrets(joined)
	for _, m := range markers {
		if strings.Contains(scrubbed, m) {
			t.Fatalf("ScrubEvalPayloadSecrets left raw secret marker %q in %q", m, scrubbed)
		}
	}
	if rem := ScanSecretsForFixture([]RecordedFixtureTurn{{Index: 0, RequestBody: scrubbed, ResponseBody: "ok"}}); len(rem) != 0 {
		t.Fatalf("expected scrubbed text to pass secret scan, got %+v", rem)
	}
}

func TestTruncateBytesPreservesValidUTF8(t *testing.T) {
	s := "中文错误🚀测试数据"
	for maxBytes := 1; maxBytes <= len(s)+2; maxBytes++ {
		got, truncated := truncateBytes(s, maxBytes)
		if !utf8.ValidString(got) {
			t.Fatalf("maxBytes=%d produced invalid UTF-8: %q", maxBytes, got)
		}
		if len(got) > maxBytes {
			t.Fatalf("maxBytes=%d exceeded limit: len=%d", maxBytes, len(got))
		}
		if truncated != (len(s) > maxBytes) {
			t.Fatalf("maxBytes=%d truncated=%v, want %v", maxBytes, truncated, len(s) > maxBytes)
		}
	}
}

func scrubEvalPayloadSecretsRegexRef(raw string) string {
	out := raw
	for _, p := range evalSecretPatterns {
		out = p.re.ReplaceAllString(out, "[REDACTED:"+p.name+"]")
	}
	return out
}

func scanSecretsForFixtureRegexRef(turns []RecordedFixtureTurn) []SecretScanFinding {
	var findings []SecretScanFinding
	checkField := func(idx int, field, text string) {
		for _, p := range evalSecretPatterns {
			if p.re.MatchString(text) {
				findings = append(findings, SecretScanFinding{
					Rule:      p.name,
					TurnIndex: idx,
					Field:     field,
				})
			}
		}
	}
	for _, t := range turns {
		checkField(t.Index, "request_body", t.RequestBody)
		checkField(t.Index, "response_body", t.ResponseBody)
	}
	return findings
}

func TestEvalSecretUnicodeFoldAudit(t *testing.T) {
	caseInsensitivePrefixes := []string{"bearer", "x-opengent-authorization", "og_gw", "og_ticket"}
	asciiLetters := make(map[rune]bool)
	for _, pref := range caseInsensitivePrefixes {
		for _, r := range pref {
			if 'a' <= r && r <= 'z' {
				asciiLetters[r] = true
				asciiLetters[r-'a'+'A'] = true
			}
		}
	}
	for r := rune(128); r <= utf8.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if asciiLetters[f] && r != '\u212A' {
				t.Fatalf("unexpected non-ASCII rune %U folding into ASCII letter %q in (?i) eval secret prefixes", r, f)
			}
		}
	}
}

func TestScrubEvalPayloadSecretsDifferentialExhaustive(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"clean_short", "hello world 12345"},
		{"clean_near_misses", "task-123456789012345 disk-proj-123456789012 myghp_0123456789abcdef XAKIAIOSFODNN7EXAMPLE subbearer token123456789012 myog_gw=secret myogk_123456789012 MYOPENGENT_SYNTH_SECRET_1"},
		{"openai_plain", "key=sk-123456789012"},
		{"openai_proj", "sk-proj-abcdefghijkl"},
		{"openai_ant", "sk-ant-abcdefghijkl"},
		{"openai_short_11", "sk-12345678901"},
		{"github_ghp", "ghp_0123456789abcdef"},
		{"github_gho", "gho_0123456789ABCDEF"},
		{"github_ghu", "ghu_0123456789abcdef1234"},
		{"github_ghs", "ghs_0123456789abcdef1234"},
		{"github_ghr", "ghr_0123456789abcdef1234"},
		{"github_short_15", "ghp_0123456789abcde"},
		{"aws_akia", "AKIAIOSFODNN7EXAMPLE"},
		{"aws_lowercase_miss", "AKIAiosfodnn7example"},
		{"aws_17_chars_miss", "AKIAIOSFODNN7EXAMPLE1"},
		{"bearer_lower", "bearer abcdefghijkl"},
		{"bearer_mixed_tabs", "bEaReR\t\nabcdefgh._~+/=-"},
		{"bearer_short_11", "Bearer 12345678901"},
		{"bearer_url_creds_and_jwt", "https://user:pass@example.com Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123456789"},
		{"auth_header_colon", "X-OpenGent-Authorization: secret_val"},
		{"auth_header_equals_lower", "x-opengent-authorization = tok123; next"},
		{"auth_header_no_word_boundary", "prefixX-OpenGent-Authorization:abc"},
		{"auth_header_quoted_empty_miss", `X-OpenGent-Authorization: ""`},
		{"cookie_og_gw", "Cookie: og_gw=abc123; path=/"},
		{"cookie_og_ticket_upper", "OG_TICKET = ticket_val_99"},
		{"cookie_og_ticket_kelvin_fold", "og_tic\u212Aet=kelvin_secret_value"},
		{"cookie_short_no_val", "og_gw="},
		{"virtual_key", "ogk_abcdef123456"},
		{"virtual_key_short_11", "ogk_abcdef12345"},
		{"pem_minimal", "-----BEGIN PRIVATE KEY----------END PRIVATE KEY-----"},
		{"pem_rsa_multiline", "prefix\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA...\n-----END RSA PRIVATE KEY-----\nsuffix"},
		{"pem_ec_multiline", "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEE...\n-----END EC PRIVATE KEY-----"},
		{"pem_unclosed_miss", "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA..."},
		{"synth_marker", "OPENGENT_SYNTH_SECRET_a"},
		{"synth_marker_empty_miss", "OPENGENT_SYNTH_SECRET_"},
		{"overlap_bearer_openai", "Bearer sk-proj-123456789012"},
		{"overlap_cookie_openai", "og_gw=sk-proj-123456789012"},
		{"overlap_header_openai", "X-OpenGent-Authorization: sk-proj-123456789012"},
		{"overlap_header_bearer", "X-OpenGent-Authorization: Bearer token_123456789012"},
		{"unicode_before_secret", "中文sk-123456789012🚀ghp_0123456789abcdef"},
		{"clean_64kb", makeBenchmarkCleanPayload(64 << 10)},
		{"dirty_64kb", makeBenchmarkDirtyPayload(64 << 10)},
	}

	secrets := []string{
		"sk-proj-123456789012",
		"ghp_0123456789abcdef",
		"AKIAIOSFODNN7EXAMPLE",
		"Bearer abcdef1234567890",
		"X-OpenGent-Authorization: val123",
		"og_gw=cookie123",
		"og_ticket=ticket123",
		"ogk_123456789012",
		"-----BEGIN PRIVATE KEY-----\nbody\n-----END PRIVATE KEY-----",
		"OPENGENT_SYNTH_SECRET_XYZ",
	}
	for _, sec := range secrets {
		for offset := range 10 {
			cases = append(cases, struct {
				name  string
				input string
			}{
				name:  "offset_" + sec[:min(8, len(sec))],
				input: strings.Repeat("a", offset) + " " + sec + " " + strings.Repeat("z", 16-offset),
			})
		}
		cases = append(cases, struct {
			name  string
			input string
		}{
			name:  "end_aligned_" + sec[:min(8, len(sec))],
			input: strings.Repeat(" ", 7) + sec,
		})
	}

	for _, tc := range cases {
		gotScrub := ScrubEvalPayloadSecrets(tc.input)
		wantScrub := scrubEvalPayloadSecretsRegexRef(tc.input)
		if gotScrub != wantScrub {
			t.Fatalf("%s: ScrubEvalPayloadSecrets mismatch\ngot:  %q\nwant: %q", tc.name, gotScrub, wantScrub)
		}

		turns := []RecordedFixtureTurn{{Index: 0, RequestBody: tc.input, ResponseBody: tc.input}}
		gotFind := ScanSecretsForFixture(turns)
		wantFind := scanSecretsForFixtureRegexRef(turns)
		if !reflect.DeepEqual(gotFind, wantFind) {
			t.Fatalf("%s: ScanSecretsForFixture mismatch\ngot:  %+v\nwant: %+v", tc.name, gotFind, wantFind)
		}
	}

	clean64KB := makeBenchmarkCleanPayload(64 << 10)
	allocs := testing.AllocsPerRun(50, func() {
		if out := ScrubEvalPayloadSecrets(clean64KB); len(out) != len(clean64KB) {
			t.Fatal("unexpected length")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/op for clean 64KB payload, got %v", allocs)
	}
}

func FuzzScrubEvalPayloadSecrets(f *testing.F) {
	seeds := []string{
		"",
		"clean json payload with task-123456789012 and bearer words",
		"sk-proj-SYNTHETIC1234567890ABC",
		"sk-ant-123456789012",
		"ghp_0123456789abcdef0123456789abcdef",
		"ghr_0123456789abcdef",
		"AKIAIOSFODNN7EXAMPLE",
		"Bearer very_secret_token_value_12345",
		"X-OpenGent-Authorization: secret_token_here",
		"x-opengent-authorization=val",
		"og_gw=secretcookievalue",
		"og_ticket=secretticket",
		"og_tic\u212Aet=kelvin_fold",
		"ogk_virtualkeysecret123456",
		"-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----",
		"-----BEGIN PRIVATE KEY----------END PRIVATE KEY-----",
		"OPENGENT_SYNTH_SECRET_99887766",
		"Bearer sk-proj-123456789012 og_gw=sk-123456789012",
		"中文🚀sk-123456789012",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		got := ScrubEvalPayloadSecrets(input)
		want := scrubEvalPayloadSecretsRegexRef(input)
		if got != want {
			t.Fatalf("ScrubEvalPayloadSecrets mismatch for %q:\ngot:  %q\nwant: %q", input, got, want)
		}
		turns := []RecordedFixtureTurn{{Index: 0, RequestBody: input, ResponseBody: ""}}
		gotFind := ScanSecretsForFixture(turns)
		wantFind := scanSecretsForFixtureRegexRef(turns)
		if !reflect.DeepEqual(gotFind, wantFind) {
			t.Fatalf("ScanSecretsForFixture mismatch for %q:\ngot:  %+v\nwant: %+v", input, gotFind, wantFind)
		}
	})
}
