package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	idleDrainHolderPrefix    = "idle:"
	idleRestartModelPrefix   = "idle:model:"
	idleRestartRolloutPrefix = "idle:rollout:"
	idleRestartSessionPrefix = "idle:session:"
)

var errIdleDrainHolderLost = errors.New("idle drain holder ownership lost")

type IdleDrainResult struct {
	Drained  bool
	Holder   string
	RunOpID  string
	Activity runtimeagent.Activity
	Reason   string
}

func isSystemDrainTrackedOp(op sqlc.Operation) bool {
	return op.ActorType == "system" && (op.Type == OpRestart || op.Type == OpHibernate || op.Type == OpSnapshot)
}

func isIdleDrainHolder(holder string) bool {
	return strings.HasPrefix(holder, idleDrainHolderPrefix)
}

func clampActivityTime(t, now time.Time) time.Time {
	t = t.UTC()
	if t.After(now) {
		return now
	}
	return t
}

func (c *Controller) SetLifecyclePolicySource(source func(context.Context, sqlc.AgentInstance) (domain.Lifecycle, error)) {
	c.lifecyclePolicy = source
}

func (c *Controller) lifecyclePolicyFor(ctx context.Context, inst sqlc.AgentInstance) (domain.Lifecycle, error) {
	if c.lifecyclePolicy == nil {
		return domain.PlatformLifecycleDefaults(), nil
	}
	return c.lifecyclePolicy(ctx, inst)
}

func RuntimeRunOpID(inst sqlc.AgentInstance) string { return runtimeRunOpID(inst) }

func SameRuntimeRun(prev, cur sqlc.AgentInstance, runOpID string) bool {
	if runOpID == "" {
		return true
	}
	curRun := runtimeRunOpID(cur)
	if strings.HasPrefix(runOpID, oginit.BootRunPrefix) {
		return curRun == "" && cur.StateChangedAt.Time.Equal(prev.StateChangedAt.Time)
	}
	return curRun == runOpID
}

func (c *Controller) AcquireIdleDrain(ctx context.Context, inst sqlc.AgentInstance) (IdleDrainResult, error) {
	return c.acquireIdleDrainWithPrefix(ctx, inst, idleDrainHolderPrefix)
}

func (c *Controller) AcquireIdleRestartDrain(ctx context.Context, inst sqlc.AgentInstance, kind string) (IdleDrainResult, error) {
	prefix := idleDrainHolderPrefix
	switch kind {
	case "model":
		prefix = idleRestartModelPrefix
	case "rollout":
		prefix = idleRestartRolloutPrefix
	case "session":
		prefix = idleRestartSessionPrefix
	}
	return c.acquireIdleDrainWithPrefix(ctx, inst, prefix)
}

func (c *Controller) acquireIdleDrainWithPrefix(ctx context.Context, inst sqlc.AgentInstance, prefix string) (IdleDrainResult, error) {
	holder := prefix + ids.New(ids.Operation)
	runOpID := runtimeRunOpID(inst)
	if runOpID == "" {
		sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
		if st, serr := c.agent(inst).Status(sctx); serr == nil && strings.HasPrefix(st.DrainRunID, oginit.BootRunPrefix) {
			runOpID = st.DrainRunID
		}
		scancel()
	}
	if err := c.persistCapabilityDrainHolder(ctx, inst, runOpID, holder); err != nil {
		c.o.Logger.WarnContext(ctx, "defer idle drain: persist drain holder failed", "instance_id", inst.ID, "error", err)
		return IdleDrainResult{Reason: "persist_holder_failed"}, nil
	}
	dctx, cancel := context.WithTimeout(ctx, drainCallTimeout)
	res, derr := c.agent(inst).DrainIfIdleFor(dctx, holder, runOpID)
	cancel()
	switch {
	case derr == nil:
		if !res.Drained || !res.RuntimeRunning || !res.Settled {
			if res.Drained || res.RollbackPending {
				_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
			} else if delErr := c.deleteCapabilityDrainHolder(context.WithoutCancel(ctx), inst.TenantID, holder); delErr != nil {
				_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
			}
			_, reason := res.Activity.BusyWorkReason()
			if reason == "" {
				if res.Busy {
					reason = "busy"
				} else {
					reason = "drain_not_settled"
				}
			}
			return IdleDrainResult{Drained: false, Activity: res.Activity, Reason: reason}, nil
		}
		if busy, reason := res.Activity.BusyWorkReason(); busy {
			_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
			return IdleDrainResult{Drained: false, Activity: res.Activity, Reason: reason}, nil
		}
		return IdleDrainResult{Drained: true, Holder: holder, RunOpID: runOpID, Activity: res.Activity}, nil

	case errors.Is(derr, runtimeagent.ErrStaleRunOp):
		if delErr := c.deleteCapabilityDrainHolder(context.WithoutCancel(ctx), inst.TenantID, holder); delErr != nil {
			_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
		}
		return IdleDrainResult{Drained: false, Reason: "stale_run_op"}, nil

	case errors.Is(derr, runtimeagent.ErrDrainIfIdleUnsupported):
		return c.acquireIdleDrainLegacy(ctx, inst, holder, runOpID)

	default:
		c.o.Logger.WarnContext(ctx, "defer idle drain: conditional drain request failed",
			"instance_id", inst.ID, "error", derr)
		_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
		return IdleDrainResult{Drained: false, Reason: "drain_failed"}, nil
	}
}

