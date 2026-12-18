package translate

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var effortRank = map[string]int{"low": 0, "medium": 1, "high": 2, "xhigh": 3, "max": 4}

type effortFamily struct {
	name         string
	match        func(model string) bool
	levels       []string
	alwaysThinks bool
	off          string
}

func (f *effortFamily) fit(effort string, down bool) string {
	if effort == "" || slices.Contains(f.levels, effort) {
		return effort
	}
	want, ok := effortRank[effort]
	if !ok {
		return f.levels[len(f.levels)/2]
	}
	best, bestDist := f.levels[0], -1
	for _, l := range f.levels {
		d := effortRank[l] - want
		if d < 0 {
			d = -d
		}
		betterTie := d == bestDist && ((down && effortRank[l] < effortRank[best]) || (!down && effortRank[l] > effortRank[best]))
		if bestDist < 0 || d < bestDist || betterTie {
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

// external: glm-5.3-flash always thinks and rejects output_config.effort=medium with upstream code 1210 (only low/high/max).
var glmAlwaysThinks = regexp.MustCompile(`(?i)glm-5\.[23]-flash(?:$|[-.:/\[])`)

var anthropicEfforts = []effortFamily{
	{name: "glm-always-thinks", match: glmAlwaysThinks.MatchString, levels: []string{"low", "high", "max"}, alwaysThinks: true},
	{name: "glm", match: effortInOutputConfig.MatchString, levels: claude46},
	{name: "claude-4.6", match: func(m string) bool {
		major, minor, ok := claudeVersionOf(m)
		return ok && major == 4 && minor == 6
	}, levels: claude46},
	{name: "claude-adaptive", match: adaptiveOnly, levels: allEfforts},
}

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

var oSeries = regexp.MustCompile(`(?:^|[^a-z0-9])o[1-9](?:-|$)`)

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
	{name: "openai-compatible", match: func(string) bool { return true }, levels: openAIEfforts, off: "none"},
}

func anthropicEffortFamily(model string) *effortFamily {
	for i := range anthropicEfforts {
		if anthropicEfforts[i].match(model) {
			return &anthropicEfforts[i]
		}
	}
	return nil
}

func openAIEffortFamily(model string) *effortFamily {
	for i := range openAIEffortFamilies {
		if openAIEffortFamilies[i].match(model) {
			return &openAIEffortFamilies[i]
		}
	}
	return &openAIEffortFamilies[len(openAIEffortFamilies)-1]
}
