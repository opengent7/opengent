package gateway

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// narrowedPlugin is a connector whose manifest declares only some protocols, to exercise the fallback when the
// backend does not support the client's protocol.
type narrowedPlugin struct {
	modelgateway.Plugin
	protocols []wire.Protocol
}

func (p narrowedPlugin) Manifest() modelgateway.Manifest {
	m := p.Plugin.Manifest()
	m.SupportedProtocols = slices.Clone(p.protocols)
	return m
}

func TestCandidateProtocol(t *testing.T) {
	for _, plugin := range []modelgateway.Plugin{
		cliproxyapi.New(connector.Options{}), newapi.New(connector.Options{}), sub2api.New(connector.Options{}),
	} {
		key := plugin.Manifest().PluginKey
		for _, client := range wire.Protocols() {
			if got, direct := candidateProtocol(plugin, domain.GatewayConversionBackend, client, wire.Anthropic); got != client || !direct {
				t.Errorf("%s backend %s: got %q direct=%v", key, client, got, direct)
			}
			if got, direct := candidateProtocol(plugin, domain.GatewayConversionOpenGent, client, wire.Anthropic); got != wire.Anthropic || direct {
				t.Errorf("%s opengent %s: got %q direct=%v", key, client, got, direct)
			}
			if got, direct := candidateProtocol(plugin, "", client, wire.Anthropic); got != wire.Anthropic || direct {
				t.Errorf("%s unset %s: got %q direct=%v", key, client, got, direct)
			}
		}
		narrow := narrowedPlugin{Plugin: plugin, protocols: []wire.Protocol{wire.Anthropic}}
		if got, direct := candidateProtocol(narrow, domain.GatewayConversionBackend, wire.Chat, wire.Anthropic); got != wire.Anthropic || direct {
			t.Errorf("%s unsupported client protocol: got %q direct=%v", key, got, direct)
		}
	}
	// the native provider never hands conversion to its upstream, whatever the stored value
	nat := native.New(native.Options{})
	if got, direct := candidateProtocol(nat, domain.GatewayConversionBackend, wire.Chat, wire.Anthropic); got != wire.Anthropic || direct {
		t.Errorf("native: got %q direct=%v", got, direct)
	}
}

// conversionCase is one external connector in a mixed group (connector first, native second) whose member
// speaks Anthropic.
type conversionCase struct {
	name string
	// env builds the environment with the connector's conversion location; narrow (when set) restricts the
	// connector's declared protocols.
	env func(t *testing.T, conversion string, narrow []wire.Protocol) (*credEnv, func() []conversionSeen, chan upstreamSeen, *fakeUsageSink)
	// chatIn / chatOut are the tokens the fake reports on a whole Chat reply; msgIn / msgOut on an Anthropic stream.
	chatIn, chatOut, msgIn, msgOut int64
	provider, model                string
}

type conversionSeen struct {
	path   string
	stream bool
	model  string
}

func conversionCases() []conversionCase {
	narrowed := func(e *credEnv, key string, narrow []wire.Protocol) {
		if narrow != nil {
			e.proxy.ModelGateway.Plugins[key] = narrowedPlugin{Plugin: e.proxy.ModelGateway.Plugins[key], protocols: narrow}
		}
	}
	return []conversionCase{
		{
			name: "cliproxyapi", provider: "mgw_cpa", model: cpaModel, chatIn: 11, chatOut: 3, msgIn: 31, msgOut: 9,
			env: func(t *testing.T, conversion string, narrow []wire.Protocol) (*credEnv, func() []conversionSeen, chan upstreamSeen, *fakeUsageSink) {
				e, fake, seen, _, sink := newMixedEnv(t, wire.Anthropic, true, false)
				e.proxy.ModelGateway.Routes.(*mixedRoutes).conversion = conversion
				narrowed(e, cliproxyapi.PluginKey, narrow)
				return e, func() []conversionSeen {
					var out []conversionSeen
					for _, r := range fake.Requests() {
						out = append(out, conversionSeen{r.Path, r.Stream, r.Model})
					}
					return out
				}, seen, sink
			},
		},
		{
			name: "new-api", provider: "mgw_nap", model: napModel, chatIn: 11, chatOut: 3, msgIn: 31, msgOut: 9,
			env: func(t *testing.T, conversion string, narrow []wire.Protocol) (*credEnv, func() []conversionSeen, chan upstreamSeen, *fakeUsageSink) {
				e, fake, seen, _, sink := newNewAPIEnv(t, wire.Anthropic, true, false)
				e.proxy.ModelGateway.Routes.(*napRoutes).conversion = conversion
				narrowed(e, newapi.PluginKey, narrow)
				return e, func() []conversionSeen {
					var out []conversionSeen
					for _, r := range fake.Requests() {
						out = append(out, conversionSeen{r.Path, r.Stream, r.Model})
					}
					return out
				}, seen, sink
			},
		},
		{
			name: "sub2api", provider: "mgw_s2a", model: s2aModel, chatIn: 17, chatOut: 3, msgIn: 37, msgOut: 11,
			env: func(t *testing.T, conversion string, narrow []wire.Protocol) (*credEnv, func() []conversionSeen, chan upstreamSeen, *fakeUsageSink) {
				e, fake, seen, _, sink := newS2AEnv(t, wire.Anthropic, true, false)
				e.proxy.ModelGateway.Routes.(*s2aRoutes).conversion = conversion
				narrowed(e, sub2api.PluginKey, narrow)
				return e, func() []conversionSeen {
					var out []conversionSeen
					for _, r := range fake.Requests() {
						out = append(out, conversionSeen{r.Path, r.Stream, r.Model})
					}
					return out
				}, seen, sink
			},
		},
	}
}

