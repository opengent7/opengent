package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
	"weak"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	defaultDeliveredFlushDelay          = 250 * time.Millisecond
	maxDeliveredFlushRetryWait          = 2 * time.Second
	maxDeliveredFlushAttempts           = 3
	maxDeliveredBackgroundFlushAttempts = 5
	maxCoalescedFlushBackoff            = 5 * time.Second
)

func safeAllocCap(limit int, parts ...int) int {
	total := 0
	for _, n := range parts {
		if n <= 0 {
			continue
		}
		if limit > 0 && n >= limit-total {
			return limit
		}
		total += n
	}
	return total
}

var errStoreConvergenceDrifted = errors.New("operator result store drifted during convergence")

type durableCommitRequest struct {
	ctx                   context.Context //nolint:containedctx // per-waiter cancellation for group-commit batching
	instanceID            string
	expectedRunOpID       string
	fenceSeq              uint64
	res                   *tunnelv1.OperationResult
	wasPreempted          bool
	ambiguousStopErr      bool
	requireDurableStopAck bool

	done      chan struct{}
	pickedUp  bool
	canceled  bool
	recorded  bool
	persisted bool
	err       error
}

type resultBatchState struct {
	commitMu      sync.Mutex
	commitRunning bool
	commitQueue   []*durableCommitRequest

	flushMu              sync.Mutex
	flushDelay           time.Duration
	deliveredFlushDirty  bool
	deliveredFlushGen    uint64
	deliveredFlushTimer  *time.Timer
	deliveredFlushActive bool
	deliveredFlushDone   chan struct{}
	flushConsecutiveErrs int
	deliveredBgExhausted bool
	stopLeaderWatch      func() bool
	watchedLeaderCtx     context.Context //nolint:containedctx // tracks which leader context has an active cancellation hook
}

type agentBatchRegistry struct {
	mu    sync.Mutex
	items map[weak.Pointer[Agent]]*resultBatchState
}

var agentBatches = agentBatchRegistry{
	items: make(map[weak.Pointer[Agent]]*resultBatchState),
}

func (a *Agent) batchState() *resultBatchState {
	key := weak.Make(a)
	agentBatches.mu.Lock()
	st, ok := agentBatches.items[key]
	if !ok {
		st = &resultBatchState{}
		agentBatches.items[key] = st
		runtime.AddCleanup(a, func(k weak.Pointer[Agent]) {
			agentBatches.mu.Lock()
			old := agentBatches.items[k]
			delete(agentBatches.items, k)
			agentBatches.mu.Unlock()
			if old != nil {
				old.stopDeliveredFlushTimer()
			}
		}, key)
	}
	agentBatches.mu.Unlock()
	return st
}

func (st *resultBatchState) deliveredFlushDelay() time.Duration {
	st.flushMu.Lock()
	d := st.flushDelay
	st.flushMu.Unlock()
	if d > 0 {
		return d
	}
	return defaultDeliveredFlushDelay
}

func (st *resultBatchState) currentFlushGen() uint64 {
	st.flushMu.Lock()
	g := st.deliveredFlushGen
	st.flushMu.Unlock()
	return g
}

func (st *resultBatchState) clearDeliveredFlushIfClean(expectedGen uint64) {
	st.flushMu.Lock()
	st.flushConsecutiveErrs = 0
	st.deliveredBgExhausted = false
	if st.deliveredFlushGen == expectedGen {
		st.deliveredFlushDirty = false
		if st.deliveredFlushTimer != nil {
			st.deliveredFlushTimer.Stop()
			st.deliveredFlushTimer = nil
		}
	}
	st.flushMu.Unlock()
}

func (st *resultBatchState) stopDeliveredFlushTimer() {
	st.flushMu.Lock()
	st.deliveredFlushDirty = false
	st.flushConsecutiveErrs = 0
	st.deliveredBgExhausted = false
	if st.deliveredFlushTimer != nil {
		st.deliveredFlushTimer.Stop()
		st.deliveredFlushTimer = nil
	}
	if st.stopLeaderWatch != nil {
		st.stopLeaderWatch()
		st.stopLeaderWatch = nil
		st.watchedLeaderCtx = nil
	}
	st.flushMu.Unlock()
}

func (st *resultBatchState) cancelPendingRequest(req *durableCommitRequest) bool {
	st.commitMu.Lock()
	defer st.commitMu.Unlock()
	if req.pickedUp {
		return false
	}
	if !req.canceled {
		req.canceled = true
		for i, q := range st.commitQueue {
			if q == req {
				st.commitQueue = append(st.commitQueue[:i], st.commitQueue[i+1:]...)
				break
			}
		}
	}
	return true
}

const withdrawSuffix = k8s.WithdrawSuffix

const statusTimeout = 10 * time.Second

func (a *Agent) reportOperationWithRun(ctx context.Context, instanceID, expectedRunOpID string, fenceSeq uint64, res *tunnelv1.OperationResult, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr bool) {
	a.reportOperationFull(ctx, instanceID, expectedRunOpID, fenceSeq, res, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr, false)
}

