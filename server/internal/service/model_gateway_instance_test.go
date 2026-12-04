package service

import (
	"fmt"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// TestInstanceGatewayRoutesEntries 覆盖实例配置中模型网关条目的组装（M6 L）：每个有路由组的协议一条（不带 ID 与 Key），
// EnvModelGateway 有条目时为 1，没有时为 pending。
func TestInstanceGatewayRoutesEntries(t *testing.T) {
	m := []adapter.Model{{Slug: "route-a", Name: "Route A"}}
	cases := []struct {
		name      string
		models    map[string][]adapter.Model
		protocols []string
	}{
		{"none", nil, nil},
		{"anthropic only", map[string][]adapter.Model{adapter.GatewayAnthropic: m}, []string{"anthropic"}},
		{"responses only", map[string][]adapter.Model{adapter.GatewayResponses: m}, []string{"responses"}},
		{
			"all protocols",
			map[string][]adapter.Model{adapter.GatewayAnthropic: m, adapter.GatewayResponses: m, adapter.GatewayChat: m},
			[]string{"anthropic", "responses", "chat"},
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
			want := EnvModelGatewayPending
			if len(tc.protocols) > 0 {
				want = "1"
			}
			if env[EnvModelGateway] != want || len(env) != 2 || env["OTHER"] != "1" {
				t.Fatalf("env %v, gateway entries %v", env, tc.protocols)
			}
		})
	}
}

// TestMissingBuiltinWarnings 覆盖网关专用模式下内置 Agent 的 no_model_route 警告（2026-10-22 只走模型网关）：有路由组的协议
// 不告警；没有路由组的协议告警 reason=no_route_group；部署或 Runtime 不能经模型网关时两个内置 Agent 都告警
// reason=gateway_unavailable。警告只有协议、Agent 与固定文案。
func TestMissingBuiltinWarnings(t *testing.T) {
	m := []adapter.Model{{Slug: "route-a"}}
	cases := []struct {
		name   string
		source domain.InstanceModelSource
		models map[string][]adapter.Model
		want   []string // agent/protocol/reason
	}{
		{"all routes", domain.ModelSourceGateway, map[string][]adapter.Model{adapter.GatewayAnthropic: m, adapter.GatewayResponses: m}, nil},
		{
			"no routes", domain.ModelSourceGateway, nil,
			[]string{"claude-code/anthropic/no_route_group", "codex/responses/no_route_group"},
		},
		{
			"chat only", domain.ModelSourceGateway,
			map[string][]adapter.Model{adapter.GatewayChat: m},
			[]string{"claude-code/anthropic/no_route_group", "codex/responses/no_route_group"},
		},
		{"anthropic only", domain.ModelSourceGateway, map[string][]adapter.Model{adapter.GatewayAnthropic: m}, []string{"codex/responses/no_route_group"}},
		{
			"deployment or runtime unavailable", domain.ModelSourceNone, nil,
			[]string{"claude-code/anthropic/gateway_unavailable", "codex/responses/gateway_unavailable"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := instanceGatewayRoutes{Models: tc.models}.missingBuiltinWarnings(tc.source)
			if len(got) != len(tc.want) {
				t.Fatalf("warnings %v, want %v", got, tc.want)
			}
			for i, w := range got {
				if w["code"] != lifecycle.WarningNoModelRoute || w["message"] != lifecycle.NoModelRouteMessage || len(w) != 5 ||
					fmt.Sprintf("%v/%v/%v", w["agent"], w["protocol"], w["reason"]) != tc.want[i] {
					t.Fatalf("warning %d: %v, want %s", i, w, tc.want[i])
				}
			}
		})
	}
}

// TestACPGatewayOnlyMissing 覆盖网关专用模式下 ACP Agent 的判断：Qwen Code（openai）只能用 chat 网关条目，responses 条目
// 不算；Runtime 不支持、缺版本等其他原因不改判。
func TestACPGatewayOnlyMissing(t *testing.T) {
	chat := map[string]bool{adapter.GatewayChat: true}
	responses := map[string]bool{adapter.GatewayResponses: true}
	cases := []struct {
		name      string
		required  string
		ok        bool
		reason    string
		protocols map[string]bool
		want      bool
	}{
		{"chat route", "openai", true, "", chat, false},
		{"responses route only", "openai", true, "", responses, true},
		{"no route", "openai", false, domain.ACPSkipModelProviderMissing, nil, true},
		{"anthropic agent with anthropic route", "anthropic", true, "", map[string]bool{adapter.GatewayAnthropic: true}, false},
		{"runtime unsupported", "openai", false, domain.ACPSkipRuntimeUnsupported, nil, false},
		{"no version", "openai", false, domain.ACPSkipNoVersion, nil, false},
		{"no required type", "", false, domain.ACPSkipModelProviderMissing, nil, false},
	}
	for _, tc := range cases {
		if got := acpGatewayOnlyMissing(tc.required, tc.ok, tc.reason, tc.protocols); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestProjectScopesOverlap(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b []string
		want bool
	}{
		{"both all projects", nil, nil, true},
		{"left all projects", nil, []string{"prj_1"}, true},
		{"right all projects", []string{"prj_1"}, nil, true},
		{"shared project", []string{"prj_1", "prj_2"}, []string{"prj_2", "prj_3"}, true},
		{"disjoint projects", []string{"prj_1"}, []string{"prj_2"}, false},
	} {
		if got := projectScopesOverlap(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
