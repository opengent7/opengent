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
	CompletedStops  map[string]storedResult `json:"completed_stops,omitempty"`
	StopOrder       []string                `json:"stop_order,omitempty"`
	MaxAttemptByOp  map[string]int64        `json:"max_attempt_by_op,omitempty"`
	OpOrder         []string                `json:"op_order,omitempty"`
	LastStoppedOpID string                  `json:"last_stopped_op_id,omitempty"`
	PendingResult   *storedResult           `json:"pending_result,omitempty"`
	LastResult      *storedResult           `json:"last_result,omitempty"`
}

type persistedOpState struct {
	Instances map[string]*instanceOpRecord `json:"instances,omitempty"`
	Order     []string                     `json:"order,omitempty"`
}

// opTracker 按实例维护节点侧操作围栏与未送达操作结果的持久/内存缓存（D-126）：
//  1. 拒绝同编号重复 Stop 与乱序迟到的旧尝试 Stop（例如 Ensure(.2) 之后才抵达 Stop(.1)），防止误停已恢复容器；
//  2. 保存未送达与最近完成的 OperationResult 供重连重放，并记录最近一次成功 Stop 的尝试 ID 写入对账状态标签，
//     避免断线丢失 OperationResult 使控制面永久停在 await_stop。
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

func (t *opTracker) persistLocked() {
	if t.statePath == "" {
		return
	}
	raw, err := json.Marshal(persistedOpState{Instances: t.instances, Order: t.order})
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(t.statePath), 0o700); err != nil {
		return
	}
	tmp := t.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, t.statePath)
}

func (t *opTracker) ensureRecordLocked(instanceID string) *instanceOpRecord {
	if t.instances == nil {
		t.instances = map[string]*instanceOpRecord{}
	}
	rec, ok := t.instances[instanceID]
	if ok {
		return rec
	}
	for len(t.order) >= maxTrackedInstances {
		evict := t.order[0]
		t.order = t.order[1:]
		delete(t.instances, evict)
	}
	rec = &instanceOpRecord{}
	t.instances[instanceID] = rec
	t.order = append(t.order, instanceID)
	return rec
}

// checkStop 在执行 Stop 前校验该 opID 是否已执行完成或已被同一操作的更新尝试（如 Ensure）覆盖。
func (t *opTracker) checkStop(instanceID, opID string) (prev *tunnelv1.OperationResult, stale bool, reason string) {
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
	if base, attempt, ok := parseOpAttempt(opID); ok && rec.MaxAttemptByOp != nil {
		if maxAttempt, exists := rec.MaxAttemptByOp[base]; exists && attempt < maxAttempt {
			return nil, true, fmt.Sprintf("stop attempt %s superseded by attempt %s.%d", opID, base, maxAttempt)
		}
	}
	return nil, false, ""
}

// record 在操作执行完成后更新本实例的围栏状态与待回报结果。
func (t *opTracker) record(instanceID, kind, opID string, res *tunnelv1.OperationResult) {
	if instanceID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.ensureRecordLocked(instanceID)
	if base, attempt, ok := parseOpAttempt(opID); ok {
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
			if opID != "" {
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
			}
		case "ensure", "delete":
			rec.LastStoppedOpID = ""
		}
	}
	t.persistLocked()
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
	t.persistLocked()
}

func (t *opTracker) lastStoppedOp(instanceID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	if rec == nil {
		return ""
	}
	return rec.LastStoppedOpID
}

func (t *opTracker) clearStopped(instanceID string) {
	if instanceID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rec := t.instances[instanceID]
	if rec == nil || rec.LastStoppedOpID == "" {
		return
	}
	rec.LastStoppedOpID = ""
	t.persistLocked()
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
	ids := make([]string, 0, len(t.instances))
	for id := range t.instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []replayItem
	for _, id := range ids {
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
