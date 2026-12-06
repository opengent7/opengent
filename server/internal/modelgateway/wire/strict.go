package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
)

// ErrAmbiguousRequestJSON 表示请求体包含重复键（含大小写/Unicode 折叠重复）或非规范大小写/Unicode 折叠的协议控制键，
// 可能在 Go encoding/json（大小写不敏感、后键覆盖）与严格区分大小写的上游解析器之间制造解析差异。
var ErrAmbiguousRequestJSON = errors.New("ambiguous or non-canonical JSON fields")

// protocolTopKeys 列出三种推理协议在顶层具有路由、状态、策略或护栏语义的控制与内容键（全部为规范小写 ASCII）。
var protocolTopKeys = map[string]string{
	"MODEL":                 "model",
	"STREAM":                "stream",
	"STREAM_OPTIONS":        "stream_options",
	"PREVIOUS_RESPONSE_ID":  "previous_response_id",
	"CONVERSATION":          "conversation",
	"STORE":                 "store",
	"MAX_TOKENS":            "max_tokens",
	"MAX_COMPLETION_TOKENS": "max_completion_tokens",
	"MAX_OUTPUT_TOKENS":     "max_output_tokens",
	"THINKING":              "thinking",
	"OUTPUT_CONFIG":         "output_config",
	"REASONING":             "reasoning",
	"REASONING_EFFORT":      "reasoning_effort",
	"TOOLS":                 "tools",
	"FUNCTIONS":             "functions",
	"MESSAGES":              "messages",
	"SYSTEM":                "system",
	"INSTRUCTIONS":          "instructions",
	"INPUT":                 "input",
}

// structuralSubKeys 列出仅在协议结构容器（messages/input/system/thinking/output_config/reasoning）内校验的协议键。
// 不进入 tool_use.input、metadata 或工具参数 schema，以免误伤用户自定义工具负载。
var structuralSubKeys = map[string]string{
	"TYPE":          "type",
	"TEXT":          "text",
	"CONTENT":       "content",
	"OUTPUT":        "output",
	"ARGUMENTS":     "arguments",
	"FUNCTION":      "function",
	"TOOL_CALLS":    "tool_calls",
	"TOOLS":         "tools",
	"BUDGET_TOKENS": "budget_tokens",
	"EFFORT":        "effort",
	"IMAGE_URL":     "image_url",
	"ROLE":          "role",
	"INPUT":         "input",
}

const maxStrictInspectDepth = 16

// foldCanonical 把字符串映射为与 strings.EqualFold 等价类的规范代表串（基于 unicode.SimpleFold 最小码位），
// 确保 's'/'S'/'\u017f'（长 s）与 'k'/'K'/'\u212a'（开尔文符）全部落入同一规范键。
func foldCanonical(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0 && r < 128 {
			if r >= 'a' && r <= 'z' {
				r -= 'a' - 'A'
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
		b.WriteRune(minR)
	}
	return b.String()
}

// RejectAmbiguousRequestKeys 在 `/m/` 入口（meter / policy / pii / translate 之前）拒绝：
//  1. 顶层任意重复键（含精确重复及大小写/Unicode 折叠重复，如 "max_tokens"+"max_tokens" 或 "stream"+"STREAM"）；
//  2. 顶层任何与协议控制/内容键发生 EqualFold 碰撞的非规范小写键（如 "MAX_TOKENS"、"rea\u017foning"、"TOOLS"）；
//  3. 协议结构容器（messages/system/input/thinking/output_config/reasoning）内结构键的重复或非规范大小写/Unicode 折叠别名。
//
// 非 JSON 对象或语法错误返回 nil，交由下游 meter.ReadRequestMeta 按原有 400 文案统一拒绝。
func RejectAmbiguousRequestKeys(proto Protocol, body []byte) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil
	}
	seen := make(map[string]struct{}, 16)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil
		}
		fc := foldCanonical(key)
		if _, dup := seen[fc]; dup {
			return ErrAmbiguousRequestJSON
		}
		seen[fc] = struct{}{}
		if canonical, isProto := protocolTopKeys[fc]; isProto && key != canonical {
			return ErrAmbiguousRequestJSON
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil
		}
		if err := inspectTopContainer(proto, fc, raw); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ErrAmbiguousRequestJSON
	}
	return nil
}

func inspectTopContainer(proto Protocol, foldedKey string, raw json.RawMessage) error {
	switch foldedKey {
	case "THINKING", "OUTPUT_CONFIG", "REASONING":
		return inspectStructuralObject(raw, 1)
	case "SYSTEM":
		if proto == Anthropic {
			return inspectStructuralArrayOrObject(raw, 1)
		}
	case "MESSAGES":
		if proto == Anthropic || proto == Chat {
			return inspectStructuralArrayOrObject(raw, 1)
		}
	case "INPUT":
		if proto == Responses {
			return inspectStructuralArrayOrObject(raw, 1)
		}
	}
	return nil
}

func inspectStructuralArrayOrObject(raw json.RawMessage, depth int) error {
	if depth >= maxStrictInspectDepth {
		return ErrAmbiguousRequestJSON
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	switch trimmed[0] {
	case '{':
		return inspectStructuralObject(trimmed, depth)
	case '[':
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if _, err := dec.Token(); err != nil {
			return nil
		}
		for dec.More() {
			var el json.RawMessage
			if err := dec.Decode(&el); err != nil {
				return nil
			}
			if err := inspectStructuralArrayOrObject(el, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func inspectStructuralObject(raw json.RawMessage, depth int) error {
	if depth >= maxStrictInspectDepth {
		return ErrAmbiguousRequestJSON
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil
	}
	seen := make(map[string]struct{}, 8)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil
		}
		fc := foldCanonical(key)
		if canonical, isSub := structuralSubKeys[fc]; isSub {
			if _, dup := seen[fc]; dup {
				return ErrAmbiguousRequestJSON
			}
			seen[fc] = struct{}{}
			if key != canonical {
				return ErrAmbiguousRequestJSON
			}
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil
		}
		// 仅继续深入协议自身的结构容器，不进入 tool_use.input 或用户自定义工具参数对象。
		switch fc {
		case "CONTENT", "OUTPUT", "TOOL_CALLS", "FUNCTION":
			if err := inspectStructuralArrayOrObject(val, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}
