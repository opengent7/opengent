package native_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/copilot"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestNativePluginChatGPTSubscription(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/codex/responses":
			if r.Header.Get("chatgpt-account-id") != "acct_sub_1" {
				t.Errorf("missing chatgpt-account-id header, got %q", r.Header.Get("chatgpt-account-id"))
			}
			if r.Header.Get("OpenAI-Beta") != "responses=experimental" {
				t.Errorf("missing OpenAI-Beta header")
			}
			if r.Header.Get(chatgpt.RoutingHintHeader) != "model=gpt-5.4" {
				t.Errorf("unexpected routing hint: %q", r.Header.Get(chatgpt.RoutingHintHeader))
			}
			if r.Header.Get("Authorization") == "Bearer expired_tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"token_expired","message":"Provided authentication token is expired. Please try refreshing it."}}`))
				return
			}
			if r.Header.Get("Authorization") == "Bearer revoked_tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"token_revoked","message":"Encountered invalidated oauth token for user"}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("x-codex-primary-used-percent", "35")
			w.Header().Set("x-codex-primary-window-minutes", "300")
			w.Header().Set("x-codex-primary-reset-after-seconds", "3600")
			_, _ = w.Write([]byte(strings.Join([]string{
				`event: response.created`,
				`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-5.4","status":"in_progress"}}`,
				``,
				`event: response.output_text.delta`,
				`data: {"type":"response.output_text.delta","delta":"hello"}`,
				``,
				`event: response.completed`,
				`data: {"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":10,"output_tokens":5}}}`,
				``,
			}, "\n")))
		case "/codex/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]any{
					{"slug": "gpt-5.4", "display_name": "GPT-5.4", "priority": 1, "context_window": 272000},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	baseURL, _ := url.Parse(srv.URL + "/codex")
	p := native.New(native.Options{
		Client:           srv.Client(),
		ChatGPTEndpoints: chatgpt.Endpoints{Issuer: srv.URL, BackendBase: srv.URL},
	})
	credJSON, _ := (chatgpt.Credentials{AccessToken: "live_tok", RefreshToken: "ref_tok", AccountID: "acct_sub_1"}).MarshalSecretJSON()
	up := modelgateway.Upstream{
		TenantID:         "ten_1",
		AccountID:        "acc_1",
		BaseURL:          baseURL,
		Protocol:         wire.Responses,
		Model:            "gpt-5.4",
		UpstreamProvider: domain.UpstreamChatGPT,
		Credential:       modelgateway.Credential{Value: string(credJSON)},
	}

	// Non-streaming Responses client gets JSON collected from forced-stream Codex SSE + observed quota headers.
	rec := httptest.NewRecorder()
	res, err := p.Call(context.Background(), modelgateway.CallRequest{
		Upstream: up,
		Protocol: wire.Responses,
		Method:   http.MethodPost,
		Path:     "v1/responses",
		Body:     []byte(`{"model":"gpt-5.4","input":"hi","stream":false}`),
		Meta:     meter.RequestMeta{Model: "gpt-5.4", Stream: false},
	}, rec)
	if err != nil {
		t.Fatalf("non-streaming ChatGPT Call failed: %v", err)
	}
	if !res.Wrote || !res.Complete || res.Usage.Input != 10 || res.Usage.Output != 5 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") || !strings.Contains(rec.Body.String(), "hello") {
		t.Fatalf("expected collected JSON response, ct=%q body=%q", rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if len(res.ObservedQuota) != 1 || res.ObservedQuota[0].UsedPercent != 35 {
		t.Fatalf("expected live x-codex quota observation, got %+v", res.ObservedQuota)
	}

	// Cross-protocol Chat -> ChatGPT Responses translation works seamlessly.
	recChat := httptest.NewRecorder()
	resChat, err := p.Call(context.Background(), modelgateway.CallRequest{
		Upstream: up,
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"stream":false}`),
		Meta:     meter.RequestMeta{Model: "gpt-5.4", Stream: false},
	}, recChat)
	if err != nil || !resChat.Wrote || !strings.Contains(recChat.Body.String(), "hello") {
		t.Fatalf("translated Chat->ChatGPT failed: res=%+v err=%v body=%q", resChat, err, recChat.Body.String())
	}

	// 401 token_expired sets TokenExpired=true; 401 token_revoked sets TokenRevoked=true.
	expJSON, _ := (chatgpt.Credentials{AccessToken: "expired_tok", AccountID: "acct_sub_1"}).MarshalSecretJSON()
	upExp := up
	upExp.Credential.Value = string(expJSON)
	_, err = p.Call(context.Background(), modelgateway.CallRequest{
		Upstream: upExp, Protocol: wire.Responses, Method: http.MethodPost, Path: "v1/responses",
		Body: []byte(`{"model":"gpt-5.4","input":"hi","stream":true}`), Meta: meter.RequestMeta{Stream: true},
	}, httptest.NewRecorder())
	if !modelgateway.IsTokenExpired(err) {
		t.Fatalf("expected IsTokenExpired(err)=true, got %v", err)
	}

	revJSON, _ := (chatgpt.Credentials{AccessToken: "revoked_tok", AccountID: "acct_sub_1"}).MarshalSecretJSON()
	upRev := up
	upRev.Credential.Value = string(revJSON)
	_, err = p.Call(context.Background(), modelgateway.CallRequest{
		Upstream: upRev, Protocol: wire.Responses, Method: http.MethodPost, Path: "v1/responses",
		Body: []byte(`{"model":"gpt-5.4","input":"hi","stream":true}`), Meta: meter.RequestMeta{Stream: true},
	}, httptest.NewRecorder())
	if !modelgateway.IsTokenRevoked(err) {
		t.Fatalf("expected IsTokenRevoked(err)=true, got %v", err)
	}

	// ListModels + ValidateConnection work.
	models, err := p.ListModels(context.Background(), up)
	if err != nil || len(models) != 1 || models[0].ID != "gpt-5.4" {
		t.Fatalf("ListModels failed: %+v err=%v", models, err)
	}
	if err := p.ValidateConnection(context.Background(), up); err != nil {
		t.Fatalf("ValidateConnection failed: %v", err)
	}
}

func TestNativePluginChatGPTSubscriptionOmittedContentType(t *testing.T) {
	// Real ChatGPT Codex backend (chatgpt.com/backend-api/codex/responses) omits Content-Type
	// on SSE streams. Both passthrough Responses streaming (with usage metering) and
	// cross-protocol Anthropic Messages -> Codex Responses streaming must detect SSE by body prefix.
	ssePayload := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_ct","model":"gpt-5.6-luna","status":"in_progress"}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"CHATGPT_OK"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_ct","model":"gpt-5.6-luna","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"CHATGPT_OK"}]}],"usage":{"input_tokens":42,"output_tokens":7}}}`,
		``,
	}, "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/codex/responses" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Explicitly suppress Go's automatic Content-Type sniffing to mirror ChatGPT Codex wire behavior.
		w.Header()["Content-Type"] = nil
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(ssePayload))
	}))
	defer srv.Close()

	baseURL, _ := url.Parse(srv.URL + "/codex")
	p := native.New(native.Options{
		Client:           srv.Client(),
		ChatGPTEndpoints: chatgpt.Endpoints{Issuer: srv.URL, BackendBase: srv.URL},
	})
	credJSON, _ := (chatgpt.Credentials{AccessToken: "live_tok", RefreshToken: "ref_tok", AccountID: "acct_sub_1"}).MarshalSecretJSON()
	up := modelgateway.Upstream{
		TenantID:         "ten_1",
		AccountID:        "acc_1",
		BaseURL:          baseURL,
		Protocol:         wire.Responses,
		Model:            "gpt-5.6-luna",
		UpstreamProvider: domain.UpstreamChatGPT,
		Credential:       modelgateway.Credential{Value: string(credJSON)},
	}

	// 1. Streaming Responses passthrough sets Content-Type: text/event-stream and meters SSE usage.
	recResp := httptest.NewRecorder()
	resResp, err := p.Call(context.Background(), modelgateway.CallRequest{
		Upstream: up,
		Protocol: wire.Responses,
		Method:   http.MethodPost,
		Path:     "v1/responses",
		Body:     []byte(`{"model":"gpt-5.6-luna","input":"hi","stream":true}`),
		Meta:     meter.RequestMeta{Model: "gpt-5.6-luna", Stream: true},
	}, recResp)
	if err != nil {
		t.Fatalf("streaming Responses passthrough failed: %v", err)
	}
	if !wire.IsEventStreamContentType(recResp.Header().Get("Content-Type")) {
		t.Fatalf("expected text/event-stream Content-Type, got %q", recResp.Header().Get("Content-Type"))
	}
	if !resResp.Complete || resResp.Usage.Input != 42 || resResp.Usage.Output != 7 {
		t.Fatalf("expected complete SSE usage (42/7), got %+v", resResp)
	}

	// 2. Cross-protocol Anthropic Messages streaming -> ChatGPT Codex Responses succeeds and meters usage.
	recAnth := httptest.NewRecorder()
	resAnth, err := p.Call(context.Background(), modelgateway.CallRequest{
		Upstream: up,
		Protocol: wire.Anthropic,
		Method:   http.MethodPost,
		Path:     "v1/messages",
		Body:     []byte(`{"model":"gpt-5.6-luna","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		Meta:     meter.RequestMeta{Model: "gpt-5.6-luna", Stream: true},
	}, recAnth)
	if err != nil {
		t.Fatalf("streaming Anthropic->ChatGPT failed: %v", err)
	}
	if !resAnth.Wrote || !resAnth.Complete || resAnth.Usage.Input != 42 || resAnth.Usage.Output != 7 {
		t.Fatalf("unexpected Anthropic->ChatGPT result: %+v", resAnth)
	}
	if !strings.Contains(recAnth.Body.String(), "CHATGPT_OK") || !strings.Contains(recAnth.Body.String(), "message_stop") {
		t.Fatalf("expected translated Anthropic SSE body, got %q", recAnth.Body.String())
	}
}

func TestNativePluginCopilotSubscription(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/copilot_internal/v2/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "copilot_sess_tok",
				"expires_at": time.Now().Add(30 * time.Minute).Unix(),
				"endpoints":  map[string]any{"api": srv.URL},
			})
		case "/chat/completions":
			if r.Header.Get("X-Initiator") != "user" {
				t.Errorf("expected X-Initiator=user, got %q", r.Header.Get("X-Initiator"))
			}
			if r.Header.Get("X-GitHub-Api-Version") != copilot.APIVersion {
				t.Errorf("unexpected api version: %q", r.Header.Get("X-GitHub-Api-Version"))
			}
			if r.URL.Query().Get("quota") == "402" {
				w.WriteHeader(http.StatusPaymentRequired)
				_, _ = w.Write([]byte(`{"error":{"message":"You have no quota"}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(strings.Join([]string{
				`data: {"id":"cmpl_1","choices":[{"index":0,"delta":{"content":"yo"},"finish_reason":null}]}`,
				``,
				`data: {"id":"cmpl_1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
				``,
				`data: [DONE]`,
				``,
			}, "\n")))
		case "/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "gpt-4.1", "name": "GPT-4.1", "capabilities": map[string]any{"type": "chat"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := native.New(native.Options{
		Client: srv.Client(),
		CopilotEndpoints: copilot.Endpoints{
			TokenExchangeURL: srv.URL + "/copilot_internal/v2/token",
			APIBase:          srv.URL,
		},
	})
	credJSON, _ := (copilot.Credentials{GitHubToken: "ghu_valid", Login: "octocat", PlanType: "Pro"}).MarshalSecretJSON()
	up := modelgateway.Upstream{
		TenantID:         "ten_1",
		AccountID:        "acc_cp_1",
		Protocol:         wire.Chat,
		Model:            "gpt-4.1",
		UpstreamProvider: domain.UpstreamCopilot,
		Credential:       modelgateway.Credential{Value: string(credJSON)},
	}

	// Chat passthrough backfills missing "object":"chat.completion.chunk".
	rec := httptest.NewRecorder()
	res, err := p.Call(context.Background(), modelgateway.CallRequest{
		Upstream: up,
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"model":"gpt-4.1","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		Meta:     meter.RequestMeta{Model: "gpt-4.1", Stream: true},
	}, rec)
	if err != nil || !res.Wrote || !res.Complete {
		t.Fatalf("Copilot chat call failed: res=%+v err=%v", res, err)
	}
	if !strings.Contains(rec.Body.String(), `"object":"chat.completion.chunk"`) {
		t.Fatalf("expected backfilled object in Copilot SSE, got: %s", rec.Body.String())
	}

	// 402 classifies as ErrorRateLimited + QuotaExhausted=true.
	_, err = p.Call(context.Background(), modelgateway.CallRequest{
		Upstream: up,
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Query:    "quota=402",
		Body:     []byte(`{"model":"gpt-4.1","messages":[{"role":"user","content":"hi"}],"stream":true}`),
		Meta:     meter.RequestMeta{Model: "gpt-4.1", Stream: true},
	}, httptest.NewRecorder())
	if modelgateway.Classify(err) != modelgateway.ErrorRateLimited || !modelgateway.IsQuotaExhausted(err) {
		t.Fatalf("expected rate_limited + quota_exhausted on 402, got %v", err)
	}

	// ListModels + ValidateConnection.
	models, err := p.ListModels(context.Background(), up)
	if err != nil || len(models) != 1 || models[0].ID != "gpt-4.1" {
		t.Fatalf("Copilot ListModels failed: %+v err=%v", models, err)
	}
	if err := p.ValidateConnection(context.Background(), up); err != nil {
		t.Fatalf("Copilot ValidateConnection failed: %v", err)
	}
}
