package pii

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	placeholderPrefix = "__OG_PII_"
	placeholderSuffix = "__"
	maxPlaceholderLen = 48
)

var (
	rePlaceholder = regexp.MustCompile(`__OG_PII_(?:EMAIL|SECRET|CN_ID|SSN|CARD|CN_PHONE|IP|CUSTOM)_[0-9a-f]{12}__`)
	reSecret      = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{36}|glpat-[A-Za-z0-9_-]{20,})\b`)
	reEmail       = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,24}\b`)
	reCNID        = regexp.MustCompile(`(?i)\b[1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[0-9x]\b`)
	reCNPhone     = regexp.MustCompile(`\b1[3-9]\d{9}\b`)
	reSSN         = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	reCard        = regexp.MustCompile(`\b\d(?:-?\d){12,18}\b|\b\d(?: ?\d){12,18}\b`)
)

func containsIssuedPlaceholder(m string, sess *Session) bool {
	if !strings.Contains(m, placeholderPrefix) {
		return false
	}
	for _, tok := range rePlaceholder.FindAllString(m, -1) {
		if _, ok := sess.lookup(tok); ok {
			return true
		}
	}
	return false
}

type piiHintMask uint8

const (
	hintEmail piiHintMask = 1 << iota
	hintSecret
	hintCNID
	hintSSN
	hintCard
	hintPhone
)

// Trigger byte tables for 4-byte fast skip when outside any digit run.
var piiTextTrigger = func() [256]uint8 {
	var t [256]uint8
	for c := '0'; c <= '9'; c++ {
		t[c] = 1
	}
	t['-'] = 2
	t['@'] = 3
	t['_'] = 4
	t['A'] = 5
	return t
}()

var piiRawJSONTrigger = func() [256]uint8 {
	t := piiTextTrigger
	t['\\'] = 6
	return t
}()

func scanTextPIICandidates(s string) piiHintMask {
	var hints piiHintMask
	consecDigits := 0
	dashDigits := 0
	dashCount := 0
	lastWasDash := false
	spaceDigits := 0
	lastWasSpace := false

	n := len(s)
	for i := 0; i < n; {
		if dashDigits == 0 && spaceDigits == 0 {
			for i+4 <= n && piiTextTrigger[s[i]]|piiTextTrigger[s[i+1]]|piiTextTrigger[s[i+2]]|piiTextTrigger[s[i+3]] == 0 {
				i += 4
			}
			if i >= n {
				break
			}
		}
		c := s[i]
		if c >= '0' && c <= '9' {
			consecDigits++
			dashDigits++
			lastWasDash = false
			spaceDigits++
			lastWasSpace = false
			if consecDigits >= 11 {
				hints |= hintPhone
				if consecDigits >= 17 {
					hints |= hintCNID
				}
			}
			if dashDigits >= 9 && dashCount >= 2 {
				hints |= hintSSN
			}
			if dashDigits >= 13 || spaceDigits >= 13 {
				hints |= hintCard
			}
			i++
			continue
		}
		consecDigits = 0
		switch c {
		case '-':
			if dashDigits > 0 && !lastWasDash {
				lastWasDash = true
				dashCount++
			} else {
				dashDigits = 0
				dashCount = 0
				lastWasDash = false
			}
			spaceDigits = 0
			lastWasSpace = false
			if (i >= 2 && s[i-1] == 'k' && s[i-2] == 's') ||
				(i >= 5 && s[i-1] == 't' && s[i-2] == 'a' && s[i-3] == 'p' && s[i-4] == 'l' && s[i-5] == 'g') {
				hints |= hintSecret
			}
		case ' ':
			if spaceDigits > 0 && !lastWasSpace {
				lastWasSpace = true
			} else {
				spaceDigits = 0
				lastWasSpace = false
			}
			dashDigits = 0
			dashCount = 0
			lastWasDash = false
		case '@':
			hints |= hintEmail
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case '_':
			if i >= 3 && s[i-1] == 'p' && s[i-2] == 'h' && s[i-3] == 'g' {
				hints |= hintSecret
			}
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case 'A':
			if i+3 < n && s[i+1] == 'K' && s[i+2] == 'I' && s[i+3] == 'A' {
				hints |= hintSecret
			}
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		default:
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		}
		i++
	}
	return hints
}

