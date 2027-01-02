// 来源：yetone/magpie internal/gateway/gemini.go, codeassist.go, vertex.go @588ad98b8aa48abc55f40be551b080d777732a10
// （MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）；按 OpenGent D-076 / D-122 隐私边界移除上游错误文本回显。
package translate

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	geminiSkipSignature = "skip_thought_signature_validator"
	geminiNamespace     = "default_api"
	geminiNameLead      = "_x_"
	interruptedToolNote = "[The result of this tool call is unavailable: the turn was interrupted.]"
)

var geminiGenRE = regexp.MustCompile(`^gemini-(\d+)`)

type gPart struct {
	Text       string `json:"text,omitempty"`
	Thought    bool   `json:"thought,omitempty"`
	Signature  string `json:"thoughtSignature,omitempty"`
	InlineData *struct {
		MimeType string `json:"mimeType"`
		Data     string `json:"data"`
	} `json:"inlineData,omitempty"`
	FileData *struct {
		MimeType string `json:"mimeType"`
		FileURI  string `json:"fileUri"`
	} `json:"fileData,omitempty"`
	ExecutableCode *struct {
		Language string `json:"language,omitempty"`
		Code     string `json:"code"`
	} `json:"executableCode,omitempty"`
	CodeExecutionResult *struct {
		Outcome string `json:"outcome,omitempty"`
		Output  string `json:"output,omitempty"`
	} `json:"codeExecutionResult,omitempty"`
	FunctionCall *struct {
		ID   string          `json:"id,omitempty"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args,omitempty"`
	} `json:"functionCall,omitempty"`
	FunctionResponse *struct {
		ID       string          `json:"id,omitempty"`
		Name     string          `json:"name"`
		Response json.RawMessage `json:"response,omitempty"`
		Parts    []gPart         `json:"parts,omitempty"`
	} `json:"functionResponse,omitempty"`
}

type gContent struct {
	Role  string  `json:"role,omitempty"`
	Parts []gPart `json:"parts"`
}

type gThinking struct {
	ThinkingBudget  *int   `json:"thinkingBudget,omitempty"`
	ThinkingLevel   string `json:"thinkingLevel,omitempty"`
	IncludeThoughts bool   `json:"includeThoughts,omitempty"`
}

func (tc *gThinking) effort() string {
	switch {
	case tc.ThinkingLevel != "":
		return effortOf(tc.ThinkingLevel)
	case tc.ThinkingBudget != nil && *tc.ThinkingBudget < 0:
		return "medium"
	case tc.ThinkingBudget != nil:
		return effortOfBudget(*tc.ThinkingBudget)
	}
	return ""
}

type gRequest struct {
	Model             string          `json:"model"`
	Stream            bool            `json:"stream"`
	ServiceTier       string          `json:"serviceTier,omitempty"`
	Contents          []gContent      `json:"contents"`
	SystemInstruction json.RawMessage `json:"systemInstruction,omitempty"`
	Tools             []struct {
		FunctionDeclarations []struct {
			Name                 string          `json:"name"`
			Description          string          `json:"description,omitempty"`
			Parameters           json.RawMessage `json:"parameters,omitempty"`
			ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema,omitempty"`
		} `json:"functionDeclarations,omitempty"`
	} `json:"tools,omitempty"`
	ToolConfig *struct {
		FunctionCallingConfig *struct {
			Mode                 string   `json:"mode"`
			AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
		} `json:"functionCallingConfig,omitempty"`
	} `json:"toolConfig,omitempty"`
	GenerationConfig *struct {
		MaxOutputTokens    int             `json:"maxOutputTokens,omitempty"`
		Temperature        *float64        `json:"temperature,omitempty"`
		TopP               *float64        `json:"topP,omitempty"`
		StopSequences      []string        `json:"stopSequences,omitempty"`
		ResponseMimeType   string          `json:"responseMimeType,omitempty"`
		ResponseSchema     json.RawMessage `json:"responseSchema,omitempty"`
		ResponseJSONSchema json.RawMessage `json:"responseJsonSchema,omitempty"`
		ThinkingConfig     *gThinking      `json:"thinkingConfig,omitempty"`
	} `json:"generationConfig,omitempty"`
}

var geminiOwn = map[string]bool{
	"args": true, "response": true, "parameters": true, "parametersJsonSchema": true,
	"responseSchema": true, "responseJsonSchema": true, "labels": true,
}

const (
	geminiMaxFastDepth = 64

	geminiScanClean uint8 = iota
	geminiScanHasSnake
	geminiScanFallback
)

func isGeminiOwnRaw(k []byte) bool {
	switch string(k) {
	case "args", "response", "parameters", "parametersJsonSchema",
		"responseSchema", "responseJsonSchema", "labels":
		return true
	}
	return false
}

func GeminiCamel(body []byte) []byte {
	if bytes.IndexByte(body, '_') < 0 && bytes.IndexByte(body, '\\') < 0 {
		return body
	}
	pos := wire.SkipJSONSpace(body, 0)
	if pos >= len(body) {
		return body
	}
	status, end := scanGeminiOuterSnakeAt(body, pos, 0)
	switch status {
	case geminiScanClean:
		if wire.SkipJSONSpace(body, end) == len(body) {
			return body
		}
		return geminiCamelSlow(body)
	case geminiScanHasSnake:
		if spliced, ok := spliceGeminiCamel(body, pos); ok {
			return spliced
		}
		return geminiCamelSlow(body)
	default:
		return geminiCamelSlow(body)
	}
}

func geminiCamelSlow(body []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return body
	}
	changed := false
	v = camelKeys(v, &changed)
	if !changed {
		return body
	}
	return marshal(v)
}

func scanGeminiOuterSnakeAt(b []byte, pos int, depth int) (uint8, int) {
	n := len(b)
	if depth > geminiMaxFastDepth || pos >= n {
		return geminiScanFallback, 0
	}
	switch b[pos] {
	case '{':
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return geminiScanFallback, 0
		}
		if b[pos] == '}' {
			return geminiScanClean, pos + 1
		}
		for {
			keyStart := pos
			keyEnd, hasEsc, _, valid := wire.ScanJSONStringMeta(b, pos)
			if !valid {
				return geminiScanFallback, 0
			}
			pos = wire.SkipJSONSpace(b, keyEnd)
			if pos >= n || b[pos] != ':' {
				return geminiScanFallback, 0
			}
			valStart := wire.SkipJSONSpace(b, pos+1)
			if valStart >= n {
				return geminiScanFallback, 0
			}
			var own bool
			if !hasEsc {
				rawKey := b[keyStart+1 : keyEnd-1]
				if bytes.IndexByte(rawKey, '_') >= 0 {
					return geminiScanHasSnake, valStart
				}
				own = isGeminiOwnRaw(rawKey)
			} else {
				var escBuf [128]byte
				decKey, uok := wire.AppendUnescapedJSONString(escBuf[:0], b[keyStart:keyEnd], 0)
				if !uok {
					return geminiScanFallback, 0
				}
				if bytes.IndexByte(decKey, '_') >= 0 {
					return geminiScanHasSnake, valStart
				}
				own = isGeminiOwnRaw(decKey)
			}
			var valEnd int
			if own {
				valEnd, valid = wire.SkipJSONValue(b, valStart)
				if !valid {
					return geminiScanFallback, 0
				}
			} else {
				var sub uint8
				sub, valEnd = scanGeminiOuterSnakeAt(b, valStart, depth+1)
				if sub != geminiScanClean {
					return sub, valEnd
				}
			}
			pos = wire.SkipJSONSpace(b, valEnd)
			if pos >= n {
				return geminiScanFallback, 0
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				if pos >= n {
					return geminiScanFallback, 0
				}
				continue
			}
			if b[pos] == '}' {
				return geminiScanClean, pos + 1
			}
			return geminiScanFallback, 0
		}
	case '[':
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return geminiScanFallback, 0
		}
		if b[pos] == ']' {
			return geminiScanClean, pos + 1
		}
		for {
			sub, next := scanGeminiOuterSnakeAt(b, pos, depth+1)
			if sub != geminiScanClean {
				return sub, next
			}
			pos = wire.SkipJSONSpace(b, next)
			if pos >= n {
				return geminiScanFallback, 0
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				if pos >= n {
					return geminiScanFallback, 0
				}
				continue
			}
			if b[pos] == ']' {
				return geminiScanClean, pos + 1
			}
			return geminiScanFallback, 0
		}
	default:
		end, valid := wire.SkipJSONValue(b, pos)
		if !valid {
			return geminiScanFallback, 0
		}
		return geminiScanClean, end
	}
}

type geminiSpliceField struct {
	rawKeyStart int
	rawKeyEnd   int
	keyOutStart int
	keyOutEnd   int
	recStart    int
	recEnd      int
	isSnake     bool
}

