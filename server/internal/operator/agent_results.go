package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const withdrawSuffix = k8s.WithdrawSuffix

const statusTimeout = 10 * time.Second

func (a *Agent) reportOperation(ctx context.Context, instanceID string, fenceSeq uint64, res *tunnelv1.OperationResult, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr bool) {
	a.reportOperationWithRun(ctx, instanceID, "", fenceSeq, res, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr)
}

func (a *Agent) reportOperationWithRun(ctx context.Context, instanceID, expectedRunOpID string, fenceSeq uint64, res *tunnelv1.OperationResult, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr bool) {
	a.reportOperationFull(ctx, instanceID, expectedRunOpID, fenceSeq, res, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr, false)
}

func (a *Agent) reportOperationFull(ctx context.Context, instanceID, expectedRunOpID string, fenceSeq uint64, res *tunnelv1.OperationResult, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr, suppressMissingStatus bool) {
	a.reconcileMu.RLock()
	defer a.reconcileMu.RUnlock()
	if ctx.Err() != nil {
		return
	}
	var (
		prefetchedStatus *tunnelv1.InstanceStatus
		hasPrefetched    bool
	)
	var alreadyPersistedDurable bool
	if res.GetOperationId() != "" {
		// 核对既有权威结果防低优先级错误写死 PG node_result；
		// 已落盘 durable 权威结果跳过重写，防瞬态 ConfigMap 503 误降级为 STATE_PERSIST_ERROR。
		a.mu.Lock()
		var (
			existing      *trackedOperatorResult
			isUndelivered bool
		)
		pr := a.pendingResults[instanceID]
		lr := a.lastResults[instanceID]
		if pr != nil && pr.res != nil && pr.res.GetOperationId() == res.GetOperationId() {
			existing = pr
			isUndelivered = true
		} else if lr != nil && lr.res != nil && lr.res.GetOperationId() == res.GetOperationId() {
			existing = lr
		}
		if existing != nil && !existing.ambiguousStopErr {
			sameOutcome := existing.res.GetOk() == res.GetOk() && existing.res.GetErrorCode() == res.GetErrorCode()
			lastAlsoPersisted := lr != nil && lr.res != nil && !lr.ambiguousStopErr &&
				lr.res.GetOperationId() == existing.res.GetOperationId() &&
				lr.res.GetOk() == existing.res.GetOk() &&
				lr.res.GetErrorCode() == existing.res.GetErrorCode() &&
				lr.durableRequired && lr.persisted
			existingPersistedDurable := (existing.durableRequired && existing.persisted) || lastAlsoPersisted
			if !canReplaceOperatorResult(existing, res.GetOperationId(), fenceSeq, res, wasPreempted, isUndelivered) {
				res = cloneOperationResult(existing.res)
				crBackedStopped = false
				alreadyPersistedDurable = existingPersistedDurable
				ambiguousStopErr = false
			} else if sameOutcome && existingPersistedDurable {
				crBackedStopped = false
				alreadyPersistedDurable = true
				ambiguousStopErr = false
			}
		}
		a.mu.Unlock()
	}
	var crStoppingOrDeleting bool
	if ambiguousStopErr && res.GetOperationId() != "" {
		statusCtx, cancel := context.WithTimeout(ctx, statusTimeout)
		ai, err := a.inst.FindDirect(statusCtx, instanceID)
		cancel()
		switch {
		case errors.Is(err, k8s.ErrNotFound):
			if a.hasResidualResources(ctx, instanceID) {
				prefetchedStatus = &tunnelv1.InstanceStatus{InstanceId: instanceID, State: StateDeleting, Detail: "Deleting"}
				hasPrefetched = true
				crStoppingOrDeleting = true
			} else {
				prefetchedStatus = &tunnelv1.InstanceStatus{InstanceId: instanceID, State: StateMissing}
				hasPrefetched = true
				// 直连确认 CR 及底层资源均不存在升级 Ok，无 CR 背书故受保护 Stop 须先落盘 ConfigMap。
				res = &tunnelv1.OperationResult{OperationId: res.GetOperationId(), Ok: true}
				crBackedStopped = false
				ambiguousStopErr = false
				a.clearPendingWithdrawal(instanceID, "")
			}
		case err == nil && ai != nil:
			prefetchedStatus = statusOf(ai)
			hasPrefetched = true
			if isStoppedAttemptCR(ai, res.GetOperationId()) {
				res = &tunnelv1.OperationResult{OperationId: res.GetOperationId(), Ok: true}
				crBackedStopped = ai.DeletionTimestamp.IsZero()
				ambiguousStopErr = false
				a.clearPendingWithdrawal(instanceID, "")
			} else if !ai.DeletionTimestamp.IsZero() || (!ai.Spec.Running && ai.Spec.AttemptID == res.GetOperationId()) {
				// CR 删除或停机收敛中，暂不发含糊错误写死 PG node_result，待 Reconcile 升级 Ok。
				crStoppingOrDeleting = true
			}
		}
	}
	// 仅非 CR 背书的确定性 Stop 须发前落盘；含糊错误不占 durable 预算，待收敛升级 Ok。
	needPreSendPersist := requireDurableStopAck && !crBackedStopped && !wasPreempted && !ambiguousStopErr && !alreadyPersistedDurable && a.hasResultStore()
	recorded, persisted, perr := a.recordResultForReplayWithRun(a.leaderContext(), instanceID, expectedRunOpID, fenceSeq, res, needPreSendPersist, wasPreempted, ambiguousStopErr, requireDurableStopAck)
	if ctx.Err() != nil || errors.Is(perr, ErrResultStoreFenced) {
		// 选主已取消或已被新 Leader 接管：禁止降级发送 STATE_PERSIST_ERROR 或 InstanceStatus，避免污染控制面 node_result。
		a.logger.Warn("suppressing operation report after leader loss or result store fence",
			"operation_id", res.GetOperationId(), "instance_id", instanceID, "ctx_err", ctx.Err(), "persist_err", perr)
		return
	}
	if needPreSendPersist && (perr != nil || !persisted) {
		// 仅 ConfigMap 已落盘更高围栏覆盖时 STALE_STOP/ATTEMPT_SUPERSEDED 可免重写；
		// 其余未落盘受保护 Stop 一律 fail-closed 降级 STATE_PERSIST_ERROR，禁发未落盘结果。
		durablyCoveredStale := perr == nil && !res.GetOk() &&
			(res.GetErrorCode() == provider.CodeStaleStop || res.GetErrorCode() == "ATTEMPT_SUPERSEDED") &&
			a.isDurablySupersededInStore(instanceID, res.GetOperationId(), expectedRunOpID, fenceSeq)
		if !durablyCoveredStale {
			a.logger.Error("persist durable operator stop result failed; downgrading to STATE_PERSIST_ERROR",
				"operation_id", res.GetOperationId(), "instance_id", instanceID, "persisted", persisted, "error", perr)
			reason := "result not persisted to operator result store"
			if perr != nil {
				reason = perr.Error()
			}
			res = &tunnelv1.OperationResult{
				OperationId: res.GetOperationId(),
				Ok:          false,
				ErrorCode:   "STATE_PERSIST_ERROR",
				Message:     fmt.Sprintf("failed to persist durable stop result (%s): %s", res.GetErrorCode(), reason),
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	if ambiguousStopErr && (!hasPrefetched || crStoppingOrDeleting) {
		if hasPrefetched {
			_ = a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: prefetchedStatus}})
		}
		return
	}
	if err := a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: res}}); err == nil {
		if recorded {
			a.markResultDelivered(instanceID, res)
		}
	} else if recorded && !persisted && !ambiguousStopErr && a.hasResultStore() {
		a.persistPendingBestEffort(a.leaderContext())
	}
	if ctx.Err() != nil {
		return
	}
	if hasPrefetched {
		_ = a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: prefetchedStatus}})
		return
	}
	statusCtx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	ai, err := a.inst.FindDirect(statusCtx, instanceID)
	var st *tunnelv1.InstanceStatus
	switch {
	case errors.Is(err, k8s.ErrNotFound):
		if suppressMissingStatus || a.hasResidualResources(statusCtx, instanceID) {
			// Delete 未确认底层资源彻底消失，或 CR 消失后仍有残留 Pod / PVC，不得误报 StateMissing。
			st = &tunnelv1.InstanceStatus{InstanceId: instanceID, State: StateDeleting, Detail: "Deleting"}
		} else {
			st = &tunnelv1.InstanceStatus{InstanceId: instanceID, State: StateMissing}
		}
	case err != nil:
		return
	default:
		st = statusOf(ai)
	}
	_ = a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: st}})
}

