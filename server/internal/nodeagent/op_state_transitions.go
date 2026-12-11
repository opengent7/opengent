package nodeagent

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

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