func (c *Controller) acquireIdleDrainLegacy(ctx context.Context, inst sqlc.AgentInstance, holder, runOpID string) (IdleDrainResult, error) {
	sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
	st, serr := c.agent(inst).Status(sctx)
	scancel()
	if serr != nil {
		if delErr := c.deleteCapabilityDrainHolder(context.WithoutCancel(ctx), inst.TenantID, holder); delErr != nil {
			_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
		}
		return IdleDrainResult{Drained: false, Reason: "status_unavailable"}, nil
	}
	if !st.Undrain {
		if delErr := c.deleteCapabilityDrainHolder(context.WithoutCancel(ctx), inst.TenantID, holder); delErr != nil {
			c.o.Logger.WarnContext(ctx, "delete unused idle drain holder on legacy runtime", "instance_id", inst.ID, "error", delErr)
		}
		return IdleDrainResult{Drained: false, Reason: "undrain_unsupported"}, nil
	}
	dctx, dcancel := context.WithTimeout(ctx, drainCallTimeout)
	dres, derr := c.agent(inst).DrainFor(dctx, holder, runOpID)
	dcancel()
	if errors.Is(derr, runtimeagent.ErrStaleRunOp) {
		if delErr := c.deleteCapabilityDrainHolder(context.WithoutCancel(ctx), inst.TenantID, holder); delErr != nil {
			_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
		}
		return IdleDrainResult{Drained: false, Reason: "stale_run_op"}, nil
	}
	if derr != nil || !dres.RuntimeRunning || !dres.Settled {
		_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
		return IdleDrainResult{Drained: false, Reason: "drain_not_settled"}, nil
	}
	act, aerr := c.Activity(ctx, inst)
	if aerr != nil {
		_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
		return IdleDrainResult{Drained: false, Reason: "activity_unknown"}, nil
	}
	if busy, reason := act.BusyWorkReason(); busy {
		_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
		return IdleDrainResult{Drained: false, Activity: act, Reason: reason}, nil
	}
	return IdleDrainResult{Drained: true, Holder: holder, RunOpID: runOpID, Activity: act}, nil
}

func (c *Controller) ReleaseIdleDrain(ctx context.Context, inst sqlc.AgentInstance, holder, runOpID, pendingOpID string, commitErr error) error {
	if holder == "" {
		return nil
	}
	rctx := context.WithoutCancel(ctx)
	if pendingOpID != "" {
		persisted, known := c.checkRestartOperationPersisted(rctx, inst.TenantID, inst.ID, pendingOpID)
		if persisted {
			return nil
		}
		if known || isConfirmedPostgresRollback(commitErr) {
			return c.releaseOrScheduleDrainHolder(rctx, inst, runOpID, holder, "")
		}
		c.o.Logger.WarnContext(ctx, "idle drain commit outcome unknown; scheduling durable holder reconciliation",
			"instance_id", inst.ID, "operation_id", pendingOpID, "error", commitErr)
		return c.releaseOrScheduleDrainHolder(rctx, inst, runOpID, holder, pendingOpID)
	}
	return c.releaseOrScheduleDrainHolder(rctx, inst, runOpID, holder, "")
}

