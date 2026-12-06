package nodeagent

import (
	"encoding/json"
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
	CompletedStops   map[string]storedResult `json:"completed_stops,omitempty"`
	StopOrder        []string                `json:"stop_order,omitempty"`
	MaxAttemptByOp   map[string]int64        `json:"max_attempt_by_op,omitempty"`
	OpOrder          []string                `json:"op_order,omitempty"`
	RetiredEnsureOps map[string]bool         `json:"retired_ensure_ops,omitempty"`
	RetiredOrder     []string                `json:"retired_order,omitempty"`
	LastEnsureOpBase string                  `json:"last_ensure_op_base,omitempty"`
	PendingStopOpID  string                  `json:"pending_stop_op_id,omitempty"`
	LastStoppedOpID  string                  `json:"last_stopped_op_id,omitempty"`
	PendingResult    *storedResult           `json:"pending_result,omitempty"`
	LastResult       *storedResult           `json:"last_result,omitempty"`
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
	Instances map[string]*instanceOpRecord `json:"instances,omitempty"`
	Order     []string                     `json:"order,omitempty"`
}

// opTracker 按实例维护节点侧操作围栏、变更前操作意图日志与未送达操作结果的持久/内存缓存（D-126）：
//  1. 拒绝同编号重复 Stop、同一操作的旧尝试乱序 Stop（Ensure(.2) 后才抵达 Stop(.1)）以及跨 operation 的过期 Stop
//     （按 expected_run_op_id 与 ULID 时间戳双层校验）；
//  2. 在执行 Provider.Stop 之前持久化 PendingStopOpID 意图（写入失败则 fail-closed 拒绝执行 Stop，不留无证据停机窗口）；
//  3. Provider 返回含糊错误（如 TIMEOUT）但实际容器已停机时，操作收尾与重启后的 Reconcile 均可按 PendingStopOpID 与真实状态对账，
//     升级为成功回执并在对账状态中写入 [stopped_attempt=<op>.<n>] 标签。
type opTracker struct {
	mu         sync.Mutex
	statePath  string
	corrupted  bool
	corruptErr error
	instances  map[string]*instanceOpRecord
	order      []string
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

func parseOpULIDTime(opBase string) (uint64, bool) {
	if !ids.Valid(ids.Operation, opBase) {
		return 0, false
	}
	u, err := ulid.ParseStrict(strings.ToUpper(strings.TrimPrefix(opBase, string(ids.Operation)+"_")))
	if err != nil {
		return 0, false
	}
	return u.Time(), true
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
	var st persistedOpState
	if err := json.Unmarshal(raw, &st); err != nil {
		// 状态文件损坏：保留原文件不被覆盖，并锁存损坏状态使节点在恢复前拒绝相关变更（D-126）。
		t.mu.Lock()
		t.corrupted = true
		t.corruptErr = fmt.Errorf("decode node op state %s: %w", p, err)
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
	return nil
}

func (t *opTracker) persistLocked() error {
	if t.statePath == "" {
		return nil
	}
	raw, err := json.Marshal(persistedOpState{Instances: t.instances, Order: t.order})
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

func (t *opTracker) ensureRecordLocked(instanceID string) (rec *instanceOpRecord, created bool, evictedID string, evictedRec *instanceOpRecord) {
	if t.instances == nil {
		t.instances = map[string]*instanceOpRecord{}
	}
	if cur, ok := t.instances[instanceID]; ok {
		return cur, false, "", nil
	}
	if len(t.order) >= maxTrackedInstances {
		evictedID = t.order[0]
		t.order = t.order[1:]
		evictedRec = t.instances[evictedID]
		delete(t.instances, evictedID)
	}
	rec = &instanceOpRecord{}
	t.instances[instanceID] = rec
	t.order = append(t.order, instanceID)
	return rec, true, evictedID, evictedRec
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
	if rec == nil {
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
	if rec.LastEnsureOpBase != "" {
		stopBase := opBaseOf(opID)
		if expectedRunOpID != "" && rec.LastEnsureOpBase != expectedRunOpID {
			// 允许同一操作的撤回/回滚停止（Ensure 未送达节点、容器此前已停且当前 op 未被更新 Ensure 淘汰）：
			// 推进 MaxAttemptByOp 后还可拦截迟到的同操作旧 Ensure；其余跨操作不匹配一律按 STALE_STOP 拒绝。
			sameOpRollback := stopBase != "" && expectedRunOpID == stopBase &&
				!rec.RetiredEnsureOps[stopBase] &&
				(rec.LastStoppedOpID != "" || rec.PendingStopOpID != "")
			if sameOpRollback {
				if stopTS, ok1 := parseOpULIDTime(stopBase); ok1 {
					if ensureTS, ok2 := parseOpULIDTime(rec.LastEnsureOpBase); ok2 && stopTS < ensureTS {
						sameOpRollback = false
					}
				}
			}
			if !sameOpRollback {
				return nil, true, fmt.Sprintf("stop %s expected run %s, but instance is on run %s", opID, expectedRunOpID, rec.LastEnsureOpBase)
			}
		}
		if expectedRunOpID == "" && stopBase != "" && stopBase != rec.LastEnsureOpBase {
			if stopTS, ok1 := parseOpULIDTime(stopBase); ok1 {
				if ensureTS, ok2 := parseOpULIDTime(rec.LastEnsureOpBase); ok2 && stopTS < ensureTS {
					return nil, true, fmt.Sprintf("stop %s predates newer ensure run %s", opID, rec.LastEnsureOpBase)
				}
			}
		}
	}
	return nil, false, ""
}

// checkEnsure 在执行 Ensure 前校验该 opID 是否已被同操作的更高序号或跨操作的更新 Stop/Ensure 淘汰，
// 防止迟到的旧 Ensure 覆写 LastEnsureOpBase 进而放行过期 Stop 或重启已停止容器（D-126）。
func (t *opTracker) checkEnsure(instanceID, opID string) (stale bool, reason string) {
	if instanceID == "" || opID == "" {
		return false, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	if rec == nil {
		return false, ""
	}
	base, attempt, parsed := parseOpAttempt(opID)
	if parsed && rec.MaxAttemptByOp != nil {
		if maxAttempt, exists := rec.MaxAttemptByOp[base]; exists && attempt < maxAttempt {
			return true, fmt.Sprintf("ensure attempt %s superseded by attempt %s.%d", opID, base, maxAttempt)
		}
	}
	ensureBase := opBaseOf(opID)
	if ensureBase != "" && rec.RetiredEnsureOps[ensureBase] {
		return true, fmt.Sprintf("ensure %s superseded by newer run state %s", opID, rec.LastEnsureOpBase)
	}
	if rec.LastEnsureOpBase != "" && ensureBase != "" && ensureBase != rec.LastEnsureOpBase {
		if ensureTS, ok1 := parseOpULIDTime(ensureBase); ok1 {
			if lastTS, ok2 := parseOpULIDTime(rec.LastEnsureOpBase); ok2 && ensureTS < lastTS {
				return true, fmt.Sprintf("ensure %s predates newer ensure run %s", opID, rec.LastEnsureOpBase)
			}
		}
	}
	return false, ""
}

// begin 在真正调用 Provider 变更容器之前写入并持久化操作意图（WAL）；
// 若状态文件已损坏或持久化失败则完整回滚内存（包括被淘汰的实例记录）并返回错误，绝不留下无证据窗口（D-126）。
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
	rec, created, evictedID, evictedRec := t.ensureRecordLocked(instanceID)
	recordMaxAttemptLocked(rec, opID)
	switch kind {
	case "stop":
		if opID != "" {
			rec.PendingStopOpID = opID
			if rec.LastEnsureOpBase != "" && opBaseOf(opID) != rec.LastEnsureOpBase {
				retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
			}
		}
	case "ensure":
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
		if rec.LastEnsureOpBase != "" {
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
	rec, _, _, _ := t.ensureRecordLocked(instanceID)
	recordMaxAttemptLocked(rec, opID)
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
			rec.LastStoppedOpID = ""
			rec.PendingStopOpID = ""
			if base := opBaseOf(opID); base != "" {
				rec.LastEnsureOpBase = base
			}
		case "delete":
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
