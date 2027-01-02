// 来源：yetone/magpie internal/gateway/chat.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md），以及
// chattidy.go 的 partsText 与 noReasoning。

package translate

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"mime"
	"net"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

type cToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type cRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role             string          `json:"role"`
		Content          json.RawMessage `json:"content"`
		ReasoningContent string          `json:"reasoning_content,omitempty"`
		ReasoningText    string          `json:"reasoning_text,omitempty"`
		ToolCalls        []cToolCall     `json:"tool_calls,omitempty"`
		ToolCallID       string          `json:"tool_call_id,omitempty"`
	} `json:"messages"`
	Tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			Parameters  json.RawMessage `json:"parameters,omitempty"`
			Strict      *bool           `json:"strict,omitempty"`
		} `json:"function"`
	} `json:"tools,omitempty"`
	ToolChoice          json.RawMessage `json:"tool_choice,omitempty"`
	MaxTokens           int             `json:"max_tokens,omitempty"`
	MaxCompletionTokens int             `json:"max_completion_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	Stop                json.RawMessage `json:"stop,omitempty"`
	Stream              bool            `json:"stream,omitempty"`
	ReasoningEffort     string          `json:"reasoning_effort,omitempty"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls,omitempty"`
	PromptCacheKey      string          `json:"prompt_cache_key,omitempty"`
	ResponseFormat      json.RawMessage `json:"response_format,omitempty"`
}

