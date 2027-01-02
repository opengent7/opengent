package nodeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func seedDeltaWALCrashFS(t *testing.T, dir, mode string, sOld persistedOpState) (*crashFS, *opTracker) {
	t.Helper()
	fs := newCrashFS()
	tr := newOpTracker()
	tr.fs = fs
	if err := tr.loadFromDir(dir); err != nil {
		t.Fatal(err)
	}
	applyStateToTracker(tr, sOld)
	tr.orderList.rebuildFromSlice(&tr.order)
	tr.tombList.rebuildFromSlice(&tr.tombstoneOrder)
	tr.mu.Lock()
	err := tr.persistLocked()
	tr.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if mode == "existing_checkpoint_with_wal" || mode == "compaction_trigger" {
		seedOp := "op_seed_wal_1.1"
		if err := tr.begin("ins_seed", "ensure", seedOp, 1); err != nil {
			t.Fatal(err)
		}
		if mode == "compaction_trigger" {
			tr.walCompactMaxRecords = 2
		}
	}
	fs.trace = nil
	fs.step = 0
	return fs, tr
}

func TestDeltaWALCrashFSModelChecker(t *testing.T) {
	t.Parallel()

	const dir = "/delta-wal-mc"
	modes := []string{
		"existing_checkpoint_no_wal",
		"existing_checkpoint_with_wal",
		"compaction_trigger",
	}

	var (
		totalPowerCuts int
		totalEIOs      int
	)

	for _, mode := range modes {
		sInit := makeModelState("op_base_1", 1, "")
		baseFS, baseTr := seedDeltaWALCrashFS(t, dir, mode, sInit)
		sOld := clonePersistedState(trackerSnapshot(baseTr))

		if err := baseTr.begin("ins_mc", "stop", "op_new_2.1", 5); err != nil {
			t.Fatalf("%s baseline delta begin failed: %v", mode, err)
		}
		sNew := clonePersistedState(trackerSnapshot(baseTr))
		trace := append([]crashSyscall(nil), baseFS.trace...)
		if len(trace) == 0 {
			t.Fatalf("%s produced empty syscall trace", mode)
		}

		if out, err := classifyRecovery(baseFS.powerCut(), dir, sOld, sNew); out != walOutcomeNew {
			t.Fatalf("%s clean PowerCut = %s (%v), want S_new", mode, out, err)
		}
		if out, err := classifyRecovery(baseFS.processRestart(), dir, sOld, sNew); out != walOutcomeNew {
			t.Fatalf("%s clean ProcessRestart = %s (%v), want S_new", mode, out, err)
		}

		walPath := filepath.Join(dir, opStateWALFileName)
		commitWriteStep := 0
		writeAtCount := 0
		for _, sc := range trace {
			if sc.op == "WriteAt" && sc.path == walPath {
				writeAtCount++
				if writeAtCount == 2 {
					commitWriteStep = sc.step
				}
			}
		}
		if commitWriteStep == 0 {
			t.Fatalf("%s trace missing txCommit WriteAt: %+v", mode, trace)
		}

		for cutAfter := 0; cutAfter <= len(trace); cutAfter++ {
			for _, asyncFlushWAL := range []bool{false, true} {
				fs, tr := seedDeltaWALCrashFS(t, dir, mode, sInit)
				var captured *crashFS
				if cutAfter == 0 {
					captured = fs.clone()
				}
				fs.inject = func(step int, _, _ string) error {
					if step == cutAfter+1 && captured == nil {
						captured = fs.clone()
						return errInjectedEIO
					}
					if captured != nil {
						return errInjectedEIO
					}
					return nil
				}
				_ = tr.begin("ins_mc", "stop", "op_new_2.1", 5)
				if captured == nil {
					captured = fs.clone()
				}
				if asyncFlushWAL {
					captured.asyncFlushFile(walPath)
				}
				out, rerr := classifyRecovery(captured.powerCut(), dir, sOld, sNew)
				totalPowerCuts++
				if out == walOutcomeTorn || out == walOutcomeCorrupted {
					t.Fatalf("%s power-cut after step %d/%d (asyncFlush=%v) = %s (%v)", mode, cutAfter, len(trace), asyncFlushWAL, out, rerr)
				}
				if cutAfter < commitWriteStep && out != walOutcomeOld {
					t.Fatalf("%s power-cut before txCommit WriteAt (step %d < %d, asyncFlush=%v) = %s, want S_old",
						mode, cutAfter, commitWriteStep, asyncFlushWAL, out)
				}
				if cutAfter == len(trace) && out != walOutcomeNew {
					t.Fatalf("%s power-cut at step %d = %s, want S_new", mode, cutAfter, out)
				}
			}
		}

		for failAt := 1; failAt <= len(trace); failAt++ {
			for _, burst := range []int{1, 2, 3, 4, 8, 1000} {
				for _, dirtyWrite := range []bool{false, true} {
					if dirtyWrite && trace[failAt-1].op != "WriteAt" && trace[failAt-1].op != "Write" {
						continue
					}
					fs, tr := seedDeltaWALCrashFS(t, dir, mode, sInit)
					fs.dirtyOnWriteErr = dirtyWrite
					remaining := burst
					fs.inject = func(step int, op, _ string) error {
						if step < failAt {
							return nil
						}
						if op == "ReadFile" {
							return nil
						}
						if remaining > 0 {
							remaining--
							return errInjectedEIO
						}
						return nil
					}
					berr := tr.begin("ins_mc", "stop", "op_new_2.1", 5)
					totalEIOs++

					pcOut, pcErr := classifyRecovery(fs.powerCut(), dir, sOld, sNew)
					if pcOut == walOutcomeTorn {
						t.Fatalf("%s EIO(step=%d %s, burst=%d, dirty=%v) PowerCut = TORN: %v",
							mode, failAt, trace[failAt-1].op, burst, dirtyWrite, pcErr)
					}
					if berr == nil {
						if pcOut != walOutcomeNew {
							t.Fatalf("%s EIO(step=%d %s, burst=%d) returned nil but PowerCut = %s, want S_new",
								mode, failAt, trace[failAt-1].op, burst, pcOut)
						}
					} else {
						if pcOut == walOutcomeNew {
							t.Fatalf("%s SILENT COMMIT on PowerCut! EIO(step=%d %s, burst=%d, dirty=%v) err=%v corrupted=%v",
								mode, failAt, trace[failAt-1].op, burst, dirtyWrite, berr, tr.corrupted)
						}
						if !tr.corrupted && pcOut != walOutcomeOld {
							t.Fatalf("%s EIO(step=%d %s, burst=%d) non-corrupted err=%v PowerCut = %s, want S_old",
								mode, failAt, trace[failAt-1].op, burst, berr, pcOut)
						}
					}

					if burst < 1000 {
						flushed := fs.clone()
						flushed.asyncFlushFile(walPath)
						for _, rk := range []struct {
							label string
							next  *crashFS
						}{
							{"ProcessRestart", fs.processRestart()},
							{"AsyncFlushPowerCut", flushed.powerCut()},
						} {
							prOut, prErr := classifyRecovery(rk.next, dir, sOld, sNew)
							if prOut == walOutcomeTorn {
								t.Fatalf("%s EIO(step=%d %s, burst=%d, dirty=%v) %s = TORN: %v",
									mode, failAt, trace[failAt-1].op, burst, dirtyWrite, rk.label, prErr)
							}
							if berr == nil {
								if prOut != walOutcomeNew {
									t.Fatalf("%s EIO(step=%d %s, burst=%d) returned nil but %s = %s, want S_new",
										mode, failAt, trace[failAt-1].op, burst, rk.label, prOut)
								}
							} else {
								if prOut == walOutcomeNew {
									t.Fatalf("%s SILENT COMMIT on %s! EIO(step=%d %s, burst=%d, dirty=%v) err=%v corrupted=%v",
										mode, rk.label, failAt, trace[failAt-1].op, burst, dirtyWrite, berr, tr.corrupted)
								}
								if !tr.corrupted && prOut != walOutcomeOld {
									t.Fatalf("%s EIO(step=%d %s, burst=%d) non-corrupted err=%v %s = %s, want S_old",
										mode, failAt, trace[failAt-1].op, burst, berr, rk.label, prOut)
								}
							}
						}
					}
				}
			}
		}
	}

	t.Logf("Delta WAL Crash-FS model checker passed: power_cut_states=%d eio_states=%d (0 torn states, 0 silent commits)", totalPowerCuts, totalEIOs)
}

