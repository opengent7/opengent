// 来源：yetone/magpie internal/gateway/anthropic.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。
// OpenGent 改动（D-078）：只保留跨协议编解码——parseAnthropic、buildAnthropic（anthropicBody）、anthropicDecoder /
// decodeAnthropic、anthropicEncoder、renderAnthropic 与工具调用 ID 编码；去掉直通路径上的正文改写（thinking 关闭、
// 自适应 thinking、采样参数、按上游错误正文学习等）、redacted_thinking、网页搜索、auto mode 安全审查与 fast 模式；
// 解析错误改为固定哨兵错误（不带 JSON 解码器的错误文本）；错误事件不读取、不回显上游的 error.message / error.type；
// 合入 91e814672（blocksCallsLast）与 fee33668d / 7a9c40413（PDF document 转换）。

package translate

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// Anthropic Messages

type aSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type aBlock struct {
	Type string `json:"type"`
	// text
	Text string `json:"text,omitempty"`
	// image
	Source *aSource `json:"source,omitempty"`
	// tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
	// tool_result
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	// thinking
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	// a prompt-cache breakpoint: the prompt up to here is cached
	CacheControl map[string]string `json:"cache_control,omitempty"`
}

// MarshalJSON writes a thinking block's text even when it is empty.
// Messages requires the field: a signed block with no text sent without it
// is refused (#1447). Every other block keeps its omitempty fields.
func (b aBlock) MarshalJSON() ([]byte, error) {
	type plain aBlock
	if b.Type != "thinking" {
		return json.Marshal(plain(b))
	}
	return json.Marshal(struct {
		plain
		Thinking string `json:"thinking"`
	}{plain(b), b.Thinking})
}

// ephemeral marks a prompt-cache breakpoint.
func ephemeral() map[string]string { return map[string]string{"type": "ephemeral"} }