func (a *Agent) reportOperationFull(ctx context.Context, instanceID, expectedRunOpID string, fenceSeq uint64, res *tunnelv1.OperationResult, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr, isDelete bool) {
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
			sameOutcome := sameResult(existing.res, res)
			lastAlsoPersisted := lr != nil && lr.res != nil && !lr.ambiguousStopErr &&
				sameResult(lr.res, existing.res) &&
				lr.durableRequired && lr.persisted
			existingPersistedDurable := (existing.durableRequired && existing.persisted) || lastAlsoPersisted
			if !canReplaceOperatorResult(existing, res.GetOperationId(), fenceSeq, res, wasPreempted, isUndelivered) {
				origMigID, origMigRole, origMigFence := res.GetMigrationId(), res.GetMigrationLeaseRole(), res.GetMigrationFenceSeq()
				res = cloneOperationResult(existing.res)
				if res.GetMigrationId() == "" {
					res.MigrationId = origMigID
				}
				if res.GetMigrationLeaseRole() == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED {
					res.MigrationLeaseRole = origMigRole
				}
				if res.GetMigrationFenceSeq() == 0 {
					res.MigrationFenceSeq = origMigFence
				}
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
				res = &tunnelv1.OperationResult{
					OperationId:        res.GetOperationId(),
					Ok:                 true,
					MigrationId:        res.GetMigrationId(),
					MigrationLeaseRole: res.GetMigrationLeaseRole(),
					MigrationFenceSeq:  res.GetMigrationFenceSeq(),
				}
				crBackedStopped = false
				ambiguousStopErr = false
				a.clearPendingWithdrawal(instanceID, "")
			}
		case err == nil && ai != nil:
			prefetchedStatus = statusOf(ai)
			hasPrefetched = true
			if isStoppedAttemptCR(ai, res.GetOperationId()) {
				res = &tunnelv1.OperationResult{
					OperationId:        res.GetOperationId(),
					Ok:                 true,
					MigrationId:        res.GetMigrationId(),
					MigrationLeaseRole: res.GetMigrationLeaseRole(),
					MigrationFenceSeq:  res.GetMigrationFenceSeq(),
				}
				crBackedStopped = ai.DeletionTimestamp.IsZero()
				ambiguousStopErr = false
				a.clearPendingWithdrawal(instanceID, "")
			} else if !ai.DeletionTimestamp.IsZero() || (!ai.Spec.Running && ai.Spec.AttemptID == res.GetOperationId()) {
				crStoppingOrDeleting = true
			}
		}
	}
	durableReceipt := requireDurableStopAck || res.GetStorageAbsentVerified() || res.GetDataVerified() || isDelete && res.GetOk()
	needPreSendPersist := durableReceipt && !crBackedStopped && !wasPreempted && !ambiguousStopErr && !alreadyPersistedDurable && a.hasResultStore()
	recorded, persisted, perr := a.recordResultForReplayWithRun(a.leaderContext(), instanceID, expectedRunOpID, fenceSeq, res, needPreSendPersist, wasPreempted, ambiguousStopErr, requireDurableStopAck)
	if ctx.Err() != nil || errors.Is(perr, ErrResultStoreFenced) {
		a.logger.Warn("suppressing operation report after leader loss or result store fence",
			"operation_id", res.GetOperationId(), "instance_id", instanceID, "ctx_err", ctx.Err(), "persist_err", perr)
		return
	}
	if needPreSendPersist && (perr != nil || !persisted) {
		durablyCoveredStale := perr == nil && !res.GetOk() &&
			(res.GetErrorCode() == provider.CodeStaleStop || res.GetErrorCode() == "ATTEMPT_SUPERSEDED") &&
			a.isDurablySupersededInStore(instanceID, res.GetOperationId(), expectedRunOpID, fenceSeq)
		if !durablyCoveredStale {
			a.logger.Error("persist durable operator result failed",
				"operation_id", res.GetOperationId(), "instance_id", instanceID, "persisted", persisted, "error", perr)
			reason := "result not persisted to operator result store"
			if perr != nil {
				reason = perr.Error()
			}
			res = &tunnelv1.OperationResult{
				OperationId:        res.GetOperationId(),
				Ok:                 false,
				ErrorCode:          "STATE_PERSIST_ERROR",
				Message:            fmt.Sprintf("failed to persist durable operation result (%s): %s", res.GetErrorCode(), reason),
				MigrationId:        res.GetMigrationId(),
				MigrationLeaseRole: res.GetMigrationLeaseRole(),
				MigrationFenceSeq:  res.GetMigrationFenceSeq(),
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
			a.markResultDeliveredCoalesced(instanceID, res)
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
		if isDelete && !res.GetOk() || a.hasResidualResources(statusCtx, instanceID) {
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
		return true
	}
	return has
}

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
	return a.resultStoreConfigured.Load()
}

func cloneOperationResult(res *tunnelv1.OperationResult) *tunnelv1.OperationResult {
	if res == nil {
		return nil
	}
	return &tunnelv1.OperationResult{
		OperationId:           res.GetOperationId(),
		Ok:                    res.GetOk(),
		ErrorCode:             res.GetErrorCode(),
		Message:               res.GetMessage(),
		StorageAbsentVerified: res.GetStorageAbsentVerified(),
		DataGeneration:        res.GetDataGeneration(), DataOwnerOpId: res.GetDataOwnerOpId(), DataVerified: res.GetDataVerified(),
		MigrationId:        res.GetMigrationId(),
		MigrationLeaseRole: res.GetMigrationLeaseRole(),
		MigrationFenceSeq:  res.GetMigrationFenceSeq(),
	}
}

func sameResult(a, b *tunnelv1.OperationResult) bool {
	return a.GetOperationId() == b.GetOperationId() && a.GetOk() == b.GetOk() && a.GetErrorCode() == b.GetErrorCode() &&
		a.GetStorageAbsentVerified() == b.GetStorageAbsentVerified() && a.GetDataVerified() == b.GetDataVerified() &&
		a.GetDataOwnerOpId() == b.GetDataOwnerOpId() && a.GetDataGeneration() == b.GetDataGeneration() &&
		a.GetMigrationId() == b.GetMigrationId() && a.GetMigrationLeaseRole() == b.GetMigrationLeaseRole() &&
		a.GetMigrationFenceSeq() == b.GetMigrationFenceSeq()
}

func sameStoredResult(st StoredOperatorResult, res *tunnelv1.OperationResult) bool {
	return st.OperationID == res.GetOperationId() && st.Ok == res.GetOk() && st.ErrorCode == res.GetErrorCode() &&
		st.StorageAbsentVerified == res.GetStorageAbsentVerified() && st.DataVerified == res.GetDataVerified() &&
		st.DataOwnerOpID == res.GetDataOwnerOpId() && st.DataGeneration == res.GetDataGeneration() &&
		st.MigrationID == res.GetMigrationId() && tunnelv1.MigrationLeaseRole(st.MigrationLeaseRole) == res.GetMigrationLeaseRole() &&
		st.MigrationFenceSeq == res.GetMigrationFenceSeq()
}

func jsonEncodedStringLen(s string) int {
	n := 2 + len(s)
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			switch b {
			case '"', '\\', '\b', '\f', '\n', '\r', '\t':
				n++
			case '<', '>', '&':
				n += 5
			default:
				if b < 0x20 {
					n += 5
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			n += 2
		} else if r == '\u2028' || r == '\u2029' {
			n += 3
		}
		i += size
	}
	return n
}

func decimalIntLen(v int64) int {
	var buf [20]byte
	return len(strconv.AppendInt(buf[:0], v, 10))
}

func decimalUintLen(v uint64) int {
	var buf [20]byte
	return len(strconv.AppendUint(buf[:0], v, 10))
}

func storedOperatorResultEntryJSONBytes(id string, st StoredOperatorResult) int {
	n := jsonEncodedStringLen(id) + 2
	n += 2 + 15 + jsonEncodedStringLen(st.OperationID) + 6
	if st.Ok {
		n += 4
	} else {
		n += 5
	}
	if st.ErrorCode != "" {
		n += 14 + jsonEncodedStringLen(st.ErrorCode)
	}
	if st.Message != "" {
		n += 11 + jsonEncodedStringLen(st.Message)
	}
	if st.StorageAbsentVerified {
		n += 31
	}
	if st.DataGeneration != 0 {
		n += 19 + decimalIntLen(int64(st.DataGeneration))
	}
	if st.DataOwnerOpID != "" {
		n += 20 + jsonEncodedStringLen(st.DataOwnerOpID)
	}
	if st.DataVerified {
		n += 21
	}
	if st.MigrationID != "" {
		n += 16 + jsonEncodedStringLen(st.MigrationID)
	}
	if st.MigrationLeaseRole != 0 {
		n += 24 + decimalIntLen(int64(st.MigrationLeaseRole))
	}
	if st.MigrationFenceSeq != 0 {
		n += 23 + decimalUintLen(st.MigrationFenceSeq)
	}
	if st.FenceSeq != 0 {
		n += 13 + decimalUintLen(st.FenceSeq)
	}
	if st.Durable {
		n += 15
	}
	return n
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
		return true
	}
	if wasPreempted {
		return false
	}
	if expectedRunOpID != "" && opBaseFromAttempt(existing.res.GetOperationId()) == expectedRunOpID {
		return true
	}
	if incomingFenceSeq == 0 && existing.fenceSeq > 0 {
		if isUndelivered {
			return false
		}
		return k8s.IsSupersededSameOperation(existing.res.GetOperationId(), incomingOpID)
	}
	if !incoming.GetOk() && isDefinitiveStopRejection(incoming.GetErrorCode()) {
		if incomingFenceSeq > 0 && existing.fenceSeq == 0 && !isUndelivered {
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

func (a *Agent) syncAmbiguousStopIDLocked(id string) {
	pr := a.pendingResults[id]
	lr := a.lastResults[id]
	isAmbig := (pr != nil && pr.ambiguousStopErr && pr.res != nil && pr.res.GetOperationId() != "") ||
		(lr != nil && lr.ambiguousStopErr && lr.res != nil && lr.res.GetOperationId() != "")
	if isAmbig {
		if a.ambiguousStopIDs == nil {
			a.ambiguousStopIDs = map[string]struct{}{}
		}
		a.ambiguousStopIDs[id] = struct{}{}
	} else if a.ambiguousStopIDs != nil {
		delete(a.ambiguousStopIDs, id)
	}
}

func (a *Agent) updateTrackedLensLocked() {
	a.trackedPendLen = len(a.pendingResults)
	a.trackedLastLen = len(a.lastResults)
	a.trackedOrderLen = len(a.resultOrder)
}

func (a *Agent) ensureAmbiguousStopIndexLocked() {
	if len(a.pendingResults) == a.trackedPendLen &&
		len(a.lastResults) == a.trackedLastLen &&
		len(a.resultOrder) == a.trackedOrderLen {
		return
	}
	clear(a.ambiguousStopIDs)
	for id, pr := range a.pendingResults {
		if pr != nil && pr.ambiguousStopErr && pr.res != nil && pr.res.GetOperationId() != "" {
			if a.ambiguousStopIDs == nil {
				a.ambiguousStopIDs = map[string]struct{}{}
			}
			a.ambiguousStopIDs[id] = struct{}{}
		}
	}
	for id, lr := range a.lastResults {
		if lr != nil && lr.ambiguousStopErr && lr.res != nil && lr.res.GetOperationId() != "" {
			if a.ambiguousStopIDs == nil {
				a.ambiguousStopIDs = map[string]struct{}{}
			}
			a.ambiguousStopIDs[id] = struct{}{}
		}
	}
	a.updateTrackedLensLocked()
}

func (a *Agent) syncResultOrderIndexLocked() {
	if a.resultOrderSet == nil {
		a.resultOrderSet = make(map[string]struct{}, len(a.resultOrder))
	}
	if len(a.resultOrderSet) != len(a.resultOrder) {
		clear(a.resultOrderSet)
		for _, id := range a.resultOrder {
			a.resultOrderSet[id] = struct{}{}
		}
		a.evictCursor0 = 0
		a.evictCursor1 = 0
		a.evictCursor2 = 0
	} else if len(a.pendingResults) < a.trackedPendLen {
		a.evictCursor0 = 0
		a.evictCursor2 = 0
	}
	if a.evictCursor0 > len(a.resultOrder) {
		a.evictCursor0 = len(a.resultOrder)
	}
	if a.evictCursor1 > len(a.resultOrder) {
		a.evictCursor1 = len(a.resultOrder)
	}
	if a.evictCursor2 > len(a.resultOrder) {
		a.evictCursor2 = len(a.resultOrder)
	}
}

func (a *Agent) removeResultOrderAtLocked(i int) {
	id := a.resultOrder[i]
	delete(a.resultOrderSet, id)
	if i == 0 {
		a.resultOrder[0] = ""
		a.resultOrder = a.resultOrder[1:]
	} else {
		copy(a.resultOrder[i:], a.resultOrder[i+1:])
		a.resultOrder[len(a.resultOrder)-1] = ""
		a.resultOrder = a.resultOrder[:len(a.resultOrder)-1]
	}
	if a.evictCursor0 > i {
		a.evictCursor0--
	}
	if a.evictCursor1 > i {
		a.evictCursor1--
	}
	if a.evictCursor2 > i {
		a.evictCursor2--
	}
}

func (a *Agent) promoteResultOrderForLocked(instanceID string, incomingDurable bool) bool {
	capLimit := a.maxTrackedResults()
	a.syncResultOrderIndexLocked()
	if _, exists := a.resultOrderSet[instanceID]; exists {
		for i := len(a.resultOrder) - 1; i >= 0; i-- {
			if a.resultOrder[i] == instanceID {
				last := len(a.resultOrder) - 1
				if i != last {
					copy(a.resultOrder[i:], a.resultOrder[i+1:])
					a.resultOrder[last] = instanceID
					if a.evictCursor0 > i {
						a.evictCursor0--
					}
					if a.evictCursor1 > i {
						a.evictCursor1--
					}
					if a.evictCursor2 > i {
						a.evictCursor2--
					}
				}
				if a.evictCursor0 > last {
					a.evictCursor0 = last
				}
				if a.evictCursor1 > last {
					a.evictCursor1 = last
				}
				if a.evictCursor2 > last {
					a.evictCursor2 = last
				}
				return true
			}
		}
	}
	for len(a.resultOrder) >= capLimit {
		evicted := false
		for i := a.evictCursor0; i < len(a.resultOrder); i++ {
			id := a.resultOrder[i]
			if _, isPending := a.pendingResults[id]; isPending {
				continue
			}
			if lr := a.lastResults[id]; lr != nil && lr.durableRequired {
				continue
			}
			a.evictCursor0 = i
			a.removeResultOrderAtLocked(i)
			delete(a.lastResults, id)
			a.syncAmbiguousStopIDLocked(id)
			evicted = true
			break
		}
		if evicted {
			continue
		}
		a.evictCursor0 = len(a.resultOrder)
		for i := a.evictCursor1; i < len(a.resultOrder); i++ {
			id := a.resultOrder[i]
			pr := a.pendingResults[id]
			lr := a.lastResults[id]
			if (pr != nil && pr.durableRequired) || (lr != nil && lr.durableRequired) {
				continue
			}
			a.evictCursor1 = i
			a.removeResultOrderAtLocked(i)
			delete(a.pendingResults, id)
			delete(a.lastResults, id)
			a.syncAmbiguousStopIDLocked(id)
			evicted = true
			break
		}
		if evicted {
			continue
		}
		a.evictCursor1 = len(a.resultOrder)
		if incomingDurable {
			for i := a.evictCursor2; i < len(a.resultOrder); i++ {
				id := a.resultOrder[i]
				if _, isPending := a.pendingResults[id]; isPending {
					continue
				}
				if lr := a.lastResults[id]; lr != nil && lr.durableRequired {
					a.evictCursor2 = i
					a.removeResultOrderAtLocked(i)
					delete(a.lastResults, id)
					a.syncAmbiguousStopIDLocked(id)
					evicted = true
					break
				}
			}
			if !evicted {
				a.evictCursor2 = len(a.resultOrder)
			}
		}
		if !evicted {
			return false
		}
	}
	a.resultOrder = append(a.resultOrder, instanceID)
	a.resultOrderSet[instanceID] = struct{}{}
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
	a.syncAmbiguousStopIDLocked(instanceID)
	a.updateTrackedLensLocked()
}

func (a *Agent) recordResultForReplayOpts(ctx context.Context, instanceID string, fenceSeq uint64, res *tunnelv1.OperationResult, persistBeforeSend, wasPreempted, ambiguousStopErr, requireDurableStopAck bool) (recorded, persisted bool, err error) {
	return a.recordResultForReplayWithRun(ctx, instanceID, "", fenceSeq, res, persistBeforeSend, wasPreempted, ambiguousStopErr, requireDurableStopAck)
}

func batchSaveContext(leaderCtx context.Context, reqs []*durableCommitRequest) (context.Context, func()) {
	if len(reqs) == 0 {
		if leaderCtx != nil {
			return leaderCtx, func() {}
		}
		return context.Background(), func() {}
	}
	firstCtx := reqs[0].ctx
	allSame := true
	for i := 1; i < len(reqs); i++ {
		if reqs[i].ctx != firstCtx {
			allSame = false
			break
		}
	}
	if allSame {
		if firstCtx != nil {
			return firstCtx, func() {}
		}
		if leaderCtx != nil {
			return leaderCtx, func() {}
		}
		return context.Background(), func() {}
	}
	base := leaderCtx
	if base == nil {
		base = context.Background()
	}
	derived, cancel := context.WithCancel(base)
	var remaining atomic.Int64
	remaining.Store(int64(len(reqs)))
	stops := make([]func() bool, 0, len(reqs))
	for _, req := range reqs {
		if req.ctx == nil || req.ctx.Done() == nil {
			continue
		}
		stop := context.AfterFunc(req.ctx, func() {
			if remaining.Add(-1) == 0 {
				cancel()
			}
		})
		stops = append(stops, stop)
	}
	return derived, func() {
		for _, stop := range stops {
			stop()
		}
		cancel()
	}
}

func (a *Agent) saveSnapshotWithBodyLocked(ctx context.Context, snap ResultSnapshot, bodyJSON []byte) error {
	if len(bodyJSON) > 0 {
		if fast, ok := a.resultStore.(preEncodedResultStore); ok {
			return fast.savePreEncoded(ctx, snap, bodyJSON)
		}
	}
	return a.resultStore.Save(ctx, snap)
}

func (a *Agent) recordResultInMemoryLocked(instanceID, expectedRunOpID string, fenceSeq uint64, cp *tunnelv1.OperationResult, wasPreempted, ambiguousStopErr, requireDurableStopAck bool) (recorded, persisted bool) {
	opID := cp.GetOperationId()
	canPend := canReplaceOperatorResultForRun(a.pendingResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, true)
	if canPend && a.pendingResults[instanceID] == nil {
		canPend = canReplaceOperatorResultForRun(a.lastResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, false)
	}
	canLast := canReplaceOperatorResultForRun(a.lastResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, false) &&
		(a.pendingResults[instanceID] == nil || a.pendingResults[instanceID].res.GetOperationId() == opID || canPend)
	if !canPend && !canLast {
		return false, false
	}
	preserveDurable := false
	preservePendPersisted := false
	_, preserveStoreHasPending := a.storePendingIDs[instanceID]
	preserveLastPersisted := false
	if cur := a.pendingResults[instanceID]; cur != nil {
		preserveStoreHasPending = preserveStoreHasPending || cur.storeHasPending || cur.persisted
		if !ambiguousStopErr && cur.res != nil &&
			sameResult(cur.res, cp) {
			preserveDurable = preserveDurable || cur.durableRequired
			preservePendPersisted = cur.persisted
		}
	}
	if !ambiguousStopErr {
		if cur := a.lastResults[instanceID]; cur != nil && cur.res != nil &&
			sameResult(cur.res, cp) {
			preserveDurable = preserveDurable || cur.durableRequired
			preserveLastPersisted = cur.persisted
		}
	}
	if !a.promoteResultOrderForLocked(instanceID, preserveDurable) {
		return false, false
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
	a.syncAmbiguousStopIDLocked(instanceID)
	a.updateTrackedLensLocked()
	return canPend, preservePendPersisted
}

func (a *Agent) commitDurableSingleLocked(st *resultBatchState, req *durableCommitRequest) {
	if req.ctx != nil {
		if err := req.ctx.Err(); err != nil {
			req.err = err
			return
		}
	}
	flushGen := st.currentFlushGen()
	opID := req.res.GetOperationId()
	a.mu.Lock()
	canPend := canReplaceOperatorResultForRun(a.pendingResults[req.instanceID], opID, req.expectedRunOpID, req.fenceSeq, req.res, req.wasPreempted, true)
	if canPend && a.pendingResults[req.instanceID] == nil {
		canPend = canReplaceOperatorResultForRun(a.lastResults[req.instanceID], opID, req.expectedRunOpID, req.fenceSeq, req.res, req.wasPreempted, false)
	}
	if !canPend {
		a.mu.Unlock()
		return
	}
	candidate := &trackedOperatorResult{res: req.res, fenceSeq: req.fenceSeq, persisted: true, storeHasPending: true, durableRequired: true}
	snap, bodyJSON, berr := a.buildBoundedStoreSnapshotBatchEncodedLocked(map[string]*trackedOperatorResult{req.instanceID: candidate})
	a.mu.Unlock()
	if berr != nil {
		req.err = berr
		return
	}
	saveCtx := req.ctx
	if saveCtx == nil {
		saveCtx = a.leaderContext()
	}
	if serr := a.saveSnapshotWithBodyLocked(saveCtx, snap, bodyJSON); serr != nil {
		req.err = serr
		return
	}
	a.mu.Lock()
	a.putResultLocked(req.instanceID, candidate, true)
	drifted := a.reconcileSavedSnapshotLocked(snap, req.instanceID)
	a.mu.Unlock()
	if !drifted {
		st.clearDeliveredFlushIfClean(flushGen)
	} else {
		a.scheduleDeliveredFlushStoreHeld(st)
	}
	req.recorded = true
	req.persisted = true
}

func (a *Agent) commitDurableBatchLocked(st *resultBatchState, batch []*durableCommitRequest) {
	if len(batch) == 1 {
		a.commitDurableSingleLocked(st, batch[0])
		return
	}
	flushGen := st.currentFlushGen()
	activeReqs := make([]*durableCommitRequest, 0, len(batch))
	candidateSet := make(map[string]*trackedOperatorResult, len(batch))
	a.mu.Lock()
	for _, req := range batch {
		if req.ctx != nil && req.ctx.Err() != nil {
			req.err = req.ctx.Err()
			continue
		}
		opID := req.res.GetOperationId()
		canPend := canReplaceOperatorResultForRun(a.pendingResults[req.instanceID], opID, req.expectedRunOpID, req.fenceSeq, req.res, req.wasPreempted, true)
		if canPend && a.pendingResults[req.instanceID] == nil {
			canPend = canReplaceOperatorResultForRun(a.lastResults[req.instanceID], opID, req.expectedRunOpID, req.fenceSeq, req.res, req.wasPreempted, false)
		}
		if !canPend {
			continue
		}
		cand := &trackedOperatorResult{res: req.res, fenceSeq: req.fenceSeq, persisted: true, storeHasPending: true, durableRequired: true}
		activeReqs = append(activeReqs, req)
		candidateSet[req.instanceID] = cand
	}
	if len(activeReqs) == 0 {
		a.mu.Unlock()
		return
	}
	snap, bodyJSON, berr := a.buildBoundedStoreSnapshotBatchEncodedLocked(candidateSet)
	a.mu.Unlock()
	if berr != nil {
		if errors.Is(berr, ErrResultStoreQuotaExceeded) {
			for _, req := range activeReqs {
				a.commitDurableSingleLocked(st, req)
			}
			return
		}
		for _, req := range activeReqs {
			req.err = berr
		}
		return
	}
	saveCtx, stopSaveCtx := batchSaveContext(a.leaderContext(), activeReqs)
	defer stopSaveCtx()
	if serr := a.saveSnapshotWithBodyLocked(saveCtx, snap, bodyJSON); serr != nil {
		if errors.Is(serr, ErrResultStoreQuotaExceeded) {
			for _, req := range activeReqs {
				a.commitDurableSingleLocked(st, req)
			}
			return
		}
		for _, req := range activeReqs {
			req.err = serr
		}
		return
	}
	a.mu.Lock()
	for _, req := range activeReqs {
		a.putResultLocked(req.instanceID, candidateSet[req.instanceID], true)
	}
	drifted := a.reconcileSavedSnapshotLocked(snap, "")
	a.mu.Unlock()
	if !drifted {
		st.clearDeliveredFlushIfClean(flushGen)
	} else {
		a.scheduleDeliveredFlushStoreHeld(st)
	}
	for _, req := range activeReqs {
		req.recorded = true
		req.persisted = true
	}
}

func (a *Agent) runDurableCommitWorker(st *resultBatchState) {
	for {
		var (
			batch    []*durableCommitRequest
			deferred []*durableCommitRequest
			seenIDs  map[string]struct{}
		)
		st.commitMu.Lock()
		for _, req := range st.commitQueue {
			if req.canceled {
				continue
			}
			if req.ctx != nil && req.ctx.Err() != nil {
				req.pickedUp = true
				req.err = req.ctx.Err()
				close(req.done)
				continue
			}
			if len(batch) > 0 {
				if seenIDs == nil {
					seenIDs = map[string]struct{}{batch[0].instanceID: {}}
				}
				if _, dup := seenIDs[req.instanceID]; dup {
					deferred = append(deferred, req)
					continue
				}
				seenIDs[req.instanceID] = struct{}{}
			}
			req.pickedUp = true
			batch = append(batch, req)
		}
		st.commitQueue = deferred
		if len(batch) == 0 {
			if len(st.commitQueue) == 0 {
				st.commitRunning = false
				st.commitMu.Unlock()
				return
			}
			st.commitMu.Unlock()
			continue
		}
		st.commitMu.Unlock()

		a.storeMu.Lock()
		if a.resultStore == nil {
			a.mu.Lock()
			for _, req := range batch {
				req.recorded, req.persisted = a.recordResultInMemoryLocked(
					req.instanceID, req.expectedRunOpID, req.fenceSeq, req.res,
					req.wasPreempted, req.ambiguousStopErr, req.requireDurableStopAck,
				)
			}
			a.mu.Unlock()
		} else {
			a.commitDurableBatchLocked(st, batch)
		}
		a.storeMu.Unlock()

		for _, req := range batch {
			close(req.done)
		}
	}
}

func (a *Agent) recordResultForReplayWithRun(ctx context.Context, instanceID, expectedRunOpID string, fenceSeq uint64, res *tunnelv1.OperationResult, persistBeforeSend, wasPreempted, ambiguousStopErr, requireDurableStopAck bool) (recorded, persisted bool, err error) {
	if instanceID == "" || res == nil || res.GetOperationId() == "" {
		return false, false, nil
	}
	cp := cloneOperationResult(res)
	if persistBeforeSend && a.hasResultStore() {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return false, false, err
			}
		}
		st := a.batchState()
		req := &durableCommitRequest{
			ctx:                   ctx,
			instanceID:            instanceID,
			expectedRunOpID:       expectedRunOpID,
			fenceSeq:              fenceSeq,
			res:                   cp,
			wasPreempted:          wasPreempted,
			ambiguousStopErr:      ambiguousStopErr,
			requireDurableStopAck: requireDurableStopAck,
			done:                  make(chan struct{}),
		}
		st.commitMu.Lock()
		st.commitQueue = append(st.commitQueue, req)
		if !st.commitRunning {
			st.commitRunning = true
			go a.runDurableCommitWorker(st)
		}
		st.commitMu.Unlock()
		waitCtx := ctx
		if waitCtx == nil {
			waitCtx = context.Background()
		}
		select {
		case <-req.done:
			return req.recorded, req.persisted, req.err
		case <-waitCtx.Done():
			st.cancelPendingRequest(req)
			return false, false, waitCtx.Err()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, pers := a.recordResultInMemoryLocked(instanceID, expectedRunOpID, fenceSeq, cp, wasPreempted, ambiguousStopErr, requireDurableStopAck)
	return rec, pers, nil
}

func (a *Agent) persistPromotedDurableStopsIndividually(ctx, lctx context.Context, items []settledStopPromo) {
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		okRes := &tunnelv1.OperationResult{
			OperationId:        item.opID,
			Ok:                 true,
			MigrationId:        item.migID,
			MigrationLeaseRole: item.migRole,
			MigrationFenceSeq:  item.migFenceSeq,
		}
		if _, _, err := a.recordResultForReplayOpts(lctx, item.instanceID, item.fenceSeq, okRes, true, false, false, true); err != nil {
			a.logger.Warn("persist promoted durable operator stop result failed; keeping pending until next reconcile",
				"instance_id", item.instanceID, "operation_id", item.opID, "error", err)
		}
	}
}

func (a *Agent) recordPromotedDurableStopsBatch(ctx context.Context, items []settledStopPromo) {
	if len(items) == 0 {
		return
	}
	if len(items) == 1 {
		a.persistPromotedDurableStopsIndividually(ctx, a.leaderContext(), items)
		return
	}
	lctx := a.leaderContext()
	if ctx.Err() != nil || lctx.Err() != nil {
		return
	}
	a.storeMu.Lock()
	if a.resultStore == nil {
		a.storeMu.Unlock()
		return
	}
	a.mu.Lock()
	candidateIDs := make([]string, 0, len(items))
	candidateSet := make(map[string]*trackedOperatorResult, len(items))
	for _, item := range items {
		if item.instanceID == "" || item.opID == "" {
			continue
		}
		okRes := &tunnelv1.OperationResult{
			OperationId:        item.opID,
			Ok:                 true,
			MigrationId:        item.migID,
			MigrationLeaseRole: item.migRole,
			MigrationFenceSeq:  item.migFenceSeq,
		}
		canPend := canReplaceOperatorResultForRun(a.pendingResults[item.instanceID], item.opID, "", item.fenceSeq, okRes, false, true)
		if canPend && a.pendingResults[item.instanceID] == nil {
			canPend = canReplaceOperatorResultForRun(a.lastResults[item.instanceID], item.opID, "", item.fenceSeq, okRes, false, false)
		}
		if !canPend {
			continue
		}
		cand := &trackedOperatorResult{
			res:                   okRes,
			fenceSeq:              item.fenceSeq,
			persisted:             true,
			storeHasPending:       true,
			durableRequired:       true,
			requireDurableStopAck: true,
		}
		if _, dup := candidateSet[item.instanceID]; !dup {
			candidateIDs = append(candidateIDs, item.instanceID)
		}
		candidateSet[item.instanceID] = cand
	}
	if len(candidateIDs) == 0 {
		a.mu.Unlock()
		a.storeMu.Unlock()
		return
	}
	st := a.batchState()
	flushGen := st.currentFlushGen()
	snap, bodyJSON, berr := a.buildBoundedStoreSnapshotBatchEncodedLocked(candidateSet)
	a.mu.Unlock()
	if berr != nil {
		a.storeMu.Unlock()
		if errors.Is(berr, ErrResultStoreQuotaExceeded) {
			a.persistPromotedDurableStopsIndividually(ctx, lctx, items)
			return
		}
		a.logger.Warn("build batched durable operator stop snapshot failed; keeping pending until next reconcile", "count", len(candidateIDs), "error", berr)
		return
	}
	if serr := a.saveSnapshotWithBodyLocked(lctx, snap, bodyJSON); serr != nil {
		a.storeMu.Unlock()
		if errors.Is(serr, ErrResultStoreQuotaExceeded) {
			a.persistPromotedDurableStopsIndividually(ctx, lctx, items)
			return
		}
		a.logger.Warn("persist batched durable operator stop results failed; keeping pending until next reconcile", "count", len(candidateIDs), "error", serr)
		return
	}
	a.mu.Lock()
	for _, id := range candidateIDs {
		a.putResultLocked(id, candidateSet[id], true)
	}
	drifted := a.reconcileSavedSnapshotLocked(snap, "")
	a.mu.Unlock()
	if !drifted {
		st.clearDeliveredFlushIfClean(flushGen)
	} else {
		_ = a.convergeStoreLocked(lctx)
	}
	a.storeMu.Unlock()
}

func (a *Agent) buildBoundedStoreSnapshotLocked(candidateID string, candidate *trackedOperatorResult) (ResultSnapshot, error) {
	if candidateID != "" && candidate != nil {
		return a.buildBoundedStoreSnapshotBatchLocked(map[string]*trackedOperatorResult{candidateID: candidate})
	}
	return a.buildBoundedStoreSnapshotBatchLocked(nil)
}

func (a *Agent) buildBoundedStoreSnapshotBatchLocked(candidates map[string]*trackedOperatorResult) (ResultSnapshot, error) {
	snap, _, err := a.buildBoundedStoreSnapshotBatchEncodedLocked(candidates)
	return snap, err
}

func (a *Agent) buildBoundedStoreSnapshotBatchEncodedLocked(candidates map[string]*trackedOperatorResult) (ResultSnapshot, []byte, error) {
	snap := ResultSnapshot{
		Pending: make(map[string]StoredOperatorResult, len(candidates)),
		Last:    map[string]StoredOperatorResult{},
	}

	addPending := func(id string, tr *trackedOperatorResult) {
		if id == "" || tr == nil || tr.res == nil || tr.res.GetOperationId() == "" {
			return
		}
		snap.Pending[id] = toStoredOperatorResult(tr.res, tr.fenceSeq, tr.durableRequired)
	}

	for id, pr := range a.pendingResults {
		if pr == nil || !pr.durableRequired || pr.ambiguousStopErr {
			continue
		}
		if _, overridden := candidates[id]; overridden {
			continue
		}
		addPending(id, pr)
	}
	for id, cand := range candidates {
		addPending(id, cand)
	}
	capLimit := a.maxTrackedResults()
	if len(snap.Pending) > capLimit {
		return ResultSnapshot{}, nil, fmt.Errorf("%w: durable pending results count %d exceeds tracked cap %d",
			ErrResultStoreQuotaExceeded, len(snap.Pending), capLimit)
	}
	const (
		estEpoch         = int64(1 << 60)
		estFenceID       = "00000000000000000000000000000000"
		estEnvelopeBytes = 75
	)
	curSize := estEnvelopeBytes
	if len(snap.Pending) > 0 {
		curSize += 13
		for id, st := range snap.Pending {
			curSize += storedOperatorResultEntryJSONBytes(id, st)
		}
		if curSize > maxResultStorePayloadBytes {
			baseRaw, err := marshalResultSnapshot(estEpoch, estFenceID, snap)
			if err != nil {
				return ResultSnapshot{}, nil, err
			}
			if len(baseRaw) > maxResultStorePayloadBytes {
				return ResultSnapshot{}, nil, fmt.Errorf("%w: durable pending results %d bytes > %d",
					ErrResultStoreQuotaExceeded, len(baseRaw), maxResultStorePayloadBytes)
			}
			curSize = len(baseRaw)
		}
	}
	var (
		addedLast    []string
		addedNDPend  []string
		hasLastField bool
		hasPendField = len(snap.Pending) > 0
	)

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
		estDelta := storedOperatorResultEntryJSONBytes(id, st)
		if !hasLastField {
			estDelta += 18
		}
		if curSize+estDelta > maxResultStorePayloadBytes {
			break
		}
		snap.Last[id] = st
		addedLast = append(addedLast, id)
		hasLastField = true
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
		estDelta := storedOperatorResultEntryJSONBytes(id, st)
		if !hasPendField {
			estDelta += 14
		}
		if curSize+estDelta > maxResultStorePayloadBytes {
			break
		}
		snap.Pending[id] = st
		addedNDPend = append(addedNDPend, id)
		hasPendField = true
		curSize += estDelta
	}

	var bodyJSON []byte
	for {
		var merr error
		bodyJSON, merr = json.Marshal(snap)
		if merr != nil {
			return ResultSnapshot{}, nil, merr
		}
		exactLen := estEnvelopeBytes
		if len(bodyJSON) > 2 {
			exactLen = estEnvelopeBytes + len(bodyJSON) - 1
		}
		if exactLen <= maxResultStorePayloadBytes {
			break
		}
		excess := exactLen - maxResultStorePayloadBytes
		trimmed := false
		for len(addedNDPend) > 0 && excess > 0 {
			id := addedNDPend[len(addedNDPend)-1]
			addedNDPend = addedNDPend[:len(addedNDPend)-1]
			if st, ok := snap.Pending[id]; ok && !st.Durable {
				excess -= storedOperatorResultEntryJSONBytes(id, st)
				delete(snap.Pending, id)
				trimmed = true
			}
		}
		if trimmed {
			continue
		}
		for len(addedLast) > 0 && excess > 0 {
			id := addedLast[len(addedLast)-1]
			addedLast = addedLast[:len(addedLast)-1]
			if st, ok := snap.Last[id]; ok {
				excess -= storedOperatorResultEntryJSONBytes(id, st)
				delete(snap.Last, id)
				trimmed = true
			}
		}
		if !trimmed {
			return ResultSnapshot{}, nil, fmt.Errorf("%w: %d bytes > %d",
				ErrResultStoreQuotaExceeded, exactLen, maxResultStorePayloadBytes)
		}
	}
	return snap, bodyJSON, nil
}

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
			!sameStoredResult(saved, cur.res) {
			drifted = true
		}
	}
	for id, pr := range a.pendingResults {
		if pr == nil || pr.res == nil {
			continue
		}
		st, ok := snap.Pending[id]
		pr.storeHasPending = ok
		pr.persisted = ok && sameStoredResult(st, pr.res)
	}
	for id, lr := range a.lastResults {
		if lr == nil || lr.res == nil {
			continue
		}
		stLast, okLast := snap.Last[id]
		inLast := okLast && sameStoredResult(stLast, lr.res)
		stPend, okPend := snap.Pending[id]
		inPend := okPend && sameStoredResult(stPend, lr.res)
		lr.persisted = inLast || inPend
	}
	return drifted
}