func (c *Controller) loadDrainHolderForOp(ctx context.Context, op sqlc.Operation) (sqlc.CapabilityDrainHolder, bool, error) {
	var (
		holderRow sqlc.CapabilityDrainHolder
		hasHolder bool
	)
	if err := c.o.Store.WithScope(ctx, store.Scope{TenantID: op.TenantID}, func(q *sqlc.Queries) error {
		row, qerr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
			TenantID:    op.TenantID,
			RestartOpID: op.ID,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return qerr
		}
		holderRow = row
		hasHolder = true
		return nil
	}); err != nil {
		return sqlc.CapabilityDrainHolder{}, false, err
	}
	return holderRow, hasHolder, nil
}

func (c *Controller) idleHibernateActivityClear(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, now time.Time) (act runtimeagent.Activity, idle bool, touchAt time.Time, reason string) {
	act, actErr := c.Activity(ctx, inst)
	if actErr != nil {
		return act, false, time.Time{}, "activity_unknown"
	}
	policy, perr := c.lifecyclePolicyFor(ctx, inst)
	if perr != nil {
		return act, false, time.Time{}, "lifecycle_policy_unavailable"
	}
	if policy.IdleTimeoutMinutes == domain.NeverHibernate {
		return act, false, time.Time{}, "never_hibernate"
	}
	idleTimeout := time.Duration(policy.IdleTimeoutMinutes) * time.Minute
	if inst.LastActiveAt.Valid && op.CreatedAt.Valid &&
		inst.LastActiveAt.Time.After(op.CreatedAt.Time) &&
		!inst.LastActiveAt.Time.After(now) {
		return act, false, time.Time{}, "recent_activity"
	}
	if busy, busyReason := IdleHibernateBusy(act, nil, policy, now); busy {
		return act, false, now, busyReason
	}
	if act.LastWorkEndedAt != nil {
		ended := clampActivityTime(act.LastWorkEndedAt.UTC(), now)
		if ended.Add(idleTimeout).After(now) {
			var touch time.Time
			if !inst.LastActiveAt.Valid || ended.After(inst.LastActiveAt.Time) {
				touch = ended
			}
			return act, false, touch, "recent_work_ended"
		}
	}
	return act, true, time.Time{}, ""
}

func (c *Controller) idleRestartActivityClear(ctx context.Context, inst sqlc.AgentInstance, holder string, now time.Time) (act runtimeagent.Activity, idle bool) {
	act, actErr := c.Activity(ctx, inst)
	if ActivityInUse(act, actErr) {
		return act, false
	}
	if strings.HasPrefix(holder, idleRestartSessionPrefix) {
		if act.NextScheduledRunAt != nil {
			delta := act.NextScheduledRunAt.Sub(now)
			if delta >= -ScheduledRunHold && delta < ScheduledRunHold {
				return act, false
			}
		}
		return act, true
	}
	if act.LastWorkEndedAt != nil {
		ended := clampActivityTime(act.LastWorkEndedAt.UTC(), now)
		if now.Sub(ended) < domain.ScheduledSnapshotIdle {
			return act, false
		}
	}
	return act, true
}

type trackedStopVerifySpec struct {
	label                 string
	readyOutcome          autoRestartVerifyOutcome
	requireFenceFirstStop bool
	unfencedDeferMsg      string
	unreachableMsg        string
	checkIdle             func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, holderRow sqlc.CapabilityDrainHolder, fromUnacked bool) bool
	logDefer              func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, derr error, res runtimeagent.DrainResult)
	deferFn               func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, holderRow sqlc.CapabilityDrainHolder, staleRunOp bool, errMsg string) (autoRestartVerifyOutcome, next, error)
}