func parseChat(body []byte) (*Request, error) {
	var c cRequest
	if json.Unmarshal(body, &c) != nil {
		return nil, ErrInvalidRequest
	}
	r := &Request{
		Model: c.Model, MaxTokens: c.MaxCompletionTokens, Temp: c.Temperature, TopP: c.TopP,
		Stream: c.Stream, Effort: effortOf(c.ReasoningEffort), Parallel: c.ParallelToolCalls,
		CacheKey: c.PromptCacheKey, Format: openAIFormat(c.ResponseFormat),
	}
	if r.MaxTokens == 0 {
		r.MaxTokens = c.MaxTokens
	}
	if r.Effort != "" {
		r.Thinking = true
	}
	r.ThinkOff = strings.EqualFold(strings.TrimSpace(c.ReasoningEffort), "none")
	switch firstJSONByte(c.Stop) {
	case '"':
		var stop string
		if json.Unmarshal(c.Stop, &stop) == nil && stop != "" {
			r.Stop = []string{stop}
		}
	case '[':
		_ = json.Unmarshal(c.Stop, &r.Stop)
	}
	var sys []string
	replied := false
	for _, m := range c.Messages {
		switch m.Role {
		case "system", "developer":
			if replied {
				if t := stringOrText(m.Content); t != "" {
					r.Messages = append(r.Messages, Message{Role: m.Role, Parts: []Part{{Kind: Text, Text: t}}})
				}
				continue
			}
			sys = append(sys, stringOrText(m.Content))
		case "user":
			r.Messages = append(r.Messages, Message{Role: "user", Parts: chatParts(m.Content)})
		case "assistant":
			replied = true
			msg := Message{Role: "assistant"}
			think := m.ReasoningContent
			if think == "" {
				think = m.ReasoningText
			}
			if think != "" {
				msg.Parts = append(msg.Parts, Part{Kind: Thinking, Text: think})
			}
			msg.Parts = append(msg.Parts, chatParts(m.Content)...)
			for _, tc := range m.ToolCalls {
				msg.Parts = append(msg.Parts, Part{Kind: ToolCall, ID: tc.ID, Name: tc.Function.Name, Args: parseArgs(tc.Function.Arguments)})
			}
			r.Messages = append(r.Messages, msg)
		case "tool":
			replied = true
			out, images := toolOutput(m.Content)
			r.Messages = append(r.Messages, Message{Role: "user", Parts: []Part{{Kind: ToolResult, CallID: m.ToolCallID, Text: out, Images: images}}})
		}
	}
	r.System = strings.Join(sys, "\n\n")
	for _, t := range c.Tools {
		if t.Type != "" && t.Type != "function" {
			continue
		}
		r.Tools = append(r.Tools, Tool{Name: t.Function.Name, Description: t.Function.Description, Schema: t.Function.Parameters, Strict: t.Function.Strict != nil && *t.Function.Strict})
	}
	switch firstJSONByte(c.ToolChoice) {
	case '"':
		var tc string
		if json.Unmarshal(c.ToolChoice, &tc) == nil {
			r.ToolChoice = tc
		}
	case '{':
		var o struct {
			Type     string `json:"type"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		if json.Unmarshal(c.ToolChoice, &o) == nil && o.Function.Name != "" {
			r.ToolChoice = "name:" + o.Function.Name
		}
	}
	return r, nil
}

func chatParts(raw json.RawMessage) []Part {
	first := firstJSONByte(raw)
	if first == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s == "" {
				return nil
			}
			return []Part{{Kind: Text, Text: s}}
		}
		return nil
	}
	if first != '[' {
		return nil
	}
	var items []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
		File struct {
			FileData string `json:"file_data"`
			FileID   string `json:"file_id"`
			Filename string `json:"filename"`
		} `json:"file"`
	}
	_ = json.Unmarshal(raw, &items)
	var out []Part
	for _, it := range items {
		switch it.Type {
		case "text":
			out = append(out, Part{Kind: Text, Text: it.Text})
		case "image_url":
			out = append(out, imagePart(it.ImageURL.URL))
		case "file":
			if p, ok := chatFile(it.File.FileData, it.File.FileID, it.File.Filename); ok {
				out = append(out, p)
			}
		}
	}
	return out
}

func chatFile(data, id, name string) (Part, bool) {
	mt, _, _ := strings.Cut(mime.TypeByExtension(strings.ToLower(path.Ext(name))), ";")
	switch {
	case strings.HasPrefix(data, "data:"):
		if p := imagePart(data); p.Data != "" {
			return Part{Kind: File, MediaType: cmp.Or(p.MediaType, mt, "application/octet-stream"), Data: p.Data}, true
		}
	case data != "":
		return Part{Kind: File, MediaType: cmp.Or(mt, "application/octet-stream"), Data: data}, true
	}
	if id != "" {
		return Part{Kind: File, MediaType: cmp.Or(mt, "application/octet-stream"), URL: id}, true
	}
	return Part{}, false
}

func imagePart(u string) Part {
	if strings.HasPrefix(u, "data:") {
		if meta, data, ok := strings.Cut(strings.TrimPrefix(u, "data:"), ","); ok {
			mt := strings.TrimSuffix(meta, ";base64")
			return Part{Kind: Image, MediaType: mt, Data: data}
		}
	}
	return Part{Kind: Image, URL: u}
}

func dataURL(p Part) string {
	if p.URL != "" && p.Data == "" {
		return p.URL
	}
	return "data:" + p.MediaType + ";base64," + p.Data
}

// external: Use a single space rather than empty string so relays do not omit reasoning_content for strict upstreams.
const noReasoning = " "

// external: DeepSeek models require reasoning_content to be echoed back on tool-call turns.
func chatReplaysReasoning(host, model string) bool {
	return strings.Contains(host, "deepseek") || strings.Contains(strings.ToLower(model), "deepseek") || kimiOfficialHost(host)
}

func kimiOfficialHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if name, port, err := net.SplitHostPort(h); err == nil {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
		h = name
	} else if strings.Contains(h, ":") {
		return false
	}
	h = strings.Trim(h, "[]")
	switch h {
	case "api.moonshot.ai", "api.moonshot.cn", "api.kimi.com", "api.kimi.ai":
		return true
	default:
		return false
	}
}

func buildChat(r *Request, model, host string, rejectTemp bool) []byte {
	var msgs []map[string]any
	if r.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": r.System})
	}
	replay := chatReplaysReasoning(host, model)
	names := map[string]string{}
	var seen []map[string]any
	seeLater := func(p Part) {
		if len(p.Images) == 0 {
			return
		}
		of := "tool call " + p.CallID
		if name := names[p.CallID]; name != "" {
			of = name + " (" + of + ")"
		} else if p.Name != "" {
			of = p.Name + " (" + of + ")"
		}
		seen = append(seen, map[string]any{"type": "text", "text": "[From the result of " + of + ":]"})
		for _, im := range p.Images {
			seen = append(seen, map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL(im)}})
		}
	}
	showSeen := func() {
		if len(seen) > 0 {
			msgs = append(msgs, map[string]any{"role": "user", "content": seen})
			seen = nil
		}
	}
	for _, m := range joinSplitCalls(r.Messages) {
		if m.Role == "assistant" {
			showSeen()
			am := map[string]any{"role": "assistant"}
			var calls []map[string]any
			var think string
			for _, p := range m.Parts {
				switch p.Kind {
				case ToolCall:
					id := p.ID
					if id == "" {
						id = "call_" + newID()
					}
					names[id] = p.Name
					calls = append(calls, map[string]any{
						"id": id, "type": "function",
						"function": map[string]any{"name": p.Name, "arguments": argsString(p)},
					})
				case Thinking:
					think += p.Text
				}
			}
			t := text(m.Parts)
			if t != "" || len(calls) == 0 {
				am["content"] = t
			}
			if len(calls) > 0 {
				am["tool_calls"] = calls
			}
			if think != "" && replay {
				am["reasoning_content"] = think
			} else if replay && len(calls) > 0 {
				// external: DeepSeek rejects requests whose tool-call assistant turns omit reasoning_content.
				am["reasoning_content"] = noReasoning
			}
			msgs = append(msgs, am)
			continue
		}
		var content []map[string]any
		plain := true
		flush := func() {
			if len(content) == 0 {
				return
			}
			if len(seen) > 0 {
				content, plain = append(seen, content...), false
				seen = nil
			}
			if plain {
				var b strings.Builder
				for _, c := range content {
					s, _ := c["text"].(string)
					b.WriteString(s)
				}
				role := "user"
				if m.Role == "system" || m.Role == "developer" {
					role = m.Role
				}
				msgs = append(msgs, map[string]any{"role": role, "content": b.String()})
			} else {
				msgs = append(msgs, map[string]any{"role": "user", "content": content})
			}
			content, plain = nil, true
		}
		var tools []map[string]any
		for _, p := range m.Parts {
			switch p.Kind {
			case Text:
				content = append(content, map[string]any{"type": "text", "text": p.Text})
			case File:
				content = append(content, map[string]any{"type": "text", "text": attachmentText(p)})
			case Image:
				plain = false
				content = append(content, map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL(p)}})
			case ToolResult:
				out := p.Text
				if n := len(p.Images); n > 0 {
					note := fmt.Sprintf("[The tool returned %d images; they follow in the next message.]", n)
					if n == 1 {
						note = "[The tool returned an image; it follows in the next message.]"
					}
					if strings.TrimSpace(out) != "" {
						out += "\n\n"
					}
					out += note
				}
				tools = append(tools, map[string]any{"role": "tool", "tool_call_id": p.CallID, "content": out})
				seeLater(p)
			}
		}
		msgs = append(msgs, tools...)
		flush()
	}
	showSeen()
	msgs = pairToolMessages(msgs)
	out := map[string]any{"model": model, "messages": msgs, "stream": r.Stream}
	if r.CacheKey != "" {
		out["prompt_cache_key"] = r.CacheKey
	}
	if r.Stream {
		out["stream_options"] = map[string]any{"include_usage": true}
	}
	if r.MaxTokens > 0 {
		if strings.HasSuffix(host, "openai.com") {
			out["max_completion_tokens"] = r.MaxTokens
		} else {
			out["max_tokens"] = r.MaxTokens
		}
	}
	if !rejectTemp {
		if r.Temp != nil {
			out["temperature"] = *r.Temp
		}
		if r.TopP != nil {
			out["top_p"] = *r.TopP
		}
	}
	if len(r.Stop) > 0 {
		out["stop"] = r.Stop
	}
	fam := openAIEffortFamily(model)
	if r.ThinkOff {
		if fam.off != "" {
			out["reasoning_effort"] = fam.off
		}
	} else if r.Effort != "" {
		out["reasoning_effort"] = fam.fit(r.Effort, r.EffortRoundDown)
	}
	if len(r.Tools) > 0 {
		var tools []map[string]any
		for _, t := range r.Tools {
			fn := map[string]any{"name": t.Name, "description": t.Description}
			if len(t.Schema) > 0 {
				fn["parameters"] = t.Schema
			}
			if t.Strict {
				fn["strict"] = true
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
		out["tools"] = tools
		switch {
		case r.ToolChoice == "auto" || r.ToolChoice == "none" || r.ToolChoice == "required":
			out["tool_choice"] = r.ToolChoice
		case strings.HasPrefix(r.ToolChoice, "name:"):
			out["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": strings.TrimPrefix(r.ToolChoice, "name:")}}
		}
		if r.Parallel != nil {
			out["parallel_tool_calls"] = *r.Parallel
		}
	}
	if r.Format != nil {
		out["response_format"] = r.Format.chat()
	}
	return marshal(out)
}

// external: Strict Chat upstreams (e.g. Kimi 400 tool_call_id is not found) require tool messages ordered by tool_call_id.
// 孤儿应答转 user、未应答补合成错误，并丢弃交互期间的空 assistant 消息。
func pairToolMessages(msgs []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	var pending []string
	order := map[string]int{}
	answered := map[string]bool{}
	var tools []map[string]any
	var held []map[string]any

	flushTools := func() {
		if len(tools) == 0 {
			return
		}
		sort.SliceStable(tools, func(i, j int) bool {
			return order[toolMsgID(tools[i])] < order[toolMsgID(tools[j])]
		})
		out = append(out, tools...)
		tools = nil
	}
	flushPending := func() {
		flushTools()
		for _, id := range pending {
			if !answered[id] {
				out = append(out, map[string]any{
					"role": "tool", "tool_call_id": id,
					"content": "[The result of this tool call is unavailable: the turn was interrupted.]",
				})
			}
		}
		out = append(out, held...)
		held = nil
		pending, order, answered = nil, map[string]int{}, map[string]bool{}
	}
	toolAsUser := func(m map[string]any) {
		text, _ := m["content"].(string)
		if strings.TrimSpace(text) == "" {
			text = "Tool result received."
		}
		if n := len(out); n > 0 && out[n-1]["role"] == "user" {
			if s, ok := out[n-1]["content"].(string); ok {
				out[n-1]["content"] = s + "\n\n" + text
				return
			}
		}
		out = append(out, map[string]any{"role": "user", "content": text})
	}

	for _, m := range msgs {
		switch m["role"] {
		case "assistant":
			calls, _ := m["tool_calls"].([]map[string]any)
			if len(calls) == 0 {
				if len(pending) > 0 && emptyAssistant(m) {
					continue
				}
				flushPending()
				out = append(out, m)
				continue
			}
			flushPending()
			out = append(out, m)
			for i, c := range calls {
				id, _ := c["id"].(string)
				pending = append(pending, id)
				order[id] = i
			}
		case "tool":
			id := toolMsgID(m)
			if _, ok := order[id]; !ok {
				flushPending()
				toolAsUser(m)
				continue
			}
			if answered[id] {
				continue
			}
			answered[id] = true
			tools = append(tools, m)
		case "system", "developer":
			if len(pending) > 0 {
				held = append(held, m)
				continue
			}
			out = append(out, m)
		default:
			flushPending()
			out = append(out, m)
		}
	}
	flushPending()
	return out
}

func toolMsgID(m map[string]any) string {
	id, _ := m["tool_call_id"].(string)
	return id
}

func emptyAssistant(m map[string]any) bool {
	if calls, ok := m["tool_calls"].([]map[string]any); ok && len(calls) > 0 {
		return false
	}
	if s, _ := m["reasoning_content"].(string); strings.TrimSpace(s) != "" {
		return false
	}
	s, _ := m["content"].(string)
	return strings.TrimSpace(s) == ""
}

func (u Usage) chat() map[string]any {
	in := u.prompt()
	return map[string]any{
		"prompt_tokens": in, "completion_tokens": u.Output, "total_tokens": in + u.Output,
		"prompt_tokens_details":     map[string]any{"cached_tokens": u.CacheRead, "cache_write_tokens": u.CacheWrite},
		"completion_tokens_details": map[string]any{"reasoning_tokens": u.Reasoning},
	}
}

type chatDecoder struct {
	started  bool
	tool     int
	toolID   string
	toolName string
	choice   string
	prompt   meter.PromptCount
	// external: Open-source models and MiniMax Chat emit leading <think>...</think> blocks inline in content.
	lead         string
	thought      bool
	thoughtClose string
	past         bool
	code         mdCode
	activeJSON   chatJSONTracker
	pendingTools map[int]*pendingChatTool
	pendingOrder []int
	pendingBytes int
	strBuf       []byte
}

const (
	maxPendingChatToolIDBytes     = 512
	maxPendingChatToolNameBytes   = 256
	maxPendingChatToolBytes       = 64 << 10
	maxPendingChatToolsTotalBytes = 256 << 10
	maxPendingChatToolCount       = 64
)

type pendingChatTool struct {
	idx  int
	id   string
	name string
	args strings.Builder
}

type chatJSONTracker struct {
	started bool
	depth   int
	inStr   bool
	esc     bool
}

func (t *chatJSONTracker) reset() {
	*t = chatJSONTracker{}
}

func (t *chatJSONTracker) feed(s string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if t.inStr {
			if t.esc {
				t.esc = false
				continue
			}
			switch c {
			case '\\':
				t.esc = true
			case '"':
				t.inStr = false
			}
			continue
		}
		switch c {
		case ' ', '\t', '\r', '\n':
		case '"':
			t.started = true
			t.inStr = true
		case '{', '[':
			t.started = true
			t.depth++
		case '}', ']':
			t.started = true
			if t.depth > 0 {
				t.depth--
			}
		default:
			t.started = true
		}
	}
}

func (t *chatJSONTracker) incomplete() bool {
	return !t.started || t.depth > 0 || t.inStr
}

type mdCode struct {
	span    int
	fence   int
	fenceCh byte
	mid     bool
}

func (m *mdCode) find(s, closeTag string, last bool) (at, hold int) {
	i := 0
	for i < len(s) {
		if m.span == 0 && m.fence == 0 && strings.HasPrefix(s[i:], closeTag) {
			return i, 0
		}
		if !last && m.span == 0 && m.fence == 0 && len(s)-i < len(closeTag) && strings.HasPrefix(closeTag, s[i:]) {
			return -1, len(s) - i
		}
		c := s[i]
		switch {
		case c == '\n':
			m.span, m.mid = 0, false
			i++
		case c == '`' || (c == '~' && !m.mid && m.span == 0):
			k := i
			for k < len(s) && s[k] == c {
				k++
			}
			if !last && k == len(s) {
				return -1, len(s) - i
			}
			n := k - i
			switch {
			case m.fence > 0:
				if !m.mid && c == m.fenceCh && n >= m.fence {
					m.fence, m.fenceCh = 0, 0
				}
				m.mid = true
			case m.span > 0:
				if c == '`' && n == m.span {
					m.span = 0
				}
				m.mid = true
			case !m.mid && n >= 3:
				m.fence, m.fenceCh, m.mid = n, c, true
			case c == '`':
				m.span, m.mid = n, true
			default:
				m.mid = true
			}
			i = k
		default:
			if c != ' ' && c != '\t' && c != '\r' {
				m.mid = true
			}
			i++
		}
	}
	return -1, 0
}

