package nodeagent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/oklog/ulid/v2"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var (
	errOpTrackerCapacityExceeded = errors.New("node op state tracker reached maxTrackedInstances with no deleted instance eligible for eviction")
	errUncertainPersist          = errors.New("node op state persist uncertain after rename")
	errTxFlagUncertain           = errors.New("node op tx commit flag revert could not be confirmed")
)

const (
	maxTrackedInstances  = 4096
	maxDeletedTombstones = 65536
	maxStopsPerInstance  = 64
	maxOpsPerInstance    = 64
	opStateFileName      = "node-op-state.json"
)

type storedResult struct {
	OperationID string `json:"operation_id"`
	Ok          bool   `json:"ok"`
	ErrorCode   string `json:"error_code,omitempty"`
	Message     string `json:"message,omitempty"`
	FenceSeq    uint64 `json:"fence_seq,omitempty"`
}

func toStoredResult(r *tunnelv1.OperationResult, fenceSeq uint64) storedResult {
	if r == nil {
		return storedResult{}
	}
	return storedResult{
		OperationID: r.GetOperationId(),
		Ok:          r.GetOk(),
		ErrorCode:   r.GetErrorCode(),
		Message:     r.GetMessage(),
		FenceSeq:    fenceSeq,
	}
}

func (r storedResult) toProto() *tunnelv1.OperationResult {
	return &tunnelv1.OperationResult{
		OperationId: r.OperationID,
		Ok:          r.Ok,
		ErrorCode:   r.ErrorCode,
		Message:     r.Message,
	}
}

type instanceOpRecord struct {
	CompletedStops        map[string]storedResult `json:"completed_stops,omitempty"`
	StopOrder             []string                `json:"stop_order,omitempty"`
	MaxAttemptByOp        map[string]int64        `json:"max_attempt_by_op,omitempty"`
	OpOrder               []string                `json:"op_order,omitempty"`
	RetiredEnsureOps      map[string]bool         `json:"retired_ensure_ops,omitempty"`
	RetiredOrder          []string                `json:"retired_order,omitempty"`
	MaxFenceSeq           uint64                  `json:"max_fence_seq,omitempty"`
	LastEnsureOpBase      string                  `json:"last_ensure_op_base,omitempty"`
	LastContainerToken    string                  `json:"last_container_token,omitempty"`
	LastContainerTokenOp  string                  `json:"last_container_token_op,omitempty"`
	LastOpBase            string                  `json:"last_op_base,omitempty"`
	PendingStopOpID       string                  `json:"pending_stop_op_id,omitempty"`
	PriorPendingStopOpIDs []string                `json:"prior_pending_stop_op_ids,omitempty"`
	PendingStopTokens     map[string]string       `json:"pending_stop_tokens,omitempty"`
	PendingStopFences     map[string]uint64       `json:"pending_stop_fences,omitempty"`
	LastStoppedOpID       string                  `json:"last_stopped_op_id,omitempty"`
	LastStoppedToken      string                  `json:"last_stopped_token,omitempty"`
	Deleted               bool                    `json:"deleted,omitempty"`
	PendingResult         *storedResult           `json:"pending_result,omitempty"`
	LastResult            *storedResult           `json:"last_result,omitempty"`
}

func (r *instanceOpRecord) clone() *instanceOpRecord {
	if r == nil {
		return nil
	}
	cp := *r
	if r.CompletedStops != nil {
		cp.CompletedStops = make(map[string]storedResult, len(r.CompletedStops))
		for k, v := range r.CompletedStops {
			cp.CompletedStops[k] = v
		}
	}
	if r.StopOrder != nil {
		cp.StopOrder = append([]string(nil), r.StopOrder...)
	}
	if r.MaxAttemptByOp != nil {
		cp.MaxAttemptByOp = make(map[string]int64, len(r.MaxAttemptByOp))
		for k, v := range r.MaxAttemptByOp {
			cp.MaxAttemptByOp[k] = v
		}
	}
	if r.OpOrder != nil {
		cp.OpOrder = append([]string(nil), r.OpOrder...)
	}
	if r.RetiredEnsureOps != nil {
		cp.RetiredEnsureOps = make(map[string]bool, len(r.RetiredEnsureOps))
		for k, v := range r.RetiredEnsureOps {
			cp.RetiredEnsureOps[k] = v
		}
	}
	if r.RetiredOrder != nil {
		cp.RetiredOrder = append([]string(nil), r.RetiredOrder...)
	}
	if r.PriorPendingStopOpIDs != nil {
		cp.PriorPendingStopOpIDs = append([]string(nil), r.PriorPendingStopOpIDs...)
	}
	if r.PendingStopTokens != nil {
		cp.PendingStopTokens = make(map[string]string, len(r.PendingStopTokens))
		for k, v := range r.PendingStopTokens {
			cp.PendingStopTokens[k] = v
		}
	}
	if r.PendingStopFences != nil {
		cp.PendingStopFences = make(map[string]uint64, len(r.PendingStopFences))
		for k, v := range r.PendingStopFences {
			cp.PendingStopFences[k] = v
		}
	}
	if r.PendingResult != nil {
		pr := *r.PendingResult
		cp.PendingResult = &pr
	}
	if r.LastResult != nil {
		lr := *r.LastResult
		cp.LastResult = &lr
	}
	return &cp
}

type deletedTombstone struct {
	MaxFenceSeq uint64 `json:"max_fence_seq,omitempty"`
	LastOpBase  string `json:"last_op_base,omitempty"`
	LastAttempt int64  `json:"last_attempt,omitempty"`
}

type persistedOpState struct {
	Instances         map[string]*instanceOpRecord `json:"instances,omitempty"`
	Order             []string                     `json:"order,omitempty"`
	DeletedTombstones map[string]deletedTombstone  `json:"deleted_tombstones,omitempty"`
	TombstoneOrder    []string                     `json:"tombstone_order,omitempty"`
}

// 变更前两阶段回滚日志（.tx）：1 写未提交备份+syncDir → 2 Rename 主 WAL+syncDir → 3 原地 fsync 标记提交。
// 重启见未提交或损坏 .tx 须先还原主 WAL+syncDir 再删 .tx，任意失败锁存 corrupted=true。
type walTxBackup struct {
	Committed bool            `json:"committed"`
	HadPrev   bool            `json:"had_prev"`
	Prev      json.RawMessage `json:"prev,omitempty"`
}

// 实例级单调围栏、变更前两阶段 WAL 与待重放结果追踪器（确认原容器停机前不淘汰运行代次）。
type opTracker struct {
	mu                sync.Mutex
	statePath         string
	corrupted         bool
	corruptErr        error
	instances         map[string]*instanceOpRecord
	order             []string
	deletedTombstones map[string]deletedTombstone
	tombstoneOrder    []string
	// 进程内在途 Provider.Stop（instanceID -> opID），防止并发 Reconcile 抢先确认。
	inFlightStops map[string]string
	fs            walFS
	syncDirFn     func(string) error
	commitTxFn    func(string) error
}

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

func newOpTracker() *opTracker {
	return &opTracker{
		instances:         map[string]*instanceOpRecord{},
		deletedTombstones: map[string]deletedTombstone{},
		inFlightStops:     map[string]string{},
	}
}

func parseOpAttempt(opID string) (opBase string, attempt int64, ok bool) {
	base, attemptStr, hasSep := strings.Cut(opID, ".")
	if !hasSep || base == "" || attemptStr == "" {
		return "", 0, false
	}
	n, err := strconv.ParseInt(attemptStr, 10, 64)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return base, n, true
}

func opBaseOf(opID string) string {
	if base, _, ok := parseOpAttempt(opID); ok {
		return base
	}
	return opID
}

