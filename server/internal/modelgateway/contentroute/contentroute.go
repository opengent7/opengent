// Package contentroute implements tenant opt-in, purely in-memory rule-based intent routing
// and native-only decision model helpers (D-122).
//
// Redline invariants (D-078 / D-122):
//   - Only active when the tenant explicitly enables model_gateway_content_routing (default off).
//   - Features and turn decisions live strictly on the request stack and are never logged,
//     audited, or persisted to the database.
//   - Decision model calls are restricted to tenant-owned native connections authorized for
//     the project and billed independently by the Host.
package contentroute

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	// MaxDecisionExcerptBytes caps the prompt excerpt sent to a decision model.
	MaxDecisionExcerptBytes = 1024
	// decisionMaxTokens caps the decision model's reply length.
	decisionMaxTokens = 64
)

// Features is the ephemeral per-request feature summary extracted in memory for content routing.
type Features struct {
	HasTools     bool
	HasImages    bool
	MessageChars int
	LastUserText string
}

// Decision is the ephemeral routing outcome chosen by a rule or decision model.
type Decision struct {
	MemberIndex     int
	ReasoningEffort string
}

// ExtractFeatures parses a client request body in memory and extracts structural features
// plus the last user message text (for keyword rules / bounded decision excerpt).
func ExtractFeatures(proto wire.Protocol, body []byte) Features {
	ir, err := translate.ParseRequest(proto, body)
	if err != nil || ir == nil {
		return Features{}
	}
	f := Features{HasTools: len(ir.Tools) > 0, MessageChars: len(ir.System)}
	for _, m := range ir.Messages {
		var userBuf strings.Builder
		for _, p := range m.Parts {
			switch p.Kind {
			case translate.Text:
				f.MessageChars += len(p.Text)
				if m.Role == "user" {
					if userBuf.Len() > 0 {
						userBuf.WriteByte('\n')
					}
					userBuf.WriteString(p.Text)
				}
			case translate.Image, translate.File:
				f.HasImages = true
			case translate.ToolResult:
				f.MessageChars += len(p.Text)
			}
		}
		if m.Role == "user" && userBuf.Len() > 0 {
			f.LastUserText = userBuf.String()
		}
	}
	return f
}

// MatchRule evaluates rules in order and returns the first matching rule's decision.
func MatchRule(rules []domain.ContentRoutingRule, f Features) (Decision, bool) {
	lowerUser := strings.ToLower(f.LastUserText)
	for _, r := range rules {
		if r.HasTools != nil && *r.HasTools != f.HasTools {
			continue
		}
		if r.HasImages != nil && *r.HasImages != f.HasImages {
			continue
		}
		if r.MinMessageChars != nil && f.MessageChars < *r.MinMessageChars {
			continue
		}
		if r.MaxMessageChars != nil && f.MessageChars > *r.MaxMessageChars {
			continue
		}
		if len(r.Keywords) > 0 {
			matchedKW := false
			for _, kw := range r.Keywords {
				if strings.Contains(lowerUser, strings.ToLower(kw)) {
					matchedKW = true
					break
				}
			}
			if !matchedKW {
				continue
			}
		}
		return Decision{MemberIndex: r.TargetMemberIndex, ReasoningEffort: r.ReasoningEffort}, true
	}
	return Decision{}, false
}

// PromoteMember returns a copy of cands with candidates matching snapshot memberIndex moved
// to the front while preserving the failover order of all other candidates.
func PromoteMember(cands []route.Candidate, memberIndexes []int, targetSnapshotIndex int) []route.Candidate {
	if len(cands) <= 1 || targetSnapshotIndex < 0 {
		return cands
	}
	snapshotOf := func(memberPos int) int {
		if memberPos >= 0 && memberPos < len(memberIndexes) {
			return memberIndexes[memberPos]
		}
		return memberPos
	}
	front := make([]route.Candidate, 0, len(cands))
	rest := make([]route.Candidate, 0, len(cands))
	for _, c := range cands {
		if snapshotOf(c.Member) == targetSnapshotIndex {
			front = append(front, c)
		} else {
			rest = append(rest, c)
		}
	}
	if len(front) == 0 {
		return cands
	}
	return append(front, rest...)
}

// BuildDecisionRequest constructs a minimal non-streaming classification request in the
// decision model's protocol (D-122). The user excerpt is truncated to MaxDecisionExcerptBytes.
func BuildDecisionRequest(proto wire.Protocol, model string, f Features, memberCount int, hints []string) []byte {
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "Choose the best route member index (0 to %d) and optional reasoning_effort (none, low, medium, high, xhigh, max) for this request.\n", memberCount-1)
	fmt.Fprintf(&prompt, "Reply ONLY with JSON: {\"member_index\": 0, \"reasoning_effort\": \"medium\"}\n")
	if len(hints) > 0 {
		prompt.WriteString("Members:\n")
		for i, h := range hints {
			if i >= memberCount {
				break
			}
			if h != "" {
				fmt.Fprintf(&prompt, "- %d: %s\n", i, h)
			}
		}
	}
	fmt.Fprintf(&prompt, "Metadata: has_tools=%t has_images=%t message_chars=%d\n", f.HasTools, f.HasImages, f.MessageChars)
	if excerpt := truncateUTF8(f.LastUserText, MaxDecisionExcerptBytes); excerpt != "" {
		prompt.WriteString("Last user message excerpt:\n")
		prompt.WriteString(excerpt)
	}
	text := prompt.String()
	var payload any
	switch proto {
	case wire.Anthropic:
		payload = map[string]any{
			"model":      model,
			"max_tokens": decisionMaxTokens,
			"stream":     false,
			"messages":   []map[string]any{{"role": "user", "content": text}},
		}
	case wire.Responses:
		payload = map[string]any{
			"model":             model,
			"max_output_tokens": decisionMaxTokens,
			"stream":            false,
			"store":             false,
			"input":             text,
		}
	default: // wire.Chat
		payload = map[string]any{
			"model":      model,
			"max_tokens": decisionMaxTokens,
			"stream":     false,
			"messages":   []map[string]any{{"role": "user", "content": text}},
		}
	}
	return marshalNoEscape(payload)
}

