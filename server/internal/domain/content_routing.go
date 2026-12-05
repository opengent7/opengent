package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// MaxContentRoutingRules caps the number of intent routing rules per route group.
	MaxContentRoutingRules = 32
	// MaxRuleKeywords caps keywords per rule.
	MaxRuleKeywords = 16
	// MaxRuleKeywordLen caps each keyword's byte length.
	MaxRuleKeywordLen = 64
	// MaxRuleNameLen caps each rule's display name length in runes.
	MaxRuleNameLen = 64
	// DefaultDecisionTimeoutMS is the default decision-model call timeout.
	DefaultDecisionTimeoutMS = 3000
	// MinDecisionTimeoutMS bounds the minimum decision-model call timeout in milliseconds.
	MinDecisionTimeoutMS = 500
	// MaxDecisionTimeoutMS bounds the maximum decision-model call timeout in milliseconds.
	MaxDecisionTimeoutMS = 10000
	// MaxDecisionHintLen caps each member hint string passed to the decision model.
	MaxDecisionHintLen = 128
)

var validRuleEfforts = []string{"", "none", "low", "medium", "high", "xhigh", "max"}

// ContentRoutingRule defines one purely in-memory rule for selecting a route member and
// optional reasoning effort based on request structure/content (D-122).
type ContentRoutingRule struct {
	Name              string   `json:"name"`
	HasTools          *bool    `json:"has_tools,omitempty"`
	HasImages         *bool    `json:"has_images,omitempty"`
	MinMessageChars   *int     `json:"min_message_chars,omitempty"`
	MaxMessageChars   *int     `json:"max_message_chars,omitempty"`
	Keywords          []string `json:"keywords,omitempty"`
	TargetMemberIndex int      `json:"target_member_index"`
	TargetMemberRef   string   `json:"target_member_ref,omitempty"`
	ReasoningEffort   string   `json:"reasoning_effort,omitempty"`
}

// DecisionModelConfig configures an optional per-turn decision model (D-122).
// Must reference a tenant-owned native connection authorized for the project (external backends excluded).
type DecisionModelConfig struct {
	ProviderID   string   `json:"provider_id"`
	BackendModel string   `json:"backend_model"`
	Protocol     string   `json:"protocol"`
	TimeoutMS    int      `json:"timeout_ms,omitempty"`
	Hints        []string `json:"hints,omitempty"`
}

// ContentRoutingPolicy holds optional rule-based intent routing and decision model settings
// on a route group (D-122). Active only when the tenant enables model_gateway_content_routing.
type ContentRoutingPolicy struct {
	Rules         []ContentRoutingRule `json:"rules,omitempty"`
	DecisionModel *DecisionModelConfig `json:"decision_model,omitempty"`
}

// Active reports whether the policy configures at least one rule or a decision model.
func (p *ContentRoutingPolicy) Active() bool {
	return p != nil && (len(p.Rules) > 0 || p.DecisionModel != nil)
}

// ParseContentRouting decodes a stored content_routing JSONB column; empty/null returns nil.
func ParseContentRouting(raw []byte) (*ContentRoutingPolicy, error) {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return nil, nil
	}
	var p ContentRoutingPolicy
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parse content routing: %w", err)
	}
	if !p.Active() {
		return nil, nil
	}
	return &p, nil
}

// ResolveAndValidateMemberRefs remaps client-supplied temporary/existing member IDs (via idMap)
// to their persisted member IDs, syncs each content routing rule's target_member_index, and rejects
// any dangling manual_member_ref, target_member_ref, or out-of-range target_member_index with a
// field validation error (D-124).
func ResolveAndValidateMemberRefs(
	members []RouteMember,
	manualRef string,
	cr *ContentRoutingPolicy,
	idMap map[string]string,
) (string, *ContentRoutingPolicy, error) {
	idToIdx := make(map[string]int, len(members))
	for i, m := range members {
		if m.ID != "" {
			idToIdx[m.ID] = i
		}
	}
	remap := func(ref string) string {
		if mapped, ok := idMap[ref]; ok {
			return mapped
		}
		return ref
	}

	resolvedManual := strings.TrimSpace(manualRef)
	if resolvedManual != "" {
		resolvedManual = remap(resolvedManual)
		if _, ok := idToIdx[resolvedManual]; !ok {
			return "", nil, gatewayErr("manual_member_ref", "must reference an existing member of this route group")
		}
	}

	if !cr.Active() {
		return resolvedManual, cr, nil
	}
	cloned := &ContentRoutingPolicy{
		DecisionModel: cr.DecisionModel,
	}
	if len(cr.Rules) > 0 {
		cloned.Rules = make([]ContentRoutingRule, len(cr.Rules))
		for i, r := range cr.Rules {
			prefix := fmt.Sprintf("content_routing.rules[%d]", i)
			if r.TargetMemberRef != "" {
				mapped := remap(r.TargetMemberRef)
				idx, ok := idToIdx[mapped]
				if !ok {
					return "", nil, gatewayErr(prefix+".target_member_ref", "must reference an existing member of this route group")
				}
				r.TargetMemberRef = mapped
				r.TargetMemberIndex = idx
			} else if r.TargetMemberIndex < 0 || r.TargetMemberIndex >= len(members) {
				return "", nil, gatewayErr(prefix+".target_member_index", fmt.Sprintf("must be less than member count (%d)", len(members)))
			}
			cloned.Rules[i] = r
		}
	}
	return resolvedManual, cloned, nil
}

// MarshalContentRouting encodes a ContentRoutingPolicy to JSONB, returning `{}` when empty.
func MarshalContentRouting(p *ContentRoutingPolicy) []byte {
	if !p.Active() {
		return []byte("{}")
	}
	raw, _ := json.Marshal(p)
	return raw
}

