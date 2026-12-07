package translate

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var effortRank = map[string]int{"low": 0, "medium": 1, "high": 2, "xhigh": 3, "max": 4}

// 不支持的档位自动映射到最近支持档位，等距默认向上取整（EffortRoundDown 时向下）。
type effortFamily struct {
	name  string
	match func(model string) bool
	// 必须按 effortRank 从低到高排列（fit 等距取舍依赖此顺序）。
	levels       []string
	alwaysThinks bool
	// OpenAI 协议关闭推理时发送的值；空串表示该模型无关闭档位，省略字段。
	off string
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

// glm-5.3-flash 始终思考且拒绝 output_config.effort=medium（code 1210，仅支持 low/high/max）。
var glmAlwaysThinks = regexp.MustCompile(`(?i)glm-5\.[23]-flash(?:$|[-.:/\[])`)

// 按先后顺序匹配；未命中家族不发 output_config.effort（仅用 thinking budget）。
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

// 按先后顺序匹配，末项兜底；OpenAI 协议各家族均不接受 max。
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
