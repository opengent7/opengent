package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (c *Controller) SetUsageRoller(r UsageRoller) { c.usage = r }

func (c *Controller) SetIdleSweeper(s IdleSweeper) { c.idle = s }

func (c *Controller) SetSnapshotScheduler(s SnapshotScheduler) { c.snapshotSched = s }

func (c *Controller) sweepSnapshots(ctx context.Context) error {
	if c.snapshotSched == nil {
		return nil
	}
	return c.snapshotSched.SweepSnapshots(ctx, timeNow())
}

func (c *Controller) SetTenantPurger(p TenantPurger) { c.tenantPurger = p }

func (c *Controller) sweepTenantDeletions(ctx context.Context) error {
	if c.tenantPurger == nil {
		return nil
	}
	return c.tenantPurger.SweepDeletions(ctx, timeNow())
}

func (c *Controller) SetBreakGlassSweeper(s BreakGlassSweeper) { c.breakGlass = s }

func (c *Controller) sweepBreakGlass(ctx context.Context) error {
	if c.breakGlass == nil {
		return nil
	}
	return c.breakGlass.Sweep(ctx, timeNow())
}

func (c *Controller) SetEphemeralLeaseSweeper(s EphemeralLeaseSweeper) { c.ephemeralLeases = s }

func (c *Controller) sweepEphemeralLeases(ctx context.Context) error {
	if c.ephemeralLeases == nil {
		return nil
	}
	return c.ephemeralLeases.Sweep(ctx, timeNow())
}

func (c *Controller) HasEphemeralLeaseSweeper() bool { return c != nil && c.ephemeralLeases != nil }

func (c *Controller) SetReclaimSweeper(s ReclaimSweeper) { c.reclaim = s }

func (c *Controller) sweepReclaim(ctx context.Context) error {
	if c.reclaim == nil {
		return nil
	}
	return c.reclaim.SweepReclaim(ctx, timeNow())
}

func (c *Controller) sweepIdle(ctx context.Context) error {
	var idleErr error
	if err := c.enqueuePendingDrainHolders(ctx); err != nil {
		c.o.Logger.WarnContext(ctx, "enqueue pending drain holders during idle sweep", "error", err)
	}
	if c.idle != nil {
		idleErr = c.idle.SweepIdle(ctx, timeNow())
	}
	if err := c.sweepStuckDeleting(ctx, timeNow()); err != nil {
		c.o.Logger.WarnContext(ctx, "sweep stuck deleting instances", "error", err)
		if idleErr == nil {
			idleErr = err
		}
	}
	return idleErr
}

var (
	stuckDeletingBatch    = 100
	stuckDeletingMaxPages = 50
)

const stuckDeletingAlertThreshold = 5

func stuckDeletingBackoff(failedCount int64) time.Duration {
	if failedCount <= 0 {
		return 30 * time.Second
	}
	shift := min(failedCount-1, 6)
	return min(time.Minute<<shift, time.Hour)
}

func latestTimestamp(ts ...pgtype.Timestamptz) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.Valid && t.Time.After(out) {
			out = t.Time
		}
	}
	return out
}

func cursorAtOrAfter(aTime pgtype.Timestamptz, aID string, bTime pgtype.Timestamptz, bID pgtype.Text) bool {
	if !bTime.Valid || !bID.Valid {
		return false
	}
	if aTime.Time.After(bTime.Time) {
		return true
	}
	if aTime.Time.Before(bTime.Time) {
		return false
	}
	return aID >= bID.String
}

func stuckDeletingCandidateEligible(cand sqlc.ListStuckDeletingInstanceCandidatesRow, now time.Time) bool {
	if cand.ActiveOpID != "" {
		if cand.ActiveOpType != OpPurge {
			return false
		}
		if cand.JobLive {
			return false
		}
		totalFails := cand.FailedCount + cand.JobDeadCount
		backoff := stuckDeletingBackoff(totalFails)
		ref := latestTimestamp(
			cand.StateChangedAt,
			cand.ActiveOpUpdatedAt,
			cand.LastFinishedAt,
			cand.JobLastFinalizedAt,
		)
		return ref.IsZero() || !now.Before(ref.Add(backoff))
	}
	backoff := stuckDeletingBackoff(cand.FailedCount)
	ref := cand.StateChangedAt
	if cand.LastFinishedAt.Valid {
		ref = cand.LastFinishedAt
	}
	return !ref.Valid || !now.Before(ref.Time.Add(backoff))
}

