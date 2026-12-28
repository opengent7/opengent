package conntest

import (
	"bytes"
	"context"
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
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

var requestBodies = map[wire.Protocol]string{
	wire.Anthropic: `{"model":"slug","max_tokens":64,"system":"SECRET_SYSTEM","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`,
	wire.Chat:      `{"model":"slug","messages":[{"role":"system","content":"SECRET_SYSTEM"},{"role":"user","content":"SECRET_PROMPT"}]}`,
	wire.Responses: `{"model":"slug","instructions":"SECRET_SYSTEM","input":"SECRET_PROMPT"}`,
	wire.Gemini:    `{"systemInstruction":{"parts":[{"text":"SECRET_SYSTEM"}]},"contents":[{"role":"user","parts":[{"text":"SECRET_PROMPT"}]}]}`,
}

func RequestBody(proto wire.Protocol, stream bool) []byte {
	b := requestBodies[proto]
	if stream && proto != wire.Gemini {
		b = strings.Replace(b, `{"model":"slug"`, `{"model":"slug","stream":true`, 1)
	}
	return []byte(b)
}

func ProtocolPath(p wire.Protocol) string {
	return ProtocolPathFor(p, false)
}

func ProtocolPathFor(p wire.Protocol, stream bool) string {
	if p == wire.Gemini {
		if stream {
			return "v1beta/models/slug:streamGenerateContent"
		}
		return "v1beta/models/slug:generateContent"
	}
	return map[wire.Protocol]string{wire.Anthropic: "v1/messages", wire.Chat: "v1/chat/completions", wire.Responses: "v1/responses"}[p]
}

func NewLogger() (*bytes.Buffer, *slog.Logger) {
	logs := &bytes.Buffer{}
	return logs, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

type Env struct {
	Conn    *connector.Connector
	Logs    *bytes.Buffer
	Base    *url.URL
	Model   string
	Secrets []string
}

func (e *Env) Upstream(proto wire.Protocol, key string) modelgateway.Upstream {
	return modelgateway.Upstream{
		BaseURL: e.Base, Protocol: proto, Model: e.Model,
		Credential: modelgateway.Credential{Header: "x-api-key", Value: key},
	}
}

func (e *Env) Call(ctx context.Context, t *testing.T, client, upstream wire.Protocol, stream bool, key string) (*httptest.ResponseRecorder, modelgateway.CallResult, error) {
	t.Helper()
	b := RequestBody(client, stream)
	meta, err := meter.ReadRequestMeta(b)
	if err != nil {
		t.Fatal(err)
	}
	query := ""
	if client == wire.Gemini {
		meta.Model = "slug"
		meta.Stream = stream
		if stream {
			query = "alt=sse"
		}
	}
	w := httptest.NewRecorder()
	res, err := e.Conn.Call(ctx, modelgateway.CallRequest{
		Upstream: e.Upstream(upstream, key), Protocol: client, Path: ProtocolPathFor(client, stream), Query: query,
		Header: http.Header{
			"X-Api-Key": {"og-ph-placeholder"}, "Authorization": {"Bearer og-ph-placeholder"}, "Cookie": {"SECRET_COOKIE"},
		},
		Body: b, Meta: meta, RequestID: "lrq_FAKE", AttemptID: "lat_FAKE",
	}, w)
	return w, res, err
}

func (e *Env) AssertNoLeak(t *testing.T, values ...any) {
	t.Helper()
	all := e.Logs.String()
	for _, v := range values {
		all += fmt.Sprintf("%#v %+v %v", v, v, v)
	}
	for _, s := range append([]string{"SECRET_", "og-ph-"}, e.Secrets...) {
		if s != "" && strings.Contains(all, s) {
			t.Fatalf("%q leaked into logs, results or errors:\n%s", s, all)
		}
	}
}

type ProtocolCase struct {
	Proto  wire.Protocol
	Stream bool
	End    string
	Usage  meter.Usage
}

type Harness struct {
	Env      *Env
	Requests func() []Request
	Fail     func(model string, f StreamFailure)
	Close    func()
}

type Contract struct {
	New                   func(t *testing.T) Harness
	PluginKey             string
	InferenceKey          string
	WrongKey              string
	BackendModel          string
	ProtocolCases         []ProtocolCase
	TranslatedInput       int
	TranslatedOutput      int
	CheckPing             bool
	ExpectTraceID         func(n int) string
	CancelStallProto      wire.Protocol
	StallBeforeHeadersPto wire.Protocol
	HealthProtos          []wire.Protocol
	CheckProbeRequest     func(t *testing.T, r Request)
}

func (c Contract) RunCallProtocols(t *testing.T) {
	for _, tc := range c.ProtocolCases {
		t.Run(fmt.Sprintf("%s stream=%v", tc.Proto, tc.Stream), func(t *testing.T) {
			h := c.New(t)
			w, res, err := h.Env.Call(context.Background(), t, tc.Proto, tc.Proto, tc.Stream, c.InferenceKey)
			if err != nil || res.StatusCode != http.StatusOK || !res.Wrote || !res.Complete || res.StreamFailed {
				t.Fatalf("call: %+v %v", res, err)
			}
			if !strings.Contains(w.Body.String(), "SECRET_ANSWER_TEXT") || !strings.Contains(w.Body.String(), tc.End) {
				t.Fatalf("reply %s", w.Body.String())
			}
			if c.CheckPing && tc.Proto == wire.Anthropic && tc.Stream && !strings.Contains(w.Body.String(), `"ping"`) {
				t.Fatalf("ping event not forwarded: %s", w.Body.String())
			}
			u := res.Usage
			u.Served, u.Stop, u.Reasoning = "", "", 0
			if u != tc.Usage || res.Usage.Served != c.BackendModel {
				t.Fatalf("usage %+v, want %+v", res.Usage, tc.Usage)
			}
			reqs := h.Requests()
			if len(reqs) != 1 {
				t.Fatalf("requests %+v", reqs)
			}
			r := reqs[0]
			wantPath := "/" + ProtocolPath(tc.Proto)
			wantQuery := ""
			if tc.Proto == wire.Gemini {
				action := "generateContent"
				if tc.Stream {
					action = "streamGenerateContent"
					wantQuery = "alt=sse"
				}
				wantPath = "/v1beta/models/" + c.BackendModel + ":" + action
			}
			if r.Path != wantPath || r.Query != wantQuery || r.Authorization != "Bearer "+c.InferenceKey || r.XAPIKey != "" ||
				r.Model != c.BackendModel || r.Stream != tc.Stream || r.RequestID != "lrq_FAKE" || r.AttemptID != "lat_FAKE" ||
				!strings.HasPrefix(r.UserAgent, "opengent-model-gateway-connector/"+c.PluginKey+"/") {
				t.Fatalf("backend saw %+v", r)
			}
			if !bytes.Contains(r.Body, []byte("SECRET_PROMPT")) {
				t.Fatal("the prompt must reach the backend")
			}
			if c.ExpectTraceID != nil && res.BackendTraceID != c.ExpectTraceID(1) {
				t.Fatalf("backend trace ID %q, want %q", res.BackendTraceID, c.ExpectTraceID(1))
			}
			h.Env.AssertNoLeak(t, res)
		})
	}
}

func (c Contract) RunCallTranslated(t *testing.T) {
	for _, stream := range []bool{true, false} {
		h := c.New(t)
		w, res, err := h.Env.Call(context.Background(), t, wire.Chat, wire.Anthropic, stream, c.InferenceKey)
		if err != nil || !res.Wrote || !strings.Contains(w.Body.String(), "SECRET_ANSWER_TEXT") {
			t.Fatalf("stream=%v: %+v %v %s", stream, res, err, w.Body.String())
		}
		if stream != strings.Contains(w.Body.String(), "[DONE]") || (c.CheckPing && strings.Contains(w.Body.String(), "ping")) {
			t.Fatalf("stream=%v reply %s", stream, w.Body.String())
		}
		r := h.Requests()[0]
		if r.Path != "/v1/messages" || r.Authorization != "Bearer "+c.InferenceKey || !r.Stream {
			t.Fatalf("backend saw %+v", r)
		}
		if res.Usage.Input != c.TranslatedInput || res.Usage.Output != c.TranslatedOutput {
			t.Fatalf("usage %+v", res.Usage)
		}
		if c.ExpectTraceID != nil && res.BackendTraceID != c.ExpectTraceID(1) {
			t.Fatalf("backend trace ID %q, want %q", res.BackendTraceID, c.ExpectTraceID(1))
		}
		h.Env.AssertNoLeak(t, res)
	}
}

func (c Contract) RunStreamEndsWithoutTerminal(t *testing.T) {
	probe := c.New(t)
	protos := probe.Env.Conn.Manifest().SupportedProtocols
	if len(protos) == 0 {
		protos = []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses}
	}
	probe.Close()
	for _, client := range protos {
		for _, upstream := range protos {
			h := c.New(t)
			h.Fail(c.BackendModel, StreamFailure{EndWithoutTerminal: true})
			_, res, err := h.Env.Call(context.Background(), t, client, upstream, true, c.InferenceKey)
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
			h.Env.AssertNoLeak(t, res, err)
		}
	}
}

func (c Contract) RunCancelAndDeadline(t *testing.T) {
	h := c.New(t)
	h.Fail(c.BackendModel, StreamFailure{StallAfterFirstEvent: true})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	cancelProto := c.CancelStallProto
	if cancelProto == "" {
		cancelProto = wire.Anthropic
	}
	_, res, err := h.Env.Call(ctx, t, cancelProto, cancelProto, true, c.InferenceKey)
	if modelgateway.Classify(err) != modelgateway.ErrorClientAborted || !res.Wrote || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel: %+v %v after %s", res, err, time.Since(start))
	}

	proto := c.StallBeforeHeadersPto
	if proto == "" {
		proto = wire.Anthropic
	}
	h.Fail(c.BackendModel, StreamFailure{StallBeforeHeaders: true})
	ctx, cancel = context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, res, err = h.Env.Call(ctx, t, proto, proto, true, c.InferenceKey)
	if modelgateway.Classify(err) != modelgateway.ErrorUpstreamUnreachable || !errors.Is(err, context.DeadlineExceeded) || res.Wrote {
		t.Fatalf("deadline: %+v %v", res, err)
	}
	h.Env.AssertNoLeak(t, res, err)
}