type geminiSplicer struct {
	src     []byte
	out     []byte
	fields  []geminiSpliceField
	ownKeys []wire.Span
}

func spliceGeminiCamel(body []byte, start int) ([]byte, bool) {
	var fieldBacking [64]geminiSpliceField
	var keyBacking [64]wire.Span
	s := geminiSplicer{
		src:     body,
		out:     make([]byte, 0, len(body)),
		fields:  fieldBacking[:0],
		ownKeys: keyBacking[:0],
	}
	end, ok := s.spliceValue(start, 0)
	if !ok || wire.SkipJSONSpace(body, end) != len(body) {
		return nil, false
	}
	return s.out, true
}

func (s *geminiSplicer) spliceValue(pos int, depth int) (int, bool) {
	if depth > geminiMaxFastDepth || pos >= len(s.src) {
		return 0, false
	}
	switch s.src[pos] {
	case '{':
		return s.spliceObject(pos, depth)
	case '[':
		return s.spliceArray(pos, depth)
	default:
		end, valid := wire.SkipJSONValue(s.src, pos)
		if !valid {
			return 0, false
		}
		s.out = append(s.out, s.src[pos:end]...)
		return end, true
	}
}

func (s *geminiSplicer) spliceArray(pos int, depth int) (int, bool) {
	b := s.src
	n := len(b)
	pos = wire.SkipJSONSpace(b, pos+1)
	if pos >= n {
		return 0, false
	}
	if b[pos] == ']' {
		s.out = append(s.out, '[', ']')
		return pos + 1, true
	}
	s.out = append(s.out, '[')
	first := true
	for {
		if !first {
			s.out = append(s.out, ',')
		}
		first = false
		next, ok := s.spliceValue(pos, depth+1)
		if !ok {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, next)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			if pos >= n {
				return 0, false
			}
			continue
		}
		if b[pos] == ']' {
			s.out = append(s.out, ']')
			return pos + 1, true
		}
		return 0, false
	}
}

func (s *geminiSplicer) spliceObject(pos int, depth int) (int, bool) {
	b := s.src
	n := len(b)
	pos = wire.SkipJSONSpace(b, pos+1)
	if pos >= n {
		return 0, false
	}
	if b[pos] == '}' {
		s.out = append(s.out, '{', '}')
		return pos + 1, true
	}
	objOutStart := len(s.out)
	s.out = append(s.out, '{')
	fieldBase := len(s.fields)
	defer func() { s.fields = s.fields[:fieldBase] }()
	hasSnake := false

	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, valid := wire.ScanJSONStringMeta(b, pos)
		if !valid || hasEsc || hasNonASCII {
			return 0, false
		}
		pos = wire.SkipJSONSpace(b, keyEnd)
		if pos >= n || b[pos] != ':' {
			return 0, false
		}
		valStart := wire.SkipJSONSpace(b, pos+1)
		if valStart >= n {
			return 0, false
		}

		rawKey := b[keyStart+1 : keyEnd-1]
		isSnake := bytes.IndexByte(rawKey, '_') >= 0
		if isSnake {
			hasSnake = true
		}

		recStart := len(s.out)
		if len(s.fields) > fieldBase {
			s.out = append(s.out, ',')
		}
		s.out = append(s.out, '"')
		keyOutStart := len(s.out)
		if isSnake {
			s.out = appendSnakeToCamelASCII(s.out, rawKey)
		} else {
			s.out = append(s.out, rawKey...)
		}
		keyOutEnd := len(s.out)
		s.out = append(s.out, '"', ':')

		targetKey := s.out[keyOutStart:keyOutEnd]
		var valEnd int
		if isGeminiOwnRaw(targetKey) {
			if string(targetKey) == "response" {
				valEnd, valid = wire.SkipJSONValue(b, valStart)
				if !valid {
					return 0, false
				}
				val := b[valStart:valEnd]
				if !isSimpleGeminiResponse(val) {
					norm, ok := normalizeGeminiOwnValue(val)
					if !ok {
						return 0, false
					}
					s.out = append(s.out, norm...)
				} else {
					s.out = append(s.out, val...)
				}
			} else {
				var amb bool
				valEnd, amb, valid = scanNoDupValueAt(b, valStart, depth+1, s.ownKeys)
				if !valid {
					return 0, false
				}
				if amb {
					valEnd, valid = wire.SkipJSONValue(b, valStart)
					if !valid {
						return 0, false
					}
					norm, ok := normalizeGeminiOwnValue(b[valStart:valEnd])
					if !ok {
						return 0, false
					}
					s.out = append(s.out, norm...)
				} else {
					s.out = append(s.out, b[valStart:valEnd]...)
				}
			}
		} else if len(targetKey) == 8 && wire.EqualFoldASCIIBytes(targetKey, "response") {
			return 0, false
		} else {
			var ok bool
			valEnd, ok = s.spliceValue(valStart, depth+1)
			if !ok {
				return 0, false
			}
		}
		recEnd := len(s.out)
		s.fields = append(s.fields, geminiSpliceField{
			rawKeyStart: keyStart + 1,
			rawKeyEnd:   keyEnd - 1,
			keyOutStart: keyOutStart,
			keyOutEnd:   keyOutEnd,
			recStart:    recStart,
			recEnd:      recEnd,
			isSnake:     isSnake,
		})

		pos = wire.SkipJSONSpace(b, valEnd)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			if pos >= n {
				return 0, false
			}
			continue
		}
		if b[pos] == '}' {
			if !s.resolveObjectCollisions(objOutStart, fieldBase, hasSnake) {
				return 0, false
			}
			s.out = append(s.out, '}')
			return pos + 1, true
		}
		return 0, false
	}
}

func equalFoldASCII(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func hasDuplicateKeySpans(b []byte, spans []wire.Span) bool {
	m := len(spans)
	if m <= 1 {
		return false
	}
	if m <= 32 {
		for i := range m {
			ki := b[spans[i].Start:spans[i].End]
			for j := i + 1; j < m; j++ {
				if bytes.Equal(ki, b[spans[j].Start:spans[j].End]) {
					return true
				}
			}
		}
		return false
	}
	seen := make(map[string]struct{}, m)
	for _, sp := range spans {
		k := string(b[sp.Start:sp.End])
		if _, dup := seen[k]; dup {
			return true
		}
		seen[k] = struct{}{}
	}
	return false
}

func scanNoDupValueAt(b []byte, pos int, depth int, keys []wire.Span) (end int, amb bool, valid bool) {
	n := len(b)
	if pos >= n {
		return 0, false, false
	}
	if depth > geminiMaxFastDepth {
		return 0, true, true
	}
	switch b[pos] {
	case '{':
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return 0, false, false
		}
		if b[pos] == '}' {
			return pos + 1, false, true
		}
		keyBase := len(keys)
		for {
			keyStart := pos
			keyEnd, hasEsc, _, ok := wire.ScanJSONStringMeta(b, pos)
			if !ok {
				return 0, false, false
			}
			if hasEsc {
				return 0, true, true
			}
			pos = wire.SkipJSONSpace(b, keyEnd)
			if pos >= n || b[pos] != ':' {
				return 0, false, false
			}
			valStart := wire.SkipJSONSpace(b, pos+1)
			if valStart >= n {
				return 0, false, false
			}
			keys = append(keys, wire.Span{Start: keyStart + 1, End: keyEnd - 1})
			valEnd, subAmb, subValid := scanNoDupValueAt(b, valStart, depth+1, keys)
			if !subValid {
				return 0, false, false
			}
			if subAmb {
				return 0, true, true
			}
			pos = wire.SkipJSONSpace(b, valEnd)
			if pos >= n {
				return 0, false, false
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				if pos >= n {
					return 0, false, false
				}
				continue
			}
			if b[pos] == '}' {
				if hasDuplicateKeySpans(b, keys[keyBase:]) {
					return 0, true, true
				}
				return pos + 1, false, true
			}
			return 0, false, false
		}
	case '[':
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return 0, false, false
		}
		if b[pos] == ']' {
			return pos + 1, false, true
		}
		for {
			next, subAmb, subValid := scanNoDupValueAt(b, pos, depth+1, keys)
			if !subValid {
				return 0, false, false
			}
			if subAmb {
				return 0, true, true
			}
			pos = wire.SkipJSONSpace(b, next)
			if pos >= n {
				return 0, false, false
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				if pos >= n {
					return 0, false, false
				}
				continue
			}
			if b[pos] == ']' {
				return pos + 1, false, true
			}
			return 0, false, false
		}
	default:
		vEnd, ok := wire.SkipJSONValue(b, pos)
		return vEnd, false, ok
	}
}

