package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
)

// Rejects duplicate or non-canonical EqualFold keys to prevent Go encoding/json vs case-sensitive upstream parser differentials.
var ErrAmbiguousRequestJSON = errors.New("ambiguous or non-canonical JSON fields")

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

// Checked only inside protocol containers (never tool_use.input/metadata/schemas) to avoid rejecting user tool payloads.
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

// Maps strings to their unicode.SimpleFold minimum representative so 's'/'S'/'\u017f' and 'k'/'K'/'\u212a' collide.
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

// Rejects duplicate or EqualFold-aliased protocol keys before meter/policy/pii/translate; non-object/malformed JSON returns nil for meter's 400.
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
		switch fc {
		case "CONTENT", "OUTPUT", "TOOL_CALLS", "FUNCTION":
			if err := inspectStructuralArrayOrObject(val, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}
