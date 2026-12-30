package nodeagent

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const propWALDir = "/prop-wal"

func (t *opTracker) begin(instanceID, kind, opID string, fenceSeq uint64) error {
	return t.beginInternal(instanceID, kind, opID, "", fenceSeq, "", false, nil, nil)
}

func (t *opTracker) beginInternal(instanceID, kind, opID, expectedRunOpID string, fenceSeq uint64, targetToken string, markInFlight bool, ensure *tunnelv1.EnsureInstance, grant *bool) error {
	return t.beginWithMeta(instanceID, kind, opID, expectedRunOpID, fenceSeq, targetToken, markInFlight, ensure, grant, migrationResultMeta{})
}

type opPropMachine struct {
	t         *testing.T
	fs        *crashFS
	tracker   *opTracker
	instances []string

	baseClockMS uint64
	nextULIDSeq uint64
	nextFence   uint64
	nextTokSeq  int
	unknownSeq  int

	maxFence       map[string]uint64
	liveRunOp      map[string]string
	liveToken      map[string]string
	priorOpsByInst map[string][]string
	knownAttempts  map[string]map[string]int64
}

func newOpPropMachine(t *testing.T, g *proptest.Gen) *opPropMachine {
	nInst := g.Int(3, 6)
	insts := make([]string, nInst)
	for i := range nInst {
		insts[i] = fmt.Sprintf("ins_%d", i)
	}
	fs := newCrashFS()
	tr := newOpTracker()
	tr.fs = fs
	if err := tr.loadFromDir(propWALDir); err != nil {
		t.Fatalf("init opTracker: %v", err)
	}
	return &opPropMachine{
		t:              t,
		fs:             fs,
		tracker:        tr,
		instances:      insts,
		baseClockMS:    uint64(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).UnixMilli()), //nolint:gosec // constant positive timestamp
		nextFence:      1,
		maxFence:       map[string]uint64{},
		liveRunOp:      map[string]string{},
		liveToken:      map[string]string{},
		priorOpsByInst: map[string][]string{},
		knownAttempts:  map[string]map[string]int64{},
	}
}

func (m *opPropMachine) makeOpBase(g *proptest.Gen, skewedBack bool) string {
	m.nextULIDSeq++
	ms := m.baseClockMS + m.nextULIDSeq*10
	if skewedBack && ms > 60_000 {
		ms -= uint64(g.Int(100, 30_000)) //nolint:gosec // positive
	}
	var u ulid.ULID
	_ = u.SetTime(ms)
	for i := 6; i < len(u); i++ {
		u[i] = g.Byte()
	}
	return "op_" + strings.ToLower(u.String())
}

func (m *opPropMachine) recordKnownAttempt(inst, base string, att int64) {
	if m.knownAttempts[inst] == nil {
		m.knownAttempts[inst] = map[string]int64{}
	}
	if att > m.knownAttempts[inst][base] {
		m.knownAttempts[inst][base] = att
	}
	if !slices.Contains(m.priorOpsByInst[inst], base) {
		m.priorOpsByInst[inst] = append(m.priorOpsByInst[inst], base)
	}
}

func (m *opPropMachine) observeMaxFence(inst string, f uint64) {
	if f > m.maxFence[inst] {
		m.maxFence[inst] = f
	}
}

