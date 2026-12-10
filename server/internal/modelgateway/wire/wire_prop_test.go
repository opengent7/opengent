package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

// propProtoStruct mirrors the protocol and structural fields read by gateway
// parsers (meter, policy, pii, translate) so encoding/json struct decoding
// (which uses strings.EqualFold) can be cross-checked against a strict
// case-sensitive JSON parser.
type propProtoStruct struct {
	Model              string             `json:"model"`
	Stream             *bool              `json:"stream"`
	PreviousResponseID string             `json:"previous_response_id"`
	Conversation       any                `json:"conversation"`
	Store              *bool              `json:"store"`
	MaxTokens          any                `json:"max_tokens"`
	MaxCompletion      any                `json:"max_completion_tokens"`
	MaxOutput          any                `json:"max_output_tokens"`
	ReasoningEffort    string             `json:"reasoning_effort"`
	Instructions       string             `json:"instructions"`
	Thinking           *propThinking      `json:"thinking"`
	OutputConfig       *propEffortObj     `json:"output_config"`
	Reasoning          *propEffortObj     `json:"reasoning"`
	StreamOptions      *propStreamOptions `json:"stream_options"`
	System             any                `json:"system"`
	Messages           []propContainer    `json:"messages"`
	Input              any                `json:"input"`
	Tools              []propTool         `json:"tools"`
	Functions          []propFunc         `json:"functions"`
}

type propThinking struct {
	Type         string `json:"type"`
	BudgetTokens any    `json:"budget_tokens"`
}

type propEffortObj struct {
	Effort string `json:"effort"`
}

type propStreamOptions struct {
	IncludeUsage *bool `json:"include_usage"`
}

type propContainer struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Text      string          `json:"text"`
	Content   any             `json:"content"`
	Output    any             `json:"output"`
	Arguments string          `json:"arguments"`
	Name      string          `json:"name"`
	ToolCalls []propToolCall  `json:"tool_calls"`
	Tools     []propTool      `json:"tools"`
	Source    *propDocSource  `json:"source"`
	ImageURL  any             `json:"image_url"`
	Input     json.RawMessage `json:"input"`
}

type propDocSource struct {
	Type string `json:"type"`
	Data string `json:"data"`
}

type propToolCall struct {
	Type     string    `json:"type"`
	Function *propFunc `json:"function"`
}

type propTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Function    *propFunc       `json:"function"`
	Tools       []propTool      `json:"tools"`
	InputSchema json.RawMessage `json:"input_schema"`
	Parameters  json.RawMessage `json:"parameters"`
}

type propFunc struct {
	Name       string          `json:"name"`
	Arguments  string          `json:"arguments"`
	Parameters json.RawMessage `json:"parameters"`
}

// strictCaseSensitiveDecode decodes a JSON request using strictly case-sensitive
// exact-key matching and rejects any duplicate exact keys at the top level or
// inside protocol containers.
func decodeStrictObjectMap(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	out := make(map[string]json.RawMessage)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k, ok := kt.(string)
		if !ok {
			return nil, errors.New("expected string key")
		}
		if _, dup := out[k]; dup {
			return nil, errors.New("duplicate key: " + k)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return out, nil
}

func strictCaseSensitiveDecode(proto Protocol, body []byte) (propProtoStruct, error) {
	root, err := decodeStrictObjectMap(body)
	if err != nil {
		return propProtoStruct{}, err
	}
	var out propProtoStruct
	if raw, ok := root["model"]; ok {
		_ = json.Unmarshal(raw, &out.Model)
	}
	if raw, ok := root["stream"]; ok {
		_ = json.Unmarshal(raw, &out.Stream)
	}
	if raw, ok := root["previous_response_id"]; ok {
		_ = json.Unmarshal(raw, &out.PreviousResponseID)
	}
	if raw, ok := root["conversation"]; ok {
		_ = json.Unmarshal(raw, &out.Conversation)
	}
	if raw, ok := root["store"]; ok {
		_ = json.Unmarshal(raw, &out.Store)
	}
	if raw, ok := root["max_tokens"]; ok {
		_ = json.Unmarshal(raw, &out.MaxTokens)
	}
	if raw, ok := root["max_completion_tokens"]; ok {
		_ = json.Unmarshal(raw, &out.MaxCompletion)
	}
	if raw, ok := root["max_output_tokens"]; ok {
		_ = json.Unmarshal(raw, &out.MaxOutput)
	}
	if raw, ok := root["reasoning_effort"]; ok {
		_ = json.Unmarshal(raw, &out.ReasoningEffort)
	}
	if raw, ok := root["instructions"]; ok {
		_ = json.Unmarshal(raw, &out.Instructions)
	}
	if raw, ok := root["thinking"]; ok {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) == nil && m != nil {
			th := &propThinking{}
			if v, ok := m["type"]; ok {
				_ = json.Unmarshal(v, &th.Type)
			}
			if v, ok := m["budget_tokens"]; ok {
				_ = json.Unmarshal(v, &th.BudgetTokens)
			}
			out.Thinking = th
		}
	}
	if raw, ok := root["output_config"]; ok {
		out.OutputConfig = strictDecodeEffort(raw)
	}
	if raw, ok := root["reasoning"]; ok {
		out.Reasoning = strictDecodeEffort(raw)
	}
	if raw, ok := root["stream_options"]; ok {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) == nil && m != nil {
			so := &propStreamOptions{}
			if v, ok := m["include_usage"]; ok {
				_ = json.Unmarshal(v, &so.IncludeUsage)
			}
			out.StreamOptions = so
		}
	}
	if raw, ok := root["system"]; ok {
		_ = json.Unmarshal(raw, &out.System)
	}
	if (proto == Anthropic || proto == Chat) && root["messages"] != nil {
		out.Messages = strictDecodeContainers(root["messages"])
	}
	if raw, ok := root["input"]; ok {
		_ = json.Unmarshal(raw, &out.Input)
	}
	if raw, ok := root["tools"]; ok {
		out.Tools = strictDecodeTools(raw)
	}
	if raw, ok := root["functions"]; ok {
		out.Functions = strictDecodeFuncs(raw)
	}
	return out, nil
}

