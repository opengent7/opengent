package nodeagent

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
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
	if err := t.ensureV2BootstrappedLocked(); err != nil {
		return err
	}
	prevRec := t.instances[instanceID].clone()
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
	if pathRestored, err := t.persistDeltaLocked(walDeltaFrame{
		Ops: []walDeltaOp{t.buildRecordDeltaOpLocked(instanceID, rec, mut)},
	}, true); err != nil {
		if pathRestored {
			t.rollbackRecordMutationLocked(instanceID, prevRec, mut)
		}
		return err
	}
	t.bumpInstanceMutGenLocked(instanceID)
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
		return curAtt > exAtt
	}
	highFence := max(rec.MaxFenceSeq, existing.FenceSeq)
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
		if _, hasTomb := t.deletedTombstones[instanceID]; hasTomb && res.GetErrorCode() == provider.CodeStaleStop {
			return nil
		}
	}
	if err := t.ensureV2BootstrappedLocked(); err != nil {
		return err
	}
	prevRec := t.instances[instanceID].clone()
	rec, mut, err := t.ensureRecordLocked(instanceID)
	if err != nil {
		return err
	}
	if res.GetErrorCode() == provider.CodeStopNotDispatched {
		if !rec.DataDispatched {
			rec.Deleted = false
		}
	} else if mut.created {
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
	if pathRestored, err := t.persistDeltaLocked(walDeltaFrame{
		Ops: []walDeltaOp{t.buildRecordDeltaOpLocked(instanceID, rec, mut)},
	}, true); err != nil {
		if pathRestored {
			t.rollbackRecordMutationLocked(instanceID, prevRec, mut)
		}
		return err
	}
	t.bumpInstanceMutGenLocked(instanceID)
	return nil
}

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
	if rec.LastEnsureOpBase != "" && !rec.RetiredEnsureOps[rec.LastEnsureOpBase] {
		if expectedRunOpID != "" && rec.LastEnsureOpBase != expectedRunOpID {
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
	t.bumpInstanceMutGenLocked(instanceID)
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
	if err := t.ensureV2BootstrappedLocked(); err != nil {
		return
	}
	prevTok, prevTokOp := rec.LastContainerToken, rec.LastContainerTokenOp
	rec.LastContainerToken = token
	rec.LastContainerTokenOp = base
	if _, perr := t.persistDeltaLocked(walDeltaFrame{
		Ops: []walDeltaOp{{
			InstanceID:        instanceID,
			SetRuntimeToken:   token,
			SetRuntimeTokenOp: base,
		}},
	}, false); perr != nil {
		rec.LastContainerToken = prevTok
		rec.LastContainerTokenOp = prevTokOp
		if errors.Is(perr, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = perr
		}
		return
	}
	t.bumpInstanceMutGenLocked(instanceID)
}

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
	if err := t.ensureV2BootstrappedLocked(); err != nil {
		return false
	}
	prevRec := rec.clone()
	if rec.LastEnsureOpBase != "" {
		retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
		rec.LastEnsureOpBase = ""
	}
	rec.LastContainerToken = ""
	rec.LastContainerTokenOp = ""
	rec.PendingStopOpID = ""
	rec.PriorPendingStopOpIDs = nil
	rec.PendingStopTokens = nil
	rec.PendingStopFences = nil
	rec.PendingStopMeta = nil
	if _, perr := t.persistDeltaLocked(walDeltaFrame{
		Ops: []walDeltaOp{{
			InstanceID: instanceID,
			Record:     rec,
		}},
	}, false); perr != nil {
		t.instances[instanceID] = prevRec
		if errors.Is(perr, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = perr
		}
		return false
	}
	t.bumpInstanceMutGenLocked(instanceID)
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

func (t *opTracker) unusedDataGrant(e *tunnelv1.EnsureInstance) bool {
	if !e.GetAllowCreateData() {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return false
	}
	rec := t.instances[e.GetInstanceId()].clone()
	if rec == nil {
		if _, deleted := t.deletedTombstones[e.GetInstanceId()]; deleted {
			return false
		}
		rec = &instanceOpRecord{}
	}
	var grant bool
	return bindDataAuthorization(rec, e, &grant) == nil && grant
}

func bindDataAuthorization(rec *instanceOpRecord, e *tunnelv1.EnsureInstance, grant *bool) error {
	if e == nil || e.AllowCreateData == nil {
		if rec.DataDispatched || e.GetDataGeneration() != 0 || e.GetDataOwnerOpId() != "" {
			return provider.ErrDataAuthorization
		}
		return nil
	}
	*grant = false
	base, attempt, valid := parseOpAttempt(e.GetOperationId())
	owner, generation := e.GetDataOwnerOpId(), e.GetDataGeneration()
	if !valid || attempt > math.MaxInt32 || base+"."+strconv.FormatInt(attempt, 10) != e.GetOperationId() ||
		!ids.Valid(ids.Operation, base) || !ids.Valid(ids.Operation, owner) || e.GetFenceSeq() == 0 ||
		generation < 0 || e.GetEphemeral() || e.GetTenantId() == "" ||
		(e.GetAllowCreateData() && (owner != base || e.GetInPlaceIdentityRepair())) {
		return provider.ErrDataAuthorization
	}
	if rec.DataDispatched {
		if generation < rec.DataGeneration || rec.DataTenantID != e.GetTenantId() ||
			(rec.Deleted && generation <= rec.DataGeneration) {
			return provider.ErrDataAuthorization
		}
		if generation == rec.DataGeneration {
			if owner != rec.DataOwnerOpID {
				return provider.ErrDataAuthorization
			}
			return nil
		}
		if e.GetFenceSeq() <= rec.MaxFenceSeq || e.GetInPlaceIdentityRepair() {
			return provider.ErrDataAuthorization
		}
		if rec.PendingResult != nil && rec.PendingResult.DataVerified {
			rec.PendingResult = nil
		}
		if rec.LastResult != nil && rec.LastResult.DataVerified {
			rec.LastResult = nil
		}
	}
	rec.DataGeneration = generation
	rec.DataOwnerOpID = owner
	rec.DataTenantID = e.GetTenantId()
	rec.DataDispatched = true
	rec.DataVerified = false
	*grant = e.GetAllowCreateData()
	return nil
}

func (t *opTracker) beginWithMeta(instanceID, kind, opID, expectedRunOpID string, fenceSeq uint64, targetToken string, markInFlight bool, ensure *tunnelv1.EnsureInstance, grant *bool, meta migrationResultMeta) error {
	if instanceID == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return fmt.Errorf("node op state is corrupted (corrupt file preserved): %w", t.corruptErr)
	}
	if err := t.ensureV2BootstrappedLocked(); err != nil {
		return err
	}
	prevRec := t.instances[instanceID].clone()
	rec, mut, err := t.ensureRecordLocked(instanceID)
	if err != nil {
		return err
	}
	if kind == "ensure" {
		if err := bindDataAuthorization(rec, ensure, grant); err != nil {
			t.rollbackRecordMutationLocked(instanceID, prevRec, mut)
			return err
		}
	}
	authoritativeNewer := fenceSeq > 0 && fenceSeq > rec.MaxFenceSeq
	if authoritativeNewer {
		rec.MaxFenceSeq = fenceSeq
	}
	recordMaxAttemptLocked(rec, opID)
	advanceLastOpBaseLocked(rec, opID, authoritativeNewer)
	switch kind {
	case "stop":
		rec.Deleted = false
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
		if opID != "" {
			pushPendingStopLocked(rec, opID, targetToken, fenceSeq, meta)
		}
	case "ensure":
		rec.Deleted = false
		rec.LastStoppedOpID = ""
		rec.LastStoppedToken = ""
		rec.PendingStopOpID = ""
		rec.PriorPendingStopOpIDs = nil
		rec.PendingStopTokens = nil
		rec.PendingStopFences = nil
		rec.PendingStopMeta = nil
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
		rec.PendingStopMeta = nil
	}
	if pathRestored, err := t.persistDeltaLocked(walDeltaFrame{
		Ops: []walDeltaOp{t.buildRecordDeltaOpLocked(instanceID, rec, mut)},
	}, true); err != nil {
		if pathRestored {
			t.rollbackRecordMutationLocked(instanceID, prevRec, mut)
		}
		return err
	}
	t.bumpInstanceMutGenLocked(instanceID)
	if markInFlight {
		if t.inFlightStops == nil {
			t.inFlightStops = map[string]string{}
		}
		t.inFlightStops[instanceID] = opID
	}
	return nil
}

