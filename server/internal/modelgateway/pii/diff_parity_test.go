package pii

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func naiveMaskTextWithConfig(s string, sess *Session, cfg Config) (string, int) {
	if sess == nil || s == "" {
		return s, 0
	}
	cc := &compiledConfig{
		cfg: cfg,
		needBuiltinScan: cfg.Emails || cfg.Phones || cfg.IPs ||
			cfg.Secrets || cfg.CreditCards || cfg.NationalIDs,
	}
	for _, a := range cfg.AllowlistTerms {
		if a != "" {
			cc.hasAllowlist = true
			if cc.allowSet == nil {
				cc.allowSet = make(map[string]struct{}, len(cfg.AllowlistTerms))
			}
			cc.allowSet[caseFoldKey(a)] = struct{}{}
		}
	}
	var allowCC *compiledConfig
	if cc.hasAllowlist {
		allowCC = cc
	}
	totalReplaced := 0
	if cc.needBuiltinScan {
		hints, bounds := scanTextPIICandidates(s)
		if hints != 0 {
			mutated := false
			if cfg.Emails && hints&hintEmail != 0 {
				lo, hi := spanOrFull(bounds.email, s, mutated)
				if ns, n := replaceEmails(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					totalReplaced += n
				}
			}
			if cfg.Secrets && hints&hintSecret != 0 {
				lo, hi := spanOrFull(bounds.secret, s, mutated)
				if ns, n := replaceSecrets(s, hints, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					totalReplaced += n
				}
			}
			if cfg.NationalIDs && hints&hintCNID != 0 {
				lo, hi := spanOrFull(bounds.cnid, s, mutated)
				if ns, n := replaceCNIDs(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					totalReplaced += n
				}
			}
			if cfg.NationalIDs && hints&hintSSN != 0 {
				lo, hi := spanOrFull(bounds.ssn, s, mutated)
				if ns, n := replaceSSNs(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					totalReplaced += n
				}
			}
			if cfg.CreditCards && hints&hintCard != 0 {
				lo, hi := spanOrFull(bounds.card, s, mutated)
				if ns, n := replaceCards(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					totalReplaced += n
				}
			}
			if cfg.Phones && hints&hintPhone != 0 {
				lo, hi := spanOrFull(bounds.phone, s, mutated)
				if ns, n := replaceCNPhones(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					totalReplaced += n
				}
			}
			if cfg.IPs && hints&hintIP != 0 {
				lo, hi := spanOrFull(bounds.ip, s, mutated)
				if ns, n := replaceIPv4s(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					totalReplaced += n
				}
			}
		}
	}
	terms := refCompileCustomTerms(cfg)
	if len(terms) > 0 {
		ns, n := replaceLiteralTermsSequential(s, terms, sess)
		s = ns
		totalReplaced += n
	}
	return s, totalReplaced
}

func naiveMaskRequestBodyNoPrefilter(proto wire.Protocol, body []byte, sess *Session, cfg Config) ([]byte, bool) {
	if sess == nil || len(body) == 0 {
		return body, false
	}
	cc := compileConfigUncached(cfg)
	cc.rawAC = nil
	cc.jsonAC = nil
	if !cc.anyRuleEnabled {
		return body, false
	}
	prevCfg := sess.cfg
	prevCompiled := sess.compiled
	sess.cfg = nil
	sess.compiled = cc
	defer func() {
		sess.cfg = prevCfg
		sess.compiled = prevCompiled
	}()
	return maskRequestBody(proto, body, sess, false)
}

