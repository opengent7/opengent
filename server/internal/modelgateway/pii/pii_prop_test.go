package pii

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

const (
	lowerAlpha   = "abcdefghijklmnopqrstuvwxyz"
	upperAlpha   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	digitsChars  = "0123456789"
	upperAlphaNu = upperAlpha + digitsChars
)

func genLower(g *proptest.Gen, minLen, maxLen int) string {
	n := g.Int(minLen, maxLen)
	var b strings.Builder
	b.Grow(n)
	for range n {
		b.WriteByte(lowerAlpha[g.Int(0, len(lowerAlpha)-1)])
	}
	return b.String()
}

func genDigits(g *proptest.Gen, n int) string {
	var b strings.Builder
	b.Grow(n)
	for range n {
		b.WriteByte(digitsChars[g.Int(0, 9)])
	}
	return b.String()
}

func genEmail(g *proptest.Gen) string {
	local := genLower(g, 3, 8) + "." + genLower(g, 2, 6)
	domain := genLower(g, 3, 8)
	tld := proptest.OneOf(g, "com", "org", "io", "net", "example")
	return local + "@" + domain + "." + tld
}

func genCNPhone(g *proptest.Gen) string {
	second := digitsChars[g.Int(3, 9)]
	return "1" + string(second) + genDigits(g, 9)
}

func genSSN(g *proptest.Gen) string {
	area := g.Int(1, 898)
	if area >= 666 {
		area++
	}
	group := g.Int(1, 99)
	serial := g.Int(1, 9999)
	return fmt.Sprintf("%03d-%02d-%04d", area, group, serial)
}

func genCNID(g *proptest.Gen) string {
	area := fmt.Sprintf("%d%s", g.Int(1, 6), genDigits(g, 5))
	year := g.Int(1950, 2025)
	month := g.Int(1, 12)
	day := g.Int(1, 28)
	seq := genDigits(g, 3)
	base := fmt.Sprintf("%s%04d%02d%02d%s", area, year, month, day, seq)
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	check := [11]byte{'1', '0', 'X', '9', '8', '7', '6', '5', '4', '3', '2'}
	sum := 0
	for i := range 17 {
		sum += int(base[i]-'0') * weights[i]
	}
	last := check[sum%11]
	if last == 'X' && g.Bool() {
		last = 'x'
	}
	return base + string(last)
}

