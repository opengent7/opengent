//go:build integration

package lifecycle

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/opengent7/opengent/server/internal/store"
)

type fakePlatformInstanceEgressSyncer struct {
	targets  []PlatformEgressTarget
	calls    atomic.Int64
	started  chan string
	block    chan struct{}
	applyLag time.Duration
	onList   func(ctx context.Context) error
}

func (f *fakePlatformInstanceEgressSyncer) SyncEgress(context.Context, time.Time) error { return nil }

func (f *fakePlatformInstanceEgressSyncer) NotifyEgressExpiry(context.Context, string, string, time.Time) error {
	return nil
}

func (f *fakePlatformInstanceEgressSyncer) SyncPlatformEgress(context.Context, time.Time) (time.Duration, error) {
	return 0, nil
}

func (f *fakePlatformInstanceEgressSyncer) ListPlatformEgressTargets(ctx context.Context) ([]PlatformEgressTarget, error) {
	if f.onList != nil {
		if err := f.onList(ctx); err != nil {
			return nil, err
		}
	}
	return append([]PlatformEgressTarget(nil), f.targets...), nil
}

func (f *fakePlatformInstanceEgressSyncer) SyncPlatformEgressInstance(ctx context.Context, _, instanceID string, _ time.Time, _ bool) (time.Duration, error) {
	f.calls.Add(1)
	if f.started != nil {
		select {
		case f.started <- instanceID:
		default:
		}
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if f.applyLag > 0 {
		t := time.NewTimer(f.applyLag)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-t.C:
		}
	}
	return 0, nil
}

