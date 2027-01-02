package pii

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

var (
	refReEmail   = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,24}\b`)
	refReSecret  = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{36}|glpat-[A-Za-z0-9_-]{20,})\b`)
	refReCNID    = regexp.MustCompile(`(?i)\b[1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[0-9x]\b`)
	refReCNPhone = regexp.MustCompile(`\b1[3-9]\d{9}\b`)
	refReSSN     = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	refReCard    = regexp.MustCompile(`\b\d(?:-?\d){12,18}\b|\b\d(?: ?\d){12,18}\b`)
	refReIPv4    = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
)

func collectPairs(fn func(emit func(int, int))) [][]int {
	var out [][]int
	fn(func(start, end int) {
		out = append(out, []int{start, end})
	})
	return out
}

func TestMatcherExactRE2Parity(t *testing.T) {
	cases := []string{
		"",
		"// @Override\nfunc main() {}",
		" .a@b.com",
		"x.a@b.com",
		"foo+.a@b.com",
		"a@b.com+c@d.com",
		"a@b.co.uk123",
		"a@b.co.com_foo",
		"a@b.com_foo",
		"a@b.com.org",
		"a@b.com@c.com",
		"a@b..com",
		"a@b.abcdefghijklmnopqrstuvwx",
		"a@b.abcdefghijklmnopqrstuvwxy",
		"中文alice@corp.example中文",
		"task-runner sk-short sk-1234567890123456789 sk-12345678901234567890",
		"sk-12345678901234567890-! sk-1234567890123456789-! sk-12345678901234567890-a",
		"sk-1234567890AKIA1234567890ABCDEF",
		"AKIA1234567890ABCDEF aAKIA1234567890ABCDEF AKIA1234567890ABCDEFG",
		"ghp_1234567890abcdefghijklmnopqrstuvwxyz ghp_short aghp_1234567890abcdefghijklmnopqrstuvwxyz",
		"glpat-1234567890abcdefghij glpat-1234567890abcdefghi-! glpat-1234567890abcdefghij-!",
		"11010519491231002X 11010519491231002x 111912199001011234 110105202512310029 01010519491231002X",
		"11010519491331002X 11010519490031002X 11010519491232002X a11010519491231002X 11010519491231002Xa",
		"123-45-6789 12-123-45-6789 123-45-6789-01 a123-45-6789 123-45-6789a 123-45-6789 987-65-4321",
		"13812345678 12812345678 19912345678 1700000000123 a13812345678 13812345678a 13812345678-13912345678",
		"4111-1111-1111-1111 4111 1111 1111 1111 4111111111111111 123",
		"1234-5678-9012-3456-7890 12345678901234567890 1234--567890123456",
		"1234-5678 9012 3456 7890 4111-1111 1111-1111 1234567890123 123456789012",
		"10.20.30.40 0.0.0.0 255.255.255.255 01.2.3.4 256.1.2.3 1234.1.2.3.4 1.2.3.4567 1.2.3.4.5 v1.2.3.4 .1.2.3.4 1.2.3..1.2.3.4 99.1.2.3.4",
	}

	checkAll := func(t *testing.T, s string) {
		t.Helper()
		hints, bounds := scanTextPIICandidates(s)

		wantEmail := refReEmail.FindAllStringIndex(s, -1)
		gotEmailFull := collectPairs(func(emit func(int, int)) { findEmailMatches(s, 0, len(s)-1, emit) })
		if !reflect.DeepEqual(gotEmailFull, wantEmail) {
			t.Fatalf("email full mismatch on %q:\n got: %v\nwant: %v", s, gotEmailFull, wantEmail)
		}
		if len(wantEmail) > 0 && hints&hintEmail == 0 {
			t.Fatalf("hintEmail missed %q (want %v)", s, wantEmail)
		}
		if hints&hintEmail != 0 {
			gotBounded := collectPairs(func(emit func(int, int)) { findEmailMatches(s, bounds.email.lo, bounds.email.hi, emit) })
			if !reflect.DeepEqual(gotBounded, wantEmail) {
				t.Fatalf("email bounded mismatch on %q:\n got: %v\nwant: %v", s, gotBounded, wantEmail)
			}
		}

		wantSecret := refReSecret.FindAllStringIndex(s, -1)
		gotSecretFull := collectPairs(func(emit func(int, int)) { findSecretMatches(s, hintSecret, 0, len(s)-1, emit) })
		if !reflect.DeepEqual(gotSecretFull, wantSecret) {
			t.Fatalf("secret full mismatch on %q:\n got: %v\nwant: %v", s, gotSecretFull, wantSecret)
		}
		if len(wantSecret) > 0 && hints&hintSecret == 0 {
			t.Fatalf("hintSecret missed %q (want %v)", s, wantSecret)
		}
		if hints&hintSecret != 0 {
			gotBounded := collectPairs(func(emit func(int, int)) { findSecretMatches(s, hints, bounds.secret.lo, bounds.secret.hi, emit) })
			if !reflect.DeepEqual(gotBounded, wantSecret) {
				t.Fatalf("secret bounded mismatch on %q:\n got: %v\nwant: %v", s, gotBounded, wantSecret)
			}
		}

		wantCNID := refReCNID.FindAllStringIndex(s, -1)
		gotCNIDFull := collectPairs(func(emit func(int, int)) { findCNIDMatches(s, 0, len(s)-1, emit) })
		if !reflect.DeepEqual(gotCNIDFull, wantCNID) {
			t.Fatalf("cnid full mismatch on %q:\n got: %v\nwant: %v", s, gotCNIDFull, wantCNID)
		}
		if len(wantCNID) > 0 && hints&hintCNID == 0 {
			t.Fatalf("hintCNID missed %q (want %v)", s, wantCNID)
		}
		if hints&hintCNID != 0 {
			gotBounded := collectPairs(func(emit func(int, int)) { findCNIDMatches(s, bounds.cnid.lo, bounds.cnid.hi, emit) })
			if !reflect.DeepEqual(gotBounded, wantCNID) {
				t.Fatalf("cnid bounded mismatch on %q:\n got: %v\nwant: %v", s, gotBounded, wantCNID)
			}
		}

		wantSSN := refReSSN.FindAllStringIndex(s, -1)
		gotSSNFull := collectPairs(func(emit func(int, int)) { findSSNMatches(s, 0, len(s)-1, emit) })
		if !reflect.DeepEqual(gotSSNFull, wantSSN) {
			t.Fatalf("ssn full mismatch on %q:\n got: %v\nwant: %v", s, gotSSNFull, wantSSN)
		}
		if len(wantSSN) > 0 && hints&hintSSN == 0 {
			t.Fatalf("hintSSN missed %q (want %v)", s, wantSSN)
		}
		if hints&hintSSN != 0 {
			gotBounded := collectPairs(func(emit func(int, int)) { findSSNMatches(s, bounds.ssn.lo, bounds.ssn.hi, emit) })
			if !reflect.DeepEqual(gotBounded, wantSSN) {
				t.Fatalf("ssn bounded mismatch on %q:\n got: %v\nwant: %v", s, gotBounded, wantSSN)
			}
		}

		wantPhone := refReCNPhone.FindAllStringIndex(s, -1)
		gotPhoneFull := collectPairs(func(emit func(int, int)) { findCNPhoneMatches(s, 0, len(s)-1, emit) })
		if !reflect.DeepEqual(gotPhoneFull, wantPhone) {
			t.Fatalf("phone full mismatch on %q:\n got: %v\nwant: %v", s, gotPhoneFull, wantPhone)
		}
		if len(wantPhone) > 0 && hints&hintPhone == 0 {
			t.Fatalf("hintPhone missed %q (want %v)", s, wantPhone)
		}
		if hints&hintPhone != 0 {
			gotBounded := collectPairs(func(emit func(int, int)) { findCNPhoneMatches(s, bounds.phone.lo, bounds.phone.hi, emit) })
			if !reflect.DeepEqual(gotBounded, wantPhone) {
				t.Fatalf("phone bounded mismatch on %q:\n got: %v\nwant: %v", s, gotBounded, wantPhone)
			}
		}

		wantCard := refReCard.FindAllStringIndex(s, -1)
		gotCardFull := collectPairs(func(emit func(int, int)) { findCardMatches(s, 0, len(s)-1, emit) })
		if !reflect.DeepEqual(gotCardFull, wantCard) {
			t.Fatalf("card full mismatch on %q:\n got: %v\nwant: %v", s, gotCardFull, wantCard)
		}
		if len(wantCard) > 0 && hints&hintCard == 0 {
			t.Fatalf("hintCard missed %q (want %v)", s, wantCard)
		}
		if hints&hintCard != 0 {
			gotBounded := collectPairs(func(emit func(int, int)) { findCardMatches(s, bounds.card.lo, bounds.card.hi, emit) })
			if !reflect.DeepEqual(gotBounded, wantCard) {
				t.Fatalf("card bounded mismatch on %q:\n got: %v\nwant: %v", s, gotBounded, wantCard)
			}
		}

		wantIP := refReIPv4.FindAllStringIndex(s, -1)
		gotIPFull := collectPairs(func(emit func(int, int)) { findIPv4Matches(s, 0, len(s)-1, emit) })
		if !reflect.DeepEqual(gotIPFull, wantIP) {
			t.Fatalf("ip full mismatch on %q:\n got: %v\nwant: %v", s, gotIPFull, wantIP)
		}
		if len(wantIP) > 0 && hints&hintIP == 0 {
			t.Fatalf("hintIP missed %q (want %v)", s, wantIP)
		}
		if hints&hintIP != 0 {
			gotBounded := collectPairs(func(emit func(int, int)) { findIPv4Matches(s, bounds.ip.lo, bounds.ip.hi, emit) })
			if !reflect.DeepEqual(gotBounded, wantIP) {
				t.Fatalf("ip bounded mismatch on %q:\n got: %v\nwant: %v", s, gotBounded, wantIP)
			}
		}
	}

	for _, tc := range cases {
		checkAll(t, tc)
	}

	tokens := []string{
		"a", "z", "0", "1", "9", ".", "-", " ", "@", "_", "+", "%", "!", "/", "中文",
		"sk-", "AKIA", "ghp_", "glpat-", "19", "20", "123", "4567", "com", "co",
		"alice@corp.example", "13812345678", "123-45-6789", "4111-1111-1111-1111",
		"11010519491231002X", "10.20.30.40", "sk-1234567890abcdefghij1234",
	}
	proptest.Check(t, 400, func(t *testing.T, g *proptest.Gen) {
		var sb strings.Builder
		parts := g.Int(1, 24)
		for range parts {
			sb.WriteString(proptest.OneOf(g, tokens...))
		}
		checkAll(t, sb.String())
	})
}

