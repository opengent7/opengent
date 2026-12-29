package operator

import (
	"context"
	"errors"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/migrationlease"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	reconcileTimeout        = 30 * time.Second
	maxReconcileConcurrency = 16
)

type withdrawSweepTask struct {
	instanceID string
	snapshotAI *v1alpha1.AgentInstance
	slot       *v1alpha1.AgentInstance
}

func appendWithdrawTask(tasks []withdrawSweepTask, scheduled *map[string]struct{}, task withdrawSweepTask) []withdrawSweepTask {
	if len(tasks) > 0 {
		if *scheduled == nil {
			m := make(map[string]struct{}, len(tasks)+1)
			for _, prev := range tasks {
				m[prev.instanceID] = struct{}{}
			}
			*scheduled = m
		}
		if _, dup := (*scheduled)[task.instanceID]; dup {
			return tasks
		}
		(*scheduled)[task.instanceID] = struct{}{}
	}
	return append(tasks, task)
}

func (a *Agent) sweepPendingWithdrawals(ctx context.Context, list []v1alpha1.AgentInstance) {
	a.mu.Lock()
	var pending map[string]struct{}
	if len(a.pendingWithdrawals) > 0 {
		pending = make(map[string]struct{}, len(a.pendingWithdrawals))
		for id := range a.pendingWithdrawals {
			pending[id] = struct{}{}
		}
	}
	a.mu.Unlock()

	var (
		tasks     []withdrawSweepTask
		scheduled map[string]struct{}
	)

	for i := range list {
		ai := &list[i]
		id := ai.Spec.InstanceID
		hasPending := false
		if pending != nil {
			_, hasPending = pending[id]
			if hasPending {
				delete(pending, id)
			}
		}
		if !ai.DeletionTimestamp.IsZero() {
			continue
		}
		if !hasPending && unfinishedWithdrawAttempt(ai) == "" {
			continue
		}
		tasks = appendWithdrawTask(tasks, &scheduled, withdrawSweepTask{instanceID: id, snapshotAI: ai, slot: &list[i]})
	}
	if len(pending) > 0 {
		missingIDs := make([]string, 0, len(pending))
		for id := range pending {
			missingIDs = append(missingIDs, id)
		}
		sort.Strings(missingIDs)
		for _, id := range missingIDs {
			tasks = appendWithdrawTask(tasks, &scheduled, withdrawSweepTask{instanceID: id})
		}
	}
	if len(tasks) == 0 {
		return
	}
	if len(tasks) == 1 {
		if ctx.Err() == nil {
			a.tryWithdrawInstance(ctx, tasks[0].instanceID, tasks[0].snapshotAI, tasks[0].slot)
		}
		return
	}
	workers := min(len(tasks), maxReconcileConcurrency)
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= len(tasks) {
					return
				}
				t := tasks[idx]
				a.tryWithdrawInstance(ctx, t.instanceID, t.snapshotAI, t.slot)
			}
		}()
	}
	wg.Wait()
}

func unfinishedWithdrawAttempt(ai *v1alpha1.AgentInstance) string {
	if ai == nil {
		return ""
	}
	if ai.Spec.Running && ai.Status.Phase == v1alpha1.PhaseFailed &&
		strings.HasPrefix(ai.Status.Message, k8s.MessageUnschedulable) && ai.Status.ObservedAttemptID == ai.Spec.AttemptID {
		return ai.Spec.AttemptID
	}
	if !ai.Spec.Running && strings.HasSuffix(ai.Spec.AttemptID, withdrawSuffix) {
		if withdrawalSettledStopped(ai, ai.Spec.AttemptID) {
			return ""
		}
		return strings.TrimSuffix(ai.Spec.AttemptID, withdrawSuffix)
	}
	return ""
}

