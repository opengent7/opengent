package gateway

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

type manifestCountingPlugin struct {
	modelgateway.Plugin
	manifestCalls int
}

func (p *manifestCountingPlugin) Manifest() modelgateway.Manifest {
	p.manifestCalls++
	return p.Plugin.Manifest()
}

func (p *manifestCountingPlugin) Call(_ context.Context, _ modelgateway.CallRequest, w http.ResponseWriter) (modelgateway.CallResult, error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"id":"msg_bench","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`))
	return modelgateway.CallResult{StatusCode: http.StatusOK, Wrote: true, Complete: true}, nil
}

type benchStaticRoutes struct {
	rt ModelRoute
}

func (r *benchStaticRoutes) ResolveModelRoute(_ context.Context, _ Upstream, _ string) (ModelRoute, error) {
	return r.rt, nil
}

func (r *benchStaticRoutes) ModelCredential(_ context.Context, _, _, _ string) (modelgateway.Credential, error) {
	return modelgateway.Credential{Value: "sk-bench-dummy"}, nil
}

func buildManifestBenchRoute(pluginKey, conversion string, accounts int) ModelRoute {
	accts := make([]string, accounts)
	for i := range accounts {
		accts[i] = fmt.Sprintf("mga_%04d", i)
	}
	u, _ := url.Parse("https://api.example.invalid")
	return ModelRoute{
		RouteGroupID: "mrg_bench",
		RevisionID:   "mrr_bench",
		Strategy:     route.StrategyOrder,
		AffinityMode: route.AffinityOff,
		SinkMode:     route.SinkKeep,
		Members: []route.Member{
			{
				ProviderID:   "mgw_bench_1",
				PluginKey:    pluginKey,
				Conversion:   conversion,
				Protocol:     wire.Anthropic,
				BackendModel: "claude-sonnet-4-5",
				Priority:     0,
				Weight:       1,
				Accounts:     accts,
			},
		},
		BaseURLs: map[string]*url.URL{"mgw_bench_1": u},
	}
}

func BenchmarkModelGatewayDispatchManifestExpansion(b *testing.B) {
	body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	caller := ModelCaller{
		Upstream:   Upstream{TenantID: "tnt_bench", ProjectID: "prj_bench", UserID: "usr_bench"},
		InstanceID: "ins_bench",
	}
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)

	configs := []struct {
		name       string
		pluginKey  string
		conversion string
		makeInner  func() modelgateway.Plugin
	}{
		{
			name:       "Native",
			pluginKey:  native.PluginKey,
			conversion: domain.GatewayConversionOpenGent,
			makeInner:  func() modelgateway.Plugin { return native.New(native.Options{}) },
		},
		{
			name:       "ExternalBackend",
			pluginKey:  cliproxyapi.PluginKey,
			conversion: domain.GatewayConversionBackend,
			makeInner:  func() modelgateway.Plugin { return cliproxyapi.New(connector.Options{}) },
		},
	}

	for _, cfg := range configs {
		for _, accounts := range []int{1, 32, 128, 200} {
			b.Run(fmt.Sprintf("%s_%dAccounts", cfg.name, accounts), func(b *testing.B) {
				plug := &manifestCountingPlugin{Plugin: cfg.makeInner()}
				rt := buildManifestBenchRoute(cfg.pluginKey, cfg.conversion, accounts)
				proxy := &CredentialProxy{
					Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
					Clock:  fixedClock(now),
					ModelGateway: &ModelGateway{
						Routes:   &benchStaticRoutes{rt: rt},
						Plugins:  map[string]modelgateway.Plugin{cfg.pluginKey: plug},
						Registry: route.NewRegistry(route.Options{Clock: fixedClock(now)}),
					},
				}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					req := httptest.NewRequest(http.MethodPost, "/m/anthropic/v1/messages", bytes.NewReader(body))
					rec := httptest.NewRecorder()
					proxy.dispatchModel(rec, req, wire.Anthropic, "v1/messages", caller, nil, now)
					if rec.Code != http.StatusOK {
						b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
					}
				}
			})
		}
	}
}

type customManifestPlugin struct {
	modelgateway.Plugin
	manifest      modelgateway.Manifest
	manifestCalls int
}

func (p *customManifestPlugin) Manifest() modelgateway.Manifest {
	p.manifestCalls++
	return p.manifest
}

