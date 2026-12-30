package nodeagent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

type walFile interface {
	Write(p []byte) (int, error)
	WriteAt(p []byte, off int64) (int, error)
	Sync() error
	Close() error
}

type walFS interface {
	ReadFile(name string) ([]byte, error)
	OpenFile(name string, flag int, perm os.FileMode) (walFile, error)
	Rename(oldpath, newpath string) error
	Remove(name string) error
	Truncate(name string, size int64) error
	MkdirAll(path string, perm os.FileMode) error
	SyncDir(dir string) error
}

type osWalFS struct{}

func (osWalFS) ReadFile(name string) ([]byte, error) {
	return os.ReadFile(name) //nolint:gosec // 节点状态目录由服务端配置限定
}

func (osWalFS) OpenFile(name string, flag int, perm os.FileMode) (walFile, error) {
	return os.OpenFile(name, flag, perm) //nolint:gosec // 节点状态目录由服务端配置限定
}

func (osWalFS) Rename(oldpath, newpath string) error         { return os.Rename(oldpath, newpath) }
func (osWalFS) Remove(name string) error                     { return os.Remove(name) }
func (osWalFS) Truncate(name string, size int64) error       { return os.Truncate(name, size) }
func (osWalFS) MkdirAll(path string, perm os.FileMode) error { return os.MkdirAll(path, perm) }
func (osWalFS) SyncDir(dir string) error                     { return syncDirectory(dir) }

func (t *opTracker) getFS() walFS {
	if t.fs != nil {
		return t.fs
	}
	return osWalFS{}
}

func (t *opTracker) loadFromDir(dir string) error {
	if dir == "" {
		return nil
	}
	p := filepath.Join(dir, opStateFileName)
	t.mu.Lock()
	t.statePath = p
	t.mu.Unlock()

	if err := t.recoverUncommittedTx(dir, p); err != nil {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = err
		t.mu.Unlock()
		return err
	}

	raw, err := t.getFS().ReadFile(p)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("read node op state %s: %w", p, err)
		t.mu.Unlock()
		return t.corruptErr
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("validate node op state %s: top-level JSON value must be an object", p)
		t.mu.Unlock()
		return t.corruptErr
	}
	var st persistedOpState
	if err := json.Unmarshal(trimmed, &st); err != nil {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("decode node op state %s: %w", p, err)
		t.mu.Unlock()
		return t.corruptErr
	}
	if len(st.DeletedTombstones) > 0 && len(st.TombstoneOrder) == 0 {
		st.TombstoneOrder = sortTombstoneKeysOldestFirst(st.DeletedTombstones)
	}
	if err := validatePersistedOpStateWithCaps(&st, t.instanceCap(), t.tombstoneCap()); err != nil {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("validate node op state %s: %w", p, err)
		t.mu.Unlock()
		return t.corruptErr
	}
	normalized := normalizeLegacyRejectedStops(&st)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.corrupted = false
	t.corruptErr = nil
	if st.Instances == nil {
		st.Instances = map[string]*instanceOpRecord{}
	}
	if st.DeletedTombstones == nil {
		st.DeletedTombstones = map[string]deletedTombstone{}
	}
	t.instances = st.Instances
	t.order = st.Order
	t.orderList.rebuildFromSlice(&t.order)
	t.deletedTombstones = st.DeletedTombstones
	t.tombstoneOrder = st.TombstoneOrder
	t.tombList.rebuildFromSlice(&t.tombstoneOrder)
	if normalized {
		if perr := t.persistLocked(); perr != nil {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("persist normalized node op state %s: %w", p, perr)
			return t.corruptErr
		}
	}
	return nil
}