func strictDecodeEffort(raw json.RawMessage) *propEffortObj {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	e := &propEffortObj{}
	if v, ok := m["effort"]; ok {
		_ = json.Unmarshal(v, &e.Effort)
	}
	return e
}

func strictDecodeContainers(raw json.RawMessage) []propContainer {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]propContainer, len(items))
	for i, item := range items {
		var m map[string]json.RawMessage
		if json.Unmarshal(item, &m) != nil || m == nil {
			continue
		}
		var c propContainer
		if v, ok := m["type"]; ok {
			_ = json.Unmarshal(v, &c.Type)
		}
		if v, ok := m["role"]; ok {
			_ = json.Unmarshal(v, &c.Role)
		}
		if v, ok := m["text"]; ok {
			_ = json.Unmarshal(v, &c.Text)
		}
		if v, ok := m["content"]; ok {
			_ = json.Unmarshal(v, &c.Content)
		}
		if v, ok := m["output"]; ok {
			_ = json.Unmarshal(v, &c.Output)
		}
		if v, ok := m["arguments"]; ok {
			_ = json.Unmarshal(v, &c.Arguments)
		}
		if v, ok := m["name"]; ok {
			_ = json.Unmarshal(v, &c.Name)
		}
		if v, ok := m["tool_calls"]; ok {
			var tcs []json.RawMessage
			if json.Unmarshal(v, &tcs) == nil {
				c.ToolCalls = make([]propToolCall, len(tcs))
				for j, tcRaw := range tcs {
					var tm map[string]json.RawMessage
					if json.Unmarshal(tcRaw, &tm) == nil && tm != nil {
						if tv, ok := tm["type"]; ok {
							_ = json.Unmarshal(tv, &c.ToolCalls[j].Type)
						}
						if fv, ok := tm["function"]; ok {
							c.ToolCalls[j].Function = strictDecodeFunc(fv)
						}
					}
				}
			}
		}
		if v, ok := m["tools"]; ok {
			c.Tools = strictDecodeTools(v)
		}
		if v, ok := m["source"]; ok {
			var sm map[string]json.RawMessage
			if json.Unmarshal(v, &sm) == nil && sm != nil {
				ds := &propDocSource{}
				if tv, ok := sm["type"]; ok {
					_ = json.Unmarshal(tv, &ds.Type)
				}
				if dv, ok := sm["data"]; ok {
					_ = json.Unmarshal(dv, &ds.Data)
				}
				c.Source = ds
			}
		}
		if v, ok := m["image_url"]; ok {
			_ = json.Unmarshal(v, &c.ImageURL)
		}
		if v, ok := m["input"]; ok {
			c.Input = bytes.Clone(v)
		}
		out[i] = c
	}
	return out
}

func strictDecodeTools(raw json.RawMessage) []propTool {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]propTool, len(items))
	for i, item := range items {
		var m map[string]json.RawMessage
		if json.Unmarshal(item, &m) != nil || m == nil {
			continue
		}
		var tl propTool
		if v, ok := m["type"]; ok {
			_ = json.Unmarshal(v, &tl.Type)
		}
		if v, ok := m["name"]; ok {
			_ = json.Unmarshal(v, &tl.Name)
		}
		if v, ok := m["function"]; ok {
			tl.Function = strictDecodeFunc(v)
		}
		if v, ok := m["tools"]; ok {
			tl.Tools = strictDecodeTools(v)
		}
		if v, ok := m["input_schema"]; ok {
			tl.InputSchema = bytes.Clone(v)
		}
		if v, ok := m["parameters"]; ok {
			tl.Parameters = bytes.Clone(v)
		}
		out[i] = tl
	}
	return out
}

func strictDecodeFuncs(raw json.RawMessage) []propFunc {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]propFunc, len(items))
	for i, item := range items {
		if fn := strictDecodeFunc(item); fn != nil {
			out[i] = *fn
		}
	}
	return out
}

func strictDecodeFunc(raw json.RawMessage) *propFunc {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	fn := &propFunc{}
	if v, ok := m["name"]; ok {
		_ = json.Unmarshal(v, &fn.Name)
	}
	if v, ok := m["arguments"]; ok {
		_ = json.Unmarshal(v, &fn.Arguments)
	}
	if v, ok := m["parameters"]; ok {
		fn.Parameters = bytes.Clone(v)
	}
	return fn
}

// propRawField represents an ordered JSON object member with raw key token and raw value token.
type propRawField struct {
	keyRaw string // raw JSON string token including quotes
	valRaw string // raw JSON value
}

func renderRawObj(fields []propRawField) []byte {
	var b strings.Builder
	b.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(f.keyRaw)
		b.WriteByte(':')
		b.WriteString(f.valRaw)
	}
	b.WriteByte('}')
	return []byte(b.String())
}

func jsonQuote(s string) string {
	return string(AppendJSONString(nil, s))
}

// mutateKeyFolded produces a non-canonical EqualFold JSON key token for key,
// using ASCII case-flipping or Unicode U+017F (ſ) / U+212A (K) folding
// (both raw UTF-8 and JSON \uXXXX escape forms).
func mutateKeyFolded(g *proptest.Gen, key string, preferUnicode bool) string {
	var skPos []int
	var letterPos []int
	for i := range len(key) {
		c := key[i]
		if c >= 'a' && c <= 'z' {
			letterPos = append(letterPos, i)
			if c == 's' || c == 'k' {
				skPos = append(skPos, i)
			}
		}
	}
	if preferUnicode && len(skPos) > 0 {
		idx := proptest.OneOf(g, skPos...)
		escaped := g.Bool()
		var rep string
		if key[idx] == 's' {
			if escaped {
				rep = `\u017f`
			} else {
				rep = "\u017f"
			}
		} else {
			if escaped {
				rep = `\u212a`
			} else {
				rep = "\u212a"
			}
		}
		return `"` + key[:idx] + rep + key[idx+1:] + `"`
	}
	b := []byte(key)
	flips := g.Int(1, len(letterPos))
	chosen := proptest.Shuffle(g, letterPos)[:flips]
	for _, idx := range chosen {
		b[idx] -= 'a' - 'A'
	}
	return `"` + string(b) + `"`
}

