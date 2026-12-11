package wire

import (
	"bytes"
	"encoding/json"
	"strings"
)

const maxJSONDepth = 10000

// jsonStrStop[c] != 0 for bytes that terminate or require special handling inside a JSON string:
// control characters (< 0x20), closing quote '"', and backslash '\\'.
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

// Span is a [Start, End) raw byte offset range inside a JSON buffer.
type Span struct {
	Start int
	End   int
}

// TopLevelField records the raw byte spans of one key/value member of a JSON object.
type TopLevelField struct {
	KeyStart    int
	KeyEnd      int
	ValStart    int
	ValEnd      int
	HasEscape   bool
	HasNonASCII bool
}

// ValRaw returns the raw JSON value slice without copying.
func (f TopLevelField) ValRaw(src []byte) []byte {
	return src[f.ValStart:f.ValEnd]
}

// KeyEquals reports whether the decoded key equals target (zero-alloc when unescaped).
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

// KeyEqualFold reports whether strings.EqualFold(decodedKey, asciiLowerTarget) is true.
// asciiLowerTarget must be pure lowercase ASCII.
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

// TopLevelObject holds the top-level member spans of a validated single JSON object.
type TopLevelObject struct {
	Src    []byte
	Open   int
	Close  int
	Fields []TopLevelField
}

// SpliceOpKind specifies how Splice transforms matching top-level fields.
type SpliceOpKind uint8

const (
	SpliceSetExact SpliceOpKind = iota
	SpliceSetFolded
	SpliceDeleteExact
	SpliceDeleteFolded
	SpliceDeleteIndex
	SpliceReplaceIndex
)

// SpliceOp describes a single top-level field mutation applied by TopLevelObject.Splice.
// For Folded ops, Key must be pure lowercase ASCII.
type SpliceOp struct {
	Kind     SpliceOpKind
	Index    int
	Key      string
	RawValue []byte
}

// ParseTopLevelObject validates that src is a single RFC 8259 JSON object and indexes its top-level spans.
func ParseTopLevelObject(src []byte) (TopLevelObject, bool) {
	return ParseTopLevelObjectBuf(src, make([]TopLevelField, 0, 12))
}

// ScanTopLevelFields validates that src is a single RFC 8259 JSON object and writes its top-level
// field spans into dst without escaping dst to the heap. If the object has more than len(dst)
// fields, overflow is true (and ok still reflects full JSON validity); callers can then fall back
// to ParseTopLevelObject.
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
			continue
		}
		if src[pos] == '}' {
			pos = skipJSONSpace(src, pos+1)
			return count, overflow, pos == n
		}
		return 0, false, false
	}
}

// VisitArraySpans validates that src is a single JSON array and invokes fn with each element's
// [start, end) byte span inside src without allocating. Returning false from fn stops early
// (returning true because scanning stopped cleanly before end).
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
			continue
		}
		if src[pos] == ']' {
			pos = skipJSONSpace(src, pos+1)
			return pos == n
		}
		return false
	}
}

// ScanArraySpans validates that src is a single JSON array and writes element spans into dst
// without escaping dst to the heap.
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
			continue
		}
		if src[pos] == ']' {
			pos = skipJSONSpace(src, pos+1)
			return count, overflow, pos == n
		}
		return 0, false, false
	}
}

// ParseTopLevelObjectBuf is like ParseTopLevelObject, appending fields into backing to avoid heap allocations.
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

// Splice applies top-level field mutations while copying untouched field bytes verbatim.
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
			// Drop this field.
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

// ScanArraySpansBuf validates that src is a single JSON array and returns raw element spans.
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
			continue
		}
		if src[pos] == ']' {
			pos = skipJSONSpace(src, pos+1)
			return spans, pos == n
		}
		return nil, false
	}
}

// ForEachArrayElement iterates elements of a JSON array, stopping early if fn returns true.
// Returns false only if a syntax error is encountered before stopping.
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
			continue
		}
		if src[pos] == ']' {
			return skipJSONSpace(src, pos+1) == n
		}
		return false
	}
}

// DecodeJSONStringValue returns the unquoted string value of a raw JSON string token.
// On unescaped strings it returns a zero-copy subslice with hasEscape=false.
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

// JSONStringEquals reports whether a raw JSON string token decodes to want (zero-alloc when unescaped).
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

// AppendJSONString appends s encoded as a JSON string without HTML escaping.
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
	for i < n {
		for i+4 <= n && jsonStrStop[b[i]]|jsonStrStop[b[i+1]]|jsonStrStop[b[i+2]]|jsonStrStop[b[i+3]] == 0 {
			i += 4
		}
		if i >= n {
			return 0, false
		}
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
