package opengent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func waitRefreshWaiters(t *testing.T, c *Client, count int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		ready := c.refreshTask != nil && c.refreshTask.waiters == count
		c.mu.Unlock()
		if ready {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("refresh did not reach %d waiters", count)
}

func receiveError(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("request did not finish")
		return nil
	}
}

func TestRefreshWaitersCancelIndependently(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var refreshes atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/refresh" {
			_, _ = io.Copy(io.Discard, r.Body)
			if refreshes.Add(1) == 1 {
				close(entered)
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"access_token": "new", "refresh_token": "new-refresh"})
			return
		}
		if r.Header.Get("Authorization") == "Bearer new" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}, func(o *Options) { o.APIKey, o.AccessToken, o.RefreshToken = "", "old", "old-refresh" })
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leader, follower, canceled := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() { leader <- c.Do(leaderCtx, http.MethodGet, "/me", nil, nil, nil) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("refresh did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() { follower <- c.Do(ctx, http.MethodGet, "/me", nil, nil, nil) }()
	waitRefreshWaiters(t, c, 2)
	waitCtx, cancelWaiter := context.WithCancel(context.Background())
	defer cancelWaiter()
	go func() { canceled <- c.Do(waitCtx, http.MethodGet, "/me", nil, nil, nil) }()
	waitRefreshWaiters(t, c, 3)
	cancelWaiter()
	if err := receiveError(t, canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter error=%v", err)
	}
	cancelLeader()
	if err := receiveError(t, leader); !errors.Is(err, context.Canceled) {
		t.Fatalf("leader error=%v", err)
	}
	stateDone := make(chan error, 1)
	go func() {
		c.SetTenant("changed")
		_, _, tenant := c.state()
		if tenant != "changed" {
			stateDone <- errors.New("tenant was not changed")
			return
		}
		stateDone <- nil
	}()
	if err := receiveError(t, stateDone); err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	if err := receiveError(t, follower); err != nil || refreshes.Load() != 1 {
		t.Fatalf("follower=%v refreshes=%d", err, refreshes.Load())
	}
}

type refreshRoundTripper func(*http.Request) (*http.Response, error)

func (f refreshRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSetTokensWinsOverOldRefresh(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			saved := make(chan Tokens, 3)
			c, err := New(Options{
				BaseURL: "https://platform.example", AccessToken: "old", RefreshToken: "old-refresh",
				OnTokens: func(tokens Tokens) { saved <- tokens },
				HTTPClient: &http.Client{Transport: refreshRoundTripper(func(r *http.Request) (*http.Response, error) {
					close(entered)
					<-release
					return &http.Response{
						StatusCode: status, Header: make(http.Header), Request: r,
						Body: io.NopCloser(strings.NewReader(`{"access_token":"stale","refresh_token":"stale-refresh"}`)),
					}, nil
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() {
				ok, err := c.refresh(context.Background(), "old")
				if err == nil && !ok {
					err = errors.New("new credentials were not accepted")
				}
				result <- err
			}()
			<-entered
			setDone := make(chan error, 1)
			go func() {
				c.SetTokens(Tokens{AccessToken: "manual", RefreshToken: "manual-refresh"})
				setDone <- nil
			}()
			if err := receiveError(t, setDone); err != nil {
				t.Fatal(err)
			}
			release <- struct{}{}
			if err := receiveError(t, result); err != nil {
				t.Fatal(err)
			}
			access, refresh, _ := c.state()
			if access != "manual" || refresh != "manual-refresh" {
				t.Fatalf("stale result replaced tokens: %q %q", access, refresh)
			}
			if tokens := <-saved; tokens.AccessToken != "manual" {
				t.Fatalf("unexpected callback: %+v", tokens)
			}
			select {
			case tokens := <-saved:
				t.Fatalf("stale refresh called OnTokens: %+v", tokens)
			default:
			}
		})
	}
}

func TestRefreshStopsWhenAllWaitersLeave(t *testing.T) {
	entered, stopped, abort := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(abort)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/refresh" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-abort:
		}
	}, func(o *Options) { o.APIKey, o.AccessToken, o.RefreshToken = "", "old", "old-refresh" })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- c.Do(ctx, http.MethodGet, "/me", nil, nil, nil) }()
	<-entered
	cancel()
	if err := receiveError(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request: %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("unused refresh request was not canceled")
	}
}

