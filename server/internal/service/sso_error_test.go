package service

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

func TestSSOErrorRedactsUpstreamDetails(t *testing.T) {
	cases := []struct {
		name  string
		cause error
	}{
		{
			name: "token response body",
			cause: &oauth2.RetrieveError{
				Response: &http.Response{StatusCode: http.StatusBadRequest, Status: "400 Bad Request"},
				Body:     []byte(`{"access_token":"sensitive-token"}`),
			},
		},
		{
			name: "request url",
			cause: &url.Error{
				Op: "Post", URL: "https://idp.example/token?code=sensitive-code", Err: errors.New("connection refused"),
			},
		},
		{name: "no cause"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ssoErr("exchange_failed", tc.cause)
			if got, want := err.Error(), "sso login failed: exchange_failed"; got != want {
				t.Fatalf("error = %q, want %q", got, want)
			}
			var failure *SSOError
			if !errors.As(err, &failure) || failure.Reason != "exchange_failed" {
				t.Fatal("the callback must still be able to inspect the failure reason")
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Fatal("the original cause must remain available for error matching")
			}
			if errors.Unwrap(err) != tc.cause {
				t.Fatal("unwrap changed the cause")
			}
			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, nil))
			logger.Error("sso failed", "error", fmt.Errorf("authorize: %w", err))
			if strings.Contains(output.String(), "sensitive-") {
				t.Fatal("logging a wrapped SSO error exposed upstream credentials")
			}
		})
	}
}