func (a *Agent) tryWithdrawInstance(ctx context.Context, instanceID string, snapshotAI *v1alpha1.AgentInstance, slot *v1alpha1.AgentInstance) {
	a.mu.Lock()
	inFlight := len(a.ensuring[instanceID]) > 0
	a.mu.Unlock()
	if inFlight {
		return
	}
	unlock, ok := a.tryLockInstance(instanceID)
	if !ok {
		return
	}
	defer unlock()

	pendingEntry := a.pendingWithdrawalEntry(instanceID)
	expectedAttempt := pendingEntry.attemptID
	expectedFenceSeq := pendingEntry.fenceSeq
	resourceVersion := ""
	if expectedAttempt != "" {
		if snapshotAI != nil && snapshotAI.Spec.Running && snapshotAI.Spec.AttemptID == expectedAttempt {
			resourceVersion = snapshotAI.ResourceVersion
			if expectedFenceSeq == 0 {
				expectedFenceSeq = k8s.FenceSeqForAttempt(snapshotAI.Annotations, snapshotAI.Spec.AttemptID)
			}
		} else if snapshotAI != nil && expectedFenceSeq == 0 && snapshotAI.Spec.AttemptID == expectedAttempt+withdrawSuffix {
			expectedFenceSeq = k8s.FenceSeqForAttempt(snapshotAI.Annotations, snapshotAI.Spec.AttemptID)
		}
	} else if crAttempt := unfinishedWithdrawAttempt(snapshotAI); crAttempt != "" {
		expectedAttempt = crAttempt
		expectedFenceSeq = k8s.FenceSeqForAttempt(snapshotAI.Annotations, snapshotAI.Spec.AttemptID)
		if snapshotAI.Spec.Running && snapshotAI.Spec.AttemptID == expectedAttempt {
			resourceVersion = snapshotAI.ResourceVersion
		}
	} else {
		return
	}

	withdrawID := expectedAttempt + withdrawSuffix
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	updated, _, err := a.inst.WithdrawAttempt(sctx, instanceID, expectedAttempt, resourceVersion, withdrawID)
	cancel()
	if errors.Is(err, k8s.ErrNotFound) {
		a.clearPendingWithdrawal(instanceID, expectedAttempt)
		return
	}
	if err != nil {
		a.rememberPendingWithdrawal(instanceID, expectedAttempt, expectedFenceSeq)
		a.logger.Warn("retry pending unschedulable withdrawal", "instance_id", instanceID, "attempt_id", expectedAttempt, "error", err)
		return
	}
	fctx, fcancel := context.WithTimeout(ctx, 5*time.Second)
	live, findErr := a.inst.FindDirect(fctx, instanceID)
	fcancel()
	if errors.Is(findErr, k8s.ErrNotFound) {
		a.clearPendingWithdrawal(instanceID, expectedAttempt)
		return
	}
	if findErr != nil || live == nil {
		a.rememberPendingWithdrawal(instanceID, expectedAttempt, expectedFenceSeq)
		if updated != nil && slot != nil {
			*slot = *updated
		}
		return
	}
	if slot != nil {
		*slot = *live
	}
	if withdrawalSettledStopped(live, withdrawID) ||
		(live.Spec.AttemptID != expectedAttempt && live.Spec.AttemptID != withdrawID &&
			!k8s.IsSupersededAttempt(live.Spec.AttemptID, k8s.FenceSeqForAttempt(live.Annotations, live.Spec.AttemptID), expectedAttempt, expectedFenceSeq)) {
		a.clearPendingWithdrawal(instanceID, expectedAttempt)
		return
	}
	a.rememberPendingWithdrawal(instanceID, expectedAttempt, expectedFenceSeq)
}

type settledStopPromo struct {
	instanceID  string
	opID        string
	fenceSeq    uint64
	needDurable bool
	migID       string
	migRole     tunnelv1.MigrationLeaseRole
	migFenceSeq uint64
}

