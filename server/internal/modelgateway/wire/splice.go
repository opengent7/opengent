package wire

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math/bits"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const maxJSONDepth = 10000

var jsonStrStop = func() [256]uint8 {
	var t [256]uint8
	for i := range 0x20 {
		t[i] = 3
	}
	t['"'] = 1
	t['\\'] = 2
	return t
}()

var jsonHexDigit = func() [256]bool {
	var t [256]bool
	for c := '0'; c <= '9'; c++ {
		t[c] = true
	}
	for c := 'a'; c <= 'f'; c++ {
		t[c] = true
	}
	for c := 'A'; c <= 'F'; c++ {
		t[c] = true
	}
	return t
}()

type Span struct {
	Start int
	End   int
}

type TopLevelField struct {
	KeyStart    int
	KeyEnd      int
	ValStart    int
	ValEnd      int
	HasEscape   bool
	HasNonASCII bool
}

func (f TopLevelField) ValRaw(src []byte) []byte {
	return src[f.ValStart:f.ValEnd]
}

func (f TopLevelField) KeyEquals(src []byte, target string) bool {
	if !f.HasEscape {
		return string(src[f.KeyStart+1:f.KeyEnd-1]) == target
	}
	var s string
	if json.Unmarshal(src[f.KeyStart:f.KeyEnd], &s) != nil {
		return false
	}
	return s == target
}

func (f TopLevelField) KeyEqualFold(src []byte, asciiLowerTarget string) bool {
	if !f.HasEscape && !f.HasNonASCII {
		return equalFoldASCIIBytes(src[f.KeyStart+1:f.KeyEnd-1], asciiLowerTarget)
	}
	var s string
	if !f.HasEscape {
		s = string(src[f.KeyStart+1 : f.KeyEnd-1])
	} else if json.Unmarshal(src[f.KeyStart:f.KeyEnd], &s) != nil {
		return false
	}
	return strings.EqualFold(s, asciiLowerTarget)
}

type TopLevelObject struct {
	Src    []byte
	Open   int
	Close  int
	Fields []TopLevelField
}

type SpliceOpKind uint8

const (
	SpliceSetExact SpliceOpKind = iota
	SpliceSetFolded
	SpliceDeleteExact
	SpliceDeleteFolded
	SpliceDeleteIndex
	SpliceReplaceIndex
)

type SpliceOp struct {
	Kind     SpliceOpKind
	Index    int
	Key      string
	RawValue []byte
}

func ParseTopLevelObject(src []byte) (TopLevelObject, bool) {
	return ParseTopLevelObjectBuf(src, make([]TopLevelField, 0, 12))
}

func ScanTopLevelFields(src []byte, dst []TopLevelField) (count int, overflow bool, ok bool) {
	n := len(src)
	pos := skipJSONSpace(src, 0)
	if pos >= n || src[pos] != '{' {
		return 0, false, false
	}
	pos = skipJSONSpace(src, pos+1)
	if pos >= n {
		return 0, false, false
	}
	if src[pos] == '}' {
		pos = skipJSONSpace(src, pos+1)
		return 0, false, pos == n
	}
	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, valid := scanJSONStringMeta(src, pos)
		if !valid {
			return 0, false, false
		}
		pos = skipJSONSpace(src, keyEnd)
		if pos >= n || src[pos] != ':' {
			return 0, false, false
		}
		valStart := skipJSONSpace(src, pos+1)
		valEnd, valid := skipJSONValue(src, valStart)
		if !valid {
			return 0, false, false
		}
		if count < len(dst) {
			dst[count] = TopLevelField{
				KeyStart:    keyStart,
				KeyEnd:      keyEnd,
				ValStart:    valStart,
				ValEnd:      valEnd,
				HasEscape:   hasEsc,
				HasNonASCII: hasNonASCII,
			}
			count++
		} else {
			overflow = true
		}
		pos = skipJSONSpace(src, valEnd)
		if pos >= n {
			return 0, false, false
		}
		if src[pos] == ',' {
			pos = skipJSONSpace(src, pos+1)
			if pos >= n {
				return 0, false, false
			}
			continue
		}
		if src[pos] == '}' {
			pos = skipJSONSpace(src, pos+1)
			return count, overflow, pos == n
		}
		return 0, false, false
	}
}

