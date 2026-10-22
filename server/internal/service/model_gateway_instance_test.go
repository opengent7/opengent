package service

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// TestInstanceGatewayRoutesEntries 覆盖实例配置中模型网关条目的组装与优先级（M6 L）：每个有路由组的协议一条（不带 ID 与
// Key）；供应商的全部协议都由网关提供时不再下发（openai 供应商同时服务 responses 与 chat）。
func TestInstanceGatewayRoutesEntries(t *testing.T) {
	m := []adapter.Model{{Slug: "route-a", Name: "Route A"}}
	cases := []struct {
		name              string
		models            map[string][]adapter.Model
		protocols         []string
		anthropic, openai bool
	}{
		{"none", nil, nil, false, false},
		{"anthropic only", map[string][]adapter.Model{adapter.GatewayAnthropic: m}, []string{"anthropic"}, true, false},
		{"responses only keeps the openai provider for chat", map[string][]adapter.Model{adapter.GatewayResponses: m}, []string{"responses"}, false, false},
		{
			"all protocols",
			map[string][]adapter.Model{adapter.GatewayAnthropic: m, adapter.GatewayResponses: m, adapter.GatewayChat: m},
			[]string{"anthropic", "responses", "chat"},
			true, true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := instanceGatewayRoutes{Models: tc.models}
			entries := r.entries()
			if len(entries) != len(tc.protocols) {
				t.Fatalf("entries %+v, want %v", entries, tc.protocols)
			}
			for i, e := range entries {
				if e.Gateway != tc.protocols[i] || e.Type != adapter.GatewayType(e.Gateway) || e.ID != "" || e.APIKey != "" || e.BaseURL != "" ||
					e.Substitute || len(e.Models) != 1 || e.Models[0].Slug != "route-a" {
					t.Fatalf("entry %d: %+v", i, e)
				}
			}
			env := map[string]string{EnvModelGateway: "stale", "OTHER": "1"}
			r.applyEnv(env)
			if want := len(tc.protocols) > 0; (env[EnvModelGateway] == "1") != want || (!want && len(env) != 1) || env["OTHER"] != "1" {
				t.Fatalf("env %v, gateway entries %v", env, tc.protocols)
			}
			if r.covers("anthropic") != tc.anthropic || r.covers("openai") != tc.openai || r.covers("gemini") {
				t.Fatalf("covers: anthropic %v openai %v", r.covers("anthropic"), r.covers("openai"))
			}
		})
	}
}