func isPermanentFlushError(err error) bool {
	return errors.Is(err, ErrResultStoreFenced) ||
		errors.Is(err, ErrResultStoreQuotaExceeded) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		apierrors.IsForbidden(err) ||
		apierrors.IsUnauthorized(err) ||
		apierrors.IsInvalid(err) ||
		apierrors.IsBadRequest(err)
}

func (a *Agent) convergeStoreLocked(ctx context.Context) error {
	if a.resultStore == nil {
		return nil
	}
	st := a.batchState()
	for iter := 0; iter < 4; iter++ {
		flushGen := st.currentFlushGen()
		a.mu.Lock()
		snap, bodyJSON, berr := a.buildBoundedStoreSnapshotBatchEncodedLocked(nil)
		a.mu.Unlock()
		if berr != nil {
			a.logger.Warn("build bounded operator result snapshot failed", "error", berr)
			return berr
		}
		if err := a.saveSnapshotWithBodyLocked(ctx, snap, bodyJSON); err != nil {
			a.logger.Warn("persist pending operator results failed", "error", err)
			return err
		}
		a.mu.Lock()
		drifted := a.reconcileSavedSnapshotLocked(snap, "")
		a.mu.Unlock()
		if !drifted {
			st.clearDeliveredFlushIfClean(flushGen)
			return nil
		}
	}
	return errStoreConvergenceDrifted
}

