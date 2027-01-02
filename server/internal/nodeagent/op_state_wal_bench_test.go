package nodeagent

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type countingOSWalFS struct {
	osWalFS
	bytesWritten atomic.Int64
	writeCalls   atomic.Int64
	syncCalls    atomic.Int64
	dirSyncCalls atomic.Int64
}

type countingWalFile struct {
	walFile
	fs *countingOSWalFS
}

func (f *countingWalFile) Write(p []byte) (int, error) {
	n, err := f.walFile.Write(p)
	f.fs.bytesWritten.Add(int64(n))
	f.fs.writeCalls.Add(1)
	return n, err
}

func (f *countingWalFile) WriteAt(p []byte, off int64) (int, error) {
	n, err := f.walFile.WriteAt(p, off)
	f.fs.bytesWritten.Add(int64(n))
	f.fs.writeCalls.Add(1)
	return n, err
}

func (f *countingWalFile) Sync() error {
	f.fs.syncCalls.Add(1)
	return f.walFile.Sync()
}

func (f *countingWalFile) Stat() (os.FileInfo, error) {
	if sf, ok := f.walFile.(interface{ Stat() (os.FileInfo, error) }); ok {
		return sf.Stat()
	}
	return nil, os.ErrInvalid
}

func (fs *countingOSWalFS) OpenFile(name string, flag int, perm os.FileMode) (walFile, error) {
	f, err := fs.osWalFS.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &countingWalFile{walFile: f, fs: fs}, nil
}

func (fs *countingOSWalFS) SyncDir(dir string) error {
	fs.dirSyncCalls.Add(1)
	return fs.osWalFS.SyncDir(dir)
}

func (fs *countingOSWalFS) reset() {
	fs.bytesWritten.Store(0)
	fs.writeCalls.Store(0)
	fs.syncCalls.Store(0)
	fs.dirSyncCalls.Store(0)
}

func benchULIDOp(seq int) string {
	var u ulid.ULID
	baseMS := uint64(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).UnixMilli()) //nolint:gosec // constant positive timestamp
	_ = u.SetTime(baseMS + uint64(seq)*10)                                     //nolint:gosec // non-negative sequence
	u[6] = byte(seq & 0xff)                                                    //nolint:gosec // low byte
	u[7] = byte((seq >> 8) & 0xff)                                             //nolint:gosec // next byte
	u[8] = byte((seq >> 16) & 0xff)                                            //nolint:gosec // next byte
	return fmt.Sprintf("op_%s", ulidLower(u))
}

