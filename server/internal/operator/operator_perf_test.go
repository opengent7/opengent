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
		if gets.Load() != 0 || updates.Load() != 0 {
			t.Fatalf("expected 0 gets and 0 updates on noop resync, got gets=%d updates=%d", gets.Load(), updates.Load())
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
		if gets.Load() != 0 || updates.Load() != 1 {
			t.Fatalf("expected optimistic Update (0 gets, 1 update), got gets=%d updates=%d", gets.Load(), updates.Load())
		}

		if err := cli.Delete(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "opengent-system", Name: DefaultMigrationLeaseConfigMap},
		}); err != nil {
			t.Fatal(err)
		}
		revokeReq := &tunnelv1.SyncMigrationLease{
			InstanceId:        "ins_m1",
			MigrationId:       "mig_m1",
			MigrationLeaseId:  "nml_m1",
			MigrationFenceSeq: 6,
			Revoke:            true,
		}
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatalf("revoke after external CM delete failed: %v", err)
		}
		gets.Store(0)
		updates.Store(0)
		if err := s.SyncContext(ctx, revokeReq); err != nil {
			t.Fatalf("noop duplicate revoke failed: %v", err)
		}
		if gets.Load() != 0 || updates.Load() != 0 {
			t.Fatalf("expected 0 gets and 0 updates on noop revoke, got gets=%d updates=%d", gets.Load(), updates.Load())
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
				Message:               "err \"quote\" \\slash <tag>&\x01\r\n\t\u2028\u2029中文🚀",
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
	bfSt := StoredOperatorResult{OperationID: "op_bf.1", Ok: false, Message: "a\b\fb"}
	bfRaw, err := json.Marshal(map[string]StoredOperatorResult{"ins_bf": bfSt})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := storedOperatorResultEntryJSONBytes("ins_bf", bfSt), len(bfRaw)-2+1; got < want {
		t.Fatalf("storedOperatorResultEntryJSONBytes underestimated \\b/\\f: got %d < want %d", got, want)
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