func (a *Agent) persistPendingWithErr(ctx context.Context) error {
	a.storeMu.Lock()
	defer a.storeMu.Unlock()
	return a.convergeStoreLocked(ctx)
}

func (a *Agent) persistPendingBestEffort(ctx context.Context) {
	_ = a.persistPendingWithErr(ctx)
}

func (a *Agent) scheduleDeliveredFlush() {
	if !a.hasResultStore() {
		return
	}
	a.scheduleDeliveredFlushStoreHeld(a.batchState())
}

func (a *Agent) scheduleDeliveredFlushStoreHeld(st *resultBatchState) {
	lctx := a.leaderContext()
	if lctx.Err() != nil {
		return
	}
	delay := st.deliveredFlushDelay()
	st.flushMu.Lock()
	st.deliveredFlushGen++
	st.deliveredFlushDirty = true
	st.flushConsecutiveErrs = 0
	st.deliveredBgExhausted = false
	if lctx.Done() != nil && st.watchedLeaderCtx != lctx {
		if st.stopLeaderWatch != nil {
			st.stopLeaderWatch()
		}
		st.watchedLeaderCtx = lctx
		st.stopLeaderWatch = context.AfterFunc(lctx, st.stopDeliveredFlushTimer)
	}
	if st.deliveredFlushTimer == nil && !st.deliveredFlushActive {
		st.deliveredFlushTimer = time.AfterFunc(delay, a.runCoalescedDeliveredFlush)
	}
	st.flushMu.Unlock()
}

