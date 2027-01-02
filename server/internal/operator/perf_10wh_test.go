package operator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func newPerf10WHK8sClient(b *testing.B, getDelay, updateDelay time.Duration, gets, updates, updateBytes *atomic.Int64, conflictEvery int64) client.Client {
	b.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		b.Fatal(err)
	}
	var updateCalls atomic.Int64
	return fake.NewClientBuilder().WithScheme(scheme).WithGlobalResourceVersionCounter().
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if gets != nil {
					gets.Add(1)
				}
				if getDelay > 0 {
					time.Sleep(getDelay)
				}
				return cl.Get(ctx, key, obj, opts...)
			},
			Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				n := updateCalls.Add(1)
				if updates != nil {
					updates.Add(1)
				}
				if updateBytes != nil {
					if cm, ok := obj.(*corev1.ConfigMap); ok {
						for _, v := range cm.Data {
							updateBytes.Add(int64(len(v)))
						}
					}
				}
				if updateDelay > 0 {
					time.Sleep(updateDelay)
				}
				if conflictEvery > 0 && n%conflictEvery == 0 {
					return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, obj.GetName(), fmt.Errorf("injected conflict #%d", n))
				}
				return cl.Update(ctx, obj, opts...)
			},
		}).Build()
}

func BenchmarkPerf10WHReportOperationFullDurable(b *testing.B) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	const preloadEntries = 2000
	const concurrentOps = 50
	const apiLatency = 15 * time.Millisecond

	var totalGets, totalUpdates, totalUpdateBytes, totalWallNS atomic.Int64

	b.ResetTimer()
	for iter := range b.N {
		b.StopTimer()
		var gets, updates, updateBytes atomic.Int64
		cli := newPerf10WHK8sClient(b, apiLatency, apiLatency, &gets, &updates, &updateBytes, 0)
		st := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		a := New(newFake(), nil, logger)
		a.SetSender(&countingBenchSender{failAfter: -1})
		if err := a.SetResultStore(ctx, st); err != nil {
			b.Fatal(err)
		}
		a.mu.Lock()
		for i := range preloadEntries {
			id := fmt.Sprintf("ins_hist_%05d", i)
			opID := fmt.Sprintf("op_01k000000000000000%06d.1", i)
			tr := &trackedOperatorResult{
				res: &tunnelv1.OperationResult{
					OperationId: opID,
					Ok:          true,
					Message:     "stopped cleanly after graceful drain",
				},
				fenceSeq:        uint64(i + 1), //nolint:gosec // non-negative
				persisted:       true,
				durableRequired: true,
			}
			a.putResultLocked(id, tr, false)
		}
		a.mu.Unlock()
		a.persistPendingBestEffort(ctx)

		gets.Store(0)
		updates.Store(0)
		updateBytes.Store(0)

		b.StartTimer()
		t0 := time.Now()
		var wg sync.WaitGroup
		wg.Add(concurrentOps)
		for i := range concurrentOps {
			instID := fmt.Sprintf("ins_conc_%04d", i)
			opID := fmt.Sprintf("op_01k999999999999%03d%06d.1", iter%1000, i)
			fence := uint64((iter+1)*10000 + i + 1) //nolint:gosec // positive
			res := &tunnelv1.OperationResult{
				OperationId:           opID,
				Ok:                    true,
				StorageAbsentVerified: true,
			}
			go func() {
				defer wg.Done()
				a.reportOperationFull(ctx, instID, "", fence, res, true, false, false, false, true)
			}()
		}
		wg.Wait()
		a.Wait()
		totalWallNS.Add(time.Since(t0).Nanoseconds())
		b.StopTimer()

		totalGets.Add(gets.Load())
		totalUpdates.Add(updates.Load())
		totalUpdateBytes.Add(updateBytes.Load())
	}
	b.ReportMetric(float64(totalGets.Load())/float64(b.N), "k8s_gets/op")
	b.ReportMetric(float64(totalUpdates.Load())/float64(b.N), "k8s_updates/op")
	b.ReportMetric(float64(totalUpdateBytes.Load())/float64(b.N), "cm_bytes/op")
	b.ReportMetric(float64(totalWallNS.Load())/float64(b.N)/1e6, "wall_ms/op")
}