// genOpaqueUserObject generates arbitrary user payload JSON containing uppercase,
// Unicode-folded, and structural-looking keys that MUST be accepted inside
// tool_use.input, metadata, parameters, and input_schema.
func genOpaqueUserObject(g *proptest.Gen) string {
	candidates := []propRawField{
		{keyRaw: `"Type"`, valRaw: jsonQuote(g.AlphaNum(1, 8))},
		{keyRaw: `"CONTENT"`, valRaw: jsonQuote(g.UTF8(1, 10))},
		{keyRaw: `"MAX_TOKENS"`, valRaw: strconv.Itoa(g.Int(1, 9999))},
		{keyRaw: `"\u017ftream"`, valRaw: "true"},
		{keyRaw: `"to\u212aen"`, valRaw: `{"Input":1,"Effort":"high"}`},
		{keyRaw: `"Name"`, valRaw: jsonQuote("user_" + g.AlphaNum(1, 6))},
		{keyRaw: `"Budget_Tokens"`, valRaw: `{"Nested":{"Type":"custom","Data":"x"}}`},
	}
	n := g.Int(2, len(candidates))
	picked := proptest.Shuffle(g, candidates)[:n]
	return string(renderRawObj(picked))
}

func genCanonicalRequestFields(g *proptest.Gen, proto Protocol) []propRawField {
	fields := []propRawField{
		{keyRaw: `"model"`, valRaw: jsonQuote("m-" + g.AlphaNum(2, 8))},
		{keyRaw: `"stream"`, valRaw: strconv.FormatBool(g.Bool())},
	}
	if g.Bool() {
		fields = append(fields, propRawField{keyRaw: `"metadata"`, valRaw: genOpaqueUserObject(g)})
	}
	// Optionally add extra custom non-protocol top-level keys (sometimes >16 to exercise seenMap spill).
	extraCount := proptest.OneOf(g, 0, 1, 3, 18)
	for i := range extraCount {
		fields = append(fields, propRawField{
			keyRaw: jsonQuote("x_custom_" + strconv.Itoa(i)),
			valRaw: jsonQuote(g.AlphaNum(1, 6)),
		})
	}

	switch proto {
	case Anthropic:
		fields = append(fields,
			propRawField{keyRaw: `"max_tokens"`, valRaw: strconv.Itoa(g.Int(64, 8192))},
			propRawField{
				keyRaw: `"system"`,
				valRaw: `[{"type":"text","text":` + jsonQuote("sys "+g.AlphaNum(1, 8)) + `}]`,
			},
			propRawField{
				keyRaw: `"thinking"`,
				valRaw: `{"type":"enabled","budget_tokens":` + strconv.Itoa(g.Int(128, 2048)) + `}`,
			},
			propRawField{
				keyRaw: `"output_config"`,
				valRaw: `{"effort":"` + proptest.OneOf(g, "low", "medium", "high") + `"}`,
			},
			propRawField{
				keyRaw: `"tools"`,
				valRaw: `[{"name":"lookup","input_schema":` + genOpaqueUserObject(g) + `}]`,
			},
			propRawField{
				keyRaw: `"messages"`,
				valRaw: `[{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"lookup","input":` + genOpaqueUserObject(g) + `},{"type":"document","source":{"type":"text","data":` + jsonQuote(g.AlphaNum(1, 8)) + `}}]},{"role":"user","content":[{"type":"text","text":` + jsonQuote(g.UTF8(1, 8)) + `}]}]`,
			},
		)
	case Chat:
		fields = append(fields,
			propRawField{keyRaw: `"max_completion_tokens"`, valRaw: strconv.Itoa(g.Int(64, 4096))},
			propRawField{keyRaw: `"reasoning_effort"`, valRaw: jsonQuote(proptest.OneOf(g, "low", "medium", "high"))},
			propRawField{keyRaw: `"stream_options"`, valRaw: `{"include_usage":` + strconv.FormatBool(g.Bool()) + `}`},
			propRawField{
				keyRaw: `"tools"`,
				valRaw: `[{"type":"function","function":{"name":"run","parameters":` + genOpaqueUserObject(g) + `}}]`,
			},
			propRawField{
				keyRaw: `"functions"`,
				valRaw: `[{"name":"legacy_fn","parameters":` + genOpaqueUserObject(g) + `}]`,
			},
			propRawField{
				keyRaw: `"messages"`,
				valRaw: `[{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"run","arguments":"{\"Type\":\"x\"}"}}]},{"role":"user","content":[{"type":"text","text":` + jsonQuote(g.AlphaNum(1, 10)) + `}]}]`,
			},
		)
	case Responses:
		fields = append(fields,
			propRawField{keyRaw: `"max_output_tokens"`, valRaw: strconv.Itoa(g.Int(64, 4096))},
			propRawField{keyRaw: `"previous_response_id"`, valRaw: jsonQuote("resp_" + g.AlphaNum(4, 10))},
			propRawField{keyRaw: `"store"`, valRaw: strconv.FormatBool(g.Bool())},
			propRawField{keyRaw: `"instructions"`, valRaw: jsonQuote("inst " + g.AlphaNum(1, 8))},
			propRawField{keyRaw: `"reasoning"`, valRaw: `{"effort":"` + proptest.OneOf(g, "low", "medium", "high") + `"}`},
			propRawField{
				keyRaw: `"tools"`,
				valRaw: `[{"type":"namespace","name":"ns","tools":[{"type":"function","name":"exec","parameters":` + genOpaqueUserObject(g) + `}]}]`,
			},
			propRawField{
				keyRaw: `"input"`,
				valRaw: `[{"type":"message","role":"user","content":[{"type":"input_text","text":` + jsonQuote(g.UTF8(1, 8)) + `}],"input":` + genOpaqueUserObject(g) + `},{"type":"tool_search_output","tools":[{"type":"function","name":"exec"}]}]`,
			},
		)
	case Gemini:
		fields = append(fields,
			propRawField{
				keyRaw: `"systemInstruction"`,
				valRaw: `{"parts":[{"text":` + jsonQuote("sys "+g.AlphaNum(1, 8)) + `}]}`,
			},
			propRawField{
				keyRaw: `"generationConfig"`,
				valRaw: `{"maxOutputTokens":` + strconv.Itoa(g.Int(64, 4096)) + `}`,
			},
			propRawField{
				keyRaw: `"contents"`,
				valRaw: `[{"role":"user","parts":[{"text":` + jsonQuote(g.UTF8(1, 8)) + `}]}]`,
			},
		)
	}
	return proptest.Shuffle(g, fields)
}