const leadSpace = " \t\r\n"

var thoughtTags = map[string]string{"<thought>": "</thought>", "<thinking>": "</thinking>", "<think>": "</think>"}

func (d *chatDecoder) text(s string, emit func(Event)) {
	if !d.past && !d.thought {
		d.lead += s
		lead := strings.TrimLeft(d.lead, leadSpace)
		for open := range thoughtTags {
			if len(lead) < len(open) && strings.HasPrefix(open, lead) {
				return
			}
		}
		open := ""
		for o := range thoughtTags {
			if strings.HasPrefix(lead, o) {
				open = o
			}
		}
		if open == "" {
			d.past = true
			s, d.lead = d.lead, ""
			emit(Event{Kind: KText, Text: s})
			return
		}
		s, d.lead, d.thought, d.thoughtClose, d.code = strings.TrimPrefix(lead, open), "", true, thoughtTags[open], mdCode{}
	}
	thoughtClose := d.thoughtClose
	if d.thought {
		s = d.lead + s
		d.lead = ""
		if at, hold := d.code.find(s, thoughtClose, false); at >= 0 {
			if at > 0 {
				emit(Event{Kind: KThink, Text: s[:at]})
			}
			d.thought, d.past, d.code = false, true, mdCode{}
			s = strings.TrimLeft(s[at+len(thoughtClose):], "\n")
		} else {
			if t := s[:len(s)-hold]; t != "" {
				emit(Event{Kind: KThink, Text: t})
			}
			d.lead = s[len(s)-hold:]
			return
		}
	}
	if s != "" {
		emit(Event{Kind: KText, Text: s})
	}
}

