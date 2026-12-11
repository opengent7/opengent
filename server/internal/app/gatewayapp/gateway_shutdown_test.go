package gatewayapp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/app/apphttp"
)

type gatewayShutdownLogHandler struct {
	addr chan string
}

func (h *gatewayShutdownLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *gatewayShutdownLogHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "gateway http listening" {
		return nil
	}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "addr" {
			h.addr <- a.Value.String()
			return false
		}
		return true
	})
	return nil
}

func (h *gatewayShutdownLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *gatewayShutdownLogHandler) WithGroup(string) slog.Handler { return h }

func TestServeHTTPWaitsForActiveRequestBeforeStopping(t *testing.T) {
	addrCh := make(chan string, 1)
	logger := slog.New(&gatewayShutdownLogHandler{addr: addrCh})
	started := make(chan struct{})
	release := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusNoContent)
	})
	stop, _, err := serveHTTP(h, "127.0.0.1:0", time.Second, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	addr := waitGatewayListener(t, addrCh)

	requestDone := make(chan error, 1)
	go func() {
		resp, err := (&http.Client{}).Get("http://" + addr)
		if err == nil {
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusNoContent {
				err = errors.New("unexpected HTTP status")
			}
		}
		requestDone <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("active request did not reach handler")
	}

	stopDone := make(chan struct{})
	go func() {
		stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
		t.Fatal("stop returned before active request completed")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)

	select {
	case err := <-requestDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("active request did not complete")
	}
	select {
	case <-stopDone:
	case <-time.After(time.Second):
		t.Fatal("stop did not return after active request completed")
	}
}

func waitGatewayListener(t *testing.T, addrCh <-chan string) string {
	t.Helper()
	select {
	case addr := <-addrCh:
		if addr == "" || strings.HasSuffix(addr, ":0") {
			t.Fatalf("invalid listener address %q", addr)
		}
		return addr
	case <-time.After(time.Second):
		t.Fatal("gateway listener did not start")
		return ""
	}
}

var _ slog.Handler = (*gatewayShutdownLogHandler)(nil)

func TestShutdownHTTPClosesActiveRequestsAfterTimeout(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		defer close(finished)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		resp, err := srv.Client().Get(srv.URL)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("request did not reach handler")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := apphttp.ShutdownHTTP(ctx, srv.Config); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown error = %v, want deadline exceeded", err)
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("active request was not canceled after shutdown timed out")
	}
	select {
	case <-requestDone:
	case <-time.After(time.Second):
		t.Fatal("client connection remained open after shutdown")
	}
}