func parseOpULID(opBase string) (ulid.ULID, bool) {
	if !ids.Valid(ids.Operation, opBase) {
		return ulid.ULID{}, false
	}
	u, err := ulid.ParseStrict(strings.ToUpper(strings.TrimPrefix(opBase, string(ids.Operation)+"_")))
	if err != nil {
		return ulid.ULID{}, false
	}
	return u, true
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
		// 顶层非 JSON 对象（null、空文件、数组或标量）一律锁存损坏并保留原文件，不视为空状态。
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
		// 兼容不含 tombstone_order 的旧 WAL：按最旧优先确定性重建淘汰顺序。
		st.TombstoneOrder = sortTombstoneKeysOldestFirst(st.DeletedTombstones)
	}
	if err := validatePersistedOpState(&st); err != nil {
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("validate node op state %s: %w", p, err)
		t.mu.Unlock()
		return t.corruptErr
	}
	// 兼容旧 WAL：将未清理 PendingStopOpID 的明确拒收迁入 CompletedStops 并撤回。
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
	t.deletedTombstones = st.DeletedTombstones
	t.tombstoneOrder = st.TombstoneOrder
	if normalized {
		if perr := t.persistLocked(); perr != nil {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("persist normalized node op state %s: %w", p, perr)
			return t.corruptErr
		}
	}
	return nil
}

// 兼容 "0\n"/"1\n"+JSON 与旧 JSON .tx；回滚顺序必须为“还原主 WAL → syncDir → 删 .tx.abort → 删 .tx → syncDir”。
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
	// 先持久化恢复后的主 WAL 目录项，再删除中止标记与 .tx，防止两步之间断电导致未提交 WAL 复活。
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

func validatePersistedOpState(st *persistedOpState) error {
	if st == nil {
		return errors.New("nil persisted op state")
	}
	if len(st.DeletedTombstones) > maxDeletedTombstones {
		return fmt.Errorf("deleted tombstones count %d exceeds limit %d", len(st.DeletedTombstones), maxDeletedTombstones)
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
		if tomb.LastAttempt < 0 {
			return fmt.Errorf("deleted tombstone %q has negative last_attempt %d", id, tomb.LastAttempt)
		}
		if tomb.MaxFenceSeq == 0 && tomb.LastOpBase == "" {
			return fmt.Errorf("deleted tombstone %q has neither max_fence_seq nor last_op_base", id)
		}
	}
	if len(st.Instances) > maxTrackedInstances {
		return fmt.Errorf("tracked instances count %d exceeds limit %d", len(st.Instances), maxTrackedInstances)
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

// 1) 写 "0\n"+旧 WAL 到 .tx+syncDir；2) 临时文件 fsync→Rename 主 WAL→syncDir；
// 3) O_WRONLY 单字节 WriteAt('1', 0)+fsync 原地提交（不截断备份），失败写回 '0' 并恢复旧 WAL；
// 若写回 '0' 亦无法确认，尝试原子重写 .tx / 还原主 WAL / 写 .tx.abort 中止标记与截断 .tx，绝不留 '1\n' 静默提交。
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
	txBytes := make([]byte, 2+len(txJSON))
	txBytes[0], txBytes[1] = '0', '\n'
	copy(txBytes[2:], txJSON)
	if werr := t.writeAndRenameWALTemp(txPath+".tmp", txPath, txBytes); werr != nil {
		return true, fmt.Errorf("write node op tx backup: %w", werr)
	}
	if serr := t.syncDir(dir); serr != nil {
		// 主 WAL 未改写，清 .tx 或同步失败仍按不确定状态锁存损坏。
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
			// 原地写回 '0' 失败时，尝试经独立临时文件原子覆写 "0\n"+txJSON 并 syncDir。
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
	// f.Sync() 成功即到达不可逆提交点：不再因 Close 错误假装回滚，避免磁盘已提交却回报中止。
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
	// 仅在 Truncate 或写回 '0' 明确成功时才 fsync .tx，绝不可在失败后把脏页中的 '1\n' 刷入持久存储。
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
			// 恢复主 WAL 失败：保留 .tx 以便重启时 recoverUncommittedTx 自动回滚或锁存损坏。
			return false, false, false, werr
		}
	} else {
		if rerr := fs.Remove(t.statePath); rerr != nil && !os.IsNotExist(rerr) {
			return false, false, false, rerr
		}
	}
	// 先 syncDir 确认旧 WAL 落盘再删 .tx，防断电丢备份。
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
	raw, err := json.Marshal(persistedOpState{
		Instances:         t.instances,
		Order:             t.order,
		DeletedTombstones: t.deletedTombstones,
		TombstoneOrder:    t.tombstoneOrder,
	})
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
		MaxFenceSeq: rec.MaxFenceSeq,
		LastOpBase:  wm,
		LastAttempt: lastAttempt,
	}, true
}

type recordMutation struct {
	created           bool
	evictedID         string
	evictedRec        *instanceOpRecord
	hadEvictedTomb    bool
	prevEvictedTomb   deletedTombstone
	hadInstTomb       bool
	prevInstTomb      deletedTombstone
	insertedEvictTomb bool
	poppedTombID      string
	poppedTomb        deletedTombstone
}

func removeFromSlice(order []string, target string) []string {
	for i, id := range order {
		if id == target {
			return append(order[:i], order[i+1:]...)
		}
	}
	return order
}

func (t *opTracker) touchOrderLocked(instanceID string) {
	n := len(t.order)
	if n == 0 || t.order[n-1] == instanceID {
		return
	}
	for i, id := range t.order {
		if id == instanceID {
			t.order = append(t.order[:i], t.order[i+1:]...)
			t.order = append(t.order, instanceID)
			return
		}
	}
}

func isPreDispatchRejectionOnly(rec *instanceOpRecord) bool {
	if rec == nil || rec.Deleted || rec.PendingStopOpID != "" ||
		rec.LastEnsureOpBase != "" || rec.LastStoppedOpID != "" ||
		rec.LastContainerToken != "" || rec.MaxFenceSeq != 0 ||
		rec.LastOpBase != "" || len(rec.MaxAttemptByOp) > 0 ||
		len(rec.RetiredEnsureOps) > 0 || len(rec.CompletedStops) == 0 {
		return false
	}
	for _, sr := range rec.CompletedStops {
		if sr.Ok || !isDefinitiveStopRejection(sr.ErrorCode) {
			return false
		}
	}
	return true
}

func (t *opTracker) rollbackRecordMutationLocked(instanceID string, prevRec *instanceOpRecord, mut recordMutation, prevOrder, prevTombOrder []string) {
	if mut.created {
		delete(t.instances, instanceID)
	} else {
		t.instances[instanceID] = prevRec
	}
	if mut.hadInstTomb {
		t.deletedTombstones[instanceID] = mut.prevInstTomb
	}
	if mut.evictedID != "" {
		if mut.evictedRec != nil {
			t.instances[mut.evictedID] = mut.evictedRec
		}
		if mut.insertedEvictTomb {
			if mut.hadEvictedTomb {
				t.deletedTombstones[mut.evictedID] = mut.prevEvictedTomb
			} else {
				delete(t.deletedTombstones, mut.evictedID)
			}
		}
		if mut.poppedTombID != "" {
			t.deletedTombstones[mut.poppedTombID] = mut.poppedTomb
		}
	}
	t.order = prevOrder
	t.tombstoneOrder = prevTombOrder
}

