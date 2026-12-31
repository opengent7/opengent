package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
)

var ErrAmbiguousRequestJSON = errors.New("ambiguous or non-canonical JSON fields")

var errMalformedJSON = errors.New("malformed json")

const maxStrictInspectDepth = 16

type topInspectMode uint8

const (
	topInspectNone topInspectMode = iota
	topInspectObject
	topInspectArrayOrObject
)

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

func classifyProtocolTopKey(proto Protocol, folded []byte) (isProto bool, canonical string, aliasBit uint32, mode topInspectMode) {
	switch string(folded) {
	case "model", "stream", "previous_response_id", "conversation", "store",
		"max_tokens", "max_completion_tokens", "max_output_tokens",
		"reasoning_effort", "instructions":
		return true, "", 0, topInspectNone
	case "thinking", "output_config", "reasoning", "stream_options", "response_format":
		return true, "", 0, topInspectObject
	case "tools", "functions", "tool_choice":
		return true, "", 0, topInspectArrayOrObject
	case "system":
		if proto == Anthropic {
			return true, "", 0, topInspectArrayOrObject
		}
		return true, "", 0, topInspectNone
	case "messages":
		if proto == Anthropic || proto == Chat {
			return true, "", 0, topInspectArrayOrObject
		}
		return true, "", 0, topInspectNone
	case "input":
		if proto == Responses {
			return true, "", 0, topInspectArrayOrObject
		}
		return true, "", 0, topInspectNone
	case "contents":
		if proto == Gemini {
			return true, "", 0, topInspectArrayOrObject
		}
		return false, "", 0, topInspectNone
	case "generationconfig":
		if proto == Gemini {
			return true, "generationConfig", 1 << 0, topInspectObject
		}
		return false, "", 0, topInspectNone
	case "generation_config":
		if proto == Gemini {
			return true, "", 1 << 0, topInspectObject
		}
		return false, "", 0, topInspectNone
	case "systeminstruction":
		if proto == Gemini {
			return true, "systemInstruction", 1 << 1, topInspectArrayOrObject
		}
		return false, "", 0, topInspectNone
	case "system_instruction":
		if proto == Gemini {
			return true, "", 1 << 1, topInspectArrayOrObject
		}
		return false, "", 0, topInspectNone
	case "safetysettings":
		if proto == Gemini {
			return true, "safetySettings", 1 << 2, topInspectArrayOrObject
		}
		return false, "", 0, topInspectNone
	case "safety_settings":
		if proto == Gemini {
			return true, "", 1 << 2, topInspectArrayOrObject
		}
		return false, "", 0, topInspectNone
	case "toolconfig":
		if proto == Gemini {
			return true, "toolConfig", 1 << 3, topInspectObject
		}
		return false, "", 0, topInspectNone
	case "tool_config":
		if proto == Gemini {
			return true, "", 1 << 3, topInspectObject
		}
		return false, "", 0, topInspectNone
	}
	return false, "", 0, topInspectNone
}

