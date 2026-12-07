package sub2api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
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

type env struct {
	fake *sub2apitest.Server
	conn *connector.Connector
	logs *bytes.Buffer
	base *url.URL
}

func newEnv(t *testing.T) *env {
	t.Helper()
	fake := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{inferenceKey}, AdminKey: adminKey, Models: []string{backendModel}})
	logs := &bytes.Buffer{}
	conn := sub2api.New(connector.Options{Logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL)
	t.Cleanup(func() {
		for _, r := range fake.Requests() {
			if strings.HasPrefix(r.Path, "/api/") || strings.Contains(r.Authorization+r.XAPIKey, adminKey) ||
				r.Path == "/v1/usage" || r.Path == "/v1/sub2api/billing" {
				t.Errorf("the connector used the management or usage channel: %+v", r)
			}
		}
	})
	return &env{fake: fake, conn: conn, logs: logs, base: base}
}

func (e *env) upstream(proto wire.Protocol, key string) modelgateway.Upstream {
	return modelgateway.Upstream{BaseURL: e.base, Protocol: proto, Model: backendModel, Credential: modelgateway.Credential{Header: "x-api-key", Value: key}}
}

var bodies = map[wire.Protocol]string{
	wire.Anthropic: `{"model":"slug","max_tokens":64,"system":"SECRET_SYSTEM","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`,
	wire.Chat:      `{"model":"slug","messages":[{"role":"system","content":"SECRET_SYSTEM"},{"role":"user","content":"SECRET_PROMPT"}]}`,
	wire.Responses: `{"model":"slug","instructions":"SECRET_SYSTEM","input":"SECRET_PROMPT"}`,
}

func body(proto wire.Protocol, stream bool) []byte {
	b := bodies[proto]
	if stream {
		b = strings.Replace(b, `{"model":"slug"`, `{"model":"slug","stream":true`, 1)
	}
	return []byte(b)
}

func (e *env) call(ctx context.Context, t *testing.T, client, upstream wire.Protocol, stream bool, key string) (*httptest.ResponseRecorder, modelgateway.CallResult, error) {
	t.Helper()
	b := body(client, stream)
	meta, err := meter.ReadRequestMeta(b)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	res, err := e.conn.Call(ctx, modelgateway.CallRequest{
		Upstream: e.upstream(upstream, key), Protocol: client, Path: path(client), Header: http.Header{
			"X-Api-Key": {"og-ph-placeholder"}, "Authorization": {"Bearer og-ph-placeholder"}, "Cookie": {"SECRET_COOKIE"},
		},
		Body: b, Meta: meta, RequestID: "lrq_FAKE", AttemptID: "lat_FAKE",
	}, w)
	return w, res, err
}

func path(p wire.Protocol) string {
	return map[wire.Protocol]string{wire.Anthropic: "v1/messages", wire.Chat: "v1/chat/completions", wire.Responses: "v1/responses"}[p]
}

func (e *env) assertNoLeak(t *testing.T, values ...any) {
	t.Helper()
	all := e.logs.String()
	for _, v := range values {
		all += fmt.Sprintf("%#v %+v %v", v, v, v)
	}
	for _, s := range []string{"SECRET_", inferenceKey, adminKey, "og-ph-"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into logs, results or errors:\n%s", s, all)
		}
	}
}