func (pt *pendingChatTool) byteSize() int {
	return len(pt.id) + len(pt.name) + pt.args.Len()
}

func (d *chatDecoder) clearPendingTools() {
	for idx, pt := range d.pendingTools {
		pt.args.Reset()
		delete(d.pendingTools, idx)
	}
	d.pendingOrder = nil
	d.pendingBytes = 0
}

func (d *chatDecoder) failPending(emit func(Event)) {
	d.clearPendingTools()
	emit(Event{Kind: KError})
}

func (d *chatDecoder) bufferPendingTool(idx int, id, name, args string, emit func(Event)) bool {
	if len(id) > maxPendingChatToolIDBytes || len(name) > maxPendingChatToolNameBytes {
		d.failPending(emit)
		return false
	}
	if d.pendingTools == nil {
		d.pendingTools = map[int]*pendingChatTool{}
	}
	pt, exists := d.pendingTools[idx]
	addBytes := len(args)
	if !exists {
		if len(d.pendingTools) >= maxPendingChatToolCount {
			d.failPending(emit)
			return false
		}
		addBytes += len(id) + len(name)
		if addBytes > maxPendingChatToolBytes || d.pendingBytes+addBytes > maxPendingChatToolsTotalBytes {
			d.failPending(emit)
			return false
		}
		pt = &pendingChatTool{idx: idx, id: id, name: name}
		if args != "" {
			pt.args.WriteString(args)
		}
		d.pendingTools[idx] = pt
		d.pendingOrder = append(d.pendingOrder, idx)
		d.pendingBytes += addBytes
		return true
	}
	if id != "" && pt.id != "" && id != pt.id {
		d.failPending(emit)
		return false
	}
	if name != "" && pt.name != "" && name != pt.name {
		d.failPending(emit)
		return false
	}
	if pt.id == "" {
		addBytes += len(id)
	}
	if pt.name == "" {
		addBytes += len(name)
	}
	if pt.byteSize()+addBytes > maxPendingChatToolBytes || d.pendingBytes+addBytes > maxPendingChatToolsTotalBytes {
		d.failPending(emit)
		return false
	}
	if pt.id == "" && id != "" {
		pt.id = id
	}
	if pt.name == "" && name != "" {
		pt.name = name
	}
	if args != "" {
		pt.args.WriteString(args)
	}
	d.pendingBytes += addBytes
	return true
}

