// 来源：yetone/magpie internal/gateway/sniff.go@36f6f507ae873249e3bde3d482147e6a5dc80e01（MIT，见 ../LICENSE.magpie）。
// 仅提取白名单元数据，错误事件只置失败标志，不解码 error 内容。

package meter

import (
	"bytes"
	"encoding/json"
	"mime"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	maxJSONBody = 8 << 20
	// external: Large Codex / Responses turns echo tool schemas in response.completed (>1 MiB); match wire.maxSSEEvent.
	maxSSEEvent    = 32 << 20
	maxRetainedBuf = 64 << 10
)

var (
	prefixEvent = []byte("event:")
	prefixData  = []byte("data:")
	quotedError = []byte(`"error"`)
	doneMarker  = []byte("[DONE]")
	nullLiteral = []byte("null")
)

const (
	sniffEndedSeen uint8 = 1 << iota
	sniffEndedTerminalValid
)

type Sniffer struct {
	proto          wire.Protocol
	sse            bool
	buf            []byte
	scan           int
	skipLF         bool
	data           []byte
	end            jsonEnd
	over           bool
	u              Usage
	prompt         PromptCount
	served         string
	ended          uint8
	failed         bool
	final, closing bool
	metered        bool
	firstContent   time.Time
}

func NewSniffer(proto wire.Protocol, contentType string) *Sniffer {
	return &Sniffer{proto: proto, sse: isEventStreamContentType(contentType)}
}

func isEventStreamContentType(ct string) bool {
	if ct == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err == nil {
		return mt == "text/event-stream"
	}
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = ct[:idx]
	}
	return strings.EqualFold(strings.TrimSpace(ct), "text/event-stream")
}

func (s *Sniffer) Write(b []byte) (int, error) {
	n := len(b)
	if !s.sse {
		if s.over || len(s.buf)+len(b) > maxJSONBody {
			s.over, s.buf = true, nil
			return n, nil
		}
		s.buf = append(s.buf, b...)
		return n, nil
	}
	if s.skipLF && len(b) > 0 {
		s.skipLF = false
		if b[0] == '\n' {
			b = b[1:]
		}
	}
	if len(s.buf) == 0 {
		off := 0
		for off < len(b) {
			i := indexSSEBreak(b[off:])
			if i < 0 {
				break
			}
			term := off + i
			next := term + 1
			if b[term] == '\r' {
				if term+1 < len(b) {
					if b[term+1] == '\n' {
						next = term + 2
					}
				} else {
					s.skipLF = true
				}
			}
			s.line(b[off:term])
			off = next
		}
		if off < len(b) {
			rem := b[off:]
			if len(rem) > maxSSEEvent {
				s.buf = nil
				s.scan = 0
				s.skipLF = false
				s.data = nil
				s.end = jsonEnd{}
			} else {
				s.buf = append(s.buf, rem...)
				s.scan = len(s.buf)
			}
		}
		return n, nil
	}
	s.buf = append(s.buf, b...)
	off := 0
	for off < len(s.buf) {
		if s.scan < off || s.scan > len(s.buf) {
			s.scan = off
		}
		i := indexSSEBreak(s.buf[s.scan:])
		if i < 0 {
			s.scan = len(s.buf)
			break
		}
		term := s.scan + i
		next := term + 1
		if s.buf[term] == '\r' {
			if term+1 < len(s.buf) {
				if s.buf[term+1] == '\n' {
					next = term + 2
				}
			} else {
				s.skipLF = true
			}
		}
		s.line(s.buf[off:term])
		off = next
		s.scan = off
	}
	if off == len(s.buf) {
		if cap(s.buf) > maxRetainedBuf {
			s.buf = nil
		} else {
			s.buf = s.buf[:0]
		}
		s.scan = 0
	} else if off > 0 {
		rem := copy(s.buf, s.buf[off:])
		s.buf = s.buf[:rem]
		s.scan = rem
	}
	if len(s.buf) > maxSSEEvent {
		s.buf = nil
		s.scan = 0
		s.skipLF = false
		s.data = nil
		s.end = jsonEnd{}
	}
	return n, nil
}

func indexSSEBreak(b []byte) int {
	lf := bytes.IndexByte(b, '\n')
	if lf >= 0 {
		if cr := bytes.IndexByte(b[:lf], '\r'); cr >= 0 {
			return cr
		}
		return lf
	}
	return bytes.IndexByte(b, '\r')
}

func (s *Sniffer) resetData() {
	if cap(s.data) > maxRetainedBuf {
		s.data = nil
	} else {
		s.data = s.data[:0]
	}
	s.end = jsonEnd{}
}

type jsonEnd struct {
	fed      int
	open     int
	some     bool
	str, esc bool
	bad      bool
}

func (j *jsonEnd) feed(b []byte) {
	for _, c := range b {
		switch {
		case j.esc:
			j.esc = false
		case j.str:
			switch c {
			case '\\':
				j.esc = true
			case '"':
				j.str = false
			}
		case c == '"':
			j.str, j.some = true, true
		case c == '{' || c == '[':
			j.open++
			j.some = true
		case c == '}' || c == ']':
			j.open--
			j.some = true
		case c != ' ' && c != '\t' && c != '\n' && c != '\r':
			j.some = true
		}
	}
}

func (j *jsonEnd) may() bool { return !j.bad && j.some && !j.str && j.open <= 0 }

func (s *Sniffer) line(line []byte) {
	if len(line) == 0 {
		s.flushEvent()
		s.final = s.final || s.closing
		s.closing = false
		return
	}
	if rest, ok := bytes.CutPrefix(line, prefixEvent); ok {
		ev := bytes.TrimSpace(rest)
		if lastEventBytes(ev) {
			switch string(ev) {
			case "error", "response.failed":
				s.ended |= sniffEndedSeen
				s.failed = true
			default:
				if s.proto != wire.Responses {
					s.ended |= sniffEndedSeen
				}
				s.closing = true
			}
		}
		return
	}
	if rest, ok := bytes.CutPrefix(line, prefixData); ok {
		if len(rest) > 0 && rest[0] == ' ' {
			rest = rest[1:]
		}
		if len(s.data) == 0 {
			if len(rest) > maxSSEEvent {
				return
			}
			trimmed := bytes.TrimSpace(rest)
			if len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' {
				if s.parseJSON(trimmed) {
					return
				}
			}
			s.data = append(s.data, rest...)
			return
		}
		if len(s.data)+len(rest)+1 > maxSSEEvent {
			s.data = nil
			s.end = jsonEnd{}
			return
		}
		s.data = append(s.data, '\n')
		s.data = append(s.data, rest...)
		s.end.feed(s.data[s.end.fed:])
		s.end.fed = len(s.data)
		if s.end.may() {
			trimmed := bytes.TrimSpace(s.data)
			if len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' && s.parseJSON(trimmed) {
				s.resetData()
			} else {
				s.end.bad = true
			}
		}
		return
	}
	if len(s.data) == 0 {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' && bytes.Contains(trimmed, quotedError) {
			s.parseJSON(trimmed)
		}
	}
}

func (s *Sniffer) flushEvent() {
	if len(s.data) > 0 {
		s.parse(bytes.TrimSpace(s.data))
		s.resetData()
	}
}

func present(v json.RawMessage) bool {
	return len(v) > 0 && !bytes.Equal(v, nullLiteral)
}

func (s *Sniffer) parse(b []byte) {
	if s.sse && bytes.Equal(b, doneMarker) {
		if s.proto == wire.Responses {
			return
		}
		s.ended |= sniffEndedSeen | sniffEndedTerminalValid
		s.final = true
		return
	}
	s.parseJSON(b)
}

type rawStr struct {
	plain     []byte
	escaped   string
	isEscaped bool
}

func (r rawStr) empty() bool {
	if r.isEscaped {
		return r.escaped == ""
	}
	return len(r.plain) == 0
}

func (r rawStr) equals(want string) bool {
	if r.isEscaped {
		return r.escaped == want
	}
	return string(r.plain) == want
}

func (r rawStr) hasPrefix(prefix string) bool {
	if r.isEscaped {
		return strings.HasPrefix(r.escaped, prefix)
	}
	return len(r.plain) >= len(prefix) && string(r.plain[:len(prefix)]) == prefix
}

func (r rawStr) assignTo(dst *string) {
	if r.isEscaped {
		if r.escaped != "" && *dst != r.escaped {
			*dst = r.escaped
		}
		return
	}
	if len(r.plain) > 0 && *dst != string(r.plain) {
		*dst = string(r.plain)
	}
}

func decodeRawStr(raw []byte) (rawStr, bool) {
	if len(raw) == 0 || bytes.Equal(raw, nullLiteral) {
		return rawStr{}, true
	}
	if raw[0] != '"' {
		return rawStr{}, false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return rawStr{plain: inner}, true
	}
	var out string
	if json.Unmarshal(raw, &out) != nil {
		return rawStr{}, false
	}
	return rawStr{escaped: out, isEscaped: true}, true
}

var (
	sniffAnthDeltaPfx      = []byte(`{"type":"content_block_delta","index":`)
	sniffAnthTextDeltaMid  = []byte(`,"delta":{"type":"text_delta","text":`)
	sniffAnthThinkDeltaMid = []byte(`,"delta":{"type":"thinking_delta","thinking":`)
	sniffAnthToolDeltaMid  = []byte(`,"delta":{"type":"input_json_delta","partial_json":`)
	sniffRespTypePfx       = []byte(`{"type":"response.`)
	hintStopReason         = []byte(`stop_reason"`)
	hintFinishReason       = []byte(`finish_reason"`)
	hintFinishReasonCamel  = []byte(`finishReason"`)
)

func hasUpstreamStopHint(b []byte) bool {
	return bytes.Contains(b, hintStopReason) ||
		bytes.Contains(b, hintFinishReason) ||
		bytes.Contains(b, hintFinishReasonCamel)
}

func nonGeminiTopKeyFoldMatch(proto wire.Protocol, k []byte) bool {
	switch len(k) {
	case 2:
		return wire.EqualFoldASCIIBytes(k, "id")
	case 4:
		return wire.EqualFoldASCIIBytes(k, "type")
	case 5:
		return wire.EqualFoldASCIIBytes(k, "error") ||
			wire.EqualFoldASCIIBytes(k, "model") ||
			wire.EqualFoldASCIIBytes(k, "usage") ||
			wire.EqualFoldASCIIBytes(k, "delta")
	case 6:
		return proto == wire.Responses &&
			(wire.EqualFoldASCIIBytes(k, "status") || wire.EqualFoldASCIIBytes(k, "output"))
	case 7:
		if wire.EqualFoldASCIIBytes(k, "choices") {
			return true
		}
		return proto != wire.Chat && proto != wire.Responses && wire.EqualFoldASCIIBytes(k, "message")
	case 8:
		return proto == wire.Responses && wire.EqualFoldASCIIBytes(k, "response")
	case 10:
		return wire.EqualFoldASCIIBytes(k, "candidates")
	case 11:
		return wire.EqualFoldASCIIBytes(k, "stop_reason")
	case 13:
		return proto != wire.Chat && proto != wire.Responses && wire.EqualFoldASCIIBytes(k, "content_block")
	case 18:
		return proto == wire.Responses && wire.EqualFoldASCIIBytes(k, "incomplete_details")
	default:
		return false
	}
}