func (c *Controller) verifyTrackedStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance,
	holderRow sqlc.CapabilityDrainHolder, retryPhase string, spec trackedStopVerifySpec,
) (autoRestartVerifyOutcome, next, error) {
	if inst.DesiredState != "running" {
		return autoRestartVerifyNone, next{}, nil
	}
	if holderRow.UnackedStopAttempt > 0 {
		if inst.ActualState == "stopped" || inst.ActualState == "missing" {
			if attemptID, ok := provider.StopAttemptConfirmed(inst.ActualDetail); ok && stopAttemptMatchesOp(attemptID, op) {
				c.o.Logger.InfoContext(ctx, spec.label+" stop confirmed via node reconcile tag",
					"instance_id", inst.ID, "operation_id", op.ID, "attempt_id", attemptID)
				n, serr := c.stopped(ctx, op, inst)
				return autoRestartVerifyRetry, n, serr
			}
		}
		stopped, known, inspErr := c.providerConfirmStopped(ctx, inst)
		if inspErr == nil && known && stopped {
			c.o.Logger.WarnContext(ctx, "unacknowledged "+spec.label+" stop reconciled via provider inspection",
				"instance_id", inst.ID, "operation_id", op.ID, "unacked_attempt", holderRow.UnackedStopAttempt)
			n, serr := c.stopped(ctx, op, inst)
			return autoRestartVerifyRetry, n, serr
		}
		if !c.providerStopGenerationFenced(ctx, inst) {
			c.o.Logger.WarnContext(ctx, "keeping "+spec.label+" pending on non-generation-fenced provider: refusing stacked second stop",
				"instance_id", inst.ID, "operation_id", op.ID, "unacked_attempt", holderRow.UnackedStopAttempt,
				"provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr)
			return autoRestartVerifyRetry, waitFor(c.o.PollInterval), nil
		}
		dctx, dcancel := context.WithTimeout(ctx, drainCallTimeout)
		dres, derr := c.agent(inst).DrainFor(dctx, holderRow.Holder, holderRow.RunOpID)
		dcancel()
		if derr == nil && dres.RuntimeRunning && dres.Settled && spec.checkIdle(ctx, op, inst, holderRow, true) {
			c.o.Logger.InfoContext(ctx, spec.label+" runtime drained on retry after ambiguous stop error",
				"instance_id", inst.ID, "operation_id", op.ID, "unacked_attempt", holderRow.UnackedStopAttempt)
			return spec.readyOutcome, next{}, nil
		}
		c.o.Logger.WarnContext(ctx, "keeping "+spec.label+" pending: unacknowledged stop attempt has not reconciled",
			"instance_id", inst.ID, "operation_id", op.ID, "unacked_attempt", holderRow.UnackedStopAttempt,
			"provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr, "drain_error", derr)
		return autoRestartVerifyRetry, waitFor(c.o.PollInterval), nil
	}

	if spec.requireFenceFirstStop && !c.providerStopGenerationFenced(ctx, inst) {
		c.o.Logger.InfoContext(ctx, "defer "+spec.label+" before first stop: target does not advertise generation-fenced stop",
			"instance_id", inst.ID, "operation_id", op.ID, "node_id", inst.NodeID.String)
		return spec.deferFn(ctx, op, inst, holderRow, false, spec.unfencedDeferMsg)
	}

	dctx, cancel := context.WithTimeout(ctx, drainCallTimeout)
	res, derr := c.agent(inst).DrainFor(dctx, holderRow.Holder, holderRow.RunOpID)
	cancel()
	staleRunOp := errors.Is(derr, runtimeagent.ErrStaleRunOp)
	var statusErr *runtimeagent.StatusError
	drainHTTPStatus := errors.As(derr, &statusErr)
	if derr == nil && res.RuntimeRunning && res.Settled {
		if spec.checkIdle(ctx, op, inst, holderRow, false) {
			c.o.Logger.InfoContext(ctx, spec.label+" verified drained and idle",
				"instance_id", inst.ID, "operation_id", op.ID, "runtime_running", res.RuntimeRunning)
			return spec.readyOutcome, next{}, nil
		}
	} else if !staleRunOp && op.Attempts > 0 && derr != nil && !drainHTTPStatus {
		_, actErr := c.Activity(ctx, inst)
		var actStatusErr *runtimeagent.StatusError
		runtimeReachable := actErr == nil || errors.As(actErr, &actStatusErr)
		if !runtimeReachable {
			stopped, known, inspErr := c.providerConfirmStopped(ctx, inst)
			if inspErr == nil && known && stopped {
				c.o.Logger.WarnContext(ctx, "proceeding with idempotent "+spec.label+" stop retry: provider confirmed stopped",
					"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts, "drain_error", derr)
				return spec.readyOutcome, next{}, nil
			}
			c.o.Logger.WarnContext(ctx, "retrying pre-stop probe: runtime unreachable and provider stop state unconfirmed after prior stop attempt",
				"instance_id", inst.ID, "operation_id", op.ID, "attempts", op.Attempts, "phase_attempts", op.PhaseAttempts,
				"drain_error", derr, "provider_stopped", stopped, "provider_known", known, "inspect_error", inspErr)
			op.PhaseAttempts++
			n, rerr := c.retryOrFail(ctx, op, inst, retryPhase, ReasonNodeUnavailable, spec.unreachableMsg)
			return autoRestartVerifyRetry, n, rerr
		}
	}
	spec.logDefer(ctx, op, inst, derr, res)
	return spec.deferFn(ctx, op, inst, holderRow, staleRunOp, "")
}

type trackedOpDeferSpec struct {
	expectedPhase  string
	staleRunOp     bool
	errorCode      string
	errorMessage   string
	wrapLabel      string
	onlyRestarting bool
	beforeFinish   func(ctx context.Context, q *sqlc.Queries, cur sqlc.AgentInstance, curOp sqlc.Operation) error
	afterFinish    func(ctx context.Context, q *sqlc.Queries, cur sqlc.AgentInstance) error
}

func (c *Controller) deferTrackedOp(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance,
	holderRow sqlc.CapabilityDrainHolder, spec trackedOpDeferSpec,
) (autoRestartVerifyOutcome, next, error) {
	wantDefault := false
	alreadyFinished := false
	hasUnackedStop := false
	phaseAdvanced := false
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		wantDefault = false
		alreadyFinished = false
		hasUnackedStop = false
		phaseAdvanced = false
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: op.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			if err := q.DeleteCapabilityDrainHolder(ctx, sqlc.DeleteCapabilityDrainHolderParams{
				TenantID: op.TenantID, Holder: holderRow.Holder,
			}); err != nil {
				return err
			}
			_, err = q.FinishOperation(ctx, sqlc.FinishOperationParams{
				TenantID: op.TenantID, ID: op.ID, Status: OpStatusFailed, ErrorCode: ReasonInstanceNotFound, ErrorMessage: "the instance no longer exists",
			})
			alreadyFinished = true
			return err
		}
		if err != nil {
			return err
		}
		curOp, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (curOp.Status == OpStatusSucceeded || curOp.Status == OpStatusFailed)) {
			alreadyFinished = true
			return nil
		}
		if err != nil {
			return err
		}
		phase := op.Phase
		if phase == "" {
			phase = spec.expectedPhase
		}
		if curOp.Attempts != op.Attempts || (phase != "" && curOp.Phase != phase) {
			phaseAdvanced = true
			return nil
		}
		if curHolder, herr := q.GetCapabilityDrainHolderByRestartOp(ctx, sqlc.GetCapabilityDrainHolderByRestartOpParams{
			TenantID: op.TenantID, RestartOpID: op.ID,
		}); errors.Is(herr, pgx.ErrNoRows) {
			phaseAdvanced = true
			return nil
		} else if herr == nil && curHolder.UnackedStopAttempt > 0 {
			hasUnackedStop = true
			return nil
		} else if herr != nil {
			return herr
		}
		if cur.DesiredState != "running" {
			wantDefault = true
			return nil
		}
		if spec.beforeFinish != nil {
			if err := spec.beforeFinish(ctx, q, cur, curOp); err != nil {
				return err
			}
		}
		shouldRevert := domain.CanTransitionOnAbort(domain.InstanceState(cur.State), domain.StateRunning)
		if spec.onlyRestarting {
			shouldRevert = cur.State == string(domain.StateRestarting)
		}
		if shouldRevert {
			if cur, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: cur.TenantID, ID: cur.ID, State: string(domain.StateRunning),
			}); err != nil {
				return err
			}
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{
			TenantID: op.TenantID, ID: op.ID, Status: OpStatusFailed,
			ErrorCode:    spec.errorCode,
			ErrorMessage: spec.errorMessage,
		}); err != nil {
			return err
		}
		if spec.afterFinish != nil {
			if err := spec.afterFinish(ctx, q, cur); err != nil {
				return err
			}
		}
		if spec.staleRunOp {
			return q.DeleteCapabilityDrainHolder(ctx, sqlc.DeleteCapabilityDrainHolderParams{
				TenantID: cur.TenantID, Holder: holderRow.Holder,
			})
		}
		if err := q.DeferCapabilityRestartDrainHolder(ctx, sqlc.DeferCapabilityRestartDrainHolderParams{
			TenantID: cur.TenantID, Holder: holderRow.Holder,
		}); err != nil {
			return err
		}
		if c.queue != nil {
			return c.queue.EnqueueCapabilityDrainReleaseTx(ctx, tx, CapabilityDrainReleaseArgs{
				TenantID:   cur.TenantID,
				InstanceID: cur.ID,
				RunOpID:    holderRow.RunOpID,
				Holder:     holderRow.Holder,
			})
		}
		return nil
	}); err != nil {
		return autoRestartVerifyDeferred, next{}, fmt.Errorf("%s %s: %w", spec.wrapLabel, op.ID, err)
	}
	if hasUnackedStop || phaseAdvanced {
		return autoRestartVerifyRetry, waitFor(c.o.PollInterval), nil
	}
	if wantDefault {
		return autoRestartVerifyNone, next{}, nil
	}
	c.clearConfig(op.ID)
	c.forgetStartupPause(op.ID)
	if !alreadyFinished && !spec.staleRunOp {
		_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, holderRow.RunOpID, holderRow.Holder, "")
	}
	return autoRestartVerifyDeferred, finished, nil
}