func TestDeltaWALTxPreparedAdversarialRecovery(t *testing.T) {
	t.Parallel()

	const dir = "/delta-tx-adv"
	walPath := filepath.Join(dir, opStateWALFileName)
	abortPath := walAbortPath(walPath)
	sInit := makeModelState("op_base_1", 1, "")

	t.Run("uncommitted_txPrepared_without_txCommit_rolls_back_to_old", func(t *testing.T) {
		fs, tr := seedDeltaWALCrashFS(t, dir, "existing_checkpoint_with_wal", sInit)
		sOld := clonePersistedState(trackerSnapshot(tr))
		prep, err := encodeWALDeltaFrameWithFlags(walFlagTxPrepared, walDeltaFrame{
			Epoch: tr.walEpoch,
			Seq:   tr.walSeq + 1,
			Ops: []walDeltaOp{{
				InstanceID: "ins_uncommitted",
				Record:     &instanceOpRecord{MaxFenceSeq: 9, LastOpBase: "op_uncommitted"},
				TouchOrder: true,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		f, err := fs.OpenFile(walPath, os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt(prep, tr.walBytes); err != nil {
			t.Fatal(err)
		}
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()

		reloaded := newOpTracker()
		reloaded.fs = fs.powerCut()
		if err := reloaded.loadFromDir(dir); err != nil {
			t.Fatalf("load uncommitted txPrepared failed: %v", err)
		}
		if !statesEqual(trackerSnapshot(reloaded), sOld) {
			t.Fatal("uncommitted txPrepared was not rolled back to S_old")
		}
	})

	t.Run("abort_sentinel_rolls_back_txCommit_and_survives_nested_recovery_crash", func(t *testing.T) {
		fs, tr := seedDeltaWALCrashFS(t, dir, "existing_checkpoint_with_wal", sInit)
		sOld := clonePersistedState(trackerSnapshot(tr))
		commitSeq := tr.walSeq + 1
		commitEpoch := tr.walEpoch
		if err := tr.begin("ins_mc", "stop", "op_aborted.1", 5); err != nil {
			t.Fatal(err)
		}
		sNew := clonePersistedState(trackerSnapshot(tr))

		abortRaw, err := json.Marshal(walTxCommitMarker{Epoch: commitEpoch, Seq: commitSeq})
		if err != nil {
			t.Fatal(err)
		}
		af, err := fs.OpenFile(abortPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := af.Write(abortRaw); err != nil {
			t.Fatal(err)
		}
		if err := af.Sync(); err != nil {
			t.Fatal(err)
		}
		_ = af.Close()
		if err := fs.SyncDir(dir); err != nil {
			t.Fatal(err)
		}

		seed := fs.powerCut()
		traceFS := seed.clone()
		recTrace := newOpTracker()
		recTrace.fs = traceFS
		if err := recTrace.loadFromDir(dir); err != nil {
			t.Fatalf("baseline abort recovery failed: %v", err)
		}
		if !statesEqual(trackerSnapshot(recTrace), sOld) {
			t.Fatal("abort sentinel did not roll back committed tx to S_old")
		}
		recSteps := len(traceFS.trace)
		for cut := 0; cut <= recSteps; cut++ {
			rfs := seed.clone()
			var snap *crashFS
			if cut == 0 {
				snap = rfs.clone()
			}
			rfs.inject = func(step int, _, _ string) error {
				if step == cut+1 && snap == nil {
					snap = rfs.clone()
					return errInjectedEIO
				}
				if snap != nil {
					return errInjectedEIO
				}
				return nil
			}
			r1 := newOpTracker()
			r1.fs = rfs
			_ = r1.loadFromDir(dir)
			if snap == nil {
				snap = rfs.clone()
			}
			out, rerr := classifyRecovery(snap.powerCut(), dir, sOld, sNew)
			if out != walOutcomeOld {
				t.Fatalf("nested abort-recovery crash at step %d/%d = %s (%v), want S_old", cut, recSteps, out, rerr)
			}
		}
	})

	t.Run("commit_sync_eio_with_all_truncates_blocked_uses_abort_sentinel_or_fail_closed", func(t *testing.T) {
		fs, tr := seedDeltaWALCrashFS(t, dir, "existing_checkpoint_with_wal", sInit)
		sOld := clonePersistedState(trackerSnapshot(tr))
		shadowFS := fs.clone()
		shadowTr := newOpTracker()
		shadowTr.fs = shadowFS
		if err := shadowTr.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		if err := shadowTr.begin("ins_mc", "stop", "op_new_adv.1", 5); err != nil {
			t.Fatal(err)
		}
		sNew := clonePersistedState(trackerSnapshot(shadowTr))

		syncCount := 0
		fs.inject = func(_ int, op, path string) error {
			if op == "Sync" && path == walPath {
				syncCount++
				if syncCount >= 2 {
					return errInjectedEIO
				}
			}
			if syncCount >= 2 && (op == "Truncate" || op == "WriteAt") {
				return errInjectedEIO
			}
			return nil
		}
		if err := tr.begin("ins_mc", "stop", "op_new_adv.1", 5); err == nil {
			t.Fatal("expected begin to fail when txCommit Sync and Truncate fail")
		}
		for _, nextFS := range []*crashFS{fs.powerCut(), fs.processRestart()} {
			out, rerr := classifyRecovery(nextFS, dir, sOld, sNew)
			if out == walOutcomeNew || out == walOutcomeTorn {
				t.Fatalf("SILENT COMMIT / TORN after abort sentinel fallback: %s (%v)", out, rerr)
			}
		}
	})
}

func TestDeltaWALCompactionPostRenameSyncDirFailClosed(t *testing.T) {
	t.Parallel()

	const dir = "/compact-syncdir-fail"
	sInit := makeModelState("op_base_1", 1, "")
	fs, tr := seedDeltaWALCrashFS(t, dir, "compaction_trigger", sInit)

	renamedCheckpoint := false
	fs.inject = func(_ int, op, path string) error {
		if op == "Rename" && strings.HasSuffix(path, "->"+filepath.Join(dir, opStateV2FileName)) {
			renamedCheckpoint = true
			return nil
		}
		if renamedCheckpoint && op == "SyncDir" {
			return errInjectedEIO
		}
		return nil
	}

	if err := tr.begin("ins_mc", "stop", "op_trigger.1", 5); err != nil {
		t.Fatalf("triggering append (already durable in WAL) returned error: %v", err)
	}
	if !renamedCheckpoint {
		t.Fatal("test setup failed: checkpoint rename was not triggered")
	}
	if !tr.isCorrupted() {
		t.Fatal("post-rename SyncDir failure in compactLocked must latch corrupted=true")
	}
	wantTriggerState := clonePersistedState(trackerSnapshot(tr))

	fs.inject = nil
	if err := tr.begin("ins_after_fail", "ensure", "op_after.1", 6); err == nil {
		t.Fatal("subsequent begin after post-rename SyncDir failure must fail closed")
	}
	if err := tr.record("ins_mc", "stop", "op_trigger.1", 5, &tunnelv1.OperationResult{OperationId: "op_trigger.1", Ok: true}); err == nil {
		t.Fatal("subsequent record after post-rename SyncDir failure must fail closed")
	}
	if _, exists := tr.instances["ins_after_fail"]; exists {
		t.Fatal("rejected subsequent mutation leaked ins_after_fail")
	}

	for _, restart := range []struct {
		name string
		next *crashFS
	}{
		{name: "PowerCut", next: fs.powerCut()},
		{name: "ProcessRestart", next: fs.processRestart()},
	} {
		reloaded := newOpTracker()
		reloaded.fs = restart.next
		if err := reloaded.loadFromDir(dir); err != nil {
			t.Fatalf("%s recovery failed: %v", restart.name, err)
		}
		if !statesEqual(trackerSnapshot(reloaded), wantTriggerState) {
			t.Fatalf("%s recovered state mismatch after post-rename SyncDir failure", restart.name)
		}
	}
}

func TestDeltaWALTruncatedTailEveryByteOffset(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	tr := newOpTracker()
	if err := tr.loadFromDir(baseDir); err != nil {
		t.Fatal(err)
	}
	op1, op2, op3 := ids.New(ids.Operation), ids.New(ids.Operation), ids.New(ids.Operation)
	if err := tr.begin("ins_a", "ensure", op1+".1", 1); err != nil {
		t.Fatal(err)
	}
	if err := tr.record("ins_a", "ensure", op1+".1", 1, &tunnelv1.OperationResult{OperationId: op1 + ".1", Ok: true}); err != nil {
		t.Fatal(err)
	}
	if err := tr.begin("ins_b", "ensure", op2+".1", 2); err != nil {
		t.Fatal(err)
	}
	wantBeforeTail := clonePersistedState(trackerSnapshot(tr))

	stateBytes, err := os.ReadFile(filepath.Join(baseDir, opStateV2FileName))
	if err != nil {
		t.Fatal(err)
	}
	sentinelBytes, err := os.ReadFile(filepath.Join(baseDir, opStateFileName))
	if err != nil {
		t.Fatal(err)
	}
	walBefore, err := os.ReadFile(filepath.Join(baseDir, opStateWALFileName))
	if err != nil {
		t.Fatal(err)
	}

	if err := tr.begin("ins_c", "ensure", op3+".1", 3); err != nil {
		t.Fatal(err)
	}
	walAfter, err := os.ReadFile(filepath.Join(baseDir, opStateWALFileName))
	if err != nil {
		t.Fatal(err)
	}
	tailFrame := walAfter[len(walBefore):]
	if len(tailFrame) <= walFrameHeaderSize {
		t.Fatalf("unexpected short tail frame len=%d", len(tailFrame))
	}

	for cut := 1; cut < len(tailFrame); cut++ {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, opStateV2FileName), stateBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, opStateFileName), sentinelBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		truncated := append(append([]byte(nil), walBefore...), tailFrame[:cut]...)
		if err := os.WriteFile(filepath.Join(dir, opStateWALFileName), truncated, 0o600); err != nil {
			t.Fatal(err)
		}
		reloaded := newOpTracker()
		if err := reloaded.loadFromDir(dir); err != nil {
			t.Fatalf("cut=%d/%d: loadFromDir failed: %v", cut, len(tailFrame), err)
		}
		if reloaded.isCorrupted() {
			t.Fatalf("cut=%d: unexpectedly marked corrupted", cut)
		}
		if !statesEqual(trackerSnapshot(reloaded), wantBeforeTail) {
			t.Fatalf("cut=%d: recovered state mismatch", cut)
		}
		info, err := os.Stat(filepath.Join(dir, opStateWALFileName))
		if err != nil || info.Size() != int64(len(walBefore)) {
			t.Fatalf("cut=%d: wal not truncated back to %d, got size=%d err=%v", cut, len(walBefore), info.Size(), err)
		}
		op4 := ids.New(ids.Operation) + ".1"
		if err := reloaded.begin("ins_after_trunc", "ensure", op4, 4); err != nil {
			t.Fatalf("cut=%d: append after truncation failed: %v", cut, err)
		}
		reloaded2 := newOpTracker()
		if err := reloaded2.loadFromDir(dir); err != nil {
			t.Fatalf("cut=%d: reload after post-truncation append failed: %v", cut, err)
		}
		if !statesEqual(trackerSnapshot(reloaded2), trackerSnapshot(reloaded)) {
			t.Fatalf("cut=%d: post-truncation append did not round-trip", cut)
		}
	}

	dirZero := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirZero, opStateV2FileName), stateBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirZero, opStateFileName), sentinelBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	zeroTail := append(append([]byte(nil), walBefore...), make([]byte, 64)...)
	if err := os.WriteFile(filepath.Join(dirZero, opStateWALFileName), zeroTail, 0o600); err != nil {
		t.Fatal(err)
	}
	reloadedZero := newOpTracker()
	if err := reloadedZero.loadFromDir(dirZero); err != nil {
		t.Fatalf("zero-filled tail loadFromDir failed: %v", err)
	}
	if !statesEqual(trackerSnapshot(reloadedZero), wantBeforeTail) {
		t.Fatal("zero-filled tail recovered state mismatch")
	}
}

func TestDeltaWALCorruptionFailClosedMatrix(t *testing.T) {
	t.Parallel()

	buildThreeFrameDir := func(t *testing.T) ([]byte, []byte, [3]int) {
		t.Helper()
		dir := t.TempDir()
		tr := newOpTracker()
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		op0 := ids.New(ids.Operation) + ".1"
		if err := tr.begin("ins_0", "ensure", op0, 1); err != nil {
			t.Fatal(err)
		}
		var offsets [3]int
		for i := range 3 {
			walNow, _ := os.ReadFile(filepath.Join(dir, opStateWALFileName))
			offsets[i] = len(walNow)
			opID := ids.New(ids.Operation) + ".1"
			if err := tr.record(fmt.Sprintf("ins_%d", i+1), "ensure", opID, uint64(i+2), &tunnelv1.OperationResult{OperationId: opID, Ok: true}); err != nil { //nolint:gosec // small constant
				t.Fatal(err)
			}
		}
		ckpt, err := os.ReadFile(filepath.Join(dir, opStateV2FileName))
		if err != nil {
			t.Fatal(err)
		}
		walRaw, err := os.ReadFile(filepath.Join(dir, opStateWALFileName))
		if err != nil {
			t.Fatal(err)
		}
		return ckpt, walRaw, offsets
	}

	baseCkpt, baseWAL, offsets := buildThreeFrameDir(t)

	encodeRaw := func(frame walDeltaFrame) []byte {
		b, err := encodeWALFrame(frame)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	for idx, label := range []string{"first_frame", "middle_frame", "final_frame"} {
		for bit := range 32 {
			t.Run(fmt.Sprintf("single_bit_length_flip_%s_bit%02d", label, bit), func(t *testing.T) {
				corrupted := append([]byte(nil), baseWAL...)
				lenOff := offsets[idx] + 8 + bit/8
				corrupted[lenOff] ^= byte(1 << (bit % 8))
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, opStateV2FileName), baseCkpt, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, opStateFileName), opStateV2SentinelBytes, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, opStateWALFileName), corrupted, 0o600); err != nil {
					t.Fatal(err)
				}
				tr := newOpTracker()
				err := tr.loadFromDir(dir)
				if err == nil || !tr.isCorrupted() {
					t.Fatalf("%s bit %d length flip silently succeeded: err=%v corrupted=%v", label, bit, err, tr.isCorrupted())
				}
				gotWAL, rerr := os.ReadFile(filepath.Join(dir, opStateWALFileName))
				if rerr != nil || !bytes.Equal(gotWAL, corrupted) {
					t.Fatalf("%s bit %d length flip mutated/truncated WAL file on disk", label, bit)
				}
			})
		}
	}

	cases := []struct {
		name     string
		ckpt     []byte
		wal      []byte
		omitCkpt bool
	}{
		{
			name: "mid_log_frame1_payload_bitflip",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[offsets[0]+walFrameHeaderSize+5] ^= 0x01
				return b
			}(),
		},
		{
			name: "mid_log_frame2_payload_crc_bitflip",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[offsets[1]+16] ^= 0x80
				return b
			}(),
		},
		{
			name: "mid_log_frame2_header_crc_bitflip",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[offsets[1]+12] ^= 0x01
				return b
			}(),
		},
		{
			name: "mid_log_frame2_flags_bitflip",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[offsets[1]+4] ^= 0x01
				return b
			}(),
		},
		{
			name: "last_frame_payload_bitflip",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[len(b)-2] ^= 0x04
				return b
			}(),
		},
		{
			name: "mid_log_bad_magic",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[offsets[1]] = 'X'
				return b
			}(),
		},
		{
			name: "offset0_garbage",
			ckpt: baseCkpt,
			wal:  []byte("not-a-valid-wal"),
		},
		{
			name: "short_garbage_tail",
			ckpt: baseCkpt,
			wal:  append(append([]byte(nil), baseWAL...), []byte("BAD!")...),
		},
		{
			name: "zero_length_partial_header",
			ckpt: baseCkpt,
			wal:  append(append([]byte(nil), baseWAL...), 'O', 'G', 'W', '2', 0, 0, 0, 0, 0, 0, 0, 0),
		},
		{
			name: "oversize_length_partial_header",
			ckpt: baseCkpt,
			wal:  append(append([]byte(nil), baseWAL...), 'O', 'G', 'W', '2', 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff),
		},
		{
			name: "bad_header_crc_partial_header",
			ckpt: baseCkpt,
			wal:  append(append([]byte(nil), baseWAL...), 'O', 'G', 'W', '2', 0, 0, 0, 0, 0x10, 0, 0, 0, 0xde, 0xad, 0xbe, 0xef),
		},
		{
			name: "valid_crc_invalid_json",
			ckpt: baseCkpt,
			wal: func() []byte {
				raw, err := encodeWALFrameWithFlags(walFlagCommitted, []byte("not-json-object"))
				if err != nil {
					t.Fatal(err)
				}
				return append(append([]byte(nil), baseWAL...), raw...)
			}(),
		},
		{
			name: "stray_tx_commit_without_prepared",
			ckpt: baseCkpt,
			wal: func() []byte {
				raw, err := encodeWALTxCommitFrame(1, 4)
				if err != nil {
					t.Fatal(err)
				}
				return append(append([]byte(nil), baseWAL...), raw...)
			}(),
		},
		{
			name: "uncommitted_prepared_followed_by_other_frame",
			ckpt: baseCkpt,
			wal: func() []byte {
				prep, err := encodeWALDeltaFrameWithFlags(walFlagTxPrepared, walDeltaFrame{
					Epoch:           1,
					Seq:             4,
					ClearPendingIDs: []string{"ins_0"},
				})
				if err != nil {
					t.Fatal(err)
				}
				nextFrame := encodeRaw(walDeltaFrame{
					Epoch:           1,
					Seq:             5,
					ClearPendingIDs: []string{"ins_1"},
				})
				out := append([]byte(nil), baseWAL...)
				out = append(out, prep...)
				out = append(out, nextFrame...)
				return out
			}(),
		},
		{
			name: "sequence_gap",
			ckpt: baseCkpt,
			wal: append(append([]byte(nil), baseWAL...), encodeRaw(walDeltaFrame{
				Epoch:           1,
				Seq:             99,
				ClearPendingIDs: []string{"ins_0"},
			})...),
		},
		{
			name: "future_epoch",
			ckpt: baseCkpt,
			wal: encodeRaw(walDeltaFrame{
				Epoch:           5,
				Seq:             1,
				ClearPendingIDs: []string{"ins_0"},
			}),
		},
		{
			name: "epoch_regression_mid_log",
			ckpt: baseCkpt,
			wal: append(append([]byte(nil), baseWAL...), encodeRaw(walDeltaFrame{
				Epoch:           0,
				Seq:             4,
				ClearPendingIDs: []string{"ins_0"},
			})...),
		},
		{
			name:     "missing_checkpoint_with_nonzero_epoch",
			omitCkpt: true,
			wal: encodeRaw(walDeltaFrame{
				Epoch:           1,
				Seq:             1,
				ClearPendingIDs: []string{"ins_0"},
			}),
		},
		{
			name: "corrupted_checkpoint_with_valid_wal",
			ckpt: []byte("{broken-checkpoint"),
			wal:  baseWAL,
		},
		{
			name: "invalid_record_in_valid_crc_frame",
			ckpt: baseCkpt,
			wal: append(append([]byte(nil), baseWAL...), encodeRaw(walDeltaFrame{
				Epoch: 1,
				Seq:   4,
				Ops: []walDeltaOp{{
					InstanceID: "ins_bad",
					Record: &instanceOpRecord{
						DataGeneration: -5,
					},
				}},
			})...),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if !tc.omitCkpt {
				if err := os.WriteFile(filepath.Join(dir, opStateV2FileName), tc.ckpt, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, opStateFileName), opStateV2SentinelBytes, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.wal != nil {
				if err := os.WriteFile(filepath.Join(dir, opStateWALFileName), tc.wal, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			tr := newOpTracker()
			err := tr.loadFromDir(dir)
			if err == nil || !tr.isCorrupted() {
				t.Fatalf("%s: expected fail-closed error, got err=%v corrupted=%v", tc.name, err, tr.isCorrupted())
			}
			if tc.wal != nil {
				gotWAL, rerr := os.ReadFile(filepath.Join(dir, opStateWALFileName))
				if rerr != nil || !bytes.Equal(gotWAL, tc.wal) {
					t.Fatalf("%s: corrupted WAL file was altered on disk", tc.name)
				}
			}
		})
	}
}