func (t *opTracker) ensureRecordLocked(instanceID string) (*instanceOpRecord, recordMutation, error) {
	if t.instances == nil {
		t.instances = map[string]*instanceOpRecord{}
	}
	if t.deletedTombstones == nil {
		t.deletedTombstones = map[string]deletedTombstone{}
	}
	if cur, ok := t.instances[instanceID]; ok && cur != nil {
		t.touchOrderLocked(instanceID)
		return cur, recordMutation{}, nil
	}
	var mut recordMutation
	if len(t.order) >= maxTrackedInstances {
		// 1) 优先淘汰最久未更新的已删除且无待重放/未决停机记录并迁入 deletedTombstones；
		// 2) 若无已删除槽位，再淘汰仅含派发前拒收（无活跃运行历史）的未知实例记录（优先已送达），防 4096 槽位永久卡死；
		// 绝不淘汰存活实例。
		evictIdx := -1
		var (
			evictTomb    deletedTombstone
			hasEvictTomb bool
		)
		for i, id := range t.order {
			r := t.instances[id]
			if r == nil {
				evictIdx = i
				mut.evictedID = id
				mut.evictedRec = nil
				break
			}
			if r.Deleted && r.PendingStopOpID == "" && r.PendingResult == nil {
				tomb, ok := buildDeletedTombstone(r)
				evictIdx = i
				mut.evictedID = id
				mut.evictedRec = r
				evictTomb = tomb
				hasEvictTomb = ok
				break
			}
		}
		if evictIdx < 0 {
			for i, id := range t.order {
				r := t.instances[id]
				if isPreDispatchRejectionOnly(r) && r.PendingResult == nil {
					evictIdx = i
					mut.evictedID = id
					mut.evictedRec = r
					break
				}
			}
		}
		if evictIdx < 0 {
			for i, id := range t.order {
				r := t.instances[id]
				if isPreDispatchRejectionOnly(r) {
					evictIdx = i
					mut.evictedID = id
					mut.evictedRec = r
					break
				}
			}
		}
		if evictIdx < 0 {
			return nil, recordMutation{}, errOpTrackerCapacityExceeded
		}
		t.order = append(t.order[:evictIdx], t.order[evictIdx+1:]...)
		delete(t.instances, mut.evictedID)
		if hasEvictTomb {
			if prev, exists := t.deletedTombstones[mut.evictedID]; exists {
				mut.prevEvictedTomb = prev
				mut.hadEvictedTomb = true
			} else {
				if len(t.deletedTombstones) >= maxDeletedTombstones {
					if len(t.tombstoneOrder) != len(t.deletedTombstones) {
						t.tombstoneOrder = sortTombstoneKeysOldestFirst(t.deletedTombstones)
					}
					if len(t.tombstoneOrder) > 0 {
						oldestID := t.tombstoneOrder[0]
						t.tombstoneOrder = t.tombstoneOrder[1:]
						mut.poppedTombID = oldestID
						mut.poppedTomb = t.deletedTombstones[oldestID]
						delete(t.deletedTombstones, oldestID)
					}
				}
				t.tombstoneOrder = append(t.tombstoneOrder, mut.evictedID)
			}
			t.deletedTombstones[mut.evictedID] = evictTomb
			mut.insertedEvictTomb = true
		}
	}
	rec := &instanceOpRecord{}
	if tomb, ok := t.deletedTombstones[instanceID]; ok {
		mut.prevInstTomb = tomb
		mut.hadInstTomb = true
		rec.MaxFenceSeq = tomb.MaxFenceSeq
		rec.LastOpBase = tomb.LastOpBase
		if tomb.LastOpBase != "" && tomb.LastAttempt > 0 {
			rec.MaxAttemptByOp = map[string]int64{tomb.LastOpBase: tomb.LastAttempt}
			rec.OpOrder = []string{tomb.LastOpBase}
		}
		delete(t.deletedTombstones, instanceID)
		t.tombstoneOrder = removeFromSlice(t.tombstoneOrder, instanceID)
	}
	t.instances[instanceID] = rec
	t.order = append(t.order, instanceID)
	mut.created = true
	return rec, mut, nil
}

func advanceLastOpBaseLocked(rec *instanceOpRecord, opID string, authoritativeNewer bool) {
	base := opBaseOf(opID)
	if base == "" {
		return
	}
	if authoritativeNewer || rec.LastOpBase == "" || rec.LastOpBase == base {
		rec.LastOpBase = base
		return
	}
	if newU, ok1 := parseOpULID(base); ok1 {
		if curU, ok2 := parseOpULID(rec.LastOpBase); ok2 {
			if newU.Time() >= curU.Time() {
				rec.LastOpBase = base
			}
			return
		}
	}
	rec.LastOpBase = base
}

// 无 fence_seq 时仅比 ULID 毫秒戳，绝不用随机低 80 位判定跨副本因果序。
func predatesReferenceOp(incomingBase string, refs ...string) (string, bool) {
	if incomingBase == "" {
		return "", false
	}
	incomingU, ok := parseOpULID(incomingBase)
	if !ok {
		return "", false
	}
	for _, ref := range refs {
		refBase := opBaseOf(ref)
		if refBase == "" || refBase == incomingBase {
			continue
		}
		if refU, ok2 := parseOpULID(refBase); ok2 && incomingU.Time() < refU.Time() {
			return refBase, true
		}
	}
	return "", false
}

func (t *opTracker) checkTombstoneLocked(instanceID, kind, opID string, fenceSeq uint64) (bool, string) {
	tomb, ok := t.deletedTombstones[instanceID]
	if !ok {
		return false, ""
	}
	if fenceSeq > 0 && tomb.MaxFenceSeq > 0 {
		if kind == "delete" {
			if fenceSeq < tomb.MaxFenceSeq {
				return true, fmt.Sprintf("%s %s fence_seq %d superseded by deleted tombstone %d", kind, opID, fenceSeq, tomb.MaxFenceSeq)
			}
			return false, ""
		}
		if fenceSeq <= tomb.MaxFenceSeq {
			return true, fmt.Sprintf("%s %s fence_seq %d superseded by deleted tombstone %d", kind, opID, fenceSeq, tomb.MaxFenceSeq)
		}
		return false, ""
	}
	opBase := opBaseOf(opID)
	if opBase != "" && opBase == tomb.LastOpBase {
		_, attempt, parsed := parseOpAttempt(opID)
		if parsed && tomb.LastAttempt > 0 {
			if kind == "delete" {
				if attempt < tomb.LastAttempt {
					return true, fmt.Sprintf("%s %s superseded by deleted tombstone attempt %s.%d", kind, opID, tomb.LastOpBase, tomb.LastAttempt)
				}
				return false, ""
			}
			if attempt <= tomb.LastAttempt {
				return true, fmt.Sprintf("%s %s superseded by deleted tombstone attempt %s.%d", kind, opID, tomb.LastOpBase, tomb.LastAttempt)
			}
			return false, ""
		}
		if kind != "delete" {
			return true, fmt.Sprintf("%s %s superseded by deleted tombstone %s", kind, opID, tomb.LastOpBase)
		}
		return false, ""
	}
	if inU, ok1 := parseOpULID(opBase); ok1 {
		if tombU, ok2 := parseOpULID(tomb.LastOpBase); ok2 {
			if kind == "delete" {
				if inU.Time() < tombU.Time() {
					return true, fmt.Sprintf("%s %s predates deleted tombstone %s", kind, opID, tomb.LastOpBase)
				}
				return false, ""
			}
			if inU.Time() <= tombU.Time() {
				return true, fmt.Sprintf("%s %s predates or equals deleted tombstone %s", kind, opID, tomb.LastOpBase)
			}
		}
	}
	return false, ""
}

func recordMaxAttemptLocked(rec *instanceOpRecord, opID string) {
	base, attempt, ok := parseOpAttempt(opID)
	if !ok {
		return
	}
	if rec.MaxAttemptByOp == nil {
		rec.MaxAttemptByOp = map[string]int64{}
	}
	if _, exists := rec.MaxAttemptByOp[base]; !exists {
		for len(rec.OpOrder) >= maxOpsPerInstance {
			evict := rec.OpOrder[0]
			rec.OpOrder = rec.OpOrder[1:]
			delete(rec.MaxAttemptByOp, evict)
		}
		rec.OpOrder = append(rec.OpOrder, base)
	}
	if attempt > rec.MaxAttemptByOp[base] {
		rec.MaxAttemptByOp[base] = attempt
	}
}

func retireEnsureOpLocked(rec *instanceOpRecord, opBase string) {
	if opBase == "" {
		return
	}
	if rec.RetiredEnsureOps == nil {
		rec.RetiredEnsureOps = map[string]bool{}
	}
	if !rec.RetiredEnsureOps[opBase] {
		for len(rec.RetiredOrder) >= maxOpsPerInstance {
			evict := rec.RetiredOrder[0]
			rec.RetiredOrder = rec.RetiredOrder[1:]
			delete(rec.RetiredEnsureOps, evict)
		}
		rec.RetiredOrder = append(rec.RetiredOrder, opBase)
		rec.RetiredEnsureOps[opBase] = true
	}
}

