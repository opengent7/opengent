package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/opengent7/opengent/server/internal/migrationlease"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type delayedProber struct {
	delay time.Duration
	calls atomic.Int64
}

func (p *delayedProber) InspectInstanceResourcesReadOnly(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	p.calls.Add(1)
	if p.delay > 0 {
		t := time.NewTimer(p.delay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &tunnelv1.ProbeInstanceStorageSealResponse{
		RequestId:       req.GetRequestId(),
		Ok:              true,
		StorageSealMode: "k8s_readonly_probe",
	}, nil
}

type delayedSealer struct {
	delay time.Duration
	calls atomic.Int64
}

func (s *delayedSealer) wait(ctx context.Context) error {
	if s.delay <= 0 {
		return nil
	}
	t := time.NewTimer(s.delay)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *delayedSealer) AcquireSeal(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	s.calls.Add(1)
	if err := s.wait(ctx); err != nil {
		return SourceVolumeSealReport{}, err
	}
	return SourceVolumeSealReport{VolumeTreeDigest: "sha256:bench", ReadOnlySealed: true, SealedCRUID: "cr-uid"}, nil
}

func (s *delayedSealer) VerifyDigest(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	s.calls.Add(1)
	if err := s.wait(ctx); err != nil {
		return SourceVolumeSealReport{}, err
	}
	return SourceVolumeSealReport{VolumeTreeDigest: "sha256:bench", ReadOnlySealed: true, AllVolumesUnmod: true, SealedCRUID: "cr-uid"}, nil
}

func (s *delayedSealer) ReleaseSeal(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	s.calls.Add(1)
	if err := s.wait(ctx); err != nil {
		return SourceVolumeSealReport{}, err
	}
	return SourceVolumeSealReport{SealedCRUID: "cr-uid"}, nil
}

type countingBenchSender struct {
	calls     atomic.Int64
	failAfter int64
	failErr   error
}

func (s *countingBenchSender) Send(_ context.Context, _ *tunnelv1.AgentMessage) error {
	n := s.calls.Add(1)
	if s.failAfter >= 0 && n > s.failAfter {
		if s.failErr != nil {
			return s.failErr
		}
		return errors.New("tunnel not connected")
	}
	return nil
}

type nopMigrationWAL struct {
	saves atomic.Int64
	delay time.Duration
	seed  MigrationLeaseWALSnapshot
}

func (*nopMigrationWAL) BorrowedSnapshotWAL() {}

func (w *nopMigrationWAL) Load(context.Context) (MigrationLeaseWALSnapshot, error) {
	return w.seed, nil
}

func (w *nopMigrationWAL) Save(ctx context.Context, _ MigrationLeaseWALSnapshot) error {
	w.saves.Add(1)
	if w.delay > 0 {
		t := time.NewTimer(w.delay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func newBenchK8sClient(b *testing.B, getDelay, updateDelay time.Duration, gets, updates *atomic.Int64) client.Client {
	b.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		b.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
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
			if updates != nil {
				updates.Add(1)
			}
			if updateDelay > 0 {
				time.Sleep(updateDelay)
			}
			return cl.Update(ctx, obj, opts...)
		},
	}).Build()
}

func BenchmarkHandleControlMigrationDispatch(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	b.Run("Normal_32Instances_200usProbe", func(b *testing.B) {
		ctx := context.Background()
		a := New(newFake(), nil, logger)
		sender := &countingBenchSender{failAfter: -1}
		a.SetSender(sender)
		a.SetMigrationHandlers(&delayedProber{delay: 200 * time.Microsecond}, nil)

		msgs := make([]*tunnelv1.ControlMessage, 32)
		for i := range msgs {
			msgs[i] = &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("req-%d", i),
						InstanceId: fmt.Sprintf("ins_%04d", i),
					},
				},
			}
		}

		b.ResetTimer()
		for range b.N {
			for _, m := range msgs {
				a.HandleControl(ctx, m)
			}
			a.Wait()
		}
	})

	b.Run("Bad_HeadOfLine_1Slow10msSeal_31FastProbes", func(b *testing.B) {
		ctx := context.Background()
		a := New(newFake(), nil, logger)
		sender := &countingBenchSender{failAfter: -1}
		a.SetSender(sender)
		a.SetMigrationHandlers(&delayedProber{delay: 100 * time.Microsecond}, &delayedSealer{delay: 10 * time.Millisecond})

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "sync-slow",
					InstanceId:         "ins_slow",
					MigrationId:        "mig_slow",
					MigrationLeaseId:   "nml_slow",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  1,
				},
			},
		})
		a.Wait()

		slowMsg := &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:        "op_slow.1",
					InstanceId:         "ins_slow",
					MigrationId:        "mig_slow",
					MigrationLeaseId:   "nml_slow",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  1,
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
				},
			},
		}
		fastMsgs := make([]*tunnelv1.ControlMessage, 31)
		for i := range fastMsgs {
			fastMsgs[i] = &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("fast-%d", i),
						InstanceId: fmt.Sprintf("ins_fast_%02d", i),
					},
				},
			}
		}

		var totalDispatchNS int64
		b.ResetTimer()
		for range b.N {
			t0 := time.Now()
			a.HandleControl(ctx, slowMsg)
			for _, m := range fastMsgs {
				a.HandleControl(ctx, m)
			}
			totalDispatchNS += time.Since(t0).Nanoseconds()
			a.Wait()
		}
		b.ReportMetric(float64(totalDispatchNS)/float64(b.N), "dispatch-ns/op")
	})
}

func BenchmarkMigrationLeaseSync(b *testing.B) {
	const numExisting = 500
	seedStore := func(b *testing.B, wal MigrationLeaseWALStore) *MigrationLeaseStore {
		b.Helper()
		ctx := context.Background()
		snap := MigrationLeaseWALSnapshot{
			Version:               1,
			ActiveMigrationLeases: make(map[string]map[string]*MigrationLeaseRecord, numExisting),
			RevokedFences:         make(map[string]map[string]uint64, numExisting),
		}
		for i := range numExisting {
			inst := fmt.Sprintf("ins_%04d", i)
			lease := fmt.Sprintf("nml_%04d", i)
			snap.ActiveMigrationLeases[inst] = map[string]*MigrationLeaseRecord{
				lease: {
					LeaseID:     lease,
					MigrationID: fmt.Sprintf("mig_%04d", i),
					InstanceID:  inst,
					Role:        tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					FenceSeq:    10,
					UpdatedAt:   time.Now().UTC(),
				},
			}
			snap.RevokedFences[inst] = map[string]uint64{
				fmt.Sprintf("nml_old_%04d", i): 5,
			}
		}
		s := NewMigrationLeaseStore()
		if nw, ok := wal.(*nopMigrationWAL); ok {
			nw.seed = snap
			if err := s.LoadFromStore(ctx, nw); err != nil {
				b.Fatal(err)
			}
			return s
		}
		if wal != nil {
			if err := s.LoadFromStore(ctx, wal); err != nil {
				b.Fatal(err)
			}
			if err := wal.Save(ctx, snap); err != nil {
				b.Fatal(err)
			}
			if err := s.LoadFromStore(ctx, wal); err != nil {
				b.Fatal(err)
			}
		}
		return s
	}

	b.Run("Normal_NewUpdates_N500_InMemoryWAL", func(b *testing.B) {
		wal := &nopMigrationWAL{}
		s := seedStore(b, wal)
		ctx := context.Background()
		fence := uint64(11)
		b.ResetTimer()
		for range b.N {
			fence++
			if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
				InstanceId:         "ins_0000",
				MigrationId:        "mig_0000",
				MigrationLeaseId:   "nml_0000",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  fence,
			}); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(wal.saves.Load())/float64(b.N), "wal-saves/op")
	})

	b.Run("Normal_NoOpResync_N500_ConfigMapWAL", func(b *testing.B) {
		var gets, updates atomic.Int64
		cli := newBenchK8sClient(b, 0, 0, &gets, &updates)
		ctx := context.Background()
		wal := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
		s := seedStore(b, wal)
		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_0000",
			MigrationId:        "mig_0000",
			MigrationLeaseId:   "nml_0000",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:  11,
		}); err != nil {
			b.Fatal(err)
		}
		gets.Store(0)
		updates.Store(0)
		req := &tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_0000",
			MigrationId:        "mig_0000",
			MigrationLeaseId:   "nml_0000",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:  11,
		}
		b.ResetTimer()
		for range b.N {
			if err := s.SyncContext(ctx, req); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(gets.Load())/float64(b.N), "cm-gets/op")
		b.ReportMetric(float64(updates.Load())/float64(b.N), "cm-updates/op")
	})

	b.Run("Bad_NoOpResync_N500_Slow2msK8sAPI", func(b *testing.B) {
		var gets, updates atomic.Int64
		cli := newBenchK8sClient(b, 1*time.Millisecond, 1*time.Millisecond, &gets, &updates)
		ctx := context.Background()
		wal := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
		s := seedStore(b, wal)
		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_0000",
			MigrationId:        "mig_0000",
			MigrationLeaseId:   "nml_0000",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:  11,
		}); err != nil {
			b.Fatal(err)
		}
		gets.Store(0)
		updates.Store(0)
		req := &tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_0000",
			MigrationId:        "mig_0000",
			MigrationLeaseId:   "nml_0000",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:  11,
		}
		b.ResetTimer()
		for range b.N {
			if err := s.SyncContext(ctx, req); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(updates.Load())/float64(b.N), "cm-updates/op")
	})

	b.Run("Bad_StaleFenceReject_N500", func(b *testing.B) {
		s := seedStore(b, &nopMigrationWAL{})
		ctx := context.Background()
		req := &tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_0000",
			MigrationId:        "mig_0000",
			MigrationLeaseId:   "nml_0000",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:  3,
		}
		b.ResetTimer()
		for range b.N {
			if err := s.SyncContext(ctx, req); err == nil {
				b.Fatal("expected stale fence error")
			}
		}
	})
}

func BenchmarkConfigMapResultStoreSave(b *testing.B) {
	buildSnap := func(n int) ResultSnapshot {
		snap := ResultSnapshot{
			Pending: make(map[string]StoredOperatorResult, n/2),
			Last:    make(map[string]StoredOperatorResult, n/2),
		}
		for i := range n / 2 {
			snap.Pending[fmt.Sprintf("ins_p_%04d", i)] = StoredOperatorResult{
				OperationID: fmt.Sprintf("op_01k000000000000000%06d.1", i),
				Ok:          true,
				FenceSeq:    uint64(i + 1), //nolint:gosec // non-negative loop index
				Durable:     true,
			}
		}
		for i := range n / 2 {
			snap.Last[fmt.Sprintf("ins_l_%04d", i)] = StoredOperatorResult{
				OperationID: fmt.Sprintf("op_01k000000000000001%06d.1", i),
				Ok:          true,
				FenceSeq:    uint64(i + 1), //nolint:gosec // non-negative loop index
				Durable:     true,
			}
		}
		return snap
	}

	b.Run("Normal_1000Entries_Mutation", func(b *testing.B) {
		var gets, updates atomic.Int64
		cli := newBenchK8sClient(b, 0, 0, &gets, &updates)
		ctx := context.Background()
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
		b.ResetTimer()
		for i := range b.N {
			snap.Pending["ins_p_0000"] = StoredOperatorResult{
				OperationID: fmt.Sprintf("op_01k000000000000999%06d.1", i),
				Ok:          true,
				FenceSeq:    uint64(i + 1000), //nolint:gosec // non-negative loop index
				Durable:     true,
			}
			if err := st.Save(ctx, snap); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(updates.Load())/float64(b.N), "cm-updates/op")
	})

	b.Run("Bad_1000Entries_NoOpIdenticalSave", func(b *testing.B) {
		var gets, updates atomic.Int64
		cli := newBenchK8sClient(b, 0, 0, &gets, &updates)
		ctx := context.Background()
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
		b.ResetTimer()
		for range b.N {
			if err := st.Save(ctx, snap); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(updates.Load())/float64(b.N), "cm-updates/op")
	})
}

func BenchmarkResultOrderAndSnapshot(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	b.Run("Normal_SteadyChurn_4096", func(b *testing.B) {
		a := New(newFake(), nil, logger)
		for i := range maxTrackedOperatorResults {
			id := fmt.Sprintf("ins_%05d", i)
			r := &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_%06d.1", i), Ok: true}
			_, _, _ = a.recordResultForReplayOpts(ctx, id, uint64(i+1), r, false, false, false, false) //nolint:gosec // non-negative
			a.markResultDeliveredInMemory(id, r)
		}
		seq := maxTrackedOperatorResults
		b.ResetTimer()
		for range b.N {
			seq++
			id := fmt.Sprintf("ins_%05d", seq)
			r := &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_%06d.1", seq), Ok: true}
			_, _, _ = a.recordResultForReplayOpts(ctx, id, uint64(seq), r, false, false, false, false) //nolint:gosec // positive
			a.markResultDeliveredInMemory(id, r)
		}
	})

	b.Run("Bad_AllDurableStorm_4096", func(b *testing.B) {
		a := New(newFake(), nil, logger)
		for i := range maxTrackedOperatorResults {
			id := fmt.Sprintf("ins_dur_%04d", i)
			entry := &trackedOperatorResult{
				res:             &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_d_%04d.1", i), Ok: true},
				fenceSeq:        uint64(i + 1), //nolint:gosec // positive
				durableRequired: true,
				persisted:       true,
			}
			a.mu.Lock()
			a.putResultLocked(id, entry, false)
			a.mu.Unlock()
		}
		seq := 0
		b.ResetTimer()
		for range b.N {
			seq++
			id := fmt.Sprintf("ins_nd_%06d", seq)
			r := &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_nd_%06d.1", seq), Ok: true}
			_, _, _ = a.recordResultForReplayOpts(ctx, id, uint64(seq+10000), r, false, false, false, false) //nolint:gosec // positive
		}
	})

	b.Run("Bad_BuildSnapshot_2000Tracked", func(b *testing.B) {
		a := New(newFake(), nil, logger)
		for i := range 2000 {
			id := fmt.Sprintf("ins_snap_%04d", i)
			entry := &trackedOperatorResult{
				res:             &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_01k000000000000000%06d.1", i), Ok: true},
				fenceSeq:        uint64(i + 1), //nolint:gosec // positive
				durableRequired: i < 1000,
				persisted:       i < 1000,
			}
			a.mu.Lock()
			a.putResultLocked(id, entry, i%4 == 0)
			a.mu.Unlock()
		}
		b.ResetTimer()
		for range b.N {
			a.mu.Lock()
			snap, err := a.buildBoundedStoreSnapshotLocked("", nil)
			if err != nil {
				a.mu.Unlock()
				b.Fatal(err)
			}
			_ = a.reconcileSavedSnapshotLocked(snap, "")
			a.mu.Unlock()
		}
	})
}