func VisitObjectFields(src []byte, fn func(f TopLevelField) bool) bool {
	n := len(src)
	pos := skipJSONSpace(src, 0)
	if pos >= n || src[pos] != '{' {
		return false
	}
	pos = skipJSONSpace(src, pos+1)
	if pos >= n {
		return false
	}
	if src[pos] == '}' {
		pos = skipJSONSpace(src, pos+1)
		return pos == n
	}
	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, valid := scanJSONStringMeta(src, pos)
		if !valid {
			return false
		}
		pos = skipJSONSpace(src, keyEnd)
		if pos >= n || src[pos] != ':' {
			return false
		}
		valStart := skipJSONSpace(src, pos+1)
		valEnd, valid := skipJSONValue(src, valStart)
		if !valid {
			return false
		}
		if !fn(TopLevelField{
			KeyStart:    keyStart,
			KeyEnd:      keyEnd,
			ValStart:    valStart,
			ValEnd:      valEnd,
			HasEscape:   hasEsc,
			HasNonASCII: hasNonASCII,
		}) {
			return true
		}
		pos = skipJSONSpace(src, valEnd)
		if pos >= n {
			return false
		}
		if src[pos] == ',' {
			pos = skipJSONSpace(src, pos+1)
			if pos >= n {
				return false
			}
			continue
		}
		if src[pos] == '}' {
			pos = skipJSONSpace(src, pos+1)
			return pos == n
		}
		return false
	}
}

func HasNonEmptyArray(raw []byte) bool {
	n := len(raw)
	pos := skipJSONSpace(raw, 0)
	if pos >= n || raw[pos] != '[' {
		return false
	}
	pos = skipJSONSpace(raw, pos+1)
	return pos < n && raw[pos] != ']'
}

func SkipJSONSpace(b []byte, pos int) int {
	return skipJSONSpace(b, pos)
}

func SkipJSONValue(b []byte, pos int) (int, bool) {
	return skipJSONValue(b, pos)
}

func ScanJSONStringMeta(b []byte, pos int) (end int, hasEscape bool, hasNonASCII bool, ok bool) {
	return scanJSONStringMeta(b, pos)
}

func EqualFoldASCIIBytes(b []byte, asciiLowerTarget string) bool {
	return equalFoldASCIIBytes(b, asciiLowerTarget)
}

func VisitArraySpans(src []byte, fn func(start, end int) bool) bool {
	n := len(src)
	pos := skipJSONSpace(src, 0)
	if pos >= n || src[pos] != '[' {
		return false
	}
	pos = skipJSONSpace(src, pos+1)
	if pos >= n {
		return false
	}
	if src[pos] == ']' {
		pos = skipJSONSpace(src, pos+1)
		return pos == n
	}
	for {
		elStart := pos
		elEnd, valid := skipJSONValue(src, elStart)
		if !valid {
			return false
		}
		if !fn(elStart, elEnd) {
			return true
		}
		pos = skipJSONSpace(src, elEnd)
		if pos >= n {
			return false
		}
		if src[pos] == ',' {
			pos = skipJSONSpace(src, pos+1)
			if pos >= n {
				return false
			}
			continue
		}
		if src[pos] == ']' {
			pos = skipJSONSpace(src, pos+1)
			return pos == n
		}
		return false
	}
}

func ScanArraySpans(src []byte, dst []Span) (count int, overflow bool, ok bool) {
	n := len(src)
	pos := skipJSONSpace(src, 0)
	if pos >= n || src[pos] != '[' {
		return 0, false, false
	}
	pos = skipJSONSpace(src, pos+1)
	if pos >= n {
		return 0, false, false
	}
	if src[pos] == ']' {
		pos = skipJSONSpace(src, pos+1)
		return 0, false, pos == n
	}
	for {
		elStart := pos
		elEnd, valid := skipJSONValue(src, elStart)
		if !valid {
			return 0, false, false
		}
		if count < len(dst) {
			dst[count] = Span{Start: elStart, End: elEnd}
			count++
		} else {
			overflow = true
		}
		pos = skipJSONSpace(src, elEnd)
		if pos >= n {
			return 0, false, false
		}
		if src[pos] == ',' {
			pos = skipJSONSpace(src, pos+1)
			if pos >= n {
				return 0, false, false
			}
			continue
		}
		if src[pos] == ']' {
			pos = skipJSONSpace(src, pos+1)
			return count, overflow, pos == n
		}
		return 0, false, false
	}
}

