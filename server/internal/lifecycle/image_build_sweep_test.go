package lifecycle

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

type stubTryImageBuildSweeper struct {
	acquired atomic.Bool
	calls    atomic.Int32
	onLock   atomic.Int32
}

func (s *stubTryImageBuildSweeper) SweepImageBuilds(context.Context, time.Time) error {
	s.calls.Add(1)
	return nil
}

func (s *stubTryImageBuildSweeper) TrySweepImageBuilds(ctx context.Context, _ time.Time, onLocked func(context.Context) error) (bool, error) {
	if !s.acquired.Load() {
		return false, nil
	}
	if onLocked != nil {
		s.onLock.Add(1)
		if err := onLocked(ctx); err != nil {
			return true, err
		}
	}
	s.calls.Add(1)
	return true, nil
}

func TestImageBuildSweepInsertOptsAllowMidRunEnqueueAndSnoozeOnBusyLock(t *testing.T) {
	opts := ImageBuildSweepArgs{}.InsertOpts()
	if opts.Queue != QueueImageBuild {
		t.Fatalf("queue = %q, want %q", opts.Queue, QueueImageBuild)
	}
	if opts.UniqueOpts.ByArgs || opts.UniqueOpts.ByQueue || len(opts.UniqueOpts.ByState) > 0 {
		t.Fatalf("ImageBuildSweepArgs must not set UniqueOpts (River v0.49 drops mid-run triggers): %+v", opts.UniqueOpts)
	}

	sw := &stubTryImageBuildSweeper{}
	c := NewController(Options{})
	c.SetImageBuildSweeper(sw)
	w := &imageBuildSweepWorker{c: c}
	job := &river.Job[ImageBuildSweepArgs]{JobRow: &rivertype.JobRow{ID: 1, Kind: ImageBuildSweepArgs{}.Kind()}}

	var snooze *river.JobSnoozeError
	if err := w.Work(context.Background(), job); !errors.As(err, &snooze) {
		t.Fatalf("busy lock must return JobSnoozeError, got %v", err)
	}
	if snooze.Duration != imageBuildSweepLockWait {
		t.Fatalf("snooze duration = %v, want %v", snooze.Duration, imageBuildSweepLockWait)
	}
	if sw.calls.Load() != 0 || sw.onLock.Load() != 0 {
		t.Fatalf("busy lock must not run sweep or coalesce: calls=%d onLock=%d", sw.calls.Load(), sw.onLock.Load())
	}

	sw.acquired.Store(true)
	if err := w.Work(context.Background(), job); err != nil {
		t.Fatalf("acquired lock sweep failed: %v", err)
	}
	if sw.calls.Load() != 1 || sw.onLock.Load() != 1 {
		t.Fatalf("expected 1 sweep and 1 onLocked callback, got calls=%d onLock=%d", sw.calls.Load(), sw.onLock.Load())
	}
}