// Conservative raw JSON byte prefilter: returns false only when it is impossible for any
// decoded JSON string to match a PII pattern (any \u escape immediately falls back to true).
func scanRawBodyPIICandidates(b []byte) bool {
	consecDigits := 0
	dashDigits := 0
	dashCount := 0
	lastWasDash := false
	spaceDigits := 0
	lastWasSpace := false

	n := len(b)
	for i := 0; i < n; {
		if dashDigits == 0 && spaceDigits == 0 {
			for i+4 <= n && piiRawJSONTrigger[b[i]]|piiRawJSONTrigger[b[i+1]]|piiRawJSONTrigger[b[i+2]]|piiRawJSONTrigger[b[i+3]] == 0 {
				i += 4
			}
			if i >= n {
				break
			}
		}
		c := b[i]
		if c >= '0' && c <= '9' {
			consecDigits++
			dashDigits++
			lastWasDash = false
			spaceDigits++
			lastWasSpace = false
			if consecDigits >= 11 || dashDigits >= 13 || spaceDigits >= 13 || (dashDigits >= 9 && dashCount >= 2) {
				return true
			}
			i++
			continue
		}
		consecDigits = 0
		switch c {
		case '-':
			if dashDigits > 0 && !lastWasDash {
				lastWasDash = true
				dashCount++
			} else {
				dashDigits = 0
				dashCount = 0
				lastWasDash = false
			}
			spaceDigits = 0
			lastWasSpace = false
			if (i >= 2 && b[i-1] == 'k' && b[i-2] == 's') ||
				(i >= 5 && b[i-1] == 't' && b[i-2] == 'a' && b[i-3] == 'p' && b[i-4] == 'l' && b[i-5] == 'g') {
				return true
			}
		case ' ':
			if spaceDigits > 0 && !lastWasSpace {
				lastWasSpace = true
			} else {
				spaceDigits = 0
				lastWasSpace = false
			}
			dashDigits = 0
			dashCount = 0
			lastWasDash = false
		case '@':
			return true
		case '\\':
			if i+1 < n && b[i+1] == 'u' {
				return true
			}
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case '_':
			if i >= 3 && b[i-1] == 'p' && b[i-2] == 'h' && b[i-3] == 'g' {
				return true
			}
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case 'A':
			if i+3 < n && b[i+1] == 'K' && b[i+2] == 'I' && b[i+3] == 'A' {
				return true
			}
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		default:
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		}
		i++
	}
	return false
}

func replaceAllMatches(s string, re *regexp.Regexp, kind string, sess *Session, valid func(string) bool) (string, bool) {
	locs := re.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s, false
	}
	var b strings.Builder
	last := 0
	changed := false
	for _, loc := range locs {
		m := s[loc[0]:loc[1]]
		if containsIssuedPlaceholder(m, sess) {
			continue
		}
		if valid != nil && !valid(m) {
			continue
		}
		tok := sess.placeholder(kind, m)
		if tok == m {
			continue
		}
		if !changed {
			b.Grow(len(s) + 32)
			changed = true
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(tok)
		last = loc[1]
	}
	if !changed {
		return s, false
	}
	b.WriteString(s[last:])
	return b.String(), true
}

func replaceCardMatches(s string, sess *Session) (string, bool) {
	locs := reCard.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s, false
	}
	var b strings.Builder
	last := 0
	changed := false
	for _, loc := range locs {
		m := s[loc[0]:loc[1]]
		if containsIssuedPlaceholder(m, sess) {
			continue
		}
		var rep string
		matched := false
		if validCard(m) {
			if tok := sess.placeholder("CARD", m); tok != m {
				rep = tok
				matched = true
			}
		} else {
			// Handle space/hyphen-separated card followed immediately by a short trailing number (e.g. CVV/expiry).
			for i := len(m) - 1; i > 0; i-- {
				if m[i] != ' ' && m[i] != '-' {
					continue
				}
				if validCard(m[:i]) {
					if tok := sess.placeholder("CARD", m[:i]); tok != m[:i] {
						rep = tok + m[i:]
						matched = true
					}
					break
				}
			}
		}
		if !matched {
			continue
		}
		if !changed {
			b.Grow(len(s) + 32)
			changed = true
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(rep)
		last = loc[1]
	}
	if !changed {
		return s, false
	}
	b.WriteString(s[last:])
	return b.String(), true
}

