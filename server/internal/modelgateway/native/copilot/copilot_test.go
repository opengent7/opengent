package copilot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/native/copilot"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestValidateEnterpriseHost(t *testing.T) {
	valid := map[string]string{
		"":                        "",
		"github.com":              "",
		"https://github.com/":     "",
		"www.github.com":          "",
		"acme.ghe.com":            "acme.ghe.com",
		"https://ACME-01.ghe.com": "acme-01.ghe.com",
	}
	for in, want := range valid {
		got, err := copilot.ValidateEnterpriseHost(in)
		if err != nil || got != want {
			t.Fatalf("ValidateEnterpriseHost(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	invalid := []string{
		"evil.com",
		"a.b.ghe.com",
		"127.0.0.1",
		"169.254.169.254",
		"https://acme.ghe.com:8443",
		"https://acme.ghe.com/path",
		"https://user:pass@acme.ghe.com",
		"https://acme.ghe.com?foo=bar",
	}
	for _, in := range invalid {
		if got, err := copilot.ValidateEnterpriseHost(in); !errors.Is(err, copilot.ErrInvalidHost) {
			t.Fatalf("expected ErrInvalidHost for %q, got (%q, %v)", in, got, err)
		}
	}
}

func TestDeviceFlowAndUserQuotaAndSessionCache(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	var pollStep atomic.Int32
	var tokenExchanges atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/device/code":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "dev_gh_1",
				"user_code":        "1234-5678",
				"verification_uri": "https://github.com/login/device",
				"expires_in":       900,
				"interval":         5,
			})
		case "/login/oauth/access_token":
			switch pollStep.Add(1) {
			case 1:
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
			case 2:
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "slow_down"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ghu_SECRET_TOKEN_999"})
			}
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "octocat"})
		case "/copilot_internal/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"copilot_plan":         "individual_pro",
				"access_type_sku":      "pro_plus_sku",
				"quota_reset_date_utc": "2027-01-01T00:00:00Z",
				"quota_snapshots": map[string]any{
					"chat": map[string]any{"unlimited": true},
					"premium_interactions": map[string]any{
						"unlimited":       false,
						"entitlement":     "1500",
						"quota_remaining": "900",
					},
				},
			})
		case "/copilot_internal/v2/token":
			tokenExchanges.Add(1)
			if r.Header.Get("Authorization") == "token ghu_TOS_BLOCKED" {
				w.Header().Set("Retry-After", "1800")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration. For more on scraping GitHub, please review our Terms of Service."}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "tid=SECRET_COPILOT_SESSION",
				"expires_at": now.Add(30 * time.Minute).Unix(),
				"endpoints":  map[string]any{"api": srv.URL},
			})
		case "/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":                  "gpt-5.4",
						"name":                "GPT-5.4",
						"supported_endpoints": []string{"/responses", "/chat/completions"},
						"capabilities":        map[string]any{"type": "chat", "limits": map[string]any{"max_prompt_tokens": 200000}},
						"billing":             map[string]any{"restricted_to": []string{"pro_plus", "enterprise"}},
					},
					{
						"id":                  "enterprise-only-model",
						"name":                "Enterprise Only",
						"supported_endpoints": []string{"/chat/completions"},
						"capabilities":        map[string]any{"type": "chat"},
						"billing":             map[string]any{"restricted_to": []string{"enterprise"}},
					},
					{
						"id":           "copilot-search",
						"capabilities": map[string]any{"type": "chat"},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ep := copilot.Endpoints{
		DeviceURL:        srv.URL + "/login/device/code",
		OAuthTokenURL:    srv.URL + "/login/oauth/access_token",
		UserURL:          srv.URL + "/user",
		CopilotUserURL:   srv.URL + "/copilot_internal/user",
		TokenExchangeURL: srv.URL + "/copilot_internal/v2/token",
		APIBase:          srv.URL,
	}
	ctx := context.Background()

	start, err := copilot.StartDeviceSignin(ctx, srv.Client(), "", ep, now)
	if err != nil || start.UserCode != "1234-5678" {
		t.Fatalf("StartDeviceSignin failed: %+v err=%v", start, err)
	}
	p1, err := copilot.PollDeviceSignin(ctx, srv.Client(), "", ep, start.DeviceCode)
	if err != nil || p1.Status != "pending" {
		t.Fatalf("expected pending, got %+v err=%v", p1, err)
	}
	p2, err := copilot.PollDeviceSignin(ctx, srv.Client(), "", ep, start.DeviceCode)
	if err != nil || p2.Status != "slow_down" {
		t.Fatalf("expected slow_down, got %+v err=%v", p2, err)
	}
	p3, err := copilot.PollDeviceSignin(ctx, srv.Client(), "", ep, start.DeviceCode)
	if err != nil || p3.Status != "ready" || p3.GitHubToken != "ghu_SECRET_TOKEN_999" {
		t.Fatalf("expected ready, got %+v err=%v", p3, err)
	}

	creds := copilot.Credentials{GitHubToken: p3.GitHubToken, Login: "octocat", PlanType: "Pro+"}
	if strings.Contains(fmt.Sprintf("%v %#v", creds, creds), "ghu_SECRET_TOKEN_999") {
		t.Fatalf("Credentials leaked token")
	}

	uq, err := copilot.FetchUserAndQuota(ctx, srv.Client(), "", ep, p3.GitHubToken, true, now)
	if err != nil {
		t.Fatalf("FetchUserAndQuota: %v", err)
	}
	if uq.Login != "octocat" || uq.PlanType != "Pro+" || uq.Snapshot == nil || len(uq.Snapshot.Windows) != 2 {
		t.Fatalf("unexpected user quota: %+v", uq)
	}
	if uq.Snapshot.Windows[0].Name != "Premium requests" || uq.Snapshot.Windows[0].UsedPercent != 40 || *uq.Snapshot.Windows[0].Remaining != 900 {
		t.Fatalf("unexpected premium window: %+v", uq.Snapshot.Windows[0])
	}

	var cache copilot.SessionCache
	s1, err := cache.GetOrExchange(ctx, "acct1:1", srv.Client(), "", ep, p3.GitHubToken, now)
	if err != nil || s1.Token != "tid=SECRET_COPILOT_SESSION" {
		t.Fatalf("GetOrExchange failed: %v", err)
	}
	s2, err := cache.GetOrExchange(ctx, "acct1:1", srv.Client(), "", ep, p3.GitHubToken, now.Add(5*time.Minute))
	if err != nil || s2.Token != s1.Token || tokenExchanges.Load() != 1 {
		t.Fatalf("expected cached session token, exchanges=%d err=%v", tokenExchanges.Load(), err)
	}

	_, err = cache.GetOrExchange(ctx, "acct_tos:1", srv.Client(), "", ep, "ghu_TOS_BLOCKED", now)
	var se *copilot.StatusError
	if !errors.As(err, &se) || !se.Restricted || se.RetryAfter != 1800*time.Second {
		t.Fatalf("expected restricted StatusError, got %v", err)
	}
	before := tokenExchanges.Load()
	_, err = cache.GetOrExchange(ctx, "acct_tos:1", srv.Client(), "", ep, "ghu_TOS_BLOCKED", now.Add(time.Minute))
	if !errors.As(err, &se) || !se.Restricted || tokenExchanges.Load() != before {
		t.Fatalf("expected cached ToS hold without network call, got %v", err)
	}

	models, err := copilot.FetchModels(ctx, srv.Client(), srv.URL, s1.Token, uq.PlanType, uq.AccessSKU)
	if err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	if len(models) != 1 || models[0].ID != "gpt-5.4" || len(models[0].SupportedProtocols) != 2 || models[0].SupportedProtocols[0] != wire.Responses {
		t.Fatalf("unexpected models (expected plan filter + internal filter): %+v", models)
	}
}