func (a *Agent) runCoalescedDeliveredFlush() {
	st := a.batchState()
	st.flushMu.Lock()
	st.deliveredFlushTimer = nil
	if !st.deliveredFlushDirty || st.deliveredFlushActive || st.deliveredBgExhausted {
		st.flushMu.Unlock()
		return
	}
	startGen := st.deliveredFlushGen
	st.deliveredFlushActive = true
	done := make(chan struct{})
	st.deliveredFlushDone = done
	st.flushMu.Unlock()

	lctx := a.leaderContext()
	var flushErr error
	defer func() {
		hasStore := a.hasResultStore()
		lctxErr := lctx.Err()
		baseDelay := st.deliveredFlushDelay()
		shouldWarnExhausted := false
		st.flushMu.Lock()
		st.deliveredFlushActive = false
		close(done)
		st.deliveredFlushDone = nil
		if isPermanentFlushError(flushErr) || lctxErr != nil || !hasStore {
			st.deliveredFlushDirty = false
			st.flushConsecutiveErrs = 0
			st.deliveredBgExhausted = false
		} else if st.deliveredFlushDirty && st.deliveredFlushTimer == nil {
			if flushErr != nil {
				if st.deliveredFlushGen == startGen {
					st.flushConsecutiveErrs++
				} else {
					st.flushConsecutiveErrs = 0
					st.deliveredBgExhausted = false
				}
				if st.flushConsecutiveErrs >= maxDeliveredBackgroundFlushAttempts {
					st.deliveredBgExhausted = true
					shouldWarnExhausted = true
				} else {
					shift := min(st.flushConsecutiveErrs, 4)
					nextDelay := min(baseDelay<<shift, maxCoalescedFlushBackoff)
					st.deliveredFlushTimer = time.AfterFunc(nextDelay, a.runCoalescedDeliveredFlush)
				}
			} else {
				st.flushConsecutiveErrs = 0
				st.deliveredBgExhausted = false
				st.deliveredFlushTimer = time.AfterFunc(baseDelay, a.runCoalescedDeliveredFlush)
			}
		}
		st.flushMu.Unlock()
		if shouldWarnExhausted && a.logger != nil {
			a.logger.WarnContext(lctx, "pausing background delivered result flush retries after consecutive failures; will resume on next mutation or shutdown flush",
				"attempts", maxDeliveredBackgroundFlushAttempts, "error", flushErr)
		}
	}()

	if lctx.Err() != nil {
		flushErr = lctx.Err()
		return
	}
	flushErr = a.persistPendingWithErr(lctx)
}