func expandRouteCandidatesUncached(
	g *ModelGateway,
	rt ModelRoute,
	proto wire.Protocol,
	continuation bool,
) ([]route.Candidate, bool) {
	members := make([]route.Member, len(rt.Members))
	for i, m := range rt.Members {
		members[i] = g.memberLimits(m, rt.AccountLimits)
	}
	stateless := false
	cands := route.Candidates(members, func(m route.Member) bool {
		plugin, plugged := g.Plugins[m.PluginKey]
		if !plugged || plugin == nil {
			return false
		}
		up, _ := candidateProtocol(plugin, m.Conversion, proto, m.Protocol)
		if _, hasURL := rt.upstreamURL(m.ProviderID, up); !hasURL {
			return false
		}
		if !continuation {
			return up == proto || translate.Supported(proto, up)
		}
		if up != proto {
			return false
		}
		if !keepsContinuations(plugin, m.SingleUpstreamAccount) {
			stateless = true
			return false
		}
		return true
	})
	for i := range cands {
		if plugin := g.Plugins[cands[i].PluginKey]; plugin.Manifest().Kind == modelgateway.KindExternalConnector {
			cands[i].ProtocolScope, _ = candidateProtocol(plugin, cands[i].Conversion, proto, cands[i].Protocol)
		}
	}
	return cands, stateless
}

