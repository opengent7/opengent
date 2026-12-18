package native

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func TestUpstreamErrorEchoRedactsExactCredentialWithoutKnownPrefix(t *testing.T) {
	const key = "3f9a0c1d2e4b5a6978c0d1e2f3a4b5c2"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("api-key") != key {
			t.Errorf("upstream did not receive credential")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"invalid token ` + key + ` for project X"}}`))
	}))
	defer srv.Close()
	base, _ := url.Parse(srv.URL)
	p := New(Options{Client: srv.Client(), Clock: clock.Real{}})
	_, err := p.Call(context.Background(), modelgateway.CallRequest{
		Protocol:          wire.Chat,
		Method:            http.MethodPost,
		Path:              "v1/chat/completions",
		Body:              []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`),
		EchoUpstreamError: true,
		Upstream: modelgateway.Upstream{
			BaseURL:          base,
			Protocol:         wire.Chat,
			Model:            "gpt-5-prod",
			UpstreamProvider: domain.UpstreamAzure,
			CloudConfig:      domain.UpstreamCloudConfig{AzureAPIVersion: "2025-04-01-preview", AzureDeployment: "d"},
			Credential:       modelgateway.Credential{Value: key},
		},
	}, httptest.NewRecorder())
	var ge *modelgateway.Error
	if !errors.As(err, &ge) {
		t.Fatalf("expected gateway error, got %v", err)
	}
	if strings.Contains(ge.Detail, key) || strings.Contains(ge.Detail, key[:16]) {
		t.Fatalf("credential leaked into echoed detail: %q", ge.Detail)
	}
	if !strings.Contains(ge.Detail, "invalid token") || !strings.Contains(ge.Detail, domain.RedactedMarker) {
		t.Fatalf("expected redacted but still useful detail, got %q", ge.Detail)
	}
}

func TestCredentialSecretsCoversCompositeAndJSONCredentials(t *testing.T) {
	cases := []struct {
		name, credential string
		leaks            []string
	}{
		{"bearer", "Bearer relaytoken0123456789", []string{"relaytoken0123456789"}},
		{"ak-sk", "AKIDEXAMPLE01:wJalrXUtnFEMIK7MDENGbPxRfiCY", []string{"AKIDEXAMPLE01", "wJalrXUtnFEMIK7MDENGbPxRfiCY"}},
		{"oauth-json", `{"access_token":"opaque-access-abcdef123","refresh_token":"opaque-refresh-xyz98765","expires_at":1}`, []string{"opaque-access-abcdef123", "opaque-refresh-xyz98765"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"error":{"message":"rejected ` + strings.Join(tc.leaks, " and ") + `"}}`)
			got := ScrubErrorDetailWithSecrets(body, CredentialSecrets(tc.credential)...)
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Fatalf("leaked %q in %q", leak, got)
				}
			}
			if !strings.Contains(got, "rejected") {
				t.Fatalf("lost non-secret context: %q", got)
			}
		})
	}
	sa := `{"type":"service_account","project_id":"my-prod-project","private_key_id":"0123456789abcdef","private_key":"-----BEGIN PRIVATE KEY-----MIIEabcdef-----END PRIVATE KEY-----"}`
	got := ScrubErrorDetailWithSecrets([]byte(`{"error":{"message":"denied on my-prod-project for service_account key 0123456789abcdef"}}`), CredentialSecrets(sa)...)
	if strings.Contains(got, "0123456789abcdef") || !strings.Contains(got, "my-prod-project") || !strings.Contains(got, "service_account") {
		t.Fatalf("service account scrub = %q, want key id redacted and metadata kept", got)
	}
	if got := CredentialSecrets("", "short", `{"a":"x"}`); len(got) != 1 || got[0] != `{"a":"x"}` {
		t.Fatalf("unexpected secrets for short inputs: %q", got)
	}
}