func (c *Controller) sweepStuckDeleting(ctx context.Context, now time.Time) error {
	if c.o.Store == nil || c.queue == nil {
		return nil
	}
	c.stuckCursorMu.Lock()
	afterStateChangedAt := c.stuckAfterStateChangedAt
	afterID := c.stuckAfterID
	c.stuckCursorMu.Unlock()

	defer func() {
		c.stuckCursorMu.Lock()
		c.stuckAfterStateChangedAt = afterStateChangedAt
		c.stuckAfterID = afterID
		c.stuckCursorMu.Unlock()
	}()

	initialStateChangedAt := afterStateChangedAt
	initialID := afterID
	startedWithCursor := afterStateChangedAt.Valid && afterID.Valid
	wrapped := false
	retried := 0

	for page := 0; page < stuckDeletingMaxPages && retried < stuckDeletingBatch; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		listParams := sqlc.ListStuckDeletingInstanceCandidatesParams{
			OperationKind:       OperationArgs{}.Kind(),
			AfterStateChangedAt: afterStateChangedAt,
			AfterID:             afterID,
			MaxRows:             int32(stuckDeletingBatch), //nolint:gosec // bounded small batch size
		}
		var candidates []sqlc.ListStuckDeletingInstanceCandidatesRow
		if err := withScopeReadBatch(ctx, c.o.Store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			candidates, err = q.ListStuckDeletingInstanceCandidates(ctx, listParams)
			return err
		}); err != nil {
			return fmt.Errorf("list stuck deleting instances: %w", err)
		}
		if len(candidates) == 0 {
			afterStateChangedAt = pgtype.Timestamptz{}
			afterID = pgtype.Text{}
			if startedWithCursor && !wrapped {
				wrapped = true
				continue
			}
			break
		}

		reachedWrapBoundary := false
		stoppedMidPage := false
		for _, cand := range candidates {
			if wrapped && cursorAtOrAfter(cand.StateChangedAt, cand.ID, initialStateChangedAt, initialID) {
				reachedWrapBoundary = true
				break
			}
			if retried >= stuckDeletingBatch {
				stoppedMidPage = true
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !stuckDeletingCandidateEligible(cand, now) {
				afterStateChangedAt = cand.StateChangedAt
				afterID = pgtype.Text{String: cand.ID, Valid: true}
				continue
			}
			didRetry, err := c.retryStuckDeletingInstance(ctx, cand.TenantID, cand.ID, now)
			afterStateChangedAt = cand.StateChangedAt
			afterID = pgtype.Text{String: cand.ID, Valid: true}
			if err != nil {
				c.o.Logger.WarnContext(ctx, "retry stuck deleting instance failed",
					"tenant_id", cand.TenantID, "instance_id", cand.ID, "error", err)
				continue
			}
			if didRetry {
				retried++
			}
		}
		if reachedWrapBoundary {
			afterStateChangedAt = pgtype.Timestamptz{}
			afterID = pgtype.Text{}
			break
		}
		if stoppedMidPage {
			break
		}
		if len(candidates) < stuckDeletingBatch {
			afterStateChangedAt = pgtype.Timestamptz{}
			afterID = pgtype.Text{}
			if startedWithCursor && !wrapped {
				wrapped = true
				continue
			}
			break
		}
	}
	return nil
}