func TestModelGatewayManifestDeduplicationAndParity(t *testing.T) {
	u, _ := url.Parse("https://api.example.invalid")

	t.Run("deduplicates Manifest calls to 1 per plugin across 200 accounts and dispatch", func(t *testing.T) {
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
		caller := ModelCaller{
			Upstream:   Upstream{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1"},
			InstanceID: "ins_1",
		}
		now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)

		cases := []struct {
			name       string
			pluginKey  string
			conversion string
			makeInner  func() modelgateway.Plugin
			wantScope  wire.Protocol
		}{
			{
				name:       "native_200_accounts",
				pluginKey:  native.PluginKey,
				conversion: domain.GatewayConversionOpenGent,
				makeInner:  func() modelgateway.Plugin { return native.New(native.Options{}) },
				wantScope:  "",
			},
			{
				name:       "external_backend_200_accounts",
				pluginKey:  cliproxyapi.PluginKey,
				conversion: domain.GatewayConversionBackend,
				makeInner:  func() modelgateway.Plugin { return cliproxyapi.New(connector.Options{}) },
				wantScope:  wire.Anthropic,
			},
			{
				name:       "external_opengent_conversion_200_accounts",
				pluginKey:  cliproxyapi.PluginKey,
				conversion: domain.GatewayConversionOpenGent,
				makeInner:  func() modelgateway.Plugin { return cliproxyapi.New(connector.Options{}) },
				wantScope:  wire.Anthropic,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				plug := &manifestCountingPlugin{Plugin: tc.makeInner()}
				rt := buildManifestBenchRoute(tc.pluginKey, tc.conversion, 200)
				gw := &ModelGateway{
					Routes:   &benchStaticRoutes{rt: rt},
					Plugins:  map[string]modelgateway.Plugin{tc.pluginKey: plug},
					Registry: route.NewRegistry(route.Options{Clock: fixedClock(now)}),
				}

				cands, stateless, _ := gw.expandRouteCandidates(rt, wire.Anthropic, false)
				if len(cands) != 200 || stateless {
					t.Fatalf("len=%d stateless=%v, want 200/false", len(cands), stateless)
				}
				if plug.manifestCalls != 1 {
					t.Fatalf("expandRouteCandidates called Manifest() %d times, want 1", plug.manifestCalls)
				}
				for i, c := range cands {
					if c.ProtocolScope != tc.wantScope {
						t.Fatalf("cands[%d].ProtocolScope=%q want %q", i, c.ProtocolScope, tc.wantScope)
					}
				}

				plug.manifestCalls = 0
				proxy := &CredentialProxy{
					Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
					Clock:        fixedClock(now),
					ModelGateway: gw,
				}
				req := httptest.NewRequest(http.MethodPost, "/m/anthropic/v1/messages", bytes.NewReader(body))
				rec := httptest.NewRecorder()
				proxy.dispatchModel(rec, req, wire.Anthropic, "v1/messages", caller, nil, now)
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
				if plug.manifestCalls != 1 {
					t.Fatalf("dispatchModel called Manifest() %d times, want 1", plug.manifestCalls)
				}
			})
		}
	})

	t.Run("overflow above 4 distinct plugins and exact parity with uncached reference", func(t *testing.T) {
		pNat := &manifestCountingPlugin{Plugin: native.New(native.Options{})}
		pCpa := &manifestCountingPlugin{Plugin: cliproxyapi.New(connector.Options{})}
		pS2a := &manifestCountingPlugin{Plugin: sub2api.New(connector.Options{})}
		pExt4 := &customManifestPlugin{
			Plugin: pCpa,
			manifest: modelgateway.Manifest{
				PluginKey:          "ext_4",
				Kind:               modelgateway.KindExternalConnector,
				SupportedProtocols: []wire.Protocol{wire.Chat},
			},
		}
		pExt5 := &customManifestPlugin{
			Plugin: pCpa,
			manifest: modelgateway.Manifest{
				PluginKey:          "ext_5",
				Kind:               modelgateway.KindExternalConnector,
				SupportedProtocols: []wire.Protocol{wire.Anthropic, wire.Responses},
				Capabilities:       []string{modelgateway.CapabilityResponsesContinuation},
			},
		}
		pExt6 := &customManifestPlugin{
			Plugin: pCpa,
			manifest: modelgateway.Manifest{
				PluginKey:          "ext_6",
				Kind:               modelgateway.KindExternalConnector,
				SupportedProtocols: []wire.Protocol{wire.Gemini},
			},
		}

		plugins := map[string]modelgateway.Plugin{
			native.PluginKey:      pNat,
			cliproxyapi.PluginKey: pCpa,
			sub2api.PluginKey:     pS2a,
			"ext_4":               pExt4,
			"ext_5":               pExt5,
			"ext_6":               pExt6,
			"nil_plugin":          nil,
		}
		gw := &ModelGateway{Plugins: plugins}

		members := []route.Member{
			{ProviderID: "p_nat", PluginKey: native.PluginKey, Conversion: domain.GatewayConversionBackend, Protocol: wire.Responses, BackendModel: "m", Accounts: []string{"a1", "a2", "a3"}},
			{ProviderID: "p_cpa", PluginKey: cliproxyapi.PluginKey, Conversion: domain.GatewayConversionBackend, Protocol: wire.Chat, BackendModel: "m", SingleUpstreamAccount: true, Accounts: []string{"b1", "b2"}},
			{ProviderID: "p_s2a_single", PluginKey: sub2api.PluginKey, Conversion: domain.GatewayConversionBackend, Protocol: wire.Chat, BackendModel: "m", SingleUpstreamAccount: true, Accounts: []string{"c1", "c2"}},
			{ProviderID: "p_s2a_multi", PluginKey: sub2api.PluginKey, Conversion: domain.GatewayConversionOpenGent, Protocol: wire.Responses, BackendModel: "m", SingleUpstreamAccount: false, Accounts: []string{"d1"}},
			{ProviderID: "p_ext4", PluginKey: "ext_4", Conversion: domain.GatewayConversionBackend, Protocol: wire.Anthropic, BackendModel: "m", Accounts: []string{"e1", "e2"}},
			{ProviderID: "p_ext5", PluginKey: "ext_5", Conversion: domain.GatewayConversionBackend, Protocol: wire.Chat, BackendModel: "m", Accounts: []string{"f1", "f2"}},
			{ProviderID: "p_ext6", PluginKey: "ext_6", Conversion: domain.GatewayConversionOpenGent, Protocol: wire.Chat, BackendModel: "m", Accounts: []string{"g1", "g2"}},
			{ProviderID: "p_missing", PluginKey: "unknown_plugin", Protocol: wire.Chat, BackendModel: "m", Accounts: []string{"x1"}},
			{ProviderID: "p_nil", PluginKey: "nil_plugin", Protocol: wire.Chat, BackendModel: "m", Accounts: []string{"y1"}},
		}
		baseURLs := map[string]*url.URL{}
		for _, m := range members {
			baseURLs[m.ProviderID] = u
		}
		rt := ModelRoute{Members: members, BaseURLs: baseURLs}

		for _, clientProto := range wire.Protocols() {
			for _, cont := range []bool{false, true} {
				pNat.manifestCalls, pCpa.manifestCalls, pS2a.manifestCalls = 0, 0, 0
				pExt4.manifestCalls, pExt5.manifestCalls, pExt6.manifestCalls = 0, 0, 0

				gotCands, gotStateless, _ := gw.expandRouteCandidates(rt, clientProto, cont)
				for name, calls := range map[string]int{
					"nat":  pNat.manifestCalls,
					"cpa":  pCpa.manifestCalls,
					"s2a":  pS2a.manifestCalls,
					"ext4": pExt4.manifestCalls,
					"ext5": pExt5.manifestCalls,
					"ext6": pExt6.manifestCalls,
				} {
					if calls > 1 {
						t.Fatalf("proto=%s cont=%v plugin=%s: Manifest() called %d times, want <= 1", clientProto, cont, name, calls)
					}
				}

				wantCands, wantStateless := expandRouteCandidatesUncached(gw, rt, clientProto, cont)
				if gotStateless != wantStateless {
					t.Fatalf("proto=%s cont=%v stateless=%v want %v", clientProto, cont, gotStateless, wantStateless)
				}
				if len(gotCands) != len(wantCands) {
					t.Fatalf("proto=%s cont=%v cands len=%d want %d", clientProto, cont, len(gotCands), len(wantCands))
				}
				for i := range gotCands {
					if gotCands[i] != wantCands[i] {
						t.Fatalf("proto=%s cont=%v cands[%d] mismatch:\ngot:  %+v\nwant: %+v", clientProto, cont, i, gotCands[i], wantCands[i])
					}
				}
			}
		}
	})

	t.Run("zero shared mutable state across requests when plugin manifest changes", func(t *testing.T) {
		p := &customManifestPlugin{
			Plugin: cliproxyapi.New(connector.Options{}),
			manifest: modelgateway.Manifest{
				PluginKey:          "dyn_ext",
				Kind:               modelgateway.KindExternalConnector,
				SupportedProtocols: []wire.Protocol{wire.Anthropic},
			},
		}
		gw := &ModelGateway{Plugins: map[string]modelgateway.Plugin{"dyn_ext": p}}
		rt := ModelRoute{
			Members: []route.Member{{
				ProviderID: "p1", PluginKey: "dyn_ext", Conversion: domain.GatewayConversionBackend,
				Protocol: wire.Chat, BackendModel: "m", Accounts: []string{"a1", "a2"},
			}},
			BaseURLs: map[string]*url.URL{"p1": u},
		}

		c1, _, _ := gw.expandRouteCandidates(rt, wire.Anthropic, false)
		if len(c1) != 2 || c1[0].ProtocolScope != wire.Anthropic || c1[1].ProtocolScope != wire.Anthropic {
			t.Fatalf("req1 unexpected candidates: %+v", c1)
		}

		p.manifest.SupportedProtocols = []wire.Protocol{wire.Chat}
		c2, _, _ := gw.expandRouteCandidates(rt, wire.Anthropic, false)
		if len(c2) != 2 || c2[0].ProtocolScope != wire.Chat || c2[1].ProtocolScope != wire.Chat {
			t.Fatalf("req2 did not observe updated manifest: %+v", c2)
		}
	})
}