func (d *chatDecoder) emitPendingTool(pt *pendingChatTool, extraArgs string, emit func(Event)) {
	buffered := pt.args.String()
	d.pendingBytes -= pt.byteSize()
	if d.pendingBytes < 0 {
		d.pendingBytes = 0
	}
	pt.args.Reset()
	delete(d.pendingTools, pt.idx)
	for i, idx := range d.pendingOrder {
		if idx == pt.idx {
			d.pendingOrder = append(d.pendingOrder[:i], d.pendingOrder[i+1:]...)
			break
		}
	}
	d.tool, d.toolID, d.toolName = pt.idx, pt.id, pt.name
	d.activeJSON.reset()
	emit(Event{Kind: KToolStart, ID: pt.id, Name: pt.name})
	if buffered != "" {
		d.activeJSON.feed(buffered)
		emit(Event{Kind: KToolArgs, Text: buffered})
	}
	if extraArgs != "" {
		d.activeJSON.feed(extraArgs)
		emit(Event{Kind: KToolArgs, Text: extraArgs})
	}
}

func (d *chatDecoder) flushPendingTools(emit func(Event)) bool {
	if len(d.pendingTools) == 0 {
		return true
	}
	order := append([]int(nil), d.pendingOrder...)
	for _, idx := range order {
		pt := d.pendingTools[idx]
		if pt == nil {
			continue
		}
		if pt.name == "" {
			d.failPending(emit)
			return false
		}
	}
	for _, idx := range order {
		pt := d.pendingTools[idx]
		if pt == nil {
			continue
		}
		d.emitPendingTool(pt, "", emit)
	}
	return true
}

func (d *chatDecoder) end(emit func(Event)) {
	if d.lead != "" {
		if d.thought {
			s := d.lead
			d.lead = ""
			if at, _ := d.code.find(s, d.thoughtClose, true); at >= 0 {
				if at > 0 {
					emit(Event{Kind: KThink, Text: s[:at]})
				}
				d.thought, d.past, d.code = false, true, mdCode{}
				if tail := strings.TrimLeft(s[at+len(d.thoughtClose):], "\n"); tail != "" {
					emit(Event{Kind: KText, Text: tail})
				}
			} else {
				emit(Event{Kind: KThink, Text: s})
			}
		} else {
			emit(Event{Kind: KText, Text: d.lead})
			d.lead = ""
		}
	}
}

func (d *chatDecoder) decode(data string, emit func(Event)) error {
	_, err := d.decodeBytes([]byte(data), false, emit)
	return err
}