func TestRefreshFailureReleasesFlight(t *testing.T) {
	for _, failure := range []string{"503", "disconnect", "malformed"} {
		t.Run(failure, func(t *testing.T) {
			var calls atomic.Int32
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/auth/refresh" {
					if r.Header.Get("Authorization") == "Bearer new" {
						w.WriteHeader(http.StatusNoContent)
						return
					}
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if calls.Add(1) == 1 {
					switch failure {
					case "503":
						w.WriteHeader(http.StatusServiceUnavailable)
					case "disconnect":
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						_ = conn.Close()
					case "malformed":
						_, _ = io.WriteString(w, `{`)
					}
					return
				}
				writeJSON(w, http.StatusOK, map[string]string{"access_token": "new", "refresh_token": "new-refresh"})
			}, func(o *Options) { o.APIKey, o.AccessToken, o.RefreshToken = "", "old", "old-refresh" })
			if err := c.Do(context.Background(), http.MethodGet, "/me", nil, nil, nil); err == nil {
				t.Fatal("failed refresh should retain the original 401")
			}
			if err := c.Do(context.Background(), http.MethodGet, "/me", nil, nil, nil); err != nil || calls.Load() != 2 {
				t.Fatalf("subsequent refresh error=%v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestRefreshReleasesUnauthorizedConnection(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		name := "success"
		if rejected {
			name = "rejected refresh retains original error"
		}
		t.Run(name, func(t *testing.T) {
			var refreshes atomic.Int32
			tr := &http.Transport{MaxConnsPerHost: 1}
			defer tr.CloseIdleConnections()
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/auth/refresh" {
					refreshes.Add(1)
					if rejected {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					writeJSON(w, http.StatusOK, map[string]string{"access_token": "new", "refresh_token": "new-refresh"})
					return
				}
				if r.Header.Get("Authorization") == "Bearer new" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"error": map[string]string{"code": "UNAUTHENTICATED", "message": "expired"},
				})
			}, func(o *Options) {
				o.APIKey, o.AccessToken, o.RefreshToken = "", "old", "old-refresh"
				o.HTTPClient = &http.Client{Transport: tr, Timeout: 200 * time.Millisecond}
			})
			err := c.Do(context.Background(), http.MethodGet, "/me", nil, nil, nil)
			if refreshes.Load() != 1 {
				t.Fatalf("refresh requests = %d, want 1; error = %v", refreshes.Load(), err)
			}
			if rejected {
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Code != "UNAUTHENTICATED" || apiErr.Message != "expired" {
					t.Fatalf("original unauthorized response was lost: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPublicOperationUnauthorizedDoesNotRefreshOrReplay(t *testing.T) {
	var loginCalls, refreshCalls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/login":
			loginCalls.Add(1)
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error": map[string]string{"code": "INVALID_CREDENTIALS", "message": "wrong password"},
			})
		case "/api/v1/auth/refresh":
			refreshCalls.Add(1)
			writeJSON(w, http.StatusOK, map[string]string{"access_token": "new", "refresh_token": "new-refresh"})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}, func(o *Options) { o.APIKey, o.AccessToken, o.RefreshToken = "", "old", "old-refresh" })

	_, err := c.Login(context.Background(), "user@example.com", "bad-pass")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized || apiErr.Code != "INVALID_CREDENTIALS" {
		t.Fatalf("Login err = %v, want 401 INVALID_CREDENTIALS", err)
	}
	if loginCalls.Load() != 1 || refreshCalls.Load() != 0 {
		t.Fatalf("loginCalls=%d refreshCalls=%d, want 1 and 0", loginCalls.Load(), refreshCalls.Load())
	}
}

func TestRejectedRefreshClearsRefreshToken(t *testing.T) {
	var refreshCalls atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/refresh" {
			refreshCalls.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error": map[string]string{"code": "UNAUTHENTICATED", "message": "expired"},
		})
	}, func(o *Options) { o.APIKey, o.AccessToken, o.RefreshToken = "", "old", "old-refresh" })

	if err := c.Do(context.Background(), http.MethodGet, "/me", nil, nil, nil); err == nil {
		t.Fatal("first /me call should fail with 401")
	}
	access, refresh, _ := c.state()
	if access != "" || refresh != "" {
		t.Fatalf("state after rejected refresh = (%q, %q), want empty tokens", access, refresh)
	}
	if err := c.Do(context.Background(), http.MethodGet, "/me", nil, nil, nil); err == nil {
		t.Fatal("second /me call should fail with 401")
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("refreshCalls = %d, want 1", refreshCalls.Load())
	}
}