func TestDeltaWALCheckpointEpochTamperAndStaleWALProvenance(t *testing.T) {
	t.Parallel()

	t.Run("valid_json_checkpoint_wal_epoch_bitflip_fails_closed_preserving_both_files", func(t *testing.T) {
		dir := t.TempDir()
		tr := newOpTracker()
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		if err := tr.begin("ins_a", "ensure", ids.New(ids.Operation)+".1", 1); err != nil {
			t.Fatal(err)
		}
		if err := tr.begin("ins_b", "ensure", ids.New(ids.Operation)+".1", 2); err != nil {
			t.Fatal(err)
		}
		ckptPath := filepath.Join(dir, opStateV2FileName)
		walPath := filepath.Join(dir, opStateWALFileName)
		origCkpt, err := os.ReadFile(ckptPath)
		if err != nil {
			t.Fatal(err)
		}
		origWAL, err := os.ReadFile(walPath)
		if err != nil {
			t.Fatal(err)
		}
		tamperedCkpt := bytes.Replace(origCkpt, []byte(`"wal_epoch":1`), []byte(`"wal_epoch":3`), 1)
		if bytes.Equal(tamperedCkpt, origCkpt) {
			t.Fatalf("failed to tamper wal_epoch in checkpoint: %s", string(origCkpt))
		}
		if err := os.WriteFile(ckptPath, tamperedCkpt, 0o600); err != nil {
			t.Fatal(err)
		}

		reloaded := newOpTracker()
		if err := reloaded.loadFromDir(dir); err == nil || !reloaded.isCorrupted() {
			t.Fatalf("tampered wal_epoch checkpoint must fail closed: err=%v corrupted=%v", err, reloaded.isCorrupted())
		}
		gotCkpt, err := os.ReadFile(ckptPath)
		if err != nil || !bytes.Equal(gotCkpt, tamperedCkpt) {
			t.Fatal("tampered checkpoint file was modified on disk")
		}
		gotWAL, err := os.ReadFile(walPath)
		if err != nil || !bytes.Equal(gotWAL, origWAL) {
			t.Fatal("WAL file was deleted or modified despite tampered checkpoint")
		}
	})

	t.Run("unauthenticated_legacy_wal_epoch_rejected", func(t *testing.T) {
		dir := t.TempDir()
		raw := []byte(`{"instances":{},"wal_epoch":3}`)
		if err := os.WriteFile(filepath.Join(dir, opStateFileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		tr := newOpTracker()
		if err := tr.loadFromDir(dir); err == nil || !tr.isCorrupted() {
			t.Fatalf("unauthenticated wal_epoch in legacy JSON must fail closed: err=%v corrupted=%v", err, tr.isCorrupted())
		}
	})

	t.Run("corrupted_or_nonmonotonic_stale_wal_fails_closed_and_is_not_removed", func(t *testing.T) {
		makeCompactedDir := func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			tr := newOpTracker()
			if err := tr.loadFromDir(dir); err != nil {
				t.Fatal(err)
			}
			if err := tr.begin("ins_1", "ensure", ids.New(ids.Operation)+".1", 1); err != nil {
				t.Fatal(err)
			}
			tr.mu.Lock()
			err := tr.compactLocked()
			tr.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if tr.walEpoch < 2 {
				t.Fatalf("expected walEpoch >= 2 after compact, got %d", tr.walEpoch)
			}
			return dir
		}

		f1, err := encodeWALFrame(walDeltaFrame{
			Epoch:           1,
			Seq:             1,
			ClearPendingIDs: []string{"ins_1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		fGap, err := encodeWALFrame(walDeltaFrame{
			Epoch:           1,
			Seq:             3,
			ClearPendingIDs: []string{"ins_1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		fCorruptCRC := append([]byte(nil), f1...)
		fCorruptCRC[len(fCorruptCRC)-1] ^= 0x01

		for _, tc := range []struct {
			name string
			wal  []byte
		}{
			{name: "stale_wal_seq_gap", wal: append(append([]byte(nil), f1...), fGap...)},
			{name: "stale_wal_bad_crc", wal: fCorruptCRC},
			{name: "stale_wal_garbage", wal: []byte("corrupt-stale-wal")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := makeCompactedDir(t)
				walPath := filepath.Join(dir, opStateWALFileName)
				if err := os.WriteFile(walPath, tc.wal, 0o600); err != nil {
					t.Fatal(err)
				}
				reloaded := newOpTracker()
				if err := reloaded.loadFromDir(dir); err == nil || !reloaded.isCorrupted() {
					t.Fatalf("%s must fail closed, got err=%v corrupted=%v", tc.name, err, reloaded.isCorrupted())
				}
				got, rerr := os.ReadFile(walPath)
				if rerr != nil || !bytes.Equal(got, tc.wal) {
					t.Fatalf("%s removed or altered corrupted stale WAL", tc.name)
				}
			})
		}
	})
}

func TestDeltaWALLegacyUpgradeAndTxRecovery(t *testing.T) {
	t.Parallel()

	t.Run("legacy_checkpoint_without_epoch_or_wal", func(t *testing.T) {
		dir := t.TempDir()
		op1 := ids.New(ids.Operation)
		legacy := `{
  "instances": {
    "ins_legacy": {
      "max_fence_seq": 7,
      "last_ensure_op_base": "` + op1 + `",
      "last_op_base": "` + op1 + `",
      "max_attempt_by_op": {"` + op1 + `": 1},
      "op_order": ["` + op1 + `"]
    }
  },
  "order": ["ins_legacy"]
}`
		if err := os.WriteFile(filepath.Join(dir, opStateFileName), []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}
		tr := newOpTracker()
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatalf("load legacy checkpoint: %v", err)
		}
		op2 := ids.New(ids.Operation) + ".1"
		if err := tr.begin("ins_legacy", "stop", op2, 8); err != nil {
			t.Fatalf("bootstrap v2 on legacy checkpoint: %v", err)
		}
		if err := tr.record("ins_legacy", "stop", op2, 8, &tunnelv1.OperationResult{OperationId: op2, Ok: true}); err != nil {
			t.Fatalf("delta append on upgraded checkpoint: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, opStateV2FileName)); err != nil {
			t.Fatalf("expected v2 checkpoint file created on upgrade: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, opStateWALFileName)); err != nil {
			t.Fatalf("expected delta WAL file created on upgrade: %v", err)
		}
		reloaded := newOpTracker()
		if err := reloaded.loadFromDir(dir); err != nil {
			t.Fatalf("reload after legacy upgrade delta: %v", err)
		}
		if !statesEqual(trackerSnapshot(reloaded), trackerSnapshot(tr)) {
			t.Fatal("reloaded legacy upgrade state mismatch")
		}
	})

	t.Run("legacy_uncommitted_tx_restores_prev_before_wal", func(t *testing.T) {
		dir := t.TempDir()
		prevState := makeModelState("op_prev", 3, "")
		curState := makeModelState("op_uncommitted", 4, "op_uncommitted.1")
		prevRaw, err := json.Marshal(prevState)
		if err != nil {
			t.Fatal(err)
		}
		curRaw, err := json.Marshal(curState)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, opStateFileName), curRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		txPayload, err := json.Marshal(walTxBackup{Committed: false, HadPrev: true, Prev: prevRaw})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, opStateFileName+".tx"), append([]byte("0\n"), txPayload...), 0o600); err != nil {
			t.Fatal(err)
		}
		tr := newOpTracker()
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatalf("load with legacy uncommitted .tx: %v", err)
		}
		if !statesEqual(trackerSnapshot(tr), prevState) {
			t.Fatal("legacy uncommitted .tx did not restore prevState")
		}
	})
}

func TestDeltaWALCompactionAndStaleWALCrashSafety(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tr := newOpTracker()
	tr.maxInstances = 6
	tr.maxTombstones = 6
	tr.walCompactMaxRecords = 5
	if err := tr.loadFromDir(dir); err != nil {
		t.Fatal(err)
	}

	var fence uint64
	for i := range 20 {
		inst := fmt.Sprintf("ins_c_%02d", i%8)
		op := ids.New(ids.Operation) + ".1"
		fence++
		if err := tr.begin(inst, "ensure", op, fence); err != nil {
			t.Fatalf("step %d begin: %v", i, err)
		}
		res := &tunnelv1.OperationResult{OperationId: op, Ok: true}
		if err := tr.recordWithToken(inst, "ensure", op, fence, res, fmt.Sprintf("ctr-%d", i)); err != nil {
			t.Fatalf("step %d record: %v", i, err)
		}
		tr.markDelivered(inst, res)
		if i%3 == 0 {
			delOp := ids.New(ids.Operation) + ".1"
			fence++
			if err := tr.begin(inst, "delete", delOp, fence); err != nil {
				t.Fatalf("step %d delete begin: %v", i, err)
			}
			delRes := &tunnelv1.OperationResult{OperationId: delOp, Ok: true}
			if err := tr.record(inst, "delete", delOp, fence, delRes); err != nil {
				t.Fatalf("step %d delete record: %v", i, err)
			}
			tr.markDelivered(inst, delRes)
		}
	}

	if tr.walEpoch < 3 {
		t.Fatalf("expected multiple compactions, got walEpoch=%d", tr.walEpoch)
	}
	want := clonePersistedState(trackerSnapshot(tr))
	reloaded := newOpTracker()
	reloaded.maxInstances = 6
	reloaded.maxTombstones = 6
	if err := reloaded.loadFromDir(dir); err != nil {
		t.Fatalf("reload after compactions: %v", err)
	}
	if !statesEqual(trackerSnapshot(reloaded), want) {
		t.Fatal("reloaded state after compactions does not match live tracker")
	}

	tr.mu.Lock()
	if tr.walRecords > 0 {
		if err := tr.compactLocked(); err != nil {
			tr.mu.Unlock()
			t.Fatalf("compact before stale WAL check: %v", err)
		}
	}
	tr.mu.Unlock()

	staleFrame, err := encodeWALFrame(walDeltaFrame{
		Epoch: tr.walEpoch - 1,
		Seq:   1,
		Ops: []walDeltaOp{{
			InstanceID: "ins_stale_regression",
			Record: &instanceOpRecord{
				MaxFenceSeq: 1,
				LastOpBase:  "op_stale",
			},
			TouchOrder: true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, opStateWALFileName), staleFrame, 0o600); err != nil {
		t.Fatal(err)
	}
	reloadedStale := newOpTracker()
	reloadedStale.maxInstances = 6
	reloadedStale.maxTombstones = 6
	if err := reloadedStale.loadFromDir(dir); err != nil {
		t.Fatalf("reload with stale pre-compaction WAL failed: %v", err)
	}
	if !statesEqual(trackerSnapshot(reloadedStale), want) {
		t.Fatal("stale pre-compaction WAL regressed compacted checkpoint state")
	}
	if _, exists := reloadedStale.instances["ins_stale_regression"]; exists {
		t.Fatal("stale pre-compaction WAL entry leaked into state")
	}
	nextOp := ids.New(ids.Operation) + ".1"
	fence++
	if err := reloadedStale.begin("ins_after_stale", "ensure", nextOp, fence); err != nil {
		t.Fatalf("append after stale WAL cleanup failed: %v", err)
	}
	reloadedFinal := newOpTracker()
	reloadedFinal.maxInstances = 6
	reloadedFinal.maxTombstones = 6
	if err := reloadedFinal.loadFromDir(dir); err != nil {
		t.Fatalf("reload after post-stale append failed: %v", err)
	}
	if !statesEqual(trackerSnapshot(reloadedFinal), trackerSnapshot(reloadedStale)) {
		t.Fatal("final state mismatch after stale WAL cleanup")
	}
}

func TestDeltaWALTombstoneResurrectionGuardAcrossReplayAndCompaction(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tr := newOpTracker()
	tr.maxInstances = 4
	tr.maxTombstones = 4
	if err := tr.loadFromDir(dir); err != nil {
		t.Fatal(err)
	}

	owner := ids.New(ids.Operation)
	allowCreate := true
	ensureMsg := &tunnelv1.EnsureInstance{
		OperationId:     owner + ".1",
		InstanceId:      "ins_tomb_guard",
		TenantId:        "tnt_guard",
		FenceSeq:        10,
		AllowCreateData: &allowCreate,
		DataGeneration:  2,
		DataOwnerOpId:   owner,
	}
	var grant bool
	if err := tr.beginInternal("ins_tomb_guard", "ensure", owner+".1", "", 10, "", false, ensureMsg, &grant); err != nil {
		t.Fatal(err)
	}
	delOp := ids.New(ids.Operation) + ".1"
	if err := tr.begin("ins_tomb_guard", "delete", delOp, 42); err != nil {
		t.Fatal(err)
	}
	delRes := &tunnelv1.OperationResult{OperationId: delOp, Ok: true}
	if err := tr.record("ins_tomb_guard", "delete", delOp, 42, delRes); err != nil {
		t.Fatal(err)
	}
	tr.markDelivered("ins_tomb_guard", delRes)

	for i := range 4 {
		id := fmt.Sprintf("ins_live_%d", i)
		op := ids.New(ids.Operation) + ".1"
		if err := tr.begin(id, "ensure", op, uint64(50+i)); err != nil { //nolint:gosec // small constant
			t.Fatal(err)
		}
	}
	if _, active := tr.instances["ins_tomb_guard"]; active {
		t.Fatal("ins_tomb_guard should have been evicted to tombstone")
	}
	if _, hasTomb := tr.deletedTombstones["ins_tomb_guard"]; !hasTomb {
		t.Fatal("ins_tomb_guard missing from deletedTombstones")
	}
	evictableDelOp := ids.New(ids.Operation) + ".1"
	if err := tr.begin("ins_live_0", "delete", evictableDelOp, 60); err != nil {
		t.Fatal(err)
	}
	evictableDelRes := &tunnelv1.OperationResult{OperationId: evictableDelOp, Ok: true}
	if err := tr.record("ins_live_0", "delete", evictableDelOp, 60, evictableDelRes); err != nil {
		t.Fatal(err)
	}
	tr.markDelivered("ins_live_0", evictableDelRes)

	verifyGuards := func(label string, target *opTracker) {
		t.Helper()
		if stale, _ := target.checkEnsure("ins_tomb_guard", ids.New(ids.Operation)+".1", 42); !stale {
			t.Fatalf("%s: checkEnsure accepted stale fence <= 42", label)
		}
		if _, stale, _, _ := target.checkStop("ins_tomb_guard", ids.New(ids.Operation)+".1", "", 42); !stale {
			t.Fatalf("%s: checkStop accepted stale fence <= 42", label)
		}
		if stale, _ := target.checkDelete("ins_tomb_guard", ids.New(ids.Operation)+".1", 41); !stale {
			t.Fatalf("%s: checkDelete accepted stale fence < 42", label)
		}
		verifyOnly := false
		reenterOp := ids.New(ids.Operation) + ".1"
		reenterMsg := &tunnelv1.EnsureInstance{
			OperationId:     reenterOp,
			InstanceId:      "ins_tomb_guard",
			TenantId:        "tnt_guard",
			FenceSeq:        100,
			AllowCreateData: &verifyOnly,
			DataGeneration:  2,
			DataOwnerOpId:   owner,
		}
		var g2 bool
		if err := target.beginInternal("ins_tomb_guard", "ensure", reenterOp, "", 100, "", false, reenterMsg, &g2); !errors.Is(err, provider.ErrDataAuthorization) {
			t.Fatalf("%s: same-generation re-entry got %v, want ErrDataAuthorization", label, err)
		}
		if _, leaked := target.instances["ins_tomb_guard"]; leaked {
			t.Fatalf("%s: rejected re-entry leaked ins_tomb_guard into instances", label)
		}
		if _, kept := target.deletedTombstones["ins_tomb_guard"]; !kept {
			t.Fatalf("%s: rejected re-entry lost tombstone for ins_tomb_guard", label)
		}
	}

	reloadedWAL := newOpTracker()
	reloadedWAL.maxInstances = 4
	reloadedWAL.maxTombstones = 4
	if err := reloadedWAL.loadFromDir(dir); err != nil {
		t.Fatalf("reload from WAL: %v", err)
	}
	verifyGuards("after_wal_replay", reloadedWAL)

	reloadedWAL.mu.Lock()
	err := reloadedWAL.compactLocked()
	reloadedWAL.mu.Unlock()
	if err != nil {
		t.Fatalf("compactLocked: %v", err)
	}
	reloadedCompacted := newOpTracker()
	reloadedCompacted.maxInstances = 4
	reloadedCompacted.maxTombstones = 4
	if err := reloadedCompacted.loadFromDir(dir); err != nil {
		t.Fatalf("reload after compaction: %v", err)
	}
	verifyGuards("after_compaction_reload", reloadedCompacted)
}

type blockingSecondProbeProvider struct {
	*fakeProvider
	blockID string
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *blockingSecondProbeProvider) Status(ctx context.Context, id string) (docker.Status, error) {
	if id == p.blockID {
		p.once.Do(func() { close(p.entered) })
		select {
		case <-p.release:
		case <-ctx.Done():
			return docker.Status{}, ctx.Err()
		}
	}
	return p.fakeProvider.Status(ctx, id)
}

func TestProbeMissingStopsConcurrentMutationGuard(t *testing.T) {
	t.Parallel()

	prov := &blockingSecondProbeProvider{
		fakeProvider: newFake(),
		blockID:      "ins_probe_b",
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	a := New(prov, "test", quiet)
	ch := make(chan *tunnelv1.AgentMessage, 16)
	a.SetSender(sink{ch: ch})

	opStop1 := ids.New(ids.Operation) + ".1"
	opStopB := ids.New(ids.Operation) + ".1"
	if err := a.ops.begin("ins_probe_a", "stop", opStop1, 1); err != nil {
		t.Fatal(err)
	}
	if err := a.ops.begin("ins_probe_b", "stop", opStopB, 1); err != nil {
		t.Fatal(err)
	}

	repCh := make(chan *tunnelv1.ReconcileReport, 1)
	go func() {
		repCh <- a.Reconcile(context.Background())
	}()

	<-prov.entered

	opEnsure2 := ids.New(ids.Operation)
	opStop2 := ids.New(ids.Operation) + ".1"
	prov.setState("ins_probe_a", docker.StateRunning)
	if err := a.ops.begin("ins_probe_a", "ensure", opEnsure2+".1", 2); err != nil {
		t.Fatal(err)
	}
	if err := a.ops.record("ins_probe_a", "ensure", opEnsure2+".1", 2, &tunnelv1.OperationResult{OperationId: opEnsure2 + ".1", Ok: true}); err != nil {
		t.Fatal(err)
	}
	if err := a.ops.begin("ins_probe_a", "stop", opStop2, 3); err != nil {
		t.Fatal(err)
	}

	close(prov.release)
	rep := <-repCh
	if rep == nil {
		t.Fatal("Reconcile returned nil report")
	}

	a.ops.mu.Lock()
	recA := a.ops.instances["ins_probe_a"].clone()
	recB := a.ops.instances["ins_probe_b"].clone()
	a.ops.mu.Unlock()

	if recA.PendingStopOpID != opStop2 {
		t.Fatalf("stale probe fabricated completion for newer stop %s: recA=%+v", opStop2, recA)
	}
	if _, fabricated := recA.CompletedStops[opStop2]; fabricated {
		t.Fatalf("stale probe recorded newer stop %s in CompletedStops", opStop2)
	}
	if recB.PendingStopOpID != "" || recB.LastStoppedOpID != opStopB {
		t.Fatalf("unaffected ins_probe_b was not promoted: recB=%+v", recB)
	}
	for _, st := range rep.GetInstances() {
		if st.GetInstanceId() == "ins_probe_a" {
			t.Fatalf("stale StateMissing observation for ins_probe_a leaked into ReconcileReport: %+v", st)
		}
	}
	for len(ch) > 0 {
		if r := (<-ch).GetResult(); r != nil && r.GetOperationId() == opStop2 && r.GetOk() {
			t.Fatalf("stale probe replayed fabricated Ok=true for newer stop %s", opStop2)
		}
	}
}

func TestReconcileStoppedBatchFullCapacityOversizedFallback(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tr := newOpTracker()
	if err := tr.loadFromDir(dir); err != nil {
		t.Fatal(err)
	}

	stopOps := make([]string, maxStopsPerInstance)
	for j := range maxStopsPerInstance {
		stopOps[j] = fmt.Sprintf("s%02d.1", j)
	}
	opBases := make([]string, maxOpsPerInstance)
	for j := range maxOpsPerInstance {
		opBases[j] = fmt.Sprintf("o%02d", j)
	}
	retiredBases := make([]string, maxOpsPerInstance)
	for j := range maxOpsPerInstance {
		retiredBases[j] = fmt.Sprintf("r%02d", j)
	}

	statuses := make([]docker.Status, maxTrackedInstances)
	for i := range maxTrackedInstances {
		id := fmt.Sprintf("ins_f_%04d", i)
		comp := make(map[string]storedResult, maxStopsPerInstance)
		for _, sop := range stopOps {
			comp[sop] = storedResult{
				OperationID: sop,
				Ok:          false,
				ErrorCode:   provider.CodeStaleStop,
				FenceSeq:    1,
			}
		}
		att := make(map[string]int64, maxOpsPerInstance)
		for _, ob := range opBases {
			att[ob] = 1
		}
		ret := make(map[string]bool, maxOpsPerInstance)
		for _, rb := range retiredBases {
			ret[rb] = true
		}
		pendOp := fmt.Sprintf("p%04d.1", i)
		tr.instances[id] = &instanceOpRecord{
			CompletedStops:   comp,
			StopOrder:        append([]string(nil), stopOps...),
			MaxAttemptByOp:   att,
			OpOrder:          append([]string(nil), opBases...),
			RetiredEnsureOps: ret,
			RetiredOrder:     append([]string(nil), retiredBases...),
			MaxFenceSeq:      uint64(100 + i), //nolint:gosec // non-negative
			LastOpBase:       opBaseOf(pendOp),
			PendingStopOpID:  pendOp,
		}
		tr.order = append(tr.order, id)
		statuses[i] = docker.Status{InstanceID: id, State: docker.StateStopped, Detail: "exited (0)"}
	}
	tr.mu.Lock()
	if err := tr.persistLocked(); err != nil {
		tr.mu.Unlock()
		t.Fatal(err)
	}
	tr.mu.Unlock()

	tags, promoted := tr.reconcileStoppedBatch(statuses)
	if len(promoted) != maxTrackedInstances {
		t.Fatalf("promoted count = %d, want %d", len(promoted), maxTrackedInstances)
	}
	for i, tag := range tags {
		want := fmt.Sprintf("p%04d.1", i)
		if tag != want {
			t.Fatalf("tags[%d] = %q, want %q", i, tag, want)
		}
	}
	ckptInfo, err := os.Stat(filepath.Join(dir, opStateV2FileName))
	if err != nil {
		t.Fatal(err)
	}
	if ckptInfo.Size() <= maxWALFramePayloadBytes {
		t.Fatalf("test setup invariant: checkpoint size %d must exceed maxWALFramePayloadBytes %d", ckptInfo.Size(), maxWALFramePayloadBytes)
	}

	reloaded := newOpTracker()
	if err := reloaded.loadFromDir(dir); err != nil {
		t.Fatalf("reload after full-capacity oversized reconcile failed: %v", err)
	}
	if len(reloaded.instances) != maxTrackedInstances {
		t.Fatalf("reloaded instances = %d, want %d", len(reloaded.instances), maxTrackedInstances)
	}
	for i := range maxTrackedInstances {
		id := fmt.Sprintf("ins_f_%04d", i)
		rec := reloaded.instances[id]
		want := fmt.Sprintf("p%04d.1", i)
		if rec == nil || rec.PendingStopOpID != "" || rec.LastStoppedOpID != want {
			t.Fatalf("reloaded %s mismatch: rec=%+v", id, rec)
		}
	}
}

type mockDirCheckFS struct {
	*crashFS
	checkErrs []error
	checks    int
	mkdirs    int
}

func (m *mockDirCheckFS) CheckDirWritable(_ string) error {
	m.checks++
	if len(m.checkErrs) == 0 {
		return nil
	}
	err := m.checkErrs[0]
	m.checkErrs = m.checkErrs[1:]
	return err
}

func (m *mockDirCheckFS) MkdirAll(path string, perm os.FileMode) error {
	m.mkdirs++
	return m.crashFS.MkdirAll(path, perm)
}

func TestDeltaWALAdvisoryDirWriteChecker(t *testing.T) {
	t.Parallel()

	t.Run("eacces_blocks_append_and_rolls_back", func(t *testing.T) {
		mfs := &mockDirCheckFS{crashFS: newCrashFS()}
		tr := newOpTracker()
		tr.fs = mfs
		if err := tr.loadFromDir("/adv-eacces"); err != nil {
			t.Fatal(err)
		}
		if err := tr.begin("ins_1", "ensure", ids.New(ids.Operation)+".1", 1); err != nil {
			t.Fatal(err)
		}
		mfs.checkErrs = []error{unix.EACCES}
		if err := tr.begin("ins_2", "ensure", ids.New(ids.Operation)+".1", 2); err == nil {
			t.Fatal("expected EACCES error from advisory dir write checker")
		}
		if _, leaked := tr.instances["ins_2"]; leaked {
			t.Fatal("EACCES append failure leaked ins_2")
		}
	})

	t.Run("enoent_triggers_mkdir_and_recheck", func(t *testing.T) {
		mfs := &mockDirCheckFS{crashFS: newCrashFS()}
		tr := newOpTracker()
		tr.fs = mfs
		if err := tr.loadFromDir("/adv-enoent"); err != nil {
			t.Fatal(err)
		}
		if err := tr.begin("ins_1", "ensure", ids.New(ids.Operation)+".1", 1); err != nil {
			t.Fatal(err)
		}
		prevMkdirs := mfs.mkdirs
		mfs.checkErrs = []error{unix.ENOENT, nil}
		if err := tr.begin("ins_2", "ensure", ids.New(ids.Operation)+".1", 2); err != nil {
			t.Fatalf("ENOENT recovery failed: %v", err)
		}
		if mfs.mkdirs <= prevMkdirs {
			t.Fatal("expected MkdirAll called on ENOENT")
		}
	})

	t.Run("enosys_is_advisory_and_allows_append", func(t *testing.T) {
		mfs := &mockDirCheckFS{crashFS: newCrashFS()}
		tr := newOpTracker()
		tr.fs = mfs
		if err := tr.loadFromDir("/adv-enosys"); err != nil {
			t.Fatal(err)
		}
		if err := tr.begin("ins_1", "ensure", ids.New(ids.Operation)+".1", 1); err != nil {
			t.Fatal(err)
		}
		mfs.checkErrs = []error{unix.ENOSYS}
		if err := tr.begin("ins_2", "ensure", ids.New(ids.Operation)+".1", 2); err != nil {
			t.Fatalf("advisory ENOSYS must not block append: %v", err)
		}
	})
}

func TestMarkDeliveredBatchReconcileBatchAndRuntimeTokenCoalesce(t *testing.T) {
	t.Parallel()

	t.Run("replayItems_batches_500_pending_into_1_wal_sync", func(t *testing.T) {
		dir := t.TempDir()
		cfs := &countingOSWalFS{}
		tr := newOpTracker()
		tr.fs = cfs
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		var items []replayItem
		for i := range 500 {
			id := fmt.Sprintf("ins_rep_%04d", i)
			op := ids.New(ids.Operation) + ".1"
			res := storedResult{OperationID: op, Ok: true, FenceSeq: uint64(i + 1)} //nolint:gosec // non-negative
			pr := res
			tr.instances[id] = &instanceOpRecord{
				MaxFenceSeq:      uint64(i + 1), //nolint:gosec // non-negative
				LastEnsureOpBase: opBaseOf(op),
				LastOpBase:       opBaseOf(op),
				MaxAttemptByOp:   map[string]int64{opBaseOf(op): 1},
				OpOrder:          []string{opBaseOf(op)},
				LastResult:       &res,
				PendingResult:    &pr,
			}
			tr.order = append(tr.order, id)
			items = append(items, replayItem{instanceID: id, res: pr.toProto()})
		}
		tr.mu.Lock()
		if err := tr.persistLocked(); err != nil {
			tr.mu.Unlock()
			t.Fatal(err)
		}
		tr.mu.Unlock()

		a := New(newFake(), "test", quiet)
		a.ops = tr
		a.SetSender(discardSender{})
		cfs.reset()
		a.replayItems(context.Background(), items)

		if got := cfs.syncCalls.Load(); got != 1 {
			t.Fatalf("replayItems(500) syncCalls = %d, want 1", got)
		}
		if got := cfs.bytesWritten.Load(); got > 32*1024 {
			t.Fatalf("replayItems(500) bytesWritten = %d, want <= 32KB", got)
		}
		reloaded := newOpTracker()
		if err := reloaded.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		if pending := reloaded.snapshotReplay(false); len(pending) != 0 {
			t.Fatalf("expected 0 pending results after batched replay reload, got %d", len(pending))
		}
	})

	t.Run("markDeliveredBatch_rolls_back_on_persist_error", func(t *testing.T) {
		fs := newCrashFS()
		tr := newOpTracker()
		tr.fs = fs
		if err := tr.loadFromDir("/batch-rb"); err != nil {
			t.Fatal(err)
		}
		op1, op2 := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
		res1 := &tunnelv1.OperationResult{OperationId: op1, Ok: true}
		res2 := &tunnelv1.OperationResult{OperationId: op2, Ok: true}
		if err := tr.record("ins_1", "ensure", op1, 1, res1); err != nil {
			t.Fatal(err)
		}
		if err := tr.record("ins_2", "ensure", op2, 2, res2); err != nil {
			t.Fatal(err)
		}
		fs.inject = func(_ int, op, _ string) error {
			if op == "OpenFile" {
				return errInjectedEIO
			}
			return nil
		}
		tr.markDeliveredBatch([]replayItem{
			{instanceID: "ins_1", res: res1},
			{instanceID: "ins_2", res: res2},
		})
		if tr.instances["ins_1"].PendingResult == nil || tr.instances["ins_2"].PendingResult == nil {
			t.Fatal("failed markDeliveredBatch did not roll back PendingResult")
		}
	})

	t.Run("reconcileStoppedBatch_rolls_back_on_persist_error_with_duplicates", func(t *testing.T) {
		fs := newCrashFS()
		tr := newOpTracker()
		tr.fs = fs
		if err := tr.loadFromDir("/rec-batch-rb"); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"ins_r1", "ins_r2", "ins_r3"} {
			if err := tr.begin(id, "stop", ids.New(ids.Operation)+".1", 1); err != nil {
				t.Fatal(err)
			}
		}
		origOrder := append([]string(nil), tr.order...)
		fs.inject = func(_ int, op, _ string) error {
			if op == "OpenFile" {
				return errInjectedEIO
			}
			return nil
		}
		tags, prom := tr.reconcileStoppedBatch([]docker.Status{
			{InstanceID: "ins_r1", State: docker.StateStopped, Detail: "exited (0)"},
			{InstanceID: "ins_r1", State: docker.StateStopped, Detail: "exited (0)"},
			{InstanceID: "ins_r2", State: docker.StateMissing},
		})
		if len(prom) != 0 {
			t.Fatalf("failed reconcileStoppedBatch returned promoted=%+v", prom)
		}
		for i, tag := range tags {
			if tag != "" {
				t.Fatalf("failed reconcileStoppedBatch leaked tags[%d]=%q", i, tag)
			}
		}
		if tr.instances["ins_r1"].PendingStopOpID == "" || tr.instances["ins_r2"].PendingStopOpID == "" {
			t.Fatal("failed reconcileStoppedBatch did not restore PendingStopOpID")
		}
		if !slices.Equal(tr.order, origOrder) {
			t.Fatalf("failed reconcileStoppedBatch corrupted order: got=%v want=%v", tr.order, origOrder)
		}
	})

	t.Run("handleControl_ensure_coalesces_runtime_token_with_record", func(t *testing.T) {
		dir := t.TempDir()
		cfs := &countingOSWalFS{}
		prov := newIDAwareFake()
		prov.tokens["ins_coal"] = "ctr-coalesced-1"
		a := New(prov, "test", quiet)
		a.ops.fs = cfs
		if err := a.ops.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		ch := make(chan *tunnelv1.AgentMessage, 16)
		a.SetSender(sink{ch: ch})

		opWarm := ids.New(ids.Operation)
		a.HandleControl(context.Background(), ensureOp(opWarm+".1", "ins_warm", "", 1))
		a.Wait()
		for len(ch) > 0 {
			<-ch
		}

		cfs.reset()
		opCoal := ids.New(ids.Operation)
		a.HandleControl(context.Background(), ensureOp(opCoal+".1", "ins_coal", "", 2))
		a.Wait()
		res := next(t, ch).GetResult()
		if res == nil || !res.GetOk() {
			t.Fatalf("coalesced ensure failed: %+v", res)
		}
		if got := cfs.syncCalls.Load(); got != 4 {
			t.Fatalf("HandleControl(Ensure) syncCalls = %d, want 4 (2-step begin + coalesced record/token + markDelivered)", got)
		}
		reloaded := newOpTracker()
		if err := reloaded.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		if tok := reloaded.runtimeTokenFor("ins_coal", opCoal); tok != "ctr-coalesced-1" {
			t.Fatalf("reloaded runtimeTokenFor = %q, want ctr-coalesced-1", tok)
		}
	})
}

type blockTruncateOSWalFS struct {
	osWalFS
}

func (blockTruncateOSWalFS) Truncate(string, int64) error {
	return errInjectedEIO
}

type writeAtFailTrackingFile struct {
	syncCalls int
}

func (f *writeAtFailTrackingFile) Write([]byte) (int, error)          { return 0, errInjectedEIO }
func (f *writeAtFailTrackingFile) WriteAt([]byte, int64) (int, error) { return 0, errInjectedEIO }
func (f *writeAtFailTrackingFile) Sync() error {
	f.syncCalls++
	return nil
}
func (f *writeAtFailTrackingFile) Close() error { return nil }

func TestRevertTxCommitRealOSFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tr := newOpTracker()
	if err := tr.loadFromDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := tr.begin("ins_os_1", "ensure", ids.New(ids.Operation)+".1", 1); err != nil {
		t.Fatal(err)
	}
	if err := tr.begin("ins_os_2", "ensure", ids.New(ids.Operation)+".1", 2); err != nil {
		t.Fatal(err)
	}

	walPath := filepath.Join(dir, opStateWALFileName)
	f, err := os.OpenFile(walPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	prevSize := st.Size()
	nextSeq := tr.walSeq + 1
	prepRaw, err := encodeWALDeltaFrameWithFlags(walFlagTxPrepared, walDeltaFrame{
		Epoch: tr.walEpoch,
		Seq:   nextSeq,
		Ops: []walDeltaOp{{
			InstanceID: "ins_os_uncommitted",
			Record:     &instanceOpRecord{MaxFenceSeq: 99, LastOpBase: "op_os"},
			TouchOrder: true,
		}},
	})
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	commitRaw, err := encodeWALTxCommitFrame(tr.walEpoch, nextSeq)
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	commitOff := prevSize + int64(len(prepRaw))
	if _, err := f.WriteAt(prepRaw, prevSize); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if _, err := f.WriteAt(commitRaw, commitOff); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}

	tr.mu.Lock()
	restored := tr.revertTxCommitLocked(blockTruncateOSWalFS{}, f, dir, walPath, prevSize, commitOff, tr.walEpoch, nextSeq)
	tr.mu.Unlock()
	if restored {
		t.Fatal("expected restored=false when Truncate is blocked")
	}

	raw, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(raw)) < commitOff+4 {
		t.Fatalf("unexpected wal size %d < %d", len(raw), commitOff+4)
	}
	if !bytes.Equal(raw[commitOff:commitOff+4], []byte{0xff, 0xff, 0xff, 0xff}) {
		t.Fatalf("real os.File WriteAt did not invalidate commit magic at %d: got %x", commitOff, raw[commitOff:commitOff+4])
	}

	_ = os.Remove(walAbortPath(walPath))
	reloaded := newOpTracker()
	if err := reloaded.loadFromDir(dir); err == nil || !reloaded.isCorrupted() {
		t.Fatalf("invalidated commit frame on real os.File must fail closed: err=%v corrupted=%v", err, reloaded.isCorrupted())
	}

	t.Run("failed_writeAt_does_not_sync_uninvalidated_commit_frame", func(t *testing.T) {
		fs := newCrashFS()
		fs.inject = func(_ int, _, _ string) error { return errInjectedEIO }
		tf := &writeAtFailTrackingFile{}
		tk := newOpTracker()
		tk.fs = fs
		tk.mu.Lock()
		_ = tk.revertTxCommitLocked(fs, tf, "/fail-sync", "/fail-sync/node-op-state.wal", 0, 100, 1, 1)
		tk.mu.Unlock()
		if tf.syncCalls != 0 {
			t.Fatalf("revertTxCommitLocked called Sync() %d times after failed WriteAt, want 0", tf.syncCalls)
		}
	})
}

func TestCrashFSFidelityOAppendAndTruncateZeroExtend(t *testing.T) {
	t.Parallel()

	fs := newCrashFS()
	f, err := fs.OpenFile("/fidelity.wal", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("x"), 0); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("crashFS WriteAt on O_APPEND file returned %v, want os.ErrInvalid", err)
	}
	_ = f.Close()

	if err := fs.Truncate("/fidelity.wal", 8); err != nil {
		t.Fatal(err)
	}
	got, err := fs.ReadFile("/fidelity.wal")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{'a', 'b', 'c', 0, 0, 0, 0, 0}
	if !bytes.Equal(got, want) {
		t.Fatalf("crashFS Truncate zero-extend = %x, want %x", got, want)
	}
}