func BenchmarkPerf10WHConfigMapResultStoreSave(b *testing.B) {
	ctx := context.Background()
	buildSnap := func(n int) ResultSnapshot {
		snap := ResultSnapshot{
			Pending: make(map[string]StoredOperatorResult, n/2),
			Last:    make(map[string]StoredOperatorResult, n/2),
		}
		for i := range n / 2 {
			snap.Pending[fmt.Sprintf("ins_p_%04d", i)] = StoredOperatorResult{
				OperationID: fmt.Sprintf("op_01k000000000000000%06d.1", i),
				Ok:          true,
				FenceSeq:    uint64(i + 1), //nolint:gosec // non-negative
				Durable:     true,
			}
		}
		for i := range n / 2 {
			snap.Last[fmt.Sprintf("ins_l_%04d", i)] = StoredOperatorResult{
				OperationID: fmt.Sprintf("op_01k000000000000001%06d.1", i),
				Ok:          true,
				FenceSeq:    uint64(i + 1), //nolint:gosec // non-negative
				Durable:     true,
			}
		}
		return snap
	}

	b.Run("Normal_1000Entries_5msLatency", func(b *testing.B) {
		var gets, updates, updateBytes atomic.Int64
		cli := newPerf10WHK8sClient(b, 5*time.Millisecond, 5*time.Millisecond, &gets, &updates, &updateBytes, 0)
		st := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		if _, err := st.Load(ctx); err != nil {
			b.Fatal(err)
		}
		snap := buildSnap(1000)
		if err := st.Save(ctx, snap); err != nil {
			b.Fatal(err)
		}
		gets.Store(0)
		updates.Store(0)
		updateBytes.Store(0)
		b.ResetTimer()
		for i := range b.N {
			snap.Pending["ins_p_0000"] = StoredOperatorResult{
				OperationID: fmt.Sprintf("op_01k000000000000999%06d.1", i),
				Ok:          true,
				FenceSeq:    uint64(i + 1000), //nolint:gosec // non-negative
				Durable:     true,
			}
			if err := st.Save(ctx, snap); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(gets.Load())/float64(b.N), "k8s_gets/op")
		b.ReportMetric(float64(updates.Load())/float64(b.N), "k8s_updates/op")
	})

	b.Run("Bad_ConflictEvery3rdUpdate", func(b *testing.B) {
		var gets, updates, updateBytes atomic.Int64
		cli := newPerf10WHK8sClient(b, 2*time.Millisecond, 2*time.Millisecond, &gets, &updates, &updateBytes, 3)
		st := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		if _, err := st.Load(ctx); err != nil {
			b.Fatal(err)
		}
		snap := buildSnap(200)
		if err := st.Save(ctx, snap); err != nil {
			b.Fatal(err)
		}
		gets.Store(0)
		updates.Store(0)
		updateBytes.Store(0)
		b.ResetTimer()
		for i := range b.N {
			snap.Pending["ins_p_0000"] = StoredOperatorResult{
				OperationID: fmt.Sprintf("op_01k000000000000888%06d.1", i),
				Ok:          true,
				FenceSeq:    uint64(i + 1000), //nolint:gosec // non-negative
				Durable:     true,
			}
			if err := st.Save(ctx, snap); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(gets.Load())/float64(b.N), "k8s_gets/op")
		b.ReportMetric(float64(updates.Load())/float64(b.N), "k8s_updates/op")
	})
}

func BenchmarkPerf10WHMigrationLeaseWALSave(b *testing.B) {
	ctx := context.Background()
	var gets, updates, updateBytes atomic.Int64
	cli := newPerf10WHK8sClient(b, 5*time.Millisecond, 5*time.Millisecond, &gets, &updates, &updateBytes, 0)
	wal := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
	if _, err := wal.Load(ctx); err != nil {
		b.Fatal(err)
	}
	snap := MigrationLeaseWALSnapshot{
		Version:               1,
		ActiveMigrationLeases: map[string]map[string]*MigrationLeaseRecord{},
		RevokedFences:         map[string]map[string]uint64{},
	}
	for i := range 50 {
		instID := fmt.Sprintf("ins_mig_%03d", i)
		snap.RevokedFences[instID] = map[string]uint64{"nml_1": uint64(i + 1)} //nolint:gosec // positive
	}
	if err := wal.Save(ctx, snap); err != nil {
		b.Fatal(err)
	}
	gets.Store(0)
	updates.Store(0)
	b.ResetTimer()
	for i := range b.N {
		snap.RevokedFences["ins_mig_000"]["nml_1"] = uint64(i + 100) //nolint:gosec // positive
		if err := wal.Save(ctx, snap); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(gets.Load())/float64(b.N), "k8s_gets/op")
	b.ReportMetric(float64(updates.Load())/float64(b.N), "k8s_updates/op")
}