func TestManifest(t *testing.T) {
	m := sub2api.New(connector.Options{}).Manifest()
	if m.PluginKey != "sub2api" || m.Version != "1.2.2" || m.Kind != modelgateway.KindExternalConnector || m.ConnectionMode != modelgateway.ConnectionExternalService ||
		m.ContractVersion != modelgateway.ContractVersion || len(m.SupportedProtocols) != 3 ||
		strings.Join(m.BackendVersions, ",") != "0.2.16" ||
		strings.Join(m.CredentialPurposes, ",") != "backend_inference,backend_management" ||
		strings.Join(m.Capabilities, ",") != "inference,health,models,quota.read,usage.read,pricing.read,usage.reconcile,accounts.read,routes.read" {
		t.Fatalf("manifest %+v", m)
	}
	for _, c := range m.Capabilities {
		if got := m.CapabilityStatus(c); got != modelgateway.CapabilitySupported {
			t.Errorf("%s: %s", c, got)
		}
	}
	for _, c := range []string{modelgateway.CapabilityQuotaRead, modelgateway.CapabilityUsageRead, modelgateway.CapabilityPricingRead} {
		if m.CapabilityTiers[c] != modelgateway.TierInference {
			t.Errorf("%s tier %q", c, m.CapabilityTiers[c])
		}
	}
	if len(m.OptionalCapabilities) != 1 {
		t.Fatalf("optional capabilities %v", m.OptionalCapabilities)
	}
	for _, c := range append(m.OptionalCapabilities, modelgateway.CapabilityOAuth, modelgateway.CapabilityTokensIssue, "accounts.write") {
		if got := m.CapabilityStatus(c); got != modelgateway.CapabilityUnsupported {
			t.Errorf("%s: %s, want unsupported", c, got)
		}
	}
	for _, c := range m.OptionalCapabilities {
		if m.CapabilityTiers[c] != modelgateway.TierDedicated {
			t.Errorf("%s tier %q, want dedicated", c, m.CapabilityTiers[c])
		}
	}
	for _, c := range []string{modelgateway.CapabilityOAuth, modelgateway.CapabilityTokensIssue} {
		if _, ok := m.CapabilityTiers[c]; ok {
			t.Errorf("Sub2API 0.2.16 offers no %s", c)
		}
	}
	if _, err := json.Marshal(m); err != nil {
		t.Fatal(err)
	}
}

func TestCallProtocols(t *testing.T) {
	cases := []struct {
		proto  wire.Protocol
		stream bool
		end    string
		usage  meter.Usage
	}{
		{wire.Anthropic, true, "message_stop", meter.Usage{Input: 37, Output: 11, CacheRead: 6, CacheWrite: 3, ResponseID: "msg_S2AFAKE"}},
		{wire.Anthropic, false, `"end_turn"`, meter.Usage{Input: 19, Output: 5, ResponseID: "msg_S2AFAKE"}},
		{wire.Chat, true, "[DONE]", meter.Usage{Input: 15, Output: 6, CacheRead: 9, ResponseID: "chatcmpl-S2AFAKE"}},
		{wire.Chat, false, `"stop"`, meter.Usage{Input: 17, Output: 3, ResponseID: "chatcmpl-S2AFAKE"}},
		{wire.Responses, true, "response.completed", meter.Usage{Input: 38, Output: 7, CacheRead: 5, ResponseID: "resp_S2AFAKE"}},
		{wire.Responses, false, `"completed"`, meter.Usage{Input: 18, Output: 4, ResponseID: "resp_S2AFAKE"}},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s stream=%v", tc.proto, tc.stream), func(t *testing.T) {
			e := newEnv(t)
			w, res, err := e.call(context.Background(), t, tc.proto, tc.proto, tc.stream, inferenceKey)
			if err != nil || res.StatusCode != http.StatusOK || !res.Wrote || !res.Complete || res.StreamFailed {
				t.Fatalf("call: %+v %v", res, err)
			}
			if !strings.Contains(w.Body.String(), "SECRET_ANSWER_TEXT") || !strings.Contains(w.Body.String(), tc.end) {
				t.Fatalf("reply %s", w.Body.String())
			}
			if tc.proto == wire.Anthropic && tc.stream && !strings.Contains(w.Body.String(), `"ping"`) {
				t.Fatalf("ping event not forwarded: %s", w.Body.String())
			}
			u := res.Usage
			u.Served, u.Stop, u.Reasoning = "", "", 0
			if u != tc.usage || res.Usage.Served != backendModel {
				t.Fatalf("usage %+v, want %+v", res.Usage, tc.usage)
			}
			reqs := e.fake.Requests()
			if len(reqs) != 1 {
				t.Fatalf("requests %+v", reqs)
			}
			r := reqs[0]
			if r.Path != "/"+path(tc.proto) || r.Query != "" || r.Authorization != "Bearer "+inferenceKey || r.XAPIKey != "" ||
				r.Model != backendModel || r.Stream != tc.stream || r.RequestID != "lrq_FAKE" || r.AttemptID != "lat_FAKE" ||
				!strings.HasPrefix(r.UserAgent, "opengent-model-gateway-connector/sub2api/") {
				t.Fatalf("backend saw %+v", r)
			}
			if !bytes.Contains(r.Body, []byte("SECRET_PROMPT")) {
				t.Fatal("the prompt must reach the backend")
			}
			if res.BackendTraceID != sub2apitest.ClientRequestID(1) {
				t.Fatalf("backend trace ID %q", res.BackendTraceID)
			}
			e.assertNoLeak(t, res)
		})
	}
}

