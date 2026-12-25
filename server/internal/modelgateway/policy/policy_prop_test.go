package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func genPolicyInput(g *proptest.Gen) Input {
	callerKinds := []string{domain.LLMCallerInstance, domain.LLMCallerVirtualKey}
	projects := []string{"prj_alpha", "prj_beta", "prj_gamma"}
	groups := []string{"mrg_1", "mrg_2", "mrg_3"}
	models := []string{"claude-sonnet-4-5", "claude-opus-4-1", "gpt-5", "gpt-4o-mini", "deepseek-r1"}
	protocols := []string{domain.GatewayProtocolAnthropic, domain.GatewayProtocolChat, domain.GatewayProtocolResponses}

	hour := g.Int(0, 23)
	minute := g.Int(0, 59)
	return Input{
		CallerKind:       proptest.OneOf(g, callerKinds...),
		ProjectID:        proptest.OneOf(g, projects...),
		RouteGroupID:     proptest.OneOf(g, groups...),
		ModelSlug:        proptest.OneOf(g, models...),
		Protocol:         proptest.OneOf(g, protocols...),
		Stream:           g.Bool(),
		RequestBytes:     int64(g.Int(0, 100_000)),
		NowUTC:           time.Date(2026, 12, 7, hour, minute, 0, 0, time.UTC),
		ContentAvailable: g.Bool(),
		HasTools:         g.Bool(),
		HasImages:        g.Bool(),
		MessageChars:     g.Int(0, 20_000),
		AllowRegex:       g.Bool(),
		PromptText:       proptest.OneOf(g, "", "hello world", "contains secret-token here"),
	}
}

func genRandomPolicy(g *proptest.Gen, idx int, forceMode string) domain.ModelGatewayPolicy {
	callerKinds := []string{domain.LLMCallerInstance, domain.LLMCallerVirtualKey}
	projects := []string{"prj_alpha", "prj_beta", "prj_gamma"}
	groups := []string{"mrg_1", "mrg_2", "mrg_3"}
	modelPats := []string{"claude-*", "claude-sonnet-4-5", "gpt-*", "gpt-5", "deepseek-*"}
	protocols := []string{domain.GatewayProtocolAnthropic, domain.GatewayProtocolChat, domain.GatewayProtocolResponses}
	efforts := []string{"", "none", "low", "medium", "high", "xhigh", "max"}
	provLists := [][]string{nil, {"mgw_1"}, {"mgw_2", "mgw_3"}, {"mgw_4"}}

	var cond domain.ModelGatewayPolicyConditions
	if g.Int(0, 3) == 0 {
		cond.CallerKinds = []string{proptest.OneOf(g, callerKinds...)}
	}
	if g.Int(0, 3) == 0 {
		n := g.Int(1, 2)
		cond.ProjectIDs = proptest.Shuffle(g, projects)[:n]
	}
	if g.Int(0, 3) == 0 {
		n := g.Int(1, 2)
		cond.RouteGroupIDs = proptest.Shuffle(g, groups)[:n]
	}
	if g.Int(0, 3) == 0 {
		n := g.Int(1, 2)
		cond.ModelSlugs = proptest.Shuffle(g, modelPats)[:n]
	}
	if g.Int(0, 3) == 0 {
		n := g.Int(1, 2)
		cond.Protocols = proptest.Shuffle(g, protocols)[:n]
	}
	if g.Int(0, 4) == 0 {
		cond.Stream = boolPtr(g.Bool())
	}
	if g.Int(0, 4) == 0 {
		cond.RequestBytesGT = int64Ptr(int64(g.Int(0, 80_000)))
	}
	if g.Int(0, 4) == 0 {
		start := g.Int(0, 23)
		end := (start + g.Int(1, 23)) % 24
		cond.TimeWindowUTC = &domain.PolicyTimeWindowUTC{StartHour: start, EndHour: end}
	}
	if g.Int(0, 3) == 0 {
		cond.HasTools = boolPtr(g.Bool())
	}
	if g.Int(0, 3) == 0 {
		cond.HasImages = boolPtr(g.Bool())
	}
	if g.Int(0, 4) == 0 {
		minC := g.Int(0, 10_000)
		cond.MinMessageChars = intPtr(minC)
		if g.Bool() {
			cond.MaxMessageChars = intPtr(minC + g.Int(0, 10_000))
		}
	} else if g.Int(0, 4) == 0 {
		cond.MaxMessageChars = intPtr(g.Int(100, 15_000))
	}
	if g.Int(0, 4) == 0 {
		cond.PromptRegexes = []string{proptest.OneOf(g, "secret-token", "never-match-xyz")}
	}

	var acts domain.ModelGatewayPolicyActions
	if g.Int(0, 5) == 0 {
		acts.Deny = true
	} else {
		if g.Bool() {
			acts.CapMaxTokens = intPtr(g.Int(64, 16384))
		}
		acts.SetReasoningEffort = proptest.OneOf(g, efforts...)
		acts.PreferProviderIDs = proptest.OneOf(g, provLists...)
		acts.RequirePIIRedaction = g.Int(0, 2) == 0
		if len(acts.ActionNames()) == 0 {
			acts.RequirePIIRedaction = true
		}
	}

	mode := forceMode
	if mode == "" {
		if g.Int(0, 2) == 0 {
			mode = domain.PolicyModeAuditOnly
		} else {
			mode = domain.PolicyModeEnforce
		}
	}

	return domain.ModelGatewayPolicy{
		ID:         fmt.Sprintf("mgpol_%02d_%s", idx, g.AlphaNum(3, 5)),
		Name:       fmt.Sprintf("pol-%02d", idx),
		Enabled:    g.Int(0, 4) != 0,
		Priority:   g.Int(0, 8),
		Mode:       mode,
		Conditions: cond,
		Actions:    acts,
	}
}

