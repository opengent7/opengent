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
	// placeholderPrefix / placeholderSuffix bound all OpenGent PII placeholders.
	placeholderPrefix = "__OG_PII_"
	placeholderSuffix = "__"
	// maxPlaceholderLen is the maximum byte length of any generated placeholder
	// (e.g. "__OG_PII_CN_PHONE_0123456789ab__" = 32 bytes; 48 leaves comfortable margin).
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

// MaskText scans s with deterministic rules (secrets, email, CN ID with ISO 7064 checksum,
// CN mobile phone, US SSN, Luhn-validated payment cards) and replaces matches with stable
// per-tenant HMAC placeholders recorded in sess.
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

// validCNID validates an 18-character PRC Resident Identity Card number via ISO 7064 Mod 11-2.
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

// validCard validates a 13-19 digit payment card number using the Luhn checksum while
// rejecting pure repeated digits or strings with leading/trailing separators.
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

// MaskRequestBody masks PII in a client request body in memory while skipping historical
// thinking / reasoning blocks (D-122 §3②). Returns (body, false) when nothing was masked.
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
				// Explicitly skip reasoning / reasoning_content / reasoning_text fields.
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

func foldStringField(m map[string]any, name string) string {
	for k, v := range m {
		if strings.EqualFold(k, name) {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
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
			typ := strings.ToLower(foldStringField(blk, "type"))
			switch typ {
			case "thinking", "redacted_thinking":
				// D-122 §3②: never mask historical thinking blocks (preserves signatures).
				continue
			case "text":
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
			case "tool_result":
				for bk, bv := range blk {
					if strings.EqualFold(bk, "content") {
						if ni, c := maskAnthropicContent(bv, sess); c {
							blk[bk] = ni
							x[i] = blk
							changed = true
						}
					}
				}
			case "tool_use":
				for bk, bv := range blk {
					if strings.EqualFold(bk, "input") {
						if ni, c := maskJSONStrings(bv, sess); c {
							blk[bk] = ni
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
			typ := strings.ToLower(foldStringField(blk, "type"))
			if typ == "thinking" || typ == "reasoning" {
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
			typ := strings.ToLower(foldStringField(m, "type"))
			switch typ {
			case "reasoning":
				// D-122 §3②: skip historical reasoning items.
				continue
			case "function_call":
				for mk, mv := range m {
					if strings.EqualFold(mk, "arguments") {
						if args, ok := mv.(string); ok {
							if na, c := MaskText(args, sess); c {
								m[mk] = na
								x[i] = m
								changed = true
							}
						}
					}
				}
			case "function_call_output":
				for mk, mv := range m {
					if strings.EqualFold(mk, "output") {
						if out, ok := mv.(string); ok {
							if no, c := MaskText(out, sess); c {
								m[mk] = no
								x[i] = m
								changed = true
							}
						}
					}
				}
			default:
				for mk, mv := range m {
					if strings.EqualFold(mk, "content") {
						if nc, c := maskGenericContent(mv, sess); c {
							m[mk] = nc
							x[i] = m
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