func TestCallTranslated(t *testing.T) {
	for _, stream := range []bool{true, false} {
		e := newEnv(t)
		w, res, err := e.call(context.Background(), t, wire.Chat, wire.Anthropic, stream, inferenceKey)
		if err != nil || !res.Wrote || !strings.Contains(w.Body.String(), "SECRET_ANSWER_TEXT") {
			t.Fatalf("stream=%v: %+v %v %s", stream, res, err, w.Body.String())
		}
		if stream != strings.Contains(w.Body.String(), "[DONE]") || strings.Contains(w.Body.String(), "ping") {
			t.Fatalf("stream=%v reply %s", stream, w.Body.String())
		}
		r := e.fake.Requests()[0]
		if r.Path != "/v1/messages" || r.Authorization != "Bearer "+inferenceKey || !r.Stream {
			t.Fatalf("backend saw %+v", r)
		}
		if res.Usage.Input != 37 || res.Usage.Output != 11 {
			t.Fatalf("usage %+v", res.Usage)
		}
		e.assertNoLeak(t, res)
	}
}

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
				e := newEnv(t)
				if tc.fail != nil {
					e.fake.Fail(backendModel, *tc.fail)
				}
				key := inferenceKey
				if tc.fail == nil && tc.model == "" {
					key = tc.key
				}
				b := body(proto, true)
				meta, _ := meter.ReadRequestMeta(b)
				up := e.upstream(proto, key)
				if tc.model != "" {
					up.Model = tc.model
				}
				w := httptest.NewRecorder()
				res, err := e.conn.Call(context.Background(), modelgateway.CallRequest{Upstream: up, Protocol: proto, Path: path(proto), Body: b, Meta: meta}, w)
				var me *modelgateway.Error
				if !errors.As(err, &me) || me.Class != tc.class || me.StatusCode != tc.status || me.RetryAfter != tc.retryAfter {
					t.Fatalf("err %#v, want %s %d %s", err, tc.class, tc.status, tc.retryAfter)
				}
				if res.Wrote || w.Body.Len() != 0 {
					t.Fatalf("a failure before the first byte wrote %q", w.Body.String())
				}
				if tc.class.Retryable() != (tc.class != modelgateway.ErrorBadRequest) {
					t.Fatalf("%s retryable=%v", tc.class, tc.class.Retryable())
				}
				e.assertNoLeak(t, res, err, err.Error())
			})
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestCallStreamFailures(t *testing.T) {
	failures := []sub2apitest.Failure{sub2apitest.SlotWaitThenNoAccounts(), {CutAfterFirstEvent: true}, {DropAfterFirstEvent: true}}
	for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses} {
		for _, f := range failures {
			e := newEnv(t)
			e.fake.Fail(backendModel, f)
			_, res, err := e.call(context.Background(), t, proto, proto, true, inferenceKey)
			if modelgateway.Classify(err) != modelgateway.ErrorUpstreamStream || !res.Wrote || (res.Complete && !res.StreamFailed) {
				t.Fatalf("%s %+v: %+v %v", proto, f, res, err)
			}
			e.assertNoLeak(t, res, err)
		}
	}
}

