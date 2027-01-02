// 来源：yetone/magpie internal/gateway/ir.go 与 format.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。

package translate

import (
	"encoding/json"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
)

type Kind string

const (
	Text       Kind = "text"
	Image      Kind = "image"
	File       Kind = "file"
	ToolCall   Kind = "tool_call"
	ToolResult Kind = "tool_result"
	Thinking   Kind = "thinking"
)

type Part struct {
	Kind Kind
	Text string

	MediaType string
	Data      string
	URL       string

	ID   string
	Name string
	Args json.RawMessage

	CallID  string
	IsError bool
	Images  []Part

	Signature string
}

func attachmentText(p Part) string {
	if p.URL != "" {
		return "[attachment " + p.MediaType + ": " + p.URL + "]"
	}
	return "[attachment " + p.MediaType + "]"
}

type Message struct {
	Role  string
	Parts []Part
}

func joinSplitCalls(ms []Message) []Message {
	out := make([]Message, 0, len(ms))
	for _, m := range ms {
		if n := len(out); n > 0 && m.Role == "assistant" && out[n-1].Role == "assistant" && hasCalls(out[n-1].Parts) {
			out[n-1].Parts = append(out[n-1].Parts, m.Parts...)
			continue
		}
		out = append(out, Message{Role: m.Role, Parts: append([]Part(nil), m.Parts...)})
	}
	return out
}

func hasCalls(parts []Part) bool {
	for _, p := range parts {
		if p.Kind == ToolCall {
			return true
		}
	}
	return false
}

type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage
	Strict      bool
}

type Request struct {
	Model             string
	System            string
	Messages          []Message
	Tools             []Tool
	ToolChoice        string
	MaxTokens         int
	Temp              *float64
	TopP              *float64
	Stop              []string
	Stream            bool
	Effort            string
	Thinking          bool
	ThinkOff          bool
	EffortRoundDown   bool
	Parallel          *bool
	CacheKey          string
	Include           []string
	ClientMetadata    json.RawMessage
	Text              json.RawMessage
	Metadata          json.RawMessage
	Format            *Format
	Namespaced        map[string]nsTool
	GeminiServiceTier string
}

type nsTool struct {
	Namespace, Name string
	Search, Custom  bool
}

type EventKind int

const (
	KStart EventKind = iota
	KText
	KThink
	KSig
	KToolStart
	KToolArgs
	KStop
	KUsage
	KError
	KThinkStart
)

type Event struct {
	Kind     EventKind
	Text     string
	textBuf  []byte
	rawJSON  []byte
	ID       string
	Name     string
	MsgID    string
	Model    string
	Stop     string
	Usage    Usage
	hasInput bool
}

func (e Event) hasText() bool {
	return len(e.textBuf) > 0 || e.Text != ""
}

func (e Event) textLen() int {
	if len(e.textBuf) > 0 {
		return len(e.textBuf)
	}
	return len(e.Text)
}

func (e Event) textString() string {
	if e.Text != "" {
		return e.Text
	}
	if len(e.textBuf) > 0 {
		return string(e.textBuf)
	}
	return ""
}

func (e Event) writeTextTo(b *strings.Builder) {
	if len(e.textBuf) > 0 {
		b.Write(e.textBuf)
		return
	}
	b.WriteString(e.Text)
}

func (e Event) appendJSONText(dst []byte) []byte {
	if len(e.rawJSON) > 0 {
		return append(dst, e.rawJSON...)
	}
	if len(e.textBuf) > 0 {
		return appendJSONStringBytes(dst, e.textBuf)
	}
	return appendJSONString(dst, e.Text)
}

func (e Event) materialize() Event {
	if len(e.textBuf) > 0 {
		e.Text = string(e.textBuf)
		e.textBuf = nil
	}
	e.rawJSON = nil
	return e
}

type streamMeta struct {
	stop    string
	hasTool bool
	usage   Usage
}

func (m *streamMeta) add(ev Event) {
	switch ev.Kind {
	case KStart:
		m.usage.add(ev.Usage)
	case KToolStart:
		m.hasTool = true
	case KStop:
		m.stop = ev.Stop
	case KUsage:
		m.usage.addStreamed(ev.Usage, ev.hasInput)
	}
}

func (m *streamMeta) finalStop() string {
	if m.stop == "" || m.stop == "stop" {
		if m.hasTool {
			return "tool"
		}
		return "stop"
	}
	return m.stop
}