func ParseTopLevelObjectBuf(src []byte, backing []TopLevelField) (TopLevelObject, bool) {
	n := len(src)
	pos := skipJSONSpace(src, 0)
	if pos >= n || src[pos] != '{' {
		return TopLevelObject{}, false
	}
	openIdx := pos
	pos = skipJSONSpace(src, pos+1)
	if pos >= n {
		return TopLevelObject{}, false
	}
	fields := backing[:0]
	if src[pos] == '}' {
		closeIdx := pos
		pos = skipJSONSpace(src, pos+1)
		if pos != n {
			return TopLevelObject{}, false
		}
		return TopLevelObject{Src: src, Open: openIdx, Close: closeIdx, Fields: fields}, true
	}
	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, ok := scanJSONStringMeta(src, pos)
		if !ok {
			return TopLevelObject{}, false
		}
		pos = skipJSONSpace(src, keyEnd)
		if pos >= n || src[pos] != ':' {
			return TopLevelObject{}, false
		}
		valStart := skipJSONSpace(src, pos+1)
		valEnd, ok := skipJSONValue(src, valStart)
		if !ok {
			return TopLevelObject{}, false
		}
		fields = append(fields, TopLevelField{
			KeyStart:    keyStart,
			KeyEnd:      keyEnd,
			ValStart:    valStart,
			ValEnd:      valEnd,
			HasEscape:   hasEsc,
			HasNonASCII: hasNonASCII,
		})
		pos = skipJSONSpace(src, valEnd)
		if pos >= n {
			return TopLevelObject{}, false
		}
		if src[pos] == ',' {
			pos = skipJSONSpace(src, pos+1)
			if pos >= n {
				return TopLevelObject{}, false
			}
			continue
		}
		if src[pos] == '}' {
			closeIdx := pos
			pos = skipJSONSpace(src, pos+1)
			if pos != n {
				return TopLevelObject{}, false
			}
			return TopLevelObject{Src: src, Open: openIdx, Close: closeIdx, Fields: fields}, true
		}
		return TopLevelObject{}, false
	}
}

func (o TopLevelObject) Splice(ops ...SpliceOp) []byte {
	if len(ops) == 0 {
		return o.Src
	}
	extra := 16
	for i := range ops {
		op := &ops[i]
		if op.Kind == SpliceSetExact || op.Kind == SpliceSetFolded || op.Kind == SpliceReplaceIndex {
			extra += len(op.Key) + len(op.RawValue) + 6
		}
	}
	out := make([]byte, 0, len(o.Src)+extra)
	out = append(out, '{')

	var emittedStack [8]bool
	var emitted []bool
	if len(ops) <= len(emittedStack) {
		emitted = emittedStack[:len(ops)]
	} else {
		emitted = make([]bool, len(ops))
	}

	wrote := false
	for idx := range o.Fields {
		f := &o.Fields[idx]
		matchedOp := -1
		for oi := range ops {
			op := &ops[oi]
			switch op.Kind {
			case SpliceSetExact, SpliceDeleteExact:
				if f.KeyEquals(o.Src, op.Key) {
					matchedOp = oi
				}
			case SpliceSetFolded, SpliceDeleteFolded:
				if f.KeyEqualFold(o.Src, op.Key) {
					matchedOp = oi
				}
			case SpliceDeleteIndex, SpliceReplaceIndex:
				if idx == op.Index {
					matchedOp = oi
				}
			}
			if matchedOp >= 0 {
				break
			}
		}

		if matchedOp < 0 {
			if wrote {
				out = append(out, ',')
			}
			out = append(out, o.Src[f.KeyStart:f.ValEnd]...)
			wrote = true
			continue
		}

		op := &ops[matchedOp]
		switch op.Kind {
		case SpliceDeleteExact, SpliceDeleteFolded, SpliceDeleteIndex:
		case SpliceSetExact, SpliceSetFolded, SpliceReplaceIndex:
			if !emitted[matchedOp] {
				if wrote {
					out = append(out, ',')
				}
				out = AppendJSONString(out, op.Key)
				out = append(out, ':')
				out = append(out, op.RawValue...)
				wrote = true
				emitted[matchedOp] = true
			}
		}
	}

	for oi := range ops {
		if emitted[oi] {
			continue
		}
		op := &ops[oi]
		if op.Kind == SpliceSetExact || op.Kind == SpliceSetFolded {
			if wrote {
				out = append(out, ',')
			}
			out = AppendJSONString(out, op.Key)
			out = append(out, ':')
			out = append(out, op.RawValue...)
			wrote = true
		}
	}

	out = append(out, '}')
	return out
}

func ScanArraySpansBuf(src []byte, backing []Span) ([]Span, bool) {
	n := len(src)
	pos := skipJSONSpace(src, 0)
	if pos >= n || src[pos] != '[' {
		return nil, false
	}
	pos = skipJSONSpace(src, pos+1)
	if pos >= n {
		return nil, false
	}
	spans := backing[:0]
	if src[pos] == ']' {
		pos = skipJSONSpace(src, pos+1)
		return spans, pos == n
	}
	for {
		elStart := pos
		elEnd, ok := skipJSONValue(src, elStart)
		if !ok {
			return nil, false
		}
		spans = append(spans, Span{Start: elStart, End: elEnd})
		pos = skipJSONSpace(src, elEnd)
		if pos >= n {
			return nil, false
		}
		if src[pos] == ',' {
			pos = skipJSONSpace(src, pos+1)
			if pos >= n {
				return nil, false
			}
			continue
		}
		if src[pos] == ']' {
			pos = skipJSONSpace(src, pos+1)
			return spans, pos == n
		}
		return nil, false
	}
}