func classifyStructuralSubKey(folded []byte) (bit uint64, canonical string, recurse bool) {
	switch string(folded) {
	case "type":
		return 1 << 0, "", false
	case "text":
		return 1 << 1, "", false
	case "content":
		return 1 << 2, "", true
	case "output":
		return 1 << 3, "", true
	case "arguments":
		return 1 << 4, "", false
	case "function":
		return 1 << 5, "", true
	case "tool_calls":
		return 1 << 6, "", true
	case "tools":
		return 1 << 7, "", true
	case "budget_tokens":
		return 1 << 8, "", false
	case "effort":
		return 1 << 9, "", false
	case "image_url":
		return 1 << 10, "", false
	case "role":
		return 1 << 11, "", false
	case "input":
		return 1 << 12, "", false
	case "name":
		return 1 << 13, "", false
	case "parameters":
		return 1 << 14, "", false
	case "input_schema":
		return 1 << 15, "", false
	case "include_usage":
		return 1 << 16, "", false
	case "source":
		return 1 << 17, "", true
	case "data":
		return 1 << 18, "", false
	case "parts":
		return 1 << 19, "", true
	case "functiondeclarations":
		return 1 << 20, "functionDeclarations", true
	case "function_declarations":
		return 1 << 20, "", true
	case "functioncall":
		return 1 << 21, "functionCall", true
	case "function_call":
		return 1 << 21, "", true
	case "functionresponse":
		return 1 << 22, "functionResponse", true
	case "function_response":
		return 1 << 22, "", true
	case "inlinedata":
		return 1 << 23, "inlineData", true
	case "inline_data":
		return 1 << 23, "", true
	case "maxoutputtokens":
		return 1 << 24, "maxOutputTokens", false
	case "max_output_tokens":
		return 1 << 24, "", false
	case "candidatecount":
		return 1 << 25, "candidateCount", false
	case "candidate_count":
		return 1 << 25, "", false
	case "mimetype":
		return 1 << 26, "mimeType", false
	case "mime_type":
		return 1 << 26, "", false
	case "thinkingconfig":
		return 1 << 27, "thinkingConfig", true
	case "thinking_config":
		return 1 << 27, "", true
	case "thinkingbudget":
		return 1 << 28, "thinkingBudget", false
	case "thinking_budget":
		return 1 << 28, "", false
	case "functioncallingconfig":
		return 1 << 29, "functionCallingConfig", true
	case "function_calling_config":
		return 1 << 29, "", true
	case "mode":
		return 1 << 30, "", false
	}
	return 0, "", false
}

func scanStrictKey(body []byte, pos int) (end int, rawKey []byte, folded []byte, isLowerCanon bool, ok bool) {
	keyEnd, hasEsc, hasNonASCII, valid := scanJSONStringMeta(body, pos)
	if !valid {
		return 0, nil, nil, false, false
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
			return keyEnd, raw, raw, true, true
		}
		fc := foldCanonical(string(raw))
		return keyEnd, raw, []byte(fc), false, true
	}
	var keyStr string
	if !hasEsc {
		keyStr = string(body[pos+1 : keyEnd-1])
	} else if json.Unmarshal(body[pos:keyEnd], &keyStr) != nil {
		return 0, nil, nil, false, false
	}
	fc := foldCanonical(keyStr)
	return keyEnd, []byte(keyStr), []byte(fc), keyStr == fc, true
}

func strictKeyMatchesCanonical(rawKey []byte, isLowerCanon bool, canonical string) bool {
	if canonical == "" {
		return isLowerCanon
	}
	return string(rawKey) == canonical
}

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
	var seenAliasMask uint32

	for {
		keyEnd, rawKey, fcBytes, isCanon, ok := scanStrictKey(body, pos)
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

		isProto, canonical, aliasBit, mode := classifyProtocolTopKey(proto, fcBytes)
		if isProto {
			if !strictKeyMatchesCanonical(rawKey, isCanon, canonical) {
				return ErrAmbiguousRequestJSON
			}
			if aliasBit != 0 {
				if seenAliasMask&aliasBit != 0 {
					return ErrAmbiguousRequestJSON
				}
				seenAliasMask |= aliasBit
			}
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
			pos, validVal = skipJSONValueAtDepth(body, valPos, 1)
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
		end, ok := skipJSONValueAtDepth(body, pos, depth)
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
		end, ok := skipJSONValueAtDepth(body, pos, depth)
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
	var seenMask uint64
	for {
		keyEnd, rawKey, fcBytes, isCanon, ok := scanStrictKey(body, pos)
		if !ok {
			return 0, errMalformedJSON
		}
		bit, canonical, recurse := classifyStructuralSubKey(fcBytes)
		if bit != 0 {
			if seenMask&bit != 0 {
				return 0, ErrAmbiguousRequestJSON
			}
			seenMask |= bit
			if !strictKeyMatchesCanonical(rawKey, isCanon, canonical) {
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
			end, validVal := skipJSONValueAtDepth(body, valPos, depth+1)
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
