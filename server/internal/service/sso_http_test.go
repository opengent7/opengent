package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOIDCClientDestinationPolicy(t *testing.T) {
	loopback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer loopback.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, loopback.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newOIDCClient(true).Do(req)
	if err != nil {
		t.Fatalf("development must allow a loopback IdP: %v", err)
	}
	_ = resp.Body.Close()

	cases := []struct {
		name        string
		development bool
		url         string
	}{
		{name: "production loopback", url: loopback.URL},
		{name: "development private", development: true, url: "https://10.0.0.1/.well-known/openid-configuration"},
		{name: "development metadata", development: true, url: "https://169.254.169.254/latest/meta-data"},
		{name: "production private", url: "https://10.0.0.1/.well-known/openid-configuration"},
		{name: "production metadata", url: "https://169.254.169.254/latest/meta-data"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = newOIDCClient(tc.development).Do(req)
			if err == nil {
				t.Fatalf("OIDC request to %s unexpectedly succeeded", tc.url)
			}
			if strings.Contains(err.Error(), "deadline exceeded") {
				t.Fatalf("destination must be rejected before a network timeout: %v", err)
			}
		})
	}
}

func TestOIDCClientRechecksRedirectDestination(t *testing.T) {
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://169.254.169.254/latest/meta-data", http.StatusFound)
	}))
	defer redirector.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, redirector.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = newOIDCClient(true).Do(req)
	if err == nil {
		t.Fatal("redirect to metadata destination unexpectedly succeeded")
	}
	if strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("redirect destination must be rejected before a network timeout: %v", err)
	}
}

func TestOIDCClientLimitsResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.CopyN(w, strings.NewReader(strings.Repeat("x", (1<<20)+1)), (1<<20)+1)
	}))
	defer server.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newOIDCClient(true).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) != 1<<20 {
		t.Fatalf("response body length = %d, want %d", len(body), 1<<20)
	}
}