func (a *Agent) FlushDeliveredResults(ctx context.Context) {
	if ctx == nil {
		ctx = a.leaderContext()
	}
	flushCtx := ctx
	var cancel context.CancelFunc
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > maxDeliveredFlushRetryWait {
		flushCtx, cancel = context.WithTimeout(ctx, maxDeliveredFlushRetryWait)
		defer cancel()
	}
	st := a.batchState()
	attempts := 0
	backoff := 10 * time.Millisecond
	for {
		hasStore := a.hasResultStore()
		st.flushMu.Lock()
		if st.deliveredFlushTimer != nil {
			st.deliveredFlushTimer.Stop()
			st.deliveredFlushTimer = nil
		}
		if st.deliveredFlushActive {
			waitCh := st.deliveredFlushDone
			st.flushMu.Unlock()
			select {
			case <-waitCh:
			case <-flushCtx.Done():
				return
			}
			continue
		}
		if !st.deliveredFlushDirty {
			st.flushMu.Unlock()
			return
		}
		if flushCtx.Err() != nil || !hasStore {
			st.deliveredFlushDirty = false
			st.flushMu.Unlock()
			return
		}
		startGen := st.deliveredFlushGen
		st.deliveredFlushActive = true
		done := make(chan struct{})
		st.deliveredFlushDone = done
		st.flushMu.Unlock()

		flushErr := a.persistPendingWithErr(flushCtx)
		attempts++

		st.flushMu.Lock()
		st.deliveredFlushActive = false
		close(done)
		st.deliveredFlushDone = nil
		if flushErr != nil && (isPermanentFlushError(flushErr) || (attempts >= maxDeliveredFlushAttempts && st.deliveredFlushGen == startGen)) {
			st.deliveredFlushDirty = false
		}
		stillDirty := st.deliveredFlushDirty
		st.flushMu.Unlock()
		if !stillDirty || flushCtx.Err() != nil {
			return
		}
		if flushErr != nil {
			if isPermanentFlushError(flushErr) || attempts >= maxDeliveredFlushAttempts {
				return
			}
			t := time.NewTimer(backoff)
			select {
			case <-t.C:
			case <-flushCtx.Done():
				t.Stop()
				return
			}
			backoff = min(backoff*2, 100*time.Millisecond)
		}
	}
}