type aRequest struct {
	Model    string          `json:"model"`
	System   json.RawMessage `json:"system,omitempty"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Type        string          `json:"type,omitempty"`
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		InputSchema json.RawMessage `json:"input_schema,omitempty"`
	} `json:"tools,omitempty"`
	ToolChoice *struct {
		Type                   string `json:"type"`
		Name                   string `json:"name,omitempty"`
		DisableParallelToolUse bool   `json:"disable_parallel_tool_use,omitempty"`
	} `json:"tool_choice,omitempty"`
	MaxTokens     int      `json:"max_tokens"`
	Temperature   *float64 `json:"temperature,omitempty"`
	TopP          *float64 `json:"top_p,omitempty"`
	StopSequences []string `json:"stop_sequences,omitempty"`
	Stream        bool     `json:"stream,omitempty"`
	Thinking      *struct {
		Type         string `json:"type"`
		BudgetTokens int    `json:"budget_tokens,omitempty"`
	} `json:"thinking,omitempty"`
	OutputConfig *struct {
		Effort string `json:"effort,omitempty"`
		Format *struct {
			Type   string          `json:"type"`
			Schema json.RawMessage `json:"schema"`
		} `json:"format,omitempty"`
	} `json:"output_config,omitempty"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

type aMessage struct {
	Role    string   `json:"role"`
	Content []aBlock `json:"content"`
}

func parseAnthropic(body []byte) (*Request, error) {
	var a aRequest
	if json.Unmarshal(body, &a) != nil {
		return nil, ErrInvalidRequest
	}
	r := &Request{
		Model: a.Model, System: stringOrText(a.System), MaxTokens: a.MaxTokens,
		Temp: a.Temperature, TopP: a.TopP, Stop: a.StopSequences, Stream: a.Stream,
	}
	if len(a.Metadata) > 0 && string(a.Metadata) != "null" {
		r.Metadata = a.Metadata
	}
	if oc := a.OutputConfig; oc != nil && oc.Format != nil && oc.Format.Type == "json_schema" && len(oc.Format.Schema) > 0 {
		r.Format = &Format{Type: "json_schema", Name: formatName, Schema: oc.Format.Schema}
	}
	for _, m := range a.Messages {
		msg := Message{Role: m.Role}
		var s string
		if json.Unmarshal(m.Content, &s) == nil {
			if s != "" {
				msg.Parts = append(msg.Parts, Part{Kind: Text, Text: s})
			}
		} else {
			var blocks []aBlock
			if json.Unmarshal(m.Content, &blocks) != nil {
				return nil, ErrInvalidRequest
			}
			for _, b := range blocks {
				switch b.Type {
				case "text":
					msg.Parts = append(msg.Parts, Part{Kind: Text, Text: b.Text})
				case "image":
					if b.Source != nil {
						msg.Parts = append(msg.Parts, Part{Kind: Image, MediaType: b.Source.MediaType, Data: b.Source.Data, URL: b.Source.URL})
					}
				case "document":
					// PDF 或文本 document 保留到中间表示（fee33668d / 7a9c40413）
					switch {
					case b.Source == nil:
					case b.Source.Type == "text":
						msg.Parts = append(msg.Parts, Part{Kind: Text, Text: b.Source.Data})
					case b.Source.Type == "base64" && b.Source.Data != "":
						msg.Parts = append(msg.Parts, Part{Kind: File, MediaType: b.Source.MediaType, Data: b.Source.Data})
					case b.Source.URL != "":
						msg.Parts = append(msg.Parts, Part{Kind: File, MediaType: b.Source.MediaType, URL: b.Source.URL})
					}
				case "tool_use":
					msg.Parts = append(msg.Parts, Part{Kind: ToolCall, ID: anthropicInID(b.ID), Name: b.Name, Args: b.Input})
				case "tool_result":
					out, images := toolOutput(b.Content)
					msg.Parts = append(msg.Parts, Part{Kind: ToolResult, CallID: anthropicInID(b.ToolUseID), Text: out, Images: images, IsError: b.IsError})
				case "thinking":
					msg.Parts = append(msg.Parts, Part{Kind: Thinking, Text: b.Thinking, Signature: b.Signature})
				}
				// redacted_thinking is sealed for Anthropic's own API: nothing to another one (#1445)
			}
		}
		r.Messages = append(r.Messages, msg)
	}
	for _, t := range a.Tools {
		if t.Type != "" && t.Type != "custom" && len(t.InputSchema) == 0 {
			continue // server-side tools mean nothing elsewhere
		}
		if t.Name == "DeferredToolPlaceholder" {
			// only keeps Anthropic's deferred loading on; never to be called
			continue
		}
		r.Tools = append(r.Tools, Tool{Name: t.Name, Description: t.Description, Schema: t.InputSchema})
	}
	if tc := a.ToolChoice; tc != nil {
		switch tc.Type {
		case "auto", "none":
			r.ToolChoice = tc.Type
		case "any":
			r.ToolChoice = "required"
		case "tool":
			r.ToolChoice = "name:" + tc.Name
		}
		if tc.DisableParallelToolUse {
			f := false
			r.Parallel = &f
		}
	}
	// output_config's effort sets how hard the model thinks only when it
	// was asked to think; between_tools is Sonnet 5.5's thinking off (#1454)
	if th := a.Thinking; th != nil && (th.Type == "disabled" || th.Type == "between_tools") {
		r.ThinkOff = true
	} else if th != nil && (th.Type == "enabled" || th.Type == "adaptive") {
		r.Thinking = true
		r.Effort = effortOfBudget(th.BudgetTokens)
		if oc := a.OutputConfig; oc != nil {
			if e := effortOf(oc.Effort); e != "" {
				r.Effort = e
			}
		}
	}
	return r, nil
}

// claudeVersion finds the family's version in a Claude model id however a
// relay spells it: claude-opus-4-6, claude-opus-5, anthropic.claude-sonnet-4.6-v1,
// a relay's opus-5.5, claude-fable-5-1, or the old order, claude-3-7-sonnet.
var claudeVersion = regexp.MustCompile(`(?:^|[^a-z0-9])(?:claude-)?(?:opus|sonnet|haiku|fable|mythos)-(\d{1,2})(?:[-.](\d{1,2}))?(?:[^0-9]|$)|claude-(\d+)(?:[-.](\d))?-(?:opus|sonnet|haiku)`)

// adaptiveOnly is a Claude model from 4.6 on, which thinks adaptively and
// refuses thinking.type=enabled with a budget, so how hard it thinks goes in
// output_config.effort.
func adaptiveOnly(model string) bool {
	major, minor, ok := claudeVersionOf(model)
	return ok && (major > 4 || major == 4 && minor >= 6)
}

// claudeVersionOf is a Claude model's version as claudeVersion reads it;
// ok is false for a model it doesn't read as a Claude.
func claudeVersionOf(model string) (major, minor int, ok bool) {
	m := claudeVersion.FindStringSubmatch(strings.ToLower(model))
	if m == nil {
		return 0, 0, false
	}
	v := m[1:3]
	if m[3] != "" {
		v = m[3:5]
	}
	major, _ = strconv.Atoi(v[0])
	minor, _ = strconv.Atoi(v[1])
	return major, minor, true
}

// effortInOutputConfig is a model that takes how hard it thinks from
// output_config.effort, beside thinking turned on: Z.ai's GLM-5.2 and
// GLM-5.3 on their Anthropic endpoints.
var effortInOutputConfig = regexp.MustCompile(`(?i)glm-5\.[23](?:$|[-.:/\[])`)

// imageBlock is an image as an Anthropic block: inline, or by its URL.
func imageBlock(p Part) aBlock {
	b := aBlock{Type: "image", Source: &aSource{}}
	if p.URL != "" && p.Data == "" {
		b.Source.Type, b.Source.URL = "url", p.URL
	} else {
		b.Source.Type, b.Source.MediaType, b.Source.Data = "base64", p.MediaType, p.Data
	}
	return b
}

// buildAnthropic renders a request for an Anthropic-style upstream.
func buildAnthropic(r *Request, model string) []byte {
	if r.Format != nil && r.Format.schema() == nil {
		// output_config.format takes a schema only: any JSON object is asked for in words
		r = r.inSystem()
	}
	var msgs []aMessage
	push := func(role string, blocks []aBlock) {
		if len(blocks) == 0 {
			return
		}
		if n := len(msgs); n > 0 && msgs[n-1].Role == role {
			msgs[n-1].Content = append(msgs[n-1].Content, blocks...)
			return
		}
		msgs = append(msgs, aMessage{Role: role, Content: blocks})
	}
	for _, m := range r.Messages {
		var results, rest []aBlock
		for _, p := range m.Parts {
			switch p.Kind {
			case Text:
				if strings.TrimSpace(p.Text) != "" {
					rest = append(rest, aBlock{Type: "text", Text: p.Text})
				}
			case File:
				if p.MediaType == "application/pdf" && p.Data != "" {
					// Anthropic base64 document 仅支持 PDF（7a9c40413）
					rest = append(rest, aBlock{Type: "document", Source: &aSource{Type: "base64", MediaType: p.MediaType, Data: p.Data}})
				} else {
					rest = append(rest, aBlock{Type: "text", Text: attachmentText(p)})
				}
			case Image:
				rest = append(rest, imageBlock(p))
			case ToolCall:
				// Anthropic takes a tool_use id only of [A-Za-z0-9_-]:
				// another vendor's call goes as anthropicOutID makes it, its result named the same
				rest = append(rest, aBlock{Type: "tool_use", ID: anthropicOutID(p.ID), Name: p.Name, Input: argsOf(p)})
			case ToolResult:
				c, _ := json.Marshal(p.Text)
				if len(p.Images) > 0 {
					// a tool_result holds images beside its text
					var blocks []aBlock
					if strings.TrimSpace(p.Text) != "" {
						blocks = append(blocks, aBlock{Type: "text", Text: p.Text})
					}
					for _, im := range p.Images {
						blocks = append(blocks, imageBlock(im))
					}
					c, _ = json.Marshal(blocks)
				}
				results = append(results, aBlock{Type: "tool_result", ToolUseID: anthropicOutID(p.CallID), Content: c, IsError: p.IsError})
			case Thinking:
				// only Anthropic's own signed thinking goes back; another API's reasoning is nothing to it
				if p.Signature != "" {
					rest = append(rest, aBlock{Type: "thinking", Thinking: p.Text, Signature: p.Signature})
				}
			}
		}
		role := m.Role
		if role != "assistant" {
			role = "user"
		}
		push(role, append(results, rest...))
	}
	msgs = pairToolBlocks(msgs)
	// Anthropic caches a prompt only up to a block marked for it, which a
	// request from another API never has: the conversation so far is marked
	// at its last block, so the next turn, which only adds to it, reads it
	// from the cache; thinking can't be marked.
	if n := len(msgs); n > 0 {
		c := msgs[n-1].Content
		for i := len(c) - 1; i >= 0; i-- {
			if c[i].Type != "thinking" {
				c[i].CacheControl = ephemeral()
				break
			}
		}
	}
	out := map[string]any{"model": model, "messages": msgs, "stream": r.Stream}
	if r.System != "" {
		// the tools and system prompt, the same every turn, are cached apart from the conversation
		out["system"] = []aBlock{{Type: "text", Text: r.System, CacheControl: ephemeral()}}
	}
	maxTokens := r.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 16384
	}
	// OpenGent: the effort a model takes in output_config.effort is its
	// family's (effort.go); one it doesn't take is never sent
	fam := anthropicEffortFamily(model)
	effort, thinkOff := r.Effort, r.ThinkOff
	if thinkOff && fam != nil && fam.alwaysThinks {
		// a model that always thinks can't be turned off: it is asked to think least
		effort, thinkOff = fam.levels[0], false
	}
	if fam != nil {
		// the thinking budget follows the level sent, not the one asked
		effort = fam.fit(effort, r.EffortRoundDown)
	}
	// a client that turned reasoning off is sent thinking off, not a low budget (#1636)
	think := (r.Thinking || effort != "") && !thinkOff
	if thinkOff {
		out["thinking"] = map[string]any{"type": "disabled"}
	}
	if think && adaptiveOnly(model) {
		// Opus 4.7 and later leave the thinking text out unless asked
		// (display "omitted" by default), and a Chat or Responses client
		// that asked to reason would see none of it
		out["thinking"] = map[string]any{"type": "adaptive", "display": "summarized"}
		if effort != "" && fam != nil {
			out["output_config"] = map[string]any{"effort": effort}
		}
	} else if budget := budgetOf(effort); think && (r.MaxTokens <= 0 || r.MaxTokens > 2048) {
		if r.MaxTokens > 0 {
			// the client's cap is what the model can write: the budget fits
			// under it, leaving room for the answer
			budget = min(budget, maxTokens-1024)
		} else if maxTokens < budget+4096 {
			maxTokens = budget + 4096
		}
		out["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
		if effort != "" && fam != nil {
			out["output_config"] = map[string]any{"effort": effort}
		}
	} else if r.Temp != nil {
		out["temperature"] = *r.Temp
	} else if r.TopP != nil {
		out["top_p"] = *r.TopP
	}
	if s := r.Format.schema(); len(s) > 0 {
		oc, _ := out["output_config"].(map[string]any)
		if oc == nil {
			oc = map[string]any{}
		}
		oc["format"] = map[string]any{"type": "json_schema", "schema": s}
		out["output_config"] = oc
	}
	out["max_tokens"] = maxTokens
	if len(r.Stop) > 0 {
		out["stop_sequences"] = r.Stop
	}
	if len(r.Metadata) > 0 {
		out["metadata"] = r.Metadata
	}
	if len(r.Tools) > 0 {
		var tools []map[string]any
		for _, t := range r.Tools {
			schema := t.Schema
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			} else {
				schema = objectSchema(schema)
			}
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": schema})
		}
		if r.System == "" {
			tools[len(tools)-1]["cache_control"] = ephemeral()
		}
		out["tools"] = tools
		var tc map[string]any
		switch {
		case r.ToolChoice == "auto" || r.ToolChoice == "":
			if r.Parallel != nil && !*r.Parallel {
				tc = map[string]any{"type": "auto"}
			}
		case r.ToolChoice == "required":
			tc = map[string]any{"type": "any"}
		case r.ToolChoice == "none":
			tc = map[string]any{"type": "none"}
		case strings.HasPrefix(r.ToolChoice, "name:"):
			tc = map[string]any{"type": "tool", "name": strings.TrimPrefix(r.ToolChoice, "name:")}
		}
		if tc != nil {
			if r.Parallel != nil && !*r.Parallel && tc["type"] != "none" {
				tc["disable_parallel_tool_use"] = true
			}
			out["tool_choice"] = tc
		}
	}
	return marshal(out)
}