func (c *Controller) verifyIdleHibernateBeforeStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, retryPhase string) (autoRestartVerifyOutcome, next, error) {
	holderRow, hasHolder, err := c.loadDrainHolderForOp(ctx, op)
	if err != nil {
		return autoRestartVerifyDeferred, next{}, fmt.Errorf("load idle drain holder for %s: %w", op.ID, err)
	}
	if !hasHolder {
		return autoRestartVerifyNone, next{}, nil
	}
	var (
		act       runtimeagent.Activity
		touchAt   time.Time
		busyWhy   string
		checkDone bool
	)
	return c.verifyTrackedStop(ctx, op, inst, holderRow, retryPhase, trackedStopVerifySpec{
		label:          "idle hibernate",
		readyOutcome:   autoRestartVerifyReadyIdle,
		unreachableMsg: "could not confirm whether the instance stopped before retrying idle hibernation",
		checkIdle: func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, _ sqlc.CapabilityDrainHolder, fromUnacked bool) bool {
			var idleOK bool
			act, idleOK, touchAt, busyWhy = c.idleHibernateActivityClear(ctx, op, inst, timeNow())
			if !fromUnacked {
				checkDone = true
			}
			if idleOK {
				c.persistNextScheduledRunBestEffort(ctx, op, inst, act.NextScheduledRunAt)
			}
			return idleOK
		},
		logDefer: func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, derr error, res runtimeagent.DrainResult) {
			if !checkDone {
				c.o.Logger.WarnContext(ctx, "defer idle hibernation before stop: runtime drain check failed",
					"instance_id", inst.ID, "operation_id", op.ID, "error", derr,
					"runtime_running", res.RuntimeRunning, "settled", res.Settled,
					"running_effects", res.RunningEffects, "effects_due", res.EffectsDue)
				return
			}
			c.o.Logger.InfoContext(ctx, "defer idle hibernation before stop: runtime became active before stop",
				"instance_id", inst.ID, "operation_id", op.ID, "reason", busyWhy,
				"active_runs", act.ActiveRuns, "queued_runs", act.QueuedRuns, "background_tasks", act.BackgroundTasks,
				"terminal_processes", act.TerminalProcesses)
		},
		deferFn: func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, holderRow sqlc.CapabilityDrainHolder, staleRunOp bool, _ string) (autoRestartVerifyOutcome, next, error) {
			return c.deferIdleHibernate(ctx, op, inst, holderRow, staleRunOp, retryPhase, touchAt,
				"deferred idle hibernation because the runtime became active or could not be confirmed drained before stop")
		},
	})
}