func (t *opTracker) recoverUncommittedTx(dir, statePath string) error {
	fs := t.getFS()
	txPath := statePath + ".tx"
	abortPath := txPath + ".abort"
	aborted := false
	if _, aerr := fs.ReadFile(abortPath); aerr == nil {
		aborted = true
	} else if !os.IsNotExist(aerr) {
		return fmt.Errorf("read aborted node op tx marker %s: %w", abortPath, aerr)
	}
	txRaw, err := fs.ReadFile(txPath)
	if os.IsNotExist(err) {
		if aborted {
			return fmt.Errorf("aborted node op tx marker %s present without tx backup %s", abortPath, txPath)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read uncommitted node op tx %s: %w", txPath, err)
	}
	var (
		committedPrefix bool
		hasFlagPrefix   bool
		payload         = txRaw
	)
	if len(txRaw) >= 2 && (txRaw[0] == '0' || txRaw[0] == '1') && txRaw[1] == '\n' {
		hasFlagPrefix = true
		committedPrefix = txRaw[0] == '1'
		payload = txRaw[2:]
	}
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("validate uncommitted node op tx %s: top-level JSON value must be an object", txPath)
	}
	var bk walTxBackup
	if err := json.Unmarshal(trimmed, &bk); err != nil {
		return fmt.Errorf("decode uncommitted node op tx %s: %w", txPath, err)
	}
	if !aborted && ((hasFlagPrefix && committedPrefix) || (!hasFlagPrefix && bk.Committed)) {
		return nil
	}
	if bk.HadPrev {
		trimmedPrev := bytes.TrimSpace(bk.Prev)
		if len(trimmedPrev) == 0 || trimmedPrev[0] != '{' {
			return fmt.Errorf("validate uncommitted node op tx %s: missing or invalid previous WAL object payload", txPath)
		}
		if err := t.writeAndRenameWALTemp(statePath+".restore.tmp", statePath, bk.Prev); err != nil {
			return fmt.Errorf("restore previous WAL from uncommitted tx %s: %w", txPath, err)
		}
	} else {
		if err := fs.Remove(statePath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove uncommitted WAL %s: %w", statePath, err)
		}
	}
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("sync restored WAL dir before removing tx %s: %w", dir, err)
	}
	if aborted {
		if err := fs.Remove(abortPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove aborted tx marker %s: %w", abortPath, err)
		}
		if err := t.syncDir(dir); err != nil {
			return fmt.Errorf("sync dir after removing aborted tx marker %s: %w", dir, err)
		}
	}
	if err := fs.Remove(txPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove uncommitted tx %s: %w", txPath, err)
	}
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("sync dir after uncommitted tx recovery %s: %w", dir, err)
	}
	return nil
}

func normalizeLegacyRejectedStops(st *persistedOpState) bool {
	if st == nil {
		return false
	}
	changed := false
	for _, rec := range st.Instances {
		if rec == nil {
			continue
		}
		var rejected []storedResult
		if rec.LastResult != nil && rec.LastResult.OperationID != "" && !rec.LastResult.Ok && isDefinitiveStopRejection(rec.LastResult.ErrorCode) {
			rejected = append(rejected, *rec.LastResult)
		}
		if rec.PendingResult != nil && rec.PendingResult.OperationID != "" && !rec.PendingResult.Ok && isDefinitiveStopRejection(rec.PendingResult.ErrorCode) {
			rejected = append(rejected, *rec.PendingResult)
		}
		for _, sr := range rec.CompletedStops {
			if sr.OperationID != "" && !sr.Ok && isDefinitiveStopRejection(sr.ErrorCode) {
				rejected = append(rejected, sr)
			}
		}
		for _, sr := range rejected {
			prevPending := rec.PendingStopOpID
			prevPriorLen := len(rec.PriorPendingStopOpIDs)
			_, hadCompleted := rec.CompletedStops[sr.OperationID]
			recordRejectedStopLocked(rec, sr.OperationID, sr)
			if rec.LastStoppedOpID == sr.OperationID {
				rec.LastStoppedOpID = ""
				rec.LastStoppedToken = ""
				changed = true
			}
			if !hadCompleted || rec.PendingStopOpID != prevPending || len(rec.PriorPendingStopOpIDs) != prevPriorLen {
				changed = true
			}
		}
	}
	return changed
}

func tombstoneSortTime(tomb deletedTombstone) uint64 {
	if u, ok := parseOpULID(tomb.LastOpBase); ok {
		return u.Time()
	}
	return 0
}

func sortTombstoneKeysOldestFirst(tombs map[string]deletedTombstone) []string {
	keys := make([]string, 0, len(tombs))
	for id := range tombs {
		keys = append(keys, id)
	}
	sort.Slice(keys, func(i, j int) bool {
		ti, tj := tombs[keys[i]], tombs[keys[j]]
		msI, msJ := tombstoneSortTime(ti), tombstoneSortTime(tj)
		if msI != msJ {
			return msI < msJ
		}
		if ti.MaxFenceSeq != tj.MaxFenceSeq {
			return ti.MaxFenceSeq < tj.MaxFenceSeq
		}
		return keys[i] < keys[j]
	})
	return keys
}