func (t *opTracker) record(instanceID, kind, opID string, fenceSeq uint64, res *tunnelv1.OperationResult) error {
	return t.recordWithToken(instanceID, kind, opID, fenceSeq, res, "")
}

func (t *opTracker) recordWithToken(instanceID, kind, opID string, fenceSeq uint64, res *tunnelv1.OperationResult, runtimeToken string) error {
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
	if err := t.ensureV2BootstrappedLocked(); err != nil {
		return err
	}
	prevRec := t.instances[instanceID].clone()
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
		if kind == "ensure" && res.GetDataVerified() && rec.DataDispatched &&
			res.GetDataGeneration() == rec.DataGeneration && res.GetDataOwnerOpId() == rec.DataOwnerOpID {
			rec.DataVerified = true
		}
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
			rec.PendingStopMeta = nil
			if base := opBaseOf(opID); base != "" {
				rec.LastEnsureOpBase = base
				if runtimeToken != "" {
					rec.LastContainerToken = runtimeToken
					rec.LastContainerTokenOp = base
				}
			}
		case "delete":
			rec.Deleted = true
			rec.LastStoppedOpID = ""
			rec.LastStoppedToken = ""
			rec.PendingStopOpID = ""
			rec.PriorPendingStopOpIDs = nil
			rec.PendingStopTokens = nil
			rec.PendingStopFences = nil
			rec.PendingStopMeta = nil
			rec.LastContainerToken = ""
			rec.LastContainerTokenOp = ""
			if rec.LastEnsureOpBase != "" {
				if opBaseOf(opID) != rec.LastEnsureOpBase {
					retireEnsureOpLocked(rec, rec.LastEnsureOpBase)
				}
				rec.LastEnsureOpBase = ""
			}
		}
	} else if isDefRejection {
		recordRejectedStopLocked(rec, opID, sr)
	} else if kind == "stop" && opID != "" && (sr.MigrationID != "" || sr.MigrationLeaseRole != 0 || sr.MigrationFenceSeq != 0) {
		if rec.PendingStopMeta == nil {
			rec.PendingStopMeta = map[string]storedMigrationMeta{}
		}
		rec.PendingStopMeta[opID] = storedMigrationMeta{
			MigrationID:        sr.MigrationID,
			MigrationLeaseRole: sr.MigrationLeaseRole,
			MigrationFenceSeq:  sr.MigrationFenceSeq,
		}
	}
	if _, err := t.persistDeltaLocked(walDeltaFrame{
		Ops: []walDeltaOp{t.buildRecordDeltaOpLocked(instanceID, rec, mut)},
	}, false); err != nil {
		t.rollbackRecordMutationLocked(instanceID, prevRec, mut)
		if isDefRejection {
			t.corrupted = true
			t.corruptErr = fmt.Errorf("%w: persist definitive stop rejection %s failed: %v", errUncertainPersist, opID, err)
		} else if errors.Is(err, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = err
		}
		return err
	}
	t.bumpInstanceMutGenLocked(instanceID)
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