func assertZeroParserDifferential(t *testing.T, proto Protocol, body []byte) {
	t.Helper()
	var goDecoded propProtoStruct
	if err := json.Unmarshal(body, &goDecoded); err != nil {
		t.Fatalf("valid accepted body failed encoding/json unmarshal: %v\nbody=%s", err, body)
	}
	strictDecoded, err := strictCaseSensitiveDecode(proto, body)
	if err != nil {
		t.Fatalf("valid accepted body failed strict decode: %v\nbody=%s", err, body)
	}
	// Only compare container fields active for the given protocol.
	if proto == Responses {
		goDecoded.Messages = nil
		strictDecoded.Messages = nil
	}
	if !reflect.DeepEqual(goDecoded, strictDecoded) {
		t.Fatalf("parser differential detected on accepted %s body:\n  go:     %+v\n  strict: %+v\n  body:   %s",
			proto, goDecoded, strictDecoded, body)
	}
}

func TestPropRejectAmbiguousRequestKeysDifferential(t *testing.T) {
	protocols := Protocols()
	topProtoKeysWithSK := []string{
		"stream", "max_tokens", "max_completion_tokens", "max_output_tokens",
		"previous_response_id", "conversation", "store", "reasoning_effort",
		"instructions", "thinking", "reasoning", "stream_options", "tools",
		"functions", "system", "messages",
	}

	proptest.Check(t, 240, func(t *testing.T, g *proptest.Gen) {
		proto := proptest.OneOf(g, protocols...)
		baseFields := genCanonicalRequestFields(g, proto)
		canonicalBody := renderRawObj(baseFields)

		// 1. Canonical request with arbitrary user payloads inside opaque fields MUST be accepted.
		if err := RejectAmbiguousRequestKeys(proto, canonicalBody); err != nil {
			t.Fatalf("canonical %s request rejected: %v\nbody=%s", proto, err, canonicalBody)
		}
		// 2. Zero parser differential on accepted body.
		assertZeroParserDifferential(t, proto, canonicalBody)

		// 3. Inject a random adversarial mutation and assert ErrAmbiguousRequestJSON.
		mutKind := g.Int(0, 7)
		var mutated []byte
		var mutDesc string

		switch mutKind {
		case 0: // Exact or folded duplicate of an existing top-level key.
			dup := proptest.OneOf(g, baseFields...)
			var rawKey string
			if g.Bool() {
				rawKey = dup.keyRaw
				mutDesc = "top-exact-dup:" + dup.keyRaw
			} else {
				var unq string
				_ = json.Unmarshal([]byte(dup.keyRaw), &unq)
				rawKey = mutateKeyFolded(g, unq, g.Bool())
				mutDesc = "top-folded-dup:" + rawKey
			}
			f2 := append(append([]propRawField(nil), baseFields...), propRawField{keyRaw: rawKey, valRaw: dup.valRaw})
			mutated = renderRawObj(proptest.Shuffle(g, f2))

		case 1: // ASCII case-flipped protocol top-level key.
			var protoIndices []int
			for i, f := range baseFields {
				var unq string
				_ = json.Unmarshal([]byte(f.keyRaw), &unq)
				if isProto, _ := classifyProtocolTopKey(proto, []byte(unq)); isProto {
					protoIndices = append(protoIndices, i)
				}
			}
			idx := proptest.OneOf(g, protoIndices...)
			var unq string
			_ = json.Unmarshal([]byte(baseFields[idx].keyRaw), &unq)
			f2 := append([]propRawField(nil), baseFields...)
			f2[idx].keyRaw = mutateKeyFolded(g, unq, false)
			mutDesc = "top-ascii-flip:" + f2[idx].keyRaw
			mutated = renderRawObj(f2)

		case 2: // Unicode ſ/K folded protocol top-level key.
			target := proptest.OneOf(g, topProtoKeysWithSK...)
			foldedKey := mutateKeyFolded(g, target, true)
			var f2 []propRawField
			for _, f := range baseFields {
				var unq string
				_ = json.Unmarshal([]byte(f.keyRaw), &unq)
				if unq != target {
					f2 = append(f2, f)
				}
			}
			f2 = append(f2, propRawField{keyRaw: foldedKey, valRaw: `null`})
			mutDesc = "top-unicode-fold:" + foldedKey
			mutated = renderRawObj(proptest.Shuffle(g, f2))

		case 3: // Nested case-flipped or Unicode-folded structural key inside protocol container.
			preferUnicode := g.Bool()
			var containerKey, containerVal string
			switch proto {
			case Anthropic:
				switch g.Int(0, 4) {
				case 0:
					k := mutateKeyFolded(g, proptest.OneOf(g, "type", "text", "role", "content", "input", "source", "data"), preferUnicode)
					containerKey = `"messages"`
					containerVal = `[{"role":"user","content":[{"type":"document","source":{"type":"text","data":"a"},` + k + `:"evil"}]}]`
				case 1:
					k := mutateKeyFolded(g, proptest.OneOf(g, "type", "text"), preferUnicode)
					containerKey = `"system"`
					containerVal = `[{` + k + `:"x"}]`
				case 2:
					k := mutateKeyFolded(g, proptest.OneOf(g, "type", "budget_tokens"), preferUnicode)
					containerKey = `"thinking"`
					containerVal = `{` + k + `:1024}`
				case 3:
					k := mutateKeyFolded(g, "effort", false)
					containerKey = `"output_config"`
					containerVal = `{` + k + `:"high"}`
				default:
					k := mutateKeyFolded(g, proptest.OneOf(g, "name", "input_schema"), preferUnicode)
					containerKey = `"tools"`
					containerVal = `[{` + k + `:"x"}]`
				}
			case Chat:
				switch g.Int(0, 3) {
				case 0:
					k := mutateKeyFolded(g, proptest.OneOf(g, "role", "content", "tool_calls", "type", "text", "function", "arguments", "name", "image_url"), preferUnicode)
					containerKey = `"messages"`
					containerVal = `[{` + k + `:"x"}]`
				case 1:
					k := mutateKeyFolded(g, "include_usage", preferUnicode)
					containerKey = `"stream_options"`
					containerVal = `{` + k + `:true}`
				case 2:
					k := mutateKeyFolded(g, proptest.OneOf(g, "type", "function", "name", "parameters"), preferUnicode)
					containerKey = `"tools"`
					containerVal = `[{"type":"function","function":{` + k + `:"x"}}]`
				default:
					k := mutateKeyFolded(g, proptest.OneOf(g, "name", "parameters"), preferUnicode)
					containerKey = `"functions"`
					containerVal = `[{` + k + `:"x"}]`
				}
			case Responses:
				switch g.Int(0, 2) {
				case 0:
					k := mutateKeyFolded(g, proptest.OneOf(g, "type", "role", "content", "text", "output", "tools", "arguments", "input"), preferUnicode)
					containerKey = `"input"`
					containerVal = `[{` + k + `:"x"}]`
				case 1:
					k := mutateKeyFolded(g, "effort", false)
					containerKey = `"reasoning"`
					containerVal = `{` + k + `:"high"}`
				default:
					k := mutateKeyFolded(g, proptest.OneOf(g, "type", "name", "tools", "parameters"), preferUnicode)
					containerKey = `"tools"`
					containerVal = `[{"type":"namespace","tools":[{` + k + `:"x"}]}]`
				}
			case Gemini:
				k := mutateKeyFolded(g, proptest.OneOf(g, "role", "text", "data", "name"), preferUnicode)
				containerKey = `"contents"`
				containerVal = `[{` + k + `:"x"}]`
			}
			var f2 []propRawField
			for _, f := range baseFields {
				if f.keyRaw != containerKey {
					f2 = append(f2, f)
				}
			}
			f2 = append(f2, propRawField{keyRaw: containerKey, valRaw: containerVal})
			mutDesc = "nested-noncanon:" + containerKey + ":" + containerVal
			mutated = renderRawObj(proptest.Shuffle(g, f2))

		case 4: // Nested duplicate structural key (exact or folded) inside a container.
			subKey := proptest.OneOf(g, "type", "text", "content", "role", "budget_tokens", "effort", "include_usage", "name", "tools", "data")
			dupKey := jsonQuote(subKey)
			if g.Bool() {
				dupKey = mutateKeyFolded(g, subKey, g.Bool())
			}
			var containerKey string
			switch subKey {
			case "include_usage":
				containerKey = `"stream_options"`
			case "effort":
				containerKey = `"reasoning"`
			case "name", "tools":
				containerKey = `"tools"`
			default:
				containerKey = `"thinking"`
			}
			var val string
			if containerKey == `"tools"` {
				val = `[{` + jsonQuote(subKey) + `:"a",` + dupKey + `:"b"}]`
			} else {
				val = `{` + jsonQuote(subKey) + `:"a",` + dupKey + `:"b"}`
			}
			var f2 []propRawField
			for _, f := range baseFields {
				if f.keyRaw != containerKey {
					f2 = append(f2, f)
				}
			}
			f2 = append(f2, propRawField{keyRaw: containerKey, valRaw: val})
			mutDesc = "nested-dup:" + containerKey + ":" + subKey
			mutated = renderRawObj(f2)

		case 5: // Trailing garbage after closing brace.
			tail := proptest.OneOf(g, `{"extra":1}`, ` 123`, ` []`, ` "x"`, `,`, ` null`, ` garbage`)
			mutDesc = "trailing-garbage:" + tail
			mutated = append(bytes.Clone(canonicalBody), tail...)

		case 6: // Excessive structural nesting (> maxStrictInspectDepth = 16).
			depth := g.Int(maxStrictInspectDepth+1, maxStrictInspectDepth+6)
			var nested string
			if g.Bool() {
				nested = strings.Repeat(`{"content":`, depth) + `"leaf"` + strings.Repeat(`}`, depth)
			} else {
				nested = strings.Repeat(`[`, depth) + `"leaf"` + strings.Repeat(`]`, depth)
			}
			containerKey := `"messages"`
			switch proto {
			case Responses:
				containerKey = `"input"`
			case Gemini:
				containerKey = `"contents"`
			}
			var f2 []propRawField
			for _, f := range baseFields {
				if f.keyRaw != containerKey {
					f2 = append(f2, f)
				}
			}
			f2 = append(f2, propRawField{keyRaw: containerKey, valRaw: nested})
			mutDesc = "deep-nesting:" + strconv.Itoa(depth)
			mutated = renderRawObj(f2)

		case 7: // Random fuzzy object: if accepted, MUST still satisfy zero parser differential!
			// Also check empty object with trailing bytes is rejected.
			if g.Bool() {
				mutDesc = "empty-with-trailing"
				mutated = []byte(`{} ` + proptest.OneOf(g, `{}`, `1`, `"a"`))
			} else {
				// Build an object with random protocol + custom keys; ensure no differential if accepted.
				k1 := proptest.OneOf(g, "model", "stream", "max_tokens", "x_alpha", "X_Beta")
				val1 := `"v"`
				switch k1 {
				case "stream":
					val1 = `true`
				case "max_tokens":
					val1 = `128`
				}
				if g.Bool() && (k1 == "model" || k1 == "stream" || k1 == "max_tokens") {
					k1 = mutateKeyFolded(g, k1, g.Bool())
				} else {
					k1 = jsonQuote(k1)
				}
				probe := []byte(`{` + k1 + `:` + val1 + `,"x_ok":1}`)
				if err := RejectAmbiguousRequestKeys(proto, probe); err == nil {
					assertZeroParserDifferential(t, proto, probe)
				}
				// Still verify a guaranteed rejection case for this iteration.
				mutDesc = "unicode-dup-stream"
				mutated = []byte(`{"model":"m","stream":true,"\u017ftream":false}`)
			}
		}

		err := RejectAmbiguousRequestKeys(proto, mutated)
		if !errors.Is(err, ErrAmbiguousRequestJSON) {
			t.Fatalf("mutation %q on %s was not rejected with ErrAmbiguousRequestJSON: got %v\nbody=%s",
				mutDesc, proto, err, mutated)
		}
	})
}