func (s *geminiSplicer) resolveObjectCollisions(objOutStart, fieldBase int, hasSnake bool) bool {
	fs := s.fields[fieldBase:]
	m := len(fs)
	if m <= 1 {
		return true
	}
	if m > 32 {
		return false
	}
	b := s.src
	for i := range m {
		ri := b[fs[i].rawKeyStart:fs[i].rawKeyEnd]
		for j := i + 1; j < m; j++ {
			if bytes.Equal(ri, b[fs[j].rawKeyStart:fs[j].rawKeyEnd]) {
				return false
			}
		}
	}
	var dropMask uint32
	if hasSnake {
		for i := range m {
			ki := s.out[fs[i].keyOutStart:fs[i].keyOutEnd]
			for j := i + 1; j < m; j++ {
				kj := s.out[fs[j].keyOutStart:fs[j].keyOutEnd]
				if !bytes.Equal(ki, kj) {
					continue
				}
				if fs[i].isSnake && fs[j].isSnake {
					return false
				}
				if fs[i].isSnake {
					dropMask |= uint32(1) << i
				} else {
					dropMask |= uint32(1) << j
				}
			}
		}
	}
	for i := range m {
		if dropMask&(uint32(1)<<i) != 0 {
			continue
		}
		ki := s.out[fs[i].keyOutStart:fs[i].keyOutEnd]
		for j := i + 1; j < m; j++ {
			if dropMask&(uint32(1)<<j) != 0 {
				continue
			}
			kj := s.out[fs[j].keyOutStart:fs[j].keyOutEnd]
			if equalFoldASCII(ki, kj) {
				return false
			}
		}
	}
	if dropMask == 0 {
		return true
	}
	writePos := objOutStart + 1
	wrote := false
	for i := range m {
		if dropMask&(uint32(1)<<i) != 0 {
			continue
		}
		srcStart := fs[i].recStart
		if i > 0 {
			srcStart++
		}
		srcEnd := fs[i].recEnd
		if wrote {
			s.out[writePos] = ','
			writePos++
		}
		if writePos != srcStart {
			copy(s.out[writePos:], s.out[srcStart:srcEnd])
		}
		writePos += srcEnd - srcStart
		wrote = true
	}
	s.out = s.out[:writePos]
	return true
}

func appendSnakeToCamelASCII(dst, k []byte) []byte {
	upperNext := false
	seenUnderscore := false
	for _, c := range k {
		if c == '_' {
			seenUnderscore = true
			upperNext = true
			continue
		}
		if upperNext && seenUnderscore {
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			upperNext = false
		}
		dst = append(dst, c)
	}
	return dst
}

func isSimpleGeminiResponse(val []byte) bool {
	if len(val) == 0 {
		return true
	}
	if val[0] == '"' || bytes.Equal(val, jsonNullBytes) {
		return true
	}
	if val[0] != '{' {
		return false
	}
	n := len(val)
	pos := wire.SkipJSONSpace(val, 1)
	if pos >= n || val[pos] == '}' {
		return false
	}
	keyStart := pos
	keyEnd, hasEsc, _, valid := wire.ScanJSONStringMeta(val, pos)
	if !valid || hasEsc {
		return false
	}
	k := val[keyStart+1 : keyEnd-1]
	if string(k) != "output" && string(k) != "error" {
		return false
	}
	pos = wire.SkipJSONSpace(val, keyEnd)
	if pos >= n || val[pos] != ':' {
		return false
	}
	valStart := wire.SkipJSONSpace(val, pos+1)
	if valStart >= n {
		return false
	}
	var valEnd int
	switch {
	case val[valStart] == '"':
		valEnd, _, _, valid = wire.ScanJSONStringMeta(val, valStart)
		if !valid {
			return false
		}
	case valStart+4 <= n && bytes.Equal(val[valStart:valStart+4], jsonNullBytes):
		valEnd = valStart + 4
	default:
		return false
	}
	pos = wire.SkipJSONSpace(val, valEnd)
	return pos == n-1 && val[pos] == '}'
}

func normalizeGeminiOwnValue(val []byte) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(val))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil, false
	}
	return marshal(v), true
}

func camelKeys(v any, changed *bool) any {
	switch t := v.(type) {
	case []any:
		for i := range t {
			t[i] = camelKeys(t[i], changed)
		}
	case map[string]any:
		for k, val := range t {
			nk := k
			if strings.Contains(k, "_") {
				nk = snakeToCamel(k)
			}
			if !geminiOwn[nk] {
				val = camelKeys(val, changed)
			}
			if nk == k {
				t[k] = val
				continue
			}
			*changed = true
			delete(t, k)
			if _, both := t[nk]; !both {
				t[nk] = val
			}
		}
	}
	return v
}

func snakeToCamel(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if p := parts[i]; p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "")
}

func geminiServiceTierWord(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "standard", "flex", "priority":
		return strings.ToLower(strings.TrimSpace(s))
	}
	return ""
}

func parseGemini(body []byte) (*Request, error) {
	body = GeminiCamel(body)
	var g gRequest
	if json.Unmarshal(body, &g) != nil {
		return nil, ErrInvalidRequest
	}
	r := &Request{Model: g.Model, Stream: g.Stream, GeminiServiceTier: geminiServiceTierWord(g.ServiceTier)}
	r.System = geminiText(g.SystemInstruction)
	if gc := g.GenerationConfig; gc != nil {
		r.MaxTokens, r.Temp, r.TopP, r.Stop = gc.MaxOutputTokens, gc.Temperature, gc.TopP, gc.StopSequences
		if tc := gc.ThinkingConfig; tc != nil {
			r.Effort = tc.effort()
			r.Thinking = r.Effort != ""
			if tc.ThinkingBudget != nil && *tc.ThinkingBudget == 0 {
				r.ThinkOff = true
			}
		}
		if strings.HasPrefix(gc.ResponseMimeType, "application/json") {
			r.Format = &Format{Type: "json_object"}
			if s := firstGeminiSchema(gc.ResponseJSONSchema, gc.ResponseSchema); len(s) > 0 {
				r.Format = &Format{Type: "json_schema", Name: formatName, Schema: s}
			}
		}
	}

	names := map[string]string{}
	open := map[string][]string{}
	var usedIDs map[string]bool
	synthSeq := 0
	nextSynthID := func() string {
		if usedIDs == nil {
			usedIDs = map[string]bool{}
			for _, c := range g.Contents {
				for _, p := range c.Parts {
					if p.FunctionCall != nil && p.FunctionCall.ID != "" {
						usedIDs[p.FunctionCall.ID] = true
					}
					if p.FunctionResponse != nil && p.FunctionResponse.ID != "" {
						usedIDs[p.FunctionResponse.ID] = true
					}
				}
			}
		}
		for {
			synthSeq++
			cand := "call_g_" + strconv.Itoa(synthSeq)
			if !usedIDs[cand] {
				usedIDs[cand] = true
				return cand
			}
		}
	}
	for _, c := range g.Contents {
		role := "user"
		if c.Role == "model" || c.Role == "assistant" {
			role = "assistant"
		}
		msg := Message{Role: role}
		turn := func(nextRole string) {
			if msg.Role != nextRole {
				if len(msg.Parts) > 0 {
					r.Messages = append(r.Messages, msg)
				}
				msg = Message{Role: nextRole}
			}
		}
		for _, p := range c.Parts {
			if p.FunctionResponse != nil {
				turn("user")
			} else {
				turn(role)
			}
			switch {
			case p.FunctionCall != nil:
				fc := p.FunctionCall
				id := fc.ID
				if id == "" {
					id = nextSynthID()
				}
				names[fc.Name] = id
				open[fc.Name] = append(open[fc.Name], id)
				msg.Parts = append(msg.Parts, Part{Kind: ToolCall, ID: id, Name: fc.Name, Args: parseArgs(string(fc.Args)), Signature: p.Signature})
			case p.FunctionResponse != nil:
				fr := p.FunctionResponse
				id := fr.ID
				if id == "" {
					id = names[fr.Name]
					if q := open[fr.Name]; len(q) > 0 {
						id = q[0]
					}
				}
				open[fr.Name] = slices.DeleteFunc(open[fr.Name], func(c string) bool { return c == id })
				txt, isErr := functionResponseText(fr.Response)
				images, files := functionResponseParts(fr.Parts, &txt)
				msg.Parts = append(msg.Parts, Part{Kind: ToolResult, CallID: id, Name: fr.Name, Text: txt, Images: images, IsError: isErr})
				msg.Parts = append(msg.Parts, files...)
			case p.InlineData != nil:
				if strings.HasPrefix(p.InlineData.MimeType, "image/") {
					msg.Parts = append(msg.Parts, Part{Kind: Image, MediaType: p.InlineData.MimeType, Data: p.InlineData.Data})
				} else {
					msg.Parts = append(msg.Parts, Part{Kind: File, MediaType: p.InlineData.MimeType, Data: p.InlineData.Data})
				}
			case p.FileData != nil:
				if strings.HasPrefix(p.FileData.MimeType, "image/") {
					msg.Parts = append(msg.Parts, Part{Kind: Image, MediaType: p.FileData.MimeType, URL: p.FileData.FileURI})
				} else {
					msg.Parts = append(msg.Parts, Part{Kind: File, MediaType: p.FileData.MimeType, URL: p.FileData.FileURI})
				}
			case p.ExecutableCode != nil || p.CodeExecutionResult != nil:
				if t := ranCode(p); t != "" {
					msg.Parts = append(msg.Parts, Part{Kind: Text, Text: t})
				}
			case p.Thought:
				msg.Parts = append(msg.Parts, Part{Kind: Thinking, Text: p.Text, Signature: p.Signature})
			case p.Text != "" || p.Signature != "":
				msg.Parts = append(msg.Parts, Part{Kind: Text, Text: p.Text, Signature: p.Signature})
			}
		}
		if len(msg.Parts) > 0 {
			r.Messages = append(r.Messages, msg)
		}
	}

	var allowed map[string]bool
	if g.ToolConfig != nil && g.ToolConfig.FunctionCallingConfig != nil {
		fc := g.ToolConfig.FunctionCallingConfig
		if (strings.EqualFold(fc.Mode, "ANY") || strings.EqualFold(fc.Mode, "VALIDATED")) && len(fc.AllowedFunctionNames) > 0 {
			allowed = make(map[string]bool, len(fc.AllowedFunctionNames))
			for _, name := range fc.AllowedFunctionNames {
				allowed[name] = true
			}
		}
	}
	for _, t := range g.Tools {
		for _, f := range t.FunctionDeclarations {
			if allowed != nil && !allowed[f.Name] {
				continue
			}
			schema := f.ParametersJSONSchema
			if len(schema) == 0 {
				schema = geminiOpenAPIToJSONSchema(f.Parameters)
			}
			r.Tools = append(r.Tools, Tool{Name: f.Name, Description: f.Description, Schema: schema})
		}
	}
	if g.ToolConfig != nil && g.ToolConfig.FunctionCallingConfig != nil {
		fc := g.ToolConfig.FunctionCallingConfig
		switch strings.ToUpper(fc.Mode) {
		case "NONE":
			r.ToolChoice = "none"
		case "ANY":
			if len(fc.AllowedFunctionNames) == 1 && len(r.Tools) == 1 && r.Tools[0].Name == fc.AllowedFunctionNames[0] {
				r.ToolChoice = "name:" + fc.AllowedFunctionNames[0]
			} else {
				r.ToolChoice = "required"
			}
		default:
			r.ToolChoice = "auto"
		}
	}
	return r, nil
}