func (m *opPropMachine) Step(g *proptest.Gen) proptest.Action {
	switch g.Int(0, 7) {
	case 0:
		inst := proptest.OneOf(g, m.instances...)
		var opBase string
		var attempt int64
		if len(m.priorOpsByInst[inst]) > 0 && g.Int(0, 3) == 0 {
			opBase = proptest.OneOf(g, m.priorOpsByInst[inst]...)
			attempt = int64(g.Int(1, 5))
		} else {
			opBase = m.makeOpBase(g, g.Int(0, 4) == 0)
			attempt = int64(g.Int(1, 3))
		}
		opID := fmt.Sprintf("%s.%d", opBase, attempt)
		var fence uint64
		switch g.Int(0, 3) {
		case 0:
			fence = 0
		case 1:
			if m.maxFence[inst] > 1 {
				fence = uint64(g.Int(1, int(m.maxFence[inst]-1))) //nolint:gosec // bounded small fence
			} else {
				m.nextFence++
				fence = m.nextFence
			}
		default:
			m.nextFence++
			fence = m.nextFence
		}
		m.nextTokSeq++
		tok := fmt.Sprintf("ctr-%s-%d", inst, m.nextTokSeq)
		succeed := g.Int(0, 4) != 0

		return proptest.Action{
			Name: fmt.Sprintf("Ensure(%s,att=%d,fence=%d,ok=%v)", inst, attempt, fence, succeed),
			Run: func(t *testing.T) {
				stale, _ := m.tracker.checkEnsure(inst, opID, fence)
				curMax := m.maxFence[inst]
				if fence > 0 && curMax > 0 && fence < curMax && !stale {
					t.Fatalf("checkEnsure accepted stale fence %d < %d for %s", fence, curMax, inst)
				}
				if stale {
					return
				}
				if err := m.tracker.beginInternal(inst, "ensure", opID, "", fence, "", false, nil, nil); err != nil {
					t.Fatalf("beginInternal(ensure) failed: %v", err)
				}
				m.observeMaxFence(inst, fence)
				m.recordKnownAttempt(inst, opBase, attempt)
				if succeed {
					res := &tunnelv1.OperationResult{OperationId: opID, Ok: true}
					if err := m.tracker.record(inst, "ensure", opID, fence, res); err != nil {
						t.Fatalf("record(ensure ok) failed: %v", err)
					}
					if g.Bool() {
						m.tracker.recordRuntimeToken(inst, opID, tok)
						m.liveToken[inst] = tok
					} else {
						m.liveToken[inst] = ""
					}
					m.liveRunOp[inst] = opBase
				} else {
					m.tracker.clearFailedEnsureRun(inst, opID)
					res := &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: "PROVIDER_ERROR", Message: "ensure failed"}
					if err := m.tracker.record(inst, "ensure", opID, fence, res); err != nil {
						t.Fatalf("record(ensure err) failed: %v", err)
					}
					m.liveRunOp[inst] = ""
					m.liveToken[inst] = ""
				}
			},
		}

	case 1:
		inst := proptest.OneOf(g, m.instances...)
		userStop := g.Bool()
		allowAbsent := g.Bool()

		var opBase string
		var attempt int64
		if len(m.priorOpsByInst[inst]) > 0 && g.Int(0, 3) == 0 {
			opBase = proptest.OneOf(g, m.priorOpsByInst[inst]...)
			attempt = int64(g.Int(1, 5))
		} else {
			opBase = m.makeOpBase(g, g.Int(0, 4) == 0)
			attempt = int64(g.Int(1, 3))
		}
		opID := fmt.Sprintf("%s.%d", opBase, attempt)

		var expectedRun string
		if !userStop {
			switch g.Int(0, 2) {
			case 0:
				expectedRun = m.liveRunOp[inst]
			case 1:
				if len(m.priorOpsByInst[inst]) > 0 {
					expectedRun = proptest.OneOf(g, m.priorOpsByInst[inst]...)
				}
			default:
				expectedRun = m.makeOpBase(g, true)
			}
		}

		var fence uint64
		switch g.Int(0, 3) {
		case 0:
			fence = 0
		case 1:
			if m.maxFence[inst] > 1 {
				fence = uint64(g.Int(1, int(m.maxFence[inst]-1))) //nolint:gosec // bounded
			} else {
				m.nextFence++
				fence = m.nextFence
			}
		default:
			m.nextFence++
			fence = m.nextFence
		}

		outcome := g.Int(0, 3)
		return proptest.Action{
			Name: fmt.Sprintf("Stop(%s,att=%d,fence=%d,user=%v,allowAbsent=%v,out=%d)", inst, attempt, fence, userStop, allowAbsent, outcome),
			Run: func(t *testing.T) {
				if prev := m.tracker.completedStop(inst, opID); prev != nil {
					return
				}
				if stale, _ := m.tracker.checkStopTombstone(inst, opID, fence); stale {
					return
				}

				liveRunBefore := m.liveRunOp[inst]
				curMax := m.maxFence[inst]

				mustRejectStaleFence := fence > 0 && curMax > 0 && fence < curMax
				mustRejectOldMismatch := false
				if liveRunBefore != "" && expectedRun != "" && expectedRun != liveRunBefore && expectedRun != opBase {
					if expU, ok1 := parseOpULID(expectedRun); ok1 {
						if liveU, ok2 := parseOpULID(liveRunBefore); ok2 && expU.Time() <= liveU.Time() {
							mustRejectOldMismatch = true
						}
					}
				}
				m.tracker.mu.Lock()
				recBefore := m.tracker.instances[inst]
				var maxAttBefore int64
				if recBefore != nil && recBefore.MaxAttemptByOp != nil {
					maxAttBefore = recBefore.MaxAttemptByOp[opBase]
				}
				var retiredBefore bool
				if recBefore != nil && expectedRun != "" {
					retiredBefore = recBefore.RetiredEnsureOps[expectedRun]
				}
				m.tracker.mu.Unlock()
				mustRejectSupersededAttempt := maxAttBefore > 0 && attempt < maxAttBefore

				prev, stale, _, reason := m.tracker.checkStop(inst, opID, expectedRun, fence)
				if prev != nil {
					return
				}
				if (mustRejectStaleFence || mustRejectOldMismatch || mustRejectSupersededAttempt || retiredBefore) && !stale {
					t.Fatalf("checkStop FAILED to reject stale/mismatched Stop on live run %s: op=%s fence=%d (max=%d) expectedRun=%s retired=%v att=%d (maxAtt=%d)",
						liveRunBefore, opID, fence, curMax, expectedRun, retiredBefore, attempt, maxAttBefore)
				}
				if stale {
					rejRes := &tunnelv1.OperationResult{
						OperationId: opID, Ok: false, ErrorCode: provider.CodeStaleStop, Message: reason,
					}
					if err := m.tracker.recordPreDispatchStopRejection(inst, opID, fence, rejRes); err != nil {
						t.Fatalf("recordPreDispatchStopRejection failed: %v", err)
					}
					if liveRunBefore != "" {
						m.tracker.mu.Lock()
						recAfter := m.tracker.instances[inst]
						m.tracker.mu.Unlock()
						if recAfter == nil || recAfter.LastEnsureOpBase != liveRunBefore || recAfter.LastStoppedOpID == opID {
							t.Fatalf("stale/mismatched Stop %s corrupted live run %s: recAfter=%+v", opID, liveRunBefore, recAfter)
						}
					}
					return
				}

				if !allowAbsent && expectedRun == "" {
					rejRes := &tunnelv1.OperationResult{
						OperationId: opID, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "missing expected_run_op_id",
					}
					if err := m.tracker.recordPreDispatchStopRejection(inst, opID, fence, rejRes); err != nil {
						t.Fatalf("recordPreDispatchStopRejection(not dispatched) failed: %v", err)
					}
					return
				}

				targetTok := m.tracker.runtimeTokenFor(inst, expectedRun)
				if err := m.tracker.beginInternal(inst, "stop", opID, expectedRun, fence, targetTok, opID != "", nil, nil); err != nil {
					t.Fatalf("beginInternal(stop) failed: %v", err)
				}
				m.observeMaxFence(inst, fence)
				m.recordKnownAttempt(inst, opBase, attempt)

				switch outcome {
				case 0:
					res := &tunnelv1.OperationResult{OperationId: opID, Ok: true}
					if err := m.tracker.record(inst, "stop", opID, fence, res); err != nil {
						t.Fatalf("record(stop ok) failed: %v", err)
					}
					m.liveRunOp[inst] = ""
					m.liveToken[inst] = ""
				case 1:
					res := &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: "TIMEOUT", Message: "stop timed out"}
					if err := m.tracker.record(inst, "stop", opID, fence, res); err != nil {
						t.Fatalf("record(stop timeout) failed: %v", err)
					}
				case 2:
					code := proptest.OneOf(g, provider.CodeStaleStop, provider.CodeStopNotDispatched, "ATTEMPT_SUPERSEDED")
					res := &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: code, Message: "definitive reject"}
					if err := m.tracker.record(inst, "stop", opID, fence, res); err != nil {
						t.Fatalf("record(stop def reject) failed: %v", err)
					}
				default:
					m.tracker.clearInFlightStop(inst, opID)
				}
			},
		}

	case 2:
		inst := proptest.OneOf(g, m.instances...)
		obsState := proptest.OneOf(g, docker.StateRunning, docker.StateStopped, docker.StateMissing)
		detail := ""
		if obsState == docker.StateStopped {
			detail = proptest.OneOf(g, "", "exited (0)", "dead", "restarting", "created", "paused")
		}
		var obsToken string
		switch g.Int(0, 2) {
		case 0:
			obsToken = m.liveToken[inst]
		case 1:
			obsToken = fmt.Sprintf("other-ctr-%d", g.Int(1, 999))
		default:
			obsToken = ""
		}
		alsoReconcileTok := g.Bool()
		return proptest.Action{
			Name: fmt.Sprintf("Reconcile(%s,state=%s,detail=%q,reconcileTok=%v)", inst, obsState, detail, alsoReconcileTok),
			Run: func(t *testing.T) {
				if alsoReconcileTok && obsState == docker.StateRunning && obsToken != "" {
					if m.tracker.reconcileRuntimeToken(inst, obsToken) {
						m.liveRunOp[inst] = ""
						m.liveToken[inst] = ""
					}
				}

				m.tracker.mu.Lock()
				recBefore := m.tracker.instances[inst].clone()
				m.tracker.mu.Unlock()

				_, promoted := m.tracker.reconcileStopped(inst, obsState, detail, obsToken)

				confirmed := obsState == docker.StateMissing || isConfirmedStoppedStatus(obsState, detail)
				if !confirmed && promoted != nil {
					t.Fatalf("reconcileStopped promoted %+v on non-confirmed state (%s, %q)", promoted, obsState, detail)
				}
				if recBefore != nil && recBefore.PendingStopOpID != "" && obsState == docker.StateStopped && confirmed {
					expTok := recBefore.PendingStopTokens[recBefore.PendingStopOpID]
					if expTok == "" && recBefore.LastContainerToken != "" && recBefore.LastContainerTokenOp == recBefore.LastEnsureOpBase {
						expTok = recBefore.LastContainerToken
					}
					if expTok != "" && obsToken != expTok && promoted != nil {
						t.Fatalf("reconcileStopped promoted %+v despite token mismatch (obs=%q != exp=%q)", promoted, obsToken, expTok)
					}
				}
				if promoted != nil {
					if !promoted.GetOk() {
						t.Fatalf("promoted result must have Ok=true, got %+v", promoted)
					}
					if recBefore != nil && isRecordedDefinitiveRejectionLocked(recBefore, promoted.GetOperationId()) {
						t.Fatalf("reconcileStopped promoted definitively rejected stop %s to Ok=true!", promoted.GetOperationId())
					}
					m.liveRunOp[inst] = ""
					m.liveToken[inst] = ""
				}
			},
		}

	case 3:
		includeLast := g.Bool()
		corruptAck := g.Int(0, 3) == 0
		return proptest.Action{
			Name: fmt.Sprintf("AckResult(includeLast=%v,mismatch=%v)", includeLast, corruptAck),
			Run: func(t *testing.T) {
				items := m.tracker.snapshotReplay(includeLast)
				for _, it := range items {
					if m.tracker.isUnconfirmedPendingStopError(it.instanceID, it.res) {
						t.Fatalf("snapshotReplay leaked unconfirmed pending stop error for %s: %+v", it.instanceID, it.res)
					}
				}
				if len(items) == 0 {
					return
				}
				chosen := proptest.OneOf(g, items...)
				if corruptAck {
					m.tracker.mu.Lock()
					hadPending := m.tracker.instances[chosen.instanceID] != nil && m.tracker.instances[chosen.instanceID].PendingResult != nil
					m.tracker.mu.Unlock()
					wrong := &tunnelv1.OperationResult{
						OperationId: chosen.res.GetOperationId(),
						Ok:          !chosen.res.GetOk(),
						ErrorCode:   "WRONG_CODE",
					}
					m.tracker.markDelivered(chosen.instanceID, wrong)
					if hadPending {
						m.tracker.mu.Lock()
						stillPending := m.tracker.instances[chosen.instanceID] != nil && m.tracker.instances[chosen.instanceID].PendingResult != nil
						m.tracker.mu.Unlock()
						if !stillPending {
							t.Fatalf("mismatched markDelivered cleared PendingResult for %s", chosen.instanceID)
						}
					}
					return
				}
				m.tracker.markDelivered(chosen.instanceID, chosen.res)
			},
		}

	case 4:
		inst := proptest.OneOf(g, m.instances...)
		opBase := m.makeOpBase(g, false)
		opID := opBase + ".1"
		m.nextFence++
		fence := m.nextFence
		return proptest.Action{
			Name: fmt.Sprintf("Delete(%s,fence=%d)", inst, fence),
			Run: func(t *testing.T) {
				if stale, _ := m.tracker.checkDelete(inst, opID, fence); stale {
					return
				}
				if err := m.tracker.beginInternal(inst, "delete", opID, "", fence, "", false, nil, nil); err != nil {
					t.Fatalf("beginInternal(delete) failed: %v", err)
				}
				m.observeMaxFence(inst, fence)
				m.recordKnownAttempt(inst, opBase, 1)
				res := &tunnelv1.OperationResult{OperationId: opID, Ok: true}
				if err := m.tracker.record(inst, "delete", opID, fence, res); err != nil {
					t.Fatalf("record(delete) failed: %v", err)
				}
				m.liveRunOp[inst] = ""
				m.liveToken[inst] = ""
			},
		}

	case 5:
		midTxCrash := g.Bool()
		powerCut := g.Bool()
		cutStep := g.Int(1, 22)
		inst := proptest.OneOf(g, m.instances...)
		opBase := m.makeOpBase(g, false)
		opID := opBase + ".1"
		return proptest.Action{
			Name: fmt.Sprintf("InjectCrashAndReload(midTx=%v,powerCut=%v,cutStep=%d)", midTxCrash, powerCut, cutStep),
			Run: func(t *testing.T) {
				sBefore := clonePersistedState(trackerSnapshot(m.tracker))

				if !midTxCrash {
					var nextFS *crashFS
					if powerCut {
						nextFS = m.fs.powerCut()
					} else {
						nextFS = m.fs.processRestart()
					}
					reloaded := newOpTracker()
					reloaded.fs = nextFS
					if err := reloaded.loadFromDir(propWALDir); err != nil {
						t.Fatalf("clean reload failed (powerCut=%v): %v", powerCut, err)
					}
					if reloaded.isCorrupted() {
						t.Fatal("clean reload unexpectedly marked corrupted=true")
					}
					got := trackerSnapshot(reloaded)
					if !statesEqual(got, sBefore) {
						t.Fatalf("clean reload state mismatch!\ngot:  %+v\nwant: %+v", got, sBefore)
					}
					m.fs = nextFS
					m.tracker = reloaded
					return
				}

				simFS := m.fs.clone()
				simTr := newOpTracker()
				simTr.fs = simFS
				if err := simTr.loadFromDir(propWALDir); err != nil {
					t.Fatalf("clone reload before mid-tx crash failed: %v", err)
				}
				shadowFS := simFS.clone()
				shadowTr := newOpTracker()
				shadowTr.fs = shadowFS
				if err := shadowTr.loadFromDir(propWALDir); err != nil {
					t.Fatal(err)
				}
				probeFence := m.nextFence + 1
				if err := shadowTr.beginInternal(inst, "ensure", opID, "", probeFence, "", false, nil, nil); err != nil {
					t.Fatalf("shadow begin failed: %v", err)
				}
				sAfter := clonePersistedState(trackerSnapshot(shadowTr))

				var captured *crashFS
				simFS.step = 0
				simFS.inject = func(step int, _, _ string) error {
					if step == cutStep && captured == nil {
						captured = simFS.clone()
						return errInjectedEIO
					}
					if captured != nil {
						return errInjectedEIO
					}
					return nil
				}
				_ = simTr.beginInternal(inst, "ensure", opID, "", probeFence, "", false, nil, nil)
				if captured == nil {
					captured = simFS.clone()
				}
				var crashedFS *crashFS
				if powerCut {
					crashedFS = captured.powerCut()
				} else {
					crashedFS = captured.processRestart()
				}
				out, rerr := classifyRecovery(crashedFS, propWALDir, sBefore, sAfter)
				if out == walOutcomeTorn {
					t.Fatalf("mid-2PC crash (cutStep=%d, powerCut=%v) produced TORN state: %v", cutStep, powerCut, rerr)
				}
				switch out {
				case walOutcomeOld:
					recTr := newOpTracker()
					recTr.fs = crashedFS
					if err := recTr.loadFromDir(propWALDir); err != nil {
						t.Fatalf("reload verified S_old failed: %v", err)
					}
					m.fs = crashedFS
					m.tracker = recTr
				case walOutcomeNew:
					recTr := newOpTracker()
					recTr.fs = crashedFS
					if err := recTr.loadFromDir(propWALDir); err != nil {
						t.Fatalf("reload verified S_new failed: %v", err)
					}
					m.fs = crashedFS
					m.tracker = recTr
					m.nextFence = probeFence
					m.observeMaxFence(inst, probeFence)
					m.recordKnownAttempt(inst, opBase, 1)
					m.liveRunOp[inst] = opBase
					m.liveToken[inst] = ""
				}
			},
		}

	default:
		m.unknownSeq++
		unkInst := fmt.Sprintf("ins_unknown_%d", m.unknownSeq)
		opID := m.makeOpBase(g, false) + ".1"
		code := proptest.OneOf(g, provider.CodeStaleStop, provider.CodeStopNotDispatched, "ATTEMPT_SUPERSEDED")
		return proptest.Action{
			Name: fmt.Sprintf("PreDispatchStopRejection(%s,%s)", unkInst, code),
			Run: func(t *testing.T) {
				res := &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: code, Message: "pre-dispatch reject"}
				if err := m.tracker.recordPreDispatchStopRejection(unkInst, opID, 0, res); err != nil {
					t.Fatalf("recordPreDispatchStopRejection(%s) failed: %v", unkInst, err)
				}
			},
		}
	}
}

