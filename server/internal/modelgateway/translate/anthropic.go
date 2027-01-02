// 来源：yetone/magpie internal/gateway/anthropic.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。

package translate

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

type aSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type aBlock struct {
	Type         string            `json:"type"`
	Text         string            `json:"text,omitempty"`
	Source       *aSource          `json:"source,omitempty"`
	ID           string            `json:"id,omitempty"`
	Name         string            `json:"name,omitempty"`
	Input        json.RawMessage   `json:"input,omitempty"`
	ToolUseID    string            `json:"tool_use_id,omitempty"`
	Content      any               `json:"content,omitempty"`
	IsError      bool              `json:"is_error,omitempty"`
	Thinking     *string           `json:"thinking,omitempty"`
	Signature    string            `json:"signature,omitempty"`
	CacheControl map[string]string `json:"cache_control,omitempty"`
}

type aInBlock struct {
	Type         string            `json:"type"`
	Text         string            `json:"text,omitempty"`
	Source       *aSource          `json:"source,omitempty"`
	ID           string            `json:"id,omitempty"`
	Name         string            `json:"name,omitempty"`
	Input        json.RawMessage   `json:"input,omitempty"`
	ToolUseID    string            `json:"tool_use_id,omitempty"`
	Content      json.RawMessage   `json:"content,omitempty"`
	IsError      bool              `json:"is_error,omitempty"`
	Thinking     string            `json:"thinking,omitempty"`
	Signature    string            `json:"signature,omitempty"`
	CacheControl map[string]string `json:"cache_control,omitempty"`
}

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
		if firstJSONByte(m.Content) == '"' {
			var s string
			if json.Unmarshal(m.Content, &s) == nil {
				if s != "" {
					msg.Parts = append(msg.Parts, Part{Kind: Text, Text: s})
				}
				r.Messages = append(r.Messages, msg)
				continue
			}
		}
		var blocks []aInBlock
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
		}
		r.Messages = append(r.Messages, msg)
	}
	for _, t := range a.Tools {
		if t.Type != "" && t.Type != "custom" && len(t.InputSchema) == 0 {
			continue
		}
		if t.Name == "DeferredToolPlaceholder" {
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
	} else if th == nil && a.OutputConfig != nil {
		if e := effortOf(a.OutputConfig.Effort); e != "" {
			r.Effort = e
		}
	}
	return r, nil
}

var claudeVersion = regexp.MustCompile(`(?:^|[^a-z0-9])(?:claude-)?(?:opus|sonnet|haiku|fable|mythos)-(\d{1,2})(?:[-.](\d{1,2}))?(?:[^0-9]|$)|claude-(\d+)(?:[-.](\d))?-(?:opus|sonnet|haiku)`)

// external: Claude 4.6+ only supports adaptive thinking and rejects thinking.type=enabled + budget.
func adaptiveOnly(model string) bool {
	major, minor, ok := claudeVersionOf(model)
	return ok && (major > 4 || major == 4 && minor >= 6)
}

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

// external: Z.ai GLM-5.2/5.3/5.4 and MiniMax-M3.1-Flash/M4 Anthropic endpoints enable thinking while controlling strength via output_config.effort.
var effortInOutputConfig = regexp.MustCompile(`(?i)glm-5\.[2-4](?:$|[-.:/\[])|minimax-m(?:3\.1-flash|4)(?:$|[-.:/\[])`)

func imageBlock(p Part) aBlock {
	b := aBlock{Type: "image", Source: &aSource{}}
	if p.URL != "" && p.Data == "" {
		b.Source.Type, b.Source.URL = "url", p.URL
	} else {
		b.Source.Type, b.Source.MediaType, b.Source.Data = "base64", p.MediaType, p.Data
	}
	return b
}