func validatePersistedOpStateWithCaps(st *persistedOpState, instCap, tombCap int) error {
	if st == nil {
		return errors.New("nil persisted op state")
	}
	if len(st.DeletedTombstones) > tombCap {
		return fmt.Errorf("deleted tombstones count %d exceeds limit %d", len(st.DeletedTombstones), tombCap)
	}
	if len(st.TombstoneOrder) != len(st.DeletedTombstones) {
		return fmt.Errorf("tombstone_order length %d does not match deleted_tombstones length %d", len(st.TombstoneOrder), len(st.DeletedTombstones))
	}
	seenTombs := make(map[string]struct{}, len(st.TombstoneOrder))
	for _, id := range st.TombstoneOrder {
		if id == "" {
			return errors.New("tombstone_order contains empty instance id")
		}
		if _, dup := seenTombs[id]; dup {
			return fmt.Errorf("tombstone_order contains duplicate instance id %q", id)
		}
		seenTombs[id] = struct{}{}
		if _, ok := st.DeletedTombstones[id]; !ok {
			return fmt.Errorf("tombstone_order references missing deleted tombstone %q", id)
		}
	}
	for id, tomb := range st.DeletedTombstones {
		if id == "" {
			return errors.New("deleted_tombstones contains empty instance id")
		}
		if _, dup := st.Instances[id]; dup {
			return fmt.Errorf("instance %q appears in both instances and deleted_tombstones", id)
		}
		if _, inOrder := seenTombs[id]; !inOrder {
			return fmt.Errorf("deleted tombstone %q missing from tombstone_order", id)
		}
		if tomb.DataGeneration < 0 || (tomb.DataOwnerOpID != "" && (!ids.Valid(ids.Operation, tomb.DataOwnerOpID) || tomb.DataTenantID == "" || tomb.MaxFenceSeq == 0)) ||
			(tomb.DataOwnerOpID == "" && (tomb.DataGeneration != 0 || tomb.DataTenantID != "")) {
			return fmt.Errorf("deleted tombstone %q has inconsistent data authorization", id)
		}
		if tomb.LastAttempt < 0 {
			return fmt.Errorf("deleted tombstone %q has negative last_attempt %d", id, tomb.LastAttempt)
		}
		if tomb.MaxFenceSeq == 0 && tomb.LastOpBase == "" {
			return fmt.Errorf("deleted tombstone %q has neither max_fence_seq nor last_op_base", id)
		}
	}
	if len(st.Instances) > instCap {
		return fmt.Errorf("tracked instances count %d exceeds limit %d", len(st.Instances), instCap)
	}
	if len(st.Order) != len(st.Instances) {
		return fmt.Errorf("order length %d does not match instances length %d", len(st.Order), len(st.Instances))
	}
	seenOrder := make(map[string]struct{}, len(st.Order))
	for _, id := range st.Order {
		if id == "" {
			return errors.New("order contains empty instance id")
		}
		if _, dup := seenOrder[id]; dup {
			return fmt.Errorf("order contains duplicate instance id %q", id)
		}
		seenOrder[id] = struct{}{}
		rec, ok := st.Instances[id]
		if !ok || rec == nil {
			return fmt.Errorf("order references missing or nil record for instance %q", id)
		}
	}
	for id, rec := range st.Instances {
		if id == "" {
			return errors.New("instances contains empty key")
		}
		if rec == nil {
			return fmt.Errorf("instance %q has nil record", id)
		}
		if _, inOrder := seenOrder[id]; !inOrder {
			return fmt.Errorf("instance %q missing from order", id)
		}
		if err := validateInstanceOpRecord(id, rec); err != nil {
			return err
		}
	}
	return nil
}