// anthropicDecoder leaves out the blocks of Anthropic's own server tools —
// a web search it ran — whose input is no call of the client's. A
// tool_use block whose start carries its whole input, as a relay in front
// of another vendor's model may send it with no input_json_delta after,
// keeps that input; Anthropic's own start has an empty one, its deltas after.
type anthropicDecoder struct {
	server map[int]bool
	whole  map[int]bool // the tool_use blocks whose start carried their input
}

func newAnthropicDecoder() *anthropicDecoder {
	return &anthropicDecoder{server: map[int]bool{}, whole: map[int]bool{}}
}

func (d *anthropicDecoder) decode(data string, emit func(Event)) error {
	var ev struct {
		Type         string `json:"type"`
		Index        int    `json:"index"`
		ContentBlock struct {
			Type  string          `json:"type"`
			Input json.RawMessage `json:"input"`
		} `json:"content_block"`
		Delta struct {
			Type string `json:"type"`
		} `json:"delta"`
	}
	if json.Unmarshal([]byte(data), &ev) == nil {
		switch ev.Type {
		case "content_block_start":
			d.server[ev.Index] = ev.ContentBlock.Type == "server_tool_use" || ev.ContentBlock.Type == "web_search_tool_result"
			d.whole[ev.Index] = false
			if ev.ContentBlock.Type == "tool_use" && fullInput(ev.ContentBlock.Input) {
				if err := decodeAnthropic(data, emit); err != nil {
					return err
				}
				d.whole[ev.Index] = true
				emit(Event{Kind: KToolArgs, Text: string(ev.ContentBlock.Input)})
				return nil
			}
			if d.server[ev.Index] {
				return nil
			}
		case "content_block_delta", "content_block_stop":
			if d.server[ev.Index] {
				return nil
			}
			if d.whole[ev.Index] && ev.Delta.Type == "input_json_delta" {
				return nil // the input came whole already
			}
		}
	}
	return decodeAnthropic(data, emit)
}