func buildAnthropic(r *Request, model string) []byte {
	if r.Format != nil && r.Format.schema() == nil {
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
					// external: Anthropic base64 document blocks only accept PDF media types.
					rest = append(rest, aBlock{Type: "document", Source: &aSource{Type: "base64", MediaType: p.MediaType, Data: p.Data}})
				} else {
					rest = append(rest, aBlock{Type: "text", Text: attachmentText(p)})
				}
			case Image:
				rest = append(rest, imageBlock(p))
			case ToolCall:
				rest = append(rest, aBlock{Type: "tool_use", ID: anthropicOutID(p.ID), Name: p.Name, Input: argsOf(p)})
			case ToolResult:
				var c any = p.Text
				if len(p.Images) > 0 {
					blocks := make([]aBlock, 0, len(p.Images))
					if strings.TrimSpace(p.Text) != "" {
						blocks = append(blocks, aBlock{Type: "text", Text: p.Text})
					}
					for _, im := range p.Images {
						blocks = append(blocks, imageBlock(im))
					}
					c = blocks
				}
				results = append(results, aBlock{Type: "tool_result", ToolUseID: anthropicOutID(p.CallID), Content: c, IsError: p.IsError})
			case Thinking:
				// external: Anthropic only accepts signed Anthropic thinking blocks and rejects foreign reasoning text.
				if p.Signature != "" {
					th := p.Text
					rest = append(rest, aBlock{Type: "thinking", Thinking: &th, Signature: p.Signature})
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
		out["system"] = []aBlock{{Type: "text", Text: r.System, CacheControl: ephemeral()}}
	}
	maxTokens := r.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 16384
	}
	fam := anthropicEffortFamily(model)
	effort, thinkOff := r.Effort, r.ThinkOff
	if thinkOff && fam != nil && fam.alwaysThinks {
		effort, thinkOff = fam.levels[0], false
	}
	if fam != nil {
		effort = fam.fit(effort, r.EffortRoundDown)
	}
	think := (r.Thinking || effort != "") && !thinkOff
	if thinkOff {
		out["thinking"] = map[string]any{"type": "disabled"}
	}
	if think && adaptiveOnly(model) {
		out["thinking"] = map[string]any{"type": "adaptive", "display": "summarized"}
		if effort != "" && fam != nil {
			out["output_config"] = map[string]any{"effort": effort}
		}
	} else if budget := budgetOf(effort); think && (r.MaxTokens <= 0 || r.MaxTokens > 2048) {
		if r.MaxTokens > 0 {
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

type anthropicDecoder struct {
	server map[int]bool
	whole  map[int]bool
	strBuf []byte
}

func newAnthropicDecoder() *anthropicDecoder {
	return &anthropicDecoder{}
}

func (d *anthropicDecoder) decode(data string, emit func(Event)) error {
	_, err := d.decodeBytes([]byte(data), false, emit)
	return err
}

var (
	anthDeltaPfx      = []byte(`{"type":"content_block_delta","index":`)
	anthTextDeltaMid  = []byte(`,"delta":{"type":"text_delta","text":`)
	anthThinkDeltaMid = []byte(`,"delta":{"type":"thinking_delta","thinking":`)
	anthToolDeltaMid  = []byte(`,"delta":{"type":"input_json_delta","partial_json":`)
)

func (d *anthropicDecoder) tryFastDelta(data []byte, borrow bool, emit func(Event)) bool {
	if len(d.server) > 0 || len(d.whole) > 0 {
		return false
	}
	if len(data) < len(anthDeltaPfx)+len(anthTextDeltaMid)+4 ||
		data[len(data)-1] != '}' || data[len(data)-2] != '}' ||
		!bytes.HasPrefix(data, anthDeltaPfx) {
		return false
	}
	pos := len(anthDeltaPfx)
	if pos >= len(data) || data[pos] < '0' || data[pos] > '9' {
		return false
	}
	if data[pos] == '0' {
		pos++
	} else {
		for pos < len(data) && data[pos] >= '0' && data[pos] <= '9' {
			pos++
		}
		if pos-len(anthDeltaPfx) > 18 {
			return false
		}
	}
	rest := data[pos:]
	var kind EventKind
	var valStart int
	switch {
	case bytes.HasPrefix(rest, anthTextDeltaMid):
		kind = KText
		valStart = pos + len(anthTextDeltaMid)
	case bytes.HasPrefix(rest, anthThinkDeltaMid):
		kind = KThink
		valStart = pos + len(anthThinkDeltaMid)
	case bytes.HasPrefix(rest, anthToolDeltaMid):
		kind = KToolArgs
		valStart = pos + len(anthToolDeltaMid)
	default:
		return false
	}
	valEnd := len(data) - 2
	if valEnd-valStart < 2 || data[valStart] != '"' || data[valEnd-1] != '"' {
		return false
	}
	rawVal := data[valStart:valEnd]
	inner := rawVal[1 : len(rawVal)-1]
	simple := true
	for _, c := range inner {
		if c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			simple = false
			break
		}
	}
	if simple {
		if len(inner) == 0 {
			emit(Event{Kind: kind})
			return true
		}
		if borrow {
			emit(Event{Kind: kind, textBuf: inner, rawJSON: rawVal})
		} else {
			emit(Event{Kind: kind, Text: string(inner)})
		}
		return true
	}
	end, _, _, valid := wire.ScanJSONStringMeta(data, valStart)
	if !valid || end != valEnd {
		return false
	}
	out, uok := wire.AppendUnescapedJSONString(d.strBuf[:0], rawVal, 0)
	if !uok {
		return false
	}
	d.strBuf = out
	if len(out) == 0 {
		emit(Event{Kind: kind})
	} else if borrow {
		emit(Event{Kind: kind, textBuf: out})
	} else {
		emit(Event{Kind: kind, Text: string(out)})
	}
	d.strBuf = capScratch(d.strBuf)
	return true
}

func (d *anthropicDecoder) decodeBytes(data []byte, borrow bool, emit func(Event)) (bool, error) {
	if d.tryFastDelta(data, borrow, emit) {
		return false, nil
	}
	var topBuf [12]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(data, topBuf[:])
	if !ok {
		return false, nil
	}
	if overflow {
		return d.decodeFull(data, emit)
	}
	var typeRaw, indexRaw, deltaRaw []byte
	var hasType, hasIndex, hasDelta, hasFold bool
	for i := range n {
		f := topBuf[i]
		switch {
		case f.KeyEquals(data, "type"):
			typeRaw, hasType = f.ValRaw(data), true
		case f.KeyEquals(data, "index"):
			indexRaw, hasIndex = f.ValRaw(data), true
		case f.KeyEquals(data, "delta"):
			deltaRaw, hasDelta = f.ValRaw(data), true
		case f.KeyEquals(data, "message") || f.KeyEquals(data, "content_block") || f.KeyEquals(data, "usage"):
			hasFold = true
		case fieldMayFold(data, f):
			if f.KeyEqualFold(data, "type") || f.KeyEqualFold(data, "index") ||
				f.KeyEqualFold(data, "delta") || f.KeyEqualFold(data, "message") ||
				f.KeyEqualFold(data, "content_block") || f.KeyEqualFold(data, "usage") {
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
	case wire.JSONStringEquals(typeRaw, "content_block_delta"):
		idx := 0
		if hasIndex {
			var iok bool
			idx, iok = parseJSONInt(indexRaw)
			if !iok {
				return d.decodeFull(data, emit)
			}
		}
		if len(d.server) > 0 && d.server[idx] {
			return false, nil
		}
		if !hasDelta || isJSONNull(deltaRaw) {
			return false, nil
		}
		var dBuf [8]wire.TopLevelField
		dn, dOver, dok := wire.ScanTopLevelFields(deltaRaw, dBuf[:])
		if !dok || dOver {
			return d.decodeFull(data, emit)
		}
		var dTypeRaw, textRaw, partialRaw, thinkRaw, sigRaw []byte
		var dFold bool
		for i := range dn {
			f := dBuf[i]
			switch {
			case f.KeyEquals(deltaRaw, "type"):
				dTypeRaw = f.ValRaw(deltaRaw)
			case f.KeyEquals(deltaRaw, "text"):
				textRaw = f.ValRaw(deltaRaw)
			case f.KeyEquals(deltaRaw, "partial_json"):
				partialRaw = f.ValRaw(deltaRaw)
			case f.KeyEquals(deltaRaw, "thinking"):
				thinkRaw = f.ValRaw(deltaRaw)
			case f.KeyEquals(deltaRaw, "signature"):
				sigRaw = f.ValRaw(deltaRaw)
			case fieldMayFold(deltaRaw, f):
				if f.KeyEqualFold(deltaRaw, "type") || f.KeyEqualFold(deltaRaw, "text") ||
					f.KeyEqualFold(deltaRaw, "partial_json") || f.KeyEqualFold(deltaRaw, "thinking") ||
					f.KeyEqualFold(deltaRaw, "signature") || f.KeyEqualFold(deltaRaw, "stop_reason") {
					dFold = true
				}
			}
		}
		if dFold {
			return d.decodeFull(data, emit)
		}
		switch {
		case wire.JSONStringEquals(dTypeRaw, "text_delta"):
			nextDst, txt, txtBuf, rawJSON, tok := decodeValidatedEventText(d.strBuf, textRaw, borrow)
			if !tok {
				return d.decodeFull(data, emit)
			}
			d.strBuf = nextDst
			emit(Event{Kind: KText, Text: txt, textBuf: txtBuf, rawJSON: rawJSON})
			d.strBuf = capScratch(d.strBuf)
			return false, nil
		case wire.JSONStringEquals(dTypeRaw, "input_json_delta"):
			if len(d.whole) > 0 && d.whole[idx] {
				return false, nil
			}
			nextDst, txt, txtBuf, rawJSON, tok := decodeValidatedEventText(d.strBuf, partialRaw, borrow)
			if !tok {
				return d.decodeFull(data, emit)
			}
			d.strBuf = nextDst
			emit(Event{Kind: KToolArgs, Text: txt, textBuf: txtBuf, rawJSON: rawJSON})
			d.strBuf = capScratch(d.strBuf)
			return false, nil
		case wire.JSONStringEquals(dTypeRaw, "thinking_delta"):
			nextDst, txt, txtBuf, rawJSON, tok := decodeValidatedEventText(d.strBuf, thinkRaw, borrow)
			if !tok {
				return d.decodeFull(data, emit)
			}
			d.strBuf = nextDst
			emit(Event{Kind: KThink, Text: txt, textBuf: txtBuf, rawJSON: rawJSON})
			d.strBuf = capScratch(d.strBuf)
			return false, nil
		case wire.JSONStringEquals(dTypeRaw, "signature_delta"):
			nextDst, txt, txtBuf, rawJSON, tok := decodeValidatedEventText(d.strBuf, sigRaw, borrow)
			if !tok {
				return d.decodeFull(data, emit)
			}
			d.strBuf = nextDst
			emit(Event{Kind: KSig, Text: txt, textBuf: txtBuf, rawJSON: rawJSON})
			d.strBuf = capScratch(d.strBuf)
			return false, nil
		default:
			return false, nil
		}
	case wire.JSONStringEquals(typeRaw, "content_block_stop"),
		wire.JSONStringEquals(typeRaw, "ping"),
		wire.JSONStringEquals(typeRaw, "message_stop"):
		return ended, nil
	case wire.JSONStringEquals(typeRaw, "error"):
		emit(Event{Kind: KError})
		return true, nil
	case wire.JSONStringEquals(typeRaw, "message_start"),
		wire.JSONStringEquals(typeRaw, "content_block_start"),
		wire.JSONStringEquals(typeRaw, "message_delta"):
		_, err := d.decodeFull(data, emit)
		return ended, err
	default:
		return ended, nil
	}
}

type anthropicStreamEvent struct {
	Type    string `json:"type"`
	Message struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage aUsage `json:"usage"`
	} `json:"message"`
	Index        int `json:"index"`
	ContentBlock struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Text      string          `json:"text"`
		Thinking  string          `json:"thinking"`
		Signature string          `json:"signature"`
		Input     json.RawMessage `json:"input"`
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

func (d *anthropicDecoder) decodeFull(data []byte, emit func(Event)) (bool, error) {
	var ev anthropicStreamEvent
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
	case "content_block_start":
		isSrv := ev.ContentBlock.Type == "server_tool_use" || ev.ContentBlock.Type == "web_search_tool_result"
		if isSrv {
			if d.server == nil {
				d.server = make(map[int]bool)
			}
			d.server[ev.Index] = true
		} else if d.server != nil {
			delete(d.server, ev.Index)
		}
		if d.whole != nil {
			delete(d.whole, ev.Index)
		}
		if ev.ContentBlock.Type == "tool_use" && fullInput(ev.ContentBlock.Input) {
			emit(Event{Kind: KToolStart, ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name})
			if d.whole == nil {
				d.whole = make(map[int]bool)
			}
			d.whole[ev.Index] = true
			emit(Event{Kind: KToolArgs, Text: string(ev.ContentBlock.Input)})
			return ended, nil
		}
		if isSrv {
			return ended, nil
		}
	case "content_block_delta", "content_block_stop":
		if len(d.server) > 0 && d.server[ev.Index] {
			return ended, nil
		}
		if len(d.whole) > 0 && d.whole[ev.Index] && ev.Delta.Type == "input_json_delta" {
			return ended, nil
		}
	}
	emitAnthropicEvent(&ev, emit)
	return ended, nil
}

func fullInput(in json.RawMessage) bool {
	var m map[string]any
	return json.Unmarshal(in, &m) == nil && len(m) > 0
}

func decodeAnthropic(data string, emit func(Event)) error {
	var ev anthropicStreamEvent
	if json.Unmarshal([]byte(data), &ev) != nil {
		return nil
	}
	emitAnthropicEvent(&ev, emit)
	return nil
}

func emitAnthropicEvent(ev *anthropicStreamEvent, emit func(Event)) {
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
		u := ev.Usage.usage()
		if ev.Usage.countsPrompt() {
			u.restart = true
		}
		emit(Event{Kind: KUsage, Usage: u})
	case "error":
		emit(Event{Kind: KError})
	}
}

type aUsage struct {
	InputTokens              *int            `json:"input_tokens,omitempty"`
	OutputTokens             int             `json:"output_tokens"`
	CacheReadInputTokens     int             `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int             `json:"cache_creation_input_tokens"`
	CacheCreation            *aCacheCreation `json:"cache_creation,omitempty"`
}

func (u aUsage) countsPrompt() bool {
	if u.InputTokens == nil {
		return false
	}
	out := u.usage()
	return out.Input > 0 || out.CacheRead > 0 || out.CacheWrite > 0
}

type aCacheCreation struct {
	Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
}

func (u aUsage) usage() Usage {
	in := 0
	if u.InputTokens != nil {
		in = clampTokenCount(*u.InputTokens)
	}
	out := Usage{
		Input:      in,
		Output:     clampTokenCount(u.OutputTokens),
		CacheRead:  clampTokenCount(u.CacheReadInputTokens),
		CacheWrite: clampTokenCount(u.CacheCreationInputTokens),
	}
	if c := u.CacheCreation; c != nil {
		e5, e1 := clampTokenCount(c.Ephemeral5m), clampTokenCount(c.Ephemeral1h)
		out.CacheWrite = max(out.CacheWrite, satAddToken(e5, e1))
		out.CacheWrite1h = e1
	}
	return out
}

func (u Usage) anthropic() aUsage {
	in := u.Input
	out := aUsage{InputTokens: &in, OutputTokens: u.Output, CacheReadInputTokens: u.CacheRead, CacheCreationInputTokens: u.CacheWrite}
	if h := min(u.CacheWrite1h, u.CacheWrite); h > 0 {
		out.CacheCreation = &aCacheCreation{Ephemeral5m: u.CacheWrite - h, Ephemeral1h: h}
	}
	return out
}

func stopFromAnthropic(s string) string {
	switch s {
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "tool_use",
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

var (
	anthropicPingPayload        = []byte(`{"type":"ping"}`)
	anthropicMessageStopPayload = []byte(`{"type":"message_stop"}`)
)

func appendAnthropicUsage(b []byte, u Usage) []byte {
	b = append(b, `{"input_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Input), 10)
	b = append(b, `,"output_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Output), 10)
	b = append(b, `,"cache_read_input_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheRead), 10)
	b = append(b, `,"cache_creation_input_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheWrite), 10)
	if h := min(u.CacheWrite1h, u.CacheWrite); h > 0 {
		b = append(b, `,"cache_creation":{"ephemeral_5m_input_tokens":`...)
		b = strconv.AppendInt(b, int64(u.CacheWrite-h), 10)
		b = append(b, `,"ephemeral_1h_input_tokens":`...)
		b = strconv.AppendInt(b, int64(h), 10)
		b = append(b, '}')
	}
	return append(b, '}')
}

type anthropicEncoder struct {
	id      string
	w       *wire.SSEWriter
	model   string
	index   int
	open    Kind
	args    bool
	fresh   bool
	started bool
	meta    streamMeta
	buf     []byte
}

func anthropicID(id string) string {
	if id == "" {
		return "msg_" + newID()
	}
	if strings.HasPrefix(id, "msg_") {
		return id
	}
	return "msg_" + strings.TrimPrefix(id, "chatcmpl-")
}

// external: Anthropic and Claude Code restrict tool_use IDs to [A-Za-z0-9_-].
const anthropicIDMark = "mp_"

func anthropicOutID(id string) string {
	if id == "" {
		return id
	}
	return safeCallID(anthropicIDMark, id)
}

func anthropicInID(id string) string { return rawCallID(anthropicIDMark, id) }

func safeCallID(mark, id string) string {
	if safeIDChars.MatchString(id) && !strings.HasPrefix(id, mark) {
		return id
	}
	return mark + base64.RawURLEncoding.EncodeToString([]byte(id))
}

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

func (e *anthropicEncoder) emitBuf(name string, b []byte) {
	_ = e.w.EventBytes(name, b)
	e.buf = capScratch(b)
}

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
	b := append(e.buf[:0], `{"message":{"content":[],"id":`...)
	b = appendJSONString(b, id)
	b = append(b, `,"model":`...)
	b = appendJSONString(b, model)
	b = append(b, `,"role":"assistant","stop_reason":null,"stop_sequence":null,"type":"message","usage":`...)
	b = appendAnthropicUsage(b, ev.Usage)
	b = append(b, `},"type":"message_start"}`...)
	e.emitBuf("message_start", b)
}

func (e *anthropicEncoder) close() {
	if e.open == "" {
		return
	}
	if e.open == ToolCall && !e.args {
		b := append(e.buf[:0], `{"delta":{"partial_json":"{}","type":"input_json_delta"},"index":`...)
		b = strconv.AppendInt(b, int64(e.index), 10)
		b = append(b, `,"type":"content_block_delta"}`...)
		e.emitBuf("content_block_delta", b)
	}
	b := append(e.buf[:0], `{"index":`...)
	b = strconv.AppendInt(b, int64(e.index), 10)
	b = append(b, `,"type":"content_block_stop"}`...)
	e.emitBuf("content_block_stop", b)
	e.index++
	e.open = ""
}

func (e *anthropicEncoder) openTextBlock() {
	if e.open == Text {
		return
	}
	e.close()
	e.args, e.fresh = false, false
	b := append(e.buf[:0], `{"content_block":{"text":"","type":"text"},"index":`...)
	b = strconv.AppendInt(b, int64(e.index), 10)
	b = append(b, `,"type":"content_block_start"}`...)
	e.emitBuf("content_block_start", b)
	e.open = Text
}

func (e *anthropicEncoder) openThinkingBlock() {
	if e.open == Thinking {
		return
	}
	e.close()
	e.args, e.fresh = false, false
	b := append(e.buf[:0], `{"content_block":{"thinking":"","type":"thinking"},"index":`...)
	b = strconv.AppendInt(b, int64(e.index), 10)
	b = append(b, `,"type":"content_block_start"}`...)
	e.emitBuf("content_block_start", b)
	e.open = Thinking
}

func (e *anthropicEncoder) openToolBlock(outID, name string) {
	e.close()
	e.args, e.fresh = false, false
	b := append(e.buf[:0], `{"content_block":{"id":`...)
	b = appendJSONString(b, outID)
	b = append(b, `,"input":{},"name":`...)
	b = appendJSONString(b, name)
	b = append(b, `,"type":"tool_use"},"index":`...)
	b = strconv.AppendInt(b, int64(e.index), 10)
	b = append(b, `,"type":"content_block_start"}`...)
	e.emitBuf("content_block_start", b)
	e.open = ToolCall
}

func (e *anthropicEncoder) thinking() {
	if e.fresh {
		e.close()
		e.fresh = false
	}
	e.openThinkingBlock()
}

func (e *anthropicEncoder) event(ev Event) {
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
		e.openTextBlock()
		b := append(e.buf[:0], `{"delta":{"text":`...)
		b = ev.appendJSONText(b)
		b = append(b, `,"type":"text_delta"},"index":`...)
		b = strconv.AppendInt(b, int64(e.index), 10)
		b = append(b, `,"type":"content_block_delta"}`...)
		e.emitBuf("content_block_delta", b)
	case KThinkStart:
		e.fresh = true
		return
	case KThink:
		if !ev.hasText() {
			return
		}
		e.thinking()
		b := append(e.buf[:0], `{"delta":{"thinking":`...)
		b = ev.appendJSONText(b)
		b = append(b, `,"type":"thinking_delta"},"index":`...)
		b = strconv.AppendInt(b, int64(e.index), 10)
		b = append(b, `,"type":"content_block_delta"}`...)
		e.emitBuf("content_block_delta", b)
	case KSig:
		if e.open == Thinking || e.fresh {
			e.thinking()
			b := append(e.buf[:0], `{"delta":{"signature":`...)
			b = ev.appendJSONText(b)
			b = append(b, `,"type":"signature_delta"},"index":`...)
			b = strconv.AppendInt(b, int64(e.index), 10)
			b = append(b, `,"type":"content_block_delta"}`...)
			e.emitBuf("content_block_delta", b)
		}
	case KToolStart:
		id := ev.ID
		if id == "" {
			id = "toolu_" + newID()
		}
		e.openToolBlock(anthropicOutID(id), ev.Name)
	case KToolArgs:
		if e.open == ToolCall && ev.hasText() {
			e.args = true
			b := append(e.buf[:0], `{"delta":{"partial_json":`...)
			b = ev.appendJSONText(b)
			b = append(b, `,"type":"input_json_delta"},"index":`...)
			b = strconv.AppendInt(b, int64(e.index), 10)
			b = append(b, `,"type":"content_block_delta"}`...)
			e.emitBuf("content_block_delta", b)
		}
	case KError:
		e.close()
		b := append(e.buf[:0], `{"error":{"message":`...)
		b = appendJSONString(b, errorEventText(ev))
		b = append(b, `,"type":"api_error"},"type":"error"}`...)
		e.emitBuf("error", b)
	}
	e.meta.add(ev)
}

// external: Anthropic SSE ping events are skipped by SDKs while resetting Claude Code's stream watchdog.
func (e *anthropicEncoder) keepalive() {
	_ = e.w.EventBytes("ping", anthropicPingPayload)
}

func (e *anthropicEncoder) finish() {
	if !e.started {
		e.start(Event{})
	}
	e.close()
	b := append(e.buf[:0], `{"delta":{"stop_reason":`...)
	b = appendJSONString(b, stopToAnthropic(e.meta.finalStop()))
	b = append(b, `,"stop_sequence":null},"type":"message_delta","usage":`...)
	b = appendAnthropicUsage(b, e.meta.usage)
	b = append(b, '}')
	e.emitBuf("message_delta", b)
	_ = e.w.EventBytes("message_stop", anthropicMessageStopPayload)
}

const interruptedToolResult = "[The result of this tool call is unavailable: the turn was interrupted.]"

func pairToolBlocks(msgs []aMessage) []aMessage {
	out := make([]aMessage, 0, len(msgs))
	var pending []string
	answered := map[string]bool{}
	open := map[string]bool{}
	closePending := func() {
		var missing []aBlock
		for _, id := range pending {
			if !answered[id] {
				missing = append(missing, aBlock{Type: "tool_result", ToolUseID: id, Content: interruptedToolResult, IsError: true})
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
			var dedup []aBlock
			for i, b := range m.Content {
				if b.Type == "tool_use" && b.ID != "" {
					if open[b.ID] {
						if dedup == nil {
							dedup = make([]aBlock, i, len(m.Content)-1)
							copy(dedup, m.Content[:i])
						}
						continue
					}
					pending = append(pending, b.ID)
					open[b.ID] = true
				}
				if dedup != nil {
					dedup = append(dedup, b)
				}
			}
			if dedup != nil {
				m.Content = dedup
			}
			// external: Strict upstreams such as DeepSeek Anthropic API refuse text blocks after tool_use.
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
				rest = append(rest, aBlock{Type: "text", Text: toolResultText(b)})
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
				kept = append(kept, aBlock{Type: "tool_result", ToolUseID: id, Content: interruptedToolResult, IsError: true})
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
	switch c := b.Content.(type) {
	case string:
		if strings.TrimSpace(c) == "" {
			return "Tool result received."
		}
		return c
	case json.RawMessage:
		var text string
		if firstJSONByte(c) == '"' && json.Unmarshal(c, &text) == nil {
			if strings.TrimSpace(text) == "" {
				return "Tool result received."
			}
			return text
		}
	}
	return "Tool result received."
}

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
