package nodeagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/migrationlease"
	"github.com/opengent7/opengent/server/internal/provider"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type benchRealStatProber struct {
	rootDir string
	calls   atomic.Int64
}

func (p *benchRealStatProber) InspectInstanceResourcesReadOnly(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.calls.Add(1)
	metaPath := filepath.Join(p.rootDir, req.GetInstanceId()+".meta")
	raw, err := os.ReadFile(metaPath) //nolint:gosec // benchmark temp dir fixture
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return &tunnelv1.ProbeInstanceStorageSealResponse{
		RequestId:       req.GetRequestId(),
		Ok:              true,
		StorageSealMode: "local_digest_readonly:" + hex.EncodeToString(sum[:4]),
	}, nil
}

type benchRealHashSealer struct {
	volPath string
	calls   atomic.Int64
}

func (s *benchRealHashSealer) hashVolume(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := os.Open(s.volPath) //nolint:gosec // benchmark temp dir fixture
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	buf := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func (s *benchRealHashSealer) AcquireSeal(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	s.calls.Add(1)
	digest, err := s.hashVolume(ctx)
	if err != nil {
		return SourceVolumeSealReport{}, err
	}
	return SourceVolumeSealReport{
		VolumeTreeDigest: digest,
		ReadOnlySealed:   true,
		AllVolumesUnmod:  true,
		SealedBootEpoch:  "boot-1",
	}, nil
}

func (s *benchRealHashSealer) VerifyDigest(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	s.calls.Add(1)
	digest, err := s.hashVolume(ctx)
	if err != nil {
		return SourceVolumeSealReport{}, err
	}
	return SourceVolumeSealReport{
		VolumeTreeDigest: digest,
		ReadOnlySealed:   true,
		AllVolumesUnmod:  true,
		SealedBootEpoch:  "boot-1",
	}, nil
}

func (s *benchRealHashSealer) ReleaseSeal(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) error {
	s.calls.Add(1)
	return ctx.Err()
}

type benchCountingSender struct {
	calls atomic.Int64
}

func (s *benchCountingSender) Send(_ context.Context, _ *tunnelv1.AgentMessage) error {
	s.calls.Add(1)
	return nil
}

func writeBenchFile(b *testing.B, path string, size int) {
	b.Helper()
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + 17) & 0xff)
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		b.Fatal(err)
	}
}

func BenchmarkHandleControlMigrationDispatch(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	b.Run("Normal_32Instances_RealProbeFileDigest", func(b *testing.B) {
		ctx := context.Background()
		dir := b.TempDir()
		msgs := make([]*tunnelv1.ControlMessage, 32)
		for i := range msgs {
			instID := fmt.Sprintf("ins_%04d", i)
			writeBenchFile(b, filepath.Join(dir, instID+".meta"), 64*1024)
			msgs[i] = &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("req-%d", i),
						InstanceId: instID,
					},
				},
			}
		}

		a := New(newFake(), "", logger)
		a.SetSender(&benchCountingSender{})
		a.SetMigrationHandlers(&benchRealStatProber{rootDir: dir}, nil)

		b.ResetTimer()
		for range b.N {
			for _, m := range msgs {
				a.HandleControl(ctx, m)
			}
			a.Wait()
		}
	})

	b.Run("Bad_HeadOfLine_1Heavy16MBSealHash_31FastProbes", func(b *testing.B) {
		ctx := context.Background()
		dir := b.TempDir()
		volPath := filepath.Join(dir, "ins_slow.volume")
		writeBenchFile(b, volPath, 16*1024*1024)

		fastMsgs := make([]*tunnelv1.ControlMessage, 31)
		for i := range fastMsgs {
			instID := fmt.Sprintf("ins_fast_%02d", i)
			writeBenchFile(b, filepath.Join(dir, instID+".meta"), 4*1024)
			fastMsgs[i] = &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("fast-%d", i),
						InstanceId: instID,
					},
				},
			}
		}

		a := New(newFake(), "", logger)
		a.SetSender(&benchCountingSender{})
		a.SetMigrationHandlers(&benchRealStatProber{rootDir: dir}, &benchRealHashSealer{volPath: volPath})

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

func BenchmarkOpTrackerTouchOrder(b *testing.B) {
	seedTracker := func(b *testing.B, n int) (*opTracker, []string) {
		b.Helper()
		tr := newOpTracker()
		ids := make([]string, n)
		for i := range n {
			id := fmt.Sprintf("ins_%04d", i)
			ids[i] = id
			if err := tr.begin(id, "ensure", "op_seed.1", 1); err != nil {
				b.Fatal(err)
			}
		}
		return tr, ids
	}

	b.Run("Normal_TouchOrder_N64", func(b *testing.B) {
		tr, instIDs := seedTracker(b, 64)
		tr.mu.Lock()
		defer tr.mu.Unlock()
		b.ResetTimer()
		for i := range b.N {
			tr.touchOrderLocked(instIDs[(i*37)%len(instIDs)])
		}
	})

	b.Run("Bad_TouchOrder_N2000", func(b *testing.B) {
		tr, instIDs := seedTracker(b, 2000)
		tr.mu.Lock()
		defer tr.mu.Unlock()
		b.ResetTimer()
		for i := range b.N {
			tr.touchOrderLocked(instIDs[(i*997)%len(instIDs)])
		}
	})

	b.Run("Bad_EnsureRecordChurn_N2000_InMemory", func(b *testing.B) {
		tr, instIDs := seedTracker(b, 2000)
		res := &tunnelv1.OperationResult{OperationId: "op_churn.1", Ok: true}
		b.ResetTimer()
		for i := range b.N {
			id := instIDs[(i*997)%len(instIDs)]
			if err := tr.record(id, "ensure", "op_churn.1", uint64(i+2), res); err != nil { //nolint:gosec // loop index non-negative
				b.Fatal(err)
			}
		}
	})
}

type blockingNodeProber struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *blockingNodeProber) InspectInstanceResourcesReadOnly(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	p.once.Do(func() {
		if p.entered != nil {
			close(p.entered)
		}
	})
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &tunnelv1.ProbeInstanceStorageSealResponse{
		RequestId:       req.GetRequestId(),
		Ok:              true,
		StorageSealMode: "local_digest_readonly",
	}, nil
}

type concurrencyTrackingNodeProber struct {
	inFlight    atomic.Int64
	maxInFlight atomic.Int64
	gate        chan struct{}
	onCall      func(*tunnelv1.ProbeInstanceStorageSealRequest)
}

