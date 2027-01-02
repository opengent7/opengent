package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var errInjectedEIO = errors.New("injected EIO")

type crashSyscall struct {
	step int
	op   string
	path string
}

type crashFS struct {
	nextInode int

	volatileDir    map[string]int
	volatileInodes map[int][]byte

	durableDir    map[string]int
	durableInodes map[int][]byte

	step  int
	trace []crashSyscall

	inject          func(step int, op, path string) error
	dirtyOnWriteErr bool
}

func newCrashFS() *crashFS {
	return &crashFS{
		nextInode:      1,
		volatileDir:    map[string]int{},
		volatileInodes: map[int][]byte{},
		durableDir:     map[string]int{},
		durableInodes:  map[int][]byte{},
	}
}

func cloneIntMap(m map[string]int) map[string]int {
	cp := make(map[string]int, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

func cloneInodes(m map[int][]byte) map[int][]byte {
	cp := make(map[int][]byte, len(m))
	for k, v := range m {
		cp[k] = append([]byte(nil), v...)
	}
	return cp
}

func (fs *crashFS) clone() *crashFS {
	return &crashFS{
		nextInode:      fs.nextInode,
		volatileDir:    cloneIntMap(fs.volatileDir),
		volatileInodes: cloneInodes(fs.volatileInodes),
		durableDir:     cloneIntMap(fs.durableDir),
		durableInodes:  cloneInodes(fs.durableInodes),
	}
}

func (fs *crashFS) powerCut() *crashFS {
	return &crashFS{
		nextInode:      fs.nextInode,
		volatileDir:    cloneIntMap(fs.durableDir),
		volatileInodes: cloneInodes(fs.durableInodes),
		durableDir:     cloneIntMap(fs.durableDir),
		durableInodes:  cloneInodes(fs.durableInodes),
	}
}

func (fs *crashFS) processRestart() *crashFS {
	return fs.clone()
}

func (fs *crashFS) asyncFlushFile(path string) {
	if ino, ok := fs.volatileDir[path]; ok {
		if data, exists := fs.volatileInodes[ino]; exists {
			fs.durableInodes[ino] = append([]byte(nil), data...)
		}
	}
}

func (fs *crashFS) recordStep(op, path string) error {
	fs.step++
	fs.trace = append(fs.trace, crashSyscall{step: fs.step, op: op, path: path})
	if fs.inject != nil {
		return fs.inject(fs.step, op, path)
	}
	return nil
}

func (fs *crashFS) ReadFile(name string) ([]byte, error) {
	if err := fs.recordStep("ReadFile", name); err != nil {
		return nil, err
	}
	ino, ok := fs.volatileDir[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	data, ok := fs.volatileInodes[ino]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), data...), nil
}

func (fs *crashFS) OpenFile(name string, flag int, _ os.FileMode) (walFile, error) {
	if err := fs.recordStep("OpenFile", name); err != nil {
		return nil, err
	}
	ino, exists := fs.volatileDir[name]
	if !exists {
		if flag&os.O_CREATE == 0 {
			return nil, os.ErrNotExist
		}
		ino = fs.nextInode
		fs.nextInode++
		fs.volatileDir[name] = ino
		fs.volatileInodes[ino] = nil
	} else if flag&os.O_TRUNC != 0 {
		fs.volatileInodes[ino] = nil
	}
	return &crashFile{fs: fs, path: name, inode: ino, flag: flag}, nil
}

func (fs *crashFS) Rename(oldpath, newpath string) error {
	if err := fs.recordStep("Rename", oldpath+"->"+newpath); err != nil {
		return err
	}
	ino, ok := fs.volatileDir[oldpath]
	if !ok {
		return os.ErrNotExist
	}
	fs.volatileDir[newpath] = ino
	delete(fs.volatileDir, oldpath)
	return nil
}

func (fs *crashFS) Remove(name string) error {
	if err := fs.recordStep("Remove", name); err != nil {
		return err
	}
	if _, ok := fs.volatileDir[name]; !ok {
		return os.ErrNotExist
	}
	delete(fs.volatileDir, name)
	return nil
}

func (fs *crashFS) Truncate(name string, size int64) error {
	if err := fs.recordStep("Truncate", name); err != nil {
		return err
	}
	ino, ok := fs.volatileDir[name]
	if !ok {
		return os.ErrNotExist
	}
	cur := fs.volatileInodes[ino]
	if size <= 0 {
		fs.volatileInodes[ino] = nil
	} else if int(size) < len(cur) {
		fs.volatileInodes[ino] = append([]byte(nil), cur[:size]...)
	} else if int(size) > len(cur) {
		grown := make([]byte, int(size))
		copy(grown, cur)
		fs.volatileInodes[ino] = grown
	}
	return nil
}

func (fs *crashFS) MkdirAll(path string, _ os.FileMode) error {
	return fs.recordStep("MkdirAll", path)
}

func (fs *crashFS) SyncDir(dir string) error {
	if err := fs.recordStep("SyncDir", dir); err != nil {
		return err
	}
	fs.durableDir = cloneIntMap(fs.volatileDir)
	return nil
}

type crashFile struct {
	fs     *crashFS
	path   string
	inode  int
	flag   int
	closed bool
}

func (f *crashFile) FileSize() (int64, error) {
	if f.closed {
		return 0, os.ErrClosed
	}
	return int64(len(f.fs.volatileInodes[f.inode])), nil
}

func (f *crashFile) Write(p []byte) (int, error) {
	err := f.fs.recordStep("Write", f.path)
	if f.closed {
		return 0, os.ErrClosed
	}
	if err != nil {
		if f.fs.dirtyOnWriteErr {
			f.fs.volatileInodes[f.inode] = append(f.fs.volatileInodes[f.inode], p...)
		}
		return 0, err
	}
	f.fs.volatileInodes[f.inode] = append(f.fs.volatileInodes[f.inode], p...)
	return len(p), nil
}

func (f *crashFile) WriteAt(p []byte, off int64) (int, error) {
	if f.closed {
		return 0, os.ErrClosed
	}
	if f.flag&os.O_APPEND != 0 {
		return 0, os.ErrInvalid
	}
	err := f.fs.recordStep("WriteAt", f.path)
	if err != nil {
		if f.fs.dirtyOnWriteErr {
			f.applyWriteAt(p, off)
		}
		return 0, err
	}
	f.applyWriteAt(p, off)
	return len(p), nil
}

func (f *crashFile) applyWriteAt(p []byte, off int64) {
	cur := f.fs.volatileInodes[f.inode]
	end := int(off) + len(p)
	if end > len(cur) {
		grown := make([]byte, end)
		copy(grown, cur)
		cur = grown
	} else {
		cur = append([]byte(nil), cur...)
	}
	copy(cur[off:], p)
	f.fs.volatileInodes[f.inode] = cur
}

func (f *crashFile) Sync() error {
	if err := f.fs.recordStep("Sync", f.path); err != nil {
		return err
	}
	if f.closed {
		return os.ErrClosed
	}
	f.fs.durableInodes[f.inode] = append([]byte(nil), f.fs.volatileInodes[f.inode]...)
	return nil
}

func (f *crashFile) Close() error {
	if err := f.fs.recordStep("Close", f.path); err != nil {
		f.closed = true
		return err
	}
	f.closed = true
	return nil
}

type walOutcome int

const (
	walOutcomeOld walOutcome = iota
	walOutcomeNew
	walOutcomeCorrupted
	walOutcomeTorn
)

func (o walOutcome) String() string {
	switch o {
	case walOutcomeOld:
		return "S_old"
	case walOutcomeNew:
		return "S_new"
	case walOutcomeCorrupted:
		return "ErrCorrupted"
	default:
		return "TORN"
	}
}

func makeModelState(label string, fence uint64, pendingStop string) persistedOpState {
	if label == "" {
		return persistedOpState{
			Instances:         map[string]*instanceOpRecord{},
			DeletedTombstones: map[string]deletedTombstone{},
		}
	}
	return persistedOpState{
		Instances: map[string]*instanceOpRecord{
			"ins_mc": {
				MaxFenceSeq:      fence,
				LastEnsureOpBase: "op_ensure_1",
				LastOpBase:       label,
				PendingStopOpID:  pendingStop,
				MaxAttemptByOp:   map[string]int64{label: 1},
				OpOrder:          []string{label},
			},
		},
		Order:             []string{"ins_mc"},
		DeletedTombstones: map[string]deletedTombstone{},
	}
}

func applyStateToTracker(t *opTracker, st persistedOpState) {
	t.instances = map[string]*instanceOpRecord{}
	for k, v := range st.Instances {
		t.instances[k] = v.clone()
	}
	t.order = append([]string(nil), st.Order...)
	t.deletedTombstones = map[string]deletedTombstone{}
	for k, v := range st.DeletedTombstones {
		t.deletedTombstones[k] = v
	}
	t.tombstoneOrder = append([]string(nil), st.TombstoneOrder...)
}

func trackerSnapshot(t *opTracker) persistedOpState {
	st := persistedOpState{
		Instances:         t.instances,
		Order:             t.order,
		DeletedTombstones: t.deletedTombstones,
		TombstoneOrder:    t.tombstoneOrder,
	}
	if st.Instances == nil {
		st.Instances = map[string]*instanceOpRecord{}
	}
	if st.DeletedTombstones == nil {
		st.DeletedTombstones = map[string]deletedTombstone{}
	}
	return st
}

func statesEqual(a, b persistedOpState) bool {
	if len(a.Instances) == 0 && len(b.Instances) == 0 &&
		len(a.Order) == 0 && len(b.Order) == 0 &&
		len(a.DeletedTombstones) == 0 && len(b.DeletedTombstones) == 0 &&
		len(a.TombstoneOrder) == 0 && len(b.TombstoneOrder) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func classifyRecovery(fs *crashFS, dir string, sOld, sNew persistedOpState) (walOutcome, error) {
	rec := newOpTracker()
	rec.fs = fs
	err := rec.loadFromDir(dir)
	if err != nil || rec.isCorrupted() {
		return walOutcomeCorrupted, err
	}
	got := trackerSnapshot(rec)
	if statesEqual(got, sOld) {
		return walOutcomeOld, nil
	}
	if statesEqual(got, sNew) {
		return walOutcomeNew, nil
	}
	return walOutcomeTorn, fmt.Errorf("recovered unexpected state: %+v", got)
}

func seedCrashFS(t *testing.T, dir string, mode string, sOld persistedOpState) *crashFS {
	t.Helper()
	fs := newCrashFS()
	statePath := filepath.Join(dir, opStateFileName)
	switch mode {
	case "initial_empty":
	case "existing_wal":
		raw, err := json.Marshal(sOld)
		if err != nil {
			t.Fatal(err)
		}
		ino := fs.nextInode
		fs.nextInode++
		fs.volatileDir[statePath] = ino
		fs.volatileInodes[ino] = raw
		fs.durableDir[statePath] = ino
		fs.durableInodes[ino] = append([]byte(nil), raw...)
	case "existing_wal_with_prior_committed_tx":
		raw, err := json.Marshal(sOld)
		if err != nil {
			t.Fatal(err)
		}
		ino := fs.nextInode
		fs.nextInode++
		fs.volatileDir[statePath] = ino
		fs.volatileInodes[ino] = raw
		fs.durableDir[statePath] = ino
		fs.durableInodes[ino] = append([]byte(nil), raw...)

		txPath := statePath + ".tx"
		priorTx := []byte("1\n{\"committed\":true,\"had_prev\":false}")
		txIno := fs.nextInode
		fs.nextInode++
		fs.volatileDir[txPath] = txIno
		fs.volatileInodes[txIno] = priorTx
		fs.durableDir[txPath] = txIno
		fs.durableInodes[txIno] = append([]byte(nil), priorTx...)
	default:
		t.Fatalf("unknown seed mode %q", mode)
	}
	return fs
}

func TestWAL2PCCrashFSModelChecker(t *testing.T) {
	t.Parallel()

	const dir = "/wal-mc"
	statePath := filepath.Join(dir, opStateFileName)
	txPath := statePath + ".tx"

	modes := []struct {
		name string
		sOld persistedOpState
		sNew persistedOpState
	}{
		{
			name: "initial_empty",
			sOld: makeModelState("", 0, ""),
			sNew: makeModelState("op_new_1", 1, "op_new_1.1"),
		},
		{
			name: "existing_wal",
			sOld: makeModelState("op_old_1", 1, ""),
			sNew: makeModelState("op_new_2", 2, "op_new_2.1"),
		},
		{
			name: "existing_wal_with_prior_committed_tx",
			sOld: makeModelState("op_old_1", 1, ""),
			sNew: makeModelState("op_new_3", 3, "op_new_3.1"),
		},
	}

	var (
		totalPowerCutStates  int
		totalEIOStates       int
		totalAdversarial     int
		totalRecoveryCrashes int
	)

	for _, m := range modes {
		baseFS := seedCrashFS(t, dir, m.name, m.sOld)
		tr := newOpTracker()
		tr.fs = baseFS
		tr.statePath = statePath
		applyStateToTracker(tr, m.sNew)
		if _, err := tr.persistTransactionalLocked(); err != nil {
			t.Fatalf("%s baseline persistTransactionalLocked failed: %v", m.name, err)
		}
		trace := append([]crashSyscall(nil), baseFS.trace...)
		commitWriteStep := 0
		commitSyncStep := 0
		for _, sc := range trace {
			if sc.op == "WriteAt" && sc.path == txPath {
				commitWriteStep = sc.step
			}
			if sc.op == "Sync" && sc.path == txPath {
				commitSyncStep = sc.step
			}
		}
		if commitWriteStep == 0 || commitSyncStep == 0 {
			t.Fatalf("%s trace missing commitTxFlag WriteAt/Sync: %+v", m.name, trace)
		}

		if out, err := classifyRecovery(baseFS.powerCut(), dir, m.sOld, m.sNew); out != walOutcomeNew {
			t.Fatalf("%s clean PowerCut recovery = %s (%v), want S_new", m.name, out, err)
		}
		if out, err := classifyRecovery(baseFS.processRestart(), dir, m.sOld, m.sNew); out != walOutcomeNew {
			t.Fatalf("%s clean ProcessRestart recovery = %s (%v), want S_new", m.name, out, err)
		}

		for cutAfter := 0; cutAfter <= len(trace); cutAfter++ {
			for _, asyncFlushTx := range []bool{false, true} {
				fs := seedCrashFS(t, dir, m.name, m.sOld)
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
				tk := newOpTracker()
				tk.fs = fs
				tk.statePath = statePath
				applyStateToTracker(tk, m.sNew)
				_, _ = tk.persistTransactionalLocked()
				if captured == nil {
					captured = fs.clone()
				}
				if asyncFlushTx {
					captured.asyncFlushFile(txPath)
				}
				crashed := captured.powerCut()
				out, rerr := classifyRecovery(crashed, dir, m.sOld, m.sNew)
				totalPowerCutStates++
				if out == walOutcomeTorn {
					t.Fatalf("%s power-cut after step %d (asyncFlush=%v) produced TORN state: %v", m.name, cutAfter, asyncFlushTx, rerr)
				}
				if cutAfter < commitWriteStep && out != walOutcomeOld {
					t.Fatalf("%s power-cut before commit WriteAt (step %d < %d, asyncFlush=%v) = %s, want S_old",
						m.name, cutAfter, commitWriteStep, asyncFlushTx, out)
				}
				if cutAfter == len(trace) && out != walOutcomeNew {
					t.Fatalf("%s power-cut after completed tx (step %d) = %s, want S_new", m.name, cutAfter, out)
				}
			}
		}

		for failAt := 1; failAt <= len(trace); failAt++ {
			for _, burst := range []int{1, 2, 3, 4, 8, 1000} {
				for _, dirtyWrite := range []bool{false, true} {
					if dirtyWrite && trace[failAt-1].op != "WriteAt" {
						continue
					}
					fs := seedCrashFS(t, dir, m.name, m.sOld)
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
					tk := newOpTracker()
					tk.fs = fs
					tk.statePath = statePath
					applyStateToTracker(tk, m.sNew)
					pathRestored, perr := tk.persistTransactionalLocked()
					totalEIOStates++

					pcOut, pcErr := classifyRecovery(fs.powerCut(), dir, m.sOld, m.sNew)
					if pcOut == walOutcomeTorn {
						t.Fatalf("%s EIO(step=%d %s, burst=%d, dirty=%v) PowerCut = TORN: %v",
							m.name, failAt, trace[failAt-1].op, burst, dirtyWrite, pcErr)
					}
					if perr == nil {
						if pcOut != walOutcomeNew {
							t.Fatalf("%s EIO(step=%d %s, burst=%d) returned nil but PowerCut recovered %s, want S_new",
								m.name, failAt, trace[failAt-1].op, burst, pcOut)
						}
					} else {
						if pcOut == walOutcomeNew {
							t.Fatalf("%s SILENT COMMIT on PowerCut! EIO(step=%d %s, burst=%d, dirty=%v) returned err=%v (corrupted=%v restored=%v) yet recovered S_new",
								m.name, failAt, trace[failAt-1].op, burst, dirtyWrite, perr, tk.corrupted, pathRestored)
						}
						if !tk.corrupted && pcOut != walOutcomeOld {
							t.Fatalf("%s EIO(step=%d %s, burst=%d) non-corrupted err=%v recovered %s on PowerCut, want S_old",
								m.name, failAt, trace[failAt-1].op, burst, perr, pcOut)
						}
					}

					if burst < 1000 {
						prOut, prErr := classifyRecovery(fs.processRestart(), dir, m.sOld, m.sNew)
						if prOut == walOutcomeTorn {
							t.Fatalf("%s EIO(step=%d %s, burst=%d, dirty=%v) ProcessRestart = TORN: %v",
								m.name, failAt, trace[failAt-1].op, burst, dirtyWrite, prErr)
						}
						if perr == nil {
							if prOut != walOutcomeNew {
								t.Fatalf("%s EIO(step=%d %s, burst=%d) returned nil but ProcessRestart recovered %s, want S_new",
									m.name, failAt, trace[failAt-1].op, burst, prOut)
							}
						} else {
							if prOut == walOutcomeNew {
								t.Fatalf("%s SILENT COMMIT on ProcessRestart! EIO(step=%d %s, burst=%d, dirty=%v) returned err=%v (corrupted=%v restored=%v) yet recovered S_new",
									m.name, failAt, trace[failAt-1].op, burst, dirtyWrite, perr, tk.corrupted, pathRestored)
							}
							if !tk.corrupted && prOut != walOutcomeOld {
								t.Fatalf("%s EIO(step=%d %s, burst=%d) non-corrupted err=%v recovered %s on ProcessRestart, want S_old",
									m.name, failAt, trace[failAt-1].op, burst, perr, prOut)
							}
						}
					}
				}
			}
		}

		adversarialCases := []struct {
			name    string
			inject  func(step int, op, path string) error
			wantErr bool
			wantOut []walOutcome
		}{
			{
				name: "sync_eio_revert_and_restore_fail_abort_sentinel_saves",
				inject: func(step int, op, path string) error {
					if step < commitSyncStep {
						return nil
					}
					if strings.Contains(path, ".tx.abort") {
						return nil
					}
					if op == "SyncDir" && strings.HasPrefix(path, dir) && step >= commitSyncStep+8 {
						return nil
					}
					return errInjectedEIO
				},
				wantErr: true,
				wantOut: []walOutcome{walOutcomeOld, walOutcomeCorrupted},
			},
			{
				name: "sync_eio_all_writes_fail_except_truncate_tx",
				inject: func(step int, op, path string) error {
					if step < commitSyncStep {
						return nil
					}
					if op == "Truncate" && path == txPath {
						return nil
					}
					return errInjectedEIO
				},
				wantErr: true,
				wantOut: []walOutcome{walOutcomeCorrupted},
			},
			{
				name: "close_eio_after_sync_commits_cleanly",
				inject: func(step int, op, path string) error {
					if step > commitSyncStep && op == "Close" && path == txPath {
						return errInjectedEIO
					}
					return nil
				},
				wantErr: false,
				wantOut: []walOutcome{walOutcomeNew},
			},
		}
		for _, ac := range adversarialCases {
			fs := seedCrashFS(t, dir, m.name, m.sOld)
			fs.inject = ac.inject
			tk := newOpTracker()
			tk.fs = fs
			tk.statePath = statePath
			applyStateToTracker(tk, m.sNew)
			_, err := tk.persistTransactionalLocked()
			totalAdversarial++
			if (err != nil) != ac.wantErr {
				t.Fatalf("%s/%s: err=%v, wantErr=%v", m.name, ac.name, err, ac.wantErr)
			}
			for _, restartKind := range []struct {
				label string
				next  *crashFS
			}{
				{"PowerCut", fs.powerCut()},
				{"ProcessRestart", fs.processRestart()},
			} {
				out, rerr := classifyRecovery(restartKind.next, dir, m.sOld, m.sNew)
				if !ac.wantErr {
					if out != walOutcomeNew {
						t.Fatalf("%s/%s (%s) = %s (%v), want S_new", m.name, ac.name, restartKind.label, out, rerr)
					}
				} else {
					if out == walOutcomeNew || out == walOutcomeTorn {
						t.Fatalf("%s/%s (%s) SILENT COMMIT / TORN: got %s (%v)", m.name, ac.name, restartKind.label, out, rerr)
					}
					if restartKind.label == "ProcessRestart" && !slices.Contains(ac.wantOut, out) {
						t.Fatalf("%s/%s (%s) = %s, want one of %v", m.name, ac.name, restartKind.label, out, ac.wantOut)
					}
				}
			}
		}

		recoverySeeds := []struct {
			label   string
			buildFS func() *crashFS
		}{
			{
				label: "uncommitted_0_tx",
				buildFS: func() *crashFS {
					fs := seedCrashFS(t, dir, m.name, m.sOld)
					fs.inject = func(step int, _, _ string) error {
						if step >= commitWriteStep {
							return errInjectedEIO
						}
						return nil
					}
					tk := newOpTracker()
					tk.fs = fs
					tk.statePath = statePath
					applyStateToTracker(tk, m.sNew)
					_, _ = tk.persistTransactionalLocked()
					return fs.powerCut()
				},
			},
			{
				label: "aborted_1_tx_with_abort_sentinel",
				buildFS: func() *crashFS {
					fs := seedCrashFS(t, dir, m.name, m.sOld)
					tk := newOpTracker()
					tk.fs = fs
					tk.statePath = statePath
					applyStateToTracker(tk, m.sNew)
					if _, err := tk.persistTransactionalLocked(); err != nil {
						t.Fatal(err)
					}
					abortPath := txPath + ".abort"
					ino := fs.nextInode
					fs.nextInode++
					fs.volatileDir[abortPath] = ino
					fs.volatileInodes[ino] = []byte("abort\n")
					fs.durableDir[abortPath] = ino
					fs.durableInodes[ino] = []byte("abort\n")
					return fs.powerCut()
				},
			},
		}
		for _, rs := range recoverySeeds {
			seed := rs.buildFS()
			traceFS := seed.clone()
			recTrace := newOpTracker()
			recTrace.fs = traceFS
			if err := recTrace.loadFromDir(dir); err != nil {
				t.Fatalf("%s/%s baseline recovery failed: %v", m.name, rs.label, err)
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
				out, rerr := classifyRecovery(snap.powerCut(), dir, m.sOld, m.sNew)
				totalRecoveryCrashes++
				if out != walOutcomeOld {
					t.Fatalf("%s/%s crash-during-recovery at step %d/%d = %s (%v), want S_old",
						m.name, rs.label, cut, recSteps, out, rerr)
				}
			}
		}
	}

	t.Logf("WAL 2PC Crash-FS model checker passed: power_cut_states=%d eio_states=%d adversarial_cases=%d nested_recovery_crashes=%d (0 torn states, 0 silent commits)",
		totalPowerCutStates, totalEIOStates, totalAdversarial, totalRecoveryCrashes)
}

func TestWAL2RecordRollbackEvictionAndNoFalseOkAck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tr := newOpTracker()
	const testInstCap, testTombCap = 32, 64
	tr.maxInstances, tr.maxTombstones = testInstCap, testTombCap
	fs := newCrashFS()
	tr.fs = fs
	tr.statePath = "/wal-rb/" + opStateFileName
	opBase := ids.New(ids.Operation)
	for i := 0; i < testInstCap; i++ {
		id := fmt.Sprintf("ins_rb_%04d", i)
		tr.instances[id] = &instanceOpRecord{
			Deleted:        true,
			MaxFenceSeq:    uint64(100000 + i),
			LastOpBase:     opBase,
			MaxAttemptByOp: map[string]int64{opBase: 1},
			OpOrder:        []string{opBase},
		}
		tr.order = append(tr.order, id)
	}
	for i := 0; i < testTombCap; i++ {
		id := fmt.Sprintf("ins_tomb_%05d", i)
		tr.deletedTombstones[id] = deletedTombstone{MaxFenceSeq: uint64(i + 1), LastOpBase: opBase, LastAttempt: 1}
		tr.tombstoneOrder = append(tr.tombstoneOrder, id)
	}
	fs.inject = func(_ int, op, _ string) error {
		if op == "OpenFile" {
			return errInjectedEIO
		}
		return nil
	}
	err := tr.record("ins_new_4096", "ensure", opBase+".1", 1, &tunnelv1.OperationResult{OperationId: opBase + ".1", Ok: true})
	if err == nil {
		t.Fatal("expected record() to fail when OpenFile injects EIO")
	}
	if tr.instances["ins_new_4096"] != nil {
		t.Fatal("failed record() leaked ins_new_4096 into instances map")
	}
	if tr.instances["ins_rb_0000"] == nil {
		t.Fatal("failed record() did not restore evicted ins_rb_0000")
	}
	if _, hasNewTomb := tr.deletedTombstones["ins_rb_0000"]; hasNewTomb {
		t.Fatal("failed record() did not remove insertedEvictTomb for ins_rb_0000")
	}
	if _, hasPopped := tr.deletedTombstones["ins_tomb_00000"]; !hasPopped {
		t.Fatal("failed record() did not restore poppedTombID ins_tomb_00000")
	}
	if len(tr.order) != testInstCap || len(tr.tombstoneOrder) != testTombCap {
		t.Fatalf("failed record() corrupted order lengths: order=%d tombOrder=%d", len(tr.order), len(tr.tombstoneOrder))
	}

	for _, pos := range []struct {
		name      string
		targetIdx int
		extraTomb bool
	}{
		{name: "head tombstone at capacity", targetIdx: 0},
		{name: "middle tombstone at capacity", targetIdx: 1},
		{name: "tail tombstone at capacity", targetIdx: testTombCap - 1},
		{name: "middle tombstone over capacity triggers head pop", targetIdx: 1, extraTomb: true},
	} {
		t.Run("resurrect_"+pos.name, func(t *testing.T) {
			rt := newOpTracker()
			rt.maxInstances, rt.maxTombstones = testInstCap, testTombCap
			rt.fs = newCrashFS()
			rt.statePath = "/wal-resurrect/" + opStateFileName
			for i := 0; i < testInstCap; i++ {
				id := fmt.Sprintf("ins_del_%04d", i)
				rt.instances[id] = &instanceOpRecord{
					Deleted:        true,
					MaxFenceSeq:    uint64(5000 + i),
					LastOpBase:     opBase,
					MaxAttemptByOp: map[string]int64{opBase: 1},
					OpOrder:        []string{opBase},
				}
				rt.order = append(rt.order, id)
			}
			tombCount := testTombCap
			if pos.extraTomb {
				tombCount = testTombCap + 2
			}
			for i := 0; i < tombCount; i++ {
				id := fmt.Sprintf("ins_res_%05d", i)
				rt.deletedTombstones[id] = deletedTombstone{
					MaxFenceSeq:    uint64(7000 + i),
					DataGeneration: int32(3 + i),
					DataOwnerOpID:  "op_owner_" + id,
					DataTenantID:   "tnt_res",
					LastOpBase:     opBase,
					LastAttempt:    3,
				}
				rt.tombstoneOrder = append(rt.tombstoneOrder, id)
			}
			targetID := fmt.Sprintf("ins_res_%05d", pos.targetIdx)
			wantTomb := rt.deletedTombstones[targetID]
			origOrder := append([]string(nil), rt.order...)
			origTombOrder := append([]string(nil), rt.tombstoneOrder...)

			rec, mut, err := rt.ensureRecordLocked(targetID)
			if err != nil {
				t.Fatalf("ensureRecordLocked(%s): %v", targetID, err)
			}
			if rec.MaxFenceSeq != wantTomb.MaxFenceSeq || !rec.Deleted || !rec.DataDispatched ||
				rec.DataGeneration != wantTomb.DataGeneration || rec.DataOwnerOpID != wantTomb.DataOwnerOpID ||
				rec.DataTenantID != wantTomb.DataTenantID || rec.LastOpBase != wantTomb.LastOpBase ||
				rec.MaxAttemptByOp[opBase] != wantTomb.LastAttempt {
				t.Fatalf("resurrected record lost tombstone fields: got=%+v want=%+v", rec, wantTomb)
			}
			if _, stillTomb := rt.deletedTombstones[targetID]; stillTomb {
				t.Fatalf("target %s remained in deletedTombstones after resurrection", targetID)
			}
			if !pos.extraTomb && len(rt.deletedTombstones) != testTombCap {
				t.Fatalf("tombstone count = %d, want %d (must not evict another tombstone)", len(rt.deletedTombstones), testTombCap)
			}

			rt.rollbackRecordMutationLocked(targetID, nil, mut)
			if rt.instances[targetID] != nil {
				t.Fatalf("rollback leaked %s in instances", targetID)
			}
			if gotTomb, ok := rt.deletedTombstones[targetID]; !ok || gotTomb != wantTomb {
				t.Fatalf("rollback did not restore target tombstone: ok=%v got=%+v want=%+v", ok, gotTomb, wantTomb)
			}
			if !slices.Equal(rt.order, origOrder) {
				t.Fatalf("rollback order mismatch: got=%v want=%v", rt.order, origOrder)
			}
			if !slices.Equal(rt.tombstoneOrder, origTombOrder) {
				t.Fatalf("rollback tombstoneOrder mismatch: got=%v want=%v", rt.tombstoneOrder, origTombOrder)
			}
		})
	}

	dir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // 恢复测试临时目录权限
	prov := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	a := New(prov, "test", quiet)
	a.SetStateDir(dir)
	ch := make(chan *tunnelv1.AgentMessage, 16)
	a.SetSender(sink{ch: ch})
	inst := "ins_no_false_ok"
	opEns := ids.New(ids.Operation)
	opStop := ids.New(ids.Operation)
	prov.tokens[inst] = "ctr-ok-fail"
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opEns + ".1", InstanceId: inst, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	a.Wait()
	for len(ch) > 0 {
		<-ch
	}
	prov.mu.Lock()
	prov.onStop = func() {
		_ = os.Chmod(dir, 0o500) //nolint:gosec // 注入只读目录令 record() 与 reconcileStopped 落盘失败
	}
	prov.mu.Unlock()
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opStop + ".1", InstanceId: inst, GraceSeconds: 5,
		ExpectedRunOpId: opEns, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	a.Wait()
	res := next(t, ch).GetResult()
	if res == nil || res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("Stop whose post-op record() failed = %+v, want Ok=false STATE_PERSIST_ERROR", res)
	}
	if a.ops.instances[inst].PendingStopOpID != opStop+".1" {
		t.Fatalf("RAM must remain rolled back to PendingStopOpID=%s.1 when persist fails, got %q", opStop, a.ops.instances[inst].PendingStopOpID)
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // 恢复测试临时目录权限
		t.Fatal(err)
	}
	for len(ch) > 0 {
		<-ch
	}
	rep := a.Reconcile(ctx)
	if rep == nil || len(rep.GetInstances()) != 1 {
		t.Fatalf("Reconcile after disk recovery = %+v", rep)
	}
	if tag, ok := provider.StopAttemptConfirmed(rep.GetInstances()[0].GetDetail()); !ok || tag != opStop+".1" {
		t.Fatalf("Reconcile after disk recovery detail = %q, want [stopped_attempt=%s.1]", rep.GetInstances()[0].GetDetail(), opStop)
	}
	replayed := next(t, ch).GetResult()
	if replayed == nil || !replayed.GetOk() || replayed.GetOperationId() != opStop+".1" {
		t.Fatalf("Reconcile replayed result = %+v, want Ok=true %s.1", replayed, opStop)
	}
}