func (a *Agent) reconcileSettledStops(ctx context.Context, list []v1alpha1.AgentInstance) {
	a.mu.Lock()
	a.ensureAmbiguousStopIndexLocked()
	if len(a.ambiguousStopIDs) == 0 {
		a.mu.Unlock()
		return
	}
	seenAmbig := make(map[string]struct{}, len(a.ambiguousStopIDs))
	var (
		readyPromos   []settledStopPromo
		missingProbes []settledStopPromo
	)
	for i := range list {
		ai := &list[i]
		id := ai.Spec.InstanceID
		if _, isAmbig := a.ambiguousStopIDs[id]; !isAmbig {
			continue
		}
		seenAmbig[id] = struct{}{}
		if !isStoppedAttemptCR(ai, ai.Spec.AttemptID) {
			continue
		}
		opID := ai.Spec.AttemptID
		pr := a.pendingResults[id]
		lr := a.lastResults[id]
		matchPend := pr != nil && pr.ambiguousStopErr && pr.res != nil && pr.res.GetOperationId() == opID
		matchLast := lr != nil && lr.ambiguousStopErr && lr.res != nil && lr.res.GetOperationId() == opID
		if !matchPend && !matchLast {
			continue
		}
		var (
			fence       uint64
			reqDurable  bool
			crBacked    = ai.DeletionTimestamp.IsZero()
			migID       string
			migRole     tunnelv1.MigrationLeaseRole
			migFenceSeq uint64
		)
		if matchPend {
			fence = pr.fenceSeq
			reqDurable = pr.requireDurableStopAck
			migID = pr.res.GetMigrationId()
			migRole = pr.res.GetMigrationLeaseRole()
			migFenceSeq = pr.res.GetMigrationFenceSeq()
		}
		if matchLast {
			if fence == 0 {
				fence = lr.fenceSeq
			}
			reqDurable = reqDurable || lr.requireDurableStopAck
			if migID == "" {
				migID = lr.res.GetMigrationId()
			}
			if migRole == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED {
				migRole = lr.res.GetMigrationLeaseRole()
			}
			if migFenceSeq == 0 {
				migFenceSeq = lr.res.GetMigrationFenceSeq()
			}
		}
		if fence == 0 {
			fence = k8s.FenceSeqForAttempt(ai.Annotations, opID)
		}
		item := settledStopPromo{
			instanceID:  id,
			opID:        opID,
			fenceSeq:    fence,
			needDurable: reqDurable,
			migID:       migID,
			migRole:     migRole,
			migFenceSeq: migFenceSeq,
		}
		if reqDurable && crBacked {
			missingProbes = append(missingProbes, item)
			continue
		}
		readyPromos = append(readyPromos, item)
	}
	for id := range a.ambiguousStopIDs {
		if _, ok := seenAmbig[id]; ok {
			continue
		}
		tr := a.pendingResults[id]
		if tr == nil || !tr.ambiguousStopErr || tr.res == nil || tr.res.GetOperationId() == "" {
			tr = a.lastResults[id]
		}
		if tr == nil || !tr.ambiguousStopErr || tr.res == nil || tr.res.GetOperationId() == "" {
			continue
		}
		reqDurable := tr.requireDurableStopAck
		migID := tr.res.GetMigrationId()
		migRole := tr.res.GetMigrationLeaseRole()
		migFenceSeq := tr.res.GetMigrationFenceSeq()
		if other := a.lastResults[id]; other != nil && other != tr && other.ambiguousStopErr && other.res != nil && other.res.GetOperationId() == tr.res.GetOperationId() {
			reqDurable = reqDurable || other.requireDurableStopAck
			if migID == "" {
				migID = other.res.GetMigrationId()
			}
			if migRole == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED {
				migRole = other.res.GetMigrationLeaseRole()
			}
			if migFenceSeq == 0 {
				migFenceSeq = other.res.GetMigrationFenceSeq()
			}
		}
		missingProbes = append(missingProbes, settledStopPromo{
			instanceID:  id,
			opID:        tr.res.GetOperationId(),
			fenceSeq:    tr.fenceSeq,
			needDurable: reqDurable,
			migID:       migID,
			migRole:     migRole,
			migFenceSeq: migFenceSeq,
		})
	}
	a.mu.Unlock()

	if len(missingProbes) > 0 {
		sort.Slice(missingProbes, func(i, j int) bool { return missingProbes[i].instanceID < missingProbes[j].instanceID })
		probeOne := func(p settledStopPromo) bool {
			if ctx.Err() != nil {
				return false
			}
			fctx, fcancel := context.WithTimeout(ctx, 5*time.Second)
			ai, err := a.inst.FindDirect(fctx, p.instanceID)
			fcancel()
			if errors.Is(err, k8s.ErrNotFound) {
				if a.hasResidualResources(ctx, p.instanceID) {
					return false
				}
				a.clearPendingWithdrawal(p.instanceID, "")
				return true
			}
			if err == nil && ai != nil && isStoppedAttemptCR(ai, p.opID) {
				a.clearPendingWithdrawal(p.instanceID, "")
				return true
			}
			return false
		}
		if len(missingProbes) == 1 {
			if probeOne(missingProbes[0]) {
				readyPromos = append(readyPromos, missingProbes[0])
			}
		} else {
			probeReady := make([]bool, len(missingProbes))
			workers := min(len(missingProbes), maxReconcileConcurrency)
			var next atomic.Int64
			var wg sync.WaitGroup
			wg.Add(workers)
			for range workers {
				go func() {
					defer wg.Done()
					for {
						if ctx.Err() != nil {
							return
						}
						idx := int(next.Add(1) - 1)
						if idx >= len(missingProbes) {
							return
						}
						probeReady[idx] = probeOne(missingProbes[idx])
					}
				}()
			}
			wg.Wait()
			for i, ok := range probeReady {
				if ok {
					readyPromos = append(readyPromos, missingProbes[i])
				}
			}
		}
	}

	if len(readyPromos) == 0 || ctx.Err() != nil {
		return
	}
	hasStore := a.hasResultStore()
	var (
		durablePromos []settledStopPromo
		memPromos     []settledStopPromo
	)
	for _, item := range readyPromos {
		if item.needDurable && hasStore {
			durablePromos = append(durablePromos, item)
		} else {
			memPromos = append(memPromos, item)
		}
	}
	if len(durablePromos) > 0 {
		a.recordPromotedDurableStopsBatch(ctx, durablePromos)
	}
	if len(memPromos) > 0 && ctx.Err() == nil {
		a.mu.Lock()
		for _, item := range memPromos {
			okRes := &tunnelv1.OperationResult{
				OperationId:        item.opID,
				Ok:                 true,
				MigrationId:        item.migID,
				MigrationLeaseRole: item.migRole,
				MigrationFenceSeq:  item.migFenceSeq,
			}
			_, preserveStoreHasPending := a.storePendingIDs[item.instanceID]
			if cur := a.pendingResults[item.instanceID]; cur != nil {
				preserveStoreHasPending = preserveStoreHasPending || cur.storeHasPending || cur.persisted
			}
			if a.promoteResultOrderForLocked(item.instanceID, item.needDurable) {
				promoted := &trackedOperatorResult{
					res:                   okRes,
					fenceSeq:              item.fenceSeq,
					storeHasPending:       preserveStoreHasPending,
					durableRequired:       item.needDurable,
					requireDurableStopAck: item.needDurable,
				}
				a.pendingResults[item.instanceID] = promoted
				a.lastResults[item.instanceID] = promoted
				a.syncAmbiguousStopIDLocked(item.instanceID)
			}
		}
		a.updateTrackedLensLocked()
		a.mu.Unlock()
	}
}