func (c *Controller) verifyIdleRestartBeforeStop(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance,
	holderRow sqlc.CapabilityDrainHolder, retryPhase string,
) (autoRestartVerifyOutcome, next, error) {
	return c.verifyTrackedStop(ctx, op, inst, holderRow, retryPhase, trackedStopVerifySpec{
		label:          "idle restart",
		readyOutcome:   autoRestartVerifyReadyIdle,
		unreachableMsg: "could not confirm whether the instance stopped before retrying idle restart",
		checkIdle: func(ctx context.Context, _ sqlc.Operation, inst sqlc.AgentInstance, holderRow sqlc.CapabilityDrainHolder, _ bool) bool {
			_, idleOK := c.idleRestartActivityClear(ctx, inst, holderRow.Holder, timeNow())
			return idleOK
		},
		logDefer: func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, derr error, res runtimeagent.DrainResult) {
			c.o.Logger.InfoContext(ctx, "defer idle restart before stop: runtime became active or drain failed",
				"instance_id", inst.ID, "operation_id", op.ID, "error", derr, "settled", res.Settled)
		},
		deferFn: func(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, holderRow sqlc.CapabilityDrainHolder, staleRunOp bool, _ string) (autoRestartVerifyOutcome, next, error) {
			return c.deferIdleRestart(ctx, op, inst, holderRow, staleRunOp, retryPhase,
				"deferred idle restart because the runtime became active or could not be confirmed drained before stop")
		},
	})
}