func ulidLower(u ulid.ULID) string {
	b := []byte(u.String())
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func seedMatureOpTracker(b *testing.B, nInstances, nTombstones, nPending int) (*opTracker, *countingOSWalFS, []replayItem) {
	b.Helper()
	dir := b.TempDir()
	cfs := &countingOSWalFS{}
	tr := newOpTracker()
	tr.fs = cfs
	if err := tr.loadFromDir(dir); err != nil {
		b.Fatal(err)
	}
	var replay []replayItem
	for i := range nInstances {
		id := fmt.Sprintf("ins_mature_%05d", i)
		opBase := benchULIDOp(i + 1)
		opID := opBase + ".1"
		res := storedResult{OperationID: opID, Ok: true, FenceSeq: uint64(i + 1)} //nolint:gosec // non-negative
		rec := &instanceOpRecord{
			MaxFenceSeq:          uint64(i + 1), //nolint:gosec // non-negative
			LastEnsureOpBase:     opBase,
			LastContainerToken:   fmt.Sprintf("ctr-%05d-abcdef0123456789", i),
			LastContainerTokenOp: opBase,
			LastOpBase:           opBase,
			MaxAttemptByOp:       map[string]int64{opBase: 1},
			OpOrder:              []string{opBase},
			LastResult:           &res,
		}
		if i < nPending {
			pr := res
			rec.PendingResult = &pr
			replay = append(replay, replayItem{instanceID: id, res: pr.toProto()})
		}
		tr.instances[id] = rec
		tr.order = append(tr.order, id)
	}
	for i := range nTombstones {
		id := fmt.Sprintf("ins_tomb_%06d", i)
		opBase := benchULIDOp(nInstances + i + 1)
		tr.deletedTombstones[id] = deletedTombstone{
			MaxFenceSeq: uint64(i + 1), //nolint:gosec // non-negative
			LastOpBase:  opBase,
			LastAttempt: 1,
		}
		tr.tombstoneOrder = append(tr.tombstoneOrder, id)
	}
	tr.mu.Lock()
	err := tr.persistLocked()
	tr.mu.Unlock()
	if err != nil {
		b.Fatal(err)
	}
	reloaded := newOpTracker()
	reloaded.fs = cfs
	if err := reloaded.loadFromDir(dir); err != nil {
		b.Fatal(err)
	}
	cfs.reset()
	return reloaded, cfs, replay
}

func BenchmarkOpTrackerEnsureCycleMature(b *testing.B) {
	for _, tc := range []struct {
		name      string
		instances int
		tombs     int
	}{
		{name: "HalfCap_2kInst_40kTomb", instances: 2000, tombs: 40000},
		{name: "FullCap_4096Inst_65536Tomb", instances: 4096, tombs: 65536},
	} {
		b.Run(tc.name+"/FullEnsureCycle", func(b *testing.B) {
			tr, cfs, _ := seedMatureOpTracker(b, tc.instances, tc.tombs, 0)
			seq := tc.instances + tc.tombs + 100
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				instID := fmt.Sprintf("ins_mature_%05d", i%tc.instances)
				seq++
				opID := benchULIDOp(seq) + ".1"
				fence := uint64(tc.instances + seq) //nolint:gosec // positive
				if err := tr.beginWithMeta(instID, "ensure", opID, "", fence, "", false, nil, nil, migrationResultMeta{}); err != nil {
					b.Fatal(err)
				}
				res := &tunnelv1.OperationResult{OperationId: opID, Ok: true}
				tok := fmt.Sprintf("ctr-%05d-%06d", i%tc.instances, seq)
				if err := tr.recordWithToken(instID, "ensure", opID, fence, res, tok); err != nil {
					b.Fatal(err)
				}
				tr.markDelivered(instID, res)
			}
			b.StopTimer()
			if pending := tr.snapshotReplay(false); len(pending) != 0 {
				b.Fatalf("expected 0 pending results after FullEnsureCycle, got %d", len(pending))
			}
			b.ReportMetric(float64(cfs.bytesWritten.Load())/float64(b.N), "disk-B/op")
			b.ReportMetric(float64(cfs.syncCalls.Load()+cfs.dirSyncCalls.Load())/float64(b.N), "fsyncs/op")
		})

		b.Run(tc.name+"/BeginWithMeta", func(b *testing.B) {
			tr, cfs, _ := seedMatureOpTracker(b, tc.instances, tc.tombs, 0)
			seq := tc.instances + tc.tombs + 100
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				instID := fmt.Sprintf("ins_mature_%05d", i%tc.instances)
				seq++
				opID := benchULIDOp(seq) + ".1"
				fence := uint64(tc.instances + seq) //nolint:gosec // positive
				if err := tr.beginWithMeta(instID, "ensure", opID, "", fence, "", false, nil, nil, migrationResultMeta{}); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(cfs.bytesWritten.Load())/float64(b.N), "disk-B/op")
			b.ReportMetric(float64(cfs.syncCalls.Load()+cfs.dirSyncCalls.Load())/float64(b.N), "fsyncs/op")
		})

		b.Run(tc.name+"/Record", func(b *testing.B) {
			tr, cfs, _ := seedMatureOpTracker(b, tc.instances, tc.tombs, 0)
			seq := tc.instances + tc.tombs + 100
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				instID := fmt.Sprintf("ins_mature_%05d", i%tc.instances)
				seq++
				opID := benchULIDOp(seq) + ".1"
				fence := uint64(tc.instances + seq) //nolint:gosec // positive
				res := &tunnelv1.OperationResult{OperationId: opID, Ok: true}
				if err := tr.recordWithToken(instID, "ensure", opID, fence, res, fmt.Sprintf("ctr-%d", seq)); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(cfs.bytesWritten.Load())/float64(b.N), "disk-B/op")
			b.ReportMetric(float64(cfs.syncCalls.Load()+cfs.dirSyncCalls.Load())/float64(b.N), "fsyncs/op")
		})

		b.Run(tc.name+"/MarkDelivered", func(b *testing.B) {
			tr, cfs, items := seedMatureOpTracker(b, tc.instances, tc.tombs, tc.instances)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				idx := i % len(items)
				it := items[idx]
				tr.mu.Lock()
				pr := toStoredResult(it.res, uint64(idx+1)) //nolint:gosec // non-negative
				tr.instances[it.instanceID].PendingResult = &pr
				tr.mu.Unlock()
				tr.markDelivered(it.instanceID, it.res)
			}
			b.StopTimer()
			b.ReportMetric(float64(cfs.bytesWritten.Load())/float64(b.N), "disk-B/op")
			b.ReportMetric(float64(cfs.syncCalls.Load()+cfs.dirSyncCalls.Load())/float64(b.N), "fsyncs/op")
		})
	}
}