// NormalizeContentRouting validates and normalizes a ContentRoutingPolicy.
// memberCount, when >= 0, enforces that every rule's target_member_index is in [0, memberCount).
func NormalizeContentRouting(in *ContentRoutingPolicy, memberCount int) (*ContentRoutingPolicy, error) {
	if !in.Active() {
		return nil, nil
	}
	out := &ContentRoutingPolicy{}
	if len(in.Rules) > MaxContentRoutingRules {
		return nil, gatewayErr("content_routing.rules", fmt.Sprintf("must have at most %d rules", MaxContentRoutingRules))
	}
	for i, r := range in.Rules {
		prefix := fmt.Sprintf("content_routing.rules[%d]", i)
		name := strings.TrimSpace(r.Name)
		if name == "" || utf8.RuneCountInString(name) > MaxRuleNameLen {
			return nil, gatewayErr(prefix+".name", fmt.Sprintf("must be 1 to %d characters", MaxRuleNameLen))
		}
		if r.TargetMemberIndex < 0 {
			return nil, gatewayErr(prefix+".target_member_index", "must be non-negative")
		}
		targetRef, err := normalizeRef(r.TargetMemberRef, 64)
		if err != nil {
			return nil, gatewayErr(prefix+".target_member_ref", err.Error())
		}
		if targetRef == "" && memberCount >= 0 && r.TargetMemberIndex >= memberCount {
			return nil, gatewayErr(prefix+".target_member_index", fmt.Sprintf("must be less than member count (%d)", memberCount))
		}
		if r.MinMessageChars != nil && *r.MinMessageChars < 0 {
			return nil, gatewayErr(prefix+".min_message_chars", "must be non-negative")
		}
		if r.MaxMessageChars != nil && *r.MaxMessageChars < 0 {
			return nil, gatewayErr(prefix+".max_message_chars", "must be non-negative")
		}
		if r.MinMessageChars != nil && r.MaxMessageChars != nil && *r.MinMessageChars > *r.MaxMessageChars {
			return nil, gatewayErr(prefix+".max_message_chars", "must be greater than or equal to min_message_chars")
		}
		if len(r.Keywords) > MaxRuleKeywords {
			return nil, gatewayErr(prefix+".keywords", fmt.Sprintf("must have at most %d keywords", MaxRuleKeywords))
		}
		var kws []string
		for j, kw := range r.Keywords {
			k := strings.TrimSpace(kw)
			if k == "" || len(k) > MaxRuleKeywordLen {
				return nil, gatewayErr(fmt.Sprintf("%s.keywords[%d]", prefix, j), fmt.Sprintf("must be 1 to %d bytes", MaxRuleKeywordLen))
			}
			kws = append(kws, k)
		}
		effort := strings.ToLower(strings.TrimSpace(r.ReasoningEffort))
		if !slices.Contains(validRuleEfforts, effort) {
			return nil, gatewayErr(prefix+".reasoning_effort", "must be none, low, medium, high, xhigh or max")
		}
		// Require at least one matching condition so a rule isn't accidentally an unconditional override.
		if r.HasTools == nil && r.HasImages == nil && r.MinMessageChars == nil && r.MaxMessageChars == nil && len(kws) == 0 {
			return nil, gatewayErr(prefix, "must specify at least one condition")
		}
		out.Rules = append(out.Rules, ContentRoutingRule{
			Name: name, HasTools: r.HasTools, HasImages: r.HasImages,
			MinMessageChars: r.MinMessageChars, MaxMessageChars: r.MaxMessageChars,
			Keywords: kws, TargetMemberIndex: r.TargetMemberIndex, TargetMemberRef: targetRef, ReasoningEffort: effort,
		})
	}
	if d := in.DecisionModel; d != nil {
		pid := strings.TrimSpace(d.ProviderID)
		if pid == "" {
			return nil, gatewayErr("content_routing.decision_model.provider_id", "is required")
		}
		bm := strings.TrimSpace(d.BackendModel)
		if bm == "" || len(bm) > 256 {
			return nil, gatewayErr("content_routing.decision_model.backend_model", "must be 1 to 256 characters")
		}
		proto := strings.TrimSpace(d.Protocol)
		if _, err := NormalizeGatewayProtocols([]string{proto}); err != nil {
			return nil, gatewayErr("content_routing.decision_model.protocol", "must be anthropic, chat or responses")
		}
		timeout := d.TimeoutMS
		if timeout == 0 {
			timeout = DefaultDecisionTimeoutMS
		}
		if timeout < MinDecisionTimeoutMS || timeout > MaxDecisionTimeoutMS {
			return nil, gatewayErr("content_routing.decision_model.timeout_ms", fmt.Sprintf("must be between %d and %d", MinDecisionTimeoutMS, MaxDecisionTimeoutMS))
		}
		if len(d.Hints) > MaxRouteMembers {
			return nil, gatewayErr("content_routing.decision_model.hints", fmt.Sprintf("must have at most %d hints", MaxRouteMembers))
		}
		hints := make([]string, len(d.Hints))
		for i, h := range d.Hints {
			h = strings.TrimSpace(h)
			if utf8.RuneCountInString(h) > MaxDecisionHintLen {
				return nil, gatewayErr(fmt.Sprintf("content_routing.decision_model.hints[%d]", i), fmt.Sprintf("must be at most %d characters", MaxDecisionHintLen))
			}
			hints[i] = h
		}
		out.DecisionModel = &DecisionModelConfig{
			ProviderID: pid, BackendModel: bm, Protocol: proto, TimeoutMS: timeout, Hints: hints,
		}
	}
	return out, nil
}
