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

// walTxBackup 是变更前（begin）两阶段提交在 Rename 主 WAL 之前落盘的回滚记录（node-op-state.json.tx，D-126）：
// 阶段 1 写入 committed=false 与旧 WAL 备份并同步目录；阶段 2 写入主 WAL 并同步目录；
// 阶段 3 将已存在的 .tx 原地覆写为 committed=true 并 fsync 文件（不依赖额外删除目录项或第 3 次目录 sync）后才允许调用 Provider。
// 重启时若发现 committed=false 或损坏的 .tx，说明上次 begin 从未派发至 Provider，先恢复主 WAL 并同步目录后再清理 .tx（任意步骤失败即锁存 corrupted=true），
// 彻底杜绝任何阶段故障时重启复活未派发 Stop 的窗口。
type walTxBackup struct {
	Committed bool            `json:"committed"`
	HadPrev   bool            `json:"had_prev"`
	Prev      json.RawMessage `json:"prev,omitempty"`
}

// opTracker 按实例维护节点侧操作围栏、变更前操作意图日志与未送达操作结果的持久/内存缓存（D-126）：
//  1. 拒绝同编号重复 Stop、同一操作的旧尝试乱序 Ensure/Stop/Delete，以及跨 operation 的过期 Ensure/Stop/Delete
//     （优先按 PostgreSQL 事务单调递增的 per-instance fence_seq 严格定序，兼容回退到毫秒级 ULID、expected_run_op_id、
//     按 Ensure 绑定的容器 ID 实体令牌及按实例隔离、FIFO 有界淘汰的已删除墓碑）；
//  2. 在执行 Provider.Stop 之前以两阶段事务（.tx 备份 → Rename 主 WAL → 同步父目录 → 原地 fsync .tx committed=true）持久化 PendingStopOpID 及目标容器 ID，
//     并在内存 inFlightStops 登记在途 Stop 防止并发 Reconcile 抢先确认尚未被 Provider 拒收的在途 Stop；
//     且仅在确认原容器实体停机后才淘汰 LastEnsureOpBase，使超时后容器仍在运行时可按原运行代次重试 Stop；
//  3. Provider 返回含糊错误（如 TIMEOUT）但实际原容器（实体 ID 一致）或已不存在进入停机终态时，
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
	// inFlightStops 记录当前进程内正在执行 Provider.Stop 的 (instanceID -> opID)，防止并发 Reconcile 抢先确认在途 Stop（D-126）。
	inFlightStops map[string]string
	// syncDirFn 在 Rename 后同步父目录，默认使用 syncDirectory；仅测试可注入故障验证落盘失败 fail-closed。
	syncDirFn func(string) error
	// commitTxFn 在阶段 3 将 .tx 首字节从 '0' 原子写为 '1' 并 fsync，默认使用 commitTxFlag；仅测试可注入故障。
	commitTxFn func(string) error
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
	// 兼容升级自旧版 WAL（例如 d5f8b65e 在记录 STALE_STOP 时未同步清除 PendingStopOpID）：
	// 启动加载时自动将已在 LastResult/PendingResult/CompletedStops 中明确拒收的尝试迁入 CompletedStops 并撤回其 PendingStopOpID，
	// 防止重启对账把旧 WAL 中的 STALE_STOP 反转成 Ok=true（D-126）。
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
		_ = t.persistLocked()
	}
	return nil
}