func (a *Agent) Close() {
	a.Wait()
	a.batchState().stopDeliveredFlushTimer()
}

func (a *Agent) markResultDeliveredCoalesced(instanceID string, res *tunnelv1.OperationResult) {
	if a.markResultDeliveredInMemory(instanceID, res) {
		a.scheduleDeliveredFlush()
	}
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
	if !sameResult(cur.res, res) {
		return false
	}
	needFlush := cur.persisted || cur.storeHasPending
	delete(a.pendingResults, instanceID)
	a.evictCursor0 = 0
	a.evictCursor2 = 0
	a.syncAmbiguousStopIDLocked(instanceID)
	a.updateTrackedLensLocked()
	return needFlush
}

func (a *Agent) markResultDelivered(instanceID string, res *tunnelv1.OperationResult) {
	if a.markResultDeliveredInMemory(instanceID, res) {
		a.persistPendingBestEffort(a.leaderContext())
	}
}

type replayPlanEntry struct {
	instanceID  string
	fromPending bool
}

func (a *Agent) peekFirstReplayItem(includeLast bool) (operatorReplayItem, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pendingResults) == 0 && (!includeLast || len(a.lastResults) == 0) {
		return operatorReplayItem{}, false
	}
	var (
		minDurPend   string
		minOtherPend string
	)
	for id, pr := range a.pendingResults {
		if pr == nil || pr.res == nil || pr.ambiguousStopErr {
			continue
		}
		if pr.durableRequired {
			if minDurPend == "" || id < minDurPend {
				minDurPend = id
			}
		} else if minDurPend == "" && (minOtherPend == "" || id < minOtherPend) {
			minOtherPend = id
		}
	}
	if minDurPend != "" {
		return operatorReplayItem{instanceID: minDurPend, res: cloneOperationResult(a.pendingResults[minDurPend].res)}, true
	}
	var (
		minDurLast   string
		minOtherLast string
	)
	if includeLast {
		for id, lr := range a.lastResults {
			if lr == nil || lr.res == nil || lr.ambiguousStopErr {
				continue
			}
			if _, inPend := a.pendingResults[id]; inPend {
				continue
			}
			if lr.durableRequired {
				if minDurLast == "" || id < minDurLast {
					minDurLast = id
				}
			} else if minDurLast == "" && minOtherPend == "" && (minOtherLast == "" || id < minOtherLast) {
				minOtherLast = id
			}
		}
	}
	if minDurLast != "" {
		return operatorReplayItem{instanceID: minDurLast, res: cloneOperationResult(a.lastResults[minDurLast].res)}, true
	}
	if minOtherPend != "" {
		return operatorReplayItem{instanceID: minOtherPend, res: cloneOperationResult(a.pendingResults[minOtherPend].res)}, true
	}
	if includeLast && minOtherLast != "" {
		return operatorReplayItem{instanceID: minOtherLast, res: cloneOperationResult(a.lastResults[minOtherLast].res)}, true
	}
	return operatorReplayItem{}, false
}