func TestMaskRequestBodyWithConfigPrefilterZeroFalseNegatives(t *testing.T) {
	reg := NewRegistry(16)

	t.Run("ips-and-escaped-ips-all-protocols", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.IPs = true
		cfg.AllowlistTerms = []string{"127.0.0.1"}

		cases := []struct {
			name  string
			proto wire.Protocol
			body  string
			want  string
		}{
			{
				name:  "anthropic plain ipv4",
				proto: wire.Anthropic,
				body:  `{"model":"claude-5","messages":[{"role":"user","content":"Server 10.20.30.40 and loopback 127.0.0.1"}]}`,
				want:  "10.20.30.40",
			},
			{
				name:  "anthropic unicode escaped dot ipv4",
				proto: wire.Anthropic,
				body:  `{"model":"claude-5","messages":[{"role":"user","content":"Server 10\u002e20.30.40"}]}`,
				want:  "10.20.30.40",
			},
			{
				name:  "chat ipv4 in args",
				proto: wire.Chat,
				body:  `{"model":"gpt-4o","messages":[{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"ssh","arguments":"{\"host\":\"192.168.1.9\"}"}}]}]}`,
				want:  "192.168.1.9",
			},
			{
				name:  "responses ipv4",
				proto: wire.Responses,
				body:  `{"model":"gpt-5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"ping 172.16.0.5"}]}]}`,
				want:  "172.16.0.5",
			},
			{
				name:  "gemini ipv4",
				proto: wire.Gemini,
				body:  `{"contents":[{"role":"user","parts":[{"text":"route 10.0.0.8"}]}]}`,
				want:  "10.0.0.8",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sess := reg.NewSession("tnt_ip_fn")
				defer sess.Clear()
				masked, changed := MaskRequestBodyWithConfig(tc.proto, []byte(tc.body), sess, cfg)
				if !changed || strings.Contains(string(masked), tc.want) || !strings.Contains(string(masked), "__OG_PII_IP_") {
					t.Fatalf("IPv4 missed: changed=%v out=%s", changed, masked)
				}
				if strings.Contains(tc.body, "127.0.0.1") && !strings.Contains(string(masked), "127.0.0.1") {
					t.Fatalf("allowlisted IP should remain intact: %s", masked)
				}
				if restored := string(restoreJSONBody(masked, sess)); !strings.Contains(restored, tc.want) {
					t.Fatalf("restore failed: %s", restored)
				}
			})
		}
	})

	t.Run("custom-terms-special-chars-escapes-and-longest-first", func(t *testing.T) {
		cfg := Config{
			Emails:      false,
			Phones:      false,
			IPs:         false,
			Secrets:     false,
			CreditCards: false,
			NationalIDs: false,
			CustomTerms: []string{
				"Apollo",
				"  Project Apollo  ",
				"Apollo",
				"api/secret",
				`Say "Hi"`,
				`C:\Vault\Key`,
				"Line1\nLine2",
				"Ctrl\x01Term",
			},
		}
		cases := []struct {
			name string
			body string
			want string
		}{
			{
				name: "longest match first",
				body: `{"model":"claude-5","messages":[{"role":"user","content":"Launch Project Apollo and Apollo"}]}`,
				want: "Project Apollo",
			},
			{
				name: "unicode escaped custom term",
				body: `{"model":"claude-5","messages":[{"role":"user","content":"Launch Proj\u0065ct Apollo now"}]}`,
				want: "Project Apollo",
			},
			{
				name: "json escaped slash custom term",
				body: `{"model":"claude-5","messages":[{"role":"user","content":"Call api\/secret endpoint"}]}`,
				want: "api/secret",
			},
			{
				name: "literal slash custom term",
				body: `{"model":"claude-5","messages":[{"role":"user","content":"Call api/secret endpoint"}]}`,
				want: "api/secret",
			},
			{
				name: "quoted custom term",
				body: `{"model":"claude-5","messages":[{"role":"user","content":"Always Say \"Hi\" first"}]}`,
				want: `Say "Hi"`,
			},
			{
				name: "backslash custom term",
				body: `{"model":"claude-5","messages":[{"role":"user","content":"Path C:\\Vault\\Key here"}]}`,
				want: `C:\Vault\Key`,
			},
			{
				name: "newline custom term",
				body: `{"model":"claude-5","messages":[{"role":"user","content":"Text Line1\nLine2 end"}]}`,
				want: "Line1\nLine2",
			},
			{
				name: "control byte custom term",
				body: `{"model":"claude-5","messages":[{"role":"user","content":"Tag Ctrl\u0001Term end"}]}`,
				want: "Ctrl\x01Term",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sess := reg.NewSession("tnt_ct_esc")
				defer sess.Clear()
				masked, changed := MaskRequestBodyWithConfig(wire.Anthropic, []byte(tc.body), sess, cfg)
				if !changed || !strings.Contains(string(masked), "__OG_PII_CUSTOM_") {
					t.Fatalf("custom term missed: changed=%v out=%s", changed, masked)
				}
				restored := string(restoreJSONBody(masked, sess))
				var parsed map[string]any
				if err := json.Unmarshal([]byte(restored), &parsed); err != nil {
					t.Fatalf("invalid restored JSON: %v (%s)", err, restored)
				}
				msg := parsed["messages"].([]any)[0].(map[string]any)["content"].(string)
				if !strings.Contains(msg, tc.want) {
					t.Fatalf("restored content missing %q: %q", tc.want, msg)
				}
			})
		}

		sessCase := reg.NewSession("tnt_ct_case")
		defer sessCase.Clear()
		lowerBody := []byte(`{"model":"claude-5","messages":[{"role":"user","content":"launch project apollo now"}]}`)
		if out, chg := MaskRequestBodyWithConfig(wire.Anthropic, lowerBody, sessCase, cfg); chg || !bytes.Equal(out, lowerBody) {
			t.Fatalf("case-sensitive custom term falsely matched lowercase: chg=%v out=%s", chg, out)
		}

		sessOff := reg.NewSession("tnt_all_off")
		defer sessOff.Clear()
		dirtyBody := []byte(`{"model":"claude-5","messages":[{"role":"user","content":"alice@corp.example 10.20.30.40"}]}`)
		if out, chg := MaskRequestBodyWithConfig(wire.Anthropic, dirtyBody, sessOff, Config{}); chg || !bytes.Equal(out, dirtyBody) {
			t.Fatalf("all-disabled config modified body: chg=%v out=%s", chg, out)
		}
	})

	t.Run("custom-terms-placeholder-skip-exact-parity", func(t *testing.T) {
		refReplaceSingle := func(s, term string, sess *Session) (string, int) {
			if s == "" || term == "" || !strings.Contains(s, term) {
				return s, 0
			}
			type span struct{ lo, hi int }
			var issued []span
			if sess.HasReplacements() {
				for pos := 0; pos < len(s); {
					rel := strings.Index(s[pos:], placeholderPrefix)
					if rel < 0 {
						break
					}
					p := pos + rel
					start := p + len(placeholderPrefix)
					winEnd := min(len(s), p+maxPlaceholderLen)
					if start < winEnd {
						if end := strings.Index(s[start:winEnd], placeholderSuffix); end >= 0 {
							endIdx := start + end + len(placeholderSuffix)
							if sess.hasPlaceholder(s[p:endIdx]) {
								issued = append(issued, span{p, endIdx})
								pos = endIdx
								continue
							}
						}
					}
					pos = p + 1
				}
			}
			overlapsIssued := func(lo, hi int) (int, bool) {
				for _, sp := range issued {
					if lo < sp.hi && sp.lo < hi {
						return sp.hi, true
					}
				}
				return 0, false
			}
			var b strings.Builder
			i := 0
			replaced := 0
			for i < len(s) {
				if strings.HasPrefix(s[i:], term) {
					if endIdx, hit := overlapsIssued(i, i+len(term)); hit {
						b.WriteString(s[i:endIdx])
						i = endIdx
						continue
					}
					b.WriteString(sess.placeholder("CUSTOM", term))
					i += len(term)
					replaced++
					continue
				}
				b.WriteByte(s[i])
				i++
			}
			if replaced == 0 {
				return s, 0
			}
			return b.String(), replaced
		}

		makeSessions := func() (*Session, *Session, string, string) {
			s1 := reg.NewSession("tnt_parity_ct")
			s2 := reg.NewSession("tnt_parity_ct")
			tokEmail1, _ := MaskText("alice@corp.example", s1)
			tokEmail2, _ := MaskText("alice@corp.example", s2)
			if tokEmail1 != tokEmail2 {
				t.Fatalf("deterministic email placeholder mismatch: %q vs %q", tokEmail1, tokEmail2)
			}
			tokCustom1 := s1.placeholder("CUSTOM", "Project Apollo")
			tokCustom2 := s2.placeholder("CUSTOM", "Project Apollo")
			if tokCustom1 != tokCustom2 {
				t.Fatalf("deterministic custom placeholder mismatch: %q vs %q", tokCustom1, tokCustom2)
			}
			return s1, s2, tokEmail1, tokCustom1
		}

		_, _, sampleEmailTok, sampleCustomTok := makeSessions()
		samples := []struct {
			text        string
			term        string
			prePopulate bool
		}{
			{sampleCustomTok + " CUSTOM " + sampleEmailTok, "CUSTOM", true},
			{"__OG_PII_CUSTOM_0123456789ab__ CUSTOM __OG_PII_EMAIL_abcdef012345__", "CUSTOM", false},
			{"__OG_PII_CUSTOM_0123456789ab__ CUSTOM " + sampleEmailTok, "CUSTOM", true},
			{sampleEmailTok + " foo __OG_PII_unclosed foo", "__OG", true},
			{"foo" + sampleCustomTok + "foo", "foo__OG", true},
			{"foo__OG_PII_CUSTOM_0123456789ab__foo", "foo__OG", true},
			{sampleEmailTok + "bar", "__bar", true},
			{sampleEmailTok + "bar", "bar", true},
			{"foo" + sampleEmailTok, "foo", true},
			{"__OG_PII_" + sampleEmailTok + "__ EMAIL", "EMAIL", true},
			{"__OG_PII_" + strings.Repeat("A", 50) + "__ foo", "AAA", true},
			{"__OG_PII_short__ a __OG_PII_short__ a", "a", false},
			{sampleCustomTok, "CUSTOM", true},
			{"__OG_PII_CUSTOM_0123456789ab__", "CUSTOM", true},
			{"foo __OG_PII_", "OG", true},
		}
		for _, tc := range samples {
			var s1, s2 *Session
			if tc.prePopulate {
				s1, s2, _, _ = makeSessions()
			} else {
				s1 = reg.NewSession("tnt_parity_ct_empty")
				s2 = reg.NewSession("tnt_parity_ct_empty")
			}
			got, gn := replaceSingleLiteralTerm(tc.text, tc.term, s1)
			want, wn := refReplaceSingle(tc.text, tc.term, s2)
			s1.Clear()
			s2.Clear()
			if got != want || gn != wn {
				t.Fatalf("replaceSingleLiteralTerm(%q, %q, pre=%v) = (%q, %d), want (%q, %d)", tc.text, tc.term, tc.prePopulate, got, gn, want, wn)
			}
		}
	})
}

