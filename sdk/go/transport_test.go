package opengent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRedirectRejectsOtherOrigins(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		status int
		host   string
	}{
		{name: "different host", method: http.MethodGet, status: http.StatusFound, host: "localhost"},
		{name: "different port", method: http.MethodGet, status: http.StatusFound},
		{name: "replayable body", method: http.MethodPost, status: http.StatusTemporaryRedirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var received atomic.Int32
			dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				received.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer dest.Close()
			location := dest.URL
			if tc.host != "" {
				location = strings.Replace(location, "127.0.0.1", tc.host, 1)
			}
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer review-token" {
					t.Error("source request is missing authentication")
				}
				http.Redirect(w, r, location, tc.status)
			}))
			defer source.Close()
			c, err := New(Options{
				BaseURL: source.URL, APIKey: "review-token", Tenant: "tenant-a",
				// The transport guard must hold even with a permissive caller policy.
				HTTPClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }},
			})
			if err != nil {
				t.Fatal(err)
			}
			err = c.Do(context.Background(), tc.method, "/redirect", nil, map[string]string{"secret": "request-body"}, nil)
			if !errors.Is(err, errCrossOriginRequest) {
				t.Fatalf("redirect error = %v, want cross-origin rejection", err)
			}
			if received.Load() != 0 {
				t.Fatal("foreign origin received a request")
			}
		})
	}
}

func TestSameOriginRedirectKeepsAuthentication(t *testing.T) {
	var received atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/redirect" {
			http.Redirect(w, r, "/api/v1/destination", http.StatusTemporaryRedirect)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if r.Header.Get("Authorization") != "Bearer ogsa_test" || r.Header.Get(tenantHeader) != "acme" ||
			r.Method != http.MethodPost || string(body) != `{"name":"same-origin"}` {
			t.Error("same-origin redirect did not retain request credentials and body")
		}
		received.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.Do(context.Background(), http.MethodPost, "/redirect", nil, map[string]string{"name": "same-origin"}, nil); err != nil {
		t.Fatal(err)
	}
	if received.Load() != 1 {
		t.Fatal("same-origin destination was not reached")
	}
}

func TestRawRequestCannotOverrideOrigin(t *testing.T) {
	var received atomic.Int32
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer dest.Close()
	c, err := New(Options{BaseURL: "https://platform.example", APIKey: "review-token"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Raw.GetMeWithResponse(context.Background(), func(_ context.Context, r *http.Request) error {
		u, err := url.Parse(dest.URL)
		r.URL = u
		r.Header.Set("Authorization", "Bearer explicit-token")
		return err
	})
	if !errors.Is(err, errCrossOriginRequest) || received.Load() != 0 {
		t.Fatalf("Raw request escaped BaseURL: received=%d err=%v", received.Load(), err)
	}
}

func TestSameOrigin(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://PLATFORM.example:443/path", true},
		{"https://platform.example/other", true},
		{"https://platform.example:8443/path", false},
		{"http://platform.example:443/path", false},
		{"https://sub.platform.example/path", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			base, err := url.Parse("https://platform.example")
			if err != nil {
				t.Fatal(err)
			}
			target, err := url.Parse(tc.url)
			if err != nil {
				t.Fatal(err)
			}
			if got := sameOrigin(base, target); got != tc.want {
				t.Fatalf("sameOrigin = %t, want %t", got, tc.want)
			}
		})
	}
}