func validateInstanceOpRecord(id string, rec *instanceOpRecord) error {
	if rec.DataGeneration < 0 || (rec.DataDispatched && (rec.DataTenantID == "" || !ids.Valid(ids.Operation, rec.DataOwnerOpID) || rec.MaxFenceSeq == 0)) ||
		(!rec.DataDispatched && (rec.DataVerified || rec.DataOwnerOpID != "" || rec.DataGeneration != 0 || rec.DataTenantID != "")) {
		return fmt.Errorf("instance %q has inconsistent data authorization", id)
	}
	for _, result := range []*storedResult{rec.LastResult, rec.PendingResult} {
		if result != nil && result.DataVerified && (!result.Ok || !rec.DataVerified || result.DataGeneration != rec.DataGeneration ||
			result.DataOwnerOpID != rec.DataOwnerOpID || result.StorageAbsentVerified) {
			return fmt.Errorf("instance %q has invalid data verification result", id)
		}
	}
	if len(rec.OpOrder) != len(rec.MaxAttemptByOp) {
		return fmt.Errorf("instance %q op_order length %d != max_attempt_by_op length %d", id, len(rec.OpOrder), len(rec.MaxAttemptByOp))
	}
	seenOps := make(map[string]struct{}, len(rec.OpOrder))
	for _, op := range rec.OpOrder {
		if op == "" {
			return fmt.Errorf("instance %q op_order contains empty key", id)
		}
		if _, dup := seenOps[op]; dup {
			return fmt.Errorf("instance %q op_order contains duplicate %q", id, op)
		}
		seenOps[op] = struct{}{}
		if attempt, ok := rec.MaxAttemptByOp[op]; !ok || attempt <= 0 {
			return fmt.Errorf("instance %q op %q has invalid max attempt %d", id, op, attempt)
		}
	}
	if len(rec.StopOrder) != len(rec.CompletedStops) {
		return fmt.Errorf("instance %q stop_order length %d != completed_stops length %d", id, len(rec.StopOrder), len(rec.CompletedStops))
	}
	seenStops := make(map[string]struct{}, len(rec.StopOrder))
	for _, op := range rec.StopOrder {
		if op == "" {
			return fmt.Errorf("instance %q stop_order contains empty key", id)
		}
		if _, dup := seenStops[op]; dup {
			return fmt.Errorf("instance %q stop_order contains duplicate %q", id, op)
		}
		seenStops[op] = struct{}{}
		if sr, ok := rec.CompletedStops[op]; !ok || sr.OperationID == "" {
			return fmt.Errorf("instance %q completed_stops[%q] is invalid", id, op)
		}
	}
	if len(rec.RetiredOrder) != len(rec.RetiredEnsureOps) {
		return fmt.Errorf("instance %q retired_order length %d != retired_ensure_ops length %d", id, len(rec.RetiredOrder), len(rec.RetiredEnsureOps))
	}
	seenRetired := make(map[string]struct{}, len(rec.RetiredOrder))
	for _, op := range rec.RetiredOrder {
		if op == "" {
			return fmt.Errorf("instance %q retired_order contains empty key", id)
		}
		if _, dup := seenRetired[op]; dup {
			return fmt.Errorf("instance %q retired_order contains duplicate %q", id, op)
		}
		seenRetired[op] = struct{}{}
		if !rec.RetiredEnsureOps[op] {
			return fmt.Errorf("instance %q retired_ensure_ops[%q] is false or missing", id, op)
		}
	}
	if rec.PendingStopOpID == "" && len(rec.PriorPendingStopOpIDs) > 0 {
		return fmt.Errorf("instance %q has prior_pending_stop_op_ids without pending_stop_op_id", id)
	}
	if len(rec.PriorPendingStopOpIDs) > maxStopsPerInstance {
		return fmt.Errorf("instance %q prior_pending_stop_op_ids length %d exceeds limit %d", id, len(rec.PriorPendingStopOpIDs), maxStopsPerInstance)
	}
	seenPriorStops := make(map[string]struct{}, len(rec.PriorPendingStopOpIDs))
	for _, op := range rec.PriorPendingStopOpIDs {
		if op == "" {
			return fmt.Errorf("instance %q prior_pending_stop_op_ids contains empty key", id)
		}
		if op == rec.PendingStopOpID {
			return fmt.Errorf("instance %q prior_pending_stop_op_ids duplicates pending_stop_op_id %q", id, op)
		}
		if _, dup := seenPriorStops[op]; dup {
			return fmt.Errorf("instance %q prior_pending_stop_op_ids contains duplicate %q", id, op)
		}
		seenPriorStops[op] = struct{}{}
	}
	for op, tok := range rec.PendingStopTokens {
		if op == "" || tok == "" {
			return fmt.Errorf("instance %q pending_stop_tokens has empty key or value", id)
		}
		if _, inPrior := seenPriorStops[op]; op != rec.PendingStopOpID && !inPrior {
			return fmt.Errorf("instance %q pending_stop_tokens references non-pending stop %q", id, op)
		}
	}
	if rec.PendingResult != nil && rec.PendingResult.OperationID == "" {
		return fmt.Errorf("instance %q pending_result has empty operation_id", id)
	}
	if rec.LastResult != nil && rec.LastResult.OperationID == "" {
		return fmt.Errorf("instance %q last_result has empty operation_id", id)
	}
	return nil
}