func (c *Controller) retryStuckDeletingInstance(ctx context.Context, tenantID, instanceID string, now time.Time) (bool, error) {
	var didRetry bool
	err := c.tx(ctx, tenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && inst.State != string(domain.StateDeleting)) {
			return nil
		}
		if err != nil {
			return err
		}
		activeOp, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		switch {
		case err == nil:
			if activeOp.Type != OpPurge {
				return nil
			}
			jobState, jerr := c.queue.OperationJobState(ctx, tx, inst.TenantID, activeOp.ID)
			if jerr != nil {
				return jerr
			}
			if jobState.Live {
				return nil
			}
			failState, ferr := q.GetInstancePurgeFailureState(ctx, sqlc.GetInstancePurgeFailureStateParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			})
			if ferr != nil {
				return ferr
			}
			totalFails := failState.FailedCount + jobState.DeadCount
			backoff := stuckDeletingBackoff(totalFails)
			ref := latestTimestamp(
				inst.StateChangedAt,
				activeOp.UpdatedAt,
				failState.LastFinishedAt,
				pgtype.Timestamptz{Time: jobState.LastFinalizedAt, Valid: !jobState.LastFinalizedAt.IsZero()},
			)
			if !ref.IsZero() && now.Before(ref.Add(backoff)) {
				return nil
			}
			inserted, rerr := c.queue.ReenqueueOperation(ctx, tx, inst.TenantID, activeOp.ID)
			if rerr != nil || !inserted {
				return rerr
			}
			didRetry = true
			if totalFails >= stuckDeletingAlertThreshold {
				c.o.Logger.ErrorContext(ctx, "reenqueuing orphaned purge operation after repeated failures",
					"tenant_id", inst.TenantID, "instance_id", inst.ID, "operation_id", activeOp.ID, "failed_count", totalFails)
			} else {
				c.o.Logger.InfoContext(ctx, "reenqueuing orphaned purge operation",
					"tenant_id", inst.TenantID, "instance_id", inst.ID, "operation_id", activeOp.ID, "failed_count", totalFails)
			}
			if c.o.Audit != nil {
				return c.o.Audit.Record(ctx, q, audit.Entry{
					TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "purgeInstance",
					ResourceType: "instance", ResourceID: inst.ID,
					Params: map[string]any{"operation_id": activeOp.ID, "retry": totalFails + 1, "reenqueued": true},
				})
			}
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}

		failState, err := q.GetInstancePurgeFailureState(ctx, sqlc.GetInstancePurgeFailureStateParams{
			TenantID: inst.TenantID, InstanceID: inst.ID,
		})
		if err != nil {
			return err
		}
		backoff := stuckDeletingBackoff(failState.FailedCount)
		ref := inst.StateChangedAt
		if failState.LastFinishedAt.Valid {
			ref = failState.LastFinishedAt
		}
		if ref.Valid && now.Before(ref.Time.Add(backoff)) {
			return nil
		}
		op, _, err := Begin(ctx, q, tx, c.queue, inst, OpPurge, domain.StateDeleting, Actor{System: true}, "")
		if errors.Is(err, domain.ErrInvalidState) || errors.Is(err, domain.ErrOperationInProgress) {
			return nil
		}
		if err != nil {
			return err
		}
		didRetry = true
		if failState.FailedCount >= stuckDeletingAlertThreshold {
			c.o.Logger.ErrorContext(ctx, "retrying stuck deleting instance after repeated purge failures",
				"tenant_id", inst.TenantID, "instance_id", inst.ID, "operation_id", op.ID, "failed_count", failState.FailedCount)
		} else {
			c.o.Logger.InfoContext(ctx, "retrying stuck deleting instance",
				"tenant_id", inst.TenantID, "instance_id", inst.ID, "operation_id", op.ID, "failed_count", failState.FailedCount)
		}
		if c.o.Audit != nil {
			return c.o.Audit.Record(ctx, q, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "purgeInstance",
				ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"operation_id": op.ID, "retry": failState.FailedCount + 1},
			})
		}
		return nil
	})
	return didRetry, err
}