func deltaKeyFoldMatch(k []byte, wantAntContent bool) bool {
	switch len(k) {
	case 11:
		return wire.EqualFoldASCIIBytes(k, "stop_reason")
	case 4:
		return wantAntContent && (wire.EqualFoldASCIIBytes(k, "type") || wire.EqualFoldASCIIBytes(k, "text"))
	case 8:
		return wantAntContent && wire.EqualFoldASCIIBytes(k, "thinking")
	case 12:
		return wantAntContent && wire.EqualFoldASCIIBytes(k, "partial_json")
	default:
		return false
	}
}

func chatChoiceKeyFoldMatch(k []byte) bool {
	switch len(k) {
	case 5:
		return wire.EqualFoldASCIIBytes(k, "delta")
	case 13:
		return wire.EqualFoldASCIIBytes(k, "finish_reason")
	default:
		return false
	}
}

func chatChoiceDeltaKeyFoldMatch(k []byte) bool {
	switch len(k) {
	case 7:
		return wire.EqualFoldASCIIBytes(k, "content")
	case 9:
		return wire.EqualFoldASCIIBytes(k, "reasoning")
	case 10:
		return wire.EqualFoldASCIIBytes(k, "tool_calls")
	case 17:
		return wire.EqualFoldASCIIBytes(k, "reasoning_content")
	default:
		return false
	}
}

func tokenDetailsInputFoldMatch(k []byte) bool {
	switch len(k) {
	case 13:
		return wire.EqualFoldASCIIBytes(k, "cached_tokens")
	case 18:
		return wire.EqualFoldASCIIBytes(k, "cache_write_tokens")
	default:
		return false
	}
}

func tokenDetailsOutputFoldMatch(k []byte) bool {
	return len(k) == 16 && wire.EqualFoldASCIIBytes(k, "reasoning_tokens")
}

func serverToolUseKeyFoldMatch(k []byte) bool {
	return len(k) == 19 && wire.EqualFoldASCIIBytes(k, "web_search_requests")
}

func responsesUsageKeyFoldMatch(k []byte) bool {
	switch len(k) {
	case 12:
		return wire.EqualFoldASCIIBytes(k, "input_tokens") || wire.EqualFoldASCIIBytes(k, "total_tokens")
	case 13:
		return wire.EqualFoldASCIIBytes(k, "output_tokens")
	case 15:
		return wire.EqualFoldASCIIBytes(k, "server_tool_use")
	case 20:
		return wire.EqualFoldASCIIBytes(k, "input_tokens_details")
	case 21:
		return wire.EqualFoldASCIIBytes(k, "output_tokens_details")
	default:
		return false
	}
}

func chatUsageKeyFoldMatch(k []byte) bool {
	switch len(k) {
	case 12:
		return wire.EqualFoldASCIIBytes(k, "total_tokens")
	case 13:
		return wire.EqualFoldASCIIBytes(k, "prompt_tokens") || wire.EqualFoldASCIIBytes(k, "cached_tokens")
	case 15:
		return wire.EqualFoldASCIIBytes(k, "server_tool_use")
	case 16:
		return wire.EqualFoldASCIIBytes(k, "reasoning_tokens")
	case 17:
		return wire.EqualFoldASCIIBytes(k, "completion_tokens") || wire.EqualFoldASCIIBytes(k, "num_cached_tokens")
	case 21:
		return wire.EqualFoldASCIIBytes(k, "prompt_tokens_details")
	case 23:
		return wire.EqualFoldASCIIBytes(k, "prompt_cache_hit_tokens") || wire.EqualFoldASCIIBytes(k, "cache_read_input_tokens")
	case 25:
		return wire.EqualFoldASCIIBytes(k, "completion_tokens_details")
	case 27:
		return wire.EqualFoldASCIIBytes(k, "cache_creation_input_tokens")
	default:
		return false
	}
}

func anthropicUsageKeyFoldMatch(k []byte) bool {
	switch len(k) {
	case 12:
		return wire.EqualFoldASCIIBytes(k, "input_tokens")
	case 13:
		return wire.EqualFoldASCIIBytes(k, "output_tokens")
	case 14:
		return wire.EqualFoldASCIIBytes(k, "cache_creation")
	case 15:
		return wire.EqualFoldASCIIBytes(k, "server_tool_use")
	case 23:
		return wire.EqualFoldASCIIBytes(k, "cache_read_input_tokens")
	case 27:
		return wire.EqualFoldASCIIBytes(k, "cache_creation_input_tokens")
	default:
		return false
	}
}

func anthropicCacheCreationKeyFoldMatch(k []byte) bool {
	return len(k) == 25 &&
		(wire.EqualFoldASCIIBytes(k, "ephemeral_5m_input_tokens") || wire.EqualFoldASCIIBytes(k, "ephemeral_1h_input_tokens"))
}

func parseServerToolUseFast(raw []byte) (*serverToolUse, bool) {
	if bytes.Equal(raw, nullLiteral) {
		return nil, true
	}
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	var stBuf [4]wire.TopLevelField
	stn, stOver, stok := wire.ScanTopLevelFields(raw, stBuf[:])
	if !stok || stOver {
		return nil, false
	}
	var stu serverToolUse
	var seenWS bool
	for j := range stn {
		sf := &stBuf[j]
		if sf.HasEscape || sf.HasNonASCII {
			return nil, false
		}
		sk := raw[sf.KeyStart+1 : sf.KeyEnd-1]
		sv := raw[sf.ValStart:sf.ValEnd]
		switch string(sk) {
		case "web_search_requests":
			if seenWS {
				return nil, false
			}
			seenWS = true
			n, ok := parseJSONInt(sv)
			if !ok {
				return nil, false
			}
			stu.WebSearchRequests = n
		default:
			if serverToolUseKeyFoldMatch(sk) {
				return nil, false
			}
		}
	}
	return &stu, true
}