func (a *Agent) snapshotReplayPlanAfter(includeLast bool, skipID string, skipRes *tunnelv1.OperationResult) []replayPlanEntry {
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
		if id == skipID && skipRes != nil && sameResult(pr.res, skipRes) {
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
			if id == skipID && skipRes != nil && sameResult(lr.res, skipRes) {
				continue
			}
			if lr.durableRequired {
				durableLastIDs = append(durableLastIDs, id)
			} else {
				otherLastIDs = append(otherLastIDs, id)
			}
		}
	}
	total := safeAllocCap(a.maxTrackedResults(), len(durablePendIDs), len(durableLastIDs), len(otherPendIDs), len(otherLastIDs))
	if total == 0 {
		return nil
	}
	sort.Strings(durablePendIDs)
	sort.Strings(durableLastIDs)
	sort.Strings(otherPendIDs)
	sort.Strings(otherLastIDs)
	out := make([]replayPlanEntry, 0, total)
	appendPlan := func(ids []string, fromPending bool) {
		for _, id := range ids {
			out = append(out, replayPlanEntry{instanceID: id, fromPending: fromPending})
		}
	}
	appendPlan(durablePendIDs, true)
	appendPlan(durableLastIDs, false)
	appendPlan(otherPendIDs, true)
	appendPlan(otherLastIDs, false)
	return out
}

func (a *Agent) cloneReplayEntryWithSender(instanceID string, fromPending bool, skipID string, skipRes *tunnelv1.OperationResult) (*tunnelv1.OperationResult, Sender) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sender == nil {
		return nil, nil
	}
	var tr *trackedOperatorResult
	if fromPending {
		tr = a.pendingResults[instanceID]
	} else {
		if _, inPend := a.pendingResults[instanceID]; inPend {
			return nil, a.sender
		}
		tr = a.lastResults[instanceID]
	}
	if tr == nil || tr.res == nil || tr.ambiguousStopErr {
		return nil, a.sender
	}
	if instanceID == skipID && skipRes != nil && sameResult(tr.res, skipRes) {
		return nil, a.sender
	}
	return cloneOperationResult(tr.res), a.sender
}

func (a *Agent) sendToSender(parent context.Context, s Sender, msg *tunnelv1.AgentMessage) error {
	if err := parent.Err(); err != nil {
		return err
	}
	if s == nil {
		return errors.New("operator sender is not connected")
	}
	ctx := parent
	if deadline, ok := parent.Deadline(); !ok || time.Until(deadline) > 10*time.Second {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, 10*time.Second)
		defer cancel()
	}
	if err := s.Send(ctx, msg); err != nil {
		a.logger.Debug("message not delivered; reconcile/replay will catch up", "error", err)
		return err
	}
	return nil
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
	replayCap := safeAllocCap(a.maxTrackedResults(), len(durablePendIDs), len(durableLastIDs), len(otherPendIDs), len(otherLastIDs))
	out := make([]operatorReplayItem, 0, replayCap)
	appendFrom := func(ids []string, src map[string]*trackedOperatorResult) {
		for _, id := range ids {
			if tr := src[id]; tr != nil && tr.res != nil {
				out = append(out, operatorReplayItem{instanceID: id, res: cloneOperationResult(tr.res)})
			}
		}
	}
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
	return a.sendToSender(parent, s, msg)
}