func BenchmarkReconcileSettledStops(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	b.Run("Normal_Idle_2000CRs_4096Tracked", func(b *testing.B) {
		a := New(newFake(), nil, logger)
		for i := range maxTrackedOperatorResults {
			id := fmt.Sprintf("ins_%04d", i)
			r := &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_%04d.1", i), Ok: true}
			_, _, _ = a.recordResultForReplayOpts(ctx, id, uint64(i+1), r, false, false, false, false) //nolint:gosec // positive
		}
		list := make([]v1alpha1.AgentInstance, 2000)
		for i := range list {
			list[i] = v1alpha1.AgentInstance{
				Spec: v1alpha1.AgentInstanceSpec{
					InstanceID: fmt.Sprintf("ins_%04d", i),
					Running:    true,
					AttemptID:  fmt.Sprintf("op_%04d.1", i),
				},
				Status: v1alpha1.AgentInstanceStatus{
					Phase:             v1alpha1.PhaseRunning,
					ObservedAttemptID: fmt.Sprintf("op_%04d.1", i),
				},
			}
		}
		b.ResetTimer()
		for range b.N {
			a.reconcileSettledStops(ctx, list)
		}
	})

	b.Run("Bad_BatchPromote_64DurableStops_SlowK8s", func(b *testing.B) {
		var gets, updates atomic.Int64
		cli := newBenchK8sClient(b, 200*time.Microsecond, 200*time.Microsecond, &gets, &updates)
		st := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)

		f := newFake()
		f.findDirectHook = func(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
			time.Sleep(200 * time.Microsecond)
			f.mu.Lock()
			ai := f.items[id]
			f.mu.Unlock()
			if ai == nil {
				return nil, k8s.ErrNotFound
			}
			cp := *ai
			return &cp, nil
		}

		const batchSize = 64
		list := make([]v1alpha1.AgentInstance, batchSize)
		for i := range batchSize {
			id := fmt.Sprintf("ins_stop_%03d", i)
			opID := fmt.Sprintf("op_stop_%03d.1", i)
			cr := v1alpha1.AgentInstance{
				Spec:   v1alpha1.AgentInstanceSpec{InstanceID: id, Running: false, AttemptID: opID},
				Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: opID},
			}
			list[i] = cr
			f.items[id] = &cr
		}

		a := New(f, nil, logger)
		if err := a.SetResultStore(ctx, st); err != nil {
			b.Fatal(err)
		}

		gets.Store(0)
		updates.Store(0)
		b.ResetTimer()
		for iter := range b.N {
			b.StopTimer()
			a.mu.Lock()
			for i := range batchSize {
				id := fmt.Sprintf("ins_stop_%03d", i)
				opID := fmt.Sprintf("op_stop_%03d.1", i)
				tr := &trackedOperatorResult{
					res:                   &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: "TIMEOUT"},
					fenceSeq:              uint64(iter*100 + i + 1), //nolint:gosec // positive
					ambiguousStopErr:      true,
					requireDurableStopAck: true,
				}
				a.putResultLocked(id, tr, true)
			}
			a.mu.Unlock()
			b.StartTimer()

			a.reconcileSettledStops(ctx, list)
		}
		b.ReportMetric(float64(updates.Load())/float64(b.N), "cm-updates/op")
	})
}

func BenchmarkSweepPendingWithdrawals(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	b.Run("Normal_Idle_2000Instances", func(b *testing.B) {
		a := New(newFake(), nil, logger)
		list := make([]v1alpha1.AgentInstance, 2000)
		for i := range list {
			list[i] = v1alpha1.AgentInstance{
				Spec: v1alpha1.AgentInstanceSpec{
					InstanceID: fmt.Sprintf("ins_%04d", i),
					Running:    true,
					AttemptID:  fmt.Sprintf("op_%04d.1", i),
				},
				Status: v1alpha1.AgentInstanceStatus{
					Phase:             v1alpha1.PhaseRunning,
					ObservedAttemptID: fmt.Sprintf("op_%04d.1", i),
				},
			}
		}
		b.ResetTimer()
		for range b.N {
			a.sweepPendingWithdrawals(ctx, list)
		}
	})

	b.Run("Bad_32Withdrawals_SlowK8sAPI", func(b *testing.B) {
		const nWithdraw = 32
		f := newFake()
		f.findDirectHook = func(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
			time.Sleep(500 * time.Microsecond)
			return &v1alpha1.AgentInstance{
				Spec:   v1alpha1.AgentInstanceSpec{InstanceID: id, Running: false, AttemptID: "op_w.1" + withdrawSuffix},
				Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: "op_w.1" + withdrawSuffix},
			}, nil
		}
		a := New(f, nil, logger)
		baseList := make([]v1alpha1.AgentInstance, nWithdraw)
		for i := range nWithdraw {
			id := fmt.Sprintf("ins_w_%03d", i)
			baseList[i] = v1alpha1.AgentInstance{
				Spec: v1alpha1.AgentInstanceSpec{InstanceID: id, Running: true, AttemptID: "op_w.1"},
				Status: v1alpha1.AgentInstanceStatus{
					Phase:             v1alpha1.PhaseFailed,
					Message:           k8s.MessageUnschedulable + ": insufficient cpu",
					ObservedAttemptID: "op_w.1",
				},
			}
		}
		list := make([]v1alpha1.AgentInstance, nWithdraw)
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			copy(list, baseList)
			for i := range nWithdraw {
				id := fmt.Sprintf("ins_w_%03d", i)
				f.mu.Lock()
				f.items[id] = &v1alpha1.AgentInstance{
					Spec: v1alpha1.AgentInstanceSpec{InstanceID: id, Running: true, AttemptID: "op_w.1"},
				}
				f.mu.Unlock()
				a.rememberPendingWithdrawal(id, "op_w.1", 1)
			}
			b.StartTimer()
			a.sweepPendingWithdrawals(ctx, list)
		}
	})
}

func BenchmarkReplayResults(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	seed4096 := func() *Agent {
		a := New(newFake(), nil, logger)
		a.mu.Lock()
		for i := range maxTrackedOperatorResults {
			id := fmt.Sprintf("ins_%04d", i)
			tr := &trackedOperatorResult{
				res:             &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_%04d.1", i), Ok: true},
				fenceSeq:        uint64(i + 1), //nolint:gosec // positive
				durableRequired: i < 256,
			}
			a.putResultLocked(id, tr, true)
		}
		a.mu.Unlock()
		return a
	}

	b.Run("Bad_DroppedTunnel_4096Pending", func(b *testing.B) {
		a := seed4096()
		sender := &countingBenchSender{failAfter: 0, failErr: errors.New("tunnel not connected")}
		a.SetSender(sender)
		b.ResetTimer()
		for range b.N {
			a.ReplayResults(ctx, true)
		}
		b.ReportMetric(float64(sender.calls.Load())/float64(b.N), "send-calls/op")
	})

	b.Run("Bad_NilSender_4096Pending", func(b *testing.B) {
		a := seed4096()
		a.SetSender(nil)
		b.ResetTimer()
		for range b.N {
			a.ReplayResults(ctx, true)
		}
	})

	b.Run("Bad_DropAfter5_4096Pending", func(b *testing.B) {
		a := seed4096()
		var totalSends atomic.Int64
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			a.mu.Lock()
			for i := range 5 {
				id := fmt.Sprintf("ins_%04d", i)
				tr := a.lastResults[id]
				a.pendingResults[id] = tr
			}
			a.mu.Unlock()
			sender := &countingBenchSender{failAfter: 5, failErr: errors.New("tunnel dropped")}
			a.SetSender(sender)
			b.StartTimer()

			a.ReplayResults(ctx, false)
			totalSends.Add(sender.calls.Load())
		}
		b.ReportMetric(float64(totalSends.Load())/float64(b.N), "send-calls/op")
	})

	b.Run("Normal_HealthyReplay_1000Pending", func(b *testing.B) {
		a := New(newFake(), nil, logger)
		sender := &countingBenchSender{failAfter: -1}
		a.SetSender(sender)
		var once sync.Once
		entries := make([]*trackedOperatorResult, 1000)
		ids := make([]string, 1000)
		once.Do(func() {
			for i := range 1000 {
				ids[i] = fmt.Sprintf("ins_%04d", i)
				entries[i] = &trackedOperatorResult{
					res:             &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_%04d.1", i), Ok: true},
					fenceSeq:        uint64(i + 1), //nolint:gosec // positive
					durableRequired: i < 100,
				}
			}
		})
		replayCtx, cancel := context.WithTimeout(ctx, statusTimeout)
		defer cancel()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			a.mu.Lock()
			for i := range 1000 {
				a.pendingResults[ids[i]] = entries[i]
				a.lastResults[ids[i]] = entries[i]
			}
			a.mu.Unlock()
			b.StartTimer()

			a.ReplayResults(replayCtx, false)
		}
	})
}

type concurrencyTrackingProber struct {
	inFlight    atomic.Int64
	maxInFlight atomic.Int64
	delay       time.Duration
	onCall      func(req *tunnelv1.ProbeInstanceStorageSealRequest)
}

func (p *concurrencyTrackingProber) InspectInstanceResourcesReadOnly(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	cur := p.inFlight.Add(1)
	for {
		prev := p.maxInFlight.Load()
		if cur <= prev || p.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer p.inFlight.Add(-1)
	if p.onCall != nil {
		p.onCall(req)
	}
	if p.delay > 0 {
		t := time.NewTimer(p.delay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &tunnelv1.ProbeInstanceStorageSealResponse{
		RequestId:       req.GetRequestId(),
		Ok:              true,
		StorageSealMode: "k8s_readonly_probe",
	}, nil
}

type blockingSealer struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingSealer) AcquireSeal(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	b.once.Do(func() { close(b.entered) })
	select {
	case <-b.release:
		return SourceVolumeSealReport{VolumeTreeDigest: "sha256:ok", ReadOnlySealed: true, SealedCRUID: "cr-1"}, nil
	case <-ctx.Done():
		return SourceVolumeSealReport{}, ctx.Err()
	}
}

func (b *blockingSealer) VerifyDigest(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	return b.AcquireSeal(ctx, req)
}

func (b *blockingSealer) ReleaseSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	return b.AcquireSeal(ctx, req)
}

func TestMigrationControlBoundedConcurrencyOrderingAndCancellation(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("bounded_concurrency_and_no_hol_blocking", func(t *testing.T) {
		ctx := context.Background()
		a := New(newFake(), nil, logger)
		a.migControlLimit = 4
		sender := &opCaptureSender{}
		a.SetSender(sender)
		prober := &concurrencyTrackingProber{delay: 5 * time.Millisecond}
		sealer := &blockingSealer{entered: make(chan struct{}), release: make(chan struct{})}
		a.SetMigrationHandlers(prober, sealer)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "sync-slow",
					InstanceId:         "ins_slow",
					MigrationId:        "mig_slow",
					MigrationLeaseId:   "nml_slow",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  1,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:        "op_slow.1",
					InstanceId:         "ins_slow",
					MigrationId:        "mig_slow",
					MigrationLeaseId:   "nml_slow",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  1,
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
				},
			},
		})
		select {
		case <-sealer.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("slow seal did not enter AcquireSeal")
		}

		const nFast = 24
		doneCh := make(chan struct{}, nFast)
		prober.onCall = func(*tunnelv1.ProbeInstanceStorageSealRequest) {
			doneCh <- struct{}{}
		}
		for i := range nFast {
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("fast-%d", i),
						InstanceId: fmt.Sprintf("ins_fast_%02d", i),
					},
				},
			})
		}

		deadline := time.After(2 * time.Second)
		for range nFast {
			select {
			case <-doneCh:
			case <-deadline:
				t.Fatal("fast probes were head-of-line blocked by slow seal on another instance")
			}
		}

		if got := prober.maxInFlight.Load(); got < 2 || got > 3 {
			t.Fatalf("expected bounded probe concurrency in [2,3] while 1 slot held by slow seal, got %d", got)
		}

		close(sealer.release)
		a.Wait()

		a.mu.Lock()
		remQueues := len(a.migQueues)
		remWorkers := a.migWorkers
		a.mu.Unlock()
		if remQueues != 0 || remWorkers != 0 {
			t.Fatalf("expected clean worker/queue drain after Wait(), got queues=%d workers=%d", remQueues, remWorkers)
		}
	})

	t.Run("strict_per_instance_fifo_and_delete_barrier", func(t *testing.T) {
		ctx := context.Background()
		inst := newFake()
		a := New(inst, nil, logger)
		wal := &nopMigrationWAL{delay: 15 * time.Millisecond}
		if err := a.SetMigrationLeaseStore(ctx, wal); err != nil {
			t.Fatal(err)
		}
		sender := &opCaptureSender{}
		a.SetSender(sender)

		var (
			orderMu sync.Mutex
			order   []string
		)
		a.SetMigrationHandlers(&concurrencyTrackingProber{
			onCall: func(req *tunnelv1.ProbeInstanceStorageSealRequest) {
				orderMu.Lock()
				order = append(order, req.GetRequestId())
				orderMu.Unlock()
			},
		}, nil)

		for i := range 5 {
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("p-%d", i),
						InstanceId: "ins_fifo",
					},
				},
			})
		}
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "sync-del",
					InstanceId:         "ins_fifo",
					MigrationId:        "mig_fifo",
					MigrationLeaseId:   "nml_fifo",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{
				Delete: &tunnelv1.DeleteInstance{
					OperationId:        "op_fifo_del.1",
					InstanceId:         "ins_fifo",
					FenceSeq:           5,
					MigrationId:        "mig_fifo",
					MigrationLeaseId:   "nml_fifo",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.Wait()

		orderMu.Lock()
		gotOrder := strings.Join(order, ",")
		orderMu.Unlock()
		if gotOrder != "p-0,p-1,p-2,p-3,p-4" {
			t.Fatalf("per-instance FIFO violated: got %q, want p-0,p-1,p-2,p-3,p-4", gotOrder)
		}
		var delRes *tunnelv1.OperationResult
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetResult(); r != nil && r.GetOperationId() == "op_fifo_del.1" {
				delRes = r
			}
		}
		sender.mu.Unlock()
		if delRes == nil || !delRes.GetOk() {
			t.Fatalf("migration Delete racing behind queued SyncMigrationLease failed: %+v", delRes)
		}
	})

	t.Run("leader_and_session_cancel_clean_shutdown_no_goroutine_leak", func(t *testing.T) {
		beforeG := goruntime.NumGoroutine()
		lctx, cancelLeader := context.WithCancel(context.Background())
		a := New(newFake(), nil, logger)
		a.migControlLimit = 2
		if err := a.SetResultStore(lctx, nil); err != nil {
			t.Fatal(err)
		}
		a.SetSender(&opCaptureSender{})
		var executed atomic.Int64
		prober := &concurrencyTrackingProber{
			delay: 200 * time.Millisecond,
			onCall: func(*tunnelv1.ProbeInstanceStorageSealRequest) {
				executed.Add(1)
			},
		}
		a.SetMigrationHandlers(prober, nil)

		sessCtx, cancelSess := context.WithCancel(context.Background())
		for i := range 20 {
			a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("cancel-%d", i),
						InstanceId: fmt.Sprintf("ins_cancel_%02d", i),
					},
				},
			})
		}
		cancelLeader()
		cancelSess()
		waitDone := make(chan struct{})
		go func() {
			a.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
			t.Fatal("a.Wait() hung after leader/session cancellation")
		}
		if got := executed.Load(); got >= 20 {
			t.Fatalf("expected queued tasks to short-circuit after cancel, executed=%d", got)
		}
		a.mu.Lock()
		workers, queues := a.migWorkers, len(a.migQueues)
		a.mu.Unlock()
		if workers != 0 || queues != 0 {
			t.Fatalf("expected 0 workers and 0 queues after cancel+Wait, got workers=%d queues=%d", workers, queues)
		}
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) && goruntime.NumGoroutine() > beforeG+2 {
			time.Sleep(10 * time.Millisecond)
		}
		if afterG := goruntime.NumGoroutine(); afterG > beforeG+2 {
			t.Fatalf("possible goroutine leak: before=%d after=%d", beforeG, afterG)
		}
	})
}

