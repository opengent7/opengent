// 来源：yetone/magpie internal/provider/account.go、internal/gateway/chattidy.go（8229ebf）、
// internal/gateway/routing.go @36f6f507ae873249e3bde3d482147e6a5dc80e01（MIT，见 ../../LICENSE.magpie 与 ../../UPSTREAM.md）。
package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const maxModelsBody = 4 << 20

var (
	copilotInternalRE  = regexp.MustCompile(`^(copilot-search|exec-agent|trajectory)|-(secondary|tertiary|4th|free-auto)$`)
	choicesBytes       = []byte(`"choices"`)
	copilotNullLiteral = []byte("null")
	copilotDataPrefix  = []byte("data:")
	copilotObjectField = []byte(`"object":"chat.completion.chunk",`)
)

func ApplyRequestHeaders(h http.Header, sessionToken string, body []byte) {
	h.Set("Authorization", "Bearer "+sessionToken)
	setCopilotEditorHeaders(h)
	h.Set("X-GitHub-Api-Version", APIVersion)
	h.Set("Openai-Intent", "conversation-panel")
	h.Set("X-Initiator", "agent")
	if lastRole(body) == "user" {
		h.Set("X-Initiator", "user")
	}
	if bytes.Contains(body, []byte(`"image_url"`)) ||
		bytes.Contains(body, []byte(`"input_image"`)) ||
		bytes.Contains(body, []byte(`"type":"image"`)) ||
		bytes.Contains(body, []byte(`"type": "image"`)) {
		h.Set("Copilot-Vision-Request", "true")
	}
}

