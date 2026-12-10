package gateway

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func TestModelKeyEntryGeminiQueryAndHeaderAuthAndPassthrough(t *testing.T) {
	type gemReq struct {
		path, query, googKey string
	}
	seen := make(chan gemReq, 4)
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- gemReq{
			path:    r.URL.Path,
			query:   r.URL.RawQuery,
			googKey: r.Header.Get("X-Goog-Api-Key"),
		}
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello gemini\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":2}}\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi non-stream"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":3}}`))
	}))
	defer upSrv.Close()

	base, _ := url.Parse(upSrv.URL)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 8)}
	routes := &fakeRoutes{
		base: base, protocol: wire.Gemini, tenant: "tnt_x", project: "prj_x",
		keys: map[string]string{"mga_a": mgKeyA},
	}
	proxy := &CredentialProxy{
		Logger: logger,
		Usage:  sink,
		Clock:  clock.Real{},
		ModelGateway: &ModelGateway{
			Routes:   routes,
			Plugins:  map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: logger})},
			Registry: route.NewRegistry(route.Options{}),
		},
	}
	entry := &ModelKeyEntry{
		Proxy: proxy,
		Keys: &fakeVirtualKeyAuth{
			token: "og_vk_SECRET_GEMINI_KEY",
			caller: ModelCaller{
				Upstream:     Upstream{TenantID: "tnt_x", ProjectID: "prj_x", UserID: "usr_1"},
				VirtualKeyID: "mvk_gem_1",
			},
		},
	}

	// 1. Authenticate with ?key= query param (must be stripped before forwarding) on :streamGenerateContent.
	req := httptest.NewRequest(
		http.MethodPost,
		"/m/gemini/v1beta/models/claude-slug:streamGenerateContent?alt=sse&key=og_vk_SECRET_GEMINI_KEY",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hello gemini"}]}]}`),
	)
	rec := httptest.NewRecorder()
	entry.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Gemini stream status = %d, body = %s", rec.Code, rec.Body.String())
	}
	up := <-seen
	if up.path != "/v1beta/models/claude-backend-5:streamGenerateContent" {
		t.Fatalf("expected model rewritten in Gemini upstream path, got %q", up.path)
	}
	if strings.Contains(up.query, "key=") || !strings.Contains(up.query, "alt=sse") {
		t.Fatalf("expected ?key= stripped and alt=sse preserved, got %q", up.query)
	}
	if up.googKey != mgKeyA {
		t.Fatalf("expected upstream x-goog-api-key credential %q, got %q", mgKeyA, up.googKey)
	}
	if !strings.Contains(rec.Body.String(), `"candidates"`) {
		t.Fatalf("expected Gemini candidates in SSE body: %s", rec.Body.String())
	}
	ev := nextEvent(t, sink)
	if ev.ClientProtocol != domain.LLMClientGemini || ev.RequestedModel != "claude-slug" || ev.InputTokens != 5 || ev.OutputTokens != 2 {
		t.Fatalf("unexpected Gemini usage event: %+v", ev)
	}
	if strings.Contains(logs.String(), "SECRET_GEMINI_KEY") {
		t.Fatal("virtual key leaked into logs")
	}

	// 2. Authenticate with X-Goog-Api-Key header on :generateContent (non-stream).
	req2 := httptest.NewRequest(
		http.MethodPost,
		"/m/gemini/v1beta/models/claude-slug:generateContent",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
	)
	req2.Header.Set("X-Goog-Api-Key", "og_vk_SECRET_GEMINI_KEY")
	rec2 := httptest.NewRecorder()
	entry.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("Gemini non-stream status = %d, body = %s", rec2.Code, rec2.Body.String())
	}
	up2 := <-seen
	if up2.googKey != mgKeyA || up2.path != "/v1beta/models/claude-backend-5:generateContent" {
		t.Fatalf("unexpected non-stream upstream: %+v", up2)
	}
	ev2 := nextEvent(t, sink)
	if ev2.InputTokens != 4 || ev2.OutputTokens != 3 {
		t.Fatalf("unexpected non-stream Gemini usage: %+v", ev2)
	}
}

func TestModelKeyEntryGeminiToAnthropicTranslation(t *testing.T) {
	e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, nil)
	entry := &ModelKeyEntry{
		Proxy: e.proxy,
		Keys: &fakeVirtualKeyAuth{
			token: "og_vk_gem_to_anth",
			caller: ModelCaller{
				Upstream:     Upstream{TenantID: "tnt_x", ProjectID: "prj_x", UserID: "usr_1"},
				VirtualKeyID: "mvk_gem_2",
			},
		},
	}

	req := httptest.NewRequest(
		http.MethodPost,
		"/m/gemini/v1beta/models/claude-slug:generateContent",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi claude"}]}]}`),
	)
	req.Header.Set("X-Goog-Api-Key", "og_vk_gem_to_anth")
	rec := httptest.NewRecorder()
	entry.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Gemini->Anthropic status = %d, body = %s", rec.Code, rec.Body.String())
	}
	up := <-seen
	if up.path != "/v1/messages" {
		t.Fatalf("expected translated Anthropic upstream /v1/messages, got %q", up.path)
	}
	if !strings.Contains(rec.Body.String(), `"candidates"`) || !strings.Contains(rec.Body.String(), `"finishReason"`) {
		t.Fatalf("expected Gemini JSON reply from Anthropic upstream, got: %s", rec.Body.String())
	}
	ev := nextEvent(t, sink)
	if ev.ClientProtocol != domain.LLMClientGemini || ev.Status != domain.LLMStatusSucceeded {
		t.Fatalf("unexpected translated event: %+v", ev)
	}
}

type fakeVirtualKeyAuth struct {
	token  string
	caller ModelCaller
}

func (f *fakeVirtualKeyAuth) AuthenticateVirtualKey(_ context.Context, tok string) (ModelCaller, error) {
	if tok != f.token {
		return ModelCaller{}, ErrVirtualKeyDenied
	}
	return f.caller, nil
}

func (f *fakeVirtualKeyAuth) TouchVirtualKey(_ context.Context, _, _ string, _ time.Time) error {
	return nil
}
