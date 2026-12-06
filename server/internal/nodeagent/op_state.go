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
}

func toStoredResult(r *tunnelv1.OperationResult) storedResult {
	if r == nil {
		return storedResult{}
	}
	return storedResult{
		OperationID: r.GetOperationId(),
		Ok:          r.GetOk(),
		ErrorCode:   r.GetErrorCode(),
		Message:     r.GetMessage(),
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
	LastStoppedOpID       string                  `json:"last_stopped_op_id,omitempty"`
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

// opTracker 按实例维护节点侧操作围栏、变更前操作意图日志与未送达操作结果的持久/内存缓存（D-126）：
//  1. 拒绝同编号重复 Stop、同一操作的旧尝试乱序 Ensure/Stop/Delete，以及跨 operation 的过期 Ensure/Stop/Delete
//     （优先按 PostgreSQL 事务单调递增的 per-instance fence_seq 严格定序，兼容回退到毫秒级 ULID、expected_run_op_id、
//     按 Ensure 绑定的容器 ID 实体令牌及按实例隔离、FIFO 有界淘汰的已删除墓碑）；
//  2. 在执行 Provider.Stop 之前持久化 PendingStopOpID 意图（写入失败则 fail-closed 拒绝执行 Stop，不留无证据停机窗口）；
//     且仅在确认容器停机后才淘汰 LastEnsureOpBase，使超时后容器仍在运行时可按原运行代次重试 Stop；
//  3. Provider 返回含糊错误（如 TIMEOUT）但实际容器已确认进入停机终态（排除 paused/restarting 等非终态）时，
//     操作收尾与重启后的 Reconcile 均可按 PendingStopOpID 与真实状态对账，升级为成功回执并写入 [stopped_attempt=<op>.<n>] 标签。
type opTracker struct {
	mu                sync.Mutex
	statePath         string
	corrupted         bool
	corruptErr        error
	instances         map[string]*instanceOpRecord
	order             []string
	deletedTombstones map[string]deletedTombstone
	tombstoneOrder    []string
	// syncDirFn 在 Rename 后同步父目录，默认使用 syncDirectory；仅测试可注入故障验证落盘失败 fail-closed。
	syncDirFn func(string) error
}

func newOpTracker() *opTracker {
	return &opTracker{
		instances:         map[string]*instanceOpRecord{},
		deletedTombstones: map[string]deletedTombstone{},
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

	raw, err := os.ReadFile(p) //nolint:gosec // 节点状态目录由服务端配置限定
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
		// 顶层非 JSON 对象（例如 null、空文件、数组或标量）：锁存损坏并保留原文件，绝不视为空状态（D-126）。
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("validate node op state %s: top-level JSON value must be an object", p)
		t.mu.Unlock()
		return t.corruptErr
	}
	var st persistedOpState
	if err := json.Unmarshal(trimmed, &st); err != nil {
		// 状态文件损坏：保留原文件不被覆盖，并锁存损坏状态使节点在恢复前拒绝相关变更（D-126）。
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("decode node op state %s: %w", p, err)
		t.mu.Unlock()
		return t.corruptErr
	}
	if len(st.DeletedTombstones) > 0 && len(st.TombstoneOrder) == 0 {
		// 兼容升级自不含 tombstone_order 字段的旧 WAL：按最旧优先确定性重建淘汰顺序（D-126）。
		st.TombstoneOrder = sortTombstoneKeysOldestFirst(st.DeletedTombstones)
	}
	if err := validatePersistedOpState(&st); err != nil {
		// 语法合法但结构损坏（例如实例记录为 null、order 与 instances 不一致等）：同样锁存损坏并保留原文件（D-126）。
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("validate node op state %s: %w", p, err)
		t.mu.Unlock()
		return t.corruptErr
	}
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
	return nil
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
	if err := writeAndRenameWAL(t.statePath, raw); err != nil {
		return err
	}
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("sync node op state dir: %w", err)
	}
	return nil
}

// persistTransactionalLocked 在变更前 WAL（begin）落盘时区分 Rename 前失败与 Rename 后目录同步失败（D-126）：
//   - Rename 之前失败：旧 WAL 文件从未被改写，返回 pathRestored=true，调用方可安全回滚内存并回报 STOP_NOT_DISPATCHED；
//   - Rename 之后 syncDir 失败：立即尝试用先前 WAL 字节恢复并再次 syncDir；仅当先前 WAL 被持久恢复后才视为可干净回滚；
//     若恢复的目录同步或写回失败，则按不确定提交锁存 t.corrupted 并返回包装 errUncertainPersist 的错误（绝不伪装成可安全清除未决标记的未派发）。
func (t *opTracker) persistTransactionalLocked() (pathRestored bool, err error) {
	if t.statePath == "" {
		return false, nil
	}
	prevRaw, readErr := os.ReadFile(t.statePath) //nolint:gosec // 节点状态目录由服务端配置限定
	hadPrev := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return true, fmt.Errorf("snapshot previous node op state: %w", readErr)
	}
	raw, dir, err := t.encodeAndPrepareWAL()
	if err != nil {
		return true, err
	}
	if err := writeAndRenameWAL(t.statePath, raw); err != nil {
		return true, err
	}
	syncErr := t.syncDir(dir)
	if syncErr == nil {
		return false, nil
	}
	restoredPath, durablyRestored, restoreErr := t.restorePrevWALLocked(dir, prevRaw, hadPrev)
	if durablyRestored {
		return true, fmt.Errorf("sync node op state dir (previous WAL durably restored): %w", syncErr)
	}
	t.corrupted = true
	t.corruptErr = fmt.Errorf("%w: sync dir: %v; restore previous WAL: %v", errUncertainPersist, syncErr, restoreErr)
	return restoredPath, t.corruptErr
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
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("mkdir node op state dir: %w", err)
	}
	return raw, dir, nil
}