func genCreditCard(g *proptest.Gen) string {
	// Valid major IIN prefixes: Visa (4), MC (5, 2), Amex (3), Discover (6).
	first := proptest.OneOf(g, 2, 3, 4, 5, 6)
	totalLen := proptest.OneOf(g, 13, 15, 16, 19)
	digits := make([]int, totalLen)
	digits[0] = first
	allSame := true
	for i := 1; i < totalLen-1; i++ {
		d := g.Int(0, 9)
		digits[i] = d
		if d != first {
			allSame = false
		}
	}
	if allSame {
		digits[1] = (first + 1) % 10
	}
	// Compute Luhn check digit at digits[totalLen-1].
	sum := 0
	alt := true
	for i := totalLen - 2; i >= 0; i-- {
		d := digits[i]
		if alt {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		alt = !alt
	}
	digits[totalLen-1] = (10 - (sum % 10)) % 10

	sep := proptest.OneOf(g, "", "-", " ")
	var b strings.Builder
	for i, d := range digits {
		if sep != "" && i > 0 && i%4 == 0 {
			b.WriteString(sep)
		}
		b.WriteByte(digitsChars[d])
	}
	return b.String()
}

func genSecret(g *proptest.Gen) string {
	switch g.Int(0, 3) {
	case 0:
		return "sk-" + g.AlphaNum(22, 30)
	case 1:
		var b strings.Builder
		b.WriteString("AKIA")
		for range 16 {
			b.WriteByte(upperAlphaNu[g.Int(0, len(upperAlphaNu)-1)])
		}
		return b.String()
	case 2:
		return "ghp_" + g.AlphaNum(36, 36)
	default:
		return "glpat-" + g.AlphaNum(22, 28)
	}
}

func genSecretInsideEmail(g *proptest.Gen) (email, innerSecret string) {
	if g.Bool() {
		innerSecret = "sk-" + g.AlphaNum(22, 26)
	} else {
		var b strings.Builder
		b.WriteString("AKIA")
		for range 16 {
			b.WriteByte(upperAlphaNu[g.Int(0, len(upperAlphaNu)-1)])
		}
		innerSecret = b.String()
	}
	email = genLower(g, 2, 5) + "+" + innerSecret + "@" + genLower(g, 3, 7) + ".com"
	return email, innerSecret
}

type piiBundle struct {
	email            string
	phone            string
	ssn              string
	cnID             string
	card             string
	cardWithWord     string
	secret           string
	secretEmail      string
	innerSecret      string
	escapedEmail     string // decoded form (alice@corp.example)
	escapedEmailJSON string // raw JSON escaped form (alice\u0040corp.example)
}

func genPIIBundle(g *proptest.Gen) piiBundle {
	card := genCreditCard(g)
	wordSuffix := proptest.OneOf(g, " is mine", " expires soon", " 123", "-verified", " 卡号")
	secEmail, innerSec := genSecretInsideEmail(g)
	escEmail := genEmail(g)
	escEmailJSON := strings.Replace(escEmail, "@", `\u0040`, 1)
	return piiBundle{
		email:            genEmail(g),
		phone:            genCNPhone(g),
		ssn:              genSSN(g),
		cnID:             genCNID(g),
		card:             card,
		cardWithWord:     "Card " + card + wordSuffix,
		secret:           genSecret(g),
		secretEmail:      secEmail,
		innerSecret:      innerSec,
		escapedEmail:     escEmail,
		escapedEmailJSON: escEmailJSON,
	}
}

func (b piiBundle) rawMarkers() []string {
	return []string{
		b.email,
		b.phone,
		b.ssn,
		b.cnID,
		b.card,
		b.secret,
		b.secretEmail,
		b.innerSecret,
		b.escapedEmail,
		b.escapedEmailJSON,
	}
}

func jsonString(s string) string {
	return string(wire.AppendJSONString(nil, s))
}

func TestPropMaskRequestBodyThreeProtocolsZeroLeakAndDeterminism(t *testing.T) {
	reg := NewRegistry(16)
	protocols := wire.Protocols()

	proptest.Check(t, 180, func(t *testing.T, g *proptest.Gen) {
		proto := proptest.OneOf(g, protocols...)
		b := genPIIBundle(g)

		var reqBytes []byte
		switch proto {
		case wire.Anthropic:
			// Embed PII across system, text blocks (including conflicting type aliases),
			// document.source.data, document.source.content, tool_use.input, tool_result,
			// and a \u0040-escaped email.
			conflictBlock := `{"type":"text","text":` + jsonString("Email "+b.email+" and "+b.cardWithWord) + `}`
			if g.Bool() {
				conflictBlock = `{"type":"text","TYPE":"thinking","Type":"redacted_thinking","text":` + jsonString("Email "+b.email+" and "+b.cardWithWord) + `}`
			}
			reqStr := `{"model":"claude-5","system":[{"type":"text","text":` + jsonString("Sys "+b.secretEmail) + `}],` +
				`"messages":[` +
				`{"role":"assistant","content":[` +
				`{"type":"tool_use","id":"tu1","name":"lookup","input":{"phone":` + jsonString(b.phone) + `,"nested":[` + jsonString("Secret "+b.secret) + `]}}` +
				`]},` +
				`{"role":"user","content":[` +
				conflictBlock + `,` +
				`{"type":"document","source":{"type":"text","media_type":"text/plain","data":` + jsonString("Doc SSN "+b.ssn+" ID "+b.cnID) + `}},` +
				`{"type":"tool_result","tool_use_id":"tu1","content":[{"type":"text","text":"Escaped ` + b.escapedEmailJSON + ` done"}]}` +
				`]}]}`
			reqBytes = []byte(reqStr)

		case wire.Chat:
			// Embed PII across string content, array text blocks (including conflicting type aliases),
			// tool_calls.function.arguments, and a \u0040-escaped email.
			conflictBlock := `{"type":"text","text":` + jsonString("Phone "+b.phone+" "+b.cardWithWord) + `}`
			if g.Bool() {
				conflictBlock = `{"type":"text","TYPE":"reasoning","text":` + jsonString("Phone "+b.phone+" "+b.cardWithWord) + `}`
			}
			argsJSON := `{"email":` + jsonString(b.email) + `,"secret":` + jsonString(b.secret) + `,"sec_email":` + jsonString(b.secretEmail) + `}`
			reqStr := `{"model":"gpt-4o","messages":[` +
				`{"role":"user","content":"Reach ` + b.escapedEmailJSON + ` or SSN ` + b.ssn + `"},` +
				`{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"send","arguments":` + jsonString(argsJSON) + `}}]},` +
				`{"role":"user","content":[` + conflictBlock + `,{"type":"text","text":` + jsonString("ID "+b.cnID) + `}]}` +
				`]}`
			reqBytes = []byte(reqStr)

		case wire.Responses:
			// Embed PII across instructions, message text, function_call.arguments,
			// tool_search_call.arguments (object), tool_search_output.output,
			// function_call_output arrays, custom_tool_call.input, and \u0040-escaped email.
			fcBlock := `{"type":"function_call","call_id":"fc1","name":"lookup","arguments":` + jsonString(`{"secret":"`+b.secret+`"}`) + `}`
			if g.Bool() {
				fcBlock = `{"type":"function_call","TYPE":"reasoning","call_id":"fc1","name":"lookup","arguments":` + jsonString(`{"secret":"`+b.secret+`"}`) + `}`
			}
			var customInput string
			if g.Bool() {
				customInput = jsonString("patch " + b.cardWithWord + " " + b.secretEmail)
			} else {
				customInput = `{"patch":` + jsonString(b.cardWithWord) + `,"owner":` + jsonString(b.secretEmail) + `}`
			}
			reqStr := `{"model":"gpt-5","instructions":"Owner ` + b.escapedEmailJSON + `",` +
				`"input":[` +
				`{"type":"message","role":"user","content":[{"type":"input_text","text":` + jsonString("Hi "+b.email) + `}]},` +
				fcBlock + `,` +
				`{"type":"function_call_output","call_id":"fc1","output":[{"type":"input_text","text":` + jsonString("Phone "+b.phone) + `},{"type":"input_text","text":` + jsonString("SSN "+b.ssn) + `}]},` +
				`{"type":"tool_search_call","call_id":"ts1","arguments":{"query":` + jsonString("ID "+b.cnID) + `}},` +
				`{"type":"tool_search_output","call_id":"ts1","output":[{"type":"input_text","text":` + jsonString("Found "+b.email) + `}]},` +
				`{"type":"custom_tool_call","call_id":"ct1","name":"apply_patch","input":` + customInput + `}` +
				`]}`
			reqBytes = []byte(reqStr)

		case wire.Gemini:
			reqStr := `{"systemInstruction":{"parts":[{"text":"Sys ` + b.escapedEmailJSON + `"}]},` +
				`"contents":[` +
				`{"role":"user","parts":[{"text":` + jsonString("Hi "+b.email+" "+b.phone+" "+b.cardWithWord) + `}]},` +
				`{"role":"model","parts":[{"functionCall":{"id":"fc1","name":"lookup","args":{"secret":` + jsonString(b.secret) + `,"ssn":` + jsonString(b.ssn) + `}}}]},` +
				`{"role":"user","parts":[{"functionResponse":{"id":"fc1","name":"lookup","response":{"output":` + jsonString("ID "+b.cnID+" "+b.secretEmail) + `}}}]}` +
				`]}`
			reqBytes = []byte(reqStr)
		}

		if !json.Valid(reqBytes) {
			t.Fatalf("generated invalid %s request JSON: %s", proto, reqBytes)
		}

		// Run multiple times with fresh sessions for the same tenant to verify 100% determinism
		// (zero Go map-iteration nondeterminism).
		var firstOut []byte
		for run := range 5 {
			sess := reg.NewSession("tnt_prop_zero_leak")
			masked, changed := MaskRequestBody(proto, reqBytes, sess)
			if !changed {
				sess.Clear()
				t.Fatalf("proto=%s run=%d: expected MaskRequestBody changed=true\nin=%s", proto, run, reqBytes)
			}
			if !json.Valid(masked) {
				sess.Clear()
				t.Fatalf("proto=%s run=%d: MaskRequestBody produced invalid JSON:\nout=%s", proto, run, masked)
			}

			// Zero raw PII markers may remain in output JSON.
			maskedStr := string(masked)
			for _, marker := range b.rawMarkers() {
				if strings.Contains(maskedStr, marker) {
					sess.Clear()
					t.Fatalf("proto=%s run=%d: raw PII marker %q leaked in output:\nout=%s", proto, run, marker, maskedStr)
				}
			}
			// Session map must never store nested session-issued placeholders.
			for tok, orig := range sess.orig {
				for otherTok := range sess.orig {
					if strings.Contains(orig, otherTok) {
						sess.Clear()
						t.Fatalf("proto=%s run=%d: nested placeholder stored: %q -> %q (contains %q)", proto, run, tok, orig, otherTok)
					}
				}
			}

			if run == 0 {
				firstOut = bytes.Clone(masked)
				// Restoring masked JSON must recover every original decoded PII marker.
				restored := string(restoreJSONBody(masked, sess))
				for _, want := range []string{b.email, b.phone, b.ssn, b.cnID, b.card, b.secret, b.secretEmail, b.escapedEmail} {
					if !strings.Contains(restored, want) {
						sess.Clear()
						t.Fatalf("proto=%s: restoreJSONBody lost %q:\nrestored=%s", proto, want, restored)
					}
				}
			} else if !bytes.Equal(masked, firstOut) {
				sess.Clear()
				t.Fatalf("proto=%s run=%d: nondeterministic MaskRequestBody output:\n  run0: %s\n  run%d: %s",
					proto, run, firstOut, run, masked)
			}
			sess.Clear()
		}
	})
}

func TestPropMaskRestoreBijectionRandomized(t *testing.T) {
	reg := NewRegistry(16)
	fakeTokens := []string{
		"__OG_PII_",
		"__OG_PII_x",
		"__OG_PII_EMAIL_000000000000__",
		"__OG_PII_SECRET_deadbeefcafe__",
		"__OG_PII_CARD_112233445566__",
		"__OG_PII_CN_ID_abcdef012345__",
		"__OG_PII_SSN_998877665544__",
		"__OG_PII_CN_PHONE_554433221100__",
		"__OG_PII_FAKE_000000000000__@example.com",
		"__OG_PII_" + strings.Repeat("A", 42) + "__",
	}

	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		var sb strings.Builder
		parts := g.Int(1, 14)
		for range parts {
			switch g.Int(0, 9) {
			case 0:
				sb.WriteString(genEmail(g))
			case 1:
				sb.WriteString(genSecret(g))
			case 2:
				sb.WriteString(genCNID(g))
			case 3:
				sb.WriteString(genSSN(g))
			case 4:
				sb.WriteString(genCreditCard(g))
			case 5:
				sb.WriteString(genCNPhone(g))
			case 6:
				secEmail, _ := genSecretInsideEmail(g)
				sb.WriteString(secEmail)
			case 7:
				sb.WriteString(proptest.OneOf(g, fakeTokens...))
			case 8:
				sb.WriteString(g.UTF8(1, 12))
			default:
				sb.WriteString(proptest.OneOf(g, " ", ", ", "\n", "\t", " is mine ", "-", "/", ":", " 中文 ", " 🚀 "))
			}
		}
		orig := sb.String()

		sess := reg.NewSession("tnt_prop_bij")
		defer sess.Clear()

		masked, _ := MaskText(orig, sess)

		// 1. Direct RestoreText bijection: RestoreText(MaskText(s)) == s.
		restored := RestoreText(masked, sess)
		if restored != orig {
			t.Fatalf("bijection violated:\n  orig:     %q\n  masked:   %q\n  restored: %q", orig, masked, restored)
		}

		// 2. Streaming replacer chunk-split bijection: chunking masked text arbitrarily restores identically to s.
		chunks := g.ChunkSplit([]byte(masked), 1, 16)
		rep := streamReplacer{sess: sess}
		var streamOut strings.Builder
		for _, ch := range chunks {
			streamOut.WriteString(rep.push(string(ch)))
		}
		streamOut.WriteString(rep.flush())
		if streamOut.String() != orig {
			t.Fatalf("streamReplacer bijection violated:\n  orig:   %q\n  masked: %q\n  stream: %q", orig, masked, streamOut.String())
		}

		// 3. No nested session-issued placeholders in session map.
		for tok, val := range sess.orig {
			for otherTok := range sess.orig {
				if strings.Contains(val, otherTok) {
					t.Fatalf("nested placeholder stored in session: %q -> %q (contains %q)", tok, val, otherTok)
				}
			}
		}
	})
}
