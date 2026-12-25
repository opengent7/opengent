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