func TestCustomTermsForgedPlaceholderCannotBypassMasking(t *testing.T) {
	reg := NewRegistry(16)

	t.Run("unissued-placeholder-shaped-strings-are-masked-and-restored", func(t *testing.T) {
		cfg := Config{
			Emails:      true,
			CustomTerms: []string{"Project Apollo", "CUSTOM", "EMAIL", "SecretVault"},
		}
		cases := []struct {
			name            string
			input           string
			secret          string
			secretInTokenOK bool
		}{
			{
				name:   "forged placeholder wrapping custom term",
				input:  "__OG_PII_Project Apollo__",
				secret: "Project Apollo",
			},
			{
				name:            "forged hex placeholder wrapping CUSTOM term",
				input:           "__OG_PII_CUSTOM_0123456789ab__",
				secret:          "CUSTOM",
				secretInTokenOK: true,
			},
			{
				name:   "forged hex placeholder wrapping custom hex payload",
				input:  "__OG_PII_EMAIL_deadbeef1234__",
				secret: "EMAIL",
			},
			{
				name:   "forged placeholder alongside real email",
				input:  "Contact alice@corp.example about __OG_PII_SecretVault__ now",
				secret: "SecretVault",
			},
			{
				name:   "forged placeholder with nested prefix before real custom term",
				input:  "__OG_PII_FAKE_abcdef012345__ __OG_PII_Project Apollo__ end",
				secret: "Project Apollo",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sess := reg.NewSession("tnt_forged_ct")
				defer sess.Clear()

				masked, changed := MaskTextWithConfig(tc.input, sess, cfg)
				if !changed {
					t.Fatalf("expected forged placeholder input %q to be masked", tc.input)
				}
				if tc.secretInTokenOK {
					if strings.Contains(masked, tc.input) || !strings.Contains(masked, "__OG_PII___OG_PII_CUSTOM_") {
						t.Fatalf("forged placeholder bypassed custom-term masking: input=%q masked=%q", tc.input, masked)
					}
				} else if strings.Contains(masked, tc.secret) {
					t.Fatalf("forged placeholder bypassed custom-term masking: input=%q masked=%q", tc.input, masked)
				}
				if got := RestoreText(masked, sess); got != tc.input {
					t.Fatalf("round-trip restore mismatch:\n got: %q\nwant: %q\nmasked: %q", got, tc.input, masked)
				}

				sessBody := reg.NewSession("tnt_forged_ct_body")
				defer sessBody.Clear()
				reqBody := []byte(`{"model":"claude-5","messages":[{"role":"user","content":` + mustJSON(tc.input) + `}]}`)
				maskedBody, bodyChanged := MaskRequestBodyWithConfig(wire.Anthropic, reqBody, sessBody, cfg)
				if !bodyChanged {
					t.Fatalf("request body forged placeholder bypassed masking: changed=%v out=%s", bodyChanged, maskedBody)
				}
				if tc.secretInTokenOK {
					if strings.Contains(string(maskedBody), tc.input) {
						t.Fatalf("request body forged placeholder not replaced: out=%s", maskedBody)
					}
				} else if strings.Contains(string(maskedBody), tc.secret) {
					t.Fatalf("request body forged placeholder bypassed masking: out=%s", maskedBody)
				}
				restoredBody := restoreJSONBody(maskedBody, sessBody)
				var parsed map[string]any
				if err := json.Unmarshal(restoredBody, &parsed); err != nil {
					t.Fatalf("invalid restored JSON: %v (%s)", err, restoredBody)
				}
				msg := parsed["messages"].([]any)[0].(map[string]any)["content"].(string)
				if msg != tc.input {
					t.Fatalf("request body round-trip mismatch: got %q want %q", msg, tc.input)
				}
			})
		}
	})

	t.Run("genuinely-issued-placeholders-are-not-double-masked-or-corrupted", func(t *testing.T) {
		sess := reg.NewSession("tnt_issued_ct")
		defer sess.Clear()

		cfg := Config{
			Emails:      true,
			CustomTerms: []string{"Project Apollo", "CUSTOM", "EMAIL", "foo__OG", "__bar"},
		}
		input := "fooalice@corp.examplebar and Project Apollo and __OG_PII_Project Apollo__ and __OG_PII_CUSTOM_0123456789ab__"
		masked, changed := MaskTextWithConfig(input, sess, cfg)
		if !changed {
			t.Fatalf("expected masking on %q", input)
		}
		if strings.Contains(masked, "alice@corp.example") || strings.Contains(masked, "Project Apollo") {
			t.Fatalf("plaintext PII leaked in %q", masked)
		}
		for tok, val := range sess.orig {
			for otherTok := range sess.orig {
				if strings.Contains(val, otherTok) {
					t.Fatalf("issued placeholder was double-masked into session map: %q -> %q (contains %q)", tok, val, otherTok)
				}
			}
		}
		if got := RestoreText(masked, sess); got != input {
			t.Fatalf("bijection broken:\n got: %q\nwant: %q\nmasked: %q", got, input, masked)
		}
	})
}

