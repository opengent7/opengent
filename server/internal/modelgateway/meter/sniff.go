// 来源：yetone/magpie internal/gateway/sniff.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动（D-076）：导出为 Sniffer；删掉 upstreamOf（OpenRouter 的 provider 字段）与 provider.APIError /
// ErrorType（上游错误事件的 error.message / error.type），错误事件只记失败标志；error 字段只判断是否存在
// （json.RawMessage，不解码其内容）；去掉 gemini 分支（首批不开放）；非流式正文超过上限后释放已累积的部分；
// 合入 df26923a1（promptCount）与 8c733bb36（流内裸 JSON 错误行）。

package meter

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 上限与上游相同：非流式正文只在 8 MiB 内解析，单个 SSE 行 / 事件只在 1 MiB 内解析；超出的部分不累积。
const (
	maxJSONBody = 8 << 20
	maxSSEEvent = 1 << 20
)

// Sniffer picks the usage block out of a provider reply that is being
// copied to the client untouched. Streams are read line by line as they
// pass; a plain JSON body is kept and parsed at the end. 只读 D-076 白名单
// 字段；不保存流过的内容（只保留当前未完成的一行 / 一个事件）。
type Sniffer struct {
	proto  wire.Protocol
	sse    bool
	buf    []byte
	scan   int    // monotonic delimiter-search cursor inside buf
	skipLF bool   // swallow an optional leading '\n' on the next chunk after a trailing '\r'
	data   []byte // SSE data lines of the event in progress
	over   bool   // the JSON body outgrew the cap; give up on it
	u      Usage
	prompt promptCount // Chat 流式多 chunk 重复报告 prompt_tokens 时去重缓存（df26923a1）
	// served: the model the reply says answered it, the last it named
	served string
	// ended: the stream's last event went by (message_stop, [DONE],
	// response.completed …) or an error that ends it
	ended bool
	// failed: an explicit error event went by; a terminal event can end
	// the stream successfully or with a failure despite its HTTP 200.
	failed bool
	// OpenGent: final: the reply's end went by whole — a terminal event
	// read to the end of its data (message_stop, response.completed /
	// response.incomplete, [DONE]) or a Chat finish_reason with the usage
	// (Settled); closing: the event in progress is named as a terminal one
	// (its data may be too big to read), final once its blank line comes.
	final, closing bool
	// metered: a usage block went by (Chat's final chunk carries it)
	metered bool
	// firstContent: 流式回复首次出现文本、思考或工具调用内容的时间（D-124，仅时间戳，不保留正文）。
	firstContent time.Time
}

// NewSniffer creates a Sniffer for a reply of the given protocol and Content-Type.
func NewSniffer(proto wire.Protocol, contentType string) *Sniffer {
	return &Sniffer{proto: proto, sse: strings.HasPrefix(contentType, "text/event-stream")}
}

// Write feeds the next chunk of the reply as it is copied to the client
// (io.Writer, for io.TeeReader / io.MultiWriter). It never fails.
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
	s.buf = append(s.buf, b...)
	for len(s.buf) > 0 {
		if s.scan > len(s.buf) {
			s.scan = 0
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
		s.line(s.buf[:term])
		s.buf = s.buf[next:]
		s.scan = 0
	}
	if len(s.buf) > maxSSEEvent { // a runaway line is not one we can use
		s.buf = nil
		s.scan = 0
		s.skipLF = false
		s.data = nil
	}
	return n, nil
}

// indexSSEBreak finds the earliest '\r' or '\n' in b in a single O(distance) pass,
// treating CR and LF symmetrically so multi-line CR buffers never rescan their suffix.
func indexSSEBreak(b []byte) int {
	for i, c := range b {
		if c == '\n' || c == '\r' {
			return i
		}
	}
	return -1
}

func (s *Sniffer) line(line []byte) {
	if len(line) == 0 {
		s.flushEvent()
		s.final = s.final || s.closing
		s.closing = false
		return
	}
	if rest, ok := bytes.CutPrefix(line, []byte("event:")); ok && lastEvent(string(bytes.TrimSpace(rest))) {
		s.ended = true // the name says so even when the data is too big to read
		switch string(bytes.TrimSpace(rest)) {
		case "error", "response.failed":
			s.failed = true
		default:
			s.closing = true
		}
	}
	if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok {
		rest = bytes.TrimPrefix(rest, []byte{' '})
		if len(s.data)+len(rest)+1 > maxSSEEvent {
			s.data = nil // never let an unbounded event accumulate
			return
		}
		if len(s.data) > 0 {
			s.data = append(s.data, '\n')
		}
		s.data = append(s.data, rest...)
		// Relays also send one JSON event per data line without blank separators.
		// Parse a complete value now, but keep incomplete multiline JSON.
		if json.Valid(bytes.TrimSpace(s.data)) {
			s.flushEvent()
		}
		return
	}
	// 裸 JSON 错误行（8c733bb36）：流内无 data: 前缀的错误对象，同样识别为流内错误事件。
	if len(s.data) == 0 {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && trimmed[0] == '{' && bytes.Contains(trimmed, []byte(`"error"`)) && json.Valid(trimmed) {
			s.parse(trimmed)
		}
	}
}