func BenchmarkModelGatewayExpandCandidates(b *testing.B) {
	configs := []struct {
		name       string
		pluginKey  string
		conversion string
		makeInner  func() modelgateway.Plugin
	}{
		{
			name:       "Native",
			pluginKey:  native.PluginKey,
			conversion: domain.GatewayConversionOpenGent,
			makeInner:  func() modelgateway.Plugin { return native.New(native.Options{}) },
		},
		{
			name:       "ExternalBackend",
			pluginKey:  cliproxyapi.PluginKey,
			conversion: domain.GatewayConversionBackend,
			makeInner:  func() modelgateway.Plugin { return cliproxyapi.New(connector.Options{}) },
		},
	}

	for _, cfg := range configs {
		for _, accounts := range []int{1, 32, 128, 200} {
			rt := buildManifestBenchRoute(cfg.pluginKey, cfg.conversion, accounts)
			gw := &ModelGateway{
				Plugins: map[string]modelgateway.Plugin{cfg.pluginKey: cfg.makeInner()},
			}
			b.Run(fmt.Sprintf("UncachedBaseline_%s_%dAccounts", cfg.name, accounts), func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					cands, _ := expandRouteCandidatesUncached(gw, rt, wire.Anthropic, false)
					if len(cands) != accounts {
						b.Fatalf("len=%d", len(cands))
					}
				}
			})
			b.Run(fmt.Sprintf("DedupedAfter_%s_%dAccounts", cfg.name, accounts), func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					cands, _, _ := gw.expandRouteCandidates(rt, wire.Anthropic, false)
					if len(cands) != accounts {
						b.Fatalf("len=%d", len(cands))
					}
				}
			})
		}
	}
}
