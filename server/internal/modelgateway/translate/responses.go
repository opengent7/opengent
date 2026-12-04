// 来源：yetone/magpie internal/gateway/responses.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md），
// 以及 codex_backend.go 的 openaiItemPrefix。
// OpenGent 改动（D-078）：只保留跨协议编解码——parseResponses、buildResponses、responsesDecoder、responsesEncoder、
// renderResponses 与 Codex 的命名空间 / custom / tool_search 工具映射；去掉 Responses Lite 的 additional_tools、
// 密封推理（encrypted_content，只在同协议直通时原样转发）、无 call_id 的独立通知、网页搜索、按主机的 service_tier
// 与 DeepSeek 推理回放；时间改为注入的 pkg/clock；解析错误改为固定哨兵错误；错误事件不读取、不回显上游的
// error 内容（status / incomplete_details 只在内存中映射为停止原因）；合入 9698622e0（joinToolRuns）、
// a0ff869ba（searchCallArgs 整数归一化）与 fee33668d / 7a9c40413（PDF input_file 转换）。

package translate

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// OpenAI Responses

type rItem struct {
	Type    string          `json:"type,omitempty"`
	Role    string          `json:"role,omitempty"`
	Content json.RawMessage `json:"content,omitempty"`
	// function_call / function_call_output
	ID        string          `json:"id,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Namespace string          `json:"namespace,omitempty"`
	Arguments rArgs           `json:"arguments,omitempty"`
	Input     string          `json:"input,omitempty"` // custom_tool_call's
	Output    json.RawMessage `json:"output,omitempty"`
	Status    string          `json:"status,omitempty"`
	// tool_search_output: the tools Codex's search found
	Tools []rTool `json:"tools,omitempty"`
	// input_file as a standalone item (fee33668d)
	FileData string `json:"file_data,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	Filename string `json:"filename,omitempty"`
	// reasoning
	Summary []rText `json:"summary,omitempty"`
}

// rArgs is a call's arguments: a JSON string on a function_call, an object
// on Codex's tool_search_call.
type rArgs string

// UnmarshalJSON accepts function-call strings and tool-search objects without changing their argument payload.
func (a *rArgs) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*a = rArgs(s)
	} else if string(b) != "null" {
		*a = rArgs(b)
	}
	return nil
}

type rText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type rTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
	Tools       []rTool         `json:"tools,omitempty"` // a namespace's
	Execution   string          `json:"execution,omitempty"`
	Format      *rFormat        `json:"format,omitempty"` // a custom tool's
}

// rFormat is what a custom (freeform) tool's input is: "text", or a
// "grammar" in a syntax ("lark", "regex") with its definition.
type rFormat struct {
	Type       string `json:"type"`
	Syntax     string `json:"syntax,omitempty"`
	Definition string `json:"definition,omitempty"`
}

// customSchema is the arguments a custom tool is offered as taking: a model
// that is translated for is offered it as a function taking the text as its
// one argument, and its call goes back to Codex as the custom_tool_call Codex runs.
var customSchema = json.RawMessage(`{"type":"object","properties":{"input":{"type":"string","description":"The tool's free-form input, the whole of it, exactly as it is to be run."}},"required":["input"],"additionalProperties":false}`)

// customDescription is a custom tool's description as a function's: its
// own, what its input is, and the grammar the input follows.
func customDescription(t rTool) string {
	d := strings.TrimSpace(t.Description)
	if d != "" {
		d += "\n\n"
	}
	d += "Put the tool's whole free-form input, as it is to be run, in the `input` string; it is passed on as written, so it is not itself JSON."
	if f := t.Format; f != nil && f.Type == "grammar" && strings.TrimSpace(f.Definition) != "" {
		syntax := f.Syntax
		if syntax == "" {
			syntax = "the"
		}
		d += "\n\nThe input follows this " + syntax + " grammar:\n" + strings.TrimSpace(f.Definition)
	}
	return d
}

// customInput is the free-form input of a call the model made to a custom
// tool offered as a function: its input argument, else what it gave.
func customInput(args string) string {
	var a struct {
		Input *string `json:"input"`
	}
	if json.Unmarshal([]byte(args), &a) == nil && a.Input != nil {
		return *a.Input
	}
	var str string
	if json.Unmarshal([]byte(args), &str) == nil {
		return str
	}
	return args
}

// toolSearch is Codex's tool search, which Codex runs itself ("execution":
// "client"): a model that is translated for is offered it as the function it
// is, and its call goes back to Codex as the tool_search_call Codex runs.
const toolSearch = "tool_search"

// searchFound is what a model reads of a tool search's result: the tools it
// may call now, by the names it is offered them under.
func searchFound(tools []rTool) string {
	var names []string
	for _, t := range tools {
		switch t.Type {
		case "function":
			names = append(names, t.Name)
		case "namespace":
			for _, nt := range t.Tools {
				if nt.Type == "function" {
					names = append(names, flatName(t.Name, nt.Name))
				}
			}
		}
	}
	if len(names) == 0 {
		return "No tools matched the search."
	}
	return "These tools are now available to call: " + strings.Join(names, ", ")
}

// unsealed is a tool's parameters without the "encrypted" marks Codex puts
// on some (spawn_agent's message): a translated request's calls go back to
// Codex as unsealed, so an upstream that honours the mark must not seal them (#613).
func unsealed(schema json.RawMessage) json.RawMessage {
	if !bytes.Contains(schema, []byte(`"encrypted"`)) {
		return schema
	}
	var v any
	if json.Unmarshal(schema, &v) != nil {
		return schema
	}
	var strip func(any)
	strip = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if _, ok := x["encrypted"].(bool); ok {
				delete(x, "encrypted")
			}
			for _, c := range x {
				strip(c)
			}
		case []any:
			for _, c := range x {
				strip(c)
			}
		}
	}
	strip(v)
	return marshal(v)
}