func MaskText(s string, sess *Session) (string, bool) {
	if sess == nil || s == "" {
		return s, false
	}
	if sess.cfg != nil {
		return MaskTextWithConfig(s, sess, *sess.cfg)
	}
	hints := scanTextPIICandidates(s)
	if hints == 0 {
		return s, false
	}
	changed := false
	// Order matters: emails before secrets so secrets inside emails mask as one unit without nested tokens; then 18-digit CN ID before shorter numbers/cards.
	if hints&hintEmail != 0 {
		if ns, c := replaceAllMatches(s, reEmail, "EMAIL", sess, nil); c {
			s = ns
			changed = true
		}
	}
	if hints&hintSecret != 0 {
		if ns, c := replaceAllMatches(s, reSecret, "SECRET", sess, nil); c {
			s = ns
			changed = true
		}
	}
	if hints&hintCNID != 0 {
		if ns, c := replaceAllMatches(s, reCNID, "CN_ID", sess, validCNID); c {
			s = ns
			changed = true
		}
	}
	if hints&hintSSN != 0 {
		if ns, c := replaceAllMatches(s, reSSN, "SSN", sess, validSSN); c {
			s = ns
			changed = true
		}
	}
	if hints&hintCard != 0 {
		if ns, c := replaceCardMatches(s, sess); c {
			s = ns
			changed = true
		}
	}
	if hints&hintPhone != 0 {
		if ns, c := replaceAllMatches(s, reCNPhone, "CN_PHONE", sess, nil); c {
			s = ns
			changed = true
		}
	}
	return s, changed
}

func validCNID(s string) bool {
	if len(s) != 18 {
		return false
	}
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	check := [11]byte{'1', '0', 'X', '9', '8', '7', '6', '5', '4', '3', '2'}
	sum := 0
	for i := 0; i < 17; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
		sum += int(s[i]-'0') * weights[i]
	}
	last := s[17]
	if last == 'x' {
		last = 'X'
	}
	return last == check[sum%11]
}

func validSSN(s string) bool {
	if len(s) != 11 || s[3] != '-' || s[6] != '-' {
		return false
	}
	area := s[0:3]
	group := s[4:6]
	serial := s[7:11]
	if area == "000" || area == "666" || area[0] == '9' || group == "00" || serial == "0000" {
		return false
	}
	return true
}

func validCard(s string) bool {
	if len(s) == 0 || !unicode.IsDigit(rune(s[0])) || !unicode.IsDigit(rune(s[len(s)-1])) {
		return false
	}
	var digits [20]int
	n := 0
	allSame := true
	var sep byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '-' {
			if sep != 0 && sep != c {
				return false
			}
			sep = c
			continue
		}
		if c < '0' || c > '9' || n >= 19 {
			return false
		}
		d := int(c - '0')
		if n > 0 && d != digits[0] {
			allSame = false
		}
		digits[n] = d
		n++
	}
	if n < 13 || n > 19 || allSame {
		return false
	}
	// Known major card IIN prefixes (Visa 4, Mastercard 51-55/2221-2720, Amex 34/37, Discover 6011/65, UnionPay 62).
	first := digits[0]
	if first != 3 && first != 4 && first != 5 && first != 6 && first != 2 {
		return false
	}
	sum := 0
	alt := false
	for i := n - 1; i >= 0; i-- {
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
	return sum%10 == 0
}

type piiByteEdit struct {
	start int
	end   int
	repl  []byte
}

func decodeMaskEncode(raw []byte, fn func(v any, sess *Session) (any, bool), sess *Session) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	nv, changed := fn(v, sess)
	if !changed {
		return nil, false
	}
	var buf bytes.Buffer
	buf.Grow(len(raw) + 64)
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(nv); err != nil {
		return nil, false
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true
}

func maskStringValue(v any, sess *Session) (any, bool) {
	s, ok := v.(string)
	if !ok {
		return v, false
	}
	return MaskText(s, sess)
}

func maskArrayElements(body []byte, valStart, valEnd int, elemMask func(v any, sess *Session) (any, bool), sess *Session, usePrefilter bool, edits *[]piiByteEdit) {
	valRaw := body[valStart:valEnd]
	wire.VisitArraySpans(valRaw, func(elStart, elEnd int) bool {
		elemRaw := valRaw[elStart:elEnd]
		if usePrefilter && !scanRawBodyPIICandidates(elemRaw) {
			return true
		}
		if repl, changed := decodeMaskEncode(elemRaw, elemMask, sess); changed {
			*edits = append(*edits, piiByteEdit{
				start: valStart + elStart,
				end:   valStart + elEnd,
				repl:  repl,
			})
		}
		return true
	})
}