func clonePersistedState(st persistedOpState) persistedOpState {
	cp := persistedOpState{
		Instances:         make(map[string]*instanceOpRecord, len(st.Instances)),
		Order:             append([]string(nil), st.Order...),
		DeletedTombstones: make(map[string]deletedTombstone, len(st.DeletedTombstones)),
		TombstoneOrder:    append([]string(nil), st.TombstoneOrder...),
	}
	for k, v := range st.Instances {
		cp.Instances[k] = v.clone()
	}
	for k, v := range st.DeletedTombstones {
		cp.DeletedTombstones[k] = v
	}
	return cp
}

func (m *opPropMachine) Check(t *testing.T) {
	t.Helper()
	m.tracker.mu.Lock()
	snap := clonePersistedState(trackerSnapshot(m.tracker))
	corrupted := m.tracker.corrupted
	m.tracker.mu.Unlock()

	if corrupted {
		t.Fatal("opTracker unexpectedly corrupted during clean state machine step")
	}

	if err := validatePersistedOpStateWithCaps(&snap, maxTrackedInstances, maxDeletedTombstones); err != nil {
		t.Fatalf("validatePersistedOpState failed: %v", err)
	}

	if len(snap.Instances) != len(snap.Order) || len(snap.Instances) > maxTrackedInstances {
		t.Fatalf("instance cap violated: instances=%d order=%d cap=%d", len(snap.Instances), len(snap.Order), maxTrackedInstances)
	}
	for id, rec := range snap.Instances {
		if len(rec.StopOrder) != len(rec.CompletedStops) || len(rec.CompletedStops) > maxStopsPerInstance {
			t.Fatalf("%s stop cap violated: order=%d map=%d cap=%d", id, len(rec.StopOrder), len(rec.CompletedStops), maxStopsPerInstance)
		}
		if len(rec.OpOrder) != len(rec.MaxAttemptByOp) || len(rec.MaxAttemptByOp) > maxOpsPerInstance {
			t.Fatalf("%s op cap violated: order=%d map=%d cap=%d", id, len(rec.OpOrder), len(rec.MaxAttemptByOp), maxOpsPerInstance)
		}
		if len(rec.RetiredOrder) != len(rec.RetiredEnsureOps) || len(rec.RetiredEnsureOps) > maxOpsPerInstance {
			t.Fatalf("%s retired cap violated: order=%d map=%d cap=%d", id, len(rec.RetiredOrder), len(rec.RetiredEnsureOps), maxOpsPerInstance)
		}
		if len(rec.PriorPendingStopOpIDs) > maxStopsPerInstance {
			t.Fatalf("%s prior pending stops exceeded cap: %d > %d", id, len(rec.PriorPendingStopOpIDs), maxStopsPerInstance)
		}
	}

	for id, wantMinFence := range m.maxFence {
		if wantMinFence == 0 {
			continue
		}
		var gotFence uint64
		if rec, ok := snap.Instances[id]; ok && rec != nil {
			gotFence = rec.MaxFenceSeq
		} else if tomb, ok := snap.DeletedTombstones[id]; ok {
			gotFence = tomb.MaxFenceSeq
		} else {
			t.Fatalf("instance %s with MaxFenceSeq=%d vanished from both instances and deletedTombstones", id, wantMinFence)
		}
		if gotFence < wantMinFence {
			t.Fatalf("MaxFenceSeq regressed for %s: got=%d < prior=%d", id, gotFence, wantMinFence)
		}
	}
}

