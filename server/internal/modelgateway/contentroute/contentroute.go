// Privacy invariant: features and decisions stay on the request stack (never logged/persisted); decision calls only use project-authorized tenant native connections.
package contentroute

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	MaxDecisionExcerptBytes = 1024
	decisionMaxTokens       = 64
)

type Features struct {
	HasTools     bool
	HasImages    bool
	MessageChars int
	LastUserText string
}

type Decision struct {
	MemberIndex     int
	ReasoningEffort string
	RuleID          string
	Confidence      string
}

func ExtractFeatures(proto wire.Protocol, body []byte) Features {
	var f Features
	// Unify structural tool/image/file detection with policy.ExtractFeatures so both engines agree on every payload.
	if pf, ok := mgpolicy.ExtractFeatures(proto, body); ok {
		f.HasTools = pf.HasTools
		f.HasImages = pf.HasImages
		f.MessageChars = pf.MessageChars
	}
	ir, err := translate.ParseRequest(proto, body)
	if err != nil || ir == nil {
		return f
	}
	if len(ir.Tools) > 0 {
		f.HasTools = true
	}
	irChars := len(ir.System)
	for _, m := range ir.Messages {
		var userBuf strings.Builder
		for _, p := range m.Parts {
			switch p.Kind {
			case translate.Text:
				irChars += len(p.Text)
				if m.Role == "user" {
					if userBuf.Len() > 0 {
						userBuf.WriteByte('\n')
					}
					userBuf.WriteString(p.Text)
				}
			case translate.Image, translate.File:
				f.HasImages = true
			case translate.ToolResult:
				irChars += len(p.Text)
			}
		}
		if m.Role == "user" && userBuf.Len() > 0 {
			f.LastUserText = userBuf.String()
		}
	}
	if irChars > f.MessageChars {
		f.MessageChars = irChars
	}
	return f
}

func MatchRule(rules []domain.ContentRoutingRule, f Features) (Decision, bool) {
	dec, _, ok := MatchRuleWithIndex(rules, f)
	return dec, ok
}

func MatchRuleWithIndex(rules []domain.ContentRoutingRule, f Features) (Decision, int, bool) {
	lowerUser := strings.ToLower(f.LastUserText)
	for i, r := range rules {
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
		ruleID := strings.TrimSpace(r.ID)
		if ruleID == "" {
			ruleID = domain.ContentRoutingRuleID(i, r.Name)
		}
		return Decision{
			MemberIndex:     r.TargetMemberIndex,
			ReasoningEffort: r.ReasoningEffort,
			RuleID:          ruleID,
			Confidence:      domain.ContentRouteConfidenceExactRule,
		}, i, true
	}
	return Decision{}, -1, false
}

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

func BuildDecisionRequest(proto wire.Protocol, model string, f Features, memberCount int, hints []string) []byte {
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "Choose the best route member index (0 to %d), optional reasoning_effort (none, low, medium, high, xhigh, max), and confidence (high, medium, low) for this request.\n", memberCount-1)
	fmt.Fprintf(&prompt, "Reply ONLY with JSON: {\"member_index\": 0, \"reasoning_effort\": \"medium\", \"confidence\": \"high\"}\n")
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
	case wire.Gemini:
		payload = map[string]any{
			"contents": []map[string]any{
				{"role": "user", "parts": []map[string]any{{"text": text}}},
			},
			"generationConfig": map[string]any{"maxOutputTokens": decisionMaxTokens},
		}
	default:
		payload = map[string]any{
			"model":      model,
			"max_tokens": decisionMaxTokens,
			"stream":     false,
			"messages":   []map[string]any{{"role": "user", "content": text}},
		}
	}
	return marshalNoEscape(payload)
}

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
		Confidence      string `json:"confidence"`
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
	conf := strings.ToLower(strings.TrimSpace(parsed.Confidence))
	switch conf {
	case domain.ContentRouteConfidenceHigh, domain.ContentRouteConfidenceMedium, domain.ContentRouteConfidenceLow:
	default:
		conf = domain.ContentRouteConfidenceMedium
	}
	return Decision{MemberIndex: idx, ReasoningEffort: effort, Confidence: conf}, true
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
	case wire.Gemini:
		var v struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal(body, &v) != nil {
			return ""
		}
		var sb strings.Builder
		for _, cand := range v.Candidates {
			for _, pt := range cand.Content.Parts {
				if !pt.Thought && pt.Text != "" {
					sb.WriteString(pt.Text)
				}
			}
		}
		return sb.String()
	default:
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

func scanTopObject(body []byte, backing []wire.TopLevelField) (wire.TopLevelObject, bool) {
	n, overflow, ok := wire.ScanTopLevelFields(body, backing)
	if !ok {
		return wire.TopLevelObject{}, false
	}
	if !overflow {
		return wire.TopLevelObject{Src: body, Fields: backing[:n]}, true
	}
	return wire.ParseTopLevelObject(body)
}

