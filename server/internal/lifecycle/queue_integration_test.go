//go:build integration

package lifecycle

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

var (
	integrationDiscard = slog.New(slog.NewTextHandler(io.Discard, nil))
	sharedPGPool       = storetest.NewPostgresPool(func(ctx context.Context, dbURL string) error {
		return store.Migrate(ctx, dbURL, integrationDiscard)
	})
)

func TestMain(m *testing.M) {
	flag.Parse()
	if f := flag.Lookup("test.list"); f != nil && f.Value.String() != "" {
		os.Exit(m.Run())
	}
	code := m.Run()
	if err := sharedPGPool.Close(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "storetest: close shared postgres pool: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func startQueueDB(t *testing.T) (*store.Store, *slog.Logger) {
	t.Helper()
	ctx := context.Background()
	url := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, url, 5, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, integrationDiscard
}

func TestPeriodicCapabilitySyncDeduplicatesOnlyActiveJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)
	queue, _, err := NewQueue(db.Pool(), NewController(Options{Logger: logger}), 0, logger)
	if err != nil {
		t.Fatal(err)
	}

	insert := func() *rivertype.JobInsertResult {
		t.Helper()
		args, opts := periodicCapabilitySyncJob()
		result, err := queue.client.Insert(ctx, args, opts)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	legacy, err := queue.client.Insert(ctx, CapabilitySyncArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state='completed', finalized_at=now() WHERE id=$1`, legacy.Job.ID); err != nil {
		t.Fatal(err)
	}
	first := insert()
	if first.UniqueSkippedAsDuplicate || first.Job.MaxAttempts != 3 {
		t.Fatalf("first insert after a legacy completed job: duplicate=%v max_attempts=%d", first.UniqueSkippedAsDuplicate, first.Job.MaxAttempts)
	}
	waitingDuplicate := insert()
	if !waitingDuplicate.UniqueSkippedAsDuplicate || waitingDuplicate.Job.ID != first.Job.ID {
		t.Fatalf("waiting duplicate: skipped=%v ids=%d/%d", waitingDuplicate.UniqueSkippedAsDuplicate, first.Job.ID, waitingDuplicate.Job.ID)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state='running' WHERE id=$1`, first.Job.ID); err != nil {
		t.Fatal(err)
	}
	runningDuplicate := insert()
	if !runningDuplicate.UniqueSkippedAsDuplicate || runningDuplicate.Job.ID != first.Job.ID {
		t.Fatalf("running duplicate: skipped=%v ids=%d/%d", runningDuplicate.UniqueSkippedAsDuplicate, first.Job.ID, runningDuplicate.Job.ID)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state='completed', finalized_at=now() WHERE id=$1`, first.Job.ID); err != nil {
		t.Fatal(err)
	}
	afterCompletion := insert()
	if afterCompletion.UniqueSkippedAsDuplicate || afterCompletion.Job.ID == first.Job.ID {
		t.Fatalf("insert after completion: skipped=%v ids=%d/%d", afterCompletion.UniqueSkippedAsDuplicate, first.Job.ID, afterCompletion.Job.ID)
	}
}

type fakeEgressSyncer struct {
	calls   atomic.Int32
	started chan struct{}
	block   chan struct{}
}

func (f *fakeEgressSyncer) SyncEgress(ctx context.Context, _ time.Time) error {
	f.calls.Add(1)
	if f.started != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (f *fakeEgressSyncer) NotifyEgressExpiry(context.Context, string, string, time.Time) error {
	return nil
}

func TestEgressSyncDuringARunningSyncRunsAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)
	syncer := &fakeEgressSyncer{started: make(chan struct{}, 1), block: make(chan struct{})}
	c := NewController(Options{Logger: logger})
	c.SetEgressSyncer(syncer)
	queue, runner, err := NewQueue(db.Pool(), c, 4, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = runner.Stop(stopCtx)
	})

	if err := queue.EnqueueEgressSyncNow(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-syncer.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the first egress sync did not start")
	}
	if err := queue.EnqueueEgressSyncNow(ctx); err != nil {
		t.Fatal(err)
	}
	close(syncer.block)
	deadline := time.Now().Add(10 * time.Second)
	for syncer.calls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("a change during a running egress sync was dropped: %d syncs", syncer.calls.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestEgressSyncIsSerializedAndCoalesced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)
	syncer := &fakeEgressSyncer{}
	c := NewController(Options{Logger: logger})
	c.SetEgressSyncer(syncer)
	queue, _, err := NewQueue(db.Pool(), c, 0, logger)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for range 3 {
		res, err := queue.client.Insert(ctx, EgressSyncArgs{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.UniqueSkippedAsDuplicate {
			t.Fatal("egress syncs must not be deduplicated")
		}
		ids = append(ids, res.Job.ID)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state = 'running', attempt = 1, attempted_at = now() WHERE id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	w := &egressSyncWorker{c: c, pool: db.Pool()}
	job := &river.Job[EgressSyncArgs]{JobRow: &rivertype.JobRow{ID: ids[0], Kind: EgressSyncArgs{}.Kind()}}
	count := func(state string) int {
		t.Helper()
		var n int
		if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = 'egress_sync' AND state = $1`, state).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	other, err := db.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, `SELECT pg_advisory_lock(`+egressSyncLockID+`)`); err != nil {
		t.Fatal(err)
	}
	var snooze *river.JobSnoozeError
	if err := w.Work(ctx, job); !errors.As(err, &snooze) || syncer.calls.Load() != 0 || count("available") != 2 {
		t.Fatalf("a sync holding the lock must make others wait: %v, %d syncs, %d available", err, syncer.calls.Load(), count("available"))
	}
	if _, err := other.Exec(ctx, `SELECT pg_advisory_unlock(`+egressSyncLockID+`)`); err != nil {
		t.Fatal(err)
	}
	other.Release()

	if err := w.Work(ctx, job); err != nil || syncer.calls.Load() != 1 {
		t.Fatalf("sync: %v, %d syncs", err, syncer.calls.Load())
	}
	if n := count("available"); n != 0 {
		t.Fatalf("queued egress syncs must be coalesced: %d left", n)
	}
	if n := count("running"); n != 1 {
		t.Fatalf("the running sync must not be deleted: %d", n)
	}
	var held int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&held); err != nil || held != 0 {
		t.Fatalf("the lock must be released after the sync: %d %v", held, err)
	}
}

