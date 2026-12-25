package imagebuild

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestBuildTrackerLifecycleAndCancelReasons(t *testing.T) {
	tr := NewBuildTracker()
	if got := tr.Active(); len(got) != 0 {
		t.Fatalf("expected empty active builds, got %v", got)
	}
	ctxA, cancelA := context.WithCancelCause(context.Background())
	ctxB, cancelB := context.WithCancelCause(context.Background())
	defer cancelA(nil)
	defer cancelB(nil)

	if !tr.TryAdd("bld_b", cancelB) || !tr.TryAdd("bld_a", cancelA) {
		t.Fatal("expected distinct builds to be added")
	}
	if tr.TryAdd("bld_a", cancelA) {
		t.Fatal("duplicate build ID must be rejected")
	}
	if got := tr.Active(); len(got) != 2 || got[0] != "bld_a" || got[1] != "bld_b" {
		t.Fatalf("expected sorted active builds, got %v", got)
	}
	tr.Cancel("missing", "timeout")
	tr.Cancel("bld_a", "timeout")
	if !errors.Is(context.Cause(ctxA), ErrBuildTimeout) {
		t.Fatalf("expected ErrBuildTimeout, got %v", context.Cause(ctxA))
	}
	tr.Cancel("bld_b", "cancelled")
	if !errors.Is(context.Cause(ctxB), ErrBuildCancelled) {
		t.Fatalf("expected ErrBuildCancelled, got %v", context.Cause(ctxB))
	}
	tr.Remove("bld_a")
	if got := tr.Active(); len(got) != 1 || got[0] != "bld_b" {
		t.Fatalf("expected only bld_b remaining, got %v", got)
	}
}

func TestStatusFromErrorBranches(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	secret := "super-secret-token-value"

	cancelledCtx, cancelC := context.WithCancelCause(context.Background())
	cancelC(ErrBuildCancelled)
	var log bytes.Buffer
	st := StatusFromError(cancelledCtx, errors.New("ignored"), &log, logger, "bld_1", nil)
	if st.GetPhase() != domain.BuildCancelled || !strings.Contains(log.String(), "build cancelled") {
		t.Fatalf("cancelled status=%+v log=%q", st, log.String())
	}

	timeoutCtx, cancelT := context.WithCancelCause(context.Background())
	cancelT(ErrBuildTimeout)
	log.Reset()
	st = StatusFromError(timeoutCtx, errors.New("ignored"), &log, logger, "bld_1", nil)
	if st.GetPhase() != domain.BuildFailed || st.GetErrorCode() != domain.BuildErrTimeout || !strings.Contains(log.String(), "timed out") {
		t.Fatalf("timeout status=%+v log=%q", st, log.String())
	}

	log.Reset()
	st = StatusFromError(context.Background(), Fail(domain.BuildRejected, domain.BuildErrImageTooLarge, "too big"), &log, logger, "bld_1", nil)
	if st.GetPhase() != domain.BuildRejected || st.GetErrorCode() != domain.BuildErrImageTooLarge || st.GetMessage() != "too big" {
		t.Fatalf("failure status=%+v log=%q", st, log.String())
	}

	var logBuf bytes.Buffer
	warnLogger := slog.New(slog.NewTextHandler(&logBuf, nil))
	st = StatusFromError(context.Background(), errors.New("boom "+secret), &log, warnLogger, "bld_1", []string{secret})
	if st.GetPhase() != domain.BuildFailed || st.GetErrorCode() != domain.BuildErrFailed {
		t.Fatalf("default status=%+v", st)
	}
	if strings.Contains(logBuf.String(), secret) || !strings.Contains(logBuf.String(), "[redacted]") {
		t.Fatalf("expected redacted warning log, got %q", logBuf.String())
	}
}

type stubMessageSender struct {
	calls atomic.Int32
	fn    func(attempt int32) error
}

func (s *stubMessageSender) Send(_ context.Context, _ *tunnelv1.AgentMessage) error {
	return s.fn(s.calls.Add(1))
}

func TestSendReliableRetryAndCancel(t *testing.T) {
	msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_ImageBuildStatus{ImageBuildStatus: &tunnelv1.ImageBuildStatus{BuildId: "bld_1"}}}
	sender := &stubMessageSender{fn: func(attempt int32) error {
		if attempt < 3 {
			return errors.New("transient")
		}
		return nil
	}}
	SendReliable(context.Background(), func() MessageSender { return sender }, time.Millisecond, slog.New(slog.DiscardHandler), msg)
	if got := sender.calls.Load(); got != 3 {
		t.Fatalf("expected 3 send attempts, got %d", got)
	}

	SendReliable(context.Background(), func() MessageSender { return nil }, time.Millisecond, nil, msg)

	ctx, cancel := context.WithCancel(context.Background())
	stuck := &stubMessageSender{fn: func(int32) error { return errors.New("fail") }}
	done := make(chan struct{})
	go func() {
		SendReliable(ctx, func() MessageSender { return stuck }, 5*time.Second, slog.New(slog.DiscardHandler), msg)
		close(done)
	}()
	time.Sleep(15 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SendReliable did not stop on context cancellation")
	}
}