func TestRestoreFastPathAndBadConditions(t *testing.T) {
	reg := NewRegistry(16)

	t.Run("chat-and-anthropic-1000-chunks-split-and-unicode-escape", func(t *testing.T) {
		sess := reg.NewSession("tnt_sse_bad")
		defer sess.Clear()
		tok, _ := MaskText("alice@corp.example", sess)

		chatClean := buildChatSSEChunks(1000)
		rawClean := bytes.Join(chatClean, nil)
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Chat, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)
		for _, ch := range chatClean {
			if _, err := rw.Write(ch); err != nil {
				t.Fatal(err)
			}
		}
		if len(rw.streams) != 0 {
			t.Fatalf("expected 0 held streams on clean chat stream, got %d", len(rw.streams))
		}
		if err := rw.Finish(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(rec.Body.Bytes(), rawClean) {
			t.Fatalf("clean chat SSE modified output: got %d bytes want %d", rec.Body.Len(), len(rawClean))
		}

		chatSplit := buildChatSSEChunks(1000)
		chatSplit[400] = []byte(`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"Email _"},"finish_reason":null}]}` + "\n\n")
		chatSplit[401] = []byte(fmt.Sprintf(`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"%s"},"finish_reason":null}]}`+"\n\n", tok[1:14]))
		chatSplit[402] = []byte(fmt.Sprintf(`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"%s ok"},"finish_reason":null}]}`+"\n\n", tok[14:]))

		rec2 := httptest.NewRecorder()
		rw2 := NewResponseWriter(rec2, wire.Chat, sess)
		rw2.Header().Set("Content-Type", "text/event-stream")
		rw2.WriteHeader(http.StatusOK)
		for idx, ch := range chatSplit {
			if _, err := rw2.Write(ch); err != nil {
				t.Fatal(err)
			}
			if idx == 400 && len(rw2.streams) != 1 {
				t.Fatalf("expected 1 held stream after trailing '_', got %d", len(rw2.streams))
			}
			if idx == 402 && len(rw2.streams) != 0 {
				t.Fatalf("expected held stream cleared once placeholder resolved, got %d", len(rw2.streams))
			}
		}
		if err := rw2.Finish(); err != nil {
			t.Fatal(err)
		}
		out2 := rec2.Body.String()
		if strings.Contains(out2, placeholderPrefix) || !strings.Contains(out2, "alice@corp.example") {
			t.Fatalf("split placeholder not restored properly")
		}

		chatEsc := buildChatSSEChunks(50)
		chatEsc[10] = []byte(fmt.Sprintf(`data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"A \u005f\u005fOG_PII_%s"},"finish_reason":null}]}`+"\n\n", tok[len(placeholderPrefix):]))
		chatEsc[20] = []byte(`data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"B \u005f"},"finish_reason":null}]}` + "\n\n")
		chatEsc[21] = []byte(fmt.Sprintf(`data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"%s"},"finish_reason":null}]}`+"\n\n", tok[1:]))

		rec3 := httptest.NewRecorder()
		rw3 := NewResponseWriter(rec3, wire.Chat, sess)
		rw3.Header().Set("Content-Type", "text/event-stream")
		rw3.WriteHeader(http.StatusOK)
		for _, ch := range chatEsc {
			if _, err := rw3.Write(ch); err != nil {
				t.Fatal(err)
			}
		}
		if err := rw3.Finish(); err != nil {
			t.Fatal(err)
		}
		out3 := rec3.Body.String()
		if strings.Contains(out3, placeholderPrefix) || strings.Count(out3, "alice@corp.example") != 2 {
			t.Fatalf("unicode-escaped placeholders not restored (count=%d)", strings.Count(out3, "alice@corp.example"))
		}
	})

	t.Run("truncated-stream-mid-placeholder-flushes-safely", func(t *testing.T) {
		sess := reg.NewSession("tnt_trunc")
		defer sess.Clear()
		tok, _ := MaskText("alice@corp.example", sess)
		partial := tok[:15]

		for _, tc := range []struct {
			name  string
			proto wire.Protocol
			chunk string
		}{
			{
				name:  "anthropic truncated",
				proto: wire.Anthropic,
				chunk: "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello " + partial + "\"}}\n\n",
			},
			{
				name:  "chat truncated",
				proto: wire.Chat,
				chunk: "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello " + partial + "\"},\"finish_reason\":null}]}\n\n",
			},
			{
				name:  "gemini truncated",
				proto: wire.Gemini,
				chunk: "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Hello " + partial + "\"}]},\"index\":0}]}\n\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				rw := NewResponseWriter(rec, tc.proto, sess)
				rw.Header().Set("Content-Type", "text/event-stream")
				rw.WriteHeader(http.StatusOK)
				if _, err := rw.Write([]byte(tc.chunk)); err != nil {
					t.Fatal(err)
				}
				if len(rw.streams) != 1 {
					t.Fatalf("expected 1 held stream before Finish, got %d", len(rw.streams))
				}
				if err := rw.Finish(); err != nil {
					t.Fatal(err)
				}
				if len(rw.streams) != 0 {
					t.Fatalf("expected 0 held streams after Finish, got %d", len(rw.streams))
				}
				if !strings.Contains(rec.Body.String(), partial) {
					t.Fatalf("truncated partial prefix lost on Finish: %s", rec.Body.String())
				}
			})
		}
	})

	t.Run("sse-pending-compaction-bounded-on-midline-splits", func(t *testing.T) {
		sess := reg.NewSession("tnt_compact")
		defer sess.Clear()
		_, _ = MaskText("alice@corp.example", sess)

		raw := bytes.Join(buildAnthropicSSEChunks(1000), nil)
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Anthropic, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)
		const step = 37
		maxCap := 0
		for off := 0; off < len(raw); off += step {
			if _, err := rw.Write(raw[off:min(off+step, len(raw))]); err != nil {
				t.Fatal(err)
			}
			if cap(rw.ssePending) > maxCap {
				maxCap = cap(rw.ssePending)
			}
		}
		if err := rw.Finish(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(rec.Body.Bytes(), raw) {
			t.Fatalf("mid-line split stream altered output")
		}
		if maxCap > 4096 {
			t.Fatalf("ssePending backing array grew unboundedly: cap=%d", maxCap)
		}
	})

	t.Run("max-held-streams-eviction-with-active-holds", func(t *testing.T) {
		sess := reg.NewSession("tnt_evict_hold")
		defer sess.Clear()
		_, _ = MaskText("alice@corp.example", sess)

		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Anthropic, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)
		for i := range maxHeldStreams + 25 {
			line := `data: {"type":"content_block_delta","index":` + strconv.Itoa(i) + `,"delta":{"type":"text_delta","text":"hi_"}}` + "\n\n"
			if _, err := rw.Write([]byte(line)); err != nil {
				t.Fatal(err)
			}
			if len(rw.streams) > maxHeldStreams {
				t.Fatalf("streams exceeded maxHeldStreams: %d > %d", len(rw.streams), maxHeldStreams)
			}
		}
		if err := rw.Finish(); err != nil {
			t.Fatal(err)
		}
		if len(rw.streams) != 0 {
			t.Fatalf("expected 0 streams after Finish, got %d", len(rw.streams))
		}
	})

	t.Run("restore-json-fast-path-and-unicode-escape", func(t *testing.T) {
		sess := reg.NewSession("tnt_json_fp")
		defer sess.Clear()
		tok, _ := MaskText("alice@corp.example", sess)

		clean := []byte(`{"id":"1","text":"no placeholders here \\u005f"}`)
		gotClean := restoreJSONBody(clean, sess)
		if !bytes.Equal(gotClean, clean) {
			t.Fatalf("clean JSON modified: %s", gotClean)
		}

		escaped := []byte(fmt.Sprintf(`{"id":"1","text":"hi \u005f%s!"}`, tok[1:]))
		gotEsc := restoreJSONBody(escaped, sess)
		if !bytes.Contains(gotEsc, []byte("hi alice@corp.example!")) {
			t.Fatalf("unicode-escaped JSON placeholder missed: %s", gotEsc)
		}
	})

	t.Run("indexCRLF-boundary-matrix-and-cr-only-multiline-sse-linear", func(t *testing.T) {
		for _, tc := range []struct {
			in   []byte
			want int
		}{
			{nil, -1},
			{[]byte(""), -1},
			{[]byte("abcdef"), -1},
			{[]byte("\n"), 0},
			{[]byte("\r"), 0},
			{[]byte("\r\n"), 0},
			{[]byte("abc\r\ndef"), 3},
			{[]byte("abc\ndef\r"), 3},
			{[]byte("abc\rdef\n"), 3},
			{[]byte("abc\r\rdef"), 3},
		} {
			if got := indexCRLF(tc.in); got != tc.want {
				t.Fatalf("indexCRLF(%q) = %d, want %d", tc.in, got, tc.want)
			}
		}

		sess := reg.NewSession("tnt_cr_only_perf")
		defer sess.Clear()
		tok, _ := MaskText("alice@corp.example", sess)

		const numEvents = 12000
		var raw bytes.Buffer
		raw.Grow(numEvents * 140)
		for i := range numEvents {
			switch i {
			case 5000:
				fmt.Fprintf(&raw, `data: {"id":"c1","choices":[{"index":0,"delta":{"content":"Email %s"},"finish_reason":null}]}`+"\r\r", tok[:10])
			case 5001:
				fmt.Fprintf(&raw, `data: {"id":"c1","choices":[{"index":0,"delta":{"content":"%s ok"},"finish_reason":null}]}`+"\r\r", tok[10:])
			default:
				fmt.Fprintf(&raw, `data: {"id":"c1","choices":[{"index":0,"delta":{"content":"tok %d "},"finish_reason":null}]}`+"\r\r", i)
			}
		}
		raw.WriteString("data: [DONE]\r\r")
		payload := raw.Bytes()

		start := time.Now()
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Chat, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)
		if _, err := rw.Write(payload); err != nil {
			t.Fatalf("CR-only single Write failed: %v", err)
		}
		if err := rw.Finish(); err != nil {
			t.Fatalf("CR-only Finish failed: %v", err)
		}
		elapsed := time.Since(start)
		if elapsed > 5*time.Second {
			t.Fatalf("CR-only multi-line SSE took %v (expected linear time << 5s)", elapsed)
		}
		out := rec.Body.String()
		if strings.Contains(out, placeholderPrefix) || !strings.Contains(out, "Email ") || !strings.Contains(out, "alice@corp.example ok") {
			t.Fatalf("CR-only multi-line SSE failed to restore split placeholder")
		}
	})

	t.Run("max-held-streams-eviction-error-propagates-and-preserves-order-consistency", func(t *testing.T) {
		errDownstream := errors.New("downstream write failed")
		assertConsistent := func(t *testing.T, rw *ResponseWriter, wantCount int) {
			t.Helper()
			if len(rw.streams) != wantCount || len(rw.streamOrder) != wantCount {
				t.Fatalf("streams/streamOrder length mismatch: len(streams)=%d len(streamOrder)=%d want=%d",
					len(rw.streams), len(rw.streamOrder), wantCount)
			}
			seen := make(map[streamKey]bool, len(rw.streamOrder))
			for _, k := range rw.streamOrder {
				if seen[k] {
					t.Fatalf("duplicate key %+v in streamOrder", k)
				}
				seen[k] = true
				if _, ok := rw.streams[k]; !ok {
					t.Fatalf("streamOrder key %+v missing from streams map", k)
				}
			}
			for k := range rw.streams {
				if !seen[k] {
					t.Fatalf("streams map key %+v orphaned from streamOrder", k)
				}
			}
		}

		for _, tc := range []struct {
			name     string
			proto    wire.Protocol
			makeLine func(i int) []byte
		}{
			{
				name:  "anthropic-eviction",
				proto: wire.Anthropic,
				makeLine: func(i int) []byte {
					return []byte(`data: {"type":"content_block_delta","index":` + strconv.Itoa(i) + `,"delta":{"type":"text_delta","text":"hi_"}}` + "\n\n")
				},
			},
			{
				name:  "chat-content-eviction",
				proto: wire.Chat,
				makeLine: func(i int) []byte {
					return []byte(`data: {"id":"c1","choices":[{"index":` + strconv.Itoa(i) + `,"delta":{"content":"hi_"},"finish_reason":null}]}` + "\n\n")
				},
			},
			{
				name:  "chat-tool-args-eviction",
				proto: wire.Chat,
				makeLine: func(i int) []byte {
					return []byte(`data: {"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":` + strconv.Itoa(i) + `,"function":{"arguments":"hi_"}}]},"finish_reason":null}]}` + "\n\n")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sess := reg.NewSession("tnt_evict_err_" + tc.name)
				defer sess.Clear()
				_, _ = MaskText("alice@corp.example", sess)

				w := &toggleFailWriter{ResponseRecorder: httptest.NewRecorder(), err: errDownstream}
				rw := NewResponseWriter(w, tc.proto, sess)
				rw.Header().Set("Content-Type", "text/event-stream")
				rw.WriteHeader(http.StatusOK)

				for i := range maxHeldStreams {
					if _, err := rw.Write(tc.makeLine(i)); err != nil {
						t.Fatalf("fill stream %d failed unexpectedly: %v", i, err)
					}
				}
				assertConsistent(t, rw, maxHeldStreams)

				w.failNext = true
				n, err := rw.Write(tc.makeLine(maxHeldStreams))
				if !errors.Is(err, errDownstream) || n != 0 {
					t.Fatalf("eviction Write = (%d, %v), want (0, %v)", n, err, errDownstream)
				}
				assertConsistent(t, rw, maxHeldStreams-1)

				w.failOnWrite = 3
				w.writesSinceArm = 0
				if err := rw.Finish(); !errors.Is(err, errDownstream) {
					t.Fatalf("partial Finish err = %v, want %v", err, errDownstream)
				}
				assertConsistent(t, rw, maxHeldStreams-1-3)

				w.failNext = false
				w.failOnWrite = 0
				if err := rw.Finish(); err != nil {
					t.Fatalf("final Finish failed: %v", err)
				}
				assertConsistent(t, rw, 0)
			})
		}
	})
}