func (t *opTracker) syncDir(dir string) error {
	fn := t.syncDirFn
	if fn == nil {
		fn = syncDirectory
	}
	return fn(dir)
}

func writeAndRenameWAL(dst string, raw []byte) error {
	tmp := dst + ".tmp"
	return writeAndRenameWALTemp(tmp, dst, raw)
}

func writeAndRenameWALTemp(tmp, dst string, raw []byte) error {
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // 节点状态目录由服务端配置限定
	if err != nil {
		return fmt.Errorf("open node op state temp file: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write node op state temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("sync node op state temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close node op state temp file: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename node op state: %w", err)
	}
	return nil
}

func (t *opTracker) restorePrevWALLocked(dir string, prevRaw []byte, hadPrev bool) (pathRestored, durablyRestored bool, err error) {
	if hadPrev {
		if werr := writeAndRenameWALTemp(t.statePath+".restore.tmp", t.statePath, prevRaw); werr != nil {
			return false, false, werr
		}
	} else {
		if rerr := os.Remove(t.statePath); rerr != nil && !os.IsNotExist(rerr) {
			return false, false, rerr
		}
	}
	if serr := t.syncDir(dir); serr != nil {
		return true, false, serr
	}
	return true, true, nil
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

func (t *opTracker) ensureRecordLocked(instanceID string) (*instanceOpRecord, recordMutation, error) {
	if t.instances == nil {
		t.instances = map[string]*instanceOpRecord{}
	}
	if t.deletedTombstones == nil {
		t.deletedTombstones = map[string]deletedTombstone{}
	}
	if cur, ok := t.instances[instanceID]; ok && cur != nil {
		return cur, recordMutation{}, nil
	}
	var mut recordMutation
	if len(t.order) >= maxTrackedInstances {
		// 仅允许淘汰已删除且无待重放/未决停机记录的实例，并将其围栏摘要迁入按实例隔离的 deletedTombstones；
		// 当 deletedTombstones 达到上限（65,536）时按 FIFO 淘汰最旧墓碑，避免长寿命或高周转空节点永久拒绝新实例，
		// 同时绝不淘汰存活实例、也不以节点级全局水位误伤从未见过的新实例（D-126）。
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

// predatesReferenceOp 仅在缺少跨副本权威 fence_seq 时作为回退排序，按 ULID 毫秒时间戳严格比较，
// 绝不拿不同控制面副本独立随机生成的低 80 位熵段做因果先后判定（D-126）。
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
	rec.LastStoppedOpID = opID
	rec.PendingStopOpID = ""
	rec.PriorPendingStopOpIDs = nil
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
			evict := rec.StopOrder[0]
			rec.StopOrder = rec.StopOrder[1:]
			delete(rec.CompletedStops, evict)
		}
		rec.StopOrder = append(rec.StopOrder, opID)
	}
	rec.CompletedStops[opID] = sr
}

func pushPendingStopLocked(rec *instanceOpRecord, opID string) {
	if opID == "" {
		return
	}
	if rec.PendingStopOpID == opID {
		return
	}
	if rec.PendingStopOpID != "" {
		rec.PriorPendingStopOpIDs = removeFromSlice(rec.PriorPendingStopOpIDs, rec.PendingStopOpID)
		rec.PriorPendingStopOpIDs = append(rec.PriorPendingStopOpIDs, rec.PendingStopOpID)
		if len(rec.PriorPendingStopOpIDs) > maxStopsPerInstance {
			rec.PriorPendingStopOpIDs = rec.PriorPendingStopOpIDs[len(rec.PriorPendingStopOpIDs)-maxStopsPerInstance:]
		}
	}
	rec.PriorPendingStopOpIDs = removeFromSlice(rec.PriorPendingStopOpIDs, opID)
	rec.PendingStopOpID = opID
}

func retirePendingStopLocked(rec *instanceOpRecord, opID string) {
	if opID == "" {
		return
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

// completedStop 查询该 Stop 尝试是否已执行完成并返回缓存结果，用于重放时跳过不必要的容器 Inspect。
func (t *opTracker) completedStop(instanceID, opID string) *tunnelv1.OperationResult {
	if instanceID == "" || opID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	if rec == nil {
		return nil
	}
	if sr, ok := rec.CompletedStops[opID]; ok {
		return sr.toProto()
	}
	return nil
}

// checkStop 在执行 Stop 前校验该 opID 是否已执行完成、已被更高 fence_seq 或同一操作的更新尝试覆盖，或已被跨 operation 的更新 Ensure 覆盖。
func (t *opTracker) checkStop(instanceID, opID, expectedRunOpID string, fenceSeq uint64) (prev *tunnelv1.OperationResult, stale bool, reason string) {
	if instanceID == "" || opID == "" {
		return nil, false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	stopBase := opBaseOf(opID)
	if rec == nil {
		if stale, reason := t.checkTombstoneLocked(instanceID, "stop", opID, fenceSeq); stale {
			return nil, true, reason
		}
		return nil, false, ""
	}
	if sr, ok := rec.CompletedStops[opID]; ok {
		return sr.toProto(), false, ""
	}
	if fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq < rec.MaxFenceSeq {
		return nil, true, fmt.Sprintf("stop %s fence_seq %d superseded by %d", opID, fenceSeq, rec.MaxFenceSeq)
	}
	base, attempt, parsed := parseOpAttempt(opID)
	if parsed && rec.MaxAttemptByOp != nil {
		if maxAttempt, exists := rec.MaxAttemptByOp[base]; exists && attempt < maxAttempt {
			return nil, true, fmt.Sprintf("stop attempt %s superseded by attempt %s.%d", opID, base, maxAttempt)
		}
	}
	authoritativeNewer := fenceSeq > 0 && rec.MaxFenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if !authoritativeNewer {
		if ref, stale := predatesReferenceOp(stopBase, rec.LastEnsureOpBase, rec.LastStoppedOpID, rec.PendingStopOpID, rec.LastOpBase); stale {
			return nil, true, fmt.Sprintf("stop %s predates newer operation %s", opID, ref)
		}
	}
	if expectedRunOpID != "" && rec.RetiredEnsureOps[expectedRunOpID] {
		return nil, true, fmt.Sprintf("stop %s expected retired run %s", opID, expectedRunOpID)
	}
	if rec.LastEnsureOpBase != "" {
		if expectedRunOpID != "" && rec.LastEnsureOpBase != expectedRunOpID {
			// 允许以下两类合法情形：
			//  1) 节点回滚 N-1 后旧版 Agent 执行了更新的 Ensure B（未写 WAL），升级回新版后用户对 B 发起合法 Stop：
			//     expectedRunOpID（B）的毫秒时间戳严格晚于陈旧的 LastEnsureOpBase（A），同时未早于 LastOpBase；
			//  2) 同一操作的撤回/回滚停止（Ensure 未送达节点、容器此前已停且当前 op 未被更新 Ensure 淘汰）。
			// 其余跨操作不匹配（例如期望旧代次 A 但节点已运行新代次 B）一律按 STALE_STOP 拒绝（D-126）。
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
				return nil, true, fmt.Sprintf("stop %s expected run %s, but instance is on run %s", opID, expectedRunOpID, rec.LastEnsureOpBase)
			}
		}
	}
	return nil, false, ""
}

// hasRuntimeToken 报告本实例是否在 WAL 中记录了与当前 LastEnsureOpBase 绑定的容器 ID 实体令牌（D-126）。
func (t *opTracker) hasRuntimeToken(instanceID string) bool {
	if instanceID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	return rec != nil && rec.LastContainerToken != "" && rec.LastContainerTokenOp != "" && rec.LastContainerTokenOp == rec.LastEnsureOpBase
}

// runtimeTokenFor 返回 WAL 中绑定于当前 LastEnsureOpBase（且在 expectedRunOpID 非空时匹配之）的不可变容器 ID，
// 供 Node Agent 在执行 Stop 时传给支持按容器 ID 停机的 Provider，消除按容器名停机的 TOCTOU 竞态（D-126）。
func (t *opTracker) runtimeTokenFor(instanceID, expectedRunOpID string) string {
	if instanceID == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	if rec == nil || rec.LastContainerToken == "" || rec.LastContainerTokenOp == "" || rec.LastContainerTokenOp != rec.LastEnsureOpBase {
		return ""
	}
	if expectedRunOpID != "" && rec.LastContainerTokenOp != expectedRunOpID {
		return ""
	}
	return rec.LastContainerToken
}

// pendingStopInstanceIDs 返回 WAL 中存在尚未确认停机意图（PendingStopOpID 非空）的全部实例 ID（排序稳定），
// 供全量对账补查已从 Docker List 中消失（missing）的容器，防止重启后未决 Stop 永久卡住（D-126）。
func (t *opTracker) pendingStopInstanceIDs() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return nil
	}
	var out []string
	for id, rec := range t.instances {
		if rec != nil && rec.PendingStopOpID != "" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// recordRuntimeToken 在 Ensure 成功完成后保存与该 Ensure 绑定的容器 ID 实体令牌，
// 供节点回滚再升级后核对容器是否已被旧版 Agent 重建（D-126）。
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
	rec.LastContainerToken = token
	rec.LastContainerTokenOp = base
	_ = t.persistLocked()
}

// reconcileRuntimeToken 在执行 Stop 前核对真实容器 ID 实体令牌：仅当令牌明确绑定于当前 LastEnsureOpBase 且真实容器 ID 已更换
// （说明容器已被旧版 Agent 或外部重建而非 Docker unless-stopped 自重启），才淘汰陈旧的 LastEnsureOpBase 并清空旧令牌（D-126）。
func (t *opTracker) reconcileRuntimeToken(instanceID, liveToken string) {
	if instanceID == "" || liveToken == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return
	}
	rec := t.instances[instanceID]
	if rec == nil || rec.LastContainerToken == "" || rec.LastContainerTokenOp == "" ||
		rec.LastContainerTokenOp != rec.LastEnsureOpBase || rec.LastContainerToken == liveToken {
		return
	}
	if rec.LastEnsureOpBase != "" {
		retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
		rec.LastEnsureOpBase = ""
	}
	rec.LastContainerToken = ""
	rec.LastContainerTokenOp = ""
	_ = t.persistLocked()
}

// checkEnsure 在执行 Ensure 前校验该 opID 是否已被更高 fence_seq、同操作的更高序号、已淘汰运行、该实例的已删除墓碑，
// 或早于节点已接受的更新操作（Ensure/Stop/Delete），防止迟到的旧 Ensure 覆写 LastEnsureOpBase、重启已停容器或重建已删除实例（D-126）。
func (t *opTracker) checkEnsure(instanceID, opID string, fenceSeq uint64) (stale bool, reason string) {
	if instanceID == "" || opID == "" {
		return false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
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

// checkDelete 在执行 Delete 前校验该 opID 是否已被更高 fence_seq、同操作的更高序号（例如 Rebuild 的 Ensure.1 -> Delete.2 -> Ensure.3 之后迟到的 Delete.2）
// 或跨操作更新指令覆盖，防止迟到的旧 Delete 删除已替换的新容器及其数据卷（D-126）。
func (t *opTracker) checkDelete(instanceID, opID string, fenceSeq uint64) (stale bool, reason string) {
	if instanceID == "" || opID == "" {
		return false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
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

// begin 在真正调用 Provider 变更容器之前写入并持久化操作意图（WAL）；
// 若状态文件已损坏、达容量上限且无已删除可淘汰记录、或持久化失败则完整回滚内存（包括被淘汰的实例记录与墓碑）并返回错误，绝不留下无证据窗口（D-126）。
func (t *opTracker) begin(instanceID, kind, opID string, fenceSeq uint64) error {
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
		// 仅登记待确认停止意图（同时保留此前真正未决的更早尝试），绝不在 Provider.Stop 确认停机前淘汰 LastEnsureOpBase：
		// 若首次 Stop 超时且容器仍在运行，控制器后续可按原运行代次重试 Stop（D-126）。
		if opID != "" {
			pushPendingStopLocked(rec, opID)
		}
	case "ensure":
		rec.Deleted = false
		rec.LastStoppedOpID = ""
		rec.PendingStopOpID = ""
		rec.PriorPendingStopOpIDs = nil
		// 新 Ensure 开始前清除上一次运行采集的容器令牌，避免新 Ensure 成功后单次 Inspect 失败残留旧代次令牌误判（D-126）。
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
		rec.PendingStopOpID = ""
		rec.PriorPendingStopOpIDs = nil
	}
	if pathRestored, err := t.persistTransactionalLocked(); err != nil {
		if pathRestored {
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
		return err
	}
	return nil
}

// record 在操作执行完成后更新本实例的围栏状态与待回报结果并持久化。
func (t *opTracker) record(instanceID, kind, opID string, fenceSeq uint64, res *tunnelv1.OperationResult) error {
	if instanceID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return fmt.Errorf("node op state is corrupted: %w", t.corruptErr)
	}
	rec, _, err := t.ensureRecordLocked(instanceID)
	if err != nil {
		return err
	}
	authoritativeNewer := fenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if authoritativeNewer {
		rec.MaxFenceSeq = fenceSeq
	}
	recordMaxAttemptLocked(rec, opID)
	advanceLastOpBaseLocked(rec, opID, authoritativeNewer)
	sr := toStoredResult(res)
	if opID != "" {
		lastCopy := sr
		pendCopy := sr
		rec.LastResult = &lastCopy
		rec.PendingResult = &pendCopy
	}
	if res.GetOk() {
		switch kind {
		case "stop":
			recordCompletedStopLocked(rec, opID, sr)
			if rec.LastEnsureOpBase != "" && opBaseOf(opID) != rec.LastEnsureOpBase {
				retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
			}
			rec.LastContainerToken = ""
			rec.LastContainerTokenOp = ""
		case "ensure":
			rec.Deleted = false
			rec.LastStoppedOpID = ""
			rec.PendingStopOpID = ""
			rec.PriorPendingStopOpIDs = nil
			if base := opBaseOf(opID); base != "" {
				rec.LastEnsureOpBase = base
			}
		case "delete":
			rec.Deleted = true
			rec.LastStoppedOpID = ""
			rec.PendingStopOpID = ""
			rec.PriorPendingStopOpIDs = nil
			rec.LastContainerToken = ""
			rec.LastContainerTokenOp = ""
			// 仅跨操作删除成功时淘汰先前运行代次；同一 Rebuild 操作的 Ensure(.1)->Delete(.2)->Ensure(.3)
			// 共享同一 opBase，由 MaxFenceSeq 与 MaxAttemptByOp 拦住 .1/.2 并放行替换容器 .3（D-126）。
			if rec.LastEnsureOpBase != "" && opBaseOf(opID) != rec.LastEnsureOpBase {
				retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
				rec.LastEnsureOpBase = ""
			}
		}
	} else if kind == "stop" && isDefinitiveStopRejection(res.GetErrorCode()) {
		// 明确的停机前/实体校验拒收（STALE_STOP / STOP_NOT_DISPATCHED / ATTEMPT_SUPERSEDED）在同一 WAL 写入中
		// 持久化拒收结果并撤回其匹配的 PendingStopOpID（同时保留此前真正未决的更早尝试），防止后续对账把被拒收的尝试反转成 Ok（D-126）。
		recordRejectedStopLocked(rec, opID, sr)
	}
	return t.persistLocked()
}

// isConfirmedStoppedStatus 仅对明确的停机终态返回 true（Docker exited/dead、systemd inactive，或无 detail 的测试替身 StateStopped）；
// 严格排除 deactivating、activating、reloading、created、paused、restarting、running、removing、unknown、failed 等非停机终态（D-126）。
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
	case "exited", "dead", "inactive":
		return true
	default:
		return false
	}
}

// reconcileStopped 将真实容器状态与持久化的停止意图对账（D-126）：
// 仅在容器已明确消失（missing）或进入停机终态（isConfirmedStoppedStatus，严格排除 created / paused / restarting 等非终态）时才推进确认：
// 优先处理当前有效的 PendingStopOpID（避免旧的 LastStoppedOpID 遮蔽更新的待确认 Stop），
// 若此前 Stop 返回含糊错误（如 TIMEOUT）或在汇报前节点崩溃重启，则将 PendingStopOpID 升级为已确认停止（写入 LastStoppedOpID、CompletedStops 及待重放 Ok 回执）。
func (t *opTracker) reconcileStopped(instanceID, state, detail string) (tagOpID string, promoted *tunnelv1.OperationResult) {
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
	if rec.PendingStopOpID != "" {
		opID := rec.PendingStopOpID
		sr := storedResult{OperationID: opID, Ok: true}
		recordCompletedStopLocked(rec, opID, sr)
		if rec.LastEnsureOpBase != "" && opBaseOf(opID) != rec.LastEnsureOpBase {
			retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
		}
		rec.LastContainerToken = ""
		rec.LastContainerTokenOp = ""
		lastCopy := sr
		pendCopy := sr
		rec.LastResult = &lastCopy
		rec.PendingResult = &pendCopy
		_ = t.persistLocked()
		return opID, sr.toProto()
	}
	if rec.LastStoppedOpID != "" {
		return rec.LastStoppedOpID, nil
	}
	return "", nil
}

// markDelivered 在 OperationResult 经隧道成功发送后清除 PendingResult（保留 LastResult 供断线重连幂等重放）。
func (t *opTracker) markDelivered(instanceID, opID string) {
	if instanceID == "" || opID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	if rec == nil || rec.PendingResult == nil || rec.PendingResult.OperationID != opID {
		return
	}
	rec.PendingResult = nil
	_ = t.persistLocked()
}

type replayItem struct {
	instanceID string
	res        *tunnelv1.OperationResult
}

func (t *opTracker) snapshotReplay(includeLast bool) []replayItem {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.instances) == 0 {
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
		if rec.PendingResult != nil && rec.PendingResult.OperationID != "" {
			out = append(out, replayItem{instanceID: id, res: rec.PendingResult.toProto()})
		} else if includeLast && rec.LastResult != nil && rec.LastResult.OperationID != "" {
			out = append(out, replayItem{instanceID: id, res: rec.LastResult.toProto()})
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