func (a *Agent) Reconcile(ctx context.Context) *tunnelv1.ReconcileReport {
	listCtx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	list, err := a.inst.List(listCtx)
	if err != nil {
		a.logger.WarnContext(ctx, "reconcile", "error", err)
		replayCtx, replayCancel := context.WithTimeout(ctx, statusTimeout)
		a.ReplayResults(replayCtx, false)
		replayCancel()
		return nil
	}
	a.sweepPendingWithdrawals(listCtx, list)
	a.reconcileSettledStops(listCtx, list)
	r := &tunnelv1.ReconcileReport{Instances: make([]*tunnelv1.InstanceStatus, 0, len(list))}
	seen := make(map[string]struct{}, len(list))
	for i := range list {
		seen[list[i].Spec.InstanceID] = struct{}{}
		r.Instances = append(r.Instances, statusOf(&list[i]))
	}
	if rl, ok := a.inst.(residualInstanceLister); ok {
		residualIDs, rerr := rl.ListResidualInstanceIDs(listCtx)
		if rerr != nil {
			a.logger.WarnContext(ctx, "reconcile residual resources", "error", rerr)
			replayCtx, replayCancel := context.WithTimeout(ctx, statusTimeout)
			a.ReplayResults(replayCtx, false)
			replayCancel()
			return nil
		}
		for _, id := range residualIDs {
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			r.Instances = append(r.Instances, &tunnelv1.InstanceStatus{
				InstanceId: id,
				State:      StateDeleting,
				Detail:     "Deleting",
			})
		}
	}
	replayCtx, replayCancel := context.WithTimeout(ctx, statusTimeout)
	a.ReplayResults(replayCtx, false)
	replayCancel()
	return r
}

func (a *Agent) Heartbeat() *tunnelv1.Heartbeat {
	hb := &tunnelv1.Heartbeat{HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1}, ActiveBuilds: a.activeBuilds()}
	ctx, cancel := context.WithTimeout(a.leaderContext(), 5*time.Second)
	defer cancel()
	list, err := a.inst.List(ctx)
	if err != nil {
		a.logger.Warn("collect usage", "error", err)
		return hb
	}
	a.sweepPendingWithdrawals(ctx, list)
	var pendingAttempts map[string]string
	a.mu.Lock()
	if len(a.pendingWithdrawals) > 0 {
		pendingAttempts = make(map[string]string, len(a.pendingWithdrawals))
		for id, pw := range a.pendingWithdrawals {
			pendingAttempts[id] = pw.attemptID
		}
	}
	a.mu.Unlock()
	used := &tunnelv1.Resources{}
	var running int32
	for i := range list {
		if list[i].Status.Phase == v1alpha1.PhaseRunning && list[i].Spec.Running && list[i].DeletionTimestamp.IsZero() &&
			ephemeralAttemptSettled(&list[i]) &&
			(list[i].Spec.AttemptID == "" || pendingAttempts[list[i].Spec.InstanceID] != list[i].Spec.AttemptID) {
			used.CpuMillis += list[i].Spec.Resources.CPUMillis
			used.MemoryBytes += list[i].Spec.Resources.MemoryBytes
			running++
		}
	}
	hb.Used, hb.RunningInstances = used, running
	return hb
}