func TestPropPolicyEvaluateAlgebra(t *testing.T) {
	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		in := genPolicyInput(g)
		n := g.Int(0, 20)
		policies := make([]domain.ModelGatewayPolicy, n)
		for i := range n {
			policies[i] = genRandomPolicy(g, i, "")
		}

		res := Evaluate(policies, in)

		for range 3 {
			shuffled := proptest.Shuffle(g, policies)
			got := Evaluate(shuffled, in)
			if !reflect.DeepEqual(got, res) {
				t.Fatalf("permutation invariance violated:\n  base:     %+v\n  shuffled: %+v", res, got)
			}
		}

		var enforceOnly []domain.ModelGatewayPolicy
		for _, p := range policies {
			if p.Mode != domain.PolicyModeAuditOnly {
				enforceOnly = append(enforceOnly, p)
			}
		}
		resNoAudit := Evaluate(enforceOnly, in)
		assertSameEnforcement(t, "removing audit_only", res, resNoAudit)

		withExtraAudit := slices.Clone(policies)
		extraAuditCount := g.Int(1, 5)
		for i := range extraAuditCount {
			ap := genRandomPolicy(g, n+i, domain.PolicyModeAuditOnly)
			ap.Enabled = true
			withExtraAudit = append(withExtraAudit, ap)
		}
		resExtraAudit := Evaluate(proptest.Shuffle(g, withExtraAudit), in)
		assertSameEnforcement(t, "adding extra audit_only", res, resExtraAudit)

		var enabledOnly []domain.ModelGatewayPolicy
		for _, p := range policies {
			if p.Enabled {
				enabledOnly = append(enabledOnly, p)
			}
		}
		if gotEnabled := Evaluate(enabledOnly, in); !reflect.DeepEqual(gotEnabled, res) {
			t.Fatalf("disabled policies affected result:\n  all:     %+v\n  enabled: %+v", res, gotEnabled)
		}

		if res.Denied {
			if res.CapMaxTokens != nil || res.SetReasoningEffort != "" || res.PreferProviderIDs != nil || res.RequirePIIRedaction {
				t.Fatalf("Denied=true must clear all non-deny actions, got %+v", res)
			}
			if len(res.Enforced) != 1 || res.Enforced[0].PolicyID != res.DeniedByPolicyID || !res.Enforced[0].Actions.Deny {
				t.Fatalf("Denied=true must leave Enforced containing only denying rule (%q), got %+v",
					res.DeniedByPolicyID, res.Enforced)
			}
		} else {
			if res.DeniedByPolicyID != "" || res.DeniedByPolicyName != "" {
				t.Fatalf("Denied=false must have empty DeniedBy fields, got %+v", res)
			}
			capWinners := 0
			for _, ep := range res.Enforced {
				if ep.Mode != domain.PolicyModeEnforce {
					t.Fatalf("non-enforce policy appeared in Enforced: %+v", ep)
				}
				if ep.Actions.Deny {
					t.Fatalf("deny action appeared in Enforced while Denied=false: %+v", ep)
				}
				if len(ep.Actions.ActionNames()) == 0 {
					t.Fatalf("empty-action policy appeared in Enforced: %+v", ep)
				}
				if ep.Actions.CapMaxTokens != nil {
					capWinners++
					if res.CapMaxTokens == nil || *ep.Actions.CapMaxTokens != *res.CapMaxTokens {
						t.Fatalf("Enforced CapMaxTokens mismatch: %+v vs %+v", ep, res)
					}
				}
			}
			wantCapWinners := 0
			if res.CapMaxTokens != nil {
				wantCapWinners = 1
			}
			if capWinners != wantCapWinners {
				t.Fatalf("expected %d CapMaxTokens winners in Enforced, got %d", wantCapWinners, capWinners)
			}
		}

		gotAnyStruct := AnyNeedsStructuredContentFor(policies, in.CallerKind, in.ProjectID, in.RouteGroupID, in.ModelSlug, in.Protocol)
		gotEnfStruct := AnyEnforcedNeedsStructuredContentFor(policies, in.CallerKind, in.ProjectID, in.RouteGroupID, in.ModelSlug, in.Protocol)
		gotAnyRegex := AnyNeedsRegexFor(policies, in.CallerKind, in.ProjectID, in.RouteGroupID, in.ModelSlug, in.Protocol)
		gotEnfRegex := AnyEnforcedNeedsRegexFor(policies, in.CallerKind, in.ProjectID, in.RouteGroupID, in.ModelSlug, in.Protocol)

		if gotEnfStruct && !gotAnyStruct {
			t.Fatal("AnyEnforcedNeedsStructuredContentFor=true implies AnyNeedsStructuredContentFor=true")
		}
		if gotEnfRegex && !gotAnyRegex {
			t.Fatal("AnyEnforcedNeedsRegexFor=true implies AnyNeedsRegexFor=true")
		}

		if !gotAnyStruct {
			inAlt := in
			inAlt.ContentAvailable = !in.ContentAvailable
			inAlt.HasTools = !in.HasTools
			inAlt.HasImages = !in.HasImages
			inAlt.MessageChars += 1234
			resAlt := Evaluate(policies, inAlt)
			if !reflect.DeepEqual(resAlt.Matched, res.Matched) {
				t.Fatalf("AnyNeedsStructuredContentFor=false yet structured fields changed Matched:\n  base: %+v\n  alt:  %+v", res.Matched, resAlt.Matched)
			}
			assertSameEnforcement(t, "AnyNeedsStructuredContentFor=false structured toggle", res, resAlt)
		} else if !gotEnfStruct {
			inAlt := in
			inAlt.ContentAvailable = !in.ContentAvailable
			inAlt.HasTools = !in.HasTools
			inAlt.HasImages = !in.HasImages
			inAlt.MessageChars += 1234
			assertSameEnforcement(t, "AnyEnforcedNeedsStructuredContentFor=false structured toggle", res, Evaluate(policies, inAlt))
		}

		if !gotAnyRegex {
			inAlt := in
			inAlt.AllowRegex = !in.AllowRegex
			inAlt.PromptText = "contains secret-token here"
			resAlt := Evaluate(policies, inAlt)
			if !reflect.DeepEqual(resAlt.Matched, res.Matched) {
				t.Fatalf("AnyNeedsRegexFor=false yet regex fields changed Matched:\n  base: %+v\n  alt:  %+v", res.Matched, resAlt.Matched)
			}
			assertSameEnforcement(t, "AnyNeedsRegexFor=false regex toggle", res, resAlt)
		} else if !gotEnfRegex {
			inAlt := in
			inAlt.AllowRegex = !in.AllowRegex
			inAlt.PromptText = "contains secret-token here"
			assertSameEnforcement(t, "AnyEnforcedNeedsRegexFor=false regex toggle", res, Evaluate(policies, inAlt))
		}

		inAll := in
		inAll.ContentAvailable = true
		inAll.AllowRegex = true
		matchedSet := make(map[string]struct{}, len(res.Matched))
		for _, mp := range Evaluate(policies, inAll).Matched {
			matchedSet[mp.PolicyID] = struct{}{}
		}
		for _, p := range policies {
			if _, ok := matchedSet[p.ID]; !ok {
				continue
			}
			if p.Conditions.RequiresStructuredContentInspection() {
				if !gotAnyStruct {
					t.Fatalf("matched structured policy %q yet AnyNeedsStructuredContentFor=false", p.ID)
				}
				if p.Mode == domain.PolicyModeEnforce && !gotEnfStruct {
					t.Fatalf("matched enforced structured policy %q yet AnyEnforcedNeedsStructuredContentFor=false", p.ID)
				}
			}
			if p.Conditions.RequiresPromptRegexInspection() {
				if !gotAnyRegex {
					t.Fatalf("matched regex policy %q yet AnyNeedsRegexFor=false", p.ID)
				}
				if p.Mode == domain.PolicyModeEnforce && !gotEnfRegex {
					t.Fatalf("matched enforced regex policy %q yet AnyEnforcedNeedsRegexFor=false", p.ID)
				}
			}
		}
	})
}

