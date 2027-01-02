package nodeagent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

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

		for cutAfter := 0; cutAfter <= len(trace); cutAfter++ {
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
			out, rerr := classifyRecovery(captured.powerCut(), dir, sOld, sNew)
			totalPowerCuts++
			if out == walOutcomeTorn || out == walOutcomeCorrupted {
				t.Fatalf("%s power-cut after step %d/%d = %s (%v)", mode, cutAfter, len(trace), out, rerr)
			}
			if cutAfter == 0 && out != walOutcomeOld {
				t.Fatalf("%s power-cut at step 0 = %s, want S_old", mode, out)
			}
			if cutAfter == len(trace) && out != walOutcomeNew {
				t.Fatalf("%s power-cut at step %d = %s, want S_new", mode, cutAfter, out)
			}
		}

		for failAt := 1; failAt <= len(trace); failAt++ {
			for _, burst := range []int{1, 2, 3, 1000} {
				fs, tr := seedDeltaWALCrashFS(t, dir, mode, sInit)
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
					t.Fatalf("%s EIO(step=%d %s, burst=%d) PowerCut = TORN: %v", mode, failAt, trace[failAt-1].op, burst, pcErr)
				}
				if berr == nil {
					if pcOut != walOutcomeNew {
						t.Fatalf("%s EIO(step=%d %s, burst=%d) returned nil but PowerCut = %s, want S_new",
							mode, failAt, trace[failAt-1].op, burst, pcOut)
					}
				} else {
					if pcOut == walOutcomeNew {
						t.Fatalf("%s SILENT COMMIT on PowerCut! EIO(step=%d %s, burst=%d) err=%v corrupted=%v",
							mode, failAt, trace[failAt-1].op, burst, berr, tr.corrupted)
					}
					if !tr.corrupted && pcOut != walOutcomeOld {
						t.Fatalf("%s EIO(step=%d %s, burst=%d) non-corrupted err=%v PowerCut = %s, want S_old",
							mode, failAt, trace[failAt-1].op, burst, berr, pcOut)
					}
				}

				if burst <= 3 {
					prOut, prErr := classifyRecovery(fs.processRestart(), dir, sOld, sNew)
					if prOut == walOutcomeTorn {
						t.Fatalf("%s EIO(step=%d %s, burst=%d) ProcessRestart = TORN: %v", mode, failAt, trace[failAt-1].op, burst, prErr)
					}
					if berr == nil {
						if prOut != walOutcomeNew {
							t.Fatalf("%s EIO(step=%d %s, burst=%d) returned nil but ProcessRestart = %s, want S_new",
								mode, failAt, trace[failAt-1].op, burst, prOut)
						}
					} else {
						if prOut == walOutcomeNew {
							t.Fatalf("%s SILENT COMMIT on ProcessRestart! EIO(step=%d %s, burst=%d) err=%v corrupted=%v",
								mode, failAt, trace[failAt-1].op, burst, berr, tr.corrupted)
						}
						if !tr.corrupted && prOut != walOutcomeOld {
							t.Fatalf("%s EIO(step=%d %s, burst=%d) non-corrupted err=%v ProcessRestart = %s, want S_old",
								mode, failAt, trace[failAt-1].op, burst, berr, prOut)
						}
					}
				}
			}
		}
	}

	t.Logf("Delta WAL Crash-FS model checker passed: power_cut_states=%d eio_states=%d (0 torn states, 0 silent commits)", totalPowerCuts, totalEIOs)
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

	stateBytes, err := os.ReadFile(filepath.Join(baseDir, opStateFileName))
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
		if err := os.WriteFile(filepath.Join(dir, opStateFileName), stateBytes, 0o600); err != nil {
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
	if err := os.WriteFile(filepath.Join(dirZero, opStateFileName), stateBytes, 0o600); err != nil {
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

	buildThreeFrameDir := func(t *testing.T) (string, []byte, []byte, [3]int) {
		t.Helper()
		dir := t.TempDir()
		tr := newOpTracker()
		if err := tr.loadFromDir(dir); err != nil {
			t.Fatal(err)
		}
		if err := tr.begin("ins_0", "ensure", ids.New(ids.Operation)+".1", 1); err != nil {
			t.Fatal(err)
		}
		var offsets [3]int
		for i := range 3 {
			walNow, _ := os.ReadFile(filepath.Join(dir, opStateWALFileName))
			offsets[i] = len(walNow)
			if err := tr.begin(fmt.Sprintf("ins_%d", i+1), "ensure", ids.New(ids.Operation)+".1", uint64(i+2)); err != nil { //nolint:gosec // small constant
				t.Fatal(err)
			}
		}
		ckpt, err := os.ReadFile(filepath.Join(dir, opStateFileName))
		if err != nil {
			t.Fatal(err)
		}
		walRaw, err := os.ReadFile(filepath.Join(dir, opStateWALFileName))
		if err != nil {
			t.Fatal(err)
		}
		return dir, ckpt, walRaw, offsets
	}

	_, baseCkpt, baseWAL, offsets := buildThreeFrameDir(t)

	encodeRaw := func(frame walDeltaFrame) []byte {
		b, err := encodeWALFrame(frame)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	cases := []struct {
		name      string
		ckpt      []byte
		wal       []byte
		omitCkpt  bool
		expectErr bool
	}{
		{
			name: "mid_log_frame1_payload_bitflip",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[offsets[0]+walFrameHeaderSize+5] ^= 0x01
				return b
			}(),
			expectErr: true,
		},
		{
			name: "mid_log_frame2_crc_bitflip",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[offsets[1]+8] ^= 0x80
				return b
			}(),
			expectErr: true,
		},
		{
			name: "last_frame_payload_bitflip",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[len(b)-2] ^= 0x04
				return b
			}(),
			expectErr: true,
		},
		{
			name: "mid_log_bad_magic",
			ckpt: baseCkpt,
			wal: func() []byte {
				b := append([]byte(nil), baseWAL...)
				b[offsets[1]] = 'X'
				return b
			}(),
			expectErr: true,
		},
		{
			name:      "offset0_garbage",
			ckpt:      baseCkpt,
			wal:       []byte("not-a-valid-wal"),
			expectErr: true,
		},
		{
			name:      "short_garbage_tail",
			ckpt:      baseCkpt,
			wal:       append(append([]byte(nil), baseWAL...), []byte("BAD!")...),
			expectErr: true,
		},
		{
			name:      "zero_length_partial_header",
			ckpt:      baseCkpt,
			wal:       append(append([]byte(nil), baseWAL...), 'O', 'G', 'W', '1', 0, 0, 0, 0),
			expectErr: true,
		},
		{
			name:      "oversize_length_partial_header",
			ckpt:      baseCkpt,
			wal:       append(append([]byte(nil), baseWAL...), 'O', 'G', 'W', '1', 0xff, 0xff, 0xff, 0xff),
			expectErr: true,
		},
		{
			name: "valid_crc_invalid_json",
			ckpt: baseCkpt,
			wal: func() []byte {
				payload := []byte("not-json-object")
				buf := make([]byte, walFrameHeaderSize+len(payload))
				copy(buf[0:4], walFrameMagic[:])
				binary.LittleEndian.PutUint32(buf[4:8], uint32(len(payload))) //nolint:gosec // small constant
				binary.LittleEndian.PutUint32(buf[8:12], walFrameCRC(buf[0:8], payload))
				copy(buf[walFrameHeaderSize:], payload)
				return append(append([]byte(nil), baseWAL...), buf...)
			}(),
			expectErr: true,
		},
		{
			name: "sequence_gap",
			ckpt: baseCkpt,
			wal: append(append([]byte(nil), baseWAL...), encodeRaw(walDeltaFrame{
				Epoch:           1,
				Seq:             99,
				ClearPendingIDs: []string{"ins_0"},
			})...),
			expectErr: true,
		},
		{
			name: "future_epoch",
			ckpt: baseCkpt,
			wal: encodeRaw(walDeltaFrame{
				Epoch:           5,
				Seq:             1,
				ClearPendingIDs: []string{"ins_0"},
			}),
			expectErr: true,
		},
		{
			name: "epoch_regression_mid_log",
			ckpt: baseCkpt,
			wal: append(append([]byte(nil), baseWAL...), encodeRaw(walDeltaFrame{
				Epoch:           0,
				Seq:             4,
				ClearPendingIDs: []string{"ins_0"},
			})...),
			expectErr: true,
		},
		{
			name:     "missing_checkpoint_with_nonzero_epoch",
			omitCkpt: true,
			wal: encodeRaw(walDeltaFrame{
				Epoch:           1,
				Seq:             1,
				ClearPendingIDs: []string{"ins_0"},
			}),
			expectErr: true,
		},
		{
			name:      "corrupted_checkpoint_with_valid_wal",
			ckpt:      []byte("{broken-checkpoint"),
			wal:       baseWAL,
			expectErr: true,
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
			expectErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if !tc.omitCkpt {
				if err := os.WriteFile(filepath.Join(dir, opStateFileName), tc.ckpt, 0o600); err != nil {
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
			if tc.expectErr && (err == nil || !tr.isCorrupted()) {
				t.Fatalf("%s: expected fail-closed error, got err=%v corrupted=%v", tc.name, err, tr.isCorrupted())
			}
			if tc.wal != nil {
				gotWAL, rerr := os.ReadFile(filepath.Join(dir, opStateWALFileName))
				if rerr != nil || string(gotWAL) != string(tc.wal) {
					t.Fatalf("%s: corrupted WAL file was altered on disk", tc.name)
				}
			}
		})
	}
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
			t.Fatalf("delta append on legacy checkpoint: %v", err)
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
		if got := cfs.syncCalls.Load(); got != 3 {
			t.Fatalf("HandleControl(Ensure) syncCalls = %d, want 3 (begin + coalesced record/token + markDelivered)", got)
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