func TestWAL4NoPreDispatchWedgeAndRecencyEvictionOrder(t *testing.T) {
	t.Parallel()

	const testInstCap = 32
	tr := newOpTracker()
	tr.maxInstances = testInstCap
	opID := ids.New(ids.Operation) + ".1"
	for i := 0; i < testInstCap; i++ {
		id := fmt.Sprintf("ins_unknown_%04d", i)
		if err := tr.recordPreDispatchStopRejection(id, opID, 1, &tunnelv1.OperationResult{
			OperationId: opID, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "unknown",
		}); err != nil {
			t.Fatalf("seed unknown rejection %d: %v", i, err)
		}
		if tr.instances[id].Deleted {
			t.Fatalf("unknown STOP_NOT_DISPATCHED %s must keep Deleted=false", id)
		}
	}
	if err := tr.begin("ins_live_admitted", "ensure", opID, 1); err != nil {
		t.Fatalf("live instance wedged by %d unknown STOP_NOT_DISPATCHED rejections: %v", testInstCap, err)
	}
	if tr.instances["ins_live_admitted"] == nil {
		t.Fatal("ins_live_admitted not admitted after evicting unknown rejection")
	}
	if tr.instances["ins_unknown_0000"] != nil {
		t.Fatal("oldest unknown rejection ins_unknown_0000 should have been evicted")
	}
	if len(tr.order) != testInstCap {
		t.Fatalf("order len = %d, want %d", len(tr.order), testInstCap)
	}

	trLRU := newOpTracker()
	trLRU.maxInstances = testInstCap
	op1 := ids.New(ids.Operation)
	op2 := ids.New(ids.Operation)
	if err := trLRU.begin("ins_ancient_created", "ensure", op1+".1", 1); err != nil {
		t.Fatal(err)
	}
	if err := trLRU.begin("ins_early_deleted", "ensure", op1+".1", 1); err != nil {
		t.Fatal(err)
	}
	delEarly := &tunnelv1.OperationResult{OperationId: op1 + ".2", Ok: true}
	if err := trLRU.record("ins_early_deleted", "delete", op1+".2", 2, delEarly); err != nil {
		t.Fatal(err)
	}
	trLRU.markDelivered("ins_early_deleted", delEarly)

	for i := 0; i < testInstCap-2; i++ {
		id := fmt.Sprintf("ins_live_%04d", i)
		trLRU.instances[id] = &instanceOpRecord{
			LastEnsureOpBase: op1,
			LastOpBase:       op1,
			MaxAttemptByOp:   map[string]int64{op1: 1},
			OpOrder:          []string{op1},
		}
		trLRU.order = append(trLRU.order, id)
	}

	delRecent := &tunnelv1.OperationResult{OperationId: op2 + ".1", Ok: true}
	if err := trLRU.record("ins_ancient_created", "delete", op2+".1", 3, delRecent); err != nil {
		t.Fatal(err)
	}
	trLRU.markDelivered("ins_ancient_created", delRecent)

	if err := trLRU.begin("ins_fresh_4097", "ensure", op2+".2", 1); err != nil {
		t.Fatalf("admit 4097th instance: %v", err)
	}
	if trLRU.instances["ins_early_deleted"] != nil {
		t.Fatal("ins_early_deleted (oldest deletion) should have been evicted")
	}
	if trLRU.instances["ins_ancient_created"] == nil {
		t.Fatal("freshly deleted ins_ancient_created was evicted ahead of ancient deletion ins_early_deleted!")
	}
}
