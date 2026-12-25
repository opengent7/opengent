package imagebuild

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	defaultSendAttempts   = 10
	defaultSendTimeout    = 10 * time.Second
	defaultSendRetryDelay = 3 * time.Second
)

var (
	ErrBuildCancelled = errors.New("build cancelled")
	ErrBuildTimeout   = errors.New("build timed out")
)

type BuildTracker struct {
	mu      sync.Mutex
	running map[string]context.CancelCauseFunc
}

func NewBuildTracker() *BuildTracker {
	return &BuildTracker{running: map[string]context.CancelCauseFunc{}}
}

func (t *BuildTracker) TryAdd(buildID string, cancel context.CancelCauseFunc) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.running[buildID]; ok {
		return false
	}
	t.running[buildID] = cancel
	return true
}

func (t *BuildTracker) Remove(buildID string) {
	t.mu.Lock()
	delete(t.running, buildID)
	t.mu.Unlock()
}

func (t *BuildTracker) Active() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]string, 0, len(t.running))
	for id := range t.running {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func (t *BuildTracker) Cancel(buildID, reason string) {
	t.mu.Lock()
	cancel := t.running[buildID]
	t.mu.Unlock()
	if cancel == nil {
		return
	}
	if reason == "timeout" {
		cancel(ErrBuildTimeout)
	} else {
		cancel(ErrBuildCancelled)
	}
}

func BuildSecrets(m *tunnelv1.RunImageBuild) []string {
	return []string{m.GetPushToken(), m.GetBaseAuth().GetToken(), m.GetRescanAuth().GetToken(), m.GetScan().GetDbAuth().GetToken()}
}

func StatusFromError(ctx context.Context, err error, log io.Writer, logger *slog.Logger, buildID string, secrets []string) *tunnelv1.ImageBuildStatus {
	var f *Failure
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, ErrBuildCancelled):
		_, _ = fmt.Fprintf(log, "\n[opengent] build cancelled\n")
		return &tunnelv1.ImageBuildStatus{Phase: domain.BuildCancelled}
	case errors.Is(cause, ErrBuildTimeout):
		_, _ = fmt.Fprintf(log, "\n[opengent] build timed out\n")
		return &tunnelv1.ImageBuildStatus{Phase: domain.BuildFailed, ErrorCode: domain.BuildErrTimeout, Message: "the build exceeded its time limit"}
	case errors.As(err, &f):
		_, _ = fmt.Fprintf(log, "\n[opengent] %s: %s\n", f.Code, f.Message)
		return &tunnelv1.ImageBuildStatus{Phase: f.Phase, ErrorCode: f.Code, Message: f.Message}
	default:
		if logger != nil {
			logger.Warn("image build failed", "build_id", buildID, "error", Redact(err.Error(), secrets...))
		}
		return &tunnelv1.ImageBuildStatus{Phase: domain.BuildFailed, ErrorCode: domain.BuildErrFailed, Message: "internal error on the build machine"}
	}
}

type MessageSender interface {
	Send(ctx context.Context, msg *tunnelv1.AgentMessage) error
}

func SendReliable(ctx context.Context, getSender func() MessageSender, retryDelay time.Duration, logger *slog.Logger, msg *tunnelv1.AgentMessage) {
	if retryDelay <= 0 {
		retryDelay = defaultSendRetryDelay
	}
	for attempt := range defaultSendAttempts {
		if ctx.Err() != nil {
			return
		}
		s := getSender()
		if s == nil {
			return
		}
		sctx, cancel := context.WithTimeout(ctx, defaultSendTimeout)
		err := s.Send(sctx, msg)
		cancel()
		if err == nil {
			return
		}
		if attempt == defaultSendAttempts-1 {
			if logger != nil {
				logger.Warn("build message not delivered", "error", err)
			}
			return
		}
		timer := time.NewTimer(retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
