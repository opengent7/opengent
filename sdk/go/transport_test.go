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
	"time"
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

type trackedRequestBody struct {
	io.Reader
	closed atomic.Bool
}

func (b *trackedRequestBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestTransportClosesOriginalReplayableBody(t *testing.T) {
	for _, retry := range []bool{false, true} {
		name := "success"
		if retry {
			name = "retry"
		}
		t.Run(name, func(t *testing.T) {
			var calls int
			c, err := New(Options{
				BaseURL: "https://platform.example", APIKey: "test-token",
				Retry: RetryOptions{BaseDelay: time.Millisecond},
				HTTPClient: &http.Client{Transport: refreshRoundTripper(func(r *http.Request) (*http.Response, error) {
					body, err := io.ReadAll(r.Body)
					_ = r.Body.Close()
					if err != nil || string(body) != "request-body" {
						t.Errorf("replayed body = %q, error = %v", body, err)
					}
					calls++
					status := http.StatusNoContent
					if retry && calls == 1 {
						status = http.StatusServiceUnavailable
					}
					return &http.Response{StatusCode: status, Header: make(http.Header), Body: http.NoBody}, nil
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			body := &trackedRequestBody{Reader: strings.NewReader("request-body")}
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, c.baseURL+APIPrefix+"/instances", body)
			if err != nil {
				t.Fatal(err)
			}
			req.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("request-body")), nil
			}
			resp, err := c.http.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if !body.closed.Load() {
				t.Fatal("original request body was not closed")
			}
			want := 1
			if retry {
				want = 2
			}
			if calls != want {
				t.Fatalf("requests = %d, want %d", calls, want)
			}
		})
	}
}

func TestRetryBackoffDoesNotOverflow(t *testing.T) {
	var calls int
	c, err := New(Options{
		BaseURL: "https://platform.example",
		Retry:   RetryOptions{Attempts: 3, BaseDelay: 1 << 62, MaxDelay: 10 * time.Millisecond},
		HTTPClient: &http.Client{Transport: refreshRoundTripper(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: http.NoBody,
			}, nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err = c.Do(context.Background(), http.MethodGet, "/me", nil, nil, nil)
	if err == nil || calls != 3 {
		t.Fatalf("requests = %d, error = %v, want 3 attempts and an error", calls, err)
	}
	if elapsed := time.Since(started); elapsed < 20*time.Millisecond {
		t.Fatalf("backoff elapsed = %s, want at least 20ms", elapsed)
	}
}

func TestRetryAfterDoesNotOverflow(t *testing.T) {
	var calls int
	c, err := New(Options{
		BaseURL: "https://platform.example",
		HTTPClient: &http.Client{Transport: refreshRoundTripper(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Retry-After": {"9223372037"}}, Body: http.NoBody,
			}, nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err = c.Do(ctx, http.MethodGet, "/me", nil, nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("requests = %d, error = %v, want cancellation during capped delay", calls, err)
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
