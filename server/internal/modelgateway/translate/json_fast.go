package translate

import (
	"bytes"
	"encoding/json"
	"strconv"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const hexLower = "0123456789abcdef"

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' {
				i++
				continue
			}
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			switch b {
			case '"', '\\':
				dst = append(dst, '\\', b)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hexLower[b>>4], hexLower[b&0x0f])
			}
			i++
			start = i
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && sz == 1 {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, 0xef, 0xbf, 0xbd)
			i++
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			if r == '\u2028' {
				dst = append(dst, `\u2028`...)
			} else {
				dst = append(dst, `\u2029`...)
			}
			i += sz
			start = i
			continue
		}
		i += sz
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}

func appendJSONStringBytes(dst []byte, s []byte) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' {
				i++
				continue
			}
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			switch b {
			case '"', '\\':
				dst = append(dst, '\\', b)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hexLower[b>>4], hexLower[b&0x0f])
			}
			i++
			start = i
			continue
		}
		r, sz := utf8.DecodeRune(s[i:])
		if r == utf8.RuneError && sz == 1 {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, 0xef, 0xbf, 0xbd)
			i++
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			if r == '\u2028' {
				dst = append(dst, `\u2028`...)
			} else {
				dst = append(dst, `\u2029`...)
			}
			i += sz
			start = i
			continue
		}
		i += sz
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}

var (
	jsonNullBytes = []byte("null")
	chatDoneBytes = []byte("[DONE]")
)

func isJSONNull(raw []byte) bool {
	return len(raw) == 4 && bytes.Equal(raw, jsonNullBytes)
}

func isJSONEmptyArray(raw []byte) bool {
	if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
		return false
	}
	pos := wire.SkipJSONSpace(raw, 1)
	return pos == len(raw)-1
}

func parseJSONInt(raw []byte) (int, bool) {
	if len(raw) == 0 || isJSONNull(raw) {
		return 0, true
	}
	neg := false
	i := 0
	if raw[0] == '-' {
		neg = true
		i = 1
		if i >= len(raw) {
			return 0, false
		}
	}
	if raw[i] == '0' && i+1 < len(raw) {
		return 0, false
	}
	var v int64
	for ; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := int64(c - '0')
		if v > (1<<62)/10 {
			n, err := strconv.Atoi(string(raw))
			return n, err == nil
		}
		v = v*10 + d
	}
	if neg {
		v = -v
	}
	if int64(int(v)) != v {
		return 0, false
	}
	return int(v), true
}