func (c Contract) RunUnsupported(t *testing.T) {
	h := c.New(t)
	w := httptest.NewRecorder()
	up := h.Env.Upstream("unknown_protocol", c.InferenceKey)
	_, err := h.Env.Conn.Call(context.Background(), modelgateway.CallRequest{Upstream: up, Protocol: "unknown_protocol", Path: "v1/unknown", Body: []byte(`{}`)}, w)
	if !errors.Is(err, modelgateway.ErrUnsupported) || len(h.Requests()) != 0 {
		t.Fatalf("unsupported protocol: %v, %d requests", err, len(h.Requests()))
	}
	b := RequestBody(wire.Chat, false)
	meta, _ := meter.ReadRequestMeta(b)
	_, err = h.Env.Conn.Call(context.Background(), modelgateway.CallRequest{
		Upstream: h.Env.Upstream(wire.Anthropic, c.InferenceKey), Protocol: wire.Chat, Path: "v1/chat/completions/x", Body: b, Meta: meta,
	}, w)
	if !errors.Is(err, modelgateway.ErrUnsupported) || len(h.Requests()) != 0 {
		t.Fatalf("untranslatable path: %v", err)
	}
}

func (c Contract) RunHealthAndValidate(t *testing.T) {
	h := c.New(t)
	ctx := context.Background()
	if err := h.Env.Conn.ValidateConnection(ctx, h.Env.Upstream("", c.InferenceKey)); err != nil {
		t.Fatal(err)
	}
	protos := c.HealthProtos
	if len(protos) == 0 {
		protos = []wire.Protocol{wire.Chat}
	}
	for _, proto := range protos {
		if hl, err := h.Env.Conn.Health(ctx, h.Env.Upstream(proto, c.InferenceKey)); err != nil || hl.Status != modelgateway.HealthOK || hl.CheckedAt.IsZero() {
			t.Fatalf("%s health %+v %v", proto, hl, err)
		}
	}
	for i, r := range h.Requests() {
		wantPath := "/v1/models"
		if i > 0 && i-1 < len(protos) && protos[i-1] == wire.Gemini {
			wantPath = "/v1beta/models"
		}
		if r.Method != http.MethodGet || r.Path != wantPath || r.Authorization != "Bearer "+c.InferenceKey || r.XAPIKey != "" {
			t.Fatalf("probe %+v", r)
		}
		if c.CheckProbeRequest != nil {
			c.CheckProbeRequest(t, r)
		}
	}
	err := h.Env.Conn.ValidateConnection(ctx, h.Env.Upstream("", c.WrongKey))
	if modelgateway.Classify(err) != modelgateway.ErrorAuth {
		t.Fatalf("wrong key: %v", err)
	}
	if hl, _ := h.Env.Conn.Health(ctx, h.Env.Upstream("", c.WrongKey)); hl.Status != modelgateway.HealthDegraded {
		t.Fatalf("wrong key health %+v", hl)
	}
	h.Close()
	if hl, err := h.Env.Conn.Health(ctx, h.Env.Upstream("", c.InferenceKey)); err != nil || hl.Status != modelgateway.HealthUnavailable {
		t.Fatalf("down backend %+v %v", hl, err)
	}
	h.Env.AssertNoLeak(t, err)
}