func assertSameEnforcement(t *testing.T, label string, a, b Result) {
	t.Helper()
	if a.Denied != b.Denied ||
		a.DeniedByPolicyID != b.DeniedByPolicyID ||
		a.DeniedByPolicyName != b.DeniedByPolicyName ||
		!reflect.DeepEqual(a.CapMaxTokens, b.CapMaxTokens) ||
		a.SetReasoningEffort != b.SetReasoningEffort ||
		!slices.Equal(a.PreferProviderIDs, b.PreferProviderIDs) ||
		a.RequirePIIRedaction != b.RequirePIIRedaction ||
		!reflect.DeepEqual(a.Enforced, b.Enforced) {
		t.Fatalf("%s altered enforcement outcome:\n  a: %+v\n  b: %+v", label, a, b)
	}
}

type tokenCase struct {
	raw           string
	withinCap     bool
	effectiveHint int
}

func genAdversarialTokenValue(g *proptest.Gen, capTokens int) tokenCase {
	switch g.Int(0, 12) {
	case 0:
		return tokenCase{raw: "0"}
	case 1:
		return tokenCase{raw: "-0"}
	case 2:
		return tokenCase{raw: strconv.Itoa(-g.Int(1, 10000))}
	case 3:
		return tokenCase{raw: "null"}
	case 4:
		return tokenCase{raw: proptest.OneOf(g,
			"1e999999",
			"1e18446744073709551616",
			"1e9223372036854775808",
			"9.9e+99999999999999999999999999",
			strconv.Itoa(capTokens+1)+".000000000000000000000001",
			strconv.Itoa(capTokens)+"."+strings.Repeat("0", 30)+"1",
		)}
	case 5:
		return tokenCase{raw: proptest.OneOf(g,
			"1e-999999",
			"1e-18446744073709551616",
			"0.5",
			"0.0000000000000000001e19",
		), withinCap: true, effectiveHint: 1}
	case 6:
		v := g.Int(1, capTokens)
		raw := strconv.Itoa(v)
		if g.Bool() {
			raw += ".0"
		}
		return tokenCase{raw: raw, withinCap: true, effectiveHint: v}
	case 7:
		return tokenCase{raw: strconv.Itoa(capTokens) + "." + strings.Repeat("0", g.Int(1, 25)), withinCap: true, effectiveHint: capTokens}
	case 8:
		return tokenCase{raw: strconv.Itoa(capTokens + g.Int(1, 50000))}
	case 9:
		return tokenCase{raw: strconv.Itoa(capTokens*10) + "e-1", withinCap: true, effectiveHint: capTokens}
	case 10:
		return tokenCase{raw: strconv.Itoa(capTokens*10+1) + "e-1"}
	case 11:
		return tokenCase{raw: strconv.Itoa(capTokens+100) + "." + strings.Repeat("0", g.Int(200, 2000))}
	default:
		return tokenCase{raw: `"not_a_number"`}
	}
}