type sliceChunksReader struct {
	chunks [][]byte
	idx    int
	off    int
}

func (r *sliceChunksReader) Read(p []byte) (int, error) {
	for r.idx < len(r.chunks) && r.off >= len(r.chunks[r.idx]) {
		r.idx++
		r.off = 0
	}
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	chunk := r.chunks[r.idx][r.off:]
	n := copy(p, chunk)
	r.off += n
	return n, nil
}

type sseRecord struct {
	event string
	data  string
}

func collectSSE(r io.Reader) ([]sseRecord, int, error) {
	var out []sseRecord
	aliveCount := 0
	err := ReadSSEAlive(r, func(event, data string) error {
		out = append(out, sseRecord{event: event, data: data})
		return nil
	}, func() {
		aliveCount++
	})
	return out, aliveCount, err
}

func TestPropReadSSEChunkingInvarianceAndSizeCap(t *testing.T) {
	lineEndings := []string{"\n", "\r\n", "\r"}
	eventNames := []string{"", "message_start", "content_block_delta", "response.output_text.delta", "error", "ping"}

	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		var raw bytes.Buffer
		eol := func() string { return proptest.OneOf(g, lineEndings...) }
		items := g.Int(1, 14)
		for range items {
			switch g.Int(0, 3) {
			case 0: // Standard SSE event with optional event: header and 1..4 data: lines.
				if ev := proptest.OneOf(g, eventNames...); ev != "" {
					raw.WriteString("event:")
					if g.Bool() {
						raw.WriteByte(' ')
					}
					raw.WriteString(ev)
					raw.WriteString(eol())
				}
				lines := g.Int(1, 4)
				for range lines {
					raw.WriteString("data:")
					if g.Bool() {
						raw.WriteByte(' ')
					}
					if g.Bool() {
						raw.WriteString(`{"k":` + jsonQuote(g.UTF8(0, 12)) + `}`)
					} else {
						raw.WriteString(g.AlphaNum(0, 16))
					}
					raw.WriteString(eol())
				}
				raw.WriteString(eol())

			case 1: // Comment line(s).
				raw.WriteByte(':')
				if g.Bool() {
					raw.WriteByte(' ')
				}
				raw.WriteString(g.AlphaNum(0, 12))
				raw.WriteString(eol())

			case 2: // Bare JSON error (single-line or multi-line).
				if g.Bool() {
					raw.WriteString(`{"error":{"type":"rate_limit","msg":` + jsonQuote(g.AlphaNum(1, 8)) + `}}`)
					raw.WriteString(eol())
				} else {
					raw.WriteString("{")
					raw.WriteString(eol())
					raw.WriteString(`  "error": {"code": ` + strconv.Itoa(g.Int(400, 529)) + `}`)
					raw.WriteString(eol())
					raw.WriteString("}")
					raw.WriteString(eol())
				}

			case 3: // Extra blank line or event-only line with no data.
				if g.Bool() {
					raw.WriteString("event: orphan")
					raw.WriteString(eol())
				}
				raw.WriteString(eol())
			}
		}

		// Optionally append a trailing unterminated event with no final EOL.
		if g.Bool() {
			raw.WriteString("data: " + g.AlphaNum(1, 12))
		}

		whole := raw.Bytes()
		wantEvents, wantAlive, wantErr := collectSSE(bytes.NewReader(whole))
		if wantErr != nil {
			t.Fatalf("whole ReadSSE unexpected error: %v", wantErr)
		}

		chunks := g.ChunkSplit(whole, 1, 32)
		gotEvents, gotAlive, gotErr := collectSSE(&sliceChunksReader{chunks: chunks})
		if gotErr != nil {
			t.Fatalf("chunked ReadSSE unexpected error: %v", gotErr)
		}
		if !slices.Equal(gotEvents, wantEvents) {
			t.Fatalf("chunked SSE events differ:\n  got:  %+v\n  want: %+v", gotEvents, wantEvents)
		}
		if gotAlive != wantAlive {
			t.Fatalf("chunked SSE alive count differs: got %d, want %d", gotAlive, wantAlive)
		}
	})

	// Streaming size-cap check: events exceeding maxSSEEvent (32 MiB) MUST fail with ErrSSEEventTooLarge
	// across randomized chunking and line sizes without allocating 32 MiB up front.
	proptest.Check(t, 4, func(t *testing.T, g *proptest.Gen) {
		linePayloadLen := proptest.OneOf(g, 32<<10, 64<<10, 128<<10)
		chunkSize := proptest.OneOf(g, 1024, 4096, 16384, 65536)
		eol := proptest.OneOf(g, "\n", "\r\n", "\r")
		line := append([]byte("data: "), bytes.Repeat([]byte{'a'}, linePayloadLen)...)
		line = append(line, eol...)

		// Emit enough lines so cumulative data bytes strictly exceed maxSSEEvent.
		linesNeeded := maxSSEEvent/linePayloadLen + 2
		r := &repeatingChunkReader{
			unit:      line,
			remaining: linesNeeded,
			maxRead:   chunkSize,
		}
		err := ReadSSE(r, func(_, _ string) error { return nil })
		if !errors.Is(err, ErrSSEEventTooLarge) {
			t.Fatalf("expected ErrSSEEventTooLarge (linePayload=%d chunk=%d), got %v",
				linePayloadLen, chunkSize, err)
		}
	})
}

