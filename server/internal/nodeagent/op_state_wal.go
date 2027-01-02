package nodeagent

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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

var (
	walFrameMagic          = [4]byte{'O', 'G', 'W', '2'}
	opStateV2SentinelBytes = []byte(`{"format_version":2,"instances":"v2_wal_active_downgrade_requires_migration"}`)
)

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

func walV2CheckpointPath(statePath string) string {
	if statePath == "" {
		return ""
	}
	dir, base := filepath.Split(statePath)
	if base == opStateFileName {
		return filepath.Join(dir, opStateV2FileName)
	}
	ext := filepath.Ext(base)
	if ext != "" {
		return filepath.Join(dir, strings.TrimSuffix(base, ext)+".v2"+ext)
	}
	return statePath + ".v2"
}

func walAbortPath(walPath string) string {
	return walPath + ".abort"
}

func isV2DowngradeSentinel(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var s struct {
		FormatVersion int    `json:"format_version"`
		Instances     string `json:"instances"`
	}
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return false
	}
	return s.FormatVersion == opStateCheckpointVersion && s.Instances != ""
}

func walFileSize(f walFile) (int64, bool, error) {
	if sf, ok := f.(interface{ Stat() (os.FileInfo, error) }); ok {
		st, err := sf.Stat()
		if err != nil {
			return 0, true, err
		}
		return st.Size(), true, nil
	}
	if sg, ok := f.(interface{ FileSize() (int64, error) }); ok {
		sz, err := sg.FileSize()
		if err != nil {
			return 0, true, err
		}
		return sz, true, nil
	}
	return 0, false, nil
}

func walHeaderCRC(headerPrefix []byte) uint32 {
	return crc32.ChecksumIEEE(headerPrefix)
}

func walPayloadCRC(headerWithCRC, payload []byte) uint32 {
	h := crc32.NewIEEE()
	_, _ = h.Write(headerWithCRC)
	_, _ = h.Write(payload)
	return h.Sum32()
}

func isValidWALFlag(flags uint32) bool {
	return flags == walFlagCommitted || flags == walFlagTxPrepared || flags == walFlagTxCommit
}

func encodeWALFrameWithFlags(flags uint32, payload []byte) ([]byte, error) {
	if !isValidWALFlag(flags) {
		return nil, fmt.Errorf("invalid node op wal frame flags %d", flags)
	}
	if len(payload) == 0 || len(payload) > maxWALFramePayloadBytes {
		return nil, fmt.Errorf("node op wal frame size %d out of bounds", len(payload))
	}
	buf := make([]byte, walFrameHeaderSize+len(payload))
	copy(buf[0:4], walFrameMagic[:])
	binary.LittleEndian.PutUint32(buf[4:8], flags)
	binary.LittleEndian.PutUint32(buf[8:12], uint32(len(payload))) //nolint:gosec // bounded by maxWALFramePayloadBytes
	binary.LittleEndian.PutUint32(buf[12:16], walHeaderCRC(buf[0:12]))
	binary.LittleEndian.PutUint32(buf[16:20], walPayloadCRC(buf[0:16], payload))
	copy(buf[walFrameHeaderSize:], payload)
	return buf, nil
}

func encodeWALFrame(frame walDeltaFrame) ([]byte, error) {
	return encodeWALDeltaFrameWithFlags(walFlagCommitted, frame)
}

func encodeWALDeltaFrameWithFlags(flags uint32, frame walDeltaFrame) ([]byte, error) {
	payload, err := json.Marshal(frame)
	if err != nil {
		return nil, fmt.Errorf("encode node op wal delta: %w", err)
	}
	return encodeWALFrameWithFlags(flags, payload)
}