func (p *concurrencyTrackingNodeProber) InspectInstanceResourcesReadOnly(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	cur := p.inFlight.Add(1)
	defer p.inFlight.Add(-1)
	for {
		prev := p.maxInFlight.Load()
		if cur <= prev || p.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	if p.onCall != nil {
		p.onCall(req)
	}
	if p.gate != nil {
		select {
		case <-p.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &tunnelv1.ProbeInstanceStorageSealResponse{
		RequestId:       req.GetRequestId(),
		Ok:              true,
		StorageSealMode: "local_digest_readonly",
	}, nil
}

type blockingNodeSealer struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockingNodeSealer) wait(ctx context.Context) error {
	s.once.Do(func() {
		if s.entered != nil {
			close(s.entered)
		}
	})
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *blockingNodeSealer) AcquireSeal(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	if err := s.wait(ctx); err != nil {
		return SourceVolumeSealReport{}, err
	}
	return SourceVolumeSealReport{VolumeTreeDigest: "sha256:sealed", ReadOnlySealed: true, AllVolumesUnmod: true}, nil
}

func (s *blockingNodeSealer) VerifyDigest(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	if err := s.wait(ctx); err != nil {
		return SourceVolumeSealReport{}, err
	}
	return SourceVolumeSealReport{VolumeTreeDigest: "sha256:sealed", ReadOnlySealed: true, AllVolumesUnmod: true}, nil
}

func (s *blockingNodeSealer) ReleaseSeal(ctx context.Context, _ *tunnelv1.VerifySourceVolumeSeal) error {
	return s.wait(ctx)
}

type countingDeleteNodeProvider struct {
	*fakeProvider
	deletes atomic.Int64
}

func (p *countingDeleteNodeProvider) Delete(ctx context.Context, id string, keepVolume bool) error {
	p.deletes.Add(1)
	return p.fakeProvider.Delete(ctx, id, keepVolume)
}

type toggleFailNodeMigrationWAL struct {
	fail  *atomic.Bool
	saves atomic.Int64
	gate  chan struct{}
}

func (*toggleFailNodeMigrationWAL) BorrowedSnapshotWAL() {}

func (w *toggleFailNodeMigrationWAL) Load(context.Context) (MigrationLeaseWALSnapshot, error) {
	return MigrationLeaseWALSnapshot{}, nil
}

func (w *toggleFailNodeMigrationWAL) Save(ctx context.Context, _ MigrationLeaseWALSnapshot) error {
	w.saves.Add(1)
	if w.gate != nil {
		select {
		case <-w.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if w.fail != nil && w.fail.Load() {
		return errors.New("simulated node WAL persist failure")
	}
	return nil
}

func TestMigrationControlBoundedConcurrencyOrderingAndCancellation(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("bounded_concurrency_and_no_hol_blocking", func(t *testing.T) {
		ctx := context.Background()
		a := New(newFake(), "", logger)
		a.migControlLimit = 4
		sender := &captureSender{}
		a.SetSender(sender)
		probeGate := make(chan struct{})
		prober := &concurrencyTrackingNodeProber{gate: probeGate}
		sealer := &blockingNodeSealer{entered: make(chan struct{}), release: make(chan struct{})}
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
		enteredCh := make(chan struct{}, nFast)
		prober.onCall = func(*tunnelv1.ProbeInstanceStorageSealRequest) {
			enteredCh <- struct{}{}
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
		for range 3 {
			select {
			case <-enteredCh:
			case <-deadline:
				t.Fatal("fast probes were head-of-line blocked by slow seal on another instance")
			}
		}
		if got := prober.inFlight.Load(); got != 3 {
			t.Fatalf("expected exactly 3 concurrent probes alongside 1 blocked seal (limit=4), got %d", got)
		}
		close(probeGate)
		for range nFast - 3 {
			select {
			case <-enteredCh:
			case <-deadline:
				t.Fatal("remaining fast probes did not complete while slow seal remained blocked")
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
		remQueued := a.migQueuedTotal
		a.mu.Unlock()
		if remQueues != 0 || remWorkers != 0 || remQueued != 0 {
			t.Fatalf("expected clean drain after Wait(), got queues=%d workers=%d queued=%d", remQueues, remWorkers, remQueued)
		}
	})

	t.Run("strict_per_instance_fifo_and_delete_barrier", func(t *testing.T) {
		ctx := context.Background()
		prov := newFake()
		a := New(prov, "", logger)
		walGate := make(chan struct{})
		wal := &toggleFailNodeMigrationWAL{gate: walGate}
		if err := a.ensureMigrationLeases().LoadFromStore(ctx, wal); err != nil {
			t.Fatal(err)
		}
		sender := &captureSender{}
		a.SetSender(sender)

		var (
			orderMu sync.Mutex
			order   []string
		)
		a.SetMigrationHandlers(&concurrencyTrackingNodeProber{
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
		close(walGate)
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

	t.Run("session_cancel_clean_shutdown_no_goroutine_leak", func(t *testing.T) {
		beforeG := goruntime.NumGoroutine()
		a := New(newFake(), "", logger)
		a.migControlLimit = 2
		a.SetSender(&captureSender{})
		var executed atomic.Int64
		gate := make(chan struct{})
		prober := &concurrencyTrackingNodeProber{
			gate: gate,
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
		cancelSess()
		waitDone := make(chan struct{})
		go func() {
			a.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
			t.Fatal("a.Wait() hung after session cancellation")
		}
		if got := executed.Load(); got >= 20 {
			t.Fatalf("expected queued probes to short-circuit after cancel, executed=%d", got)
		}
		a.mu.Lock()
		workers, queues, queued := a.migWorkers, len(a.migQueues), a.migQueuedTotal
		a.mu.Unlock()
		if workers != 0 || queues != 0 || queued != 0 {
			t.Fatalf("expected 0 workers/queues/queued after cancel+Wait, got workers=%d queues=%d queued=%d", workers, queues, queued)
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

func TestMigrationDeleteCannotBypassQueuedRevokeOnSessionCancelOrWALFailure(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("session_cancel_commits_queued_revoke_and_blocks_concurrent_deletes", func(t *testing.T) {
		sessCtx, cancelSess := context.WithCancel(context.Background())

		prov := &countingDeleteNodeProvider{fakeProvider: newFake()}
		a := New(prov, "", logger)
		sender := &captureSender{}
		a.SetSender(sender)
		prober := &blockingNodeProber{entered: make(chan struct{}), release: make(chan struct{})}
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

		for _, opID := range []string{"op_b2_del_a.1", "op_b2_del_b.1"} {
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

		if got := prov.deletes.Load(); got != 0 {
			t.Fatalf("Delete bypassed queued revoke after sessionCtx cancel: deletes=%d", got)
		}
		if _, active := a.ensureMigrationLeases().Get("ins_b2", "nml_b2"); active {
			t.Fatal("queued revoke did not commit under WithoutCancel(sessionCtx) after sessionCtx cancel")
		}
		rejected := 0
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == "revoke-b2-6" {
				sender.mu.Unlock()
				t.Fatalf("revoke reply should respect canceled sessionCtx, got %+v", r)
			}
			if r := m.GetResult(); r != nil && strings.HasPrefix(r.GetOperationId(), "op_b2_del_") {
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
		prov := &countingDeleteNodeProvider{fakeProvider: newFake()}
		a := New(prov, "", logger)
		if err := a.ensureMigrationLeases().LoadFromStore(ctx, &toggleFailNodeMigrationWAL{fail: &failWAL}); err != nil {
			t.Fatal(err)
		}
		sender := &captureSender{}
		a.SetSender(sender)
		sealer := &fakeSealer{acquireDigest: "sha256:aaa", verifyDigest: "sha256:aaa"}
		prober := &blockingNodeProber{entered: make(chan struct{}), release: make(chan struct{})}
		a.SetMigrationHandlers(prober, sealer)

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

		if got := prov.deletes.Load(); got != 0 {
			t.Fatalf("Delete bypassed WAL-failed queued revoke: deletes=%d", got)
		}
		if got := a.pendingRevokeFence("ins_b2w", "nml_b2w"); got != 6 {
			t.Fatalf("expected pendingRevokeFence=6 retained after worker exit, got %d", got)
		}

		failWAL.Store(false)
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{
				Delete: &tunnelv1.DeleteInstance{
					OperationId:        "op_b2w_del_post_exit.1",
					InstanceId:         "ins_b2w",
					FenceSeq:           5,
					MigrationId:        "mig_b2w",
					MigrationLeaseId:   "nml_b2w",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:        "op_b2w_seal_post_exit.1",
					InstanceId:         "ins_b2w",
					MigrationId:        "mig_b2w",
					MigrationLeaseId:   "nml_b2w",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  5,
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "sync-b2w-nonrev-eq6",
					InstanceId:         "ins_b2w",
					MigrationId:        "mig_b2w",
					MigrationLeaseId:   "nml_b2w",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  6,
				},
			},
		})
		a.Wait()

		if got := prov.deletes.Load(); got != 0 || sealer.verifyCalls != 0 {
			t.Fatalf("post-exit ops bypassed WAL-failed revoke watermark: deletes=%d sealVerify=%d", got, sealer.verifyCalls)
		}
		var delRes1, delRes2, sealRes *tunnelv1.OperationResult
		var syncNonRev *tunnelv1.SyncMigrationLeaseResult
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetResult(); r != nil {
				switch r.GetOperationId() {
				case "op_b2w_del.1":
					delRes1 = r
				case "op_b2w_del_post_exit.1":
					delRes2 = r
				case "op_b2w_seal_post_exit.1":
					sealRes = r
				}
			}
			if r := m.GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == "sync-b2w-nonrev-eq6" {
				syncNonRev = r
			}
		}
		sender.mu.Unlock()
		if delRes1 == nil || delRes1.GetOk() || delRes1.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
			t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED fail-closed delete, got %+v", delRes1)
		}
		if delRes2 == nil || delRes2.GetOk() || delRes2.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
			t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED post-exit delete, got %+v", delRes2)
		}
		if sealRes == nil || sealRes.GetOk() || sealRes.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
			t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED post-exit seal, got %+v", sealRes)
		}
		if syncNonRev == nil || syncNonRev.GetOk() || syncNonRev.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
			t.Fatalf("expected non-revoke sync at fence<=6 blocked by pending revoke, got %+v", syncNonRev)
		}
	})
}

func TestMigrationControlEmptyInstanceIDNeverWedges(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := New(newFake(), "", logger)
	sender := &captureSender{}
	a.SetSender(sender)
	a.SetMigrationHandlers(&fakeNodeProber{}, nil)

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
		probeInst := ""
		if i == 1 {
			probeInst = "   "
		}
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  fmt.Sprintf("empty-probe-%d", i),
					InstanceId: probeInst,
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
			if !r.GetOk() && r.GetErrorCode() == "MIGRATION_LEASE_SYNC_FAILED" && strings.Contains(r.GetMessage(), "instance_id") {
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
		a.enqueueMigrationControl(ctx, "", "", 0, migrationTaskNonCritical, func(context.Context) (*tunnelv1.AgentMessage, error) {
			ran.Add(1)
			return nil, nil
		}, nil)
	}
	a.Wait()
	if ran.Load() != 3 {
		t.Fatalf("direct empty-key tasks wedged: ran=%d, want 3", ran.Load())
	}
	a.mu.Lock()
	qCount := len(a.migQueues)
	rejWorkers := a.migRejectWorkers
	a.mu.Unlock()
	if qCount != 0 || rejWorkers != 0 {
		t.Fatalf("expected clean state after empty-key tasks, got queues=%d rejectWorkers=%d", qCount, rejWorkers)
	}
}

func TestMigrationControlQueueBackpressureAndSaturatedRevokesRecovery(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("per_instance_headroom_and_saturated_revoke_recovery", func(t *testing.T) {
		ctx := context.Background()
		prov := &countingDeleteNodeProvider{fakeProvider: newFake()}
		a := New(prov, "", logger)
		a.migControlLimit = 1
		a.migPerInstanceLimit = 2
		a.migGlobalLimit = 4
		sender := &captureSender{}
		a.SetSender(sender)
		prober := &blockingNodeProber{entered: make(chan struct{}), release: make(chan struct{})}
		a.SetMigrationHandlers(prober, nil)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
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

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "sat-block",
					InstanceId: "ins_sat",
				},
			},
		})
		<-prober.entered

		for i := range 2 {
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("sat-q-%d", i),
						InstanceId: "ins_sat",
					},
				},
			})
		}
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "sat-probe-overflow",
					InstanceId: "ins_sat",
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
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

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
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
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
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
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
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

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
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

		if got := prov.deletes.Load(); got != 0 {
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
		a.mu.Unlock()
		if got := a.pendingRevokeFence("ins_sat", "nml_sat"); got != 8 {
			t.Fatalf("prior enqueued revoke cleared newer saturated revoke watermark prematurely: got %d, want 8", got)
		}

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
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
			t.Fatalf("post-saturation revoke did not clear pending revoke watermark: got %d", got)
		}
	})

	t.Run("global_queue_limit_with_critical_headroom", func(t *testing.T) {
		ctx := context.Background()
		a := New(newFake(), "", logger)
		a.migControlLimit = 1
		a.migPerInstanceLimit = 10
		a.migGlobalLimit = 2
		sender := &captureSender{}
		a.SetSender(sender)
		prober := &blockingNodeProber{entered: make(chan struct{}), release: make(chan struct{})}
		a.SetMigrationHandlers(prober, nil)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "glob-block",
					InstanceId: "ins_g0",
				},
			},
		})
		<-prober.entered

		for i := 1; i <= 2; i++ {
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("glob-q-%d", i),
						InstanceId: fmt.Sprintf("ins_g%d", i),
					},
				},
			})
		}
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "glob-overflow",
					InstanceId: "ins_g3",
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "glob-critical-ok",
					InstanceId:        "ins_g4",
					MigrationId:       "mig_g4",
					MigrationLeaseId:  "nml_g4",
					MigrationFenceSeq: 1,
				},
			},
		})

		close(prober.release)
		a.Wait()

		var sawOverflow, sawCriticalOK bool
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetProbeInstanceStorageSealResult(); r != nil && r.GetRequestId() == "glob-overflow" && !r.GetOk() && strings.Contains(r.GetErrorCode(), "saturated") {
				sawOverflow = true
			}
			if r := m.GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == "glob-critical-ok" && r.GetOk() {
				sawCriticalOK = true
			}
		}
		sender.mu.Unlock()
		if !sawOverflow || !sawCriticalOK {
			t.Fatalf("expected global saturation reject + critical headroom admit: overflow=%v criticalOK=%v", sawOverflow, sawCriticalOK)
		}
	})
}

