package chatgpt_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
)

func makeFakeJWT(claims map[string]any) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	b, _ := json.Marshal(claims)
	payload := base64.RawURLEncoding.EncodeToString(b)
	return hdr + "." + payload + ".sig"
}

func TestDeviceFlowAndExchangeAndRefreshAndRevoke(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	exp := now.Add(2 * time.Hour).Unix()
	idTok := makeFakeJWT(map[string]any{
		"email": "alice@example.com",
		"sub":   "user-sub-1",
		"exp":   exp,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_12345",
			"chatgpt_plan_type":  "plus",
		},
	})
	accessTok := makeFakeJWT(map[string]any{"exp": exp})
	newAccessTok := makeFakeJWT(map[string]any{"exp": now.Add(4 * time.Hour).Unix()})

	var polls atomic.Int32
	var revokedToken atomic.Value
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			if r.Header.Get("originator") != "codex_cli_rs" {
				t.Errorf("expected codex_cli_rs originator, got %q", r.Header.Get("originator"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_auth_id": "dev_auth_secret_1",
				"user_code":      "ABCD-EFGH",
				"interval":       "5",
			})
		case "/api/accounts/deviceauth/token":
			if polls.Add(1) == 1 {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"authorization_code": "code_ok_1",
				"code_verifier":      "verifier_ok_1",
			})
		case "/oauth/token":
			if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["refresh_token"] == "SECRET_REFRESH_REVOKED" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":{"code":"refresh_token_reused","message":"SECRET_REFRESH_REVOKED was reused"}}`))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  newAccessTok,
					"refresh_token": "SECRET_REFRESH_2",
					"id_token":      idTok,
				})
				return
			}
			_ = r.ParseForm()
			if r.FormValue("code") != "code_ok_1" || r.FormValue("code_verifier") != "verifier_ok_1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  accessTok,
				"refresh_token": "SECRET_REFRESH_1",
				"id_token":      idTok,
			})
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"revocation_endpoint": srv.URL + "/oauth/custom-revoke",
			})
		case "/oauth/custom-revoke":
			_ = r.ParseForm()
			revokedToken.Store(r.FormValue("token"))
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ep := chatgpt.Endpoints{Issuer: srv.URL, BackendBase: srv.URL}
	ctx := context.Background()

	start, err := chatgpt.StartDeviceSignin(ctx, srv.Client(), ep, now)
	if err != nil {
		t.Fatalf("StartDeviceSignin: %v", err)
	}
	if start.UserCode != "ABCD-EFGH" || start.IntervalSeconds != 5 || !strings.HasSuffix(start.VerificationURI, "/codex/device") {
		t.Fatalf("unexpected start: %+v", start)
	}

	poll1, err := chatgpt.PollDeviceSignin(ctx, srv.Client(), ep, start.DeviceAuthID, start.UserCode)
	if err != nil || poll1.Status != "pending" {
		t.Fatalf("expected pending on first poll, got %+v err=%v", poll1, err)
	}
	poll2, err := chatgpt.PollDeviceSignin(ctx, srv.Client(), ep, start.DeviceAuthID, start.UserCode)
	if err != nil || poll2.Status != "ready" || poll2.AuthorizationCode != "code_ok_1" {
		t.Fatalf("expected ready on second poll, got %+v err=%v", poll2, err)
	}

	creds, err := chatgpt.ExchangeCode(ctx, srv.Client(), ep, poll2.AuthorizationCode, poll2.CodeVerifier, "", now)
	if err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	if creds.AccountID != "acct_12345" || creds.PlanType != "plus" || creds.Email != "alice@example.com" {
		t.Fatalf("unexpected claims: account=%q plan=%q email=%q", creds.AccountID, creds.PlanType, creds.Email)
	}
	// Redaction check: String / fmt / JSON must never leak token.
	if strings.Contains(fmt.Sprintf("%v %#v", creds, creds), "SECRET_REFRESH_1") {
		t.Fatalf("Credentials leaked token via String/GoString")
	}
	rawJSON, _ := json.Marshal(creds)
	if strings.Contains(string(rawJSON), "SECRET_REFRESH_1") {
		t.Fatalf("Credentials.MarshalJSON leaked token")
	}
	secretJSON, err := creds.MarshalSecretJSON()
	if err != nil {
		t.Fatalf("MarshalSecretJSON: %v", err)
	}
	roundtrip, err := chatgpt.ParseCredentials(string(secretJSON))
	if err != nil || roundtrip.RefreshToken != "SECRET_REFRESH_1" || roundtrip.AccountID != "acct_12345" {
		t.Fatalf("ParseCredentials roundtrip failed: %v", err)
	}

	// Refresh succeeds and rotates token.
	refreshed, gone, err := chatgpt.RefreshToken(ctx, srv.Client(), ep, creds, chatgpt.RefreshReasonExpiry, now)
	if err != nil || gone || refreshed.RefreshToken != "SECRET_REFRESH_2" || refreshed.AccessToken != newAccessTok {
		t.Fatalf("RefreshToken failed: gone=%v err=%v", gone, err)
	}

	// Permanent revocation error does not echo secret token.
	revokedCreds := creds
	revokedCreds.RefreshToken = "SECRET_REFRESH_REVOKED"
	_, gone, err = chatgpt.RefreshToken(ctx, srv.Client(), ep, revokedCreds, chatgpt.RefreshReasonRecovery, now)
	if err == nil || !gone {
		t.Fatalf("expected permanent gone error, got gone=%v err=%v", gone, err)
	}
	if strings.Contains(err.Error(), "SECRET_REFRESH_REVOKED") {
		t.Fatalf("RefreshToken error leaked secret: %v", err)
	}

	// Revoke token via discovered same-origin endpoint.
	if err := chatgpt.RevokeToken(ctx, srv.Client(), ep, "SECRET_REFRESH_2"); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if revokedToken.Load() != "SECRET_REFRESH_2" {
		t.Fatalf("expected revoked token SECRET_REFRESH_2, got %v", revokedToken.Load())
	}
}