func TestPerf10WHConfigMapResultStoreOptimisticUpdateAndFencing(t *testing.T) {
	ctx := context.Background()
	var gets, updates atomic.Int64
	base := newUIDAssigningClient(t)
	cli := interceptor.NewClient(base.Client.(client.WithWatch), interceptor.Funcs{
		Create: func(ctx context.Context, _ client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			return base.Create(ctx, obj, opts...)
		},
		Get: func(ctx context.Context, _ client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			gets.Add(1)
			return base.Get(ctx, key, obj, opts...)
		},
		Update: func(ctx context.Context, _ client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			updates.Add(1)
			return base.Update(ctx, obj, opts...)
		},
	})

	s1 := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	if _, err := s1.Load(ctx); err != nil {
		t.Fatal(err)
	}
	gets.Store(0)
	updates.Store(0)

	for i := range 5 {
		snap := ResultSnapshot{
			Pending: map[string]StoredOperatorResult{
				"ins_opt": {OperationID: fmt.Sprintf("op_%d.1", i), Ok: true, FenceSeq: uint64(i + 1), Durable: true}, //nolint:gosec // non-negative
			},
		}
		if err := s1.Save(ctx, snap); err != nil {
			t.Fatalf("Save %d: %v", i, err)
		}
	}
	if gets.Load() != 0 || updates.Load() != 5 {
		t.Fatalf("expected 0 Gets and 5 optimistic Updates, got gets=%d updates=%d", gets.Load(), updates.Load())
	}

	var cm corev1.ConfigMap
	if err := base.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap}, &cm); err != nil {
		t.Fatal(err)
	}
	if cm.Annotations == nil {
		cm.Annotations = map[string]string{}
	}
	cm.Annotations["benign"] = "rv-bump"
	if err := base.Update(ctx, &cm); err != nil {
		t.Fatal(err)
	}
	gets.Store(0)
	updates.Store(0)
	if err := s1.Save(ctx, ResultSnapshot{
		Pending: map[string]StoredOperatorResult{"ins_opt": {OperationID: "op_after_409.1", Ok: true, FenceSeq: 10, Durable: true}},
	}); err != nil {
		t.Fatalf("benign 409 fallback failed: %v", err)
	}
	if gets.Load() != 1 || updates.Load() != 2 {
		t.Fatalf("benign 409 fallback counts: gets=%d updates=%d, want 1/2", gets.Load(), updates.Load())
	}
	gets.Store(0)
	updates.Store(0)
	if err := s1.Save(ctx, ResultSnapshot{
		Pending: map[string]StoredOperatorResult{"ins_opt": {OperationID: "op_rewarmed.1", Ok: true, FenceSeq: 11, Durable: true}},
	}); err != nil {
		t.Fatalf("post-409 rewarmed Save failed: %v", err)
	}
	if gets.Load() != 0 || updates.Load() != 1 {
		t.Fatalf("rewarmed Save should skip Get: gets=%d updates=%d", gets.Load(), updates.Load())
	}

	s2 := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	if _, err := s2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s1.Save(ctx, ResultSnapshot{
		Pending: map[string]StoredOperatorResult{"ins_stale": {OperationID: "op_stale.1", Ok: true, Durable: true}},
	}); !errors.Is(err, ErrResultStoreFenced) {
		t.Fatalf("fenced s1 Save after s2 Load = %v, want ErrResultStoreFenced", err)
	}
	p, _, exists, err := readConfigMapPayload(ctx, base)
	if err != nil || !exists {
		t.Fatalf("read CM: exists=%v err=%v", exists, err)
	}
	if _, leaked := p.Results["ins_stale"]; leaked {
		t.Fatal("fenced s1 overwrote s2 ConfigMap")
	}

	if err := base.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap}}); err != nil {
		t.Fatal(err)
	}
	if err := s2.Save(ctx, ResultSnapshot{
		Pending: map[string]StoredOperatorResult{"ins_del": {OperationID: "op_del.1", Ok: true, Durable: true}},
	}); !errors.Is(err, ErrResultStoreFenced) {
		t.Fatalf("s2 Save after 404 delete = %v, want ErrResultStoreFenced", err)
	}
}

