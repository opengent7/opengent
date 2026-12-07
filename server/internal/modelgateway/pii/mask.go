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
	reSecret  = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{36}|glpat-[A-Za-z0-9_-]{20,})\b`)
	reEmail   = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,24}\b`)
	reCNID    = regexp.MustCompile(`(?i)\b[1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[0-9x]\b`)
	reCNPhone = regexp.MustCompile(`\b1[3-9]\d{9}\b`)
	reSSN     = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	reCard    = regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`)
)

func MaskText(s string, sess *Session) (string, bool) {
	if sess == nil || s == "" {
		return s, false
	}
	changed := false
	replace := func(re *regexp.Regexp, kind string, valid func(string) bool) {
		if !re.MatchString(s) {
			return
		}
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			if strings.HasPrefix(m, placeholderPrefix) {
				return m
			}
			if valid != nil && !valid(m) {
				return m
			}
			tok := sess.placeholder(kind, m)
			if tok != m {
				changed = true
			}
			return tok
		})
	}
	// Order matters: secrets & emails first, then 18-digit CN ID before shorter numbers/cards.
	replace(reSecret, "SECRET", nil)
	replace(reEmail, "EMAIL", nil)
	replace(reCNID, "CN_ID", validCNID)
	replace(reSSN, "SSN", validSSN)
	replace(reCard, "CARD", validCard)
	replace(reCNPhone, "CN_PHONE", nil)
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
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '-' {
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

// Skips historical thinking/reasoning blocks to preserve cryptographic thinking signatures.
func MaskRequestBody(proto wire.Protocol, body []byte, sess *Session) ([]byte, bool) {
	if sess == nil || len(body) == 0 {
		return body, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil || root == nil {
		return body, false
	}
	changed := false
	switch proto {
	case wire.Anthropic:
		for k, v := range root {
			switch {
			case strings.EqualFold(k, "system"):
				if nv, c := maskAnthropicContent(v, sess); c {
					root[k] = nv
					changed = true
				}
			case strings.EqualFold(k, "messages"):
				if msgs, ok := v.([]any); ok {
					for i, raw := range msgs {
						m, ok := raw.(map[string]any)
						if !ok {
							continue
						}
						for mk, mv := range m {
							if strings.EqualFold(mk, "content") {
								if nv, c := maskAnthropicContent(mv, sess); c {
									m[mk] = nv
									msgs[i] = m
									changed = true
								}
							}
						}
					}
				}
			}
		}
	case wire.Chat:
		for k, v := range root {
			if !strings.EqualFold(k, "messages") {
				continue
			}
			msgs, ok := v.([]any)
			if !ok {
				continue
			}
			for i, raw := range msgs {
				m, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				for mk, mv := range m {
					switch {
					case strings.EqualFold(mk, "content"):
						if nv, c := maskGenericContent(mv, sess); c {
							m[mk] = nv
							msgs[i] = m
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
			}
		}
	case wire.Responses:
		for k, v := range root {
			switch {
			case strings.EqualFold(k, "instructions"):
				if instr, ok := v.(string); ok {
					if ni, c := MaskText(instr, sess); c {
						root[k] = ni
						changed = true
					}
				}
			case strings.EqualFold(k, "input"):
				if ni, c := maskResponsesInput(v, sess); c {
					root[k] = ni
					changed = true
				}
			}
		}
	}
	if !changed {
		return body, false
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(root) != nil {
		return body, false
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), true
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

func maskAnthropicContent(v any, sess *Session) (any, bool) {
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
			if isExclusivelyFoldedType(blk, "thinking", "redacted_thinking") {
				continue
			}
			for bk, bv := range blk {
				switch {
				case strings.EqualFold(bk, "text"):
					if txt, ok := bv.(string); ok {
						if nt, c := MaskText(txt, sess); c {
							blk[bk] = nt
							x[i] = blk
							changed = true
						}
					}
				case strings.EqualFold(bk, "content"):
					if ni, c := maskAnthropicContent(bv, sess); c {
						blk[bk] = ni
						x[i] = blk
						changed = true
					}
				case strings.EqualFold(bk, "input"):
					if ni, c := maskJSONStrings(bv, sess); c {
						blk[bk] = ni
						x[i] = blk
						changed = true
					}
				}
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
	case []any:
		changed := false
		for i, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if isExclusivelyFoldedType(m, "reasoning") {
				continue
			}
			for mk, mv := range m {
				switch {
				case strings.EqualFold(mk, "arguments"):
					if args, ok := mv.(string); ok {
						if na, c := MaskText(args, sess); c {
							m[mk] = na
							x[i] = m
							changed = true
						}
					}
				case strings.EqualFold(mk, "output"):
					if no, c := maskGenericContent(mv, sess); c {
						m[mk] = no
						x[i] = m
						changed = true
					}
				case strings.EqualFold(mk, "content"):
					if nc, c := maskGenericContent(mv, sess); c {
						m[mk] = nc
						x[i] = m
						changed = true
					}
				}
			}
		}
		return x, changed
	}
	return v, false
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