func TestOpTrackerOrderListExternalMutationAndRollbackMatrix(t *testing.T) {
	t.Run("touch_order_and_rollback_preserve_exact_order", func(t *testing.T) {
		fs := newCrashFS()
		tr := newOpTracker()
		tr.fs = fs
		tr.statePath = "/order-rb/" + opStateFileName

		for _, id := range []string{"ins_a", "ins_b", "ins_c", "ins_d"} {
			if err := tr.begin(id, "ensure", "op_1.1", 1); err != nil {
				t.Fatal(err)
			}
		}
		if !reflect.DeepEqual(tr.order, []string{"ins_a", "ins_b", "ins_c", "ins_d"}) {
			t.Fatalf("initial order = %v", tr.order)
		}

		if err := tr.record("ins_b", "ensure", "op_1.1", 1, &tunnelv1.OperationResult{OperationId: "op_1.1", Ok: true}); err != nil {
			t.Fatal(err)
		}
		wantAfterB := []string{"ins_a", "ins_c", "ins_d", "ins_b"}
		if !reflect.DeepEqual(tr.order, wantAfterB) {
			t.Fatalf("order after touching ins_b = %v, want %v", tr.order, wantAfterB)
		}

		fs.inject = func(_ int, op, _ string) error {
			if op == "OpenFile" {
				return errInjectedEIO
			}
			return nil
		}
		if err := tr.record("ins_a", "ensure", "op_2.1", 2, &tunnelv1.OperationResult{OperationId: "op_2.1", Ok: true}); err == nil {
			t.Fatal("expected persist error")
		}
		if !reflect.DeepEqual(tr.order, wantAfterB) {
			t.Fatalf("order after failed touch rollback = %v, want %v", tr.order, wantAfterB)
		}
	})

	t.Run("external_append_while_dirty_preserves_lru_order", func(t *testing.T) {
		tr := newOpTracker()
		for _, id := range []string{"ins_1", "ins_2", "ins_3"} {
			if err := tr.begin(id, "ensure", "op_1.1", 1); err != nil {
				t.Fatal(err)
			}
		}
		tr.mu.Lock()
		tr.touchOrderLocked("ins_1")
		tr.instances["ins_4"] = &instanceOpRecord{LastOpBase: "op_1"}
		tr.order = append(tr.order, "ins_4")
		tr.orderList.materialize(&tr.order)
		got := append([]string(nil), tr.order...)
		tr.mu.Unlock()
		want := []string{"ins_2", "ins_3", "ins_1", "ins_4"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("order after dirty external append = %v, want %v", got, want)
		}

		tr.mu.Lock()
		tr.order = []string{"ins_4", "ins_3", "ins_2", "ins_1"}
		tr.touchOrderLocked("ins_3")
		tr.orderList.materialize(&tr.order)
		gotReplaced := append([]string(nil), tr.order...)
		tr.mu.Unlock()
		wantReplaced := []string{"ins_4", "ins_2", "ins_1", "ins_3"}
		if !reflect.DeepEqual(gotReplaced, wantReplaced) {
			t.Fatalf("order after external slice replacement = %v, want %v", gotReplaced, wantReplaced)
		}
	})

	t.Run("single_pass_eviction_tier_priority", func(t *testing.T) {
		tr := newOpTracker()
		tr.maxInstances = 3
		rejPending := &tunnelv1.OperationResult{OperationId: "op_p.1", Ok: false, ErrorCode: provider.CodeStopNotDispatched}
		rejDelivered := &tunnelv1.OperationResult{OperationId: "op_d.1", Ok: false, ErrorCode: provider.CodeStopNotDispatched}
		if err := tr.recordPreDispatchStopRejection("ins_tier2", "op_p.1", 0, rejPending); err != nil {
			t.Fatal(err)
		}
		if err := tr.recordPreDispatchStopRejection("ins_tier1", "op_d.1", 0, rejDelivered); err != nil {
			t.Fatal(err)
		}
		tr.markDelivered("ins_tier1", rejDelivered)
		if err := tr.begin("ins_tier0", "delete", "op_del.1", 5); err != nil {
			t.Fatal(err)
		}
		delRes := &tunnelv1.OperationResult{OperationId: "op_del.1", Ok: true}
		if err := tr.record("ins_tier0", "delete", "op_del.1", 5, delRes); err != nil {
			t.Fatal(err)
		}
		tr.markDelivered("ins_tier0", delRes)

		if err := tr.begin("ins_new1", "ensure", "op_n1.1", 1); err != nil {
			t.Fatal(err)
		}
		if tr.instances["ins_tier0"] != nil {
			t.Fatal("expected Tier 0 (deleted) evicted first")
		}
		if err := tr.begin("ins_new2", "ensure", "op_n2.1", 1); err != nil {
			t.Fatal(err)
		}
		if tr.instances["ins_tier1"] != nil {
			t.Fatal("expected Tier 1 (delivered pre-dispatch reject) evicted second")
		}
		if err := tr.begin("ins_new3", "ensure", "op_n3.1", 1); err != nil {
			t.Fatal(err)
		}
		if tr.instances["ins_tier2"] != nil {
			t.Fatal("expected Tier 2 (pending pre-dispatch reject) evicted third")
		}
		if err := tr.begin("ins_new4", "ensure", "op_n4.1", 1); !errors.Is(err, errOpTrackerCapacityExceeded) {
			t.Fatalf("expected errOpTrackerCapacityExceeded when all live, got %v", err)
		}
	})

	t.Run("setup_slice_touch_materialize_wal_roundtrip_and_duplicate_dedup_prewrite_validation", func(t *testing.T) {
		fs := newCrashFS()
		tr := newOpTracker()
		tr.fs = fs
		tr.statePath = "/order-rt/" + opStateFileName

		tr.instances["ins_1"] = &instanceOpRecord{LastOpBase: "op_1"}
		tr.instances["ins_2"] = &instanceOpRecord{LastOpBase: "op_1"}
		tr.order = []string{"ins_1", "ins_2"}
		tr.instances["ins_3"] = &instanceOpRecord{LastOpBase: "op_1"}
		tr.order = append(tr.order, "ins_3")

		if err := tr.record("ins_1", "ensure", "op_2.1", 2, &tunnelv1.OperationResult{OperationId: "op_2.1", Ok: true}); err != nil {
			t.Fatalf("record after setup slice append failed: %v", err)
		}
		wantOrder := []string{"ins_2", "ins_3", "ins_1"}
		if !reflect.DeepEqual(tr.order, wantOrder) {
			t.Fatalf("materialized order = %v, want %v", tr.order, wantOrder)
		}

		reloaded := newOpTracker()
		reloaded.fs = fs.powerCut()
		if err := reloaded.loadFromDir("/order-rt"); err != nil {
			t.Fatalf("WAL reload failed: %v", err)
		}
		if !reflect.DeepEqual(reloaded.order, wantOrder) {
			t.Fatalf("reloaded order = %v, want %v", reloaded.order, wantOrder)
		}

		trDup := newOpTracker()
		trDup.fs = newCrashFS()
		trDup.statePath = "/order-dup/" + opStateFileName
		trDup.instances["ins_a"] = &instanceOpRecord{LastOpBase: "op_1"}
		trDup.instances["ins_b"] = &instanceOpRecord{LastOpBase: "op_1"}
		trDup.order = []string{"ins_a", "", "ins_b", "ins_a"}
		trDup.deletedTombstones["t_1"] = deletedTombstone{MaxFenceSeq: 1, LastOpBase: "op_1", LastAttempt: 1}
		trDup.deletedTombstones["t_2"] = deletedTombstone{MaxFenceSeq: 2, LastOpBase: "op_1", LastAttempt: 1}
		trDup.tombstoneOrder = []string{"t_1", "t_2", "", "t_1"}

		trDup.mu.Lock()
		trDup.orderList.ensureSynced(&trDup.order)
		trDup.tombList.ensureSynced(&trDup.tombstoneOrder)
		if !trDup.orderList.dirty || !trDup.tombList.dirty {
			trDup.mu.Unlock()
			t.Fatalf("rebuildFromSlice must mark dirty=true when skipping duplicates/empties: orderDirty=%v tombDirty=%v",
				trDup.orderList.dirty, trDup.tombList.dirty)
		}
		err := trDup.persistLocked()
		trDup.mu.Unlock()
		if err != nil {
			t.Fatalf("persistLocked after deduplication failed: %v", err)
		}
		if !reflect.DeepEqual(trDup.order, []string{"ins_a", "ins_b"}) {
			t.Fatalf("deduplicated order = %v, want [ins_a ins_b]", trDup.order)
		}
		if !reflect.DeepEqual(trDup.tombstoneOrder, []string{"t_1", "t_2"}) {
			t.Fatalf("deduplicated tombstoneOrder = %v, want [t_1 t_2]", trDup.tombstoneOrder)
		}
		reloadedDup := newOpTracker()
		reloadedDup.fs = trDup.fs.(*crashFS).powerCut()
		if err := reloadedDup.loadFromDir("/order-dup"); err != nil {
			t.Fatalf("reload deduplicated WAL failed: %v", err)
		}

		trBad := newOpTracker()
		badFS := newCrashFS()
		trBad.fs = badFS
		trBad.statePath = "/order-bad/" + opStateFileName
		trBad.instances["ins_a"] = &instanceOpRecord{LastOpBase: "op_1"}
		trBad.instances["ins_b"] = &instanceOpRecord{LastOpBase: "op_1"}
		trBad.order = []string{"ins_a"}
		trBad.mu.Lock()
		preWriteErr := trBad.persistLocked()
		trBad.mu.Unlock()
		if preWriteErr == nil {
			t.Fatal("encodeAndPrepareWAL must reject map-vs-order length mismatch before writing WAL")
		}
		if _, wrote := badFS.volatileDir[trBad.statePath]; wrote {
			t.Fatal("rejected invalid WAL must not be written to disk")
		}
	})
}

