package copilot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestSessionCacheConcurrentCallerCancelDoesNotAbortPeer(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      "copilot-sess-ok",
			"expires_at": time.Now().UTC().Add(30 * time.Minute).Unix(),
			"endpoints":  map[string]string{"api": "https://api.githubcopilot.com"},
		})
	}))
	defer srv.Close()

	cache := &SessionCache{}
	ep := Endpoints{TokenExchangeURL: srv.URL}
	now := time.Now().UTC()

	ctx1, cancel1 := context.WithCancel(t.Context())
	errCh1 := make(chan error, 1)
	go func() {
		_, err := cache.GetOrExchange(ctx1, "tnt:acc:1", srv.Client(), "", ep, "ghu_tok", now)
		errCh1 <- err
	}()
	<-started

	type res2 struct {
		tok SessionToken
		err error
	}
	ch2 := make(chan res2, 1)
	go func() {
		tok, err := cache.GetOrExchange(t.Context(), "tnt:acc:1", srv.Client(), "", ep, "ghu_tok", now)
		ch2 <- res2{tok: tok, err: err}
	}()
	time.Sleep(20 * time.Millisecond)

	cancel1()
	if err := <-errCh1; err == nil {
		t.Fatal("expected canceled caller 1 to receive context error")
	}
	close(release)
	r2 := <-ch2
	if r2.err != nil {
		t.Fatalf("peer caller 2 must not fail when caller 1 cancels: %v", r2.err)
	}
	if r2.tok.Token != "copilot-sess-ok" {
		t.Fatalf("unexpected token for caller 2: %+v", r2.tok)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight exchange, got %d", got)
	}
}
