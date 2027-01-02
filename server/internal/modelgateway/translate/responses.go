// 来源：yetone/magpie internal/gateway/responses.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md），
// 以及 codex_backend.go 的 openaiItemPrefix。

package translate

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

type rItem struct {
	Type      string          `json:"type,omitempty"`
	Role      string          `json:"role,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	ID        string          `json:"id,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Namespace string          `json:"namespace,omitempty"`
	Arguments rArgs           `json:"arguments,omitempty"`
	Input     string          `json:"input,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
	Status    string          `json:"status,omitempty"`
	Tools     []rTool         `json:"tools,omitempty"`
	FileData  string          `json:"file_data,omitempty"`
	FileID    string          `json:"file_id,omitempty"`
	Filename  string          `json:"filename,omitempty"`
	Summary   []rText         `json:"summary,omitempty"`
}

type rArgs string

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
	Tools       []rTool         `json:"tools,omitempty"`
	Execution   string          `json:"execution,omitempty"`
	Format      *rFormat        `json:"format,omitempty"`
}

type rFormat struct {
	Type       string `json:"type"`
	Syntax     string `json:"syntax,omitempty"`
	Definition string `json:"definition,omitempty"`
}

var customSchema = json.RawMessage(`{"type":"object","properties":{"input":{"type":"string","description":"The tool's free-form input, the whole of it, exactly as it is to be run."}},"required":["input"],"additionalProperties":false}`)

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

const toolSearch = "tool_search"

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
	var found []rTool
	inputFirst := firstJSONByte(q.Input)
	var s string
	if inputFirst != '[' && json.Unmarshal(q.Input, &s) == nil {
		r.Messages = append(r.Messages, Message{Role: "user", Parts: []Part{{Kind: Text, Text: s}}})
	} else {
		var items []rItem
		if json.Unmarshal(q.Input, &items) != nil {
			return nil, ErrInvalidRequest
		}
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
	for i, t := range append(q.Tools, found...) {
		switch t.Type {
		case "function":
			offer(i, Tool{Name: t.Name, Description: t.Description, Schema: unsealed(t.Parameters), Strict: t.Strict != nil && *t.Strict}, nsTool{})
		case "custom":
			offer(i, Tool{Name: t.Name, Description: customDescription(t), Schema: customSchema}, nsTool{Name: t.Name, Custom: true})
		case "namespace":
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
	switch firstJSONByte(q.ToolChoice) {
	case '"':
		var tc string
		if json.Unmarshal(q.ToolChoice, &tc) == nil {
			r.ToolChoice = tc
		}
	case '{':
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

func extractImageURL(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	if raw[0] == '{' {
		var obj struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			return obj.URL
		}
	}
	return ""
}

func responsesParts(raw json.RawMessage) []Part {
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
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		ImageURL json.RawMessage `json:"image_url"`
		FileData string          `json:"file_data"`
		FileID   string          `json:"file_id"`
		Filename string          `json:"filename"`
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
			if u := extractImageURL(it.ImageURL); u != "" {
				out = append(out, imagePart(u))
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

func buildResponses(r *Request, model string) []byte {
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
		}
		flushMsg()
	}
	if input == nil {
		input = []any{}
	} else {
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
	if r.Temp != nil {
		out["temperature"] = *r.Temp
	}
	if r.TopP != nil {
		out["top_p"] = *r.TopP
	}
	if r.Effort != "" && !r.ThinkOff {
		out["reasoning"] = map[string]any{"effort": openAIEffortFamily(model).fit(r.Effort, r.EffortRoundDown), "summary": "auto"}
	} else if r.Thinking && !r.ThinkOff {
		out["reasoning"] = map[string]any{"summary": "auto"}
	}
	// external: OpenAI rejects include=reasoning.encrypted_content on non-reasoning models.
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
			// external: ChatGPT backend defaults omitted tool schema strict flags to true.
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

func (u rUsage) usage() Usage {
	d := u.InputTokensDetails
	in := clampTokenCount(u.InputTokens)
	cr := clampTokenCount(d.CachedTokens)
	cw := clampTokenCount(d.CacheWriteTokens)
	return Usage{
		Input: satSubToken(in, satAddToken(cr, cw)), Output: clampTokenCount(u.OutputTokens),
		CacheRead: cr, CacheWrite: cw, Reasoning: clampTokenCount(u.OutputTokensDetails.ReasoningTokens),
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

type responsesDecoder struct {
	started           bool
	called            bool
	calling           bool
	streamedAnonThink bool
	streamedAnonText  bool
	emittedItemIDs    map[string]struct{}
	emittedCallIDs    map[string]struct{}
	emittedIndices    map[int]struct{}
	activeCallID      string
	args              []byte
	argsTracker       jsonCompleteTracker
	full              string
	deferred          []Event
	deferredBytes     int
	waiting           []*rCall
	lastAdded         *rCall
	giving            *rCall
	active            *rCall
	releasedIDs       map[string]struct{}
	releasedIdx       map[int]struct{}
	strBuf            []byte
	idBuf             []byte
}

func (d *responsesDecoder) markEmitted(itemID string, index *int) {
	if itemID != "" {
		if d.emittedItemIDs == nil {
			d.emittedItemIDs = make(map[string]struct{})
		}
		d.emittedItemIDs[itemID] = struct{}{}
	}
	if index != nil {
		if d.emittedIndices == nil {
			d.emittedIndices = make(map[int]struct{})
		}
		d.emittedIndices[*index] = struct{}{}
	}
}

func (d *responsesDecoder) markEmittedBytes(itemID []byte, hasIdx bool, idx int) {
	if len(itemID) > 0 {
		if d.emittedItemIDs == nil {
			d.emittedItemIDs = make(map[string]struct{})
		}
		if _, ok := d.emittedItemIDs[string(itemID)]; !ok {
			d.emittedItemIDs[string(itemID)] = struct{}{}
		}
	}
	if hasIdx {
		if d.emittedIndices == nil {
			d.emittedIndices = make(map[int]struct{})
		}
		d.emittedIndices[idx] = struct{}{}
	}
}

func (d *responsesDecoder) markCallID(callID string) {
	if callID == "" {
		return
	}
	if d.emittedCallIDs == nil {
		d.emittedCallIDs = make(map[string]struct{})
	}
	d.emittedCallIDs[callID] = struct{}{}
}

func (d *responsesDecoder) alreadyEmittedItem(idx int, it rItem) bool {
	if it.ID != "" {
		if _, ok := d.emittedItemIDs[it.ID]; ok {
			return true
		}
		if _, ok := d.releasedIDs[it.ID]; ok {
			return true
		}
	}
	if _, ok := d.emittedIndices[idx]; ok {
		return true
	}
	if _, ok := d.releasedIdx[idx]; ok {
		return true
	}
	return false
}

func finalFunctionCallArgs(output []rItem, itemID, callID string, hasIndex bool, index int) string {
	for idx, it := range output {
		if it.Type != "function_call" || len(it.Arguments) == 0 {
			continue
		}
		if itemID != "" && it.ID != "" && it.ID == itemID {
			return string(it.Arguments)
		}
		if callID != "" && it.CallID != "" && it.CallID == callID {
			return string(it.Arguments)
		}
		if hasIndex && idx == index && (itemID == "" || it.ID == "" || it.ID == itemID) && (callID == "" || it.CallID == "" || it.CallID == callID) {
			return string(it.Arguments)
		}
	}
	return ""
}

func (d *responsesDecoder) supplementCallArgs(output []rItem) {
	if len(output) == 0 {
		return
	}
	if d.calling {
		var itemID string
		var hasIdx bool
		var idx int
		if d.active != nil {
			itemID, hasIdx, idx = d.active.itemID, d.active.hasIndex, d.active.index
		}
		if finalArgs := finalFunctionCallArgs(output, itemID, d.activeCallID, hasIdx, idx); finalArgs != "" {
			d.full = pickArgs(d.full, finalArgs)
		}
	}
	for _, c := range d.waiting {
		if finalArgs := finalFunctionCallArgs(output, c.itemID, c.callID, c.hasIndex, c.index); finalArgs != "" {
			c.finalArgs = pickArgs(c.finalArgs, finalArgs)
		}
	}
}

func (d *responsesDecoder) emitListedOutput(output []rItem, allowCalls bool, emit func(Event)) {
	skipAnonThink := d.streamedAnonThink
	skipAnonText := d.streamedAnonText
	for idx, it := range output {
		if d.alreadyEmittedItem(idx, it) {
			continue
		}
		switch it.Type {
		case "reasoning":
			if skipAnonThink {
				skipAnonThink = false
				continue
			}
			var think strings.Builder
			for _, sm := range it.Summary {
				if sm.Text != "" {
					if think.Len() > 0 {
						think.WriteString("\n\n")
					}
					think.WriteString(sm.Text)
				}
			}
			if think.Len() == 0 && len(it.Content) > 0 {
				var content []rText
				if json.Unmarshal(it.Content, &content) == nil {
					for _, cp := range content {
						if cp.Text != "" {
							if think.Len() > 0 {
								think.WriteString("\n\n")
							}
							think.WriteString(cp.Text)
						}
					}
				}
			}
			if think.Len() > 0 {
				i := idx
				d.markEmitted(it.ID, &i)
				emit(Event{Kind: KThinkStart, ID: it.ID})
				emit(Event{Kind: KThink, Text: think.String()})
			}
		case "message":
			if skipAnonText {
				skipAnonText = false
				continue
			}
			emittedAny := false
			for _, p := range responsesParts(it.Content) {
				if p.Kind == Text && p.Text != "" {
					emittedAny = true
					emit(Event{Kind: KText, Text: p.Text})
				}
			}
			if emittedAny {
				i := idx
				d.markEmitted(it.ID, &i)
			}
		case "function_call":
			if !allowCalls || it.Status == "incomplete" || it.Name == "" {
				continue
			}
			if it.CallID != "" {
				if _, ok := d.emittedCallIDs[it.CallID]; ok {
					continue
				}
			}
			d.called = true
			i := idx
			d.markEmitted(it.ID, &i)
			d.markCallID(it.CallID)
			emit(Event{Kind: KToolStart, ID: it.CallID, Name: it.Name})
			if args := string(it.Arguments); args != "" {
				emit(Event{Kind: KToolArgs, Text: args})
			}
		}
	}
}

type rCall struct {
	itemID     string
	callID     string
	index      int
	hasIndex   bool
	lines      [][]byte
	argBuf     []byte
	argTracker jsonCompleteTracker
	finalArgs  string
	done       bool
	anonArgs   bool
	ended      bool
}

func (c *rCall) argsReady() bool {
	return c.done || (c.anonArgs && c.argTracker.completeContainer(c.argBuf))
}

func (c *rCall) mergeIdentity(itemID string, index *int) {
	if c.itemID == "" && itemID != "" {
		c.itemID = itemID
	}
	if !c.hasIndex && index != nil {
		c.index = *index
		c.hasIndex = true
	}
}

func (c *rCall) matchesExplicit(itemID string, index *int) bool {
	if itemID != "" && c.itemID != "" && c.itemID != itemID {
		return false
	}
	if index != nil && c.hasIndex && c.index != *index {
		return false
	}
	return (itemID != "" && c.itemID == itemID) || (index != nil && c.hasIndex && c.index == *index)
}

func (c *rCall) matchesExplicitBytes(itemID []byte, hasIdx bool, idx int) bool {
	if len(itemID) > 0 && c.itemID != "" && string(itemID) != c.itemID {
		return false
	}
	if hasIdx && c.hasIndex && c.index != idx {
		return false
	}
	return (len(itemID) > 0 && c.itemID == string(itemID)) || (hasIdx && c.hasIndex && c.index == idx)
}

func (d *responsesDecoder) isReleased(itemID string, index *int) bool {
	if itemID != "" {
		_, ok := d.releasedIDs[itemID]
		return ok
	}
	if index != nil {
		_, ok := d.releasedIdx[*index]
		return ok
	}
	return false
}

func (d *responsesDecoder) skipEvent(itemID string, index *int) bool {
	if d.calling && d.active != nil && d.active.matchesExplicit(itemID, index) {
		d.active.mergeIdentity(itemID, index)
		return false
	}
	if d.isReleased(itemID, index) {
		return true
	}
	return d.calling && d.active != nil && (itemID != "" || index != nil)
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
			if c.hasIndex && c.index == *index && (itemID == "" || c.itemID == "" || c.itemID == itemID) {
				return c
			}
		}
	}
	if itemID == "" && index == nil {
		if d.lastAdded != nil && !d.lastAdded.ended && slices.Contains(d.waiting, d.lastAdded) {
			return d.lastAdded
		}
		if !d.calling {
			for _, c := range d.waiting {
				if !c.ended {
					return c
				}
			}
		}
	}
	return nil
}

func (d *responsesDecoder) give(c *rCall, emit func(Event)) error {
	d.waiting = slices.DeleteFunc(d.waiting, func(w *rCall) bool { return w == c })
	if d.lastAdded == c {
		d.lastAdded = nil
	}
	d.giving = c
	defer func() { d.giving = nil }()
	for _, line := range c.lines {
		if _, err := d.decodeFull(line, emit); err != nil {
			return err
		}
	}
	if d.calling && c.finalArgs != "" {
		d.full = pickArgs(d.full, c.finalArgs)
	}
	return nil
}

func (d *responsesDecoder) giveWaiting(all bool, emit func(Event)) error {
	return d.giveWaitingWhere(all, false, emit)
}

func (d *responsesDecoder) giveWaitingWhere(all, includeReady bool, emit func(Event)) error {
	calls := slices.Clone(d.waiting)
	slices.SortStableFunc(calls, func(a, b *rCall) int { return a.index - b.index })
	for _, c := range calls {
		if all || c.ended || (includeReady && c.argsReady()) {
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

const maxDeferredResponsesBytes = 256 << 10

func (d *responsesDecoder) callIncomplete() bool {
	if !d.calling || d.full != "" {
		return false
	}
	return !d.argsTracker.complete(d.args)
}

func (d *responsesDecoder) deferWhileCalling(ev Event, emit func(Event)) bool {
	if !d.callIncomplete() {
		return false
	}
	if d.deferredBytes+ev.textLen() > maxDeferredResponsesBytes {
		d.endCall(emit)
		return false
	}
	ev = ev.materialize()
	d.deferred = append(d.deferred, ev)
	d.deferredBytes += len(ev.Text)
	return true
}

func (d *responsesDecoder) flushDeferred(emit func(Event)) {
	if len(d.deferred) == 0 {
		return
	}
	queued := d.deferred
	d.deferred = nil
	d.deferredBytes = 0
	for _, ev := range queued {
		emit(ev)
	}
}

func (d *responsesDecoder) endCall(emit func(Event)) {
	if !d.calling {
		d.flushDeferred(emit)
		return
	}
	d.calling = false
	if d.active != nil {
		if d.active.itemID != "" {
			if d.releasedIDs == nil {
				d.releasedIDs = make(map[string]struct{})
			}
			d.releasedIDs[d.active.itemID] = struct{}{}
		}
		if d.active.hasIndex {
			if d.releasedIdx == nil {
				d.releasedIdx = make(map[int]struct{})
			}
			d.releasedIdx[d.active.index] = struct{}{}
		}
		d.active = nil
	}
	args := pickArgs(string(d.args), d.full)
	if cap(d.args) > 256<<10 {
		d.args = nil
	} else {
		d.args = d.args[:0]
	}
	d.argsTracker.reset()
	d.full = ""
	d.activeCallID = ""
	if args != "" {
		emit(Event{Kind: KToolArgs, Text: args})
	}
	d.flushDeferred(emit)
}

func pickArgs(streamed, done string) string {
	f := strings.TrimSpace(done)
	if f == "" {
		return streamed
	}
	s := strings.TrimSpace(streamed)
	switch sv, fv := json.Valid([]byte(s)), json.Valid([]byte(f)); {
	case fv && (!sv || len(f) > len(s)):
		return done
	case sv:
		return streamed
	default:
		return done
	}
}

func (d *responsesDecoder) decode(data string, emit func(Event)) error {
	_, err := d.decodeBytes([]byte(data), false, emit)
	return err
}

func (d *responsesDecoder) decodeBytes(data []byte, borrow bool, emit func(Event)) (bool, error) {
	var topBuf [12]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(data, topBuf[:])
	if !ok {
		return false, nil
	}
	if overflow {
		return d.decodeFull(data, emit)
	}
	var typeRaw, deltaRaw, itemIDRaw, outputIndexRaw []byte
	var hasType, hasDelta, hasItemID, hasOutIdx, hasFold bool
	for i := range n {
		f := topBuf[i]
		switch {
		case f.KeyEquals(data, "type"):
			typeRaw, hasType = f.ValRaw(data), true
		case f.KeyEquals(data, "delta"):
			deltaRaw, hasDelta = f.ValRaw(data), true
		case f.KeyEquals(data, "item_id"):
			itemIDRaw, hasItemID = f.ValRaw(data), true
		case f.KeyEquals(data, "output_index"):
			outputIndexRaw, hasOutIdx = f.ValRaw(data), true
		case f.KeyEquals(data, "item") || f.KeyEquals(data, "arguments") || f.KeyEquals(data, "response"):
			hasFold = true
		case fieldMayFold(data, f):
			if f.KeyEqualFold(data, "type") || f.KeyEqualFold(data, "delta") ||
				f.KeyEqualFold(data, "item_id") || f.KeyEqualFold(data, "output_index") ||
				f.KeyEqualFold(data, "item") || f.KeyEqualFold(data, "arguments") ||
				f.KeyEqualFold(data, "response") {
				hasFold = true
			}
		}
	}
	if hasFold {
		return d.decodeFull(data, emit)
	}
	if !hasType {
		return false, nil
	}
	ended := isUpstreamEndType(typeRaw)
	if len(typeRaw) < 2 || typeRaw[0] != '"' {
		return ended, nil
	}
	switch {
	case wire.JSONStringEquals(typeRaw, "response.output_text.delta"):
		return d.decodeFastTextDelta(data, KText, deltaRaw, hasDelta, itemIDRaw, hasItemID, outputIndexRaw, hasOutIdx, borrow, emit)
	case wire.JSONStringEquals(typeRaw, "response.reasoning_summary_text.delta"),
		wire.JSONStringEquals(typeRaw, "response.reasoning_text.delta"),
		wire.JSONStringEquals(typeRaw, "response.reasoning.delta"),
		wire.JSONStringEquals(typeRaw, "response.reasoning_summary.delta"):
		return d.decodeFastTextDelta(data, KThink, deltaRaw, hasDelta, itemIDRaw, hasItemID, outputIndexRaw, hasOutIdx, borrow, emit)
	case wire.JSONStringEquals(typeRaw, "response.function_call_arguments.delta"):
		if d.giving != nil || len(d.waiting) > 0 {
			return d.decodeFull(data, emit)
		}
		var itemIDBytes []byte
		if hasItemID && !isJSONNull(itemIDRaw) {
			nextIDBuf, idb, iok := decodeScratchValidatedString(d.idBuf, itemIDRaw)
			if !iok {
				return d.decodeFull(data, emit)
			}
			d.idBuf = nextIDBuf
			itemIDBytes = idb
		}
		hasIdx := false
		idx := 0
		if hasOutIdx && !isJSONNull(outputIndexRaw) {
			var iok bool
			idx, iok = parseJSONInt(outputIndexRaw)
			if !iok {
				return d.decodeFull(data, emit)
			}
			hasIdx = true
		}
		if d.calling && d.active != nil {
			if d.active.matchesExplicitBytes(itemIDBytes, hasIdx, idx) {
				if d.active.itemID == "" && len(itemIDBytes) > 0 {
					d.active.itemID = string(itemIDBytes)
				}
				if !d.active.hasIndex && hasIdx {
					d.active.index = idx
					d.active.hasIndex = true
				}
			} else if len(itemIDBytes) > 0 || hasIdx {
				return false, nil
			}
		} else if len(d.releasedIDs) > 0 || len(d.releasedIdx) > 0 {
			if len(itemIDBytes) > 0 {
				if _, rel := d.releasedIDs[string(itemIDBytes)]; rel {
					return false, nil
				}
			} else if hasIdx {
				if _, rel := d.releasedIdx[idx]; rel {
					return false, nil
				}
			}
		}
		if d.calling {
			nextDst, val, tok := decodeScratchValidatedString(d.strBuf, deltaRaw)
			if !tok {
				d.idBuf = capScratch(d.idBuf)
				return d.decodeFull(data, emit)
			}
			d.strBuf = nextDst
			if len(val) > 0 {
				d.args = append(d.args, val...)
				d.argsTracker.feedBytes(val)
			}
			d.strBuf = capScratch(d.strBuf)
			d.idBuf = capScratch(d.idBuf)
			return false, nil
		}
		nextDst, txt, txtBuf, rawJSON, tok := decodeValidatedEventText(d.strBuf, deltaRaw, borrow)
		if !tok {
			d.idBuf = capScratch(d.idBuf)
			return d.decodeFull(data, emit)
		}
		d.strBuf = nextDst
		emit(Event{Kind: KToolArgs, Text: txt, textBuf: txtBuf, rawJSON: rawJSON})
		d.strBuf = capScratch(d.strBuf)
		d.idBuf = capScratch(d.idBuf)
		return false, nil
	case wire.JSONStringEquals(typeRaw, "response.created"),
		wire.JSONStringEquals(typeRaw, "response.output_item.added"),
		wire.JSONStringEquals(typeRaw, "response.function_call_arguments.done"),
		wire.JSONStringEquals(typeRaw, "response.output_item.done"),
		wire.JSONStringEquals(typeRaw, "response.completed"),
		wire.JSONStringEquals(typeRaw, "response.incomplete"),
		wire.JSONStringEquals(typeRaw, "response.failed"),
		wire.JSONStringEquals(typeRaw, "error"):
		fullEnded, err := d.decodeFull(data, emit)
		return ended || fullEnded, err
	default:
		return ended, nil
	}
}

func (d *responsesDecoder) decodeFastTextDelta(
	data []byte,
	kind EventKind,
	deltaRaw []byte,
	hasDelta bool,
	itemIDRaw []byte,
	hasItemID bool,
	outputIndexRaw []byte,
	hasOutIdx bool,
	borrow bool,
	emit func(Event),
) (bool, error) {
	var itemIDBytes []byte
	if hasItemID && !isJSONNull(itemIDRaw) {
		nextIDBuf, idb, iok := decodeScratchValidatedString(d.idBuf, itemIDRaw)
		if !iok {
			return d.decodeFull(data, emit)
		}
		d.idBuf = nextIDBuf
		itemIDBytes = idb
	}
	hasIdx := false
	idx := 0
	if hasOutIdx && !isJSONNull(outputIndexRaw) {
		var iok bool
		idx, iok = parseJSONInt(outputIndexRaw)
		if !iok {
			return d.decodeFull(data, emit)
		}
		hasIdx = true
	}
	var txt string
	var txtBuf, rawJSON []byte
	if hasDelta {
		var tok bool
		d.strBuf, txt, txtBuf, rawJSON, tok = decodeValidatedEventText(d.strBuf, deltaRaw, borrow)
		if !tok {
			return d.decodeFull(data, emit)
		}
	}
	ev := Event{Kind: kind, Text: txt, textBuf: txtBuf, rawJSON: rawJSON}
	if ev.hasText() {
		if len(itemIDBytes) == 0 && !hasIdx {
			if kind == KText {
				d.streamedAnonText = true
			} else {
				d.streamedAnonThink = true
			}
		} else {
			d.markEmittedBytes(itemIDBytes, hasIdx, idx)
		}
	}
	if d.calling && d.deferWhileCalling(ev, emit) {
		d.strBuf = capScratch(d.strBuf)
		d.idBuf = capScratch(d.idBuf)
		return false, nil
	}
	if d.calling || len(d.deferred) > 0 {
		d.endCall(emit)
	}
	emit(ev)
	d.strBuf = capScratch(d.strBuf)
	d.idBuf = capScratch(d.idBuf)
	return false, nil
}

func (d *responsesDecoder) decodeFull(data []byte, emit func(Event)) (bool, error) {
	var ev struct {
		Type        string `json:"type"`
		Delta       string `json:"delta"`
		Item        rItem  `json:"item"`
		ItemID      string `json:"item_id"`
		OutputIndex *int   `json:"output_index"`
		Arguments   string `json:"arguments"`
		Response    struct {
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
	if json.Unmarshal(data, &ev) != nil {
		var typOnly struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(data, &typOnly) == nil {
			switch typOnly.Type {
			case "message_stop", "error", "response.completed", "response.incomplete", "response.failed":
				return true, nil
			}
		}
		return false, nil
	}
	ended := false
	switch ev.Type {
	case "message_stop", "error", "response.completed", "response.incomplete", "response.failed":
		ended = true
	}
	switch ev.Type {
	case "response.created":
		if !d.started {
			d.started = true
			emit(Event{Kind: KStart, MsgID: ev.Response.ID, Model: ev.Response.Model})
		}
	case "response.output_item.added":
		if ev.Item.Type == "function_call" && d.giving == nil {
			if ev.Item.ID != "" || ev.OutputIndex != nil {
				c := &rCall{itemID: ev.Item.ID, callID: ev.Item.CallID, lines: [][]byte{append([]byte(nil), data...)}}
				if ev.OutputIndex != nil {
					c.index = *ev.OutputIndex
					c.hasIndex = true
				}
				d.waiting = append(d.waiting, c)
				d.lastAdded = c
				return ended, nil
			}
			if err := d.giveWaitingWhere(false, true, emit); err != nil {
				return ended, err
			}
			d.lastAdded = nil
		}
		if ev.Item.Type == "reasoning" {
			if d.deferWhileCalling(Event{Kind: KThinkStart, ID: ev.Item.ID}, emit) {
				return ended, nil
			}
		}
		if ev.Item.Type == "message" && d.callIncomplete() {
			return ended, nil
		}
		d.endCall(emit)
		if ev.Item.Type == "function_call" {
			d.called, d.calling = true, true
			d.active = d.giving
			d.activeCallID = ev.Item.CallID
			d.markEmitted(ev.Item.ID, ev.OutputIndex)
			d.markCallID(ev.Item.CallID)
			emit(Event{Kind: KToolStart, ID: ev.Item.CallID, Name: ev.Item.Name})
		}
		if ev.Item.Type == "reasoning" {
			emit(Event{Kind: KThinkStart, ID: ev.Item.ID})
		}
	case "response.output_text.delta":
		if ev.Delta != "" {
			if ev.ItemID == "" && ev.OutputIndex == nil {
				d.streamedAnonText = true
			} else {
				d.markEmitted(ev.ItemID, ev.OutputIndex)
			}
		}
		if d.deferWhileCalling(Event{Kind: KText, Text: ev.Delta}, emit) {
			return ended, nil
		}
		d.endCall(emit)
		emit(Event{Kind: KText, Text: ev.Delta})
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta",
		"response.reasoning.delta", "response.reasoning_summary.delta":
		if ev.Delta != "" {
			if ev.ItemID == "" && ev.OutputIndex == nil {
				d.streamedAnonThink = true
			} else {
				d.markEmitted(ev.ItemID, ev.OutputIndex)
			}
		}
		if d.deferWhileCalling(Event{Kind: KThink, Text: ev.Delta}, emit) {
			return ended, nil
		}
		d.endCall(emit)
		emit(Event{Kind: KThink, Text: ev.Delta})
	case "response.function_call_arguments.delta":
		if d.giving == nil {
			if c := d.waitingCall(ev.ItemID, ev.OutputIndex); c != nil {
				c.mergeIdentity(ev.ItemID, ev.OutputIndex)
				c.lines = append(c.lines, append([]byte(nil), data...))
				c.argBuf = append(c.argBuf, ev.Delta...)
				c.argTracker.feed(ev.Delta)
				if ev.ItemID == "" && ev.OutputIndex == nil {
					c.anonArgs = true
				}
				if d.calling {
					return ended, nil
				}
				return ended, d.give(c, emit)
			}
			if d.skipEvent(ev.ItemID, ev.OutputIndex) {
				return ended, nil
			}
		}
		if d.calling {
			d.args = append(d.args, ev.Delta...)
			d.argsTracker.feed(ev.Delta)
		} else {
			emit(Event{Kind: KToolArgs, Text: ev.Delta})
		}
	case "response.function_call_arguments.done":
		if d.giving == nil {
			if c := d.waitingCall(ev.ItemID, ev.OutputIndex); c != nil {
				c.mergeIdentity(ev.ItemID, ev.OutputIndex)
				c.lines = append(c.lines, append([]byte(nil), data...))
				c.done = true
				if ev.ItemID == "" && ev.OutputIndex == nil {
					c.anonArgs = true
				}
				return ended, nil
			}
			if d.skipEvent(ev.ItemID, ev.OutputIndex) {
				return ended, nil
			}
		}
		if d.calling && ev.Arguments != "" {
			d.full = ev.Arguments
		}
	case "response.output_item.done":
		if ev.Item.Type == "function_call" {
			if d.giving == nil {
				if c := d.waitingCall(ev.Item.ID, ev.OutputIndex); c != nil {
					c.mergeIdentity(ev.Item.ID, ev.OutputIndex)
					c.lines = append(c.lines, append([]byte(nil), data...))
					c.ended = true
					if d.lastAdded == c {
						d.lastAdded = nil
					}
					if d.calling {
						return ended, nil
					}
					return ended, d.give(c, emit)
				}
				if d.skipEvent(ev.Item.ID, ev.OutputIndex) {
					return ended, nil
				}
			}
			if ev.Item.Arguments != "" {
				d.full = string(ev.Item.Arguments)
			}
			d.endCall(emit)
			if d.giving == nil {
				if err := d.giveWaiting(false, emit); err != nil {
					return ended, err
				}
			}
		}
	case "response.completed", "response.incomplete", "response.failed":
		if ev.Type == "response.failed" || len(ev.Response.Error) > 0 && string(ev.Response.Error) != "null" {
			d.endCall(emit)
			emit(Event{Kind: KError})
			return ended, nil
		}
		d.supplementCallArgs(ev.Response.Output)
		d.endCall(emit)
		if err := d.giveWaiting(true, emit); err != nil {
			return ended, err
		}
		if len(ev.Response.Output) > 0 {
			d.emitListedOutput(ev.Response.Output, ev.Type == "response.completed" && ev.Response.Status != "incomplete", emit)
		}
		stop := "stop"
		if ev.Response.Status == "incomplete" || ev.Type == "response.incomplete" {
			stop = "length"
			if ev.Response.IncompleteDetails != nil && ev.Response.IncompleteDetails.Reason == "content_filter" {
				stop = "filter"
			}
		} else if d.called {
			stop = "tool"
		}
		emit(Event{Kind: KStop, Stop: stop})
		emit(Event{Kind: KUsage, Usage: ev.Response.Usage.usage()})
	case "error":
		d.endCall(emit)
		emit(Event{Kind: KError})
	}
	return ended, nil
}

// external: OpenAI validates that tool_search_call and custom_tool_call item ID prefixes match their type.
var openaiItemPrefix = map[string]string{
	"tool_search_call": "tsc_",
	"custom_tool_call": "ctc_",
}

type responsesEncoder struct {
	w          *wire.SSEWriter
	clk        clock.Clock
	model      string
	id         string
	created    int64
	seq        int
	started    bool
	item       int
	open       Kind
	itemID     string
	itemIDJSON []byte
	text       strings.Builder
	thinkNew   bool
	thinkID    string
	output     []any
	meta       streamMeta
	named      map[string]nsTool
	call       Part
	buf        []byte
}

func (e *responsesEncoder) emitBuf(typ string, b []byte) {
	_ = e.w.EventBytes(typ, b)
	e.buf = capScratch(b)
}

func callTo(item map[string]any, name string, named map[string]nsTool) map[string]any {
	if q := named[name]; q.Search {
		args, _ := item["arguments"].(string)
		delete(item, "name")
		item["type"], item["execution"], item["arguments"] = "tool_search_call", "client", searchCallArgs(args)
	} else if q.Custom {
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
		// external: Codex treats namespace calls missing encrypted_function_args as encrypted, so emit an empty array.
		item["encrypted_function_args"] = []any{}
	} else {
		item["name"] = name
	}
	return item
}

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

func appendResponsesUsage(b []byte, u Usage) []byte {
	in := u.prompt()
	b = append(b, `{"input_tokens":`...)
	b = strconv.AppendInt(b, int64(in), 10)
	b = append(b, `,"input_tokens_details":{"cache_write_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheWrite), 10)
	b = append(b, `,"cached_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheRead), 10)
	b = append(b, `},"output_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Output), 10)
	b = append(b, `,"output_tokens_details":{"reasoning_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Reasoning), 10)
	b = append(b, `},"total_tokens":`...)
	b = strconv.AppendInt(b, int64(in+u.Output), 10)
	return append(b, '}')
}

func (e *responsesEncoder) closeItem() {
	if e.open == "" {
		return
	}
	switch e.open {
	case Text:
		t := e.text.String()
		textJSON := appendJSONString(make([]byte, 0, len(t)+2), t)
		need := len(textJSON) + len(e.itemIDJSON) + 200
		if cap(e.buf) < need {
			e.buf = make([]byte, 0, need)
		}
		b := append(e.buf[:0], `{"content_index":0,"item_id":`...)
		b = append(b, e.itemIDJSON...)
		b = append(b, `,"logprobs":[],"output_index":`...)
		b = strconv.AppendInt(b, int64(e.item), 10)
		b = append(b, `,"sequence_number":`...)
		b = strconv.AppendInt(b, int64(e.seq), 10)
		b = append(b, `,"text":`...)
		b = append(b, textJSON...)
		b = append(b, `,"type":"response.output_text.done"}`...)
		e.seq++
		_ = e.w.EventBytes("response.output_text.done", b)

		b = append(b[:0], `{"content_index":0,"item_id":`...)
		b = append(b, e.itemIDJSON...)
		b = append(b, `,"output_index":`...)
		b = strconv.AppendInt(b, int64(e.item), 10)
		b = append(b, `,"part":{"annotations":[],"logprobs":[],"text":`...)
		b = append(b, textJSON...)
		b = append(b, `,"type":"output_text"},"sequence_number":`...)
		b = strconv.AppendInt(b, int64(e.seq), 10)
		b = append(b, `,"type":"response.content_part.done"}`...)
		e.seq++
		_ = e.w.EventBytes("response.content_part.done", b)

		itemBytes := make([]byte, 0, len(textJSON)+len(e.itemIDJSON)+128)
		itemBytes = append(itemBytes, `{"content":[{"annotations":[],"logprobs":[],"text":`...)
		itemBytes = append(itemBytes, textJSON...)
		itemBytes = append(itemBytes, `,"type":"output_text"}],"id":`...)
		itemBytes = append(itemBytes, e.itemIDJSON...)
		itemBytes = append(itemBytes, `,"role":"assistant","status":"completed","type":"message"}`...)

		b = append(b[:0], `{"item":`...)
		b = append(b, itemBytes...)
		b = append(b, `,"output_index":`...)
		b = strconv.AppendInt(b, int64(e.item), 10)
		b = append(b, `,"sequence_number":`...)
		b = strconv.AppendInt(b, int64(e.seq), 10)
		b = append(b, `,"type":"response.output_item.done"}`...)
		e.seq++
		_ = e.w.EventBytes("response.output_item.done", b)
		e.buf = b[:0]

		e.output = append(e.output, json.RawMessage(itemBytes))
		e.open, e.text = "", strings.Builder{}
		return
	case Thinking:
		t := e.text.String()
		textJSON := appendJSONString(make([]byte, 0, len(t)+2), t)
		need := len(textJSON) + len(e.itemIDJSON) + 200
		if cap(e.buf) < need {
			e.buf = make([]byte, 0, need)
		}
		b := append(e.buf[:0], `{"item_id":`...)
		b = append(b, e.itemIDJSON...)
		b = append(b, `,"output_index":`...)
		b = strconv.AppendInt(b, int64(e.item), 10)
		b = append(b, `,"sequence_number":`...)
		b = strconv.AppendInt(b, int64(e.seq), 10)
		b = append(b, `,"summary_index":0,"text":`...)
		b = append(b, textJSON...)
		b = append(b, `,"type":"response.reasoning_summary_text.done"}`...)
		e.seq++
		_ = e.w.EventBytes("response.reasoning_summary_text.done", b)

		b = append(b[:0], `{"item_id":`...)
		b = append(b, e.itemIDJSON...)
		b = append(b, `,"output_index":`...)
		b = strconv.AppendInt(b, int64(e.item), 10)
		b = append(b, `,"part":{"text":`...)
		b = append(b, textJSON...)
		b = append(b, `,"type":"summary_text"},"sequence_number":`...)
		b = strconv.AppendInt(b, int64(e.seq), 10)
		b = append(b, `,"summary_index":0,"type":"response.reasoning_summary_part.done"}`...)
		e.seq++
		_ = e.w.EventBytes("response.reasoning_summary_part.done", b)

		itemBytes := make([]byte, 0, len(textJSON)+len(e.itemIDJSON)+112)
		itemBytes = append(itemBytes, `{"id":`...)
		itemBytes = append(itemBytes, e.itemIDJSON...)
		itemBytes = append(itemBytes, `,"status":"completed","summary":[{"text":`...)
		itemBytes = append(itemBytes, textJSON...)
		itemBytes = append(itemBytes, `,"type":"summary_text"}],"type":"reasoning"}`...)

		b = append(b[:0], `{"item":`...)
		b = append(b, itemBytes...)
		b = append(b, `,"output_index":`...)
		b = strconv.AppendInt(b, int64(e.item), 10)
		b = append(b, `,"sequence_number":`...)
		b = strconv.AppendInt(b, int64(e.seq), 10)
		b = append(b, `,"type":"response.output_item.done"}`...)
		e.seq++
		_ = e.w.EventBytes("response.output_item.done", b)
		e.buf = b[:0]

		e.output = append(e.output, json.RawMessage(itemBytes))
		e.open, e.text = "", strings.Builder{}
		return
	case ToolCall:
		args := strings.TrimSpace(e.text.String())
		if args == "" {
			args = "{}"
		}
		p := e.call
		if q := e.named[p.Name]; !q.Search && !q.Custom {
			e.send("response.function_call_arguments.done", callTo(map[string]any{"item_id": e.itemID, "output_index": e.item, "call_id": p.ID, "arguments": args}, p.Name, e.named))
		}
		item := callTo(map[string]any{"id": e.itemID, "type": "function_call", "status": "completed", "call_id": p.ID, "arguments": args}, p.Name, e.named)
		e.send("response.output_item.done", map[string]any{"output_index": e.item, "item": item})
		e.output = append(e.output, item)
		e.open, e.text = "", strings.Builder{}
	}
}

func (e *responsesEncoder) openItem(k Kind, prefix string, item map[string]any) {
	e.closeItem()
	e.item++
	e.open, e.itemID = k, prefix+newID()
	if k == Thinking && e.thinkID != "" {
		e.itemID = e.thinkID
	}
	e.itemIDJSON = appendJSONString(e.itemIDJSON[:0], e.itemID)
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
		if !ev.hasText() {
			return
		}
		if e.open != Text {
			e.openItem(Text, "msg_", map[string]any{"type": "message", "role": "assistant", "content": []any{}})
			e.send("response.content_part.added", map[string]any{
				"item_id": e.itemID, "output_index": e.item, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}, "logprobs": []any{}},
			})
		}
		ev.writeTextTo(&e.text)
		b := append(e.buf[:0], `{"content_index":0,"delta":`...)
		b = ev.appendJSONText(b)
		b = append(b, `,"item_id":`...)
		b = append(b, e.itemIDJSON...)
		b = append(b, `,"logprobs":[],"output_index":`...)
		b = strconv.AppendInt(b, int64(e.item), 10)
		b = append(b, `,"sequence_number":`...)
		b = strconv.AppendInt(b, int64(e.seq), 10)
		b = append(b, `,"type":"response.output_text.delta"}`...)
		e.seq++
		e.emitBuf("response.output_text.delta", b)
	case KThink:
		if !ev.hasText() {
			return
		}
		if e.open != Thinking || e.thinkNew {
			e.openItem(Thinking, "rs_", map[string]any{"type": "reasoning", "summary": []any{}})
			e.send("response.reasoning_summary_part.added", map[string]any{
				"item_id": e.itemID, "output_index": e.item, "summary_index": 0,
				"part": map[string]any{"type": "summary_text", "text": ""},
			})
		}
		ev.writeTextTo(&e.text)
		b := append(e.buf[:0], `{"delta":`...)
		b = ev.appendJSONText(b)
		b = append(b, `,"item_id":`...)
		b = append(b, e.itemIDJSON...)
		b = append(b, `,"output_index":`...)
		b = strconv.AppendInt(b, int64(e.item), 10)
		b = append(b, `,"sequence_number":`...)
		b = strconv.AppendInt(b, int64(e.seq), 10)
		b = append(b, `,"summary_index":0,"type":"response.reasoning_summary_text.delta"}`...)
		e.seq++
		e.emitBuf("response.reasoning_summary_text.delta", b)
	case KThinkStart:
		e.thinkNew, e.thinkID = true, ""
		if strings.HasPrefix(ev.ID, "rs_") {
			e.thinkID = ev.ID
		}
	case KToolStart:
		if ev.ID == "" {
			ev.ID = "call_" + newID()
		}
		item := callTo(map[string]any{"type": "function_call", "call_id": ev.ID, "arguments": ""}, ev.Name, e.named)
		e.openItem(ToolCall, itemPrefix(item), item)
		e.call = Part{Kind: ToolCall, ID: ev.ID, Name: ev.Name}
		e.meta.add(ev)
		return
	case KToolArgs:
		if e.open == ToolCall && ev.hasText() {
			ev.writeTextTo(&e.text)
			if !e.named[e.call.Name].Custom {
				b := append(e.buf[:0], `{"delta":`...)
				b = ev.appendJSONText(b)
				b = append(b, `,"item_id":`...)
				b = append(b, e.itemIDJSON...)
				b = append(b, `,"output_index":`...)
				b = strconv.AppendInt(b, int64(e.item), 10)
				b = append(b, `,"sequence_number":`...)
				b = strconv.AppendInt(b, int64(e.seq), 10)
				b = append(b, `,"type":"response.function_call_arguments.delta"}`...)
				e.seq++
				e.emitBuf("response.function_call_arguments.delta", b)
			}
		}
	case KError:
		e.closeItem()
		e.send("response.failed", map[string]any{"response": e.response("failed", map[string]any{"error": map[string]any{"code": "server_error", "message": errorEventText(ev)}})})
	}
	e.meta.add(ev)
}

// external: Codex idle timeouts count only SSE events and ignore SSE comments, so re-emit response.in_progress.
func (e *responsesEncoder) keepalive() {
	if !e.started {
		e.start(Event{})
		return
	}
	e.send("response.in_progress", map[string]any{"response": e.response("in_progress", nil)})
}

func (e *responsesEncoder) finish() {
	if !e.started {
		e.start(Event{})
	}
	e.closeItem()
	stop := e.meta.finalStop()
	status, typ := "completed", "response.completed"
	incompleteReason := ""
	if stop == "length" || stop == "filter" {
		status, typ = "incomplete", "response.incomplete"
		incompleteReason = "max_output_tokens"
		if stop == "filter" {
			incompleteReason = "content_filter"
		}
	}
	b := append(e.buf[:0], `{"response":{"created_at":`...)
	b = strconv.AppendInt(b, e.created, 10)
	b = append(b, `,"id":`...)
	b = appendJSONString(b, e.id)
	if incompleteReason == "" {
		b = append(b, `,"incomplete_details":null,"model":`...)
	} else {
		b = append(b, `,"incomplete_details":{"reason":`...)
		b = appendJSONString(b, incompleteReason)
		b = append(b, `},"model":`...)
	}
	b = appendJSONString(b, e.model)
	b = append(b, `,"object":"response","output":[`...)
	for i, it := range e.output {
		if i > 0 {
			b = append(b, ',')
		}
		if raw, ok := it.(json.RawMessage); ok {
			b = append(b, raw...)
		} else {
			b = append(b, marshal(it)...)
		}
	}
	b = append(b, `],"parallel_tool_calls":true,"status":`...)
	b = appendJSONString(b, status)
	b = append(b, `,"tool_choice":"auto","tools":[],"usage":`...)
	b = appendResponsesUsage(b, e.meta.usage)
	b = append(b, `},"sequence_number":`...)
	b = strconv.AppendInt(b, int64(e.seq), 10)
	b = append(b, `,"type":`...)
	b = appendJSONString(b, typ)
	b = append(b, '}')
	e.seq++
	e.emitBuf(typ, b)
}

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
				continue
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

// external: Codex validates usize JSON fields (e.g. limit) strictly and rejects float-formatted integers like 8.0.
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
