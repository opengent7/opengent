package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
)

// Rejects duplicate or non-canonical EqualFold keys to prevent Go encoding/json vs case-sensitive upstream parser differentials.
var ErrAmbiguousRequestJSON = errors.New("ambiguous or non-canonical JSON fields")

// Internal sentinel: malformed JSON defers to downstream ReadRequestMeta for a 400 response.
var errMalformedJSON = errors.New("malformed json")

const maxStrictInspectDepth = 16

type topInspectMode uint8

const (
	topInspectNone topInspectMode = iota
	topInspectObject
	topInspectArrayOrObject
)

// Maps strings to a canonical Unicode SimpleFold representative (lowercase ASCII for ASCII
// and ASCII-folding runes like U+017F -> 's', U+212A -> 'k'; minimum SimpleFold rune otherwise)
// so foldCanonical(a) == foldCanonical(b) <=> strings.EqualFold(a, b).
func foldCanonical(s string) string {
	asciiLower := true
	for i := range len(s) {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || c >= 0x80 {
			asciiLower = false
			break
		}
	}
	if asciiLower {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0 && r < 128 {
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
			b.WriteRune(r)
			continue
		}
		minR := r
		for cur := unicode.SimpleFold(r); cur != r; cur = unicode.SimpleFold(cur) {
			if cur < minR {
				minR = cur
			}
		}
		if minR >= 'A' && minR <= 'Z' {
			minR += 'a' - 'A'
		}
		b.WriteRune(minR)
	}
	return b.String()
}

func classifyProtocolTopKey(proto Protocol, folded []byte) (isProto bool, mode topInspectMode) {
	switch string(folded) {
	case "model", "stream", "previous_response_id", "conversation", "store",
		"max_tokens", "max_completion_tokens", "max_output_tokens",
		"reasoning_effort", "instructions":
		return true, topInspectNone
	case "thinking", "output_config", "reasoning", "stream_options":
		return true, topInspectObject
	case "tools", "functions":
		return true, topInspectArrayOrObject
	case "system":
		if proto == Anthropic {
			return true, topInspectArrayOrObject
		}
		return true, topInspectNone
	case "messages":
		if proto == Anthropic || proto == Chat {
			return true, topInspectArrayOrObject
		}
		return true, topInspectNone
	case "input":
		if proto == Responses {
			return true, topInspectArrayOrObject
		}
		return true, topInspectNone
	case "contents":
		if proto == Gemini {
			return true, topInspectArrayOrObject
		}
		return false, topInspectNone
	}
	return false, topInspectNone
}

// Checked only inside protocol containers (never tool_use.input/metadata/schemas) to avoid rejecting user tool payloads.
func classifyStructuralSubKey(folded []byte) (bit uint32, recurse bool) {
	switch string(folded) {
	case "type":
		return 1 << 0, false
	case "text":
		return 1 << 1, false
	case "content":
		return 1 << 2, true
	case "output":
		return 1 << 3, true
	case "arguments":
		return 1 << 4, false
	case "function":
		return 1 << 5, true
	case "tool_calls":
		return 1 << 6, true
	case "tools":
		return 1 << 7, true
	case "budget_tokens":
		return 1 << 8, false
	case "effort":
		return 1 << 9, false
	case "image_url":
		return 1 << 10, false
	case "role":
		return 1 << 11, false
	case "input":
		return 1 << 12, false
	case "name":
		return 1 << 13, false
	case "parameters":
		return 1 << 14, false
	case "input_schema":
		return 1 << 15, false
	case "include_usage":
		return 1 << 16, false
	case "source":
		return 1 << 17, true
	case "data":
		return 1 << 18, false
	}
	return 0, false
}

// scanStrictKey scans a JSON object key starting at body[pos] without allocating on pure lowercase ASCII keys.
func scanStrictKey(body []byte, pos int) (end int, folded []byte, isCanonical bool, ok bool) {
	keyEnd, hasEsc, hasNonASCII, valid := scanJSONStringMeta(body, pos)
	if !valid {
		return 0, nil, false, false
	}
	if !hasEsc && !hasNonASCII {
		raw := body[pos+1 : keyEnd-1]
		hasUpper := false
		for i := range len(raw) {
			if raw[i] >= 'A' && raw[i] <= 'Z' {
				hasUpper = true
				break
			}
		}
		if !hasUpper {
			return keyEnd, raw, true, true
		}
		fc := foldCanonical(string(raw))
		return keyEnd, []byte(fc), false, true
	}
	var keyStr string
	if !hasEsc {
		keyStr = string(body[pos+1 : keyEnd-1])
	} else if json.Unmarshal(body[pos:keyEnd], &keyStr) != nil {
		return 0, nil, false, false
	}
	fc := foldCanonical(keyStr)
	return keyEnd, []byte(fc), keyStr == fc, true
}