// fullInput says whether a tool_use start's input is the call's own: an
// object with something in it.
func fullInput(in json.RawMessage) bool {
	var m map[string]any
	return json.Unmarshal(in, &m) == nil && len(m) > 0
}

// decodeAnthropic turns an Anthropic event stream into events.
func decodeAnthropic(data string, emit func(Event)) error {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage aUsage `json:"usage"`
		} `json:"message"`
		Index        int `json:"index"`
		ContentBlock struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
			Text string `json:"text"`
			// thinking
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			PartialJSON string `json:"partial_json"`
			Thinking    string `json:"thinking"`
			Signature   string `json:"signature"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage aUsage `json:"usage"`
	}
	if json.Unmarshal([]byte(data), &ev) != nil {
		return nil // keep going: pings and unknown shapes are harmless
	}
	switch ev.Type {
	case "message_start":
		emit(Event{Kind: KStart, MsgID: ev.Message.ID, Model: ev.Message.Model, Usage: ev.Message.Usage.usage()})
	case "content_block_start":
		switch ev.ContentBlock.Type {
		case "tool_use":
			emit(Event{Kind: KToolStart, ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name})
		case "text":
			if ev.ContentBlock.Text != "" {
				emit(Event{Kind: KText, Text: ev.ContentBlock.Text})
			}
		case "thinking":
			// a block of its own, even signed with no text in it (#1445)
			emit(Event{Kind: KThinkStart})
			if ev.ContentBlock.Thinking != "" {
				emit(Event{Kind: KThink, Text: ev.ContentBlock.Thinking})
			}
			if ev.ContentBlock.Signature != "" {
				emit(Event{Kind: KSig, Text: ev.ContentBlock.Signature})
			}
		}
	case "content_block_delta":
		switch ev.Delta.Type {
		case "text_delta":
			emit(Event{Kind: KText, Text: ev.Delta.Text})
		case "input_json_delta":
			emit(Event{Kind: KToolArgs, Text: ev.Delta.PartialJSON})
		case "thinking_delta":
			emit(Event{Kind: KThink, Text: ev.Delta.Thinking})
		case "signature_delta":
			emit(Event{Kind: KSig, Text: ev.Delta.Signature})
		}
	case "message_delta":
		if ev.Delta.StopReason != "" {
			emit(Event{Kind: KStop, Stop: stopFromAnthropic(ev.Delta.StopReason)})
		}
		emit(Event{Kind: KUsage, Usage: ev.Usage.usage()})
	case "error":
		// OpenGent: the upstream's error text and type are not read (D-078)
		emit(Event{Kind: KError})
	}
	return nil
}

type aUsage struct {
	InputTokens              int             `json:"input_tokens"`
	OutputTokens             int             `json:"output_tokens"`
	CacheReadInputTokens     int             `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int             `json:"cache_creation_input_tokens"`
	CacheCreation            *aCacheCreation `json:"cache_creation,omitempty"`
}