func (t *opTracker) persistLocked() error {
	if t.statePath == "" {
		return nil
	}
	raw, dir, err := t.encodeAndPrepareWAL()
	if err != nil {
		return err
	}
	if err := t.writeAndRenameWAL(t.statePath, raw); err != nil {
		return err
	}
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("%w: sync node op state dir: %v", errUncertainPersist, err)
	}
	return nil
}

func (t *opTracker) persistTransactionalLocked() (pathRestored bool, err error) {
	if t.statePath == "" {
		return false, nil
	}
	fs := t.getFS()
	prevRaw, readErr := fs.ReadFile(t.statePath)
	hadPrev := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return true, fmt.Errorf("snapshot previous node op state: %w", readErr)
	}
	raw, dir, err := t.encodeAndPrepareWAL()
	if err != nil {
		return true, err
	}
	txPath := t.statePath + ".tx"
	bk := walTxBackup{Committed: false, HadPrev: hadPrev}
	if hadPrev {
		bk.Prev = json.RawMessage(prevRaw)
	}
	txJSON, merr := json.Marshal(bk)
	if merr != nil {
		return true, fmt.Errorf("encode node op tx backup: %w", merr)
	}
	txBytes := append([]byte{'0', '\n'}, txJSON...)
	if werr := t.writeAndRenameWALTemp(txPath+".tmp", txPath, txBytes); werr != nil {
		return true, fmt.Errorf("write node op tx backup: %w", werr)
	}
	if serr := t.syncDir(dir); serr != nil {
		if rerr := fs.Remove(txPath); rerr != nil && !os.IsNotExist(rerr) {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: sync tx backup dir: %v; remove tx backup: %v", errUncertainPersist, serr, rerr)
			return true, t.corruptErr
		}
		if cserr := t.syncDir(dir); cserr != nil {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: sync tx backup dir: %v; sync tx cleanup: %v", errUncertainPersist, serr, cserr)
			return true, t.corruptErr
		}
		return true, fmt.Errorf("sync node op tx backup dir (previous WAL intact): %w", serr)
	}
	if err := t.writeAndRenameWAL(t.statePath, raw); err != nil {
		if rerr := fs.Remove(txPath); rerr != nil && !os.IsNotExist(rerr) {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: %v; remove tx backup: %v", errUncertainPersist, err, rerr)
			return true, t.corruptErr
		}
		if serr := t.syncDir(dir); serr != nil {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: %v; sync tx cleanup: %v", errUncertainPersist, err, serr)
			return true, t.corruptErr
		}
		return true, err
	}
	if syncErr := t.syncDir(dir); syncErr != nil {
		restoredPath, _, durablyRestored, restoreErr := t.restoreFromTxLocked(dir, txPath, prevRaw, hadPrev)
		if durablyRestored {
			return true, fmt.Errorf("sync node op state dir (previous WAL durably restored): %w", syncErr)
		}
		t.corrupted = true
		t.corruptErr = fmt.Errorf("%w: sync dir: %v; restore previous WAL: %v", errUncertainPersist, syncErr, restoreErr)
		return restoredPath, t.corruptErr
	}
	if cerr := t.commitTx(txPath); cerr != nil {
		flagUncertain := errors.Is(cerr, errTxFlagUncertain)
		if flagUncertain {
			if werr := t.writeAndRenameWALTemp(txPath+".revert.tmp", txPath, txBytes); werr == nil {
				if serr := t.syncDir(dir); serr == nil {
					flagUncertain = false
				}
			}
		}
		restoredPath, stateSynced, durablyRestored, restoreErr := t.restoreFromTxLocked(dir, txPath, prevRaw, hadPrev)
		if durablyRestored {
			return true, fmt.Errorf("commit node op tx (previous WAL durably restored): %w", cerr)
		}
		if flagUncertain && !stateSynced {
			t.invalidateUncertainTxLocked(dir, txPath)
		}
		t.corrupted = true
		t.corruptErr = fmt.Errorf("%w: commit tx: %v; restore previous WAL: %v", errUncertainPersist, cerr, restoreErr)
		return restoredPath, t.corruptErr
	}
	return false, nil
}

