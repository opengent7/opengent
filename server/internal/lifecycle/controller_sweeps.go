package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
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

func (c *Controller) SetReclaimSweeper(s ReclaimSweeper) { c.reclaim = s }

func (c *Controller) sweepReclaim(ctx context.Context) error {
	if c.reclaim == nil {
		return nil
	}
	return c.reclaim.SweepReclaim(ctx, timeNow())
}

func (c *Controller) sweepIdle(ctx context.Context) error {
	var idleErr error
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

const (
	stuckDeletingBatch          = 100
	stuckDeletingAlertThreshold = 5
)

func stuckDeletingBackoff(failedCount int64) time.Duration {
	if failedCount <= 0 {
		return 30 * time.Second
	}
	shift := min(failedCount-1, 6)
	return min(time.Minute<<shift, time.Hour)
}

func (c *Controller) sweepStuckDeleting(ctx context.Context, now time.Time) error {
	if c.o.Store == nil || c.queue == nil {
		return nil
	}
	var candidates []sqlc.AgentInstance
	if err := c.o.Store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		candidates, err = q.ListStuckDeletingInstances(ctx, stuckDeletingBatch)
		return err
	}); err != nil {
		return fmt.Errorf("list stuck deleting instances: %w", err)
	}
	for _, cand := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := c.tx(ctx, cand.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
			inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: cand.TenantID, ID: cand.ID})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && inst.State != string(domain.StateDeleting)) {
				return nil
			}
			if err != nil {
				return err
			}
			if _, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID}); err == nil {
				return nil
			} else if !errors.Is(err, pgx.ErrNoRows) {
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
		if err != nil {
			c.o.Logger.WarnContext(ctx, "retry stuck deleting instance failed",
				"tenant_id", cand.TenantID, "instance_id", cand.ID, "error", err)
		}
	}
	return nil
}

// 一次性配对凭据严禁写日志。
func (c *Controller) IssuePairing(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.Pairing, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return runtimeagent.Pairing{}, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.agent(inst).IssuePairing(ctx)
}

// 旧版 Runtime 不支持租户非默认 IDE 策略时 fail-closed 拒绝，不以更宽默认值启动。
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

// 旧版 Runtime 未声明或越权返回范围时 fail-closed 拒绝交付。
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
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := c.agent(inst).RevokeLabeledSessions(ctx, label)
	return err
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

func (c *Controller) SelfCheck(ctx context.Context, inst sqlc.AgentInstance) ([]runtimeagent.Check, error) {
	if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
		return nil, errors.New("the instance is not placed on a node")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return c.agent(inst).SelfCheck(ctx)
}

type RuntimeVerificationSweeper interface {
	SweepVerifications(context.Context, time.Time) error
}

func (c *Controller) SetRuntimeVerificationSweeper(s RuntimeVerificationSweeper) {
	c.runtimeVerification = s
}