type aCacheCreation struct {
	Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
}

func (u aUsage) usage() Usage {
	out := Usage{Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens}
	if c := u.CacheCreation; c != nil {
		out.CacheWrite = max(out.CacheWrite, c.Ephemeral5m+c.Ephemeral1h)
		out.CacheWrite1h = c.Ephemeral1h
	}
	return out
}

// anthropic is the usage as Anthropic says it, the cache writes split by
// how long they are kept where some were for an hour.
func (u Usage) anthropic() aUsage {
	out := aUsage{InputTokens: u.Input, OutputTokens: u.Output, CacheReadInputTokens: u.CacheRead, CacheCreationInputTokens: u.CacheWrite}
	if h := min(u.CacheWrite1h, u.CacheWrite); h > 0 {
		out.CacheCreation = &aCacheCreation{Ephemeral5m: u.CacheWrite - h, Ephemeral1h: h}
	}
	return out
}

func stopFromAnthropic(s string) string {
	switch s {
	case "max_tokens", "model_context_window_exceeded":
		// the second is Claude 4.5+ running into its context window
		// before max_tokens: the reply is cut short all the same
		return "length"
	case "tool_use",
		// an Anthropic-shaped relay in front of another vendor's model,
		// passing on OpenAI's reasons as they came
		"tool_calls", "function_call":
		return "tool"
	case "length":
		return "length"
	case "refusal", "content_filter":
		return "filter"
	}
	return "stop"
}