func foldTokenKey(g *proptest.Gen, key string) string {
	switch g.Int(0, 2) {
	case 0:
		return `"` + strings.ToUpper(key) + `"`
	case 1:
		if idx := strings.IndexByte(key, 'k'); idx >= 0 {
			if g.Bool() {
				return `"` + key[:idx] + `\u212a` + key[idx+1:] + `"`
			}
			return `"` + key[:idx] + "\u212a" + key[idx+1:] + `"`
		}
		return `"` + strings.ToUpper(key) + `"`
	default:
		if idx := strings.LastIndexByte(key, 's'); idx >= 0 {
			if g.Bool() {
				return `"` + key[:idx] + `\u017f` + key[idx+1:] + `"`
			}
			return `"` + key[:idx] + "\u017f" + key[idx+1:] + `"`
		}
		return `"` + strings.ToUpper(key) + `"`
	}
}

func TestPropCapMaxTokensSaturationAndThinkingBudget(t *testing.T) {
	protocols := wire.Protocols()
	htmlPayload := `<script>a < b && c > d & "q"</script>`

	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		proto := proptest.OneOf(g, protocols...)
		capTokens := proptest.OneOf(g, 64, 512, 1024, 1025, 2048, 4096, 8192, 16384)

		var fields []string
		fields = append(fields, `"model":"m-test"`)
		switch proto {
		case wire.Responses:
			fields = append(fields, `"input":`+string(wire.AppendJSONString(nil, htmlPayload)))
		case wire.Gemini:
			fields = append(fields, `"contents":[{"role":"user","parts":[{"text":`+string(wire.AppendJSONString(nil, htmlPayload))+`}]}]`)
		default:
			fields = append(fields, `"messages":[{"role":"user","content":`+string(wire.AppendJSONString(nil, htmlPayload))+`}]`)
		}

		var origExactWithin int
		var anthropicThinkingRewritten bool

		switch proto {
		case wire.Responses:
			mode := g.Int(0, 3)
			switch mode {
			case 0:
			case 1:
				tc := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, `"max_output_tokens":`+tc.raw)
			case 2:
				tc := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, foldTokenKey(g, "max_output_tokens")+`:`+tc.raw)
			case 3:
				tc1 := genAdversarialTokenValue(g, capTokens)
				tc2 := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, `"max_output_tokens":`+tc1.raw)
				if g.Bool() {
					fields = append(fields, `"max_output_tokens":`+tc2.raw)
				} else {
					fields = append(fields, foldTokenKey(g, "max_output_tokens")+`:`+tc2.raw)
				}
			}

		case wire.Anthropic:
			mode := g.Int(0, 3)
			switch mode {
			case 0:
			case 1:
				tc := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, `"max_tokens":`+tc.raw)
				if tc.withinCap {
					origExactWithin = tc.effectiveHint
				}
			case 2:
				tc := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, foldTokenKey(g, "max_tokens")+`:`+tc.raw)
				if tc.withinCap {
					origExactWithin = tc.effectiveHint
				}
			case 3:
				tc1 := genAdversarialTokenValue(g, capTokens)
				tc2 := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, `"max_tokens":`+tc1.raw)
				if g.Bool() {
					fields = append(fields, `"max_tokens":`+tc2.raw)
				} else {
					fields = append(fields, foldTokenKey(g, "max_tokens")+`:`+tc2.raw)
				}
			}

			hasThinking := g.Bool()
			if hasThinking {
				var budgetRaw string
				if origExactWithin > 0 {
					if origExactWithin > anthropicMinThinkingBudget {
						budgetRaw = strconv.Itoa(g.Int(anthropicMinThinkingBudget, origExactWithin-1))
					} else {
						hasThinking = false
					}
				} else {
					budgetRaw = proptest.OneOf(g,
						strconv.Itoa(anthropicMinThinkingBudget),
						strconv.Itoa(capTokens),
						strconv.Itoa(capTokens+2048),
						"1e999999",
						strconv.Itoa(g.Int(anthropicMinThinkingBudget, 32768)),
					)
				}
				if hasThinking {
					tKey := `"thinking"`
					if g.Int(0, 3) == 0 {
						tKey = `"THINKING"`
					}
					bKey := `"budget_tokens"`
					if g.Int(0, 3) == 0 {
						bKey = foldTokenKey(g, "budget_tokens")
					}
					if capTokens > anthropicMinThinkingBudget && classifyTokenField([]byte(budgetRaw), capTokens-1) == fieldExceedsCap {
						anthropicThinkingRewritten = true
					}
					fields = append(fields, tKey+`:{"type":"enabled",`+bKey+`:`+budgetRaw+`}`)
					if g.Int(0, 3) == 0 {
						dupKey := `"THINKING"`
						if tKey == `"THINKING"` {
							dupKey = `"thinking"`
						}
						dupBudget := strconv.Itoa(anthropicMinThinkingBudget)
						if origExactWithin > anthropicMinThinkingBudget {
							dupBudget = strconv.Itoa(g.Int(anthropicMinThinkingBudget, origExactWithin-1))
						}
						fields = append(fields, dupKey+`:{"type":"enabled","budget_tokens":`+dupBudget+`}`)
					}
				}
			}

		case wire.Chat:
			compMode := g.Int(0, 3)
			legMode := g.Int(0, 3)
			switch compMode {
			case 1:
				tc := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, `"max_completion_tokens":`+tc.raw)
			case 2:
				tc := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, foldTokenKey(g, "max_completion_tokens")+`:`+tc.raw)
			case 3:
				tc1 := genAdversarialTokenValue(g, capTokens)
				tc2 := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, `"max_completion_tokens":`+tc1.raw, foldTokenKey(g, "max_completion_tokens")+`:`+tc2.raw)
			}
			switch legMode {
			case 1:
				tc := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, `"max_tokens":`+tc.raw)
			case 2:
				tc := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, foldTokenKey(g, "max_tokens")+`:`+tc.raw)
			case 3:
				tc1 := genAdversarialTokenValue(g, capTokens)
				tc2 := genAdversarialTokenValue(g, capTokens)
				fields = append(fields, `"max_tokens":`+tc1.raw, `"max_tokens":`+tc2.raw)
			}

		case wire.Gemini:
			genGCObj := func() string {
				if g.Int(0, 4) == 0 {
					return proptest.OneOf(g, "null", `"bad"`, "[]", "123")
				}
				var gcFields []string
				if g.Bool() {
					gcFields = append(gcFields, `"temperature":0.5`)
				}
				switch g.Int(0, 3) {
				case 0:
				case 1:
					tc := genAdversarialTokenValue(g, capTokens)
					k := proptest.OneOf(g, `"maxOutputTokens"`, `"max_output_tokens"`, foldTokenKey(g, "maxOutputTokens"))
					gcFields = append(gcFields, k+`:`+tc.raw)
				case 2:
					tc1 := genAdversarialTokenValue(g, capTokens)
					tc2 := genAdversarialTokenValue(g, capTokens)
					gcFields = append(gcFields,
						`"maxOutputTokens":`+tc1.raw,
						`"max_output_tokens":`+tc2.raw,
					)
				case 3:
					tc1 := genAdversarialTokenValue(g, capTokens)
					tc2 := genAdversarialTokenValue(g, capTokens)
					gcFields = append(gcFields,
						`"maxOutputTokens":`+tc1.raw,
						foldTokenKey(g, "max_output_tokens")+`:`+tc2.raw,
					)
				}
				return "{" + strings.Join(proptest.Shuffle(g, gcFields), ",") + "}"
			}
			switch g.Int(0, 3) {
			case 0:
			case 1:
				k := proptest.OneOf(g, `"generationConfig"`, `"generation_config"`, foldTokenKey(g, "generationConfig"))
				fields = append(fields, k+`:`+genGCObj())
			case 2:
				fields = append(fields,
					`"generationConfig":`+genGCObj(),
					`"generation_config":`+genGCObj(),
				)
			case 3:
				fields = append(fields,
					`"generationConfig":`+genGCObj(),
					foldTokenKey(g, "generation_config")+`:`+genGCObj(),
				)
			}
		}

		body := []byte("{" + strings.Join(proptest.Shuffle(g, fields), ",") + "}")
		if !json.Valid(body) {
			t.Fatalf("generated invalid JSON fixture: %s", body)
		}

		out, changed := CapMaxTokens(proto, body, capTokens)
		if !json.Valid(out) {
			t.Fatalf("CapMaxTokens(%s, cap=%d) produced invalid JSON:\n  in:  %s\n  out: %s", proto, capTokens, body, out)
		}

		if bytes.Contains(out, []byte(`\u003c`)) || bytes.Contains(out, []byte(`\u003e`)) || bytes.Contains(out, []byte(`\u0026`)) {
			t.Fatalf("CapMaxTokens HTML-escaped output: %s", out)
		}
		if !bytes.Contains(out, []byte(`<script>a < b && c > d`)) {
			t.Fatalf("CapMaxTokens altered HTML prompt content: %s", out)
		}

		if out2, changed2 := CapMaxTokens(proto, out, capTokens); changed2 || !bytes.Equal(out2, out) {
			t.Fatalf("CapMaxTokens not idempotent on %s (cap=%d):\n  first:  %s\n  second: %s", proto, capTokens, out, out2)
		}

		outObj, ok := wire.ParseTopLevelObject(out)
		if !ok {
			t.Fatalf("ParseTopLevelObject failed on CapMaxTokens output: %s", out)
		}

		assertBoundedTokenField := func(name string) (raw []byte, found bool) {
			t.Helper()
			count := 0
			for _, f := range outObj.Fields {
				if f.KeyEqualFold(out, name) {
					count++
					if !f.KeyEquals(out, name) {
						t.Fatalf("folded alias for %q leaked into output: %s", name, out)
					}
					raw = f.ValRaw(out)
					found = true
				}
			}
			if count > 1 {
				t.Fatalf("duplicate %q keys remained in output: %s", name, out)
			}
			return raw, found
		}

		switch proto {
		case wire.Responses:
			raw, found := assertBoundedTokenField("max_output_tokens")
			if !found {
				t.Fatalf("Responses output missing max_output_tokens: %s", out)
			}
			if st := classifyTokenField(raw, capTokens); st != fieldWithinCap {
				t.Fatalf("Responses max_output_tokens=%s not within cap %d (state=%v)\nout=%s", raw, capTokens, st, out)
			}

		case wire.Chat:
			compRaw, compFound := assertBoundedTokenField("max_completion_tokens")
			legRaw, legFound := assertBoundedTokenField("max_tokens")
			compNull := !compFound || bytes.Equal(bytes.TrimSpace(compRaw), []byte("null"))
			legNull := !legFound || bytes.Equal(bytes.TrimSpace(legRaw), []byte("null"))
			if compNull && legNull {
				t.Fatalf("Chat output has neither max_completion_tokens nor max_tokens set: %s", out)
			}
			if !compNull {
				if st := classifyTokenField(compRaw, capTokens); st != fieldWithinCap {
					t.Fatalf("Chat max_completion_tokens=%s not within cap %d (state=%v)\nout=%s", compRaw, capTokens, st, out)
				}
			}
			if !legNull {
				if st := classifyTokenField(legRaw, capTokens); st != fieldWithinCap {
					t.Fatalf("Chat max_tokens=%s not within cap %d (state=%v)\nout=%s", legRaw, capTokens, st, out)
				}
			}

		case wire.Anthropic:
			maxRaw, found := assertBoundedTokenField("max_tokens")
			if !found {
				t.Fatalf("Anthropic output missing max_tokens: %s", out)
			}
			if st := classifyTokenField(maxRaw, capTokens); st != fieldWithinCap {
				t.Fatalf("Anthropic max_tokens=%s not within cap %d (state=%v)\nout=%s", maxRaw, capTokens, st, out)
			}

			thinkingCount := 0
			for _, f := range outObj.Fields {
				if !f.KeyEqualFold(out, "thinking") {
					continue
				}
				thinkingCount++
				if changed && capTokens <= anthropicMinThinkingBudget {
					t.Fatalf("Anthropic thinking must be removed when cap=%d <= %d:\n  in:  %s\n  out: %s",
						capTokens, anthropicMinThinkingBudget, body, out)
				}
				tObj, ok := wire.ParseTopLevelObject(f.ValRaw(out))
				if !ok {
					t.Fatalf("invalid thinking object in output: %s", out)
				}
				effMax := capTokens
				if origExactWithin > 0 && origExactWithin < effMax {
					effMax = origExactWithin
				}
				for _, tf := range tObj.Fields {
					if tf.KeyEqualFold(tObj.Src, "budget_tokens") {
						bRaw := tf.ValRaw(tObj.Src)
						if st := classifyTokenField(bRaw, effMax-1); st != fieldWithinCap {
							t.Fatalf("Anthropic thinking budget_tokens=%s >= effective max_tokens=%d (cap=%d, state=%v)\nin:  %s\nout: %s",
								bRaw, effMax, capTokens, st, body, out)
						}
					}
				}
			}
			if changed && anthropicThinkingRewritten && thinkingCount > 1 {
				t.Fatalf("duplicate thinking objects remained in output after rewrite: %s", out)
			}

		case wire.Gemini:
			gcCount := 0
			var gcRaw []byte
			for _, f := range outObj.Fields {
				if f.KeyEqualFold(out, "generationconfig") || f.KeyEqualFold(out, "generation_config") {
					gcCount++
					if !f.KeyEquals(out, "generationConfig") {
						t.Fatalf("Gemini non-canonical generationConfig key leaked into output: %s", out)
					}
					gcRaw = f.ValRaw(out)
				}
			}
			if gcCount != 1 {
				t.Fatalf("Gemini expected exactly 1 generationConfig key, got %d: %s", gcCount, out)
			}
			gcObj, ok := wire.ParseTopLevelObject(gcRaw)
			if !ok {
				t.Fatalf("Gemini generationConfig is not a valid object: %s", out)
			}
			tokCount := 0
			var tokRaw []byte
			for _, tf := range gcObj.Fields {
				if tf.KeyEqualFold(gcObj.Src, "maxoutputtokens") || tf.KeyEqualFold(gcObj.Src, "max_output_tokens") {
					tokCount++
					if !tf.KeyEquals(gcObj.Src, "maxOutputTokens") {
						t.Fatalf("Gemini non-canonical maxOutputTokens key leaked into output: %s", out)
					}
					tokRaw = tf.ValRaw(gcObj.Src)
				}
			}
			if tokCount != 1 {
				t.Fatalf("Gemini expected exactly 1 maxOutputTokens key, got %d: %s", tokCount, out)
			}
			if st := classifyTokenField(tokRaw, capTokens); st != fieldWithinCap {
				t.Fatalf("Gemini maxOutputTokens=%s not within cap %d (state=%v)\nout=%s", tokRaw, capTokens, st, out)
			}
		}
	})

	hugeBody := []byte(`{"model":"claude-5","max_tokens":10000.` + strings.Repeat("0", 500_000) + `,"messages":[{"role":"user","content":"<&>"}]}`)
	start := time.Now()
	out, chg := CapMaxTokens(wire.Anthropic, hugeBody, 512)
	elapsed := time.Since(start)
	if !chg || !bytes.Contains(out, []byte(`"max_tokens":512`)) {
		t.Fatalf("huge fractional payload not capped: chg=%v", chg)
	}
	if elapsed > time.Second {
		t.Fatalf("CapMaxTokens took %v on 500KB fractional payload (expected O(n) << 1s)", elapsed)
	}
}