func (d *chatDecoder) decodeBytes(data []byte, borrow bool, emit func(Event)) (bool, error) {
	if bytes.Equal(bytes.TrimSpace(data), chatDoneBytes) {
		if !d.flushPendingTools(emit) {
			return true, nil
		}
		d.end(emit)
		return true, nil
	}
	if !d.started {
		return d.decodeFull(data, emit)
	}
	var topBuf [12]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(data, topBuf[:])
	if !ok {
		return false, nil
	}
	if overflow {
		return d.decodeFull(data, emit)
	}
	var choicesRaw, usageRaw, errorRaw []byte
	var hasChoices, hasFold bool
	for i := range n {
		f := topBuf[i]
		switch {
		case f.KeyEquals(data, "choices"):
			choicesRaw, hasChoices = f.ValRaw(data), true
		case f.KeyEquals(data, "usage"):
			usageRaw = f.ValRaw(data)
		case f.KeyEquals(data, "error"):
			errorRaw = f.ValRaw(data)
		case f.KeyEquals(data, "id") || f.KeyEquals(data, "model"):
			if v := f.ValRaw(data); !isJSONNull(v) && (len(v) < 2 || v[0] != '"') {
				hasFold = true
			}
		case fieldMayFold(data, f):
			if f.KeyEqualFold(data, "choices") || f.KeyEqualFold(data, "usage") ||
				f.KeyEqualFold(data, "error") || f.KeyEqualFold(data, "id") || f.KeyEqualFold(data, "model") {
				hasFold = true
			}
		}
	}
	if hasFold {
		return d.decodeFull(data, emit)
	}
	if len(errorRaw) > 0 && !isJSONNull(errorRaw) {
		return d.decodeFull(data, emit)
	}
	if len(usageRaw) > 0 && !isJSONNull(usageRaw) {
		return d.decodeFull(data, emit)
	}
	if !hasChoices || isJSONNull(choicesRaw) {
		return false, nil
	}
	var cSpans [1]wire.Span
	cn, cOver, cok := wire.ScanArraySpans(choicesRaw, cSpans[:])
	if !cok || cOver {
		return d.decodeFull(data, emit)
	}
	if cn == 0 {
		return false, nil
	}
	cRaw := choicesRaw[cSpans[0].Start:cSpans[0].End]
	if isJSONNull(cRaw) {
		return false, nil
	}
	var cBuf [8]wire.TopLevelField
	cfn, cfOver, cfok := wire.ScanTopLevelFields(cRaw, cBuf[:])
	if !cfok || cfOver {
		return d.decodeFull(data, emit)
	}
	var indexRaw, deltaRaw, finishRaw []byte
	var hasIndex, hasDelta, cFold bool
	for i := range cfn {
		f := cBuf[i]
		switch {
		case f.KeyEquals(cRaw, "index"):
			indexRaw, hasIndex = f.ValRaw(cRaw), true
		case f.KeyEquals(cRaw, "delta"):
			deltaRaw, hasDelta = f.ValRaw(cRaw), true
		case f.KeyEquals(cRaw, "finish_reason"):
			finishRaw = f.ValRaw(cRaw)
		case fieldMayFold(cRaw, f):
			if f.KeyEqualFold(cRaw, "index") || f.KeyEqualFold(cRaw, "delta") || f.KeyEqualFold(cRaw, "finish_reason") {
				cFold = true
			}
		}
	}
	if cFold {
		return d.decodeFull(data, emit)
	}
	if len(finishRaw) > 0 && !isJSONNull(finishRaw) && !wire.JSONStringEquals(finishRaw, "") {
		return d.decodeFull(data, emit)
	}
	if hasIndex && !isJSONNull(indexRaw) {
		if !isNonNegJSONInt(indexRaw) {
			return d.decodeFull(data, emit)
		}
		if d.choice == "" {
			d.choice = string(indexRaw)
		} else if string(indexRaw) != d.choice {
			return false, nil
		}
	}
	if !hasDelta || isJSONNull(deltaRaw) {
		return false, nil
	}
	var dlBuf [10]wire.TopLevelField
	dn, dOver, dok := wire.ScanTopLevelFields(deltaRaw, dlBuf[:])
	if !dok || dOver {
		return d.decodeFull(data, emit)
	}
	var contentRaw, rcRaw, rRaw, rtRaw, tcRaw []byte
	var hasContent, hasRC, hasR, hasRT, hasTC, dFold bool
	for i := range dn {
		f := dlBuf[i]
		switch {
		case f.KeyEquals(deltaRaw, "content"):
			contentRaw, hasContent = f.ValRaw(deltaRaw), true
		case f.KeyEquals(deltaRaw, "reasoning_content"):
			rcRaw, hasRC = f.ValRaw(deltaRaw), true
		case f.KeyEquals(deltaRaw, "reasoning"):
			rRaw, hasR = f.ValRaw(deltaRaw), true
		case f.KeyEquals(deltaRaw, "reasoning_text"):
			rtRaw, hasRT = f.ValRaw(deltaRaw), true
		case f.KeyEquals(deltaRaw, "tool_calls"):
			tcRaw, hasTC = f.ValRaw(deltaRaw), true
		case fieldMayFold(deltaRaw, f):
			if f.KeyEqualFold(deltaRaw, "content") || f.KeyEqualFold(deltaRaw, "reasoning_content") ||
				f.KeyEqualFold(deltaRaw, "reasoning") || f.KeyEqualFold(deltaRaw, "reasoning_text") ||
				f.KeyEqualFold(deltaRaw, "tool_calls") {
				dFold = true
			}
		}
	}
	if dFold {
		return d.decodeFull(data, emit)
	}
	if hasTC && !isJSONNull(tcRaw) && !isJSONEmptyArray(tcRaw) {
		return d.decodeFull(data, emit)
	}
	if hasRC && !isJSONNull(rcRaw) && (len(rcRaw) < 2 || rcRaw[0] != '"') {
		return d.decodeFull(data, emit)
	}
	if hasR && !isJSONNull(rRaw) && (len(rRaw) < 2 || rRaw[0] != '"') {
		return d.decodeFull(data, emit)
	}
	if hasRT && !isJSONNull(rtRaw) && (len(rtRaw) < 2 || rtRaw[0] != '"') {
		return d.decodeFull(data, emit)
	}
	if hasContent && !isJSONNull(contentRaw) && (len(contentRaw) < 2 || contentRaw[0] != '"') {
		return d.decodeFull(data, emit)
	}
	var thinkRaw []byte
	for _, cand := range [3][]byte{rcRaw, rRaw, rtRaw} {
		if len(cand) > 2 && cand[0] == '"' {
			thinkRaw = cand
			break
		}
	}
	if len(thinkRaw) > 0 {
		nextDst, txt, txtBuf, rawJSON, tok := decodeValidatedEventText(d.strBuf, thinkRaw, borrow)
		if !tok {
			return d.decodeFull(data, emit)
		}
		d.strBuf = nextDst
		if len(txtBuf) > 0 || txt != "" {
			emit(Event{Kind: KThink, Text: txt, textBuf: txtBuf, rawJSON: rawJSON})
		}
		d.strBuf = capScratch(d.strBuf)
	}
	if hasContent && len(contentRaw) > 2 && contentRaw[0] == '"' {
		if d.past && !d.thought {
			nextDst, txt, txtBuf, rawJSON, tok := decodeValidatedEventText(d.strBuf, contentRaw, borrow)
			if !tok {
				return d.decodeFull(data, emit)
			}
			d.strBuf = nextDst
			if len(txtBuf) > 0 || txt != "" {
				emit(Event{Kind: KText, Text: txt, textBuf: txtBuf, rawJSON: rawJSON})
			}
			d.strBuf = capScratch(d.strBuf)
		} else {
			nextDst, txt, _, _, tok := decodeValidatedEventText(d.strBuf, contentRaw, false)
			if !tok {
				return d.decodeFull(data, emit)
			}
			d.strBuf = nextDst
			if txt != "" {
				d.text(txt, emit)
			}
		}
	}
	return false, nil
}