func buildGemini(r *Request, model string) []byte {
	names := map[string]string{}
	contents := []map[string]any{}
	for _, m := range r.Messages {
		role := "user"
		if m.Role == "assistant" {
			role = "model"
		}
		var parts []map[string]any
		signed := false
		for _, p := range m.Parts {
			if p.Kind == ToolCall && p.Signature != "" {
				signed = true
			}
		}
		for _, p := range m.Parts {
			switch p.Kind {
			case Text:
				if p.Text != "" || p.Signature != "" {
					part := map[string]any{"text": p.Text}
					if p.Signature != "" {
						part["thoughtSignature"] = p.Signature
					}
					parts = append(parts, part)
				}
			case Image, File:
				if p.Data != "" {
					parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": p.MediaType, "data": p.Data}})
				} else if p.URL != "" {
					parts = append(parts, map[string]any{"fileData": map[string]any{"mimeType": p.MediaType, "fileUri": p.URL}})
				}
			case ToolCall:
				names[p.ID] = p.Name
				call := map[string]any{"name": geminiFuncName(p.Name), "args": argsOf(p)}
				if p.ID != "" {
					call["id"] = p.ID
				}
				part := map[string]any{"functionCall": call}
				switch {
				case p.Signature != "":
					part["thoughtSignature"] = p.Signature
				case !signed:
					part["thoughtSignature"] = geminiSkipSignature
				}
				parts = append(parts, part)
			case ToolResult:
				name := geminiFuncName(names[p.CallID])
				if name == "" {
					name = geminiFuncName(p.Name)
				}
				if name == "" {
					name = "tool"
				}
				key := "output"
				if p.IsError {
					key = "error"
				}
				res := map[string]any{"name": name, "response": map[string]any{key: p.Text}}
				if p.CallID != "" {
					res["id"] = p.CallID
				}
				parts = append(parts, map[string]any{"functionResponse": res})
				for _, im := range p.Images {
					if im.Data != "" {
						parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": im.MediaType, "data": im.Data}})
					} else if im.URL != "" {
						parts = append(parts, map[string]any{"fileData": map[string]any{"mimeType": im.MediaType, "fileUri": im.URL}})
					}
				}
			}
		}
		var said []map[string]any
		if role == "user" && geminiHasResponse(parts) {
			var tools []map[string]any
			for _, part := range parts {
				if part["functionResponse"] != nil {
					tools = append(tools, part)
				} else {
					said = append(said, part)
				}
			}
			parts = tools
		}
		for _, ps := range [][]map[string]any{parts, said} {
			if len(ps) == 0 {
				continue
			}
			if n := len(contents); n > 0 && contents[n-1]["role"] == role && (role != "user" || geminiHasResponse(contents[n-1]["parts"].([]map[string]any)) == geminiHasResponse(ps)) {
				contents[n-1]["parts"] = append(contents[n-1]["parts"].([]map[string]any), ps...)
				continue
			}
			contents = append(contents, map[string]any{"role": role, "parts": ps})
		}
	}
	contents = pairGeminiFunctionTurns(contents)
	if len(contents) > 0 && contents[0]["role"] == "model" {
		contents = append([]map[string]any{{"role": "user", "parts": []map[string]any{{"text": "[Continuing from previous AI thoughts...]"}}}}, contents...)
	}
	if n := len(contents); n > 0 && contents[n-1]["role"] == "model" {
		contents = append(contents, map[string]any{"role": "user", "parts": []map[string]any{{"text": "Continue."}}})
	}
	req := map[string]any{"contents": contents}
	if r.GeminiServiceTier != "" {
		req["serviceTier"] = r.GeminiServiceTier
	}
	if r.System != "" {
		req["systemInstruction"] = map[string]any{"parts": []map[string]any{{"text": r.System}}}
	}
	if len(r.Tools) > 0 && r.ToolChoice != "none" {
		decls := make([]map[string]any, 0, len(r.Tools))
		for _, t := range r.Tools {
			d := map[string]any{"name": geminiFuncName(t.Name)}
			if t.Description != "" {
				d["description"] = t.Description
			}
			schema := t.Schema
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			d["parametersJsonSchema"] = schema
			decls = append(decls, d)
		}
		req["tools"] = []map[string]any{{"functionDeclarations": decls}}
		mode := "AUTO"
		fc := map[string]any{}
		switch {
		case r.ToolChoice == "required":
			mode = "ANY"
		case strings.HasPrefix(r.ToolChoice, "name:"):
			mode = "ANY"
			fc["allowedFunctionNames"] = []string{geminiFuncName(strings.TrimPrefix(r.ToolChoice, "name:"))}
		}
		fc["mode"] = mode
		req["toolConfig"] = map[string]any{"functionCallingConfig": fc}
	}
	gen := map[string]any{}
	if r.MaxTokens > 0 {
		gen["maxOutputTokens"] = r.MaxTokens
	}
	if r.Temp != nil {
		gen["temperature"] = *r.Temp
	}
	if r.TopP != nil {
		gen["topP"] = *r.TopP
	}
	if len(r.Stop) > 0 {
		gen["stopSequences"] = r.Stop
	}
	if tc := geminiThinkingConfig(r, model); tc != nil {
		gen["thinkingConfig"] = tc
	}
	if r.Format != nil {
		gen["responseMimeType"] = "application/json"
		if sc := r.Format.schema(); len(sc) > 0 {
			gen["responseJsonSchema"] = sc
		}
	}
	if len(gen) > 0 {
		req["generationConfig"] = gen
	}
	return marshal(req)
}

