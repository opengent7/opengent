package cliproxyapi_test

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
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	inferenceKey  = "sk-cpa-FAKE-INFERENCE-SECRET_KEY"
	managementKey = "mgmt-FAKE-SECRET_MANAGEMENT"
	backendModel  = "claude-backend"
)

type env struct {
	fake *cliproxyapitest.Server
	conn *connector.Connector
	logs *bytes.Buffer
	base *url.URL
}

func newEnv(t *testing.T) *env {
	t.Helper()
	fake := cliproxyapitest.New(t, cliproxyapitest.Options{
		InferenceKeys: []string{inferenceKey}, ManagementKey: managementKey, Models: []string{backendModel},
	})
	logs := &bytes.Buffer{}
	conn := cliproxyapi.New(connector.Options{Logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL)
	t.Cleanup(func() {
		for _, r := range fake.Requests() {
			if strings.Contains(r.Path, "management") || strings.Contains(r.Authorization, managementKey) {
				t.Errorf("the connector used the management channel: %+v", r)
			}
		}
	})
	return &env{fake: fake, conn: conn, logs: logs, base: base}
}

func (e *env) upstream(proto wire.Protocol, key string) modelgateway.Upstream {
	// the Host's header choice is ignored: CLIProxyAPI takes the inference key as a Bearer token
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

// assertNoLeak checks that no content marker and no key reached the logs, the result or the error.
func (e *env) assertNoLeak(t *testing.T, values ...any) {
	t.Helper()
	all := e.logs.String()
	for _, v := range values {
		all += fmt.Sprintf("%#v %+v %v", v, v, v)
	}
	for _, s := range []string{"SECRET_", inferenceKey, managementKey, "og-ph-"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into logs, results or errors:\n%s", s, all)
		}
	}
}

func TestManifest(t *testing.T) {
	m := cliproxyapi.New(connector.Options{}).Manifest()
	if m.PluginKey != "cliproxyapi" || m.Kind != modelgateway.KindExternalConnector || m.ConnectionMode != modelgateway.ConnectionExternalService ||
		m.ContractVersion != modelgateway.ContractVersion || len(m.SupportedProtocols) != 3 ||
		strings.Join(m.BackendVersions, ",") != "v8.0.36" ||
		strings.Join(m.CredentialPurposes, ",") != "backend_inference,backend_management" {
		t.Fatalf("manifest %+v", m)
	}
	for c, want := range map[string]string{
		modelgateway.CapabilityInference: modelgateway.CapabilitySupported, modelgateway.CapabilityHealth: modelgateway.CapabilitySupported,
		modelgateway.CapabilityModels: modelgateway.CapabilitySupported, modelgateway.CapabilityAccountsRead: modelgateway.CapabilitySupported,
		modelgateway.CapabilityOAuth: modelgateway.CapabilityUnsupported, modelgateway.CapabilityUsageRead: modelgateway.CapabilitySupported,
		modelgateway.CapabilityQuotaRead: modelgateway.CapabilitySupported, modelgateway.CapabilityTokensIssue: modelgateway.CapabilitySupported,
		"accounts.write": modelgateway.CapabilityUnsupported,
	} {
		if got := m.CapabilityStatus(c); got != want {
			t.Errorf("%s: %s, want %s", c, got, want)
		}
	}
	// one global management key: every management capability is dedicated; pricing, reconciliation and routes are not offered
	if m.Version != "1.3.2" || len(m.CapabilityTiers) != 5 || len(m.OptionalCapabilities) != 1 ||
		// OpenAI-compatible upstreams get Chat Completions: no stored Responses to continue (real upstream, 2026-10-25)
		m.CapabilityStatus(modelgateway.CapabilityResponsesContinuation) != modelgateway.CapabilityUnsupported {
		t.Fatalf("version %s tiers %v optional %v", m.Version, m.CapabilityTiers, m.OptionalCapabilities)
	}
	for c, tier := range m.CapabilityTiers {
		if tier != modelgateway.TierDedicated {
			t.Errorf("%s tier %s", c, tier)
		}
	}
	for _, c := range []string{modelgateway.CapabilityPricingRead, modelgateway.CapabilityUsageReconcile, modelgateway.CapabilityRoutesRead, modelgateway.CapabilityRoutesWrite} {
		if _, ok := m.CapabilityTiers[c]; ok {
			t.Errorf("CLIProxyAPI offers no %s", c)
		}
	}
	if _, err := json.Marshal(m); err != nil {
		t.Fatal(err)
	}
}

// TestCallProtocols 覆盖三种协议的流式与非流式：请求发到对应的推理路径，推理 Key 只以 Bearer 发出（不发客户端的占位
// 凭据、Cookie 与 X-Api-Key），model 改写为后端模型，带请求与尝试的关联头；答复原样到达客户端，用量由 meter 提取。
func TestCallProtocols(t *testing.T) {
	cases := []struct {
		proto  wire.Protocol
		stream bool
		end    string
		usage  meter.Usage
	}{
		{wire.Anthropic, true, "message_stop", meter.Usage{Input: 31, Output: 9, CacheRead: 4, CacheWrite: 2, ResponseID: "msg_CPAFAKE"}},
		{wire.Anthropic, false, `"end_turn"`, meter.Usage{Input: 13, Output: 5, ResponseID: "msg_CPAFAKE"}},
		{wire.Chat, true, "[DONE]", meter.Usage{Input: 14, Output: 5, CacheRead: 7, ResponseID: "chatcmpl-CPAFAKE"}},
		{wire.Chat, false, `"stop"`, meter.Usage{Input: 11, Output: 3, ResponseID: "chatcmpl-CPAFAKE"}},
		{wire.Responses, true, "response.completed", meter.Usage{Input: 33, Output: 6, CacheRead: 8, ResponseID: "resp_CPAFAKE"}},
		{wire.Responses, false, `"completed"`, meter.Usage{Input: 12, Output: 4, ResponseID: "resp_CPAFAKE"}},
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
			if r.Path != "/"+path(tc.proto) || r.Authorization != "Bearer "+inferenceKey || r.XAPIKey != "" || r.Model != backendModel ||
				r.Stream != tc.stream || r.RequestID != "lrq_FAKE" || r.AttemptID != "lat_FAKE" ||
				!strings.HasPrefix(r.UserAgent, "opengent-model-gateway-connector/cliproxyapi/") {
				t.Fatalf("backend saw %+v", r)
			}
			if !bytes.Contains(r.Body, []byte("SECRET_PROMPT")) {
				t.Fatal("the prompt must reach the backend")
			}
			e.assertNoLeak(t, res)
		})
	}
}

