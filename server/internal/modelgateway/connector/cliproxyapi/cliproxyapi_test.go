package cliproxyapi_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/conntest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	inferenceKey  = "sk-cpa-FAKE-INFERENCE-SECRET_KEY"
	managementKey = "mgmt-FAKE-SECRET_MANAGEMENT"
	backendModel  = "claude-backend"
)

func newEnv(t *testing.T) (*cliproxyapitest.Server, conntest.Harness) {
	t.Helper()
	fake := cliproxyapitest.New(t, cliproxyapitest.Options{
		InferenceKeys: []string{inferenceKey}, ManagementKey: managementKey, Models: []string{backendModel},
	})
	logs, logger := conntest.NewLogger()
	conn := cliproxyapi.New(connector.Options{Logger: logger})
	base, _ := url.Parse(fake.URL)
	t.Cleanup(func() {
		for _, r := range fake.Requests() {
			if strings.Contains(r.Path, "management") || strings.Contains(r.Authorization, managementKey) {
				t.Errorf("the connector used the management channel: %+v", r)
			}
		}
	})
	return fake, conntest.Harness{
		Env:      &conntest.Env{Conn: conn, Logs: logs, Base: base, Model: backendModel, Secrets: []string{inferenceKey, managementKey}},
		Requests: fake.Requests,
		Fail: func(model string, f conntest.StreamFailure) {
			fake.Fail(model, cliproxyapitest.Failure{
				EndWithoutTerminal: f.EndWithoutTerminal, StallAfterFirstEvent: f.StallAfterFirstEvent, StallBeforeHeaders: f.StallBeforeHeaders,
			})
		},
		Close: fake.Close,
	}
}

var cpaContract = conntest.Contract{
	New:              func(t *testing.T) conntest.Harness { _, h := newEnv(t); return h },
	PluginKey:        "cliproxyapi",
	InferenceKey:     inferenceKey,
	WrongKey:         "sk-cpa-WRONG",
	BackendModel:     backendModel,
	TranslatedInput:  31,
	TranslatedOutput: 9,
	HealthProtos:     []wire.Protocol{wire.Chat, wire.Gemini},
	ProtocolCases: []conntest.ProtocolCase{
		{Proto: wire.Anthropic, Stream: true, End: "message_stop", Usage: meter.Usage{Input: 31, Output: 9, CacheRead: 4, CacheWrite: 2, ResponseID: "msg_CPAFAKE"}},
		{Proto: wire.Anthropic, Stream: false, End: `"end_turn"`, Usage: meter.Usage{Input: 13, Output: 5, ResponseID: "msg_CPAFAKE"}},
		{Proto: wire.Chat, Stream: true, End: "[DONE]", Usage: meter.Usage{Input: 14, Output: 5, CacheRead: 7, ResponseID: "chatcmpl-CPAFAKE"}},
		{Proto: wire.Chat, Stream: false, End: `"stop"`, Usage: meter.Usage{Input: 11, Output: 3, ResponseID: "chatcmpl-CPAFAKE"}},
		{Proto: wire.Responses, Stream: true, End: "response.completed", Usage: meter.Usage{Input: 33, Output: 6, CacheRead: 8, ResponseID: "resp_CPAFAKE"}},
		{Proto: wire.Responses, Stream: false, End: `"completed"`, Usage: meter.Usage{Input: 12, Output: 4, ResponseID: "resp_CPAFAKE"}},
		{Proto: wire.Gemini, Stream: true, End: `"finishReason":"STOP"`, Usage: meter.Usage{Input: 20, Output: 8, CacheRead: 5, ResponseID: "resp_CPAFAKE"}},
		{Proto: wire.Gemini, Stream: false, End: `"STOP"`, Usage: meter.Usage{Input: 14, Output: 6, ResponseID: "resp_CPAFAKE"}},
	},
}

func TestCallProtocols(t *testing.T)                 { cpaContract.RunCallProtocols(t) }
func TestCallTranslated(t *testing.T)                { cpaContract.RunCallTranslated(t) }
func TestCallStreamEndsWithoutTerminal(t *testing.T) { cpaContract.RunStreamEndsWithoutTerminal(t) }
func TestCallCancelAndDeadline(t *testing.T)         { cpaContract.RunCancelAndDeadline(t) }
func TestCallUnsupported(t *testing.T)               { cpaContract.RunUnsupported(t) }
func TestHealthAndValidate(t *testing.T)             { cpaContract.RunHealthAndValidate(t) }

func TestCallErrors(t *testing.T) {
	cases := []struct {
		name       string
		fail       *cliproxyapitest.Failure
		key, model string
		class      modelgateway.ErrorClass
		status     int
		retryAfter time.Duration
	}{
		{name: "invalid inference key", key: "sk-cpa-WRONG", class: modelgateway.ErrorAuth, status: 401},
		{name: "missing inference key", key: "", class: modelgateway.ErrorAuth},
		{name: "upstream account needs authorization", fail: ptr(cliproxyapitest.UpstreamAuthRequired()), class: modelgateway.ErrorAuth, status: 401},
		{name: "rate limited", fail: ptr(cliproxyapitest.RateLimited("30")), class: modelgateway.ErrorRateLimited, status: 429, retryAfter: 30 * time.Second},
		{name: "no auth available", fail: ptr(cliproxyapitest.NoAuthAvailable()), class: modelgateway.ErrorUpstreamHTTP, status: 500},
		{name: "unknown model", model: "not-registered", class: modelgateway.ErrorBadRequest, status: 404},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, h := newEnv(t)
			if tc.fail != nil {
				fake.Fail(backendModel, *tc.fail)
			}
			key := inferenceKey
			if tc.fail == nil && tc.model == "" {
				key = tc.key
			}
			conntest.AssertErrorCall(t, h, wire.Anthropic, key, tc.model, tc.class, tc.status, tc.retryAfter, false, nil)
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestCallStreamCut(t *testing.T) {
	for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses, wire.Gemini} {
		for _, f := range []cliproxyapitest.Failure{{CutAfterFirstEvent: true}, {DropAfterFirstEvent: true}} {
			fake, h := newEnv(t)
			fake.Fail(backendModel, f)
			_, res, err := h.Env.Call(context.Background(), t, proto, proto, true, inferenceKey)
			if modelgateway.Classify(err) != modelgateway.ErrorUpstreamStream || !res.Wrote || (res.Complete && !res.StreamFailed) {
				t.Fatalf("%s %+v: %+v %v", proto, f, res, err)
			}
			h.Env.AssertNoLeak(t, res, err)
		}
	}
}

func TestUpgradeVersionAcceptance(t *testing.T) {
	ctx := context.Background()
	conn := cliproxyapi.New(connector.Options{})
	for _, ver := range []string{cliproxyapi.BackendVersion, "v8.0.36"} {
		fake := cliproxyapitest.New(t, cliproxyapitest.Options{ManagementKey: managementKey, Version: ver})
		base, _ := url.Parse(fake.URL)
		accts, err := conn.ListAccounts(ctx, modelgateway.ManagementTarget{
			BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: managementKey},
		})
		if err != nil || accts.BackendVersion != ver || len(accts.Warnings) != 0 {
			t.Fatalf("version %s: meta=%+v err=%v", ver, accts.ReportMeta, err)
		}
	}
}