func ForEachArrayElement(src []byte, fn func(elem []byte) bool) bool {
	n := len(src)
	pos := skipJSONSpace(src, 0)
	if pos >= n || src[pos] != '[' {
		return false
	}
	pos = skipJSONSpace(src, pos+1)
	if pos >= n {
		return false
	}
	if src[pos] == ']' {
		return skipJSONSpace(src, pos+1) == n
	}
	for {
		elStart := pos
		elEnd, ok := skipJSONValue(src, elStart)
		if !ok {
			return false
		}
		if fn(src[elStart:elEnd]) {
			return true
		}
		pos = skipJSONSpace(src, elEnd)
		if pos >= n {
			return false
		}
		if src[pos] == ',' {
			pos = skipJSONSpace(src, pos+1)
			if pos >= n {
				return false
			}
			continue
		}
		if src[pos] == ']' {
			return skipJSONSpace(src, pos+1) == n
		}
		return false
	}
}

func DecodeJSONStringValue(raw []byte) (unquoted []byte, hasEscape bool, ok bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return nil, false, false
	}
	end, hasEsc, _, valid := scanJSONStringMeta(raw, 0)
	if !valid || end != len(raw) {
		return nil, false, false
	}
	return raw[1 : len(raw)-1], hasEsc, true
}

func JSONStringEquals(raw []byte, want string) bool {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false
	}
	if bytes.IndexByte(raw[1:len(raw)-1], '\\') < 0 {
		return string(raw[1:len(raw)-1]) == want
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return false
	}
	return s == want
}

func JSONStringEqualFold(raw []byte, asciiLowerTarget string) bool {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		nonASCII := false
		for i := range len(inner) {
			if inner[i] >= 0x80 {
				nonASCII = true
				break
			}
		}
		if !nonASCII {
			return equalFoldASCIIBytes(inner, asciiLowerTarget)
		}
		return strings.EqualFold(string(inner), asciiLowerTarget)
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return false
	}
	return strings.EqualFold(s, asciiLowerTarget)
}

func parseHex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var r rune
	for i := range 4 {
		c := b[i]
		var v rune
		switch {
		case c >= '0' && c <= '9':
			v = rune(c - '0')
		case c >= 'a' && c <= 'f':
			v = rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v = rune(c-'A') + 10
		default:
			return 0, false
		}
		r = (r << 4) | v
	}
	return r, true
}

func ScanJSONStringDecodedLen(b []byte, pos int) (end int, decodedLen int, ok bool) {
	n := len(b)
	if pos >= n || b[pos] != '"' {
		return 0, 0, false
	}
	i := pos + 1
	escapeDelta := 0
	hasNonASCII := false
	for i+8 <= n {
		w := binary.LittleEndian.Uint64(b[i:])
		if w&0x8080808080808080 != 0 {
			hasNonASCII = true
		}
		q := w ^ 0x2222222222222222
		s := w ^ 0x5c5c5c5c5c5c5c5c
		mask := (((w - 0x2020202020202020) & ^w) |
			((q - 0x0101010101010101) & ^q) |
			((s - 0x0101010101010101) & ^s)) & 0x8080808080808080
		if mask == 0 {
			i += 8
			continue
		}
		i += bits.TrailingZeros64(mask) >> 3
		c := b[i]
		if c == '"' {
			if !hasNonASCII || utf8.Valid(b[pos+1:i]) {
				return i + 1, i - (pos + 1) - escapeDelta, true
			}
			dlen, dok := JSONStringDecodedLen(b[pos : i+1])
			return i + 1, dlen, dok
		}
		if c == '\\' {
			if i+1 >= n {
				return 0, 0, false
			}
			switch b[i+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				escapeDelta++
				i += 2
			case 'u':
				if i+6 > n {
					return 0, 0, false
				}
				r1, hexOK := parseHex4(b[i+2 : i+6])
				if !hexOK {
					return 0, 0, false
				}
				i += 6
				if utf16.IsSurrogate(r1) {
					if i+6 <= n && b[i] == '\\' && b[i+1] == 'u' {
						if r2, hexOK2 := parseHex4(b[i+2 : i+6]); hexOK2 {
							if dec := utf16.DecodeRune(r1, r2); dec != utf8.RuneError {
								escapeDelta += 12 - utf8.RuneLen(dec)
								i += 6
								continue
							}
						}
					}
					escapeDelta += 6 - utf8.RuneLen(utf8.RuneError)
					continue
				}
				escapeDelta += 6 - utf8.RuneLen(r1)
			default:
				return 0, 0, false
			}
			continue
		}
		return 0, 0, false
	}
	for i < n {
		c := b[i]
		if c >= 0x80 {
			hasNonASCII = true
			i++
			continue
		}
		if jsonStrStop[c] == 0 {
			i++
			continue
		}
		if c == '"' {
			if !hasNonASCII || utf8.Valid(b[pos+1:i]) {
				return i + 1, i - (pos + 1) - escapeDelta, true
			}
			dlen, dok := JSONStringDecodedLen(b[pos : i+1])
			return i + 1, dlen, dok
		}
		if c == '\\' {
			if i+1 >= n {
				return 0, 0, false
			}
			switch b[i+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				escapeDelta++
				i += 2
			case 'u':
				if i+6 > n {
					return 0, 0, false
				}
				r1, hexOK := parseHex4(b[i+2 : i+6])
				if !hexOK {
					return 0, 0, false
				}
				i += 6
				if utf16.IsSurrogate(r1) {
					if i+6 <= n && b[i] == '\\' && b[i+1] == 'u' {
						if r2, hexOK2 := parseHex4(b[i+2 : i+6]); hexOK2 {
							if dec := utf16.DecodeRune(r1, r2); dec != utf8.RuneError {
								escapeDelta += 12 - utf8.RuneLen(dec)
								i += 6
								continue
							}
						}
					}
					escapeDelta += 6 - utf8.RuneLen(utf8.RuneError)
					continue
				}
				escapeDelta += 6 - utf8.RuneLen(r1)
			default:
				return 0, 0, false
			}
			continue
		}
		return 0, 0, false
	}
	return 0, 0, false
}