type toggleFailWriter struct {
	*httptest.ResponseRecorder
	err            error
	failNext       bool
	failOnWrite    int
	writesSinceArm int
}

func (w *toggleFailWriter) Write(p []byte) (int, error) {
	if w.failNext {
		w.failNext = false
		return 0, w.err
	}
	if w.failOnWrite > 0 {
		w.writesSinceArm++
		if w.writesSinceArm == w.failOnWrite {
			w.failOnWrite = 0
			return 0, w.err
		}
	}
	return w.ResponseRecorder.Write(p)
}

func TestAppendJSONStringFastExactEncoderParity(t *testing.T) {
	var allASCII strings.Builder
	for b := range 128 {
		allASCII.WriteByte(byte(b))
	}
	cases := []string{
		"",
		"plain ascii text 1234567890",
		allASCII.String(),
		`quote " backslash \ slash / tab ` + "\t" + ` nl ` + "\n" + ` cr ` + "\r" + ` bs ` + "\b" + ` ff ` + "\f" + ` nul ` + "\x00",
		"<script>&amp; 'single' \"double\"",
		"中文测试 🚀 emoji and ASCII tail",
		"line\u2028sep and para\u2029sep",
		"prefix \xff\xfe\x80 invalid utf8 \xc3 tail",
		"🚀\u2028\"\\\n中文\xffend",
	}
	for _, s := range cases {
		got := appendJSONStringFast(nil, s)
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(s); err != nil {
			t.Fatalf("encode %q: %v", s, err)
		}
		want := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
		if !bytes.Equal(got, want) {
			t.Fatalf("appendJSONStringFast(%q):\n got: %s\nwant: %s", s, got, want)
		}
	}
}

func TestMaskRequestBodyRawFastPathBoundaryMatrix(t *testing.T) {
	reg := NewRegistry(16)

	cases := []struct {
		name     string
		proto    wire.Protocol
		body     string
		wantChg  bool
		mustMask []string
		mustKeep []string
	}{
		{
			name:     "anthropic_escaped_quotes_backslashes_surrogate_and_unicode_email",
			proto:    wire.Anthropic,
			body:     `{"model":"claude-5","messages":[{"role":"user","content":[{"type":"text","text":"Say \"hi\" \\ path \ud83d\ude80 alice\u0040corp.example \ud800 end"}]}]}`,
			wantChg:  true,
			mustMask: []string{"alice@corp.example", `alice\u0040corp.example`},
			mustKeep: []string{`\"hi\"`, `\\ path`},
		},
		{
			name:     "anthropic_duplicate_exact_type_thinking_wins",
			proto:    wire.Anthropic,
			body:     `{"model":"claude-5","messages":[{"role":"assistant","content":[{"type":"text","type":"thinking","text":"keep alice@corp.example"}]}]}`,
			wantChg:  true,
			mustKeep: []string{"alice@corp.example", `"type":"thinking"`},
		},
		{
			name:     "anthropic_duplicate_exact_type_text_wins",
			proto:    wire.Anthropic,
			body:     `{"model":"claude-5","messages":[{"role":"assistant","content":[{"type":"thinking","type":"text","text":"mask alice@corp.example"}]}]}`,
			wantChg:  true,
			mustMask: []string{"alice@corp.example"},
		},
		{
			name:     "anthropic_redacted_thinking_skipped_extra_fields_on_message",
			proto:    wire.Anthropic,
			body:     `{"model":"claude-5","messages":[{"role":"assistant","content":[{"type":"redacted_thinking","text":"keep alice@corp.example"},{"type":"text","text":"mask bob@corp.example"}],"cache_control":{"type":"ephemeral"}}]}`,
			wantChg:  true,
			mustMask: []string{"bob@corp.example"},
			mustKeep: []string{"alice@corp.example", "ephemeral"},
		},
		{
			name:     "anthropic_coding_false_positives_unchanged",
			proto:    wire.Anthropic,
			body:     `{"model":"claude-5","messages":[{"role":"user","content":[{"type":"text","text":"// @Override\n// ts=1700000000123 card=4532-0151-1283-0367 ver=1.2.3\nfunc main() {}"}]}]}`,
			wantChg:  false,
			mustKeep: []string{"@Override", "1700000000123"},
		},
		{
			name:     "chat_escaped_tool_call_arguments_and_reasoning_block",
			proto:    wire.Chat,
			body:     `{"model":"gpt-4o","messages":[{"role":"assistant","content":[{"type":"reasoning","text":"keep alice@corp.example"},{"type":"text","text":"mask \"bob@corp.example\""}],"tool_calls":[{"id":"c1","type":"function","function":{"name":"run","arguments":"{\"email\":\"carol\u0040corp.example\"}"}}]}]}`,
			wantChg:  true,
			mustMask: []string{"bob@corp.example", "carol@corp.example", `carol\u0040corp.example`},
			mustKeep: []string{"alice@corp.example"},
		},
		{
			name:     "responses_string_and_object_input_and_reasoning_skip",
			proto:    wire.Responses,
			body:     `{"model":"gpt-5","instructions":"Instr \"alice@corp.example\"","input":[{"type":"reasoning","content":[{"type":"text","text":"keep bob@corp.example"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"mask carol@corp.example"}]}]}`,
			wantChg:  true,
			mustMask: []string{"alice@corp.example", "carol@corp.example"},
			mustKeep: []string{"bob@corp.example"},
		},
		{
			name:     "gemini_thought_true_skipped_and_duplicate_thought_false_masked",
			proto:    wire.Gemini,
			body:     `{"contents":[{"role":"model","parts":[{"thought":true,"text":"keep alice@corp.example"},{"thought":true,"thought":false,"text":"mask bob@corp.example"},{"thought":false,"thought":true,"text":"keep carol@corp.example"}]}]}`,
			wantChg:  true,
			mustMask: []string{"bob@corp.example"},
			mustKeep: []string{"alice@corp.example", "carol@corp.example"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := reg.NewSession("tnt_raw_mask_matrix")
			defer sess.Clear()
			bodyCopy := append([]byte(nil), tc.body...)
			got, chg := MaskRequestBodyWithConfig(tc.proto, bodyCopy, sess, DefaultConfig())
			if chg != tc.wantChg {
				t.Fatalf("changed = %v, want %v (out=%s)", chg, tc.wantChg, got)
			}
			if !json.Valid(got) {
				t.Fatalf("invalid output JSON: %s", got)
			}
			for _, m := range tc.mustMask {
				if strings.Contains(string(got), m) {
					t.Fatalf("PII %q leaked in %s", m, got)
				}
			}
			for _, k := range tc.mustKeep {
				if !strings.Contains(string(got), k) {
					t.Fatalf("expected %q preserved in %s", k, got)
				}
			}
			if chg {
				clear(bodyCopy)
				restored := string(restoreJSONBody(got, sess))
				for _, m := range tc.mustMask {
					if strings.Contains(m, `\u`) {
						continue
					}
					if !strings.Contains(restored, m) {
						t.Fatalf("post-clear(body) restore lost %q: %s", m, restored)
					}
				}
			}
		})
	}

	t.Run("scratch_buffer_zeroized_on_clearScratch", func(t *testing.T) {
		backing := []byte("sensitive alice@corp.example payload")
		ctx := rawMaskCtx{unescBuf: backing[:5]}
		ctx.clearScratch()
		for i, b := range backing {
			if b != 0 {
				t.Fatalf("backing[%d] = %d, want 0 after clearScratch", i, b)
			}
		}
	})
}