func TestMigrationLeaseStoreNoOpSkipRollbackAndOptimisticWAL(t *testing.T) {
	ctx := context.Background()

	t.Run("noop_skip_and_field_change_detection_and_cancel_check", func(t *testing.T) {
		var gets, updates atomic.Int64
		scheme := runtime.NewScheme()
		if err := corev1.AddToScheme(scheme); err != nil {
			t.Fatal(err)
		}
		cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				gets.Add(1)
				return cl.Get(ctx, key, obj, opts...)
			},
			Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				updates.Add(1)
				return cl.Update(ctx, obj, opts...)
			},
		}).Build()

		lctx, cancelLeader := context.WithCancel(ctx)
		defer cancelLeader()
		wal := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(lctx)
		s := NewMigrationLeaseStore()
		if err := s.LoadFromStore(ctx, wal); err != nil {
			t.Fatal(err)
		}

		req := &tunnelv1.SyncMigrationLease{
			InstanceId:             "ins_m1",
			MigrationId:            "mig_m1",
			MigrationLeaseId:       "nml_m1",
			MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:      5,
			ExpectedDataGeneration: 2,
			ExpectedDataOwnerOpId:  "op-1",
			ExpectedCrUid:          "cr-1",
		}
		if err := s.SyncContext(ctx, req); err != nil {
			t.Fatalf("first sync failed: %v", err)
		}
		gets.Store(0)
		updates.Store(0)

		if err := s.SyncContext(ctx, req); err != nil {
			t.Fatalf("noop resync failed: %v", err)
		}
		if gets.Load() != 1 || updates.Load() != 0 {
			t.Fatalf("expected 1 ownership-verify get and 0 updates on noop resync, got gets=%d updates=%d", gets.Load(), updates.Load())
		}

		reqChanged := &tunnelv1.SyncMigrationLease{
			InstanceId:             "ins_m1",
			MigrationId:            "mig_m1",
			MigrationLeaseId:       "nml_m1",
			MigrationLeaseRole:     tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			MigrationFenceSeq:      5,
			ExpectedDataGeneration: 2,
			ExpectedDataOwnerOpId:  "op-1",
			ExpectedCrUid:          "cr-2",
		}
		if err := s.SyncContext(ctx, reqChanged); err != nil {
			t.Fatalf("metadata update failed: %v", err)
		}
		if updates.Load() != 1 {
			t.Fatalf("expected 1 update on metadata change, got updates=%d", updates.Load())
		}

		revokeReq := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_m1",
			MigrationId:       "mig_m1",
			MigrationLeaseId:  "nml_m1",
			MigrationFenceSeq: 6,
			Revoke:            true,
		}
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatalf("revoke failed: %v", err)
		}
		gets.Store(0)
		updates.Store(0)
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatalf("noop duplicate revoke failed: %v", err)
		}
		if gets.Load() != 1 || updates.Load() != 0 {
			t.Fatalf("expected 1 ownership-verify get and 0 updates on noop revoke, got gets=%d updates=%d", gets.Load(), updates.Load())
		}

		canceledCtx, cancelCall := context.WithCancel(ctx)
		cancelCall()
		if err := s.SyncContext(canceledCtx, revokeReq); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on canceled caller ctx, got %v", err)
		}
		cancelLeader()
		if err := s.SyncContext(ctx, revokeReq); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on canceled leader ctx, got %v", err)
		}
	})

	t.Run("wal_error_rolls_back_active_and_revoke_mutations_in_o1", func(t *testing.T) {
		var failSave atomic.Bool
		wal := &toggleFailMigrationWAL{fail: &failSave}
		s := NewMigrationLeaseStore()
		if err := s.LoadFromStore(ctx, wal); err != nil {
			t.Fatal(err)
		}
		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_rb",
			MigrationId:       "mig_rb",
			MigrationLeaseId:  "nml_rb",
			MigrationFenceSeq: 2,
			ExpectedCrUid:     "cr-v2",
		}); err != nil {
			t.Fatal(err)
		}

		failSave.Store(true)
		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_rb",
			MigrationId:       "mig_rb",
			MigrationLeaseId:  "nml_rb",
			MigrationFenceSeq: 3,
			ExpectedCrUid:     "cr-v3",
		}); err == nil {
			t.Fatal("expected WAL error on update")
		}
		rec, ok := s.Get("ins_rb", "nml_rb")
		if !ok || rec.FenceSeq != 2 || rec.ExpectedCRUID != "cr-v2" {
			t.Fatalf("rollback of active update failed: ok=%v rec=%+v", ok, rec)
		}

		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_rb",
			MigrationId:       "mig_rb",
			MigrationLeaseId:  "nml_rb",
			MigrationFenceSeq: 4,
			Revoke:            true,
		}); err == nil {
			t.Fatal("expected WAL error on revoke")
		}
		rec, ok = s.Get("ins_rb", "nml_rb")
		if !ok || rec.FenceSeq != 2 || rec.ExpectedCRUID != "cr-v2" {
			t.Fatalf("rollback of revoke failed to restore active lease: ok=%v rec=%+v", ok, rec)
		}
		failSave.Store(false)
		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_rb",
			MigrationId:       "mig_rb",
			MigrationLeaseId:  "nml_rb",
			MigrationFenceSeq: 3,
			ExpectedCrUid:     "cr-v3",
		}); err != nil {
			t.Fatalf("rollback of revoke left stale revoked fence blocking fence 3: %v", err)
		}
	})
}

type toggleFailMigrationWAL struct {
	fail *atomic.Bool
}

func (w *toggleFailMigrationWAL) Load(context.Context) (MigrationLeaseWALSnapshot, error) {
	return MigrationLeaseWALSnapshot{}, nil
}

func (w *toggleFailMigrationWAL) Save(context.Context, MigrationLeaseWALSnapshot) error {
	if w.fail.Load() {
		return errors.New("simulated wal failure")
	}
	return nil
}

func TestStoredOperatorResultJSONSizeParity(t *testing.T) {
	cases := []struct {
		id string
		st StoredOperatorResult
	}{
		{
			id: "ins_ascii",
			st: StoredOperatorResult{OperationID: "op_1.1", Ok: true},
		},
		{
			id: "ins_all_fields",
			st: StoredOperatorResult{
				OperationID:           "op_2.1",
				Ok:                    false,
				ErrorCode:             "STALE_STOP",
				Message:               "err \"quote\" \\slash <tag>&\x01\b\f\r\n\t\u2028\u2029中文🚀",
				StorageAbsentVerified: true,
				DataGeneration:        -42,
				DataOwnerOpID:         "op_owner",
				DataVerified:          true,
				MigrationID:           "mig_1",
				MigrationLeaseRole:    3,
				MigrationFenceSeq:     1234567890,
				FenceSeq:              9876543210,
				Durable:               true,
			},
		},
		{
			id: "ins_<>&\"\\\x00",
			st: StoredOperatorResult{
				OperationID: "op_3.1",
				Ok:          true,
				Message:     string([]byte{'a', 0xff, 'b'}),
			},
		},
	}
	for _, tc := range cases {
		m := map[string]StoredOperatorResult{tc.id: tc.st}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		want := len(raw) - 2 + 1
		got := storedOperatorResultEntryJSONBytes(tc.id, tc.st)
		if got != want {
			t.Fatalf("storedOperatorResultEntryJSONBytes(%q) = %d, want %d (raw=%s)", tc.id, got, want, raw)
		}
	}
}

func TestConfigMapResultStoreNoOpSkipAndFencingSafety(t *testing.T) {
	ctx := context.Background()
	var updates atomic.Int64
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			updates.Add(1)
			return cl.Update(ctx, obj, opts...)
		},
	}).Build()

	s1 := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	if _, err := s1.Load(ctx); err != nil {
		t.Fatal(err)
	}
	snap := ResultSnapshot{
		Pending: map[string]StoredOperatorResult{
			"ins_1": {OperationID: "op_1.1", Ok: true, Durable: true},
		},
	}
	updates.Store(0)
	if err := s1.Save(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if updates.Load() != 1 {
		t.Fatalf("first Save updates = %d, want 1", updates.Load())
	}
	if err := s1.Save(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if updates.Load() != 1 {
		t.Fatalf("identical Save must skip Update, got updates=%d", updates.Load())
	}

	var cm corev1.ConfigMap
	if err := cli.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap}, &cm); err != nil {
		t.Fatal(err)
	}
	cm.Data[resultStoreDataKey] = "not-json"
	if err := cli.Update(ctx, &cm); err != nil {
		t.Fatal(err)
	}
	snap2 := ResultSnapshot{
		Pending: map[string]StoredOperatorResult{
			"ins_2": {OperationID: "op_2.1", Ok: true, Durable: true},
		},
	}
	if err := s1.Save(ctx, snap2); err == nil || !strings.Contains(err.Error(), "decode operator result configmap") {
		t.Fatalf("corrupted ConfigMap must fail decode, got %v", err)
	}

	if err := cli.Delete(ctx, &cm); err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	s2 := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	if _, err := s2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s1.Save(ctx, snap2); !errors.Is(err, ErrResultStoreFenced) {
		t.Fatalf("s1 Save after delete+recreate = %v, want ErrResultStoreFenced", err)
	}
}

func TestReconcileSettledStopsBatchesDurableWritesAndFailsClosed(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var updates atomic.Int64
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			updates.Add(1)
			return cl.Update(ctx, obj, opts...)
		},
	}).Build()

	st := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	f := newFake()
	const nBatch = 20
	list := make([]v1alpha1.AgentInstance, nBatch)
	for i := range nBatch {
		id := fmt.Sprintf("ins_batch_%02d", i)
		opID := fmt.Sprintf("op_batch_%02d.1", i)
		cr := v1alpha1.AgentInstance{
			Spec:   v1alpha1.AgentInstanceSpec{InstanceID: id, Running: false, AttemptID: opID},
			Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: opID},
		}
		list[i] = cr
		f.items[id] = &cr
	}

	a := New(f, nil, logger)
	if err := a.SetResultStore(ctx, st); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	for i := range nBatch {
		id := fmt.Sprintf("ins_batch_%02d", i)
		opID := fmt.Sprintf("op_batch_%02d.1", i)
		tr := &trackedOperatorResult{
			res:                   &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: "TIMEOUT"},
			fenceSeq:              uint64(i + 1), //nolint:gosec // positive
			ambiguousStopErr:      true,
			requireDurableStopAck: true,
		}
		a.putResultLocked(id, tr, true)
	}
	a.mu.Unlock()

	updates.Store(0)
	a.reconcileSettledStops(ctx, list)
	if got := updates.Load(); got != 1 {
		t.Fatalf("expected 20 durable settled stops to batch into 1 ConfigMap Update, got %d", got)
	}
	payload, _, exists, err := readConfigMapPayload(ctx, cli)
	if err != nil || !exists || len(payload.Results) != nBatch {
		t.Fatalf("expected %d durable promoted stops in ConfigMap, exists=%v len=%d err=%v", nBatch, exists, len(payload.Results), err)
	}
	a.mu.Lock()
	remAmbig := len(a.ambiguousStopIDs)
	a.mu.Unlock()
	if remAmbig != 0 {
		t.Fatalf("expected ambiguousStopIDs to drain to 0 after promotion, got %d", remAmbig)
	}

	aFail := New(f, nil, logger)
	if err := aFail.SetResultStore(ctx, &failingResultStore{failErr: errors.New("apiserver 503")}); err != nil {
		t.Fatal(err)
	}
	aFail.mu.Lock()
	for i := range 5 {
		id := fmt.Sprintf("ins_batch_%02d", i)
		opID := fmt.Sprintf("op_batch_%02d.1", i)
		tr := &trackedOperatorResult{
			res:                   &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: "TIMEOUT"},
			fenceSeq:              uint64(i + 1), //nolint:gosec // positive
			ambiguousStopErr:      true,
			requireDurableStopAck: true,
		}
		aFail.putResultLocked(id, tr, true)
	}
	aFail.mu.Unlock()
	aFail.reconcileSettledStops(ctx, list[:5])
	aFail.mu.Lock()
	for i := range 5 {
		id := fmt.Sprintf("ins_batch_%02d", i)
		if pr := aFail.pendingResults[id]; pr == nil || !pr.ambiguousStopErr {
			aFail.mu.Unlock()
			t.Fatalf("batched Save failure promoted %s in memory", id)
		}
	}
	aFail.mu.Unlock()
}

func TestReplayResultsFailFastAndExactOrderNoDuplicates(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("disconnected_sender_fails_fast_on_item_0", func(t *testing.T) {
		a := New(newFake(), nil, logger)
		a.mu.Lock()
		for i := range 500 {
			id := fmt.Sprintf("ins_%04d", i)
			a.putResultLocked(id, &trackedOperatorResult{
				res:             &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_%04d.1", i), Ok: true},
				fenceSeq:        uint64(i + 1), //nolint:gosec // positive
				durableRequired: i < 50,
			}, true)
		}
		a.mu.Unlock()

		sender := &countingBenchSender{failAfter: 0, failErr: errors.New("tunnel disconnected")}
		a.SetSender(sender)
		a.ReplayResults(ctx, true)
		if got := sender.calls.Load(); got != 1 {
			t.Fatalf("disconnected ReplayResults called Send %d times, want 1", got)
		}
		a.mu.Lock()
		rem := len(a.pendingResults)
		a.mu.Unlock()
		if rem != 500 {
			t.Fatalf("expected all 500 pending results to remain queued, got %d", rem)
		}
	})

	t.Run("partial_delivery_flushes_and_keeps_remainder", func(t *testing.T) {
		store := &memOperatorResultStore{}
		a := New(newFake(), nil, logger)
		if err := a.SetResultStore(ctx, store); err != nil {
			t.Fatal(err)
		}
		for i := range 10 {
			id := fmt.Sprintf("ins_%02d", i)
			res := &tunnelv1.OperationResult{OperationId: fmt.Sprintf("op_%02d.1", i), Ok: true}
			if _, _, err := a.recordResultForReplayOpts(ctx, id, uint64(i+1), res, true, false, false, true); err != nil { //nolint:gosec // positive
				t.Fatal(err)
			}
		}
		sender := &countingBenchSender{failAfter: 3, failErr: errors.New("tunnel dropped mid-replay")}
		a.SetSender(sender)
		a.ReplayResults(ctx, true)
		if got := sender.calls.Load(); got != 4 {
			t.Fatalf("expected 4 Send calls (3 ok + 1 fail-fast), got %d", got)
		}
		a.mu.Lock()
		rem := len(a.pendingResults)
		a.mu.Unlock()
		if rem != 7 {
			t.Fatalf("expected 7 remaining pending results, got %d", rem)
		}
		store.mu.Lock()
		storedPend := len(store.snap.Pending)
		store.mu.Unlock()
		if storedPend != 7 {
			t.Fatalf("expected store to flush 3 delivered results leaving 7 pending, got %d", storedPend)
		}
	})

	t.Run("healthy_includeLast_preserves_4tier_order_without_duplicates", func(t *testing.T) {
		a := New(newFake(), nil, logger)
		a.mu.Lock()
		a.putResultLocked("ins_d_other_last", &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: "op_ol.1", Ok: true}}, false)
		a.putResultLocked("ins_c_other_pend", &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: "op_op.1", Ok: true}}, true)
		a.putResultLocked("ins_b_dur_last", &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: "op_dl.1", Ok: true}, durableRequired: true}, false)
		a.putResultLocked("ins_a_dur_pend", &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: "op_dp.1", Ok: true}, durableRequired: true}, true)
		a.mu.Unlock()

		sender := &opCaptureSender{}
		a.SetSender(sender)
		a.ReplayResults(ctx, true)
		sender.mu.Lock()
		got := make([]string, 0, len(sender.msgs))
		for _, m := range sender.msgs {
			if r := m.GetResult(); r != nil {
				got = append(got, r.GetOperationId())
			}
		}
		sender.mu.Unlock()
		want := "op_dp.1,op_dl.1,op_op.1,op_ol.1"
		if strings.Join(got, ",") != want {
			t.Fatalf("ReplayResults(includeLast=true) order = %q, want %q", strings.Join(got, ","), want)
		}
	})
}