func (t *opTracker) reconcileStoppedEntryLocked(instanceID, state, detail, liveToken string) (tagOpID string, promoted *tunnelv1.OperationResult, mutated bool, touchUndo opOrderTouchUndo) {
	if instanceID == "" || (state != docker.StateMissing && !isConfirmedStoppedStatus(state, detail)) {
		return "", nil, false, opOrderTouchUndo{}
	}
	rec := t.instances[instanceID]
	if rec == nil {
		return "", nil, false, opOrderTouchUndo{}
	}
	for rec.PendingStopOpID != "" {
		opID := rec.PendingStopOpID
		if t.inFlightStops[instanceID] == opID {
			return "", nil, mutated, touchUndo
		}
		if isRecordedDefinitiveRejectionLocked(rec, opID) {
			retirePendingStopLocked(rec, opID)
			mutated = true
			continue
		}
		expectedToken := rec.PendingStopTokens[opID]
		if expectedToken == "" && rec.LastContainerToken != "" && rec.LastContainerTokenOp != "" && rec.LastContainerTokenOp == rec.LastEnsureOpBase {
			expectedToken = rec.LastContainerToken
		}
		if state != docker.StateMissing && expectedToken != "" && liveToken != expectedToken {
			return "", nil, mutated, touchUndo
		}
		touchUndo = t.touchOrderWithUndoLocked(instanceID)
		recFence := rec.PendingStopFences[opID]
		if recFence == 0 {
			recFence = rec.MaxFenceSeq
		}
		sr := storedResult{OperationID: opID, Ok: true, FenceSeq: recFence}
		if meta, ok := rec.PendingStopMeta[opID]; ok {
			sr.MigrationID = meta.MigrationID
			sr.MigrationLeaseRole = meta.MigrationLeaseRole
			sr.MigrationFenceSeq = meta.MigrationFenceSeq
		} else if rec.LastResult != nil && rec.LastResult.OperationID == opID {
			sr.MigrationID = rec.LastResult.MigrationID
			sr.MigrationLeaseRole = rec.LastResult.MigrationLeaseRole
			sr.MigrationFenceSeq = rec.LastResult.MigrationFenceSeq
		} else if rec.PendingResult != nil && rec.PendingResult.OperationID == opID {
			sr.MigrationID = rec.PendingResult.MigrationID
			sr.MigrationLeaseRole = rec.PendingResult.MigrationLeaseRole
			sr.MigrationFenceSeq = rec.PendingResult.MigrationFenceSeq
		}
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
		return opID, sr.toProto(), true, touchUndo
	}
	if rec.LastStoppedOpID != "" {
		if state != docker.StateMissing && rec.LastStoppedToken != "" && liveToken != rec.LastStoppedToken {
			return "", nil, mutated, touchUndo
		}
		return rec.LastStoppedOpID, nil, mutated, touchUndo
	}
	return "", nil, mutated, touchUndo
}