func TestPerf10WHMigrationLeaseWALOptimisticUpdateAndFencing(t *testing.T) {
	ctx := context.Background()
	var gets, updates atomic.Int64
	base := newUIDAssigningClient(t)
	cli := interceptor.NewClient(base.Client.(client.WithWatch), interceptor.Funcs{
		Create: func(ctx context.Context, _ client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			return base.Create(ctx, obj, opts...)
		},
		Get: func(ctx context.Context, _ client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			gets.Add(1)
			return base.Get(ctx, key, obj, opts...)
		},
		Update: func(ctx context.Context, _ client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			updates.Add(1)
			return base.Update(ctx, obj, opts...)
		},
	})

	wal1 := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
	if _, err := wal1.Load(ctx); err != nil {
		t.Fatal(err)
	}
	gets.Store(0)
	updates.Store(0)
	for i := range 4 {
		snap := MigrationLeaseWALSnapshot{
			Version:       1,
			RevokedFences: map[string]map[string]uint64{"ins_m": {"nml_1": uint64(i + 1)}}, //nolint:gosec // positive
		}
		if err := wal1.Save(ctx, snap); err != nil {
			t.Fatalf("WAL Save %d: %v", i, err)
		}
	}
	if gets.Load() != 0 || updates.Load() != 4 {
		t.Fatalf("expected 0 Gets and 4 optimistic WAL Updates, got gets=%d updates=%d", gets.Load(), updates.Load())
	}

	wal2 := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
	if _, err := wal2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := wal1.Save(ctx, MigrationLeaseWALSnapshot{
		Version:       1,
		RevokedFences: map[string]map[string]uint64{"ins_m": {"nml_1": 99}},
	}); !errors.Is(err, ErrMigrationLeaseWALFenced) {
		t.Fatalf("fenced wal1 Save = %v, want ErrMigrationLeaseWALFenced", err)
	}
	if err := base.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "opengent-system", Name: DefaultMigrationLeaseConfigMap}}); err != nil {
		t.Fatal(err)
	}
	if err := wal2.Save(ctx, MigrationLeaseWALSnapshot{
		Version:       1,
		RevokedFences: map[string]map[string]uint64{"ins_m": {"nml_1": 100}},
	}); !errors.Is(err, ErrMigrationLeaseWALFenced) {
		t.Fatalf("deleted wal2 Save = %v, want ErrMigrationLeaseWALFenced", err)
	}
}