const conversionChatPrompt = `{"model":"claude-slug","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`

// TestModelGatewayBackendConversion：连接的协议转换交给后端（conversion=backend）且 connector 声明支持客户端协议时，
// Chat 客户端的请求以 Chat 原样发给后端（不经 translate：路径为 /v1/chat/completions、不强制流式），用量按后端返回的
// Chat 协议读取；成员登记的 Anthropic 协议只作回退。
func TestModelGatewayBackendConversion(t *testing.T) {
	for _, tc := range conversionCases() {
		t.Run(tc.name, func(t *testing.T) {
			e, reqs, seen, sink := tc.env(t, domain.GatewayConversionBackend, nil)
			status, raw := mgPost(t, e, "/m/chat/v1/chat/completions", conversionChatPrompt)
			if status != http.StatusOK || !strings.Contains(raw, `"chat.completion"`) || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
				t.Fatalf("status %d: %s", status, raw)
			}
			if got := reqs(); len(got) != 1 || got[0].path != "/v1/chat/completions" || got[0].stream || got[0].model != tc.model {
				t.Fatalf("backend saw %+v", got)
			}
			select {
			case s := <-seen:
				t.Fatalf("native member tried: %+v", s)
			default:
			}
			ev := nextEvent(t, sink)
			if ev.ProviderID != tc.provider || ev.Status != "succeeded" || ev.UsageStatus != "complete" ||
				ev.InputTokens != tc.chatIn || ev.OutputTokens != tc.chatOut || ev.ServedModel != tc.model {
				t.Fatalf("event %+v", ev)
			}
			assertNoLeak(t, e, ev)
		})
	}
}

// TestModelGatewayOpenGentConversion：conversion=opengent（默认）时行为不变：Chat 客户端经 translate 转为成员登记的
// Anthropic 协议（总是流式），用量按 Anthropic 读取。
func TestModelGatewayOpenGentConversion(t *testing.T) {
	for _, tc := range conversionCases() {
		t.Run(tc.name, func(t *testing.T) {
			e, reqs, _, sink := tc.env(t, domain.GatewayConversionOpenGent, nil)
			status, raw := mgPost(t, e, "/m/chat/v1/chat/completions", conversionChatPrompt)
			if status != http.StatusOK || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
				t.Fatalf("status %d: %s", status, raw)
			}
			if got := reqs(); len(got) != 1 || got[0].path != "/v1/messages" || !got[0].stream {
				t.Fatalf("backend saw %+v", got)
			}
			if ev := nextEvent(t, sink); ev.ProviderID != tc.provider || ev.InputTokens != tc.msgIn || ev.OutputTokens != tc.msgOut {
				t.Fatalf("event %+v", ev)
			}
			assertNoLeak(t, e)
		})
	}
}

// TestModelGatewayBackendConversionFallsBack：conversion=backend 但 connector 未声明客户端协议时回退为 OpenGent 转换
// （按成员登记的 Anthropic 协议），记一条 Debug 日志，不跳过该候选。
func TestModelGatewayBackendConversionFallsBack(t *testing.T) {
	for _, tc := range conversionCases() {
		t.Run(tc.name, func(t *testing.T) {
			e, reqs, seen, sink := tc.env(t, domain.GatewayConversionBackend, []wire.Protocol{wire.Anthropic})
			e.proxy.Logger = slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			status, raw := mgPost(t, e, "/m/chat/v1/chat/completions", conversionChatPrompt)
			if status != http.StatusOK || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
				t.Fatalf("status %d: %s", status, raw)
			}
			if got := reqs(); len(got) != 1 || got[0].path != "/v1/messages" || !got[0].stream {
				t.Fatalf("backend saw %+v", got)
			}
			select {
			case s := <-seen:
				t.Fatalf("native member tried: %+v", s)
			default:
			}
			if ev := nextEvent(t, sink); ev.ProviderID != tc.provider || ev.InputTokens != tc.msgIn || ev.OutputTokens != tc.msgOut {
				t.Fatalf("event %+v", ev)
			}
			if !strings.Contains(e.logs.String(), "falling back to OpenGent conversion") {
				t.Fatalf("no fallback debug log:\n%s", e.logs.String())
			}
			assertNoLeak(t, e)
		})
	}
}
