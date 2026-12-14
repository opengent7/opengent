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
	copilotInternalRE = regexp.MustCompile(`^(copilot-search|exec-agent|trajectory)|-(secondary|tertiary|4th|free-auto)$`)
	choicesBytes      = []byte(`"choices"`)
)

// ApplyRequestHeaders sets Copilot inference headers on an outgoing request.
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

func lastRole(body []byte) string {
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

// IsQuotaExhausted402 reports whether Copilot answered HTTP 402 indicating quota exhaustion.
func IsQuotaExhausted402(status int) bool {
	return status == http.StatusPaymentRequired
}

// FetchModels fetches the chat/responses/anthropic models enabled for the Copilot session.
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

// BackfillChatSSEChunkObject injects "object":"chat.completion.chunk" into a Copilot Chat SSE data line
// when the JSON payload has a "choices" array and omits top-level "object" (Magpie 8229ebf / #7115, #8298).
// All other lines are returned byte-for-byte unchanged.
func BackfillChatSSEChunkObject(line []byte) []byte {
	if !bytes.Contains(line, choicesBytes) {
		return line
	}
	body := bytes.TrimRight(line, "\r\n")
	ending := line[len(body):]
	data, ok := bytes.CutPrefix(body, []byte("data:"))
	if !ok {
		return line
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return line
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) != nil || obj == nil {
		return line
	}
	if _, hasObj := obj["object"]; hasObj {
		return line
	}
	choicesRaw := bytes.TrimSpace(obj["choices"])
	if len(choicesRaw) == 0 || choicesRaw[0] != '[' {
		return line
	}
	// Preserve existing bytes by splicing `"object":"chat.completion.chunk",` right after `{`.
	out := make([]byte, 0, len(line)+len(`"object":"chat.completion.chunk",`))
	out = append(out, "data: "...)
	out = append(out, '{')
	out = append(out, `"object":"chat.completion.chunk",`...)
	out = append(out, trimmed[1:]...)
	out = append(out, ending...)
	return out
}

// NewChatObjectBackfillReader wraps a Copilot Chat SSE stream and backfills missing "object" fields
// line by line without buffering across complete events.
func NewChatObjectBackfillReader(r io.Reader) io.Reader {
	return &chatObjectBackfillReader{r: r}
}

type chatObjectBackfillReader struct {
	r   io.Reader
	in  []byte
	out []byte
	eof bool
}

func (b *chatObjectBackfillReader) Read(p []byte) (int, error) {
	for len(b.out) == 0 {
		if b.eof {
			return 0, io.EOF
		}
		tmp := make([]byte, max(len(p), 4096))
		n, err := b.r.Read(tmp)
		if n > 0 {
			b.in = append(b.in, tmp[:n]...)
			b.drainLines(false)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				b.eof = true
				b.drainLines(true)
				if len(b.out) == 0 {
					return 0, io.EOF
				}
				break
			}
			return 0, err
		}
	}
	n := copy(p, b.out)
	b.out = b.out[n:]
	return n, nil
}

func (b *chatObjectBackfillReader) drainLines(flush bool) {
	for {
		idx := bytes.IndexByte(b.in, '\n')
		if idx < 0 {
			break
		}
		line := b.in[:idx+1]
		b.out = append(b.out, BackfillChatSSEChunkObject(line)...)
		b.in = b.in[idx+1:]
	}
	if flush && len(b.in) > 0 {
		b.out = append(b.out, BackfillChatSSEChunkObject(b.in)...)
		b.in = nil
	}
}