// recoverUncommittedTx 在启动加载 WAL 前检查是否存在未提交的 .tx 回滚备份（支持新格式 "0\n"/"1\n"+JSON 与旧格式纯 JSON）：
//   - 若 .tx 不存在或已标记提交（前缀 "1\n" 或旧格式 committed=true），说明上次提交已完成；
//   - 若 .tx 未提交（前缀 "0\n" 或旧格式 committed=false），先将主 WAL 还原为 .tx 中的旧状态并立即 syncDir(dir)，
//     确认主 WAL 恢复落盘后再移除 .tx 并再次 syncDir(dir)；
//   - 若 .tx 非 JSON 对象（含 "null"、空文件或截断内容）或任意步骤失败，均返回错误使调用方锁存 corrupted=true，绝不删主 WAL 或加载未提交 WAL（D-126）。
func (t *opTracker) recoverUncommittedTx(dir, statePath string) error {
	txPath := statePath + ".tx"
	txRaw, err := os.ReadFile(txPath) //nolint:gosec // 节点状态目录由服务端配置限定
	if os.IsNotExist(err) {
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
	if (hasFlagPrefix && committedPrefix) || (!hasFlagPrefix && bk.Committed) {
		return nil
	}
	if bk.HadPrev {
		trimmedPrev := bytes.TrimSpace(bk.Prev)
		if len(trimmedPrev) == 0 || trimmedPrev[0] != '{' {
			return fmt.Errorf("validate uncommitted node op tx %s: missing or invalid previous WAL object payload", txPath)
		}
		if err := writeAndRenameWALTemp(statePath+".restore.tmp", statePath, bk.Prev); err != nil {
			return fmt.Errorf("restore previous WAL from uncommitted tx %s: %w", txPath, err)
		}
	} else {
		if err := os.Remove(statePath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove uncommitted WAL %s: %w", statePath, err)
		}
	}
	// 先持久化恢复后的主 WAL 目录项，再删除 .tx，防止两步之间断电导致未提交 WAL 在无 .tx 状态下复活。
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("sync restored WAL dir before removing tx %s: %w", dir, err)
	}
	if err := os.Remove(txPath); err != nil && !os.IsNotExist(err) {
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
	if err := writeAndRenameWAL(t.statePath, raw); err != nil {
		return err
	}
	if err := t.syncDir(dir); err != nil {
		return fmt.Errorf("sync node op state dir: %w", err)
	}
	return nil
}

// persistTransactionalLocked 采用两阶段回滚日志（.tx）持久化变更前 WAL（begin / pre-dispatch 拒收，D-126）：
//  1. 阶段 1：以 "0\n"+JSON 格式将先前 WAL 备份原子写入 <statePath>.tx 并同步父目录；此阶段失败未改写主 WAL；
//  2. 阶段 2：写入临时文件 fsync → Rename 覆盖主 WAL → 同步父目录；若同步失败则按“先恢复主 WAL → syncDir → 删除 .tx → syncDir”顺序恢复；
//  3. 阶段 3：以 os.O_WRONLY（绝不 O_TRUNC、绝不 Rename 替换 .tx）单字节 WriteAt('1', 0) + f.Sync() 提交：
//     - 单字节写不撕裂、不毁坏回滚备份 JSON、不改动目录项（无需第 3 次 syncDir）、非 CoW 文件系统不分配新块；
//     - f.Sync()/Close 失败时原地写回 '0' 并同步，再经 restoreFromTxLocked 恢复先前 WAL，杜绝 ENOSPC 变砖与重启复活未提交 WAL。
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
	if werr := writeAndRenameWALTemp(txPath+".tmp", txPath, txBytes); werr != nil {
		return true, fmt.Errorf("write node op tx backup: %w", werr)
	}
	if serr := t.syncDir(dir); serr != nil {
		// 主 WAL 尚未改写；尽力清理未提交的 .tx 后回滚。若清理或同步同样失败，则按不确定提交锁存损坏。
		if rerr := os.Remove(txPath); rerr != nil && !os.IsNotExist(rerr) {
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
	if err := writeAndRenameWAL(t.statePath, raw); err != nil {
		if rerr := os.Remove(txPath); rerr != nil && !os.IsNotExist(rerr) {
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
		restoredPath, durablyRestored, restoreErr := t.restoreFromTxLocked(dir, txPath, prevRaw, hadPrev)
		if durablyRestored {
			return true, fmt.Errorf("sync node op state dir (previous WAL durably restored): %w", syncErr)
		}
		t.corrupted = true
		t.corruptErr = fmt.Errorf("%w: sync dir: %v; restore previous WAL: %v", errUncertainPersist, syncErr, restoreErr)
		return restoredPath, t.corruptErr
	}
	if cerr := t.commitTx(txPath); cerr != nil {
		// 提交首字节失败（内部已将 '0' 写回且回滚 JSON 备份完整保留），按标准路径恢复先前 WAL。
		restoredPath, durablyRestored, restoreErr := t.restoreFromTxLocked(dir, txPath, prevRaw, hadPrev)
		if durablyRestored {
			return true, fmt.Errorf("commit node op tx (previous WAL durably restored): %w", cerr)
		}
		t.corrupted = true
		t.corruptErr = fmt.Errorf("%w: commit tx: %v; restore previous WAL: %v", errUncertainPersist, cerr, restoreErr)
		return restoredPath, t.corruptErr
	}
	return false, nil
}

func (t *opTracker) commitTx(txPath string) error {
	fn := t.commitTxFn
	if fn == nil {
		fn = commitTxFlag
	}
	return fn(txPath)
}

func commitTxFlag(txPath string) error {
	f, err := os.OpenFile(txPath, os.O_WRONLY, 0o600) //nolint:gosec // 节点状态目录由服务端配置限定
	if err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte{'1'}, 0); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_, _ = f.WriteAt([]byte{'0'}, 0)
		_ = f.Sync()
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		if rf, rerr := os.OpenFile(txPath, os.O_WRONLY, 0o600); rerr == nil { //nolint:gosec // 节点状态目录由服务端配置限定
			_, _ = rf.WriteAt([]byte{'0'}, 0)
			_ = rf.Sync()
			_ = rf.Close()
		}
		return err
	}
	return nil
}

func (t *opTracker) restoreFromTxLocked(dir, txPath string, prevRaw []byte, hadPrev bool) (pathRestored, durablyRestored bool, err error) {
	if hadPrev {
		if werr := writeAndRenameWALTemp(t.statePath+".restore.tmp", t.statePath, prevRaw); werr != nil {
			// 恢复主 WAL 失败：保留 committed=false 的 .tx 以便重启时 recoverUncommittedTx 自动回滚或锁存损坏。
			return false, false, werr
		}
	} else {
		if rerr := os.Remove(t.statePath); rerr != nil && !os.IsNotExist(rerr) {
			return false, false, rerr
		}
	}
	// 先同步恢复后的主 WAL 目录项，确认旧 WAL 已落盘后再删除 .tx，防止恢复同步失败时提前删掉 .tx。
	if serr := t.syncDir(dir); serr != nil {
		return true, false, serr
	}
	if rerr := os.Remove(txPath); rerr != nil && !os.IsNotExist(rerr) {
		return true, false, rerr
	}
	if serr := t.syncDir(dir); serr != nil {
		return true, false, serr
	}
	return true, true, nil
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

// completedStop 查询该 Stop 尝试是否已执行完成或已被持久拒收并返回缓存结果，用于重放时跳过不必要的容器 Inspect 与重复执行（D-126）。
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

// checkStopTombstone 在预检 Status 之前先核对已删除实例墓碑：避免被已删除墓碑覆盖的 Stop 误走 STOP_NOT_DISPATCHED 把墓碑复活为活跃记录（D-126）。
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

// alreadyCompletedSameStop 报告同一 Stop 操作的更早尝试（例如 op_R.1）是否已在本节点成功停机且其间未经任何更新操作或 Ensure/Delete，
// 严格核验 fence_seq、MaxAttemptByOp、PendingStopOpID 与 PendingResult/LastResult 围栏，
// 供控制面因回执丢失/超时重试 op_R.2 时经实机状态复核直接幂等确认，避免被自身淘汰的 LastEnsureOpBase 误拒为 STALE_STOP（D-126）。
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

// recordCompletedSameStop 以两阶段事务 WAL 持久化同一 Stop 操作重试（op.2）的幂等 Ok=true 确认；
// 持久化失败时完整回滚内存（pathRestored=true）或锁存损坏，绝不向外部泄漏未落盘的 Ok=true 或篡改 op.1 的 PendingResult（D-126）。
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
		// 待确认 Stop 仍未完成时，禁止无关/旧尝试占坑；仅允许同一 Stop 操作更高尝试序号（控制面已推进 attempts）写入以便断线重放（D-126）。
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
		// 同一尝试编号的重复拒收绝不得覆盖已成功的 Ok=true 回执（D-126）。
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
		// 控制面 PostgreSQL 的 operations.attempts 严格单调递增，一旦进入更高尝试序号 curAtt > exAtt，
		// 旧尝试 exAtt 已无法写入 RecordOperationNodeResult；允许新尝试结果替换 PendingResult / LastResult，
		// 同时保留 rec.LastStoppedOpID 及其在 CompletedStops 中的钉牢记录（D-126）。
		return curAtt > exAtt
	}
	highFence := max(rec.MaxFenceSeq, existing.FenceSeq)
	// 明确属于过旧代次/已淘汰运行的 STALE_STOP 绝不能覆盖未送达的不同操作结果；
	// 当原结果已送达（PendingResult 为空）时，仅允许严格更新的新操作（高于 MaxFenceSeq 与 existing.FenceSeq；
	// 且若 existing 缺少 FenceSeq 须同时不早于 existing 的 ULID）登记重放（D-126）。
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
	// 无围栏（fenceSeq == 0）的派发前拒收绝不能覆盖带围栏的未送达结果；对已送达带围栏结果仅在 ULID 严格更新时才允许替换（D-126）。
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

// recordPreDispatchStopRejection 在 Stop 派发前被明确拒收（如预检 Status 失败、缺少容器绑定、过旧围栏或 begin 前置落盘失败）时，
// 经两阶段事务 WAL 将拒收结果持久化至 CompletedStops[opID]（并在无待确认停机且不覆写更新/未送达不同操作结果时登记 PendingResult 供断线重连补发），
// 绝不改写 PendingStopOpID / LastStoppedOpID / MaxFenceSeq；落盘失败时按 pathRestored 决定回滚内存或锁存损坏，由调用方降级回报 STATE_PERSIST_ERROR（D-126）。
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
		// 已被已删除墓碑拦截的 STALE_STOP 无需把已淘汰实例重新拉回活跃表（墓碑本身已持久化，重启后仍会拒收）。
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
		// 无论是新建记录还是此前被 Delete 标记过的记录（例如 N-1 Rebuild 后尚未在 vN 跑过 Ensure）：
		// STOP_NOT_DISPATCHED 须保留 CompletedStops 去重与 LastResult 重放（直到后续 Delete 标记 Deleted=true），绝不得被 4096 淘汰无墓碑擦除（D-126）。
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

// checkStop 在执行 Stop 前校验该 opID 是否已执行完成、已被更高 fence_seq 或同一操作的更新尝试覆盖，或已被跨 operation 的更新 Ensure 覆盖。
// runMismatchOnly 为真表示单调围栏均通过，仅因 WAL 中的 LastEnsureOpBase 与 expectedRunOpID 不一致而拒收；
// 调用方若持有容器实体令牌可先经 Status + reconcileRuntimeToken 核实容器是否已被旧版 Agent 替换（兼容跨副本时钟偏差，D-126）。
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
	// 仅当 LastEnsureOpBase 仍是当前活动运行代次（未被 Stop 淘汰）时才校验 expectedRunOpID == LastEnsureOpBase；
	// 若此前运行已由 Stop 淘汰（RetiredEnsureOps[LastEnsureOpBase]==true），后续 N-1 新建运行（含跨副本时钟偏差）的 Stop 不得再被已淘汰运行误拒（D-126）。
	if rec.LastEnsureOpBase != "" && !rec.RetiredEnsureOps[rec.LastEnsureOpBase] {
		if expectedRunOpID != "" && rec.LastEnsureOpBase != expectedRunOpID {
			// 允许以下两类合法情形：
			//  1) 节点回滚 N-1 后旧版 Agent 执行了更新的 Ensure B（未写 WAL），升级回新版后用户对 B 发起合法 Stop：
			//     expectedRunOpID（B）的毫秒时间戳严格晚于陈旧的 LastEnsureOpBase（A），同时未早于 LastOpBase；
			//  2) 同一操作的撤回/回滚停止（Ensure 未送达节点、容器此前已停且当前 op 未被更新 Ensure 淘汰）。
			// 其余跨操作不匹配标为 runMismatchOnly=true，交由调用方在有容器实体令牌时核验是否已被 N-1 替换，否则按 STALE_STOP 拒绝（D-126）。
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

// isStrictlyNewerFence 判断给定非零 fenceSeq 是否严格高于 WAL 中记录的该实例 MaxFenceSeq（D-126）。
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

// clearFailedEnsureRun 在 Ensure 失败且实机确认容器未处于运行态时清除本次未生效的 LastEnsureOpBase，
// 不将 opID 写入 RetiredEnsureOps（允许控制面继续重试 op.2）且保留 MaxFenceSeq / MaxAttemptByOp（D-126）。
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

// hasRuntimeToken 报告本实例是否在 WAL 中记录了与当前 LastEnsureOpBase 绑定的容器 ID 实体令牌（D-126）。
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

// runtimeTokenFor 返回 WAL 中绑定于当前 LastEnsureOpBase（且在 expectedRunOpID 非空时匹配之）的不可变容器 ID，
// 供 Node Agent 在执行 Stop 时传给支持按容器 ID 停机的 Provider，消除按容器名停机的 TOCTOU 竞态（D-126）。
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
		if rec == nil || rec.PendingStopOpID == "" {
			continue
		}
		// 跳过当前进程内正在执行 Provider.Stop 的在途尝试，绝不抢在 Provider 返回前对账确认（D-126）。
		if t.inFlightStops[id] == rec.PendingStopOpID {
			continue
		}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// confirmedStoppedInstanceIDs 返回 WAL 中已完成停机（LastStoppedOpID 非空、无未决 PendingStopOpID 且非已删除）的实例 ID（排序稳定），
// 供全量对账对已从 List 消失（StateMissing）的容器持续补发 [stopped_attempt=...] 标签，防止首次回执丢失后永久卡死受保护重启（D-126）。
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
// （说明容器已被旧版 Agent 或外部重建而非 Docker unless-stopped 自重启），才淘汰陈旧的 LastEnsureOpBase、清空旧令牌并返回 true（D-126）。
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
	if rec.LastEnsureOpBase != "" {
		retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
		rec.LastEnsureOpBase = ""
	}
	rec.LastContainerToken = ""
	rec.LastContainerTokenOp = ""
	// 原容器实体已被替换，此前针对原容器登记的待确认 Stop 不可能再经新容器实体确认，同步清除避免永久抑制后续预检拒收重放或误升级（D-126）。
	rec.PendingStopOpID = ""
	rec.PriorPendingStopOpIDs = nil
	rec.PendingStopTokens = nil
	rec.PendingStopFences = nil
	_ = t.persistLocked()
	return true
}

// checkEnsure 在执行 Ensure 前校验该 opID 是否已被更高 fence_seq、同操作的更高序号、已淘汰运行、该实例的已删除墓碑，
// 或早于节点已接受的更新操作（Ensure/Stop/Delete），防止迟到的旧 Ensure 覆写 LastEnsureOpBase、重启已停容器或重建已删除实例（D-126）。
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

// checkDelete 在执行 Delete 前校验该 opID 是否已被更高 fence_seq、同操作的更高序号（例如 Rebuild 的 Ensure.1 -> Delete.2 -> Ensure.3 之后迟到的 Delete.2）
// 或跨操作更新指令覆盖，防止迟到的旧 Delete 删除已替换的新容器及其数据卷（D-126）。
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

// begin 在真正调用 Provider 变更容器之前写入并持久化操作意图（WAL）；
// 若状态文件已损坏、达容量上限且无已删除可淘汰记录、或持久化失败则完整回滚内存（包括被淘汰的实例记录与墓碑）并返回错误，绝不留下无证据窗口（D-126）。
func (t *opTracker) begin(instanceID, kind, opID string, fenceSeq uint64) error {
	return t.beginInternal(instanceID, kind, opID, "", fenceSeq, "", false)
}

// beginForExecution 是 HandleControl 执行 Provider 操作前使用的入口：
// 除持久化意图与目标容器 ID（targetToken）外，对 Stop 在持久化成功后原子登记 inFlightStops，防止并发 Reconcile 抢先确认在途 Stop（D-126）。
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
		// 合法 Stop 执行时（例如 N-1 Rebuild/Undelete 后）清除陈旧 Deleted 标志，防止后续 4096 淘汰抹除 LastStoppedOpID/CompletedStops/LastResult（D-126）。
		rec.Deleted = false
		// 若 Stop 瞄准新的运行代次（包括首次升级 WAL 为空、reconcileRuntimeToken 清空后或 N-1 复用同容器 ID 执行 Ensure B）：
		// 同步淘汰陈旧的 LastEnsureOpBase 并推进至 expectedRunOpID（B），确保停机完成后 B 被记入 RetiredEnsureOps，
		// 既防后续同操作重试被误拒，又防迟到的混合版本 N-1 Ensure B 重启已停容器（D-126）。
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
		// 仅登记待确认停止意图与目标容器实体 ID（同时保留此前真正未决的更早尝试），绝不在 Provider.Stop 确认停机前淘汰 LastEnsureOpBase：
		// 若首次 Stop 超时且容器仍在运行，控制器后续可按原运行代次重试 Stop（D-126）。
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
		rec.LastStoppedToken = ""
		rec.PendingStopOpID = ""
		rec.PriorPendingStopOpIDs = nil
		rec.PendingStopTokens = nil
		rec.PendingStopFences = nil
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
	if markInFlight {
		if t.inFlightStops == nil {
			t.inFlightStops = map[string]string{}
		}
		t.inFlightStops[instanceID] = opID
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
			// 仅跨操作删除成功时淘汰先前运行代次；同一 Rebuild 操作的 Ensure(.1)->Delete(.2)->Ensure(.3)
			// 共享同一 opBase，清空 LastEnsureOpBase（不写入 RetiredEnsureOps）以允许 .3 继续执行，同时避免残留未淘汰代次阻塞后续 N-1 Stop（D-126）。
			if rec.LastEnsureOpBase != "" {
				if opBaseOf(opID) != rec.LastEnsureOpBase {
					retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
				}
				rec.LastEnsureOpBase = ""
			}
		}
	} else if isDefRejection {
		// 明确的停机前/实体校验拒收（STALE_STOP / STOP_NOT_DISPATCHED / ATTEMPT_SUPERSEDED）在同一 WAL 写入中
		// 持久化拒收结果并撤回其匹配的 PendingStopOpID（同时保留此前真正未决的更早尝试），防止后续对账把被拒收的尝试反转成 Ok（D-126）。
		recordRejectedStopLocked(rec, opID, sr)
	}
	if err := t.persistLocked(); err != nil {
		if isDefRejection {
			// 回滚未落盘的内存状态并锁存损坏，防止 snapshotReplay / completedStop 对外泄漏未落盘的 STALE_STOP（D-126）。
			if mut.created {
				delete(t.instances, instanceID)
			} else {
				t.instances[instanceID] = prevRec
			}
			if mut.hadInstTomb {
				t.deletedTombstones[instanceID] = mut.prevInstTomb
			}
			t.order = prevOrder
			t.tombstoneOrder = prevTombOrder
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: persist definitive stop rejection %s failed: %v", errUncertainPersist, opID, err)
		}
		return err
	}
	return nil
}

