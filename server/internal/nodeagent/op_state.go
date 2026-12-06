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
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var errOpTrackerCapacityExceeded = errors.New("node op state tracker reached maxTrackedInstances with no deleted instance eligible for eviction")

const (
	maxTrackedInstances = 4096
	maxStopsPerInstance = 64
	maxOpsPerInstance   = 64
	opStateFileName     = "node-op-state.json"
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
	CompletedStops     map[string]storedResult `json:"completed_stops,omitempty"`
	StopOrder          []string                `json:"stop_order,omitempty"`
	MaxAttemptByOp     map[string]int64        `json:"max_attempt_by_op,omitempty"`
	OpOrder            []string                `json:"op_order,omitempty"`
	RetiredEnsureOps   map[string]bool         `json:"retired_ensure_ops,omitempty"`
	RetiredOrder       []string                `json:"retired_order,omitempty"`
	LastEnsureOpBase   string                  `json:"last_ensure_op_base,omitempty"`
	LastContainerToken string                  `json:"last_container_token,omitempty"`
	LastOpBase         string                  `json:"last_op_base,omitempty"`
	PendingStopOpID    string                  `json:"pending_stop_op_id,omitempty"`
	LastStoppedOpID    string                  `json:"last_stopped_op_id,omitempty"`
	Deleted            bool                    `json:"deleted,omitempty"`
	PendingResult      *storedResult           `json:"pending_result,omitempty"`
	LastResult         *storedResult           `json:"last_result,omitempty"`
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

type persistedOpState struct {
	Instances        map[string]*instanceOpRecord `json:"instances,omitempty"`
	Order            []string                     `json:"order,omitempty"`
	EvictedMaxOpBase string                       `json:"evicted_max_op_base,omitempty"`
}

// opTracker 按实例维护节点侧操作围栏、变更前操作意图日志与未送达操作结果的持久/内存缓存（D-126）：
//  1. 拒绝同编号重复 Stop、同一操作的旧尝试乱序 Stop（Ensure(.2) 后才抵达 Stop(.1)）以及跨 operation 的过期 Stop / Ensure
//     （按 expected_run_op_id、容器实体令牌、单调 ULID 全值与已淘汰实例水位线多层校验）；
//  2. 在执行 Provider.Stop 之前持久化 PendingStopOpID 意图（写入失败则 fail-closed 拒绝执行 Stop，不留无证据停机窗口）；
//  3. Provider 返回含糊错误（如 TIMEOUT）但实际容器已停机时，操作收尾与重启后的 Reconcile 均可按 PendingStopOpID 与真实状态对账，
//     升级为成功回执并在对账状态中写入 [stopped_attempt=<op>.<n>] 标签。
type opTracker struct {
	mu               sync.Mutex
	statePath        string
	corrupted        bool
	corruptErr       error
	instances        map[string]*instanceOpRecord
	order            []string
	evictedMaxOpBase string
}

func newOpTracker() *opTracker {
	return &opTracker{instances: map[string]*instanceOpRecord{}}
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
	t.instances = st.Instances
	t.order = st.Order
	t.evictedMaxOpBase = st.EvictedMaxOpBase
	return nil
}

func validatePersistedOpState(st *persistedOpState) error {
	if st == nil {
		return errors.New("nil persisted op state")
	}
	if st.EvictedMaxOpBase != "" {
		if _, ok := parseOpULID(st.EvictedMaxOpBase); !ok {
			return fmt.Errorf("evicted_max_op_base %q is not a valid operation ULID", st.EvictedMaxOpBase)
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
	raw, err := json.Marshal(persistedOpState{
		Instances:        t.instances,
		Order:            t.order,
		EvictedMaxOpBase: t.evictedMaxOpBase,
	})
	if err != nil {
		return fmt.Errorf("encode node op state: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(t.statePath), 0o700); err != nil {
		return fmt.Errorf("mkdir node op state dir: %w", err)
	}
	tmp := t.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write node op state temp file: %w", err)
	}
	if err := os.Rename(tmp, t.statePath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename node op state: %w", err)
	}
	return nil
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
		if !hasBest || u.Compare(bestU) > 0 {
			best = base
			bestU = u
			hasBest = true
		}
	}
	return best
}

func recordEvictionWatermark(rec *instanceOpRecord) (string, bool) {
	if rec == nil {
		return "", true
	}
	wm := maxULIDOpBase("", rec.LastOpBase, rec.LastEnsureOpBase, rec.LastStoppedOpID, rec.PendingStopOpID)
	for op := range rec.MaxAttemptByOp {
		wm = maxULIDOpBase(wm, op)
	}
	for op := range rec.RetiredEnsureOps {
		wm = maxULIDOpBase(wm, op)
	}
	hasAnyOp := rec.LastOpBase != "" || rec.LastEnsureOpBase != "" || rec.LastStoppedOpID != "" || len(rec.MaxAttemptByOp) > 0
	if hasAnyOp && wm == "" {
		// 非 ULID 历史操作记录无法并入 ULID 水位线：不淘汰，避免丢失围栏。
		return "", false
	}
	return wm, true
}

func (t *opTracker) ensureRecordLocked(instanceID string) (rec *instanceOpRecord, created bool, evictedID string, evictedRec *instanceOpRecord, err error) {
	if t.instances == nil {
		t.instances = map[string]*instanceOpRecord{}
	}
	if cur, ok := t.instances[instanceID]; ok && cur != nil {
		return cur, false, "", nil, nil
	}
	if len(t.order) >= maxTrackedInstances {
		// 仅允许淘汰已删除、无待重放/未决停机记录且可并入 ULID 淘汰水位线的实例，绝不淘汰存活实例或制造旧 Ensure 重建缺口（D-126）。
		evictIdx := -1
		evictWM := ""
		for i, id := range t.order {
			r := t.instances[id]
			if r == nil {
				evictIdx = i
				evictedID = id
				evictedRec = nil
				break
			}
			if r.Deleted && r.PendingStopOpID == "" && r.PendingResult == nil {
				wm, ok := recordEvictionWatermark(r)
				if !ok {
					continue
				}
				evictIdx = i
				evictedID = id
				evictedRec = r
				evictWM = wm
				break
			}
		}
		if evictIdx < 0 {
			return nil, false, "", nil, errOpTrackerCapacityExceeded
		}
		t.order = append(t.order[:evictIdx], t.order[evictIdx+1:]...)
		delete(t.instances, evictedID)
		if evictWM != "" {
			t.evictedMaxOpBase = maxULIDOpBase(t.evictedMaxOpBase, evictWM)
		}
	}
	rec = &instanceOpRecord{}
	t.instances[instanceID] = rec
	t.order = append(t.order, instanceID)
	return rec, true, evictedID, evictedRec, nil
}

func advanceLastOpBaseLocked(rec *instanceOpRecord, opID string) {
	base := opBaseOf(opID)
	if base == "" {
		return
	}
	if rec.LastOpBase == "" || rec.LastOpBase == base {
		rec.LastOpBase = base
		return
	}
	if newU, ok1 := parseOpULID(base); ok1 {
		if curU, ok2 := parseOpULID(rec.LastOpBase); ok2 {
			if newU.Compare(curU) >= 0 {
				rec.LastOpBase = base
			}
			return
		}
	}
	rec.LastOpBase = base
}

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
		if refU, ok2 := parseOpULID(refBase); ok2 && incomingU.Compare(refU) < 0 {
			return refBase, true
		}
	}
	return "", false
}