func geminiThinkingConfig(r *Request, model string) map[string]any {
	m := strings.ToLower(model)
	if strings.HasPrefix(m, "gemini-1") || strings.HasPrefix(m, "gemini-2.0") {
		return nil
	}
	if r.Effort == "" && !r.Thinking && !r.ThinkOff {
		return nil
	}
	if off, least, most, ok := gemini25Budgets(m); ok {
		if r.ThinkOff {
			return map[string]any{"thinkingBudget": off}
		}
		tc := map[string]any{"includeThoughts": true}
		if r.Effort != "" {
			tc["thinkingBudget"] = min(max(budgetOf(r.Effort), least), most)
		}
		return tc
	}
	tc := map[string]any{"includeThoughts": !r.ThinkOff}
	gen := geminiGeneration(m)
	effort := r.Effort
	if r.ThinkOff {
		effort = "low"
	}
	if effort != "" {
		level := "high"
		switch {
		case effort == "low":
			level = "low"
		case effort == "medium" && (strings.Contains(m, "flash") || gen >= 4):
			level = "medium"
		case (effort == "xhigh" || effort == "max") && gen >= 4:
			level = "xhigh"
		}
		tc["thinkingLevel"] = level
	}
	return tc
}

func gemini25Budgets(model string) (off, least, most int, ok bool) {
	switch {
	case strings.HasPrefix(model, "gemini-2.5-pro"):
		return 128, 128, 32768, true
	case strings.HasPrefix(model, "gemini-2.5-flash-lite"):
		return 0, 512, 24576, true
	case strings.HasPrefix(model, "gemini-2.5-flash"):
		return 0, 1, 24576, true
	}
	return 0, 0, 0, false
}

func geminiGeneration(model string) int {
	m := geminiGenRE.FindStringSubmatch(model)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func geminiHasResponse(parts []map[string]any) bool {
	for _, p := range parts {
		if p["functionResponse"] != nil {
			return true
		}
	}
	return false
}

func pairGeminiFunctionTurns(contents []map[string]any) []map[string]any {
	if len(contents) == 0 {
		return contents
	}
	partsOf := func(c map[string]any) []map[string]any {
		ps, _ := c["parts"].([]map[string]any)
		return ps
	}
	answered := map[string]bool{}
	answeredName := map[string]bool{}
	for _, c := range contents {
		for _, p := range partsOf(c) {
			if fr, ok := p["functionResponse"].(map[string]any); ok {
				if id, _ := fr["id"].(string); id != "" {
					answered[id] = true
				} else if name, _ := fr["name"].(string); name != "" {
					answeredName[name] = true
				}
			}
		}
	}
	out := make([]map[string]any, 0, len(contents)+1)
	for i, c := range contents {
		out = append(out, c)
		if c["role"] != "model" {
			continue
		}
		var synth []map[string]any
		for _, p := range partsOf(c) {
			fc, ok := p["functionCall"].(map[string]any)
			if !ok {
				continue
			}
			id, _ := fc["id"].(string)
			name, _ := fc["name"].(string)
			if (id != "" && answered[id]) || (id == "" && answeredName[name]) {
				continue
			}
			res := map[string]any{"name": name, "response": map[string]any{"output": interruptedToolNote}}
			if id != "" {
				res["id"] = id
			}
			synth = append(synth, map[string]any{"functionResponse": res})
		}
		if len(synth) == 0 {
			continue
		}
		if i+1 < len(contents) && contents[i+1]["role"] == "user" && geminiHasResponse(partsOf(contents[i+1])) {
			contents[i+1]["parts"] = append(synth, partsOf(contents[i+1])...)
			continue
		}
		out = append(out, map[string]any{"role": "user", "parts": synth})
	}
	return out
}

func geminiFuncName(n string) string {
	if n != "" && ((n[0] >= '0' && n[0] <= '9') || n[0] == '-' || n[0] == '.' || n[0] == ':') {
		return geminiNameLead + n
	}
	return n
}

func geminiToolOfCall(name string) string {
	for _, sep := range []string{":", "."} {
		if t, ok := strings.CutPrefix(name, geminiNamespace+sep); ok && t != "" {
			name = t
			break
		}
	}
	return strings.TrimPrefix(name, geminiNameLead)
}

func geminiText(raw json.RawMessage) string {
	first := firstJSONByte(raw)
	if first == 0 {
		return ""
	}
	if first == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	var c gContent
	switch first {
	case '{':
		if json.Unmarshal(raw, &c) != nil {
			return ""
		}
	case '[':
		var parts []gPart
		if json.Unmarshal(raw, &parts) != nil {
			return ""
		}
		c.Parts = parts
	default:
		return ""
	}
	var b strings.Builder
	for _, p := range c.Parts {
		if !p.Thought && p.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func functionResponseParts(parts []gPart, text *string) (images, files []Part) {
	for _, p := range parts {
		var part Part
		switch {
		case p.InlineData != nil:
			part = Part{MediaType: p.InlineData.MimeType, Data: p.InlineData.Data}
		case p.FileData != nil:
			part = Part{MediaType: p.FileData.MimeType, URL: p.FileData.FileURI}
		case p.Text != "" && !p.Thought:
			if strings.TrimSpace(*text) != "" {
				*text += "\n\n"
			}
			*text += p.Text
			continue
		default:
			continue
		}
		if strings.HasPrefix(part.MediaType, "image/") {
			part.Kind = Image
			images = append(images, part)
		} else {
			part.Kind = File
			files = append(files, part)
		}
	}
	return images, files
}

func functionResponseText(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil {
		if e, ok := m["error"]; ok && len(m) == 1 {
			var s string
			if json.Unmarshal(e, &s) == nil {
				return s, true
			}
			return string(e), true
		}
		if o, ok := m["output"]; ok && len(m) == 1 {
			var s string
			if json.Unmarshal(o, &s) == nil {
				return s, false
			}
			return string(o), false
		}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, false
	}
	return string(raw), false
}

func ranCode(p gPart) string {
	if c := p.ExecutableCode; c != nil {
		return "\n```" + strings.ToLower(c.Language) + "\n" + strings.TrimRight(c.Code, "\n") + "\n```\n"
	}
	r := p.CodeExecutionResult
	var b strings.Builder
	if r.Outcome != "" && r.Outcome != "OUTCOME_OK" {
		b.WriteString("\n" + r.Outcome + ":")
	}
	if out := strings.TrimRight(r.Output, "\n"); out != "" {
		b.WriteString("\n```\n" + out + "\n```\n")
	}
	return b.String()
}

func firstGeminiSchema(xs ...json.RawMessage) json.RawMessage {
	for _, x := range xs {
		if len(sentRaw(x)) > 0 {
			return geminiOpenAPIToJSONSchema(x)
		}
	}
	return nil
}

const (
	maxGeminiSchemaDepth = 64
	maxGeminiSchemaNodes = 8192
)

const (
	geminiSchemaClean uint8 = iota
	geminiSchemaTransform
	geminiSchemaInvalid
)

func hasASCIIUpperBytes(b []byte) bool {
	for _, c := range b {
		if c >= 'A' && c <= 'Z' {
			return true
		}
	}
	return false
}

func scanGeminiSchemaTypeVal(b []byte, pos int, depth int, keys []wire.Span) (uint8, int) {
	n := len(b)
	if pos >= n {
		return geminiSchemaInvalid, 0
	}
	switch b[pos] {
	case '"':
		end, hasEsc, hasNonASCII, ok := wire.ScanJSONStringMeta(b, pos)
		if !ok {
			return geminiSchemaInvalid, 0
		}
		if hasEsc || hasNonASCII || hasASCIIUpperBytes(b[pos+1:end-1]) {
			return geminiSchemaTransform, end
		}
		return geminiSchemaClean, end
	case '[':
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return geminiSchemaInvalid, 0
		}
		if b[pos] == ']' {
			return geminiSchemaClean, pos + 1
		}
		for {
			var elEnd int
			if b[pos] == '"' {
				var hasEsc, hasNonASCII, ok bool
				elEnd, hasEsc, hasNonASCII, ok = wire.ScanJSONStringMeta(b, pos)
				if !ok {
					return geminiSchemaInvalid, 0
				}
				if hasEsc || hasNonASCII || hasASCIIUpperBytes(b[pos+1:elEnd-1]) {
					return geminiSchemaTransform, elEnd
				}
			} else {
				var amb, ok bool
				elEnd, amb, ok = scanNoDupValueAt(b, pos, depth+1, keys)
				if !ok {
					return geminiSchemaInvalid, 0
				}
				if amb {
					return geminiSchemaTransform, 0
				}
			}
			pos = wire.SkipJSONSpace(b, elEnd)
			if pos >= n {
				return geminiSchemaInvalid, 0
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				if pos >= n {
					return geminiSchemaInvalid, 0
				}
				continue
			}
			if b[pos] == ']' {
				return geminiSchemaClean, pos + 1
			}
			return geminiSchemaInvalid, 0
		}
	default:
		end, amb, ok := scanNoDupValueAt(b, pos, depth+1, keys)
		if !ok {
			return geminiSchemaInvalid, 0
		}
		if amb {
			return geminiSchemaTransform, 0
		}
		return geminiSchemaClean, end
	}
}

func scanGeminiSchemaNamedMap(b []byte, pos int, depth int, nodes int, keys []wire.Span) (uint8, int, int) {
	n := len(b)
	pos = wire.SkipJSONSpace(b, pos+1)
	if pos >= n {
		return geminiSchemaInvalid, 0, nodes
	}
	if b[pos] == '}' {
		return geminiSchemaClean, pos + 1, nodes
	}
	keyBase := len(keys)
	for {
		keyStart := pos
		keyEnd, hasEsc, _, ok := wire.ScanJSONStringMeta(b, pos)
		if !ok {
			return geminiSchemaInvalid, 0, nodes
		}
		if hasEsc {
			return geminiSchemaTransform, 0, nodes
		}
		pos = wire.SkipJSONSpace(b, keyEnd)
		if pos >= n || b[pos] != ':' {
			return geminiSchemaInvalid, 0, nodes
		}
		valStart := wire.SkipJSONSpace(b, pos+1)
		if valStart >= n {
			return geminiSchemaInvalid, 0, nodes
		}
		keys = append(keys, wire.Span{Start: keyStart + 1, End: keyEnd - 1})
		var sub uint8
		var valEnd int
		sub, valEnd, nodes = scanGeminiSchemaAt(b, valStart, depth+1, nodes, keys)
		if sub != geminiSchemaClean {
			return sub, valEnd, nodes
		}
		pos = wire.SkipJSONSpace(b, valEnd)
		if pos >= n {
			return geminiSchemaInvalid, 0, nodes
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			if pos >= n {
				return geminiSchemaInvalid, 0, nodes
			}
			continue
		}
		if b[pos] == '}' {
			if hasDuplicateKeySpans(b, keys[keyBase:]) {
				return geminiSchemaTransform, 0, nodes
			}
			return geminiSchemaClean, pos + 1, nodes
		}
		return geminiSchemaInvalid, 0, nodes
	}
}

func scanGeminiSchemaAt(b []byte, pos int, depth int, nodes int, keys []wire.Span) (uint8, int, int) {
	nodes++
	if depth > maxGeminiSchemaDepth || nodes > maxGeminiSchemaNodes {
		return geminiSchemaTransform, 0, nodes
	}
	n := len(b)
	if pos >= n {
		return geminiSchemaInvalid, 0, nodes
	}
	switch b[pos] {
	case '{':
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return geminiSchemaInvalid, 0, nodes
		}
		if b[pos] == '}' {
			return geminiSchemaClean, pos + 1, nodes
		}
		keyBase := len(keys)
		for {
			keyStart := pos
			keyEnd, hasEsc, _, ok := wire.ScanJSONStringMeta(b, pos)
			if !ok {
				return geminiSchemaInvalid, 0, nodes
			}
			if hasEsc {
				return geminiSchemaTransform, 0, nodes
			}
			pos = wire.SkipJSONSpace(b, keyEnd)
			if pos >= n || b[pos] != ':' {
				return geminiSchemaInvalid, 0, nodes
			}
			valStart := wire.SkipJSONSpace(b, pos+1)
			if valStart >= n {
				return geminiSchemaInvalid, 0, nodes
			}
			keys = append(keys, wire.Span{Start: keyStart + 1, End: keyEnd - 1})
			k := b[keyStart+1 : keyEnd-1]
			var valEnd int
			switch string(k) {
			case "nullable", "propertyOrdering", "example":
				return geminiSchemaTransform, 0, nodes
			case "type":
				sub, end := scanGeminiSchemaTypeVal(b, valStart, depth, keys)
				if sub != geminiSchemaClean {
					return sub, end, nodes
				}
				valEnd = end
			case "default", "const", "enum", "examples":
				var amb bool
				valEnd, amb, ok = scanNoDupValueAt(b, valStart, depth+1, keys)
				if !ok {
					return geminiSchemaInvalid, 0, nodes
				}
				if amb {
					return geminiSchemaTransform, 0, nodes
				}
			case "properties", "patternProperties", "$defs", "definitions":
				if b[valStart] == '{' {
					var sub uint8
					var end int
					sub, end, nodes = scanGeminiSchemaNamedMap(b, valStart, depth, nodes, keys)
					if sub != geminiSchemaClean {
						return sub, end, nodes
					}
					valEnd = end
				} else {
					var amb bool
					valEnd, amb, ok = scanNoDupValueAt(b, valStart, depth+1, keys)
					if !ok {
						return geminiSchemaInvalid, 0, nodes
					}
					if amb {
						return geminiSchemaTransform, 0, nodes
					}
				}
			default:
				var sub uint8
				var end int
				sub, end, nodes = scanGeminiSchemaAt(b, valStart, depth+1, nodes, keys)
				if sub != geminiSchemaClean {
					return sub, end, nodes
				}
				valEnd = end
			}
			pos = wire.SkipJSONSpace(b, valEnd)
			if pos >= n {
				return geminiSchemaInvalid, 0, nodes
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				if pos >= n {
					return geminiSchemaInvalid, 0, nodes
				}
				continue
			}
			if b[pos] == '}' {
				if hasDuplicateKeySpans(b, keys[keyBase:]) {
					return geminiSchemaTransform, 0, nodes
				}
				return geminiSchemaClean, pos + 1, nodes
			}
			return geminiSchemaInvalid, 0, nodes
		}
	case '[':
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return geminiSchemaInvalid, 0, nodes
		}
		if b[pos] == ']' {
			return geminiSchemaClean, pos + 1, nodes
		}
		for {
			var sub uint8
			var next int
			sub, next, nodes = scanGeminiSchemaAt(b, pos, depth+1, nodes, keys)
			if sub != geminiSchemaClean {
				return sub, next, nodes
			}
			pos = wire.SkipJSONSpace(b, next)
			if pos >= n {
				return geminiSchemaInvalid, 0, nodes
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				if pos >= n {
					return geminiSchemaInvalid, 0, nodes
				}
				continue
			}
			if b[pos] == ']' {
				return geminiSchemaClean, pos + 1, nodes
			}
			return geminiSchemaInvalid, 0, nodes
		}
	default:
		end, ok := wire.SkipJSONValue(b, pos)
		if !ok {
			return geminiSchemaInvalid, 0, nodes
		}
		return geminiSchemaClean, end, nodes
	}
}