func (t *opTracker) commitTx(txPath string) error {
	if t.commitTxFn != nil {
		return t.commitTxFn(txPath)
	}
	return t.commitTxFlag(txPath)
}

func (t *opTracker) commitTxFlag(txPath string) error {
	fs := t.getFS()
	f, err := fs.OpenFile(txPath, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte{'1'}, 0); err != nil {
		if rerr := revertTxFlagFile(fs, f, txPath); rerr != nil {
			return fmt.Errorf("%w: write tx commit flag: %v; revert failed: %v", errTxFlagUncertain, err, rerr)
		}
		return err
	}
	if err := f.Sync(); err != nil {
		if rerr := revertTxFlagFile(fs, f, txPath); rerr != nil {
			return fmt.Errorf("%w: sync tx commit flag: %v; revert failed: %v", errTxFlagUncertain, err, rerr)
		}
		return err
	}
	_ = f.Close()
	return nil
}

func revertTxFlagFile(fs walFS, f walFile, txPath string) error {
	var err1 error
	if f != nil {
		if _, werr := f.WriteAt([]byte{'0'}, 0); werr != nil {
			err1 = werr
		} else if serr := f.Sync(); serr != nil {
			err1 = serr
		}
		if cerr := f.Close(); cerr != nil && err1 == nil {
			err1 = cerr
		}
		if err1 == nil {
			return nil
		}
	}
	rf, oerr := fs.OpenFile(txPath, os.O_WRONLY, 0o600)
	if oerr != nil {
		return fmt.Errorf("primary revert (%v); reopen tx failed: %w", err1, oerr)
	}
	if _, werr := rf.WriteAt([]byte{'0'}, 0); werr != nil {
		_ = rf.Close()
		return fmt.Errorf("primary revert (%v); reopen write failed: %w", err1, werr)
	}
	if serr := rf.Sync(); serr != nil {
		_ = rf.Close()
		return fmt.Errorf("primary revert (%v); reopen sync failed: %w", err1, serr)
	}
	_ = rf.Close()
	return nil
}

func (t *opTracker) invalidateUncertainTxLocked(dir, txPath string) {
	fs := t.getFS()
	abortPath := txPath + ".abort"
	if err := t.writeAndRenameWALTemp(abortPath+".tmp", abortPath, []byte("abort\n")); err == nil {
		if serr := t.syncDir(dir); serr == nil {
			return
		}
	}
	if terr := fs.Truncate(txPath, 0); terr == nil {
		if f, err := fs.OpenFile(txPath, os.O_WRONLY, 0o600); err == nil {
			_ = f.Sync()
			_ = f.Close()
		}
		return
	}
	if f, err := fs.OpenFile(txPath, os.O_WRONLY, 0o600); err == nil {
		if _, werr := f.WriteAt([]byte{'0'}, 0); werr == nil {
			_ = f.Sync()
		}
		_ = f.Close()
	}
}

func (t *opTracker) restoreFromTxLocked(dir, txPath string, prevRaw []byte, hadPrev bool) (pathRestored, stateSynced, durablyRestored bool, err error) {
	fs := t.getFS()
	if hadPrev {
		if werr := t.writeAndRenameWALTemp(t.statePath+".restore.tmp", t.statePath, prevRaw); werr != nil {
			return false, false, false, werr
		}
	} else {
		if rerr := fs.Remove(t.statePath); rerr != nil && !os.IsNotExist(rerr) {
			return false, false, false, rerr
		}
	}
	if serr := t.syncDir(dir); serr != nil {
		return true, false, false, serr
	}
	if rerr := fs.Remove(txPath); rerr != nil && !os.IsNotExist(rerr) {
		return true, true, false, rerr
	}
	if serr := t.syncDir(dir); serr != nil {
		return true, true, false, serr
	}
	return true, true, true, nil
}