func TestSweepPendingWithdrawalsParallelAndDeduplicated(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var calls atomic.Int64
	f := newFake()
	f.findDirectHook = func(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
		calls.Add(1)
		time.Sleep(2 * time.Millisecond)
		return &v1alpha1.AgentInstance{
			Spec:   v1alpha1.AgentInstanceSpec{InstanceID: id, Running: false, AttemptID: "op_w.1" + withdrawSuffix},
			Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: "op_w.1" + withdrawSuffix},
		}, nil
	}
	a := New(f, nil, logger)
	const n = 16
	list := make([]v1alpha1.AgentInstance, 0, n+1)
	for i := range n {
		id := fmt.Sprintf("ins_sw_%02d", i)
		f.items[id] = &v1alpha1.AgentInstance{
			Spec: v1alpha1.AgentInstanceSpec{InstanceID: id, Running: true, AttemptID: "op_w.1"},
		}
		list = append(list, v1alpha1.AgentInstance{
			Spec: v1alpha1.AgentInstanceSpec{InstanceID: id, Running: true, AttemptID: "op_w.1"},
			Status: v1alpha1.AgentInstanceStatus{
				Phase:             v1alpha1.PhaseFailed,
				Message:           k8s.MessageUnschedulable + ": cpu",
				ObservedAttemptID: "op_w.1",
			},
		})
		a.rememberPendingWithdrawal(id, "op_w.1", 1)
	}
	list = append(list, list[0])

	a.sweepPendingWithdrawals(ctx, list)
	if got := calls.Load(); got != n {
		t.Fatalf("expected %d deduplicated withdrawals, got %d FindDirect calls", n, got)
	}
	if rem := a.pendingWithdrawalIDs(); len(rem) != 0 {
		t.Fatalf("expected all pending withdrawals cleared, got %v", rem)
	}
}

func TestMigrationLeaseWALDualLeaderFencingAndUIDMatrix(t *testing.T) {
	ctx := context.Background()

	t.Run("dual_leader_takeover_blocks_noop_cross_instance_and_duplicate_revoke", func(t *testing.T) {
		cli := newUIDAssigningClient(t)
		lctxA, cancelA := context.WithCancel(ctx)
		defer cancelA()
		lctxB, cancelB := context.WithCancel(ctx)
		defer cancelB()

		walA := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(lctxA)
		storeA := NewMigrationLeaseStore()
		if err := storeA.LoadFromStore(lctxA, walA); err != nil {
			t.Fatal(err)
		}
		activeFence5 := &tunnelv1.SyncMigrationLease{
			InstanceId:         "ins_f1",
			MigrationId:        "mig_f1",
			MigrationLeaseId:   "nml_f1",
			MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			MigrationFenceSeq:  5,
		}
		if err := storeA.SyncContext(lctxA, activeFence5); err != nil {
			t.Fatalf("leader A initial sync: %v", err)
		}

		walB := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(lctxB)
		storeB := NewMigrationLeaseStore()
		if err := storeB.LoadFromStore(lctxB, walB); err != nil {
			t.Fatalf("leader B load: %v", err)
		}
		revokeFence6 := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_f1",
			MigrationId:       "mig_f1",
			MigrationLeaseId:  "nml_f1",
			MigrationFenceSeq: 6,
			Revoke:            true,
		}
		if err := storeB.SyncContext(lctxB, revokeFence6); err != nil {
			t.Fatalf("leader B revoke fence 6: %v", err)
		}

		if err := storeA.SyncContext(lctxA, activeFence5); !errors.Is(err, ErrMigrationLeaseWALFenced) {
			t.Fatalf("stale leader A noop resync = %v, want ErrMigrationLeaseWALFenced", err)
		}

		crossInst := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_other",
			MigrationId:       "mig_other",
			MigrationLeaseId:  "nml_other",
			MigrationFenceSeq: 1,
		}
		if err := storeA.SyncContext(lctxA, crossInst); !errors.Is(err, ErrMigrationLeaseWALFenced) {
			t.Fatalf("stale leader A cross-instance write = %v, want ErrMigrationLeaseWALFenced", err)
		}
		if _, ok := storeA.Get("ins_other", "nml_other"); ok {
			t.Fatal("fenced leader A cross-instance write mutated memory")
		}

		if err := storeA.SyncContext(lctxA, revokeFence6); !errors.Is(err, ErrMigrationLeaseWALFenced) {
			t.Fatalf("stale leader A revoke after takeover = %v, want ErrMigrationLeaseWALFenced", err)
		}

		var cm corev1.ConfigMap
		if err := cli.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultMigrationLeaseConfigMap}, &cm); err != nil {
			t.Fatal(err)
		}
		snap, err := decodeMigrationLeaseWALSnapshot([]byte(cm.Data[migrationlease.WALFileName]))
		if err != nil {
			t.Fatal(err)
		}
		if snap.ActiveMigrationLeases["ins_f1"]["nml_f1"] != nil {
			t.Fatalf("fenced leader A resurrected revoked lease in ConfigMap: %+v", snap.ActiveMigrationLeases)
		}
		if snap.RevokedFences["ins_f1"]["nml_f1"] != 6 {
			t.Fatalf("leader B revoked fence 6 lost: %+v", snap.RevokedFences)
		}

		cancelA()
		if err := storeA.SyncContext(ctx, activeFence5); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled leader A noop sync = %v, want context.Canceled", err)
		}
	})

	t.Run("duplicate_revoke_noop_fenced_after_takeover", func(t *testing.T) {
		cli := newUIDAssigningClient(t)
		walA := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
		storeA := NewMigrationLeaseStore()
		if err := storeA.LoadFromStore(ctx, walA); err != nil {
			t.Fatal(err)
		}
		rev := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_dup_rev",
			MigrationId:       "mig_dup_rev",
			MigrationLeaseId:  "nml_dup_rev",
			MigrationFenceSeq: 4,
			Revoke:            true,
		}
		if err := storeA.SyncContext(ctx, rev); err != nil {
			t.Fatal(err)
		}

		walB := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
		storeB := NewMigrationLeaseStore()
		if err := storeB.LoadFromStore(ctx, walB); err != nil {
			t.Fatal(err)
		}
		if err := storeA.SyncContext(ctx, rev); !errors.Is(err, ErrMigrationLeaseWALFenced) {
			t.Fatalf("stale leader A duplicate revoke noop = %v, want ErrMigrationLeaseWALFenced", err)
		}
	})

	t.Run("configmap_delete_and_recreate_uid_and_rv_reuse_fenced", func(t *testing.T) {
		for _, withUID := range []bool{true, false} {
			name := "empty_uid_rv_reuse"
			if withUID {
				name = "distinct_uid"
			}
			t.Run(name, func(t *testing.T) {
				var cli client.Client
				if withUID {
					cli = newUIDAssigningClient(t)
				} else {
					scheme := runtime.NewScheme()
					if err := corev1.AddToScheme(scheme); err != nil {
						t.Fatal(err)
					}
					cli = fake.NewClientBuilder().WithScheme(scheme).Build()
				}
				walA := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
				storeA := NewMigrationLeaseStore()
				if err := storeA.LoadFromStore(ctx, walA); err != nil {
					t.Fatal(err)
				}
				req := &tunnelv1.SyncMigrationLease{
					InstanceId:        "ins_uid",
					MigrationId:       "mig_uid",
					MigrationLeaseId:  "nml_uid",
					MigrationFenceSeq: 2,
				}
				if err := storeA.SyncContext(ctx, req); err != nil {
					t.Fatal(err)
				}
				if err := cli.Delete(ctx, &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Namespace: "opengent-system", Name: DefaultMigrationLeaseConfigMap},
				}); err != nil {
					t.Fatal(err)
				}
				if err := storeA.SyncContext(ctx, req); !errors.Is(err, ErrMigrationLeaseWALFenced) {
					t.Fatalf("noop sync after CM delete = %v, want ErrMigrationLeaseWALFenced", err)
				}
				walB := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
				storeB := NewMigrationLeaseStore()
				if err := storeB.LoadFromStore(ctx, walB); err != nil {
					t.Fatal(err)
				}
				if err := storeA.SyncContext(ctx, req); !errors.Is(err, ErrMigrationLeaseWALFenced) {
					t.Fatalf("noop sync after CM recreate = %v, want ErrMigrationLeaseWALFenced", err)
				}
				req2 := &tunnelv1.SyncMigrationLease{
					InstanceId:        "ins_uid",
					MigrationId:       "mig_uid",
					MigrationLeaseId:  "nml_uid",
					MigrationFenceSeq: 3,
				}
				if err := storeA.SyncContext(ctx, req2); !errors.Is(err, ErrMigrationLeaseWALFenced) {
					t.Fatalf("save after CM recreate = %v, want ErrMigrationLeaseWALFenced", err)
				}
			})
		}
	})
}

type blockingProber struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *blockingProber) InspectInstanceResourcesReadOnly(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	p.once.Do(func() { close(p.entered) })
	select {
	case <-p.release:
		return &tunnelv1.ProbeInstanceStorageSealResponse{RequestId: req.GetRequestId(), Ok: true}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type countingDeleteInstances struct {
	*fakeInstances
	deletes atomic.Int64
}

func (c *countingDeleteInstances) Delete(ctx context.Context, id, opID string) error {
	c.deletes.Add(1)
	return c.fakeInstances.Delete(ctx, id, opID)
}

func TestMigrationDeleteCannotBypassQueuedRevokeOnSessionCancelOrWALFailure(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("session_cancel_commits_queued_revoke_and_blocks_concurrent_deletes", func(t *testing.T) {
		leaderCtx, cancelLeader := context.WithCancel(context.Background())
		defer cancelLeader()
		sessCtx, cancelSess := context.WithCancel(context.Background())

		inst := &countingDeleteInstances{fakeInstances: newFake()}
		a := New(inst, nil, logger)
		if err := a.SetResultStore(leaderCtx, nil); err != nil {
			t.Fatal(err)
		}
		sender := &opCaptureSender{}
		a.SetSender(sender)
		prober := &blockingProber{entered: make(chan struct{}), release: make(chan struct{})}
		a.SetMigrationHandlers(prober, nil)

		a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "sync-b2-5",
					InstanceId:         "ins_b2",
					MigrationId:        "mig_b2",
					MigrationLeaseId:   "nml_b2",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.Wait()

		a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "probe-block-b2",
					InstanceId: "ins_b2",
				},
			},
		})
		select {
		case <-prober.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("probe did not enter")
		}

		a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "revoke-b2-6",
					InstanceId:        "ins_b2",
					MigrationId:       "mig_b2",
					MigrationLeaseId:  "nml_b2",
					MigrationFenceSeq: 6,
					Revoke:            true,
				},
			},
		})

		for _, opID := range []string{"op_b2_del.1", "op_b2_del.2"} {
			a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Delete{
					Delete: &tunnelv1.DeleteInstance{
						OperationId:        opID,
						InstanceId:         "ins_b2",
						FenceSeq:           5,
						MigrationId:        "mig_b2",
						MigrationLeaseId:   "nml_b2",
						MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
						MigrationFenceSeq:  5,
					},
				},
			})
		}

		cancelSess()
		a.Wait()

		if got := inst.deletes.Load(); got != 0 {
			t.Fatalf("Delete bypassed queued revoke after sessionCtx cancel: deletes=%d", got)
		}
		if _, active := a.ensureMigrationLeases().Get("ins_b2", "nml_b2"); active {
			t.Fatal("queued revoke did not commit under leaderCtx after sessionCtx cancel")
		}
		rejected := 0
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetResult(); r != nil && strings.HasPrefix(r.GetOperationId(), "op_b2_del.") {
				if r.GetOk() || r.GetErrorCode() != "STALE_MIGRATION_FENCE_SEQ" {
					sender.mu.Unlock()
					t.Fatalf("expected STALE_MIGRATION_FENCE_SEQ for %s, got %+v", r.GetOperationId(), r)
				}
				rejected++
			}
		}
		sender.mu.Unlock()
		if rejected != 2 {
			t.Fatalf("expected 2 rejected Delete results, got %d", rejected)
		}
	})

	t.Run("wal_failure_on_queued_revoke_fails_delete_closed", func(t *testing.T) {
		ctx := context.Background()
		var failWAL atomic.Bool
		inst := &countingDeleteInstances{fakeInstances: newFake()}
		a := New(inst, nil, logger)
		if err := a.SetMigrationLeaseStore(ctx, &toggleFailMigrationWAL{fail: &failWAL}); err != nil {
			t.Fatal(err)
		}
		sender := &opCaptureSender{}
		a.SetSender(sender)
		prober := &blockingProber{entered: make(chan struct{}), release: make(chan struct{})}
		a.SetMigrationHandlers(prober, nil)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "sync-b2w-5",
					InstanceId:         "ins_b2w",
					MigrationId:        "mig_b2w",
					MigrationLeaseId:   "nml_b2w",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.Wait()

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "probe-b2w",
					InstanceId: "ins_b2w",
				},
			},
		})
		<-prober.entered

		failWAL.Store(true)
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "revoke-b2w-6",
					InstanceId:        "ins_b2w",
					MigrationId:       "mig_b2w",
					MigrationLeaseId:  "nml_b2w",
					MigrationFenceSeq: 6,
					Revoke:            true,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{
				Delete: &tunnelv1.DeleteInstance{
					OperationId:        "op_b2w_del.1",
					InstanceId:         "ins_b2w",
					FenceSeq:           5,
					MigrationId:        "mig_b2w",
					MigrationLeaseId:   "nml_b2w",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  5,
				},
			},
		})
		close(prober.release)
		a.Wait()

		if got := inst.deletes.Load(); got != 0 {
			t.Fatalf("Delete bypassed WAL-failed queued revoke: deletes=%d", got)
		}
		var delRes *tunnelv1.OperationResult
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetResult(); r != nil && r.GetOperationId() == "op_b2w_del.1" {
				delRes = r
			}
		}
		sender.mu.Unlock()
		if delRes == nil || delRes.GetOk() || delRes.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
			t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED fail-closed delete, got %+v", delRes)
		}
	})
}