type selectiveBlockingNodeSender struct {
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

func (s *selectiveBlockingNodeSender) Send(ctx context.Context, msg *tunnelv1.AgentMessage) error {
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

func (s *selectiveBlockingNodeSender) Reconnect() bool {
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
		sender := &selectiveBlockingNodeSender{
			blockFirst: true,
			entered:    make(chan struct{}),
			release:    make(chan struct{}),
		}
		a := New(newFake(), "", logger)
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

		sender := &selectiveBlockingNodeSender{
			blockAll: true,
			entered:  make(chan struct{}),
			release:  make(chan struct{}),
		}

		a := New(newFake(), "", logger)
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

type toggleFailStatefulNodeMigrationWAL struct {
	mu       sync.Mutex
	failLoad atomic.Bool
	failSave atomic.Bool
	snap     MigrationLeaseWALSnapshot
}

func (w *toggleFailStatefulNodeMigrationWAL) Load(context.Context) (MigrationLeaseWALSnapshot, error) {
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

func (w *toggleFailStatefulNodeMigrationWAL) Save(_ context.Context, snap MigrationLeaseWALSnapshot) error {
	if w.failSave.Load() {
		return errors.New("simulated wal save failure")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.snap = snap
	return nil
}

func TestPendingRevokeDequeuedWALFailureAndSaturatedBoundaryMatrix(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	findOpResult := func(sender *captureSender, opID string) *tunnelv1.OperationResult {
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

	delMsg := func(opID, instID, leaseID string, opFence, migFence uint64) *tunnelv1.ControlMessage {
		return &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{
				Delete: &tunnelv1.DeleteInstance{
					OperationId:        opID,
					InstanceId:         instID,
					FenceSeq:           opFence,
					MigrationId:        "mig_" + leaseID,
					MigrationLeaseId:   leaseID,
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  migFence,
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
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST,
				},
			},
		}
	}

	t.Run("dequeued_wal_failed_revoke_blocks_delete_seal_sync_and_ignores_stale_lower_unrelated", func(t *testing.T) {
		for _, recoverByGrant := range []bool{false, true} {
			name := "recover_by_covering_revoke"
			if recoverByGrant {
				name = "recover_by_superseding_grant"
			}
			t.Run(name, func(t *testing.T) {
				wal := &toggleFailStatefulNodeMigrationWAL{}
				prov := &countingDeleteNodeProvider{fakeProvider: newFake()}
				a := New(prov, "", logger)
				if err := a.SetMigrationLeaseStore(ctx, wal); err != nil {
					t.Fatal(err)
				}
				sender := &captureSender{}
				sealer := &fakeSealer{acquireDigest: "sha256:x", verifyDigest: "sha256:x"}
				a.SetSender(sender)
				a.SetMigrationHandlers(nil, sealer)

				a.HandleControl(ctx, syncMsg("init-a", "ins_m", "nml_a", 5, false))
				a.HandleControl(ctx, syncMsg("init-other", "ins_m", "nml_other", 5, false))
				a.Wait()

				wal.failSave.Store(true)
				a.HandleControl(ctx, syncMsg("rev-a-fail-8", "ins_m", "nml_a", 8, true))
				a.Wait()
				wal.failSave.Store(false)

				if got := a.pendingRevokeFence("ins_m", "nml_a"); got != 8 {
					t.Fatalf("expected pendingRevokeFence=8 after WAL-failed dequeued revoke, got %d", got)
				}

				a.HandleControl(ctx, syncMsg("stale-rev-4", "ins_m", "nml_a", 4, true))
				a.HandleControl(ctx, syncMsg("lower-rev-7", "ins_m", "nml_a", 7, true))
				a.HandleControl(ctx, syncMsg("blocked-nonrev-8", "ins_m", "nml_a", 8, false))
				a.HandleControl(ctx, syncMsg("unrelated-rev", "ins_m", "nml_other", 99, true))
				a.HandleControl(ctx, delMsg("del-blocked-a.1", "ins_m", "nml_a", 5, 5))
				a.HandleControl(ctx, sealMsg("seal-blocked-a.1", "ins_m", "nml_a", 5))
				a.Wait()

				if prov.deletes.Load() != 0 || sealer.verifyCalls != 0 {
					t.Fatalf("blocked ops executed under pending revoke watermark: deletes=%d sealVerify=%d", prov.deletes.Load(), sealer.verifyCalls)
				}
				if got := a.pendingRevokeFence("ins_m", "nml_a"); got != 8 {
					t.Fatalf("stale/lower/unrelated events cleared pending revoke watermark: got %d, want 8", got)
				}
				if r := findOpResult(sender, "del-blocked-a.1"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
					t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED for blocked delete, got %+v", r)
				}
				if r := findOpResult(sender, "seal-blocked-a.1"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
					t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED for blocked seal, got %+v", r)
				}

				if recoverByGrant {
					a.HandleControl(ctx, syncMsg("recover-grant-9", "ins_m", "nml_a", 9, false))
					a.Wait()
					if got := a.pendingRevokeFence("ins_m", "nml_a"); got != 0 {
						t.Fatalf("superseding grant did not clear pending revoke watermark: got %d", got)
					}
					a.HandleControl(ctx, delMsg("del-after-grant.1", "ins_m", "nml_a", 9, 9))
					a.Wait()
					if r := findOpResult(sender, "del-after-grant.1"); r == nil || !r.GetOk() || prov.deletes.Load() != 1 {
						t.Fatalf("expected delete after superseding grant ok, res=%+v deletes=%d", r, prov.deletes.Load())
					}
				} else {
					a.HandleControl(ctx, syncMsg("recover-rev-8", "ins_m", "nml_a", 8, true))
					a.Wait()
					if got := a.pendingRevokeFence("ins_m", "nml_a"); got != 0 {
						t.Fatalf("covering revoke did not clear pending revoke watermark: got %d", got)
					}
					a.HandleControl(ctx, syncMsg("fresh-lease-1", "ins_m", "nml_fresh", 1, false))
					a.HandleControl(ctx, delMsg("del-fresh.1", "ins_m", "nml_fresh", 100, 1))
					a.Wait()
					if r := findOpResult(sender, "del-fresh.1"); r == nil || !r.GetOk() || prov.deletes.Load() != 1 {
						t.Fatalf("expected fresh lease delete ok after covering revoke, res=%+v deletes=%d", r, prov.deletes.Load())
					}
				}
			})
		}
	})

	t.Run("invalid_lease_or_zero_fence_rejected_pre_enqueue_and_creates_zero_pending_entries", func(t *testing.T) {
		prov := &countingDeleteNodeProvider{fakeProvider: newFake()}
		a := New(prov, "", logger)
		a.migControlLimit = 1
		a.migPerInstanceLimit = 2
		a.migGlobalLimit = 4
		sender := &captureSender{}
		a.SetSender(sender)
		prober := &blockingNodeProber{entered: make(chan struct{}), release: make(chan struct{})}
		a.SetMigrationHandlers(prober, nil)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "blk-invalid",
					InstanceId: "ins_invalid_pre",
				},
			},
		})
		<-prober.entered
		for i := range 4 {
			a.HandleControl(ctx, syncMsg(fmt.Sprintf("fill-%d", i), "ins_invalid_pre", fmt.Sprintf("nml_fill_%d", i), 1, false))
		}
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "invalid-empty-lid",
					InstanceId:        "ins_invalid_pre",
					MigrationId:       "mig_e",
					MigrationLeaseId:  "",
					MigrationFenceSeq: 4,
					Revoke:            true,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:         "invalid-zero-fence",
					InstanceId:        "ins_invalid_pre",
					MigrationId:       "mig_e",
					MigrationLeaseId:  "nml_zero",
					MigrationFenceSeq: 0,
					Revoke:            true,
				},
			},
		})
		close(prober.release)
		a.Wait()

		a.mu.Lock()
		exactLen := len(a.pendingRevokeFences)
		ovLen := len(a.pendingRevokeOverflow)
		globFence := a.pendingRevokeGlobalFence
		a.mu.Unlock()
		if exactLen != 0 || ovLen != 0 || globFence != 0 {
			t.Fatalf("invalid pre-enqueue revokes created pending entries: exact=%d ov=%d glob=%d", exactLen, ovLen, globFence)
		}
		var sawEmptyLid, sawZeroFence bool
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetSyncMigrationLeaseResult(); r != nil && !r.GetOk() &&
				r.GetErrorCode() == "MIGRATION_LEASE_SYNC_FAILED" &&
				r.GetMessage() == "instance_id, migration_lease_id, and positive migration_fence_seq are required" {
				if r.GetRequestId() == "invalid-empty-lid" {
					sawEmptyLid = true
				}
				if r.GetRequestId() == "invalid-zero-fence" {
					sawZeroFence = true
				}
			}
		}
		sender.mu.Unlock()
		if !sawEmptyLid || !sawZeroFence {
			t.Fatalf("expected pre-enqueue validation errors: emptyLid=%v zeroFence=%v", sawEmptyLid, sawZeroFence)
		}
	})
}

