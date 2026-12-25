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