func TestDeviceAuthUnavailable404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := chatgpt.StartDeviceSignin(context.Background(), srv.Client(), chatgpt.Endpoints{Issuer: srv.URL}, time.Now())
	if !errors.Is(err, chatgpt.ErrDeviceAuthUnavailable) {
		t.Fatalf("expected ErrDeviceAuthUnavailable, got %v", err)
	}
}

func TestPKCESigninAndCallbackValidation(t *testing.T) {
	start, err := chatgpt.StartPKCESignin(chatgpt.Endpoints{Issuer: "https://auth.openai.com"})
	if err != nil {
		t.Fatalf("StartPKCESignin: %v", err)
	}
	if !strings.Contains(start.AuthorizeURL, "codex_cli_simplified_flow=true") ||
		!strings.Contains(start.AuthorizeURL, "code_challenge_method=S256") ||
		!strings.Contains(start.AuthorizeURL, "state="+start.State) {
		t.Fatalf("unexpected authorize URL: %s", start.AuthorizeURL)
	}

	code, err := chatgpt.ParsePKCECallbackURL("http://localhost:1455/auth/callback?code=auth_code_99&state="+start.State, start.State)
	if err != nil || code != "auth_code_99" {
		t.Fatalf("ParsePKCECallbackURL failed: code=%q err=%v", code, err)
	}
	if _, err := chatgpt.ParsePKCECallbackURL("http://localhost:1455/auth/callback?code=auth_code_99&state=wrong", start.State); !errors.Is(err, chatgpt.ErrInvalidCallback) {
		t.Fatalf("expected ErrInvalidCallback on state mismatch, got %v", err)
	}
	if _, err := chatgpt.ParsePKCECallbackURL("http://localhost:1455/auth/callback?error=access_denied&state="+start.State, start.State); !errors.Is(err, chatgpt.ErrInvalidCallback) {
		t.Fatalf("expected ErrInvalidCallback on oauth error, got %v", err)
	}
}