func TestPendingRevokeOverflowRecoveryBoundaryMatrix(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	findOpResult := func(sender *captureSender, opID string) *tunnelv1.OperationResult {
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

	delMsg := func(opID, instID, leaseID string, opFence, migFence uint64) *tunnelv1.ControlMessage {
		return &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{
				Delete: &tunnelv1.DeleteInstance{
					OperationId:        opID,
					InstanceId:         instID,
					FenceSeq:           opFence,
					MigrationId:        "mig_" + leaseID,
					MigrationLeaseId:   leaseID,
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  migFence,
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
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST,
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
			wal := &toggleFailStatefulNodeMigrationWAL{}
			prov := &countingDeleteNodeProvider{fakeProvider: newFake()}
			a := New(prov, "", logger)
			a.pendingRevokeLimit = 1
			if err := a.SetMigrationLeaseStore(ctx, wal); err != nil {
				t.Fatal(err)
			}
			sender := &captureSender{}
			sealer := &fakeSealer{acquireDigest: "sha256:x", verifyDigest: "sha256:x"}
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
			a.HandleControl(ctx, delMsg("del_blocked.1", targetInst, targetLease, 5, 5))
			a.HandleControl(ctx, sealMsg("seal_blocked.1", targetInst, targetLease, 5))
			a.Wait()

			if prov.deletes.Load() != 0 || sealer.verifyCalls != 0 {
				t.Fatalf("overflow allowed blocked op: deletes=%d sealVerify=%d", prov.deletes.Load(), sealer.verifyCalls)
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
					a.HandleControl(ctx, delMsg("del_after_grant.1", targetInst, targetLease, targetFence+1, targetFence+1))
					a.Wait()
					if r := findOpResult(sender, "del_after_grant.1"); r == nil || !r.GetOk() || prov.deletes.Load() != 1 {
						t.Fatalf("expected superseding fence Delete ok after recovery, res=%+v deletes=%d", r, prov.deletes.Load())
					}
				} else {
					a.HandleControl(ctx, syncMsg("fresh_new_lease", targetInst, "nml_fresh_after_recover", 1, false))
					a.HandleControl(ctx, delMsg("del_fresh.1", targetInst, "nml_fresh_after_recover", 100, 1))
					a.Wait()
					if r := findOpResult(sender, "del_fresh.1"); r == nil || !r.GetOk() || prov.deletes.Load() != 1 {
						t.Fatalf("expected fresh fence-1 lease Delete ok after recovery, res=%+v deletes=%d", r, prov.deletes.Load())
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
			a.HandleControl(ctx, delMsg("del_second_still_blocked.1", secondInst, secondLease, 5, 5))
			a.Wait()
			if prov.deletes.Load() != 0 {
				t.Fatalf("second spilled lease bypassed multi-spill overflow before being revoked: deletes=%d", prov.deletes.Load())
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
			a.HandleControl(ctx, delMsg("del_fresh_multi.1", secondInst, "nml_fresh_multi", 100, 1))
			a.Wait()
			if r := findOpResult(sender, "del_fresh_multi.1"); r == nil || !r.GetOk() || prov.deletes.Load() != 1 {
				t.Fatalf("expected fresh fence-1 lease Delete ok after multi-spill recovery, res=%+v deletes=%d", r, prov.deletes.Load())
			}
		})
	}

	t.Run("set_state_dir_preserves_noop_fingerprint_and_reconciles_multi_spill_from_disk_wal", func(t *testing.T) {
		dir := t.TempDir()
		prov := &countingDeleteNodeProvider{fakeProvider: newFake()}
		a := New(prov, "", logger)
		a.pendingRevokeLimit = 1
		a.SetStateDir(dir)
		sender := &captureSender{}
		a.SetSender(sender)

		a.HandleControl(ctx, syncMsg("disk-init-1", "ins_disk_1", "nml_d1", 5, false))
		a.HandleControl(ctx, syncMsg("disk-init-2", "ins_disk_2", "nml_d2a", 5, false))
		a.HandleControl(ctx, syncMsg("disk-init-3", "ins_disk_2", "nml_d2b", 5, false))
		a.Wait()

		walPath := filepath.Join(dir, migrationlease.WALFileName)
		stBefore, err := os.Stat(walPath)
		if err != nil {
			t.Fatalf("stat WAL: %v", err)
		}
		a.HandleControl(ctx, syncMsg("disk-noop-1", "ins_disk_1", "nml_d1", 5, false))
		a.Wait()
		stAfter, err := os.Stat(walPath)
		if err != nil {
			t.Fatalf("stat WAL after noop: %v", err)
		}
		if !os.SameFile(stBefore, stAfter) {
			t.Fatal("SetStateDir wrapped WAL lost NoOpPersistVerifier fast path")
		}

		a.recordPendingRevoke("ins_disk_1", "nml_d1", 6)
		a.recordPendingRevoke("ins_disk_2", "nml_d2a", 8)
		a.recordPendingRevoke("ins_disk_2", "nml_d2b", 10)
		if got := a.pendingRevokeFence("ins_disk_2", "nml_d2b"); got != 10 {
			t.Fatalf("expected per-instance multi-spill watermark 10, got %d", got)
		}

		a.SetStateDir(dir)
		if got := a.pendingRevokeFence("ins_disk_2", "nml_d2b"); got != 10 {
			t.Fatalf("SetStateDir cleared multi-spill while disk WAL still had active leases <= 10: got %d", got)
		}

		a.HandleControl(ctx, syncMsg("disk-rev-1", "ins_disk_1", "nml_d1", 6, true))
		a.HandleControl(ctx, syncMsg("disk-rev-2a", "ins_disk_2", "nml_d2a", 8, true))
		a.HandleControl(ctx, syncMsg("disk-rev-2b", "ins_disk_2", "nml_d2b", 10, true))
		a.Wait()

		a.SetStateDir(dir)
		if got := a.pendingRevokeFence("ins_disk_2", "nml_d2b"); got != 0 {
			t.Fatalf("SetStateDir did not clear multi-spill after disk WAL persisted all revokes: got %d", got)
		}
	})
}

type panicableNodeMigrationWAL struct {
	mu        sync.Mutex
	panicSave atomic.Bool
	snap      MigrationLeaseWALSnapshot
}

func (w *panicableNodeMigrationWAL) Load(context.Context) (MigrationLeaseWALSnapshot, error) {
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

func (w *panicableNodeMigrationWAL) Save(_ context.Context, snap MigrationLeaseWALSnapshot) error {
	if w.panicSave.Load() {
		panic("simulated WAL Save panic")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.snap = snap
	return nil
}

type panicOnceNodeProber struct {
	shouldPanic atomic.Bool
	calls       atomic.Int64
}

func (p *panicOnceNodeProber) InspectInstanceResourcesReadOnly(_ context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	p.calls.Add(1)
	if p.shouldPanic.CompareAndSwap(true, false) {
		panic("simulated prober panic")
	}
	return &tunnelv1.ProbeInstanceStorageSealResponse{
		RequestId:       req.GetRequestId(),
		Ok:              true,
		StorageSealMode: nodeStorageSealMode,
	}, nil
}

type panicOnceNodeSealer struct {
	shouldPanic atomic.Bool
	calls       atomic.Int64
}

func (s *panicOnceNodeSealer) AcquireSeal(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	s.calls.Add(1)
	if s.shouldPanic.CompareAndSwap(true, false) {
		panic("simulated sealer panic")
	}
	return SourceVolumeSealReport{
		VolumeTreeDigest: "sha256:ok",
		ReadOnlySealed:   true,
		AllVolumesUnmod:  true,
	}, nil
}

func (s *panicOnceNodeSealer) VerifyDigest(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error) {
	return s.AcquireSeal(ctx, req)
}

func (s *panicOnceNodeSealer) ReleaseSeal(_ context.Context, _ *tunnelv1.VerifySourceVolumeSeal) error {
	s.calls.Add(1)
	if s.shouldPanic.CompareAndSwap(true, false) {
		panic("simulated sealer release panic")
	}
	return nil
}

func TestMigrationControlPanicRecoveryBoundaryMatrix(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	findOpResult := func(sender *captureSender, opID string) *tunnelv1.OperationResult {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for i := len(sender.msgs) - 1; i >= 0; i-- {
			if r := sender.msgs[i].GetResult(); r != nil && r.GetOperationId() == opID {
				return r
			}
		}
		return nil
	}

	findSyncResult := func(sender *captureSender, reqID string) *tunnelv1.SyncMigrationLeaseResult {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for i := len(sender.msgs) - 1; i >= 0; i-- {
			if r := sender.msgs[i].GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == reqID {
				return r
			}
		}
		return nil
	}

	findProbeResult := func(sender *captureSender, reqID string) *tunnelv1.ProbeInstanceStorageSealResponse {
		sender.mu.Lock()
		defer sender.mu.Unlock()
		for i := len(sender.msgs) - 1; i >= 0; i-- {
			if r := sender.msgs[i].GetProbeInstanceStorageSealResult(); r != nil && r.GetRequestId() == reqID {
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

	delMsg := func(opID, instID, leaseID string, opFence, migFence uint64) *tunnelv1.ControlMessage {
		return &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{
				Delete: &tunnelv1.DeleteInstance{
					OperationId:        opID,
					InstanceId:         instID,
					FenceSeq:           opFence,
					MigrationId:        "mig_" + leaseID,
					MigrationLeaseId:   leaseID,
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
					MigrationFenceSeq:  migFence,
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
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST,
				},
			},
		}
	}

	for _, tc := range []struct {
		name           string
		wrapWAL        bool
		recoverByGrant bool
	}{
		{name: "wrapped_wal_revoke_panic_recovers_by_covering_revoke", wrapWAL: true, recoverByGrant: false},
		{name: "wrapped_wal_revoke_panic_recovers_by_superseding_grant", wrapWAL: true, recoverByGrant: true},
		{name: "unwrapped_wal_revoke_panic_recovers_by_covering_revoke", wrapWAL: false, recoverByGrant: false},
		{name: "unwrapped_wal_revoke_panic_recovers_by_superseding_grant", wrapWAL: false, recoverByGrant: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wal := &panicableNodeMigrationWAL{}
			prov := &countingDeleteNodeProvider{fakeProvider: newFake()}
			a := New(prov, "", logger)
			if tc.wrapWAL {
				if err := a.SetMigrationLeaseStore(ctx, wal); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := a.ensureMigrationLeases().LoadFromStore(ctx, wal); err != nil {
					t.Fatal(err)
				}
			}
			sender := &captureSender{}
			sealer := &fakeSealer{acquireDigest: "sha256:x", verifyDigest: "sha256:x"}
			prober := &blockingNodeProber{entered: make(chan struct{}), release: make(chan struct{})}
			a.SetSender(sender)
			a.SetMigrationHandlers(prober, sealer)

			a.HandleControl(ctx, syncMsg("init-5", "ins_p", "nml_p", 5, false))
			a.Wait()

			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "gate-probe",
						InstanceId: "ins_p",
					},
				},
			})
			<-prober.entered

			wal.panicSave.Store(true)
			a.HandleControl(ctx, syncMsg("rev-panic-6", "ins_p", "nml_p", 6, true))
			barrier := a.migrationBarrier("ins_p")
			a.HandleControl(ctx, delMsg("del-queued-behind-panic.1", "ins_p", "nml_p", 5, 5))

			close(prober.release)
			a.Wait()

			if len(barrier.leaseSyncs) != 1 || !errors.Is(barrier.leaseSyncs[0].err, errMigrationTaskPanicked) {
				t.Fatalf("expected barrier err errMigrationTaskPanicked, got %+v", barrier.leaseSyncs)
			}
			if r := findSyncResult(sender, "rev-panic-6"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED reply for panicked revoke, got %+v", r)
			}
			if r := findOpResult(sender, "del-queued-behind-panic.1"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected queued delete behind panicked revoke to fail closed, got %+v", r)
			}
			if got := a.pendingRevokeFence("ins_p", "nml_p"); got != 6 {
				t.Fatalf("expected pendingRevokeFence=6 retained after revoke panic, got %d", got)
			}
			if rec, active := a.ensureMigrationLeases().Get("ins_p", "nml_p"); !active || rec.FenceSeq != 5 {
				t.Fatalf("expected revoke WAL panic to roll back in-memory active lease to fence 5 (wrapWAL=%v), got active=%v rec=%+v", tc.wrapWAL, active, rec)
			}

			wal.panicSave.Store(false)

			a.HandleControl(ctx, delMsg("del-post-panic.1", "ins_p", "nml_p", 6, 5))
			a.HandleControl(ctx, sealMsg("seal-post-panic.1", "ins_p", "nml_p", 5))
			a.HandleControl(ctx, syncMsg("sync-nonrev-5", "ins_p", "nml_p", 5, false))
			a.HandleControl(ctx, syncMsg("sync-nonrev-6", "ins_p", "nml_p", 6, false))
			a.Wait()

			if prov.deletes.Load() != 0 || sealer.verifyCalls != 0 {
				t.Fatalf("post-panic ops bypassed fail-closed watermark: deletes=%d sealVerify=%d", prov.deletes.Load(), sealer.verifyCalls)
			}
			if r := findOpResult(sender, "del-post-panic.1"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected post-panic Delete fail closed, got %+v", r)
			}
			if r := findOpResult(sender, "seal-post-panic.1"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected post-panic Seal fail closed, got %+v", r)
			}
			if r := findSyncResult(sender, "sync-nonrev-5"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected post-panic non-revoke sync(5) fail closed, got %+v", r)
			}
			if r := findSyncResult(sender, "sync-nonrev-6"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
				t.Fatalf("expected post-panic non-revoke sync(6) fail closed, got %+v", r)
			}

			if tc.recoverByGrant {
				a.HandleControl(ctx, syncMsg("recover-grant-7", "ins_p", "nml_p", 7, false))
				a.Wait()
				if r := findSyncResult(sender, "recover-grant-7"); r == nil || !r.GetOk() {
					t.Fatalf("expected superseding grant(7) ok, got %+v", r)
				}
				if got := a.pendingRevokeFence("ins_p", "nml_p"); got != 0 {
					t.Fatalf("superseding grant did not clear watermark: got %d", got)
				}
				a.HandleControl(ctx, delMsg("del-recovered.1", "ins_p", "nml_p", 100, 7))
				a.Wait()
				if r := findOpResult(sender, "del-recovered.1"); r == nil || !r.GetOk() || prov.deletes.Load() != 1 {
					t.Fatalf("expected recovered superseding Delete ok, res=%+v deletes=%d", r, prov.deletes.Load())
				}
			} else {
				a.HandleControl(ctx, syncMsg("recover-rev-6", "ins_p", "nml_p", 6, true))
				a.Wait()
				if r := findSyncResult(sender, "recover-rev-6"); r == nil || !r.GetOk() {
					t.Fatalf("expected covering revoke(6) ok, got %+v", r)
				}
				if got := a.pendingRevokeFence("ins_p", "nml_p"); got != 0 {
					t.Fatalf("covering revoke did not clear watermark: got %d", got)
				}
				a.HandleControl(ctx, syncMsg("fresh-lease-1", "ins_p", "nml_fresh", 1, false))
				a.HandleControl(ctx, delMsg("del-recovered.1", "ins_p", "nml_fresh", 100, 1))
				a.Wait()
				if r := findOpResult(sender, "del-recovered.1"); r == nil || !r.GetOk() || prov.deletes.Load() != 1 {
					t.Fatalf("expected fresh lease Delete ok after covering revoke, res=%+v deletes=%d", r, prov.deletes.Load())
				}
			}

			a.mu.Lock()
			remQueues, remWorkers, remQueued := len(a.migQueues), a.migWorkers, a.migQueuedTotal
			a.mu.Unlock()
			if remQueues != 0 || remWorkers != 0 || remQueued != 0 {
				t.Fatalf("expected clean worker/queue state after panic recovery, queues=%d workers=%d queued=%d", remQueues, remWorkers, remQueued)
			}
		})
	}

	t.Run("non_revoke_task_panics_recover_and_queue_continues_without_leak", func(t *testing.T) {
		for _, kind := range []string{"grant_wrapped_wal", "grant_unwrapped_wal", "verify_seal", "probe"} {
			t.Run(kind, func(t *testing.T) {
				beforeG := goruntime.NumGoroutine()
				wal := &panicableNodeMigrationWAL{}
				a := New(newFake(), "", logger)
				a.migControlLimit = 1
				if kind == "grant_unwrapped_wal" {
					if err := a.ensureMigrationLeases().LoadFromStore(ctx, wal); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := a.SetMigrationLeaseStore(ctx, wal); err != nil {
						t.Fatal(err)
					}
				}
				sender := &captureSender{}
				prober := &panicOnceNodeProber{}
				sealer := &panicOnceNodeSealer{}
				a.SetSender(sender)
				a.SetMigrationHandlers(prober, sealer)

				if kind == "verify_seal" {
					a.HandleControl(ctx, syncMsg("seed-seal", "ins_np", "nml_np", 5, false))
					a.Wait()
				}

				switch kind {
				case "grant_wrapped_wal", "grant_unwrapped_wal":
					a.HandleControl(ctx, syncMsg("seed-grant-5", "ins_np", "nml_existing", 5, false))
					a.Wait()
					wal.panicSave.Store(true)
					a.HandleControl(ctx, syncMsg("panic-grant-new", "ins_np", "nml_new", 6, false))
					a.HandleControl(ctx, syncMsg("panic-grant-upgrade", "ins_np", "nml_existing", 6, false))
					a.HandleControl(ctx, &tunnelv1.ControlMessage{
						Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
							ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
								RequestId:  "followup-probe",
								InstanceId: "ins_np",
							},
						},
					})
					a.Wait()
					wal.panicSave.Store(false)
					if r := findSyncResult(sender, "panic-grant-new"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
						t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED for panicked new grant, got %+v", r)
					}
					if r := findSyncResult(sender, "panic-grant-upgrade"); r == nil || r.GetOk() || r.GetErrorCode() != "MIGRATION_LEASE_SYNC_FAILED" {
						t.Fatalf("expected MIGRATION_LEASE_SYNC_FAILED for panicked upgrade grant, got %+v", r)
					}
					if _, active := a.ensureMigrationLeases().Get("ins_np", "nml_new"); active {
						t.Fatalf("%s WAL panic must roll back uncommitted new grant", kind)
					}
					if rec, active := a.ensureMigrationLeases().Get("ins_np", "nml_existing"); !active || rec.FenceSeq != 5 {
						t.Fatalf("%s WAL panic must roll back uncommitted upgrade to fence 5, got active=%v rec=%+v", kind, active, rec)
					}
				case "verify_seal":
					sealer.shouldPanic.Store(true)
					a.HandleControl(ctx, sealMsg("panic-seal.1", "ins_np", "nml_np", 5))
					a.HandleControl(ctx, &tunnelv1.ControlMessage{
						Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
							ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
								RequestId:  "followup-probe",
								InstanceId: "ins_np",
							},
						},
					})
					a.Wait()
					if r := findOpResult(sender, "panic-seal.1"); r == nil || r.GetOk() || r.GetErrorCode() != "SOURCE_SEAL_ERROR" {
						t.Fatalf("expected SOURCE_SEAL_ERROR for panicked seal, got %+v", r)
					}
				case "probe":
					prober.shouldPanic.Store(true)
					a.HandleControl(ctx, &tunnelv1.ControlMessage{
						Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
							ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
								RequestId:  "panic-probe",
								InstanceId: "ins_np",
							},
						},
					})
					a.HandleControl(ctx, &tunnelv1.ControlMessage{
						Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
							ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
								RequestId:  "followup-probe",
								InstanceId: "ins_np",
							},
						},
					})
					a.Wait()
					if r := findProbeResult(sender, "panic-probe"); r == nil || r.GetOk() || !strings.HasPrefix(r.GetErrorCode(), "PROBE_FAILED:") {
						t.Fatalf("expected PROBE_FAILED for panicked probe, got %+v", r)
					}
				}

				if r := findProbeResult(sender, "followup-probe"); r == nil || !r.GetOk() {
					t.Fatalf("followup task for same instance failed or wedged after %s panic: %+v", kind, r)
				}
				a.mu.Lock()
				remQueues, remWorkers, remQueued := len(a.migQueues), a.migWorkers, a.migQueuedTotal
				a.mu.Unlock()
				if remQueues != 0 || remWorkers != 0 || remQueued != 0 {
					t.Fatalf("expected clean worker/queue state after %s panic, queues=%d workers=%d queued=%d", kind, remQueues, remWorkers, remQueued)
				}
				deadline := time.Now().Add(500 * time.Millisecond)
				for time.Now().Before(deadline) && goruntime.NumGoroutine() > beforeG+2 {
					time.Sleep(10 * time.Millisecond)
				}
				if afterG := goruntime.NumGoroutine(); afterG > beforeG+2 {
					t.Fatalf("possible goroutine leak after %s panic: before=%d after=%d", kind, beforeG, afterG)
				}
			})
		}
	})
}