func geminiOpenAPIToJSONSchema(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	pos := wire.SkipJSONSpace(raw, 0)
	if pos >= len(raw) {
		return raw
	}
	var keyBacking [64]wire.Span
	status, end, _ := scanGeminiSchemaAt(raw, pos, 0, 0, keyBacking[:0])
	switch status {
	case geminiSchemaClean:
		if wire.SkipJSONSpace(raw, end) == len(raw) {
			return raw
		}
	case geminiSchemaInvalid:
		return raw
	}
	return geminiOpenAPIToJSONSchemaSlow(raw)
}

func geminiOpenAPIToJSONSchemaSlow(raw json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw
	}
	nodes := 0
	exceeded := false
	var walk func(any, int) any
	walk = func(v any, depth int) any {
		nodes++
		if exceeded || depth > maxGeminiSchemaDepth || nodes > maxGeminiSchemaNodes {
			exceeded = true
			return v
		}
		switch x := v.(type) {
		case map[string]any:
			out := make(map[string]any, len(x))
			for k, val := range x {
				switch k {
				case "type":
					switch t := val.(type) {
					case string:
						out[k] = strings.ToLower(t)
					case []any:
						ts := make([]any, len(t))
						for i, e := range t {
							if s, ok := e.(string); ok {
								ts[i] = strings.ToLower(s)
							} else {
								ts[i] = e
							}
						}
						out[k] = ts
					default:
						out[k] = val
					}
				case "nullable", "propertyOrdering", "example":
				case "default", "const", "enum", "examples":
					out[k] = val
				case "properties", "patternProperties", "$defs", "definitions":
					named, ok := val.(map[string]any)
					if !ok {
						out[k] = val
						break
					}
					schemas := make(map[string]any, len(named))
					for name, s := range named {
						schemas[name] = walk(s, depth+1)
					}
					out[k] = schemas
				default:
					out[k] = walk(val, depth+1)
				}
			}
			if x["nullable"] == true {
				if t, ok := out["type"].(string); ok && t != "null" {
					out["type"] = []any{t, "null"}
				} else if alts, ok := out["anyOf"].([]any); ok && out["type"] == nil {
					out["anyOf"] = append(alts, map[string]any{"type": "null"})
				}
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, e := range x {
				out[i] = walk(e, depth+1)
			}
			return out
		}
		return v
	}
	out := walk(v, 0)
	if exceeded {
		return raw
	}
	return marshal(out)
}