func TestPerf10WHGroupCommitPersistBeforeSendAndCoalescedDelivery(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("group_commit_batches_concurrent_callers_and_coalesces_delivery", func(t *testing.T) {
		var gets, updates atomic.Int64
		base := newUIDAssigningClient(t)
		cli := interceptor.NewClient(base.Client.(client.WithWatch), interceptor.Funcs{
			Create: func(ctx context.Context, _ client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				return base.Create(ctx, obj, opts...)
			},
			Get: func(ctx context.Context, _ client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				gets.Add(1)
				return base.Get(ctx, key, obj, opts...)
			},
			Update: func(ctx context.Context, _ client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				updates.Add(1)
				time.Sleep(15 * time.Millisecond)
				return base.Update(ctx, obj, opts...)
			},
		})
		st := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		a := New(newFake(), nil, logger)
		a.SetSender(&countingBenchSender{failAfter: -1})
		if err := a.SetResultStore(ctx, st); err != nil {
			t.Fatal(err)
		}
		a.batchState().flushDelay = 30 * time.Millisecond
		gets.Store(0)
		updates.Store(0)

		const n = 30
		var wg sync.WaitGroup
		wg.Add(n)
		for i := range n {
			instID := fmt.Sprintf("ins_gc_%02d", i)
			res := &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_gc_%02d.1", i), Ok: true, StorageAbsentVerified: true}
			fence := uint64(i + 1) //nolint:gosec // positive
			go func() {
				defer wg.Done()
				a.reportOperationFull(ctx, instID, "", fence, res, true, false, false, false, true)
			}()
		}
		wg.Wait()
		a.Close()

		if gets.Load() != 0 {
			t.Fatalf("expected 0 K8s Gets with cached RV, got %d", gets.Load())
		}
		if updates.Load() > 6 {
			t.Fatalf("expected group commit + coalesced delivery to use <= 6 Updates for %d concurrent ops, got %d", n, updates.Load())
		}
		p, _, exists, err := readConfigMapPayload(ctx, base)
		if err != nil || !exists {
			t.Fatalf("read CM: exists=%v err=%v", exists, err)
		}
		if len(p.Results) != 0 {
			t.Fatalf("expected all delivered results cleared from Pending after Close, got %d", len(p.Results))
		}
		if len(p.Last) != n {
			t.Fatalf("expected all %d durable results in Last, got %d", n, len(p.Last))
		}
	})

	t.Run("save_failure_returns_error_to_all_waiters_and_keeps_memory_clean", func(t *testing.T) {
		a := New(newFake(), nil, logger)
		gate := make(chan struct{})
		store := &blockingFailStore{gate: gate, err: errors.New("etcd unavailable")}
		if err := a.SetResultStore(ctx, store); err != nil {
			t.Fatal(err)
		}
		const n = 8
		errs := make([]error, n)
		recs := make([]bool, n)
		pers := make([]bool, n)
		var wg sync.WaitGroup
		wg.Add(n)
		for i := range n {
			go func(idx int) {
				defer wg.Done()
				r, p, err := a.recordResultForReplayOpts(ctx, fmt.Sprintf("ins_fail_%d", idx), uint64(idx+1), &tunnelv1.OperationResult{ //nolint:gosec // positive
					OperationId: fmt.Sprintf("op_fail_%d.1", idx), Ok: true,
				}, true, false, false, true)
				recs[idx], pers[idx], errs[idx] = r, p, err
			}(i)
		}
		time.Sleep(15 * time.Millisecond)
		close(gate)
		wg.Wait()
		for i := range n {
			if errs[i] == nil || !strings.Contains(errs[i].Error(), "etcd unavailable") || recs[i] || pers[i] {
				t.Fatalf("caller %d = (rec=%v, pers=%v, err=%v), want failure with no persistence", i, recs[i], pers[i], errs[i])
			}
		}
		a.mu.Lock()
		pendLen, lastLen := len(a.pendingResults), len(a.lastResults)
		a.mu.Unlock()
		if pendLen != 0 || lastLen != 0 {
			t.Fatalf("failed batch leaked entries into memory: pending=%d last=%d", pendLen, lastLen)
		}
	})

	t.Run("canceled_follower_unblocks_immediately_while_live_follower_commits", func(t *testing.T) {
		a := New(newFake(), nil, logger)
		started := make(chan struct{})
		release := make(chan struct{})
		store := &gatedMemResultStore{started: started, release: release}
		if err := a.SetResultStore(ctx, store); err != nil {
			t.Fatal(err)
		}

		leaderDone := make(chan error, 1)
		go func() {
			_, _, err := a.recordResultForReplayOpts(ctx, "ins_lead", 1, &tunnelv1.OperationResult{OperationId: "op_lead.1", Ok: true}, true, false, false, true)
			leaderDone <- err
		}()
		<-started

		cancelCtx, cancel := context.WithCancel(ctx)
		cancelDone := make(chan error, 1)
		go func() {
			_, _, err := a.recordResultForReplayOpts(cancelCtx, "ins_canceled", 2, &tunnelv1.OperationResult{OperationId: "op_canceled.1", Ok: true}, true, false, false, true)
			cancelDone <- err
		}()
		liveDone := make(chan error, 1)
		go func() {
			_, _, err := a.recordResultForReplayOpts(ctx, "ins_live", 3, &tunnelv1.OperationResult{OperationId: "op_live.1", Ok: true}, true, false, false, true)
			liveDone <- err
		}()
		time.Sleep(15 * time.Millisecond)
		cancel()

		select {
		case err := <-cancelDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled follower err = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("canceled follower blocked waiting on in-flight Save")
		}

		close(release)
		if err := <-leaderDone; err != nil {
			t.Fatalf("leader commit failed: %v", err)
		}
		if err := <-liveDone; err != nil {
			t.Fatalf("live follower commit failed: %v", err)
		}
		store.mu.Lock()
		_, hasCanceled := store.snap.Pending["ins_canceled"]
		_, hasLive := store.snap.Pending["ins_live"]
		store.mu.Unlock()
		if hasCanceled {
			t.Fatal("pre-batch canceled follower must not be persisted")
		}
		if !hasLive {
			t.Fatal("live follower must be persisted after sibling cancellation")
		}
	})

	t.Run("quota_exceeded_batch_falls_back_individually", func(t *testing.T) {
		a := New(newFake(), nil, logger)
		a.maxTracked = 3
		started := make(chan struct{})
		release := make(chan struct{})
		store := &gatedMemResultStore{started: started, release: release}
		if err := a.SetResultStore(ctx, store); err != nil {
			t.Fatal(err)
		}
		firstDone := make(chan error, 1)
		go func() {
			_, _, err := a.recordResultForReplayOpts(ctx, "ins_q0", 1, &tunnelv1.OperationResult{OperationId: "op_q0.1", Ok: true}, true, false, false, true)
			firstDone <- err
		}()
		<-started

		const followers = 5
		errs := make([]error, followers)
		var wg sync.WaitGroup
		wg.Add(followers)
		for i := range followers {
			go func(idx int) {
				defer wg.Done()
				_, _, errs[idx] = a.recordResultForReplayOpts(ctx, fmt.Sprintf("ins_q%d", idx+1), uint64(idx+2), &tunnelv1.OperationResult{ //nolint:gosec // positive
					OperationId: fmt.Sprintf("op_q%d.1", idx+1), Ok: true,
				}, true, false, false, true)
			}(i)
		}
		time.Sleep(15 * time.Millisecond)
		close(release)
		if err := <-firstDone; err != nil {
			t.Fatalf("first commit failed: %v", err)
		}
		wg.Wait()

		var okCount, quotaCount int
		for _, err := range errs {
			switch {
			case err == nil:
				okCount++
			case errors.Is(err, ErrResultStoreQuotaExceeded):
				quotaCount++
			default:
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if okCount != 2 || quotaCount != 3 {
			t.Fatalf("quota fallback counts: ok=%d quota=%d, want 2/3", okCount, quotaCount)
		}
	})

	t.Run("flush_delivered_results_terminates_in_bounded_time_on_permanent_save_failures", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			failErr error
		}{
			{name: "fenced", failErr: ErrResultStoreFenced},
			{name: "permanent_apiserver_500", failErr: errors.New("etcd permanently down")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store := &failAfterFirstSaveStore{err: tc.failErr}
				a := New(newFake(), nil, logger)
				a.SetSender(&countingBenchSender{failAfter: -1})
				if err := a.SetResultStore(ctx, store); err != nil {
					t.Fatal(err)
				}
				a.batchState().flushDelay = 5 * time.Millisecond
				res := &tunnelv1.OperationResult{OperationId: "op_perm_flush.1", Ok: true, StorageAbsentVerified: true}
				rec, pers, err := a.recordResultForReplayOpts(ctx, "ins_perm_flush", 1, res, true, false, false, true)
				if err != nil || !rec || !pers {
					t.Fatalf("initial persist = (%v, %v, %v), want (true, true, nil)", rec, pers, err)
				}
				a.markResultDeliveredCoalesced("ins_perm_flush", res)

				done := make(chan struct{})
				go func() {
					a.Wait()
					a.Close()
					close(done)
				}()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatalf("%s: Wait()/Close() hung on permanent flush failure (saves=%d)", tc.name, store.saves.Load())
				}
				if tc.name == "fenced" && store.saves.Load() > 2 {
					t.Fatalf("fenced FlushDeliveredResults retried too many times: saves=%d", store.saves.Load())
				}
				if tc.name == "permanent_apiserver_500" && store.saves.Load() > 5 {
					t.Fatalf("permanent 500 FlushDeliveredResults did not bound retries: saves=%d", store.saves.Load())
				}
			})
		}
	})

	t.Run("first_or_promoted_caller_cancels_promptly_while_live_sibling_commits", func(t *testing.T) {
		a := New(newFake(), nil, logger)
		save1Started := make(chan struct{})
		save1Release := make(chan struct{})
		save2Started := make(chan struct{})
		save2Release := make(chan struct{})
		store := &twoPhaseGatedStore{
			started: []chan struct{}{save1Started, save2Started},
			release: []chan struct{}{save1Release, save2Release},
		}
		if err := a.SetResultStore(ctx, store); err != nil {
			t.Fatal(err)
		}

		lead0Done := make(chan error, 1)
		go func() {
			_, _, err := a.recordResultForReplayOpts(ctx, "ins_p0", 1, &tunnelv1.OperationResult{OperationId: "op_p0.1", Ok: true}, true, false, false, true)
			lead0Done <- err
		}()
		<-save1Started

		promotedCtx, cancelPromoted := context.WithCancel(ctx)
		promotedDone := make(chan error, 1)
		go func() {
			_, _, err := a.recordResultForReplayOpts(promotedCtx, "ins_p1_promoted", 2, &tunnelv1.OperationResult{OperationId: "op_p1.1", Ok: true}, true, false, false, true)
			promotedDone <- err
		}()
		siblingCtx, cancelSibling := context.WithCancel(ctx)
		defer cancelSibling()
		siblingDone := make(chan error, 1)
		go func() {
			_, _, err := a.recordResultForReplayOpts(siblingCtx, "ins_p2_sibling", 3, &tunnelv1.OperationResult{OperationId: "op_p2.1", Ok: true}, true, false, false, true)
			siblingDone <- err
		}()
		time.Sleep(15 * time.Millisecond)

		close(save1Release)
		if err := <-lead0Done; err != nil {
			t.Fatalf("batch 1 failed: %v", err)
		}
		<-save2Started

		cancelPromoted()
		select {
		case err := <-promotedDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled promoted caller err = %v, want context.Canceled", err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("promoted caller blocked inside shared Save after its ctx was canceled")
		}

		close(save2Release)
		if err := <-siblingDone; err != nil {
			t.Fatalf("live sibling commit failed after promoted caller canceled: %v", err)
		}
		store.mu.Lock()
		_, hasSibling := store.snap.Pending["ins_p2_sibling"]
		store.mu.Unlock()
		if !hasSibling {
			t.Fatal("live sibling missing from persisted snapshot")
		}
	})

	t.Run("background_coalesced_flush_caps_retries_on_persistent_500_and_resumes_on_mutation_or_wait", func(t *testing.T) {
		t.Run("resumes_on_new_mutation", func(t *testing.T) {
			store := &toggleableFailStore{failErr: errors.New("apiserver 500")}
			a := New(newFake(), nil, logger)
			a.SetSender(&countingBenchSender{failAfter: -1})
			if err := a.SetResultStore(ctx, store); err != nil {
				t.Fatal(err)
			}
			a.batchState().flushDelay = 2 * time.Millisecond

			res1 := &tunnelv1.OperationResult{OperationId: "op_bg_cap.1", Ok: true, StorageAbsentVerified: true}
			if rec, pers, err := a.recordResultForReplayOpts(ctx, "ins_bg_cap_1", 1, res1, true, false, false, true); err != nil || !rec || !pers {
				t.Fatalf("first persist = (%v, %v, %v), want (true, true, nil)", rec, pers, err)
			}
			res2 := &tunnelv1.OperationResult{OperationId: "op_bg_cap.2", Ok: true, StorageAbsentVerified: true}
			if rec, pers, err := a.recordResultForReplayOpts(ctx, "ins_bg_cap_2", 2, res2, true, false, false, true); err != nil || !rec || !pers {
				t.Fatalf("second persist = (%v, %v, %v), want (true, true, nil)", rec, pers, err)
			}

			store.setFailing(true)
			a.markResultDeliveredCoalesced("ins_bg_cap_1", res1)

			wantCappedSaves := int64(2 + maxDeliveredBackgroundFlushAttempts)
			deadline := time.Now().Add(time.Second)
			for store.saves.Load() < wantCappedSaves && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if got := store.saves.Load(); got != wantCappedSaves {
				t.Fatalf("background retry cap saves = %d, want %d", got, wantCappedSaves)
			}

			time.Sleep(150 * time.Millisecond)
			if got := store.saves.Load(); got != wantCappedSaves {
				t.Fatalf("background flush kept retrying after cap while idle: saves=%d, want %d", got, wantCappedSaves)
			}

			store.setFailing(false)
			a.markResultDeliveredCoalesced("ins_bg_cap_2", res2)

			resumeDeadline := time.Now().Add(time.Second)
			for time.Now().Before(resumeDeadline) {
				snap := store.snapshot()
				if len(snap.Pending) == 0 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if snap := store.snapshot(); len(snap.Pending) != 0 {
				t.Fatalf("background flush did not resume after new mutation: pending=%v", snap.Pending)
			}
			a.Close()
		})

		t.Run("explicit_wait_flushes_after_background_exhaustion", func(t *testing.T) {
			store := &toggleableFailStore{failErr: errors.New("apiserver 500")}
			a := New(newFake(), nil, logger)
			a.SetSender(&countingBenchSender{failAfter: -1})
			if err := a.SetResultStore(ctx, store); err != nil {
				t.Fatal(err)
			}
			a.batchState().flushDelay = 2 * time.Millisecond

			res := &tunnelv1.OperationResult{OperationId: "op_bg_wait.1", Ok: true, StorageAbsentVerified: true}
			if rec, pers, err := a.recordResultForReplayOpts(ctx, "ins_bg_wait", 1, res, true, false, false, true); err != nil || !rec || !pers {
				t.Fatalf("initial persist = (%v, %v, %v), want (true, true, nil)", rec, pers, err)
			}

			store.setFailing(true)
			a.markResultDeliveredCoalesced("ins_bg_wait", res)

			wantCappedSaves := int64(1 + maxDeliveredBackgroundFlushAttempts)
			deadline := time.Now().Add(time.Second)
			for store.saves.Load() < wantCappedSaves && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if got := store.saves.Load(); got != wantCappedSaves {
				t.Fatalf("background retry cap saves = %d, want %d", got, wantCappedSaves)
			}
			time.Sleep(100 * time.Millisecond)
			if got := store.saves.Load(); got != wantCappedSaves {
				t.Fatalf("background flush kept retrying after cap while idle: saves=%d, want %d", got, wantCappedSaves)
			}

			store.setFailing(false)
			a.Wait()
			if snap := store.snapshot(); len(snap.Pending) != 0 {
				t.Fatalf("Wait() did not flush delivered result after background exhaustion: pending=%v", snap.Pending)
			}
			a.Close()
		})
	})
}