type panicAfterAcceptNodeSender struct {
	mu             sync.Mutex
	msgs           []*tunnelv1.AgentMessage
	panicReqIDs    map[string]bool
	panicAfterSave bool
	blockFirst     bool
	firstBlocked   bool
	entered        chan struct{}
	release        chan struct{}
	panicFallback  atomic.Bool
	reconnects     atomic.Int64
}

func (s *panicAfterAcceptNodeSender) Send(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	s.mu.Lock()
	if s.blockFirst && !s.firstBlocked {
		s.firstBlocked = true
		if s.entered != nil {
			close(s.entered)
		}
		s.mu.Unlock()
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
		s.mu.Lock()
		s.msgs = append(s.msgs, msg)
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	if s.panicFallback.Load() {
		panic("simulated fallback sender panic")
	}

	reqID := ""
	if r := msg.GetSyncMigrationLeaseResult(); r != nil {
		reqID = r.GetRequestId()
	} else if r := msg.GetProbeInstanceStorageSealResult(); r != nil {
		reqID = r.GetRequestId()
	} else if r := msg.GetResult(); r != nil {
		reqID = r.GetOperationId()
	}

	s.mu.Lock()
	s.msgs = append(s.msgs, msg)
	shouldPanic := s.panicAfterSave && s.panicReqIDs[reqID]
	s.mu.Unlock()

	if shouldPanic {
		panic("simulated sender panic after accepting reply")
	}
	return nil
}

func (s *panicAfterAcceptNodeSender) Reconnect() bool {
	s.reconnects.Add(1)
	return true
}

func TestMigrationControlSenderPanicNoDuplicateReplyAndFallbackSafe(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("sender_panic_after_accepting_normal_reply_never_sends_contradictory_duplicate", func(t *testing.T) {
		a := New(newFake(), "", logger)
		a.migControlLimit = 1
		sender := &panicAfterAcceptNodeSender{
			panicAfterSave: true,
			panicReqIDs: map[string]bool{
				"sync-accept-panic":  true,
				"probe-accept-panic": true,
				"seal-accept-panic":  true,
			},
		}
		a.SetSender(sender)
		a.SetMigrationHandlers(&fakeNodeProber{}, &fakeSealer{acquireDigest: "sha256:x", verifyDigest: "sha256:x"})

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
				SyncMigrationLease: &tunnelv1.SyncMigrationLease{
					RequestId:          "sync-accept-panic",
					InstanceId:         "ins_sp",
					MigrationId:        "mig_sp",
					MigrationLeaseId:   "nml_sp",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  5,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "probe-accept-panic",
					InstanceId: "ins_sp",
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
				VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
					OperationId:        "seal-accept-panic",
					InstanceId:         "ins_sp",
					MigrationId:        "mig_sp",
					MigrationLeaseId:   "nml_sp",
					MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
					MigrationFenceSeq:  5,
					Action:             tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE,
				},
			},
		})
		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "followup-ok",
					InstanceId: "ins_sp",
				},
			},
		})
		a.Wait()

		var syncReplies, probeReplies, sealReplies, followupReplies []bool
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetSyncMigrationLeaseResult(); r != nil && r.GetRequestId() == "sync-accept-panic" {
				syncReplies = append(syncReplies, r.GetOk())
			}
			if r := m.GetProbeInstanceStorageSealResult(); r != nil {
				switch r.GetRequestId() {
				case "probe-accept-panic":
					probeReplies = append(probeReplies, r.GetOk())
				case "followup-ok":
					followupReplies = append(followupReplies, r.GetOk())
				}
			}
			if r := m.GetResult(); r != nil && r.GetOperationId() == "seal-accept-panic" {
				sealReplies = append(sealReplies, r.GetOk())
			}
		}
		sender.mu.Unlock()

		if !reflect.DeepEqual(syncReplies, []bool{true}) {
			t.Fatalf("expected exactly 1 ok=true sync reply without contradictory duplicate, got %v", syncReplies)
		}
		if !reflect.DeepEqual(probeReplies, []bool{true}) {
			t.Fatalf("expected exactly 1 ok=true probe reply without contradictory duplicate, got %v", probeReplies)
		}
		if !reflect.DeepEqual(sealReplies, []bool{true}) {
			t.Fatalf("expected exactly 1 ok=true seal reply without contradictory duplicate, got %v", sealReplies)
		}
		if !reflect.DeepEqual(followupReplies, []bool{true}) {
			t.Fatalf("expected followup task on same instance to succeed, got %v", followupReplies)
		}
		if rc := sender.reconnects.Load(); rc != 3 {
			t.Fatalf("expected Reconnect() called 3 times after sender panics, got %d", rc)
		}
	})

	t.Run("reject_queue_saturated_synchronous_fallback_sender_panic_never_escapes_handle_control", func(t *testing.T) {
		a := New(newFake(), "", logger)
		a.migControlLimit = 1
		a.migRejectLimit = 2
		a.migRejectFallbackTimeout = 50 * time.Millisecond
		sender := &panicAfterAcceptNodeSender{
			blockFirst: true,
			entered:    make(chan struct{}),
			release:    make(chan struct{}),
		}
		a.SetSender(sender)
		a.SetMigrationHandlers(&fakeNodeProber{}, nil)

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "blk-worker",
					InstanceId: "",
				},
			},
		})
		<-sender.entered

		for i := range 2 {
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  fmt.Sprintf("queued-rej-%d", i),
						InstanceId: "",
					},
				},
			})
		}

		sender.panicFallback.Store(true)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("HandleControl panicked on saturated reject fallback: %v", r)
				}
			}()
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
					SyncMigrationLease: &tunnelv1.SyncMigrationLease{
						RequestId:         "fallback-panic-sync",
						InstanceId:        "",
						MigrationLeaseId:  "nml_1",
						MigrationFenceSeq: 1,
					},
				},
			})
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "fallback-panic-probe",
						InstanceId: "",
					},
				},
			})
		}()

		if drops := a.MigrationRejectDrops(); drops != 2 {
			t.Fatalf("expected 2 MigrationRejectDrops after panicking fallback + wedged fast-fail, got %d", drops)
		}
		if rc := sender.reconnects.Load(); rc != 2 {
			t.Fatalf("expected Reconnect() called 2 times, got %d", rc)
		}

		sender.panicFallback.Store(false)
		close(sender.release)
		a.Wait()

		a.HandleControl(ctx, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
				ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "post-fallback-ok",
					InstanceId: "ins_after_fb",
				},
			},
		})
		a.Wait()

		var sawPostOK bool
		sender.mu.Lock()
		for _, m := range sender.msgs {
			if r := m.GetProbeInstanceStorageSealResult(); r != nil && r.GetRequestId() == "post-fallback-ok" && r.GetOk() {
				sawPostOK = true
			}
		}
		sender.mu.Unlock()
		if !sawPostOK {
			t.Fatal("subsequent valid probe did not succeed after saturated reject fallback panic")
		}
	})
}