type Usage struct {
	Input        int
	Output       int
	CacheRead    int
	CacheWrite   int
	CacheWrite1h int
	Reasoning    int
	restart      bool
}

func clampTokenCount(n int) int {
	if n < 0 {
		return 0
	}
	if n > meter.MaxTokenCount {
		return meter.MaxTokenCount
	}
	return n
}

func satAddToken(a, b int) int {
	a, b = clampTokenCount(a), clampTokenCount(b)
	if a > meter.MaxTokenCount-b {
		return meter.MaxTokenCount
	}
	return a + b
}

func satSubToken(a, b int) int {
	a, b = clampTokenCount(a), clampTokenCount(b)
	if a <= b {
		return 0
	}
	return a - b
}

func (u Usage) prompt() int {
	return satAddToken(satAddToken(u.Input, u.CacheRead), u.CacheWrite)
}

func fromMeterUsage(u meter.Usage) Usage {
	return Usage{
		Input:        u.Input,
		Output:       u.Output,
		CacheRead:    u.CacheRead,
		CacheWrite:   u.CacheWrite,
		CacheWrite1h: u.CacheWrite1h,
		Reasoning:    u.Reasoning,
	}
}

func (u *Usage) add(v Usage) {
	if v.restart {
		prevWrite := u.CacheWrite
		prevWrite1h := u.CacheWrite1h
		u.Input = max(v.Input, 0)
		u.CacheRead = max(v.CacheRead, 0)
		u.CacheWrite = max(v.CacheWrite, 0)
		switch {
		case v.CacheWrite1h > 0:
			u.CacheWrite1h = v.CacheWrite1h
		case v.CacheWrite > 0 && v.CacheWrite == prevWrite:
			u.CacheWrite1h = prevWrite1h
		default:
			u.CacheWrite1h = 0
		}
		if v.Output > 0 {
			u.Output = v.Output
		}
		if v.Reasoning > 0 {
			u.Reasoning = v.Reasoning
		}
		return
	}
	if v.Input > 0 {
		u.Input = v.Input
	}
	if v.Output > 0 {
		u.Output = v.Output
	}
	if v.CacheRead > 0 {
		u.CacheRead = v.CacheRead
	}
	if v.CacheWrite > 0 {
		u.CacheWrite = v.CacheWrite
	}
	if v.CacheWrite1h > 0 {
		u.CacheWrite1h = v.CacheWrite1h
	}
	if v.Reasoning > 0 {
		u.Reasoning = v.Reasoning
	}
}

func (u *Usage) addStreamed(v Usage, hasInput bool) {
	u.add(v)
	if hasInput {
		u.Input = v.Input
	}
}

type Result struct {
	ID    string
	Model string
	Parts []Part
	Stop  string
	Usage Usage
}

type collector struct {
	res      Result
	args     strings.Builder
	textBuf  strings.Builder
	sigBuf   strings.Builder
	openKind Kind
	fresh    bool
}

func (c *collector) flushOpen() {
	if c.openKind == "" || len(c.res.Parts) == 0 {
		return
	}
	p := &c.res.Parts[len(c.res.Parts)-1]
	if c.textBuf.Len() > 0 {
		p.Text = c.textBuf.String()
		c.textBuf.Reset()
	}
	if c.sigBuf.Len() > 0 {
		p.Signature = c.sigBuf.String()
		c.sigBuf.Reset()
	}
	c.openKind = ""
}

func (c *collector) last(k Kind) *Part {
	if n := len(c.res.Parts); n > 0 && c.res.Parts[n-1].Kind == k {
		return &c.res.Parts[n-1]
	}
	return nil
}

func (c *collector) closeTool() {
	c.flushOpen()
	if p := c.last(ToolCall); p != nil && p.Args == nil {
		s := strings.TrimSpace(c.args.String())
		if s == "" {
			s = "{}"
		}
		p.Args = json.RawMessage(s)
		c.args.Reset()
	}
}