func AssertErrorCall(t *testing.T, h Harness, proto wire.Protocol, key, model string, class modelgateway.ErrorClass, status int, retryAfter time.Duration, checkRetryable bool, expectTrace func(int) string) {
	t.Helper()
	b := RequestBody(proto, true)
	meta, _ := meter.ReadRequestMeta(b)
	query := ""
	if proto == wire.Gemini {
		meta.Model = "slug"
		meta.Stream = true
		query = "alt=sse"
	}
	up := h.Env.Upstream(proto, key)
	if model != "" {
		up.Model = model
	}
	w := httptest.NewRecorder()
	res, err := h.Env.Conn.Call(context.Background(), modelgateway.CallRequest{Upstream: up, Protocol: proto, Path: ProtocolPathFor(proto, true), Query: query, Body: b, Meta: meta}, w)
	var me *modelgateway.Error
	if !errors.As(err, &me) || me.Class != class || me.StatusCode != status || me.RetryAfter != retryAfter {
		t.Fatalf("err %#v, want %s %d %s", err, class, status, retryAfter)
	}
	if res.Wrote || w.Body.Len() != 0 {
		t.Fatalf("a failure before the first byte wrote %q", w.Body.String())
	}
	if checkRetryable && class.Retryable() != (class != modelgateway.ErrorBadRequest) {
		t.Fatalf("%s retryable=%v", class, class.Retryable())
	}
	if expectTrace != nil {
		want := ""
		if status != 0 {
			want = expectTrace(len(h.Requests()))
		}
		if res.BackendTraceID != want {
			t.Fatalf("backend trace ID %q, want %q", res.BackendTraceID, want)
		}
	}
	h.Env.AssertNoLeak(t, res, err, err.Error())
}