type uncomparableValueSenderState struct {
	mu            sync.Mutex
	msgs          []*tunnelv1.AgentMessage
	blockFirst    bool
	firstBlocked  bool
	entered       chan struct{}
	release       chan struct{}
	fallbackErr   atomic.Bool
	fallbackPanic atomic.Bool
	reconnects    atomic.Int64
}

type uncomparableValueSender struct {
	tag   []byte
	state *uncomparableValueSenderState
}

func (s uncomparableValueSender) Send(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	st := s.state
	st.mu.Lock()
	if st.blockFirst && !st.firstBlocked {
		st.firstBlocked = true
		if st.entered != nil {
			close(st.entered)
		}
		st.mu.Unlock()
		select {
		case <-st.release:
		case <-ctx.Done():
			return ctx.Err()
		}
		st.mu.Lock()
		st.msgs = append(st.msgs, msg)
		st.mu.Unlock()
		return nil
	}
	st.mu.Unlock()

	if st.fallbackPanic.Load() {
		panic("simulated uncomparable value sender panic")
	}
	if st.fallbackErr.Load() {
		return errors.New("simulated uncomparable value sender error")
	}
	st.mu.Lock()
	st.msgs = append(st.msgs, msg)
	st.mu.Unlock()
	return nil
}

func (s uncomparableValueSender) Reconnect() bool {
	s.state.reconnects.Add(1)
	return true
}

