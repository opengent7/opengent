package nodeagent

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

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

type walDirWriteChecker interface {
	CheckDirWritable(dir string) error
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
func (osWalFS) CheckDirWritable(dir string) error            { return unix.Access(dir, unix.W_OK) }

var walFrameMagic = [4]byte{'O', 'G', 'W', '1'}

func walLogPath(statePath string) string {
	if statePath == "" {
		return ""
	}
	dir, base := filepath.Split(statePath)
	if base == opStateFileName {
		return filepath.Join(dir, opStateWALFileName)
	}
	ext := filepath.Ext(base)
	if ext != "" {
		return filepath.Join(dir, strings.TrimSuffix(base, ext)+".wal")
	}
	return statePath + ".wal"
}

func walFrameCRC(headerPrefix, payload []byte) uint32 {
	h := crc32.NewIEEE()
	_, _ = h.Write(headerPrefix)
	_, _ = h.Write(payload)
	return h.Sum32()
}

func encodeWALFrame(frame walDeltaFrame) ([]byte, error) {
	payload, err := json.Marshal(frame)
	if err != nil {
		return nil, fmt.Errorf("encode node op wal delta: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxWALFramePayloadBytes {
		return nil, fmt.Errorf("node op wal delta size %d out of bounds", len(payload))
	}
	buf := make([]byte, walFrameHeaderSize+len(payload))
	copy(buf[0:4], walFrameMagic[:])
	binary.LittleEndian.PutUint32(buf[4:8], uint32(len(payload))) //nolint:gosec // bounded by maxWALFramePayloadBytes
	crc := walFrameCRC(buf[0:8], payload)
	binary.LittleEndian.PutUint32(buf[8:12], crc)
	copy(buf[walFrameHeaderSize:], payload)
	return buf, nil
}

func isAllZeros(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func isPartialWALHeader(b []byte) bool {
	if len(b) == 0 || len(b) >= walFrameHeaderSize {
		return false
	}
	if isAllZeros(b) {
		return true
	}
	if len(b) < len(walFrameMagic) {
		return bytes.Equal(b, walFrameMagic[:len(b)])
	}
	if !bytes.Equal(b[:len(walFrameMagic)], walFrameMagic[:]) {
		return false
	}
	if len(b) >= 8 {
		n := binary.LittleEndian.Uint32(b[4:8])
		if n == 0 || n > maxWALFramePayloadBytes {
			return false
		}
	}
	return true
}

func (t *opTracker) getFS() walFS {
	if t.fs != nil {
		return t.fs
	}
	return osWalFS{}
}

func (t *opTracker) compactMaxBytes() int64 {
	if t.walCompactMaxBytes > 0 {
		return t.walCompactMaxBytes
	}
	return defaultWALCompactMaxBytes
}

func (t *opTracker) compactMaxRecords() int {
	if t.walCompactMaxRecords > 0 {
		return t.walCompactMaxRecords
	}
	return defaultWALCompactMaxRecords
}

type walReplaySummary struct {
	appliedRecords int
	lastSeq        uint64
	validBytes     int64
	staleOnly      bool
	needTruncate   bool
}

func replayWALBytes(raw []byte, st *persistedOpState, orderList, tombList *opOrderList, baseEpoch, baseSeq uint64, instCap, tombCap int) (walReplaySummary, error) {
	var (
		off             int
		sawCurrentEpoch bool
		staleOnly       bool
		expectedSeq     = baseSeq + 1
		appliedRecords  int
		needTruncate    bool
	)
	for off < len(raw) {
		rem := len(raw) - off
		if rem < walFrameHeaderSize {
			if isPartialWALHeader(raw[off:]) {
				needTruncate = true
				break
			}
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal trailing header at offset %d", off)
		}
		if !bytes.Equal(raw[off:off+4], walFrameMagic[:]) {
			if isAllZeros(raw[off:]) {
				needTruncate = true
				break
			}
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal magic at offset %d", off)
		}
		payloadLen := binary.LittleEndian.Uint32(raw[off+4 : off+8])
		if payloadLen == 0 || payloadLen > maxWALFramePayloadBytes {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal frame length %d at offset %d", payloadLen, off)
		}
		frameSize := walFrameHeaderSize + int(payloadLen)
		if rem < frameSize {
			needTruncate = true
			break
		}
		wantCRC := binary.LittleEndian.Uint32(raw[off+8 : off+12])
		payload := raw[off+walFrameHeaderSize : off+frameSize]
		gotCRC := walFrameCRC(raw[off:off+8], payload)
		if gotCRC != wantCRC {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal frame crc mismatch at offset %d", off)
		}
		trimmed := bytes.TrimSpace(payload)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal frame json at offset %d", off)
		}
		var frame walDeltaFrame
		if err := json.Unmarshal(trimmed, &frame); err != nil {
			return walReplaySummary{}, fmt.Errorf("decode node op wal frame at offset %d: %w", off, err)
		}
		if frame.Epoch < baseEpoch {
			if sawCurrentEpoch {
				return walReplaySummary{}, fmt.Errorf("corrupted node op wal epoch regressed from %d to %d at offset %d", baseEpoch, frame.Epoch, off)
			}
			staleOnly = true
			off += frameSize
			continue
		}
		if frame.Epoch > baseEpoch {
			return walReplaySummary{}, fmt.Errorf("node op wal frame epoch %d exceeds checkpoint epoch %d at offset %d", frame.Epoch, baseEpoch, off)
		}
		if staleOnly {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal mixed epochs at offset %d", off)
		}
		if frame.Seq != expectedSeq {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal sequence %d != expected %d at offset %d", frame.Seq, expectedSeq, off)
		}
		if err := applyWALDeltaFrame(st, orderList, tombList, &frame, instCap, tombCap); err != nil {
			return walReplaySummary{}, fmt.Errorf("apply node op wal frame seq=%d at offset %d: %w", frame.Seq, off, err)
		}
		sawCurrentEpoch = true
		expectedSeq++
		appliedRecords++
		off += frameSize
	}
	if staleOnly && !sawCurrentEpoch {
		return walReplaySummary{
			lastSeq:   baseSeq,
			staleOnly: true,
		}, nil
	}
	return walReplaySummary{
		appliedRecords: appliedRecords,
		lastSeq:        expectedSeq - 1,
		validBytes:     int64(off),
		needTruncate:   needTruncate,
	}, nil
}

func validateDeltaFrame(frame *walDeltaFrame) error {
	if frame == nil || (len(frame.Ops) == 0 && len(frame.ClearPendingIDs) == 0) {
		return errors.New("empty wal delta frame")
	}
	for i := range frame.Ops {
		op := &frame.Ops[i]
		if op.InstanceID == "" {
			return errors.New("wal delta op has empty instance id")
		}
		if op.Record != nil {
			if err := validateInstanceOpRecord(op.InstanceID, op.Record); err != nil {
				return err
			}
		} else if !op.ClearPendingResult && op.SetRuntimeToken == "" && op.SetRuntimeTokenOp == "" {
			return fmt.Errorf("wal delta op for %q has no mutation", op.InstanceID)
		}
		if op.EvictedTomb != nil {
			if op.EvictedID == "" {
				return errors.New("wal delta op has evicted_tomb without evict_id")
			}
			if err := validateDeletedTombstone(op.EvictedID, *op.EvictedTomb); err != nil {
				return err
			}
		}
	}
	for _, id := range frame.ClearPendingIDs {
		if id == "" {
			return errors.New("wal delta clear_pending_ids contains empty instance id")
		}
	}
	return nil
}

func applyWALDeltaFrame(st *persistedOpState, orderList, tombList *opOrderList, frame *walDeltaFrame, instCap, tombCap int) error {
	if err := validateDeltaFrame(frame); err != nil {
		return err
	}
	if st.Instances == nil {
		st.Instances = map[string]*instanceOpRecord{}
	}
	if st.DeletedTombstones == nil {
		st.DeletedTombstones = map[string]deletedTombstone{}
	}
	for i := range frame.Ops {
		op := &frame.Ops[i]
		if op.EvictedID != "" {
			if op.EvictedID == op.InstanceID {
				return fmt.Errorf("wal delta evict_id %q matches instance id", op.EvictedID)
			}
			if _, exists := st.Instances[op.EvictedID]; !exists {
				return fmt.Errorf("wal delta evict_id %q missing from instances", op.EvictedID)
			}
			if n := orderList.nodes[op.EvictedID]; n != nil {
				orderList.removeNode(&st.Order, n)
			}
			delete(st.Instances, op.EvictedID)
		}
		if op.RemoveInstTomb {
			if _, exists := st.DeletedTombstones[op.InstanceID]; !exists {
				return fmt.Errorf("wal delta rm_tomb %q missing from deleted_tombstones", op.InstanceID)
			}
			if tn := tombList.nodes[op.InstanceID]; tn != nil {
				tombList.removeNode(&st.TombstoneOrder, tn)
			}
			delete(st.DeletedTombstones, op.InstanceID)
		}
		if op.PoppedTombID != "" {
			if _, exists := st.DeletedTombstones[op.PoppedTombID]; !exists {
				return fmt.Errorf("wal delta pop_tomb_id %q missing from deleted_tombstones", op.PoppedTombID)
			}
			if tn := tombList.nodes[op.PoppedTombID]; tn != nil {
				tombList.removeNode(&st.TombstoneOrder, tn)
			}
			delete(st.DeletedTombstones, op.PoppedTombID)
		}
		if op.EvictedTomb != nil {
			if _, exists := st.Instances[op.EvictedID]; exists {
				return fmt.Errorf("wal delta evicted tombstone %q still in instances", op.EvictedID)
			}
			if _, exists := st.DeletedTombstones[op.EvictedID]; !exists {
				if len(st.DeletedTombstones) >= tombCap {
					return fmt.Errorf("wal delta tombstones exceed limit %d", tombCap)
				}
				tombList.appendID(&st.TombstoneOrder, op.EvictedID)
			}
			st.DeletedTombstones[op.EvictedID] = *op.EvictedTomb
		}
		if op.Record != nil {
			if _, hasTomb := st.DeletedTombstones[op.InstanceID]; hasTomb {
				return fmt.Errorf("wal delta instance %q still in deleted_tombstones", op.InstanceID)
			}
			if _, exists := st.Instances[op.InstanceID]; !exists {
				if len(st.Instances) >= instCap {
					return fmt.Errorf("wal delta instances exceed limit %d", instCap)
				}
				st.Instances[op.InstanceID] = op.Record
				orderList.appendID(&st.Order, op.InstanceID)
			} else {
				st.Instances[op.InstanceID] = op.Record
				if op.TouchOrder {
					orderList.touchWithUndo(&st.Order, op.InstanceID)
				}
			}
			continue
		}
		rec := st.Instances[op.InstanceID]
		if rec == nil {
			return fmt.Errorf("wal delta update references missing instance %q", op.InstanceID)
		}
		if op.SetRuntimeToken != "" || op.SetRuntimeTokenOp != "" {
			rec.LastContainerToken = op.SetRuntimeToken
			rec.LastContainerTokenOp = op.SetRuntimeTokenOp
		}
		if op.ClearPendingResult {
			rec.PendingResult = nil
		}
	}
	for _, id := range frame.ClearPendingIDs {
		rec := st.Instances[id]
		if rec == nil {
			return fmt.Errorf("wal delta clear_pending_ids references missing instance %q", id)
		}
		rec.PendingResult = nil
	}
	return nil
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

	fs := t.getFS()
	var (
		st               persistedOpState
		checkpointExists bool
	)
	raw, err := fs.ReadFile(p)
	if err == nil {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("validate node op state %s: top-level JSON value must be an object", p)
			t.mu.Unlock()
			return t.corruptErr
		}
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
		checkpointExists = true
	} else if !os.IsNotExist(err) {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("read node op state %s: %w", p, err)
		t.mu.Unlock()
		return t.corruptErr
	}

	if st.Instances == nil {
		st.Instances = map[string]*instanceOpRecord{}
	}
	if st.DeletedTombstones == nil {
		st.DeletedTombstones = map[string]deletedTombstone{}
	}
	var orderList, tombList opOrderList
	orderList.rebuildFromSlice(&st.Order)
	tombList.rebuildFromSlice(&st.TombstoneOrder)

	walPath := walLogPath(p)
	var (
		replayRes        walReplaySummary
		walNeedsReset    bool
		walHasPendTrunc  bool
		walPendTruncTo   int64
		walReplayedValid bool
	)
	walRaw, walErr := fs.ReadFile(walPath)
	if walErr == nil {
		if len(walRaw) > 0 {
			var rerr error
			replayRes, rerr = replayWALBytes(walRaw, &st, &orderList, &tombList, st.WALEpoch, st.WALSeq, t.instanceCap(), t.tombstoneCap())
			if rerr != nil {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("replay node op wal %s: %w", walPath, rerr)
				t.mu.Unlock()
				return t.corruptErr
			}
			if replayRes.staleOnly {
				if remErr := fs.Remove(walPath); remErr != nil && !os.IsNotExist(remErr) {
					walNeedsReset = true
				}
			} else {
				if replayRes.appliedRecords > 0 {
					walReplayedValid = true
				}
				if replayRes.needTruncate {
					if terr := truncateAndSyncWAL(fs, walPath, replayRes.validBytes); terr != nil {
						walHasPendTrunc = true
						walPendTruncTo = replayRes.validBytes
					}
				}
			}
		}
	} else if !os.IsNotExist(walErr) {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("read node op wal %s: %w", walPath, walErr)
		t.mu.Unlock()
		return t.corruptErr
	}

	if !checkpointExists && !walReplayedValid {
		t.mu.Lock()
		t.corrupted = false
		t.corruptErr = nil
		t.walEpoch = 0
		t.walSeq = 0
		t.walBytes = 0
		t.walRecords = 0
		t.walBaseSynced = false
		t.walBasePath = ""
		t.walFileSyncedDir = false
		t.walNeedsReset = walNeedsReset
		t.walHasPendingTrunc = walHasPendTrunc
		t.walPendingTruncTo = walPendTruncTo
		t.walNextCompactAt = 0
		t.mu.Unlock()
		return nil
	}

	orderList.materialize(&st.Order)
	tombList.materialize(&st.TombstoneOrder)
	if walReplayedValid {
		if err := validatePersistedOpStateWithCaps(&st, t.instanceCap(), t.tombstoneCap()); err != nil {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("validate replayed node op state %s: %w", p, err)
			t.mu.Unlock()
			return t.corruptErr
		}
	}

	normalized := normalizeLegacyRejectedStops(&st)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.corrupted = false
	t.corruptErr = nil
	t.instances = st.Instances
	t.order = st.Order
	t.orderList.rebuildFromSlice(&t.order)
	t.deletedTombstones = st.DeletedTombstones
	t.tombstoneOrder = st.TombstoneOrder
	t.tombList.rebuildFromSlice(&t.tombstoneOrder)
	t.walEpoch = st.WALEpoch
	if replayRes.appliedRecords > 0 {
		t.walSeq = replayRes.lastSeq
	} else {
		t.walSeq = st.WALSeq
	}
	t.walBytes = replayRes.validBytes
	t.walRecords = replayRes.appliedRecords
	t.walBaseSynced = true
	t.walBasePath = p
	t.walFileSyncedDir = false
	t.walNeedsReset = walNeedsReset
	t.walHasPendingTrunc = walHasPendTrunc
	t.walPendingTruncTo = walPendTruncTo
	t.walNextCompactAt = 0
	if normalized {
		if perr := t.persistLocked(); perr != nil {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("persist normalized node op state %s: %w", p, perr)
			return t.corruptErr
		}
	}
	return nil
}

func truncateAndSyncWAL(fs walFS, walPath string, size int64) error {
	if err := fs.Truncate(walPath, size); err != nil {
		return err
	}
	f, err := fs.OpenFile(walPath, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	serr := f.Sync()
	_ = f.Close()
	return serr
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

func validateDeletedTombstone(id string, tomb deletedTombstone) error {
	if id == "" {
		return errors.New("deleted_tombstones contains empty instance id")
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
	return nil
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
		if err := validateDeletedTombstone(id, tomb); err != nil {
			return err
		}
		if _, dup := st.Instances[id]; dup {
			return fmt.Errorf("instance %q appears in both instances and deleted_tombstones", id)
		}
		if _, inOrder := seenTombs[id]; !inOrder {
			return fmt.Errorf("deleted tombstone %q missing from tombstone_order", id)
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

func (t *opTracker) persistDeltaLocked(frame walDeltaFrame, transactional bool) (bool, error) {
	if t.statePath == "" {
		return false, nil
	}
	if t.syncDirFn != nil || t.commitTxFn != nil || !t.walBaseSynced || t.walBasePath != t.statePath {
		if transactional {
			return t.persistTransactionalLocked()
		}
		if err := t.persistLocked(); err != nil {
			return !errors.Is(err, errUncertainPersist), err
		}
		return false, nil
	}
	return t.appendDeltaLocked(frame)
}

func (t *opTracker) appendDeltaLocked(frame walDeltaFrame) (bool, error) {
	if err := validateDeltaFrame(&frame); err != nil {
		return true, fmt.Errorf("validate node op wal delta before write: %w", err)
	}
	frame.Epoch = t.walEpoch
	frame.Seq = t.walSeq + 1
	raw, err := encodeWALFrame(frame)
	if err != nil {
		return true, err
	}
	fs := t.getFS()
	dir := filepath.Dir(t.statePath)
	walPath := walLogPath(t.statePath)

	if t.walNeedsReset {
		if rerr := fs.Remove(walPath); rerr != nil && !os.IsNotExist(rerr) {
			if terr := truncateAndSyncWAL(fs, walPath, 0); terr != nil {
				return true, fmt.Errorf("reset stale node op wal %s: %w", walPath, terr)
			}
		}
		t.walNeedsReset = false
		t.walFileSyncedDir = false
		t.walBytes = 0
		t.walRecords = 0
	}
	if t.walHasPendingTrunc {
		if terr := truncateAndSyncWAL(fs, walPath, t.walPendingTruncTo); terr != nil {
			return true, fmt.Errorf("truncate partial tail of node op wal %s: %w", walPath, terr)
		}
		t.walHasPendingTrunc = false
	}
	if !t.walFileSyncedDir {
		if err := fs.MkdirAll(dir, 0o700); err != nil {
			return true, fmt.Errorf("mkdir node op state dir: %w", err)
		}
	}
	if checker, ok := fs.(walDirWriteChecker); ok {
		if err := checker.CheckDirWritable(dir); err != nil {
			if errors.Is(err, unix.ENOENT) {
				if mkErr := fs.MkdirAll(dir, 0o700); mkErr != nil {
					return true, fmt.Errorf("mkdir node op state dir: %w", mkErr)
				}
				if err = checker.CheckDirWritable(dir); err != nil {
					return true, fmt.Errorf("node op state dir not writable: %w", err)
				}
			} else {
				return true, fmt.Errorf("node op state dir not writable: %w", err)
			}
		}
	}

	f, err := fs.OpenFile(walPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return true, fmt.Errorf("open node op wal %s: %w", walPath, err)
	}
	prevSize := t.walBytes
	needDirSync := !t.walFileSyncedDir
	n, werr := f.Write(raw)
	if werr != nil || n != len(raw) {
		_ = f.Close()
		if werr == nil {
			werr = fmt.Errorf("short write to node op wal: %d < %d", n, len(raw))
		}
		if t.revertDeltaAppendLocked(fs, walPath, prevSize) {
			return true, fmt.Errorf("write node op wal %s: %w", walPath, werr)
		}
		t.corrupted = true
		t.corruptErr = fmt.Errorf("%w: write node op wal %s: %v", errUncertainPersist, walPath, werr)
		return false, t.corruptErr
	}
	if serr := f.Sync(); serr != nil {
		_ = f.Close()
		if t.revertDeltaAppendLocked(fs, walPath, prevSize) {
			return true, fmt.Errorf("sync node op wal %s: %w", walPath, serr)
		}
		t.corrupted = true
		t.corruptErr = fmt.Errorf("%w: sync node op wal %s: %v", errUncertainPersist, walPath, serr)
		return false, t.corruptErr
	}
	_ = f.Close()
	if needDirSync {
		if derr := t.syncDir(dir); derr != nil {
			if t.revertDeltaAppendLocked(fs, walPath, prevSize) {
				if prevSize == 0 {
					_ = fs.Remove(walPath)
				}
				return true, fmt.Errorf("sync node op wal dir %s: %w", dir, derr)
			}
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: sync node op wal dir %s: %v", errUncertainPersist, dir, derr)
			return false, t.corruptErr
		}
		t.walFileSyncedDir = true
	}

	t.walSeq = frame.Seq
	t.walBytes = prevSize + int64(len(raw))
	t.walRecords++
	t.orderList.materialize(&t.order)
	t.tombList.materialize(&t.tombstoneOrder)

	if t.shouldCompactLocked() {
		if cerr := t.compactLocked(); cerr != nil {
			t.walNextCompactAt = t.walRecords + 256
		}
	}
	return false, nil
}

func (t *opTracker) revertDeltaAppendLocked(fs walFS, walPath string, prevSize int64) bool {
	if err := truncateAndSyncWAL(fs, walPath, prevSize); err == nil {
		return true
	}
	if err := truncateAndSyncWAL(fs, walPath, prevSize); err == nil {
		return true
	}
	if f, err := fs.OpenFile(walPath, os.O_WRONLY, 0o600); err == nil {
		_, _ = f.WriteAt([]byte{0xff, 0xff, 0xff, 0xff}, prevSize)
		_ = f.Sync()
		_ = f.Close()
	}
	return false
}

func (t *opTracker) shouldCompactLocked() bool {
	if t.walNextCompactAt > 0 && t.walRecords < t.walNextCompactAt {
		return false
	}
	return t.walBytes >= t.compactMaxBytes() || t.walRecords >= t.compactMaxRecords()
}

func (t *opTracker) compactLocked() error {
	if t.statePath == "" {
		return nil
	}
	nextEpoch := t.walEpoch + 1
	raw, dir, err := t.encodeAndPrepareWALWithEpoch(nextEpoch)
	if err != nil {
		return err
	}
	if err := t.writeAndRenameWAL(t.statePath, raw); err != nil {
		return err
	}
	if err := t.syncDir(dir); err != nil {
		return err
	}
	t.walEpoch = nextEpoch
	t.walSeq = 0
	t.walBytes = 0
	t.walRecords = 0
	t.walBaseSynced = true
	t.walBasePath = t.statePath
	t.walFileSyncedDir = false
	t.walNextCompactAt = 0
	t.walHasPendingTrunc = false

	fs := t.getFS()
	walPath := walLogPath(t.statePath)
	if rerr := fs.Remove(walPath); rerr != nil && !os.IsNotExist(rerr) {
		if terr := truncateAndSyncWAL(fs, walPath, 0); terr != nil {
			t.walNeedsReset = true
			return nil
		}
		t.walNeedsReset = false
		return nil
	}
	t.walNeedsReset = false
	_ = t.syncDir(dir)
	return nil
}

func (t *opTracker) resetWALAfterCheckpointLocked(nextEpoch uint64) {
	hadWAL := t.walRecords > 0 || t.walBytes > 0 || t.walNeedsReset || t.walHasPendingTrunc
	t.walEpoch = nextEpoch
	t.walSeq = 0
	t.walBytes = 0
	t.walRecords = 0
	t.walBaseSynced = true
	t.walBasePath = t.statePath
	t.walFileSyncedDir = false
	t.walNextCompactAt = 0
	t.walHasPendingTrunc = false
	t.walNeedsReset = false
	if hadWAL {
		walPath := walLogPath(t.statePath)
		if rerr := t.getFS().Remove(walPath); rerr != nil && !os.IsNotExist(rerr) {
			t.walNeedsReset = true
		}
	}
}

func (t *opTracker) persistLocked() error {
	if t.statePath == "" {
		return nil
	}
	nextEpoch := t.walEpoch + 1
	raw, dir, err := t.encodeAndPrepareWALWithEpoch(nextEpoch)
	if err != nil {
		return err
	}
	if err := t.writeAndRenameWAL(t.statePath, raw); err != nil {
		return err
	}
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("%w: sync node op state dir: %v", errUncertainPersist, err)
	}
	t.resetWALAfterCheckpointLocked(nextEpoch)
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
	nextEpoch := t.walEpoch + 1
	raw, dir, err := t.encodeAndPrepareWALWithEpoch(nextEpoch)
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
	t.resetWALAfterCheckpointLocked(nextEpoch)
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

func (t *opTracker) encodeAndPrepareWALWithEpoch(epoch uint64) ([]byte, string, error) {
	t.orderList.materialize(&t.order)
	t.tombList.materialize(&t.tombstoneOrder)
	st := persistedOpState{
		Instances:         t.instances,
		Order:             t.order,
		DeletedTombstones: t.deletedTombstones,
		TombstoneOrder:    t.tombstoneOrder,
		WALEpoch:          epoch,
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
