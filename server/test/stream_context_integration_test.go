//go:build integration

package test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/http/handler"
)

type interruptedStreamWriter struct {
	*httptest.ResponseRecorder
	disconnect context.CancelFunc
	connected  bool
}

func (w *interruptedStreamWriter) Write(p []byte) (int, error) {
	if string(p) != ": connected\n\n" {
		return w.ResponseRecorder.Write(p)
	}
	w.connected = true
	if w.disconnect != nil {
		w.disconnect()
		return len(p), nil
	}
	return 0, io.ErrClosedPipe
}

func TestStreamContextReuse(t *testing.T) {
	lp := startLifecyclePlatform(t)
	router := lp.c.h
	for _, mode := range []string{"write-error", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			for range 16 {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/events/stream", nil)
				req.Header.Set("Authorization", "Bearer "+lp.w.memberA)
				req.Header.Set("X-OpenGent-Tenant", lp.w.slugA)
				w := &interruptedStreamWriter{ResponseRecorder: httptest.NewRecorder()}
				if mode == "disconnect" {
					w.disconnect = cancel
				}
				router.ServeHTTP(w, req)
				cancel()
				router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
				if !w.connected || w.Code != http.StatusOK || ctx.Err() == context.DeadlineExceeded {
					t.Fatalf("stream connected=%v status=%d ctx=%v", w.connected, w.Code, ctx.Err())
				}
			}
		})
	}
}

func TestIdleStreamRechecksSession(t *testing.T) {
	t.Cleanup(handler.SetHeartbeatIntervalForTest(150 * time.Millisecond))
	lp := startLifecyclePlatform(t)
	srv := httptest.NewServer(lp.c.h)
	t.Cleanup(srv.Close)
	stream, status := openStream(t, srv, lp.w.memberA, lp.w.slugA, "", "")
	if status != http.StatusOK {
		t.Fatalf("open stream status = %d", status)
	}
	expect(t, lp.c.do(http.MethodPost, "/auth/logout", nil, bearer(lp.w.memberA)), http.StatusNoContent, "")
	select {
	case _, ok := <-stream:
		if ok {
			t.Fatal("stream delivered an event after logout")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("idle stream stayed open after logout")
	}
}