func (t *opTracker) encodeAndPrepareWAL() ([]byte, string, error) {
	t.orderList.materialize(&t.order)
	t.tombList.materialize(&t.tombstoneOrder)
	st := persistedOpState{
		Instances:         t.instances,
		Order:             t.order,
		DeletedTombstones: t.deletedTombstones,
		TombstoneOrder:    t.tombstoneOrder,
	}
	if len(st.DeletedTombstones) > 0 && len(st.TombstoneOrder) == 0 {
		st.TombstoneOrder = sortTombstoneKeysOldestFirst(st.DeletedTombstones)
	}
	if err := validatePersistedOpStateWithCaps(&st, t.instanceCap(), t.tombstoneCap()); err != nil {
		return nil, "", fmt.Errorf("validate node op state before write: %w", err)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return nil, "", fmt.Errorf("encode node op state: %w", err)
	}
	dir := filepath.Dir(t.statePath)
	if err := t.getFS().MkdirAll(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("mkdir node op state dir: %w", err)
	}
	return raw, dir, nil
}

func (t *opTracker) syncDir(dir string) error {
	if t.syncDirFn != nil {
		return t.syncDirFn(dir)
	}
	return t.getFS().SyncDir(dir)
}

func (t *opTracker) writeAndRenameWAL(dst string, raw []byte) error {
	return t.writeAndRenameWALTemp(dst+".tmp", dst, raw)
}

func (t *opTracker) writeAndRenameWALTemp(tmp, dst string, raw []byte) error {
	fs := t.getFS()
	f, err := fs.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("open node op state temp file: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = fs.Remove(tmp)
		return fmt.Errorf("write node op state temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = fs.Remove(tmp)
		return fmt.Errorf("sync node op state temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = fs.Remove(tmp)
		return fmt.Errorf("close node op state temp file: %w", err)
	}
	if err := fs.Rename(tmp, dst); err != nil {
		_ = fs.Remove(tmp)
		return fmt.Errorf("rename node op state: %w", err)
	}
	return nil
}

func syncDirectory(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // 节点状态目录由服务端配置限定
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func maxULIDOpBase(cur string, candidates ...string) string {
	best := cur
	bestU, hasBest := parseOpULID(best)
	for _, c := range candidates {
		base := opBaseOf(c)
		u, ok := parseOpULID(base)
		if !ok {
			continue
		}
		if !hasBest || u.Time() > bestU.Time() || (u.Time() == bestU.Time() && u.Compare(bestU) > 0) {
			best = base
			bestU = u
			hasBest = true
		}
	}
	return best
}

func buildDeletedTombstone(rec *instanceOpRecord) (deletedTombstone, bool) {
	if rec == nil {
		return deletedTombstone{}, false
	}
	wm := maxULIDOpBase("", rec.LastOpBase, rec.LastEnsureOpBase, rec.LastStoppedOpID, rec.PendingStopOpID)
	wm = maxULIDOpBase(wm, rec.PriorPendingStopOpIDs...)
	for op := range rec.MaxAttemptByOp {
		wm = maxULIDOpBase(wm, op)
	}
	for op := range rec.RetiredEnsureOps {
		wm = maxULIDOpBase(wm, op)
	}
	if wm == "" {
		wm = opBaseOf(rec.LastOpBase)
	}
	var lastAttempt int64
	if wm != "" && rec.MaxAttemptByOp != nil {
		lastAttempt = rec.MaxAttemptByOp[wm]
	}
	if rec.MaxFenceSeq == 0 && wm == "" {
		return deletedTombstone{}, false
	}
	return deletedTombstone{
		DataGeneration: rec.DataGeneration,
		DataOwnerOpID:  rec.DataOwnerOpID,
		DataTenantID:   rec.DataTenantID,
		MaxFenceSeq:    rec.MaxFenceSeq,
		LastOpBase:     wm,
		LastAttempt:    lastAttempt,
	}, true
}
