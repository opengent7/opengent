package sub2api_test

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/conntest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	inferenceKey = "sk-s2a-FAKE-INFERENCE-SECRET_KEY"
	adminKey     = "admin-FAKE-SECRET_ADMIN"
	backendModel = "claude-backend"
)

func newEnv(t *testing.T) (*sub2apitest.Server, conntest.Harness) {
	t.Helper()
	fake := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{inferenceKey}, AdminKey: adminKey, Models: []string{backendModel}})
	logs, logger := conntest.NewLogger()
	conn := sub2api.New(connector.Options{Logger: logger})
	base, _ := url.Parse(fake.URL)
	t.Cleanup(func() {
		for _, r := range fake.Requests() {
			if strings.HasPrefix(r.Path, "/api/") || strings.Contains(r.Authorization+r.XAPIKey, adminKey) ||
				r.Path == "/v1/usage" || r.Path == "/v1/sub2api/billing" {
				t.Errorf("the connector used the management or usage channel: %+v", r)
			}
		}
	})
	return fake, conntest.Harness{
		Env:      &conntest.Env{Conn: conn, Logs: logs, Base: base, Model: backendModel, Secrets: []string{inferenceKey, adminKey}},
		Requests: fake.Requests,
		Fail: func(model string, f conntest.StreamFailure) {
			fake.Fail(model, sub2apitest.Failure{
				EndWithoutTerminal: f.EndWithoutTerminal, StallAfterFirstEvent: f.StallAfterFirstEvent, StallBeforeHeaders: f.StallBeforeHeaders,
			})
		},
		Close: fake.Close,
	}
}

var s2aContract = conntest.Contract{
	New:                   func(t *testing.T) conntest.Harness { _, h := newEnv(t); return h },
	PluginKey:             "sub2api",
	InferenceKey:          inferenceKey,
	WrongKey:              "sk-s2a-WRONG",
	BackendModel:          backendModel,
	TranslatedInput:       37,
	TranslatedOutput:      11,
	CheckPing:             true,
	ExpectTraceID:         sub2apitest.ClientRequestID,
	StallBeforeHeadersPto: wire.Responses,
	ProtocolCases: []conntest.ProtocolCase{
		{Proto: wire.Anthropic, Stream: true, End: "message_stop", Usage: meter.Usage{Input: 37, Output: 11, CacheRead: 6, CacheWrite: 3, ResponseID: "msg_S2AFAKE"}},
		{Proto: wire.Anthropic, Stream: false, End: `"end_turn"`, Usage: meter.Usage{Input: 19, Output: 5, ResponseID: "msg_S2AFAKE"}},
		{Proto: wire.Chat, Stream: true, End: "[DONE]", Usage: meter.Usage{Input: 15, Output: 6, CacheRead: 9, ResponseID: "chatcmpl-S2AFAKE"}},
		{Proto: wire.Chat, Stream: false, End: `"stop"`, Usage: meter.Usage{Input: 17, Output: 3, ResponseID: "chatcmpl-S2AFAKE"}},
		{Proto: wire.Responses, Stream: true, End: "response.completed", Usage: meter.Usage{Input: 38, Output: 7, CacheRead: 5, ResponseID: "resp_S2AFAKE"}},
		{Proto: wire.Responses, Stream: false, End: `"completed"`, Usage: meter.Usage{Input: 18, Output: 4, ResponseID: "resp_S2AFAKE"}},
	},
}

func TestCallProtocols(t *testing.T)                 { s2aContract.RunCallProtocols(t) }
func TestCallTranslated(t *testing.T)                { s2aContract.RunCallTranslated(t) }
func TestCallStreamEndsWithoutTerminal(t *testing.T) { s2aContract.RunStreamEndsWithoutTerminal(t) }
func TestCallCancelAndDeadline(t *testing.T)         { s2aContract.RunCancelAndDeadline(t) }
func TestCallUnsupported(t *testing.T)               { s2aContract.RunUnsupported(t) }
func TestHealthAndValidate(t *testing.T)             { s2aContract.RunHealthAndValidate(t) }

func TestCallErrors(t *testing.T) {
	cases := []struct {
		name       string
		fail       *sub2apitest.Failure
		key, model string
		class      modelgateway.ErrorClass
		status     int
		retryAfter time.Duration
	}{
		{name: "invalid inference key", key: "sk-s2a-WRONG", class: modelgateway.ErrorAuth, status: 401},
		{name: "missing inference key", key: "", class: modelgateway.ErrorAuth},
		{name: "key disabled", fail: ptr(sub2apitest.KeyDisabled()), class: modelgateway.ErrorAuth, status: 401},
		{name: "insufficient balance", fail: ptr(sub2apitest.InsufficientBalance()), class: modelgateway.ErrorAuth, status: 403},
		{name: "key quota exhausted", fail: ptr(sub2apitest.KeyQuotaExhausted()), class: modelgateway.ErrorRateLimited, status: 429},
		{name: "subscription window", fail: ptr(sub2apitest.WindowRateLimited("40")), class: modelgateway.ErrorRateLimited, status: 429, retryAfter: 40 * time.Second},
		{name: "upstream rate limited", fail: ptr(sub2apitest.UpstreamRateLimited("9")), class: modelgateway.ErrorRateLimited, status: 429, retryAfter: 9 * time.Second},
		{name: "no available accounts", fail: ptr(sub2apitest.NoAvailableAccounts()), class: modelgateway.ErrorUpstreamHTTP, status: 503},
		{name: "upstream failed", fail: ptr(sub2apitest.UpstreamFailed()), class: modelgateway.ErrorUpstreamHTTP, status: 502},
		{name: "model not in the group", model: "not-in-group", class: modelgateway.ErrorBadRequest, status: 404},
	}
	for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s %s", proto, tc.name), func(t *testing.T) {
				fake, h := newEnv(t)
				if tc.fail != nil {
					fake.Fail(backendModel, *tc.fail)
				}
				key := inferenceKey
				if tc.fail == nil && tc.model == "" {
					key = tc.key
				}
				conntest.AssertErrorCall(t, h, proto, key, tc.model, tc.class, tc.status, tc.retryAfter, true, nil)
			})
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestCallStreamFailures(t *testing.T) {
	failures := []sub2apitest.Failure{sub2apitest.SlotWaitThenNoAccounts(), {CutAfterFirstEvent: true}, {DropAfterFirstEvent: true}}
	for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses} {
		for _, f := range failures {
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