func (c *Controller) deferIdleHibernate(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance,
	holderRow sqlc.CapabilityDrainHolder, staleRunOp bool, expectedPhase string, touchAt time.Time, errMsg string,
) (autoRestartVerifyOutcome, next, error) {
	return c.deferTrackedOp(ctx, op, inst, holderRow, trackedOpDeferSpec{
		expectedPhase: expectedPhase,
		staleRunOp:    staleRunOp,
		errorCode:     ReasonIdleHibernateDeferred,
		errorMessage:  errMsg,
		wrapLabel:     "defer idle hibernate",
		afterFinish: func(ctx context.Context, q *sqlc.Queries, cur sqlc.AgentInstance) error {
			if touchAt.IsZero() {
				return nil
			}
			return q.TouchInstanceActivity(ctx, sqlc.TouchInstanceActivityParams{
				TenantID: cur.TenantID, ID: cur.ID, At: pgtype.Timestamptz{Time: touchAt.UTC(), Valid: true},
			})
		},
	})
}

func (c *Controller) deferIdleRestart(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance,
	holderRow sqlc.CapabilityDrainHolder, staleRunOp bool, expectedPhase string, errMsg string,
) (autoRestartVerifyOutcome, next, error) {
	return c.deferTrackedOp(ctx, op, inst, holderRow, trackedOpDeferSpec{
		expectedPhase: expectedPhase,
		staleRunOp:    staleRunOp,
		errorCode:     ReasonIdleRestartDeferred,
		errorMessage:  errMsg,
		wrapLabel:     "defer idle restart",
		afterFinish: func(ctx context.Context, q *sqlc.Queries, cur sqlc.AgentInstance) error {
			if !strings.HasPrefix(holderRow.Holder, idleRestartModelPrefix) {
				return nil
			}
			return q.ClearInstanceModelPlatformRestarted(ctx, sqlc.ClearInstanceModelPlatformRestartedParams{
				TenantID: cur.TenantID, ID: cur.ID,
			})
		},
	})
}

func (c *Controller) recordNextScheduledRunBeforeHibernate(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) {
	if runtimeKnownInactive(inst.ActualState) {
		return
	}
	act, err := c.Activity(ctx, inst)
	if err != nil || !act.Known {
		return
	}
	c.persistNextScheduledRunBestEffort(ctx, op, inst, act.NextScheduledRunAt)
	if act.LastWorkEndedAt != nil {
		c.persistLastActiveBestEffort(ctx, op, inst, clampActivityTime(act.LastWorkEndedAt.UTC(), timeNow()))
	}
}

func (c *Controller) persistLastActiveBestEffort(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, at time.Time) {
	if err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
		return q.TouchInstanceActivity(ctx, sqlc.TouchInstanceActivityParams{
			TenantID: inst.TenantID, ID: inst.ID, At: pgtype.Timestamptz{Time: at.UTC(), Valid: true},
		})
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "persist last active time before hibernate",
			"instance_id", inst.ID, "operation_id", op.ID, "error", err)
	}
}

func (c *Controller) persistNextScheduledRunBestEffort(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, at *time.Time) {
	var ts pgtype.Timestamptz
	if at != nil {
		ts = pgtype.Timestamptz{Time: at.UTC(), Valid: true}
	}
	if err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
		return q.SetInstanceNextScheduledRun(ctx, sqlc.SetInstanceNextScheduledRunParams{
			TenantID: inst.TenantID, ID: inst.ID, At: ts,
		})
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "persist next scheduled run before hibernate",
			"instance_id", inst.ID, "operation_id", op.ID, "error", err)
	}
}