func recordCompletedStopLocked(rec *instanceOpRecord, opID string, sr storedResult) {
	if opID == "" {
		return
	}
	putCompletedStopLocked(rec, opID, sr)
	tok := rec.PendingStopTokens[opID]
	if tok == "" && rec.LastContainerToken != "" && rec.LastContainerTokenOp != "" && rec.LastContainerTokenOp == rec.LastEnsureOpBase {
		tok = rec.LastContainerToken
	}
	if tok == "" && rec.LastStoppedOpID != "" && opBaseOf(rec.LastStoppedOpID) == opBaseOf(opID) {
		tok = rec.LastStoppedToken
	}
	rec.LastStoppedOpID = opID
	rec.LastStoppedToken = tok
	rec.PendingStopOpID = ""
	rec.PriorPendingStopOpIDs = nil
	rec.PendingStopTokens = nil
	rec.PendingStopFences = nil
}

func putCompletedStopLocked(rec *instanceOpRecord, opID string, sr storedResult) {
	if opID == "" {
		return
	}
	if rec.CompletedStops == nil {
		rec.CompletedStops = map[string]storedResult{}
	}
	if _, exists := rec.CompletedStops[opID]; !exists {
		for len(rec.StopOrder) >= maxStopsPerInstance {
			evictIdx := 0
			for i, id := range rec.StopOrder {
				if id != rec.LastStoppedOpID {
					evictIdx = i
					break
				}
			}
			evict := rec.StopOrder[evictIdx]
			rec.StopOrder = append(rec.StopOrder[:evictIdx], rec.StopOrder[evictIdx+1:]...)
			delete(rec.CompletedStops, evict)
		}
		rec.StopOrder = append(rec.StopOrder, opID)
	}
	rec.CompletedStops[opID] = sr
}

func pushPendingStopLocked(rec *instanceOpRecord, opID, targetToken string, fenceSeq uint64) {
	if opID == "" {
		return
	}
	if rec.PendingStopOpID != opID {
		if rec.PendingStopOpID != "" {
			rec.PriorPendingStopOpIDs = removeFromSlice(rec.PriorPendingStopOpIDs, rec.PendingStopOpID)
			rec.PriorPendingStopOpIDs = append(rec.PriorPendingStopOpIDs, rec.PendingStopOpID)
			if len(rec.PriorPendingStopOpIDs) > maxStopsPerInstance {
				evicted := rec.PriorPendingStopOpIDs[:len(rec.PriorPendingStopOpIDs)-maxStopsPerInstance]
				for _, old := range evicted {
					delete(rec.PendingStopTokens, old)
					delete(rec.PendingStopFences, old)
				}
				rec.PriorPendingStopOpIDs = rec.PriorPendingStopOpIDs[len(rec.PriorPendingStopOpIDs)-maxStopsPerInstance:]
			}
		}
		rec.PriorPendingStopOpIDs = removeFromSlice(rec.PriorPendingStopOpIDs, opID)
		rec.PendingStopOpID = opID
	}
	if targetToken != "" {
		if rec.PendingStopTokens == nil {
			rec.PendingStopTokens = map[string]string{}
		}
		rec.PendingStopTokens[opID] = targetToken
	}
	if fenceSeq > 0 {
		if rec.PendingStopFences == nil {
			rec.PendingStopFences = map[string]uint64{}
		}
		rec.PendingStopFences[opID] = fenceSeq
	}
}

func retirePendingStopLocked(rec *instanceOpRecord, opID string) {
	if opID == "" {
		return
	}
	delete(rec.PendingStopTokens, opID)
	if len(rec.PendingStopTokens) == 0 {
		rec.PendingStopTokens = nil
	}
	delete(rec.PendingStopFences, opID)
	if len(rec.PendingStopFences) == 0 {
		rec.PendingStopFences = nil
	}
	rec.PriorPendingStopOpIDs = removeFromSlice(rec.PriorPendingStopOpIDs, opID)
	if rec.PendingStopOpID == opID {
		if n := len(rec.PriorPendingStopOpIDs); n > 0 {
			rec.PendingStopOpID = rec.PriorPendingStopOpIDs[n-1]
			rec.PriorPendingStopOpIDs = rec.PriorPendingStopOpIDs[:n-1]
			if len(rec.PriorPendingStopOpIDs) == 0 {
				rec.PriorPendingStopOpIDs = nil
			}
		} else {
			rec.PendingStopOpID = ""
		}
	}
}

func recordRejectedStopLocked(rec *instanceOpRecord, opID string, sr storedResult) {
	if opID == "" {
		return
	}
	putCompletedStopLocked(rec, opID, sr)
	retirePendingStopLocked(rec, opID)
}

func isDefinitiveStopRejection(code string) bool {
	return code == provider.CodeStaleStop || code == provider.CodeStopNotDispatched || code == "ATTEMPT_SUPERSEDED"
}

func (t *opTracker) completedStop(instanceID, opID string) *tunnelv1.OperationResult {
	if instanceID == "" || opID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return nil
	}
	if rec := t.instances[instanceID]; rec != nil {
		if sr, ok := rec.CompletedStops[opID]; ok {
			return sr.toProto()
		}
	}
	return nil
}

// 预检 Status 前先查墓碑，防已删实例 Stop 误走 STOP_NOT_DISPATCHED 复活活跃槽位。
func (t *opTracker) checkStopTombstone(instanceID, opID string, fenceSeq uint64) (bool, string) {
	if instanceID == "" || opID == "" {
		return false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted || t.instances[instanceID] != nil {
		return false, ""
	}
	return t.checkTombstoneLocked(instanceID, "stop", opID, fenceSeq)
}

func (t *opTracker) isCorrupted() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.corrupted
}

func (t *opTracker) clearInFlightStop(instanceID, opID string) {
	if instanceID == "" || opID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.inFlightStops[instanceID] == opID {
		delete(t.inFlightStops, instanceID)
	}
}

// 核验同操作更早 Stop 是否已停机，防回执丢失重试被自身淘汰的 LastEnsureOpBase 误拒。
func (t *opTracker) alreadyCompletedSameStop(instanceID, opID, expectedRunOpID string, fenceSeq uint64) (prevOpID, prevToken string, ok bool) {
	if instanceID == "" || opID == "" {
		return "", "", false
	}
	curBase, curAtt, curOK := parseOpAttempt(opID)
	if !curOK || curBase == "" {
		return "", "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return "", "", false
	}
	rec := t.instances[instanceID]
	if rec == nil || rec.LastStoppedOpID == "" || rec.PendingStopOpID != "" {
		return "", "", false
	}
	if fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq < rec.MaxFenceSeq {
		return "", "", false
	}
	if rec.MaxAttemptByOp != nil {
		if maxAtt, exists := rec.MaxAttemptByOp[curBase]; exists && curAtt < maxAtt {
			return "", "", false
		}
	}
	authoritativeNewer := fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if !authoritativeNewer {
		if _, pred := predatesReferenceOp(curBase, rec.LastEnsureOpBase, rec.LastStoppedOpID, rec.PendingStopOpID, rec.LastOpBase); pred {
			return "", "", false
		}
	}
	if rec.PendingResult != nil && rec.PendingResult.OperationID != "" {
		if fenceSeq > 0 && rec.PendingResult.FenceSeq > 0 && fenceSeq < rec.PendingResult.FenceSeq {
			return "", "", false
		}
		if opBaseOf(rec.PendingResult.OperationID) != curBase {
			return "", "", false
		}
	}
	if rec.LastResult != nil && rec.LastResult.OperationID != "" {
		if fenceSeq > 0 && rec.LastResult.FenceSeq > 0 && fenceSeq < rec.LastResult.FenceSeq {
			return "", "", false
		}
		if opBaseOf(rec.LastResult.OperationID) != curBase {
			if !authoritativeNewer {
				return "", "", false
			}
			if rec.LastResult.FenceSeq == 0 {
				if _, pred := predatesReferenceOp(curBase, rec.LastResult.OperationID); pred {
					return "", "", false
				}
			}
		}
	}
	prevBase, prevAtt, prevOK := parseOpAttempt(rec.LastStoppedOpID)
	if !prevOK || prevBase != curBase || curAtt <= prevAtt {
		return "", "", false
	}
	sr, done := rec.CompletedStops[rec.LastStoppedOpID]
	if !done || !sr.Ok {
		return "", "", false
	}
	if expectedRunOpID != "" {
		if expectedRunOpID == curBase {
			return "", "", false
		}
		if rec.LastEnsureOpBase != "" && expectedRunOpID != rec.LastEnsureOpBase {
			return "", "", false
		}
	}
	return rec.LastStoppedOpID, rec.LastStoppedToken, true
}