func (a *Agent) hasResidualResources(ctx context.Context, instanceID string) bool {
	checker, ok := a.inst.(instanceResourceChecker)
	if !ok {
		return false
	}
	checkCtx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	has, err := checker.HasInstanceResources(checkCtx, instanceID)
	if err != nil {
		// 复核底层资源失败时 fail-safe 视为仍在清理，宁可重试也不误报 StateMissing。
		return true
	}
	return has
}

// 明确瞄准 existing 代次且非旧尝试时，仅双方 fenceSeq 非零且倒退才判过期，防 N-1 时钟偏差误拒。
func isSupersededByExistingResult(incomingOpID, expectedRunOpID string, incomingFenceSeq uint64, existingOpID string, existingFenceSeq uint64) bool {
	if expectedRunOpID != "" && opBaseFromAttempt(existingOpID) == expectedRunOpID && opBaseFromAttempt(incomingOpID) != expectedRunOpID {
		if incomingFenceSeq > 0 && existingFenceSeq > 0 {
			return incomingFenceSeq < existingFenceSeq
		}
		return false
	}
	return k8s.IsSupersededAttempt(incomingOpID, incomingFenceSeq, existingOpID, existingFenceSeq)
}

func (a *Agent) checkCachedStop(instanceID, opID, expectedRunOpID string, fenceSeq uint64) (cached *tunnelv1.OperationResult, durable bool, staleReason string) {
	if instanceID == "" || opID == "" {
		return nil, false, ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	checkExact := func(tr *trackedOperatorResult) (*tunnelv1.OperationResult, bool) {
		if tr == nil || tr.res == nil || tr.ambiguousStopErr || tr.res.GetOperationId() != opID {
			return nil, false
		}
		if tr.res.GetOk() || isDefinitiveStopRejection(tr.res.GetErrorCode()) {
			return cloneOperationResult(tr.res), tr.durableRequired && tr.persisted
		}
		return nil, false
	}
	if res, dur := checkExact(a.pendingResults[instanceID]); res != nil {
		return res, dur, ""
	}
	if res, dur := checkExact(a.lastResults[instanceID]); res != nil {
		return res, dur, ""
	}
	for _, tr := range []*trackedOperatorResult{a.pendingResults[instanceID], a.lastResults[instanceID]} {
		if tr == nil || tr.res == nil || tr.res.GetOperationId() == "" || tr.res.GetOperationId() == opID {
			continue
		}
		if isSupersededByExistingResult(opID, expectedRunOpID, fenceSeq, tr.res.GetOperationId(), tr.fenceSeq) {
			return nil, false, fmt.Sprintf("stop %s (fence=%d) superseded by cached %s (fence=%d)",
				opID, fenceSeq, tr.res.GetOperationId(), tr.fenceSeq)
		}
	}
	return nil, false, ""
}

func (a *Agent) isDurablySupersededInStore(instanceID, opID, expectedRunOpID string, fenceSeq uint64) bool {
	if instanceID == "" || opID == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, tr := range []*trackedOperatorResult{a.pendingResults[instanceID], a.lastResults[instanceID]} {
		if tr == nil || tr.res == nil || !tr.persisted || tr.res.GetOperationId() == "" || tr.res.GetOperationId() == opID {
			continue
		}
		if isSupersededByExistingResult(opID, expectedRunOpID, fenceSeq, tr.res.GetOperationId(), tr.fenceSeq) {
			return true
		}
	}
	return false
}

func (a *Agent) hasResultStore() bool {
	a.storeMu.Lock()
	ok := a.resultStore != nil
	a.storeMu.Unlock()
	return ok
}

func cloneOperationResult(res *tunnelv1.OperationResult) *tunnelv1.OperationResult {
	if res == nil {
		return nil
	}
	return &tunnelv1.OperationResult{
		OperationId: res.GetOperationId(),
		Ok:          res.GetOk(),
		ErrorCode:   res.GetErrorCode(),
		Message:     res.GetMessage(),
	}
}

func opBaseFromAttempt(attemptID string) string {
	if base, _, ok := strings.Cut(attemptID, "."); ok && base != "" {
		return base
	}
	return attemptID
}

func isStrictlyNewerOperatorOp(incomingOpID string, incomingFenceSeq uint64, existingOpID string, existingFenceSeq uint64) bool {
	if incomingFenceSeq > 0 && existingFenceSeq > 0 {
		return incomingFenceSeq > existingFenceSeq
	}
	return k8s.IsSupersededSameOperation(existingOpID, incomingOpID)
}

func canReplaceOperatorResult(existing *trackedOperatorResult, incomingOpID string, incomingFenceSeq uint64, incoming *tunnelv1.OperationResult, wasPreempted, isUndelivered bool) bool {
	return canReplaceOperatorResultForRun(existing, incomingOpID, "", incomingFenceSeq, incoming, wasPreempted, isUndelivered)
}

func canReplaceOperatorResultForRun(existing *trackedOperatorResult, incomingOpID, expectedRunOpID string, incomingFenceSeq uint64, incoming *tunnelv1.OperationResult, wasPreempted, isUndelivered bool) bool {
	if existing == nil || existing.res == nil || existing.res.GetOperationId() == "" {
		return true
	}
	if existing.res.GetOperationId() == incomingOpID {
		if existing.res.GetOk() && !incoming.GetOk() {
			return false
		}
		if !existing.res.GetOk() && isDefinitiveStopRejection(existing.res.GetErrorCode()) {
			return !incoming.GetOk() && incoming.GetErrorCode() == existing.res.GetErrorCode()
		}
		return true
	}
	if isSupersededByExistingResult(incomingOpID, expectedRunOpID, incomingFenceSeq, existing.res.GetOperationId(), existing.fenceSeq) {
		return false
	}
	if opBaseFromAttempt(incomingOpID) == opBaseFromAttempt(existing.res.GetOperationId()) {
		// 同操作多阶段更高序号尝试（如 Stop.1→Ensure.2）允许替换。
		return true
	}
	if wasPreempted {
		return false
	}
	if expectedRunOpID != "" && opBaseFromAttempt(existing.res.GetOperationId()) == expectedRunOpID {
		// 明确瞄准既有运行代次的 Stop 因果更晚，忽略 N-1 时钟偏差允许替换。
		return true
	}
	// 无围栏 N-1 结果绝不得覆盖带围栏的未送达结果；对已送达带围栏结果须 ULID 严格更新。
	if incomingFenceSeq == 0 && existing.fenceSeq > 0 {
		if isUndelivered {
			return false
		}
		return k8s.IsSupersededSameOperation(existing.res.GetOperationId(), incomingOpID)
	}
	if !incoming.GetOk() && isDefinitiveStopRejection(incoming.GetErrorCode()) {
		if incomingFenceSeq > 0 && existing.fenceSeq == 0 && !isUndelivered {
			// 带围栏的确定性拒收可替换已送达的同毫秒 N-1 结果，但不得覆盖未送达 pendingResults，且仍拒绝更早 ULID。
			return !k8s.IsSupersededSameOperation(incomingOpID, existing.res.GetOperationId())
		}
		return isStrictlyNewerOperatorOp(incomingOpID, incomingFenceSeq, existing.res.GetOperationId(), existing.fenceSeq)
	}
	return true
}

func (a *Agent) maxTrackedResults() int {
	if a.maxTracked > 0 {
		return a.maxTracked
	}
	return maxTrackedOperatorResults
}

func (a *Agent) promoteResultOrderLocked(instanceID string) {
	_ = a.promoteResultOrderForLocked(instanceID, false)
}

// 维护 MRU 顺序与严格有界 len(a.resultOrder) <= cap：
// 1) 优先淘汰已送达且非 durable 条目；
// 2) 其次淘汰未送达的非 durable 条目（防 Ensure 风暴撑爆 resultOrder 或挤掉受保护 Stop）；
// 3) 仅当新条目本身 durableRequired=true 时，允许淘汰已送达的 durable 条目；
// 绝不允许非 durable 条目淘汰 durable 条目，也绝不淘汰未送达的 durable 条目。
func (a *Agent) promoteResultOrderForLocked(instanceID string, incomingDurable bool) bool {
	capLimit := a.maxTrackedResults()
	for i, id := range a.resultOrder {
		if id == instanceID {
			a.resultOrder = append(append(a.resultOrder[:i], a.resultOrder[i+1:]...), instanceID)
			return true
		}
	}
	for len(a.resultOrder) >= capLimit {
		evicted := false
		for i, id := range a.resultOrder {
			if _, isPending := a.pendingResults[id]; isPending {
				continue
			}
			if lr := a.lastResults[id]; lr != nil && lr.durableRequired {
				continue
			}
			a.resultOrder = append(a.resultOrder[:i], a.resultOrder[i+1:]...)
			delete(a.lastResults, id)
			evicted = true
			break
		}
		if evicted {
			continue
		}
		for i, id := range a.resultOrder {
			pr := a.pendingResults[id]
			lr := a.lastResults[id]
			if (pr != nil && pr.durableRequired) || (lr != nil && lr.durableRequired) {
				continue
			}
			a.resultOrder = append(a.resultOrder[:i], a.resultOrder[i+1:]...)
			delete(a.pendingResults, id)
			delete(a.lastResults, id)
			evicted = true
			break
		}
		if evicted {
			continue
		}
		if incomingDurable {
			for i, id := range a.resultOrder {
				if _, isPending := a.pendingResults[id]; isPending {
					continue
				}
				if lr := a.lastResults[id]; lr != nil && lr.durableRequired {
					a.resultOrder = append(a.resultOrder[:i], a.resultOrder[i+1:]...)
					delete(a.lastResults, id)
					evicted = true
					break
				}
			}
		}
		if !evicted {
			return false
		}
	}
	a.resultOrder = append(a.resultOrder, instanceID)
	return true
}

func (a *Agent) putResultLocked(instanceID string, entry *trackedOperatorResult, setPending bool) {
	if !a.promoteResultOrderForLocked(instanceID, entry != nil && entry.durableRequired) {
		return
	}
	a.lastResults[instanceID] = entry
	if setPending {
		a.pendingResults[instanceID] = entry
	}
}

func (a *Agent) recordResultForReplay(ctx context.Context, instanceID string, fenceSeq uint64, res *tunnelv1.OperationResult, persistBeforeSend, wasPreempted bool) (recorded, persisted bool, err error) {
	return a.recordResultForReplayOpts(ctx, instanceID, fenceSeq, res, persistBeforeSend, wasPreempted, false, false)
}

func (a *Agent) recordResultForReplayOpts(ctx context.Context, instanceID string, fenceSeq uint64, res *tunnelv1.OperationResult, persistBeforeSend, wasPreempted, ambiguousStopErr, requireDurableStopAck bool) (recorded, persisted bool, err error) {
	return a.recordResultForReplayWithRun(ctx, instanceID, "", fenceSeq, res, persistBeforeSend, wasPreempted, ambiguousStopErr, requireDurableStopAck)
}

func (a *Agent) recordResultForReplayWithRun(ctx context.Context, instanceID, expectedRunOpID string, fenceSeq uint64, res *tunnelv1.OperationResult, persistBeforeSend, wasPreempted, ambiguousStopErr, requireDurableStopAck bool) (recorded, persisted bool, err error) {
	if instanceID == "" || res == nil || res.GetOperationId() == "" {
		return false, false, nil
	}
	cp := cloneOperationResult(res)
	opID := cp.GetOperationId()
	if persistBeforeSend {
		a.storeMu.Lock()
		defer a.storeMu.Unlock()
		if a.resultStore != nil {
			a.mu.Lock()
			canPend := canReplaceOperatorResultForRun(a.pendingResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, true)
			if canPend && a.pendingResults[instanceID] == nil {
				canPend = canReplaceOperatorResultForRun(a.lastResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, false)
			}
			if !canPend {
				a.mu.Unlock()
				return false, false, nil
			}
			candidate := &trackedOperatorResult{res: cp, fenceSeq: fenceSeq, persisted: true, storeHasPending: true, durableRequired: true}
			snap, berr := a.buildBoundedStoreSnapshotLocked(instanceID, candidate)
			a.mu.Unlock()
			if berr != nil {
				return false, false, berr
			}

			if serr := a.resultStore.Save(ctx, snap); serr != nil {
				return false, false, serr
			}
			a.mu.Lock()
			a.putResultLocked(instanceID, candidate, true)
			drifted := a.reconcileSavedSnapshotLocked(snap, instanceID)
			a.mu.Unlock()
			if drifted {
				a.convergeStoreLocked(ctx)
			}
			return true, true, nil
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	canPend := canReplaceOperatorResultForRun(a.pendingResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, true)
	if canPend && a.pendingResults[instanceID] == nil {
		canPend = canReplaceOperatorResultForRun(a.lastResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, false)
	}
	canLast := canReplaceOperatorResultForRun(a.lastResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, false) &&
		(a.pendingResults[instanceID] == nil || a.pendingResults[instanceID].res.GetOperationId() == opID || canPend)
	if !canPend && !canLast {
		return false, false, nil
	}
	// 同尝试且 (Ok, ErrorCode) 完全一致时才继承 durableRequired/persisted；替换已入盘 Pending（或曾淘汰但仍在 ConfigMap Pending 中的 ID）时始终保留 storeHasPending，以便送达后清盘。
	preserveDurable := false
	preservePendPersisted := false
	_, preserveStoreHasPending := a.storePendingIDs[instanceID]
	preserveLastPersisted := false
	if cur := a.pendingResults[instanceID]; cur != nil {
		preserveStoreHasPending = preserveStoreHasPending || cur.storeHasPending || cur.persisted
		if !ambiguousStopErr && cur.res != nil &&
			cur.res.GetOperationId() == opID && cur.res.GetOk() == cp.GetOk() && cur.res.GetErrorCode() == cp.GetErrorCode() {
			preserveDurable = preserveDurable || cur.durableRequired
			preservePendPersisted = cur.persisted
		}
	}
	if !ambiguousStopErr {
		if cur := a.lastResults[instanceID]; cur != nil && cur.res != nil &&
			cur.res.GetOperationId() == opID && cur.res.GetOk() == cp.GetOk() && cur.res.GetErrorCode() == cp.GetErrorCode() {
			preserveDurable = preserveDurable || cur.durableRequired
			preserveLastPersisted = cur.persisted
		}
	}
	if !a.promoteResultOrderForLocked(instanceID, preserveDurable) {
		return false, false, nil
	}
	if canPend {
		a.pendingResults[instanceID] = &trackedOperatorResult{
			res:                   cp,
			fenceSeq:              fenceSeq,
			persisted:             preservePendPersisted,
			storeHasPending:       preserveStoreHasPending,
			durableRequired:       preserveDurable,
			ambiguousStopErr:      ambiguousStopErr,
			requireDurableStopAck: requireDurableStopAck,
		}
	}
	if canLast {
		a.lastResults[instanceID] = &trackedOperatorResult{
			res:                   cp,
			fenceSeq:              fenceSeq,
			persisted:             preserveLastPersisted,
			durableRequired:       preserveDurable,
			ambiguousStopErr:      ambiguousStopErr,
			requireDurableStopAck: requireDurableStopAck,
		}
	}
	return canPend, preservePendPersisted, nil
}

// 按优先级裁剪至 maxResultStorePayloadBytes：1 全量 durable Pending（超限报 QuotaExceeded）；
// 2 按 MRU 纳 durable Last；3 按 MRU 尽力纳普通 Pending，防 Ensure 风暴挤垮受保护 Stop 持久化。
func (a *Agent) buildBoundedStoreSnapshotLocked(candidateID string, candidate *trackedOperatorResult) (ResultSnapshot, error) {
	snap := ResultSnapshot{
		Pending: map[string]StoredOperatorResult{},
		Last:    map[string]StoredOperatorResult{},
	}

	addPending := func(id string, tr *trackedOperatorResult) {
		if id == "" || tr == nil || tr.res == nil || tr.res.GetOperationId() == "" {
			return
		}
		snap.Pending[id] = toStoredOperatorResult(tr.res, tr.fenceSeq, tr.durableRequired)
	}

	for id, pr := range a.pendingResults {
		if id == candidateID || pr == nil || !pr.durableRequired || pr.ambiguousStopErr {
			continue
		}
		addPending(id, pr)
	}
	if candidateID != "" && candidate != nil {
		addPending(candidateID, candidate)
	}
	capLimit := a.maxTrackedResults()
	if len(snap.Pending) > capLimit {
		return ResultSnapshot{}, fmt.Errorf("%w: durable pending results count %d exceeds tracked cap %d",
			ErrResultStoreQuotaExceeded, len(snap.Pending), capLimit)
	}
	// 用安全估算 epoch（19 位）与 32 字节 fence_id 校验编码体积，保证最终写入必不超限。
	const (
		estEpoch   = int64(1 << 60)
		estFenceID = "00000000000000000000000000000000"
	)
	baseRaw, err := marshalResultSnapshot(estEpoch, estFenceID, snap)
	if err != nil {
		return ResultSnapshot{}, err
	}
	if len(baseRaw) > maxResultStorePayloadBytes {
		return ResultSnapshot{}, fmt.Errorf("%w: durable pending results %d bytes > %d",
			ErrResultStoreQuotaExceeded, len(baseRaw), maxResultStorePayloadBytes)
	}
	curSize := len(baseRaw)

	for i := len(a.resultOrder) - 1; i >= 0; i-- {
		if len(snap.Pending)+len(snap.Last) >= capLimit {
			break
		}
		id := a.resultOrder[i]
		if _, inPend := snap.Pending[id]; inPend {
			continue
		}
		lr := a.lastResults[id]
		if lr == nil || lr.res == nil || !lr.durableRequired || lr.ambiguousStopErr || lr.res.GetOperationId() == "" {
			continue
		}
		st := toStoredOperatorResult(lr.res, lr.fenceSeq, true)
		entryRaw, merr := json.Marshal(st)
		if merr != nil {
			continue
		}
		estDelta := len(id) + len(entryRaw) + 8
		if curSize+estDelta > maxResultStorePayloadBytes {
			break
		}
		snap.Last[id] = st
		curSize += estDelta
	}

	for i := len(a.resultOrder) - 1; i >= 0; i-- {
		if len(snap.Pending)+len(snap.Last) >= capLimit {
			break
		}
		id := a.resultOrder[i]
		if _, inPend := snap.Pending[id]; inPend {
			continue
		}
		pr := a.pendingResults[id]
		if pr == nil || pr.res == nil || pr.durableRequired || pr.ambiguousStopErr || pr.res.GetOperationId() == "" {
			continue
		}
		st := toStoredOperatorResult(pr.res, pr.fenceSeq, false)
		entryRaw, merr := json.Marshal(st)
		if merr != nil {
			continue
		}
		estDelta := len(id) + len(entryRaw) + 8
		if curSize+estDelta > maxResultStorePayloadBytes {
			break
		}
		snap.Pending[id] = st
		curSize += estDelta
	}

	for {
		exact, merr := marshalResultSnapshot(estEpoch, estFenceID, snap)
		if merr != nil {
			return ResultSnapshot{}, merr
		}
		if len(exact) <= maxResultStorePayloadBytes {
			break
		}
		trimmed := false
		for i := 0; i < len(a.resultOrder); i++ {
			id := a.resultOrder[i]
			if st, ok := snap.Pending[id]; ok && !st.Durable {
				delete(snap.Pending, id)
				trimmed = true
				break
			}
		}
		if trimmed {
			continue
		}
		for i := 0; i < len(a.resultOrder); i++ {
			id := a.resultOrder[i]
			if _, ok := snap.Last[id]; ok {
				delete(snap.Last, id)
				trimmed = true
				break
			}
		}
		if !trimmed {
			return ResultSnapshot{}, fmt.Errorf("%w: %d bytes > %d",
				ErrResultStoreQuotaExceeded, len(exact), maxResultStorePayloadBytes)
		}
	}
	return snap, nil
}

// Save 后同步 persisted/storeHasPending（清裁剪条目旧标记）并检测解锁窗口并发漂移。
func (a *Agent) reconcileSavedSnapshotLocked(snap ResultSnapshot, skipDriftID string) bool {
	drifted := false
	a.storePendingIDs = make(map[string]struct{}, len(snap.Pending))
	for id, saved := range snap.Pending {
		a.storePendingIDs[id] = struct{}{}
		if id == skipDriftID {
			continue
		}
		cur, ok := a.pendingResults[id]
		if !ok || cur == nil || cur.res == nil ||
			cur.res.GetOperationId() != saved.OperationID ||
			cur.res.GetOk() != saved.Ok ||
			cur.res.GetErrorCode() != saved.ErrorCode {
			drifted = true
		}
	}
	for id, pr := range a.pendingResults {
		if pr == nil || pr.res == nil {
			continue
		}
		st, ok := snap.Pending[id]
		pr.storeHasPending = ok
		pr.persisted = ok && st.OperationID == pr.res.GetOperationId() && st.Ok == pr.res.GetOk() && st.ErrorCode == pr.res.GetErrorCode()
	}
	for id, lr := range a.lastResults {
		if lr == nil || lr.res == nil {
			continue
		}
		stLast, okLast := snap.Last[id]
		inLast := okLast && stLast.OperationID == lr.res.GetOperationId() && stLast.Ok == lr.res.GetOk() && stLast.ErrorCode == lr.res.GetErrorCode()
		stPend, okPend := snap.Pending[id]
		inPend := okPend && stPend.OperationID == lr.res.GetOperationId() && stPend.Ok == lr.res.GetOk() && stPend.ErrorCode == lr.res.GetErrorCode()
		lr.persisted = inLast || inPend
	}
	return drifted
}

func (a *Agent) convergeStoreLocked(ctx context.Context) {
	if a.resultStore == nil {
		return
	}
	for iter := 0; iter < 4; iter++ {
		a.mu.Lock()
		snap, berr := a.buildBoundedStoreSnapshotLocked("", nil)
		a.mu.Unlock()
		if berr != nil {
			a.logger.Warn("build bounded operator result snapshot failed", "error", berr)
			return
		}
		if err := a.resultStore.Save(ctx, snap); err != nil {
			a.logger.Warn("persist pending operator results failed", "error", err)
			return
		}
		a.mu.Lock()
		drifted := a.reconcileSavedSnapshotLocked(snap, "")
		a.mu.Unlock()
		if !drifted {
			return
		}
	}
}

func (a *Agent) persistPendingBestEffort(ctx context.Context) {
	a.storeMu.Lock()
	defer a.storeMu.Unlock()
	a.convergeStoreLocked(ctx)
}

func (a *Agent) markResultDeliveredInMemory(instanceID string, res *tunnelv1.OperationResult) bool {
	if instanceID == "" || res == nil || res.GetOperationId() == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	cur, ok := a.pendingResults[instanceID]
	if !ok || cur == nil || cur.res == nil {
		return false
	}
	if cur.res.GetOperationId() != res.GetOperationId() ||
		cur.res.GetOk() != res.GetOk() ||
		cur.res.GetErrorCode() != res.GetErrorCode() {
		return false
	}
	needFlush := cur.persisted || cur.storeHasPending
	delete(a.pendingResults, instanceID)
	return needFlush
}

func (a *Agent) markResultDelivered(instanceID string, res *tunnelv1.OperationResult) {
	if a.markResultDeliveredInMemory(instanceID, res) {
		a.persistPendingBestEffort(a.leaderContext())
	}
}

func (a *Agent) snapshotReplay(includeLast bool) []operatorReplayItem {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pendingResults) == 0 && (!includeLast || len(a.lastResults) == 0) {
		return nil
	}
	var (
		durablePendIDs []string
		durableLastIDs []string
		otherPendIDs   []string
		otherLastIDs   []string
	)
	for id, pr := range a.pendingResults {
		if pr == nil || pr.res == nil || pr.ambiguousStopErr {
			continue
		}
		if pr.durableRequired {
			durablePendIDs = append(durablePendIDs, id)
		} else {
			otherPendIDs = append(otherPendIDs, id)
		}
	}
	if includeLast {
		for id, lr := range a.lastResults {
			if lr == nil || lr.res == nil || lr.ambiguousStopErr {
				continue
			}
			if _, inPend := a.pendingResults[id]; inPend {
				continue
			}
			if lr.durableRequired {
				durableLastIDs = append(durableLastIDs, id)
			} else {
				otherLastIDs = append(otherLastIDs, id)
			}
		}
	}
	sort.Strings(durablePendIDs)
	sort.Strings(durableLastIDs)
	sort.Strings(otherPendIDs)
	sort.Strings(otherLastIDs)
	out := make([]operatorReplayItem, 0, len(durablePendIDs)+len(durableLastIDs)+len(otherPendIDs)+len(otherLastIDs))
	appendFrom := func(ids []string, src map[string]*trackedOperatorResult) {
		for _, id := range ids {
			if tr := src[id]; tr != nil && tr.res != nil {
				out = append(out, operatorReplayItem{instanceID: id, res: cloneOperationResult(tr.res)})
			}
		}
	}
	// 按 durable Pending→Last→普通 Pending→Last 重放，防 15s 预算内饿死受保护 Stop。
	appendFrom(durablePendIDs, a.pendingResults)
	appendFrom(durableLastIDs, a.lastResults)
	appendFrom(otherPendIDs, a.pendingResults)
	appendFrom(otherLastIDs, a.lastResults)
	return out
}

func (a *Agent) sendWithErr(parent context.Context, msg *tunnelv1.AgentMessage) error {
	if err := parent.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return errors.New("operator sender is not connected")
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if err := s.Send(ctx, msg); err != nil {
		a.logger.Debug("message not delivered; reconcile/replay will catch up", "error", err)
		return err
	}
	return nil
}