func (s *Sniffer) flushEvent() {
	if len(s.data) > 0 {
		s.parse(bytes.TrimSpace(s.data))
		s.data = nil
	}
}

// present reports whether a JSON value is there and not null.
func present(v json.RawMessage) bool {
	return len(v) > 0 && !bytes.Equal(v, []byte("null"))
}

func (s *Sniffer) parse(b []byte) {
	if s.sse && string(b) == "[DONE]" {
		s.ended, s.final = true, true
		return
	}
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
			s.ended = s.ended || present(t.Error) // a Chat stream's error
		}
		if t.Type == "error" || t.Type == "response.failed" || t.Type == "" && present(t.Error) {
			// OpenGent: the upstream error text/type is not in the D-076 allow-list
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
			// OpenGent: a Chat stream's reply is whole once its finish_reason and its usage went by ([DONE] only
			// follows them; Settled)
			s.final = s.final || (s.sse && s.u.Stop != "" && s.metered)
		}
	case wire.Responses:
		var v struct {
			ID       string  `json:"id"`
			Type     string  `json:"type"`
			Model    string  `json:"model"`
			Usage    *rUsage `json:"usage"`
			Response struct {
				ID    string  `json:"id"`
				Model string  `json:"model"`
				Usage *rUsage `json:"usage"`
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
			s.saw(v.Response.Model)
			s.saw(v.Model)
			if v.Response.Usage != nil {
				s.u.add(v.Response.Usage.usage())
			} else if v.Usage != nil {
				s.u.add(v.Usage.usage())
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

// saw keeps a model the reply named.
func (s *Sniffer) saw(model string) {
	if model != "" {
		s.served = model
	}
}

// lastEvent reports whether an event of this type ends a stream.
func lastEvent(t string) bool {
	switch t {
	case "message_stop", "error", "response.completed", "response.incomplete", "response.failed":
		return true
	}
	return false
}

// Whole reports whether the stream got to its last event; call it once
// the body has ended.
func (s *Sniffer) Whole() bool {
	s.drain()
	return s.ended
}

// Truncated reports whether a stream of a protocol that always ends with a terminal event
// (wire.Protocol.EndsWithEvent: Anthropic, Responses) reached its end without one — cut short
// mid-answer though its connection closed cleanly. Chat streams are never Truncated (their [DONE]
// is not reliable either way); neither is a plain JSON body. Call it once the body has ended.
func (s *Sniffer) Truncated() bool {
	return s.sse && s.proto.EndsWithEvent() && !s.Whole()
}

// FailedSoFar reports, without draining any buffered partial line, whether an explicit error
// event has already been observed. Safe to call mid-stream while chunking SSE bytes.
func (s *Sniffer) FailedSoFar() bool {
	return s.failed
}

// EndedSoFar reports, without draining any buffered partial line, whether a terminal SSE event
// has already been observed. Safe to call mid-stream.
func (s *Sniffer) EndedSoFar() bool {
	return s.ended
}

// Failed reports whether an explicit error event went by (only the flag:
// the error's text and type are not read). Call it once the body has ended.
func (s *Sniffer) Failed() bool {
	s.drain()
	return s.failed
}

func (s *Sniffer) drain() {
	if s.sse {
		s.scan = 0
		s.skipLF = false
		for len(s.buf) > 0 {
			i := indexSSEBreak(s.buf)
			if i < 0 {
				s.line(s.buf)
				s.buf = nil
				break
			}
			next := i + 1
			if s.buf[i] == '\r' && i+1 < len(s.buf) && s.buf[i+1] == '\n' {
				next = i + 2
			}
			s.line(s.buf[:i])
			s.buf = s.buf[next:]
		}
		s.flushEvent()
	}
}

// Usage is what the reply reported, the model it named in Served; call it
// once the body has ended.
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

// Settled reports, without draining what is still buffered, whether the reply's end has gone by whole and
// without an error event: a terminal event read to the end of its data — Anthropic message_stop (after the
// usage of message_start / message_delta), Responses response.completed / response.incomplete (which carry
// the usage), Chat [DONE] — or a Chat chunk's finish_reason together with the usage. Everything the reply
// and its metering need is then in what has gone by; whatever happens to the connection afterwards (the
// client closing it at once, as Codex does after response.completed) does not make the reply partial. Only
// meaningful for an SSE reply; call it between writes, with the bytes it has seen already written on.
func (s *Sniffer) Settled() bool {
	return s.sse && s.final && !s.failed
}

// Ended reports, without draining what is still buffered, whether the stream's last event has gone by
// without an error event and the response ID it named (Host: a continuation binding is recorded before the
// last event reaches the client). Only meaningful for an SSE reply; call it between writes.
func (s *Sniffer) Ended() (responseID string, ok bool) {
	return s.u.ResponseID, s.sse && s.ended && !s.failed
}

// HasContent 报告流式回复中是否已出现首个文本、思考或工具调用内容事件（D-124）。
func (s *Sniffer) HasContent() bool {
	return !s.firstContent.IsZero()
}

// FirstContentAt 返回首次出现内容事件的时间（未出现时为零值，D-124）。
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