// isConfirmedStoppedStatus 仅对明确的停机终态返回 true（Docker exited/dead、systemd inactive/failed，或无 detail 的测试替身 StateStopped）；
// 严格排除 deactivating、activating、reloading、created、paused、restarting、running、removing、unknown 等非停机终态（D-126）。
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

// reconcileStopped 将真实容器状态与持久化的停止意图对账（D-126）：
// 仅在容器已明确消失（missing）或进入停机终态（isConfirmedStoppedStatus，且当停止意图绑定了不可变容器 ID 时实机 liveToken 精确匹配）时才推进确认：
//   - 绝不抢先确认当前进程内仍在执行 Provider.Stop 的在途尝试（inFlightStops）；
//   - 绝不将已被明确拒收（CompletedStops / LastResult / PendingResult 中的 STALE_STOP 等）的尝试反转成 Ok=true；
//   - 优先处理当前有效的 PendingStopOpID，确认停机后写入 LastStoppedOpID、CompletedStops 及待重放 Ok 回执。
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
		// 纵深防御：若 WAL 中（含历史版本升级）该尝试已记为明确拒收，直接撤回并绝不升级为 Ok=true。
		if isRecordedDefinitiveRejectionLocked(rec, opID) {
			retirePendingStopLocked(rec, opID)
			_ = t.persistLocked()
			continue
		}
		// 若该未决 Stop 绑定了不可变容器实体 ID（PendingStopTokens 或当前 Ensure 令牌），非 missing 状态必须精确匹配实机 liveToken，
		// 防止同名替换容器（ctr-new exited）错误确认原容器（ctr-old）的 Stop（D-126）。
		expectedToken := rec.PendingStopTokens[opID]
		if expectedToken == "" && rec.LastContainerToken != "" && rec.LastContainerTokenOp != "" && rec.LastContainerTokenOp == rec.LastEnsureOpBase {
			expectedToken = rec.LastContainerToken
		}
		if state != docker.StateMissing && expectedToken != "" && liveToken != expectedToken {
			return "", nil
		}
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
		_ = t.persistLocked()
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

// markDelivered 在 OperationResult 经隧道成功发送后仅当 PendingResult 精确匹配 (OperationID, Ok, ErrorCode) 时才清除之，
// 防止并发 OnConnected 发送旧 TIMEOUT 误删刚刚经 Reconcile 升级的 Ok=true，或 STATE_PERSIST_ERROR 误删未送达的 Ok=true（D-126）。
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
	rec.PendingResult = nil
	_ = t.persistLocked()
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
		// 仍处于 PendingStopOpID 待实机核对的含糊错误（如 TIMEOUT / PROVIDER_ERROR）绝不先于 Reconcile 对账重放，
		// 防止 OnConnected / Reconcile 预算截断 / List 瞬态失败提前将 PG 一次性 node_result 槽位写死为 error（D-126）。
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
