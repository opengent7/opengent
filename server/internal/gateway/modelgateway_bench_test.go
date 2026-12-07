package gateway

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

func buildLargeAnthropicBody(msgCount, msgBytes int, lastToolResult bool) []byte {
	var b bytes.Buffer
	b.Grow(msgCount*msgBytes + 4096)
	b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":4096,"messages":[`)
	pad := strings.Repeat(`func work(x int) int { return x + 1 }\n`, max(msgBytes/38, 1))
	for i := range msgCount {
		if i > 0 {
			b.WriteByte(',')
		}
		switch {
		case i == msgCount-1 && lastToolResult:
			b.WriteString(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_99","content":"ok"},{"type":"text","text":"continue"}]}`)
		case i%2 == 0:
			fmt.Fprintf(&b, `{"role":"user","content":"Turn %d:\n%s"}`, i, pad)
		default:
			fmt.Fprintf(&b, `{"role":"assistant","content":"Reply %d:\n%s"}`, i, pad)
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func TestResolveStickyAndTurnScanCounts(t *testing.T) {
	userBody := []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`)
	noUserBody := []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"system","content":"be brief"}]}`)
	sessHeader := http.Header{"X-Claude-Code-Session-Id": []string{"sess_abc"}}
	blankHeader := http.Header{"X-Claude-Code-Session-Id": []string{"   "}}
	caller := ModelCaller{InstanceID: "ins_1"}

	tests := []struct {
		name            string
		body            []byte
		headers         http.Header
		affinityMode    string
		candCount       int
		continuation    bool
		contentRouting  bool
		wantPrefixCalls int
		wantTurnCalls   int
		wantSticky      bool
	}{
		{
			name:            "single candidate skips both scans",
			body:            userBody,
			affinityMode:    route.AffinityTurn,
			candCount:       1,
			wantPrefixCalls: 0,
			wantTurnCalls:   0,
			wantSticky:      false,
		},
		{
			name:            "zero candidates skips both scans",
			body:            userBody,
			affinityMode:    route.AffinityAuto,
			candCount:       0,
			wantPrefixCalls: 0,
			wantTurnCalls:   0,
			wantSticky:      false,
		},
		{
			name:            "affinity off skips both scans",
			body:            userBody,
			affinityMode:    route.AffinityOff,
			candCount:       3,
			wantPrefixCalls: 0,
			wantTurnCalls:   0,
			wantSticky:      false,
		},
		{
			name:            "continuation skips both scans",
			body:            userBody,
			affinityMode:    route.AffinityTurn,
			candCount:       3,
			continuation:    true,
			wantPrefixCalls: 0,
			wantTurnCalls:   0,
			wantSticky:      false,
		},
		{
			name:            "content routing skips both scans",
			body:            userBody,
			affinityMode:    route.AffinityAuto,
			candCount:       3,
			contentRouting:  true,
			wantPrefixCalls: 0,
			wantTurnCalls:   0,
			wantSticky:      false,
		},
		{
			name:            "session mode with header skips both scans",
			body:            userBody,
			headers:         sessHeader,
			affinityMode:    route.AffinitySession,
			candCount:       2,
			wantPrefixCalls: 0,
			wantTurnCalls:   0,
			wantSticky:      true,
		},
		{
			name:            "session mode without header skips turn scan",
			body:            userBody,
			affinityMode:    route.AffinitySession,
			candCount:       2,
			wantPrefixCalls: 1,
			wantTurnCalls:   0,
			wantSticky:      true,
		},
		{
			name:            "session mode with whitespace header falls back to prefix hash only",
			body:            userBody,
			headers:         blankHeader,
			affinityMode:    route.AffinitySession,
			candCount:       2,
			wantPrefixCalls: 1,
			wantTurnCalls:   0,
			wantSticky:      true,
		},
		{
			name:            "strict mode with header skips both scans",
			body:            userBody,
			headers:         sessHeader,
			affinityMode:    route.AffinityStrict,
			candCount:       2,
			wantPrefixCalls: 0,
			wantTurnCalls:   0,
			wantSticky:      true,
		},
		{
			name:            "strict mode without header skips turn scan",
			body:            userBody,
			affinityMode:    route.AffinityStrict,
			candCount:       2,
			wantPrefixCalls: 1,
			wantTurnCalls:   0,
			wantSticky:      true,
		},
		{
			name:            "turn mode with header skips prefix hash",
			body:            userBody,
			headers:         sessHeader,
			affinityMode:    route.AffinityTurn,
			candCount:       2,
			wantPrefixCalls: 0,
			wantTurnCalls:   1,
			wantSticky:      true,
		},
		{
			name:            "turn mode without header scans both when prefix exists",
			body:            userBody,
			affinityMode:    route.AffinityTurn,
			candCount:       2,
			wantPrefixCalls: 1,
			wantTurnCalls:   1,
			wantSticky:      true,
		},
		{
			name:            "turn mode without header skips turn scan when prefix hash is empty",
			body:            noUserBody,
			affinityMode:    route.AffinityTurn,
			candCount:       2,
			wantPrefixCalls: 1,
			wantTurnCalls:   0,
			wantSticky:      false,
		},
		{
			name:            "auto mode with header skips prefix hash",
			body:            userBody,
			headers:         sessHeader,
			affinityMode:    route.AffinityAuto,
			candCount:       2,
			wantPrefixCalls: 0,
			wantTurnCalls:   1,
			wantSticky:      true,
		},
		{
			name:            "auto mode without header scans both when prefix exists",
			body:            userBody,
			affinityMode:    route.AffinityAuto,
			candCount:       2,
			wantPrefixCalls: 1,
			wantTurnCalls:   1,
			wantSticky:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var prefixCalls, turnCalls int
			sticky, _ := resolveStickyAndTurnWith(
				stickyPreprocessInput{
					proto:                wire.Anthropic,
					body:                 tc.body,
					headers:              tc.headers,
					caller:               caller,
					revisionID:           "mrr_1",
					affinityMode:         effectiveAffinityMode(tc.affinityMode),
					candCount:            tc.candCount,
					continuation:         tc.continuation,
					contentRoutingActive: tc.contentRouting,
				},
				func(p wire.Protocol, b []byte) string {
					prefixCalls++
					return translate.PrefixHash(p, b)
				},
				func(p wire.Protocol, b []byte) bool {
					turnCalls++
					return translate.IsNewUserTurn(p, b)
				},
			)
			if prefixCalls != tc.wantPrefixCalls || turnCalls != tc.wantTurnCalls {
				t.Fatalf("calls = (prefix=%d, turn=%d), want (prefix=%d, turn=%d)",
					prefixCalls, turnCalls, tc.wantPrefixCalls, tc.wantTurnCalls)
			}
			if (sticky != "") != tc.wantSticky {
				t.Fatalf("sticky = %q, want non-empty=%v", sticky, tc.wantSticky)
			}
		})
	}
}

func TestResolveStickyAndTurnRoutingEquivalence(t *testing.T) {
	bodies := []struct {
		name  string
		proto wire.Protocol
		body  []byte
	}{
		{
			name:  "anthropic_new_turn",
			proto: wire.Anthropic,
			body:  []byte(`{"model":"m","messages":[{"role":"user","content":"first"},{"role":"assistant","content":"ok"},{"role":"user","content":"next"}]}`),
		},
		{
			name:  "anthropic_tool_turn",
			proto: wire.Anthropic,
			body:  []byte(`{"model":"m","messages":[{"role":"user","content":"first"},{"role":"assistant","content":"call"},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"res"}]}]}`),
		},
		{
			name:  "chat_tool_turn",
			proto: wire.Chat,
			body:  []byte(`{"model":"m","messages":[{"role":"user","content":"q"},{"role":"assistant","content":"a"},{"role":"tool","content":"r"}]}`),
		},
		{
			name:  "chat_new_turn",
			proto: wire.Chat,
			body:  []byte(`{"model":"m","messages":[{"role":"user","content":"q"},{"role":"assistant","content":"a"},{"role":"user","content":"q2"}]}`),
		},
		{
			name:  "responses_string",
			proto: wire.Responses,
			body:  []byte(`{"model":"m","input":"hello"}`),
		},
		{
			name:  "responses_tool_output",
			proto: wire.Responses,
			body:  []byte(`{"model":"m","input":[{"role":"user","content":"hi"},{"type":"function_call_output","call_id":"c1","output":"ok"}]}`),
		},
		{
			name:  "no_user_message",
			proto: wire.Anthropic,
			body:  []byte(`{"model":"m","messages":[{"role":"system","content":"sys"}]}`),
		},
	}

	headerSets := []http.Header{
		nil,
		{"X-Session-Id": []string{"   "}},
		{"X-Claude-Code-Session-Id": []string{"ses_1"}},
		{"X-Session-Id": []string{"   "}, "X-Opencode-Session": []string{"oc_9"}},
	}
	affinityModes := []string{"", route.AffinityOff, route.AffinitySession, route.AffinityTurn, route.AffinityAuto, route.AffinityStrict}
	strategies := []string{route.StrategyOrder, route.StrategyRotate, route.StrategyWeighted}
	callers := []ModelCaller{
		{InstanceID: "ins_eq"},
		{VirtualKeyID: "mvk_eq"},
	}

	allCands := []route.Candidate{
		{Member: 0, ProviderID: "mgw_1", AccountID: "mga_a", BackendModel: "m", Weight: 1},
		{Member: 1, ProviderID: "mgw_2", AccountID: "mga_b", BackendModel: "m", Weight: 1},
		{Member: 2, ProviderID: "mgw_3", AccountID: "mga_c", BackendModel: "m", Weight: 1},
	}

	for _, b := range bodies {
		for _, hdr := range headerSets {
			for _, rawMode := range affinityModes {
				for _, strategy := range strategies {
					for _, candCount := range []int{1, 3} {
						for _, continuation := range []bool{false, true} {
							for _, contentRouting := range []bool{false, true} {
								for _, caller := range callers {
									cands := allCands[:candCount]
									mode := effectiveAffinityMode(rawMode)

									// Reference eager computation (pre-optimization behavior).
									eagerPrefix := translate.PrefixHash(b.proto, b.body)
									eagerTurn := translate.IsNewUserTurn(b.proto, b.body)
									eagerSticky := ""
									if len(cands) > 1 && !continuation && !contentRouting && mode != route.AffinityOff {
										eagerSticky = route.SessionKey(caller.stickyScope()+"|mrr_1", hdr, eagerPrefix)
									}

									// Optimized fast-path computation.
									fastSticky, fastTurn := resolveStickyAndTurn(stickyPreprocessInput{
										proto:                b.proto,
										body:                 b.body,
										headers:              hdr,
										caller:               caller,
										revisionID:           "mrr_1",
										affinityMode:         mode,
										candCount:            len(cands),
										continuation:         continuation,
										contentRoutingActive: contentRouting,
									})

									if fastSticky != eagerSticky {
										t.Fatalf("%s mode=%q strategy=%q cands=%d cont=%v cr=%v: sticky=%q, want %q",
											b.name, rawMode, strategy, candCount, continuation, contentRouting, fastSticky, eagerSticky)
									}

									// Verify identical routing order under cold, warm-cached, and warm-uncached sticky states.
									for _, stickCache := range []int64{-1, 0, 4096} {
										baseTime := fixedClock(time.Unix(1700000000, 0))
										stEager := route.NewRegistry(route.Options{Clock: baseTime}).Tenant("tnt_1")
										stFast := route.NewRegistry(route.Options{Clock: baseTime}).Tenant("tnt_1")

										if stickCache >= 0 && eagerSticky != "" && len(cands) > 1 {
											stEager.StickWithUsage(eagerSticky, cands[len(cands)-1], stickCache)
											stFast.StickWithUsage(fastSticky, cands[len(cands)-1], stickCache)
										}

										gotEager := stEager.OrderWithPolicy("mrr_1", cands, eagerSticky, route.Policy{
											Strategy:      strategy,
											AffinityMode:  mode,
											RequestTokens: int64(len(b.body) / 4),
											IsNewUserTurn: eagerTurn,
										})
										gotFast := stFast.OrderWithPolicy("mrr_1", cands, fastSticky, route.Policy{
											Strategy:      strategy,
											AffinityMode:  mode,
											RequestTokens: int64(len(b.body) / 4),
											IsNewUserTurn: fastTurn,
										})
										if !slices.Equal(gotFast, gotEager) {
											t.Fatalf("%s mode=%q strategy=%q cands=%d cache=%d: order mismatch\nfast:  %+v\neager: %+v",
												b.name, rawMode, strategy, candCount, stickCache, gotFast, gotEager)
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

func BenchmarkModelGatewayPreprocessSticky(b *testing.B) {
	payload := buildLargeAnthropicBody(100, 5*1024, true)
	caller := ModelCaller{InstanceID: "ins_bench"}
	sessHeader := http.Header{"X-Claude-Code-Session-Id": []string{"ses_bench_42"}}

	b.Run("BaselineEager_SingleCandidate", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			prefixHash := translate.PrefixHash(wire.Anthropic, payload)
			_ = translate.IsNewUserTurn(wire.Anthropic, payload)
			_ = prefixHash
		}
	})

	b.Run("FastPath_SingleCandidate", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			sticky, turn := resolveStickyAndTurn(stickyPreprocessInput{
				proto:        wire.Anthropic,
				body:         payload,
				caller:       caller,
				revisionID:   "mrr_1",
				affinityMode: route.AffinitySession,
				candCount:    1,
			})
			if sticky != "" || turn {
				b.Fatalf("unexpected result: %q %v", sticky, turn)
			}
		}
	})

	b.Run("FastPath_AffinityOff", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			sticky, turn := resolveStickyAndTurn(stickyPreprocessInput{
				proto:        wire.Anthropic,
				body:         payload,
				caller:       caller,
				revisionID:   "mrr_1",
				affinityMode: route.AffinityOff,
				candCount:    3,
			})
			if sticky != "" || turn {
				b.Fatalf("unexpected result: %q %v", sticky, turn)
			}
		}
	})

	b.Run("FastPath_SessionWithHeader", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			sticky, turn := resolveStickyAndTurn(stickyPreprocessInput{
				proto:        wire.Anthropic,
				body:         payload,
				headers:      sessHeader,
				caller:       caller,
				revisionID:   "mrr_1",
				affinityMode: route.AffinitySession,
				candCount:    3,
			})
			if sticky == "" || turn {
				b.Fatalf("unexpected result: %q %v", sticky, turn)
			}
		}
	})

	b.Run("FastPath_SessionBodyFallback", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			sticky, turn := resolveStickyAndTurn(stickyPreprocessInput{
				proto:        wire.Anthropic,
				body:         payload,
				caller:       caller,
				revisionID:   "mrr_1",
				affinityMode: route.AffinitySession,
				candCount:    3,
			})
			if sticky == "" || turn {
				b.Fatalf("unexpected result: %q %v", sticky, turn)
			}
		}
	})

	b.Run("FastPath_TurnWithHeader", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			sticky, turn := resolveStickyAndTurn(stickyPreprocessInput{
				proto:        wire.Anthropic,
				body:         payload,
				headers:      sessHeader,
				caller:       caller,
				revisionID:   "mrr_1",
				affinityMode: route.AffinityTurn,
				candCount:    3,
			})
			if sticky == "" || turn {
				b.Fatalf("unexpected result: %q %v", sticky, turn)
			}
		}
	})
}