func (t *opTracker) recordCompletedSameStop(instanceID, opID string, fenceSeq uint64, res *tunnelv1.OperationResult) error {
	if instanceID == "" || opID == "" || res == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return fmt.Errorf("node op state is corrupted: %w", t.corruptErr)
	}
	prevRec := t.instances[instanceID].clone()
	prevOrder := append([]string(nil), t.order...)
	prevTombOrder := append([]string(nil), t.tombstoneOrder...)
	rec, mut, err := t.ensureRecordLocked(instanceID)
	if err != nil {
		return err
	}
	authoritativeNewer := fenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if authoritativeNewer {
		rec.MaxFenceSeq = fenceSeq
	}
	recordMaxAttemptLocked(rec, opID)
	advanceLastOpBaseLocked(rec, opID, authoritativeNewer)
	sr := toStoredResult(res, fenceSeq)
	rec.Deleted = false
	recordCompletedStopLocked(rec, opID, sr)
	if rec.LastEnsureOpBase != "" {
		if opBaseOf(opID) != rec.LastEnsureOpBase {
			retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
		} else {
			rec.LastEnsureOpBase = ""
		}
	}
	rec.LastContainerToken = ""
	rec.LastContainerTokenOp = ""
	lastCopy := sr
	pendCopy := sr
	rec.LastResult = &lastCopy
	rec.PendingResult = &pendCopy
	if pathRestored, err := t.persistTransactionalLocked(); err != nil {
		if pathRestored {
			t.rollbackRecordMutationLocked(instanceID, prevRec, mut, prevOrder, prevTombOrder)
		}
		return err
	}
	return nil
}

func isHigherAttemptOfPendingStopLocked(rec *instanceOpRecord, opID string) bool {
	if rec == nil || rec.PendingStopOpID == "" || opID == "" {
		return false
	}
	curBase, curAtt, curOK := parseOpAttempt(opID)
	pendBase, pendAtt, pendOK := parseOpAttempt(rec.PendingStopOpID)
	return curOK && pendOK && curBase == pendBase && curAtt > pendAtt
}

func canReplaceStoredResultLocked(rec *instanceOpRecord, existing *storedResult, opID string, fenceSeq uint64, sr storedResult, isUndelivered bool) bool {
	if rec.PendingStopOpID != "" {
		if !isHigherAttemptOfPendingStopLocked(rec, opID) {
			return false
		}
		if fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq < rec.MaxFenceSeq {
			return false
		}
	}
	if existing == nil || existing.OperationID == "" {
		return true
	}
	if existing.OperationID == opID {
		return !existing.Ok || sr.Ok
	}
	if fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq < rec.MaxFenceSeq {
		return false
	}
	if fenceSeq > 0 && existing.FenceSeq > 0 && fenceSeq < existing.FenceSeq {
		return false
	}
	curBase, curAtt, curOK := parseOpAttempt(opID)
	exBase, exAtt, exOK := parseOpAttempt(existing.OperationID)
	if curOK && exOK && curBase == exBase {
		// 控制面 attempt 单调递增，旧尝试无法写回 PG，允许更高序号替换结果（保留 LastStoppedOpID）。
		return curAtt > exAtt
	}
	highFence := max(rec.MaxFenceSeq, existing.FenceSeq)
	// STALE_STOP 不覆盖未送达的不同操作结果；已送达时仅允许严格更新操作登记重放。
	if sr.ErrorCode == provider.CodeStaleStop {
		if isUndelivered {
			return false
		}
		if highFence > 0 {
			if fenceSeq <= highFence {
				return false
			}
			if existing.FenceSeq == 0 {
				if _, pred := predatesReferenceOp(opBaseOf(opID), opBaseOf(existing.OperationID)); pred {
					return false
				}
			}
			return true
		}
		if curU, ok1 := parseOpULID(opBaseOf(opID)); ok1 {
			if exU, ok2 := parseOpULID(opBaseOf(existing.OperationID)); ok2 {
				return curU.Time() > exU.Time()
			}
		}
		return false
	}
	// 无围栏拒收不覆盖带围栏未送达结果；对已送达结果须 ULID 严格更新。
	if fenceSeq == 0 && highFence > 0 {
		if isUndelivered {
			return false
		}
		if curU, ok1 := parseOpULID(opBaseOf(opID)); ok1 {
			if exU, ok2 := parseOpULID(opBaseOf(existing.OperationID)); ok2 {
				return curU.Time() > exU.Time()
			}
		}
		return false
	}
	if fenceSeq > 0 && existing.FenceSeq > 0 && fenceSeq > existing.FenceSeq {
		return true
	}
	if _, pred := predatesReferenceOp(opBaseOf(opID), opBaseOf(existing.OperationID)); pred {
		return false
	}
	return true
}

// 持久化派发前拒收至 CompletedStops，不改写 PendingStopOpID/LastStoppedOpID/MaxFenceSeq。
func (t *opTracker) recordPreDispatchStopRejection(instanceID, opID string, fenceSeq uint64, res *tunnelv1.OperationResult) error {
	if instanceID == "" || opID == "" || res == nil {
		return nil
	}
	sr := toStoredResult(res, fenceSeq)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return fmt.Errorf("node op state is corrupted: %w", t.corruptErr)
	}
	if t.instances[instanceID] == nil {
		// 墓碑已持久，命中墓碑的 STALE_STOP 无需把已淘汰实例拉回活跃表。
		if _, hasTomb := t.deletedTombstones[instanceID]; hasTomb && res.GetErrorCode() == provider.CodeStaleStop {
			return nil
		}
	}
	prevRec := t.instances[instanceID].clone()
	prevOrder := append([]string(nil), t.order...)
	prevTombOrder := append([]string(nil), t.tombstoneOrder...)
	rec, mut, err := t.ensureRecordLocked(instanceID)
	if err != nil {
		return err
	}
	if res.GetErrorCode() == provider.CodeStopNotDispatched {
		// STOP_NOT_DISPATCHED 须清 Deleted=false 以保留 CompletedStops 去重与重放，防止被 4096 槽位无墓碑淘汰。
		rec.Deleted = false
	} else if mut.created {
		// 非 STOP_NOT_DISPATCHED 的未知/墓碑实例保持 Deleted=true 避免永久占用 4096 槽位。
		rec.Deleted = true
	}
	putCompletedStopLocked(rec, opID, sr)
	canSetPending := canReplaceStoredResultLocked(rec, rec.PendingResult, opID, fenceSeq, sr, true)
	if canSetPending && rec.PendingResult == nil {
		canSetPending = canReplaceStoredResultLocked(rec, rec.LastResult, opID, fenceSeq, sr, false)
	}
	if canSetPending {
		pendCopy := sr
		rec.PendingResult = &pendCopy
	}
	if canReplaceStoredResultLocked(rec, rec.LastResult, opID, fenceSeq, sr, false) &&
		(rec.PendingResult == nil || rec.PendingResult.OperationID == opID) {
		lastCopy := sr
		rec.LastResult = &lastCopy
	}
	if pathRestored, err := t.persistTransactionalLocked(); err != nil {
		if pathRestored {
			t.rollbackRecordMutationLocked(instanceID, prevRec, mut, prevOrder, prevTombOrder)
		}
		return err
	}
	return nil
}