func TestDeltaWALAbortMarkerProcessRestartThenPowerCutNoResurrection(t *testing.T) {
	t.Parallel()

	const dir = "/abort-restart-powercut"
	walPath := filepath.Join(dir, opStateWALFileName)
	abortPath := walAbortPath(walPath)
	sInit := makeModelState("op_base_1", 1, "")
	fs, tr := seedDeltaWALCrashFS(t, dir, "existing_checkpoint_with_wal", sInit)
	sOld := clonePersistedState(trackerSnapshot(tr))
	commitSeq := tr.walSeq + 1
	commitEpoch := tr.walEpoch
	if err := tr.begin("ins_mc", "stop", "op_aborted_b32.1", 5); err != nil {
		t.Fatal(err)
	}
	sNew := clonePersistedState(trackerSnapshot(tr))

	abortRaw, err := json.Marshal(walTxCommitMarker{Epoch: commitEpoch, Seq: commitSeq})
	if err != nil {
		t.Fatal(err)
	}
	af, err := fs.OpenFile(abortPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := af.Write(abortRaw); err != nil {
		t.Fatal(err)
	}
	if err := af.Sync(); err != nil {
		t.Fatal(err)
	}
	_ = af.Close()
	if err := fs.SyncDir(dir); err != nil {
		t.Fatal(err)
	}
	durableSeed := fs.powerCut()

	rec1FS := durableSeed.clone()
	sawTruncate := false
	rec1FS.inject = func(_ int, op, path string) error {
		if op == "Truncate" && path == walPath {
			sawTruncate = true
			return nil
		}
		if sawTruncate && op == "Sync" && path == walPath {
			return errInjectedEIO
		}
		return nil
	}
	r1 := newOpTracker()
	r1.fs = rec1FS
	if err := r1.loadFromDir(dir); err == nil {
		t.Fatal("expected Recovery 1 to fail when Sync after Truncate returns EIO")
	}
	if !sawTruncate {
		t.Fatal("Recovery 1 did not execute Truncate on WAL")
	}

	afterRec1Restart := rec1FS.processRestart()

	rec2TraceFS := afterRec1Restart.clone()
	r2Full := newOpTracker()
	r2Full.fs = rec2TraceFS
	if err := r2Full.loadFromDir(dir); err != nil {
		t.Fatalf("Recovery 2 baseline failed: %v", err)
	}
	if !statesEqual(trackerSnapshot(r2Full), sOld) {
		t.Fatal("Recovery 2 did not recover S_old")
	}
	if out, rerr := classifyRecovery(rec2TraceFS.powerCut(), dir, sOld, sNew); out != walOutcomeOld {
		t.Fatalf("PowerCut after Recovery 2 = %s (%v), want S_old (aborted tx resurrected!)", out, rerr)
	}

	rec2Steps := len(rec2TraceFS.trace)
	for cut := 0; cut <= rec2Steps; cut++ {
		r2FS := afterRec1Restart.clone()
		var snap *crashFS
		if cut == 0 {
			snap = r2FS.clone()
		}
		r2FS.inject = func(step int, _, _ string) error {
			if step == cut+1 && snap == nil {
				snap = r2FS.clone()
				return errInjectedEIO
			}
			if snap != nil {
				return errInjectedEIO
			}
			return nil
		}
		r2 := newOpTracker()
		r2.fs = r2FS
		_ = r2.loadFromDir(dir)
		if snap == nil {
			snap = r2FS.clone()
		}
		if out, rerr := classifyRecovery(snap.powerCut(), dir, sOld, sNew); out != walOutcomeOld {
			t.Fatalf("ProcessRestart->Recovery2(cut=%d/%d)->PowerCut = %s (%v), want S_old", cut, rec2Steps, out, rerr)
		}
	}
}

type legacy014bfbed6PersistedOpState struct {
	Instances         map[string]*instanceOpRecord `json:"instances,omitempty"`
	Order             []string                     `json:"order,omitempty"`
	DeletedTombstones map[string]deletedTombstone  `json:"deleted_tombstones,omitempty"`
	TombstoneOrder    []string                     `json:"tombstone_order,omitempty"`
}

func loadAs014bfbed6Binary(dir string) (legacy014bfbed6PersistedOpState, error) {
	raw, err := os.ReadFile(filepath.Join(dir, opStateFileName))
	if os.IsNotExist(err) {
		return legacy014bfbed6PersistedOpState{}, nil
	}
	if err != nil {
		return legacy014bfbed6PersistedOpState{}, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return legacy014bfbed6PersistedOpState{}, errors.New("top-level JSON value must be an object")
	}
	var st legacy014bfbed6PersistedOpState
	if err := json.Unmarshal(trimmed, &st); err != nil {
		return legacy014bfbed6PersistedOpState{}, err
	}
	return st, nil
}

func TestDeltaWALDowngradeTo014bfbed6FailsClosed(t *testing.T) {
	t.Parallel()

	t.Run("legacy_upgrade_active_wal_before_compaction_fails_closed_on_downgrade", func(t *testing.T) {
		dir := t.TempDir()
		op1 := ids.New(ids.Operation)
		legacy := `{
  "instances": {
    "ins_fence_keep": {
      "max_fence_seq": 42,
      "last_ensure_op_base": "` + op1 + `",
      "last_op_base": "` + op1 + `",
      "max_attempt_by_op": {"` + op1 + `": 1},
      "op_order": ["` + op1 + `"]
    }
  },
  "order": ["ins_fence_keep"]
}`
		if err := os.WriteFile(filepath.Join(dir, opStateFileName), []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}
		tr := newOpTracker()
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		op2 := ids.New(ids.Operation) + ".1"
		if err := tr.begin("ins_fence_keep", "stop", op2, 43); err != nil {
			t.Fatal(err)
		}
		if err := tr.record("ins_fence_keep", "stop", op2, 43, &tunnelv1.OperationResult{OperationId: op2, Ok: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, opStateWALFileName)); err != nil {
			t.Fatalf("expected active WAL before compaction: %v", err)
		}

		if st, err := loadAs014bfbed6Binary(dir); err == nil {
			t.Fatalf("014bfbed6 downgrade silently loaded state %+v instead of failing closed", st)
		}
	})

	t.Run("after_v2_checkpoint_compaction_fails_closed_on_downgrade", func(t *testing.T) {
		dir := t.TempDir()
		tr := newOpTracker()
		tr.walCompactMaxRecords = 2
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		for i := range 5 {
			op := ids.New(ids.Operation) + ".1"
			if err := tr.begin(fmt.Sprintf("ins_cmp_%d", i), "ensure", op, uint64(i+1)); err != nil { //nolint:gosec // small constant
				t.Fatal(err)
			}
		}
		if tr.walEpoch < 2 {
			t.Fatalf("expected compaction epoch >= 2, got %d", tr.walEpoch)
		}
		if st, err := loadAs014bfbed6Binary(dir); err == nil {
			t.Fatalf("014bfbed6 downgrade after compaction silently loaded state %+v instead of failing closed", st)
		}
	})

	t.Run("sentinel_without_v2_checkpoint_fails_closed_in_v2_reader", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, opStateFileName), opStateV2SentinelBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		tr := newOpTracker()
		if err := tr.loadFromDir(dir); err == nil || !tr.isCorrupted() {
			t.Fatalf("v2 sentinel without v2 checkpoint must fail closed: err=%v corrupted=%v", err, tr.isCorrupted())
		}
	})
}