func TestPlatformEgressFanoutMeasurementLivePG18(t *testing.T) {
	ctx := context.Background()

	makeTargets := func(n int) []PlatformEgressTarget {
		out := make([]PlatformEgressTarget, n)
		for i := range n {
			out[i] = PlatformEgressTarget{
				TenantID:   fmt.Sprintf("tnt_%02d", i%20),
				InstanceID: fmt.Sprintf("ins_%04d", i),
			}
		}
		return out
	}

	t.Run("0pct_drifted_zero_jobs", func(t *testing.T) {
		db, logger := startQueueDB(t)
		syncer := &fakePlatformInstanceEgressSyncer{targets: nil}
		c := NewController(Options{Logger: logger})
		c.SetEgressSyncer(syncer)
		if _, _, err := NewQueue(db.Pool(), c, 0, logger); err != nil {
			t.Fatal(err)
		}
		w := &platformEgressSyncWorker{c: c, pool: db.Pool()}
		job := &river.Job[PlatformEgressSyncArgs]{JobRow: &rivertype.JobRow{ID: 1, Kind: PlatformEgressSyncArgs{}.Kind()}}

		for range 3 {
			if err := w.Work(ctx, job); err != nil {
				t.Fatalf("platformEgressSyncWorker.Work: %v", err)
			}
		}
		var total int
		if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1`, PlatformInstanceEgressSyncArgs{}.Kind()).Scan(&total); err != nil {
			t.Fatal(err)
		}
		if total != 0 {
			t.Fatalf("0%% drifted queued jobs = %d, want 0", total)
		}
	})

	t.Run("1001_targets_chunked_3_consecutive_triggers", func(t *testing.T) {
		db, logger := startQueueDB(t)
		syncer := &fakePlatformInstanceEgressSyncer{targets: makeTargets(1001)}
		c := NewController(Options{Logger: logger})
		c.SetEgressSyncer(syncer)
		if _, _, err := NewQueue(db.Pool(), c, 0, logger); err != nil {
			t.Fatal(err)
		}
		w := &platformEgressSyncWorker{c: c, pool: db.Pool()}
		job := &river.Job[PlatformEgressSyncArgs]{JobRow: &rivertype.JobRow{ID: 1, Kind: PlatformEgressSyncArgs{}.Kind()}}

		start := time.Now()
		for range 3 {
			if err := w.Work(ctx, job); err != nil {
				t.Fatalf("platformEgressSyncWorker.Work: %v", err)
			}
		}
		elapsed := time.Since(start)

		var totalAvail, distinctAvail int
		if err := db.Pool().QueryRow(ctx, `
			SELECT count(*), count(DISTINCT (args->>'tenant_id', args->>'instance_id'))
			FROM river_job
			WHERE kind = $1 AND state = 'available'`, PlatformInstanceEgressSyncArgs{}.Kind()).Scan(&totalAvail, &distinctAvail); err != nil {
			t.Fatal(err)
		}
		t.Logf("[1001_targets_3_triggers] wall=%v total_available=%d distinct_targets=%d duplicate_queued=%d",
			elapsed, totalAvail, distinctAvail, totalAvail-distinctAvail)
		if totalAvail != 1001 || distinctAvail != 1001 {
			t.Fatalf("got total=%d distinct=%d, want 1001/1001", totalAvail, distinctAvail)
		}
	})

	t.Run("2pct_drifted_20_targets_slow_200ms_3_triggers", func(t *testing.T) {
		db, logger := startQueueDB(t)
		syncer := &fakePlatformInstanceEgressSyncer{targets: makeTargets(20), applyLag: 200 * time.Millisecond}
		c := NewController(Options{Logger: logger})
		c.SetEgressSyncer(syncer)
		if _, _, err := NewQueue(db.Pool(), c, 0, logger); err != nil {
			t.Fatal(err)
		}
		w := &platformEgressSyncWorker{c: c, pool: db.Pool()}
		job := &river.Job[PlatformEgressSyncArgs]{JobRow: &rivertype.JobRow{ID: 1, Kind: PlatformEgressSyncArgs{}.Kind()}}

		start := time.Now()
		for range 3 {
			if err := w.Work(ctx, job); err != nil {
				t.Fatalf("platformEgressSyncWorker.Work: %v", err)
			}
		}
		elapsed := time.Since(start)

		var totalAvail, distinctAvail int
		if err := db.Pool().QueryRow(ctx, `
			SELECT count(*), count(DISTINCT (args->>'tenant_id', args->>'instance_id'))
			FROM river_job
			WHERE kind = $1 AND state = 'available'`, PlatformInstanceEgressSyncArgs{}.Kind()).Scan(&totalAvail, &distinctAvail); err != nil {
			t.Fatal(err)
		}
		t.Logf("[2pct_drifted_20_targets_3_triggers] wall=%v total_available=%d distinct_targets=%d duplicate_queued=%d",
			elapsed, totalAvail, distinctAvail, totalAvail-distinctAvail)
		if totalAvail != 20 || distinctAvail != 20 {
			t.Fatalf("got total=%d distinct=%d, want 20/20", totalAvail, distinctAvail)
		}
	})

	t.Run("mid_run_policy_edit_queues_exactly_one_followup_while_running", func(t *testing.T) {
		db, logger := startQueueDB(t)
		target := PlatformEgressTarget{TenantID: "tnt_mid", InstanceID: "ins_mid"}
		syncer := &fakePlatformInstanceEgressSyncer{
			targets: []PlatformEgressTarget{target},
			started: make(chan string, 4),
			block:   make(chan struct{}),
		}
		var unblockOnce sync.Once
		unblock := func() {
			unblockOnce.Do(func() { close(syncer.block) })
		}

		c := NewController(Options{Logger: logger, FetchPollInterval: 25 * time.Millisecond})
		c.SetEgressSyncer(syncer)
		ws := river.NewWorkers()
		river.AddWorker(ws, &platformInstanceEgressSyncWorker{c: c})
		client, err := river.NewClient(riverpgxv5.New(db.Pool()), &river.Config{
			Logger:  logger,
			Workers: ws,
			Queues: map[string]river.QueueConfig{
				QueuePlatformEgress: {
					MaxWorkers:        1,
					FetchCooldown:     25 * time.Millisecond,
					FetchPollInterval: 25 * time.Millisecond,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		c.queue = &Queue{client: client, pool: db.Pool(), logger: logger}
		if err := client.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = client.Stop(stopCtx)
		})
		t.Cleanup(unblock)

		if _, err := client.Insert(ctx, PlatformInstanceEgressSyncArgs(target), nil); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-syncer.started:
			if got != target.InstanceID {
				t.Fatalf("started instance = %q, want %q", got, target.InstanceID)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("initial platform instance egress sync did not start")
		}

		w := &platformEgressSyncWorker{c: c, pool: db.Pool()}
		job := &river.Job[PlatformEgressSyncArgs]{JobRow: &rivertype.JobRow{ID: 1, Kind: PlatformEgressSyncArgs{}.Kind()}}
		for range 3 {
			if err := w.Work(ctx, job); err != nil {
				t.Fatalf("platformEgressSyncWorker.Work mid-run: %v", err)
			}
		}

		var runningCnt, waitingCnt int
		if err := db.Pool().QueryRow(ctx, `
			SELECT
				count(*) FILTER (WHERE state = 'running'),
				count(*) FILTER (WHERE state IN ('available', 'pending', 'scheduled', 'retryable'))
			FROM river_job
			WHERE kind = $1 AND args->>'instance_id' = $2`,
			PlatformInstanceEgressSyncArgs{}.Kind(), target.InstanceID,
		).Scan(&runningCnt, &waitingCnt); err != nil {
			t.Fatal(err)
		}
		if runningCnt != 1 || waitingCnt != 1 {
			t.Fatalf("during active running job after 3 fan-out triggers: running=%d waiting=%d, want 1/1 (must queue follow-up while running, coalesce duplicates)",
				runningCnt, waitingCnt)
		}

		unblock()
		deadline := time.Now().Add(10 * time.Second)
		for syncer.calls.Load() < 2 {
			if time.Now().After(deadline) {
				t.Fatalf("mid-run follow-up job did not execute: calls=%d", syncer.calls.Load())
			}
			time.Sleep(20 * time.Millisecond)
		}
		for {
			var liveCnt int
			if err := db.Pool().QueryRow(ctx, `
				SELECT count(*) FROM river_job
				WHERE kind = $1 AND args->>'instance_id' = $2
				  AND state IN ('available', 'pending', 'scheduled', 'retryable', 'running')`,
				PlatformInstanceEgressSyncArgs{}.Kind(), target.InstanceID).Scan(&liveCnt); err != nil {
				t.Fatal(err)
			}
			if liveCnt == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("live jobs did not drain: %d remaining", liveCnt)
			}
			time.Sleep(20 * time.Millisecond)
		}
		if got := syncer.calls.Load(); got != 2 {
			t.Fatalf("total calls after draining = %d, want exactly 2 (initial + 1 coalesced follow-up)", got)
		}
	})

	t.Run("coalesces_scheduled_and_retryable_preserves_attempt_and_allows_after_completed", func(t *testing.T) {
		db, logger := startQueueDB(t)
		tSched := PlatformEgressTarget{TenantID: "tnt_s", InstanceID: "ins_sched"}
		tRetry := PlatformEgressTarget{TenantID: "tnt_s", InstanceID: "ins_retry"}
		tComp := PlatformEgressTarget{TenantID: "tnt_s", InstanceID: "ins_comp"}
		syncer := &fakePlatformInstanceEgressSyncer{targets: []PlatformEgressTarget{tSched, tRetry, tComp, tComp}}
		c := NewController(Options{Logger: logger})
		c.SetEgressSyncer(syncer)
		queue, _, err := NewQueue(db.Pool(), c, 0, logger)
		if err != nil {
			t.Fatal(err)
		}

		schedRes, err := queue.client.Insert(ctx, PlatformInstanceEgressSyncArgs(tSched), &river.InsertOpts{ScheduledAt: time.Now().UTC().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		retryRes, err := queue.client.Insert(ctx, PlatformInstanceEgressSyncArgs(tRetry), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state = 'retryable', attempt = 2, scheduled_at = now() + interval '10 seconds' WHERE id = $1`, retryRes.Job.ID); err != nil {
			t.Fatal(err)
		}
		compRes, err := queue.client.Insert(ctx, PlatformInstanceEgressSyncArgs(tComp), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state = 'completed', finalized_at = now() WHERE id = $1`, compRes.Job.ID); err != nil {
			t.Fatal(err)
		}

		w := &platformEgressSyncWorker{c: c, pool: db.Pool()}
		job := &river.Job[PlatformEgressSyncArgs]{JobRow: &rivertype.JobRow{ID: 1, Kind: PlatformEgressSyncArgs{}.Kind()}}
		if err := w.Work(ctx, job); err != nil {
			t.Fatalf("platformEgressSyncWorker.Work: %v", err)
		}

		countLive := func(instID string) int {
			t.Helper()
			var n int
			if err := db.Pool().QueryRow(ctx, `
				SELECT count(*) FROM river_job
				WHERE kind = $1 AND args->>'instance_id' = $2
				  AND state IN ('available', 'pending', 'scheduled', 'retryable', 'running')`,
				PlatformInstanceEgressSyncArgs{}.Kind(), instID).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if got := countLive(tSched.InstanceID); got != 1 {
			t.Fatalf("scheduled target live count = %d, want 1 (id=%d)", got, schedRes.Job.ID)
		}
		if got := countLive(tRetry.InstanceID); got != 1 {
			t.Fatalf("retryable target live count = %d, want 1", got)
		}
		var retryAttempt int
		if err := db.Pool().QueryRow(ctx, `SELECT attempt FROM river_job WHERE id = $1`, retryRes.Job.ID).Scan(&retryAttempt); err != nil {
			t.Fatal(err)
		}
		if retryAttempt != 2 {
			t.Fatalf("retryable job attempt = %d, want 2 (must preserve force=true retry state)", retryAttempt)
		}
		if got := countLive(tComp.InstanceID); got != 1 {
			t.Fatalf("completed target live count = %d, want 1 (deduped in-batch + allowed after completion)", got)
		}
	})

	t.Run("concurrent_fanout_xact_lock_deduplicates", func(t *testing.T) {
		db, logger := startQueueDB(t)
		syncer := &fakePlatformInstanceEgressSyncer{targets: makeTargets(50)}
		c := NewController(Options{Logger: logger})
		c.SetEgressSyncer(syncer)
		if _, _, err := NewQueue(db.Pool(), c, 0, logger); err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for i := range 4 {
			wg.Add(1)
			go func(id int64) {
				defer wg.Done()
				w := &platformEgressSyncWorker{c: c, pool: db.Pool()}
				job := &river.Job[PlatformEgressSyncArgs]{JobRow: &rivertype.JobRow{ID: id, Kind: PlatformEgressSyncArgs{}.Kind()}}
				if err := w.Work(ctx, job); err != nil {
					errs <- err
				}
			}(int64(i + 1))
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent Work: %v", err)
		}

		var totalAvail, distinctAvail int
		if err := db.Pool().QueryRow(ctx, `
			SELECT count(*), count(DISTINCT (args->>'tenant_id', args->>'instance_id'))
			FROM river_job
			WHERE kind = $1 AND state = 'available'`, PlatformInstanceEgressSyncArgs{}.Kind()).Scan(&totalAvail, &distinctAvail); err != nil {
			t.Fatal(err)
		}
		if totalAvail != 50 || distinctAvail != 50 {
			t.Fatalf("concurrent fanout: total=%d distinct=%d, want 50/50", totalAvail, distinctAvail)
		}
	})

	t.Run("max_conns_1_zero_deadlock", func(t *testing.T) {
		url := sharedPGPool.FreshMigratedDB(t)
		db, err := store.Open(ctx, url, 1, "opengent_app")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)

		logger := integrationDiscard
		syncer := &fakePlatformInstanceEgressSyncer{
			targets: makeTargets(5),
			onList: func(lctx context.Context) error {
				var one int
				return db.Pool().QueryRow(lctx, `SELECT 1`).Scan(&one)
			},
		}
		c := NewController(Options{Logger: logger})
		c.SetEgressSyncer(syncer)
		queue, _, err := NewQueue(db.Pool(), c, 0, logger)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := queue.client.Insert(ctx, PlatformEgressSyncArgs{}, nil); err != nil {
				t.Fatal(err)
			}
		}

		w := &platformEgressSyncWorker{c: c, pool: db.Pool()}
		job := &river.Job[PlatformEgressSyncArgs]{JobRow: &rivertype.JobRow{ID: 99, Kind: PlatformEgressSyncArgs{}.Kind()}}
		bctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		for range 2 {
			if err := w.Work(bctx, job); err != nil {
				t.Fatalf("max_conns=1 Work: %v", err)
			}
		}

		var queuedTriggers, queuedInsts int
		if err := db.Pool().QueryRow(bctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND state = 'available'`, PlatformEgressSyncArgs{}.Kind()).Scan(&queuedTriggers); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool().QueryRow(bctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND state = 'available'`, PlatformInstanceEgressSyncArgs{}.Kind()).Scan(&queuedInsts); err != nil {
			t.Fatal(err)
		}
		if queuedTriggers != 0 || queuedInsts != 5 {
			t.Fatalf("max_conns=1 result: queuedTriggers=%d queuedInsts=%d, want 0/5", queuedTriggers, queuedInsts)
		}
	})
}