// runMismatchOnly=true 表示围栏通过仅代次失配，有令牌时由调用方查 Status 核对是否被 N-1 替换。
func (t *opTracker) checkStop(instanceID, opID, expectedRunOpID string, fenceSeq uint64) (prev *tunnelv1.OperationResult, stale, runMismatchOnly bool, reason string) {
	if instanceID == "" || opID == "" {
		return nil, false, false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return nil, false, false, ""
	}
	rec := t.instances[instanceID]
	stopBase := opBaseOf(opID)
	if rec == nil {
		if stale, reason := t.checkTombstoneLocked(instanceID, "stop", opID, fenceSeq); stale {
			return nil, true, false, reason
		}
		return nil, false, false, ""
	}
	if sr, ok := rec.CompletedStops[opID]; ok {
		return sr.toProto(), false, false, ""
	}
	if fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq < rec.MaxFenceSeq {
		return nil, true, false, fmt.Sprintf("stop %s fence_seq %d superseded by %d", opID, fenceSeq, rec.MaxFenceSeq)
	}
	base, attempt, parsed := parseOpAttempt(opID)
	if parsed && rec.MaxAttemptByOp != nil {
		if maxAttempt, exists := rec.MaxAttemptByOp[base]; exists && attempt < maxAttempt {
			return nil, true, false, fmt.Sprintf("stop attempt %s superseded by attempt %s.%d", opID, base, maxAttempt)
		}
	}
	authoritativeNewer := fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if !authoritativeNewer {
		if ref, stale := predatesReferenceOp(stopBase, rec.LastEnsureOpBase, rec.LastStoppedOpID, rec.PendingStopOpID, rec.LastOpBase); stale {
			return nil, true, false, fmt.Sprintf("stop %s predates newer operation %s", opID, ref)
		}
	}
	if expectedRunOpID != "" && rec.RetiredEnsureOps[expectedRunOpID] {
		return nil, true, false, fmt.Sprintf("stop %s expected retired run %s", opID, expectedRunOpID)
	}
	// 仅 LastEnsureOpBase 仍活跃（未被 Stop 淘汰）时才校验匹配，避免已淘汰运行误拒后续 N-1 新建运行的 Stop。
	if rec.LastEnsureOpBase != "" && !rec.RetiredEnsureOps[rec.LastEnsureOpBase] {
		if expectedRunOpID != "" && rec.LastEnsureOpBase != expectedRunOpID {
			// 放行 N-1 执行的更新 Ensure 与同操作撤回 Stop，其余标 runMismatchOnly 交令牌复核。
			newerExpectedRun := false
			if expU, ok1 := parseOpULID(expectedRunOpID); ok1 {
				if lastU, ok2 := parseOpULID(rec.LastEnsureOpBase); ok2 && expU.Time() > lastU.Time() {
					if _, pred := predatesReferenceOp(expectedRunOpID, rec.LastOpBase); !pred {
						newerExpectedRun = true
					}
				}
			}
			sameOpRollback := stopBase != "" && expectedRunOpID == stopBase &&
				!rec.RetiredEnsureOps[stopBase] &&
				(rec.LastStoppedOpID != "" || rec.PendingStopOpID != "")
			if !newerExpectedRun && !sameOpRollback {
				return nil, true, true, fmt.Sprintf("stop %s expected run %s, but instance is on run %s", opID, expectedRunOpID, rec.LastEnsureOpBase)
			}
		}
	}
	return nil, false, false, ""
}

func (t *opTracker) isStrictlyNewerFence(instanceID string, fenceSeq uint64) bool {
	if instanceID == "" || fenceSeq == 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return false
	}
	rec := t.instances[instanceID]
	return rec != nil && rec.MaxFenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
}

// 清空未生效的 LastEnsureOpBase 且不写 RetiredEnsureOps，保留 MaxFenceSeq/MaxAttemptByOp。
func (t *opTracker) clearFailedEnsureRun(instanceID, opID string) {
	base := opBaseOf(opID)
	if instanceID == "" || base == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return
	}
	rec := t.instances[instanceID]
	if rec == nil || rec.LastEnsureOpBase != base {
		return
	}
	rec.LastEnsureOpBase = ""
}

func (t *opTracker) hasRuntimeToken(instanceID string) bool {
	if instanceID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return false
	}
	rec := t.instances[instanceID]
	return rec != nil && rec.LastContainerToken != "" && rec.LastContainerTokenOp != "" && rec.LastContainerTokenOp == rec.LastEnsureOpBase
}

func (t *opTracker) runtimeTokenFor(instanceID, expectedRunOpID string) string {
	if instanceID == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return ""
	}
	rec := t.instances[instanceID]
	if rec == nil || rec.LastContainerToken == "" || rec.LastContainerTokenOp == "" || rec.LastContainerTokenOp != rec.LastEnsureOpBase {
		return ""
	}
	if expectedRunOpID != "" && rec.LastContainerTokenOp != expectedRunOpID {
		return ""
	}
	return rec.LastContainerToken
}

func (t *opTracker) pendingStopInstanceIDs() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return nil
	}
	var out []string
	for id, rec := range t.instances {
		if rec == nil || rec.PendingStopOpID == "" {
			continue
		}
		if t.inFlightStops[id] == rec.PendingStopOpID {
			continue
		}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (t *opTracker) confirmedStoppedInstanceIDs() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return nil
	}
	var out []string
	for id, rec := range t.instances {
		if rec == nil || rec.Deleted || rec.PendingStopOpID != "" || rec.LastStoppedOpID == "" {
			continue
		}
		if t.inFlightStops[id] != "" {
			continue
		}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (t *opTracker) recordRuntimeToken(instanceID, opID, token string) {
	if instanceID == "" || token == "" {
		return
	}
	base := opBaseOf(opID)
	if base == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return
	}
	rec := t.instances[instanceID]
	if rec == nil {
		return
	}
	if rec.LastEnsureOpBase != "" && rec.LastEnsureOpBase != base {
		return
	}
	if rec.LastContainerToken == token && rec.LastContainerTokenOp == base {
		return
	}
	prevTok, prevTokOp := rec.LastContainerToken, rec.LastContainerTokenOp
	rec.LastContainerToken = token
	rec.LastContainerTokenOp = base
	if perr := t.persistLocked(); perr != nil {
		rec.LastContainerToken = prevTok
		rec.LastContainerTokenOp = prevTokOp
		if errors.Is(perr, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = perr
		}
	}
}

// 仅实机容器 ID 变化（外部/N-1 重建，非自重启）时淘汰旧代次。
func (t *opTracker) reconcileRuntimeToken(instanceID, liveToken string) bool {
	if instanceID == "" || liveToken == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return false
	}
	rec := t.instances[instanceID]
	if rec == nil || rec.LastContainerToken == "" || rec.LastContainerTokenOp == "" ||
		rec.LastContainerTokenOp != rec.LastEnsureOpBase || rec.LastContainerToken == liveToken {
		return false
	}
	prevRec := rec.clone()
	if rec.LastEnsureOpBase != "" {
		retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
		rec.LastEnsureOpBase = ""
	}
	rec.LastContainerToken = ""
	rec.LastContainerTokenOp = ""
	// 原容器实体已被替换，同步清除针对原容器的 PendingStopOpID，避免抑制后续拒收重放或误升级。
	rec.PendingStopOpID = ""
	rec.PriorPendingStopOpIDs = nil
	rec.PendingStopTokens = nil
	rec.PendingStopFences = nil
	if perr := t.persistLocked(); perr != nil {
		t.instances[instanceID] = prevRec
		if errors.Is(perr, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = perr
		}
		return false
	}
	return true
}

func (t *opTracker) checkEnsure(instanceID, opID string, fenceSeq uint64) (stale bool, reason string) {
	if instanceID == "" || opID == "" {
		return false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return false, ""
	}
	rec := t.instances[instanceID]
	ensureBase := opBaseOf(opID)
	if rec == nil {
		return t.checkTombstoneLocked(instanceID, "ensure", opID, fenceSeq)
	}
	if fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq < rec.MaxFenceSeq {
		return true, fmt.Sprintf("ensure %s fence_seq %d superseded by %d", opID, fenceSeq, rec.MaxFenceSeq)
	}
	base, attempt, parsed := parseOpAttempt(opID)
	if parsed && rec.MaxAttemptByOp != nil {
		if maxAttempt, exists := rec.MaxAttemptByOp[base]; exists && attempt < maxAttempt {
			return true, fmt.Sprintf("ensure attempt %s superseded by attempt %s.%d", opID, base, maxAttempt)
		}
	}
	if ensureBase != "" && rec.RetiredEnsureOps[ensureBase] {
		return true, fmt.Sprintf("ensure %s superseded by newer run state %s", opID, rec.LastEnsureOpBase)
	}
	authoritativeNewer := fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if !authoritativeNewer {
		if ref, predates := predatesReferenceOp(ensureBase, rec.LastEnsureOpBase, rec.LastStoppedOpID, rec.PendingStopOpID, rec.LastOpBase); predates {
			return true, fmt.Sprintf("ensure %s predates newer operation %s", opID, ref)
		}
	}
	return false, ""
}