func stopToAnthropic(s string) string {
	switch s {
	case "length":
		return "max_tokens"
	case "tool":
		return "tool_use"
	case "filter":
		return "refusal"
	}
	return "end_turn"
}

// anthropicEncoder writes events as an Anthropic event stream.
type anthropicEncoder struct {
	id    string
	w     *wire.SSEWriter
	model string
	index int
	open  Kind // kind of the open content block, "" when none
	args  bool // the open tool block got arguments
	// fresh: a thinking block began upstream (KThinkStart), to be opened
	// apart from the one open with what it says first
	fresh   bool
	started bool
	col     collector
}

// anthropicID is a reply's id as Anthropic's API gives one, msg_…: an
// OpenAI-shaped upstream's chatcmpl-… reads as a built-in's does.
func anthropicID(id string) string {
	if id == "" {
		return "msg_" + newID()
	}
	if strings.HasPrefix(id, "msg_") {
		return id
	}
	return "msg_" + strings.TrimPrefix(id, "chatcmpl-")
}

// Anthropic's Messages API, and Claude Code with it, takes a tool_use id
// only of [A-Za-z0-9_-] (#1304). Other vendors' ids can have another
// character, so a call's id goes to an Anthropic client as anthropicOutID
// makes it, and an id that comes back in the client's request is turned
// back by anthropicInID, so the upstream that made the call gets its own
// id on the next turn. An id that is already safe goes both ways byte for byte.
const anthropicIDMark = "mp_"

func anthropicOutID(id string) string {
	if id == "" {
		return id
	}
	return safeCallID(anthropicIDMark, id)
}

func anthropicInID(id string) string { return rawCallID(anthropicIDMark, id) }

// safeCallID is id as one of [A-Za-z0-9_-] only: an id with another
// character, or one beginning with mark, is mark and its base64url, which
// rawCallID turns back; any other id is itself. It keeps no state.
func safeCallID(mark, id string) string {
	if safeIDChars.MatchString(id) && !strings.HasPrefix(id, mark) {
		return id
	}
	return mark + base64.RawURLEncoding.EncodeToString([]byte(id))
}

// rawCallID is the id safeCallID was given for id, or id itself when
// safeCallID didn't make it.
func rawCallID(mark, id string) string {
	if !strings.HasPrefix(id, mark) || !safeIDChars.MatchString(id) {
		return id
	}
	raw, err := base64.RawURLEncoding.DecodeString(id[len(mark):])
	if err != nil || len(raw) == 0 || !utf8.Valid(raw) || safeCallID(mark, string(raw)) != id {
		return id
	}
	return string(raw)
}