func (d *chatDecoder) decodeFull(data []byte, emit func(Event)) (bool, error) {
	var ch struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Index json.RawMessage `json:"index"`
			Delta struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent string          `json:"reasoning_content"`
				Reasoning        string          `json:"reasoning"`
				ReasoningText    string          `json:"reasoning_text"`
				ToolCalls        []cToolCall     `json:"tool_calls"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *meter.ChatUsage `json:"usage"`
		Error json.RawMessage  `json:"error"`
	}
	if json.Unmarshal(data, &ch) != nil {
		return false, nil
	}
	if len(ch.Error) > 0 && string(ch.Error) != "null" {
		emit(Event{Kind: KError})
		return false, nil
	}
	if !d.started {
		d.started, d.tool = true, -1
		emit(Event{Kind: KStart, MsgID: ch.ID, Model: ch.Model})
	}
	for _, c := range ch.Choices {
		if index, ok := chatChoiceIndex(c.Index); ok {
			if d.choice == "" {
				d.choice = index
			} else if index != d.choice {
				continue
			}
		}
		t := c.Delta.ReasoningContent
		if t == "" {
			t = c.Delta.Reasoning
		}
		if t == "" {
			t = c.Delta.ReasoningText
		}
		var content string
		if txt, think, ok := partsText(c.Delta.Content); ok {
			t += think
			content = txt
		} else {
			_ = json.Unmarshal(c.Delta.Content, &content)
		}
		if t != "" {
			emit(Event{Kind: KThink, Text: t})
		}
		if content != "" {
			d.text(content, emit)
		}
		if len(c.Delta.ToolCalls) > 0 {
			d.end(emit)
		}
		for i, tc := range c.Delta.ToolCalls {
			idx := i
			if tc.Index != nil {
				idx = *tc.Index
			}
			if pt, ok := d.pendingTools[idx]; ok {
				if d.tool < 0 && tc.Function.Name != "" {
					if !d.bufferPendingTool(idx, tc.ID, tc.Function.Name, "", emit) {
						return false, nil
					}
					d.emitPendingTool(pt, tc.Function.Arguments, emit)
					continue
				}
				if !d.bufferPendingTool(idx, tc.ID, tc.Function.Name, tc.Function.Arguments, emit) {
					return false, nil
				}
				continue
			}
			if d.tool >= 0 && idx != d.tool && tc.ID != "" && tc.ID == d.toolID && tc.Function.Name == d.toolName {
				d.tool = idx
			} else if idx != d.tool || (tc.ID != "" && tc.ID != d.toolID) {
				if tc.Function.Name == "" || (d.tool >= 0 && d.activeJSON.incomplete()) {
					if !d.bufferPendingTool(idx, tc.ID, tc.Function.Name, tc.Function.Arguments, emit) {
						return false, nil
					}
					continue
				}
				d.tool, d.toolID, d.toolName = idx, tc.ID, tc.Function.Name
				d.activeJSON.reset()
				emit(Event{Kind: KToolStart, ID: tc.ID, Name: tc.Function.Name})
			}
			if tc.Function.Arguments != "" {
				d.activeJSON.feed(tc.Function.Arguments)
				emit(Event{Kind: KToolArgs, Text: tc.Function.Arguments})
			}
		}
		if c.FinishReason != "" {
			if !d.flushPendingTools(emit) {
				return false, nil
			}
			d.end(emit)
			emit(Event{Kind: KStop, Stop: stopFromChat(c.FinishReason)})
		}
	}
	if ch.Usage != nil && (ch.Usage.PromptTokens > 0 || ch.Usage.CompletionTokens > 0) {
		u, hasInput := ch.Usage.Streamed(&d.prompt)
		emit(Event{Kind: KUsage, Usage: fromMeterUsage(u), hasInput: hasInput})
	}
	return false, nil
}

func partsText(raw json.RawMessage) (text, think string, ok bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return "", "", false
	}
	var parts []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking json.RawMessage `json:"thinking"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return "", "", false
	}
	var tb, kb strings.Builder
	for _, p := range parts {
		switch p.Type {
		case "text":
			tb.WriteString(p.Text)
		case "thinking":
			var s string
			if json.Unmarshal(p.Thinking, &s) == nil {
				kb.WriteString(s)
				continue
			}
			var inner []struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(p.Thinking, &inner)
			for _, in := range inner {
				kb.WriteString(in.Text)
			}
		}
	}
	return tb.String(), kb.String(), true
}

func chatChoiceIndex(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		raw = json.RawMessage(text)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return "", false
	}
	index, err := n.Int64()
	if err != nil {
		var f float64
		if json.Unmarshal(raw, &f) != nil || f < 0 || f != float64(int64(f)) {
			return "", false
		}
		index = int64(f)
	}
	if index < 0 {
		return "", false
	}
	return strconv.FormatInt(index, 10), true
}

func stopFromChat(s string) string {
	switch s {
	case "length":
		return "length"
	case "tool_calls", "function_call":
		return "tool"
	case "content_filter", "content-filter":
		return "filter"
	}
	return "stop"
}

func stopToChat(s string) string {
	switch s {
	case "length":
		return "length"
	case "tool":
		return "tool_calls"
	case "filter":
		return "content_filter"
	}
	return "stop"
}