func applyPIIByteEdits(body []byte, edits []piiByteEdit) []byte {
	newLen := len(body)
	for _, e := range edits {
		newLen += len(e.repl) - (e.end - e.start)
	}
	if newLen < 0 {
		newLen = 0
	}
	out := make([]byte, 0, newLen)
	pos := 0
	for _, e := range edits {
		out = append(out, body[pos:e.start]...)
		out = append(out, e.repl...)
		pos = e.end
	}
	out = append(out, body[pos:]...)
	return out
}

// Skips historical thinking/reasoning blocks to preserve cryptographic thinking signatures.
func MaskRequestBody(proto wire.Protocol, body []byte, sess *Session) ([]byte, bool) {
	return maskRequestBody(proto, body, sess, true)
}

func maskRequestBody(proto wire.Protocol, body []byte, sess *Session, usePrefilter bool) ([]byte, bool) {
	if sess == nil || len(body) == 0 {
		return body, false
	}
	if usePrefilter && !scanRawBodyPIICandidates(body) {
		return body, false
	}
	var backing [32]wire.TopLevelField
	var fields []wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(body, backing[:])
	if !ok {
		return body, false
	}
	if !overflow {
		fields = backing[:n]
	} else {
		obj, ok := wire.ParseTopLevelObject(body)
		if !ok {
			return body, false
		}
		fields = obj.Fields
	}

	var edits []piiByteEdit
	for i := range fields {
		f := &fields[i]
		valRaw := body[f.ValStart:f.ValEnd]
		if len(valRaw) == 0 {
			continue
		}
		switch proto {
		case wire.Anthropic:
			switch {
			case f.KeyEqualFold(body, "system"):
				if usePrefilter && !scanRawBodyPIICandidates(valRaw) {
					continue
				}
				switch valRaw[0] {
				case '[':
					maskArrayElements(body, f.ValStart, f.ValEnd, maskAnthropicBlock, sess, usePrefilter, &edits)
				case '"':
					if repl, changed := decodeMaskEncode(valRaw, maskStringValue, sess); changed {
						edits = append(edits, piiByteEdit{start: f.ValStart, end: f.ValEnd, repl: repl})
					}
				}
			case f.KeyEqualFold(body, "messages"):
				if valRaw[0] != '[' || (usePrefilter && !scanRawBodyPIICandidates(valRaw)) {
					continue
				}
				maskArrayElements(body, f.ValStart, f.ValEnd, maskAnthropicMessage, sess, usePrefilter, &edits)
			}
		case wire.Chat:
			if f.KeyEqualFold(body, "messages") && valRaw[0] == '[' && (!usePrefilter || scanRawBodyPIICandidates(valRaw)) {
				maskArrayElements(body, f.ValStart, f.ValEnd, maskChatMessage, sess, usePrefilter, &edits)
			}
		case wire.Responses:
			switch {
			case f.KeyEqualFold(body, "instructions"):
				if valRaw[0] == '"' && (!usePrefilter || scanRawBodyPIICandidates(valRaw)) {
					if repl, changed := decodeMaskEncode(valRaw, maskStringValue, sess); changed {
						edits = append(edits, piiByteEdit{start: f.ValStart, end: f.ValEnd, repl: repl})
					}
				}
			case f.KeyEqualFold(body, "input"):
				if usePrefilter && !scanRawBodyPIICandidates(valRaw) {
					continue
				}
				if valRaw[0] == '[' {
					maskArrayElements(body, f.ValStart, f.ValEnd, maskResponsesInputElem, sess, usePrefilter, &edits)
				} else if repl, changed := decodeMaskEncode(valRaw, maskResponsesInput, sess); changed {
					edits = append(edits, piiByteEdit{start: f.ValStart, end: f.ValEnd, repl: repl})
				}
			}
		case wire.Gemini:
			if f.KeyEqualFold(body, "systeminstruction") || f.KeyEqualFold(body, "system_instruction") || f.KeyEqualFold(body, "contents") {
				if usePrefilter && !scanRawBodyPIICandidates(valRaw) {
					continue
				}
				if valRaw[0] == '[' {
					maskArrayElements(body, f.ValStart, f.ValEnd, maskGeminiContent, sess, usePrefilter, &edits)
				} else if repl, changed := decodeMaskEncode(valRaw, maskGeminiContent, sess); changed {
					edits = append(edits, piiByteEdit{start: f.ValStart, end: f.ValEnd, repl: repl})
				}
			}
		}
	}
	if len(edits) == 0 {
		return body, false
	}
	return applyPIIByteEdits(body, edits), true
}