func stopToGemini(s string) string {
	switch s {
	case "length":
		return "MAX_TOKENS"
	case "filter":
		return "SAFETY"
	}
	return "STOP"
}

func stopFromGemini(reason string) string {
	switch strings.ToUpper(strings.TrimSpace(reason)) {
	case "MAX_TOKENS":
		return "length"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return "filter"
	default:
		return "stop"
	}
}

func (u Usage) gemini() map[string]any {
	out := map[string]any{
		"promptTokenCount":     u.prompt(),
		"candidatesTokenCount": max(u.Output-u.Reasoning, 0),
		"totalTokenCount":      u.prompt() + u.Output,
	}
	if u.CacheRead > 0 {
		out["cachedContentTokenCount"] = u.CacheRead
	}
	if u.Reasoning > 0 {
		out["thoughtsTokenCount"] = u.Reasoning
	}
	return out
}

func geminiParts(parts []Part) []map[string]any {
	out := []map[string]any{}
	for _, p := range parts {
		switch p.Kind {
		case Text:
			if p.Text != "" || p.Signature != "" {
				part := map[string]any{"text": p.Text}
				if p.Signature != "" {
					part["thoughtSignature"] = p.Signature
				}
				out = append(out, part)
			}
		case Thinking:
			if p.Text != "" || p.Signature != "" {
				part := map[string]any{"text": p.Text, "thought": true}
				if p.Signature != "" {
					part["thoughtSignature"] = p.Signature
				}
				out = append(out, part)
			}
		case Image:
			if p.Data != "" {
				out = append(out, map[string]any{"inlineData": map[string]any{"mimeType": p.MediaType, "data": p.Data}})
			}
		case ToolCall:
			id := p.ID
			if id == "" {
				id = "call_" + newID()
			}
			part := map[string]any{"functionCall": map[string]any{"id": id, "name": p.Name, "args": argsOf(p)}}
			if p.Signature != "" {
				part["thoughtSignature"] = p.Signature
			}
			out = append(out, part)
		}
	}
	return out
}