// ParseDecisionReply extracts {member_index, reasoning_effort} from a non-streaming reply
// of proto. Returns (Decision{}, false) on any error or out-of-range index.
func ParseDecisionReply(proto wire.Protocol, body []byte, memberCount int) (Decision, bool) {
	if len(body) == 0 || memberCount <= 0 {
		return Decision{}, false
	}
	text := extractReplyText(proto, body)
	if text == "" {
		return Decision{}, false
	}
	start := strings.IndexByte(text, '{')
	end := strings.LastIndexByte(text, '}')
	if start < 0 || end <= start {
		return Decision{}, false
	}
	var parsed struct {
		MemberIndex     *int   `json:"member_index"`
		ReasoningEffort string `json:"reasoning_effort"`
	}
	if json.Unmarshal([]byte(text[start:end+1]), &parsed) != nil || parsed.MemberIndex == nil {
		return Decision{}, false
	}
	idx := *parsed.MemberIndex
	if idx < 0 || idx >= memberCount {
		return Decision{}, false
	}
	effort := strings.ToLower(strings.TrimSpace(parsed.ReasoningEffort))
	switch effort {
	case "", "none", "low", "medium", "high", "xhigh", "max":
	default:
		effort = ""
	}
	return Decision{MemberIndex: idx, ReasoningEffort: effort}, true
}

func extractReplyText(proto wire.Protocol, body []byte) string {
	switch proto {
	case wire.Anthropic:
		var v struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal(body, &v) != nil {
			return ""
		}
		var sb strings.Builder
		for _, c := range v.Content {
			if c.Type == "text" {
				sb.WriteString(c.Text)
			}
		}
		return sb.String()
	case wire.Responses:
		var v struct {
			OutputText string `json:"output_text"`
			Output     []struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
		}
		if json.Unmarshal(body, &v) != nil {
			return ""
		}
		if v.OutputText != "" {
			return v.OutputText
		}
		var sb strings.Builder
		for _, item := range v.Output {
			for _, c := range item.Content {
				sb.WriteString(c.Text)
			}
		}
		return sb.String()
	default: // wire.Chat
		var v struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(body, &v) != nil || len(v.Choices) == 0 {
			return ""
		}
		return v.Choices[0].Message.Content
	}
}

// ApplyReasoningEffort sets the reasoning effort override on a client request body in memory,
// clearing any case- or Unicode-folded aliases of the effort/thinking fields to prevent cross-protocol bypass.
func ApplyReasoningEffort(proto wire.Protocol, body []byte, effort string) []byte {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" || len(body) == 0 {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return body
	}
	deleteFolded := func(obj map[string]any, target string) {
		for k := range obj {
			if strings.EqualFold(k, target) {
				delete(obj, k)
			}
		}
	}
	takeFoldedMap := func(obj map[string]any, target string) map[string]any {
		var found map[string]any
		if exact, ok := obj[target].(map[string]any); ok {
			found = exact
		}
		for k, v := range obj {
			if strings.EqualFold(k, target) {
				if found == nil {
					if sub, ok := v.(map[string]any); ok {
						found = sub
					}
				}
				delete(obj, k)
			}
		}
		return found
	}
	switch proto {
	case wire.Anthropic:
		if effort == "none" {
			deleteFolded(m, "thinking")
			if oc := takeFoldedMap(m, "output_config"); oc != nil {
				deleteFolded(oc, "effort")
				if len(oc) > 0 {
					m["output_config"] = oc
				}
			}
		} else {
			oc := takeFoldedMap(m, "output_config")
			if oc == nil {
				oc = map[string]any{}
			}
			deleteFolded(oc, "effort")
			oc["effort"] = effort
			m["output_config"] = oc
		}
	case wire.Responses:
		if effort == "none" {
			deleteFolded(m, "reasoning")
		} else {
			r := takeFoldedMap(m, "reasoning")
			if r == nil {
				r = map[string]any{}
			}
			deleteFolded(r, "effort")
			r["effort"] = effort
			m["reasoning"] = r
		}
	default: // wire.Chat
		deleteFolded(m, "reasoning_effort")
		m["reasoning_effort"] = effort
	}
	if out := marshalNoEscape(m); out != nil {
		return out
	}
	return body
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func marshalNoEscape(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return nil
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}