func TestDeltaWALBootstrapCrashWindowRollbackThenReupgradePreservesLegacyUpdates(t *testing.T) {
	t.Parallel()

	const dir = "/bootstrap-window"
	legacyPath := filepath.Join(dir, opStateFileName)
	v2Path := filepath.Join(dir, opStateV2FileName)
	walPath := filepath.Join(dir, opStateWALFileName)

	opLegacy1 := ids.New(ids.Operation)
	opLegacy2 := ids.New(ids.Operation)
	opBootstrap := ids.New(ids.Operation)

	sLegacy := persistedOpState{
		Instances: map[string]*instanceOpRecord{
			"ins_leg": {
				MaxFenceSeq:      10,
				LastEnsureOpBase: opLegacy1,
				LastOpBase:       opLegacy1,
				MaxAttemptByOp:   map[string]int64{opLegacy1: 1},
				OpOrder:          []string{opLegacy1},
			},
		},
		Order:             []string{"ins_leg"},
		DeletedTombstones: map[string]deletedTombstone{},
	}
	sLegacyV2 := persistedOpState{
		Instances: map[string]*instanceOpRecord{
			"ins_leg": {
				MaxFenceSeq:      25,
				LastEnsureOpBase: opLegacy2,
				LastOpBase:       opLegacy2,
				MaxAttemptByOp:   map[string]int64{opLegacy1: 1, opLegacy2: 1},
				OpOrder:          []string{opLegacy1, opLegacy2},
			},
		},
		Order: []string{"ins_leg"},
		DeletedTombstones: map[string]deletedTombstone{
			"ins_tomb_downgrade": {
				MaxFenceSeq: 99,
				LastOpBase:  opLegacy2,
				LastAttempt: 1,
			},
		},
		TombstoneOrder: []string{"ins_tomb_downgrade"},
	}

	for _, crashKind := range []string{"PowerCut", "ProcessRestart"} {
		t.Run(crashKind, func(t *testing.T) {
			fs := seedCrashFS(t, dir, "existing_wal", sLegacy)
			tr := newOpTracker()
			tr.fs = fs
			if err := tr.loadFromDir(dir); err != nil {
				t.Fatalf("load legacy state: %v", err)
			}

			var captured *crashFS
			v2Renamed := false
			v2Synced := false
			fs.inject = func(_ int, op, path string) error {
				if op == "Rename" && strings.HasSuffix(path, "->"+v2Path) {
					v2Renamed = true
					return nil
				}
				if v2Renamed && !v2Synced && op == "SyncDir" {
					v2Synced = true
					return nil
				}
				if v2Synced {
					if captured == nil {
						captured = fs.clone()
					}
					return errInjectedEIO
				}
				return nil
			}

			if err := tr.begin("ins_leg", "stop", opBootstrap+".1", 11); err == nil {
				t.Fatal("expected bootstrap begin to fail when sentinel write is blocked")
			}
			if !v2Synced || captured == nil {
				t.Fatalf("test setup failed: v2Renamed=%v v2Synced=%v captured=%v", v2Renamed, v2Synced, captured != nil)
			}

			var crashedFS *crashFS
			if crashKind == "PowerCut" {
				crashedFS = captured.powerCut()
			} else {
				crashedFS = captured.processRestart()
			}

			if _, err := crashedFS.ReadFile(v2Path); err != nil {
				t.Fatalf("expected v2 checkpoint present in crash window: %v", err)
			}

			legacyBytes, err := crashedFS.ReadFile(legacyPath)
			if err != nil {
				t.Fatalf("legacy node-op-state.json missing in crash window: %v", err)
			}
			if isV2DowngradeSentinel(legacyBytes) {
				t.Fatal("sentinel should not have been written yet in crash window")
			}
			var decodedOld legacy014bfbed6PersistedOpState
			if err := json.Unmarshal(legacyBytes, &decodedOld); err != nil {
				t.Fatalf("downgraded 014bfbed6 could not decode legacy state in crash window: %v", err)
			}

			updatedLegacyRaw, err := json.Marshal(sLegacyV2)
			if err != nil {
				t.Fatal(err)
			}
			lf, err := crashedFS.OpenFile(legacyPath+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := lf.Write(updatedLegacyRaw); err != nil {
				t.Fatal(err)
			}
			if err := lf.Sync(); err != nil {
				t.Fatal(err)
			}
			_ = lf.Close()
			if err := crashedFS.Rename(legacyPath+".tmp", legacyPath); err != nil {
				t.Fatal(err)
			}
			if err := crashedFS.SyncDir(dir); err != nil {
				t.Fatal(err)
			}

			reupgraded := newOpTracker()
			reupgraded.fs = crashedFS.powerCut()
			if err := reupgraded.loadFromDir(dir); err != nil {
				t.Fatalf("re-upgrade loadFromDir failed: %v", err)
			}
			if reupgraded.isCorrupted() {
				t.Fatal("re-upgrade unexpectedly marked corrupted")
			}
			if !statesEqual(trackerSnapshot(reupgraded), sLegacyV2) {
				t.Fatalf("re-upgrade discarded downgraded 014bfbed6 updates! got=%+v want=%+v", trackerSnapshot(reupgraded), sLegacyV2)
			}
			if _, err := reupgraded.fs.ReadFile(v2Path); !os.IsNotExist(err) {
				t.Fatalf("stale interrupted v2 checkpoint was not removed: err=%v", err)
			}
		})
	}

	t.Run("non_sentinel_legacy_state_coexisting_with_wal_fails_closed", func(t *testing.T) {
		fs := seedCrashFS(t, dir, "existing_wal", sLegacy)
		f, err := fs.OpenFile(walPath, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := encodeWALFrame(walDeltaFrame{
			Epoch:           1,
			Seq:             1,
			ClearPendingIDs: []string{"ins_leg"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt(frame, 0); err != nil {
			t.Fatal(err)
		}
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if err := fs.SyncDir(dir); err != nil {
			t.Fatal(err)
		}

		tr := newOpTracker()
		tr.fs = fs
		if err := tr.loadFromDir(dir); err == nil || !tr.isCorrupted() {
			t.Fatalf("expected fail-closed when WAL coexists with non-sentinel legacy state: err=%v corrupted=%v", err, tr.isCorrupted())
		}
	})

	t.Run("missing_sentinel_with_v2_and_active_wal_fails_closed", func(t *testing.T) {
		tmpDir := t.TempDir()
		tr := newOpTracker()
		if err := tr.loadFromDir(tmpDir); err != nil {
			t.Fatal(err)
		}
		if err := tr.begin("ins_1", "ensure", ids.New(ids.Operation)+".1", 1); err != nil {
			t.Fatal(err)
		}
		if err := tr.begin("ins_2", "ensure", ids.New(ids.Operation)+".1", 2); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(tmpDir, opStateFileName)); err != nil {
			t.Fatal(err)
		}

		reloaded := newOpTracker()
		if err := reloaded.loadFromDir(tmpDir); err == nil || !reloaded.isCorrupted() {
			t.Fatalf("expected fail-closed when sentinel deleted while WAL active: err=%v corrupted=%v", err, reloaded.isCorrupted())
		}
	})
}

func loadAs014bfbed6FromFS(fs walFS, dir string) (persistedOpState, error) {
	raw, err := fs.ReadFile(filepath.Join(dir, opStateFileName))
	if os.IsNotExist(err) {
		return persistedOpState{
			Instances:         map[string]*instanceOpRecord{},
			DeletedTombstones: map[string]deletedTombstone{},
		}, nil
	}
	if err != nil {
		return persistedOpState{}, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return persistedOpState{}, errors.New("top-level JSON value must be an object")
	}
	var legacy legacy014bfbed6PersistedOpState
	if err := json.Unmarshal(trimmed, &legacy); err != nil {
		return persistedOpState{}, err
	}
	st := persistedOpState{
		Instances:         legacy.Instances,
		Order:             legacy.Order,
		DeletedTombstones: legacy.DeletedTombstones,
		TombstoneOrder:    legacy.TombstoneOrder,
	}
	if st.Instances == nil {
		st.Instances = map[string]*instanceOpRecord{}
	}
	if st.DeletedTombstones == nil {
		st.DeletedTombstones = map[string]deletedTombstone{}
	}
	if len(st.DeletedTombstones) > 0 && len(st.TombstoneOrder) == 0 {
		st.TombstoneOrder = sortTombstoneKeysOldestFirst(st.DeletedTombstones)
	}
	if err := validatePersistedOpStateWithCaps(&st, maxTrackedInstances, maxDeletedTombstones); err != nil {
		return persistedOpState{}, err
	}
	return st, nil
}

func TestDeltaWALCleanCloseDowngradeTo014bfbed6AndCrashMatrix(t *testing.T) {
	t.Parallel()

	t.Run("clean_close_materializes_flat_014bfbed6_state_and_cleanly_rebootstraps", func(t *testing.T) {
		dir := t.TempDir()
		prov := newIDAwareFake()
		prov.tokens["ins_live_1"] = "ctr-close-1"
		a := New(prov, "test", quiet)
		a.ops.maxInstances = 3
		a.ops.maxTombstones = 4
		if err := a.ops.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}

		op1, op2, op3, op4, op5 := ids.New(ids.Operation), ids.New(ids.Operation), ids.New(ids.Operation), ids.New(ids.Operation), ids.New(ids.Operation)
		if err := a.ops.begin("ins_del_evict", "ensure", op1+".1", 10); err != nil {
			t.Fatal(err)
		}
		delRes := &tunnelv1.OperationResult{OperationId: op2 + ".1", Ok: true}
		if err := a.ops.begin("ins_del_evict", "delete", op2+".1", 11); err != nil {
			t.Fatal(err)
		}
		if err := a.ops.record("ins_del_evict", "delete", op2+".1", 11, delRes); err != nil {
			t.Fatal(err)
		}
		a.ops.markDelivered("ins_del_evict", delRes)

		for idx, id := range []string{"ins_live_1", "ins_live_2", "ins_live_3"} {
			op := []string{op3, op4, op5}[idx] + ".1"
			fence := uint64(20 + idx) //nolint:gosec // small constant
			if err := a.ops.begin(id, "ensure", op, fence); err != nil {
				t.Fatal(err)
			}
			if idx == 0 {
				if err := a.ops.recordWithToken(id, "ensure", op, fence, &tunnelv1.OperationResult{OperationId: op, Ok: true}, "ctr-close-1"); err != nil {
					t.Fatal(err)
				}
			}
		}

		if _, hasTomb := a.ops.deletedTombstones["ins_del_evict"]; !hasTomb {
			t.Fatal("expected ins_del_evict tombstone before Close")
		}
		if _, err := os.Stat(filepath.Join(dir, opStateWALFileName)); err != nil {
			t.Fatalf("expected active WAL before Close: %v", err)
		}
		wantFinal := clonePersistedState(trackerSnapshot(a.ops))

		if err := a.Close(); err != nil {
			t.Fatalf("Agent.Close() failed: %v", err)
		}
		if err := a.Close(); err != nil {
			t.Fatalf("second Agent.Close() (idempotent) failed: %v", err)
		}

		for _, removed := range []string{opStateV2FileName, opStateV2FileName + ".tx", opStateWALFileName, opStateWALFileName + ".abort"} {
			if _, err := os.Stat(filepath.Join(dir, removed)); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed after clean Close, got err=%v", removed, err)
			}
		}
		rawFlat, err := os.ReadFile(filepath.Join(dir, opStateFileName))
		if err != nil {
			t.Fatalf("read flat node-op-state.json after Close: %v", err)
		}
		for _, forbidden := range []string{`"wal_epoch"`, `"wal_seq"`, `"format_version"`, `"sha256"`} {
			if bytes.Contains(rawFlat, []byte(forbidden)) {
				t.Fatalf("flat node-op-state.json after Close unexpectedly contains %s", forbidden)
			}
		}

		oldLoaded, err := loadAs014bfbed6FromFS(osWalFS{}, dir)
		if err != nil {
			t.Fatalf("014bfbed6 reader failed after clean Close: %v", err)
		}
		if !statesEqual(oldLoaded, wantFinal) {
			t.Fatalf("014bfbed6 reader state mismatch after clean Close!\ngot:  %+v\nwant: %+v", oldLoaded, wantFinal)
		}

		restarted := newOpTracker()
		restarted.maxInstances = 3
		restarted.maxTombstones = 4
		if err := restarted.loadFromDir(dir); err != nil {
			t.Fatalf("new binary loadFromDir after clean Close failed: %v", err)
		}
		if !statesEqual(trackerSnapshot(restarted), wantFinal) {
			t.Fatal("new binary state mismatch after clean Close")
		}
		opNext := ids.New(ids.Operation) + ".1"
		if err := restarted.begin("ins_live_2", "stop", opNext, 50); err != nil {
			t.Fatalf("re-bootstrap v2 after clean Close failed: %v", err)
		}
		if err := restarted.record("ins_live_2", "stop", opNext, 50, &tunnelv1.OperationResult{OperationId: opNext, Ok: true}); err != nil {
			t.Fatalf("delta append after re-bootstrap failed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, opStateV2FileName)); err != nil {
			t.Fatalf("expected v2 checkpoint after re-bootstrap: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, opStateWALFileName)); err != nil {
			t.Fatalf("expected delta WAL after re-bootstrap: %v", err)
		}
		if _, err := loadAs014bfbed6Binary(dir); err == nil {
			t.Fatal("014bfbed6 must fail closed again once v2 re-bootstrapped without Close")
		}
	})

	t.Run("crash_matrix_every_syscall_of_close_preserves_new_and_014bfbed6_safety", func(t *testing.T) {
		const dir = "/close-mc"
		seedCloseState := func(t *testing.T) (*crashFS, *opTracker, persistedOpState) {
			t.Helper()
			fs := newCrashFS()
			tr := newOpTracker()
			tr.fs = fs
			if err := tr.loadFromDir(dir); err != nil {
				t.Fatal(err)
			}
			op1 := ids.New(ids.Operation) + ".1"
			op2 := ids.New(ids.Operation) + ".1"
			if err := tr.begin("ins_c1", "ensure", op1, 1); err != nil {
				t.Fatal(err)
			}
			if err := tr.record("ins_c1", "ensure", op1, 1, &tunnelv1.OperationResult{OperationId: op1, Ok: true}); err != nil {
				t.Fatal(err)
			}
			if err := tr.begin("ins_c2", "stop", op2, 2); err != nil {
				t.Fatal(err)
			}
			sFinal := clonePersistedState(trackerSnapshot(tr))
			fs.trace = nil
			fs.step = 0
			return fs, tr, sFinal
		}

		baseFS, baseTr, sFinal := seedCloseState(t)
		if err := baseTr.Close(); err != nil {
			t.Fatalf("baseline Close failed: %v", err)
		}
		baseLoaded, err := loadAs014bfbed6FromFS(baseFS.powerCut(), dir)
		if err != nil {
			t.Fatalf("baseline Close 014bfbed6 PowerCut load failed: %v", err)
		}
		if !statesEqual(baseLoaded, sFinal) {
			t.Fatal("baseline Close 014bfbed6 PowerCut state mismatch")
		}
		trace := append([]crashSyscall(nil), baseFS.trace...)
		if len(trace) == 0 {
			t.Fatal("Close produced empty syscall trace")
		}

		for cutAfter := 0; cutAfter <= len(trace); cutAfter++ {
			fs, tr, want := seedCloseState(t)
			var captured *crashFS
			if cutAfter == 0 {
				captured = fs.clone()
			}
			fs.inject = func(step int, _, _ string) error {
				if step == cutAfter+1 && captured == nil {
					captured = fs.clone()
					return errInjectedEIO
				}
				if captured != nil {
					return errInjectedEIO
				}
				return nil
			}
			_ = tr.Close()
			if captured == nil {
				captured = fs.clone()
			}

			for _, rk := range []struct {
				label string
				next  *crashFS
			}{
				{"PowerCut", captured.powerCut()},
				{"ProcessRestart", captured.processRestart()},
			} {
				newRec := newOpTracker()
				newRec.fs = rk.next.clone()
				if err := newRec.loadFromDir(dir); err != nil || newRec.isCorrupted() {
					t.Fatalf("cut=%d/%d (%s): new binary recovery failed: err=%v corrupted=%v", cutAfter, len(trace), rk.label, err, newRec.isCorrupted())
				}
				if !statesEqual(trackerSnapshot(newRec), want) {
					t.Fatalf("cut=%d/%d (%s): new binary recovered wrong state", cutAfter, len(trace), rk.label)
				}

				oldSt, oldErr := loadAs014bfbed6FromFS(rk.next.clone(), dir)
				if oldErr == nil && !statesEqual(oldSt, want) {
					t.Fatalf("cut=%d/%d (%s): 014bfbed6 silently loaded stale/empty state instead of failing closed or matching S_final! got=%+v want=%+v",
						cutAfter, len(trace), rk.label, oldSt, want)
				}
			}
		}
	})

	t.Run("close_on_corrupted_tracker_is_noop_and_preserves_corrupt_files", func(t *testing.T) {
		dir := t.TempDir()
		corruptBytes := []byte("{corrupt-checkpoint")
		p := filepath.Join(dir, opStateFileName)
		if err := os.WriteFile(p, corruptBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		tr := newOpTracker()
		if err := tr.loadFromDir(dir); err == nil || !tr.isCorrupted() {
			t.Fatalf("expected corrupted tracker, got err=%v", err)
		}
		if err := tr.Close(); err != nil {
			t.Fatalf("Close on corrupted tracker returned error: %v", err)
		}
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, corruptBytes) {
			t.Fatal("Close on corrupted tracker modified corrupt file on disk")
		}
	})
}

func TestDeltaWALFreshBootstrapSentinelFailureBlocksDispatchAndPreservesSafety(t *testing.T) {
	t.Parallel()

	const dir = "/fresh-sentinel-fail"
	statePath := filepath.Join(dir, opStateFileName)
	sentinelTmp := statePath + ".sentinel.tmp"
	emptyState := persistedOpState{
		Instances:         map[string]*instanceOpRecord{},
		DeletedTombstones: map[string]deletedTombstone{},
	}

	type faultCase struct {
		name  string
		match func(op, path string, sentinelRenamed bool) bool
	}
	cases := []faultCase{
		{
			name: "sentinel_open",
			match: func(op, path string, _ bool) bool {
				return op == "OpenFile" && path == sentinelTmp
			},
		},
		{
			name: "sentinel_write",
			match: func(op, path string, _ bool) bool {
				return op == "Write" && path == sentinelTmp
			},
		},
		{
			name: "sentinel_sync",
			match: func(op, path string, _ bool) bool {
				return op == "Sync" && path == sentinelTmp
			},
		},
		{
			name: "sentinel_rename",
			match: func(op, path string, _ bool) bool {
				return op == "Rename" && strings.HasSuffix(path, "->"+statePath)
			},
		},
		{
			name: "sentinel_sync_dir",
			match: func(op, _ string, sentinelRenamed bool) bool {
				return sentinelRenamed && op == "SyncDir"
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := newCrashFS()
			f := newFake()
			h := newNodeHarness(t, f, "")
			h.a.ops.fs = fs
			if err := h.a.ops.loadFromDir(dir); err != nil {
				t.Fatalf("loadFromDir fresh dir: %v", err)
			}

			sentinelRenamed := false
			injected := false
			fs.inject = func(_ int, op, path string) error {
				if !injected && tc.match(op, path, sentinelRenamed) {
					injected = true
					return errInjectedEIO
				}
				if op == "Rename" && strings.HasSuffix(path, "->"+statePath) {
					sentinelRenamed = true
				}
				return nil
			}

			op1 := ids.New(ids.Operation) + ".1"
			res := h.run(ensureOp(op1, "ins_fresh_1", "", 1))

			if !injected {
				t.Fatalf("fault %s was not triggered", tc.name)
			}
			f.mu.Lock()
			gotCalls := len(f.calls)
			f.mu.Unlock()
			if gotCalls != 0 {
				t.Fatalf("fault %s dispatched provider Ensure despite sentinel failure (calls=%d)", tc.name, gotCalls)
			}
			if res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
				t.Fatalf("fault %s unexpected operation result: %+v", tc.name, res)
			}
			if len(h.a.ops.instances) != 0 {
				t.Fatalf("fault %s leaked in-memory mutation: %+v", tc.name, h.a.ops.instances)
			}

			for _, rk := range []struct {
				label string
				next  *crashFS
			}{
				{"PowerCut", fs.powerCut()},
				{"ProcessRestart", fs.processRestart()},
			} {
				v2Rec := newOpTracker()
				v2Rec.fs = rk.next.clone()
				if err := v2Rec.loadFromDir(dir); err != nil || v2Rec.isCorrupted() {
					t.Fatalf("fault %s (%s): v2 loadFromDir failed: err=%v corrupted=%v", tc.name, rk.label, err, v2Rec.isCorrupted())
				}
				if !statesEqual(trackerSnapshot(v2Rec), emptyState) {
					t.Fatalf("fault %s (%s): v2 silently committed unexecuted op: %+v", tc.name, rk.label, trackerSnapshot(v2Rec))
				}
				oldSt, oldErr := loadAs014bfbed6FromFS(rk.next.clone(), dir)
				if oldErr == nil && !statesEqual(oldSt, emptyState) {
					t.Fatalf("fault %s (%s): 014bfbed6 loaded unexpected state: %+v", tc.name, rk.label, oldSt)
				}
			}

			fs.inject = nil
			op2 := ids.New(ids.Operation) + ".1"
			res2 := h.run(ensureOp(op2, "ins_fresh_1", "", 2))
			f.mu.Lock()
			gotCalls2 := len(f.calls)
			f.mu.Unlock()
			if gotCalls2 != 1 {
				t.Fatalf("fault %s retry failed to dispatch provider Ensure (calls=%d)", tc.name, gotCalls2)
			}
			if !res2.GetOk() {
				t.Fatalf("fault %s retry result not ok: %+v", tc.name, res2)
			}
			for _, rk := range []struct {
				label string
				next  *crashFS
			}{
				{"PowerCut", fs.powerCut()},
				{"ProcessRestart", fs.processRestart()},
			} {
				if st, err := loadAs014bfbed6FromFS(rk.next.clone(), dir); err == nil {
					t.Fatalf("fault %s retry (%s): 014bfbed6 must fail closed once op committed, got %+v", tc.name, rk.label, st)
				}
				v2Rec := newOpTracker()
				v2Rec.fs = rk.next.clone()
				if err := v2Rec.loadFromDir(dir); err != nil || v2Rec.isCorrupted() {
					t.Fatalf("fault %s retry (%s): v2 recovery failed: err=%v", tc.name, rk.label, err)
				}
				if !statesEqual(trackerSnapshot(v2Rec), trackerSnapshot(h.a.ops)) {
					t.Fatalf("fault %s retry (%s): v2 recovery state mismatch", tc.name, rk.label)
				}
			}
		})
	}

	t.Run("bootstrapV2Locked_direct_propagates_sentinel_error_and_close_stays_noop", func(t *testing.T) {
		fs := newCrashFS()
		tr := newOpTracker()
		tr.fs = fs
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		tr.mu.Lock()
		op1 := ids.New(ids.Operation) + ".1"
		tr.instances["ins_direct"] = &instanceOpRecord{
			MaxFenceSeq:      1,
			LastEnsureOpBase: opBaseOf(op1),
			LastOpBase:       opBaseOf(op1),
			MaxAttemptByOp:   map[string]int64{opBaseOf(op1): 1},
			OpOrder:          []string{opBaseOf(op1)},
		}
		tr.orderList.appendID(&tr.order, "ins_direct")
		fs.inject = func(_ int, op, path string) error {
			if op == "OpenFile" && path == sentinelTmp {
				return errInjectedEIO
			}
			return nil
		}
		_, err := tr.bootstrapV2Locked(true)
		tr.mu.Unlock()
		if err == nil {
			t.Fatal("bootstrapV2Locked must propagate sentinel write error, got nil")
		}
		if !tr.isCorrupted() {
			t.Fatal("bootstrapV2Locked must latch corrupted=true on post-v2-commit sentinel failure")
		}
		fs.inject = nil
		if cerr := tr.Close(); cerr != nil {
			t.Fatalf("Close on corrupted tracker must be a safe no-op, got %v", cerr)
		}
		if !tr.isCorrupted() {
			t.Fatal("Close cleared corrupted flag")
		}
	})
}

func TestDeltaWALCloseOneShotFailureAndContinuationMatrix(t *testing.T) {
	t.Parallel()

	const dir = "/close-oneshot"
	v2Path := filepath.Join(dir, opStateV2FileName)
	walPath := filepath.Join(dir, opStateWALFileName)

	seedActiveWAL := func(t *testing.T) (*crashFS, *opTracker, persistedOpState) {
		t.Helper()
		fs := newCrashFS()
		tr := newOpTracker()
		tr.fs = fs
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		op1 := ids.New(ids.Operation) + ".1"
		op2 := ids.New(ids.Operation) + ".1"
		if err := tr.begin("ins_os_1", "ensure", op1, 10); err != nil {
			t.Fatal(err)
		}
		if err := tr.record("ins_os_1", "ensure", op1, 10, &tunnelv1.OperationResult{OperationId: op1, Ok: true}); err != nil {
			t.Fatal(err)
		}
		if err := tr.begin("ins_os_2", "stop", op2, 11); err != nil {
			t.Fatal(err)
		}
		want := clonePersistedState(trackerSnapshot(tr))
		fs.trace = nil
		fs.step = 0
		return fs, tr, want
	}

	assertBothReadersMatch := func(t *testing.T, label string, fs *crashFS, want persistedOpState) {
		t.Helper()
		for _, rk := range []struct {
			kind string
			next *crashFS
		}{
			{"PowerCut", fs.powerCut()},
			{"ProcessRestart", fs.processRestart()},
		} {
			v2Rec := newOpTracker()
			v2Rec.fs = rk.next.clone()
			if err := v2Rec.loadFromDir(dir); err != nil || v2Rec.isCorrupted() {
				t.Fatalf("%s (%s): v2 loadFromDir failed: err=%v corrupted=%v", label, rk.kind, err, v2Rec.isCorrupted())
			}
			if !statesEqual(trackerSnapshot(v2Rec), want) {
				t.Fatalf("%s (%s): v2 state mismatch", label, rk.kind)
			}
			oldSt, oldErr := loadAs014bfbed6FromFS(rk.next.clone(), dir)
			if oldErr != nil {
				t.Fatalf("%s (%s): 014bfbed6 load failed: %v", label, rk.kind, oldErr)
			}
			if !statesEqual(oldSt, want) {
				t.Fatalf("%s (%s): 014bfbed6 state mismatch", label, rk.kind)
			}
		}
	}

	assertV2ActiveAndOldFailsClosed := func(t *testing.T, label string, fs *crashFS, want persistedOpState) {
		t.Helper()
		for _, rk := range []struct {
			kind string
			next *crashFS
		}{
			{"PowerCut", fs.powerCut()},
			{"ProcessRestart", fs.processRestart()},
		} {
			v2Rec := newOpTracker()
			v2Rec.fs = rk.next.clone()
			if err := v2Rec.loadFromDir(dir); err != nil || v2Rec.isCorrupted() {
				t.Fatalf("%s (%s): v2 loadFromDir failed: err=%v corrupted=%v", label, rk.kind, err, v2Rec.isCorrupted())
			}
			if !statesEqual(trackerSnapshot(v2Rec), want) {
				t.Fatalf("%s (%s): v2 state mismatch", label, rk.kind)
			}
			if oldSt, oldErr := loadAs014bfbed6FromFS(rk.next.clone(), dir); oldErr == nil {
				t.Fatalf("%s (%s): 014bfbed6 must fail closed while v2 active, got %+v", label, rk.kind, oldSt)
			}
		}
	}

	baseFS, baseTr, baseWant := seedActiveWAL(t)
	if err := baseTr.Close(); err != nil {
		t.Fatalf("baseline Close failed: %v", err)
	}
	trace := append([]crashSyscall(nil), baseFS.trace...)
	if len(trace) == 0 {
		t.Fatal("baseline Close produced empty trace")
	}
	assertBothReadersMatch(t, "baseline_close", baseFS, baseWant)

	t.Run("scenario1_oneshot_eio_during_close_then_second_close", func(t *testing.T) {
		failedCloseCount := 0
		for failStep := 1; failStep <= len(trace); failStep++ {
			fs, tr, want := seedActiveWAL(t)
			fired := false
			fs.inject = func(step int, _, _ string) error {
				if step == failStep && !fired {
					fired = true
					return errInjectedEIO
				}
				return nil
			}
			err := tr.Close()
			if !fired {
				t.Fatalf("step %d (%s %s): one-shot EIO did not fire", failStep, trace[failStep-1].op, trace[failStep-1].path)
			}
			fs.inject = nil

			if tr.isCorrupted() {
				if err == nil {
					t.Fatalf("step %d: corrupted tracker returned nil Close error", failStep)
				}
				if cerr := tr.Close(); cerr != nil {
					t.Fatalf("step %d: second Close on corrupted tracker returned error: %v", failStep, cerr)
				}
				assertV2ActiveAndOldFailsClosed(t, fmt.Sprintf("step%d_corrupted", failStep), fs, want)
				continue
			}

			if err != nil {
				failedCloseCount++
			}
			if cerr := tr.Close(); cerr != nil {
				t.Fatalf("step %d (%s %s): second Close failed: %v", failStep, trace[failStep-1].op, trace[failStep-1].path, cerr)
			}
			if tr.walEpoch != 0 || tr.closeDirSyncPending {
				t.Fatalf("step %d: residual state after second Close: walEpoch=%d closeDirSyncPending=%v", failStep, tr.walEpoch, tr.closeDirSyncPending)
			}
			for _, rem := range []string{v2Path, v2Path + ".tx", walPath, walAbortPath(walPath)} {
				if _, rerr := fs.ReadFile(rem); !os.IsNotExist(rerr) {
					t.Fatalf("step %d: artifact %s still present after second Close: %v", failStep, rem, rerr)
				}
			}
			assertBothReadersMatch(t, fmt.Sprintf("step%d_second_close", failStep), fs, want)
		}
		if failedCloseCount == 0 {
			t.Fatal("expected at least one non-corrupting Close error in one-shot EIO sweep")
		}
	})

	t.Run("scenario2_oneshot_eio_during_close_then_same_tracker_mutation", func(t *testing.T) {
		for failStep := 1; failStep <= len(trace); failStep++ {
			fs, tr, want := seedActiveWAL(t)
			fired := false
			fs.inject = func(step int, _, _ string) error {
				if step == failStep && !fired {
					fired = true
					return errInjectedEIO
				}
				return nil
			}
			_ = tr.Close()
			if !fired {
				t.Fatalf("step %d: one-shot EIO did not fire", failStep)
			}
			fs.inject = nil

			opNext := ids.New(ids.Operation) + ".1"
			if tr.isCorrupted() {
				if berr := tr.begin("ins_os_after", "ensure", opNext, 20); berr == nil {
					t.Fatalf("step %d: corrupted tracker accepted mutation", failStep)
				}
				assertV2ActiveAndOldFailsClosed(t, fmt.Sprintf("step%d_mut_corrupted", failStep), fs, want)
				continue
			}

			if berr := tr.begin("ins_os_after", "ensure", opNext, 20); berr != nil {
				t.Fatalf("step %d (%s %s): continuation begin failed: %v", failStep, trace[failStep-1].op, trace[failStep-1].path, berr)
			}
			if rerr := tr.record("ins_os_after", "ensure", opNext, 20, &tunnelv1.OperationResult{OperationId: opNext, Ok: true}); rerr != nil {
				t.Fatalf("step %d: continuation record failed: %v", failStep, rerr)
			}
			wantAfter := clonePersistedState(trackerSnapshot(tr))
			assertV2ActiveAndOldFailsClosed(t, fmt.Sprintf("step%d_mut_ok", failStep), fs, wantAfter)
		}
	})

	t.Run("scenario3_successful_close_then_same_tracker_mutation_and_reclose", func(t *testing.T) {
		fs, tr, want := seedActiveWAL(t)
		if err := tr.Close(); err != nil {
			t.Fatalf("first Close failed: %v", err)
		}
		if tr.walEpoch != 0 || tr.v2Active || tr.v2SentinelWritten || tr.closeDirSyncPending {
			t.Fatalf("unexpected tracker state after Close: epoch=%d v2=%v sentinel=%v pendingSync=%v",
				tr.walEpoch, tr.v2Active, tr.v2SentinelWritten, tr.closeDirSyncPending)
		}
		assertBothReadersMatch(t, "after_first_close", fs, want)

		opNext := ids.New(ids.Operation) + ".1"
		if err := tr.begin("ins_os_reopen", "ensure", opNext, 30); err != nil {
			t.Fatalf("same-tracker begin after Close failed: %v", err)
		}
		if err := tr.record("ins_os_reopen", "ensure", opNext, 30, &tunnelv1.OperationResult{OperationId: opNext, Ok: true}); err != nil {
			t.Fatalf("same-tracker record after Close failed: %v", err)
		}
		if tr.walEpoch != 1 || !tr.v2Active || !tr.v2SentinelWritten {
			t.Fatalf("expected clean v2 re-bootstrap at epoch 1: epoch=%d v2=%v sentinel=%v", tr.walEpoch, tr.v2Active, tr.v2SentinelWritten)
		}
		wantAfter := clonePersistedState(trackerSnapshot(tr))
		assertV2ActiveAndOldFailsClosed(t, "after_same_tracker_rebootstrap", fs, wantAfter)

		if err := tr.Close(); err != nil {
			t.Fatalf("second Close after re-bootstrap failed: %v", err)
		}
		if tr.walEpoch != 0 || tr.closeDirSyncPending {
			t.Fatalf("unexpected state after second Close: epoch=%d pendingSync=%v", tr.walEpoch, tr.closeDirSyncPending)
		}
		assertBothReadersMatch(t, "after_second_close", fs, wantAfter)
	})

	t.Run("scenario4_v2_only_checkpoint_no_wal_and_interrupted_bootstrap", func(t *testing.T) {
		fs, tr, want := seedActiveWAL(t)
		tr.mu.Lock()
		if err := tr.compactLocked(); err != nil {
			tr.mu.Unlock()
			t.Fatalf("compactLocked failed: %v", err)
		}
		tr.mu.Unlock()
		if _, err := fs.ReadFile(walPath); !os.IsNotExist(err) {
			t.Fatalf("expected WAL removed after compaction, got err=%v", err)
		}
		if err := tr.Close(); err != nil {
			t.Fatalf("Close on v2-only checkpoint failed: %v", err)
		}
		if tr.walEpoch != 0 || tr.closeDirSyncPending {
			t.Fatalf("unexpected state after v2-only Close: epoch=%d pendingSync=%v", tr.walEpoch, tr.closeDirSyncPending)
		}
		assertBothReadersMatch(t, "v2_only_close", fs, want)

		seedInterruptedBootstrap := func(t *testing.T) (*crashFS, *opTracker, persistedOpState) {
			t.Helper()
			ifs := newCrashFS()
			itr := newOpTracker()
			itr.fs = ifs
			if err := itr.loadFromDir(dir); err != nil {
				t.Fatal(err)
			}
			sentinelTmp := filepath.Join(dir, opStateFileName) + ".sentinel.tmp"
			ifs.inject = func(_ int, op, path string) error {
				if op == "OpenFile" && path == sentinelTmp {
					return errInjectedEIO
				}
				return nil
			}
			if err := itr.begin("ins_ib", "ensure", ids.New(ids.Operation)+".1", 1); err == nil {
				t.Fatal("expected interrupted bootstrap begin to fail")
			}
			ifs.inject = nil

			recFS := ifs.powerCut()
			rec := newOpTracker()
			rec.fs = recFS
			if err := rec.loadFromDir(dir); err != nil || rec.isCorrupted() {
				t.Fatalf("recover interrupted bootstrap: err=%v corrupted=%v", err, rec.isCorrupted())
			}
			if !rec.v2Active || rec.v2SentinelWritten {
				t.Fatalf("expected v2Active=true v2SentinelWritten=false, got v2=%v sentinel=%v", rec.v2Active, rec.v2SentinelWritten)
			}
			return recFS, rec, clonePersistedState(trackerSnapshot(rec))
		}

		ibFS1, ibTr1, ibWant1 := seedInterruptedBootstrap(t)
		if err := ibTr1.Close(); err != nil {
			t.Fatalf("Close on recovered interrupted bootstrap failed: %v", err)
		}
		assertBothReadersMatch(t, "interrupted_bootstrap_close", ibFS1, ibWant1)

		ibFS2, ibTr2, _ := seedInterruptedBootstrap(t)
		opIB := ids.New(ids.Operation) + ".1"
		if err := ibTr2.begin("ins_ib_ok", "ensure", opIB, 2); err != nil {
			t.Fatalf("mutation on recovered interrupted bootstrap failed: %v", err)
		}
		assertV2ActiveAndOldFailsClosed(t, "interrupted_bootstrap_mut", ibFS2, clonePersistedState(trackerSnapshot(ibTr2)))
	})

	t.Run("scenario5_final_dir_sync_failure_after_v2_removal", func(t *testing.T) {
		runFinalSyncFail := func(t *testing.T) (*crashFS, *opTracker, persistedOpState) {
			t.Helper()
			fs, tr, want := seedActiveWAL(t)
			v2Removed := false
			fired := false
			fs.inject = func(_ int, op, path string) error {
				if op == "Remove" && path == v2Path {
					v2Removed = true
					return nil
				}
				if v2Removed && !fired && op == "SyncDir" {
					fired = true
					return errInjectedEIO
				}
				return nil
			}
			if err := tr.Close(); err == nil {
				t.Fatal("expected Close error on final SyncDir failure")
			}
			if !v2Removed || !fired {
				t.Fatalf("setup failed: v2Removed=%v fired=%v", v2Removed, fired)
			}
			if tr.walEpoch != 0 {
				t.Fatalf("walEpoch must reset to 0 after v2 removal even if final SyncDir fails, got %d", tr.walEpoch)
			}
			if !tr.closeDirSyncPending {
				t.Fatal("closeDirSyncPending must be true after final SyncDir failure")
			}
			fs.inject = nil
			return fs, tr, want
		}

		fsRetry, trRetry, wantRetry := runFinalSyncFail(t)
		if err := trRetry.Close(); err != nil {
			t.Fatalf("retry Close after final SyncDir failure failed: %v", err)
		}
		if trRetry.walEpoch != 0 || trRetry.closeDirSyncPending {
			t.Fatalf("unexpected residual state after retry Close: epoch=%d pendingSync=%v", trRetry.walEpoch, trRetry.closeDirSyncPending)
		}
		pcRetry := fsRetry.powerCut()
		if _, err := pcRetry.ReadFile(v2Path); !os.IsNotExist(err) {
			t.Fatalf("expected v2 checkpoint durably removed after retry Close PowerCut, got err=%v", err)
		}
		assertBothReadersMatch(t, "final_sync_fail_retry_close", fsRetry, wantRetry)

		fsMut, trMut, _ := runFinalSyncFail(t)
		opAfter := ids.New(ids.Operation) + ".1"
		if err := trMut.begin("ins_after_finalsync", "ensure", opAfter, 40); err != nil {
			t.Fatalf("mutation after final SyncDir failure failed: %v", err)
		}
		if err := trMut.record("ins_after_finalsync", "ensure", opAfter, 40, &tunnelv1.OperationResult{OperationId: opAfter, Ok: true}); err != nil {
			t.Fatalf("record after final SyncDir failure failed: %v", err)
		}
		if trMut.walEpoch != 1 || trMut.closeDirSyncPending {
			t.Fatalf("expected clean re-bootstrap at epoch 1 without pending sync: epoch=%d pendingSync=%v", trMut.walEpoch, trMut.closeDirSyncPending)
		}
		assertV2ActiveAndOldFailsClosed(t, "final_sync_fail_then_mut", fsMut, clonePersistedState(trackerSnapshot(trMut)))
	})
}