func encodeWALTxCommitFrame(epoch, seq uint64) ([]byte, error) {
	payload, err := json.Marshal(walTxCommitMarker{Epoch: epoch, Seq: seq})
	if err != nil {
		return nil, fmt.Errorf("encode node op wal tx commit: %w", err)
	}
	return encodeWALFrameWithFlags(walFlagTxCommit, payload)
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
		flags := binary.LittleEndian.Uint32(b[4:8])
		if !isValidWALFlag(flags) {
			return false
		}
	}
	if len(b) >= 12 {
		n := binary.LittleEndian.Uint32(b[8:12])
		if n == 0 || n > maxWALFramePayloadBytes {
			return false
		}
	}
	if len(b) >= 16 {
		wantHdrCRC := binary.LittleEndian.Uint32(b[12:16])
		if walHeaderCRC(b[0:12]) != wantHdrCRC {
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
	abortConsumed  bool
}

type pendingPreparedTx struct {
	frame    walDeltaFrame
	startOff int
	stale    bool
}

func replayWALBytes(raw []byte, st *persistedOpState, orderList, tombList *opOrderList, baseEpoch, baseSeq uint64, instCap, tombCap int, abortedTx *walTxCommitMarker) (walReplaySummary, error) {
	var (
		off              int
		sawCurrentEpoch  bool
		staleOnly        bool
		staleEpoch       uint64
		staleExpectedSeq uint64 = 1
		expectedSeq             = baseSeq + 1
		appliedRecords   int
		needTruncate     bool
		abortConsumed    bool
		pendingTx        *pendingPreparedTx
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
		flags := binary.LittleEndian.Uint32(raw[off+4 : off+8])
		payloadLen := binary.LittleEndian.Uint32(raw[off+8 : off+12])
		wantHdrCRC := binary.LittleEndian.Uint32(raw[off+12 : off+16])
		if walHeaderCRC(raw[off:off+12]) != wantHdrCRC {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal header crc mismatch at offset %d", off)
		}
		if !isValidWALFlag(flags) {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal frame flags %d at offset %d", flags, off)
		}
		if payloadLen == 0 || payloadLen > maxWALFramePayloadBytes {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal frame length %d at offset %d", payloadLen, off)
		}
		frameSize := walFrameHeaderSize + int(payloadLen)
		if rem < frameSize {
			needTruncate = true
			break
		}
		wantPayloadCRC := binary.LittleEndian.Uint32(raw[off+16 : off+20])
		payload := raw[off+walFrameHeaderSize : off+frameSize]
		if walPayloadCRC(raw[off:off+16], payload) != wantPayloadCRC {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal payload crc mismatch at offset %d", off)
		}
		trimmed := bytes.TrimSpace(payload)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal frame json at offset %d", off)
		}

		if flags == walFlagTxCommit {
			if pendingTx == nil {
				return walReplaySummary{}, fmt.Errorf("corrupted node op wal stray tx commit at offset %d", off)
			}
			var marker walTxCommitMarker
			if err := json.Unmarshal(trimmed, &marker); err != nil {
				return walReplaySummary{}, fmt.Errorf("decode node op wal tx commit at offset %d: %w", off, err)
			}
			if marker.Epoch != pendingTx.frame.Epoch || marker.Seq != pendingTx.frame.Seq {
				return walReplaySummary{}, fmt.Errorf("corrupted node op wal tx commit (%d,%d) != prepared (%d,%d) at offset %d",
					marker.Epoch, marker.Seq, pendingTx.frame.Epoch, pendingTx.frame.Seq, off)
			}
			isAborted := abortedTx != nil && abortedTx.Epoch == marker.Epoch && abortedTx.Seq == marker.Seq
			if isAborted {
				if off+frameSize != len(raw) {
					return walReplaySummary{}, fmt.Errorf("corrupted node op wal aborted tx (%d,%d) followed by additional records at offset %d", marker.Epoch, marker.Seq, off)
				}
				off = pendingTx.startOff
				pendingTx = nil
				needTruncate = true
				abortConsumed = true
				break
			}
			if pendingTx.stale {
				staleExpectedSeq++
				pendingTx = nil
				off += frameSize
				continue
			}
			if err := applyWALDeltaFrame(st, orderList, tombList, &pendingTx.frame, instCap, tombCap); err != nil {
				return walReplaySummary{}, fmt.Errorf("apply node op wal prepared frame seq=%d at offset %d: %w", pendingTx.frame.Seq, off, err)
			}
			sawCurrentEpoch = true
			expectedSeq++
			appliedRecords++
			pendingTx = nil
			off += frameSize
			continue
		}

		if pendingTx != nil {
			return walReplaySummary{}, fmt.Errorf("corrupted node op wal uncommitted prepared frame (%d,%d) followed by non-commit frame at offset %d",
				pendingTx.frame.Epoch, pendingTx.frame.Seq, off)
		}

		var frame walDeltaFrame
		if err := json.Unmarshal(trimmed, &frame); err != nil {
			return walReplaySummary{}, fmt.Errorf("decode node op wal frame at offset %d: %w", off, err)
		}
		if err := validateDeltaFrame(&frame); err != nil {
			return walReplaySummary{}, fmt.Errorf("validate node op wal frame seq=%d at offset %d: %w", frame.Seq, off, err)
		}
		if frame.Epoch < baseEpoch {
			if sawCurrentEpoch {
				return walReplaySummary{}, fmt.Errorf("corrupted node op wal epoch regressed from %d to %d at offset %d", baseEpoch, frame.Epoch, off)
			}
			if !staleOnly {
				staleOnly = true
				staleEpoch = frame.Epoch
				staleExpectedSeq = 1
			} else if frame.Epoch != staleEpoch {
				return walReplaySummary{}, fmt.Errorf("corrupted node op wal stale epoch changed from %d to %d at offset %d", staleEpoch, frame.Epoch, off)
			}
			if frame.Seq != staleExpectedSeq {
				return walReplaySummary{}, fmt.Errorf("corrupted node op wal stale sequence %d != expected %d at offset %d", frame.Seq, staleExpectedSeq, off)
			}
			if flags == walFlagTxPrepared {
				pendingTx = &pendingPreparedTx{frame: frame, startOff: off, stale: true}
			} else {
				staleExpectedSeq++
			}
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
		if flags == walFlagTxPrepared {
			pendingTx = &pendingPreparedTx{frame: frame, startOff: off, stale: false}
			off += frameSize
			continue
		}
		if err := applyWALDeltaFrame(st, orderList, tombList, &frame, instCap, tombCap); err != nil {
			return walReplaySummary{}, fmt.Errorf("apply node op wal frame seq=%d at offset %d: %w", frame.Seq, off, err)
		}
		sawCurrentEpoch = true
		expectedSeq++
		appliedRecords++
		off += frameSize
	}

	if pendingTx != nil {
		off = pendingTx.startOff
		needTruncate = true
		if abortedTx != nil && abortedTx.Epoch == pendingTx.frame.Epoch && abortedTx.Seq == pendingTx.frame.Seq {
			abortConsumed = true
		}
	}
	if staleOnly && !sawCurrentEpoch {
		return walReplaySummary{
			lastSeq:       baseSeq,
			staleOnly:     true,
			abortConsumed: abortConsumed,
		}, nil
	}
	return walReplaySummary{
		appliedRecords: appliedRecords,
		lastSeq:        expectedSeq - 1,
		validBytes:     int64(off),
		needTruncate:   needTruncate,
		abortConsumed:  abortConsumed,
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

func estimateDeltaOpsBytes(ops []walDeltaOp) int {
	total := 64
	for i := range ops {
		op := &ops[i]
		total += 96 + len(op.InstanceID) + len(op.EvictedID) + len(op.PoppedTombID)
		if rec := op.Record; rec != nil {
			total += 256 + len(rec.CompletedStops)*220 + len(rec.MaxAttemptByOp)*64 +
				len(rec.RetiredEnsureOps)*48 + len(rec.PriorPendingStopOpIDs)*48 +
				len(rec.PendingStopTokens)*80 + len(rec.PendingStopFences)*48 + len(rec.PendingStopMeta)*128
		}
		if op.EvictedTomb != nil {
			total += 192
		}
	}
	return total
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

func decodeV2CheckpointBytes(p string, raw []byte) (persistedOpState, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return persistedOpState{}, fmt.Errorf("validate node op state %s: top-level JSON value must be an object", p)
	}
	var env persistedOpStateEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return persistedOpState{}, fmt.Errorf("decode node op state %s: %w", p, err)
	}
	if env.FormatVersion != opStateCheckpointVersion {
		return persistedOpState{}, fmt.Errorf("validate node op state %s: unsupported format_version %d", p, env.FormatVersion)
	}
	if len(env.SHA256) != sha256.Size*2 {
		return persistedOpState{}, fmt.Errorf("validate node op state %s: invalid checkpoint sha256 length", p)
	}
	stateTrimmed := bytes.TrimSpace(env.State)
	if len(stateTrimmed) == 0 || stateTrimmed[0] != '{' {
		return persistedOpState{}, fmt.Errorf("validate node op state %s: envelope state must be a JSON object", p)
	}
	sum := sha256.Sum256(env.State)
	if hex.EncodeToString(sum[:]) != env.SHA256 {
		return persistedOpState{}, fmt.Errorf("validate node op state %s: checkpoint sha256 mismatch", p)
	}
	var st persistedOpState
	if err := json.Unmarshal(stateTrimmed, &st); err != nil {
		return persistedOpState{}, fmt.Errorf("decode node op state %s: %w", p, err)
	}
	if st.WALEpoch == 0 {
		return persistedOpState{}, fmt.Errorf("validate node op state %s: enveloped checkpoint missing wal_epoch", p)
	}
	return st, nil
}

func decodeLegacyCheckpointBytes(p string, raw []byte) (persistedOpState, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return persistedOpState{}, fmt.Errorf("validate node op state %s: top-level JSON value must be an object", p)
	}
	var st persistedOpState
	if err := json.Unmarshal(trimmed, &st); err != nil {
		return persistedOpState{}, fmt.Errorf("decode node op state %s: %w", p, err)
	}
	if st.WALEpoch != 0 || st.WALSeq != 0 {
		return persistedOpState{}, fmt.Errorf("validate node op state %s: unauthenticated wal metadata in legacy checkpoint", p)
	}
	return st, nil
}

func encodeCheckpointEnvelope(st persistedOpState) ([]byte, error) {
	stateRaw, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("encode node op state: %w", err)
	}
	sum := sha256.Sum256(stateRaw)
	env := persistedOpStateEnvelope{
		FormatVersion: opStateCheckpointVersion,
		SHA256:        hex.EncodeToString(sum[:]),
		State:         json.RawMessage(stateRaw),
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("encode node op state envelope: %w", err)
	}
	return raw, nil
}