func TestOpTrackerStateMachineProp(t *testing.T) {
	t.Parallel()

	proptest.RunStateMachine(t, 120, 40, func(g *proptest.Gen) proptest.Machine {
		return newOpPropMachine(t, g)
	})
}

func TestOpTrackerStopOrderAndAttemptCapsProp(t *testing.T) {
	t.Parallel()

	proptest.Check(t, 5, func(t *testing.T, g *proptest.Gen) {
		fs := newCrashFS()
		tr := newOpTracker()
		tr.fs = fs
		if err := tr.loadFromDir(propWALDir); err != nil {
			t.Fatal(err)
		}

		totalStops := maxStopsPerInstance + g.Int(8, 20)
		baseMS := uint64(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).UnixMilli())
		makeOp := func(seq int) string {
			var u ulid.ULID
			_ = u.SetTime(baseMS + uint64(seq)*10) //nolint:gosec // non-negative
			u[6] = byte(seq)                       //nolint:gosec // low byte
			u[7] = g.Byte()
			return "op_" + strings.ToLower(u.String())
		}

		var lastOKStop string
		fence := uint64(1)
		for i := range totalStops {
			fence++
			ensureOp := makeOp(i*2) + ".1"
			if err := tr.beginInternal("ins_cap", "ensure", ensureOp, "", fence, "", false, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := tr.record("ins_cap", "ensure", ensureOp, fence, &tunnelv1.OperationResult{OperationId: ensureOp, Ok: true}); err != nil {
				t.Fatal(err)
			}

			fence++
			stopOp := makeOp(i*2+1) + ".1"
			if g.Int(0, 3) == 0 {
				if err := tr.recordPreDispatchStopRejection("ins_cap", stopOp, fence, &tunnelv1.OperationResult{
					OperationId: stopOp, Ok: false, ErrorCode: provider.CodeStaleStop,
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := tr.beginInternal("ins_cap", "stop", stopOp, opBaseOf(ensureOp), fence, "", stopOp != "", nil, nil); err != nil {
					t.Fatal(err)
				}
				if err := tr.record("ins_cap", "stop", stopOp, fence, &tunnelv1.OperationResult{OperationId: stopOp, Ok: true}); err != nil {
					t.Fatal(err)
				}
				lastOKStop = stopOp
			}

			tr.mu.Lock()
			rec := tr.instances["ins_cap"]
			if len(rec.StopOrder) != len(rec.CompletedStops) || len(rec.CompletedStops) > maxStopsPerInstance {
				tr.mu.Unlock()
				t.Fatalf("step %d: StopOrder=%d CompletedStops=%d > %d", i, len(rec.StopOrder), len(rec.CompletedStops), maxStopsPerInstance)
			}
			if len(rec.OpOrder) != len(rec.MaxAttemptByOp) || len(rec.MaxAttemptByOp) > maxOpsPerInstance {
				tr.mu.Unlock()
				t.Fatalf("step %d: OpOrder=%d MaxAttemptByOp=%d > %d", i, len(rec.OpOrder), len(rec.MaxAttemptByOp), maxOpsPerInstance)
			}
			if len(rec.RetiredOrder) != len(rec.RetiredEnsureOps) || len(rec.RetiredEnsureOps) > maxOpsPerInstance {
				tr.mu.Unlock()
				t.Fatalf("step %d: RetiredOrder=%d RetiredEnsureOps=%d > %d", i, len(rec.RetiredOrder), len(rec.RetiredEnsureOps), maxOpsPerInstance)
			}
			if lastOKStop != "" && rec.LastStoppedOpID == lastOKStop {
				if _, ok := rec.CompletedStops[lastOKStop]; !ok {
					tr.mu.Unlock()
					t.Fatalf("step %d: active LastStoppedOpID %s was evicted from CompletedStops", i, lastOKStop)
				}
			}
			tr.mu.Unlock()
		}

		rec := newOpTracker()
		rec.fs = fs.powerCut()
		if err := rec.loadFromDir(propWALDir); err != nil {
			t.Fatalf("reload after stop/op cap stress failed: %v", err)
		}
	})
}

func TestOpTrackerCapacityEvictionAndNonWedgingProp(t *testing.T) {
	t.Parallel()

	proptest.Check(t, 2, func(t *testing.T, g *proptest.Gen) {
		fs := newCrashFS()
		tr := newOpTracker()
		tr.fs = fs
		tr.statePath = filepath.Join(propWALDir, opStateFileName)

		baseMS := uint64(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).UnixMilli())
		makeOp := func(seq int) string {
			var u ulid.ULID
			_ = u.SetTime(baseMS + uint64(seq)*10) //nolint:gosec // non-negative
			u[6] = byte(seq & 0xff)                //nolint:gosec // masked byte
			u[7] = byte((seq >> 8) & 0xff)         //nolint:gosec // masked byte
			return "op_" + strings.ToLower(u.String())
		}

		protectedLive := "ins_prot_live"
		protectedPendStop := "ins_prot_pend_stop"
		protectedUnackedDel := "ins_prot_unacked_del"

		opSeed := makeOp(1)
		tr.instances[protectedLive] = &instanceOpRecord{
			MaxFenceSeq:      50,
			LastEnsureOpBase: opSeed,
			LastOpBase:       opSeed,
			MaxAttemptByOp:   map[string]int64{opSeed: 1},
			OpOrder:          []string{opSeed},
		}
		tr.instances[protectedPendStop] = &instanceOpRecord{
			MaxFenceSeq:      60,
			LastEnsureOpBase: opSeed,
			LastOpBase:       opSeed,
			PendingStopOpID:  makeOp(2) + ".1",
			MaxAttemptByOp:   map[string]int64{opSeed: 1},
			OpOrder:          []string{opSeed},
		}
		tr.instances[protectedUnackedDel] = &instanceOpRecord{
			MaxFenceSeq:    70,
			Deleted:        true,
			LastOpBase:     opSeed,
			PendingResult:  &storedResult{OperationID: makeOp(3) + ".1", Ok: true, FenceSeq: 70},
			MaxAttemptByOp: map[string]int64{opSeed: 1},
			OpOrder:        []string{opSeed},
		}
		tr.order = []string{protectedLive, protectedPendStop, protectedUnackedDel}

		deletedFences := map[string]uint64{}
		nDeleted := g.Int(2, 4)
		for i := range nDeleted {
			id := fmt.Sprintf("ins_del_%04d", i)
			f := uint64(100 + i) //nolint:gosec // positive
			deletedFences[id] = f
			tr.instances[id] = &instanceOpRecord{
				Deleted:        true,
				MaxFenceSeq:    f,
				LastOpBase:     opSeed,
				MaxAttemptByOp: map[string]int64{opSeed: 1},
				OpOrder:        []string{opSeed},
			}
			tr.order = append(tr.order, id)
		}

		const testInstCap = 32
		tr.maxInstances = testInstCap
		rem := testInstCap - len(tr.order)
		for i := range rem {
			id := fmt.Sprintf("ins_unk_rej_%04d", i)
			opRej := fmt.Sprintf("%s.%d", makeOp(10+i%100), 1)
			sr := storedResult{OperationID: opRej, Ok: false, ErrorCode: provider.CodeStopNotDispatched}
			rec := &instanceOpRecord{
				CompletedStops: map[string]storedResult{opRej: sr},
				StopOrder:      []string{opRej},
			}
			if i%2 == 0 {
				p := sr
				rec.PendingResult = &p
			}
			tr.instances[id] = rec
			tr.order = append(tr.order, id)
		}

		if err := tr.persistLocked(); err != nil {
			t.Fatalf("seed persistLocked failed: %v", err)
		}

		admittedLive := map[string]uint64{
			protectedLive:       50,
			protectedPendStop:   60,
			protectedUnackedDel: 70,
		}
		steps := nDeleted + g.Int(4, 6)
		seq := 500
		for step := range steps {
			seq++
			switch g.Int(0, 2) {
			case 0:
				unkID := fmt.Sprintf("ins_flood_%d", seq)
				opID := makeOp(seq) + ".1"
				code := proptest.OneOf(g, provider.CodeStaleStop, provider.CodeStopNotDispatched)
				if err := tr.recordPreDispatchStopRejection(unkID, opID, 0, &tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: code,
				}); err != nil {
					t.Fatalf("step %d: unknown pre-dispatch stop rejection wedged tracker at cap: %v", step, err)
				}
			case 1:
				newID := fmt.Sprintf("ins_new_live_%d", seq)
				opID := makeOp(seq) + ".1"
				f := uint64(1000 + seq) //nolint:gosec // positive
				if err := tr.beginInternal(newID, "ensure", opID, "", f, "", false, nil, nil); err != nil {
					t.Fatalf("step %d: admitting live instance %s wedged at cap: %v", step, newID, err)
				}
				admittedLive[newID] = f
			default:
				delID := fmt.Sprintf("ins_del_%04d", g.Int(0, nDeleted-1))
				wantMin := deletedFences[delID]
				if _, stillActive := tr.instances[delID]; !stillActive {
					if stale, _ := tr.checkEnsure(delID, makeOp(seq)+".1", wantMin); !stale {
						t.Fatalf("step %d: tombstoned %s accepted stale ensure fence=%d <= %d", step, delID, wantMin, wantMin)
					}
					newFence := wantMin + 500 + uint64(seq) //nolint:gosec // positive
					if err := tr.beginInternal(delID, "ensure", makeOp(seq)+".1", "", newFence, "", false, nil, nil); err != nil {
						t.Fatalf("step %d: re-admitting tombstoned %s failed: %v", step, delID, err)
					}
					deletedFences[delID] = newFence
					admittedLive[delID] = newFence
				}
			}

			tr.mu.Lock()
			if len(tr.instances) != len(tr.order) || len(tr.instances) > testInstCap {
				tr.mu.Unlock()
				t.Fatalf("step %d: cap violated instances=%d order=%d", step, len(tr.instances), len(tr.order))
			}
			for id, minF := range admittedLive {
				rec := tr.instances[id]
				if rec == nil || rec.MaxFenceSeq < minF {
					tr.mu.Unlock()
					t.Fatalf("step %d: protected/live instance %s evicted or fence regressed: rec=%+v minF=%d", step, id, rec, minF)
				}
			}
			if tr.instances[protectedPendStop].PendingStopOpID == "" {
				tr.mu.Unlock()
				t.Fatalf("step %d: protected pending stop cleared", step)
			}
			if tr.instances[protectedUnackedDel].PendingResult == nil {
				tr.mu.Unlock()
				t.Fatalf("step %d: protected unacked deleted result evicted", step)
			}
			for delID, minF := range deletedFences {
				var got uint64
				if rec := tr.instances[delID]; rec != nil {
					got = rec.MaxFenceSeq
				} else if tomb, ok := tr.deletedTombstones[delID]; ok {
					got = tomb.MaxFenceSeq
				}
				if got < minF {
					tr.mu.Unlock()
					t.Fatalf("step %d: MaxFenceSeq regressed across tombstone for %s: got=%d < %d", step, delID, got, minF)
				}
			}
			tr.mu.Unlock()
		}

		reloaded := newOpTracker()
		reloaded.fs = fs.powerCut()
		if err := reloaded.loadFromDir(propWALDir); err != nil {
			t.Fatalf("reload after capacity eviction test failed: %v", err)
		}
		snap := trackerSnapshot(reloaded)
		if err := validatePersistedOpStateWithCaps(&snap, maxTrackedInstances, maxDeletedTombstones); err != nil {
			t.Fatalf("reloaded WAL invalid: %v", err)
		}
	})
}