type toggleableFailStore struct {
	saves   atomic.Int64
	failing atomic.Bool
	failErr error
	mu      sync.Mutex
	snap    ResultSnapshot
}

func (*toggleableFailStore) Load(context.Context) (ResultSnapshot, error) {
	return ResultSnapshot{}, nil
}

func (s *toggleableFailStore) setFailing(v bool) {
	s.failing.Store(v)
}

func (s *toggleableFailStore) snapshot() ResultSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap
}

func (s *toggleableFailStore) Save(_ context.Context, snap ResultSnapshot) error {
	s.saves.Add(1)
	if s.failing.Load() {
		return s.failErr
	}
	s.mu.Lock()
	s.snap = snap
	s.mu.Unlock()
	return nil
}

type failAfterFirstSaveStore struct {
	saves atomic.Int64
	err   error
}

func (*failAfterFirstSaveStore) Load(context.Context) (ResultSnapshot, error) {
	return ResultSnapshot{}, nil
}

func (s *failAfterFirstSaveStore) Save(_ context.Context, _ ResultSnapshot) error {
	if s.saves.Add(1) == 1 {
		return nil
	}
	return s.err
}

type twoPhaseGatedStore struct {
	calls   atomic.Int64
	started []chan struct{}
	release []chan struct{}
	mu      sync.Mutex
	snap    ResultSnapshot
}