func readWALAbortMarker(fs walFS, abortPath string) (*walTxCommitMarker, error) {
	raw, err := fs.ReadFile(abortPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read node op wal abort marker %s: %w", abortPath, err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("validate node op wal abort marker %s: top-level JSON value must be an object", abortPath)
	}
	var marker walTxCommitMarker
	if err := json.Unmarshal(trimmed, &marker); err != nil {
		return nil, fmt.Errorf("decode node op wal abort marker %s: %w", abortPath, err)
	}
	if marker.Seq == 0 {
		return nil, fmt.Errorf("validate node op wal abort marker %s: seq must be positive", abortPath)
	}
	return &marker, nil
}

func (t *opTracker) loadFromDir(dir string) error {
	if dir == "" {
		return nil
	}
	p := filepath.Join(dir, opStateFileName)
	v2Path := walV2CheckpointPath(p)
	t.mu.Lock()
	t.statePath = p
	t.mu.Unlock()

	if err := t.recoverUncommittedTx(dir, v2Path); err != nil {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = err
		t.mu.Unlock()
		return err
	}
	if err := t.recoverUncommittedTx(dir, p); err != nil {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = err
		t.mu.Unlock()
		return err
	}

	fs := t.getFS()
	walPath := walLogPath(p)
	abortPath := walAbortPath(walPath)
	abortedTx, abortErr := readWALAbortMarker(fs, abortPath)
	if abortErr != nil {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = abortErr
		t.mu.Unlock()
		return t.corruptErr
	}

	legacyRaw, legacyErr := fs.ReadFile(p)
	if legacyErr != nil && !os.IsNotExist(legacyErr) {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("read node op state %s: %w", p, legacyErr)
		t.mu.Unlock()
		return t.corruptErr
	}
	legacyExists := legacyErr == nil
	legacyIsSentinel := legacyExists && isV2DowngradeSentinel(legacyRaw)

	walRaw, walErr := fs.ReadFile(walPath)
	if walErr != nil && !os.IsNotExist(walErr) {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("read node op wal %s: %w", walPath, walErr)
		t.mu.Unlock()
		return t.corruptErr
	}
	walExists := walErr == nil

	var (
		st                persistedOpState
		checkpointExists  bool
		v2Loaded          bool
		v2SentinelPresent bool
	)

	switch {
	case legacyExists && !legacyIsSentinel:
		if walExists || abortedTx != nil {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("node op wal %s cannot coexist with non-sentinel legacy state %s", walPath, p)
			t.mu.Unlock()
			return t.corruptErr
		}
		decoded, derr := decodeLegacyCheckpointBytes(p, legacyRaw)
		if derr != nil {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = derr
			t.mu.Unlock()
			return t.corruptErr
		}
		st = decoded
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
		if _, v2StatErr := fs.ReadFile(v2Path); v2StatErr == nil {
			if remErr := fs.Remove(v2Path); remErr != nil && !os.IsNotExist(remErr) {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("remove interrupted bootstrap v2 checkpoint %s: %w", v2Path, remErr)
				t.mu.Unlock()
				return t.corruptErr
			}
			if serr := t.syncDir(dir); serr != nil {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("sync dir after removing interrupted bootstrap v2 checkpoint %s: %w", dir, serr)
				t.mu.Unlock()
				return t.corruptErr
			}
		} else if !os.IsNotExist(v2StatErr) {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("read node op state %s: %w", v2Path, v2StatErr)
			t.mu.Unlock()
			return t.corruptErr
		}
		checkpointExists = true

	case legacyIsSentinel:
		v2Raw, v2Err := fs.ReadFile(v2Path)
		if os.IsNotExist(v2Err) {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("node op state sentinel %s present without v2 checkpoint %s", p, v2Path)
			t.mu.Unlock()
			return t.corruptErr
		}
		if v2Err != nil {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("read node op state %s: %w", v2Path, v2Err)
			t.mu.Unlock()
			return t.corruptErr
		}
		decoded, derr := decodeV2CheckpointBytes(v2Path, v2Raw)
		if derr != nil {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = derr
			t.mu.Unlock()
			return t.corruptErr
		}
		st = decoded
		if len(st.DeletedTombstones) > 0 && len(st.TombstoneOrder) == 0 {
			st.TombstoneOrder = sortTombstoneKeysOldestFirst(st.DeletedTombstones)
		}
		if err := validatePersistedOpStateWithCaps(&st, t.instanceCap(), t.tombstoneCap()); err != nil {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("validate node op state %s: %w", v2Path, err)
			t.mu.Unlock()
			return t.corruptErr
		}
		checkpointExists = true
		v2Loaded = true
		v2SentinelPresent = true

	default:
		v2Raw, v2Err := fs.ReadFile(v2Path)
		if v2Err == nil {
			if walExists || abortedTx != nil {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("node op wal %s active while downgrade sentinel %s is missing", walPath, p)
				t.mu.Unlock()
				return t.corruptErr
			}
			decoded, derr := decodeV2CheckpointBytes(v2Path, v2Raw)
			if derr != nil {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = derr
				t.mu.Unlock()
				return t.corruptErr
			}
			st = decoded
			if len(st.DeletedTombstones) > 0 && len(st.TombstoneOrder) == 0 {
				st.TombstoneOrder = sortTombstoneKeysOldestFirst(st.DeletedTombstones)
			}
			if err := validatePersistedOpStateWithCaps(&st, t.instanceCap(), t.tombstoneCap()); err != nil {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("validate node op state %s: %w", v2Path, err)
				t.mu.Unlock()
				return t.corruptErr
			}
			checkpointExists = true
			v2Loaded = true
		} else if !os.IsNotExist(v2Err) {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("read node op state %s: %w", v2Path, v2Err)
			t.mu.Unlock()
			return t.corruptErr
		}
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

	var (
		replayRes        walReplaySummary
		walNeedsReset    bool
		walHasPendTrunc  bool
		walPendTruncTo   int64
		walReplayedValid bool
		walRemoved       bool
	)
	if walExists {
		if len(walRaw) > 0 {
			var rerr error
			replayRes, rerr = replayWALBytes(walRaw, &st, &orderList, &tombList, st.WALEpoch, st.WALSeq, t.instanceCap(), t.tombstoneCap(), abortedTx)
			if rerr != nil {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("replay node op wal %s: %w", walPath, rerr)
				t.mu.Unlock()
				return t.corruptErr
			}
			if !v2Loaded && replayRes.appliedRecords > 0 {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("node op wal %s has committed records without v2 checkpoint %s", walPath, v2Path)
				t.mu.Unlock()
				return t.corruptErr
			}
			if replayRes.staleOnly {
				if remErr := fs.Remove(walPath); remErr != nil && !os.IsNotExist(remErr) {
					walNeedsReset = true
				} else {
					walRemoved = true
				}
			} else {
				if replayRes.appliedRecords > 0 {
					walReplayedValid = true
				}
				if replayRes.needTruncate {
					if terr := truncateAndSyncWAL(fs, walPath, replayRes.validBytes); terr != nil {
						if replayRes.abortConsumed {
							t.mu.Lock()
							t.corrupted = true
							t.corruptErr = fmt.Errorf("truncate aborted node op wal %s: %w", walPath, terr)
							t.mu.Unlock()
							return t.corruptErr
						}
						walHasPendTrunc = true
						walPendTruncTo = replayRes.validBytes
					}
				}
			}
		}
	}

	if abortedTx != nil {
		if !replayRes.abortConsumed {
			curSeq := st.WALSeq
			if replayRes.appliedRecords > 0 {
				curSeq = replayRes.lastSeq
			}
			if st.WALEpoch == abortedTx.Epoch && curSeq >= abortedTx.Seq {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("aborted node op wal tx (%d,%d) already superseded by seq %d", abortedTx.Epoch, abortedTx.Seq, curSeq)
				t.mu.Unlock()
				return t.corruptErr
			}
		}
		if walRemoved || os.IsNotExist(walErr) {
			if serr := t.syncDir(dir); serr != nil {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("sync dir before removing node op wal abort marker %s: %w", dir, serr)
				t.mu.Unlock()
				return t.corruptErr
			}
		} else if walErr == nil {
			if serr := syncExistingWAL(fs, walPath); serr != nil {
				t.mu.Lock()
				t.corrupted = true
				t.corruptErr = fmt.Errorf("sync node op wal before removing abort marker %s: %w", walPath, serr)
				t.mu.Unlock()
				return t.corruptErr
			}
		}
		if rerr := fs.Remove(abortPath); rerr != nil && !os.IsNotExist(rerr) {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("remove node op wal abort marker %s: %w", abortPath, rerr)
			t.mu.Unlock()
			return t.corruptErr
		}
		if serr := t.syncDir(dir); serr != nil {
			t.mu.Lock()
			t.corrupted = true
			t.corruptErr = fmt.Errorf("sync dir after removing node op wal abort marker %s: %w", dir, serr)
			t.mu.Unlock()
			return t.corruptErr
		}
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
		t.v2Active = false
		t.v2SentinelWritten = false
		t.walFileSyncedDir = false
		t.walNeedsReset = walNeedsReset
		t.walHasPendingTrunc = walHasPendTrunc
		t.walPendingTruncTo = walPendTruncTo
		t.walNextCompactAt = 0
		t.instanceMutGen = nil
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
	t.v2Active = v2Loaded
	t.v2SentinelWritten = v2SentinelPresent
	t.closeDirSyncPending = false
	t.walBaseSynced = v2Loaded
	if v2Loaded {
		t.walBasePath = p
	} else {
		t.walBasePath = ""
	}
	t.walFileSyncedDir = false
	t.walNeedsReset = walNeedsReset
	t.walHasPendingTrunc = walHasPendTrunc
	t.walPendingTruncTo = walPendTruncTo
	t.walNextCompactAt = 0
	t.instanceMutGen = nil
	if normalized {
		if perr := t.persistLocked(); perr != nil {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("persist normalized node op state %s: %w", p, perr)
			return t.corruptErr
		}
	}
	return nil
}

func syncExistingWAL(fs walFS, walPath string) error {
	f, err := fs.OpenFile(walPath, os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	serr := f.Sync()
	_ = f.Close()
	return serr
}

func truncateAndSyncWAL(fs walFS, walPath string, size int64) error {
	if err := fs.Truncate(walPath, size); err != nil {
		return err
	}
	return syncExistingWAL(fs, walPath)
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

func checkAdvisoryDirWritable(fs walFS, dir string) error {
	checker, ok := fs.(walDirWriteChecker)
	if !ok {
		return nil
	}
	err := checker.CheckDirWritable(dir)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) {
		return nil
	}
	if errors.Is(err, unix.ENOENT) || os.IsNotExist(err) {
		if mkErr := fs.MkdirAll(dir, 0o700); mkErr != nil {
			return fmt.Errorf("mkdir node op state dir: %w", mkErr)
		}
		err = checker.CheckDirWritable(dir)
		if err == nil || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) {
			return nil
		}
	}
	return fmt.Errorf("node op state dir not writable: %w", err)
}

func (t *opTracker) writeDowngradeSentinelLocked(dir string) error {
	if err := t.writeAndRenameWALTemp(t.statePath+".sentinel.tmp", t.statePath, opStateV2SentinelBytes); err != nil {
		return fmt.Errorf("write node op v2 downgrade sentinel: %w", err)
	}
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("sync node op v2 downgrade sentinel dir: %w", err)
	}
	t.v2SentinelWritten = true
	return nil
}

func (t *opTracker) ensureV2BootstrappedLocked() error {
	if t.statePath == "" || t.syncDirFn != nil || t.commitTxFn != nil {
		return nil
	}
	if t.corrupted {
		return fmt.Errorf("node op state is corrupted: %w", t.corruptErr)
	}
	if t.v2Active && t.walBaseSynced && t.v2SentinelWritten && t.walBasePath == t.statePath {
		return nil
	}
	fs := t.getFS()
	dir := filepath.Dir(t.statePath)
	v2Path := walV2CheckpointPath(t.statePath)

	if t.v2Active && t.walBaseSynced && t.walBasePath == t.statePath && !t.v2SentinelWritten {
		return t.writeDowngradeSentinelLocked(dir)
	}

	prevLegacyRaw, legacyReadErr := fs.ReadFile(t.statePath)
	if legacyReadErr != nil && !os.IsNotExist(legacyReadErr) {
		return fmt.Errorf("read legacy node op state before v2 bootstrap: %w", legacyReadErr)
	}
	legacyExists := legacyReadErr == nil
	legacyIsSentinel := legacyExists && isV2DowngradeSentinel(prevLegacyRaw)
	hadLegacy := legacyExists && !legacyIsSentinel

	nextEpoch := t.walEpoch + 1
	raw, prepDir, err := t.encodeAndPrepareWALWithEpoch(nextEpoch, true)
	if err != nil {
		return err
	}
	if err := t.writeAndRenameWAL(v2Path, raw); err != nil {
		return err
	}
	if err := t.syncDir(prepDir); err != nil {
		_ = fs.Remove(v2Path)
		return fmt.Errorf("sync v2 checkpoint dir during bootstrap: %w", err)
	}

	if legacyIsSentinel {
		t.v2SentinelWritten = true
		t.resetWALAfterCheckpointLocked(nextEpoch, true)
		return nil
	}

	if hadLegacy {
		if werr := t.writeAndRenameWALTemp(t.statePath+".sentinel.tmp", t.statePath, opStateV2SentinelBytes); werr != nil {
			_ = fs.Remove(v2Path)
			_ = t.syncDir(prepDir)
			return fmt.Errorf("write v2 downgrade sentinel during legacy bootstrap: %w", werr)
		}
		if serr := t.syncDir(prepDir); serr != nil {
			if rerr := t.writeAndRenameWALTemp(t.statePath+".restore.tmp", t.statePath, prevLegacyRaw); rerr == nil {
				if rserr := t.syncDir(prepDir); rserr == nil {
					_ = fs.Remove(v2Path)
					_ = t.syncDir(prepDir)
					return fmt.Errorf("sync v2 downgrade sentinel dir (legacy state restored): %w", serr)
				}
			}
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: sync v2 downgrade sentinel dir: %v", errUncertainPersist, serr)
			return t.corruptErr
		}
		t.v2SentinelWritten = true
		t.resetWALAfterCheckpointLocked(nextEpoch, true)
		return nil
	}

	t.resetWALAfterCheckpointLocked(nextEpoch, true)
	t.v2SentinelWritten = false
	if serr := t.writeDowngradeSentinelLocked(prepDir); serr != nil {
		return serr
	}
	return nil
}

func (t *opTracker) bootstrapV2Locked(transactional bool) (bool, error) {
	fs := t.getFS()
	v2Path := walV2CheckpointPath(t.statePath)
	dir := filepath.Dir(t.statePath)

	prevLegacyRaw, legacyReadErr := fs.ReadFile(t.statePath)
	hadLegacy := legacyReadErr == nil && !isV2DowngradeSentinel(prevLegacyRaw)
	if legacyReadErr != nil && !os.IsNotExist(legacyReadErr) {
		return true, fmt.Errorf("read legacy node op state before v2 bootstrap: %w", legacyReadErr)
	}

	if hadLegacy {
		nextEpoch := t.walEpoch + 1
		raw, prepDir, err := t.encodeAndPrepareWALWithEpoch(nextEpoch, true)
		if err != nil {
			return true, err
		}
		if err := t.writeAndRenameWAL(v2Path, raw); err != nil {
			return true, err
		}
		if err := t.syncDir(prepDir); err != nil {
			_ = fs.Remove(v2Path)
			return true, fmt.Errorf("sync v2 checkpoint dir during legacy bootstrap: %w", err)
		}
		if werr := t.writeAndRenameWALTemp(t.statePath+".sentinel.tmp", t.statePath, opStateV2SentinelBytes); werr != nil {
			_ = fs.Remove(v2Path)
			_ = t.syncDir(prepDir)
			return true, fmt.Errorf("write v2 downgrade sentinel during legacy bootstrap: %w", werr)
		}
		if serr := t.syncDir(prepDir); serr != nil {
			if rerr := t.writeAndRenameWALTemp(t.statePath+".restore.tmp", t.statePath, prevLegacyRaw); rerr == nil {
				if rserr := t.syncDir(prepDir); rserr == nil {
					_ = fs.Remove(v2Path)
					_ = t.syncDir(prepDir)
					return true, fmt.Errorf("sync v2 downgrade sentinel dir (legacy state restored): %w", serr)
				}
			}
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: sync v2 downgrade sentinel dir: %v", errUncertainPersist, serr)
			return false, t.corruptErr
		}
		t.v2SentinelWritten = true
		t.resetWALAfterCheckpointLocked(nextEpoch, true)
		return false, nil
	}

	if transactional {
		pathRestored, err := t.persistTransactionalToPathLocked(v2Path, true)
		if err != nil {
			return pathRestored, err
		}
		if serr := t.writeDowngradeSentinelLocked(dir); serr != nil {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: %v", errUncertainPersist, serr)
			return false, t.corruptErr
		}
		return false, nil
	}
	if err := t.persistLocked(); err != nil {
		return !errors.Is(err, errUncertainPersist), err
	}
	return false, nil
}

func (t *opTracker) persistDeltaLocked(frame walDeltaFrame, transactional bool) (bool, error) {
	if t.statePath == "" {
		return false, nil
	}
	if t.syncDirFn != nil || t.commitTxFn != nil {
		if transactional {
			return t.persistTransactionalLocked()
		}
		if err := t.persistLocked(); err != nil {
			return !errors.Is(err, errUncertainPersist), err
		}
		return false, nil
	}
	if !t.walBaseSynced || !t.v2Active || t.walBasePath != t.statePath {
		return t.bootstrapV2Locked(transactional)
	}
	if !t.v2SentinelWritten {
		if err := t.writeDowngradeSentinelLocked(filepath.Dir(t.statePath)); err != nil {
			return true, err
		}
	}
	return t.appendDeltaLocked(frame, transactional)
}

func (t *opTracker) appendDeltaLocked(frame walDeltaFrame, transactional bool) (bool, error) {
	if err := validateDeltaFrame(&frame); err != nil {
		return true, fmt.Errorf("validate node op wal delta before write: %w", err)
	}
	if !transactional && len(frame.Ops) > 1 && estimateDeltaOpsBytes(frame.Ops) > walBatchMaxDeltaBytes {
		if err := t.persistLocked(); err != nil {
			return !errors.Is(err, errUncertainPersist), err
		}
		return false, nil
	}
	frame.Epoch = t.walEpoch
	frame.Seq = t.walSeq + 1
	payload, err := json.Marshal(frame)
	if err != nil {
		return true, fmt.Errorf("encode node op wal delta: %w", err)
	}
	if !transactional && len(payload) > walBatchMaxDeltaBytes {
		if err := t.persistLocked(); err != nil {
			return !errors.Is(err, errUncertainPersist), err
		}
		return false, nil
	}
	flag := walFlagCommitted
	if transactional {
		flag = walFlagTxPrepared
	}
	raw, err := encodeWALFrameWithFlags(flag, payload)
	if err != nil {
		return true, err
	}
	var commitRaw []byte
	if transactional {
		commitRaw, err = encodeWALTxCommitFrame(frame.Epoch, frame.Seq)
		if err != nil {
			return true, err
		}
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
	if err := checkAdvisoryDirWritable(fs, dir); err != nil {
		return true, err
	}

	f, err := fs.OpenFile(walPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return true, fmt.Errorf("open node op wal %s: %w", walPath, err)
	}
	if actualSize, ok, serr := walFileSize(f); serr != nil {
		_ = f.Close()
		return true, fmt.Errorf("stat node op wal %s: %w", walPath, serr)
	} else if ok && actualSize != t.walBytes {
		_ = f.Close()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("%w: node op wal %s size %d != tracked %d", errUncertainPersist, walPath, actualSize, t.walBytes)
		return true, t.corruptErr
	}
	prevSize := t.walBytes
	needDirSync := !t.walFileSyncedDir

	n, werr := f.WriteAt(raw, prevSize)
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

	if needDirSync {
		if derr := t.syncDir(dir); derr != nil {
			_ = f.Close()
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

	totalWritten := int64(len(raw))
	if transactional {
		commitOff := prevSize + int64(len(raw))
		cn, cwerr := f.WriteAt(commitRaw, commitOff)
		if cwerr != nil || cn != len(commitRaw) {
			if cwerr == nil {
				cwerr = fmt.Errorf("short write to node op wal commit: %d < %d", cn, len(commitRaw))
			}
			restored := t.revertTxCommitLocked(fs, f, dir, walPath, prevSize, commitOff, frame.Epoch, frame.Seq)
			if restored {
				return true, fmt.Errorf("write node op wal commit %s: %w", walPath, cwerr)
			}
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: write node op wal commit %s: %v", errUncertainPersist, walPath, cwerr)
			return false, t.corruptErr
		}
		if cserr := f.Sync(); cserr != nil {
			restored := t.revertTxCommitLocked(fs, f, dir, walPath, prevSize, commitOff, frame.Epoch, frame.Seq)
			if restored {
				return true, fmt.Errorf("sync node op wal commit %s: %w", walPath, cserr)
			}
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: sync node op wal commit %s: %v", errUncertainPersist, walPath, cserr)
			return false, t.corruptErr
		}
		totalWritten += int64(len(commitRaw))
	}
	_ = f.Close()

	t.walSeq = frame.Seq
	t.walBytes = prevSize + totalWritten
	t.walRecords++
	t.orderList.materialize(&t.order)
	t.tombList.materialize(&t.tombstoneOrder)

	if t.shouldCompactLocked() {
		if cerr := t.compactLocked(); cerr != nil {
			if !errors.Is(cerr, errUncertainPersist) {
				t.walNextCompactAt = t.walRecords + 256
			}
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
	if f, err := fs.OpenFile(walPath, os.O_RDWR, 0o600); err == nil {
		if n, werr := f.WriteAt([]byte{0xff, 0xff, 0xff, 0xff}, prevSize); werr == nil && n == 4 {
			_ = f.Sync()
		}
		_ = f.Close()
	}
	return false
}

func (t *opTracker) revertTxCommitLocked(fs walFS, f walFile, dir, walPath string, prevSize, commitOff int64, epoch, seq uint64) bool {
	if f != nil {
		if n, werr := f.WriteAt([]byte{0xff, 0xff, 0xff, 0xff}, commitOff); werr == nil && n == 4 {
			_ = f.Sync()
		}
		_ = f.Close()
	}
	if err := truncateAndSyncWAL(fs, walPath, prevSize); err == nil {
		return true
	}
	if err := truncateAndSyncWAL(fs, walPath, commitOff); err == nil {
		t.walHasPendingTrunc = true
		t.walPendingTruncTo = prevSize
		return true
	}
	abortPath := walAbortPath(walPath)
	if abortRaw, err := json.Marshal(walTxCommitMarker{Epoch: epoch, Seq: seq}); err == nil {
		if werr := t.writeAndRenameWALTemp(abortPath+".tmp", abortPath, abortRaw); werr == nil {
			_ = t.syncDir(dir)
		}
	}
	if err := truncateAndSyncWAL(fs, walPath, commitOff); err == nil {
		return false
	}
	if rf, err := fs.OpenFile(walPath, os.O_RDWR, 0o600); err == nil {
		if n, werr := rf.WriteAt([]byte{0xff, 0xff, 0xff, 0xff}, commitOff); werr == nil && n == 4 {
			_ = rf.Sync()
		}
		_ = rf.Close()
	}
	_ = fs.Truncate(walPath, prevSize)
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
	raw, dir, err := t.encodeAndPrepareWALWithEpoch(nextEpoch, true)
	if err != nil {
		return err
	}
	v2Path := walV2CheckpointPath(t.statePath)
	if err := t.writeAndRenameWAL(v2Path, raw); err != nil {
		return err
	}
	if err := t.syncDir(dir); err != nil {
		t.corrupted = true
		t.corruptErr = fmt.Errorf("%w: sync compacted checkpoint dir %s: %v", errUncertainPersist, dir, err)
		return t.corruptErr
	}
	t.walEpoch = nextEpoch
	t.walSeq = 0
	t.walBytes = 0
	t.walRecords = 0
	t.v2Active = true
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
	if !t.v2SentinelWritten {
		if serr := t.writeDowngradeSentinelLocked(dir); serr != nil {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: %v", errUncertainPersist, serr)
			return t.corruptErr
		}
	}
	return nil
}

func walPathExists(fs walFS, path string) (bool, error) {
	if _, ok := fs.(osWalFS); ok {
		_, err := os.Stat(path)
		if err == nil {
			return true, nil
		}
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	_, err := fs.ReadFile(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func (t *opTracker) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.statePath == "" || t.corrupted {
		return nil
	}
	fs := t.getFS()
	dir := filepath.Dir(t.statePath)
	v2Path := walV2CheckpointPath(t.statePath)
	walPath := walLogPath(t.statePath)
	abortPath := walAbortPath(walPath)

	v2Exists, v2Err := walPathExists(fs, v2Path)
	if v2Err != nil {
		return fmt.Errorf("stat v2 node op checkpoint before close %s: %w", v2Path, v2Err)
	}
	walExists, walErr := walPathExists(fs, walPath)
	if walErr != nil {
		return fmt.Errorf("stat node op wal before close %s: %w", walPath, walErr)
	}
	abortExists, abortErr := walPathExists(fs, abortPath)
	if abortErr != nil {
		return fmt.Errorf("stat node op wal abort marker before close %s: %w", abortPath, abortErr)
	}
	if !v2Exists && !walExists && !abortExists {
		if t.closeDirSyncPending {
			if err := t.syncDir(dir); err != nil {
				return fmt.Errorf("sync dir after removing v2 checkpoint on close %s: %w", dir, err)
			}
			t.closeDirSyncPending = false
		}
		t.walEpoch = 0
		return nil
	}

	if walExists || t.walRecords > 0 || t.walBytes > 0 || t.walNeedsReset || t.walHasPendingTrunc {
		if err := t.compactLocked(); err != nil {
			return fmt.Errorf("compact node op wal on close: %w", err)
		}
		if t.walNeedsReset {
			return fmt.Errorf("remove node op wal on close %s: stale wal still present", walPath)
		}
	}
	if err := fs.Remove(walPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove node op wal on close %s: %w", walPath, err)
	}
	if err := fs.Remove(abortPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove node op wal abort marker on close %s: %w", abortPath, err)
	}
	if err := fs.Remove(v2Path + ".tx"); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove v2 tx backup on close %s: %w", v2Path+".tx", err)
	}
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("sync dir after wal cleanup on close %s: %w", dir, err)
	}

	flatRaw, _, err := t.encodeAndPrepareWALWithEpoch(0, false)
	if err != nil {
		return fmt.Errorf("encode flat legacy node op state on close: %w", err)
	}
	if err := t.writeAndRenameWAL(t.statePath, flatRaw); err != nil {
		return fmt.Errorf("write flat legacy node op state on close: %w", err)
	}
	t.v2Active = false
	t.v2SentinelWritten = false
	t.walBaseSynced = false
	t.walBasePath = ""
	t.walSeq = 0
	t.walBytes = 0
	t.walRecords = 0
	t.walFileSyncedDir = false
	t.walNeedsReset = false
	t.walHasPendingTrunc = false
	t.walNextCompactAt = 0

	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("sync flat legacy node op state dir on close: %w", err)
	}
	if err := fs.Remove(v2Path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove v2 checkpoint on close %s: %w", v2Path, err)
	}
	t.walEpoch = 0
	t.closeDirSyncPending = true
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("sync dir after removing v2 checkpoint on close %s: %w", dir, err)
	}
	t.closeDirSyncPending = false
	return nil
}

func (t *opTracker) resetWALAfterCheckpointLocked(nextEpoch uint64, v2 bool) {
	hadWAL := t.walRecords > 0 || t.walBytes > 0 || t.walNeedsReset || t.walHasPendingTrunc
	t.walEpoch = nextEpoch
	t.walSeq = 0
	t.walBytes = 0
	t.walRecords = 0
	t.v2Active = v2
	t.walBaseSynced = v2
	t.closeDirSyncPending = false
	if v2 {
		t.walBasePath = t.statePath
	}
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
	raw, dir, err := t.encodeAndPrepareWALWithEpoch(nextEpoch, true)
	if err != nil {
		return err
	}
	v2Path := walV2CheckpointPath(t.statePath)
	if err := t.writeAndRenameWAL(v2Path, raw); err != nil {
		return err
	}
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("%w: sync node op state dir: %v", errUncertainPersist, err)
	}
	t.resetWALAfterCheckpointLocked(nextEpoch, true)
	if !t.v2SentinelWritten {
		if serr := t.writeDowngradeSentinelLocked(dir); serr != nil {
			return fmt.Errorf("%w: %v", errUncertainPersist, serr)
		}
	}
	return nil
}

func (t *opTracker) persistTransactionalLocked() (pathRestored bool, err error) {
	if t.statePath == "" {
		return false, nil
	}
	if t.v2Active {
		return t.persistTransactionalToPathLocked(walV2CheckpointPath(t.statePath), true)
	}
	return t.persistTransactionalToPathLocked(t.statePath, false)
}

func (t *opTracker) persistTransactionalToPathLocked(targetPath string, v2 bool) (pathRestored bool, err error) {
	fs := t.getFS()
	prevRaw, readErr := fs.ReadFile(targetPath)
	hadPrev := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return true, fmt.Errorf("snapshot previous node op state: %w", readErr)
	}
	nextEpoch := uint64(0)
	if v2 {
		nextEpoch = t.walEpoch + 1
	}
	raw, dir, err := t.encodeAndPrepareWALWithEpoch(nextEpoch, v2)
	if err != nil {
		return true, err
	}
	txPath := targetPath + ".tx"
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
	if err := t.writeAndRenameWAL(targetPath, raw); err != nil {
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
		restoredPath, _, durablyRestored, restoreErr := t.restoreFromTxLocked(dir, targetPath, txPath, prevRaw, hadPrev)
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
		restoredPath, stateSynced, durablyRestored, restoreErr := t.restoreFromTxLocked(dir, targetPath, txPath, prevRaw, hadPrev)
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
	t.resetWALAfterCheckpointLocked(nextEpoch, v2)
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

func (t *opTracker) restoreFromTxLocked(dir, targetPath, txPath string, prevRaw []byte, hadPrev bool) (pathRestored, stateSynced, durablyRestored bool, err error) {
	fs := t.getFS()
	if hadPrev {
		if werr := t.writeAndRenameWALTemp(targetPath+".restore.tmp", targetPath, prevRaw); werr != nil {
			return false, false, false, werr
		}
	} else {
		if rerr := fs.Remove(targetPath); rerr != nil && !os.IsNotExist(rerr) {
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

func (t *opTracker) encodeAndPrepareWALWithEpoch(epoch uint64, v2 bool) ([]byte, string, error) {
	t.orderList.materialize(&t.order)
	t.tombList.materialize(&t.tombstoneOrder)
	st := persistedOpState{
		Instances:         t.instances,
		Order:             t.order,
		DeletedTombstones: t.deletedTombstones,
		TombstoneOrder:    t.tombstoneOrder,
	}
	if v2 {
		st.WALEpoch = epoch
	}
	if len(st.DeletedTombstones) > 0 && len(st.TombstoneOrder) == 0 {
		st.TombstoneOrder = sortTombstoneKeysOldestFirst(st.DeletedTombstones)
	}
	if err := validatePersistedOpStateWithCaps(&st, t.instanceCap(), t.tombstoneCap()); err != nil {
		return nil, "", fmt.Errorf("validate node op state before write: %w", err)
	}
	var (
		raw []byte
		err error
	)
	if v2 {
		raw, err = encodeCheckpointEnvelope(st)
	} else {
		raw, err = json.Marshal(st)
		if err != nil {
			err = fmt.Errorf("encode node op state: %w", err)
		}
	}
	if err != nil {
		return nil, "", err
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