func (t *opTracker) checkDelete(instanceID, opID string, fenceSeq uint64) (stale bool, reason string) {
	if instanceID == "" || opID == "" {
		return false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return false, ""
	}
	rec := t.instances[instanceID]
	delBase := opBaseOf(opID)
	if rec == nil {
		return t.checkTombstoneLocked(instanceID, "delete", opID, fenceSeq)
	}
	if fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq < rec.MaxFenceSeq {
		return true, fmt.Sprintf("delete %s fence_seq %d superseded by %d", opID, fenceSeq, rec.MaxFenceSeq)
	}
	base, attempt, parsed := parseOpAttempt(opID)
	if parsed && rec.MaxAttemptByOp != nil {
		if maxAttempt, exists := rec.MaxAttemptByOp[base]; exists && attempt < maxAttempt {
			return true, fmt.Sprintf("delete attempt %s superseded by attempt %s.%d", opID, base, maxAttempt)
		}
	}
	authoritativeNewer := fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if !authoritativeNewer {
		if ref, predates := predatesReferenceOp(delBase, rec.LastEnsureOpBase, rec.LastStoppedOpID, rec.PendingStopOpID, rec.LastOpBase); predates {
			return true, fmt.Sprintf("delete %s predates newer operation %s", opID, ref)
		}
	}
	return false, ""
}

func (t *opTracker) begin(instanceID, kind, opID string, fenceSeq uint64) error {
	return t.beginInternal(instanceID, kind, opID, "", fenceSeq, "", false)
}

// 持久化意图后在同锁内登记 inFlightStops，防并发 Reconcile 抢先确认。
func (t *opTracker) beginForExecution(instanceID, kind, opID, expectedRunOpID string, fenceSeq uint64, targetToken string) error {
	return t.beginInternal(instanceID, kind, opID, expectedRunOpID, fenceSeq, targetToken, kind == "stop" && opID != "")
}

func (t *opTracker) beginInternal(instanceID, kind, opID, expectedRunOpID string, fenceSeq uint64, targetToken string, markInFlight bool) error {
	if instanceID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return fmt.Errorf("node op state is corrupted (corrupt file preserved): %w", t.corruptErr)
	}
	prevRec := t.instances[instanceID].clone()
	prevOrder := append([]string(nil), t.order...)
	prevTombOrder := append([]string(nil), t.tombstoneOrder...)
	rec, mut, err := t.ensureRecordLocked(instanceID)
	if err != nil {
		return err
	}
	authoritativeNewer := fenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if authoritativeNewer {
		rec.MaxFenceSeq = fenceSeq
	}
	recordMaxAttemptLocked(rec, opID)
	advanceLastOpBaseLocked(rec, opID, authoritativeNewer)
	switch kind {
	case "stop":
		// 合法 Stop 执行时清除陈旧 Deleted 标志，防止后续 4096 淘汰抹除停机记录与回执。
		rec.Deleted = false
		// 瞄准新代次 B 时淘汰旧代次并推进至 B，确保停机后 B 进 RetiredEnsureOps 拦住迟到 Ensure B。
		if expectedRunOpID != "" && rec.LastEnsureOpBase != expectedRunOpID && expectedRunOpID != opBaseOf(opID) {
			if rec.LastEnsureOpBase != "" {
				retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
			}
			rec.LastEnsureOpBase = expectedRunOpID
		}
		if targetToken == "" && expectedRunOpID != "" && rec.LastContainerTokenOp != "" && rec.LastContainerTokenOp != expectedRunOpID {
			rec.LastContainerToken = ""
			rec.LastContainerTokenOp = ""
		}
		// 确认停机前绝不淘汰 LastEnsureOpBase，否则 Stop 超时后重试会被自身误拒。
		if opID != "" {
			pushPendingStopLocked(rec, opID, targetToken, fenceSeq)
		}
	case "ensure":
		rec.Deleted = false
		rec.LastStoppedOpID = ""
		rec.LastStoppedToken = ""
		rec.PendingStopOpID = ""
		rec.PriorPendingStopOpIDs = nil
		rec.PendingStopTokens = nil
		rec.PendingStopFences = nil
		// 新 Ensure 开始前清除上次容器令牌，防止单次 Inspect 失败残留旧代次令牌误判。
		rec.LastContainerToken = ""
		rec.LastContainerTokenOp = ""
		if base := opBaseOf(opID); base != "" {
			if rec.LastEnsureOpBase != "" && rec.LastEnsureOpBase != base {
				retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
			}
			rec.LastEnsureOpBase = base
		}
	case "delete":
		rec.LastStoppedOpID = ""
		rec.LastStoppedToken = ""
		rec.PendingStopOpID = ""
		rec.PriorPendingStopOpIDs = nil
		rec.PendingStopTokens = nil
		rec.PendingStopFences = nil
	}
	if pathRestored, err := t.persistTransactionalLocked(); err != nil {
		if pathRestored {
			t.rollbackRecordMutationLocked(instanceID, prevRec, mut, prevOrder, prevTombOrder)
		}
		return err
	}
	if markInFlight {
		if t.inFlightStops == nil {
			t.inFlightStops = map[string]string{}
		}
		t.inFlightStops[instanceID] = opID
	}
	return nil
}

func (t *opTracker) record(instanceID, kind, opID string, fenceSeq uint64, res *tunnelv1.OperationResult) error {
	if instanceID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if kind == "stop" && opID != "" && t.inFlightStops[instanceID] == opID {
		delete(t.inFlightStops, instanceID)
	}
	if t.corrupted {
		return fmt.Errorf("node op state is corrupted: %w", t.corruptErr)
	}
	prevRec := t.instances[instanceID].clone()
	prevOrder := append([]string(nil), t.order...)
	prevTombOrder := append([]string(nil), t.tombstoneOrder...)
	rec, mut, err := t.ensureRecordLocked(instanceID)
	if err != nil {
		return err
	}
	authoritativeNewer := fenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if authoritativeNewer {
		rec.MaxFenceSeq = fenceSeq
	}
	recordMaxAttemptLocked(rec, opID)
	advanceLastOpBaseLocked(rec, opID, authoritativeNewer)
	sr := toStoredResult(res, fenceSeq)
	if opID != "" {
		lastCopy := sr
		pendCopy := sr
		rec.LastResult = &lastCopy
		rec.PendingResult = &pendCopy
	}
	isDefRejection := kind == "stop" && !res.GetOk() && isDefinitiveStopRejection(res.GetErrorCode())
	if res.GetOk() {
		switch kind {
		case "stop":
			rec.Deleted = false
			recordCompletedStopLocked(rec, opID, sr)
			if rec.LastEnsureOpBase != "" {
				if opBaseOf(opID) != rec.LastEnsureOpBase {
					retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
				} else {
					rec.LastEnsureOpBase = ""
				}
			}
			rec.LastContainerToken = ""
			rec.LastContainerTokenOp = ""
		case "ensure":
			rec.Deleted = false
			rec.LastStoppedOpID = ""
			rec.LastStoppedToken = ""
			rec.PendingStopOpID = ""
			rec.PriorPendingStopOpIDs = nil
			rec.PendingStopTokens = nil
			rec.PendingStopFences = nil
			if base := opBaseOf(opID); base != "" {
				rec.LastEnsureOpBase = base
			}
		case "delete":
			rec.Deleted = true
			rec.LastStoppedOpID = ""
			rec.LastStoppedToken = ""
			rec.PendingStopOpID = ""
			rec.PriorPendingStopOpIDs = nil
			rec.PendingStopTokens = nil
			rec.PendingStopFences = nil
			rec.LastContainerToken = ""
			rec.LastContainerTokenOp = ""
			// 同操作 Rebuild（Ensure.1→Delete.2→Ensure.3）仅清空 LastEnsureOpBase，不写 RetiredEnsureOps。
			if rec.LastEnsureOpBase != "" {
				if opBaseOf(opID) != rec.LastEnsureOpBase {
					retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
				}
				rec.LastEnsureOpBase = ""
			}
		}
	} else if isDefRejection {
		// 同一 WAL 写入持久化拒收并撤回匹配 PendingStopOpID（保留更早未决尝试），防对账反转为 Ok。
		recordRejectedStopLocked(rec, opID, sr)
	}
	if err := t.persistLocked(); err != nil {
		t.rollbackRecordMutationLocked(instanceID, prevRec, mut, prevOrder, prevTombOrder)
		if isDefRejection {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: persist definitive stop rejection %s failed: %v", errUncertainPersist, opID, err)
		} else if errors.Is(err, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = err
		}
		return err
	}
	return nil
}