func WriteUnescapedJSONString(dst *strings.Builder, raw []byte, maxLen int) bool {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false
	}
	if maxLen > 0 && dst.Len() >= maxLen {
		return true
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		if utf8.Valid(inner) {
			if maxLen > 0 {
				rem := maxLen - dst.Len()
				if len(inner) > rem {
					inner = inner[:rem]
				}
			}
			dst.Write(inner)
			return true
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return false
		}
		if maxLen > 0 {
			rem := maxLen - dst.Len()
			if len(s) > rem {
				s = s[:rem]
			}
		}
		dst.WriteString(s)
		return true
	}
	n := len(inner)
	var runeBuf [utf8.UTFMax]byte
	for i := 0; i < n; {
		if maxLen > 0 && dst.Len() >= maxLen {
			return true
		}
		bs := bytes.IndexByte(inner[i:], '\\')
		var plainEnd int
		if bs < 0 {
			plainEnd = n
		} else {
			plainEnd = i + bs
		}
		if plainEnd > i {
			chunk := inner[i:plainEnd]
			if utf8.Valid(chunk) {
				if maxLen > 0 {
					rem := maxLen - dst.Len()
					if len(chunk) > rem {
						chunk = chunk[:rem]
					}
				}
				dst.Write(chunk)
			} else {
				for j := 0; j < len(chunk); {
					if maxLen > 0 && dst.Len() >= maxLen {
						return true
					}
					r, sz := utf8.DecodeRune(chunk[j:])
					if r == utf8.RuneError && sz == 1 {
						rn := utf8.EncodeRune(runeBuf[:], utf8.RuneError)
						if maxLen > 0 {
							rem := maxLen - dst.Len()
							if rn > rem {
								rn = rem
							}
						}
						dst.Write(runeBuf[:rn])
						j++
						continue
					}
					part := chunk[j : j+sz]
					if maxLen > 0 {
						rem := maxLen - dst.Len()
						if len(part) > rem {
							part = part[:rem]
						}
					}
					dst.Write(part)
					j += sz
				}
			}
			i = plainEnd
			if i >= n || (maxLen > 0 && dst.Len() >= maxLen) {
				return true
			}
		}
		if i+1 >= n {
			return false
		}
		switch inner[i+1] {
		case '"', '\\', '/':
			dst.WriteByte(inner[i+1])
			i += 2
		case 'b':
			dst.WriteByte('\b')
			i += 2
		case 'f':
			dst.WriteByte('\f')
			i += 2
		case 'n':
			dst.WriteByte('\n')
			i += 2
		case 'r':
			dst.WriteByte('\r')
			i += 2
		case 't':
			dst.WriteByte('\t')
			i += 2
		case 'u':
			if i+6 > n {
				return false
			}
			r1, ok := parseHex4(inner[i+2 : i+6])
			if !ok {
				return false
			}
			i += 6
			r := r1
			if utf16.IsSurrogate(r1) {
				r = utf8.RuneError
				if i+6 <= n && inner[i] == '\\' && inner[i+1] == 'u' {
					if r2, ok2 := parseHex4(inner[i+2 : i+6]); ok2 {
						if dec := utf16.DecodeRune(r1, r2); dec != utf8.RuneError {
							r = dec
							i += 6
						}
					}
				}
			}
			rn := utf8.EncodeRune(runeBuf[:], r)
			if maxLen > 0 {
				rem := maxLen - dst.Len()
				if rn > rem {
					rn = rem
				}
			}
			dst.Write(runeBuf[:rn])
		default:
			return false
		}
	}
	return true
}

