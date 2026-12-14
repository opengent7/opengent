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
	// Large Codex / Responses turns echo tool schemas in response.completed (>1 MiB); match wire.maxSSEEvent (Magpie 19de138).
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

type Sniffer struct {
	proto  wire.Protocol
	sse    bool
	buf    []byte
	scan   int
	skipLF bool
	data   []byte
	end    jsonEnd
	over   bool
	u      Usage
	prompt promptCount // Chat 流式多 chunk 重复报 prompt_tokens 时去重
	served string
	ended  bool
	failed bool
	// final: 完整终结事件（或 Chat finish_reason+usage）已读完；closing: 终结事件名已见，待空行确认。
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
				// Emit CR-terminated lines immediately; skipLF absorbs a leading '\n' if CRLF was split.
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

// jsonEnd tracks incremental JSON bracket nesting across multiline SSE data lines to avoid O(N^2) json.Valid scans (Magpie 19de138).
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
			s.ended = true // the name says so even when the data is too big to read
			switch string(ev) {
			case "error", "response.failed":
				s.failed = true
			default:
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
		// Some relays omit blank separators between JSON data lines; use incremental bracket tracker before full parse.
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
	// 识别流内无 data: 前缀的裸 JSON 错误行。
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
		s.ended, s.final = true, true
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

func hasASCIIUpper(b []byte) bool {
	for i := range len(b) {
		if b[i] >= 'A' && b[i] <= 'Z' {
			return true
		}
	}
	return false
}

// parseJSON validates b as a single JSON object and extracts D-076 metadata in one pass,
// avoiding reflection-based json.Unmarshal and heap allocations on hot SSE token-delta chunks.
func (s *Sniffer) parseJSON(b []byte) bool {
	if s.proto == wire.Gemini {
		s.parseSlowJSON(b)
		return true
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
			rawType = val
		case "error":
			rawError = val
		case "id":
			rawID = val
		case "model":
			rawModel = val
		case "stop_reason":
			rawStopReason = val
		case "delta":
			rawDelta = val
		case "choices":
			rawChoices = val
		case "usage":
			rawUsage = val
		case "content_block":
			rawContentBlock = val
		case "message":
			rawMessage = val
		case "response":
			rawResponse = val
		case "status":
			rawStatus = val
		case "incomplete_details":
			rawIncompleteDetails = val
		case "output":
			rawOutput = val
		default:
			if hasASCIIUpper(k) {
				s.parseSlowJSON(b)
				return true
			}
		}
	}

	hasErr := len(rawError) > 0 && !bytes.Equal(rawError, nullLiteral)
	evType, typeOK := decodeRawStr(rawType)
	if s.sse && typeOK {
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
			s.ended = true
			s.final = s.final || !evFail
		case evType.empty():
			s.ended = s.ended || hasErr
		}
		if evFail || (evType.empty() && hasErr) {
			s.failed = true
		}
	}

	// Inspect delta (for Anthropic stop_reason + firstContent) and choices (for Chat finish_reason + firstContent) once.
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
					if hasASCIIUpper(dk) {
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
	} else if len(rawDelta) > 0 && !bytes.Equal(rawDelta, nullLiteral) && (bytes.Contains(b, []byte(`stop_reason"`)) || bytes.Contains(b, []byte(`finish_reason"`))) {
		// e.g. Responses delta is a string while stop_reason also appears; match upstreamStop error semantics.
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
										if hasASCIIUpper(cdk) {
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
						if hasASCIIUpper(ck) {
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
		var cu *cUsage
		if len(rawUsage) > 0 && !bytes.Equal(rawUsage, nullLiteral) {
			var parsed cUsage
			if json.Unmarshal(rawUsage, &parsed) != nil {
				return true
			}
			cu = &parsed
		}
		modelVal.assignTo(&s.served)
		if !hasErr {
			idVal.assignTo(&s.u.ResponseID)
		}
		if wantChatContent && sawChatContent {
			s.firstContent = time.Now()
		}
		if cu != nil {
			if s.sse {
				s.u.add(cu.streamed(&s.prompt))
			} else {
				s.u.add(cu.usage())
			}
			s.metered = true
		}
		// Chat stream is whole once finish_reason + usage arrive (before trailing [DONE]).
		s.final = s.final || (s.sse && s.u.Stop != "" && s.metered)

	case wire.Responses:
		if !typeOK {
			return true
		}
		idVal, idOK := decodeRawStr(rawID)
		modelVal, modelOK := decodeRawStr(rawModel)
		if !idOK || !modelOK {
			return true
		}
		var respID, respModel, respStop string
		var respUsage *rUsage
		if len(rawResponse) > 0 && !bytes.Equal(rawResponse, nullLiteral) {
			var resp struct {
				ID                string                      `json:"id"`
				Model             string                      `json:"model"`
				Status            string                      `json:"status"`
				IncompleteDetails *responsesIncompleteDetails `json:"incomplete_details"`
				Output            []responsesOutputType       `json:"output"`
				Usage             *rUsage                     `json:"usage"`
			}
			if json.Unmarshal(rawResponse, &resp) != nil {
				return true
			}
			respID, respModel, respUsage = resp.ID, resp.Model, resp.Usage
			respStop = responsesStopReason(resp.Status, resp.IncompleteDetails, resp.Output)
		} else if len(rawStatus) > 0 && !bytes.Equal(rawStatus, nullLiteral) {
			if stVal, ok := decodeRawStr(rawStatus); ok && !stVal.empty() {
				var inc *responsesIncompleteDetails
				if len(rawIncompleteDetails) > 0 && !bytes.Equal(rawIncompleteDetails, nullLiteral) {
					var parsed responsesIncompleteDetails
					if json.Unmarshal(rawIncompleteDetails, &parsed) == nil {
						inc = &parsed
					}
				}
				var out []responsesOutputType
				if len(rawOutput) > 0 && !bytes.Equal(rawOutput, nullLiteral) {
					_ = json.Unmarshal(rawOutput, &out)
				}
				var stStr string
				stVal.assignTo(&stStr)
				respStop = responsesStopReason(stStr, inc, out)
			}
		}
		var ru *rUsage
		if len(rawUsage) > 0 && !bytes.Equal(rawUsage, nullLiteral) {
			var parsed rUsage
			if json.Unmarshal(rawUsage, &parsed) != nil {
				return true
			}
			ru = &parsed
		}
		if s.sse && s.firstContent.IsZero() && isResponsesContentEventRaw(evType) {
			s.firstContent = time.Now()
		}
		if !s.sse {
			idVal.assignTo(&s.u.ResponseID)
		} else if evType.hasPrefix("response.") && respID != "" {
			s.u.ResponseID = respID
		}
		if respStop != "" {
			s.u.Stop = respStop
		}
		s.saw(respModel)
		modelVal.assignTo(&s.served)
		if respUsage != nil {
			s.u.add(respUsage.usage())
		} else if ru != nil {
			s.u.add(ru.usage())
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
		var msgID, msgModel string
		var msgUsage *aUsage
		if len(rawMessage) > 0 && !bytes.Equal(rawMessage, nullLiteral) {
			var msg struct {
				ID    string  `json:"id"`
				Model string  `json:"model"`
				Usage *aUsage `json:"usage"`
			}
			if json.Unmarshal(rawMessage, &msg) != nil {
				return true
			}
			msgID, msgModel, msgUsage = msg.ID, msg.Model, msg.Usage
		}
		var au *aUsage
		if len(rawUsage) > 0 && !bytes.Equal(rawUsage, nullLiteral) {
			var parsed aUsage
			if json.Unmarshal(rawUsage, &parsed) != nil {
				return true
			}
			au = &parsed
		}
		if s.sse && s.firstContent.IsZero() {
			if wantAntDeltaContent {
				if sawAntDeltaText || deltaType.equals("text_delta") || deltaType.equals("thinking_delta") || deltaType.equals("input_json_delta") {
					s.firstContent = time.Now()
				}
			} else if evType.equals("content_block_start") && len(rawContentBlock) > 0 && rawContentBlock[0] == '{' {
				var cbBuf [8]wire.TopLevelField
				if cbn, _, cbok := wire.ScanTopLevelFields(rawContentBlock, cbBuf[:]); cbok {
					for i := range cbn {
						cbf := &cbBuf[i]
						if cbf.KeyEqualFold(rawContentBlock, "type") {
							if bt, ok := decodeRawStr(rawContentBlock[cbf.ValStart:cbf.ValEnd]); ok && (bt.equals("tool_use") || bt.equals("server_tool_use")) {
								s.firstContent = time.Now()
								break
							}
						}
					}
				}
			}
		}
		if !s.sse {
			idVal.assignTo(&s.u.ResponseID)
		} else if evType.equals("message_start") && msgID != "" {
			s.u.ResponseID = msgID
		}
		s.saw(msgModel)
		modelVal.assignTo(&s.served)
		if msgUsage != nil {
			s.u.add(msgUsage.usage())
		}
		if au != nil {
			s.u.add(au.usage())
		}
	}
	return true
}

// Fallback path for escaped/case-folded keys or non-standard field types, preserving exact encoding/json behavior.
func (s *Sniffer) parseSlowJSON(b []byte) {
	var t struct {
		Type  string          `json:"type"`
		Error json.RawMessage `json:"error"`
	}
	if s.sse && json.Unmarshal(b, &t) == nil {
		switch {
		case lastEvent(t.Type):
			s.ended = true
			s.final = s.final || (t.Type != "error" && t.Type != "response.failed")
		case t.Type == "":
			s.ended = s.ended || present(t.Error)
		}
		if t.Type == "error" || t.Type == "response.failed" || t.Type == "" && present(t.Error) {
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
			Usage   *cUsage         `json:"usage"`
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
					s.u.add(v.Usage.streamed(&s.prompt))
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
			} else if strings.HasPrefix(v.Type, "response.") {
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
				s.ended = true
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
						s.ended = true
						s.final = true
					}
				}
			}
			if c.UsageMetadata != nil {
				if s.sse {
					s.u.add(c.UsageMetadata.streamed(&s.prompt))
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
				s.u.add(v.Usage.usage())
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
	return s.ended
}

func (s *Sniffer) Truncated() bool {
	return s.sse && s.proto.EndsWithEvent() && !s.Whole()
}

func (s *Sniffer) FailedSoFar() bool {
	return s.failed
}

func (s *Sniffer) EndedSoFar() bool {
	return s.ended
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
	u := s.u
	u.Served = s.served
	return u
}

// Mid-stream check without draining: once true, immediate client close (e.g. Codex after response.completed) is not an abort.
func (s *Sniffer) Settled() bool {
	return s.sse && s.final && !s.failed
}

// Mid-stream check without draining so Host records continuation binding before forwarding the last event.
func (s *Sniffer) Ended() (responseID string, ok bool) {
	return s.u.ResponseID, s.sse && s.ended && !s.failed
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