func TestMigrationControlEmptyInstanceIDNeverWedges(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := New(newFake(), nil, logger)
	sender := &opCaptureSender{}
	a.SetSender(sender)
	a.SetMigrationHandlers(&delayedProber{}, nil)

	for i := range 2 {
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         fmt.Sprintf("empty-sync-%d", i),
					InstanceId:        "",
					MigrationLeaseId:  "nml_1",
					MigrationFenceSeq: 1,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  fmt.Sprintf("empty-probe-%d", i),
					InstanceId: "",
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:       fmt.Sprintf("empty-seal-%d", i),
					InstanceId:        "",
					MigrationId:       "mig_1",
					MigrationLeaseId:  "nml_1",
					MigrationFenceSeq: 1,
					Action:            tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
				},
			},
		})
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
			ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "valid-probe",
				InstanceId: "ins_valid",
			},
		},
	})
	a.Wait()

	var syncErrs, probeErrs, sealErrs, validProbes int
	sender.mu.Lock()
	for _, m := range sender.msgs {
		if r := m.GetSyncMigrationLeaseResult(); r != nil && strings.HasPrefix(r.GetRequestId(), "empty-sync-") {
			if !r.GetOk() && r.GetErrorCode() == "MIGRATION_LEASE_SYNC_FAILED" {
				syncErrs++
			}
		}
		if r := m.GetProbeInstanceStorageSealResult(); r != nil {
			if strings.HasPrefix(r.GetRequestId(), "empty-probe-") && !r.GetOk() && strings.Contains(r.GetErrorCode(), "instance_id") {
				probeErrs++
			}
			if r.GetRequestId() == "valid-probe" && r.GetOk() {
				validProbes++
			}
		}
		if r := m.GetResult(); r != nil && strings.HasPrefix(r.GetOperationId(), "empty-seal-") {
			if !r.GetOk() && r.GetErrorCode() == "INVALID_MIGRATION_LEASE_FENCE" {
				sealErrs++
			}
		}
	}
	sender.mu.Unlock()
	if syncErrs != 2 || probeErrs != 2 || sealErrs != 2 || validProbes != 1 {
		t.Fatalf("unexpected empty-instanceID counts: syncErrs=%d probeErrs=%d sealErrs=%d validProbes=%d", syncErrs, probeErrs, sealErrs, validProbes)
	}

	var ran atomic.Int64
	for range 3 {
		a.enqueueMigrationControl(ctx, "", "", 0, migrationTaskNonCritical, func(context.Context, context.Context) error {
			ran.Add(1)
			return nil
		})
	}
	a.Wait()
	if ran.Load() != 3 {
		t.Fatalf("direct empty-key tasks wedged: ran=%d, want 3", ran.Load())
	}
	a.mu.Lock()
	qCount := len(a.migQueues)
	a.mu.Unlock()
	if qCount != 0 {
		t.Fatalf("migQueues not drained after empty-key tasks: len=%d", qCount)
	}
}

func TestMigrationControlQueueBackpressureAndCancelCleanup(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	sessCtx, cancelSess := context.WithCancel(context.Background())
	defer cancelSess()

	inst := &countingDeleteInstances{fakeInstances: newFake()}
	a := New(inst, nil, logger)
	a.migControlLimit = 1
	a.migPerInstanceLimit = 2
	a.migGlobalLimit = 4
	if err := a.SetResultStore(leaderCtx, nil); err != nil {
		t.Fatal(err)
	}
	sender := &opCaptureSender{}
	a.SetSender(sender)
	prober := &blockingProber{entered: make(chan struct{}), release: make(chan struct{})}
	a.SetMigrationHandlers(prober, nil)

	a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          "sat-init",
				InstanceId:         "ins_sat",
				MigrationId:        "mig_sat",
				MigrationLeaseId:   "nml_sat",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  5,
			},
		},
	})
	a.Wait()

	a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
			ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "sat-block",
				InstanceId: "ins_sat",
			},
		},
	})
	<-prober.entered

	for i := range 2 {
		a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  fmt.Sprintf("sat-q-%d", i),
					InstanceId: "ins_sat",
				},
			},
		})
	}
	a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
			ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
				RequestId:  "sat-probe-overflow",
				InstanceId: "ins_sat",
			},
		},
	})
	a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
			VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
				OperationId:        "sat-seal-overflow",
				InstanceId:         "ins_sat",
				MigrationId:        "mig_sat",
				MigrationLeaseId:   "nml_sat",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  5,
				Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
			},
		},
	})

	a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:         "sat-rev-admitted-1",
				InstanceId:        "ins_sat",
				MigrationId:       "mig_sat",
				MigrationLeaseId:  "nml_sat",
				MigrationFenceSeq: 6,
				Revoke:            true,
			},
		},
	})
	a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:         "sat-rev-admitted-2",
				InstanceId:        "ins_sat",
				MigrationId:       "mig_sat",
				MigrationLeaseId:  "nml_sat",
				MigrationFenceSeq: 7,
				Revoke:            true,
			},
		},
	})
	a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:         "sat-rev-overflow",
				InstanceId:        "ins_sat",
				MigrationId:       "mig_sat",
				MigrationLeaseId:  "nml_sat",
				MigrationFenceSeq: 8,
				Revoke:            true,
			},
		},
	})

	a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Delete{
			Delete: &tunnelv1.DeleteInstance{
				OperationId:        "op_sat_del.1",
				InstanceId:         "ins_sat",
				FenceSeq:           5,
				MigrationId:        "mig_sat",
				MigrationLeaseId:   "nml_sat",
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  5,
			},
		},
	})

	close(prober.release)
	a.Wait()

	if got := inst.deletes.Load(); got != 0 {
		t.Fatalf("Delete succeeded under saturated revoke guard: deletes=%d", got)
	}
	var sawProbeSat, sawSealSat, sawRevOverflow, sawDelRejected bool
	sender.mu.Lock()
	for _, m := range sender.msgs {
		if r := m.GetProbeInstanceStorageSealResult(); r != nil && r.GetRequestId() == "sat-probe-overflow" && !r.GetOk() && strings.Contains(r.GetErrorCode(), "saturated") {
			sawProbeSat = true
		}
		if r := m.GetResult(); r != nil && r.GetOperationId() == "sat-seal-overflow" && !r.GetOk() && r.GetErrorCode() == "MIGRATION_CONTROL_BUSY" {
			sawSealSat = true
		}
		if r := m.GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == "sat-rev-overflow" && !r.GetOk() && strings.Contains(r.GetMessage(), "saturated") {
			sawRevOverflow = true
		}
		if r := m.GetResult(); r != nil && r.GetOperationId() == "op_sat_del.1" && !r.GetOk() && r.GetErrorCode() == "MIGRATION_LEASE_SYNC_FAILED" {
			sawDelRejected = true
		}
	}
	sender.mu.Unlock()
	if !sawProbeSat || !sawSealSat || !sawRevOverflow || !sawDelRejected {
		t.Fatalf("missing backpressure assertions: probe=%v seal=%v revOverflow=%v delRejected=%v", sawProbeSat, sawSealSat, sawRevOverflow, sawDelRejected)
	}

	a.mu.Lock()
	if a.migQueuedTotal != 0 || len(a.migQueues) != 0 || a.migWorkers != 0 || a.migRejectWorkers != 0 {
		a.mu.Unlock()
		t.Fatalf("expected clean queue/worker state after Wait: queued=%d queues=%d workers=%d rejectWorkers=%d",
			a.migQueuedTotal, len(a.migQueues), a.migWorkers, a.migRejectWorkers)
	}
	if got := a.pendingRevokeFenceLocked("ins_sat", "nml_sat"); got != 8 {
		a.mu.Unlock()
		t.Fatalf("prior enqueued revoke cleared newer saturated revoke guard prematurely: got fence=%d, want 8", got)
	}
	a.mu.Unlock()

	a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:         "sat-rev-final",
				InstanceId:        "ins_sat",
				MigrationId:       "mig_sat",
				MigrationLeaseId:  "nml_sat",
				MigrationFenceSeq: 8,
				Revoke:            true,
			},
		},
	})
	a.Wait()
	if got := a.pendingRevokeFence("ins_sat", "nml_sat"); got != 0 {
		t.Fatalf("post-saturation revoke did not clear saturated revoke guard: got fence=%d", got)
	}
}

func TestConfigMapResultStoreSaveRejectsStructuralJSONCorruption(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		buildJSON func(epoch int64, fenceID string) string
	}{
		{
			name: "results_is_array",
			buildJSON: func(epoch int64, fenceID string) string {
				return fmt.Sprintf(`{"epoch":%d,"fence_id":%q,"results":[]}`, epoch, fenceID)
			},
		},
		{
			name: "fence_seq_is_string",
			buildJSON: func(epoch int64, fenceID string) string {
				return fmt.Sprintf(`{"epoch":%d,"fence_id":%q,"results":{"ins_1":{"operation_id":"op_1","ok":true,"fence_seq":"bad"}}}`, epoch, fenceID)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := newUIDAssigningClient(t)
			st := NewConfigMapResultStore(cli, cli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
			if _, err := st.Load(ctx); err != nil {
				t.Fatal(err)
			}
			st.mu.Lock()
			epoch, fenceID := st.epoch, st.fenceID
			st.mu.Unlock()

			var cm corev1.ConfigMap
			if err := cli.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap}, &cm); err != nil {
				t.Fatal(err)
			}
			corrupt := tc.buildJSON(epoch, fenceID)
			cm.Data[resultStoreDataKey] = corrupt
			if err := cli.Update(ctx, &cm); err != nil {
				t.Fatal(err)
			}

			err := st.Save(ctx, ResultSnapshot{
				Pending: map[string]StoredOperatorResult{
					"ins_new": {OperationID: "op_new.1", Ok: true, Durable: true},
				},
			})
			if err == nil || !strings.Contains(err.Error(), "decode operator result configmap") {
				t.Fatalf("expected decode error for %s, got %v", tc.name, err)
			}

			var after corev1.ConfigMap
			if err := cli.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap}, &after); err != nil {
				t.Fatal(err)
			}
			if after.Data[resultStoreDataKey] != corrupt {
				t.Fatal("corrupted ConfigMap was overwritten despite structural JSON error")
			}
		})
	}
}

type retainingMigrationWAL struct {
	mu    sync.Mutex
	snaps []MigrationLeaseWALSnapshot
}

func (w *retainingMigrationWAL) Load(context.Context) (MigrationLeaseWALSnapshot, error) {
	return MigrationLeaseWALSnapshot{}, nil
}

func (w *retainingMigrationWAL) Save(_ context.Context, snap MigrationLeaseWALSnapshot) error {
	w.mu.Lock()
	w.snaps = append(w.snaps, snap)
	w.mu.Unlock()
	return nil
}

func TestMigrationLeaseStoreCustomRetainingWALNoAliasingOrRace(t *testing.T) {
	ctx := context.Background()
	wal := &retainingMigrationWAL{}
	s := NewMigrationLeaseStore()
	if err := s.LoadFromStore(ctx, wal); err != nil {
		t.Fatal(err)
	}

	stopReader := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopReader:
				return
			default:
				wal.mu.Lock()
				cur := append([]MigrationLeaseWALSnapshot(nil), wal.snaps...)
				wal.mu.Unlock()
				for _, snap := range cur {
					for _, byLease := range snap.ActiveMigrationLeases {
						for _, rec := range byLease {
							_ = rec.FenceSeq
							_ = rec.ExpectedCRUID
						}
					}
					for _, byRev := range snap.RevokedFences {
						for _, f := range byRev {
							_ = f
						}
					}
				}
			}
		}
	}()

	for i := 1; i <= 50; i++ {
		if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_alias",
			MigrationId:       "mig_alias",
			MigrationLeaseId:  "nml_alias",
			MigrationFenceSeq: uint64(i), //nolint:gosec // positive loop index
			ExpectedCrUid:     fmt.Sprintf("cr-v%d", i),
		}); err != nil {
			close(stopReader)
			wg.Wait()
			t.Fatal(err)
		}
	}
	if err := s.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
		InstanceId:        "ins_alias",
		MigrationId:       "mig_alias",
		MigrationLeaseId:  "nml_alias",
		MigrationFenceSeq: 51,
		Revoke:            true,
	}); err != nil {
		close(stopReader)
		wg.Wait()
		t.Fatal(err)
	}

	close(stopReader)
	wg.Wait()

	wal.mu.Lock()
	defer wal.mu.Unlock()
	if len(wal.snaps) != 51 {
		t.Fatalf("expected 51 retained snapshots, got %d", len(wal.snaps))
	}
	firstRec := wal.snaps[0].ActiveMigrationLeases["ins_alias"]["nml_alias"]
	if firstRec == nil || firstRec.FenceSeq != 1 || firstRec.ExpectedCRUID != "cr-v1" {
		t.Fatalf("snapshot 0 was aliased/mutated by subsequent SyncContext calls: %+v", firstRec)
	}
	if len(wal.snaps[0].RevokedFences) != 0 {
		t.Fatalf("snapshot 0 revokedFences was aliased/mutated: %+v", wal.snaps[0].RevokedFences)
	}
	if wal.snaps[50].ActiveMigrationLeases["ins_alias"]["nml_alias"] != nil || wal.snaps[50].RevokedFences["ins_alias"]["nml_alias"] != 51 {
		t.Fatalf("final snapshot missing revoke: %+v", wal.snaps[50])
	}
}

type quotaLimitedResultStore struct {
	mu         sync.Mutex
	maxPending int
	saved      ResultSnapshot
	saveCalls  int
}

func (s *quotaLimitedResultStore) Load(context.Context) (ResultSnapshot, error) {
	return ResultSnapshot{}, nil
}

func (s *quotaLimitedResultStore) Save(_ context.Context, snap ResultSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveCalls++
	if len(snap.Pending) > s.maxPending {
		return fmt.Errorf("%w: pending count %d > %d", ErrResultStoreQuotaExceeded, len(snap.Pending), s.maxPending)
	}
	s.saved = ResultSnapshot{
		Pending: make(map[string]StoredOperatorResult, len(snap.Pending)),
		Last:    make(map[string]StoredOperatorResult, len(snap.Last)),
	}
	for k, v := range snap.Pending {
		s.saved.Pending[k] = v
	}
	for k, v := range snap.Last {
		s.saved.Last[k] = v
	}
	return nil
}

func TestReconcileSettledStopsBatchSaveQuotaFallback(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	f := newFake()
	cr1 := v1alpha1.AgentInstance{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "ins_q1", Running: false, AttemptID: "op_q1.1"},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: "op_q1.1"},
	}
	cr2 := v1alpha1.AgentInstance{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "ins_q2", Running: false, AttemptID: "op_q2.1"},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: "op_q2.1"},
	}
	f.items["ins_q1"] = &cr1
	f.items["ins_q2"] = &cr2

	store := &quotaLimitedResultStore{maxPending: 1}
	a := New(f, nil, logger)
	if err := a.SetResultStore(ctx, store); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.putResultLocked("ins_q1", &trackedOperatorResult{
		res:                   &tunnelv1.OperationResult{OperationId: "op_q1.1", Ok: false, ErrorCode: "TIMEOUT"},
		fenceSeq:              1,
		ambiguousStopErr:      true,
		requireDurableStopAck: true,
	}, true)
	a.putResultLocked("ins_q2", &trackedOperatorResult{
		res:                   &tunnelv1.OperationResult{OperationId: "op_q2.1", Ok: false, ErrorCode: "TIMEOUT"},
		fenceSeq:              2,
		ambiguousStopErr:      true,
		requireDurableStopAck: true,
	}, true)
	a.mu.Unlock()

	a.reconcileSettledStops(ctx, []v1alpha1.AgentInstance{cr1, cr2})

	store.mu.Lock()
	savedQ1, hasQ1 := store.saved.Pending["ins_q1"]
	_, hasQ2 := store.saved.Pending["ins_q2"]
	store.mu.Unlock()
	if !hasQ1 || !savedQ1.Ok || savedQ1.OperationID != "op_q1.1" {
		t.Fatalf("expected ins_q1 persisted via quota fallback, hasQ1=%v saved=%+v", hasQ1, savedQ1)
	}
	if hasQ2 {
		t.Fatal("ins_q2 should not have been persisted beyond quota")
	}

	a.mu.Lock()
	q1Pr := a.pendingResults["ins_q1"]
	q2Pr := a.pendingResults["ins_q2"]
	_, q1Ambig := a.ambiguousStopIDs["ins_q1"]
	_, q2Ambig := a.ambiguousStopIDs["ins_q2"]
	a.mu.Unlock()
	if q1Pr == nil || q1Pr.ambiguousStopErr || !q1Pr.res.GetOk() || q1Ambig {
		t.Fatalf("ins_q1 should be promoted and removed from ambiguousStopIDs: pr=%+v ambig=%v", q1Pr, q1Ambig)
	}
	if q2Pr == nil || !q2Pr.ambiguousStopErr || !q2Ambig {
		t.Fatalf("ins_q2 must remain ambiguous after quota failure: pr=%+v ambig=%v", q2Pr, q2Ambig)
	}
}