// TestCallTranslated 覆盖成员协议与客户端协议不同：connector 按成员协议调用后端，正文转换在 translate 中完成。
func TestCallTranslated(t *testing.T) {
	for _, stream := range []bool{true, false} {
		e := newEnv(t)
		w, res, err := e.call(context.Background(), t, wire.Chat, wire.Anthropic, stream, inferenceKey)
		if err != nil || !res.Wrote || !strings.Contains(w.Body.String(), "SECRET_ANSWER_TEXT") {
			t.Fatalf("stream=%v: %+v %v %s", stream, res, err, w.Body.String())
		}
		if stream != strings.Contains(w.Body.String(), "[DONE]") {
			t.Fatalf("stream=%v reply %s", stream, w.Body.String())
		}
		r := e.fake.Requests()[0]
		if r.Path != "/v1/messages" || r.Authorization != "Bearer "+inferenceKey || !r.Stream {
			t.Fatalf("backend saw %+v", r)
		}
		if res.Usage.Input != 31 || res.Usage.Output != 9 {
			t.Fatalf("usage %+v", res.Usage)
		}
		e.assertNoLeak(t, res)
	}
}

// TestCallErrors 覆盖 CLIProxyAPI 的错误回复到错误类别的映射：首字节之前失败时什么都不写，错误不带正文与 Key。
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
			e := newEnv(t)
			if tc.fail != nil {
				e.fake.Fail(backendModel, *tc.fail)
			}
			key := inferenceKey
			if tc.fail == nil && tc.model == "" {
				key = tc.key
			}
			b := body(wire.Anthropic, true)
			meta, _ := meter.ReadRequestMeta(b)
			up := e.upstream(wire.Anthropic, key)
			if tc.model != "" {
				up.Model = tc.model
			}
			w := httptest.NewRecorder()
			res, err := e.conn.Call(context.Background(), modelgateway.CallRequest{Upstream: up, Protocol: wire.Anthropic, Path: "v1/messages", Body: b, Meta: meta}, w)
			var me *modelgateway.Error
			if !errors.As(err, &me) || me.Class != tc.class || me.StatusCode != tc.status || me.RetryAfter != tc.retryAfter {
				t.Fatalf("err %#v, want %s %d %s", err, tc.class, tc.status, tc.retryAfter)
			}
			if res.Wrote || w.Body.Len() != 0 {
				t.Fatalf("a failure before the first byte wrote %q", w.Body.String())
			}
			e.assertNoLeak(t, res, err, err.Error())
		})
	}
}

func ptr[T any](v T) *T { return &v }