func TestChatObjectBackfillAndHeaders(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"hi"}}]}`,
		``,
		`data: {"id":"chatcmpl-2","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"!"}}]}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	out, err := io.ReadAll(copilot.NewChatObjectBackfillReader(strings.NewReader(stream)))
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	got := string(out)
	if !strings.Contains(got, `data: {"object":"chat.completion.chunk","id":"chatcmpl-1","choices"`) {
		t.Fatalf("expected backfilled object in chunk 1, got:\n%s", got)
	}
	if strings.Count(got, `"object":"chat.completion.chunk"`) != 2 {
		t.Fatalf("expected chunk 2 untouched and total 2 objects, got:\n%s", got)
	}

	hUser := http.Header{}
	copilot.ApplyRequestHeaders(hUser, "sess_1", []byte(`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`))
	if hUser.Get("X-Initiator") != "user" || hUser.Get("Copilot-Vision-Request") != "true" {
		t.Fatalf("expected user + vision headers, got %v", hUser)
	}
	hAgent := http.Header{}
	copilot.ApplyRequestHeaders(hAgent, "sess_1", []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":"ok"}]}]}`))
	if hAgent.Get("X-Initiator") != "agent" {
		t.Fatalf("expected agent initiator for tool_result, got %q", hAgent.Get("X-Initiator"))
	}
}

type dataAndErrReader struct {
	data []byte
	err  error
	done bool
}

func (r *dataAndErrReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	n := copy(p, r.data)
	return n, r.err
}

func TestChatObjectBackfillReaderReturnsCompleteLinesBeforeError(t *testing.T) {
	boom := errors.New("stream reset")
	src := &dataAndErrReader{
		data: []byte("data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"partial\":"),
		err:  boom,
	}
	rd := copilot.NewChatObjectBackfillReader(src)
	buf := make([]byte, 256)
	n, err := rd.Read(buf)
	if err != nil {
		t.Fatalf("expected buffered complete lines before error, got err=%v", err)
	}
	got := string(buf[:n])
	if !strings.Contains(got, `"object":"chat.completion.chunk"`) || strings.Contains(got, "partial") {
		t.Fatalf("unexpected buffered output: %q", got)
	}
	n2, err2 := rd.Read(buf)
	if n2 != 0 || !errors.Is(err2, boom) {
		t.Fatalf("expected deferred error %v after draining lines, got n=%d err=%v", boom, n2, err2)
	}
}