type residualCheckingFakeInstances struct {
	*fakeInstances
	hasResources func(ctx context.Context, instanceID string) (bool, error)
}

func (r *residualCheckingFakeInstances) HasInstanceResources(ctx context.Context, instanceID string) (bool, error) {
	return r.hasResources(ctx, instanceID)
}

func TestReconcileSettledStopsNotFoundChecksResidualResources(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name        string
		hasRes      bool
		resErr      error
		wantPromote bool
	}{
		{name: "residuals_exist_stays_ambiguous", hasRes: true, resErr: nil, wantPromote: false},
		{name: "residual_check_error_fails_closed", hasRes: false, resErr: errors.New("apiserver 503"), wantPromote: false},
		{name: "zero_residuals_promotes_cleanly", hasRes: false, resErr: nil, wantPromote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newFake()
			base.findDirectHook = func(context.Context, string) (*v1alpha1.AgentInstance, error) {
				return nil, k8s.ErrNotFound
			}
			inst := &residualCheckingFakeInstances{
				fakeInstances: base,
				hasResources: func(context.Context, string) (bool, error) {
					return tc.hasRes, tc.resErr
				},
			}
			a := New(inst, nil, logger)
			a.rememberPendingWithdrawal("ins_res", "op_run.1", 1)
			a.mu.Lock()
			a.putResultLocked("ins_res", &trackedOperatorResult{
				res:                   &tunnelv1.OperationResult{OperationId: "op_stop.1", Ok: false, ErrorCode: "TIMEOUT"},
				fenceSeq:              2,
				ambiguousStopErr:      true,
				requireDurableStopAck: true,
			}, true)
			a.mu.Unlock()

			a.reconcileSettledStops(ctx, nil)

			a.mu.Lock()
			pr := a.pendingResults["ins_res"]
			_, stillAmbig := a.ambiguousStopIDs["ins_res"]
			a.mu.Unlock()
			pw := a.pendingWithdrawal("ins_res")

			if tc.wantPromote {
				if pr == nil || pr.ambiguousStopErr || !pr.res.GetOk() || stillAmbig {
					t.Fatalf("expected promotion when zero residuals, pr=%+v ambig=%v", pr, stillAmbig)
				}
				if pw != "" {
					t.Fatalf("expected pending withdrawal cleared on promotion, got %q", pw)
				}
			} else {
				if pr == nil || !pr.ambiguousStopErr || pr.res.GetOk() || !stillAmbig {
					t.Fatalf("expected stop to remain ambiguous when residuals exist or check fails, pr=%+v ambig=%v", pr, stillAmbig)
				}
				if pw != "op_run.1" {
					t.Fatalf("expected pending withdrawal preserved while residuals exist/unknown, got %q", pw)
				}
			}
		})
	}
}

func TestPostDequeueDeleteAndSealBlockedAfterWALFailedRevoke(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	findOpResult := func(sender *opCaptureSender, opID string) *tunnelv1.OperationResult {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for i := len(sender.msgs) - 1; i >= 0; i-- {
			if r := sender.msgs[i].GetResult(); r != nil && r.GetOperationId() == opID {
				return r
			}
		}
		return nil
	}

	findSyncResult := func(sender *opCaptureSender, reqID string) *tunnelv1.SyncMigrationLeaseResult {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for i := len(sender.msgs) - 1; i >= 0; i-- {
			if r := sender.msgs[i].GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == reqID {
				return r
			}
		}
		return nil
	}

	for _, tc := range []struct {
		name               string
		role               tunnelv1.MigrationLeaseRole
		recoveryRevoke     bool
		recoveryFence      uint64
		postRecoveryCode   string
		postRecoveryFence  uint64
		wantPostRecoveryOK bool
	}{
		{
			name:               "delete_blocked_until_persisted_revoke_6",
			role:               tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			recoveryRevoke:     true,
			recoveryFence:      6,
			postRecoveryCode:   "STALE_MIGRATION_FENCE_SEQ",
			postRecoveryFence:  5,
			wantPostRecoveryOK: false,
		},
		{
			name:               "delete_blocked_until_persisted_higher_revoke_8",
			role:               tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			recoveryRevoke:     true,
			recoveryFence:      8,
			postRecoveryCode:   "STALE_MIGRATION_FENCE_SEQ",
			postRecoveryFence:  5,
			wantPostRecoveryOK: false,
		},
		{
			name:               "delete_blocked_until_persisted_higher_grant_7",
			role:               tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
			recoveryRevoke:     false,
			recoveryFence:      7,
			postRecoveryFence:  7,
			wantPostRecoveryOK: true,
		},
		{
			name:               "seal_blocked_until_persisted_revoke_6",
			role:               tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			recoveryRevoke:     true,
			recoveryFence:      6,
			postRecoveryCode:   "STALE_MIGRATION_FENCE_SEQ",
			postRecoveryFence:  5,
			wantPostRecoveryOK: false,
		},
		{
			name:               "seal_blocked_until_persisted_higher_grant_7",
			role:               tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
			recoveryRevoke:     false,
			recoveryFence:      7,
			postRecoveryFence:  7,
			wantPostRecoveryOK: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var failWAL atomic.Bool
			inst := &countingDeleteInstances{fakeInstances: newFake()}
			a := New(inst, nil, logger)
			if err := a.SetMigrationLeaseStore(ctx, &toggleFailMigrationWAL{fail: &failWAL}); err != nil {
				t.Fatal(err)
			}
			sender := &opCaptureSender{}
			sealer := &fakeOpSealer{}
			a.SetSender(sender)
			a.SetMigrationHandlers(nil, sealer)

			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
					SyncMigrationLease: &tunnelv1.SyncMigrationLease{
						RequestId:          "b1-init-5",
						InstanceId:         "ins_b1",
						MigrationId:        "mig_b1",
						MigrationLeaseId:   "nml_b1",
						MigrationLeaseRole: tc.role,
						MigrationFenceSeq:  5,
					},
				},
			})
			a.Wait()

			failWAL.Store(true)
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
					SyncMigrationLease: &tunnelv1.SyncMigrationLease{
						RequestId:         "b1-rev-6-fail",
						InstanceId:        "ins_b1",
						MigrationId:       "mig_b1",
						MigrationLeaseId:  "nml_b1",
						MigrationFenceSeq: 6,
						Revoke:            true,
					},
				},
			})
			a.Wait()

			a.mu.Lock()
			workers, queues := a.migWorkers, len(a.migQueues)
			a.mu.Unlock()
			if workers != 0 || queues != 0 {
				t.Fatalf("expected worker exited cleanly after failed revoke, got workers=%d queues=%d", workers, queues)
			}
			if got := a.pendingRevokeFence("ins_b1", "nml_b1"); got != 6 {
				t.Fatalf("expected pendingRevokeFence=6 after WAL-failed revoke, got %d", got)
			}

			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Delete{
					Delete: &tunnelv1.DeleteInstance{
						OperationId:        "op_b1_del_after_exit.1",
						InstanceId:         "ins_b1",
						FenceSeq:           5,
						MigrationId:        "mig_b1",
						MigrationLeaseId:   "nml_b1",
						MigrationLeaseRole: tc.role,
						MigrationFenceSeq:  5,
					},
				},
			})
			for idx, action := range []tunnelv1.SourceSealAction{
				tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
				tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST,
				tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE,
			} {
				a.HandleControl(ctx, &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
						VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
							OperationId:        fmt.Sprintf("op_b1_seal_%d.1", idx),
							InstanceId:         "ins_b1",
							MigrationId:        "mig_b1",
							MigrationLeaseId:   "nml_b1",
							MigrationLeaseRole: tc.role,
							MigrationFenceSeq:  5,
							Action:             action,
						},
					},
				})
			}
			a.Wait()

			if got := inst.deletes.Load(); got != 0 {
				t.Fatalf("post-dequeue Delete bypassed WAL-failed revoke: deletes=%d", got)
			}
			if sealer.acquireCalls != 0 || sealer.verifyCalls != 0 || sealer.releaseCalls != 0 {
				t.Fatalf("post-dequeue Seal bypassed WAL-failed revoke: acquire=%d verify=%d release=%d",
					sealer.acquireCalls, sealer.verifyCalls, sealer.releaseCalls)
			}
			if r := findOpResult(sender, "op_b1_del_after_exit.1"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED for post-dequeue Delete, got %+v", r)
			}
			for idx := range 3 {
				opID := fmt.Sprintf("op_b1_seal_%d.1", idx)
				if r := findOpResult(sender, opID); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
					t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED for %s, got %+v", opID, r)
				}
			}

			failWAL.Store(false)
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
					SyncMigrationLease: &tunnelv1.SyncMigrationLease{
						RequestId:          "b1-grant-6-blocked",
						InstanceId:         "ins_b1",
						MigrationId:        "mig_b1",
						MigrationLeaseId:   "nml_b1",
						MigrationLeaseRole: tc.role,
						MigrationFenceSeq:  6,
						Revoke:             false,
					},
				},
			})
			a.Wait()
			if sr := findSyncResult(sender, "b1-grant-6-blocked"); sr == nil || sr.GetOk() {
				t.Fatalf("non-revoke sync at fence <= pending revoke must fail closed, got %+v", sr)
			}
			if got := a.pendingRevokeFence("ins_b1", "nml_b1"); got != 6 {
				t.Fatalf("blocked non-revoke sync must preserve pendingRevokeFence=6, got %d", got)
			}

			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
					SyncMigrationLease: &tunnelv1.SyncMigrationLease{
						RequestId:          "b1-recover",
						InstanceId:         "ins_b1",
						MigrationId:        "mig_b1",
						MigrationLeaseId:   "nml_b1",
						MigrationLeaseRole: tc.role,
						MigrationFenceSeq:  tc.recoveryFence,
						Revoke:             tc.recoveryRevoke,
					},
				},
			})
			a.Wait()
			if sr := findSyncResult(sender, "b1-recover"); sr == nil || !sr.GetOk() {
				t.Fatalf("expected recovery sync to succeed, got %+v", sr)
			}
			if got := a.pendingRevokeFence("ins_b1", "nml_b1"); got != 0 {
				t.Fatalf("expected pendingRevokeFence cleared after recovery, got %d", got)
			}

			if tc.role == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP {
				a.HandleControl(ctx, &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_Delete{
						Delete: &tunnelv1.DeleteInstance{
							OperationId:        "op_b1_post.1",
							InstanceId:         "ins_b1",
							FenceSeq:           tc.postRecoveryFence,
							MigrationId:        "mig_b1",
							MigrationLeaseId:   "nml_b1",
							MigrationLeaseRole: tc.role,
							MigrationFenceSeq:  tc.postRecoveryFence,
						},
					},
				})
				a.Wait()
				r := findOpResult(sender, "op_b1_post.1")
				if tc.wantPostRecoveryOK {
					if r == nil || !r.GetOk() || inst.deletes.Load() != 1 {
						t.Fatalf("expected post-recovery Delete ok, res=%+v deletes=%d", r, inst.deletes.Load())
					}
				} else {
					if r == nil || r.GetOk() || r.GetErrorCode() != tc.postRecoveryCode || inst.deletes.Load() != 0 {
						t.Fatalf("expected post-recovery Delete rejected with %s, res=%+v deletes=%d", tc.postRecoveryCode, r, inst.deletes.Load())
					}
				}
			} else {
				a.HandleControl(ctx, &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
						VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
							OperationId:        "op_b1_post.1",
							InstanceId:         "ins_b1",
							MigrationId:        "mig_b1",
							MigrationLeaseId:   "nml_b1",
							MigrationLeaseRole: tc.role,
							MigrationFenceSeq:  tc.postRecoveryFence,
							Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
						},
					},
				})
				a.Wait()
				r := findOpResult(sender, "op_b1_post.1")
				if tc.wantPostRecoveryOK {
					if r == nil || !r.GetOk() || sealer.acquireCalls != 1 {
						t.Fatalf("expected post-recovery Seal ok, res=%+v acquireCalls=%d", r, sealer.acquireCalls)
					}
				} else {
					if r == nil || r.GetOk() || r.GetErrorCode() != tc.postRecoveryCode || sealer.acquireCalls != 0 {
						t.Fatalf("expected post-recovery Seal rejected with %s, res=%+v acquireCalls=%d", tc.postRecoveryCode, r, sealer.acquireCalls)
					}
				}
			}
		})
	}
}