func TestRewriteResponsesBodyAndHeaders(t *testing.T) {
	longID := strings.Repeat("call_long_id_", 8)
	raw := []byte(`{
		"model": "gpt-6.2-sol",
		"instructions": "Be terse.",
		"temperature": 0.4,
		"max_output_tokens": 500,
		"prompt_cache_options": {"mode": "explicit"},
		"service_tier": "fast",
		"stream": false,
		"input": [
			{"type": "message", "role": "system", "id": "msg_1", "status": "completed", "content": [{"type": "input_text", "text": "sys"}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
			{"type": "item_reference", "id": "ref_1"},
			{"type": "function_call", "call_id": "` + longID + `", "name": "bad tool:name", "arguments": "{}"},
			{"type": "function_call_output", "call_id": "` + longID + `", "output": "ok"},
			{"type": "function_call_output", "call_id": "orphan_1", "name": "shell", "output": "done"},
			{"type": "web_search_call", "status": "completed"}
		],
		"tools": [
			{"type": "function", "name": "bad tool:name", "strict": true, "parameters": {"type": "object", "properties": {"x": {"oneOf": [{"type": "string"}, {"type": "number"}]}}, "required": ["x"], "additionalProperties": false}}
		],
		"reasoning": {"effort": "ultra"}
	}`)

	rewritten := chatgpt.RewriteResponsesBody(raw, "")
	var out map[string]any
	if err := json.Unmarshal(rewritten, &out); err != nil {
		t.Fatalf("unmarshal rewritten: %v", err)
	}
	if out["store"] != false || out["stream"] != true {
		t.Fatalf("expected store=false stream=true, got store=%v stream=%v", out["store"], out["stream"])
	}
	if out["service_tier"] != "priority" {
		t.Fatalf("expected service_tier=priority, got %v", out["service_tier"])
	}
	for _, stripped := range []string{"temperature", "max_output_tokens", "prompt_cache_options", "instructions"} {
		if _, exists := out[stripped]; exists {
			t.Fatalf("expected %q to be stripped (GPT-6.2 moves instructions to input)", stripped)
		}
	}
	if out["prompt_cache_key"] == "" || out["prompt_cache_key"] == nil {
		t.Fatalf("expected deterministic prompt_cache_key")
	}
	reasoning, _ := out["reasoning"].(map[string]any)
	if reasoning["effort"] != "max" {
		t.Fatalf("expected ultra -> max, got %v", reasoning["effort"])
	}
	tools, _ := out["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("expected original tool + cached web_search tool, got %d", len(tools))
	}
	fnTool := tools[0].(map[string]any)
	if fnTool["name"] == "bad tool:name" {
		t.Fatalf("expected sanitized tool name, got %v", fnTool["name"])
	}

	h := http.Header{}
	chatgpt.ApplyRequestHeaders(h, "tok_abc", "acct_99", rewritten, nil, true)
	if got := h.Get(chatgpt.RoutingHintHeader); got != "model=gpt-6.2-sol;tier=priority" {
		t.Fatalf("unexpected routing hint: %q", got)
	}
	if h.Get("session-id") == "" || h.Get("thread-id") == "" {
		t.Fatalf("expected session-id and thread-id headers")
	}
}

func TestFetchUsageAndParseRateLimitHeadersAndModels(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	resetAt := now.Add(3 * time.Hour).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wham/usage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"plan_type": "pro",
				"credits":   map[string]any{"has_credits": true, "unlimited": false, "balance": "12.5"},
				"rate_limit": map[string]any{
					"primary_window":   map[string]any{"used_percent": 42.5, "limit_window_seconds": 18000, "reset_at": resetAt},
					"secondary_window": map[string]any{"used_percent": 15.0, "limit_window_seconds": 604800, "reset_after_seconds": 86400},
				},
			})
		case "/codex/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]any{
					{"slug": "hidden-model", "visibility": "hide", "priority": 0},
					{"slug": "gpt-6.2-sol", "display_name": "GPT-6.2 Sol", "priority": 2, "context_window": 400000},
					{"slug": "gpt-5.4", "display_name": "GPT-5.4", "priority": 1, "context_window": 272000},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ep := chatgpt.Endpoints{BackendBase: srv.URL}
	snap, err := chatgpt.FetchUsage(context.Background(), srv.Client(), ep, "access_1", "acct_1", now)
	if err != nil {
		t.Fatalf("FetchUsage: %v", err)
	}
	if snap.PlanType != "pro" || !snap.HasCredits || len(snap.Windows) != 2 {
		t.Fatalf("unexpected usage snapshot: %+v", snap)
	}
	if snap.Windows[0].Name != "5h" || snap.Windows[0].UsedPercent != 42.5 {
		t.Fatalf("unexpected primary window: %+v", snap.Windows[0])
	}
	if snap.Windows[1].Name != "7d" || snap.Windows[1].UsedPercent != 15 {
		t.Fatalf("unexpected secondary window: %+v", snap.Windows[1])
	}

	hdr := http.Header{}
	hdr.Set("x-codex-primary-used-percent", "88")
	hdr.Set("x-codex-primary-window-minutes", "300")
	hdr.Set("x-codex-primary-reset-at", fmt.Sprintf("%d", resetAt))
	hdr.Set("x-codex-credits-has-credits", "false")
	hdr.Set("x-codex-credits-unlimited", "false")
	wins, creditsOn := chatgpt.ParseRateLimitHeaders(hdr, now)
	if len(wins) != 1 || wins[0].UsedPercent != 88 || wins[0].WindowSeconds != 18000 || creditsOn == nil || *creditsOn {
		t.Fatalf("unexpected header limits: wins=%+v credits=%v", wins, creditsOn)
	}
	// Image limit headers must be ignored.
	hdr.Set("x-codex-active-limit", "imagegen_premium")
	if wins2, _ := chatgpt.ParseRateLimitHeaders(hdr, now); len(wins2) != 0 {
		t.Fatalf("expected image active limit headers to be ignored, got %+v", wins2)
	}

	models, err := chatgpt.FetchModels(context.Background(), srv.Client(), ep, "access_1", "acct_1")
	if err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	if len(models) != 2 || models[0].ID != "gpt-5.4" || models[1].ID != "gpt-6.2-sol" {
		t.Fatalf("unexpected models: %+v", models)
	}
}