func (c *Controller) IssuePairing(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Pairing, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.Pairing{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.agent(inst).IssuePairing(ctx)
}

var ErrIDEOptionsUnsupported = errors.New("the instance runtime does not support the tenant's IDE settings")

func (c *Controller) StartIDE(ctx context.Context, inst sqlc.AgentInstance, opts runtimeagent.IDEOptions) (runtimeagent.IDEStatus, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.IDEStatus{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if !opts.Defaults() {
		st, err := c.agent(inst).Status(ctx)
		if err != nil {
			return runtimeagent.IDEStatus{}, err
		}
		if !st.IDEOptions {
			return runtimeagent.IDEStatus{}, ErrIDEOptionsUnsupported
		}
	}
	return c.agent(inst).StartIDE(ctx, opts)
}

func (c *Controller) IssueBreakGlassPairing(ctx context.Context, inst sqlc.AgentInstance, scopes []string, label string) (runtimeagent.Pairing, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.Pairing{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	p, err := c.agent(inst).IssueBreakGlassPairing(ctx, scopes, label)
	if err != nil {
		return runtimeagent.Pairing{}, err
	}
	if len(p.Scopes) == 0 {
		return runtimeagent.Pairing{}, errors.New("the runtime did not report pairing scopes; upgrade the instance runtime")
	}
	for _, s := range p.Scopes {
		if !slices.Contains(scopes, s) {
			return runtimeagent.Pairing{}, fmt.Errorf("the runtime issued scope %q beyond the read-only request; upgrade the instance runtime", s)
		}
	}
	return p, nil
}

func (c *Controller) RevokeBreakGlassSessions(ctx context.Context, inst sqlc.AgentInstance, label string) error {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := c.agent(inst).RevokeLabeledSessions(ctx, label)
	return err
}

func (c *Controller) AbortBreakGlassPairing(ctx context.Context, inst sqlc.AgentInstance, pairingID string) error {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return c.agent(inst).AbortPairing(ctx, pairingID)
}

func (c *Controller) RevokeRuntimeSessions(ctx context.Context, inst sqlc.AgentInstance) (int, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return 0, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return c.agent(inst).RevokeSessions(ctx)
}

func (c *Controller) RuntimeLogs(ctx context.Context, inst sqlc.AgentInstance, tail int) (runtimeagent.LogTail, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.LogTail{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.agent(inst).Logs(ctx, tail)
}

func (c *Controller) SetRuntimeRolloutSweeper(s RuntimeRolloutSweeper) { c.runtimeRollout = s }

func (c *Controller) sweepRuntimeRollouts(ctx context.Context) error {
	if c.runtimeRollout == nil {
		return nil
	}
	return c.runtimeRollout.Sweep(ctx, timeNow())
}

const SelfCheckTimeout = 90 * time.Second

func (c *Controller) SelfCheck(ctx context.Context, inst sqlc.AgentInstance) ([]runtimeagent.Check, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return nil, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, SelfCheckTimeout)
	defer cancel()
	return c.agent(inst).SelfCheck(ctx)
}

func (c *Controller) RunVerify(ctx context.Context, inst sqlc.AgentInstance, req oginit.VerifyRequest) (*oginit.VerifyResult, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return nil, errors.New("the instance is not placed on a node")
	}
	timeout := time.Duration(req.TimeoutSeconds)*time.Second + 15*time.Second
	if req.TimeoutSeconds <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return c.agent(inst).RunVerify(ctx, req)
}

func (c *Controller) RuntimeStatus(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.StatusResponse{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return c.agent(inst).Status(ctx)
}

func (c *Controller) ProbeControlPort(ctx context.Context, inst sqlc.AgentInstance) error {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := c.providerFor(ctx, inst).Dial(ctx, instanceRef(inst), runtimeagent.ControlPort)
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}

type RuntimeVerificationSweeper interface {
	SweepVerifications(context.Context, time.Time) error
}

func (c *Controller) SetRuntimeVerificationSweeper(s RuntimeVerificationSweeper) {
	c.runtimeVerification = s
}

type EvalTrialDriver interface {
	StepAsyncDrive(ctx context.Context, tenantID, trialID string) (retryAfter time.Duration, err error)
	SweepPendingAsyncDrives(ctx context.Context, now time.Time) error
}

func (c *Controller) SetEvalTrialDriver(d EvalTrialDriver) {
	c.evalTrialDriver = d
}

func (c *Controller) HasEvalTrialDriver() bool {
	return c != nil && c.evalTrialDriver != nil
}