func (a *Agent) NodeInfo() *tunnelv1.NodeInfo {
	lctx := a.leaderContext()
	if lctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(lctx, 20*time.Second)
	defer cancel()
	n := a.info(ctx)
	if n != nil {
		n.DurableStopAck = true
		_, n.DataProtection = a.inst.(homeVerifier)
		n.InPlaceIdentityRepair = false
	}
	return n
}

func (a *Agent) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	return a.inst.Dial(ctx, instanceID, port)
}

func statusOf(ai *v1alpha1.AgentInstance) *tunnelv1.InstanceStatus {
	if !ai.DeletionTimestamp.IsZero() {
		return &tunnelv1.InstanceStatus{InstanceId: ai.Spec.InstanceID, State: StateDeleting, Detail: "Deleting"}
	}
	st := &tunnelv1.InstanceStatus{InstanceId: ai.Spec.InstanceID, State: StateStopped, Detail: ai.Status.Phase}
	if !ai.Spec.Running && strings.HasSuffix(ai.Spec.AttemptID, withdrawSuffix) {
		if origAttempt := strings.TrimSuffix(ai.Spec.AttemptID, withdrawSuffix); origAttempt != "" {
			if withdrawalSettledStopped(ai, ai.Spec.AttemptID) {
				st.Detail = v1alpha1.PhaseStopped + ": [withdrawn_attempt=" + origAttempt + "]"
				return st
			}
			st.Detail = ai.Status.Phase + ": [withdrawing_attempt=" + origAttempt + "]"
			if ai.Status.Message != "" {
				st.Detail += " " + ai.Status.Message
			}
			return st
		}
	}
	if !ai.Spec.Running && ai.Status.Phase == v1alpha1.PhaseStopped &&
		ai.Spec.AttemptID != "" && ai.Status.ObservedAttemptID == ai.Spec.AttemptID {
		st.Detail = provider.FormatStopAttemptDetail(ai.Spec.AttemptID, ai.Status.Message)
		return st
	}
	if ai.Status.Message != "" {
		if ai.Status.Phase == v1alpha1.PhaseFailed && strings.HasPrefix(ai.Status.Message, k8s.MessageUnschedulable) && ai.Status.ObservedAttemptID != "" {
			st.Detail += ": [attempt=" + ai.Status.ObservedAttemptID + "] " + ai.Status.Message
		} else {
			st.Detail += ": " + ai.Status.Message
		}
	}
	if ai.Spec.Running && ai.Status.Phase == v1alpha1.PhaseRunning {
		if ephemeralAttemptSettled(ai) {
			st.State = StateRunning
		} else {
			st.Detail = v1alpha1.PhasePending + ": updating the pod"
		}
	}
	return st
}

func ephemeralAttemptSettled(ai *v1alpha1.AgentInstance) bool {
	if ai == nil || !ai.Spec.Ephemeral || ai.Spec.AttemptID == "" {
		return true
	}
	return ai.Status.ObservedAttemptID == ai.Spec.AttemptID
}

func errorCode(err error) string {
	var authErr *migrationlease.AuthError
	if errors.As(err, &authErr) && authErr.Code != "" {
		return authErr.Code
	}
	switch {
	case errors.Is(err, provider.ErrDataAuthorization):
		return provider.CodeDataAuthorization
	case errors.Is(err, provider.ErrDataProtectionUnsupported):
		return provider.CodeDataProtectionUnsupported
	case errors.Is(err, errUnschedulable):
		return provider.CodeUnschedulable
	case errors.Is(err, provider.ErrStaleStop):
		return provider.CodeStaleStop
	case errors.Is(err, provider.ErrStopNotDispatched):
		return provider.CodeStopNotDispatched
	case errors.Is(err, k8s.ErrAttemptSuperseded):
		return "ATTEMPT_SUPERSEDED"
	case errors.Is(err, k8s.ErrNotFound):
		return "INSTANCE_NOT_FOUND"
	case errors.Is(err, k8s.ErrRegistrySecretForbidden):
		return provider.CodeRegistrySecretForbidden
	case errors.Is(err, context.DeadlineExceeded):
		return "TIMEOUT"
	}
	return "PROVIDER_ERROR"
}