func (c *Controller) verifyIdleSnapshotBeforeCapture(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, expectedPhase string) (autoRestartVerifyOutcome, next, error) {
	holderRow, hasHolder, err := c.loadDrainHolderForOp(ctx, op)
	if err != nil {
		return autoRestartVerifyDeferred, next{}, fmt.Errorf("load idle snapshot drain holder for %s: %w", op.ID, err)
	}
	if !hasHolder {
		return autoRestartVerifyNone, next{}, nil
	}
	if inst.DesiredState != "running" {
		return autoRestartVerifyNone, next{}, nil
	}
	dctx, cancel := context.WithTimeout(ctx, drainCallTimeout)
	res, derr := c.agent(inst).DrainFor(dctx, holderRow.Holder, holderRow.RunOpID)
	cancel()
	staleRunOp := errors.Is(derr, runtimeagent.ErrStaleRunOp)
	if derr == nil && res.RuntimeRunning && res.Settled {
		act, actErr := c.Activity(ctx, inst)
		if !ActivityInUse(act, actErr) {
			now := timeNow()
			recentWork := act.LastWorkEndedAt != nil &&
				now.Sub(clampActivityTime(act.LastWorkEndedAt.UTC(), now)) < domain.ScheduledSnapshotIdle
			if !recentWork {
				return autoRestartVerifyReadyIdle, next{}, nil
			}
		}
	}
	c.o.Logger.InfoContext(ctx, "defer scheduled snapshot before capture: runtime became active or drain failed",
		"instance_id", inst.ID, "operation_id", op.ID, "drain_error", derr, "settled", res.Settled)
	return c.deferIdleSnapshot(ctx, op, inst, holderRow, staleRunOp, expectedPhase,
		"deferred scheduled snapshot because the runtime became active before capture")
}

func (c *Controller) deferIdleSnapshot(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance,
	holderRow sqlc.CapabilityDrainHolder, staleRunOp bool, expectedPhase string, errMsg string,
) (autoRestartVerifyOutcome, next, error) {
	return c.deferTrackedOp(ctx, op, inst, holderRow, trackedOpDeferSpec{
		expectedPhase: expectedPhase,
		staleRunOp:    staleRunOp,
		errorCode:     ReasonIdleSnapshotDeferred,
		errorMessage:  errMsg,
		wrapLabel:     "defer idle snapshot",
		beforeFinish: func(ctx context.Context, q *sqlc.Queries, _ sqlc.AgentInstance, curOp sqlc.Operation) error {
			if !curOp.SnapshotID.Valid {
				return nil
			}
			_, err := q.DeleteSnapshot(ctx, sqlc.DeleteSnapshotParams{
				TenantID: op.TenantID, ID: curOp.SnapshotID.String,
			})
			return err
		},
	})
}

func (c *Controller) enqueuePendingDrainHolders(ctx context.Context) error {
	if c == nil || c.o.Store == nil || c.queue == nil {
		return nil
	}
	staleBefore := pgtype.Timestamptz{Time: timeNow().Add(-staleCapabilityDrainHolderAge), Valid: true}
	var probe []sqlc.CapabilityDrainHolder
	if err := withScopeReadBatch(ctx, c.o.Store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		probe, err = q.ListPendingCapabilityDrainHoldersScope(ctx, sqlc.ListPendingCapabilityDrainHoldersScopeParams{
			StaleBefore: staleBefore,
		})
		return err
	}); err != nil {
		return fmt.Errorf("list pending drain holders: %w", err)
	}
	if len(probe) == 0 {
		return nil
	}
	return c.o.Store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		holders, err := q.ListPendingCapabilityDrainHoldersScope(ctx, sqlc.ListPendingCapabilityDrainHoldersScopeParams{
			StaleBefore: pgtype.Timestamptz{Time: timeNow().Add(-staleCapabilityDrainHolderAge), Valid: true},
		})
		if err != nil {
			return fmt.Errorf("list pending drain holders: %w", err)
		}
		if len(holders) == 0 {
			return nil
		}
		releases := make([]CapabilityDrainReleaseArgs, len(holders))
		for i, h := range holders {
			releases[i] = CapabilityDrainReleaseArgs{
				TenantID:    h.TenantID,
				InstanceID:  h.InstanceID,
				RunOpID:     h.RunOpID,
				Holder:      h.Holder,
				RestartOpID: h.RestartOpID,
			}
		}
		return c.queue.EnqueueCapabilityDrainReleaseManyTx(ctx, tx, releases)
	})
}