func TestSSERestoreFastVsSlowBoundaryMatrix(t *testing.T) {
	reg := NewRegistry(16)
	sess := reg.NewSession("tnt_sse_fast_slow_matrix")
	defer sess.Clear()
	tok, _ := MaskText("alice@corp.example", sess)

	runOnlySlow := func(proto wire.Protocol, raw []byte) ([]byte, error) {
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, proto, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)

		processLine := func(line []byte) error {
			trimmed := bytes.TrimSuffix(bytes.TrimSuffix(line, sseLF), sseCR)
			if len(trimmed) == 0 {
				if rw.suppressBlank {
					rw.suppressBlank = false
					return nil
				}
				if err := rw.writePendingEvent(); err != nil {
					return err
				}
				_, err := rw.writeDownstream(line)
				return err
			}
			if bytes.HasPrefix(trimmed, sseEventPrefix) {
				rw.pendingEvent = append(rw.pendingEvent[:0], line...)
				if rw.pendingEvent[len(rw.pendingEvent)-1] != '\n' {
					rw.pendingEvent = append(rw.pendingEvent, '\n')
				}
				return nil
			}
			rest, ok := bytes.CutPrefix(trimmed, sseDataPrefix)
			if !ok {
				_, err := rw.writeDownstream(line)
				return err
			}
			payload := bytes.TrimSpace(rest)
			if len(payload) == 0 || payload[0] != '{' {
				if len(rw.streams) > 0 {
					if err := rw.flushHeldDeltas(flushScope{all: true}); err != nil {
						return err
					}
				}
				if err := rw.writePendingEvent(); err != nil {
					return err
				}
				rw.suppressBlank = false
				_, err := rw.writeDownstream(line)
				return err
			}
			rewritten, handled, scope, err := rw.rewriteSSEDataSlow(payload)
			if err != nil {
				return err
			}
			if scope.active() && len(rw.streams) > 0 {
				if err := rw.flushHeldDeltas(scope); err != nil {
					return err
				}
			}
			if !handled {
				if err := rw.writePendingEvent(); err != nil {
					return err
				}
				rw.suppressBlank = false
				_, err := rw.writeDownstream(line)
				return err
			}
			if rewritten == nil {
				rw.pendingEvent = rw.pendingEvent[:0]
				rw.suppressBlank = true
				return nil
			}
			if err := rw.writePendingEvent(); err != nil {
				return err
			}
			rw.suppressBlank = false
			_, err = rw.writeDownstream(append(append(append([]byte(nil), sseDataOutPrefix...), rewritten...), '\n'))
			return err
		}

		for len(raw) > 0 {
			nl := bytes.IndexByte(raw, '\n')
			if nl < 0 {
				if err := processLine(raw); err != nil {
					return nil, err
				}
				break
			}
			if err := processLine(raw[:nl+1]); err != nil {
				return nil, err
			}
			raw = raw[nl+1:]
		}
		if err := rw.flushHeldDeltas(flushScope{all: true}); err != nil {
			return nil, err
		}
		if err := rw.writePendingEvent(); err != nil {
			return nil, err
		}
		return rec.Body.Bytes(), nil
	}

	extractSSEEvents := func(t *testing.T, raw []byte) []map[string]any {
		t.Helper()
		var out []map[string]any
		err := wire.ReadSSE(bytes.NewReader(raw), func(ev, data string) error {
			if data == "[DONE]" {
				out = append(out, map[string]any{"_ev": ev, "_done": true})
				return nil
			}
			var m map[string]any
			dec := json.NewDecoder(strings.NewReader(data))
			dec.UseNumber()
			if err := dec.Decode(&m); err != nil {
				t.Fatalf("invalid JSON in SSE %q: %v (%s)", ev, err, data)
			}
			m["_ev"] = ev
			out = append(out, m)
			return nil
		})
		if err != nil {
			t.Fatalf("ReadSSE: %v", err)
		}
		return out
	}

	cases := []struct {
		name  string
		proto wire.Protocol
		raw   string
	}{
		{
			name:  "anthropic_trailing_underscore_split_and_dropped_stream",
			proto: wire.Anthropic,
			raw: "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"user_\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"id = \\\"\" }}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + tok[:7] + "\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + tok[7:] + " tail_\"}}\n\n",
		},
		{
			name:  "anthropic_input_json_delta_and_escaped_underscore",
			proto: wire.Anthropic,
			raw: "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"k\\\":\\\"\\u005f\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"" + tok[1:] + "\\\"}\"}}\n\n" +
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
		},
		{
			name:  "chat_snake_case_consecutive_underscores_and_dropped_stream",
			proto: wire.Chat,
			raw: "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"foo_\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"_\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"bar " + tok[:5] + "\"},\"finish_reason\":null}]}\n\n",
		},
		{
			name:  "chat_content_split_and_terminal_underscore",
			proto: wire.Chat,
			raw: "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"foo_\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"bar " + tok[:8] + "\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"" + tok[8:] + " end_\"},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: [DONE]\n\n",
		},
		{
			name:  "chat_tool_args_split_and_dropped",
			proto: wire.Chat,
			raw: "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{\\\"a\\\":\\\"" + tok[:6] + "\"}}]},\"finish_reason\":null}]}\n\n" +
				"data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"" + tok[6:] + "_\"}}]},\"finish_reason\":null}]}\n\n",
		},
		{
			name:  "responses_text_and_custom_tool_and_dropped",
			proto: wire.Responses,
			raw: "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"get_\"}\n\n" +
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"user " + tok[:9] + "\"}\n\n" +
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"" + tok[9:] + "_\"}\n\n" +
				"event: response.custom_tool_call_input.delta\ndata: {\"type\":\"response.custom_tool_call_input.delta\",\"output_index\":1,\"delta\":\"patch_\"}\n\n",
		},
		{
			name:  "gemini_single_underscore_held_and_flushed_on_drop",
			proto: wire.Gemini,
			raw: "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"_\"}]},\"index\":0}]}\n\n" +
				"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"" + tok[1:] + " end_\"}]},\"index\":0}]}\n\n",
		},
		{
			name:  "gemini_terminal_flush_and_surrogate_escape",
			proto: wire.Gemini,
			raw: "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"go_\\ud83d\\ude80_\"}]},\"index\":0}]}\n\n" +
				"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"" + tok[1:] + " tail_\"}]},\"finishReason\":\"STOP\",\"index\":0}]}\n\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rw := NewResponseWriter(rec, tc.proto, sess)
			rw.Header().Set("Content-Type", "text/event-stream")
			rw.WriteHeader(http.StatusOK)
			if _, err := rw.Write([]byte(tc.raw)); err != nil {
				t.Fatalf("fast Write: %v", err)
			}
			if err := rw.Finish(); err != nil {
				t.Fatalf("fast Finish: %v", err)
			}
			gotBytes := rec.Body.Bytes()
			wantBytes, err := runOnlySlow(tc.proto, []byte(tc.raw))
			if err != nil {
				t.Fatalf("slow run: %v", err)
			}
			gotEvents := extractSSEEvents(t, gotBytes)
			wantEvents := extractSSEEvents(t, wantBytes)
			if !reflect.DeepEqual(gotEvents, wantEvents) {
				t.Fatalf("SSE fast vs slow semantic mismatch:\n got: %s\nwant: %s", gotBytes, wantBytes)
			}
		})
	}
}

