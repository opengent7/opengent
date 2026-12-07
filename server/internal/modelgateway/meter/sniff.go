// 来源：yetone/magpie internal/gateway/sniff.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// 仅提取白名单元数据，错误事件只置失败标志，不解码 error 内容。

package meter

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	maxJSONBody = 8 << 20
	maxSSEEvent = 1 << 20
)

type Sniffer struct {
	proto  wire.Protocol
	sse    bool
	buf    []byte
	scan   int
	skipLF bool
	data   []byte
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
	return &Sniffer{proto: proto, sse: strings.HasPrefix(contentType, "text/event-stream")}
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
	if len(s.buf) > maxSSEEvent {
		s.buf = nil
		s.scan = 0
		s.skipLF = false
		s.data = nil
	}
	return n, nil
}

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
			s.data = nil
			return
		}
		if len(s.data) > 0 {
			s.data = append(s.data, '\n')
		}
		s.data = append(s.data, rest...)
		// Some relays omit blank separators between JSON data lines; parse complete JSON immediately.
		if json.Valid(bytes.TrimSpace(s.data)) {
			s.flushEvent()
		}
		return
	}
	// 识别流内无 data: 前缀的裸 JSON 错误行。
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
			// Chat stream is whole once finish_reason + usage arrive (before trailing [DONE]).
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
