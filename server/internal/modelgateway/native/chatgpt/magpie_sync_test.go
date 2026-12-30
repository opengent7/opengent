package chatgpt

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestCodexOwnBodyKeepsIDsAndNeverSendsOpenAIBeta(t *testing.T) {
	h := http.Header{}
	ApplyRequestHeaders(h, "tok", "acct_1", nil, nil, true)
	if got := h.Get("OpenAI-Beta"); got != "" {
		t.Fatalf("expected no OpenAI-Beta header over HTTP, got %q", got)
	}

	codexBody := `{
		"model": "gpt-5.4",
		"client_metadata": {"x-codex-installation-id": "inst_123"},
		"input": [
			{"id": "msg_1", "type": "message", "role": "user", "status": "completed", "content": [{"type": "input_text", "text": "hi"}]},
			{"id": "rs_enc", "type": "reasoning", "encrypted_content": "abc123", "summary": []},
			{"id": "rs_plain", "type": "reasoning", "summary": []}
		]
	}`
	out, _, _ := RewriteResponsesBodyWithMeta([]byte(codexBody), "")
	var parsed struct {
		Input []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.Input[0]["id"] != "msg_1" || parsed.Input[0]["status"] != "completed" {
		t.Fatalf("expected Codex own message id/status preserved: %+v", parsed.Input[0])
	}
	if parsed.Input[1]["id"] != "rs_enc" {
		t.Fatalf("expected encrypted reasoning id preserved: %+v", parsed.Input[1])
	}
	if _, hasID := parsed.Input[2]["id"]; hasID {
		t.Fatalf("expected unencrypted reasoning id stripped: %+v", parsed.Input[2])
	}
}

func TestParseRateLimitHeadersRejectsImpossibleNumbers(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	h := http.Header{}
	h.Set("x-codex-primary-used-percent", "NaN")
	h.Set("x-codex-primary-window-minutes", "300")
	h.Set("x-codex-secondary-used-percent", "50")
	h.Set("x-codex-secondary-window-minutes", "300")
	h.Set("x-codex-secondary-reset-at", "1766923200000000")
	windows, _ := ParseRateLimitHeaders(h, now)
	if len(windows) != 1 {
		t.Fatalf("expected 1 valid window (NaN primary skipped), got %d", len(windows))
	}
	if windows[0].ResetsAt != "" {
		t.Fatalf("expected microsecond reset-at dropped, got %q", windows[0].ResetsAt)
	}
}

func TestIsRefreshPermanentlyGoneIgnoresTransientErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"429 rate limit", http.StatusTooManyRequests, `{"error":"rate_limit_exceeded"}`, false},
		{"503 server error", http.StatusServiceUnavailable, `{"error":"unavailable"}`, false},
		{"401 unknown proxy code", http.StatusUnauthorized, `{"error":"proxy_auth_hiccup"}`, false},
		{"400 invalid_grant", http.StatusBadRequest, `{"error":"invalid_grant"}`, true},
		{"401 refresh_token_reused", http.StatusUnauthorized, `{"error":{"code":"refresh_token_reused"}}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRefreshPermanentlyGone(tc.status, []byte(tc.body)); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}