var safeIDChars = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (e *anthropicEncoder) start(ev Event) {
	if e.started {
		return
	}
	e.started = true
	id := anthropicID(ev.MsgID)
	e.id = id
	model := ev.Model
	if model == "" {
		model = e.model
	}
	e.w.Event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": id, "type": "message", "role": "assistant", "model": model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": ev.Usage.anthropic(),
	}})
}

func (e *anthropicEncoder) close() {
	if e.open == "" {
		return
	}
	if e.open == ToolCall && !e.args {
		e.w.Event("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": e.index,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": "{}"},
		})
	}
	e.w.Event("content_block_stop", map[string]any{"type": "content_block_stop", "index": e.index})
	e.index++
	e.open = ""
}

func (e *anthropicEncoder) openBlock(k Kind, block map[string]any) {
	if e.open == k && k != ToolCall {
		return
	}
	e.close()
	e.args, e.fresh = false, false
	block["type"] = map[Kind]string{Text: "text", Thinking: "thinking", ToolCall: "tool_use"}[k]
	e.w.Event("content_block_start", map[string]any{"type": "content_block_start", "index": e.index, "content_block": block})
	e.open = k
}

// thinking makes the open block a thinking block: the one open, unless a
// new one has begun since (KThinkStart).
func (e *anthropicEncoder) thinking() {
	if e.fresh {
		e.close()
		e.fresh = false
	}
	e.openBlock(Thinking, map[string]any{"thinking": ""})
}

func (e *anthropicEncoder) delta(d map[string]any) {
	e.w.Event("content_block_delta", map[string]any{"type": "content_block_delta", "index": e.index, "delta": d})
}

func (e *anthropicEncoder) event(ev Event) {
	if ev.Kind != KStart && !e.started {
		e.start(Event{})
	}
	switch ev.Kind {
	case KStart:
		e.start(ev)
	case KText:
		if ev.Text == "" {
			return
		}
		e.openBlock(Text, map[string]any{"text": ""})
		e.delta(map[string]any{"type": "text_delta", "text": ev.Text})
	case KThinkStart:
		// opened with what it says first: one that says nothing isn't
		e.fresh = true
		e.col.add(ev)
		return
	case KThink:
		if ev.Text == "" {
			return
		}
		e.thinking()
		e.delta(map[string]any{"type": "thinking_delta", "thinking": ev.Text})
	case KSig:
		// a block signed with no text goes as it came, signed (#1445)
		if e.open == Thinking || e.fresh {
			e.thinking()
			e.delta(map[string]any{"type": "signature_delta", "signature": ev.Text})
		}
	case KToolStart:
		id := ev.ID
		if id == "" {
			id = "toolu_" + newID()
		}
		e.openBlock(ToolCall, map[string]any{"id": anthropicOutID(id), "name": ev.Name, "input": map[string]any{}})
	case KToolArgs:
		if e.open == ToolCall && ev.Text != "" {
			e.args = true
			e.delta(map[string]any{"type": "input_json_delta", "partial_json": ev.Text})
		}
	case KError:
		e.close()
		// OpenGent's own fixed text: the upstream's error is not passed on (D-078)
		e.w.Event("error", map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": errorEventText(ev)}})
	}
	e.col.add(ev)
}

// keepalive is Anthropic's own: a ping event, which its SDKs skip and
// Claude Code's stream watchdog counts.
func (e *anthropicEncoder) keepalive() {
	e.w.Event("ping", map[string]any{"type": "ping"})
}

func (e *anthropicEncoder) finish() {
	if !e.started {
		e.start(Event{})
	}
	e.close()
	res := e.col.finish()
	e.w.Event("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopToAnthropic(res.Stop), "stop_sequence": nil},
		"usage": res.Usage.anthropic(),
	})
	e.w.Event("message_stop", map[string]any{"type": "message_stop"})
}

const interruptedToolResult = "[The result of this tool call is unavailable: the turn was interrupted.]"