type repeatingChunkReader struct {
	unit      []byte
	remaining int
	off       int
	maxRead   int
}

func (r *repeatingChunkReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if r.off >= len(r.unit) {
		r.remaining--
		r.off = 0
		if r.remaining <= 0 {
			return 0, io.EOF
		}
	}
	limit := min(len(p), r.maxRead, len(r.unit)-r.off)
	n := copy(p[:limit], r.unit[r.off:r.off+limit])
	r.off += n
	return n, nil
}

// genRandomJSONValue generates varied valid RFC 8259 JSON values including
// nested arrays/objects, floats, exponents, HTML chars, and escaped strings.
func genRandomJSONValue(g *proptest.Gen, depth int) string {
	maxChoice := 6
	if depth >= 3 {
		maxChoice = 4
	}
	switch g.Int(0, maxChoice) {
	case 0: // Numbers with distinct textual representations (1.0, -0, exponents).
		return proptest.OneOf(g,
			"0", "-0", "1.0", "42", "-123", "3.14159", "1e5", "2.5E-3", "100.00",
			strconv.Itoa(g.Int(-10000, 10000)),
		)
	case 1: // Booleans & null.
		return proptest.OneOf(g, "true", "false", "null")
	case 2: // Plain & HTML-sensitive strings.
		return jsonQuote(proptest.OneOf(g,
			"hello", "<script>&amp;</script>", `a"b\c`, "line1\nline2\t!",
			"中文🚀", "a<b&c>d", g.UTF8(0, 12),
		))
	case 3: // Manually escaped string containing \u0041 or \u2028.
		return `"` + g.AlphaNum(0, 5) + proptest.OneOf(g, `\u0041`, `\"`, `\\`, `\/`, `\n`, `<&>`) + g.AlphaNum(0, 5) + `"`
	case 4: // Empty containers.
		return proptest.OneOf(g, "[]", "{}", "[ ]", "{ }")
	case 5: // Nested array with varied whitespace.
		n := g.Int(1, 4)
		var b strings.Builder
		b.WriteString("[")
		for i := range n {
			if i > 0 {
				b.WriteString(proptest.OneOf(g, ",", ", ", " , "))
			}
			b.WriteString(genRandomJSONValue(g, depth+1))
		}
		b.WriteString("]")
		return b.String()
	default: // Nested object with varied whitespace.
		n := g.Int(1, 3)
		var b strings.Builder
		b.WriteString("{")
		for i := range n {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(jsonQuote("n" + strconv.Itoa(i) + "_" + g.AlphaNum(1, 4)))
			b.WriteString(proptest.OneOf(g, ":", ": ", " : "))
			b.WriteString(genRandomJSONValue(g, depth+1))
		}
		b.WriteString("}")
		return b.String()
	}
}