type rRequest struct {
	Model             string          `json:"model"`
	Instructions      string          `json:"instructions,omitempty"`
	Input             json.RawMessage `json:"input"`
	Tools             []rTool         `json:"tools,omitempty"`
	ToolChoice        json.RawMessage `json:"tool_choice,omitempty"`
	MaxOutputTokens   int             `json:"max_output_tokens,omitempty"`
	Temperature       *float64        `json:"temperature,omitempty"`
	TopP              *float64        `json:"top_p,omitempty"`
	Stream            bool            `json:"stream,omitempty"`
	ParallelToolCalls *bool           `json:"parallel_tool_calls,omitempty"`
	PromptCacheKey    string          `json:"prompt_cache_key,omitempty"`
	Include           []string        `json:"include,omitempty"`
	ClientMetadata    json.RawMessage `json:"client_metadata,omitempty"`
	Text              json.RawMessage `json:"text,omitempty"`
	Reasoning         *struct {
		Effort  string `json:"effort,omitempty"`
		Summary string `json:"summary,omitempty"`
	} `json:"reasoning,omitempty"`
}

// textFormat splits a Responses client's text into the rest of it and
// the format it asks the answer in (text.format), which is asked for again
// in each upstream's own words. A format of plain text stays where it was.
func textFormat(text json.RawMessage) (json.RawMessage, *Format) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(text, &fields) != nil {
		return text, nil
	}
	f := openAIFormat(fields["format"])
	if f == nil {
		return text, nil
	}
	delete(fields, "format")
	if len(fields) == 0 {
		return nil, f
	}
	return marshal(fields), f
}