type geminiChunk struct {
	Candidates []struct {
		Content      gContent `json:"content"`
		FinishReason string   `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata *struct {
		Prompt     int `json:"promptTokenCount"`
		Candidates int `json:"candidatesTokenCount"`
		Cached     int `json:"cachedContentTokenCount"`
		Thoughts   int `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	ModelVersion string `json:"modelVersion"`
	ResponseID   string `json:"responseId"`
}

type geminiDecoder struct {
	started bool
	tools   bool
	stopped bool
	usage   *Usage
	prompt  meter.PromptCount
	strBuf  []byte
}

func (d *geminiDecoder) decode(data string, emit func(Event)) error {
	_, err := d.decodeBytes([]byte(data), false, emit)
	return err
}

func (d *geminiDecoder) decodeBytes(data []byte, borrow bool, emit func(Event)) (bool, error) {
	if !d.started || d.stopped {
		return d.decodeFull(data, emit)
	}
	var topBuf [10]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(data, topBuf[:])
	if !ok {
		return false, nil
	}
	if overflow {
		return d.decodeFull(data, emit)
	}
	var candsRaw, usageRaw, respRaw, errRaw []byte
	var hasCands, hasFold bool
	for i := range n {
		f := topBuf[i]
		switch {
		case f.KeyEquals(data, "candidates"):
			candsRaw, hasCands = f.ValRaw(data), true
		case f.KeyEquals(data, "usageMetadata"):
			usageRaw = f.ValRaw(data)
		case f.KeyEquals(data, "response"):
			respRaw = f.ValRaw(data)
		case f.KeyEquals(data, "error"):
			errRaw = f.ValRaw(data)
		case f.KeyEquals(data, "modelVersion") || f.KeyEquals(data, "responseId"):
			if v := f.ValRaw(data); !isJSONNull(v) && (len(v) < 2 || v[0] != '"') {
				hasFold = true
			}
		case f.KeyEqualFold(data, "candidates") || f.KeyEqualFold(data, "usagemetadata") ||
			f.KeyEqualFold(data, "response") || f.KeyEqualFold(data, "error") ||
			f.KeyEqualFold(data, "modelversion") || f.KeyEqualFold(data, "responseid"):
			hasFold = true
		}
	}
	if hasFold || (len(errRaw) > 0 && !isJSONNull(errRaw)) || (len(respRaw) > 0 && !isJSONNull(respRaw)) || (len(usageRaw) > 0 && !isJSONNull(usageRaw)) {
		return d.decodeFull(data, emit)
	}
	if !hasCands || isJSONNull(candsRaw) {
		return false, nil
	}
	var cSpans [2]wire.Span
	cn, cOver, cok := wire.ScanArraySpans(candsRaw, cSpans[:])
	if !cok || cOver || cn != 1 {
		return d.decodeFull(data, emit)
	}
	candRaw := candsRaw[cSpans[0].Start:cSpans[0].End]
	var candBuf [8]wire.TopLevelField
	cfn, cfOver, cfok := wire.ScanTopLevelFields(candRaw, candBuf[:])
	if !cfok || cfOver {
		return d.decodeFull(data, emit)
	}
	var contentRaw, finishRaw []byte
	var hasContent, candFold bool
	for i := range cfn {
		f := candBuf[i]
		switch {
		case f.KeyEquals(candRaw, "content"):
			contentRaw, hasContent = f.ValRaw(candRaw), true
		case f.KeyEquals(candRaw, "finishReason"):
			finishRaw = f.ValRaw(candRaw)
		case f.KeyEqualFold(candRaw, "content") || f.KeyEqualFold(candRaw, "finishreason"):
			candFold = true
		}
	}
	if candFold || (len(finishRaw) > 0 && !isJSONNull(finishRaw) && !wire.JSONStringEquals(finishRaw, "")) {
		return d.decodeFull(data, emit)
	}
	if !hasContent || isJSONNull(contentRaw) {
		return false, nil
	}
	var ctBuf [6]wire.TopLevelField
	ctn, ctOver, ctok := wire.ScanTopLevelFields(contentRaw, ctBuf[:])
	if !ctok || ctOver {
		return d.decodeFull(data, emit)
	}
	var partsRaw []byte
	var hasParts, ctFold bool
	for i := range ctn {
		f := ctBuf[i]
		switch {
		case f.KeyEquals(contentRaw, "parts"):
			partsRaw, hasParts = f.ValRaw(contentRaw), true
		case f.KeyEqualFold(contentRaw, "parts"):
			ctFold = true
		}
	}
	if ctFold {
		return d.decodeFull(data, emit)
	}
	if !hasParts || isJSONNull(partsRaw) {
		return false, nil
	}
	var pSpans [2]wire.Span
	pn, pOver, pok := wire.ScanArraySpans(partsRaw, pSpans[:])
	if !pok || pOver || pn != 1 {
		return d.decodeFull(data, emit)
	}
	partRaw := partsRaw[pSpans[0].Start:pSpans[0].End]
	var pBuf [8]wire.TopLevelField
	pfn, pfOver, pfok := wire.ScanTopLevelFields(partRaw, pBuf[:])
	if !pfok || pfOver {
		return d.decodeFull(data, emit)
	}
	var textRaw, thoughtRaw []byte
	for i := range pfn {
		f := pBuf[i]
		switch {
		case f.KeyEquals(partRaw, "text"):
			textRaw = f.ValRaw(partRaw)
		case f.KeyEquals(partRaw, "thought"):
			thoughtRaw = f.ValRaw(partRaw)
		default:
			return d.decodeFull(data, emit)
		}
	}
	isThought := false
	if len(thoughtRaw) > 0 && !isJSONNull(thoughtRaw) {
		switch string(thoughtRaw) {
		case "true":
			isThought = true
		case "false":
			isThought = false
		default:
			return d.decodeFull(data, emit)
		}
	}
	nextDst, txt, txtBuf, rawJSON, tok := decodeValidatedEventText(d.strBuf, textRaw, borrow)
	if !tok {
		return d.decodeFull(data, emit)
	}
	d.strBuf = nextDst
	if len(txtBuf) > 0 || txt != "" {
		kind := KText
		if isThought {
			kind = KThink
		}
		emit(Event{Kind: kind, Text: txt, textBuf: txtBuf, rawJSON: rawJSON})
	}
	d.strBuf = capScratch(d.strBuf)
	return false, nil
}

func (d *geminiDecoder) decodeFull(data []byte, emit func(Event)) (bool, error) {
	var ch struct {
		Response *geminiChunk    `json:"response"`
		Error    json.RawMessage `json:"error"`
		geminiChunk
	}
	if json.Unmarshal(data, &ch) != nil {
		return geminiChunkEndsBytes(data), nil
	}
	if len(ch.Error) > 0 && !bytes.Equal(bytes.TrimSpace(ch.Error), []byte("null")) {
		emit(Event{Kind: KError})
		return true, nil
	}
	c := ch.geminiChunk
	if ch.Response != nil {
		c = *ch.Response
	}
	if c.UsageMetadata != nil {
		u := c.UsageMetadata
		cand := clampTokenCount(u.Candidates)
		thoughts := clampTokenCount(u.Thoughts)
		fit := fromMeterUsage(d.prompt.Fit(meter.Usage{
			CacheRead: clampTokenCount(u.Cached),
			Output:    satAddToken(cand, thoughts),
			Reasoning: thoughts,
		}, clampTokenCount(u.Prompt)))
		d.usage = &fit
	}
	if !d.started {
		d.started = true
		var prompt Usage
		if d.usage != nil {
			prompt = Usage{Input: d.usage.Input, CacheRead: d.usage.CacheRead}
		}
		emit(Event{Kind: KStart, MsgID: c.ResponseID, Model: c.ModelVersion, Usage: prompt})
	}
	ended := false
	for _, cand := range c.Candidates {
		for _, p := range cand.Content.Parts {
			switch {
			case p.FunctionCall != nil:
				id := p.FunctionCall.ID
				if id == "" {
					id = "call_" + newID()
				}
				args := p.FunctionCall.Args
				if len(args) == 0 || string(args) == "null" {
					args = json.RawMessage("{}")
				}
				d.tools = true
				emit(Event{Kind: KToolStart, ID: id, Name: geminiToolOfCall(p.FunctionCall.Name)})
				emit(Event{Kind: KToolArgs, Text: string(args)})
			case p.Thought:
				if p.Text != "" {
					emit(Event{Kind: KThink, Text: p.Text})
				}
				if p.Signature != "" {
					emit(Event{Kind: KSig, Text: p.Signature})
				}
			case p.ExecutableCode != nil || p.CodeExecutionResult != nil:
				if t := ranCode(p); t != "" {
					emit(Event{Kind: KText, Text: t})
				}
			case p.Text != "":
				emit(Event{Kind: KText, Text: p.Text})
			}
		}
		if cand.FinishReason != "" {
			ended = true
			if !d.stopped {
				d.stopped = true
				stop := stopFromGemini(cand.FinishReason)
				if d.tools && stop == "stop" {
					stop = "tool"
				}
				emit(Event{Kind: KStop, Stop: stop})
			}
		}
	}
	if d.stopped && d.usage != nil {
		emit(Event{Kind: KUsage, Usage: *d.usage})
		d.usage = nil
	}
	return ended, nil
}

type geminiEncoder struct {
	w         *wire.SSEWriter
	model     string
	id        string
	started   bool
	tool      *Part
	args      strings.Builder
	meta      streamMeta
	chunkTail []byte
	buf       []byte
}

func (e *geminiEncoder) emitBuf(b []byte) {
	_ = e.w.EventBytes("", b)
	e.buf = capScratch(b)
}

func (e *geminiEncoder) chunk(parts []map[string]any, finish string, usage map[string]any) {
	if len(parts) == 0 && finish == "" && usage == nil {
		return
	}
	if parts == nil {
		parts = []map[string]any{}
	}
	cand := map[string]any{"content": map[string]any{"role": "model", "parts": parts}, "index": 0}
	if finish != "" {
		cand["finishReason"] = finish
	}
	msg := map[string]any{"candidates": []map[string]any{cand}, "modelVersion": e.model, "responseId": e.id}
	if usage != nil {
		msg["usageMetadata"] = usage
	}
	e.w.Event("", msg)
}

// external: Google GenAI SDK parses SSE data lines sequentially and fails on SSE comment keepalives.
func (e *geminiEncoder) keepalive() {}

func (e *geminiEncoder) start(ev Event) {
	if e.started {
		return
	}
	e.started = true
	e.id = ev.MsgID
	if e.id == "" {
		e.id = newID()
	}
	if ev.Model != "" {
		e.model = ev.Model
	}
	tail := make([]byte, 0, 64+len(e.model)+len(e.id))
	tail = append(tail, `,"role":"model"},"index":0}],"modelVersion":`...)
	tail = appendJSONString(tail, e.model)
	tail = append(tail, `,"responseId":`...)
	tail = appendJSONString(tail, e.id)
	tail = append(tail, '}')
	e.chunkTail = tail
	e.w.Begin()
}

func (e *geminiEncoder) flushTool() {
	if e.tool == nil {
		return
	}
	e.tool.Args = parseArgs(e.args.String())
	e.chunk(geminiParts([]Part{*e.tool}), "", nil)
	e.tool = nil
	e.args.Reset()
}

func (e *geminiEncoder) event(ev Event) {
	if ev.Kind != KStart && !e.started {
		e.start(Event{})
	}
	switch ev.Kind {
	case KStart:
		e.start(ev)
	case KText:
		e.flushTool()
		if ev.hasText() {
			b := append(e.buf[:0], `{"candidates":[{"content":{"parts":[{"text":`...)
			b = ev.appendJSONText(b)
			b = append(b, `}]`...)
			b = append(b, e.chunkTail...)
			e.emitBuf(b)
		}
	case KThink:
		e.flushTool()
		if ev.hasText() {
			b := append(e.buf[:0], `{"candidates":[{"content":{"parts":[{"text":`...)
			b = ev.appendJSONText(b)
			b = append(b, `,"thought":true}]`...)
			b = append(b, e.chunkTail...)
			e.emitBuf(b)
		}
	case KSig:
		e.flushTool()
		b := append(e.buf[:0], `{"candidates":[{"content":{"parts":[{"text":"","thought":true,"thoughtSignature":`...)
		b = ev.appendJSONText(b)
		b = append(b, `}]`...)
		b = append(b, e.chunkTail...)
		e.emitBuf(b)
	case KToolStart:
		e.flushTool()
		e.tool = &Part{Kind: ToolCall, ID: ev.ID, Name: ev.Name}
	case KToolArgs:
		if e.tool != nil {
			ev.writeTextTo(&e.args)
		}
	case KError:
		b := append(e.buf[:0], `{"error":{"code":`...)
		b = strconv.AppendInt(b, http.StatusBadGateway, 10)
		b = append(b, `,"message":`...)
		b = appendJSONString(b, errorEventText(ev))
		b = append(b, `,"status":"INTERNAL"}}`...)
		e.emitBuf(b)
	}
	e.meta.add(ev)
}

func (e *geminiEncoder) finish() {
	if !e.started {
		e.start(Event{})
	}
	e.flushTool()
	e.chunk(nil, stopToGemini(e.meta.finalStop()), e.meta.usage.gemini())
}

func renderGemini(res Result, model string) []byte {
	if res.Model != "" {
		model = res.Model
	}
	id := res.ID
	if id == "" {
		id = newID()
	}
	cand := map[string]any{
		"content":      map[string]any{"role": "model", "parts": geminiParts(res.Parts)},
		"finishReason": stopToGemini(res.Stop),
		"index":        0,
	}
	return marshal(map[string]any{
		"candidates":    []map[string]any{cand},
		"usageMetadata": res.Usage.gemini(),
		"modelVersion":  model,
		"responseId":    id,
	})
}

func GeminiUpstreamPathAndQuery(model string, stream bool, baseQuery string) (path, query string) {
	action := "generateContent"
	if stream {
		action = "streamGenerateContent"
	}
	path = "v1beta/models/" + url.PathEscape(model) + ":" + action
	if !stream {
		return path, baseQuery
	}
	q, _ := url.ParseQuery(baseQuery)
	if q == nil {
		q = url.Values{}
	}
	q.Set("alt", "sse")
	return path, q.Encode()
}

func geminiChunkEndsBytes(data []byte) bool {
	if !bytes.Contains(data, []byte(`"finishReason"`)) && !bytes.Contains(data, []byte(`"error"`)) {
		return false
	}
	var ch struct {
		Error    json.RawMessage `json:"error"`
		Response *struct {
			Candidates []struct {
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
		} `json:"response"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
	}
	if json.Unmarshal(data, &ch) != nil {
		return false
	}
	if len(ch.Error) > 0 && !bytes.Equal(bytes.TrimSpace(ch.Error), []byte("null")) {
		return true
	}
	cands := ch.Candidates
	if ch.Response != nil {
		cands = ch.Response.Candidates
	}
	for _, c := range cands {
		if c.FinishReason != "" {
			return true
		}
	}
	return false
}