type oracleEntry struct {
	keyRaw string
	key    string
	valRaw string
}

// applySpliceOracle is an independent encoding/json-backed reference model for TopLevelObject.Splice.
func applySpliceOracle(entries []oracleEntry, ops []SpliceOp) (map[string]any, map[string]string, error) {
	if len(ops) == 0 {
		outMap := make(map[string]any, len(entries))
		untouched := make(map[string]string, len(entries))
		for _, e := range entries {
			var v any
			dec := json.NewDecoder(strings.NewReader(e.valRaw))
			dec.UseNumber()
			if err := dec.Decode(&v); err != nil {
				return nil, nil, err
			}
			outMap[e.key] = v
			untouched[e.key] = e.valRaw
		}
		return outMap, untouched, nil
	}

	emitted := make([]bool, len(ops))
	var outEntries []oracleEntry
	untouched := make(map[string]string)

	for idx, e := range entries {
		matchedOp := -1
		for oi, op := range ops {
			switch op.Kind {
			case SpliceSetExact, SpliceDeleteExact:
				if e.key == op.Key {
					matchedOp = oi
				}
			case SpliceSetFolded, SpliceDeleteFolded:
				if strings.EqualFold(e.key, op.Key) {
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
			outEntries = append(outEntries, e)
			untouched[e.key] = e.valRaw
			continue
		}
		op := ops[matchedOp]
		switch op.Kind {
		case SpliceDeleteExact, SpliceDeleteFolded, SpliceDeleteIndex:
		case SpliceSetExact, SpliceSetFolded, SpliceReplaceIndex:
			if !emitted[matchedOp] {
				outEntries = append(outEntries, oracleEntry{
					key:    op.Key,
					valRaw: string(op.RawValue),
				})
				emitted[matchedOp] = true
			}
		}
	}

	for oi, op := range ops {
		if emitted[oi] {
			continue
		}
		if op.Kind == SpliceSetExact || op.Kind == SpliceSetFolded {
			outEntries = append(outEntries, oracleEntry{
				key:    op.Key,
				valRaw: string(op.RawValue),
			})
		}
	}

	outMap := make(map[string]any, len(outEntries))
	for _, e := range outEntries {
		var v any
		dec := json.NewDecoder(strings.NewReader(e.valRaw))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		outMap[e.key] = v
	}
	return outMap, untouched, nil
}

func TestPropTopLevelSpliceEquivalence(t *testing.T) {
	// Distinct lowercase ASCII key pool (with s/k letters so folded aliases exercise U+017F & U+212A).
	keyPool := []string{
		"model", "stream", "max_tokens", "system", "tools",
		"reasoning", "store", "effort", "alpha_k", "beta_s",
		"gamma", "delta",
	}

	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		pool := proptest.Shuffle(g, keyPool)
		numBase := g.Int(0, 8)
		var entries []oracleEntry

		for i := range numBase {
			baseKey := pool[i]
			// Occasionally add folded aliases (uppercase / U+017F / U+212A) for keys we will target with folded ops.
			keyRaw := jsonQuote(baseKey)
			decodedKey := baseKey
			if g.Int(0, 3) == 0 {
				keyRaw = mutateKeyFolded(g, baseKey, g.Bool())
				_ = json.Unmarshal([]byte(keyRaw), &decodedKey)
			}
			entries = append(entries, oracleEntry{
				keyRaw: keyRaw,
				key:    decodedKey,
				valRaw: genRandomJSONValue(g, 0),
			})
			// Optionally emit a second folded alias for the same canonical key to test folded deduplication.
			if g.Int(0, 4) == 0 {
				aliasRaw := mutateKeyFolded(g, baseKey, g.Bool())
				var aliasKey string
				_ = json.Unmarshal([]byte(aliasRaw), &aliasKey)
				if aliasKey != decodedKey {
					entries = append(entries, oracleEntry{
						keyRaw: aliasRaw,
						key:    aliasKey,
						valRaw: genRandomJSONValue(g, 0),
					})
				}
			}
		}

		// Render source JSON with varied whitespace.
		var srcBuf strings.Builder
		srcBuf.WriteString(proptest.OneOf(g, "", " ", "\n\t"))
		srcBuf.WriteByte('{')
		for i, e := range entries {
			if i > 0 {
				srcBuf.WriteString(proptest.OneOf(g, ",", ", ", " , "))
			}
			srcBuf.WriteString(e.keyRaw)
			srcBuf.WriteString(proptest.OneOf(g, ":", ": ", " : "))
			srcBuf.WriteString(e.valRaw)
		}
		srcBuf.WriteByte('}')
		srcBuf.WriteString(proptest.OneOf(g, "", " ", "\n"))
		src := []byte(srcBuf.String())

		obj, ok := ParseTopLevelObject(src)
		if !ok {
			t.Fatalf("ParseTopLevelObject rejected valid generated object: %s", src)
		}
		if len(obj.Fields) != len(entries) {
			t.Fatalf("field count mismatch: got %d, want %d", len(obj.Fields), len(entries))
		}

		// Generate random pairwise-disjoint ops (each canonical key targeted at most once).
		opTargets := proptest.Shuffle(g, keyPool)[:g.Int(0, 6)]
		var ops []SpliceOp
		targetedFold := make(map[string]bool, len(opTargets))
		for _, target := range opTargets {
			targetedFold[target] = true
			// Check whether entries contains folded aliases for this target; if so, prefer folded op.
			hasNonExactAlias := false
			for _, e := range entries {
				if strings.EqualFold(e.key, target) && e.key != target {
					hasNonExactAlias = true
					break
				}
			}
			var kind SpliceOpKind
			if hasNonExactAlias {
				kind = proptest.OneOf(g, SpliceSetFolded, SpliceDeleteFolded)
			} else {
				kind = proptest.OneOf(g, SpliceSetExact, SpliceSetFolded, SpliceDeleteExact, SpliceDeleteFolded)
			}
			op := SpliceOp{Kind: kind, Key: target}
			if kind == SpliceSetExact || kind == SpliceSetFolded {
				op.RawValue = []byte(genRandomJSONValue(g, 0))
			}
			ops = append(ops, op)
		}
		// Optionally add an index-based op targeting an untouched field index.
		if len(entries) > 0 && g.Bool() {
			var untargetedIdx []int
			for idx, e := range entries {
				if !targetedFold[foldCanonical(e.key)] {
					untargetedIdx = append(untargetedIdx, idx)
				}
			}
			if len(untargetedIdx) > 0 {
				pick := proptest.OneOf(g, untargetedIdx...)
				if g.Bool() {
					ops = append(ops, SpliceOp{Kind: SpliceDeleteIndex, Index: pick})
				} else {
					ops = append(ops, SpliceOp{
						Kind:     SpliceReplaceIndex,
						Index:    pick,
						Key:      entries[pick].key,
						RawValue: []byte(genRandomJSONValue(g, 0)),
					})
				}
			}
		}

		// Ensure no remaining untouched keys have duplicate decoded keys (so map oracle is unambiguous).
		untouchedSeen := make(map[string]int)
		for _, e := range entries {
			matched := false
			for _, op := range ops {
				if (op.Kind == SpliceSetExact || op.Kind == SpliceDeleteExact) && e.key == op.Key {
					matched = true
					break
				}
				if (op.Kind == SpliceSetFolded || op.Kind == SpliceDeleteFolded) && strings.EqualFold(e.key, op.Key) {
					matched = true
					break
				}
			}
			if !matched {
				untouchedSeen[e.key]++
			}
		}
		for _, count := range untouchedSeen {
			if count > 1 {
				return
			}
		}

		out := obj.Splice(ops...)
		if !json.Valid(out) {
			t.Fatalf("Splice produced invalid JSON:\n  src=%s\n  ops=%+v\n  out=%s", src, ops, out)
		}
		outObj, ok := ParseTopLevelObject(out)
		if !ok {
			t.Fatalf("ParseTopLevelObject rejected Splice output: %s", out)
		}

		// 1. Equivalence with independent encoding/json oracle.
		wantMap, untouchedRaw, err := applySpliceOracle(entries, ops)
		if err != nil {
			t.Fatalf("oracle error: %v", err)
		}
		gotMap := make(map[string]any)
		dec := json.NewDecoder(bytes.NewReader(out))
		dec.UseNumber()
		if err := dec.Decode(&gotMap); err != nil {
			t.Fatalf("encoding/json failed to decode Splice output: %v\nout=%s", err, out)
		}
		if !reflect.DeepEqual(gotMap, wantMap) {
			t.Fatalf("Splice output diverges from oracle:\n  got:  %#v\n  want: %#v\n  src:  %s\n  out:  %s",
				gotMap, wantMap, src, out)
		}

		// 2. Untouched fields MUST be preserved byte-for-byte verbatim!
		gotRawByKey := make(map[string]string, len(outObj.Fields))
		for _, f := range outObj.Fields {
			var k string
			if err := json.Unmarshal(out[f.KeyStart:f.KeyEnd], &k); err != nil {
				t.Fatalf("failed to unmarshal output key: %v", err)
			}
			gotRawByKey[k] = string(f.ValRaw(out))
		}
		for k, wantValBytes := range untouchedRaw {
			gotValBytes, exists := gotRawByKey[k]
			if !exists {
				t.Fatalf("untouched key %q missing from Splice output %s", k, out)
			}
			if gotValBytes != wantValBytes {
				t.Fatalf("untouched field %q mutated bytes:\n  got:  %s\n  want: %s", k, gotValBytes, wantValBytes)
			}
		}
	})
}