func runSlowSSEWriter(proto wire.Protocol, sess *Session, raw []byte, splitMode int, rng *rand.Rand) ([]byte, error) {
	rec := httptest.NewRecorder()
	rw := NewResponseWriter(rec, proto, sess)
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.WriteHeader(http.StatusOK)

	processLineSlow := func(line []byte) error {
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
		rewritten, handled, scope, err := rw.rewriteSSEData(payload)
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
		out := slices.Concat(sseDataOutPrefix, rewritten, sseLF)
		_, err = rw.writeDownstream(out)
		return err
	}

	var pending []byte
	feed := func(chunk []byte) error {
		pending = append(pending, chunk...)
		for len(pending) > 0 {
			nl := indexCRLF(pending)
			if nl < 0 {
				break
			}
			if pending[nl] == '\r' && nl+1 == len(pending) {
				break
			}
			end := nl + 1
			if pending[nl] == '\r' && pending[end] == '\n' {
				end++
			}
			line := append([]byte(nil), pending[:end]...)
			pending = pending[end:]
			if err := processLineSlow(line); err != nil {
				return err
			}
		}
		return nil
	}

	for off := 0; off < len(raw); {
		step := len(raw) - off
		switch splitMode {
		case 1, 2, 3:
			step = min(splitMode, step)
		case 4:
			step = min(1+rng.IntN(48), step)
		}
		if err := feed(raw[off : off+step]); err != nil {
			return nil, err
		}
		off += step
	}
	if len(pending) > 0 {
		if err := processLineSlow(pending); err != nil {
			return nil, err
		}
	}
	if err := rw.flushHeldDeltas(flushScope{all: true}); err != nil {
		return nil, err
	}
	if err := rw.writePendingEvent(); err != nil {
		return nil, err
	}
	rw.Flush()
	return rec.Body.Bytes(), nil
}

func runFastSSEWriter(proto wire.Protocol, sess *Session, raw []byte, splitMode int, rng *rand.Rand) ([]byte, error) {
	rec := httptest.NewRecorder()
	rw := NewResponseWriter(rec, proto, sess)
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.WriteHeader(http.StatusOK)
	for off := 0; off < len(raw); {
		step := len(raw) - off
		switch splitMode {
		case 1, 2, 3:
			step = min(splitMode, step)
		case 4:
			step = min(1+rng.IntN(48), step)
		}
		if _, err := rw.Write(raw[off : off+step]); err != nil {
			return nil, err
		}
		off += step
	}
	if err := rw.Finish(); err != nil {
		return nil, err
	}
	return rec.Body.Bytes(), nil
}

