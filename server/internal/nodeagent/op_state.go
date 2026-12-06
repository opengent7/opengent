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
	mu        sync.Mutex
	statePath string
	instances map[string]*instanceOpRecord
	order     []string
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
		return fmt.Errorf("read node op state %s: %w", p, err)
	}
	var st persistedOpState
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("decode node op state %s: %w", p, err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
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

func (t *opTracker) ensureRecordLocked(instanceID string) (*instanceOpRecord, bool) {
	if t.instances == nil {
		t.instances = map[string]*instanceOpRecord{}
	}
	rec, ok := t.instances[instanceID]
	if ok {
		return rec, false
	}
	for len(t.order) >= maxTrackedInstances {
		evict := t.order[0]
		t.order = t.order[1:]
		delete(t.instances, evict)
	}
	rec = &instanceOpRecord{}
	t.instances[instanceID] = rec
	t.order = append(t.order, instanceID)
	return rec, true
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
		if expectedRunOpID != "" && rec.LastEnsureOpBase != expectedRunOpID {
			return nil, true, fmt.Sprintf("stop %s expected run %s, but instance is on run %s", opID, expectedRunOpID, rec.LastEnsureOpBase)
		}
		stopBase := opBaseOf(opID)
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

// begin 在真正调用 Provider 变更容器之前写入并持久化操作意图（WAL）；
// 若状态文件持久化失败则回滚内存并返回错误，绝不留下无证据的停机或启动窗口（D-126）。
func (t *opTracker) begin(instanceID, kind, opID string) error {
	if instanceID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	prevRec := t.instances[instanceID].clone()
	prevOrder := append([]string(nil), t.order...)
	rec, created := t.ensureRecordLocked(instanceID)
	recordMaxAttemptLocked(rec, opID)
	switch kind {
	case "stop":
		if opID != "" {
			rec.PendingStopOpID = opID
		}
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
	if err := t.persistLocked(); err != nil {
		if created {
			delete(t.instances, instanceID)
		} else {
			t.instances[instanceID] = prevRec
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
	rec, _ := t.ensureRecordLocked(instanceID)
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
// 若此前 Stop 返回含糊错误（如 TIMEOUT）或在汇报前节点崩溃重启，但当前容器已实际进入 stopped，
// 则将 PendingStopOpID 升级为已确认停止（写入 LastStoppedOpID、CompletedStops 及待重放 Ok 回执）。
func (t *opTracker) reconcileStopped(instanceID, state string) (tagOpID string, promoted *tunnelv1.OperationResult) {
	if instanceID == "" || state != "stopped" {
		return "", nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	if rec == nil {
		return "", nil
	}
	if rec.LastStoppedOpID != "" {
		return rec.LastStoppedOpID, nil
	}
	if rec.PendingStopOpID == "" {
		return "", nil
	}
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