func maskAnthropicMessage(raw any, sess *Session) (any, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return raw, false
	}
	changed := false
	for mk, mv := range m {
		if strings.EqualFold(mk, "content") {
			if nv, c := maskAnthropicContent(mv, sess); c {
				m[mk] = nv
				changed = true
			}
		}
	}
	return m, changed
}

func maskChatMessage(raw any, sess *Session) (any, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return raw, false
	}
	changed := false
	for mk, mv := range m {
		switch {
		case strings.EqualFold(mk, "content"):
			if nv, c := maskGenericContent(mv, sess); c {
				m[mk] = nv
				changed = true
			}
		case strings.EqualFold(mk, "tool_calls"):
			if tcs, ok := mv.([]any); ok {
				for j, tcRaw := range tcs {
					tc, ok := tcRaw.(map[string]any)
					if !ok {
						continue
					}
					for tk, tv := range tc {
						if !strings.EqualFold(tk, "function") {
							continue
						}
						fn, ok := tv.(map[string]any)
						if !ok {
							continue
						}
						for fk, fv := range fn {
							if strings.EqualFold(fk, "arguments") {
								if args, ok := fv.(string); ok {
									if na, c := MaskText(args, sess); c {
										fn[fk] = na
										tc[tk] = fn
										tcs[j] = tc
										changed = true
									}
								}
							}
						}
					}
				}
			}
		}
	}
	return m, changed
}

func maskResponsesInputElem(item any, sess *Session) (any, bool) {
	m, ok := item.(map[string]any)
	if !ok {
		return item, false
	}
	return maskResponsesInputItem(m, sess)
}

func maskAnthropicBlock(item any, sess *Session) (any, bool) {
	blk, ok := item.(map[string]any)
	if !ok {
		return item, false
	}
	if isExclusivelyFoldedType(blk, "thinking", "redacted_thinking") {
		return item, false
	}
	changed := false
	for bk, bv := range blk {
		switch {
		case strings.EqualFold(bk, "text"):
			if txt, ok := bv.(string); ok {
				if nt, c := MaskText(txt, sess); c {
					blk[bk] = nt
					changed = true
				}
			}
		case strings.EqualFold(bk, "content"):
			if ni, c := maskAnthropicContent(bv, sess); c {
				blk[bk] = ni
				changed = true
			}
		case strings.EqualFold(bk, "input"):
			if ni, c := maskJSONStrings(bv, sess); c {
				blk[bk] = ni
				changed = true
			}
		case strings.EqualFold(bk, "source"):
			if src, ok := bv.(map[string]any); ok {
				if (hasFoldedType(blk, "document") || hasFoldedType(src, "text")) && !isExclusivelyFoldedType(src, "base64", "url") {
					if ns, c := maskAnthropicDocumentSource(src, sess); c {
						blk[bk] = ns
						changed = true
					}
				}
			}
		}
	}
	return blk, changed
}

func maskGeminiContent(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		return MaskText(x, sess)
	case []any:
		changed := false
		for i, item := range x {
			if nv, c := maskGeminiContent(item, sess); c {
				x[i] = nv
				changed = true
			}
		}
		return x, changed
	case map[string]any:
		// Skip Gemini thought parts to preserve cryptographic thoughtSignature.
		for k, val := range x {
			if strings.EqualFold(k, "thought") {
				if b, ok := val.(bool); ok && b {
					return x, false
				}
			}
		}
		changed := false
		for k, val := range x {
			switch {
			case strings.EqualFold(k, "parts"):
				if nv, c := maskGeminiContent(val, sess); c {
					x[k] = nv
					changed = true
				}
			case strings.EqualFold(k, "text"):
				if txt, ok := val.(string); ok {
					if nt, c := MaskText(txt, sess); c {
						x[k] = nt
						changed = true
					}
				}
			case strings.EqualFold(k, "functionCall"), strings.EqualFold(k, "function_call"):
				if fc, ok := val.(map[string]any); ok {
					if args, ok := fc["args"]; ok {
						if na, c := maskJSONStrings(args, sess); c {
							fc["args"] = na
							changed = true
						}
					}
				}
			case strings.EqualFold(k, "functionResponse"), strings.EqualFold(k, "function_response"):
				if fr, ok := val.(map[string]any); ok {
					if resp, ok := fr["response"]; ok {
						if nr, c := maskJSONStrings(resp, sess); c {
							fr["response"] = nr
							changed = true
						}
					}
					if parts, ok := fr["parts"]; ok {
						if np, c := maskGeminiContent(parts, sess); c {
							fr["parts"] = np
							changed = true
						}
					}
				}
			}
		}
		return x, changed
	}
	return v, false
}