func decodeCommonRole(raw []byte) (string, bool) {
	if len(raw) == 0 || bytes.Equal(raw, copilotNullLiteral) {
		return "", true
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		switch string(inner) {
		case "user":
			return "user", true
		case "assistant":
			return "assistant", true
		case "tool":
			return "tool", true
		case "system":
			return "system", true
		case "developer":
			return "developer", true
		case "":
			return "", true
		default:
			return string(inner), true
		}
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func isAllToolResultBlocks(contentRaw []byte) (allToolResult bool, needSlow bool) {
	if len(contentRaw) == 0 || contentRaw[0] != '[' {
		return false, false
	}
	total := 0
	results := 0
	validBlocks := true
	ok := wire.VisitArraySpans(contentRaw, func(start, end int) bool {
		elem := contentRaw[start:end]
		if bytes.Equal(elem, copilotNullLiteral) {
			total++
			return true
		}
		if len(elem) == 0 || elem[0] != '{' {
			validBlocks = false
			return false
		}
		total++
		var typeRaw []byte
		elemOK := wire.VisitObjectFields(elem, func(f wire.TopLevelField) bool {
			if f.HasEscape || f.HasNonASCII {
				needSlow = true
				return false
			}
			k := elem[f.KeyStart+1 : f.KeyEnd-1]
			if string(k) == "type" {
				typeRaw = elem[f.ValStart:f.ValEnd]
			} else if len(k) == 4 && wire.EqualFoldASCIIBytes(k, "type") {
				needSlow = true
				return false
			}
			return true
		})
		if needSlow {
			return false
		}
		if !elemOK {
			validBlocks = false
			return false
		}
		if len(typeRaw) > 0 && !bytes.Equal(typeRaw, copilotNullLiteral) {
			if typeRaw[0] != '"' {
				validBlocks = false
				return false
			}
			if wire.JSONStringEquals(typeRaw, "tool_result") {
				results++
			}
		}
		return true
	})
	if needSlow {
		return false, true
	}
	if !ok || !validBlocks || total == 0 {
		return false, false
	}
	return results == total, false
}

func lastRole(body []byte) string {
	var (
		messagesRaw []byte
		inputRaw    []byte
		needSlow    bool
	)
	ok := wire.VisitObjectFields(body, func(f wire.TopLevelField) bool {
		if f.HasEscape || f.HasNonASCII {
			needSlow = true
			return false
		}
		k := body[f.KeyStart+1 : f.KeyEnd-1]
		switch string(k) {
		case "messages":
			messagesRaw = body[f.ValStart:f.ValEnd]
		case "input":
			inputRaw = body[f.ValStart:f.ValEnd]
		default:
			if (len(k) == 8 && wire.EqualFoldASCIIBytes(k, "messages")) ||
				(len(k) == 5 && wire.EqualFoldASCIIBytes(k, "input")) {
				needSlow = true
				return false
			}
		}
		return true
	})
	if needSlow {
		return lastRoleSlow(body)
	}
	if !ok {
		return ""
	}
	if len(messagesRaw) > 0 && !bytes.Equal(messagesRaw, copilotNullLiteral) {
		if messagesRaw[0] != '[' {
			return ""
		}
		var (
			lastStart, lastEnd int
			count              int
			badElem            bool
		)
		arrOK := wire.VisitArraySpans(messagesRaw, func(start, end int) bool {
			elem := messagesRaw[start:end]
			if len(elem) == 0 || (elem[0] != '{' && !bytes.Equal(elem, copilotNullLiteral)) {
				badElem = true
				return false
			}
			lastStart, lastEnd = start, end
			count++
			return true
		})
		if badElem {
			return lastRoleSlow(body)
		}
		if !arrOK {
			return ""
		}
		if count > 0 {
			lastElem := messagesRaw[lastStart:lastEnd]
			if bytes.Equal(lastElem, copilotNullLiteral) {
				return ""
			}
			var roleRaw, contentRaw []byte
			elemOK := wire.VisitObjectFields(lastElem, func(f wire.TopLevelField) bool {
				if f.HasEscape || f.HasNonASCII {
					needSlow = true
					return false
				}
				k := lastElem[f.KeyStart+1 : f.KeyEnd-1]
				switch string(k) {
				case "role":
					roleRaw = lastElem[f.ValStart:f.ValEnd]
				case "content":
					contentRaw = lastElem[f.ValStart:f.ValEnd]
				default:
					if (len(k) == 4 && wire.EqualFoldASCIIBytes(k, "role")) ||
						(len(k) == 7 && wire.EqualFoldASCIIBytes(k, "content")) {
						needSlow = true
						return false
					}
				}
				return true
			})
			if needSlow {
				return lastRoleSlow(body)
			}
			if !elemOK {
				return ""
			}
			role, roleOK := decodeCommonRole(roleRaw)
			if !roleOK {
				return ""
			}
			if role == "user" && len(contentRaw) > 0 && contentRaw[0] == '[' {
				allTool, slow := isAllToolResultBlocks(contentRaw)
				if slow {
					return lastRoleSlow(body)
				}
				if allTool {
					return "tool"
				}
			}
			return role
		}
	}
	if len(inputRaw) == 0 {
		return ""
	}
	if inputRaw[0] == '"' || bytes.Equal(inputRaw, copilotNullLiteral) {
		return "user"
	}
	if inputRaw[0] != '[' {
		return ""
	}
	var (
		lastStart, lastEnd int
		count              int
		badElem            bool
	)
	arrOK := wire.VisitArraySpans(inputRaw, func(start, end int) bool {
		elem := inputRaw[start:end]
		if len(elem) == 0 || (elem[0] != '{' && !bytes.Equal(elem, copilotNullLiteral)) {
			badElem = true
			return false
		}
		lastStart, lastEnd = start, end
		count++
		return true
	})
	if badElem {
		return lastRoleSlow(body)
	}
	if !arrOK || count == 0 {
		return ""
	}
	lastElem := inputRaw[lastStart:lastEnd]
	if bytes.Equal(lastElem, copilotNullLiteral) {
		return ""
	}
	var roleRaw []byte
	elemOK := wire.VisitObjectFields(lastElem, func(f wire.TopLevelField) bool {
		if f.HasEscape || f.HasNonASCII {
			needSlow = true
			return false
		}
		k := lastElem[f.KeyStart+1 : f.KeyEnd-1]
		if string(k) == "role" {
			roleRaw = lastElem[f.ValStart:f.ValEnd]
		} else if len(k) == 4 && wire.EqualFoldASCIIBytes(k, "role") {
			needSlow = true
			return false
		}
		return true
	})
	if needSlow {
		return lastRoleSlow(body)
	}
	if !elemOK {
		return ""
	}
	role, roleOK := decodeCommonRole(roleRaw)
	if !roleOK {
		return ""
	}
	return role
}

func lastRoleSlow(body []byte) string {
	var v struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(body, &v) != nil {
		return ""
	}
	if len(v.Messages) > 0 {
		last := v.Messages[len(v.Messages)-1]
		var blocks []struct {
			Type string `json:"type"`
		}
		if last.Role == "user" && json.Unmarshal(last.Content, &blocks) == nil && len(blocks) > 0 {
			results := 0
			for _, b := range blocks {
				if b.Type == "tool_result" {
					results++
				}
			}
			if results == len(blocks) {
				return "tool"
			}
		}
		return last.Role
	}
	var text string
	if json.Unmarshal(v.Input, &text) == nil {
		return "user"
	}
	var items []struct {
		Role string `json:"role"`
	}
	if json.Unmarshal(v.Input, &items) != nil || len(items) == 0 {
		return ""
	}
	return items[len(items)-1].Role
}

func FetchModels(ctx context.Context, client *http.Client, apiBase, sessionToken, planType, accessSKU string) ([]modelgateway.UpstreamModel, error) {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = DefaultAPIBase
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	req.Header.Set("Accept", "application/json")
	setCopilotEditorHeaders(req.Header)
	req.Header.Set("X-GitHub-Api-Version", ModelsAPIVersion)

	res, err := httpClientOrDefault(client).Do(req)
	if err != nil {
		return nil, errors.New("copilot models endpoint unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(res.Body, maxModelsBody))
	if res.StatusCode != http.StatusOK {
		return nil, &StatusError{
			Operation:    "models",
			StatusCode:   res.StatusCode,
			TokenRevoked: res.StatusCode == http.StatusUnauthorized,
			Restricted:   IsToSRefused(res.StatusCode, b),
		}
	}
	var payload struct {
		Data []struct {
			ID        string   `json:"id"`
			Name      string   `json:"name"`
			Endpoints []string `json:"supported_endpoints"`
			Billing   *struct {
				Plans []string `json:"restricted_to"`
			} `json:"billing"`
			Capabilities struct {
				Type   string `json:"type"`
				Limits struct {
					Prompt int64 `json:"max_prompt_tokens"`
				} `json:"limits"`
			} `json:"capabilities"`
			Policy *struct {
				State string `json:"state"`
			} `json:"policy"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		return nil, errors.New("copilot models response invalid")
	}

	tier := planTier(planType, accessSKU)
	seen := make(map[string]bool, len(payload.Data))
	out := make([]modelgateway.UpstreamModel, 0, len(payload.Data))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || item.Capabilities.Type != "chat" || copilotInternalRE.MatchString(id) || !safeModelText(id, 256) || seen[id] {
			continue
		}
		if item.Policy != nil && item.Policy.State != "" && item.Policy.State != "enabled" && item.Policy.State != "unconfigured" {
			continue
		}
		if tier != "" && item.Billing != nil && len(item.Billing.Plans) > 0 && !slices.Contains(item.Billing.Plans, tier) {
			continue
		}
		seen[id] = true
		protos := parseSupportedEndpoints(item.Endpoints)
		m := modelgateway.UpstreamModel{
			ID:                 id,
			SupportedProtocols: protos,
		}
		if name := strings.TrimSpace(item.Name); safeModelText(name, 128) && name != id {
			m.DisplayName = name
		}
		if item.Capabilities.Limits.Prompt > 0 && item.Capabilities.Limits.Prompt <= 100_000_000 {
			c := item.Capabilities.Limits.Prompt
			m.ContextTokens = &c
		}
		out = append(out, m)
	}
	return out, nil
}

func parseSupportedEndpoints(endpoints []string) []wire.Protocol {
	if len(endpoints) == 0 {
		return []wire.Protocol{wire.Chat}
	}
	var out []wire.Protocol
	add := func(p wire.Protocol) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, raw := range endpoints {
		s := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case s == "chat" || strings.HasSuffix(s, "/chat/completions"):
			add(wire.Chat)
		case s == "responses" || strings.HasSuffix(s, "/responses"):
			add(wire.Responses)
		case s == "anthropic" || s == "messages" || strings.HasSuffix(s, "/messages"):
			add(wire.Anthropic)
		}
	}
	if len(out) == 0 {
		return []wire.Protocol{wire.Chat}
	}
	return out
}

func safeModelText(s string, limit int) bool {
	if s == "" || len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func checkNeedsChatObjectBackfill(trimmed []byte) bool {
	var fieldBuf [16]wire.TopLevelField
	fn, overflow, ok := wire.ScanTopLevelFields(trimmed, fieldBuf[:])
	if !ok {
		return false
	}
	var hasObj bool
	var choicesRaw []byte
	if !overflow {
		for i := range fn {
			f := &fieldBuf[i]
			if f.KeyEquals(trimmed, "object") {
				hasObj = true
			} else if f.KeyEquals(trimmed, "choices") {
				choicesRaw = f.ValRaw(trimmed)
			}
		}
	} else {
		ok = wire.VisitObjectFields(trimmed, func(f wire.TopLevelField) bool {
			if f.KeyEquals(trimmed, "object") {
				hasObj = true
			} else if f.KeyEquals(trimmed, "choices") {
				choicesRaw = f.ValRaw(trimmed)
			}
			return true
		})
		if !ok {
			return false
		}
	}
	return !hasObj && len(choicesRaw) > 0 && choicesRaw[0] == '['
}

func parseBackfillCandidate(line []byte) (trimmed, ending []byte, ok bool) {
	if !bytes.Contains(line, choicesBytes) {
		return nil, nil, false
	}
	body := bytes.TrimRight(line, "\r\n")
	ending = line[len(body):]
	data, hasPrefix := bytes.CutPrefix(body, copilotDataPrefix)
	if !hasPrefix {
		return nil, nil, false
	}
	trimmed = bytes.TrimSpace(data)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return nil, nil, false
	}
	if !checkNeedsChatObjectBackfill(trimmed) {
		return nil, nil, false
	}
	return trimmed, ending, true
}

func appendBackfilledChatSSELine(dst, line []byte) []byte {
	trimmed, ending, ok := parseBackfillCandidate(line)
	if !ok {
		return append(dst, line...)
	}
	dst = append(dst, "data: {"...)
	dst = append(dst, copilotObjectField...)
	dst = append(dst, trimmed[1:]...)
	dst = append(dst, ending...)
	return dst
}

// external: GitHub Copilot Chat SSE chunks sometimes omit top-level "object":"chat.completion.chunk" while containing "choices".
// when the JSON payload has a "choices" array and omits top-level "object" (Magpie 8229ebf / #7115, #8298).
// All other lines are returned byte-for-byte unchanged.
func BackfillChatSSEChunkObject(line []byte) []byte {
	trimmed, ending, ok := parseBackfillCandidate(line)
	if !ok {
		return line
	}
	out := make([]byte, 0, len(line)+len(copilotObjectField)+1)
	out = append(out, "data: {"...)
	out = append(out, copilotObjectField...)
	out = append(out, trimmed[1:]...)
	out = append(out, ending...)
	return out
}

const maxBackfillRetainedBuf = 64 << 10

func NewChatObjectBackfillReader(r io.Reader) io.Reader {
	return &chatObjectBackfillReader{r: r}
}

type chatObjectBackfillReader struct {
	r      io.Reader
	in     []byte
	inOff  int
	out    []byte
	outOff int
	err    error
	eof    bool
}

func (b *chatObjectBackfillReader) resetOut() {
	if cap(b.out) > maxBackfillRetainedBuf {
		b.out = nil
	} else {
		b.out = b.out[:0]
	}
	b.outOff = 0
}

func (b *chatObjectBackfillReader) resetIn() {
	if cap(b.in) > maxBackfillRetainedBuf {
		b.in = nil
	} else {
		b.in = b.in[:0]
	}
	b.inOff = 0
}

func (b *chatObjectBackfillReader) Read(p []byte) (int, error) {
	for b.outOff >= len(b.out) {
		b.resetOut()
		if b.err != nil {
			err := b.err
			b.err = nil
			return 0, err
		}
		if b.eof {
			return 0, io.EOF
		}
		if b.inOff > 0 {
			rem := copy(b.in, b.in[b.inOff:])
			b.in = b.in[:rem]
			b.inOff = 0
		}
		readChunk := max(len(p), 4096)
		if cap(b.in)-len(b.in) < readChunk {
			newCap := max(cap(b.in)*2, len(b.in)+readChunk)
			grown := make([]byte, len(b.in), newCap)
			copy(grown, b.in)
			b.in = grown
		}
		n, err := b.r.Read(b.in[len(b.in):cap(b.in)])
		if n > 0 {
			b.in = b.in[:len(b.in)+n]
			b.drainLines(false)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				b.eof = true
				b.drainLines(true)
				if b.outOff >= len(b.out) {
					return 0, io.EOF
				}
				break
			}
			if b.outOff < len(b.out) {
				b.err = err
				break
			}
			return 0, err
		}
	}
	n := copy(p, b.out[b.outOff:])
	b.outOff += n
	if b.outOff >= len(b.out) {
		b.resetOut()
	}
	return n, nil
}

func (b *chatObjectBackfillReader) drainLines(flush bool) {
	for {
		idx := bytes.IndexByte(b.in[b.inOff:], '\n')
		if idx < 0 {
			break
		}
		line := b.in[b.inOff : b.inOff+idx+1]
		b.out = appendBackfilledChatSSELine(b.out, line)
		b.inOff += idx + 1
	}
	if b.inOff >= len(b.in) {
		b.resetIn()
		return
	}
	if flush {
		b.out = appendBackfilledChatSSELine(b.out, b.in[b.inOff:])
		b.resetIn()
	}
}