func TestCallStreamEndsWithoutTerminal(t *testing.T) {
	for _, client := range wire.Protocols() {
		for _, upstream := range wire.Protocols() {
			e := newEnv(t)
			e.fake.Fail(backendModel, sub2apitest.Failure{EndWithoutTerminal: true})
			_, res, err := e.call(context.Background(), t, client, upstream, true, inferenceKey)
			want := modelgateway.ErrorClass("")
			if upstream != wire.Chat {
				want = modelgateway.ErrorUpstreamStream
			}
			if modelgateway.Classify(err) != want || !res.Wrote || (upstream != wire.Chat || client == upstream) && res.Complete {
				t.Fatalf("%s<-%s: %+v %v", client, upstream, res, err)
			}
			if upstream == wire.Anthropic && res.Usage.Output == 0 {
				t.Fatalf("%s<-%s: the tokens read were dropped: %+v", client, upstream, res.Usage)
			}
			e.assertNoLeak(t, res, err)
		}
	}
}

func TestCallCancelAndDeadline(t *testing.T) {
	e := newEnv(t)
	e.fake.Fail(backendModel, sub2apitest.Failure{StallAfterFirstEvent: true})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, res, err := e.call(ctx, t, wire.Anthropic, wire.Anthropic, true, inferenceKey)
	if modelgateway.Classify(err) != modelgateway.ErrorClientAborted || !res.Wrote || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel: %+v %v after %s", res, err, time.Since(start))
	}

	e.fake.Fail(backendModel, sub2apitest.Failure{StallBeforeHeaders: true})
	ctx, cancel = context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, res, err = e.call(ctx, t, wire.Responses, wire.Responses, true, inferenceKey)
	if modelgateway.Classify(err) != modelgateway.ErrorUpstreamUnreachable || !errors.Is(err, context.DeadlineExceeded) || res.Wrote {
		t.Fatalf("deadline: %+v %v", res, err)
	}
	e.assertNoLeak(t, res, err)
}

func TestCallUnsupported(t *testing.T) {
	e := newEnv(t)
	w := httptest.NewRecorder()
	up := e.upstream("gemini", inferenceKey)
	_, err := e.conn.Call(context.Background(), modelgateway.CallRequest{Upstream: up, Protocol: "gemini", Path: "v1beta/models/x", Body: []byte(`{}`)}, w)
	if !errors.Is(err, modelgateway.ErrUnsupported) || len(e.fake.Requests()) != 0 {
		t.Fatalf("unsupported protocol: %v, %d requests", err, len(e.fake.Requests()))
	}
	b := body(wire.Chat, false)
	meta, _ := meter.ReadRequestMeta(b)
	_, err = e.conn.Call(context.Background(), modelgateway.CallRequest{
		Upstream: e.upstream(wire.Anthropic, inferenceKey), Protocol: wire.Chat, Path: "v1/chat/completions/x", Body: b, Meta: meta,
	}, w)
	if !errors.Is(err, modelgateway.ErrUnsupported) || len(e.fake.Requests()) != 0 {
		t.Fatalf("untranslatable path: %v", err)
	}
}

func TestHealthAndValidate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.conn.ValidateConnection(ctx, e.upstream("", inferenceKey)); err != nil {
		t.Fatal(err)
	}
	if h, err := e.conn.Health(ctx, e.upstream(wire.Chat, inferenceKey)); err != nil || h.Status != modelgateway.HealthOK || h.CheckedAt.IsZero() {
		t.Fatalf("health %+v %v", h, err)
	}
	for _, r := range e.fake.Requests() {
		if r.Method != http.MethodGet || r.Path != "/v1/models" || r.Authorization != "Bearer "+inferenceKey || r.XAPIKey != "" {
			t.Fatalf("probe %+v", r)
		}
	}
	err := e.conn.ValidateConnection(ctx, e.upstream("", "sk-s2a-WRONG"))
	if modelgateway.Classify(err) != modelgateway.ErrorAuth {
		t.Fatalf("wrong key: %v", err)
	}
	if h, _ := e.conn.Health(ctx, e.upstream("", "sk-s2a-WRONG")); h.Status != modelgateway.HealthDegraded {
		t.Fatalf("wrong key health %+v", h)
	}
	e.fake.Close()
	if h, err := e.conn.Health(ctx, e.upstream("", inferenceKey)); err != nil || h.Status != modelgateway.HealthUnavailable {
		t.Fatalf("down backend %+v %v", h, err)
	}
	e.assertNoLeak(t, err)
}
