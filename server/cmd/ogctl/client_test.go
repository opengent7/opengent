package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientLogin(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    string
		wantErr string
	}{
		{name: "token", body: `{"access_token":"tok"}`, want: "tok"},
		{name: "missing token", body: `{}`, wantErr: "missing access_token"},
		{name: "invalid json", body: `{`, wantErr: "decode POST /api/v1/auth/login response"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			got, err := newClient(srv.URL).login("user@example.com", "password")
			if tc.wantErr == "" {
				if err != nil || got != tc.want {
					t.Fatalf("login() = %q, %v; want %q", got, err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("login() error = %v; want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestClientReadError(t *testing.T) {
	c := &client{
		base: "http://example.test",
		http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       failingBody{},
			}, nil
		})},
	}
	r := c.do(http.MethodGet, "/api/v1/health", nil)
	if r.err == nil || !strings.Contains(r.err.Error(), "read GET /api/v1/health response") {
		t.Fatalf("do() error = %v; want read error", r.err)
	}
}

func TestClientAllowsEmptyAndNonJSONResponsesOutsideAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/empty":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html>runtime</html>")
		}
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	if r := c.call(http.MethodGet, "/empty", nil); r.err != nil || r.status != http.StatusNoContent {
		t.Fatalf("empty API response = HTTP %d, %v", r.status, r.err)
	}
	if r := c.do(http.MethodGet, "/", nil); r.err != nil || string(r.raw) != "<html>runtime</html>" {
		t.Fatalf("Runtime HTML response = %q, %v", r.raw, r.err)
	}
}

func TestClientRejectsOversizedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", (4<<20)+1))
	}))
	defer srv.Close()

	r := newClient(srv.URL).do(http.MethodGet, "/large", nil)
	if r.err == nil || !strings.Contains(r.err.Error(), "body exceeds 4194304 bytes") {
		t.Fatalf("do() error = %v; want body size error", r.err)
	}
	if len(r.raw) != 4<<20 {
		t.Fatalf("kept body size = %d; want %d", len(r.raw), 4<<20)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func (failingBody) Close() error { return nil }

func TestBenchStats(t *testing.T) {
	v := make([]float64, 20)
	for i := range v {
		v[i] = float64(20 - i) // 20..1
	}
	s := stats(v)
	if s.N != 20 || s.P50 != 10 || s.P95 != 19 || s.Max != 20 || s.Mean != 10.5 {
		t.Fatalf("stats: %+v", s)
	}
	if one := stats([]float64{3}); one.P95 != 3 || one.P50 != 3 {
		t.Fatalf("single sample: %+v", one)
	}
}

func TestClientErrorDoesNotExposeTicket(t *testing.T) {
	failure := errors.New("connection failed")
	c := &client{
		base: "http://example.test",
		http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, failure
		})},
	}
	r := c.do(http.MethodGet, "/_og/session?og_ticket=private-ticket", nil)
	if !errors.Is(r.err, failure) {
		t.Fatalf("request error = %v, want wrapped connection failure", r.err)
	}
	if strings.Contains(r.err.Error(), "private-ticket") {
		t.Fatal("request diagnostic exposed the ticket")
	}
}

func TestConnectTargetErrorDoesNotExposeCredential(t *testing.T) {
	r := response{
		body: map[string]any{"pairing_credential": "private-pairing-credential"},
		raw:  []byte(`{"pairing_credential":"private-pairing-credential"}`),
	}
	_, _, err := connectTarget(r)
	if err == nil || strings.Contains(err.Error(), "private-pairing-credential") {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
}