func (c *collector) add(ev Event) {
	switch ev.Kind {
	case KStart:
		c.res.ID, c.res.Model = ev.MsgID, ev.Model
		c.res.Usage.add(ev.Usage)
	case KText:
		if c.openKind == Text {
			ev.writeTextTo(&c.textBuf)
		} else {
			c.closeTool()
			c.res.Parts = append(c.res.Parts, Part{Kind: Text})
			c.openKind = Text
			ev.writeTextTo(&c.textBuf)
		}
	case KThinkStart:
		c.fresh = true
		return
	case KThink:
		if !c.fresh && c.openKind == Thinking {
			ev.writeTextTo(&c.textBuf)
		} else {
			c.closeTool()
			c.res.Parts = append(c.res.Parts, Part{Kind: Thinking})
			c.openKind = Thinking
			ev.writeTextTo(&c.textBuf)
		}
	case KSig:
		if !c.fresh && c.openKind == Thinking {
			ev.writeTextTo(&c.sigBuf)
		} else if c.fresh {
			c.closeTool()
			c.res.Parts = append(c.res.Parts, Part{Kind: Thinking})
			c.openKind = Thinking
			ev.writeTextTo(&c.sigBuf)
		}
	case KToolStart:
		c.closeTool()
		c.res.Parts = append(c.res.Parts, Part{Kind: ToolCall, ID: ev.ID, Name: ev.Name})
	case KToolArgs:
		ev.writeTextTo(&c.args)
	case KStop:
		c.closeTool()
		c.res.Stop = ev.Stop
	case KUsage:
		c.res.Usage.addStreamed(ev.Usage, ev.hasInput)
	}
	switch ev.Kind {
	case KStart, KUsage, KError:
	default:
		c.fresh = false
	}
}

func (c *collector) finish() Result {
	c.closeTool()
	if c.res.Stop == "" || c.res.Stop == "stop" {
		c.res.Stop = "stop"
		for _, p := range c.res.Parts {
			if p.Kind == ToolCall {
				c.res.Stop = "tool"
			}
		}
	}
	return c.res
}

func saidAnything(parts []Part) bool {
	for _, p := range parts {
		if p.Kind != Thinking {
			return true
		}
	}
	return false
}

func argsOf(p Part) json.RawMessage {
	if len(p.Args) == 0 || strings.TrimSpace(string(p.Args)) == "" {
		return json.RawMessage("{}")
	}
	return p.Args
}

func argsString(p Part) string { return string(argsOf(p)) }

func parseArgs(s string) json.RawMessage {
	s = strings.TrimSpace(s)
	if s == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(s)) && strings.HasPrefix(s, "{") {
		return json.RawMessage(s)
	}
	b, _ := json.Marshal(map[string]string{"input": s})
	return b
}

func text(parts []Part) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Kind == Text {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func firstJSONByte(raw []byte) byte {
	for _, c := range raw {
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			return c
		}
	}
	return 0
}

func stringOrText(raw json.RawMessage) string {
	first := firstJSONByte(raw)
	if first == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	if first != '[' {
		return ""
	}
	var blocks []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ToolName string `json:"tool_name"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var b strings.Builder
		for _, x := range blocks {
			switch x.Type {
			case "text", "input_text", "output_text":
				b.WriteString(x.Text)
			case "tool_reference":
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString("Tool " + x.ToolName + " is loaded and can be called now.")
			}
		}
		return b.String()
	}
	return ""
}

func toolOutput(raw json.RawMessage) (string, []Part) {
	first := firstJSONByte(raw)
	if first == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s, nil
		}
		return "", nil
	}
	if first != '[' {
		return "", nil
	}
	var blocks []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ToolName string `json:"tool_name"`
		Source   *struct {
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
			URL       string `json:"url"`
		} `json:"source"`
		ImageURL json.RawMessage `json:"image_url"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return toolOutputFallback(raw)
	}
	var sb strings.Builder
	var images []Part
	for _, b := range blocks {
		switch b.Type {
		case "text", "input_text", "output_text":
			sb.WriteString(b.Text)
		case "tool_reference":
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString("Tool " + b.ToolName + " is loaded and can be called now.")
		case "image":
			if s := b.Source; s != nil && s.Data != "" {
				images = append(images, Part{Kind: Image, MediaType: s.MediaType, Data: s.Data})
			} else if s != nil && s.URL != "" {
				images = append(images, Part{Kind: Image, URL: s.URL})
			}
		case "input_image", "image_url":
			var u string
			switch firstJSONByte(b.ImageURL) {
			case '"':
				_ = json.Unmarshal(b.ImageURL, &u)
			case '{':
				var o struct {
					URL string `json:"url"`
				}
				_ = json.Unmarshal(b.ImageURL, &o)
				u = o.URL
			}
			if u != "" {
				images = append(images, imagePart(u))
			}
		}
	}
	return sb.String(), images
}