type fakeImageBuildSweeper struct {
	mu      atomic.Bool
	started chan struct{}
	block   chan struct{}
	calls   atomic.Int32
}

func (f *fakeImageBuildSweeper) SweepImageBuilds(ctx context.Context, now time.Time) error {
	_, err := f.TrySweepImageBuilds(ctx, now, nil)
	return err
}

func (f *fakeImageBuildSweeper) TrySweepImageBuilds(ctx context.Context, _ time.Time, onLocked func(context.Context) error) (bool, error) {
	if !f.mu.CompareAndSwap(false, true) {
		return false, nil
	}
	defer f.mu.Store(false)
	if onLocked != nil {
		if err := onLocked(ctx); err != nil {
			return true, err
		}
	}
	n := f.calls.Add(1)
	if n == 1 && f.started != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
		select {
		case <-f.block:
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
	return true, nil
}

func TestImageBuildSweepDuringRunningSweepRunsAgainAndCoalesces(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)
	sweeper := &fakeImageBuildSweeper{started: make(chan struct{}, 1), block: make(chan struct{})}
	c := NewController(Options{Logger: logger})
	c.SetImageBuildSweeper(sweeper)
	queue, runner, err := NewQueue(db.Pool(), c, 4, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = runner.Stop(stopCtx)
	})

	if err := queue.EnqueueImageBuildSweepNow(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sweeper.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the first image build sweep did not start")
	}
	for range 3 {
		if err := queue.EnqueueImageBuildSweepNow(ctx); err != nil {
			t.Fatal(err)
		}
	}
	close(sweeper.block)
	deadline := time.Now().Add(10 * time.Second)
	for sweeper.calls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("an image build sweep enqueued mid-run was dropped: %d sweeps", sweeper.calls.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type legacyProbeWorker struct {
	river.WorkerDefaults[OperationArgs]
	touched atomic.Int32
}

func (w *legacyProbeWorker) Work(context.Context, *river.Job[OperationArgs]) error {
	w.touched.Add(1)
	return nil
}

func TestOperationQueueV2HandoffAndLegacyIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO users (id, email, name) VALUES ('usr_qh', 'qh@example.com', 'QH');
			INSERT INTO runtime_versions (id, version, image_ref, t3_version, agent_constraints)
			VALUES ('rtv_qh', '0.1.0', 'registry.test/runtime@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', '0.1.0', '{}');
			INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ('tnt_qh', 'QH', 'qh', 'pln_default', 'zh-CN', 'Asia/Shanghai');
			INSERT INTO projects (id, tenant_id, name, slug) VALUES ('prj_qh', 'tnt_qh', 'PQH', 'pqh');
			INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level)
			VALUES ('ins_qh', 'tnt_qh', 'prj_qh', 'usr_qh', 'qh', 'restarting', 'running', 'c', 1000, 1000, 1000, 'rtv_qh', 'registry.test/runtime@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 'standard');
		`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	ctl := NewController(Options{Logger: logger, Store: db})
	queue, _, err := NewQueue(db.Pool(), ctl, 0, logger)
	if err != nil {
		t.Fatal(err)
	}

	legacyProbe := &legacyProbeWorker{}
	legacyWorkers := river.NewWorkers()
	river.AddWorker(legacyWorkers, legacyProbe)
	legacyClient, err := river.NewClient(riverpgxv5.New(db.Pool()), &river.Config{
		Logger:  logger,
		Workers: legacyWorkers,
		Queues:  map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyClient.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = legacyClient.Stop(context.Background()) })

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: "tnt_qh"}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, worker_version, withdraw_reason, actor_type)
			VALUES ('op_v2_only', 'tnt_qh', 'prj_qh', 'ins_qh', 'start', 'running', 'await_stop', 2, 'unschedulable', 'user')`); err != nil {
			return err
		}
		return queue.EnqueueOperation(ctx, tx, "tnt_qh", "op_v2_only")
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := legacyProbe.touched.Load(); got != 0 {
		t.Fatalf("legacy N-1 worker dequeued v2 operation %d times, want 0", got)
	}
	_ = legacyClient.Stop(ctx)

	var defaultJobID int64
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: "tnt_qh"}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM operations WHERE id = 'op_v2_only'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, worker_version, actor_type)
			VALUES ('op_handoff', 'tnt_qh', 'prj_qh', 'ins_qh', 'restart', 'running', 'await_stop', 1, 1, 'user')`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE operations SET phase = 'ensure', attempts = 0 WHERE id = 'op_handoff'`); err != nil {
			return err
		}
		ins, err := queue.client.InsertTx(ctx, tx, OperationArgs{TenantID: "tnt_qh", OperationID: "op_handoff"}, &river.InsertOpts{
			Queue:       river.QueueDefault,
			MaxAttempts: 10,
			UniqueOpts:  river.UniqueOpts{ByArgs: true},
		})
		if err != nil {
			return err
		}
		defaultJobID = ins.Job.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state = 'running', attempt = 1, attempted_at = now() WHERE id = $1`, defaultJobID); err != nil {
		t.Fatal(err)
	}

	w := &operationWorker{c: ctl}
	err = w.Work(ctx, &river.Job[OperationArgs]{
		JobRow: &rivertype.JobRow{ID: defaultJobID, Queue: river.QueueDefault, Kind: OperationArgs{}.Kind(), State: rivertype.JobStateRunning, Attempt: 1},
		Args:   OperationArgs{TenantID: "tnt_qh", OperationID: "op_handoff"},
	})
	if err != nil {
		t.Fatalf("handoff from default queue failed: %v", err)
	}

	var defaultState string
	if err := db.Pool().QueryRow(ctx, `SELECT state FROM river_job WHERE id = $1`, defaultJobID).Scan(&defaultState); err != nil {
		t.Fatal(err)
	}
	if defaultState != string(rivertype.JobStateCompleted) {
		t.Fatalf("handed-off default job state right after transaction commit = %q, want %q", defaultState, rivertype.JobStateCompleted)
	}

	var v2Count int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE queue = $1 AND state = 'available'`, QueueOperationV2).Scan(&v2Count); err != nil {
		t.Fatal(err)
	}
	if v2Count < 1 {
		t.Fatalf("expected handed-off job in %s, got %d", QueueOperationV2, v2Count)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: "tnt_qh"}, func(q *sqlc.Queries, _ pgx.Tx) error {
		updated, err := q.BeginOperationCommand(ctx, sqlc.BeginOperationCommandParams{
			TenantID: "tnt_qh", ID: "op_handoff", Phase: phaseAwaitEnsure,
		})
		if err != nil {
			return err
		}
		if updated.WorkerVersion != 2 || updated.Attempts != 2 || updated.PhaseAttempts != 1 {
			t.Fatalf("after Old->New restart handoff: worker_version=%d attempts=%d phase_attempts=%d, want 2/2/1",
				updated.WorkerVersion, updated.Attempts, updated.PhaseAttempts)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var unscopedOps int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM operations WHERE worker_version >= 2 AND status IN ('pending', 'running')`).Scan(&unscopedOps); err != nil {
		t.Fatal(err)
	}
	if unscopedOps != 0 {
		t.Fatalf("expected FORCE RLS unscoped count=0 on non-superuser role, got %d", unscopedOps)
	}
	var scopedJobs, scopedOps int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT
				(SELECT count(*) FROM river_job WHERE queue = 'instance_operation_v2' AND state IN ('available', 'pending', 'running', 'retryable', 'scheduled')),
				(SELECT count(*) FROM operations WHERE worker_version >= 2 AND status IN ('pending', 'running'))
		`).Scan(&scopedJobs, &scopedOps)
	}); err != nil {
		t.Fatal(err)
	}
	if scopedJobs < 1 || scopedOps != 1 {
		t.Fatalf("platform-scoped rollback check = (jobs=%d, ops=%d), want (>=1, 1)", scopedJobs, scopedOps)
	}

	drainCtl := NewController(Options{Logger: logger, Store: db, DrainV2Only: true})
	drainQueue, drainRunner, err := NewQueue(db.Pool(), drainCtl, 2, logger)
	if err != nil {
		t.Fatal(err)
	}
	var untouchedDefaultID int64
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: "tnt_qh"}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE id = 'op_handoff'`); err != nil {
			return err
		}
		insDef, err := drainQueue.client.InsertTx(ctx, tx, OperationArgs{TenantID: "tnt_qh", OperationID: "op_default_stay"}, &river.InsertOpts{
			Queue: river.QueueDefault,
		})
		if err != nil {
			return err
		}
		untouchedDefaultID = insDef.Job.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := drainRunner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = drainRunner.Stop(context.Background()) })

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var left int
		if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE queue = $1 AND state IN ('available', 'running')`, QueueOperationV2).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	var defState string
	if err := db.Pool().QueryRow(ctx, `SELECT state FROM river_job WHERE id = $1`, untouchedDefaultID).Scan(&defState); err != nil {
		t.Fatal(err)
	}
	if defState != string(rivertype.JobStateAvailable) {
		t.Fatalf("DrainV2Only consumed default queue job (state=%q, want available)", defState)
	}
	var sweepCount int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind <> $1`, OperationArgs{}.Kind()).Scan(&sweepCount); err != nil {
		t.Fatal(err)
	}
	if sweepCount != 0 {
		t.Fatalf("DrainV2Only enqueued %d periodic sweep jobs, want 0", sweepCount)
	}
}

func TestWakeOperationWakesSnoozedJobWithoutRevivingCompletedJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)
	queue, _, err := NewQueue(db.Pool(), NewController(Options{Logger: logger}), 0, logger)
	if err != nil {
		t.Fatal(err)
	}

	future := time.Now().UTC().Add(2 * time.Minute)
	scheduledJob, err := queue.client.Insert(ctx, OperationArgs{
		TenantID: "tnt_test", OperationID: "op_snoozed",
	}, &river.InsertOpts{ScheduledAt: future})
	if err != nil {
		t.Fatal(err)
	}
	availFutureJob, err := queue.client.Insert(ctx, CapabilityAutoRestartOpArgs{
		TenantID: "tnt_test", OperationID: "op_fast_snoozed",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state='available', scheduled_at=now() + interval '30 seconds' WHERE id=$1`, availFutureJob.Job.ID); err != nil {
		t.Fatal(err)
	}
	completedJob, err := queue.client.Insert(ctx, OperationArgs{
		TenantID: "tnt_test", OperationID: "op_completed",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state='completed', finalized_at=now(), scheduled_at=now() + interval '30 seconds' WHERE id=$1`, completedJob.Job.ID); err != nil {
		t.Fatal(err)
	}

	queue.WakeOperation(ctx, "op_snoozed")
	queue.WakeOperation(ctx, "op_fast_snoozed")
	queue.WakeOperation(ctx, "op_completed")

	for _, id := range []int64{scheduledJob.Job.ID, availFutureJob.Job.ID} {
		var state string
		var readyNow bool
		if err := db.Pool().QueryRow(ctx, `SELECT state, scheduled_at <= now() FROM river_job WHERE id=$1`, id).Scan(&state, &readyNow); err != nil {
			t.Fatal(err)
		}
		if state != string(rivertype.JobStateAvailable) || !readyNow {
			t.Fatalf("job %d not woken: state=%q readyNow=%v", id, state, readyNow)
		}
	}

	var compState string
	if err := db.Pool().QueryRow(ctx, `SELECT state FROM river_job WHERE id=$1`, completedJob.Job.ID).Scan(&compState); err != nil {
		t.Fatal(err)
	}
	if compState != string(rivertype.JobStateCompleted) {
		t.Fatalf("completed job was revived to %q", compState)
	}
}

func TestReenqueueOperationClearsLegacyCompletedUniqueMask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)
	queue, _, err := NewQueue(db.Pool(), NewController(Options{Logger: logger}), 0, logger)
	if err != nil {
		t.Fatal(err)
	}

	legacyOpts := &river.InsertOpts{
		Queue:       QueueOperationV2,
		MaxAttempts: 10,
		UniqueOpts: river.UniqueOpts{
			ByArgs:  true,
			ByQueue: true,
			ByState: rivertype.UniqueOptsByStateDefault(),
		},
	}
	legacy, err := queue.client.Insert(ctx, OperationArgs{TenantID: "tnt_re", OperationID: "op_legacy_comp"}, legacyOpts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(ctx, `UPDATE river_job SET state='completed', finalized_at=now() WHERE id=$1`, legacy.Job.ID); err != nil {
		t.Fatal(err)
	}

	st, err := queue.OperationJobState(ctx, nil, "tnt_re", "op_legacy_comp")
	if err != nil {
		t.Fatal(err)
	}
	if st.Live || st.DeadCount != 1 {
		t.Fatalf("OperationJobState after completed job = %+v, want live=false dead_count=1", st)
	}

	tx, err := db.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inserted, err := queue.ReenqueueOperation(ctx, tx, "tnt_re", "op_legacy_comp")
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !inserted {
		t.Fatal("ReenqueueOperation was blocked by legacy completed job unique mask")
	}

	tx2, err := db.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inserted2, err := queue.ReenqueueOperation(ctx, tx2, "tnt_re", "op_legacy_comp")
	if err != nil {
		_ = tx2.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if inserted2 {
		t.Fatal("ReenqueueOperation must deduplicate while an active job is live")
	}
}