func (t *opTracker) predatesEvictedWatermarkLocked(opBase string) (string, bool) {
	if t.evictedMaxOpBase == "" || opBase == "" {
		return "", false
	}
	inU, ok1 := parseOpULID(opBase)
	wmU, ok2 := parseOpULID(t.evictedMaxOpBase)
	if ok1 && ok2 && inU.Compare(wmU) <= 0 {
		return t.evictedMaxOpBase, true
	}
	return "", false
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
	rec.LastStoppedOpID = opID
	rec.PendingStopOpID = ""
}

// checkStop 在执行 Stop 前校验该 opID 是否已执行完成、已被同一操作的更新尝试覆盖，或已被跨 operation 的更新 Ensure 覆盖。
func (t *opTracker) checkStop(instanceID, opID, expectedRunOpID string) (prev *tunnelv1.OperationResult, stale bool, reason string) {
	if instanceID == "" || opID == "" {
		return nil, false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	stopBase := opBaseOf(opID)
	if rec == nil {
		if wm, predates := t.predatesEvictedWatermarkLocked(stopBase); predates {
			return nil, true, fmt.Sprintf("stop %s predates or equals evicted deleted-instance watermark %s", opID, wm)
		}
		return nil, false, ""
	}
	if sr, ok := rec.CompletedStops[opID]; ok {
		return sr.toProto(), false, ""
	}
	base, attempt, parsed := parseOpAttempt(opID)
	if parsed && rec.MaxAttemptByOp != nil {
		if maxAttempt, exists := rec.MaxAttemptByOp[base]; exists && attempt < maxAttempt {
			return nil, true, fmt.Sprintf("stop attempt %s superseded by attempt %s.%d", opID, base, maxAttempt)
		}
	}
	if ref, stale := predatesReferenceOp(stopBase, rec.LastEnsureOpBase, rec.LastStoppedOpID, rec.PendingStopOpID, rec.LastOpBase); stale {
		return nil, true, fmt.Sprintf("stop %s predates newer operation %s", opID, ref)
	}
	if expectedRunOpID != "" && rec.RetiredEnsureOps[expectedRunOpID] {
		return nil, true, fmt.Sprintf("stop %s expected retired run %s", opID, expectedRunOpID)
	}
	if rec.LastEnsureOpBase != "" {
		if expectedRunOpID != "" && rec.LastEnsureOpBase != expectedRunOpID {
			// 允许以下两类合法情形：
			//  1) 节点回滚 N-1 后旧版 Agent 执行了更新的 Ensure B（未写 WAL），升级回新版后用户对 B 发起合法 Stop：
			//     expectedRunOpID（B）是有效 ULID 且严格晚于陈旧的 LastEnsureOpBase（A），同时未早于 LastOpBase；
			//  2) 同一操作的撤回/回滚停止（Ensure 未送达节点、容器此前已停且当前 op 未被更新 Ensure 淘汰）。
			// 其余跨操作不匹配（例如期望旧代次 A 但节点已运行新代次 B）一律按 STALE_STOP 拒绝（D-126）。
			newerExpectedRun := false
			if expU, ok1 := parseOpULID(expectedRunOpID); ok1 {
				if lastU, ok2 := parseOpULID(rec.LastEnsureOpBase); ok2 && expU.Compare(lastU) > 0 {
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

// hasRuntimeToken 报告本实例是否在 WAL 中记录了上次 Ensure 启动的容器实体令牌。
func (t *opTracker) hasRuntimeToken(instanceID string) bool {
	if instanceID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	return rec != nil && rec.LastContainerToken != ""
}

// recordRuntimeToken 在 Ensure 成功完成后保存容器实体令牌（containerID@startedAt），
// 供节点回滚再升级后核对容器是否已被旧版 Agent 重建/重启（D-126）。
func (t *opTracker) recordRuntimeToken(instanceID, opID, token string) {
	if instanceID == "" || token == "" {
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
	if base := opBaseOf(opID); base != "" && rec.LastEnsureOpBase != "" && rec.LastEnsureOpBase != base {
		return
	}
	if rec.LastContainerToken == token {
		return
	}
	rec.LastContainerToken = token
	_ = t.persistLocked()
}

// reconcileRuntimeToken 在执行 Stop 前核对真实容器实体令牌：若容器已被旧版 Agent 或外部重建/重启（令牌变化），
// 淘汰陈旧的 LastEnsureOpBase（阻止携带旧代次的过期 Stop），并清空 LastEnsureOpBase 使控制面发来的新代次合法 Stop 通过（D-126）。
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
	if rec == nil || rec.LastContainerToken == "" || rec.LastContainerToken == liveToken {
		return
	}
	if rec.LastEnsureOpBase != "" {
		retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
		rec.LastEnsureOpBase = ""
	}
	rec.LastContainerToken = liveToken
	_ = t.persistLocked()
}

// checkEnsure 在执行 Ensure 前校验该 opID 是否已被同操作的更高序号、已淘汰运行、已淘汰删除实例水位线，
// 或早于节点已接受的更新操作（Ensure/Stop/Delete），防止迟到的旧 Ensure 覆写 LastEnsureOpBase、重启已停容器或重建已删除实例（D-126）。
func (t *opTracker) checkEnsure(instanceID, opID string) (stale bool, reason string) {
	if instanceID == "" || opID == "" {
		return false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	ensureBase := opBaseOf(opID)
	if rec == nil {
		if wm, predates := t.predatesEvictedWatermarkLocked(ensureBase); predates {
			return true, fmt.Sprintf("ensure %s predates or equals evicted deleted-instance watermark %s", opID, wm)
		}
		return false, ""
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
	if ref, predates := predatesReferenceOp(ensureBase, rec.LastEnsureOpBase, rec.LastStoppedOpID, rec.PendingStopOpID, rec.LastOpBase); predates {
		return true, fmt.Sprintf("ensure %s predates newer operation %s", opID, ref)
	}
	return false, ""
}

// begin 在真正调用 Provider 变更容器之前写入并持久化操作意图（WAL）；
// 若状态文件已损坏、达容量上限且无已删除可淘汰记录、或持久化失败则完整回滚内存（包括被淘汰的实例记录与水位线）并返回错误，绝不留下无证据窗口（D-126）。
func (t *opTracker) begin(instanceID, kind, opID string) error {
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
	prevEvictedWM := t.evictedMaxOpBase
	rec, created, evictedID, evictedRec, err := t.ensureRecordLocked(instanceID)
	if err != nil {
		return err
	}
	recordMaxAttemptLocked(rec, opID)
	advanceLastOpBaseLocked(rec, opID)
	switch kind {
	case "stop":
		if opID != "" {
			rec.PendingStopOpID = opID
			if rec.LastEnsureOpBase != "" && opBaseOf(opID) != rec.LastEnsureOpBase {
				retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
			}
		}
	case "ensure":
		rec.Deleted = false
		rec.LastStoppedOpID = ""
		rec.PendingStopOpID = ""
		if base := opBaseOf(opID); base != "" {
			if rec.LastEnsureOpBase != "" && rec.LastEnsureOpBase != base {
				retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
			}
			rec.LastEnsureOpBase = base
		}
	case "delete":
		rec.LastStoppedOpID = ""
		rec.PendingStopOpID = ""
		// 仅跨操作删除时淘汰先前运行代次；同一 Rebuild 操作的 Ensure(.1)->Delete(.2)->Ensure(.3)
		// 共享同一 opBase，由 MaxAttemptByOp 拦住 .1 并放行替换容器 .3（D-126）。
		if rec.LastEnsureOpBase != "" && opBaseOf(opID) != rec.LastEnsureOpBase {
			retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
		}
	}
	if err := t.persistLocked(); err != nil {
		if created {
			delete(t.instances, instanceID)
		} else {
			t.instances[instanceID] = prevRec
		}
		if evictedID != "" && evictedRec != nil {
			t.instances[evictedID] = evictedRec
		}
		t.order = prevOrder
		t.evictedMaxOpBase = prevEvictedWM
		return err
	}
	return nil
}

// record 在操作执行完成后更新本实例的围栏状态与待回报结果并持久化。
func (t *opTracker) record(instanceID, kind, opID string, res *tunnelv1.OperationResult) error {
	if instanceID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return fmt.Errorf("node op state is corrupted: %w", t.corruptErr)
	}
	rec, _, _, _, err := t.ensureRecordLocked(instanceID)
	if err != nil {
		return err
	}
	recordMaxAttemptLocked(rec, opID)
	advanceLastOpBaseLocked(rec, opID)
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
		case "ensure":
			rec.Deleted = false
			rec.LastStoppedOpID = ""
			rec.PendingStopOpID = ""
			if base := opBaseOf(opID); base != "" {
				rec.LastEnsureOpBase = base
			}
		case "delete":
			rec.Deleted = true
			rec.LastStoppedOpID = ""
			rec.PendingStopOpID = ""
		}
	}
	return t.persistLocked()
}

// reconcileStopped 将真实容器状态与持久化的停止意图对账（D-126）：
// 优先处理当前有效的 PendingStopOpID（避免旧的 LastStoppedOpID 遮蔽更新的待确认 Stop），
// 若此前 Stop 返回含糊错误（如 TIMEOUT）或在汇报前节点崩溃重启，但当前容器已实际进入 stopped，
// 则将 PendingStopOpID 升级为已确认停止（写入 LastStoppedOpID、CompletedStops 及待重放 Ok 回执）。
func (t *opTracker) reconcileStopped(instanceID, state string) (tagOpID string, promoted *tunnelv1.OperationResult) {
	if instanceID == "" || state != "stopped" {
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
	if state != "stopped" || lastStoppedOpID == "" {
		return detail
	}
	return provider.FormatStopAttemptDetail(lastStoppedOpID, detail)
}