func toolOutputFallback(raw json.RawMessage) (string, []Part) {
	text := stringOrText(raw)
	var blocks []struct {
		Type   string `json:"type"`
		Source *struct {
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
			URL       string `json:"url"`
		} `json:"source"`
		ImageURL json.RawMessage `json:"image_url"`
	}
	if firstJSONByte(raw) != '[' || json.Unmarshal(raw, &blocks) != nil {
		return text, nil
	}
	var images []Part
	for _, b := range blocks {
		switch b.Type {
		case "image":
			if s := b.Source; s != nil && s.Data != "" {
				images = append(images, Part{Kind: Image, MediaType: s.MediaType, Data: s.Data})
			} else if s != nil && s.URL != "" {
				images = append(images, Part{Kind: Image, URL: s.URL})
			}
		case "input_image", "image_url":
			var u string
			switch firstJSONByte(b.ImageURL) {
			case '"':
				_ = json.Unmarshal(b.ImageURL, &u)
			case '{':
				var o struct {
					URL string `json:"url"`
				}
				_ = json.Unmarshal(b.ImageURL, &o)
				u = o.URL
			}
			if u != "" {
				images = append(images, imagePart(u))
			}
		}
	}
	return text, images
}

func effortOf(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "minimal", "none":
		return "low"
	case "low", "medium", "high", "xhigh", "max":
		return strings.ToLower(strings.TrimSpace(s))
	case "ultra":
		return "max"
	}
	return ""
}

func budgetOf(effort string) int {
	switch effort {
	case "low":
		return 4096
	case "medium":
		return 10000
	case "high":
		return 24000
	case "xhigh", "max":
		return 32000
	}
	return 10000
}

func effortOfBudget(n int) string {
	switch {
	case n <= 0:
		return ""
	case n <= 4096:
		return "low"
	case n <= 12000:
		return "medium"
	case n <= 24000:
		return "high"
	}
	return "xhigh"
}

type Format struct {
	Type              string
	Name, Description string
	Schema            json.RawMessage
	Strict            *bool
}

// external: Anthropic structured outputs omit a schema name, whereas OpenAI requires a non-empty name.
const formatName = "response"

func openAIFormat(raw json.RawMessage) *Format {
	var f struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Schema      json.RawMessage `json:"schema"`
		Strict      *bool           `json:"strict"`
		JSONSchema  *struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Schema      json.RawMessage `json:"schema"`
			Strict      *bool           `json:"strict"`
		} `json:"json_schema"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	switch f.Type {
	case "json_object":
		return &Format{Type: "json_object"}
	case "json_schema":
		if js := f.JSONSchema; js != nil {
			f.Name, f.Description, f.Schema, f.Strict = js.Name, js.Description, js.Schema, js.Strict
		}
		if len(sentRaw(f.Schema)) == 0 {
			return &Format{Type: "json_object"}
		}
		if f.Name == "" {
			f.Name = formatName
		}
		return &Format{Type: "json_schema", Name: f.Name, Description: f.Description, Schema: f.Schema, Strict: f.Strict}
	}
	return nil
}

func (f *Format) schema() json.RawMessage {
	if f == nil || f.Type != "json_schema" {
		return nil
	}
	return f.Schema
}

func (f *Format) responses() map[string]any {
	if f.Type != "json_schema" {
		return map[string]any{"type": "json_object"}
	}
	out := map[string]any{"type": "json_schema", "name": f.Name, "schema": f.Schema}
	if f.Description != "" {
		out["description"] = f.Description
	}
	if f.Strict != nil {
		out["strict"] = *f.Strict
	}
	return out
}

func (f *Format) chat() map[string]any {
	if f.Type != "json_schema" {
		return map[string]any{"type": "json_object"}
	}
	js := map[string]any{"name": f.Name, "schema": f.Schema}
	if f.Description != "" {
		js["description"] = f.Description
	}
	if f.Strict != nil {
		js["strict"] = *f.Strict
	}
	return map[string]any{"type": "json_schema", "json_schema": js}
}

func (f *Format) instruction() string {
	if s := f.schema(); len(s) > 0 {
		return "Respond with a single JSON value and nothing else, matching this JSON schema:\n" + string(s) + "."
	}
	return "Respond with a single JSON object and nothing else."
}

func (r *Request) inSystem() *Request {
	if r.Format == nil {
		return r
	}
	q := *r
	q.Format = nil
	if q.System != "" {
		q.System += "\n\n"
	}
	q.System += r.Format.instruction()
	return &q
}

func sentRaw(v json.RawMessage) json.RawMessage {
	if t := strings.TrimSpace(string(v)); t == "" || t == "null" {
		return nil
	}
	return v
}