func JSONStringDecodedLen(raw []byte) (int, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return 0, false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		if utf8.Valid(inner) {
			return len(inner), true
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, false
		}
		return len(s), true
	}
	n := len(inner)
	outLen := 0
	for i := 0; i < n; {
		c := inner[i]
		if c < 0x20 {
			return 0, false
		}
		if c == '\\' {
			if i+1 >= n {
				return 0, false
			}
			switch inner[i+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				outLen++
				i += 2
			case 'u':
				if i+6 > n {
					return 0, false
				}
				r1, ok := parseHex4(inner[i+2 : i+6])
				if !ok {
					return 0, false
				}
				i += 6
				if utf16.IsSurrogate(r1) {
					if i+6 <= n && inner[i] == '\\' && inner[i+1] == 'u' {
						if r2, ok2 := parseHex4(inner[i+2 : i+6]); ok2 {
							dec := utf16.DecodeRune(r1, r2)
							if dec != utf8.RuneError {
								outLen += utf8.RuneLen(dec)
								i += 6
								continue
							}
						}
					}
					outLen += utf8.RuneLen(utf8.RuneError)
					continue
				}
				outLen += utf8.RuneLen(r1)
			default:
				return 0, false
			}
			continue
		}
		if c < 0x80 {
			outLen++
			i++
			continue
		}
		r, sz := utf8.DecodeRune(inner[i:])
		if r == utf8.RuneError && sz == 1 {
			outLen += utf8.RuneLen(utf8.RuneError)
			i++
			continue
		}
		outLen += sz
		i += sz
	}
	return outLen, true
}

func AppendUnescapedJSONString(dst []byte, raw []byte, maxLen int) ([]byte, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return dst, false
	}
	inner := raw[1 : len(raw)-1]
	if maxLen > 0 && len(dst) >= maxLen {
		return dst, true
	}
	if bytes.IndexByte(inner, '\\') < 0 {
		if utf8.Valid(inner) {
			if maxLen > 0 {
				rem := maxLen - len(dst)
				if len(inner) > rem {
					inner = inner[:rem]
				}
			}
			return append(dst, inner...), true
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return dst, false
		}
		if maxLen > 0 {
			rem := maxLen - len(dst)
			if len(s) > rem {
				s = s[:rem]
			}
		}
		return append(dst, s...), true
	}
	n := len(inner)
	var runeBuf [utf8.UTFMax]byte
	for i := 0; i < n; {
		if maxLen > 0 && len(dst) >= maxLen {
			return dst, true
		}
		c := inner[i]
		if c < 0x20 {
			return dst, false
		}
		if c == '\\' {
			if i+1 >= n {
				return dst, false
			}
			switch inner[i+1] {
			case '"', '\\', '/':
				dst = append(dst, inner[i+1])
				i += 2
			case 'b':
				dst = append(dst, '\b')
				i += 2
			case 'f':
				dst = append(dst, '\f')
				i += 2
			case 'n':
				dst = append(dst, '\n')
				i += 2
			case 'r':
				dst = append(dst, '\r')
				i += 2
			case 't':
				dst = append(dst, '\t')
				i += 2
			case 'u':
				if i+6 > n {
					return dst, false
				}
				r1, ok := parseHex4(inner[i+2 : i+6])
				if !ok {
					return dst, false
				}
				i += 6
				r := r1
				if utf16.IsSurrogate(r1) {
					r = utf8.RuneError
					if i+6 <= n && inner[i] == '\\' && inner[i+1] == 'u' {
						if r2, ok2 := parseHex4(inner[i+2 : i+6]); ok2 {
							if dec := utf16.DecodeRune(r1, r2); dec != utf8.RuneError {
								r = dec
								i += 6
							}
						}
					}
				}
				rn := utf8.EncodeRune(runeBuf[:], r)
				if maxLen > 0 {
					rem := maxLen - len(dst)
					if rn > rem {
						rn = rem
					}
				}
				dst = append(dst, runeBuf[:rn]...)
			default:
				return dst, false
			}
			continue
		}
		if c < 0x80 {
			start := i
			i++
			for i < n && inner[i] >= 0x20 && inner[i] < 0x80 && inner[i] != '\\' {
				i++
			}
			chunk := inner[start:i]
			if maxLen > 0 {
				rem := maxLen - len(dst)
				if len(chunk) > rem {
					chunk = chunk[:rem]
				}
			}
			dst = append(dst, chunk...)
			continue
		}
		r, sz := utf8.DecodeRune(inner[i:])
		if r == utf8.RuneError && sz == 1 {
			rn := utf8.EncodeRune(runeBuf[:], utf8.RuneError)
			if maxLen > 0 {
				rem := maxLen - len(dst)
				if rn > rem {
					rn = rem
				}
			}
			dst = append(dst, runeBuf[:rn]...)
			i++
			continue
		}
		chunk := inner[i : i+sz]
		if maxLen > 0 {
			rem := maxLen - len(dst)
			if len(chunk) > rem {
				chunk = chunk[:rem]
			}
		}
		dst = append(dst, chunk...)
		i += sz
	}
	return dst, true
}

