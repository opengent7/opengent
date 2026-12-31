package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestStreamPipeCancellationUnblocksWriter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, reader, writer, closeStream := newStreamPipe(ctx)
	defer closeStream()
	defer func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	}()

	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, ": connected\n\n")
		written <- err
	}()

	cancel()
	select {
	case err := <-written:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("write error = %v, want closed pipe", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled stream writer remained blocked")
	}
}

func TestStreamPipeCloseFinishesReader(t *testing.T) {
	_, reader, _, closeStream := newStreamPipe(context.Background())
	defer func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	}()
	closeStream()
	closeStream()
	if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("read error = %v, want EOF", err)
	}
}

type failedStreamResponse struct{ *httptest.ResponseRecorder }

func (failedStreamResponse) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestStreamPipeWriteFailureCancelsWorker(t *testing.T) {
	for _, kind := range []string{"events", "build-logs"} {
		t.Run(kind, func(t *testing.T) {
			parent := auth.WithIdentity(t.Context(), auth.Identity{UserID: "user"})
			parent = tenant.With(parent, tenant.Scope{TenantID: "tenant"})
			c, engine := gin.CreateTestContext(httptest.NewRecorder())
			engine.ContextWithFallback = true
			c.Request = httptest.NewRequestWithContext(parent, http.MethodGet, "/", nil)
			ctx, reader, writer, finish := newStreamPipe(c)
			defer finish()

			c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			id, ok := auth.FromContext(ctx)
			scope, scoped := tenant.FromContext(ctx)
			if !ok || id.UserID != "user" || !scoped || scope.TenantID != "tenant" {
				t.Fatal("stream lost the original identity or tenant")
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer finish()
				if _, err := io.WriteString(writer, ": connected\n\n"); err == nil {
					<-ctx.Done()
				}
			}()

			w := failedStreamResponse{httptest.NewRecorder()}
			var err error
			if kind == "events" {
				resp := gen.StreamEvents200TexteventStreamResponse{Body: reader}
				err = resp.VisitStreamEventsResponse(w)
			} else {
				resp := gen.GetCustomImageBuildLogs200TexteventStreamResponse{Body: reader}
				err = resp.VisitGetCustomImageBuildLogsResponse(w)
			}
			if !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("response error = %v", err)
			}
			select {
			case <-done:
				if !errors.Is(ctx.Err(), context.Canceled) || parent.Err() != nil {
					t.Fatalf("stream error = %v, parent error = %v", ctx.Err(), parent.Err())
				}
			case <-time.After(time.Second):
				t.Fatal("worker still waiting after response write failure")
			}
		})
	}
}

func TestSetHeartbeatIntervalForTest(t *testing.T) {
	if got := currentHeartbeatInterval(); got != defaultHeartbeatInterval {
		t.Fatalf("default heartbeat interval = %v, want %v", got, defaultHeartbeatInterval)
	}
	restore := SetHeartbeatIntervalForTest(250 * time.Millisecond)
	if got := currentHeartbeatInterval(); got != 250*time.Millisecond {
		t.Fatalf("updated heartbeat interval = %v, want 250ms", got)
	}
	restore()
	if got := currentHeartbeatInterval(); got != defaultHeartbeatInterval {
		t.Fatalf("restored heartbeat interval = %v, want %v", got, defaultHeartbeatInterval)
	}
	for _, invalid := range []time.Duration{0, -time.Millisecond, -time.Second} {
		func() {
			defer func() {
				if r := recover(); r == nil {
					t.Fatalf("SetHeartbeatIntervalForTest(%v) must panic on non-positive duration", invalid)
				}
			}()
			SetHeartbeatIntervalForTest(invalid)
		}()
	}
	if got := currentHeartbeatInterval(); got != defaultHeartbeatInterval {
		t.Fatalf("heartbeat interval mutated after invalid call: got %v", got)
	}
}