func TestSaturatedAndFailedRevokeWatermarkBoundaryMatrix(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	findOpResult := func(sender *opCaptureSender, opID string) *tunnelv1.OperationResult {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for i := len(sender.msgs) - 1; i >= 0; i-- {
			if r := sender.msgs[i].GetResult(); r != nil && r.GetOperationId() == opID {
				return r
			}
		}
		return nil
	}

	setupSaturatedLeaseA := func(t *testing.T) (*Agent, *countingDeleteInstances, *opCaptureSender, *fakeOpSealer) {
		t.Helper()
		inst := &countingDeleteInstances{fakeInstances: newFake()}
		a := New(inst, nil, logger)
		a.migControlLimit = 1
		a.migPerInstanceLimit = 1
		a.migGlobalLimit = 2
		sender := &opCaptureSender{}
		sealer := &fakeOpSealer{}
		prober := &blockingProber{entered: make(chan struct{}), release: make(chan struct{})}
		a.SetSender(sender)
		a.SetMigrationHandlers(prober, sealer)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "b2-init-a5",
					InstanceId:         "ins_b2m",
					MigrationId:        "mig_a",
					MigrationLeaseId:   "nml_a",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.Wait()

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "b2-block",
					InstanceId: "ins_b2m",
				},
			},
		})
		<-prober.entered

		for i := range 2 {
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
					SyncMigrationLease: &tunnelv1.SyncMigrationLease{
						RequestId:          fmt.Sprintf("b2-fill-%d", i),
						InstanceId:         "ins_b2m",
						MigrationId:        "mig_fill",
						MigrationLeaseId:   fmt.Sprintf("nml_fill_%d", i),
						MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
						MigrationFenceSeq:  1,
					},
				},
			})
		}

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "b2-rev-a8-overflow",
					InstanceId:        "ins_b2m",
					MigrationId:       "mig_a",
					MigrationLeaseId:  "nml_a",
					MigrationFenceSeq: 8,
					Revoke:            true,
				},
			},
		})
		close(prober.release)
		a.Wait()

		if got := a.pendingRevokeFence("ins_b2m", "nml_a"); got != 8 {
			t.Fatalf("expected pendingRevokeFence(ins_b2m, nml_a) = 8, got %d", got)
		}
		return a, inst, sender, sealer
	}

	t.Run("non_covering_events_never_clear_watermark_until_persisted_cover", func(t *testing.T) {
		a, inst, sender, sealer := setupSaturatedLeaseA(t)

		nonCoveringSteps := []struct {
			name   string
			msg    *tunnelv1.SyncMigrationLease
			wantOK bool
		}{
			{
				name: "unrelated_lease_b_sync_fence_10",
				msg: &tunnelv1.SyncMigrationLease{
					RequestId:          "step-unrelated-b10",
					InstanceId:         "ins_b2m",
					MigrationId:        "mig_b",
					MigrationLeaseId:   "nml_b",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  10,
				},
				wantOK: true,
			},
			{
				name: "unrelated_lease_b_revoke_fence_11",
				msg: &tunnelv1.SyncMigrationLease{
					RequestId:         "step-unrelated-b11-rev",
					InstanceId:        "ins_b2m",
					MigrationId:       "mig_b",
					MigrationLeaseId:  "nml_b",
					MigrationFenceSeq: 11,
					Revoke:            true,
				},
				wantOK: true,
			},
			{
				name: "lease_a_stale_revoke_fence_4",
				msg: &tunnelv1.SyncMigrationLease{
					RequestId:         "step-stale-a4-rev",
					InstanceId:        "ins_b2m",
					MigrationId:       "mig_a",
					MigrationLeaseId:  "nml_a",
					MigrationFenceSeq: 4,
					Revoke:            true,
				},
				wantOK: false,
			},
			{
				name: "lease_a_lower_grant_fence_7",
				msg: &tunnelv1.SyncMigrationLease{
					RequestId:          "step-grant-a7",
					InstanceId:         "ins_b2m",
					MigrationId:        "mig_a",
					MigrationLeaseId:   "nml_a",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  7,
				},
				wantOK: false,
			},
			{
				name: "lease_a_equal_grant_fence_8",
				msg: &tunnelv1.SyncMigrationLease{
					RequestId:          "step-grant-a8",
					InstanceId:         "ins_b2m",
					MigrationId:        "mig_a",
					MigrationLeaseId:   "nml_a",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  8,
				},
				wantOK: false,
			},
			{
				name: "lease_a_lower_revoke_fence_7",
				msg: &tunnelv1.SyncMigrationLease{
					RequestId:         "step-rev-a7",
					InstanceId:        "ins_b2m",
					MigrationId:       "mig_a",
					MigrationLeaseId:  "nml_a",
					MigrationFenceSeq: 7,
					Revoke:            true,
				},
				wantOK: true,
			},
		}

		for i, step := range nonCoveringSteps {
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_SyncMigrationLease{SyncMigrationLease: step.msg},
			})
			a.Wait()

			var syncRes *tunnelv1.SyncMigrationLeaseResult
			sender.mu.Lock()
			for j := len(sender.msgs) - 1; j >= 0; j-- {
				if r := sender.msgs[j].GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == step.msg.GetRequestId() {
					syncRes = r
					break
				}
			}
			sender.mu.Unlock()
			if syncRes == nil || syncRes.GetOk() != step.wantOK {
				t.Fatalf("step %s: syncRes=%+v, wantOk=%v", step.name, syncRes, step.wantOK)
			}
			if got := a.pendingRevokeFence("ins_b2m", "nml_a"); got != 8 {
				t.Fatalf("step %s cleared or lowered pendingRevokeFence: got %d, want 8", step.name, got)
			}

			delOpID := fmt.Sprintf("op_b2_del_%d.1", i)
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Delete{
					Delete: &tunnelv1.DeleteInstance{
						OperationId:        delOpID,
						InstanceId:         "ins_b2m",
						FenceSeq:           5,
						MigrationId:        "mig_a",
						MigrationLeaseId:   "nml_a",
						MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
						MigrationFenceSeq:  5,
					},
				},
			})
			sealOpID := fmt.Sprintf("op_b2_seal_%d.1", i)
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
					VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
						OperationId:        sealOpID,
						InstanceId:         "ins_b2m",
						MigrationId:        "mig_a",
						MigrationLeaseId:   "nml_a",
						MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
						MigrationFenceSeq:  5,
						Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
					},
				},
			})
			a.Wait()
			if inst.deletes.Load() != 0 || sealer.acquireCalls != 0 {
				t.Fatalf("step %s allowed old fence 5 op: deletes=%d sealAcquire=%d", step.name, inst.deletes.Load(), sealer.acquireCalls)
			}
			if r := findOpResult(sender, delOpID); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("step %s: expected Delete blocked with MIGRATION_LEASE_SYNC_FAILED, got %+v", step.name, r)
			}
			if r := findOpResult(sender, sealOpID); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("step %s: expected Seal blocked with MIGRATION_LEASE_SYNC_FAILED, got %+v", step.name, r)
			}
		}

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "step-rev-a8-cover",
					InstanceId:        "ins_b2m",
					MigrationId:       "mig_a",
					MigrationLeaseId:  "nml_a",
					MigrationFenceSeq: 8,
					Revoke:            true,
				},
			},
		})
		a.Wait()
		if got := a.pendingRevokeFence("ins_b2m", "nml_a"); got != 0 {
			t.Fatalf("persisted revoke 8 did not clear watermark: got %d", got)
		}
		a.mu.Lock()
		remEntries := len(a.pendingRevokeFences)
		a.mu.Unlock()
		if remEntries != 0 {
			t.Fatalf("expected pendingRevokeFences cleaned up to 0, got %d", remEntries)
		}
	})

	t.Run("persisted_higher_grant_fence_9_clears_watermark", func(t *testing.T) {
		a, inst, sender, _ := setupSaturatedLeaseA(t)
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "b2-grant-a9",
					InstanceId:         "ins_b2m",
					MigrationId:        "mig_a",
					MigrationLeaseId:   "nml_a",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  9,
				},
			},
		})
		a.Wait()
		if got := a.pendingRevokeFence("ins_b2m", "nml_a"); got != 0 {
			t.Fatalf("persisted grant fence 9 did not clear watermark: got %d", got)
		}
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{
				Delete: &tunnelv1.DeleteInstance{
					OperationId:        "op_b2_del_a9.1",
					InstanceId:         "ins_b2m",
					FenceSeq:           9,
					MigrationId:        "mig_a",
					MigrationLeaseId:   "nml_a",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  9,
				},
			},
		})
		a.Wait()
		if r := findOpResult(sender, "op_b2_del_a9.1"); r == nil || !r.GetOk() || inst.deletes.Load() != 1 {
			t.Fatalf("expected fence 9 Delete to succeed after superseding sync, res=%+v deletes=%d", r, inst.deletes.Load())
		}
	})
}

func TestConfigMapMigrationLeaseWALDecodeAndLoadBoundaryMatrix(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name         string
		createCM     bool
		cmData       map[string]string
		wantErr      bool
		wantActive   bool
		wantRevFence uint64
		wantNewEpoch int64
	}{
		{
			name:         "missing_configmap_clean_initial",
			createCM:     false,
			wantErr:      false,
			wantNewEpoch: 1,
		},
		{
			name:         "existing_configmap_missing_key_clean_initial",
			createCM:     true,
			cmData:       map[string]string{},
			wantErr:      false,
			wantNewEpoch: 1,
		},
		{
			name:         "existing_configmap_empty_string_clean_initial",
			createCM:     true,
			cmData:       map[string]string{migrationlease.WALFileName: ""},
			wantErr:      false,
			wantNewEpoch: 1,
		},
		{
			name:     "legacy_v1_active_and_revoked_preserved",
			createCM: true,
			cmData: map[string]string{
				migrationlease.WALFileName: `{"version":1,"active_migration_leases":{"ins_1":{"nml_1":{"lease_id":"nml_1","migration_id":"mig_1","instance_id":"ins_1","role":2,"fence_seq":5}}},"revoked_fences":{"ins_2":{"nml_2":9}}}`,
			},
			wantErr:      false,
			wantActive:   true,
			wantRevFence: 9,
			wantNewEpoch: 1,
		},
		{
			name:     "current_fenced_v1_envelope_preserved_and_epoch_bumped",
			createCM: true,
			cmData: map[string]string{
				migrationlease.WALFileName: `{"version":1,"epoch":4,"fence_id":"prev-fence","active_migration_leases":{"ins_1":{"nml_1":{"lease_id":"nml_1","migration_id":"mig_1","instance_id":"ins_1","role":2,"fence_seq":5}}},"revoked_fences":{"ins_2":{"nml_2":9}}}`,
			},
			wantErr:      false,
			wantActive:   true,
			wantRevFence: 9,
			wantNewEpoch: 5,
		},
		{
			name:     "whitespace_only_spaces_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: "   "},
			wantErr:  true,
		},
		{
			name:     "whitespace_only_tabs_newlines_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: "\n\t  \r\n"},
			wantErr:  true,
		},
		{
			name:     "corrupt_json_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":1,"active_migration_leases":`},
			wantErr:  true,
		},
		{
			name:     "non_object_null_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `null`},
			wantErr:  true,
		},
		{
			name:     "non_object_array_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `[]`},
			wantErr:  true,
		},
		{
			name:     "unknown_version_2_with_unknown_field_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":2,"unknown":{}}`},
			wantErr:  true,
		},
		{
			name:     "unknown_version_2_known_fields_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":2,"active_migration_leases":{}}`},
			wantErr:  true,
		},
		{
			name:     "missing_version_zero_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{}`},
			wantErr:  true,
		},
		{
			name:     "unknown_top_level_field_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":1,"active_migration_leases":{},"unexpected":true}`},
			wantErr:  true,
		},
		{
			name:     "unknown_nested_record_field_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":1,"active_migration_leases":{"ins_1":{"nml_1":{"lease_id":"nml_1","unknown_nested":1}}}}`},
			wantErr:  true,
		},
		{
			name:     "trailing_json_garbage_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":1,"active_migration_leases":{}} garbage`},
			wantErr:  true,
		},
		{
			name:     "trailing_second_json_object_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":1}{"version":1}`},
			wantErr:  true,
		},
		{
			name:     "inconsistent_epoch_without_fence_id_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":1,"epoch":2,"active_migration_leases":{}}`},
			wantErr:  true,
		},
		{
			name:     "inconsistent_fence_id_without_epoch_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":1,"fence_id":"abc","active_migration_leases":{}}`},
			wantErr:  true,
		},
		{
			name:     "nil_lease_record_rejected_untouched",
			createCM: true,
			cmData:   map[string]string{migrationlease.WALFileName: `{"version":1,"active_migration_leases":{"ins_1":{"nml_1":null}}}`},
			wantErr:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var updates atomic.Int64
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			builder := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					updates.Add(1)
					return cl.Update(ctx, obj, opts...)
				},
			})
			if tc.createCM {
				builder = builder.WithObjects(&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Namespace: "opengent-system", Name: DefaultMigrationLeaseConfigMap},
					Data:       tc.cmData,
				})
			}
			cli := builder.Build()
			wal := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
			store := NewMigrationLeaseStore()

			err := store.LoadFromStore(ctx, wal)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected LoadFromStore error for %s, got nil", tc.name)
				}
				if updates.Load() != 0 {
					t.Fatalf("rejected WAL load mutated ConfigMap (updates=%d)", updates.Load())
				}
				var after corev1.ConfigMap
				if gerr := cli.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultMigrationLeaseConfigMap}, &after); gerr != nil {
					t.Fatal(gerr)
				}
				if after.Data[migrationlease.WALFileName] != tc.cmData[migrationlease.WALFileName] {
					t.Fatalf("rejected WAL load altered ConfigMap content: got %q, want %q",
						after.Data[migrationlease.WALFileName], tc.cmData[migrationlease.WALFileName])
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected LoadFromStore error: %v", err)
			}
			if tc.wantActive {
				rec, ok := store.Get("ins_1", "nml_1")
				if !ok || rec.FenceSeq != 5 {
					t.Fatalf("expected preserved active lease ins_1/nml_1 fence 5, ok=%v rec=%+v", ok, rec)
				}
			}
			if tc.wantRevFence > 0 {
				if rerr := store.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
					InstanceId:        "ins_2",
					MigrationId:       "mig_2",
					MigrationLeaseId:  "nml_2",
					MigrationFenceSeq: tc.wantRevFence,
				}); !errors.Is(rerr, migrationlease.ErrStaleFence) {
					t.Fatalf("expected preserved revoked fence %d to reject grant, got %v", tc.wantRevFence, rerr)
				}
			}
			var after corev1.ConfigMap
			if gerr := cli.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultMigrationLeaseConfigMap}, &after); gerr != nil {
				t.Fatal(gerr)
			}
			decoded, derr := decodeMigrationLeaseWALSnapshot([]byte(after.Data[migrationlease.WALFileName]))
			if derr != nil {
				t.Fatalf("fenced ConfigMap not decodable: %v", derr)
			}
			if decoded.Epoch != tc.wantNewEpoch || decoded.FenceID == "" || decoded.Version != 1 {
				t.Fatalf("unexpected fenced metadata: epoch=%d want=%d fenceID=%q version=%d",
					decoded.Epoch, tc.wantNewEpoch, decoded.FenceID, decoded.Version)
			}
		})
	}

	t.Run("verify_and_save_fail_closed_on_external_corruption_without_overwrite", func(t *testing.T) {
		for _, corrupt := range []string{"   ", `{"version":2,"unknown":{}}`, `{"version":1} trailing`} {
			cli := newUIDAssigningClient(t)
			wal := NewConfigMapMigrationLeaseWALStore(cli, cli, "opengent-system", DefaultMigrationLeaseConfigMap).WithLeaderContext(ctx)
			store := NewMigrationLeaseStore()
			if err := store.LoadFromStore(ctx, wal); err != nil {
				t.Fatal(err)
			}
			req := &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_c",
				MigrationId:       "mig_c",
				MigrationLeaseId:  "nml_c",
				MigrationFenceSeq: 1,
			}
			if err := store.SyncContext(ctx, req); err != nil {
				t.Fatal(err)
			}
			var cm corev1.ConfigMap
			if err := cli.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultMigrationLeaseConfigMap}, &cm); err != nil {
				t.Fatal(err)
			}
			cm.Data[migrationlease.WALFileName] = corrupt
			if err := cli.Update(ctx, &cm); err != nil {
				t.Fatal(err)
			}
			if err := store.SyncContext(ctx, req); err == nil {
				t.Fatalf("noop verify must reject corrupted payload %q", corrupt)
			}
			if err := store.SyncContext(ctx, &tunnelv1.SyncMigrationLease{
				InstanceId:        "ins_c",
				MigrationId:       "mig_c",
				MigrationLeaseId:  "nml_c",
				MigrationFenceSeq: 2,
			}); err == nil {
				t.Fatalf("save must reject corrupted payload %q", corrupt)
			}
			var after corev1.ConfigMap
			if err := cli.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultMigrationLeaseConfigMap}, &after); err != nil {
				t.Fatal(err)
			}
			if after.Data[migrationlease.WALFileName] != corrupt {
				t.Fatalf("corrupted ConfigMap was overwritten for %q", corrupt)
			}
		}
	})
}

type selectiveBlockingSender struct {
	mu           sync.Mutex
	msgs         []*tunnelv1.AgentMessage
	blockFirst   bool
	firstBlocked bool
	entered      chan struct{}
	release      chan struct{}
	blockAll     bool
	reconnects   atomic.Int64
	onReconnect  func()
}

