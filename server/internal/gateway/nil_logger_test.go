package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

type failingActivityRecorder struct {
	called chan struct{}
}

func (f failingActivityRecorder) TouchActivity(context.Context, string, string) error {
	close(f.called)
	return errors.New("activity backend down")
}

type failingReauthAuthorizer struct {
	Authorizer
	called chan struct{}
}

func (f failingReauthAuthorizer) ReauthorizeSession(context.Context, string, string, string) (Route, error) {
	select {
	case <-f.called:
	default:
		close(f.called)
	}
	return Route{}, errs.New(errs.CodeUnauthenticated, "revoked")
}

func TestInstanceProxyTouchNilLoggerDoesNotPanic(t *testing.T) {
	called := make(chan struct{})
	p := NewInstanceProxy(InstanceOptions{
		Activity: failingActivityRecorder{called: called},
	}).(*instanceProxy)

	p.touch(Route{TenantID: "tnt_1", InstanceID: "ins_1"}, true)

	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("TouchActivity was not called")
	}
	// external: wait briefly for unrecovered background goroutine to finish error-logging branch
	time.Sleep(25 * time.Millisecond)
}

func TestInstanceProxyWriteErrorInternalNilLoggerDoesNotPanic(t *testing.T) {
	p := NewInstanceProxy(InstanceOptions{}).(*instanceProxy)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://ins_1.env.example/", nil)

	p.writeError(rec, req, errs.New(errs.CodeInternal, "boom"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}

func TestPreviewProxyMonitorWebSocketNilLoggerDoesNotPanic(t *testing.T) {
	called := make(chan struct{})
	p := NewPreviewProxy(PreviewOptions{
		Authorizer:                   failingReauthAuthorizer{called: called},
		WebSocketReauthorizeInterval: 5 * time.Millisecond,
	}).(*previewProxy)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		p.monitorWebSocket(ctx, cancel, Route{InstanceID: "ins_1", UserID: "usr_1", SessionID: "ses_1"})
	}()

	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("ReauthorizeSession was not called")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("monitorWebSocket did not exit after authorization failure")
	}
	if ctx.Err() == nil {
		t.Fatal("expected monitorWebSocket to cancel context on authorization failure")
	}
}