func isConfirmedStoppedStatus(state, detail string) bool {
	if state != docker.StateStopped {
		return false
	}
	d := strings.TrimSpace(detail)
	if d == "" {
		return true
	}
	token := strings.ToLower(d)
	if idx := strings.IndexAny(token, " \t("); idx >= 0 {
		token = token[:idx]
	}
	switch token {
	case "exited", "dead", "inactive", "failed":
		return true
	default:
		return false
	}
}

func (t *opTracker) reconcileStopped(instanceID, state, detail, liveToken string) (tagOpID string, promoted *tunnelv1.OperationResult) {
	if instanceID == "" || (state != docker.StateMissing && !isConfirmedStoppedStatus(state, detail)) {
		return "", nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return "", nil
	}
	rec := t.instances[instanceID]
	if rec == nil {
		return "", nil
	}
	for rec.PendingStopOpID != "" {
		opID := rec.PendingStopOpID
		if t.inFlightStops[instanceID] == opID {
			return "", nil
		}
		// 已记为明确拒收的尝试（含旧 WAL）直接撤回，绝不升级 Ok。
		if isRecordedDefinitiveRejectionLocked(rec, opID) {
			prevRec := rec.clone()
			retirePendingStopLocked(rec, opID)
			if perr := t.persistLocked(); perr != nil {
				t.instances[instanceID] = prevRec
				if errors.Is(perr, errUncertainPersist) {
					t.corrupted = true
					t.corruptErr = perr
				}
				return "", nil
			}
			continue
		}
		// 非 missing 时须精确匹配 liveToken，防同名替换容器 exited 误确认原容器 Stop。
		expectedToken := rec.PendingStopTokens[opID]
		if expectedToken == "" && rec.LastContainerToken != "" && rec.LastContainerTokenOp != "" && rec.LastContainerTokenOp == rec.LastEnsureOpBase {
			expectedToken = rec.LastContainerToken
		}
		if state != docker.StateMissing && expectedToken != "" && liveToken != expectedToken {
			return "", nil
		}
		prevRec := rec.clone()
		prevOrder := append([]string(nil), t.order...)
		t.touchOrderLocked(instanceID)
		recFence := rec.PendingStopFences[opID]
		if recFence == 0 {
			recFence = rec.MaxFenceSeq
		}
		sr := storedResult{OperationID: opID, Ok: true, FenceSeq: recFence}
		rec.Deleted = false
		recordCompletedStopLocked(rec, opID, sr)
		if rec.LastEnsureOpBase != "" {
			if opBaseOf(opID) != rec.LastEnsureOpBase {
				retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
			} else {
				rec.LastEnsureOpBase = ""
			}
		}
		rec.LastContainerToken = ""
		rec.LastContainerTokenOp = ""
		lastCopy := sr
		pendCopy := sr
		rec.LastResult = &lastCopy
		rec.PendingResult = &pendCopy
		if perr := t.persistLocked(); perr != nil {
			t.instances[instanceID] = prevRec
			t.order = prevOrder
			if errors.Is(perr, errUncertainPersist) {
				t.corrupted = true
				t.corruptErr = perr
			}
			return "", nil
		}
		return opID, sr.toProto()
	}
	if rec.LastStoppedOpID != "" {
		if state != docker.StateMissing && rec.LastStoppedToken != "" && liveToken != rec.LastStoppedToken {
			return "", nil
		}
		return rec.LastStoppedOpID, nil
	}
	return "", nil
}

func isRecordedDefinitiveRejectionLocked(rec *instanceOpRecord, opID string) bool {
	if rec == nil || opID == "" {
		return false
	}
	if sr, ok := rec.CompletedStops[opID]; ok && !sr.Ok && isDefinitiveStopRejection(sr.ErrorCode) {
		return true
	}
	if rec.LastResult != nil && rec.LastResult.OperationID == opID && !rec.LastResult.Ok && isDefinitiveStopRejection(rec.LastResult.ErrorCode) {
		return true
	}
	if rec.PendingResult != nil && rec.PendingResult.OperationID == opID && !rec.PendingResult.Ok && isDefinitiveStopRejection(rec.PendingResult.ErrorCode) {
		return true
	}
	return false
}

// 按 (OperationID, Ok, ErrorCode) 全匹配清除，防并发旧 TIMEOUT 误删已升级的 Ok。
func (t *opTracker) markDelivered(instanceID string, res *tunnelv1.OperationResult) {
	if instanceID == "" || res == nil || res.GetOperationId() == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return
	}
	rec := t.instances[instanceID]
	if rec == nil || rec.PendingResult == nil {
		return
	}
	if rec.PendingResult.OperationID != res.GetOperationId() ||
		rec.PendingResult.Ok != res.GetOk() ||
		rec.PendingResult.ErrorCode != res.GetErrorCode() {
		return
	}
	prevPending := rec.PendingResult
	rec.PendingResult = nil
	if perr := t.persistLocked(); perr != nil {
		rec.PendingResult = prevPending
		if errors.Is(perr, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = perr
		}
	}
}

type replayItem struct {
	instanceID string
	res        *tunnelv1.OperationResult
}

func isPendingStopOpLocked(rec *instanceOpRecord, opID string) bool {
	if rec == nil || opID == "" {
		return false
	}
	if rec.PendingStopOpID == opID {
		return true
	}
	for _, p := range rec.PriorPendingStopOpIDs {
		if p == opID {
			return true
		}
	}
	return false
}

func isUnconfirmedPendingStopErrorLocked(rec *instanceOpRecord, sr *storedResult) bool {
	return sr != nil && !sr.Ok && !isDefinitiveStopRejection(sr.ErrorCode) && isPendingStopOpLocked(rec, sr.OperationID)
}

func (t *opTracker) isUnconfirmedPendingStopError(instanceID string, res *tunnelv1.OperationResult) bool {
	if instanceID == "" || res == nil || res.GetOk() || res.GetOperationId() == "" {
		return false
	}
	if isDefinitiveStopRejection(res.GetErrorCode()) {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return false
	}
	rec := t.instances[instanceID]
	return isPendingStopOpLocked(rec, res.GetOperationId())
}

func (t *opTracker) snapshotReplay(includeLast bool) []replayItem {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted || len(t.instances) == 0 {
		return nil
	}
	instIDs := make([]string, 0, len(t.instances))
	for id := range t.instances {
		instIDs = append(instIDs, id)
	}
	sort.Strings(instIDs)
	var out []replayItem
	for _, id := range instIDs {
		rec := t.instances[id]
		if rec == nil {
			continue
		}
		// 仍属 PendingStopOpID 的含糊错误绝不先于 Reconcile 重放，防止提前把 PG 一次性 node_result 写死为 error。
		if rec.PendingResult != nil && rec.PendingResult.OperationID != "" {
			if !isUnconfirmedPendingStopErrorLocked(rec, rec.PendingResult) {
				out = append(out, replayItem{instanceID: id, res: rec.PendingResult.toProto()})
			}
		} else if includeLast && rec.LastResult != nil && rec.LastResult.OperationID != "" {
			if !isUnconfirmedPendingStopErrorLocked(rec, rec.LastResult) {
				out = append(out, replayItem{instanceID: id, res: rec.LastResult.toProto()})
			}
		}
	}
	return out
}

func annotateStoppedDetail(state, detail, lastStoppedOpID string) string {
	if (state != docker.StateStopped && state != docker.StateMissing) || lastStoppedOpID == "" {
		return detail
	}
	return provider.FormatStopAttemptDetail(lastStoppedOpID, detail)
}