func AppendJSONString(dst []byte, s string) []byte {
	simple := true
	for i := range len(s) {
		c := s[i]
		if c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			simple = false
			break
		}
	}
	if simple {
		dst = append(dst, '"')
		dst = append(dst, s...)
		dst = append(dst, '"')
		return dst
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return append(dst, b...)
}

func equalFoldASCIIBytes(b []byte, lowerTarget string) bool {
	if len(b) != len(lowerTarget) {
		return false
	}
	for i := range len(b) {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerTarget[i] {
			return false
		}
	}
	return true
}

func skipJSONSpace(b []byte, pos int) int {
	for pos < len(b) {
		c := b[pos]
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			break
		}
		pos++
	}
	return pos
}

func scanJSONStringMeta(b []byte, pos int) (end int, hasEscape bool, hasNonASCII bool, ok bool) {
	n := len(b)
	if pos >= n || b[pos] != '"' {
		return 0, false, false, false
	}
	i := pos + 1
	for i < n {
		c := b[i]
		if c >= 0x80 {
			hasNonASCII = true
			i++
			continue
		}
		if jsonStrStop[c] == 0 {
			i++
			continue
		}
		if c == '"' {
			return i + 1, hasEscape, hasNonASCII, true
		}
		if c == '\\' {
			hasEscape = true
			if i+1 >= n {
				return 0, false, false, false
			}
			switch b[i+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i += 2
			case 'u':
				if i+6 > n || !jsonHexDigit[b[i+2]] || !jsonHexDigit[b[i+3]] || !jsonHexDigit[b[i+4]] || !jsonHexDigit[b[i+5]] {
					return 0, false, false, false
				}
				i += 6
			default:
				return 0, false, false, false
			}
			continue
		}
		return 0, false, false, false
	}
	return 0, false, false, false
}

func skipJSONString(b []byte, pos int) (int, bool) {
	n := len(b)
	if pos >= n || b[pos] != '"' {
		return 0, false
	}
	i := pos + 1
	for i+8 <= n {
		w := binary.LittleEndian.Uint64(b[i:])
		q := w ^ 0x2222222222222222
		s := w ^ 0x5c5c5c5c5c5c5c5c
		mask := (((w - 0x2020202020202020) & ^w) |
			((q - 0x0101010101010101) & ^q) |
			((s - 0x0101010101010101) & ^s)) & 0x8080808080808080
		if mask == 0 {
			i += 8
			continue
		}
		i += bits.TrailingZeros64(mask) >> 3
		c := b[i]
		if c == '"' {
			return i + 1, true
		}
		if c == '\\' {
			if i+1 >= n {
				return 0, false
			}
			switch b[i+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i += 2
			case 'u':
				if i+6 > n || !jsonHexDigit[b[i+2]] || !jsonHexDigit[b[i+3]] || !jsonHexDigit[b[i+4]] || !jsonHexDigit[b[i+5]] {
					return 0, false
				}
				i += 6
			default:
				return 0, false
			}
			continue
		}
		return 0, false
	}
	for i < n {
		c := b[i]
		if jsonStrStop[c] == 0 {
			i++
			continue
		}
		if c == '"' {
			return i + 1, true
		}
		if c == '\\' {
			if i+1 >= n {
				return 0, false
			}
			switch b[i+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i += 2
			case 'u':
				if i+6 > n || !jsonHexDigit[b[i+2]] || !jsonHexDigit[b[i+3]] || !jsonHexDigit[b[i+4]] || !jsonHexDigit[b[i+5]] {
					return 0, false
				}
				i += 6
			default:
				return 0, false
			}
			continue
		}
		return 0, false
	}
	return 0, false
}