func parseResponses(body []byte) (*Request, error) {
	var q rRequest
	if json.Unmarshal(body, &q) != nil {
		return nil, ErrInvalidRequest
	}
	r := &Request{
		Model: q.Model, System: q.Instructions, MaxTokens: q.MaxOutputTokens, Temp: q.Temperature,
		TopP: q.TopP, Stream: q.Stream, Parallel: q.ParallelToolCalls, CacheKey: q.PromptCacheKey, Include: q.Include,
		ClientMetadata: sentRaw(q.ClientMetadata),
	}
	r.Text, r.Format = textFormat(sentRaw(q.Text))
	if q.Reasoning != nil {
		r.Effort = effortOf(q.Reasoning.Effort)
		r.Thinking = true
		r.ThinkOff = strings.EqualFold(strings.TrimSpace(q.Reasoning.Effort), "none")
	}
	var found []rTool // what Codex's tool searches found
	var s string
	if json.Unmarshal(q.Input, &s) == nil {
		r.Messages = append(r.Messages, Message{Role: "user", Parts: []Part{{Kind: Text, Text: s}}})
	} else {
		var items []rItem
		if json.Unmarshal(q.Input, &items) != nil {
			return nil, ErrInvalidRequest
		}
		// replied: the conversation has had a turn answered. A developer
		// message after that stays in place, told as the system's (#502)
		replied := false
		for _, it := range items {
			if it.Role == "assistant" || strings.HasPrefix(it.Type, "function_call") || strings.HasPrefix(it.Type, "custom_tool_call") || strings.HasPrefix(it.Type, "tool_search") || it.Type == "reasoning" {
				replied = true
			}
			switch {
			case it.Type == "message" || (it.Type == "" && it.Role != ""):
				role := "user"
				if it.Role == "assistant" {
					role = "assistant"
				}
				parts := responsesParts(it.Content)
				if (it.Role == "system" || it.Role == "developer") && replied {
					if t := text(parts); t != "" {
						r.Messages = append(r.Messages, Message{Role: "user", Parts: []Part{{Kind: Text, Text: "<system-reminder>\n" + t + "\n</system-reminder>"}}})
					}
					continue
				}
				if it.Role == "system" || it.Role == "developer" {
					if t := text(parts); t != "" {
						if r.System != "" {
							r.System += "\n\n"
						}
						r.System += t
					}
					continue
				}
				r.Messages = append(r.Messages, Message{Role: role, Parts: parts})
			case it.Type == "agent_message":
				if parts := responsesParts(it.Content); len(parts) > 0 {
					r.Messages = append(r.Messages, Message{Role: "user", Parts: parts})
				}
			case it.Type == "input_file":
				if p, ok := chatFile(it.FileData, it.FileID, it.Filename); ok {
					r.Messages = append(r.Messages, Message{Role: "user", Parts: []Part{p}})
				}
			case it.Type == "function_call":
				name := it.Name
				if it.Namespace != "" {
					name = flatName(it.Namespace, it.Name)
				}
				r.Messages = append(r.Messages, Message{Role: "assistant", Parts: []Part{{Kind: ToolCall, ID: it.CallID, Name: name, Args: parseArgs(string(it.Arguments))}}})
			case it.Type == "custom_tool_call":
				name := it.Name
				if it.Namespace != "" {
					name = flatName(it.Namespace, it.Name)
				}
				args, _ := json.Marshal(map[string]string{"input": it.Input})
				r.Messages = append(r.Messages, Message{Role: "assistant", Parts: []Part{{Kind: ToolCall, ID: it.CallID, Name: name, Args: args}}})
			case it.Type == "tool_search_call":
				r.Messages = append(r.Messages, Message{Role: "assistant", Parts: []Part{{Kind: ToolCall, ID: it.CallID, Name: toolSearch, Args: parseArgs(string(it.Arguments))}}})
			case it.Type == "tool_search_output":
				found = append(found, it.Tools...)
				r.Messages = append(r.Messages, Message{Role: "user", Parts: []Part{{Kind: ToolResult, CallID: it.CallID, Text: searchFound(it.Tools)}}})
			case it.Type == "function_call_output" || it.Type == "custom_tool_call_output":
				out, images := toolOutput(it.Output)
				r.Messages = append(r.Messages, Message{Role: "user", Parts: []Part{{Kind: ToolResult, CallID: it.CallID, Text: out, Images: images}}})
			case it.Type == "reasoning":
				// the reasoning itself when the item carries it, else its summary;
				// encrypted_content is sealed for the Responses API that wrote it
				var b strings.Builder
				var content []rText
				_ = json.Unmarshal(it.Content, &content)
				for _, c := range content {
					if c.Type == "reasoning_text" {
						b.WriteString(c.Text)
					}
				}
				if b.Len() == 0 {
					for _, s := range it.Summary {
						b.WriteString(s.Text)
					}
				}
				if b.Len() > 0 {
					r.Messages = append(r.Messages, Message{Role: "assistant", Parts: []Part{{Kind: Thinking, Text: b.String()}}})
				}
			}
		}
	}
	r.Messages = mergeTurns(r.Messages)
	sent := len(q.Tools)
	offer := func(i int, t Tool, ns nsTool) {
		// a tool searched for twice, or sent as well, is offered once
		if i >= sent && slices.ContainsFunc(r.Tools, func(o Tool) bool { return o.Name == t.Name }) {
			return
		}
		if ns != (nsTool{}) {
			if r.Namespaced == nil {
				r.Namespaced = map[string]nsTool{}
			}
			r.Namespaced[t.Name] = ns
		}
		r.Tools = append(r.Tools, t)
	}
	// the tools Codex's searches found are offered after those it sent
	for i, t := range append(q.Tools, found...) {
		switch t.Type {
		case "function":
			offer(i, Tool{Name: t.Name, Description: t.Description, Schema: unsealed(t.Parameters), Strict: t.Strict != nil && *t.Strict}, nsTool{})
		case "custom":
			offer(i, Tool{Name: t.Name, Description: customDescription(t), Schema: customSchema}, nsTool{Name: t.Name, Custom: true})
		case "namespace":
			// offered flat, as few models know namespaces; a call is given
			// its namespace back on the way out
			for _, nt := range t.Tools {
				flat := flatName(t.Name, nt.Name)
				switch nt.Type {
				case "function":
					offer(i, Tool{Name: flat, Description: nt.Description, Schema: unsealed(nt.Parameters), Strict: nt.Strict != nil && *nt.Strict}, nsTool{Namespace: t.Name, Name: nt.Name})
				case "custom":
					offer(i, Tool{Name: flat, Description: customDescription(nt), Schema: customSchema}, nsTool{Namespace: t.Name, Name: nt.Name, Custom: true})
				}
			}
		case toolSearch:
			if t.Execution == "client" {
				offer(i, Tool{Name: toolSearch, Description: t.Description, Schema: t.Parameters}, nsTool{Search: true})
			}
		}
	}
	var tc string
	if json.Unmarshal(q.ToolChoice, &tc) == nil {
		r.ToolChoice = tc
	} else {
		var o struct {
			Type  string `json:"type"`
			Name  string `json:"name"`
			Mode  string `json:"mode"`
			Tools []struct {
				Type      string `json:"type"`
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"tools"`
		}
		if json.Unmarshal(q.ToolChoice, &o) == nil {
			switch o.Type {
			case "allowed_tools":
				if o.Mode != "auto" && o.Mode != "required" {
					return nil, ErrInvalidRequest
				}
				r.ToolChoice = o.Mode
				allowed := make(map[string]bool, len(o.Tools))
				for _, tool := range o.Tools {
					if (tool.Type == "function" || tool.Type == "custom") && tool.Name != "" {
						if tool.Namespace != "" {
							allowed[flatName(tool.Namespace, tool.Name)] = true
						} else {
							allowed[tool.Name] = true
						}
					}
				}
				var tools []Tool
				for _, tool := range r.Tools {
					if allowed[tool.Name] {
						tools = append(tools, tool)
					}
				}
				r.Tools = tools
				for name := range r.Namespaced {
					if !allowed[name] {
						delete(r.Namespaced, name)
					}
				}
			case "function":
				if o.Name != "" {
					r.ToolChoice = "name:" + o.Name
				}
			}
		}
	}
	return r, nil
}

// mergeTurns joins consecutive messages of the same role, since the
// Responses API splits an assistant turn into one item per part.
func mergeTurns(msgs []Message) []Message {
	var out []Message
	for _, m := range msgs {
		if n := len(out); n > 0 && out[n-1].Role == m.Role {
			out[n-1].Parts = append(out[n-1].Parts, m.Parts...)
			continue
		}
		out = append(out, m)
	}
	return out
}

func responsesParts(raw json.RawMessage) []Part {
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
		ImageURL string `json:"image_url"`
		FileData string `json:"file_data"`
		FileID   string `json:"file_id"`
		Filename string `json:"filename"`
		File     struct {
			FileData string `json:"file_data"`
			FileID   string `json:"file_id"`
			Filename string `json:"filename"`
		} `json:"file"`
	}
	_ = json.Unmarshal(raw, &items)
	var out []Part
	for _, it := range items {
		switch it.Type {
		case "input_text", "output_text", "text":
			out = append(out, Part{Kind: Text, Text: it.Text})
		case "input_image":
			if it.ImageURL != "" {
				out = append(out, imagePart(it.ImageURL))
			}
		case "input_file":
			data, id, name := it.FileData, it.FileID, it.Filename
			if data == "" && id == "" {
				data, id, name = it.File.FileData, it.File.FileID, it.File.Filename
			}
			if p, ok := chatFile(data, id, name); ok {
				out = append(out, p)
			}
		}
	}
	return out
}

// buildResponses renders a request for a Responses upstream. host is the
// upstream's host; rejectTemp leaves the sampling parameters out.
func buildResponses(r *Request, model, _ string, rejectTemp bool) []byte {
	var input []any
	for _, m := range r.Messages {
		var content []map[string]any
		flushMsg := func() {
			if len(content) == 0 {
				return
			}
			input = append(input, map[string]any{"type": "message", "role": m.Role, "content": content})
			content = nil
		}
		for _, p := range m.Parts {
			switch p.Kind {
			case Text:
				t := "input_text"
				if m.Role == "assistant" {
					t = "output_text"
				}
				content = append(content, map[string]any{"type": t, "text": p.Text})
			case File:
				if m.Role != "assistant" && p.MediaType == "application/pdf" && p.Data != "" {
					// Responses input_file takes a filename and PDF data URI (7a9c40413).
					content = append(content, map[string]any{"type": "input_file", "filename": "document.pdf", "file_data": "data:" + p.MediaType + ";base64," + p.Data})
				} else {
					t := "input_text"
					if m.Role == "assistant" {
						t = "output_text"
					}
					content = append(content, map[string]any{"type": t, "text": attachmentText(p)})
				}
			case Image:
				if m.Role != "assistant" {
					content = append(content, map[string]any{"type": "input_image", "image_url": dataURL(p)})
				}
			case ToolCall:
				flushMsg()
				id := p.ID
				if id == "" {
					id = "call_" + newID()
				}
				input = append(input, map[string]any{"type": "function_call", "call_id": id, "name": p.Name, "arguments": argsString(p)})
			case ToolResult:
				flushMsg()
				var output any = p.Text
				if len(p.Images) > 0 {
					// an output can be a list of text and images
					var items []map[string]any
					if strings.TrimSpace(p.Text) != "" {
						items = append(items, map[string]any{"type": "input_text", "text": p.Text})
					}
					for _, im := range p.Images {
						items = append(items, map[string]any{"type": "input_image", "image_url": dataURL(im)})
					}
					output = items
				}
				input = append(input, map[string]any{"type": "function_call_output", "call_id": p.CallID, "output": output})
			}
			// another API's reasoning is nothing to a Responses API, which reads only its own sealed items
		}
		flushMsg()
	}
	if input == nil {
		input = []any{}
	} else {
		// Move steer/notice items placed inside a tool call/output run to after
		// the run so strict Responses upstreams do not reject the call's output (9698622e0).
		input = joinResponsesToolRuns(input)
	}
	out := map[string]any{"model": model, "input": input, "stream": r.Stream, "store": false}
	if len(r.ClientMetadata) > 0 {
		out["client_metadata"] = r.ClientMetadata
	}
	if len(r.Text) > 0 || r.Format != nil {
		text := map[string]any{}
		_ = json.Unmarshal(r.Text, &text)
		if r.Format != nil {
			text["format"] = r.Format.responses()
		}
		out["text"] = text
	}
	if r.CacheKey != "" {
		out["prompt_cache_key"] = r.CacheKey
	}
	if r.System != "" {
		out["instructions"] = r.System
	}
	if r.MaxTokens > 0 {
		out["max_output_tokens"] = r.MaxTokens
	}
	if !rejectTemp {
		if r.Temp != nil {
			out["temperature"] = *r.Temp
		}
		if r.TopP != nil {
			out["top_p"] = *r.TopP
		}
	}
	if r.Effort != "" && !r.ThinkOff {
		// OpenGent: only a level the model's family takes (effort.go)
		out["reasoning"] = map[string]any{"effort": openAIEffortFamily(model).fit(r.Effort, r.EffortRoundDown), "summary": "auto"}
	} else if r.Thinking && !r.ThinkOff {
		out["reasoning"] = map[string]any{"summary": "auto"}
	}
	// Sealed reasoning is asked for only with reasoning: OpenAI refuses it
	// of a model that doesn't reason.
	var include []string
	for _, v := range r.Include {
		if v == "" || slices.Contains(include, v) || (v == "reasoning.encrypted_content" && out["reasoning"] == nil) {
			continue
		}
		include = append(include, v)
	}
	if len(include) > 0 {
		out["include"] = include
	}
	if len(r.Tools) > 0 {
		var tools []map[string]any
		for _, t := range r.Tools {
			// strict is said, as Codex says it: left out, the ChatGPT
			// backend holds the schema to strict mode's rules (#383)
			tool := map[string]any{"type": "function", "name": t.Name, "description": t.Description, "strict": t.Strict}
			if len(t.Schema) > 0 {
				tool["parameters"] = t.Schema
			}
			tools = append(tools, tool)
		}
		out["tools"] = tools
		switch {
		case r.ToolChoice == "auto" || r.ToolChoice == "none" || r.ToolChoice == "required":
			out["tool_choice"] = r.ToolChoice
		case strings.HasPrefix(r.ToolChoice, "name:"):
			out["tool_choice"] = map[string]any{"type": "function", "name": strings.TrimPrefix(r.ToolChoice, "name:")}
		}
		if r.Parallel != nil {
			out["parallel_tool_calls"] = *r.Parallel
		}
	}
	return marshal(out)
}

type rUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

// usage: input_tokens is the whole prompt, what was read from the cache and
// what was written to it among it.
func (u rUsage) usage() Usage {
	d := u.InputTokensDetails
	return Usage{
		Input: max(u.InputTokens-d.CachedTokens-d.CacheWriteTokens, 0), Output: u.OutputTokens,
		CacheRead: d.CachedTokens, CacheWrite: d.CacheWriteTokens, Reasoning: u.OutputTokensDetails.ReasoningTokens,
	}
}

func (u Usage) responses() map[string]any {
	in := u.prompt()
	return map[string]any{
		"input_tokens": in, "output_tokens": u.Output, "total_tokens": in + u.Output,
		"input_tokens_details":  map[string]any{"cached_tokens": u.CacheRead, "cache_write_tokens": u.CacheWrite},
		"output_tokens_details": map[string]any{"reasoning_tokens": u.Reasoning},
	}
}

// responsesDecoder turns a Responses stream into events.
//
// A function call's arguments are given once the call is done, not as
// their deltas come: the deltas can leave out what the finished call holds
// (#613), and what was sent of a call's arguments can't be taken back.
type responsesDecoder struct {
	started bool
	called  bool            // a function call was streamed
	calling bool            // a function call is open
	args    strings.Builder // the open call's argument deltas
	full    string          // the open call's arguments as its done events give them
	waiting []*rCall        // calls added before their argument events arrive
	giving  *rCall          // the waiting call currently being replayed
}

// rCall keeps a function-call item's events until its own argument stream can
// be replayed. Responses providers may add several calls before sending any
// arguments; retaining the events prevents one call from consuming another's
// arguments.
type rCall struct {
	itemID string
	index  int
	lines  []string
	ended  bool
}

func (d *responsesDecoder) waitingCall(itemID string, index *int) *rCall {
	if itemID != "" {
		for _, c := range d.waiting {
			if c.itemID == itemID {
				return c
			}
		}
	}
	if index != nil {
		for _, c := range d.waiting {
			if c.index == *index {
				return c
			}
		}
	}
	if itemID == "" && index == nil && !d.calling && len(d.waiting) > 0 {
		return d.waiting[0]
	}
	return nil
}

func (d *responsesDecoder) give(c *rCall, emit func(Event)) error {
	d.waiting = slices.DeleteFunc(d.waiting, func(w *rCall) bool { return w == c })
	d.giving = c
	defer func() { d.giving = nil }()
	for _, line := range c.lines {
		if err := d.decode(line, emit); err != nil {
			return err
		}
	}
	return nil
}

func (d *responsesDecoder) giveWaiting(all bool, emit func(Event)) error {
	calls := slices.Clone(d.waiting)
	slices.SortStableFunc(calls, func(a, b *rCall) int { return a.index - b.index })
	for _, c := range calls {
		if all || c.ended {
			if err := d.give(c, emit); err != nil {
				return err
			}
		}
	}
	if all {
		d.endCall(emit)
	}
	return nil
}

// endCall gives the open call's arguments: the deltas, or what its done
// events give where that holds more.
func (d *responsesDecoder) endCall(emit func(Event)) {
	if !d.calling {
		return
	}
	d.calling = false
	args := pickArgs(d.args.String(), d.full)
	d.args.Reset()
	d.full = ""
	if args != "" {
		emit(Event{Kind: KToolArgs, Text: args})
	}
}

// pickArgs is the fuller of a call's arguments as streamed and as its done
// events give them, JSON first.
func pickArgs(streamed, done string) string {
	s, f := strings.TrimSpace(streamed), strings.TrimSpace(done)
	switch sv, fv := json.Valid([]byte(s)), json.Valid([]byte(f)); {
	case fv && (!sv || len(f) > len(s)):
		return done
	case sv || f == "":
		return streamed
	default:
		return done
	}
}

func (d *responsesDecoder) decode(data string, emit func(Event)) error {
	var ev struct {
		Type        string `json:"type"`
		Delta       string `json:"delta"`
		Item        rItem  `json:"item"`
		ItemID      string `json:"item_id"`
		OutputIndex *int   `json:"output_index"`
		// function_call_arguments.done's
		Arguments string `json:"arguments"`
		Response  struct {
			ID                string `json:"id"`
			Model             string `json:"model"`
			Status            string `json:"status"`
			Usage             rUsage `json:"usage"`
			IncompleteDetails *struct {
				Reason string `json:"reason"`
			} `json:"incomplete_details"`
			Error  json.RawMessage `json:"error"`
			Output []rItem         `json:"output"`
		} `json:"response"`
	}
	if json.Unmarshal([]byte(data), &ev) != nil {
		return nil
	}
	switch ev.Type {
	case "response.created":
		if !d.started {
			d.started = true
			emit(Event{Kind: KStart, MsgID: ev.Response.ID, Model: ev.Response.Model})
		}
	case "response.output_item.added":
		d.endCall(emit)
		if ev.Item.Type == "function_call" {
			if d.giving == nil {
				c := &rCall{itemID: ev.Item.ID, lines: []string{data}}
				if ev.OutputIndex != nil {
					c.index = *ev.OutputIndex
				}
				d.waiting = append(d.waiting, c)
				return nil
			}
			d.called, d.calling = true, true
			emit(Event{Kind: KToolStart, ID: ev.Item.CallID, Name: ev.Item.Name})
		}
		if ev.Item.Type == "reasoning" {
			emit(Event{Kind: KThinkStart, ID: ev.Item.ID})
		}
	case "response.output_text.delta":
		d.endCall(emit)
		emit(Event{Kind: KText, Text: ev.Delta})
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		d.endCall(emit)
		emit(Event{Kind: KThink, Text: ev.Delta})
	case "response.function_call_arguments.delta":
		if d.giving == nil {
			if c := d.waitingCall(ev.ItemID, ev.OutputIndex); c != nil {
				c.lines = append(c.lines, data)
				if d.calling {
					return nil
				}
				return d.give(c, emit)
			}
		}
		if d.calling {
			d.args.WriteString(ev.Delta)
		} else {
			emit(Event{Kind: KToolArgs, Text: ev.Delta})
		}
	case "response.function_call_arguments.done":
		if d.giving == nil {
			if c := d.waitingCall(ev.ItemID, ev.OutputIndex); c != nil {
				c.lines = append(c.lines, data)
				return nil
			}
		}
		if d.calling && ev.Arguments != "" {
			d.full = ev.Arguments
		}
	case "response.output_item.done":
		if ev.Item.Type == "function_call" {
			if d.giving == nil {
				if c := d.waitingCall(ev.Item.ID, ev.OutputIndex); c != nil {
					c.lines = append(c.lines, data)
					c.ended = true
					if d.calling {
						return nil
					}
					return d.give(c, emit)
				}
			}
			if ev.Item.Arguments != "" {
				d.full = string(ev.Item.Arguments)
			}
			d.endCall(emit)
			if d.giving == nil {
				if err := d.giveWaiting(false, emit); err != nil {
					return err
				}
			}
		}
	case "response.completed", "response.incomplete", "response.failed":
		d.endCall(emit)
		if ev.Type == "response.failed" || len(ev.Response.Error) > 0 && string(ev.Response.Error) != "null" {
			// OpenGent: the upstream's error is not read (D-078)
			emit(Event{Kind: KError})
			return nil
		}
		if err := d.giveWaiting(true, emit); err != nil {
			return err
		}
		stop := "stop"
		if ev.Response.Status == "incomplete" || ev.Type == "response.incomplete" {
			stop = "length"
			if ev.Response.IncompleteDetails != nil && ev.Response.IncompleteDetails.Reason == "content_filter" {
				stop = "filter"
			}
		} else if d.called {
			// the ChatGPT backend's completed response lists no output
			stop = "tool"
		} else {
			for _, it := range ev.Response.Output {
				if it.Type == "function_call" {
					stop = "tool"
				}
			}
		}
		emit(Event{Kind: KStop, Stop: stop})
		emit(Event{Kind: KUsage, Usage: ev.Response.Usage.usage()})
	case "error":
		d.endCall(emit)
		emit(Event{Kind: KError})
	}
	return nil
}

// openaiItemPrefix is the prefix of a call item's id, by its type: OpenAI
// turns away a tool_search_call or custom_tool_call whose id isn't its own kind.
var openaiItemPrefix = map[string]string{
	"tool_search_call": "tsc_",
	"custom_tool_call": "ctc_",
}

// responsesEncoder writes events as a Responses stream. Codex reads the
// full item from output_item.done and usage from response.completed.
type responsesEncoder struct {
	w       *wire.SSEWriter
	clk     clock.Clock
	model   string
	id      string
	created int64
	seq     int
	started bool
	item    int             // index of the open output item
	open    Kind            // kind of the open item
	itemID  string          // id of the open item
	text    strings.Builder // text of the open message / reasoning
	// a reasoning item began upstream (KThinkStart): the next thinking
	// opens an item of its own, by thinkID when the upstream named it
	thinkNew bool
	thinkID  string
	output   []any
	col      collector
	named    map[string]nsTool // the request's namespaced tools
	call     Part              // open function call, even after hidden thinking
}

// callTo names the tool a function_call item is to as the client knows it:
// a namespaced tool by its name and namespace, not the flat name the model used.
func callTo(item map[string]any, name string, named map[string]nsTool) map[string]any {
	if q := named[name]; q.Search {
		// Codex runs its tool search itself, from the item it knows it by
		args, _ := item["arguments"].(string)
		delete(item, "name")
		item["type"], item["execution"], item["arguments"] = "tool_search_call", "client", searchCallArgs(args)
	} else if q.Custom {
		// a custom tool's call carries its free-form input, not arguments
		args, _ := item["arguments"].(string)
		delete(item, "arguments")
		item["type"], item["name"], item["input"] = "custom_tool_call", q.Name, ""
		if args != "" {
			item["input"] = customInput(args)
		}
		if q.Namespace != "" {
			item["namespace"] = q.Namespace
		}
	} else if q, ok := named[name]; ok {
		item["name"], item["namespace"] = q.Name, q.Namespace
		// nothing here seals arguments; Codex reads a namespaced call
		// without this list as sealed
		item["encrypted_function_args"] = []any{}
	} else {
		item["name"] = name
	}
	return item
}

// itemPrefix is the prefix of a call item's id, by its type.
func itemPrefix(item map[string]any) string {
	if t, _ := item["type"].(string); openaiItemPrefix[t] != "" {
		return openaiItemPrefix[t]
	}
	return "fc_"
}

func (e *responsesEncoder) send(typ string, fields map[string]any) {
	fields["type"] = typ
	fields["sequence_number"] = e.seq
	e.seq++
	e.w.Event(typ, fields)
}

func (e *responsesEncoder) response(status string, extra map[string]any) map[string]any {
	// a list, never null, before any item
	output := e.output
	if output == nil {
		output = []any{}
	}
	out := map[string]any{
		"id": e.id, "object": "response", "created_at": e.created, "status": status,
		"model": e.model, "output": output, "parallel_tool_calls": true, "tool_choice": "auto", "tools": []any{},
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func (e *responsesEncoder) start(ev Event) {
	if e.started {
		return
	}
	e.started, e.item = true, -1
	e.id, e.created = ev.MsgID, now(e.clk).Unix()
	if e.id == "" {
		e.id = newID()
	}
	if !strings.HasPrefix(e.id, "resp_") {
		e.id = "resp_" + e.id
	}
	if ev.Model != "" {
		e.model = ev.Model
	}
	e.send("response.created", map[string]any{"response": e.response("in_progress", nil)})
	e.send("response.in_progress", map[string]any{"response": e.response("in_progress", nil)})
}

// closeItem closes the open item.
func (e *responsesEncoder) closeItem() {
	if e.open == "" {
		return
	}
	var item any
	switch e.open {
	case Text:
		t := e.text.String()
		e.send("response.output_text.done", map[string]any{"item_id": e.itemID, "output_index": e.item, "content_index": 0, "text": t, "logprobs": []any{}})
		part := map[string]any{"type": "output_text", "text": t, "annotations": []any{}, "logprobs": []any{}}
		e.send("response.content_part.done", map[string]any{"item_id": e.itemID, "output_index": e.item, "content_index": 0, "part": part})
		item = map[string]any{"id": e.itemID, "type": "message", "role": "assistant", "status": "completed", "content": []map[string]any{part}}
	case Thinking:
		t := e.text.String()
		e.send("response.reasoning_summary_text.done", map[string]any{"item_id": e.itemID, "output_index": e.item, "summary_index": 0, "text": t})
		part := map[string]any{"type": "summary_text", "text": t}
		e.send("response.reasoning_summary_part.done", map[string]any{"item_id": e.itemID, "output_index": e.item, "summary_index": 0, "part": part})
		item = map[string]any{"id": e.itemID, "type": "reasoning", "status": "completed", "summary": []map[string]any{part}}
	case ToolCall:
		args := strings.TrimSpace(e.text.String())
		if args == "" {
			args = "{}"
		}
		p := e.call
		if q := e.named[p.Name]; !q.Search && !q.Custom {
			e.send("response.function_call_arguments.done", callTo(map[string]any{"item_id": e.itemID, "output_index": e.item, "call_id": p.ID, "arguments": args}, p.Name, e.named))
		}
		item = callTo(map[string]any{"id": e.itemID, "type": "function_call", "status": "completed", "call_id": p.ID, "arguments": args}, p.Name, e.named)
	}
	e.send("response.output_item.done", map[string]any{"output_index": e.item, "item": item})
	e.output = append(e.output, item)
	e.open, e.text = "", strings.Builder{}
}

func (e *responsesEncoder) openItem(k Kind, prefix string, item map[string]any) {
	e.closeItem()
	e.item++
	e.open, e.itemID = k, prefix+newID()
	if k == Thinking && e.thinkID != "" {
		e.itemID = e.thinkID
	}
	e.thinkNew, e.thinkID = false, ""
	item["id"] = e.itemID
	item["status"] = "in_progress"
	e.send("response.output_item.added", map[string]any{"output_index": e.item, "item": item})
}

func (e *responsesEncoder) event(ev Event) {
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
		if e.open != Text {
			e.openItem(Text, "msg_", map[string]any{"type": "message", "role": "assistant", "content": []any{}})
			e.send("response.content_part.added", map[string]any{
				"item_id": e.itemID, "output_index": e.item, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}, "logprobs": []any{}},
			})
		}
		e.text.WriteString(ev.Text)
		e.send("response.output_text.delta", map[string]any{"item_id": e.itemID, "output_index": e.item, "content_index": 0, "delta": ev.Text, "logprobs": []any{}})
	case KThink:
		if ev.Text == "" {
			return
		}
		if e.open != Thinking || e.thinkNew {
			e.openItem(Thinking, "rs_", map[string]any{"type": "reasoning", "summary": []any{}})
			e.send("response.reasoning_summary_part.added", map[string]any{
				"item_id": e.itemID, "output_index": e.item, "summary_index": 0,
				"part": map[string]any{"type": "summary_text", "text": ""},
			})
		}
		e.text.WriteString(ev.Text)
		e.send("response.reasoning_summary_text.delta", map[string]any{"item_id": e.itemID, "output_index": e.item, "summary_index": 0, "delta": ev.Text})
	case KThinkStart:
		e.thinkNew, e.thinkID = true, ""
		if strings.HasPrefix(ev.ID, "rs_") {
			e.thinkID = ev.ID
		}
	case KToolStart:
		if ev.ID == "" {
			ev.ID = "call_" + newID()
		}
		// Open (and so close the previous item) before recording this call:
		// closeItem reads the call ID from e.call.
		item := callTo(map[string]any{"type": "function_call", "call_id": ev.ID, "arguments": ""}, ev.Name, e.named)
		e.openItem(ToolCall, itemPrefix(item), item)
		e.call = Part{Kind: ToolCall, ID: ev.ID, Name: ev.Name}
		e.col.add(ev)
		return
	case KToolArgs:
		if e.open == ToolCall && ev.Text != "" {
			e.text.WriteString(ev.Text)
			// a custom tool's input is whole only once its arguments are
			if !e.named[e.call.Name].Custom {
				e.send("response.function_call_arguments.delta", map[string]any{"item_id": e.itemID, "output_index": e.item, "delta": ev.Text})
			}
		}
	case KError:
		e.closeItem()
		// OpenGent's own fixed text: the upstream's error is not passed on (D-078)
		e.send("response.failed", map[string]any{"response": e.response("failed", map[string]any{"error": map[string]any{"code": "server_error", "message": errorEventText(ev)}})})
	}
	e.col.add(ev)
}

// keepalive is response.in_progress again: Codex's idle timeout counts
// events only, an SSE comment never reaching it.
func (e *responsesEncoder) keepalive() {
	if !e.started {
		e.start(Event{}) // response.created and response.in_progress
		return
	}
	e.send("response.in_progress", map[string]any{"response": e.response("in_progress", nil)})
}

func (e *responsesEncoder) finish() {
	if !e.started {
		e.start(Event{})
	}
	e.closeItem()
	res := e.col.finish()
	status, typ := "completed", "response.completed"
	extra := map[string]any{"usage": res.Usage.responses(), "incomplete_details": nil}
	if res.Stop == "length" || res.Stop == "filter" {
		status, typ = "incomplete", "response.incomplete"
		reason := "max_output_tokens"
		if res.Stop == "filter" {
			reason = "content_filter"
		}
		extra["incomplete_details"] = map[string]any{"reason": reason}
	}
	e.send(typ, map[string]any{"response": e.response(status, extra)})
}

// renderResponses is the non-streaming reply.
func renderResponses(res Result, model string, named map[string]nsTool, clk clock.Clock) []byte {
	output := []any{}
	for _, p := range res.Parts {
		switch p.Kind {
		case Text:
			output = append(output, map[string]any{
				"id": "msg_" + newID(), "type": "message", "role": "assistant", "status": "completed",
				"content": []map[string]any{{"type": "output_text", "text": p.Text, "annotations": []any{}}},
			})
		case Thinking:
			if p.Text == "" {
				continue // another API's sealed thinking, or only its signature
			}
			output = append(output, map[string]any{
				"id": "rs_" + newID(), "type": "reasoning", "status": "completed",
				"summary": []map[string]any{{"type": "summary_text", "text": p.Text}},
			})
		case ToolCall:
			id := p.ID
			if id == "" {
				id = "call_" + newID()
			}
			item := callTo(map[string]any{
				"type": "function_call", "status": "completed",
				"call_id": id, "arguments": argsString(p),
			}, p.Name, named)
			item["id"] = itemPrefix(item) + newID()
			output = append(output, item)
		}
	}
	id := res.ID
	if id == "" {
		id = newID()
	}
	if !strings.HasPrefix(id, "resp_") {
		id = "resp_" + id
	}
	if res.Model != "" {
		model = res.Model
	}
	status := "completed"
	var incomplete any
	switch res.Stop {
	case "length":
		status, incomplete = "incomplete", map[string]any{"reason": "max_output_tokens"}
	case "filter":
		status, incomplete = "incomplete", map[string]any{"reason": "content_filter"}
	}
	return marshal(map[string]any{
		"id": id, "object": "response", "created_at": now(clk).Unix(), "status": status,
		"model": model, "output": output, "usage": res.Usage.responses(), "incomplete_details": incomplete,
		"parallel_tool_calls": true, "tool_choice": "auto", "tools": []any{}, "error": nil,
	})
}

// joinResponsesToolRuns moves items that a steer or notice placed inside a run
// of function_call / function_call_output items to after the run so strict
// Responses upstreams do not reject the call's output (9698622e0).
func joinResponsesToolRuns(input []any) []any {
	type kind struct {
		typ, role, callID string
	}
	items := make([]kind, len(input))
	hasCall := false
	for i, raw := range input {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		role, _ := m["role"].(string)
		callID, _ := m["call_id"].(string)
		items[i] = kind{typ: typ, role: role, callID: callID}
		if strings.HasSuffix(typ, "_call") {
			hasCall = true
		}
	}
	if !hasCall {
		return input
	}
	isResult := func(it kind) bool { return it.callID != "" && strings.HasSuffix(it.typ, "_output") }
	answeredLater := make([]bool, len(input))
	ahead := map[string]bool{}
	for i := len(items) - 1; i >= 0; i-- {
		switch it := items[i]; {
		case isResult(it):
			ahead[it.callID] = true
		case it.callID != "":
			answeredLater[i] = ahead[it.callID]
		}
	}
	modelsOwn := func(it kind) bool {
		return it.typ == "reasoning" || (it.typ == "message" && it.role == "assistant") || strings.HasSuffix(it.typ, "_call")
	}
	out := make([]any, 0, len(input))
	kinds := make([]kind, 0, len(input))
	var held []any
	moved := false
	open := map[string]bool{}
	answering := false
	first := 0
	for i, raw := range input {
		it := items[i]
		switch {
		case isResult(it):
			if open[it.callID] {
				delete(open, it.callID)
				answering = true
			}
		case it.callID != "":
			if answeredLater[i] {
				if len(open) == 0 {
					first = len(out)
				}
				open[it.callID] = true
			}
		case len(open) > 0 && (answering || !modelsOwn(it)):
			held, moved = append(held, raw), true
			continue
		case len(open) > 0 && it.typ == "message":
			from := len(out)
			for from > first && kinds[from-1].typ == "reasoning" {
				from--
			}
			seg := append(append([]any(nil), out[from:]...), raw)
			segKinds := append(append([]kind(nil), kinds[from:]...), it)
			out = slices.Insert(out[:from], first, seg...)
			kinds = slices.Insert(kinds[:from], first, segKinds...)
			first += len(seg)
			moved = true
			continue
		}
		out = append(out, raw)
		kinds = append(kinds, it)
		if len(open) == 0 && len(held) > 0 {
			out = append(out, held...)
			kinds = append(kinds, make([]kind, len(held))...)
			held, answering = nil, false
		}
	}
	out = append(out, held...)
	if !moved {
		return input
	}
	return out
}

// searchCallArgs parses a tool_search_call's JSON arguments and normalizes
// whole-number floats such as 8.0 to integers such as 8 so Codex accepts
// usize fields like limit (a0ff869ba). Strings and non-integers stay as sent.
func searchCallArgs(args string) json.RawMessage {
	raw := parseArgs(args)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	var changed bool
	v, changed = normalizeWholeNumbers(v)
	if !changed {
		return raw
	}
	return marshal(v)
}

func normalizeWholeNumbers(v any) (any, bool) {
	switch x := v.(type) {
	case map[string]any:
		changed := false
		for k, val := range x {
			nv, ch := normalizeWholeNumbers(val)
			if ch {
				x[k] = nv
				changed = true
			}
		}
		return x, changed
	case []any:
		changed := false
		for i, val := range x {
			nv, ch := normalizeWholeNumbers(val)
			if ch {
				x[i] = nv
				changed = true
			}
		}
		return x, changed
	case json.Number:
		s := x.String()
		if !strings.ContainsAny(s, ".eE") {
			return x, false
		}
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return x, false
		}
		const maxExactInt = 1 << 53
		if f < -maxExactInt || f > maxExactInt {
			return x, false
		}
		return int64(f), true
	default:
		return v, false
	}
}