func isNonNegJSONInt(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	if raw[0] == '0' {
		return len(raw) == 1
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func fieldMayFold(src []byte, f wire.TopLevelField) bool {
	if f.HasEscape {
		return true
	}
	for _, c := range src[f.KeyStart+1 : f.KeyEnd-1] {
		if c >= 'A' && c <= 'Z' {
			return true
		}
	}
	return false
}

func decodeValidatedEventText(dst []byte, raw []byte, borrow bool) (nextDst []byte, text string, textBuf []byte, rawJSON []byte, ok bool) {
	if len(raw) == 0 || isJSONNull(raw) {
		return dst, "", nil, nil, true
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return dst, "", nil, nil, false
	}
	inner := raw[1 : len(raw)-1]
	if len(inner) == 0 {
		return dst, "", nil, nil, true
	}
	simple := true
	for _, c := range inner {
		if c == '\\' || c >= 0x80 {
			simple = false
			break
		}
	}
	if simple {
		if borrow {
			return dst, "", inner, raw, true
		}
		return dst, string(inner), nil, nil, true
	}
	out, uok := wire.AppendUnescapedJSONString(dst[:0], raw, 0)
	if !uok {
		return dst, "", nil, nil, false
	}
	if len(out) == 0 {
		return capScratch(out), "", nil, nil, true
	}
	if borrow {
		return out, "", out, nil, true
	}
	s := string(out)
	return capScratch(out), s, nil, nil, true
}

func decodeScratchValidatedString(dst []byte, raw []byte) (nextDst []byte, val []byte, ok bool) {
	if len(raw) == 0 || isJSONNull(raw) {
		return dst, nil, true
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return dst, nil, false
	}
	inner := raw[1 : len(raw)-1]
	simple := true
	for _, c := range inner {
		if c == '\\' || c >= 0x80 {
			simple = false
			break
		}
	}
	if simple {
		return dst, inner, true
	}
	out, uok := wire.AppendUnescapedJSONString(dst[:0], raw, 0)
	if !uok {
		return dst, nil, false
	}
	return out, out, true
}

func capScratch(b []byte) []byte {
	if cap(b) > 256<<10 {
		return nil
	}
	return b[:0]
}

func isUpstreamEndType(raw []byte) bool {
	if len(raw) < 7 || raw[0] != '"' {
		return false
	}
	if bytes.IndexByte(raw[1:len(raw)-1], '\\') < 0 {
		switch string(raw[1 : len(raw)-1]) {
		case "message_stop", "error", "response.completed", "response.incomplete", "response.failed":
			return true
		default:
			return false
		}
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return false
	}
	switch s {
	case "message_stop", "error", "response.completed", "response.incomplete", "response.failed":
		return true
	}
	return false
}

type jsonCompleteTracker struct {
	started      bool
	rootKind     byte
	rootClosed   bool
	braceDepth   int
	bracketDepth int
	inStr        bool
	esc          bool
	invalid      bool
	checkedLen   int
	valid        bool
}

func (t *jsonCompleteTracker) reset() {
	*t = jsonCompleteTracker{}
}

func (t *jsonCompleteTracker) feed(s string) {
	if t.invalid {
		return
	}
	for i := 0; i < len(s); i++ {
		t.feedByte(s[i])
		if t.invalid {
			return
		}
	}
}

func (t *jsonCompleteTracker) feedBytes(b []byte) {
	if t.invalid {
		return
	}
	for _, c := range b {
		t.feedByte(c)
		if t.invalid {
			return
		}
	}
}

func (t *jsonCompleteTracker) feedByte(c byte) {
	if t.inStr {
		if c < 0x20 {
			t.invalid = true
			return
		}
		if t.esc {
			t.esc = false
			return
		}
		switch c {
		case '\\':
			t.esc = true
		case '"':
			t.inStr = false
			if t.rootKind == '"' && t.braceDepth == 0 && t.bracketDepth == 0 {
				t.rootClosed = true
			}
		}
		return
	}

	if t.rootClosed {
		switch c {
		case ' ', '\t', '\r', '\n', '\v', '\f':
		default:
			if c < 0x80 {
				t.invalid = true
			}
		}
		return
	}

	if !t.started {
		switch c {
		case ' ', '\t', '\r', '\n', '\v', '\f':
			return
		}
		t.started = true
		if c == '{' || c == '[' || c == '"' {
			t.rootKind = c
		}
	}

	switch c {
	case '"':
		t.inStr = true
	case '{':
		t.braceDepth++
	case '}':
		t.braceDepth--
		if t.braceDepth < 0 || (t.rootKind == '{' && t.braceDepth == 0 && t.bracketDepth > 0) {
			t.invalid = true
		} else if (t.rootKind == '{' || t.rootKind == '[') && t.braceDepth == 0 && t.bracketDepth == 0 {
			t.rootClosed = true
		}
	case '[':
		t.bracketDepth++
	case ']':
		t.bracketDepth--
		if t.bracketDepth < 0 || (t.rootKind == '[' && t.bracketDepth == 0 && t.braceDepth > 0) {
			t.invalid = true
		} else if (t.rootKind == '{' || t.rootKind == '[') && t.braceDepth == 0 && t.bracketDepth == 0 {
			t.rootClosed = true
		}
	}
}

func (t *jsonCompleteTracker) complete(buf []byte) bool {
	if !t.started || t.invalid || t.inStr || t.braceDepth > 0 || t.bracketDepth > 0 {
		return false
	}
	if t.checkedLen == len(buf) {
		return t.valid
	}
	trimmed := bytes.TrimSpace(buf)
	ok := len(trimmed) > 0 && json.Valid(trimmed)
	t.checkedLen = len(buf)
	t.valid = ok
	if !ok && t.rootClosed {
		t.invalid = true
	}
	return ok
}

func (t *jsonCompleteTracker) completeContainer(buf []byte) bool {
	if (t.rootKind != '{' && t.rootKind != '[') || !t.rootClosed {
		return false
	}
	return t.complete(buf)
}