func skipJSONNumber(b []byte, pos int) (int, bool) {
	n := len(b)
	i := pos
	if i >= n {
		return 0, false
	}
	if b[i] == '-' {
		i++
		if i >= n {
			return 0, false
		}
	}
	switch {
	case b[i] == '0':
		i++
		if i < n && b[i] >= '0' && b[i] <= '9' {
			return 0, false
		}
	case b[i] >= '1' && b[i] <= '9':
		i++
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	default:
		return 0, false
	}
	if i < n && b[i] == '.' {
		i++
		fracStart := i
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
		if i == fracStart {
			return 0, false
		}
	}
	if i < n && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < n && (b[i] == '+' || b[i] == '-') {
			i++
		}
		expStart := i
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
		if i == expStart {
			return 0, false
		}
	}
	return i, true
}

func skipJSONValue(b []byte, pos int) (int, bool) {
	n := len(b)
	if pos >= n {
		return 0, false
	}
	switch b[pos] {
	case '"':
		return skipJSONString(b, pos)
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return skipJSONNumber(b, pos)
	case 't':
		if pos+4 <= n && b[pos+1] == 'r' && b[pos+2] == 'u' && b[pos+3] == 'e' {
			return pos + 4, true
		}
		return 0, false
	case 'f':
		if pos+5 <= n && b[pos+1] == 'a' && b[pos+2] == 'l' && b[pos+3] == 's' && b[pos+4] == 'e' {
			return pos + 5, true
		}
		return 0, false
	case 'n':
		if pos+4 <= n && b[pos+1] == 'u' && b[pos+2] == 'l' && b[pos+3] == 'l' {
			return pos + 4, true
		}
		return 0, false
	case '{', '[':
	default:
		return 0, false
	}

	var stackArr [16]uint64
	stack := stackArr[:]
	depth := 0

	for {
		if pos >= n {
			return 0, false
		}
		switch b[pos] {
		case '{':
			pos = skipJSONSpace(b, pos+1)
			if pos >= n {
				return 0, false
			}
			if b[pos] == '}' {
				pos++
			} else {
				if depth >= maxJSONDepth {
					return 0, false
				}
				word := depth >> 6
				if word >= len(stack) {
					grown := make([]uint64, len(stack)*2)
					copy(grown, stack)
					stack = grown
				}
				stack[word] |= uint64(1) << (uint(depth) & 63)
				depth++

				var ok bool
				pos, ok = skipJSONString(b, pos)
				if !ok {
					return 0, false
				}
				pos = skipJSONSpace(b, pos)
				if pos >= n || b[pos] != ':' {
					return 0, false
				}
				pos = skipJSONSpace(b, pos+1)
				continue
			}
		case '[':
			pos = skipJSONSpace(b, pos+1)
			if pos >= n {
				return 0, false
			}
			if b[pos] == ']' {
				pos++
			} else {
				if depth >= maxJSONDepth {
					return 0, false
				}
				word := depth >> 6
				if word >= len(stack) {
					grown := make([]uint64, len(stack)*2)
					copy(grown, stack)
					stack = grown
				}
				stack[word] &^= uint64(1) << (uint(depth) & 63)
				depth++
				continue
			}
		case '"':
			var ok bool
			pos, ok = skipJSONString(b, pos)
			if !ok {
				return 0, false
			}
		case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			var ok bool
			pos, ok = skipJSONNumber(b, pos)
			if !ok {
				return 0, false
			}
		case 't':
			if pos+4 > n || b[pos+1] != 'r' || b[pos+2] != 'u' || b[pos+3] != 'e' {
				return 0, false
			}
			pos += 4
		case 'f':
			if pos+5 > n || b[pos+1] != 'a' || b[pos+2] != 'l' || b[pos+3] != 's' || b[pos+4] != 'e' {
				return 0, false
			}
			pos += 5
		case 'n':
			if pos+4 > n || b[pos+1] != 'u' || b[pos+2] != 'l' || b[pos+3] != 'l' {
				return 0, false
			}
			pos += 4
		default:
			return 0, false
		}

		for {
			if depth == 0 {
				return pos, true
			}
			pos = skipJSONSpace(b, pos)
			if pos >= n {
				return 0, false
			}
			d := depth - 1
			isObj := (stack[d>>6] & (uint64(1) << (uint(d) & 63))) != 0
			if isObj {
				switch b[pos] {
				case ',':
					pos = skipJSONSpace(b, pos+1)
					var ok bool
					pos, ok = skipJSONString(b, pos)
					if !ok {
						return 0, false
					}
					pos = skipJSONSpace(b, pos)
					if pos >= n || b[pos] != ':' {
						return 0, false
					}
					pos = skipJSONSpace(b, pos+1)
				case '}':
					pos++
					depth--
					continue
				default:
					return 0, false
				}
			} else {
				switch b[pos] {
				case ',':
					pos = skipJSONSpace(b, pos+1)
				case ']':
					pos++
					depth--
					continue
				default:
					return 0, false
				}
			}
			break
		}
	}
}