func TestMaskRequestBodyShadowedDuplicateKeyZeroLeak(t *testing.T) {
	reg := NewRegistry(16)
	const shadowed = "alice@example.com"
	const sibling = "bob@example.com"

	cases := []struct {
		name      string
		proto     wire.Protocol
		body      string
		hasSecond bool
	}{
		{
			name:      "anthropic_block_escaped_dup_text_with_dirty_sibling",
			proto:     wire.Anthropic,
			body:      `{"model":"claude-5","messages":[{"role":"user","content":[{"type":"text","text":"` + shadowed + `","te\u0078t":"clean"},{"type":"text","text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
		{
			name:  "anthropic_block_escaped_dup_text_solo",
			proto: wire.Anthropic,
			body:  `{"model":"claude-5","messages":[{"role":"user","content":[{"type":"text","text":"` + shadowed + `","te\u0078t":"clean"}]}]}`,
		},
		{
			name:  "anthropic_message_escaped_dup_content_solo",
			proto: wire.Anthropic,
			body:  `{"model":"claude-5","messages":[{"role":"user","content":"` + shadowed + `","con\u0074ent":"clean"}]}`,
		},
		{
			name:  "anthropic_document_source_escaped_dup_data_solo",
			proto: wire.Anthropic,
			body:  `{"model":"claude-5","messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","data":"` + shadowed + `","dat\u0061":"clean"}}]}]}`,
		},
		{
			name:      "chat_message_escaped_dup_content_with_dirty_sibling",
			proto:     wire.Chat,
			body:      `{"model":"gpt-4o","messages":[{"role":"user","content":"` + shadowed + `","con\u0074ent":"clean"},{"role":"user","content":"` + sibling + `"}]}`,
			hasSecond: true,
		},
		{
			name:  "chat_tool_call_escaped_dup_arguments_solo",
			proto: wire.Chat,
			body:  `{"model":"gpt-4o","messages":[{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"run","arguments":"` + shadowed + `","argumen\u0074s":"clean"}}]}]}`,
		},
		{
			name:      "responses_item_escaped_dup_content_with_dirty_sibling",
			proto:     wire.Responses,
			body:      `{"model":"gpt-5","input":[{"type":"message","role":"user","content":"` + shadowed + `","con\u0074ent":"clean"},{"type":"message","role":"user","content":[{"type":"input_text","text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
		{
			name:  "responses_content_block_escaped_dup_text_solo",
			proto: wire.Responses,
			body:  `{"model":"gpt-5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"` + shadowed + `","te\u0078t":"clean"}]}]}`,
		},
		{
			name:      "gemini_part_escaped_dup_text_with_dirty_sibling",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"text":"` + shadowed + `","te\u0078t":"clean"},{"text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
		{
			name:  "gemini_function_call_escaped_dup_args_solo",
			proto: wire.Gemini,
			body:  `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{"e":"` + shadowed + `"},"arg\u0073":{"e":"clean"}}}]}]}`,
		},
		{
			name:  "gemini_function_response_escaped_dup_response_solo",
			proto: wire.Gemini,
			body:  `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"e":"` + shadowed + `"},"respons\u0065":{"e":"clean"}}}]}]}`,
		},
	}

	const deepSecret = "secret@example.com"
	nestObj := func(depth int, leaf string) string {
		var sb strings.Builder
		for range depth {
			sb.WriteString(`{"k":`)
		}
		sb.WriteString(leaf)
		for range depth {
			sb.WriteByte('}')
		}
		return sb.String()
	}
	nestAnthropicContent := func(depth int, leaf string) string {
		var sb strings.Builder
		for range depth {
			sb.WriteString(`{"type":"tool_result","content":[`)
		}
		sb.WriteString(leaf)
		for range depth {
			sb.WriteString(`]}`)
		}
		return sb.String()
	}
	nestGeminiParts := func(depth int, leaf string) string {
		var sb strings.Builder
		for range depth {
			sb.WriteString(`{"parts":[`)
		}
		sb.WriteString(leaf)
		for range depth {
			sb.WriteString(`]}`)
		}
		return sb.String()
	}
	deepLeafText := `{"type":"text","text":"` + deepSecret + `","te\u0078t":"clean"}`
	deepLeafGeneric := `{"val":"` + deepSecret + `","va\u006c":"clean"}`
	deepLeafGemini := `{"text":"` + deepSecret + `","te\u0078t":"clean"}`

	deepCases := []struct {
		name      string
		proto     wire.Protocol
		body      string
		hasSecond bool
	}{
		{
			name:  "anthropic_depth70_nested_content_clean_sibling",
			proto: wire.Anthropic,
			body:  `{"model":"claude-5","messages":[{"role":"user","content":[` + nestAnthropicContent(70, deepLeafText) + `,{"type":"text","text":"plain sibling"}]}]}`,
		},
		{
			name:      "anthropic_depth70_nested_content_dirty_sibling",
			proto:     wire.Anthropic,
			body:      `{"model":"claude-5","messages":[{"role":"user","content":[` + nestAnthropicContent(70, deepLeafText) + `,{"type":"text","text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
		{
			name:  "anthropic_depth70_tool_input_clean_sibling",
			proto: wire.Anthropic,
			body:  `{"model":"claude-5","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":` + nestObj(70, deepLeafGeneric) + `},{"type":"text","text":"plain"}]}]}`,
		},
		{
			name:      "anthropic_depth70_tool_input_dirty_sibling",
			proto:     wire.Anthropic,
			body:      `{"model":"claude-5","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":` + nestObj(70, deepLeafGeneric) + `},{"type":"text","text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
		{
			name:  "chat_dup_text_clean_sibling_and_dirty_sibling_matrix",
			proto: wire.Chat,
			body:  `{"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"text","text":"` + deepSecret + `","te\u0078t":"clean"},{"type":"text","text":"plain"}]}]}`,
		},
		{
			name:      "chat_dup_text_with_dirty_sibling",
			proto:     wire.Chat,
			body:      `{"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"text","text":"` + deepSecret + `","te\u0078t":"clean"},{"type":"text","text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
		{
			name:  "chat_depth70_content_block_dup_text_clean_sibling",
			proto: wire.Chat,
			body:  `{"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"text","extra":` + nestObj(70, deepLeafText) + `,"text":"` + deepSecret + `","te\u0078t":"clean"},{"type":"text","text":"plain"}]}]}`,
		},
		{
			name:      "chat_depth70_content_block_dup_text_dirty_sibling",
			proto:     wire.Chat,
			body:      `{"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"text","extra":` + nestObj(70, deepLeafText) + `,"text":"` + deepSecret + `","te\u0078t":"clean"},{"type":"text","text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
		{
			name:  "chat_depth70_tool_call_dup_arguments_clean_sibling",
			proto: wire.Chat,
			body:  `{"model":"gpt-4o","messages":[{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"run","meta":` + nestObj(70, deepLeafGeneric) + `,"arguments":"` + deepSecret + `","argumen\u0074s":"clean"}}]},{"role":"user","content":"plain"}]}`,
		},
		{
			name:      "chat_depth70_tool_call_dup_arguments_dirty_sibling",
			proto:     wire.Chat,
			body:      `{"model":"gpt-4o","messages":[{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"run","meta":` + nestObj(70, deepLeafGeneric) + `,"arguments":"` + deepSecret + `","argumen\u0074s":"clean"}}]},{"role":"user","content":"` + sibling + `"}]}`,
			hasSecond: true,
		},
		{
			name:  "responses_depth70_arguments_clean_sibling",
			proto: wire.Responses,
			body:  `{"model":"gpt-5","input":[{"type":"tool_search_call","call_id":"c1","arguments":` + nestObj(70, deepLeafGeneric) + `},{"type":"message","role":"user","content":[{"type":"input_text","text":"plain"}]}]}`,
		},
		{
			name:      "responses_depth70_arguments_dirty_sibling",
			proto:     wire.Responses,
			body:      `{"model":"gpt-5","input":[{"type":"tool_search_call","call_id":"c1","arguments":` + nestObj(70, deepLeafGeneric) + `},{"type":"message","role":"user","content":[{"type":"input_text","text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
		{
			name:  "gemini_depth70_parts_clean_sibling",
			proto: wire.Gemini,
			body:  `{"contents":[{"role":"user","parts":[` + nestGeminiParts(70, deepLeafGemini) + `,{"text":"plain"}]}]}`,
		},
		{
			name:      "gemini_depth70_parts_dirty_sibling",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[` + nestGeminiParts(70, deepLeafGemini) + `,{"text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
		{
			name:  "gemini_depth70_function_call_args_clean_sibling",
			proto: wire.Gemini,
			body:  `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":` + nestObj(70, deepLeafGeneric) + `}},{"text":"plain"}]}]}`,
		},
		{
			name:      "gemini_depth70_function_call_args_dirty_sibling",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":` + nestObj(70, deepLeafGeneric) + `}},{"text":"` + sibling + `"}]}]}`,
			hasSecond: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := reg.NewSession("tnt_dup_zero_leak")
			defer sess.Clear()
			got, chg := MaskRequestBodyWithConfig(tc.proto, []byte(tc.body), sess, DefaultConfig())
			if !chg {
				t.Fatalf("expected canonical rewrite for shadowed duplicate key, got changed=false: %s", got)
			}
			if !json.Valid(got) {
				t.Fatalf("invalid JSON output: %s", got)
			}
			if bytes.Contains(got, []byte(shadowed)) {
				t.Fatalf("shadowed plaintext PII %q leaked in serialized output: %s", shadowed, got)
			}
			if tc.hasSecond && bytes.Contains(got, []byte(sibling)) {
				t.Fatalf("sibling plaintext PII %q leaked in serialized output: %s", sibling, got)
			}
		})
	}

	for _, tc := range deepCases {
		t.Run(tc.name, func(t *testing.T) {
			sess := reg.NewSession("tnt_deep_dup_zero_leak")
			defer sess.Clear()
			got, chg := MaskRequestBodyWithConfig(tc.proto, []byte(tc.body), sess, DefaultConfig())
			if !chg {
				t.Fatalf("expected canonical rewrite at depth > maxRawMaskDepth, got changed=false")
			}
			if !json.Valid(got) {
				t.Fatalf("invalid JSON output: %s", got)
			}
			if bytes.Contains(got, []byte(deepSecret)) {
				t.Fatalf("deep shadowed plaintext PII %q leaked in serialized output: %s", deepSecret, got)
			}
			if tc.hasSecond && bytes.Contains(got, []byte(sibling)) {
				t.Fatalf("sibling plaintext PII %q leaked in serialized output: %s", sibling, got)
			}
		})
	}
}

func TestSSERestoreFlushDoesNotCorruptTerminalRewrite(t *testing.T) {
	reg := NewRegistry(16)
	sess := reg.NewSession("tnt_sse_flush_alias")
	defer sess.Clear()
	tok, _ := MaskText("alice@corp.example", sess)

	t.Run("gemini_cand0_held_underscore_cand1_terminal_placeholder", func(t *testing.T) {
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Gemini, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)

		stream := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"cand0_\"}]},\"index\":0}]}\n\n" +
			"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"cand1 " + tok + "\"}]},\"finishReason\":\"STOP\",\"index\":1}]}\n\n"
		if _, err := rw.Write([]byte(stream)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := rw.Finish(); err != nil {
			t.Fatalf("Finish: %v", err)
		}

		var texts []string
		var indices []int
		if err := wire.ReadSSE(bytes.NewReader(rec.Body.Bytes()), func(_, data string) error {
			var m struct {
				Candidates []struct {
					Index   int `json:"index"`
					Content struct {
						Parts []struct {
							Text string `json:"text"`
						} `json:"parts"`
					} `json:"content"`
					FinishReason string `json:"finishReason"`
				} `json:"candidates"`
			}
			if err := json.Unmarshal([]byte(data), &m); err != nil {
				t.Fatalf("corrupted JSON in SSE: %v (%s)", err, data)
			}
			if len(m.Candidates) != 1 || len(m.Candidates[0].Content.Parts) != 1 {
				t.Fatalf("unexpected candidate shape: %s", data)
			}
			indices = append(indices, m.Candidates[0].Index)
			texts = append(texts, m.Candidates[0].Content.Parts[0].Text)
			return nil
		}); err != nil {
			t.Fatalf("ReadSSE: %v", err)
		}
		wantIndices := []int{0, 0, 1}
		wantTexts := []string{"cand0", "_", "cand1 alice@corp.example"}
		if !reflect.DeepEqual(indices, wantIndices) || !reflect.DeepEqual(texts, wantTexts) {
			t.Fatalf("got indices=%v texts=%q, want indices=%v texts=%q\nraw=%s", indices, texts, wantIndices, wantTexts, rec.Body.String())
		}
	})

	t.Run("chat_choice0_held_tool_args_and_terminal_content_placeholder", func(t *testing.T) {
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Chat, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)

		stream := "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"arg_\"}}]},\"finish_reason\":null}]}\n\n" +
			"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done " + tok + "\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"
		if _, err := rw.Write([]byte(stream)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := rw.Finish(); err != nil {
			t.Fatalf("Finish: %v", err)
		}

		var gotArgs strings.Builder
		var gotContent strings.Builder
		var gotOrder []string
		if err := wire.ReadSSE(bytes.NewReader(rec.Body.Bytes()), func(_, data string) error {
			if data == "[DONE]" {
				gotOrder = append(gotOrder, "done")
				return nil
			}
			var m struct {
				Choices []struct {
					FinishReason *string `json:"finish_reason"`
					Delta        struct {
						Content   string `json:"content"`
						ToolCalls []struct {
							Function struct {
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if err := json.Unmarshal([]byte(data), &m); err != nil {
				t.Fatalf("corrupted JSON in chat SSE: %v (%s)", err, data)
			}
			c := m.Choices[0]
			if len(c.Delta.ToolCalls) > 0 {
				gotArgs.WriteString(c.Delta.ToolCalls[0].Function.Arguments)
				gotOrder = append(gotOrder, "args:"+c.Delta.ToolCalls[0].Function.Arguments)
			}
			if c.Delta.Content != "" {
				gotContent.WriteString(c.Delta.Content)
				gotOrder = append(gotOrder, "content:"+c.Delta.Content)
			}
			return nil
		}); err != nil {
			t.Fatalf("ReadSSE: %v", err)
		}
		if gotArgs.String() != "arg_" || gotContent.String() != "done alice@corp.example" {
			t.Fatalf("args=%q content=%q order=%v\nraw=%s", gotArgs.String(), gotContent.String(), gotOrder, rec.Body.String())
		}
		wantOrder := []string{"args:arg", "args:_", "content:done alice@corp.example", "done"}
		if !reflect.DeepEqual(gotOrder, wantOrder) {
			t.Fatalf("event order = %v, want %v", gotOrder, wantOrder)
		}
	})
}

func TestSSERestoreUnchangedLargeEscapedDeltaReleasesBuffers(t *testing.T) {
	reg := NewRegistry(16)
	sess := reg.NewSession("tnt_sse_buf_cap")
	defer sess.Clear()
	_, _ = MaskText("alice@corp.example", sess)

	rec := httptest.NewRecorder()
	rw := NewResponseWriter(rec, wire.Anthropic, sess)
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.WriteHeader(http.StatusOK)

	holdChunk := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"init_\"}}\n\n"
	largeUnchanged := strings.Repeat(`line\n`, (maxRetainedSSEBuf/4)+1024)
	largeChunk := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + largeUnchanged + "\"}}\n\n"
	smallChunk := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n"

	for _, ch := range []string{holdChunk, largeChunk, smallChunk} {
		if _, err := rw.Write([]byte(ch)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		for name, buf := range map[string][]byte{
			"sseDeltaBuf":    rw.sseDeltaBuf,
			"sseWorkBuf":     rw.sseWorkBuf,
			"ssePushOutBuf":  rw.ssePushOutBuf,
			"sseRewriteBuf":  rw.sseRewriteBuf,
			"sseFlushBuf":    rw.sseFlushBuf,
			"sseFlushOutBuf": rw.sseFlushOutBuf,
			"sseOutBuf":      rw.sseOutBuf,
		} {
			if cap(buf) > maxRetainedSSEBuf {
				t.Fatalf("%s retained cap=%d > maxRetainedSSEBuf=%d", name, cap(buf), maxRetainedSSEBuf)
			}
		}
	}
	if err := rw.Finish(); err != nil {
		t.Fatalf("Finish: %v", err)
	}
}

func TestSSERestoreRecycledHeldStreamZeroesAllBuffers(t *testing.T) {
	reg := NewRegistry(16)
	sess := reg.NewSession("tnt_sse_recycle_zero")
	defer sess.Clear()
	_, _ = MaskText("alice@corp.example", sess)

	assertAllZero := func(t *testing.T, label string, b []byte) {
		t.Helper()
		full := b[:cap(b)]
		for i, v := range full {
			if v != 0 {
				t.Fatalf("%s[%d] = 0x%02x, want 0 (non-zero residual byte in backing array)", label, i, v)
			}
		}
	}

	t.Run("raw_template_recycled_into_spareStream", func(t *testing.T) {
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Anthropic, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)

		chunks := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"sentinel\":\"RAW_SENTINEL_PREFIX\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi_\"},\"tail\":\"RAW_SENTINEL_SUFFIX\"}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"done\"}}\n\n"
		if _, err := rw.Write([]byte(chunks)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if rw.spareStream == nil {
			t.Fatalf("expected recycled spareStream to be populated")
		}
		if cap(rw.spareStream.rawPrefix) == 0 || cap(rw.spareStream.rawSuffix) == 0 || cap(rw.spareStream.eventHdr) == 0 {
			t.Fatalf("expected non-zero backing capacities on recycled raw heldStream")
		}
		assertAllZero(t, "spareStream.rep.hold", rw.spareStream.rep.hold)
		assertAllZero(t, "spareStream.template", rw.spareStream.template)
		assertAllZero(t, "spareStream.rawPrefix", rw.spareStream.rawPrefix)
		assertAllZero(t, "spareStream.rawSuffix", rw.spareStream.rawSuffix)
		assertAllZero(t, "spareStream.eventHdr", rw.spareStream.eventHdr)
	})

	t.Run("slow_template_recycled_and_discarded_streams_zeroed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Chat, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)

		c1 := "event: custom_chat_evt_1\ndata: {\"id\":\"SLOW_SENTINEL_1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"a_\"},\"finish_reason\":null}]}\n\n"
		c2 := "event: custom_chat_evt_2\ndata: {\"id\":\"SLOW_SENTINEL_2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":1,\"delta\":{\"role\":\"assistant\",\"content\":\"b_\"},\"finish_reason\":null}]}\n\n"
		if _, err := rw.Write([]byte(c1 + c2)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		hs0 := rw.streams[streamKey{kind: streamText, idx: 0}]
		hs1 := rw.streams[streamKey{kind: streamText, idx: 1}]
		if hs0 == nil || hs1 == nil {
			t.Fatalf("expected both slow-template streams active")
		}
		if cap(hs0.template) == 0 || cap(hs0.eventHdr) == 0 || cap(hs1.template) == 0 || cap(hs1.eventHdr) == 0 {
			t.Fatalf("expected non-zero template and eventHdr capacities")
		}
		if err := rw.Finish(); err != nil {
			t.Fatalf("Finish: %v", err)
		}
		for label, hs := range map[string]*heldStream{"hs0_recycled": hs0, "hs1_discarded": hs1} {
			assertAllZero(t, label+".rep.hold", hs.rep.hold)
			assertAllZero(t, label+".template", hs.template)
			assertAllZero(t, label+".rawPrefix", hs.rawPrefix)
			assertAllZero(t, label+".rawSuffix", hs.rawSuffix)
			assertAllZero(t, label+".eventHdr", hs.eventHdr)
		}
	})
}
