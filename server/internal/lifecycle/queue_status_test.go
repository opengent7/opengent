package lifecycle

import (
	"errors"
	"testing"
	"time"

	"github.com/riverqueue/river/rivertype"
)

func TestEvalQueueStatus(t *testing.T) {
	now := time.Date(2026, 12, 2, 8, 30, 0, 0, time.UTC)
	paused := now.Add(-time.Minute)

	cases := []struct {
		name              string
		q                 *rivertype.Queue
		err               error
		activeLocalWorker bool
		want              string
	}{
		{
			name:              "not found before first report with active worker",
			err:               rivertype.ErrNotFound,
			activeLocalWorker: true,
			want:              "ok",
		},
		{
			name:              "not found without local worker",
			err:               rivertype.ErrNotFound,
			activeLocalWorker: false,
			want:              "unknown",
		},
		{
			name:              "database error is degraded",
			err:               errors.New("db down"),
			activeLocalWorker: true,
			want:              "degraded",
		},
		{
			name:              "paused queue is degraded",
			q:                 &rivertype.Queue{UpdatedAt: now.Add(-time.Minute), PausedAt: &paused},
			activeLocalWorker: true,
			want:              "degraded",
		},
		{
			name:              "4m old heartbeat is ok",
			q:                 &rivertype.Queue{UpdatedAt: now.Add(-4 * time.Minute)},
			activeLocalWorker: true,
			want:              "ok",
		},
		{
			name:              "6m old heartbeat within 10m river report cycle is still ok",
			q:                 &rivertype.Queue{UpdatedAt: now.Add(-6 * time.Minute)},
			activeLocalWorker: true,
			want:              "ok",
		},
		{
			name:              "11m old heartbeat within 25m grace is still ok",
			q:                 &rivertype.Queue{UpdatedAt: now.Add(-11 * time.Minute)},
			activeLocalWorker: true,
			want:              "ok",
		},
		{
			name:              "fresh heartbeat observed by enqueue-only replica (workers=0) is ok",
			q:                 &rivertype.Queue{UpdatedAt: now.Add(-8 * time.Minute)},
			activeLocalWorker: false,
			want:              "ok",
		},
		{
			name:              "26m stale heartbeat with active worker is degraded",
			q:                 &rivertype.Queue{UpdatedAt: now.Add(-26 * time.Minute)},
			activeLocalWorker: true,
			want:              "degraded",
		},
		{
			name:              "26m stale heartbeat in unstarted test server is unknown",
			q:                 &rivertype.Queue{UpdatedAt: now.Add(-26 * time.Minute)},
			activeLocalWorker: false,
			want:              "unknown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := evalQueueStatus(tc.q, tc.err, tc.activeLocalWorker, now); got != tc.want {
				t.Fatalf("evalQueueStatus() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEgressSyncAndImageBuildQueueIsolation(t *testing.T) {
	if got := (EgressSyncArgs{}).InsertOpts().Queue; got != QueuePeriodicFast {
		t.Fatalf("EgressSyncArgs queue = %q, want %q", got, QueuePeriodicFast)
	}
	if got := (ImageBuildSweepArgs{}).InsertOpts().Queue; got != QueueImageBuild {
		t.Fatalf("ImageBuildSweepArgs queue = %q, want %q", got, QueueImageBuild)
	}
	if got := (PlatformEgressSyncArgs{}).InsertOpts().Queue; got != QueuePlatformEgress {
		t.Fatalf("PlatformEgressSyncArgs queue = %q, want %q", got, QueuePlatformEgress)
	}
	if got := (PlatformInstanceEgressSyncArgs{}).InsertOpts().Queue; got != QueuePlatformEgress {
		t.Fatalf("PlatformInstanceEgressSyncArgs queue = %q, want %q", got, QueuePlatformEgress)
	}
	if got := (EvalTrialDriveArgs{}).InsertOpts().Queue; got != QueueEvalTrial {
		t.Fatalf("EvalTrialDriveArgs queue = %q, want %q", got, QueueEvalTrial)
	}
	if platformEgressWorkers < 16 {
		t.Fatalf("platformEgressWorkers = %d, want >= 16 so large batches finish well under 60s tighten SLA", platformEgressWorkers)
	}
	if QueueImageBuild == QueuePeriodicFast || QueuePlatformEgress == QueuePeriodicFast || QueueEvalTrial == QueuePeriodicFast || QueueEvalTrial == QueueOperationV2 {
		t.Fatal("QueueImageBuild, QueuePlatformEgress, and QueueEvalTrial must be isolated from QueuePeriodicFast and QueueOperationV2")
	}
	for _, total := range []int{1, 4, 5, 8, 10, 16, 20, 32} {
		defW, fastW, imgW, v2W, capW := splitLifecycleWorkers(total)
		if defW < 1 || fastW < 1 || imgW < 1 || v2W < 1 || capW < 1 {
			t.Fatalf("splitLifecycleWorkers(%d) = (%d,%d,%d,%d,%d), every queue needs >=1 worker", total, defW, fastW, imgW, v2W, capW)
		}
		if total >= 5 && defW+fastW+imgW+v2W+capW != total {
			t.Fatalf("splitLifecycleWorkers(%d) sum = %d, want %d", total, defW+fastW+imgW+v2W+capW, total)
		}
	}
}
