package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestRetryBootstrapRuntime(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	const img = "registry.example.com/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("recovers after transient error", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		retryBootstrapRuntime(t.Context(), []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}, img, func(context.Context) (service.RegisterRuntimeResult, error) {
			if calls.Add(1) == 1 {
				return service.RegisterRuntimeResult{}, errs.New(errs.CodeUnavailable, "temporary registry outage")
			}
			return service.RegisterRuntimeResult{
				Runtime: service.RuntimeVersionView{ID: "rtv_test", Version: "v0.1.15"},
				Created: true,
			}, nil
		}, logger)
		if got := calls.Load(); got != 2 {
			t.Fatalf("calls = %d, want 2", got)
		}
	})

	t.Run("stops immediately on permanent error", func(t *testing.T) {
		t.Parallel()
		for _, code := range []errs.Code{errs.CodeInvalidArgument, errs.CodeAddressNotAllowed, errs.CodeConflict} {
			var calls atomic.Int32
			retryBootstrapRuntime(t.Context(), []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}, img, func(context.Context) (service.RegisterRuntimeResult, error) {
				calls.Add(1)
				return service.RegisterRuntimeResult{}, errs.New(code, "permanent")
			}, logger)
			if got := calls.Load(); got != 1 {
				t.Fatalf("code %s: calls = %d, want 1", code, got)
			}
		}
	})

	t.Run("stops on context cancellation", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var calls atomic.Int32
		retryBootstrapRuntime(ctx, []time.Duration{time.Hour}, img, func(context.Context) (service.RegisterRuntimeResult, error) {
			calls.Add(1)
			return service.RegisterRuntimeResult{}, errors.New("should not run")
		}, logger)
		if got := calls.Load(); got != 0 {
			t.Fatalf("calls = %d, want 0", got)
		}
	})
}