// TestCallStreamCut 覆盖首字节之后后端中断（CLIProxyAPI 写出的流内错误事件，或连接断开）：已写出、用量不完整、类别
// upstream_stream（Host 不再切换）。流内错误事件的正文只到达客户端。
func TestCallStreamCut(t *testing.T) {
	for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses} {
		for _, f := range []cliproxyapitest.Failure{{CutAfterFirstEvent: true}, {DropAfterFirstEvent: true}} {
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

// TestCallStreamEndsWithoutTerminal 覆盖上游在回答中途正常结束、没有终止事件（不追加错误、不断开连接），同协议与跨协议，
// 按上游协议判断：Anthropic 缺 message_stop、Responses 缺 response.completed 为流中断（upstream_stream，已写出，Host 不再
// 切换；已读到的用量为 partial，Complete=false）；Chat 缺 [DONE] 保持现状（已知限制）：同协议直通是没有完整结束的成功回复，
// 跨协议时 finish_reason 已结束回复。错误、结果与日志中都没有正文。
func TestCallStreamEndsWithoutTerminal(t *testing.T) {
	for _, client := range wire.Protocols() {
		for _, upstream := range wire.Protocols() {
			e := newEnv(t)
			e.fake.Fail(backendModel, cliproxyapitest.Failure{EndWithoutTerminal: true})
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

// TestCallCancelAndDeadline 覆盖客户端取消（流已开始，尽快返回 client_aborted）与期限（后端未回任何字节，upstream_unreachable，
// Host 可以换下一个候选）。
func TestCallCancelAndDeadline(t *testing.T) {
	e := newEnv(t)
	e.fake.Fail(backendModel, cliproxyapitest.Failure{StallAfterFirstEvent: true})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, res, err := e.call(ctx, t, wire.Anthropic, wire.Anthropic, true, inferenceKey)
	if modelgateway.Classify(err) != modelgateway.ErrorClientAborted || !res.Wrote || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel: %+v %v after %s", res, err, time.Since(start))
	}

	e.fake.Fail(backendModel, cliproxyapitest.Failure{StallBeforeHeaders: true})
	ctx, cancel = context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, res, err = e.call(ctx, t, wire.Anthropic, wire.Anthropic, true, inferenceKey)
	if modelgateway.Classify(err) != modelgateway.ErrorUpstreamUnreachable || !errors.Is(err, context.DeadlineExceeded) || res.Wrote {
		t.Fatalf("deadline: %+v %v", res, err)
	}
	e.assertNoLeak(t, res, err)
}

// TestCallUnsupported 覆盖后端未验证的协议与连接配置错误：返回 unsupported，不发请求。
func TestCallUnsupported(t *testing.T) {
	e := newEnv(t)
	w := httptest.NewRecorder()
	up := e.upstream("gemini", inferenceKey)
	_, err := e.conn.Call(context.Background(), modelgateway.CallRequest{Upstream: up, Protocol: "gemini", Path: "v1beta/models/x", Body: []byte(`{}`)}, w)
	if !errors.Is(err, modelgateway.ErrUnsupported) || len(e.fake.Requests()) != 0 {
		t.Fatalf("unsupported protocol: %v, %d requests", err, len(e.fake.Requests()))
	}
	// count_tokens is not translated across protocols
	b := body(wire.Chat, false)
	meta, _ := meter.ReadRequestMeta(b)
	_, err = e.conn.Call(context.Background(), modelgateway.CallRequest{
		Upstream: e.upstream(wire.Anthropic, inferenceKey), Protocol: wire.Chat, Path: "v1/chat/completions/x", Body: b, Meta: meta,
	}, w)
	if !errors.Is(err, modelgateway.ErrUnsupported) || len(e.fake.Requests()) != 0 {
		t.Fatalf("untranslatable path: %v", err)
	}
}

// TestHealthAndValidate 覆盖 ValidateConnection / Health：用推理 Key 读取 /v1/models（不用管理通道）。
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
		if r.Method != http.MethodGet || r.Path != "/v1/models" || r.Authorization != "Bearer "+inferenceKey {
			t.Fatalf("probe %+v", r)
		}
	}
	err := e.conn.ValidateConnection(ctx, e.upstream("", "sk-cpa-WRONG"))
	if modelgateway.Classify(err) != modelgateway.ErrorAuth {
		t.Fatalf("wrong key: %v", err)
	}
	if h, _ := e.conn.Health(ctx, e.upstream("", "sk-cpa-WRONG")); h.Status != modelgateway.HealthDegraded {
		t.Fatalf("wrong key health %+v", h)
	}
	e.fake.Close()
	if h, err := e.conn.Health(ctx, e.upstream("", inferenceKey)); err != nil || h.Status != modelgateway.HealthUnavailable {
		t.Fatalf("down backend %+v %v", h, err)
	}
	e.assertNoLeak(t, err)
}
