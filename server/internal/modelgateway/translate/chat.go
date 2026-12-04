// 来源：yetone/magpie internal/gateway/chat.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md），以及
// chattidy.go 的 partsText 与 noReasoning。
// OpenGent 改动（D-078）：只保留跨协议编解码——parseChat、buildChat、pairToolMessages、chatDecoder、chatEncoder、
// renderChat；去掉 Gemini（thought signature、thinking_config、extra_content）、MiniMax 的 <think> 回写、Cursor /
// OpenRouter / Command Code 等按客户端或插件的分支与续写（prefill）；chatEncoder 的时间改为注入的 pkg/clock；
// 解析错误改为固定哨兵错误；错误事件不读取、不回显上游的 error.message；合入 4164d7ba7（官方 Moonshot/Kimi 推理回放）、
// 91dfeb071（后置 system 保持在原轮次）、d74754970（工具调用间 system 后移）、e1d4dca96（<thinking> 块）、
// 2aea68921（reasoning_text）、7eae1c653（重复 id/name 跨 index 续接）、df26923a1 / cbc9dd7f0 / ab60a229c（用量）。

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

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// OpenAI Chat Completions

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
	var stop string
	if json.Unmarshal(c.Stop, &stop) == nil && stop != "" {
		r.Stop = []string{stop}
	} else {
		_ = json.Unmarshal(c.Stop, &r.Stop)
	}
	var sys []string
	replied := false
	for _, m := range c.Messages {
		switch m.Role {
		case "system", "developer":
			if replied {
				// Keep late system/developer reminders in place so the cached
				// top-level system prefix is not rewritten every turn (91dfeb071).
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
	var tc string
	if json.Unmarshal(c.ToolChoice, &tc) == nil {
		r.ToolChoice = tc
	} else {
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

// chatParts reads a message's content: a string, or an array of parts.
func chatParts(raw json.RawMessage) []Part {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return nil
		}
		return []Part{{Kind: Text, Text: s}}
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

// chatFile is a Chat Completions file part (a PDF, say) as a file of the
// request's, which the other APIs are told of (attachmentText), rather than
// left out for the model to answer as if it had read it (#934).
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

// imagePart reads a data: URL into an inline image, or keeps the URL.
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

// noReasoning is the reasoning_content of a tool call made with no thinking,
// for an upstream that wants every one back: a space, as an empty one may be
// left out by a relay.
const noReasoning = " "

// chatReplaysReasoning is whether a Chat upstream wants a turn's reasoning
// back in reasoning_content: DeepSeek's models wherever they are served (#388).
func chatReplaysReasoning(host, model string) bool {
	return strings.Contains(host, "deepseek") || strings.Contains(strings.ToLower(model), "deepseek") || kimiOfficialHost(host)
}

// kimiOfficialHost matches the four official Moonshot/Kimi API hosts (4164d7ba7).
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

// buildChat renders a request for a Chat Completions upstream. host is the
// upstream's host (only for the vendor differences that depend on it);
// rejectTemp leaves the sampling parameters out.
func buildChat(r *Request, model, host string, rejectTemp bool) []byte {
	var msgs []map[string]any
	if r.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": r.System})
	}
	replay := chatReplaysReasoning(host, model)
	// A tool message holds text only, so the images tools returned go to
	// the model in a user message after the tool messages, as the start of
	// the user's own message when one comes next: some models' chat
	// templates turn away two user messages in a row.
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
				// a tool call with no thinking (another model's turn), which
				// DeepSeek turns the whole request away for (#1462)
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
		// A turn's tool results all go ahead of its own text and images: a
		// tool message must immediately follow the assistant message whose
		// tool_calls it answers.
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
	// OpenGent: only a level the model's family takes (effort.go)
	fam := openAIEffortFamily(model)
	if r.ThinkOff && r.Effort == "" {
		if fam.off != "" {
			out["reasoning_effort"] = fam.off
		}
	} else if r.Effort != "" && !r.ThinkOff {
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

// pairToolMessages mends the tool exchange of a Chat request's messages
// for upstreams that validate it strictly (Kimi answers a mismatch with
// 400 "tool_call_id is not found"):
//
//   - the tool messages answering an assistant's tool_calls go in the
//     calls' order (an agent returns parallel results out of order);
//   - a second answer to the same call is dropped: the first answer stands;
//   - a tool message answering no pending call becomes a user message, so
//     the result survives with no made-up call and no id used twice;
//   - a call left unanswered gets a synthetic error result, so the turn
//     can go on (an interrupted turn leaves its call pending);
//   - an assistant message with nothing in it is dropped inside a pending
//     exchange, where it would sit between calls and their answers.
func pairToolMessages(msgs []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	var pending []string          // calls of the last assistant message with tool_calls
	order := map[string]int{}     // a pending call's place among them
	answered := map[string]bool{} // pending calls a tool message answered
	var tools []map[string]any    // answers to pending, held for sorting
	var held []map[string]any     // system/developer messages between calls and their results (d74754970)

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
	// toolAsUser turns a tool message that answers no pending call into a
	// user message carrying its result. A user message just emitted takes
	// the text in, so two user messages never stand in a row.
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
				continue // a second answer: the first stands
			}
			answered[id] = true
			tools = append(tools, m)
		case "system", "developer":
			if len(pending) > 0 {
				// System/developer message between calls and their tool results
				// moves after the tool results (d74754970).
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

// toolMsgID is a tool message's tool_call_id.
func toolMsgID(m map[string]any) string {
	id, _ := m["tool_call_id"].(string)
	return id
}

// emptyAssistant reports whether an assistant message carries nothing:
// no text, no tool calls, no reasoning.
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

type cUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details,omitempty"`
	PromptCacheHitTokens     int `json:"prompt_cache_hit_tokens"`
	CachedTokens             int `json:"cached_tokens"`
	NumCachedTokens          int `json:"num_cached_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	ReasoningTokens          int `json:"reasoning_tokens"`
}

func (u cUsage) usage() Usage {
	out, _ := u.counted()
	return out
}

func (u cUsage) counted() (Usage, bool) {
	out := Usage{Output: u.CompletionTokens}
	if d := u.PromptTokensDetails; d != nil {
		out.CacheRead, out.CacheWrite = d.CachedTokens, d.CacheWriteTokens
	}
	for _, n := range []int{u.PromptCacheHitTokens, u.CachedTokens, u.NumCachedTokens} {
		if out.CacheRead == 0 {
			out.CacheRead = n
		}
	}
	whole := true // prompt_tokens counts what was cached too, as OpenAI's does
	if out.CacheRead == 0 && out.CacheWrite == 0 {
		out.CacheRead, out.CacheWrite = u.CacheReadInputTokens, u.CacheCreationInputTokens
		whole = u.PromptTokens >= out.CacheRead+out.CacheWrite
	}
	out.Input = u.PromptTokens
	if whole {
		out.Input = max(u.PromptTokens-out.CacheRead-out.CacheWrite, 0)
	}
	if u.CompletionTokensDetails != nil {
		out.Reasoning = u.CompletionTokensDetails.ReasoningTokens
	}
	if out.Reasoning == 0 && u.ReasoningTokens > 0 {
		out.Reasoning = u.ReasoningTokens
	}
	return out, whole
}

func (u cUsage) streamed(p *promptCount) Usage {
	out, whole := u.counted()
	if !whole {
		return out
	}
	return p.fit(out, u.PromptTokens)
}

func (u Usage) chat() map[string]any {
	in := u.prompt()
	return map[string]any{
		"prompt_tokens": in, "completion_tokens": u.Output, "total_tokens": in + u.Output,
		"prompt_tokens_details":     map[string]any{"cached_tokens": u.CacheRead, "cache_write_tokens": u.CacheWrite},
		"completion_tokens_details": map[string]any{"reasoning_tokens": u.Reasoning},
	}
}

// chatDecoder turns a Chat Completions stream into events. Tool calls come
// as indexed fragments; it tracks which one is open.
type chatDecoder struct {
	started  bool
	tool     int    // index of the open tool call, -1 for none
	toolID   string // id of the open tool call, as some relays repeat it on every fragment
	toolName string // name of the open tool call (7eae1c653)
	choice   string // index of the first choice seen; an empty string means none yet
	prompt   promptCount
	// Open models served without a reasoning parser (and MiniMax's Chat API,
	// #1267) give their thinking in the text as a leading <think>…</think>:
	// lead holds the text while it could still be such a tag's start,
	// thought is being inside one, and thoughtClose is the tag that ends it
	lead         string
	thought      bool
	thoughtClose string
	past         bool // the reply's text has begun; no tag is looked for now
}

const leadSpace = " \t\r\n"

// thoughtTags are the tags a leading block of thinking comes between in a
// Chat reply's text, by its opening tag (e1d4dca96 adds <thinking>).
var thoughtTags = map[string]string{"<thought>": "</thought>", "<thinking>": "</thinking>", "<think>": "</think>"}

// text sends a piece of the reply's text, a leading <thought>, <thinking> or <think>
// block of it as thinking.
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
		s, d.lead, d.thought, d.thoughtClose = strings.TrimPrefix(lead, open), "", true, thoughtTags[open]
	}
	thoughtClose := d.thoughtClose
	if d.thought {
		s = d.lead + s
		d.lead = ""
		if i := strings.Index(s, thoughtClose); i >= 0 {
			if i > 0 {
				emit(Event{Kind: KThink, Text: s[:i]})
			}
			d.thought, d.past = false, true
			s = strings.TrimLeft(s[i+len(thoughtClose):], "\n")
		} else {
			// the end of it may be the close tag begun
			keep := 0
			for n := min(len(thoughtClose)-1, len(s)); n > 0; n-- {
				if strings.HasSuffix(s, thoughtClose[:n]) {
					keep = n
					break
				}
			}
			if t := s[:len(s)-keep]; t != "" {
				emit(Event{Kind: KThink, Text: t})
			}
			d.lead = s[len(s)-keep:]
			return
		}
	}
	if s != "" {
		emit(Event{Kind: KText, Text: s})
	}
}

// end gives back what text was held to see whether a tag began.
func (d *chatDecoder) end(emit func(Event)) {
	if d.lead == "" {
		return
	}
	k := KText
	if d.thought {
		k = KThink
	}
	emit(Event{Kind: k, Text: d.lead})
	d.lead = ""
}

func (d *chatDecoder) decode(data string, emit func(Event)) error {
	if strings.TrimSpace(data) == "[DONE]" {
		d.end(emit)
		return nil
	}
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
		Usage *cUsage         `json:"usage"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(data), &ch) != nil {
		return nil
	}
	if len(ch.Error) > 0 && string(ch.Error) != "null" {
		// OpenGent: the upstream's error text is not read (D-078)
		emit(Event{Kind: KError})
		return nil
	}
	if !d.started {
		d.started, d.tool = true, -1
		emit(Event{Kind: KStart, MsgID: ch.ID, Model: ch.Model})
	}
	for _, c := range ch.Choices {
		// Translation has one reply: lock onto the first readable choice
		// index. A missing, null, or malformed index says nothing about
		// which choice this chunk belongs to, so it cannot select or reject one.
		if index, ok := chatChoiceIndex(c.Index); ok {
			if d.choice == "" {
				d.choice = index
			} else if index != d.choice {
				continue
			}
		}
		// Some relays send the same thought under both names; one is enough.
		t := c.Delta.ReasoningContent
		if t == "" {
			t = c.Delta.Reasoning
		}
		if t == "" {
			t = c.Delta.ReasoningText
		}
		// Mistral's content may be typed parts, its thinking among them (#483)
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
			// A delta repeating the currently open call's id and name at a new
			// index continues that same call (7eae1c653); otherwise a new id or
			// a new index starts the next one.
			if d.tool >= 0 && idx != d.tool && tc.ID != "" && tc.ID == d.toolID && tc.Function.Name == d.toolName {
				d.tool = idx
			} else if idx != d.tool || (tc.ID != "" && tc.ID != d.toolID) {
				d.tool, d.toolID, d.toolName = idx, tc.ID, tc.Function.Name
				emit(Event{Kind: KToolStart, ID: tc.ID, Name: tc.Function.Name})
			}
			if tc.Function.Arguments != "" {
				emit(Event{Kind: KToolArgs, Text: tc.Function.Arguments})
			}
		}
		if c.FinishReason != "" {
			d.end(emit)
			emit(Event{Kind: KStop, Stop: stopFromChat(c.FinishReason)})
		}
	}
	if ch.Usage != nil && (ch.Usage.PromptTokens > 0 || ch.Usage.CompletionTokens > 0) {
		emit(Event{Kind: KUsage, Usage: ch.Usage.streamed(&d.prompt)})
	}
	return nil
}

// partsText reads a content that is an array of typed parts: its text,
// and the text of its thinking parts. ok is false for any other content,
// a string or null.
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
			// Mistral's is a list of text parts; a plain string is taken too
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

// chatChoiceIndex accepts numeric indexes and numeric strings without
// changing how a missing or unreadable index is handled. JSON numbers such
// as 1.0 and 1 are the same choice.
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
	case "content_filter":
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

// chatEncoder writes events as a Chat Completions stream.
type chatEncoder struct {
	w       *wire.SSEWriter
	clk     clock.Clock
	model   string
	id      string
	created int64
	started bool
	tool    int
	col     collector
}

func (e *chatEncoder) chunk(delta map[string]any, finish, usage any) {
	choices := []map[string]any{}
	if delta != nil || finish != nil {
		if delta == nil {
			delta = map[string]any{}
		}
		choices = append(choices, map[string]any{"index": 0, "delta": delta, "finish_reason": finish})
	}
	e.w.Event("", map[string]any{
		"id": e.id, "object": "chat.completion.chunk", "created": e.created,
		"model": e.model, "choices": choices, "usage": usage,
	})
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
	e.chunk(map[string]any{"role": "assistant", "content": ""}, nil, nil)
}

func (e *chatEncoder) event(ev Event) {
	if ev.Kind != KStart && !e.started {
		e.start(Event{})
	}
	switch ev.Kind {
	case KStart:
		e.start(ev)
	case KText:
		if ev.Text != "" {
			e.chunk(map[string]any{"content": ev.Text}, nil, nil)
		}
	case KThink:
		if ev.Text != "" {
			e.chunk(map[string]any{"reasoning_content": ev.Text}, nil, nil)
		}
	case KToolStart:
		e.tool++
		id := ev.ID
		if id == "" {
			id = "call_" + newID()
		}
		e.chunk(map[string]any{"tool_calls": []map[string]any{{
			"index": e.tool, "id": id, "type": "function",
			"function": map[string]any{"name": ev.Name, "arguments": ""},
		}}}, nil, nil)
	case KToolArgs:
		if e.tool >= 0 && ev.Text != "" {
			e.chunk(map[string]any{"tool_calls": []map[string]any{{
				"index":    e.tool,
				"function": map[string]any{"arguments": ev.Text},
			}}}, nil, nil)
		}
	case KError:
		// OpenGent's own fixed text: the upstream's error is not passed on (D-078)
		e.w.Event("", map[string]any{"error": map[string]any{"message": errorEventText(ev), "type": "api_error"}})
	}
	e.col.add(ev)
}

// keepalive is an SSE comment, as OpenAI-compatible servers keep a Chat
// Completions stream alive; its readers skip one.
func (e *chatEncoder) keepalive() { e.w.Comment("keepalive") }

func (e *chatEncoder) finish() {
	if !e.started {
		e.start(Event{})
	}
	res := e.col.finish()
	e.chunk(nil, stopToChat(res.Stop), nil)
	e.chunk(nil, nil, res.Usage.chat())
	e.w.Event("", "[DONE]")
}

// renderChat is the non-streaming reply.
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
