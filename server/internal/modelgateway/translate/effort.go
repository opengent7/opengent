// OpenGent 新写（不含上游代码）：按模型家族限定转发给上游的推理强度（2026-10-24 真实模型验收发现：Codex 默认的
// reasoning.effort=medium 经 Anthropic 协议的 glm-5.3-flash 时被上游以 400 拒绝）。

package translate

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// effortRank orders the effort levels the intermediate form carries
// (effortOf has already turned minimal / none into low).
var effortRank = map[string]int{"low": 0, "medium": 1, "high": 2, "xhigh": 3, "max": 4}

// effortFamily is the reasoning efforts a family of models takes on one
// upstream protocol. A level it doesn't take is never sent: the nearest one
// it does is, a tie going to the higher (or, rounding down, the lower).
type effortFamily struct {
	name  string
	match func(model string) bool
	// levels it takes, low to high (only those effortRank knows).
	levels []string
	// alwaysThinks: thinking can't be turned off. A client turning
	// reasoning off is asked the lowest level instead (Anthropic upstreams).
	alwaysThinks bool
	// off is how an OpenAI-protocol upstream is told reasoning is off
	// ("" leaves the field out: the model has no such level).
	off string
}

// fit is effort as the family takes it; "" stays "". down breaks a tie
// between two equally near levels toward the lower one.
func (f *effortFamily) fit(effort string, down bool) string {
	if effort == "" || slices.Contains(f.levels, effort) {
		return effort
	}
	want, ok := effortRank[effort]
	if !ok {
		return f.levels[len(f.levels)/2] // not a level the IR carries: the middle one
	}
	best, bestDist := f.levels[0], -1
	for _, l := range f.levels {
		d := effortRank[l] - want
		if d < 0 {
			d = -d
		}
		// levels go low to high, so on a tie the later (higher) one wins,
		// or the earlier (lower) one when rounding down
		if bestDist < 0 || d < bestDist || d == bestDist && !down {
			best, bestDist = l, d
		}
	}
	return best
}

var (
	allEfforts    = []string{"low", "medium", "high", "xhigh", "max"}
	claude46      = []string{"low", "medium", "high", "max"}
	openAIEfforts = []string{"low", "medium", "high"}
	openAIXhigh   = []string{"low", "medium", "high", "xhigh"}
)

// glmAlwaysThinks is a GLM model that always thinks: glm-5.3-flash refuses
// output_config.effort=medium (code 1210, "use low, high or max"), verified
// by replay on 2026-10-24.
var glmAlwaysThinks = regexp.MustCompile(`(?i)glm-5\.[23]-flash(?:$|[-.:/\[])`)

// anthropicEfforts are the families whose effort goes in output_config.effort
// on an Anthropic Messages upstream, first match wins. A model in none of
// them gets no output_config.effort (only a thinking budget).
var anthropicEfforts = []effortFamily{
	{name: "glm-always-thinks", match: glmAlwaysThinks.MatchString, levels: []string{"low", "high", "max"}, alwaysThinks: true},
	// GLM-5.2 / 5.3 take Claude 4.6's levels (no xhigh)
	{name: "glm", match: effortInOutputConfig.MatchString, levels: claude46},
	{name: "claude-4.6", match: func(m string) bool {
		major, minor, ok := claudeVersionOf(m)
		return ok && major == 4 && minor == 6
	}, levels: claude46},
	{name: "claude-adaptive", match: adaptiveOnly, levels: allEfforts},
}

// gptVersion reads an OpenAI GPT model's version: gpt-5, gpt-5.1-codex-max,
// openai/gpt-5.2, gpt-6-luna.
var gptVersion = regexp.MustCompile(`(?:^|[^a-z0-9])gpt-(\d+)(?:\.(\d+))?(?:[^0-9.]|$)`)

func gptVersionOf(model string) (major, minor int, ok bool) {
	m := gptVersion.FindStringSubmatch(strings.ToLower(model))
	if m == nil {
		return 0, 0, false
	}
	major, _ = strconv.Atoi(m[1])
	minor, _ = strconv.Atoi(m[2])
	return major, minor, true
}

// oSeries is OpenAI's o1 / o3 / o4-mini reasoning models.
var oSeries = regexp.MustCompile(`(?:^|[^a-z0-9])o[1-9](?:-|$)`)

// openAIEffortFamilies are the families on a Chat Completions or Responses upstream
// (reasoning_effort / reasoning.effort), first match wins; the last one is
// every other model. None of them takes max.
var openAIEffortFamilies = []effortFamily{
	{name: "gpt-xhigh", match: func(m string) bool {
		major, minor, ok := gptVersionOf(m)
		return ok && (major > 5 || major == 5 && minor >= 2 ||
			major == 5 && minor == 1 && strings.Contains(strings.ToLower(m), "codex-max"))
	}, levels: openAIXhigh, off: "none"},
	{name: "gpt-5.1", match: func(m string) bool {
		major, minor, ok := gptVersionOf(m)
		return ok && major == 5 && minor == 1
	}, levels: openAIEfforts, off: "none"},
	{name: "gpt-5", match: func(m string) bool {
		major, minor, ok := gptVersionOf(m)
		return ok && major == 5 && minor == 0
	}, levels: openAIEfforts, off: "minimal"},
	{name: "o-series", match: func(m string) bool { return oSeries.MatchString(strings.ToLower(m)) }, levels: openAIEfforts},
	// any other OpenAI-compatible model: the three levels every one of them
	// knows; reasoning off is sent as none, as before
	{name: "openai-compatible", match: func(string) bool { return true }, levels: openAIEfforts, off: "none"},
}

// anthropicEffortFamily is model's family on an Anthropic upstream, or nil.
func anthropicEffortFamily(model string) *effortFamily {
	for i := range anthropicEfforts {
		if anthropicEfforts[i].match(model) {
			return &anthropicEfforts[i]
		}
	}
	return nil
}

// openAIEffortFamily is model's family on a Chat Completions or Responses upstream.
func openAIEffortFamily(model string) *effortFamily {
	for i := range openAIEffortFamilies {
		if openAIEffortFamilies[i].match(model) {
			return &openAIEffortFamilies[i]
		}
	}
	return &openAIEffortFamilies[len(openAIEffortFamilies)-1]
}