func TestPIIFastPathDifferentialParity(t *testing.T) {
	t.Run("AhoCorasick_CustomTerm_Mask", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(20261230, 10001)) //nolint:gosec // deterministic PRNG for differential parity test
		reg := NewRegistry(16)

		termPool := []string{
			"Acme", "Acme Corp", "Acme Corp Vault", "Corp", "Vault",
			"Apollo", "Project Apollo", "Super Project Apollo",
			"a", "aa", "aaa", "ab", "ba", "bc", "cd", "abc", "bcd", "bcde", "aba",
			"CUSTOM", "EMAIL", "_", "__", "____", "__OG", "__bar", "foo__OG",
			"Key", "Key", "KEY", "secret", "ſecret", "SECRET", "Σigma", "σigma", "ςigma",
			"机密", "机密项目", "内部代号", "🔐Vault", "🔐",
			`Say "Hi"`, `C:\Vault\Key`, "api/secret/v1", "Line1\nLine2", "Tab\tSep", "Ctrl\x01Tag",
			"bad\xffterm", "inv\xfe\x80x",
			"  Apollo  ", "\tAcme\n", "", "   ",
		}
		allowPool := []string{
			"acme", "ACME CORP", "key", "Key", "secret", "ſecret", "ςigma", "Σigma",
			"alice@corp.example", "10.20.30.40", "127.0.0.1", "机密", "bad\xfeterm", "",
		}
		builtinPool := []string{
			"alice@corp.example", "bob+dev@sub.example.io", "13812345678",
			"123-45-6789", "4532-0151-1283-0366", "10.20.30.40", "127.0.0.1",
			"sk-1234567890abcdefghij1234", "AKIA1234567890ABCDEF", "11010519491231002X",
		}
		noisePool := []string{
			" ", ", ", "\n", "-", "/", ":", "func main() {}", "def __init__(self):",
			"__OG_PII_", "__OG_PII_FAKE_000000000000__", "plain text ", "中文内容 ",
			"\xff", "\xfe", "foo", "bar", "x", "y",
		}

		for iter := range 450 {
			nTerms := 1 + rng.IntN(24)
			terms := make([]string, nTerms)
			for i := range nTerms {
				terms[i] = termPool[rng.IntN(len(termPool))]
			}
			nAllow := rng.IntN(6)
			allow := make([]string, nAllow)
			for i := range nAllow {
				allow[i] = allowPool[rng.IntN(len(allowPool))]
			}
			cfg := Config{
				Emails:         rng.IntN(2) == 1,
				Phones:         rng.IntN(2) == 1,
				IPs:            rng.IntN(2) == 1,
				Secrets:        rng.IntN(2) == 1,
				CreditCards:    rng.IntN(2) == 1,
				NationalIDs:    rng.IntN(2) == 1,
				CustomTerms:    terms,
				AllowlistTerms: allow,
			}

			var sb strings.Builder
			nParts := 2 + rng.IntN(28)
			if iter%45 == 0 {
				sb.WriteString(strings.Repeat("a", 300))
			}
			for range nParts {
				switch rng.IntN(5) {
				case 0, 1:
					sb.WriteString(terms[rng.IntN(len(terms))])
				case 2:
					sb.WriteString(builtinPool[rng.IntN(len(builtinPool))])
				case 3:
					sb.WriteString(termPool[rng.IntN(len(termPool))])
				default:
					sb.WriteString(noisePool[rng.IntN(len(noisePool))])
				}
			}
			text := sb.String()

			sFast := reg.NewSession("tnt_diff_ac")
			sRef := reg.NewSession("tnt_diff_ac")

			prefill := 0
			if iter%30 == 1 {
				prefill = maxSessionEntries - 2 + rng.IntN(3)
				for k := range prefill {
					v := fmt.Sprintf("pre%04d@corp.example", k)
					sFast.placeholder("EMAIL", v)
					sRef.placeholder("EMAIL", v)
				}
			}
			if iter%5 == 0 {
				tok1, _ := MaskText("preseed@corp.example", sFast)
				tok2, _ := MaskText("preseed@corp.example", sRef)
				if tok1 != tok2 {
					t.Fatalf("iter %d: non-deterministic preseed token", iter)
				}
				text = "foo" + tok1 + "bar " + text + " " + tok1 + "____"
			}

			cc := getCompiledConfig(cfg)
			got, gotCount, _ := maskTextDetailedCompiled(text, sFast, cc, false)
			want, wantCount := naiveMaskTextWithConfig(text, sRef, cfg)

			if got != want || gotCount != wantCount {
				sFast.Clear()
				sRef.Clear()
				t.Fatalf("iter %d (prefill=%d): MaskText parity mismatch:\n cfg=%+v\n in=%q\n got=(%q, %d)\n want=(%q, %d)",
					iter, prefill, cfg, text, got, gotCount, want, wantCount)
			}
			gotAudits := sFast.AuditRecords()
			wantAudits := sRef.AuditRecords()
			if !reflect.DeepEqual(gotAudits, wantAudits) {
				sFast.Clear()
				sRef.Clear()
				t.Fatalf("iter %d: AuditRecords parity mismatch:\n got=%+v\n want=%+v", iter, gotAudits, wantAudits)
			}
			if len(sFast.orig) < maxSessionEntries && prefill == 0 {
				wantRestored := text
				if iter%5 == 0 {
					wantRestored = RestoreText(text, sFast)
				}
				if restored := RestoreText(got, sFast); restored != wantRestored {
					sFast.Clear()
					sRef.Clear()
					t.Fatalf("iter %d: bijection broken:\n orig=%q\n masked=%q\n restored=%q\n want=%q", iter, text, got, restored, wantRestored)
				}
			}

			sFast.Clear()
			sRef.Clear()
		}

		protocols := wire.Protocols()
		jsonTermPool := []string{
			"Acme", "Acme Corp", "Project Apollo", "Apollo", "X",
			"机密项目", "机密", "🔐Vault", `Say "Hi"`, `C:\Vault\Key`,
			"api/secret", "Line1\nLine2", "Tab\tSep", "Ctrl\x01Byte",
			"CUSTOM", "EMAIL", "____", "bcdef", "abc",
		}
		for iter := range 150 {
			proto := protocols[iter%len(protocols)]
			nTerms := 1 + rng.IntN(12)
			terms := make([]string, nTerms)
			for i := range nTerms {
				terms[i] = jsonTermPool[rng.IntN(len(jsonTermPool))]
			}
			cfg := Config{
				Emails:         rng.IntN(2) == 1,
				Phones:         rng.IntN(2) == 1,
				IPs:            rng.IntN(2) == 1,
				Secrets:        rng.IntN(2) == 1,
				CreditCards:    rng.IntN(2) == 1,
				NationalIDs:    rng.IntN(2) == 1,
				CustomTerms:    terms,
				AllowlistTerms: []string{"127.0.0.1", "support@acme.example"},
			}

			var msg strings.Builder
			for range 2 + rng.IntN(8) {
				switch rng.IntN(4) {
				case 0:
					msg.WriteString(terms[rng.IntN(len(terms))])
				case 1:
					msg.WriteString(builtinPool[rng.IntN(len(builtinPool))])
				case 2:
					msg.WriteString(" clean_code ")
				default:
					msg.WriteString(" @Override 1.2.3 ")
				}
			}
			contentJSON := mustJSON(msg.String())
			if iter%3 == 0 {
				contentJSON = strings.Replace(contentJSON, "/", `\/`, 1)
			}
			if iter%4 == 0 && len(contentJSON) > 4 {
				if idx := strings.IndexByte(contentJSON[1:len(contentJSON)-1], 'A'); idx >= 0 {
					pos := 1 + idx
					contentJSON = contentJSON[:pos] + `\u0041` + contentJSON[pos+1:]
				}
			}

			var req []byte
			switch proto {
			case wire.Anthropic:
				req = []byte(`{"model":"claude-5","system":"sys clean","messages":[{"role":"user","content":[{"type":"text","text":` + contentJSON + `}]}]}`)
			case wire.Chat:
				req = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":` + contentJSON + `}]}`)
			case wire.Responses:
				req = []byte(`{"model":"gpt-5","instructions":` + contentJSON + `,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":` + contentJSON + `}]}]}`)
			case wire.Gemini:
				req = []byte(`{"contents":[{"role":"user","parts":[{"text":` + contentJSON + `}]}]}`)
			}

			sFast := reg.NewSession("tnt_diff_req")
			sRef := reg.NewSession("tnt_diff_req")

			got, gotChg := MaskRequestBodyWithConfig(proto, req, sFast, cfg)
			want, wantChg := naiveMaskRequestBodyNoPrefilter(proto, req, sRef, cfg)
			if gotChg != wantChg {
				sFast.Clear()
				sRef.Clear()
				t.Fatalf("req iter %d (%s): changed mismatch got=%v want=%v\nreq=%s\ngot=%s\nwant=%s",
					iter, proto, gotChg, wantChg, req, got, want)
			}
			assertJSONSemanticEqual(t, fmt.Sprintf("req_%d_%s", iter, proto), got, want)
			if gotChg {
				restored := restoreJSONBody(got, sFast)
				assertJSONSemanticEqual(t, fmt.Sprintf("req_roundtrip_%d_%s", iter, proto), restored, req)
			}
			var parsed map[string]any
			if err := json.Unmarshal(got, &parsed); err != nil {
				sFast.Clear()
				sRef.Clear()
				t.Fatalf("req iter %d (%s): invalid masked JSON: %v", iter, proto, err)
			}
			var extractUserText func(v any) []string
			extractUserText = func(v any) []string {
				switch x := v.(type) {
				case string:
					return []string{x}
				case []any:
					var out []string
					for _, e := range x {
						out = append(out, extractUserText(e)...)
					}
					return out
				case map[string]any:
					var out []string
					for k, val := range x {
						if k == "model" || k == "system" || k == "role" || k == "type" {
							continue
						}
						out = append(out, extractUserText(val)...)
					}
					return out
				default:
					return nil
				}
			}
			compiledTerms := refCompileCustomTerms(cfg)
			for _, txt := range extractUserText(parsed) {
				stripped := txt
				for tok := range sFast.orig {
					stripped = strings.ReplaceAll(stripped, tok, "\x00")
				}
				for _, ct := range compiledTerms {
					if strings.Contains(stripped, ct.raw) {
						sFast.Clear()
						sRef.Clear()
						t.Fatalf("req iter %d (%s): custom term %q leaked unmasked in %q (stripped=%q)", iter, proto, ct.raw, txt, stripped)
					}
				}
			}
			sFast.Clear()
			sRef.Clear()
		}
	})

	t.Run("RawJSON_Splice_RestoreJSONBody", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(20261230, 20002)) //nolint:gosec // deterministic PRNG for differential parity test
		reg := NewRegistry(16)

		escapeTokenIdxs := func(tok string, idxs []int) string {
			m := make(map[int]bool, len(idxs))
			for _, idx := range idxs {
				m[idx] = true
			}
			var sb strings.Builder
			for i := range len(tok) {
				if m[i] {
					fmt.Fprintf(&sb, `\u%04x`, tok[i])
				} else {
					sb.WriteByte(tok[i])
				}
			}
			return sb.String()
		}

		for iter := range 420 {
			sess := reg.NewSession(fmt.Sprintf("tnt_json_diff_%d", iter%8))
			if iter%40 == 0 {
				for k := range maxSessionEntries + 5 {
					sess.placeholder("EMAIL", fmt.Sprintf("bulk%04d@corp.example", k))
				}
			}

			tokEmail := sess.placeholder("EMAIL", "alice@corp.example")
			tokPhone := sess.placeholder("CN_PHONE", "13812345678")
			tokCard := sess.placeholder("CARD", "4111-1111-1111-1111")
			tokSpecial := sess.placeholder("CUSTOM", "Quote\"Slash\\NL\nCR\rTab\tBS\bFF\fNul\x00Ctrl\x01<script>&\u2028\u2029中文🚀")
			tokUnder := sess.placeholder("CUSTOM", "end_")
			tokBackslash := sess.placeholder("CUSTOM", `tail\`)
			tokU41 := sess.placeholder("CUSTOM", "u0041")
			tokBadUTF8 := sess.placeholder("CUSTOM", "orig\xff\xfeutf8")

			rawFragments := []string{
				tokEmail,
				tokPhone,
				tokCard,
				tokSpecial,
				tokUnder,
				tokBackslash,
				tokU41,
				tokBadUTF8,
				escapeTokenIdxs(tokPhone, []int{9, 10, 12}),
				escapeTokenIdxs(tokCard, []int{9, 10, 11, 12}),
				escapeTokenIdxs(tokEmail, []int{9, 10, 11, 13}),
				escapeTokenIdxs(tokEmail, []int{0}),
				escapeTokenIdxs(tokEmail, []int{2}),
				escapeTokenIdxs(tokEmail, []int{3}),
				escapeTokenIdxs(tokEmail, []int{5}),
				escapeTokenIdxs(tokEmail, []int{6}),
				escapeTokenIdxs(tokEmail, []int{9, 10, 11, 13, 15, 16, 17, 18}),
				`\"`, `\\`, `\n`, `\t`, `\u003c`, `\u003e`, `\u0026`, `\\u005f`, `\\\u005f`,
				`\ud83d\ude80`, `\ud83c\udf89`, `\ud800`, `\udfff`,
				`__OG_PII_`, `__OG_PII_FAKE_000000000000__`, `def __init__`, `obj.__proto__`,
				`中文`, `🚀`, `plain_text`, `u0041`,
			}

			buildStringRaw := func(allowInvalidUTF8 bool) string {
				var sb strings.Builder
				sb.WriteByte('"')
				for range 1 + rng.IntN(5) {
					if allowInvalidUTF8 && rng.IntN(10) == 0 {
						if rng.IntN(2) == 0 {
							sb.WriteString("x\xff")
						} else {
							sb.WriteString(strings.Repeat("a", 12) + "\xfe\x80" + strings.Repeat("b", 12))
						}
						continue
					}
					sb.WriteString(rawFragments[rng.IntN(len(rawFragments))])
				}
				sb.WriteByte('"')
				return sb.String()
			}

			var buildVal func(depth int) string
			buildVal = func(depth int) string {
				if depth >= 3 {
					return buildStringRaw(iter%4 == 0)
				}
				switch rng.IntN(8) {
				case 0, 1, 2:
					return buildStringRaw(iter%4 == 0)
				case 3:
					n := rng.IntN(4)
					var sb strings.Builder
					sb.WriteByte('[')
					for i := range n {
						if i > 0 {
							sb.WriteByte(',')
						}
						sb.WriteString(buildVal(depth + 1))
					}
					sb.WriteByte(']')
					return sb.String()
				case 4, 5:
					n := rng.IntN(4)
					var sb strings.Builder
					sb.WriteByte('{')
					for i := range n {
						if i > 0 {
							sb.WriteByte(',')
						}
						key := fmt.Sprintf(`"k%d"`, i)
						switch rng.IntN(5) {
						case 0:
							key = `"` + tokEmail + fmt.Sprintf(`_%d"`, i)
						case 1:
							key = `"` + tokEmail + `"`
							if i > 0 {
								key = fmt.Sprintf(`"k%d_%s"`, i, tokEmail)
							}
						case 2:
							if iter%5 == 0 {
								key = fmt.Sprintf("\"bad\xffk%d\"", i)
							}
						}
						sb.WriteString(key)
						sb.WriteString(": ")
						sb.WriteString(buildVal(depth + 1))
					}
					sb.WriteByte('}')
					return sb.String()
				case 6:
					prims := []string{"true", "false", "null", "0", "-42", "3.14159", "1e+10", "-0.5e-2"}
					return prims[rng.IntN(len(prims))]
				default:
					return "{}"
				}
			}

			wsOpts := []string{"", " ", "\n\t ", "  \r\n"}
			rawStr := wsOpts[rng.IntN(len(wsOpts))] + buildVal(0) + wsOpts[rng.IntN(len(wsOpts))]
			isMalformed := false
			if iter%25 == 24 {
				isMalformed = true
				switch rng.IntN(5) {
				case 0:
					rawStr += " trailing"
				case 1:
					rawStr += `{"extra":1}`
				case 2:
					rawStr = `{"a":"` + tokEmail
				case 3:
					rawStr = `{"n":01,"a":"` + tokEmail + `"}`
				default:
					rawStr = "{\"a\":\"\x01" + tokEmail + "\"}"
				}
			}

			raw := []byte(rawStr)
			if isMalformed {
				firstPH := bytes.Index(raw, placeholderPrefixBytes)
				if firstPH >= 0 {
					if _, ok := restoreJSONBodyFast(raw, firstPH, sess); ok {
						sess.Clear()
						t.Fatalf("iter %d: restoreJSONBodyFast accepted malformed JSON: %q", iter, raw)
					}
				}
			}

			got := restoreJSONBody(raw, sess)
			want := restoreJSONBodySlow(raw, sess)
			assertJSONSemanticEqual(t, fmt.Sprintf("json_diff_%d", iter), got, want)
			if isMalformed && !bytes.Equal(got, want) {
				sess.Clear()
				t.Fatalf("iter %d: malformed JSON output diverged:\ngot=%q\nwant=%q", iter, got, want)
			}
			if !bytes.Equal(want, raw) && !utf8.Valid(got) {
				sess.Clear()
				t.Fatalf("iter %d: restored JSON contains invalid UTF-8: %q", iter, got)
			}

			if !isMalformed {
				var parsed any
				dec := json.NewDecoder(bytes.NewReader(got))
				dec.UseNumber()
				if err := dec.Decode(&parsed); err != nil {
					sess.Clear()
					t.Fatalf("iter %d: restored JSON invalid: %v\nraw=%q\ngot=%q", iter, err, raw, got)
				}
				var checkNoIssuedLeaks func(v any)
				checkNoIssuedLeaks = func(v any) {
					switch x := v.(type) {
					case string:
						for tok := range sess.orig {
							if strings.Contains(x, tok) {
								t.Fatalf("iter %d: issued placeholder %q leaked in restored value %q\nraw=%q\ngot=%q", iter, tok, x, raw, got)
							}
						}
					case []any:
						for _, elem := range x {
							checkNoIssuedLeaks(elem)
						}
					case map[string]any:
						for _, val := range x {
							checkNoIssuedLeaks(val)
						}
					}
				}
				checkNoIssuedLeaks(parsed)
			}

			sess.Clear()
		}
	})

	t.Run("CodingSSE_StreamRestorer", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(20261230, 30003)) //nolint:gosec // deterministic PRNG for differential parity test
		reg := NewRegistry(16)
		protocols := wire.Protocols()

		codeSnippets := []string{
			`def __init__(self, x): `,
			`obj.__proto__ = null; `,
			`**__bold__** and __name__ == '__main__' `,
			`if a < b && c > d { `,
			`const __dirname = '/app'; `,
			`foo_"bar" `,
			`foo__"bar" `,
			`literal \u005f not escape `,
			`trailing _`,
			`trailing __`,
			`trailing __O`,
			`trailing __OG`,
			`trailing __OG_`,
			`trailing __OG_P`,
			`trailing __OG_PI`,
			`trailing __OG_PII`,
			`fake __OG_PII_x `,
			`fake __OG_PII_FAKE_000000000000__ `,
			`中文🚀 `,
			`emoji \ud83d\ude80 `,
			`backslash \\ and quote \" `,
		}

		comboCounts := make(map[string]int, 7)
		for iter := range 400 {
			proto := protocols[iter%len(protocols)]
			textVariant := (iter/len(protocols))%2 == 0
			sess := reg.NewSession(fmt.Sprintf("tnt_sse_diff_%d", iter%8))
			tokEmail, _ := MaskText("alice@corp.example", sess)
			tokSecret, _ := MaskText("sk-1234567890abcdefghij1234", sess)

			var parts []string
			nChunks := 4 + rng.IntN(16)
			for range nChunks {
				switch rng.IntN(6) {
				case 0, 1, 2:
					parts = append(parts, codeSnippets[rng.IntN(len(codeSnippets))])
				case 3:
					tok := tokEmail
					if rng.IntN(2) == 1 {
						tok = tokSecret
					}
					mode := rng.IntN(4)
					switch mode {
					case 0:
						parts = append(parts, "prefix "+tok+" suffix")
					case 1:
						splitAt := 1 + rng.IntN(len(tok)-1)
						parts = append(parts, "def __init__: "+tok[:splitAt], tok[splitAt:]+" obj.__proto__")
					case 2:
						step := 1 + rng.IntN(3)
						for off := 0; off < len(tok); off += step {
							parts = append(parts, tok[off:min(off+step, len(tok))])
						}
					default:
						s1 := 1 + rng.IntN(8)
						s2 := s1 + 1 + rng.IntN(len(tok)-s1-1)
						parts = append(parts, tok[:s1], tok[s1:s2], tok[s2:])
					}
				case 4:
					parts = append(parts, "a < b && c > d")
				default:
					parts = append(parts, "__OG_PII_x")
				}
			}

			eol := "\n"
			switch iter % 5 {
			case 0:
				eol = "\r\n"
			case 4:
				eol = "\r"
			}

			encodeDeltaRaw := func(s string, injectEscapes bool) string {
				if !injectEscapes {
					b, _ := json.Marshal(s)
					return string(b)
				}
				var buf bytes.Buffer
				enc := json.NewEncoder(&buf)
				enc.SetEscapeHTML(true)
				_ = enc.Encode(s)
				out := strings.TrimSuffix(buf.String(), "\n")
				if strings.Contains(out, tokEmail) && rng.IntN(2) == 0 {
					escIdx := rng.IntN(len(tokEmail) - 2)
					rep := tokEmail[:escIdx] + fmt.Sprintf(`\u%04x`, tokEmail[escIdx]) + tokEmail[escIdx+1:]
					out = strings.Replace(out, tokEmail, rep, 1)
				} else if strings.HasSuffix(out, `_"`) && rng.IntN(2) == 0 {
					out = out[:len(out)-2] + `\u005f"`
				} else if strings.Contains(out, "🚀") && rng.IntN(2) == 0 {
					out = strings.Replace(out, "🚀", `\ud83d\ude80`, 1)
				}
				return out
			}

			var stream bytes.Buffer
			switch proto {
			case wire.Anthropic:
				if textVariant {
					comboCounts["anthropic:text_delta"]++
					stream.WriteString("event: content_block_start" + eol + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + eol + eol)
					for _, p := range parts {
						j := encodeDeltaRaw(p, rng.IntN(2) == 0)
						stream.WriteString("event: content_block_delta" + eol + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + j + `}}` + eol + eol)
					}
				} else {
					comboCounts["anthropic:input_json_delta"]++
					stream.WriteString("event: content_block_start" + eol + `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"run","input":{}}}` + eol + eol)
					for _, p := range parts {
						j := encodeDeltaRaw(p, rng.IntN(2) == 0)
						stream.WriteString("event: content_block_delta" + eol + `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + j + `}}` + eol + eol)
					}
				}
				stream.WriteString("event: content_block_stop" + eol + `data: {"type":"content_block_stop","index":0}` + eol + eol)
				stream.WriteString("event: message_stop" + eol + `data: {"type":"message_stop"}` + eol + eol)

			case wire.Chat:
				if textVariant {
					comboCounts["chat:content"]++
					for _, p := range parts {
						j := encodeDeltaRaw(p, rng.IntN(2) == 0)
						stream.WriteString(`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":` + j + `},"finish_reason":null}]}` + eol + eol)
					}
				} else {
					comboCounts["chat:tool_calls"]++
					for _, p := range parts {
						j := encodeDeltaRaw(p, rng.IntN(2) == 0)
						stream.WriteString(`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":` + j + `}}]},"finish_reason":null}]}` + eol + eol)
					}
				}
				stream.WriteString(`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + eol + eol)
				stream.WriteString("data: [DONE]" + eol + eol)

			case wire.Responses:
				if textVariant {
					comboCounts["responses:output_text"]++
					for _, p := range parts {
						j := encodeDeltaRaw(p, rng.IntN(2) == 0)
						stream.WriteString("event: response.output_text.delta" + eol + `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":` + j + `}` + eol + eol)
					}
					fullJoined := strings.Join(parts, "")
					jFull := encodeDeltaRaw(fullJoined, rng.IntN(2) == 0)
					stream.WriteString("event: response.output_text.done" + eol + `data: {"type":"response.output_text.done","output_index":0,"content_index":0,"text":` + jFull + `}` + eol + eol)
				} else {
					comboCounts["responses:function_call_arguments"]++
					for _, p := range parts {
						j := encodeDeltaRaw(p, rng.IntN(2) == 0)
						stream.WriteString("event: response.function_call_arguments.delta" + eol + `data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":` + j + `}` + eol + eol)
					}
					fullJoined := strings.Join(parts, "")
					jFull := encodeDeltaRaw(fullJoined, rng.IntN(2) == 0)
					stream.WriteString("event: response.function_call_arguments.done" + eol + `data: {"type":"response.function_call_arguments.done","output_index":0,"arguments":` + jFull + `}` + eol + eol)
				}
				stream.WriteString("event: response.completed" + eol + `data: {"type":"response.completed","response":{"id":"r1","output":[]}}` + eol + eol)

			case wire.Gemini:
				comboCounts["gemini:text"]++
				for i, p := range parts {
					j := encodeDeltaRaw(p, rng.IntN(2) == 0)
					if i == len(parts)-1 {
						stream.WriteString(`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":` + j + `}]},"finishReason":"STOP"}]}` + eol + eol)
					} else {
						stream.WriteString(`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":` + j + `}]}}]}` + eol + eol)
					}
				}
			}

			raw := stream.Bytes()
			splitModes := []int{0, 1, 2, 3, 4}
			splitMode := splitModes[iter%len(splitModes)]

			seed := rng.Uint64()
			got, err := runFastSSEWriter(proto, sess, raw, splitMode, rand.New(rand.NewPCG(seed, 1))) //nolint:gosec // deterministic PRNG
			if err != nil {
				sess.Clear()
				t.Fatalf("iter %d (%s, split=%d): fast SSE error: %v", iter, proto, splitMode, err)
			}
			want, err := runSlowSSEWriter(proto, sess, raw, splitMode, rand.New(rand.NewPCG(seed, 1))) //nolint:gosec // deterministic PRNG
			if err != nil {
				sess.Clear()
				t.Fatalf("iter %d (%s, split=%d): slow SSE error: %v", iter, proto, splitMode, err)
			}
			if !bytes.Equal(got, want) {
				sess.Clear()
				t.Fatalf("iter %d (%s, split=%d): SSE fast vs slow byte mismatch:\n raw=%s\n got=%s\nwant=%s",
					iter, proto, splitMode, raw, got, want)
			}
			if bytes.Contains(got, []byte(tokEmail)) || bytes.Contains(got, []byte(tokSecret)) {
				sess.Clear()
				t.Fatalf("iter %d (%s, split=%d): issued placeholder leaked in SSE output:\ngot=%s", iter, proto, splitMode, got)
			}
			joined := strings.Join(parts, "")
			if strings.Contains(joined, tokEmail) && !bytes.Contains(got, []byte("alice@corp.example")) {
				sess.Clear()
				t.Fatalf("iter %d (%s, split=%d): restored email missing in SSE output:\ngot=%s", iter, proto, splitMode, got)
			}
			if strings.Contains(joined, tokSecret) && !bytes.Contains(got, []byte("sk-1234567890abcdefghij1234")) {
				sess.Clear()
				t.Fatalf("iter %d (%s, split=%d): restored secret missing in SSE output:\ngot=%s", iter, proto, splitMode, got)
			}

			sess.Clear()
		}
		for _, combo := range []struct {
			key  string
			want int
		}{
			{"anthropic:text_delta", 50},
			{"anthropic:input_json_delta", 50},
			{"chat:content", 50},
			{"chat:tool_calls", 50},
			{"responses:output_text", 50},
			{"responses:function_call_arguments", 50},
			{"gemini:text", 100},
		} {
			if got := comboCounts[combo.key]; got != combo.want {
				t.Fatalf("SSE coverage combo %q = %d, want %d", combo.key, got, combo.want)
			}
		}
	})
}