func (s *selectiveBlockingSender) Send(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	s.mu.Lock()
	shouldBlock := s.blockAll
	if !s.firstBlocked && (s.blockAll || s.blockFirst) {
		s.firstBlocked = true
		shouldBlock = true
		if s.entered != nil {
			close(s.entered)
		}
	}
	s.mu.Unlock()
	if shouldBlock {
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	s.msgs = append(s.msgs, msg)
	s.mu.Unlock()
	return nil
}

func (s *selectiveBlockingSender) Reconnect() bool {
	s.reconnects.Add(1)
	if s.onReconnect != nil {
		s.onReconnect()
	}
	return true
}

func TestDispatchMigrationRejectSaturationObservableAndBounded(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("worker_blocked_direct_fallback_delivers_sync_probe_seal_errors", func(t *testing.T) {
		ctx := context.Background()
		sender := &selectiveBlockingSender{
			blockFirst: true,
			entered:    make(chan struct{}),
			release:    make(chan struct{}),
		}
		a := New(newFake(), nil, logger)
		a.migControlLimit = 1
		a.migRejectLimit = 2
		a.migRejectFallbackTimeout = 50 * time.Millisecond
		a.SetSender(sender)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "blk-first",
					InstanceId: "",
				},
			},
		})
		<-sender.entered

		for i := range 2 {
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("queued-%d", i),
						InstanceId: "",
					},
				},
			})
		}

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "overflow-sync",
					InstanceId:        "",
					MigrationLeaseId:  "nml_1",
					MigrationFenceSeq: 1,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "overflow-probe",
					InstanceId: "",
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:       "overflow-seal",
					InstanceId:        "",
					MigrationId:       "mig_1",
					MigrationLeaseId:  "nml_1",
					MigrationFenceSeq: 1,
					Action:            tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
				},
			},
		})

		var sawSync, sawProbe, sawSeal bool
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == "overflow-sync" && !r.GetOk() {
				sawSync = true
			}
			if r := m.GetProbeInstanceStorageSealResult(); r != nil && r.GetRequestId() == "overflow-probe" && !r.GetOk() {
				sawProbe = true
			}
			if r := m.GetResult(); r != nil && r.GetOperationId() == "overflow-seal" && !r.GetOk() {
				sawSeal = true
			}
		}
		sender.mu.Unlock()
		if !sawSync || !sawProbe || !sawSeal {
			t.Fatalf("direct fallback missed overflow errors while worker blocked: sync=%v probe=%v seal=%v", sawSync, sawProbe, sawSeal)
		}
		if drops := a.MigrationRejectDrops(); drops != 0 {
			t.Fatalf("expected 0 drops when direct fallback succeeded, got %d", drops)
		}

		close(sender.release)
		a.Wait()
	})

	t.Run("wedged_sender_triggers_bounded_drop_and_session_reconnect", func(t *testing.T) {
		sessCtx, cancelSess := context.WithCancel(context.Background())
		defer cancelSess()

		sender := &selectiveBlockingSender{
			blockAll: true,
			entered:  make(chan struct{}),
			release:  make(chan struct{}),
		}

		a := New(newFake(), nil, logger)
		a.migControlLimit = 1
		a.migRejectLimit = 2
		a.migRejectFallbackTimeout = 15 * time.Millisecond
		a.SetSender(sender)

		a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "wedge-worker",
					InstanceId: "",
				},
			},
		})
		<-sender.entered
		for i := range 2 {
			a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("wedge-q-%d", i),
						InstanceId: "",
					},
				},
			})
		}

		start := time.Now()
		a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "wedge-overflow-sync",
					InstanceId:        "",
					MigrationLeaseId:  "nml_1",
					MigrationFenceSeq: 1,
				},
			},
		})
		a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "wedge-overflow-probe",
					InstanceId: "",
				},
			},
		})
		a.HandleControl(sessCtx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:       "wedge-overflow-seal",
					InstanceId:        "",
					MigrationId:       "mig_1",
					MigrationLeaseId:  "nml_1",
					MigrationFenceSeq: 1,
					Action:            tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
				},
			},
		})
		elapsed := time.Since(start)
		if elapsed > 200*time.Millisecond {
			t.Fatalf("overflow rejects on wedged sender blocked too long: %v", elapsed)
		}
		if drops := a.MigrationRejectDrops(); drops != 3 {
			t.Fatalf("expected 3 observable MigrationRejectDrops (sync/probe/seal), got %d", drops)
		}
		if rc := sender.reconnects.Load(); rc != 3 {
			t.Fatalf("expected wedged sender Reconnect() called 3 times, got %d", rc)
		}
		cancelSess()
		a.Wait()
		a.mu.Lock()
		workers, qLen, wedged := a.migRejectWorkers, len(a.migRejectQueue), a.migRejectSenderWedged
		a.mu.Unlock()
		if workers != 0 || qLen != 0 || wedged {
			t.Fatalf("expected reject worker state clean after session teardown, workers=%d qLen=%d wedged=%v", workers, qLen, wedged)
		}
	})
}

type toggleFailStatefulMigrationWAL struct {
	mu       sync.Mutex
	failLoad atomic.Bool
	failSave atomic.Bool
	snap     MigrationLeaseWALSnapshot
}

func (w *toggleFailStatefulMigrationWAL) Load(context.Context) (MigrationLeaseWALSnapshot, error) {
	if w.failLoad.Load() {
		return MigrationLeaseWALSnapshot{}, errors.New("simulated wal load failure")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := MigrationLeaseWALSnapshot{
		Version:               1,
		ActiveMigrationLeases: map[string]map[string]*MigrationLeaseRecord{},
		RevokedFences:         map[string]map[string]uint64{},
	}
	for instID, byLease := range w.snap.ActiveMigrationLeases {
		inner := make(map[string]*MigrationLeaseRecord, len(byLease))
		for lid, rec := range byLease {
			cp := *rec
			inner[lid] = &cp
		}
		out.ActiveMigrationLeases[instID] = inner
	}
	for instID, byRev := range w.snap.RevokedFences {
		inner := make(map[string]uint64, len(byRev))
		for lid, f := range byRev {
			inner[lid] = f
		}
		out.RevokedFences[instID] = inner
	}
	return out, nil
}

func (w *toggleFailStatefulMigrationWAL) Save(_ context.Context, snap MigrationLeaseWALSnapshot) error {
	if w.failSave.Load() {
		return errors.New("simulated wal save failure")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.snap = snap
	return nil
}

func TestPendingRevokeOverflowRecoveryBoundaryMatrix(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	findOpResult := func(sender *opCaptureSender, opID string) *tunnelv1.OperationResult {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for i := len(sender.msgs) - 1; i >= 0; i-- {
			if r := sender.msgs[i].GetResult(); r != nil && r.GetOperationId() == opID {
				return r
			}
		}
		return nil
	}

	syncMsg := func(reqID, instID, leaseID string, fence uint64, revoke bool) *tunnelv1.ControlMessage {
		return &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          reqID,
					InstanceId:         instID,
					MigrationId:        "mig_" + leaseID,
					MigrationLeaseId:   leaseID,
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  fence,
					Revoke:             revoke,
				},
			},
		}
	}

	delMsg := func(opID, instID, leaseID string, fence uint64) *tunnelv1.ControlMessage {
		return &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{
				Delete: &tunnelv1.DeleteInstance{
					OperationId:        opID,
					InstanceId:         instID,
					FenceSeq:           fence,
					MigrationId:        "mig_" + leaseID,
					MigrationLeaseId:   leaseID,
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  fence,
				},
			},
		}
	}

	sealMsg := func(opID, instID, leaseID string, fence uint64) *tunnelv1.ControlMessage {
		return &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:        opID,
					InstanceId:         instID,
					MigrationId:        "mig_" + leaseID,
					MigrationLeaseId:   leaseID,
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  fence,
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
				},
			},
		}
	}

	for _, tc := range []struct {
		name           string
		globalOverflow bool
		multiSpill     bool
		recoverByGrant bool
	}{
		{name: "per_instance_single_spill_recovers_on_persisted_revoke", globalOverflow: false, multiSpill: false, recoverByGrant: false},
		{name: "per_instance_single_spill_recovers_on_superseding_grant", globalOverflow: false, multiSpill: false, recoverByGrant: true},
		{name: "per_instance_multi_spill_recovers_only_after_wal_verified_reload", globalOverflow: false, multiSpill: true},
		{name: "global_single_spill_recovers_on_persisted_revoke", globalOverflow: true, multiSpill: false, recoverByGrant: false},
		{name: "global_single_spill_recovers_on_superseding_grant", globalOverflow: true, multiSpill: false, recoverByGrant: true},
		{name: "global_multi_spill_recovers_only_after_wal_verified_reload", globalOverflow: true, multiSpill: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wal := &toggleFailStatefulMigrationWAL{}
			inst := &countingDeleteInstances{fakeInstances: newFake()}
			a := New(inst, nil, logger)
			a.pendingRevokeLimit = 1
			if err := a.SetMigrationLeaseStore(ctx, wal); err != nil {
				t.Fatal(err)
			}
			sender := &opCaptureSender{}
			sealer := &fakeOpSealer{}
			a.SetSender(sender)
			a.SetMigrationHandlers(nil, sealer)

			seedLeases := [][2]string{
				{"ins_exact", "nml_exact"},
				{"ins_ov1", "nml_ov1a"},
				{"ins_ov1", "nml_ov1b"},
				{"ins_glob1", "nml_glob1"},
				{"ins_glob2", "nml_glob2"},
			}
			for _, pair := range seedLeases {
				a.HandleControl(ctx, syncMsg("init_"+pair[1], pair[0], pair[1], 5, false))
			}
			a.Wait()

			wal.failSave.Store(true)
			a.HandleControl(ctx, syncMsg("fail_exact", "ins_exact", "nml_exact", 6, true))
			a.Wait()
			a.HandleControl(ctx, syncMsg("fail_ov1a", "ins_ov1", "nml_ov1a", 8, true))
			a.Wait()

			targetInst, targetLease, targetFence := "ins_ov1", "nml_ov1a", uint64(8)
			secondInst, secondLease, secondFence := "ins_ov1", "nml_ov1b", uint64(10)
			if tc.globalOverflow {
				a.HandleControl(ctx, syncMsg("fail_glob1", "ins_glob1", "nml_glob1", 10, true))
				a.Wait()
				targetInst, targetLease, targetFence = "ins_glob1", "nml_glob1", uint64(10)
				secondInst, secondLease, secondFence = "ins_glob2", "nml_glob2", uint64(12)
			}
			if tc.multiSpill {
				a.HandleControl(ctx, syncMsg("fail_second", secondInst, secondLease, secondFence, true))
				a.Wait()
			}

			wantWatermark := targetFence
			if tc.multiSpill {
				wantWatermark = secondFence
			}
			if got := a.pendingRevokeFence(targetInst, targetLease); got != wantWatermark {
				t.Fatalf("unexpected overflow watermark for (%s,%s): got %d, want %d", targetInst, targetLease, got, wantWatermark)
			}

			wal.failSave.Store(false)

			a.HandleControl(ctx, syncMsg("stale_rev", targetInst, targetLease, 4, true))
			a.HandleControl(ctx, syncMsg("lower_rev", targetInst, targetLease, targetFence-1, true))
			a.HandleControl(ctx, syncMsg("blocked_grant_eq", targetInst, targetLease, wantWatermark, false))
			a.HandleControl(ctx, syncMsg("unrelated_rev", "ins_unrelated", "nml_unrelated", wantWatermark+5, true))
			a.HandleControl(ctx, delMsg("del_blocked.1", targetInst, targetLease, 5))
			a.HandleControl(ctx, sealMsg("seal_blocked.1", targetInst, targetLease, 5))
			a.Wait()

			if inst.deletes.Load() != 0 || sealer.acquireCalls != 0 {
				t.Fatalf("overflow allowed blocked op: deletes=%d sealAcquire=%d", inst.deletes.Load(), sealer.acquireCalls)
			}
			if r := findOpResult(sender, "del_blocked.1"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED for overflow Delete, got %+v", r)
			}
			if r := findOpResult(sender, "seal_blocked.1"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED for overflow Seal, got %+v", r)
			}
			if got := a.pendingRevokeFence(targetInst, targetLease); got != wantWatermark {
				t.Fatalf("stale/lower/unrelated events cleared overflow watermark: got %d, want %d", got, wantWatermark)
			}

			if !tc.multiSpill {
				if tc.recoverByGrant {
					a.HandleControl(ctx, syncMsg("recover_grant", targetInst, targetLease, targetFence+1, false))
				} else {
					a.HandleControl(ctx, syncMsg("recover_rev", targetInst, targetLease, targetFence, true))
				}
				a.Wait()
				if got := a.pendingRevokeFence(targetInst, targetLease); got != 0 {
					t.Fatalf("single-spill overflow did not recover after covering persistence: got %d", got)
				}
				if tc.recoverByGrant {
					a.HandleControl(ctx, delMsg("del_after_grant.1", targetInst, targetLease, targetFence+1))
					a.Wait()
					if r := findOpResult(sender, "del_after_grant.1"); r == nil || !r.GetOk() || inst.deletes.Load() != 1 {
						t.Fatalf("expected superseding fence Delete ok after recovery, res=%+v deletes=%d", r, inst.deletes.Load())
					}
				} else {
					a.HandleControl(ctx, syncMsg("fresh_new_lease", targetInst, "nml_fresh_after_recover", 1, false))
					a.HandleControl(ctx, delMsg("del_fresh.1", targetInst, "nml_fresh_after_recover", 1))
					a.Wait()
					if r := findOpResult(sender, "del_fresh.1"); r == nil || !r.GetOk() || inst.deletes.Load() != 1 {
						t.Fatalf("expected fresh fence-1 lease Delete ok after recovery, res=%+v deletes=%d", r, inst.deletes.Load())
					}
				}
				return
			}

			a.HandleControl(ctx, syncMsg("cover_first_only", targetInst, targetLease, wantWatermark, true))
			a.Wait()
			if got := a.pendingRevokeFence(secondInst, secondLease); got != wantWatermark {
				t.Fatalf("single lease revoke must not clear multi-spill overflow: got %d, want %d", got, wantWatermark)
			}

			wal.failLoad.Store(true)
			if err := a.SetMigrationLeaseStore(ctx, wal); err == nil {
				t.Fatal("expected failed WAL load error")
			}
			wal.failLoad.Store(false)
			if got := a.pendingRevokeFence(secondInst, secondLease); got != wantWatermark {
				t.Fatalf("failed WAL reload cleared multi-spill overflow: got %d", got)
			}

			if err := a.SetMigrationLeaseStore(ctx, wal); err != nil {
				t.Fatalf("authoritative reload with active lease still present failed: %v", err)
			}
			if got := a.pendingRevokeFence(secondInst, secondLease); got != wantWatermark {
				t.Fatalf("WAL reload cleared multi-spill overflow while %s/%s remained active at fence 5: got %d", secondInst, secondLease, got)
			}
			a.HandleControl(ctx, delMsg("del_second_still_blocked.1", secondInst, secondLease, 5))
			a.Wait()
			if inst.deletes.Load() != 0 {
				t.Fatalf("second spilled lease bypassed multi-spill overflow before being revoked: deletes=%d", inst.deletes.Load())
			}

			a.HandleControl(ctx, syncMsg("cover_exact", "ins_exact", "nml_exact", 6, true))
			if tc.globalOverflow {
				a.HandleControl(ctx, syncMsg("cover_ov1a", "ins_ov1", "nml_ov1a", 8, true))
				a.HandleControl(ctx, syncMsg("cover_ov1b", "ins_ov1", "nml_ov1b", 10, true))
			}
			a.HandleControl(ctx, syncMsg("cover_second", secondInst, secondLease, secondFence, true))
			a.Wait()

			if err := a.SetMigrationLeaseStore(ctx, wal); err != nil {
				t.Fatalf("authoritative WAL reload after full revoke persistence failed: %v", err)
			}
			if got := a.pendingRevokeFence(secondInst, secondLease); got != 0 {
				t.Fatalf("multi-spill overflow did not clear after authoritative WAL reload with zero active <= %d: got %d", wantWatermark, got)
			}
			a.HandleControl(ctx, syncMsg("fresh_post_multi", secondInst, "nml_fresh_multi", 1, false))
			a.HandleControl(ctx, delMsg("del_fresh_multi.1", secondInst, "nml_fresh_multi", 1))
			a.Wait()
			if r := findOpResult(sender, "del_fresh_multi.1"); r == nil || !r.GetOk() || inst.deletes.Load() != 1 {
				t.Fatalf("expected fresh fence-1 lease Delete ok after multi-spill recovery, res=%+v deletes=%d", r, inst.deletes.Load())
			}
		})
	}
}