// pairToolBlocks repairs an interrupted or out-of-order tool exchange before
// sending it to a strict Messages upstream. The repair stays in memory and
// preserves orphaned tool output as text without inventing a call id.
func pairToolBlocks(msgs []aMessage) []aMessage {
	out := make([]aMessage, 0, len(msgs))
	var pending []string
	answered := map[string]bool{}
	open := map[string]bool{}
	closePending := func() {
		var missing []aBlock
		for _, id := range pending {
			if !answered[id] {
				b, _ := json.Marshal(interruptedToolResult)
				missing = append(missing, aBlock{Type: "tool_result", ToolUseID: id, Content: b, IsError: true})
			}
		}
		if len(missing) > 0 {
			out = append(out, aMessage{Role: "user", Content: missing})
		}
		pending = nil
		answered = map[string]bool{}
		open = map[string]bool{}
	}
	for _, m := range msgs {
		if m.Role == "assistant" {
			closePending()
			for _, b := range m.Content {
				if b.Type == "tool_use" && b.ID != "" {
					pending = append(pending, b.ID)
					open[b.ID] = true
				}
			}
			// words written after a call go before it (91e814672): strict upstreams
			// (DeepSeek Anthropic API) refuse text blocks after tool_use.
			m.Content = blocksCallsLast(m.Content)
			out = append(out, m)
			continue
		}
		var kept, rest []aBlock
		for _, b := range m.Content {
			if b.Type != "tool_result" {
				rest = append(rest, b)
				continue
			}
			if !open[b.ToolUseID] {
				if text := toolResultText(b); text != "" {
					rest = append(rest, aBlock{Type: "text", Text: text})
				}
				continue
			}
			if answered[b.ToolUseID] {
				continue
			}
			answered[b.ToolUseID] = true
			kept = append(kept, b)
		}
		for _, id := range pending {
			if !answered[id] {
				b, _ := json.Marshal(interruptedToolResult)
				kept = append(kept, aBlock{Type: "tool_result", ToolUseID: id, Content: b, IsError: true})
			}
		}
		out = append(out, aMessage{Role: "user", Content: append(kept, rest...)})
		pending = nil
		answered = map[string]bool{}
		open = map[string]bool{}
	}
	closePending()
	return out
}

func toolResultText(b aBlock) string {
	var text string
	if len(b.Content) > 0 && json.Unmarshal(b.Content, &text) == nil {
		if strings.TrimSpace(text) == "" {
			return "Tool result received."
		}
		return text
	}
	return "Tool result received."
}

// blocksCallsLast moves non-thinking blocks that appeared after an assistant
// message's first tool_use to before that call, dropping whitespace-only text
// blocks (91e814672). Messages without such trailing blocks are returned as is.
func blocksCallsLast(blocks []aBlock) []aBlock {
	var head, calls []aBlock
	called, moved := false, false
	for _, b := range blocks {
		switch {
		case b.Type == "tool_use":
			called = true
			calls = append(calls, b)
		case !called:
			head = append(head, b)
		case b.Type == "thinking" || b.Type == "redacted_thinking":
			calls = append(calls, b)
		default:
			moved = true
			if b.Type == "text" && strings.TrimSpace(b.Text) == "" {
				continue
			}
			head = append(head, b)
		}
	}
	if !moved {
		return blocks
	}
	return append(head, calls...)
}

// renderAnthropic is the non-streaming reply.
func renderAnthropic(res Result, model string) []byte {
	content := []any{}
	for _, p := range res.Parts {
		switch p.Kind {
		case Text:
			content = append(content, map[string]any{"type": "text", "text": p.Text})
		case Thinking:
			if p.Text == "" && p.Signature == "" {
				continue
			}
			content = append(content, map[string]any{"type": "thinking", "thinking": p.Text, "signature": p.Signature})
		case ToolCall:
			id := p.ID
			if id == "" {
				id = "toolu_" + newID()
			}
			content = append(content, map[string]any{"type": "tool_use", "id": anthropicOutID(id), "name": p.Name, "input": argsOf(p)})
		}
	}
	id := anthropicID(res.ID)
	if res.Model != "" {
		model = res.Model
	}
	return marshal(map[string]any{
		"id": id, "type": "message", "role": "assistant", "model": model,
		"content": content, "stop_reason": stopToAnthropic(res.Stop), "stop_sequence": nil, "usage": res.Usage.anthropic(),
	})
}