func TestMigrationControlUncomparableValueSenderNeverPanics(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name         string
		triggerPanic bool
	}{
		{name: "fallback_returns_error", triggerPanic: false},
		{name: "fallback_panics", triggerPanic: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New(newFake(), "", logger)
			a.migControlLimit = 1
			a.migRejectLimit = 2
			a.migRejectFallbackTimeout = 50 * time.Millisecond

			st := &uncomparableValueSenderState{
				blockFirst: true,
				entered:    make(chan struct{}),
				release:    make(chan struct{}),
			}
			sender := uncomparableValueSender{tag: []byte("uncomparable"), state: st}
			a.SetSender(sender)
			a.SetSender(uncomparableValueSender{tag: []byte("uncomparable-2"), state: st})
			a.SetMigrationHandlers(&fakeNodeProber{}, nil)

			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "uncomp-blk",
						InstanceId: "",
					},
				},
			})
			<-st.entered

			for i := range 2 {
				a.HandleControl(ctx, &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
						ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
							RequestId:  fmt.Sprintf("uncomp-q-%d", i),
							InstanceId: "",
						},
					},
				})
			}

			if tc.triggerPanic {
				st.fallbackPanic.Store(true)
			} else {
				st.fallbackErr.Store(true)
			}

			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("HandleControl panicked on uncomparable value Sender (%s): %v", tc.name, r)
					}
				}()
				a.HandleControl(ctx, &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
						SyncMigrationLease: &tunnelv1.SyncMigrationLease{
							RequestId:         "uncomp-overflow-sync",
							InstanceId:        "",
							MigrationLeaseId:  "nml_1",
							MigrationFenceSeq: 1,
						},
					},
				})
			}()

			if drops := a.MigrationRejectDrops(); drops != 1 {
				t.Fatalf("expected 1 MigrationRejectDrops, got %d", drops)
			}
			if rc := st.reconnects.Load(); rc != 1 {
				t.Fatalf("expected 1 Reconnect() call, got %d", rc)
			}

			st.fallbackErr.Store(false)
			st.fallbackPanic.Store(false)
			close(st.release)
			a.Wait()

			a.SetSender(uncomparableValueSender{tag: []byte("uncomparable-3"), state: st})
			a.HandleControl(ctx, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
					ProbeInstanceStorageSeal: &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "uncomp-post-ok",
						InstanceId: "ins_uncomp_ok",
					},
				},
			})
			a.Wait()

			var sawPostOK bool
			st.mu.Lock()
			for _, m := range st.msgs {
				if r := m.GetProbeInstanceStorageSealResult(); r != nil && r.GetRequestId() == "uncomp-post-ok" && r.GetOk() {
					sawPostOK = true
				}
			}
			st.mu.Unlock()
			if !sawPostOK {
				t.Fatalf("subsequent probe did not succeed after uncomparable value Sender %s", tc.name)
			}
		})
	}
}