func appendChatUsage(b []byte, u Usage) []byte {
	in := u.prompt()
	b = append(b, `{"completion_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Output), 10)
	b = append(b, `,"completion_tokens_details":{"reasoning_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Reasoning), 10)
	b = append(b, `},"prompt_tokens":`...)
	b = strconv.AppendInt(b, int64(in), 10)
	b = append(b, `,"prompt_tokens_details":{"cache_write_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheWrite), 10)
	b = append(b, `,"cached_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheRead), 10)
	b = append(b, `},"total_tokens":`...)
	b = strconv.AppendInt(b, int64(in+u.Output), 10)
	return append(b, '}')
}

type chatEncoder struct {
	w          *wire.SSEWriter
	clk        clock.Clock
	model      string
	id         string
	created    int64
	started    bool
	tool       int
	meta       streamMeta
	metaSuffix []byte
	chunkTail  []byte
	buf        []byte
}

func (e *chatEncoder) emitBuf(b []byte) {
	_ = e.w.EventBytes("", b)
	e.buf = capScratch(b)
}

func (e *chatEncoder) start(ev Event) {
	if e.started {
		return
	}
	e.started, e.tool = true, -1
	e.id, e.created = ev.MsgID, now(e.clk).Unix()
	if e.id == "" {
		e.id = "chatcmpl-" + newID()
	}
	if !strings.HasPrefix(e.id, "chatcmpl-") {
		e.id = "chatcmpl-" + e.id
	}
	if ev.Model != "" {
		e.model = ev.Model
	}
	ms := make([]byte, 0, 96+len(e.id)+len(e.model))
	ms = append(ms, `,"created":`...)
	ms = strconv.AppendInt(ms, e.created, 10)
	ms = append(ms, `,"id":`...)
	ms = appendJSONString(ms, e.id)
	ms = append(ms, `,"model":`...)
	ms = appendJSONString(ms, e.model)
	ms = append(ms, `,"object":"chat.completion.chunk"`...)
	e.metaSuffix = ms

	ct := make([]byte, 0, len(ms)+48)
	ct = append(ct, `,"finish_reason":null,"index":0}]`...)
	ct = append(ct, ms...)
	ct = append(ct, `,"usage":null}`...)
	e.chunkTail = ct

	b := append(e.buf[:0], `{"choices":[{"delta":{"content":"","role":"assistant"}`...)
	b = append(b, e.chunkTail...)
	e.emitBuf(b)
}

func (e *chatEncoder) event(ev Event) {
	if ev.Kind != KStart && !e.started {
		e.start(Event{})
	}
	switch ev.Kind {
	case KStart:
		e.start(ev)
	case KText:
		if ev.hasText() {
			b := append(e.buf[:0], `{"choices":[{"delta":{"content":`...)
			b = ev.appendJSONText(b)
			b = append(b, '}')
			b = append(b, e.chunkTail...)
			e.emitBuf(b)
		}
	case KThink:
		if ev.hasText() {
			b := append(e.buf[:0], `{"choices":[{"delta":{"reasoning_content":`...)
			b = ev.appendJSONText(b)
			b = append(b, '}')
			b = append(b, e.chunkTail...)
			e.emitBuf(b)
		}
	case KToolStart:
		e.tool++
		id := ev.ID
		if id == "" {
			id = "call_" + newID()
		}
		b := append(e.buf[:0], `{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"","name":`...)
		b = appendJSONString(b, ev.Name)
		b = append(b, `},"id":`...)
		b = appendJSONString(b, id)
		b = append(b, `,"index":`...)
		b = strconv.AppendInt(b, int64(e.tool), 10)
		b = append(b, `,"type":"function"}]}`...)
		b = append(b, e.chunkTail...)
		e.emitBuf(b)
	case KToolArgs:
		if e.tool >= 0 && ev.hasText() {
			b := append(e.buf[:0], `{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":`...)
			b = ev.appendJSONText(b)
			b = append(b, `},"index":`...)
			b = strconv.AppendInt(b, int64(e.tool), 10)
			b = append(b, `}]}`...)
			b = append(b, e.chunkTail...)
			e.emitBuf(b)
		}
	case KError:
		b := append(e.buf[:0], `{"error":{"message":`...)
		b = appendJSONString(b, errorEventText(ev))
		b = append(b, `,"type":"api_error"}}`...)
		e.emitBuf(b)
	}
	e.meta.add(ev)
}

func (e *chatEncoder) keepalive() { e.w.Comment("keepalive") }

func (e *chatEncoder) finish() {
	if !e.started {
		e.start(Event{})
	}
	b := append(e.buf[:0], `{"choices":[{"delta":{},"finish_reason":`...)
	b = appendJSONString(b, stopToChat(e.meta.finalStop()))
	b = append(b, `,"index":0}]`...)
	b = append(b, e.metaSuffix...)
	b = append(b, `,"usage":null}`...)
	e.emitBuf(b)

	b = append(e.buf[:0], `{"choices":[]`...)
	b = append(b, e.metaSuffix...)
	b = append(b, `,"usage":`...)
	b = appendChatUsage(b, e.meta.usage)
	b = append(b, '}')
	e.emitBuf(b)

	_ = e.w.EventBytes("", chatDoneBytes)
}

func renderChat(res Result, model string, clk clock.Clock) []byte {
	msg := map[string]any{"role": "assistant", "content": nil}
	var calls []map[string]any
	var think, content strings.Builder
	hasContent := false
	for _, p := range res.Parts {
		switch p.Kind {
		case Text:
			hasContent = true
			content.WriteString(p.Text)
		case Thinking:
			think.WriteString(p.Text)
		case ToolCall:
			id := p.ID
			if id == "" {
				id = "call_" + newID()
			}
			calls = append(calls, map[string]any{
				"id": id, "type": "function",
				"function": map[string]any{"name": p.Name, "arguments": argsString(p)},
			})
		}
	}
	if hasContent {
		msg["content"] = content.String()
	}
	if len(calls) > 0 {
		msg["tool_calls"] = calls
	}
	if think.Len() > 0 {
		msg["reasoning_content"] = think.String()
	}
	id := res.ID
	if id == "" {
		id = newID()
	}
	if !strings.HasPrefix(id, "chatcmpl-") {
		id = "chatcmpl-" + id
	}
	if res.Model != "" {
		model = res.Model
	}
	return marshal(map[string]any{
		"id": id, "object": "chat.completion", "created": now(clk).Unix(), "model": model,
		"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": stopToChat(res.Stop)}},
		"usage":   res.Usage.chat(),
	})
}