func (*twoPhaseGatedStore) Load(context.Context) (ResultSnapshot, error) {
	return ResultSnapshot{}, nil
}

func (s *twoPhaseGatedStore) Save(ctx context.Context, snap ResultSnapshot) error {
	idx := int(s.calls.Add(1) - 1)
	if idx < len(s.started) {
		close(s.started[idx])
	}
	if idx < len(s.release) {
		select {
		case <-s.release[idx]:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	s.snap = snap
	s.mu.Unlock()
	return nil
}

type blockingFailStore struct {
	gate chan struct{}
	err  error
}

func (*blockingFailStore) Load(context.Context) (ResultSnapshot, error) {
	return ResultSnapshot{}, nil
}

func (s *blockingFailStore) Save(ctx context.Context, _ ResultSnapshot) error {
	select {
	case <-s.gate:
		return s.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type gatedMemResultStore struct {
	started     chan struct{}
	release     chan struct{}
	startedOnce sync.Once
	mu          sync.Mutex
	snap        ResultSnapshot
}

func (s *gatedMemResultStore) Load(context.Context) (ResultSnapshot, error) {
	return ResultSnapshot{}, nil
}

func (s *gatedMemResultStore) Save(ctx context.Context, snap ResultSnapshot) error {
	s.startedOnce.Do(func() {
		close(s.started)
	})
	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	s.snap = snap
	s.mu.Unlock()
	return nil
}