type stopProbeGuardSnapshot struct {
	pendingStopOpID string
	lastStoppedOpID string
	mutationGen     uint64
}

type guardedStopObservation struct {
	status   docker.Status
	hasGuard bool
	guard    stopProbeGuardSnapshot
}

func (t *opTracker) stopProbeGuard(instanceID string) (stopProbeGuardSnapshot, bool) {
	if instanceID == "" {
		return stopProbeGuardSnapshot{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return stopProbeGuardSnapshot{}, false
	}
	rec := t.instances[instanceID]
	if rec == nil || (rec.PendingStopOpID == "" && rec.LastStoppedOpID == "") {
		return stopProbeGuardSnapshot{}, false
	}
	return stopProbeGuardSnapshot{
		pendingStopOpID: rec.PendingStopOpID,
		lastStoppedOpID: rec.LastStoppedOpID,
		mutationGen:     t.instanceMutGen[instanceID],
	}, true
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
	var prevRec *instanceOpRecord
	if rec.PendingStopOpID != "" {
		if err := t.ensureV2BootstrappedLocked(); err != nil {
			return "", nil
		}
		prevRec = rec.clone()
	}
	tag, prom, mutated, touchUndo := t.reconcileStoppedEntryLocked(instanceID, state, detail, liveToken)
	if !mutated {
		return tag, prom
	}
	if _, perr := t.persistDeltaLocked(walDeltaFrame{
		Ops: []walDeltaOp{{
			InstanceID: instanceID,
			Record:     t.instances[instanceID],
			TouchOrder: touchUndo.moved,
		}},
	}, false); perr != nil {
		t.instances[instanceID] = prevRec
		t.orderList.rollbackTouch(&t.order, touchUndo)
		if errors.Is(perr, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = perr
		}
		return "", nil
	}
	t.bumpInstanceMutGenLocked(instanceID)
	return tag, prom
}

func (t *opTracker) reconcileStoppedBatch(statuses []docker.Status) ([]string, map[string]*tunnelv1.OperationResult) {
	obs := make([]guardedStopObservation, len(statuses))
	for i, st := range statuses {
		obs[i] = guardedStopObservation{status: st}
	}
	tags, promoted, _ := t.reconcileStoppedBatchGuarded(obs)
	return tags, promoted
}

func (t *opTracker) reconcileStoppedBatchGuarded(obs []guardedStopObservation) ([]string, map[string]*tunnelv1.OperationResult, []bool) {
	tags := make([]string, len(obs))
	stale := make([]bool, len(obs))
	if len(obs) == 0 {
		return tags, nil, stale
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return tags, nil, stale
	}
	var (
		prevRecs   map[string]*instanceOpRecord
		mutatedIDs []string
		mutatedSet map[string]bool
		touchedSet map[string]bool
		touchUndos []opOrderTouchUndo
		promoted   map[string]*tunnelv1.OperationResult
	)
	for i, ob := range obs {
		st := ob.status
		if st.InstanceID == "" || (st.State != docker.StateMissing && !isConfirmedStoppedStatus(st.State, st.Detail)) {
			continue
		}
		rec := t.instances[st.InstanceID]
		if rec == nil {
			if ob.hasGuard {
				stale[i] = true
			}
			continue
		}
		if ob.hasGuard {
			if rec.PendingStopOpID != ob.guard.pendingStopOpID ||
				rec.LastStoppedOpID != ob.guard.lastStoppedOpID ||
				t.instanceMutGen[st.InstanceID] != ob.guard.mutationGen {
				stale[i] = true
				continue
			}
		}
		var saved *instanceOpRecord
		if rec.PendingStopOpID != "" {
			if len(mutatedIDs) == 0 {
				if err := t.ensureV2BootstrappedLocked(); err != nil {
					return tags, nil, stale
				}
			}
			if _, alreadySaved := prevRecs[st.InstanceID]; !alreadySaved {
				saved = rec.clone()
			}
		}
		tag, prom, mutated, touchUndo := t.reconcileStoppedEntryLocked(st.InstanceID, st.State, st.Detail, st.RuntimeToken)
		tags[i] = tag
		if mutated {
			if prevRecs == nil {
				prevRecs = map[string]*instanceOpRecord{}
				mutatedSet = map[string]bool{}
				touchedSet = map[string]bool{}
			}
			if _, alreadySaved := prevRecs[st.InstanceID]; !alreadySaved {
				prevRecs[st.InstanceID] = saved
			}
			if !mutatedSet[st.InstanceID] {
				mutatedSet[st.InstanceID] = true
				mutatedIDs = append(mutatedIDs, st.InstanceID)
			}
			if touchUndo.moved {
				touchedSet[st.InstanceID] = true
				touchUndos = append(touchUndos, touchUndo)
			}
		}
		if prom != nil {
			if promoted == nil {
				promoted = map[string]*tunnelv1.OperationResult{}
			}
			promoted[st.InstanceID] = prom
		}
	}
	if len(mutatedIDs) == 0 {
		return tags, promoted, stale
	}
	ops := make([]walDeltaOp, 0, len(mutatedIDs))
	for _, id := range mutatedIDs {
		ops = append(ops, walDeltaOp{
			InstanceID: id,
			Record:     t.instances[id],
			TouchOrder: touchedSet[id],
		})
	}
	if _, perr := t.persistDeltaLocked(walDeltaFrame{Ops: ops}, false); perr != nil {
		for id, prev := range prevRecs {
			t.instances[id] = prev
		}
		for i := len(touchUndos) - 1; i >= 0; i-- {
			t.orderList.rollbackTouch(&t.order, touchUndos[i])
		}
		if errors.Is(perr, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = perr
		}
		for i, ob := range obs {
			if t.corrupted || mutatedSet[ob.status.InstanceID] {
				tags[i] = ""
			}
		}
		return tags, nil, stale
	}
	for _, id := range mutatedIDs {
		t.bumpInstanceMutGenLocked(id)
	}
	return tags, promoted, stale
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

func pendingResultMatches(pr *storedResult, res *tunnelv1.OperationResult) bool {
	if pr == nil || res == nil || res.GetOperationId() == "" {
		return false
	}
	return pr.OperationID == res.GetOperationId() &&
		pr.Ok == res.GetOk() &&
		pr.ErrorCode == res.GetErrorCode() &&
		pr.StorageAbsentVerified == res.GetStorageAbsentVerified() &&
		pr.DataGeneration == res.GetDataGeneration() &&
		pr.DataVerified == res.GetDataVerified() &&
		pr.DataOwnerOpID == res.GetDataOwnerOpId() &&
		pr.MigrationID == res.GetMigrationId() &&
		pr.MigrationLeaseRole == int32(res.GetMigrationLeaseRole()) &&
		pr.MigrationFenceSeq == res.GetMigrationFenceSeq()
}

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
	if rec == nil || !pendingResultMatches(rec.PendingResult, res) {
		return
	}
	if err := t.ensureV2BootstrappedLocked(); err != nil {
		return
	}
	prevPending := rec.PendingResult
	rec.PendingResult = nil
	if _, perr := t.persistDeltaLocked(walDeltaFrame{
		ClearPendingIDs: []string{instanceID},
	}, false); perr != nil {
		rec.PendingResult = prevPending
		if errors.Is(perr, errUncertainPersist) {
			t.corrupted = true
			t.corruptErr = perr
		}
	}
}

func (t *opTracker) markDeliveredBatch(items []replayItem) {
	if len(items) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.corrupted {
		return
	}
	var (
		clearedIDs  []string
		prevPending map[string]*storedResult
	)
	for _, it := range items {
		if it.instanceID == "" || it.res == nil || it.res.GetOperationId() == "" {
			continue
		}
		rec := t.instances[it.instanceID]
		if rec == nil || !pendingResultMatches(rec.PendingResult, it.res) {
			continue
		}
		if prevPending == nil {
			prevPending = make(map[string]*storedResult, len(items))
		}
		if _, seen := prevPending[it.instanceID]; seen {
			continue
		}
		prevPending[it.instanceID] = rec.PendingResult
		clearedIDs = append(clearedIDs, it.instanceID)
	}
	if len(clearedIDs) == 0 {
		return
	}
	if err := t.ensureV2BootstrappedLocked(); err != nil {
		return
	}
	for _, id := range clearedIDs {
		t.instances[id].PendingResult = nil
	}
	if _, perr := t.persistDeltaLocked(walDeltaFrame{
		ClearPendingIDs: clearedIDs,
	}, false); perr != nil {
		for id, prev := range prevPending {
			if rec := t.instances[id]; rec != nil {
				rec.PendingResult = prev
			}
		}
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
