//go:build integration

package lifecycle

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

func startQueueDB(t *testing.T) (*store.Store, *slog.Logger) {
	t.Helper()
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	url, terminate, err := storetest.StartPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(terminate)
	if err := store.Migrate(ctx, url, logger); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, url, 5, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, logger
}

func TestPeriodicCapabilitySyncDeduplicatesOnlyActiveJobs(t *testing.T) {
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

// fakeEgressSyncer 记录出站同步次数；block 非空时每次同步先等待它（模拟同步执行期间发生的变更）。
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

// 出站同步执行期间放入的同步不能被当作重复丢弃（否则变更要等下一个 30 秒周期才下发，TestEgressRules 曾因此超时）。
func TestEgressSyncDuringARunningSyncRunsAgain(t *testing.T) {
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
	// 第一次同步仍在执行（已读过旧状态）时发生变更：必须再执行一次。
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

// 出站同步串行执行（并发时较旧的策略可能后发并覆盖版本摘要），并合并等待中的同步。
func TestEgressSyncIsSerializedAndCoalesced(t *testing.T) {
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

	// 另一个同步持有锁：本任务稍后再试，不执行同步，也不删除其他任务。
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

	// 拿到锁：删除等待中的同步（它们的变更已提交，本次读取包含）后执行一次，并释放锁。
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
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted`).Scan(&held); err != nil || held != 0 {
		t.Fatalf("the lock must be released after the sync: %d %v", held, err)
	}
}