type discardSender struct{}

func (discardSender) Send(context.Context, *tunnelv1.AgentMessage) error { return nil }

func BenchmarkAgentReplay500PendingHalfCap(b *testing.B) {
	b.Run("BatchedMarkDelivered", func(b *testing.B) {
		tr, cfs, items := seedMatureOpTracker(b, 2000, 40000, 500)
		a := New(newFake(), "bench", quiet)
		a.ops = tr
		a.SetSender(discardSender{})
		ctx := context.Background()

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			tr.mu.Lock()
			for i, it := range items {
				pr := toStoredResult(it.res, uint64(i+1)) //nolint:gosec // non-negative
				tr.instances[it.instanceID].PendingResult = &pr
			}
			tr.mu.Unlock()
			b.StartTimer()
			a.replayItems(ctx, items)
		}
		b.StopTimer()
		if pending := tr.snapshotReplay(false); len(pending) != 0 {
			b.Fatalf("expected 0 pending results after BatchedMarkDelivered, got %d", len(pending))
		}
		b.ReportMetric(float64(cfs.bytesWritten.Load())/float64(b.N), "disk-B/op")
		b.ReportMetric(float64(cfs.syncCalls.Load()+cfs.dirSyncCalls.Load())/float64(b.N), "fsyncs/op")
	})

	b.Run("PerItemMarkDelivered", func(b *testing.B) {
		tr, cfs, items := seedMatureOpTracker(b, 2000, 40000, 500)
		a := New(newFake(), "bench", quiet)
		a.ops = tr
		a.SetSender(discardSender{})
		ctx := context.Background()

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			tr.mu.Lock()
			for i, it := range items {
				pr := toStoredResult(it.res, uint64(i+1)) //nolint:gosec // non-negative
				tr.instances[it.instanceID].PendingResult = &pr
			}
			tr.mu.Unlock()
			b.StartTimer()
			for _, it := range items {
				if err := a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: it.res}}); err == nil {
					tr.markDelivered(it.instanceID, it.res)
				}
			}
		}
		b.StopTimer()
		if pending := tr.snapshotReplay(false); len(pending) != 0 {
			b.Fatalf("expected 0 pending results after PerItemMarkDelivered, got %d", len(pending))
		}
		b.ReportMetric(float64(cfs.bytesWritten.Load())/float64(b.N), "disk-B/op")
		b.ReportMetric(float64(cfs.syncCalls.Load()+cfs.dirSyncCalls.Load())/float64(b.N), "fsyncs/op")
	})
}

func BenchmarkAgentReconcile100PendingStopsHalfCap(b *testing.B) {
	tr, cfs, _ := seedMatureOpTracker(b, 2000, 40000, 0)
	prov := newFake()
	statuses := make([]docker.Status, 100)
	for i := range 100 {
		id := fmt.Sprintf("ins_mature_%05d", i)
		statuses[i] = docker.Status{InstanceID: id, State: docker.StateStopped, Detail: "exited (0)"}
	}
	prov.list = func(context.Context) ([]docker.Status, error) { return statuses, nil }
	a := New(prov, "bench", quiet)
	a.ops = tr
	a.SetSender(discardSender{})
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for iter := range b.N {
		b.StopTimer()
		tr.mu.Lock()
		for i := range 100 {
			id := fmt.Sprintf("ins_mature_%05d", i)
			opStop := benchULIDOp(60000+iter*200+i) + ".1"
			rec := tr.instances[id]
			rec.PendingStopOpID = opStop
			rec.LastContainerToken = ""
			rec.LastContainerTokenOp = ""
			rec.PendingResult = nil
		}
		tr.mu.Unlock()
		b.StartTimer()
		_ = a.Reconcile(ctx)
	}
	b.StopTimer()
	if pending := tr.snapshotReplay(false); len(pending) != 0 {
		b.Fatalf("expected 0 pending results after Reconcile100PendingStops, got %d", len(pending))
	}
	b.ReportMetric(float64(cfs.bytesWritten.Load())/float64(b.N), "disk-B/op")
	b.ReportMetric(float64(cfs.syncCalls.Load()+cfs.dirSyncCalls.Load())/float64(b.N), "fsyncs/op")
}