// Rejects duplicate or EqualFold-aliased protocol keys before meter/policy/pii/translate; non-object/malformed JSON returns nil for meter's 400.
func RejectAmbiguousRequestKeys(proto Protocol, body []byte) error {
	n := len(body)
	pos := skipJSONSpace(body, 0)
	if pos >= n || body[pos] != '{' {
		return nil
	}
	pos = skipJSONSpace(body, pos+1)
	if pos >= n {
		return nil
	}
	if body[pos] == '}' {
		pos = skipJSONSpace(body, pos+1)
		if pos < n {
			return ErrAmbiguousRequestJSON
		}
		return nil
	}

	var seenArr [16][]byte
	seenN := 0
	var seenMap map[string]struct{}

	for {
		keyEnd, fcBytes, isCanon, ok := scanStrictKey(body, pos)
		if !ok {
			return nil
		}
		if seenMap == nil {
			for i := range seenN {
				if bytes.Equal(seenArr[i], fcBytes) {
					return ErrAmbiguousRequestJSON
				}
			}
			if seenN < len(seenArr) {
				seenArr[seenN] = fcBytes
				seenN++
			} else {
				seenMap = make(map[string]struct{}, 32)
				for i := range seenN {
					seenMap[string(seenArr[i])] = struct{}{}
				}
				seenMap[string(fcBytes)] = struct{}{}
			}
		} else {
			if _, dup := seenMap[string(fcBytes)]; dup {
				return ErrAmbiguousRequestJSON
			}
			seenMap[string(fcBytes)] = struct{}{}
		}

		isProto, mode := classifyProtocolTopKey(proto, fcBytes)
		if isProto && !isCanon {
			return ErrAmbiguousRequestJSON
		}

		pos = skipJSONSpace(body, keyEnd)
		if pos >= n || body[pos] != ':' {
			return nil
		}
		valPos := skipJSONSpace(body, pos+1)

		var err error
		switch mode {
		case topInspectObject:
			pos, err = inspectStrictObject(body, valPos, 1)
		case topInspectArrayOrObject:
			pos, err = inspectStrictArrayOrObject(body, valPos, 1)
		default:
			var validVal bool
			pos, validVal = skipJSONValue(body, valPos)
			if !validVal {
				return nil
			}
		}
		if err != nil {
			if errors.Is(err, errMalformedJSON) {
				return nil
			}
			return err
		}

		pos = skipJSONSpace(body, pos)
		if pos >= n {
			return nil
		}
		if body[pos] == ',' {
			pos = skipJSONSpace(body, pos+1)
			continue
		}
		if body[pos] == '}' {
			pos = skipJSONSpace(body, pos+1)
			if pos < n {
				return ErrAmbiguousRequestJSON
			}
			return nil
		}
		return nil
	}
}

func inspectStrictArrayOrObject(body []byte, pos int, depth int) (int, error) {
	if depth >= maxStrictInspectDepth {
		return 0, ErrAmbiguousRequestJSON
	}
	n := len(body)
	if pos >= n {
		return 0, errMalformedJSON
	}
	switch body[pos] {
	case '{':
		return inspectStrictObject(body, pos, depth)
	case '[':
		pos = skipJSONSpace(body, pos+1)
		if pos >= n {
			return 0, errMalformedJSON
		}
		if body[pos] == ']' {
			return pos + 1, nil
		}
		for {
			var err error
			pos, err = inspectStrictArrayOrObject(body, pos, depth+1)
			if err != nil {
				return 0, err
			}
			pos = skipJSONSpace(body, pos)
			if pos >= n {
				return 0, errMalformedJSON
			}
			if body[pos] == ',' {
				pos = skipJSONSpace(body, pos+1)
				continue
			}
			if body[pos] == ']' {
				return pos + 1, nil
			}
			return 0, errMalformedJSON
		}
	default:
		end, ok := skipJSONValue(body, pos)
		if !ok {
			return 0, errMalformedJSON
		}
		return end, nil
	}
}

func inspectStrictObject(body []byte, pos int, depth int) (int, error) {
	if depth >= maxStrictInspectDepth {
		return 0, ErrAmbiguousRequestJSON
	}
	n := len(body)
	if pos >= n {
		return 0, errMalformedJSON
	}
	if body[pos] != '{' {
		end, ok := skipJSONValue(body, pos)
		if !ok {
			return 0, errMalformedJSON
		}
		return end, nil
	}
	pos = skipJSONSpace(body, pos+1)
	if pos >= n {
		return 0, errMalformedJSON
	}
	if body[pos] == '}' {
		return pos + 1, nil
	}
	var seenMask uint32
	for {
		keyEnd, fcBytes, isCanon, ok := scanStrictKey(body, pos)
		if !ok {
			return 0, errMalformedJSON
		}
		bit, recurse := classifyStructuralSubKey(fcBytes)
		if bit != 0 {
			if seenMask&bit != 0 {
				return 0, ErrAmbiguousRequestJSON
			}
			seenMask |= bit
			if !isCanon {
				return 0, ErrAmbiguousRequestJSON
			}
		}

		pos = skipJSONSpace(body, keyEnd)
		if pos >= n || body[pos] != ':' {
			return 0, errMalformedJSON
		}
		valPos := skipJSONSpace(body, pos+1)

		if recurse {
			var err error
			pos, err = inspectStrictArrayOrObject(body, valPos, depth+1)
			if err != nil {
				return 0, err
			}
		} else {
			end, validVal := skipJSONValue(body, valPos)
			if !validVal {
				return 0, errMalformedJSON
			}
			pos = end
		}

		pos = skipJSONSpace(body, pos)
		if pos >= n {
			return 0, errMalformedJSON
		}
		if body[pos] == ',' {
			pos = skipJSONSpace(body, pos+1)
			continue
		}
		if body[pos] == '}' {
			return pos + 1, nil
		}
		return 0, errMalformedJSON
	}
}