// Clears case/Unicode-folded aliases to prevent parser-differential bypass.
func ApplyReasoningEffort(proto wire.Protocol, body []byte, effort string) []byte {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" || len(body) == 0 {
		return body
	}
	var fieldBuf [16]wire.TopLevelField
	obj, ok := scanTopObject(body, fieldBuf[:])
	if !ok {
		return body
	}
	findFoldedObject := func(target string) (wire.TopLevelObject, bool, bool) {
		var exactVal, aliasVal []byte
		anyMatched := false
		for i := range obj.Fields {
			f := &obj.Fields[i]
			if !f.KeyEqualFold(obj.Src, target) {
				continue
			}
			anyMatched = true
			raw := f.ValRaw(obj.Src)
			if len(raw) > 0 && raw[0] == '{' {
				if f.KeyEquals(obj.Src, target) {
					exactVal = raw
				} else if aliasVal == nil {
					aliasVal = raw
				}
			}
		}
		chosen := exactVal
		if chosen == nil {
			chosen = aliasVal
		}
		if chosen == nil {
			return wire.TopLevelObject{}, false, anyMatched
		}
		var subBuf [8]wire.TopLevelField
		subObj, subOK := scanTopObject(chosen, subBuf[:])
		return subObj, subOK, anyMatched
	}

	var effortBuf [32]byte
	effortRaw := wire.AppendJSONString(effortBuf[:0], effort)

	switch proto {
	case wire.Anthropic:
		if effort == "none" {
			hasThinking := false
			for i := range obj.Fields {
				if obj.Fields[i].KeyEqualFold(obj.Src, "thinking") {
					hasThinking = true
					break
				}
			}
			subObj, hasSub, anyOC := findFoldedObject("output_config")
			if !hasThinking && !anyOC {
				return body
			}
			var ops [2]wire.SpliceOp
			nOps := 0
			if hasThinking {
				ops[nOps] = wire.SpliceOp{Kind: wire.SpliceDeleteFolded, Key: "thinking"}
				nOps++
			}
			if hasSub {
				cleaned := subObj.Splice(wire.SpliceOp{Kind: wire.SpliceDeleteFolded, Key: "effort"})
				if len(cleaned) > 2 {
					ops[nOps] = wire.SpliceOp{Kind: wire.SpliceSetFolded, Key: "output_config", RawValue: cleaned}
				} else {
					ops[nOps] = wire.SpliceOp{Kind: wire.SpliceDeleteFolded, Key: "output_config"}
				}
				nOps++
			} else if anyOC {
				ops[nOps] = wire.SpliceOp{Kind: wire.SpliceDeleteFolded, Key: "output_config"}
				nOps++
			}
			return obj.Splice(ops[:nOps]...)
		}
		subObj, hasSub, _ := findFoldedObject("output_config")
		var ocRaw []byte
		if hasSub {
			ocRaw = subObj.Splice(wire.SpliceOp{Kind: wire.SpliceSetFolded, Key: "effort", RawValue: effortRaw})
		} else {
			var b [48]byte
			ocRaw = append(b[:0], `{"effort":`...)
			ocRaw = append(ocRaw, effortRaw...)
			ocRaw = append(ocRaw, '}')
		}
		return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetFolded, Key: "output_config", RawValue: ocRaw})
	case wire.Responses:
		if effort == "none" {
			hasReasoning := false
			for i := range obj.Fields {
				if obj.Fields[i].KeyEqualFold(obj.Src, "reasoning") {
					hasReasoning = true
					break
				}
			}
			if !hasReasoning {
				return body
			}
			return obj.Splice(wire.SpliceOp{Kind: wire.SpliceDeleteFolded, Key: "reasoning"})
		}
		subObj, hasSub, _ := findFoldedObject("reasoning")
		var rRaw []byte
		if hasSub {
			rRaw = subObj.Splice(wire.SpliceOp{Kind: wire.SpliceSetFolded, Key: "effort", RawValue: effortRaw})
		} else {
			var b [48]byte
			rRaw = append(b[:0], `{"effort":`...)
			rRaw = append(rRaw, effortRaw...)
			rRaw = append(rRaw, '}')
		}
		return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetFolded, Key: "reasoning", RawValue: rRaw})
	case wire.Gemini:
		return applyGeminiReasoningEffort(body, effort)
	default:
		return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetFolded, Key: "reasoning_effort", RawValue: effortRaw})
	}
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

func applyGeminiReasoningEffort(body []byte, effort string) []byte {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil || root == nil {
		return body
	}
	var gc map[string]any
	for k, v := range root {
		if strings.EqualFold(k, "generationConfig") || strings.EqualFold(k, "generation_config") {
			if m, ok := v.(map[string]any); ok {
				gc = m
			}
			delete(root, k)
		}
	}
	if gc == nil {
		gc = map[string]any{}
	}
	for k := range gc {
		if strings.EqualFold(k, "thinkingConfig") || strings.EqualFold(k, "thinking_config") {
			delete(gc, k)
		}
	}
	if effort == "none" {
		gc["thinkingConfig"] = map[string]any{"thinkingBudget": 0}
	} else {
		level := effort
		if level == "max" {
			level = "xhigh"
		}
		gc["thinkingConfig"] = map[string]any{
			"includeThoughts": true,
			"thinkingLevel":   level,
		}
	}
	root["generationConfig"] = gc
	if out := marshalNoEscape(root); len(out) > 0 {
		return out
	}
	return body
}