func parseChatUsageFast(raw []byte) (ChatUsage, bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return ChatUsage{}, false
	}
	var uBuf [16]wire.TopLevelField
	un, uOver, uok := wire.ScanTopLevelFields(raw, uBuf[:])
	if !uok || uOver {
		return ChatUsage{}, false
	}
	var out ChatUsage
	var seen uint16
	for i := range un {
		f := &uBuf[i]
		if f.HasEscape || f.HasNonASCII {
			return ChatUsage{}, false
		}
		k := raw[f.KeyStart+1 : f.KeyEnd-1]
		v := raw[f.ValStart:f.ValEnd]
		switch string(k) {
		case "prompt_tokens":
			if seen&(1<<0) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 0
			n, ok := parseJSONInt(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.PromptTokens = n
		case "completion_tokens":
			if seen&(1<<1) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 1
			n, ok := parseJSONInt(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.CompletionTokens = n
		case "total_tokens":
			if seen&(1<<2) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 2
			n, ok := parseJSONInt(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.TotalTokens = n
		case "prompt_tokens_details":
			if seen&(1<<3) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 3
			if bytes.Equal(v, nullLiteral) {
				continue
			}
			if len(v) == 0 || v[0] != '{' {
				return ChatUsage{}, false
			}
			var dBuf [6]wire.TopLevelField
			dn, dOver, dok := wire.ScanTopLevelFields(v, dBuf[:])
			if !dok || dOver {
				return ChatUsage{}, false
			}
			det := &struct {
				CachedTokens     int `json:"cached_tokens"`
				CacheWriteTokens int `json:"cache_write_tokens"`
			}{}
			var seenDet uint8
			for j := range dn {
				df := &dBuf[j]
				if df.HasEscape || df.HasNonASCII {
					return ChatUsage{}, false
				}
				dk := v[df.KeyStart+1 : df.KeyEnd-1]
				dv := v[df.ValStart:df.ValEnd]
				switch string(dk) {
				case "cached_tokens":
					if seenDet&(1<<0) != 0 {
						return ChatUsage{}, false
					}
					seenDet |= 1 << 0
					n, ok := parseJSONInt(dv)
					if !ok {
						return ChatUsage{}, false
					}
					det.CachedTokens = n
				case "cache_write_tokens":
					if seenDet&(1<<1) != 0 {
						return ChatUsage{}, false
					}
					seenDet |= 1 << 1
					n, ok := parseJSONInt(dv)
					if !ok {
						return ChatUsage{}, false
					}
					det.CacheWriteTokens = n
				default:
					if tokenDetailsInputFoldMatch(dk) {
						return ChatUsage{}, false
					}
				}
			}
			out.PromptTokensDetails = det
		case "completion_tokens_details":
			if seen&(1<<4) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 4
			if bytes.Equal(v, nullLiteral) {
				continue
			}
			if len(v) == 0 || v[0] != '{' {
				return ChatUsage{}, false
			}
			var dBuf [6]wire.TopLevelField
			dn, dOver, dok := wire.ScanTopLevelFields(v, dBuf[:])
			if !dok || dOver {
				return ChatUsage{}, false
			}
			det := &struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			}{}
			var seenOutDet bool
			for j := range dn {
				df := &dBuf[j]
				if df.HasEscape || df.HasNonASCII {
					return ChatUsage{}, false
				}
				dk := v[df.KeyStart+1 : df.KeyEnd-1]
				dv := v[df.ValStart:df.ValEnd]
				switch string(dk) {
				case "reasoning_tokens":
					if seenOutDet {
						return ChatUsage{}, false
					}
					seenOutDet = true
					n, ok := parseJSONInt(dv)
					if !ok {
						return ChatUsage{}, false
					}
					det.ReasoningTokens = n
				default:
					if tokenDetailsOutputFoldMatch(dk) {
						return ChatUsage{}, false
					}
				}
			}
			out.CompletionTokensDetails = det
		case "prompt_cache_hit_tokens":
			if seen&(1<<5) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 5
			n, ok := parseJSONInt(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.PromptCacheHitTokens = n
		case "cached_tokens":
			if seen&(1<<6) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 6
			n, ok := parseJSONInt(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.CachedTokens = n
		case "num_cached_tokens":
			if seen&(1<<7) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 7
			n, ok := parseJSONInt(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.NumCachedTokens = n
		case "cache_read_input_tokens":
			if seen&(1<<8) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 8
			n, ok := parseJSONInt(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.CacheReadInputTokens = n
		case "cache_creation_input_tokens":
			if seen&(1<<9) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 9
			n, ok := parseJSONInt(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.CacheCreationInputTokens = n
		case "reasoning_tokens":
			if seen&(1<<10) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 10
			n, ok := parseJSONInt(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.ReasoningTokens = n
		case "server_tool_use":
			if seen&(1<<11) != 0 {
				return ChatUsage{}, false
			}
			seen |= 1 << 11
			stu, ok := parseServerToolUseFast(v)
			if !ok {
				return ChatUsage{}, false
			}
			out.ServerToolUse = stu
		default:
			if chatUsageKeyFoldMatch(k) {
				return ChatUsage{}, false
			}
		}
	}
	return out, true
}

func parseAnthropicUsageFast(raw []byte) (aUsage, bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return aUsage{}, false
	}
	var uBuf [12]wire.TopLevelField
	un, uOver, uok := wire.ScanTopLevelFields(raw, uBuf[:])
	if !uok || uOver {
		return aUsage{}, false
	}
	var out aUsage
	var seen uint8
	for i := range un {
		f := &uBuf[i]
		if f.HasEscape || f.HasNonASCII {
			return aUsage{}, false
		}
		k := raw[f.KeyStart+1 : f.KeyEnd-1]
		v := raw[f.ValStart:f.ValEnd]
		switch string(k) {
		case "input_tokens":
			if seen&(1<<0) != 0 {
				return aUsage{}, false
			}
			seen |= 1 << 0
			if bytes.Equal(v, nullLiteral) {
				continue
			}
			n, ok := parseJSONInt(v)
			if !ok {
				return aUsage{}, false
			}
			in := n
			out.InputTokens = &in
		case "output_tokens":
			if seen&(1<<1) != 0 {
				return aUsage{}, false
			}
			seen |= 1 << 1
			n, ok := parseJSONInt(v)
			if !ok {
				return aUsage{}, false
			}
			out.OutputTokens = n
		case "cache_read_input_tokens":
			if seen&(1<<2) != 0 {
				return aUsage{}, false
			}
			seen |= 1 << 2
			n, ok := parseJSONInt(v)
			if !ok {
				return aUsage{}, false
			}
			out.CacheReadInputTokens = n
		case "cache_creation_input_tokens":
			if seen&(1<<3) != 0 {
				return aUsage{}, false
			}
			seen |= 1 << 3
			n, ok := parseJSONInt(v)
			if !ok {
				return aUsage{}, false
			}
			out.CacheCreationInputTokens = n
		case "cache_creation":
			if seen&(1<<4) != 0 {
				return aUsage{}, false
			}
			seen |= 1 << 4
			if bytes.Equal(v, nullLiteral) {
				continue
			}
			if len(v) == 0 || v[0] != '{' {
				return aUsage{}, false
			}
			var cBuf [6]wire.TopLevelField
			cn, cOver, cok := wire.ScanTopLevelFields(v, cBuf[:])
			if !cok || cOver {
				return aUsage{}, false
			}
			var cc aCacheCreation
			var seenCC uint8
			for j := range cn {
				cf := &cBuf[j]
				if cf.HasEscape || cf.HasNonASCII {
					return aUsage{}, false
				}
				ck := v[cf.KeyStart+1 : cf.KeyEnd-1]
				cv := v[cf.ValStart:cf.ValEnd]
				switch string(ck) {
				case "ephemeral_5m_input_tokens":
					if seenCC&(1<<0) != 0 {
						return aUsage{}, false
					}
					seenCC |= 1 << 0
					n, ok := parseJSONInt(cv)
					if !ok {
						return aUsage{}, false
					}
					cc.Ephemeral5m = n
				case "ephemeral_1h_input_tokens":
					if seenCC&(1<<1) != 0 {
						return aUsage{}, false
					}
					seenCC |= 1 << 1
					n, ok := parseJSONInt(cv)
					if !ok {
						return aUsage{}, false
					}
					cc.Ephemeral1h = n
				default:
					if anthropicCacheCreationKeyFoldMatch(ck) {
						return aUsage{}, false
					}
				}
			}
			out.CacheCreation = &cc
		case "server_tool_use":
			if seen&(1<<5) != 0 {
				return aUsage{}, false
			}
			seen |= 1 << 5
			stu, ok := parseServerToolUseFast(v)
			if !ok {
				return aUsage{}, false
			}
			out.ServerToolUse = stu
		default:
			if anthropicUsageKeyFoldMatch(k) {
				return aUsage{}, false
			}
		}
	}
	return out, true
}

func parseAnthropicMessageFast(raw []byte) (id, model rawStr, usage aUsage, hasUsage, ok bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return rawStr{}, rawStr{}, aUsage{}, false, false
	}
	var mBuf [12]wire.TopLevelField
	mn, mOver, mok := wire.ScanTopLevelFields(raw, mBuf[:])
	if !mok || mOver {
		return rawStr{}, rawStr{}, aUsage{}, false, false
	}
	var seen uint8
	for i := range mn {
		f := &mBuf[i]
		if f.HasEscape || f.HasNonASCII {
			return rawStr{}, rawStr{}, aUsage{}, false, false
		}
		k := raw[f.KeyStart+1 : f.KeyEnd-1]
		v := raw[f.ValStart:f.ValEnd]
		switch string(k) {
		case "id":
			if seen&(1<<0) != 0 {
				return rawStr{}, rawStr{}, aUsage{}, false, false
			}
			seen |= 1 << 0
			s, sok := decodeRawStr(v)
			if !sok {
				return rawStr{}, rawStr{}, aUsage{}, false, false
			}
			id = s
		case "model":
			if seen&(1<<1) != 0 {
				return rawStr{}, rawStr{}, aUsage{}, false, false
			}
			seen |= 1 << 1
			s, sok := decodeRawStr(v)
			if !sok {
				return rawStr{}, rawStr{}, aUsage{}, false, false
			}
			model = s
		case "usage":
			if seen&(1<<2) != 0 {
				return rawStr{}, rawStr{}, aUsage{}, false, false
			}
			seen |= 1 << 2
			if bytes.Equal(v, nullLiteral) {
				continue
			}
			parsed, uok := parseAnthropicUsageFast(v)
			if !uok {
				return rawStr{}, rawStr{}, aUsage{}, false, false
			}
			usage = parsed
			hasUsage = true
		default:
			switch len(k) {
			case 2:
				if wire.EqualFoldASCIIBytes(k, "id") {
					return rawStr{}, rawStr{}, aUsage{}, false, false
				}
			case 5:
				if wire.EqualFoldASCIIBytes(k, "model") || wire.EqualFoldASCIIBytes(k, "usage") {
					return rawStr{}, rawStr{}, aUsage{}, false, false
				}
			}
		}
	}
	return id, model, usage, hasUsage, true
}

func tryFastAnthropicDelta(b []byte) bool {
	if len(b) < len(sniffAnthDeltaPfx)+len(sniffAnthTextDeltaMid)+4 ||
		b[len(b)-1] != '}' || b[len(b)-2] != '}' ||
		!bytes.HasPrefix(b, sniffAnthDeltaPfx) {
		return false
	}
	pos := len(sniffAnthDeltaPfx)
	if pos >= len(b) || b[pos] < '0' || b[pos] > '9' {
		return false
	}
	if b[pos] == '0' {
		pos++
	} else {
		for pos < len(b) && b[pos] >= '0' && b[pos] <= '9' {
			pos++
		}
		if pos-len(sniffAnthDeltaPfx) > 18 {
			return false
		}
	}
	rest := b[pos:]
	var valStart int
	switch {
	case bytes.HasPrefix(rest, sniffAnthTextDeltaMid):
		valStart = pos + len(sniffAnthTextDeltaMid)
	case bytes.HasPrefix(rest, sniffAnthThinkDeltaMid):
		valStart = pos + len(sniffAnthThinkDeltaMid)
	case bytes.HasPrefix(rest, sniffAnthToolDeltaMid):
		valStart = pos + len(sniffAnthToolDeltaMid)
	default:
		return false
	}
	valEnd := len(b) - 2
	if valEnd-valStart < 2 || b[valStart] != '"' || b[valEnd-1] != '"' {
		return false
	}
	inner := b[valStart+1 : valEnd-1]
	simple := true
	for _, c := range inner {
		if c < 0x20 || c == '"' || c == '\\' {
			simple = false
			break
		}
	}
	if simple {
		return true
	}
	end, _, _, valid := wire.ScanJSONStringMeta(b, valStart)
	return valid && end == valEnd
}

func tryFastResponsesDelta(b []byte) bool {
	if len(b) < len(sniffRespTypePfx)+4 || !bytes.HasPrefix(b, sniffRespTypePfx) || b[len(b)-1] != '}' {
		return false
	}
	n := len(b)
	pos := 1
	seenType := false
	seenDelta := false
	for {
		keyStart := pos
		keyEnd, hasEsc, hasNonASCII, valid := wire.ScanJSONStringMeta(b, pos)
		if !valid || hasEsc || hasNonASCII {
			return false
		}
		pos = wire.SkipJSONSpace(b, keyEnd)
		if pos >= n || b[pos] != ':' {
			return false
		}
		valStart := wire.SkipJSONSpace(b, pos+1)
		if valStart >= n {
			return false
		}
		k := b[keyStart+1 : keyEnd-1]
		var valEnd int
		switch string(k) {
		case "type":
			if seenType {
				return false
			}
			seenType = true
			var vEsc bool
			valEnd, vEsc, _, valid = wire.ScanJSONStringMeta(b, valStart)
			if !valid || vEsc {
				return false
			}
			if lastEventBytes(b[valStart+1 : valEnd-1]) {
				return false
			}
		case "delta":
			if seenDelta || b[valStart] != '"' {
				return false
			}
			seenDelta = true
			valEnd, _, _, valid = wire.ScanJSONStringMeta(b, valStart)
			if !valid {
				return false
			}
		default:
			if nonGeminiTopKeyFoldMatch(wire.Responses, k) {
				return false
			}
			valEnd, valid = wire.SkipJSONValue(b, valStart)
			if !valid {
				return false
			}
		}
		pos = wire.SkipJSONSpace(b, valEnd)
		if pos >= n {
			return false
		}
		if b[pos] == ',' {
			pos = wire.SkipJSONSpace(b, pos+1)
			if pos >= n {
				return false
			}
			continue
		}
		return b[pos] == '}' && pos+1 == n && seenType
	}
}

func parseJSONInt(raw []byte) (int, bool) {
	if len(raw) == 0 || bytes.Equal(raw, nullLiteral) {
		return 0, true
	}
	neg := false
	i := 0
	if raw[0] == '-' {
		neg = true
		i = 1
		if len(raw) == 1 {
			return 0, false
		}
	}
	const maxUint = ^uint64(0) >> 1
	var v uint64
	for ; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if v > (maxUint-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	if neg {
		return -int(v), true
	}
	return int(v), true
}

func geminiKeyFoldMatch(k []byte) bool {
	switch len(k) {
	case 4:
		return wire.EqualFoldASCIIBytes(k, "type")
	case 5:
		return wire.EqualFoldASCIIBytes(k, "error") || wire.EqualFoldASCIIBytes(k, "delta")
	case 7:
		return wire.EqualFoldASCIIBytes(k, "choices")
	case 8:
		return wire.EqualFoldASCIIBytes(k, "response")
	case 10:
		return wire.EqualFoldASCIIBytes(k, "responseid") || wire.EqualFoldASCIIBytes(k, "candidates")
	case 11:
		return wire.EqualFoldASCIIBytes(k, "stop_reason")
	case 12:
		return wire.EqualFoldASCIIBytes(k, "modelversion")
	case 13:
		return wire.EqualFoldASCIIBytes(k, "usagemetadata")
	default:
		return false
	}
}

func parseGeminiUsageFast(raw []byte) (gUsage, bool) {
	var uBuf [8]wire.TopLevelField
	un, uOver, uok := wire.ScanTopLevelFields(raw, uBuf[:])
	if !uok || uOver {
		return gUsage{}, false
	}
	var out gUsage
	var seen uint8
	for i := range un {
		f := &uBuf[i]
		if f.HasEscape || f.HasNonASCII {
			return gUsage{}, false
		}
		k := raw[f.KeyStart+1 : f.KeyEnd-1]
		v := raw[f.ValStart:f.ValEnd]
		switch string(k) {
		case "promptTokenCount":
			if seen&(1<<0) != 0 {
				return gUsage{}, false
			}
			seen |= 1 << 0
			n, ok := parseJSONInt(v)
			if !ok {
				return gUsage{}, false
			}
			out.PromptTokenCount = n
		case "candidatesTokenCount":
			if seen&(1<<1) != 0 {
				return gUsage{}, false
			}
			seen |= 1 << 1
			n, ok := parseJSONInt(v)
			if !ok {
				return gUsage{}, false
			}
			out.CandidatesTokenCount = n
		case "cachedContentTokenCount":
			if seen&(1<<2) != 0 {
				return gUsage{}, false
			}
			seen |= 1 << 2
			n, ok := parseJSONInt(v)
			if !ok {
				return gUsage{}, false
			}
			out.CachedContentTokenCount = n
		case "thoughtsTokenCount":
			if seen&(1<<3) != 0 {
				return gUsage{}, false
			}
			seen |= 1 << 3
			n, ok := parseJSONInt(v)
			if !ok {
				return gUsage{}, false
			}
			out.ThoughtsTokenCount = n
		case "totalTokenCount":
			if seen&(1<<4) != 0 {
				return gUsage{}, false
			}
			seen |= 1 << 4
			n, ok := parseJSONInt(v)
			if !ok {
				return gUsage{}, false
			}
			out.TotalTokenCount = n
		default:
			switch len(k) {
			case 15:
				if wire.EqualFoldASCIIBytes(k, "totaltokencount") {
					return gUsage{}, false
				}
			case 16:
				if wire.EqualFoldASCIIBytes(k, "prompttokencount") {
					return gUsage{}, false
				}
			case 18:
				if wire.EqualFoldASCIIBytes(k, "thoughtstokencount") {
					return gUsage{}, false
				}
			case 20:
				if wire.EqualFoldASCIIBytes(k, "candidatestokencount") {
					return gUsage{}, false
				}
			case 23:
				if wire.EqualFoldASCIIBytes(k, "cachedcontenttokencount") {
					return gUsage{}, false
				}
			}
		}
	}
	return out, true
}

func parseGeminiUsageSlow(raw []byte) (gUsage, bool) {
	var gu gUsage
	if json.Unmarshal(raw, &gu) != nil {
		return gUsage{}, false
	}
	return gu, true
}

func parseResponsesUsageSlow(raw []byte) (rUsage, bool) {
	var ru rUsage
	if json.Unmarshal(raw, &ru) != nil {
		return rUsage{}, false
	}
	return ru, true
}

func parseChatUsageSlow(raw []byte) (ChatUsage, bool) {
	var cu ChatUsage
	if json.Unmarshal(raw, &cu) != nil {
		return ChatUsage{}, false
	}
	return cu, true
}

func parseAnthropicUsageSlow(raw []byte) (aUsage, bool) {
	var au aUsage
	if json.Unmarshal(raw, &au) != nil {
		return aUsage{}, false
	}
	return au, true
}

func parseAnthropicMessageSlow(raw []byte) (id, model rawStr, usage aUsage, hasUsage, ok bool) {
	var msg struct {
		ID    string  `json:"id"`
		Model string  `json:"model"`
		Usage *aUsage `json:"usage"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return rawStr{}, rawStr{}, aUsage{}, false, false
	}
	if msg.Usage != nil {
		usage = *msg.Usage
		hasUsage = true
	}
	return rawStr{escaped: msg.ID, isEscaped: true}, rawStr{escaped: msg.Model, isEscaped: true}, usage, hasUsage, true
}

func (s *Sniffer) parseGeminiJSON(b []byte) bool {
	var fieldBuf [16]wire.TopLevelField
	fn, overflow, ok := wire.ScanTopLevelFields(b, fieldBuf[:])
	if !ok {
		return false
	}
	fields := fieldBuf[:fn]
	if overflow {
		obj, ok := wire.ParseTopLevelObject(b)
		if !ok {
			return false
		}
		fields = obj.Fields
	}

	var (
		rawType, rawError, rawResponse                      []byte
		rawRespID, rawModelVer, rawUsageMeta, rawCandidates []byte
		rawTopCandidates                                    []byte
		seenTop                                             uint16
	)
	for i := range fields {
		f := &fields[i]
		if f.HasEscape || f.HasNonASCII {
			s.parseSlowJSON(b)
			return true
		}
		k := b[f.KeyStart+1 : f.KeyEnd-1]
		val := b[f.ValStart:f.ValEnd]
		switch string(k) {
		case "type":
			if seenTop&(1<<0) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 0
			rawType = val
		case "error":
			if seenTop&(1<<1) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 1
			rawError = val
		case "response":
			if seenTop&(1<<2) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 2
			rawResponse = val
		case "responseId":
			if seenTop&(1<<3) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 3
			rawRespID = val
		case "modelVersion":
			if seenTop&(1<<4) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 4
			rawModelVer = val
		case "usageMetadata":
			if seenTop&(1<<5) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 5
			rawUsageMeta = val
		case "candidates":
			if seenTop&(1<<6) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 6
			rawCandidates = val
			rawTopCandidates = val
		case "stop_reason", "delta", "choices":
			if len(val) > 0 && !bytes.Equal(val, nullLiteral) {
				s.parseSlowJSON(b)
				return true
			}
		default:
			if geminiKeyFoldMatch(k) {
				s.parseSlowJSON(b)
				return true
			}
		}
	}

	evType, typeOK := decodeRawStr(rawType)
	if !typeOK {
		s.parseSlowJSON(b)
		return true
	}
	hasErr := len(rawError) > 0 && !bytes.Equal(rawError, nullLiteral)
	if hasErr {
		if s.sse {
			applySSETypeAndError(s, evType, true)
		}
		s.failed = true
		s.ended |= sniffEndedSeen
		return true
	}

	if len(rawResponse) > 0 && !bytes.Equal(rawResponse, nullLiteral) {
		if len(rawTopCandidates) > 0 && !bytes.Equal(rawTopCandidates, nullLiteral) {
			s.parseSlowJSON(b)
			return true
		}
		if rawResponse[0] != '{' {
			s.parseSlowJSON(b)
			return true
		}
		var rBuf [16]wire.TopLevelField
		rn, rOver, rok := wire.ScanTopLevelFields(rawResponse, rBuf[:])
		if !rok {
			s.parseSlowJSON(b)
			return true
		}
		rFields := rBuf[:rn]
		if rOver {
			rObj, ok := wire.ParseTopLevelObject(rawResponse)
			if !ok {
				s.parseSlowJSON(b)
				return true
			}
			rFields = rObj.Fields
		}
		rawRespID, rawModelVer, rawUsageMeta, rawCandidates = nil, nil, nil, nil
		var seenResp uint8
		for i := range rFields {
			rf := &rFields[i]
			if rf.HasEscape || rf.HasNonASCII {
				s.parseSlowJSON(b)
				return true
			}
			rk := rawResponse[rf.KeyStart+1 : rf.KeyEnd-1]
			rv := rawResponse[rf.ValStart:rf.ValEnd]
			switch string(rk) {
			case "responseId":
				if seenResp&(1<<0) != 0 {
					s.parseSlowJSON(b)
					return true
				}
				seenResp |= 1 << 0
				rawRespID = rv
			case "modelVersion":
				if seenResp&(1<<1) != 0 {
					s.parseSlowJSON(b)
					return true
				}
				seenResp |= 1 << 1
				rawModelVer = rv
			case "usageMetadata":
				if seenResp&(1<<2) != 0 {
					s.parseSlowJSON(b)
					return true
				}
				seenResp |= 1 << 2
				rawUsageMeta = rv
			case "candidates":
				if seenResp&(1<<3) != 0 {
					s.parseSlowJSON(b)
					return true
				}
				seenResp |= 1 << 3
				rawCandidates = rv
			default:
				if geminiKeyFoldMatch(rk) {
					s.parseSlowJSON(b)
					return true
				}
			}
		}
	}

	respID, idOK := decodeRawStr(rawRespID)
	modelVer, modelOK := decodeRawStr(rawModelVer)
	if !idOK || !modelOK {
		s.parseSlowJSON(b)
		return true
	}

	wantContent := s.sse && s.firstContent.IsZero()
	var (
		sawContent       bool
		lastFinishReason rawStr
		needSlow         bool
	)
	if len(rawCandidates) > 0 && !bytes.Equal(rawCandidates, nullLiteral) {
		if rawCandidates[0] != '[' {
			s.parseSlowJSON(b)
			return true
		}
		candOK := wire.VisitArraySpans(rawCandidates, func(start, end int) bool {
			cand := rawCandidates[start:end]
			if len(cand) == 0 || bytes.Equal(cand, nullLiteral) {
				return true
			}
			if cand[0] != '{' {
				needSlow = true
				return false
			}
			var rawFinish, rawContent []byte
			var seenCand uint8
			var cBuf [12]wire.TopLevelField
			cn, cOver, cok := wire.ScanTopLevelFields(cand, cBuf[:])
			if !cok {
				needSlow = true
				return false
			}
			handleCandField := func(cf wire.TopLevelField) bool {
				if cf.HasEscape || cf.HasNonASCII {
					needSlow = true
					return false
				}
				ck := cand[cf.KeyStart+1 : cf.KeyEnd-1]
				cv := cand[cf.ValStart:cf.ValEnd]
				switch string(ck) {
				case "finishReason":
					if seenCand&(1<<0) != 0 {
						needSlow = true
						return false
					}
					seenCand |= 1 << 0
					rawFinish = cv
				case "content":
					if seenCand&(1<<1) != 0 {
						needSlow = true
						return false
					}
					seenCand |= 1 << 1
					rawContent = cv
				default:
					if (len(ck) == 12 && wire.EqualFoldASCIIBytes(ck, "finishreason")) ||
						(len(ck) == 7 && wire.EqualFoldASCIIBytes(ck, "content")) {
						needSlow = true
						return false
					}
				}
				return true
			}
			if !cOver {
				for i := range cn {
					if !handleCandField(cBuf[i]) {
						return false
					}
				}
			} else if !wire.VisitObjectFields(cand, handleCandField) || needSlow {
				needSlow = true
				return false
			}
			if len(rawFinish) > 0 && !bytes.Equal(rawFinish, nullLiteral) {
				fr, ok := decodeRawStr(rawFinish)
				if !ok {
					needSlow = true
					return false
				}
				if !fr.empty() {
					lastFinishReason = fr
				}
			}
			if len(rawContent) > 0 && !bytes.Equal(rawContent, nullLiteral) {
				if rawContent[0] != '{' {
					needSlow = true
					return false
				}
				var rawParts []byte
				var seenParts bool
				if !wire.VisitObjectFields(rawContent, func(pf wire.TopLevelField) bool {
					if pf.HasEscape || pf.HasNonASCII {
						needSlow = true
						return false
					}
					pk := rawContent[pf.KeyStart+1 : pf.KeyEnd-1]
					if string(pk) == "parts" {
						if seenParts {
							needSlow = true
							return false
						}
						seenParts = true
						rawParts = rawContent[pf.ValStart:pf.ValEnd]
					} else if len(pk) == 5 && wire.EqualFoldASCIIBytes(pk, "parts") {
						needSlow = true
						return false
					}
					return true
				}) || needSlow {
					needSlow = true
					return false
				}
				if len(rawParts) > 0 && !bytes.Equal(rawParts, nullLiteral) {
					if rawParts[0] != '[' {
						needSlow = true
						return false
					}
					if !wire.VisitArraySpans(rawParts, func(ps, pe int) bool {
						pt := rawParts[ps:pe]
						if len(pt) == 0 || bytes.Equal(pt, nullLiteral) {
							return true
						}
						if pt[0] != '{' {
							needSlow = true
							return false
						}
						var rawText, rawFnCall []byte
						var seenPart uint8
						if !wire.VisitObjectFields(pt, func(tf wire.TopLevelField) bool {
							if tf.HasEscape || tf.HasNonASCII {
								needSlow = true
								return false
							}
							tk := pt[tf.KeyStart+1 : tf.KeyEnd-1]
							tv := pt[tf.ValStart:tf.ValEnd]
							switch string(tk) {
							case "text":
								if seenPart&(1<<0) != 0 {
									needSlow = true
									return false
								}
								seenPart |= 1 << 0
								rawText = tv
							case "functionCall":
								if seenPart&(1<<1) != 0 {
									needSlow = true
									return false
								}
								seenPart |= 1 << 1
								rawFnCall = tv
							default:
								if (len(tk) == 4 && wire.EqualFoldASCIIBytes(tk, "text")) ||
									(len(tk) == 12 && wire.EqualFoldASCIIBytes(tk, "functioncall")) {
									needSlow = true
									return false
								}
							}
							return true
						}) || needSlow {
							needSlow = true
							return false
						}
						if len(rawText) > 0 && !bytes.Equal(rawText, nullLiteral) {
							tv, ok := decodeRawStr(rawText)
							if !ok {
								needSlow = true
								return false
							}
							if wantContent && !sawContent && !tv.empty() {
								sawContent = true
							}
						}
						if wantContent && !sawContent && len(rawFnCall) > 0 && !bytes.Equal(rawFnCall, nullLiteral) {
							sawContent = true
						}
						return true
					}) || needSlow {
						needSlow = true
						return false
					}
				}
			}
			return true
		})
		if needSlow || !candOK {
			s.parseSlowJSON(b)
			return true
		}
	}

	var (
		gu       gUsage
		hasUsage bool
	)
	if len(rawUsageMeta) > 0 && !bytes.Equal(rawUsageMeta, nullLiteral) {
		if rawUsageMeta[0] != '{' {
			s.parseSlowJSON(b)
			return true
		}
		if parsed, ok := parseGeminiUsageFast(rawUsageMeta); ok {
			gu = parsed
			hasUsage = true
		} else if parsed, ok := parseGeminiUsageSlow(rawUsageMeta); ok {
			gu = parsed
			hasUsage = true
		} else {
			s.parseSlowJSON(b)
			return true
		}
	}

	if s.sse {
		applySSETypeAndError(s, evType, false)
	}
	modelVer.assignTo(&s.served)
	respID.assignTo(&s.u.ResponseID)
	if wantContent && sawContent {
		s.firstContent = time.Now()
	}
	if !lastFinishReason.empty() {
		lastFinishReason.assignTo(&s.u.Stop)
		if s.sse {
			s.ended |= sniffEndedSeen | sniffEndedTerminalValid
			s.final = true
		}
	}
	if hasUsage {
		if s.sse {
			u, hasInput := gu.streamed(&s.prompt)
			s.u.addStreamed(u, hasInput)
		} else {
			s.u.add(gu.usage())
		}
		s.metered = true
	}
	return true
}

func applySSETypeAndError(s *Sniffer, evType rawStr, hasErr bool) {
	evLast := false
	evFail := false
	if !evType.empty() {
		if evType.isEscaped {
			evLast = lastEvent(evType.escaped)
			evFail = evType.escaped == "error" || evType.escaped == "response.failed"
		} else {
			evLast = lastEventBytes(evType.plain)
			evFail = string(evType.plain) == "error" || string(evType.plain) == "response.failed"
		}
	}
	switch {
	case evLast:
		s.ended |= sniffEndedSeen
		s.final = s.final || !evFail
		if !evFail {
			s.ended |= sniffEndedTerminalValid
		}
	case evType.empty():
		if hasErr {
			s.ended |= sniffEndedSeen
		} else if s.closing {
			s.ended |= sniffEndedTerminalValid
		}
	}
	if evFail || (evType.empty() && hasErr) {
		s.failed = true
	}
}

func parseResponsesUsageFast(raw []byte) (rUsage, bool) {
	var uBuf [8]wire.TopLevelField
	un, uOver, uok := wire.ScanTopLevelFields(raw, uBuf[:])
	if !uok || uOver {
		return rUsage{}, false
	}
	var out rUsage
	var seen uint8
	for i := range un {
		f := &uBuf[i]
		if f.HasEscape || f.HasNonASCII {
			return rUsage{}, false
		}
		k := raw[f.KeyStart+1 : f.KeyEnd-1]
		v := raw[f.ValStart:f.ValEnd]
		switch string(k) {
		case "input_tokens":
			if seen&(1<<0) != 0 {
				return rUsage{}, false
			}
			seen |= 1 << 0
			n, ok := parseJSONInt(v)
			if !ok {
				return rUsage{}, false
			}
			out.InputTokens = n
		case "output_tokens":
			if seen&(1<<1) != 0 {
				return rUsage{}, false
			}
			seen |= 1 << 1
			n, ok := parseJSONInt(v)
			if !ok {
				return rUsage{}, false
			}
			out.OutputTokens = n
		case "total_tokens":
			if seen&(1<<2) != 0 {
				return rUsage{}, false
			}
			seen |= 1 << 2
			n, ok := parseJSONInt(v)
			if !ok {
				return rUsage{}, false
			}
			out.TotalTokens = n
		case "input_tokens_details":
			if seen&(1<<3) != 0 {
				return rUsage{}, false
			}
			seen |= 1 << 3
			if bytes.Equal(v, nullLiteral) {
				continue
			}
			if len(v) == 0 || v[0] != '{' {
				return rUsage{}, false
			}
			var dBuf [6]wire.TopLevelField
			dn, dOver, dok := wire.ScanTopLevelFields(v, dBuf[:])
			if !dok || dOver {
				return rUsage{}, false
			}
			var seenDet uint8
			for j := range dn {
				df := &dBuf[j]
				if df.HasEscape || df.HasNonASCII {
					return rUsage{}, false
				}
				dk := v[df.KeyStart+1 : df.KeyEnd-1]
				dv := v[df.ValStart:df.ValEnd]
				switch string(dk) {
				case "cached_tokens":
					if seenDet&(1<<0) != 0 {
						return rUsage{}, false
					}
					seenDet |= 1 << 0
					n, ok := parseJSONInt(dv)
					if !ok {
						return rUsage{}, false
					}
					out.InputTokensDetails.CachedTokens = n
				case "cache_write_tokens":
					if seenDet&(1<<1) != 0 {
						return rUsage{}, false
					}
					seenDet |= 1 << 1
					n, ok := parseJSONInt(dv)
					if !ok {
						return rUsage{}, false
					}
					out.InputTokensDetails.CacheWriteTokens = n
				default:
					if tokenDetailsInputFoldMatch(dk) {
						return rUsage{}, false
					}
				}
			}
		case "output_tokens_details":
			if seen&(1<<4) != 0 {
				return rUsage{}, false
			}
			seen |= 1 << 4
			if bytes.Equal(v, nullLiteral) {
				continue
			}
			if len(v) == 0 || v[0] != '{' {
				return rUsage{}, false
			}
			var dBuf [6]wire.TopLevelField
			dn, dOver, dok := wire.ScanTopLevelFields(v, dBuf[:])
			if !dok || dOver {
				return rUsage{}, false
			}
			var seenOutDet bool
			for j := range dn {
				df := &dBuf[j]
				if df.HasEscape || df.HasNonASCII {
					return rUsage{}, false
				}
				dk := v[df.KeyStart+1 : df.KeyEnd-1]
				dv := v[df.ValStart:df.ValEnd]
				switch string(dk) {
				case "reasoning_tokens":
					if seenOutDet {
						return rUsage{}, false
					}
					seenOutDet = true
					n, ok := parseJSONInt(dv)
					if !ok {
						return rUsage{}, false
					}
					out.OutputTokensDetails.ReasoningTokens = n
				default:
					if tokenDetailsOutputFoldMatch(dk) {
						return rUsage{}, false
					}
				}
			}
		case "server_tool_use":
			if seen&(1<<5) != 0 {
				return rUsage{}, false
			}
			seen |= 1 << 5
			stu, ok := parseServerToolUseFast(v)
			if !ok {
				return rUsage{}, false
			}
			out.ServerToolUse = stu
		default:
			if responsesUsageKeyFoldMatch(k) {
				return rUsage{}, false
			}
		}
	}
	return out, true
}

func parseResponsesIncompleteReasonFast(raw []byte) (reason rawStr, fallback, badType bool) {
	if len(raw) == 0 || bytes.Equal(raw, nullLiteral) {
		return rawStr{}, false, false
	}
	if raw[0] != '{' {
		return rawStr{}, false, true
	}
	var rawReason []byte
	var seenReason bool
	ok := wire.VisitObjectFields(raw, func(f wire.TopLevelField) bool {
		if f.HasEscape || f.HasNonASCII {
			fallback = true
			return false
		}
		k := raw[f.KeyStart+1 : f.KeyEnd-1]
		if string(k) == "reason" {
			if seenReason {
				fallback = true
				return false
			}
			seenReason = true
			rawReason = raw[f.ValStart:f.ValEnd]
		} else if len(k) == 6 && wire.EqualFoldASCIIBytes(k, "reason") {
			fallback = true
			return false
		}
		return true
	})
	if fallback {
		return rawStr{}, true, false
	}
	if !ok {
		return rawStr{}, false, true
	}
	r, rok := decodeRawStr(rawReason)
	if !rok {
		return rawStr{}, false, true
	}
	return r, false, false
}

func parseResponsesOutputFast(raw []byte) (hasFuncCall, fallback, badType bool) {
	if len(raw) == 0 || bytes.Equal(raw, nullLiteral) {
		return false, false, false
	}
	if raw[0] != '[' {
		return false, false, true
	}
	ok := wire.VisitArraySpans(raw, func(start, end int) bool {
		elem := raw[start:end]
		if len(elem) == 0 || bytes.Equal(elem, nullLiteral) {
			return true
		}
		if elem[0] != '{' {
			badType = true
			return false
		}
		var rawItemType []byte
		var seenType bool
		eok := wire.VisitObjectFields(elem, func(f wire.TopLevelField) bool {
			if f.HasEscape || f.HasNonASCII {
				fallback = true
				return false
			}
			k := elem[f.KeyStart+1 : f.KeyEnd-1]
			if string(k) == "type" {
				if seenType {
					fallback = true
					return false
				}
				seenType = true
				rawItemType = elem[f.ValStart:f.ValEnd]
			} else if len(k) == 4 && wire.EqualFoldASCIIBytes(k, "type") {
				fallback = true
				return false
			}
			return true
		})
		if fallback {
			return false
		}
		if !eok {
			badType = true
			return false
		}
		if len(rawItemType) > 0 && !bytes.Equal(rawItemType, nullLiteral) {
			it, itOK := decodeRawStr(rawItemType)
			if !itOK {
				badType = true
				return false
			}
			if it.equals("function_call") {
				hasFuncCall = true
			}
		}
		return true
	})
	if fallback {
		return false, true, false
	}
	if badType || !ok {
		return false, false, true
	}
	return hasFuncCall, false, false
}

func responsesStopReasonFast(status rawStr, rawIncomplete, rawOutput []byte) (stop string, fallback, badType bool) {
	reason, fbInc, btInc := parseResponsesIncompleteReasonFast(rawIncomplete)
	if fbInc || btInc {
		return "", fbInc, btInc
	}
	hasFuncCall, fbOut, btOut := parseResponsesOutputFast(rawOutput)
	if fbOut || btOut {
		return "", fbOut, btOut
	}
	if status.equals("completed") {
		if hasFuncCall {
			return "tool_calls", false, false
		}
		return "end_turn", false, false
	}
	if status.equals("incomplete") {
		switch {
		case reason.equals("max_output_tokens"):
			return "max_output_tokens", false, false
		case reason.equals("content_filter"), reason.equals("content-filter"):
			return "content_filter", false, false
		}
	}
	return "", false, false
}

func parseResponsesObjectFast(raw []byte) (id, model rawStr, stop string, usage rUsage, hasUsage, fallback, badType bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return rawStr{}, rawStr{}, "", rUsage{}, false, false, true
	}
	var rawID, rawModel, rawStatus, rawIncomplete, rawOutput, rawUsage []byte
	var seen uint8
	ok := wire.VisitObjectFields(raw, func(f wire.TopLevelField) bool {
		if f.HasEscape || f.HasNonASCII {
			fallback = true
			return false
		}
		k := raw[f.KeyStart+1 : f.KeyEnd-1]
		v := raw[f.ValStart:f.ValEnd]
		switch string(k) {
		case "id":
			if seen&(1<<0) != 0 {
				fallback = true
				return false
			}
			seen |= 1 << 0
			rawID = v
		case "model":
			if seen&(1<<1) != 0 {
				fallback = true
				return false
			}
			seen |= 1 << 1
			rawModel = v
		case "status":
			if seen&(1<<2) != 0 {
				fallback = true
				return false
			}
			seen |= 1 << 2
			rawStatus = v
		case "incomplete_details":
			if seen&(1<<3) != 0 {
				fallback = true
				return false
			}
			seen |= 1 << 3
			rawIncomplete = v
		case "output":
			if seen&(1<<4) != 0 {
				fallback = true
				return false
			}
			seen |= 1 << 4
			rawOutput = v
		case "usage":
			if seen&(1<<5) != 0 {
				fallback = true
				return false
			}
			seen |= 1 << 5
			rawUsage = v
		default:
			switch len(k) {
			case 2:
				if wire.EqualFoldASCIIBytes(k, "id") {
					fallback = true
					return false
				}
			case 5:
				if wire.EqualFoldASCIIBytes(k, "model") || wire.EqualFoldASCIIBytes(k, "usage") {
					fallback = true
					return false
				}
			case 6:
				if wire.EqualFoldASCIIBytes(k, "status") || wire.EqualFoldASCIIBytes(k, "output") {
					fallback = true
					return false
				}
			case 18:
				if wire.EqualFoldASCIIBytes(k, "incomplete_details") {
					fallback = true
					return false
				}
			}
		}
		return true
	})
	if fallback {
		return rawStr{}, rawStr{}, "", rUsage{}, false, true, false
	}
	if !ok {
		return rawStr{}, rawStr{}, "", rUsage{}, false, false, true
	}
	idVal, idOK := decodeRawStr(rawID)
	modelVal, modelOK := decodeRawStr(rawModel)
	statusVal, statusOK := decodeRawStr(rawStatus)
	if !idOK || !modelOK || !statusOK {
		return rawStr{}, rawStr{}, "", rUsage{}, false, false, true
	}
	stopStr, fb, bt := responsesStopReasonFast(statusVal, rawIncomplete, rawOutput)
	if fb || bt {
		return rawStr{}, rawStr{}, "", rUsage{}, false, fb, bt
	}
	if len(rawUsage) > 0 && !bytes.Equal(rawUsage, nullLiteral) {
		if rawUsage[0] != '{' {
			return rawStr{}, rawStr{}, "", rUsage{}, false, false, true
		}
		if parsed, uok := parseResponsesUsageFast(rawUsage); uok {
			usage = parsed
			hasUsage = true
		} else if parsed, uok := parseResponsesUsageSlow(rawUsage); uok {
			usage = parsed
			hasUsage = true
		} else {
			return rawStr{}, rawStr{}, "", rUsage{}, false, false, true
		}
	}
	return idVal, modelVal, stopStr, usage, hasUsage, false, false
}

func (s *Sniffer) parseJSON(b []byte) bool {
	if s.proto == wire.Gemini {
		return s.parseGeminiJSON(b)
	}
	if s.sse && !s.firstContent.IsZero() && !s.closing {
		switch s.proto {
		case wire.Anthropic:
			if tryFastAnthropicDelta(b) {
				return true
			}
		case wire.Responses:
			if tryFastResponsesDelta(b) {
				return true
			}
		}
	}
	var fieldBuf [16]wire.TopLevelField
	fn, overflow, ok := wire.ScanTopLevelFields(b, fieldBuf[:])
	if !ok {
		return false
	}
	fields := fieldBuf[:fn]
	if overflow {
		obj, ok := wire.ParseTopLevelObject(b)
		if !ok {
			return false
		}
		fields = obj.Fields
	}

	var (
		rawType, rawError, rawID, rawModel, rawStopReason []byte
		rawDelta, rawChoices, rawUsage                    []byte
		rawContentBlock, rawMessage, rawResponse          []byte
		rawStatus, rawIncompleteDetails, rawOutput        []byte
		seenTop                                           uint16
	)
	for i := range fields {
		f := &fields[i]
		if f.HasEscape || f.HasNonASCII {
			s.parseSlowJSON(b)
			return true
		}
		k := b[f.KeyStart+1 : f.KeyEnd-1]
		val := b[f.ValStart:f.ValEnd]
		switch string(k) {
		case "type":
			if seenTop&(1<<0) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 0
			rawType = val
		case "error":
			if seenTop&(1<<1) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 1
			rawError = val
		case "id":
			if seenTop&(1<<2) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 2
			rawID = val
		case "model":
			if seenTop&(1<<3) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 3
			rawModel = val
		case "stop_reason":
			if seenTop&(1<<4) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 4
			rawStopReason = val
		case "delta":
			if seenTop&(1<<5) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 5
			rawDelta = val
		case "choices":
			if seenTop&(1<<6) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 6
			rawChoices = val
		case "usage":
			if seenTop&(1<<7) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 7
			rawUsage = val
		case "content_block":
			if seenTop&(1<<8) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 8
			rawContentBlock = val
		case "message":
			if seenTop&(1<<9) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 9
			rawMessage = val
		case "response":
			if seenTop&(1<<10) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 10
			rawResponse = val
		case "status":
			if seenTop&(1<<11) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 11
			rawStatus = val
		case "incomplete_details":
			if seenTop&(1<<12) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 12
			rawIncompleteDetails = val
		case "output":
			if seenTop&(1<<13) != 0 {
				s.parseSlowJSON(b)
				return true
			}
			seenTop |= 1 << 13
			rawOutput = val
		default:
			if nonGeminiTopKeyFoldMatch(s.proto, k) {
				s.parseSlowJSON(b)
				return true
			}
		}
	}

	hasErr := len(rawError) > 0 && !bytes.Equal(rawError, nullLiteral)
	evType, typeOK := decodeRawStr(rawType)
	var evLast, evFail bool
	if s.sse && typeOK {
		if !evType.empty() {
			if evType.isEscaped {
				evLast = lastEvent(evType.escaped)
				evFail = evType.escaped == "error" || evType.escaped == "response.failed"
			} else {
				evLast = lastEventBytes(evType.plain)
				evFail = string(evType.plain) == "error" || string(evType.plain) == "response.failed"
			}
		}
		switch {
		case evLast:
			s.ended |= sniffEndedSeen
			s.final = s.final || !evFail
		case evType.empty():
			if hasErr {
				s.ended |= sniffEndedSeen
			}
		}
		if evFail || (evType.empty() && hasErr) {
			s.failed = true
		}
	}

	var (
		deltaStop       rawStr
		choicesStop     rawStr
		sawChatContent  bool
		sawAntDeltaText bool
		deltaType       rawStr
		stopBadType     bool
	)
	wantChatContent := s.proto == wire.Chat && s.sse && s.firstContent.IsZero()
	wantAntDeltaContent := s.proto == wire.Anthropic && s.sse && s.firstContent.IsZero() && evType.equals("content_block_delta")

	if len(rawDelta) > 0 && rawDelta[0] == '{' {
		if wantAntDeltaContent || hasUpstreamStopHint(b) {
			var dBuf [8]wire.TopLevelField
			dn, dOver, dok := wire.ScanTopLevelFields(rawDelta, dBuf[:])
			if dok && !dOver {
				for i := range dn {
					df := &dBuf[i]
					if df.HasEscape || df.HasNonASCII {
						stopBadType = true
						break
					}
					dk := rawDelta[df.KeyStart+1 : df.KeyEnd-1]
					dv := rawDelta[df.ValStart:df.ValEnd]
					switch string(dk) {
					case "stop_reason":
						sr, ok := decodeRawStr(dv)
						if !ok {
							stopBadType = true
						} else if !sr.empty() {
							deltaStop = sr
						}
					case "type":
						if wantAntDeltaContent {
							if dt, ok := decodeRawStr(dv); ok {
								deltaType = dt
							}
						}
					case "text", "thinking", "partial_json":
						if wantAntDeltaContent && !sawAntDeltaText {
							if sVal, ok := decodeRawStr(dv); ok && !sVal.empty() {
								sawAntDeltaText = true
							}
						}
					default:
						if deltaKeyFoldMatch(dk, wantAntDeltaContent) {
							stopBadType = true
						}
					}
					if stopBadType {
						break
					}
				}
			} else if dok && dOver {
				stopBadType = true
			}
		}
	} else if len(rawDelta) > 0 && !bytes.Equal(rawDelta, nullLiteral) && (bytes.Contains(b, hintStopReason) || bytes.Contains(b, hintFinishReason)) {
		stopBadType = true
	}

	if !stopBadType && len(rawChoices) > 0 && rawChoices[0] == '[' {
		var spanBuf [8]wire.Span
		sn, sOver, sok := wire.ScanArraySpans(rawChoices, spanBuf[:])
		if !sok || sOver {
			stopBadType = true
		} else {
			for si := range sn {
				elem := rawChoices[spanBuf[si].Start:spanBuf[si].End]
				if len(elem) == 0 || bytes.Equal(elem, nullLiteral) {
					continue
				}
				if elem[0] != '{' {
					stopBadType = true
					break
				}
				var cBuf [8]wire.TopLevelField
				cn, cOver, cok := wire.ScanTopLevelFields(elem, cBuf[:])
				if !cok || cOver {
					stopBadType = true
					break
				}
				for i := range cn {
					cf := &cBuf[i]
					if cf.HasEscape || cf.HasNonASCII {
						stopBadType = true
						break
					}
					ck := elem[cf.KeyStart+1 : cf.KeyEnd-1]
					cv := elem[cf.ValStart:cf.ValEnd]
					switch string(ck) {
					case "finish_reason":
						fr, ok := decodeRawStr(cv)
						if !ok {
							stopBadType = true
							break
						}
						if choicesStop.empty() && !fr.empty() {
							choicesStop = fr
						}
					case "delta":
						if wantChatContent && !sawChatContent && len(cv) > 0 && cv[0] == '{' {
							var cdBuf [8]wire.TopLevelField
							cdn, cdOver, cdok := wire.ScanTopLevelFields(cv, cdBuf[:])
							if cdok && !cdOver {
								for j := range cdn {
									cdf := &cdBuf[j]
									if cdf.HasEscape || cdf.HasNonASCII {
										stopBadType = true
										break
									}
									cdk := cv[cdf.KeyStart+1 : cdf.KeyEnd-1]
									cdv := cv[cdf.ValStart:cdf.ValEnd]
									switch string(cdk) {
									case "content", "reasoning", "reasoning_content":
										if sv, ok := decodeRawStr(cdv); ok && !sv.empty() {
											sawChatContent = true
										}
									case "tool_calls":
										if len(cdv) > 2 && cdv[0] == '[' && len(bytes.TrimSpace(cdv[1:len(cdv)-1])) > 0 {
											sawChatContent = true
										}
									default:
										if chatChoiceDeltaKeyFoldMatch(cdk) {
											stopBadType = true
										}
									}
									if stopBadType {
										break
									}
								}
							} else if cdok && cdOver {
								stopBadType = true
							}
						}
					default:
						if chatChoiceKeyFoldMatch(ck) {
							stopBadType = true
						}
					}
					if stopBadType {
						break
					}
				}
				if stopBadType {
					break
				}
			}
		}
	} else if len(rawChoices) > 0 && !bytes.Equal(rawChoices, nullLiteral) {
		stopBadType = true
	}

	if stopBadType {
		s.parseSlowJSON(b)
		return true
	}

	topStop, topStopOK := decodeRawStr(rawStopReason)
	if topStopOK {
		switch {
		case !deltaStop.empty():
			deltaStop.assignTo(&s.u.Stop)
		case !topStop.empty():
			topStop.assignTo(&s.u.Stop)
		case !choicesStop.empty():
			choicesStop.assignTo(&s.u.Stop)
		}
	}

	switch s.proto {
	case wire.Chat:
		idVal, idOK := decodeRawStr(rawID)
		modelVal, modelOK := decodeRawStr(rawModel)
		if !idOK || !modelOK {
			return true
		}
		var cu ChatUsage
		var hasCU bool
		if len(rawUsage) > 0 && !bytes.Equal(rawUsage, nullLiteral) {
			if fast, uok := parseChatUsageFast(rawUsage); uok {
				cu = fast
				hasCU = true
			} else if slow, uok := parseChatUsageSlow(rawUsage); uok {
				cu = slow
				hasCU = true
			} else {
				return true
			}
		}
		modelVal.assignTo(&s.served)
		if !hasErr {
			idVal.assignTo(&s.u.ResponseID)
		}
		if wantChatContent && sawChatContent {
			s.firstContent = time.Now()
		}
		if hasCU {
			if s.sse {
				v, hasInput := cu.Streamed(&s.prompt)
				s.u.addStreamed(v, hasInput)
			} else {
				s.u.add(cu.usage())
			}
			s.metered = true
		}
		s.final = s.final || (s.sse && s.u.Stop != "" && s.metered)

	case wire.Responses:
		if !typeOK {
			return true
		}
		idVal, idOK := decodeRawStr(rawID)
		modelVal, modelOK := decodeRawStr(rawModel)
		statusVal, statusOK := decodeRawStr(rawStatus)
		if !idOK || !modelOK || !statusOK {
			return true
		}
		topStopStr, fbTop, btTop := responsesStopReasonFast(statusVal, rawIncompleteDetails, rawOutput)
		if fbTop {
			s.parseSlowJSON(b)
			return true
		}
		if btTop {
			return true
		}
		var (
			respIDVal, respModelVal rawStr
			respStop                string
			respUsage               rUsage
			hasRespUsage            bool
		)
		if len(rawResponse) > 0 && !bytes.Equal(rawResponse, nullLiteral) {
			var fb, bt bool
			respIDVal, respModelVal, respStop, respUsage, hasRespUsage, fb, bt = parseResponsesObjectFast(rawResponse)
			if fb {
				s.parseSlowJSON(b)
				return true
			}
			if bt {
				return true
			}
		}
		if respStop == "" {
			respStop = topStopStr
		}
		var (
			ru       rUsage
			hasUsage bool
		)
		if len(rawUsage) > 0 && !bytes.Equal(rawUsage, nullLiteral) {
			if rawUsage[0] == '{' {
				if parsed, uok := parseResponsesUsageFast(rawUsage); uok {
					ru = parsed
					hasUsage = true
				} else if parsed, uok := parseResponsesUsageSlow(rawUsage); uok {
					ru = parsed
					hasUsage = true
				} else {
					return true
				}
			} else {
				return true
			}
		}
		if s.sse && s.firstContent.IsZero() && isResponsesContentEventRaw(evType) {
			s.firstContent = time.Now()
		}
		if !s.sse {
			idVal.assignTo(&s.u.ResponseID)
		} else if s.ended&sniffEndedTerminalValid == 0 && (evType.hasPrefix("response.") || s.closing) && !respIDVal.empty() {
			respIDVal.assignTo(&s.u.ResponseID)
		}
		if respStop != "" {
			s.u.Stop = respStop
		}
		respModelVal.assignTo(&s.served)
		modelVal.assignTo(&s.served)
		if hasRespUsage {
			s.u.add(respUsage.usage())
		} else if hasUsage {
			s.u.add(ru.usage())
		}
		if s.sse && !s.failed && (evLast || (evType.empty() && !hasErr && s.closing)) {
			s.ended |= sniffEndedSeen
			if !respIDVal.empty() {
				s.ended |= sniffEndedTerminalValid
			}
		}

	default:
		if !typeOK {
			return true
		}
		idVal, idOK := decodeRawStr(rawID)
		modelVal, modelOK := decodeRawStr(rawModel)
		if !idOK || !modelOK {
			return true
		}
		var msgID, msgModel rawStr
		var msgUsage aUsage
		var hasMsgUsage bool
		if len(rawMessage) > 0 && !bytes.Equal(rawMessage, nullLiteral) {
			if idFast, modelFast, uFast, uHas, mok := parseAnthropicMessageFast(rawMessage); mok {
				msgID, msgModel, msgUsage, hasMsgUsage = idFast, modelFast, uFast, uHas
			} else if idSlow, modelSlow, uSlow, uHas, mok := parseAnthropicMessageSlow(rawMessage); mok {
				msgID, msgModel, msgUsage, hasMsgUsage = idSlow, modelSlow, uSlow, uHas
			} else {
				return true
			}
		}
		var au aUsage
		var hasAU bool
		if len(rawUsage) > 0 && !bytes.Equal(rawUsage, nullLiteral) {
			if fast, uok := parseAnthropicUsageFast(rawUsage); uok {
				au = fast
				hasAU = true
			} else if slow, uok := parseAnthropicUsageSlow(rawUsage); uok {
				au = slow
				hasAU = true
			} else {
				return true
			}
		}
		if s.sse && s.firstContent.IsZero() {
			if wantAntDeltaContent {
				if sawAntDeltaText || deltaType.equals("text_delta") || deltaType.equals("thinking_delta") || deltaType.equals("input_json_delta") {
					s.firstContent = time.Now()
				}
			} else if evType.equals("content_block_start") && isAnthropicContentBlockStartContent(rawContentBlock) {
				s.firstContent = time.Now()
			}
		}
		if !s.sse {
			idVal.assignTo(&s.u.ResponseID)
		} else if evType.equals("message_start") && !msgID.empty() {
			msgID.assignTo(&s.u.ResponseID)
		}
		msgModel.assignTo(&s.served)
		modelVal.assignTo(&s.served)
		if hasMsgUsage {
			s.u.add(msgUsage.usage())
		}
		if hasAU {
			s.u.addAnthropicDelta(au.usage(), s.sse && evType.equals("message_delta") && au.countsPrompt())
		}
		if s.sse && !s.failed && (evLast || (evType.empty() && !hasErr && s.closing)) {
			s.ended |= sniffEndedTerminalValid
		}
	}
	return true
}

func (s *Sniffer) parseSlowJSON(b []byte) {
	var t struct {
		Type  string          `json:"type"`
		Error json.RawMessage `json:"error"`
	}
	slowEvLast := false
	slowEvEmpty := false
	slowHasErr := false
	if s.sse && json.Unmarshal(b, &t) == nil {
		slowHasErr = present(t.Error)
		slowEvEmpty = t.Type == ""
		switch {
		case lastEvent(t.Type):
			s.ended |= sniffEndedSeen
			slowEvLast = true
			s.final = s.final || (t.Type != "error" && t.Type != "response.failed")
		case t.Type == "":
			if slowHasErr {
				s.ended |= sniffEndedSeen
			}
		}
		if t.Type == "error" || t.Type == "response.failed" || t.Type == "" && slowHasErr {
			s.failed = true
		}
	}
	if st := upstreamStop(b); st != "" {
		s.u.Stop = st
	}
	switch s.proto {
	case wire.Chat:
		var v struct {
			ID      string          `json:"id"`
			Error   json.RawMessage `json:"error"`
			Model   string          `json:"model"`
			Usage   *ChatUsage      `json:"usage"`
			Choices []struct {
				Delta struct {
					Content          string            `json:"content"`
					Reasoning        string            `json:"reasoning"`
					ReasoningContent string            `json:"reasoning_content"`
					ToolCalls        []json.RawMessage `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal(b, &v) == nil {
			s.saw(v.Model)
			if !present(v.Error) {
				s.u.add(Usage{ResponseID: v.ID})
			}
			if s.sse && s.firstContent.IsZero() {
				for _, ch := range v.Choices {
					if ch.Delta.Content != "" || ch.Delta.Reasoning != "" || ch.Delta.ReasoningContent != "" || len(ch.Delta.ToolCalls) > 0 {
						s.firstContent = time.Now()
						break
					}
				}
			}
			if v.Usage != nil {
				if s.sse {
					u, hasInput := v.Usage.Streamed(&s.prompt)
					s.u.addStreamed(u, hasInput)
				} else {
					s.u.add(v.Usage.usage())
				}
				s.metered = true
			}
			s.final = s.final || (s.sse && s.u.Stop != "" && s.metered)
		}
	case wire.Responses:
		var v struct {
			ID                string                      `json:"id"`
			Type              string                      `json:"type"`
			Model             string                      `json:"model"`
			Status            string                      `json:"status"`
			IncompleteDetails *responsesIncompleteDetails `json:"incomplete_details"`
			Output            []responsesOutputType       `json:"output"`
			Usage             *rUsage                     `json:"usage"`
			Response          struct {
				ID                string                      `json:"id"`
				Model             string                      `json:"model"`
				Status            string                      `json:"status"`
				IncompleteDetails *responsesIncompleteDetails `json:"incomplete_details"`
				Output            []responsesOutputType       `json:"output"`
				Usage             *rUsage                     `json:"usage"`
			} `json:"response"`
		}
		if json.Unmarshal(b, &v) == nil {
			if s.sse && s.firstContent.IsZero() && isResponsesContentEvent(v.Type) {
				s.firstContent = time.Now()
			}
			if !s.sse {
				s.u.add(Usage{ResponseID: v.ID})
			} else if s.ended&sniffEndedTerminalValid == 0 && (strings.HasPrefix(v.Type, "response.") || s.closing) {
				s.u.add(Usage{ResponseID: v.Response.ID})
			}
			if st := responsesStopReason(v.Response.Status, v.Response.IncompleteDetails, v.Response.Output); st != "" {
				s.u.Stop = st
			} else if st := responsesStopReason(v.Status, v.IncompleteDetails, v.Output); st != "" {
				s.u.Stop = st
			}
			s.saw(v.Response.Model)
			s.saw(v.Model)
			if v.Response.Usage != nil {
				s.u.add(v.Response.Usage.usage())
			} else if v.Usage != nil {
				s.u.add(v.Usage.usage())
			}
			if s.sse && !s.failed && (slowEvLast || (slowEvEmpty && !slowHasErr && s.closing)) {
				s.ended |= sniffEndedSeen
				if v.Response.ID != "" {
					s.ended |= sniffEndedTerminalValid
				}
			}
		}
	case wire.Gemini:
		type gChunk struct {
			ResponseID    string  `json:"responseId"`
			ModelVersion  string  `json:"modelVersion"`
			UsageMetadata *gUsage `json:"usageMetadata"`
			Candidates    []struct {
				FinishReason string `json:"finishReason"`
				Content      struct {
					Parts []struct {
						Text         string          `json:"text"`
						FunctionCall json.RawMessage `json:"functionCall"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		var v struct {
			Error    json.RawMessage `json:"error"`
			Response *gChunk         `json:"response"`
			gChunk
		}
		if json.Unmarshal(b, &v) == nil {
			if present(v.Error) {
				s.failed = true
				s.ended |= sniffEndedSeen
				return
			}
			c := v.gChunk
			if v.Response != nil {
				c = *v.Response
			}
			s.saw(c.ModelVersion)
			if c.ResponseID != "" {
				s.u.add(Usage{ResponseID: c.ResponseID})
			}
			for _, cand := range c.Candidates {
				if s.sse && s.firstContent.IsZero() {
					for _, pt := range cand.Content.Parts {
						if pt.Text != "" || present(pt.FunctionCall) {
							s.firstContent = time.Now()
							break
						}
					}
				}
				if cand.FinishReason != "" {
					s.u.Stop = cand.FinishReason
					if s.sse {
						s.ended |= sniffEndedSeen | sniffEndedTerminalValid
						s.final = true
					}
				}
			}
			if c.UsageMetadata != nil {
				if s.sse {
					u, hasInput := c.UsageMetadata.streamed(&s.prompt)
					s.u.addStreamed(u, hasInput)
				} else {
					s.u.add(c.UsageMetadata.usage())
				}
				s.metered = true
			}
		}
	default:
		var v struct {
			ID    string  `json:"id"`
			Type  string  `json:"type"`
			Model string  `json:"model"`
			Usage *aUsage `json:"usage"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
			ContentBlock struct {
				Type string `json:"type"`
			} `json:"content_block"`
			Message struct {
				ID    string  `json:"id"`
				Model string  `json:"model"`
				Usage *aUsage `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(b, &v) == nil {
			if s.sse && s.firstContent.IsZero() && isAnthropicContentEvent(v.Type, v.ContentBlock.Type, v.Delta.Type, v.Delta.Text, v.Delta.Thinking, v.Delta.PartialJSON) {
				s.firstContent = time.Now()
			}
			if !s.sse {
				s.u.add(Usage{ResponseID: v.ID})
			} else if v.Type == "message_start" {
				s.u.add(Usage{ResponseID: v.Message.ID})
			}
			s.saw(v.Message.Model)
			s.saw(v.Model)
			if v.Message.Usage != nil {
				s.u.add(v.Message.Usage.usage())
			}
			if v.Usage != nil {
				s.u.addAnthropicDelta(v.Usage.usage(), s.sse && v.Type == "message_delta" && v.Usage.countsPrompt())
			}
			if s.sse && !s.failed && (slowEvLast || (slowEvEmpty && !slowHasErr && s.closing)) {
				s.ended |= sniffEndedTerminalValid
			}
		}
	}
}

func (s *Sniffer) saw(model string) {
	if model != "" {
		s.served = model
	}
}

func lastEvent(t string) bool {
	switch t {
	case "message_stop", "error", "response.completed", "response.incomplete", "response.failed":
		return true
	}
	return false
}

func lastEventBytes(t []byte) bool {
	switch string(t) {
	case "message_stop", "error", "response.completed", "response.incomplete", "response.failed":
		return true
	}
	return false
}

func (s *Sniffer) Whole() bool {
	s.drain()
	return s.ended&sniffEndedSeen != 0
}

func (s *Sniffer) Truncated() bool {
	return s.sse && s.proto.EndsWithEvent() && !s.Whole()
}

func (s *Sniffer) FailedSoFar() bool {
	return s.failed
}

func (s *Sniffer) EndedSoFar() bool {
	return s.ended&sniffEndedSeen != 0
}

func (s *Sniffer) Failed() bool {
	s.drain()
	return s.failed
}

func (s *Sniffer) drain() {
	if s.sse {
		s.scan = 0
		s.skipLF = false
		off := 0
		for off < len(s.buf) {
			i := indexSSEBreak(s.buf[off:])
			if i < 0 {
				s.line(s.buf[off:])
				break
			}
			term := off + i
			next := term + 1
			if s.buf[term] == '\r' && term+1 < len(s.buf) && s.buf[term+1] == '\n' {
				next = term + 2
			}
			s.line(s.buf[off:term])
			off = next
		}
		s.buf = nil
		s.flushEvent()
	}
}

func (s *Sniffer) Usage() Usage {
	s.drain()
	if !s.sse && !s.over && len(s.buf) > 0 {
		s.parse(bytes.TrimSpace(s.buf))
		s.buf = nil
	}
	u := s.u.Believed()
	u.Served = s.served
	return u
}

func (s *Sniffer) Settled() bool {
	return s.sse && s.final && !s.failed
}

func (s *Sniffer) Ended() (responseID string, ok bool) {
	return s.u.ResponseID, s.sse && s.ended&sniffEndedTerminalValid != 0 && !s.failed
}

func (s *Sniffer) HasContent() bool {
	return !s.firstContent.IsZero()
}

func (s *Sniffer) FirstContentAt() time.Time {
	return s.firstContent
}

func isResponsesContentEvent(t string) bool {
	switch t {
	case "response.output_text.delta", "response.refusal.delta",
		"response.reasoning_summary_text.delta", "response.reasoning_text.delta",
		"response.reasoning.delta", "response.reasoning_summary.delta",
		"response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		return true
	}
	return false
}

func isResponsesContentEventRaw(t rawStr) bool {
	if t.isEscaped {
		return isResponsesContentEvent(t.escaped)
	}
	return isResponsesContentEvent(string(t.plain))
}

func isAnthropicContentBlockStartContent(raw []byte) bool {
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	var cbBuf [8]wire.TopLevelField
	cbn, cbOver, cbok := wire.ScanTopLevelFields(raw, cbBuf[:])
	if !cbok {
		return false
	}
	if !cbOver {
		var (
			blockType rawStr
			typeSeen  int
			fallback  bool
		)
		for i := range cbn {
			cbf := &cbBuf[i]
			if !cbf.KeyEqualFold(raw, "type") {
				continue
			}
			typeSeen++
			if typeSeen > 1 || cbf.HasEscape || !cbf.KeyEquals(raw, "type") {
				fallback = true
				break
			}
			bt, ok := decodeRawStr(raw[cbf.ValStart:cbf.ValEnd])
			if !ok {
				fallback = true
				break
			}
			blockType = bt
		}
		if !fallback {
			return typeSeen == 1 && (blockType.equals("tool_use") || blockType.equals("server_tool_use"))
		}
	}
	var cb struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(raw, &cb) == nil && (cb.Type == "tool_use" || cb.Type == "server_tool_use")
}

func isAnthropicContentEvent(evType, blockType, deltaType, text, thinking, partialJSON string) bool {
	switch evType {
	case "content_block_delta":
		return text != "" || thinking != "" || partialJSON != "" ||
			deltaType == "text_delta" || deltaType == "thinking_delta" || deltaType == "input_json_delta"
	case "content_block_start":
		return blockType == "tool_use" || blockType == "server_tool_use"
	}
	return false
}