// 须全部 EqualFold("type") 键均属于 skipTypes 才跳过，防止混入 "type":"text"+"TYPE":"thinking" 利用 map 随机序绕过脱敏。
func isExclusivelyFoldedType(m map[string]any, skipTypes ...string) bool {
	found := false
	for k, v := range m {
		if !strings.EqualFold(k, "type") {
			continue
		}
		found = true
		s, ok := v.(string)
		if !ok {
			return false
		}
		matched := false
		for _, want := range skipTypes {
			if strings.EqualFold(s, want) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return found
}

func hasFoldedType(m map[string]any, wantTypes ...string) bool {
	for k, v := range m {
		if !strings.EqualFold(k, "type") {
			continue
		}
		s, ok := v.(string)
		if !ok {
			continue
		}
		for _, want := range wantTypes {
			if strings.EqualFold(s, want) {
				return true
			}
		}
	}
	return false
}

func maskAnthropicDocumentSource(src map[string]any, sess *Session) (map[string]any, bool) {
	changed := false
	for sk, sv := range src {
		switch {
		case strings.EqualFold(sk, "data"):
			if txt, ok := sv.(string); ok {
				if nt, c := MaskText(txt, sess); c {
					src[sk] = nt
					changed = true
				}
			}
		case strings.EqualFold(sk, "content"):
			if nc, c := maskAnthropicContent(sv, sess); c {
				src[sk] = nc
				changed = true
			}
		}
	}
	return src, changed
}

func maskAnthropicContent(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		return MaskText(x, sess)
	case []any:
		changed := false
		for i, item := range x {
			if nb, c := maskAnthropicBlock(item, sess); c {
				x[i] = nb
				changed = true
			}
		}
		return x, changed
	}
	return v, false
}

func maskGenericContent(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		return MaskText(x, sess)
	case []any:
		changed := false
		for i, item := range x {
			blk, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if isExclusivelyFoldedType(blk, "thinking", "reasoning") {
				continue
			}
			for bk, bv := range blk {
				if strings.EqualFold(bk, "text") {
					if txt, ok := bv.(string); ok {
						if nt, c := MaskText(txt, sess); c {
							blk[bk] = nt
							x[i] = blk
							changed = true
						}
					}
				}
			}
		}
		return x, changed
	}
	return v, false
}

func maskResponsesInput(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		return MaskText(x, sess)
	case map[string]any:
		return maskResponsesInputItem(x, sess)
	case []any:
		changed := false
		for i, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if nm, c := maskResponsesInputItem(m, sess); c {
				x[i] = nm
				changed = true
			}
		}
		return x, changed
	}
	return v, false
}

func maskResponsesInputItem(m map[string]any, sess *Session) (map[string]any, bool) {
	if isExclusivelyFoldedType(m, "reasoning") {
		return m, false
	}
	changed := false
	for mk, mv := range m {
		switch {
		case strings.EqualFold(mk, "arguments"):
			if na, c := maskJSONStrings(mv, sess); c {
				m[mk] = na
				changed = true
			}
		case strings.EqualFold(mk, "input"):
			if ni, c := maskJSONStrings(mv, sess); c {
				m[mk] = ni
				changed = true
			}
		case strings.EqualFold(mk, "output"):
			if no, c := maskGenericContent(mv, sess); c {
				m[mk] = no
				changed = true
			}
		case strings.EqualFold(mk, "content"):
			if nc, c := maskGenericContent(mv, sess); c {
				m[mk] = nc
				changed = true
			}
		}
	}
	return m, changed
}

func maskJSONStrings(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		return MaskText(x, sess)
	case []any:
		changed := false
		for i, elem := range x {
			if ne, c := maskJSONStrings(elem, sess); c {
				x[i] = ne
				changed = true
			}
		}
		return x, changed
	case map[string]any:
		changed := false
		for k, val := range x {
			if nv, c := maskJSONStrings(val, sess); c {
				x[k] = nv
				changed = true
			}
		}
		return x, changed
	}
	return v, false
}
