package translate

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// The exact upstream request bodies for a client's reasoning effort, by the
// upstream model's family: a level the model doesn't take is never sent.
func TestEffortSentByModelFamily(t *testing.T) {
	resp := func(e string) string {
		return `{"model":"codex","input":"hi","stream":true,"reasoning":{"effort":"` + e + `"}}`
	}
	chat := func(e string) string {
		return `{"model":"c","messages":[{"role":"user","content":"hi"}],"stream":true,"reasoning_effort":"` + e + `"}`
	}
	ant := func(th string) string {
		return `{"model":"cc","max_tokens":32000,"messages":[{"role":"user","content":"hi"}],"stream":true,` + th + `}`
	}
	const aMsgs = `"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]`
	const cMsgs = `"messages":[{"content":"hi","role":"user"}]`
	const rInput = `"input":[{"content":[{"text":"hi","type":"input_text"}],"role":"user","type":"message"}]`
	cases := []struct {
		name     string
		client   wire.Protocol
		body     string
		upstream wire.Protocol
		model    string
		want     string
	}{
		// glm-5.3-flash always thinks and takes low / high / max only (400, code 1210, on medium)
		{
			"codex default medium goes high on glm-5.3-flash", wire.Responses, resp("medium"), wire.Anthropic, "glm-5.3-flash",
			`{"max_tokens":28096,` + aMsgs + `,"model":"glm-5.3-flash","output_config":{"effort":"high"},"stream":true,"thinking":{"budget_tokens":24000,"type":"enabled"}}`,
		},
		{
			"low stays low on glm-5.3-flash", wire.Responses, resp("low"), wire.Anthropic, "glm-5.3-flash",
			`{"max_tokens":16384,` + aMsgs + `,"model":"glm-5.3-flash","output_config":{"effort":"low"},"stream":true,"thinking":{"budget_tokens":4096,"type":"enabled"}}`,
		},
		{
			"minimal goes low on glm-5.3-flash", wire.Responses, resp("minimal"), wire.Anthropic, "glm-5.3-flash",
			`{"max_tokens":16384,` + aMsgs + `,"model":"glm-5.3-flash","output_config":{"effort":"low"},"stream":true,"thinking":{"budget_tokens":4096,"type":"enabled"}}`,
		},
		{
			"none can't turn glm-5.3-flash's thinking off: low", wire.Responses, resp("none"), wire.Anthropic, "glm-5.3-flash",
			`{"max_tokens":16384,` + aMsgs + `,"model":"glm-5.3-flash","output_config":{"effort":"low"},"stream":true,"thinking":{"budget_tokens":4096,"type":"enabled"}}`,
		},
		{
			"xhigh goes max on glm-5.3-flash", wire.Responses, resp("xhigh"), wire.Anthropic, "glm-5.3-flash",
			`{"max_tokens":36096,` + aMsgs + `,"model":"glm-5.3-flash","output_config":{"effort":"max"},"stream":true,"thinking":{"budget_tokens":32000,"type":"enabled"}}`,
		},
		{
			"Chat client none goes low on glm-5.3-flash", wire.Chat, `{"model":"c","messages":[{"role":"user","content":"hi"}],"stream":true,"reasoning_effort":"none"}`, wire.Anthropic, "glm-5.3-flash",
			`{"max_tokens":16384,` + aMsgs + `,"model":"glm-5.3-flash","output_config":{"effort":"low"},"stream":true,"thinking":{"budget_tokens":4096,"type":"enabled"}}`,
		},
		// other GLM-5.2 / 5.3 take Claude 4.6's levels
		{
			"medium stays medium on glm-5.3", wire.Responses, resp("medium"), wire.Anthropic, "glm-5.3",
			`{"max_tokens":16384,` + aMsgs + `,"model":"glm-5.3","output_config":{"effort":"medium"},"stream":true,"thinking":{"budget_tokens":10000,"type":"enabled"}}`,
		},
		{
			"xhigh goes max on glm-5.2", wire.Responses, resp("xhigh"), wire.Anthropic, "glm-5.2",
			`{"max_tokens":36096,` + aMsgs + `,"model":"glm-5.2","output_config":{"effort":"max"},"stream":true,"thinking":{"budget_tokens":32000,"type":"enabled"}}`,
		},
		{
			"none turns glm-5.3's thinking off", wire.Responses, resp("none"), wire.Anthropic, "glm-5.3",
			`{"max_tokens":16384,` + aMsgs + `,"model":"glm-5.3","stream":true,"thinking":{"type":"disabled"}}`,
		},
		// Claude: 4.6 has no xhigh, 4.7 and later take all five
		{
			"xhigh goes max on Claude 4.6", wire.Responses, resp("xhigh"), wire.Anthropic, "claude-opus-4-6",
			`{"max_tokens":16384,` + aMsgs + `,"model":"claude-opus-4-6","output_config":{"effort":"max"},"stream":true,"thinking":{"display":"summarized","type":"adaptive"}}`,
		},
		{
			"xhigh stays xhigh on Claude 4.7", wire.Responses, resp("xhigh"), wire.Anthropic, "claude-opus-4-7",
			`{"max_tokens":16384,` + aMsgs + `,"model":"claude-opus-4-7","output_config":{"effort":"xhigh"},"stream":true,"thinking":{"display":"summarized","type":"adaptive"}}`,
		},
		{
			"max stays max on Claude 5", wire.Chat, chat("max"), wire.Anthropic, "claude-sonnet-5",
			`{"max_tokens":16384,` + aMsgs + `,"model":"claude-sonnet-5","output_config":{"effort":"max"},"stream":true,"thinking":{"display":"summarized","type":"adaptive"}}`,
		},
		{
			"another model gets a budget only", wire.Responses, resp("medium"), wire.Anthropic, "kimi-k2",
			`{"max_tokens":16384,` + aMsgs + `,"model":"kimi-k2","stream":true,"thinking":{"budget_tokens":10000,"type":"enabled"}}`,
		},
		// Chat Completions upstreams: reasoning_effort
		{
			"medium stays medium on gpt-5.2", wire.Responses, resp("medium"), wire.Chat, "gpt-5.2",
			`{` + cMsgs + `,"model":"gpt-5.2","reasoning_effort":"medium","stream":true,"stream_options":{"include_usage":true}}`,
		},
		{
			"xhigh goes high on gpt-5", wire.Responses, resp("xhigh"), wire.Chat, "gpt-5",
			`{` + cMsgs + `,"model":"gpt-5","reasoning_effort":"high","stream":true,"stream_options":{"include_usage":true}}`,
		},
		{
			"max goes xhigh on gpt-5.2", wire.Anthropic, ant(`"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}`), wire.Chat, "gpt-5.2",
			`{"max_tokens":32000,` + cMsgs + `,"model":"gpt-5.2","reasoning_effort":"xhigh","stream":true,"stream_options":{"include_usage":true}}`,
		},
		{
			"thinking off is minimal on gpt-5", wire.Anthropic, ant(`"thinking":{"type":"disabled"}`), wire.Chat, "gpt-5",
			`{"max_tokens":32000,` + cMsgs + `,"model":"gpt-5","reasoning_effort":"minimal","stream":true,"stream_options":{"include_usage":true}}`,
		},
		{
			"thinking off is left out on o3", wire.Anthropic, ant(`"thinking":{"type":"disabled"}`), wire.Chat, "o3",
			`{"max_tokens":32000,` + cMsgs + `,"model":"o3","stream":true,"stream_options":{"include_usage":true}}`,
		},
		{
			"thinking off is none elsewhere", wire.Anthropic, ant(`"thinking":{"type":"disabled"}`), wire.Chat, "deepseek-chat",
			`{"max_tokens":32000,` + cMsgs + `,"model":"deepseek-chat","reasoning_effort":"none","stream":true,"stream_options":{"include_usage":true}}`,
		},
		{
			"a large budget goes high on another model", wire.Anthropic, ant(`"thinking":{"type":"enabled","budget_tokens":31999}`), wire.Chat, "qwen3-max",
			`{"max_tokens":32000,` + cMsgs + `,"model":"qwen3-max","reasoning_effort":"high","stream":true,"stream_options":{"include_usage":true}}`,
		},
		{
			"a large budget is xhigh on gpt-6", wire.Anthropic, ant(`"thinking":{"type":"enabled","budget_tokens":31999}`), wire.Chat, "gpt-6-luna",
			`{"max_tokens":32000,` + cMsgs + `,"model":"gpt-6-luna","reasoning_effort":"xhigh","stream":true,"stream_options":{"include_usage":true}}`,
		},
		// Responses upstreams: reasoning.effort
		{
			"max goes high on gpt-5.1", wire.Chat, chat("max"), wire.Responses, "gpt-5.1",
			`{` + rInput + `,"model":"gpt-5.1","reasoning":{"effort":"high","summary":"auto"},"store":false,"stream":true}`,
		},
		{
			"xhigh stays xhigh on gpt-5.1-codex-max", wire.Anthropic, ant(`"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"}`), wire.Responses, "gpt-5.1-codex-max",
			`{` + rInput + `,"max_output_tokens":32000,"model":"gpt-5.1-codex-max","reasoning":{"effort":"xhigh","summary":"auto"},"store":false,"stream":true}`,
		},
		{
			"a medium budget is medium on o4-mini", wire.Anthropic, ant(`"thinking":{"type":"enabled","budget_tokens":10000}`), wire.Responses, "o4-mini",
			`{` + rInput + `,"max_output_tokens":32000,"model":"o4-mini","reasoning":{"effort":"medium","summary":"auto"},"store":false,"stream":true}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := ParseRequest(c.client, []byte(c.body))
			if err != nil {
				t.Fatal(err)
			}
			got, err := BuildRequest(c.upstream, r, c.model, "api.example.com")
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Errorf("body\n got %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestEffortFit(t *testing.T) {
	cases := []struct {
		levels []string
		in     string
		want   string
		// down is the result rounding down (D-084 item 155): only a tie differs
		down string
	}{
		{[]string{"low", "high", "max"}, "medium", "high", "low"}, // a tie goes up (or down)
		{[]string{"low", "high", "max"}, "xhigh", "max", "high"},
		{[]string{"low", "high", "max"}, "low", "low", "low"},
		{[]string{"low", "medium", "high"}, "max", "high", "high"},
		{[]string{"low", "medium", "high"}, "xhigh", "high", "high"},
		{[]string{"low", "medium", "high", "xhigh"}, "max", "xhigh", "xhigh"},
		{[]string{"low", "medium", "high"}, "", "", ""},
		{[]string{"low", "medium", "high"}, "turbo", "medium", "medium"},
	}
	for _, c := range cases {
		f := effortFamily{levels: c.levels}
		if got := f.fit(c.in, false); got != c.want {
			t.Errorf("fit(%v, %q, up) = %q, want %q", c.levels, c.in, got, c.want)
		}
		if got := f.fit(c.in, true); got != c.down {
			t.Errorf("fit(%v, %q, down) = %q, want %q", c.levels, c.in, got, c.down)
		}
	}
}

// TestEffortRoundDown: with the connection or platform rounding down, Codex's default medium on
// glm-5.3-flash is sent as low (and xhigh as high); a level the family takes is unchanged either way.
func TestEffortRoundDown(t *testing.T) {
	const aMsgs = `"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]`
	for _, c := range []struct{ effort, model, want string }{
		{"medium", "glm-5.3-flash", `{"max_tokens":16384,` + aMsgs + `,"model":"glm-5.3-flash","output_config":{"effort":"low"},"stream":true,"thinking":{"budget_tokens":4096,"type":"enabled"}}`},
		{"xhigh", "glm-5.3-flash", `{"max_tokens":28096,` + aMsgs + `,"model":"glm-5.3-flash","output_config":{"effort":"high"},"stream":true,"thinking":{"budget_tokens":24000,"type":"enabled"}}`},
		{"medium", "glm-5.3", `{"max_tokens":16384,` + aMsgs + `,"model":"glm-5.3","output_config":{"effort":"medium"},"stream":true,"thinking":{"budget_tokens":10000,"type":"enabled"}}`},
	} {
		r, err := ParseRequest(wire.Responses, []byte(`{"model":"codex","input":"hi","stream":true,"reasoning":{"effort":"`+c.effort+`"}}`))
		if err != nil {
			t.Fatal(err)
		}
		r.EffortRoundDown = true
		got, err := BuildRequest(wire.Anthropic, r, c.model, "api.example.com")
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("%s on %s\n got %s\nwant %s", c.effort, c.model, got, c.want)
		}
	}
	// the client can't ask for it: the flag is not part of any protocol's request
	r, err := ParseRequest(wire.Responses, []byte(`{"model":"codex","input":"hi","reasoning":{"effort":"medium"},"EffortRoundDown":true,"effort_round_down":true}`))
	if err != nil || r.EffortRoundDown {
		t.Fatalf("client set the rounding: %v %v", r.EffortRoundDown, err)
	}
}

func TestEffortFamilies(t *testing.T) {
	anthropic := map[string]string{
		"glm-5.3-flash": "glm-always-thinks", "GLM-5.3-Flash": "glm-always-thinks", "zai/glm-5.2-flash": "glm-always-thinks",
		"glm-5.3": "glm", "glm-5.2-air": "glm", "glm-5.3-flashy": "glm",
		"claude-opus-4-6": "claude-4.6", "anthropic.claude-sonnet-4.6-v1": "claude-4.6",
		"claude-opus-4-7": "claude-adaptive", "claude-sonnet-5": "claude-adaptive",
		"claude-sonnet-4-5": "", "glm-4.6": "", "kimi-k2": "",
	}
	for m, want := range anthropic {
		got := ""
		if f := anthropicEffortFamily(m); f != nil {
			got = f.name
		}
		if got != want {
			t.Errorf("anthropic family of %q = %q, want %q", m, got, want)
		}
	}
	openAI := map[string]string{
		"gpt-5.2": "gpt-xhigh", "gpt-6-luna": "gpt-xhigh", "openai/gpt-5.3-codex": "gpt-xhigh", "gpt-5.1-codex-max": "gpt-xhigh",
		"gpt-5.1": "gpt-5.1", "gpt-5.1-codex-mini": "gpt-5.1",
		"gpt-5": "gpt-5", "gpt-5-mini": "gpt-5", "gpt-5-codex": "gpt-5",
		"o3": "o-series", "o4-mini": "o-series", "o1": "o-series",
		"gpt-4o": "openai-compatible", "deepseek-chat": "openai-compatible", "glm-5.3-flash": "openai-compatible",
	}
	for m, want := range openAI {
		if got := openAIEffortFamily(m).name; got != want {
			t.Errorf("openai family of %q = %q, want %q", m, got, want)
		}
	}
}
