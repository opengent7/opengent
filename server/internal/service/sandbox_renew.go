package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type SandboxRenewer struct {
	store    Store
	drivers  []string
	renew    func(ctx context.Context, inst provider.Instance) error
	Interval time.Duration
	logger   *slog.Logger
}

func NewSandboxRenewer(s Store, drivers []string, renew func(context.Context, provider.Instance) error, logger *slog.Logger) *SandboxRenewer {
	return &SandboxRenewer{store: s, drivers: drivers, renew: renew, logger: logger}
}

type tryAdvisoryLocker interface {
	TryWithAdvisoryLock(ctx context.Context, lockKey string, fn func() error) (bool, error)
}

const sandboxRenewConcurrency = 8

func (r *SandboxRenewer) Run(ctx context.Context) {
	if len(r.drivers) == 0 {
		return
	}
	interval := r.Interval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	locker, hasLocker := r.store.(tryAdvisoryLocker)
	for {
		var err error
		if hasLocker {
			_, err = locker.TryWithAdvisoryLock(ctx, "opengent.bg.sandbox_renew", func() error {
				return r.RenewOnce(ctx)
			})
		} else {
			err = r.RenewOnce(ctx)
		}
		if err != nil && ctx.Err() == nil {
			r.logger.WarnContext(ctx, "list sandbox instances to renew", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type sandboxRunFence struct {
	revision       int64
	lastEnsureOpID pgtype.Text
	runtimeRunOpID pgtype.Text
	stateChangedAt pgtype.Timestamptz
	checkOpIDs     bool
}

func sandboxRunFenceFrom(inst sqlc.AgentInstance) sandboxRunFence {
	return sandboxRunFence{
		revision:       inst.Revision,
		lastEnsureOpID: inst.LastEnsureOpID,
		runtimeRunOpID: inst.RuntimeRunOpID,
		stateChangedAt: inst.StateChangedAt,
		checkOpIDs:     true,
	}
}

func (f sandboxRunFence) matches(inst sqlc.AgentInstance) bool {
	if f.revision > 0 && inst.Revision != f.revision {
		return false
	}
	if f.checkOpIDs {
		if inst.LastEnsureOpID != f.lastEnsureOpID || inst.RuntimeRunOpID != f.runtimeRunOpID {
			return false
		}
		if f.stateChangedAt.Valid && (!inst.StateChangedAt.Valid || !inst.StateChangedAt.Time.Equal(f.stateChangedAt.Time)) {
			return false
		}
	}
	return true
}

func (r *SandboxRenewer) RenewOnce(ctx context.Context) error {
	var rows []sqlc.ListRenewableSandboxInstancesRow
	err := withScopeReadBatch(ctx, r.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListRenewableSandboxInstances(ctx, sqlc.ListRenewableSandboxInstancesParams{
			States: []string{string(domain.StateRunning)}, Drivers: r.drivers,
		})
		return err
	})
	if err != nil {
		return err
	}
	var g errgroup.Group
	g.SetLimit(sandboxRenewConcurrency)
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		g.Go(func() error {
			r.renewRow(ctx, row)
			return nil
		})
	}
	_ = g.Wait()
	return nil
}

func (r *SandboxRenewer) renewRow(ctx context.Context, row sqlc.ListRenewableSandboxInstancesRow) {
	rctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var (
		snap    sqlc.AgentInstance
		missing bool
	)
	if serr := withScopeReadBatch(rctx, r.store, store.Scope{TenantID: row.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var gerr error
		snap, gerr = q.GetInstance(rctx, sqlc.GetInstanceParams{TenantID: row.TenantID, ID: row.ID})
		if errors.Is(gerr, pgx.ErrNoRows) {
			missing = true
			return nil
		}
		missing = false
		return gerr
	}); serr != nil {
		if errors.Is(serr, pgx.ErrNoRows) {
			return
		}
		r.logger.WarnContext(ctx, "load sandbox instance before renew", "instance_id", row.ID, "tenant_id", row.TenantID, "error", serr)
		return
	}
	if missing || snap.State != string(domain.StateRunning) {
		return
	}
	fence := sandboxRunFenceFrom(snap)
	err := r.renew(rctx, provider.Instance{
		ID:        row.ID,
		TenantID:  row.TenantID,
		ProjectID: snap.ProjectID,
		TargetID:  row.TargetID,
		DataClass: snap.DataClass,
	})
	if errors.Is(err, sandbox.ErrSandboxPaused) {
		changed, _, herr := markSandboxHibernatedFenced(rctx, r.store, row.TenantID, row.ID, &fence)
		if herr != nil {
			r.logger.WarnContext(ctx, "sync paused sandbox to hibernated", "instance_id", row.ID, "tenant_id", row.TenantID, "target_id", row.TargetID, "error", herr)
		} else if changed {
			r.logger.InfoContext(ctx, "sandbox paused externally; synced instance to hibernated", "instance_id", row.ID, "tenant_id", row.TenantID, "target_id", row.TargetID)
		}
		return
	}
	if err != nil {
		r.logger.WarnContext(ctx, "renew sandbox", "instance_id", row.ID, "tenant_id", row.TenantID, "target_id", row.TargetID, "error", err)
	}
}

func markSandboxHibernated(ctx context.Context, s Store, tenantID, instanceID string, expectedRevision ...int64) (bool, string, error) {
	var fence *sandboxRunFence
	if len(expectedRevision) > 0 && expectedRevision[0] > 0 {
		fence = &sandboxRunFence{revision: expectedRevision[0]}
	}
	return markSandboxHibernatedFenced(ctx, s, tenantID, instanceID, fence)
}

func markSandboxHibernatedFenced(ctx context.Context, s Store, tenantID, instanceID string, fence *sandboxRunFence) (bool, string, error) {
	var changed bool
	var curState string
	err := s.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if err != nil {
			return err
		}
		curState = inst.State
		if inst.State != string(domain.StateRunning) {
			return nil
		}
		if fence != nil && !fence.matches(inst) {
			return nil
		}
		if _, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: tenantID, InstanceID: instanceID}); err == nil {
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: tenantID, ID: instanceID, State: string(domain.StateHibernated),
			StatusReason: "sandbox_paused", StatusMessage: "sandbox was paused by the platform",
		}); err != nil {
			return err
		}
		if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
			TenantID: tenantID, ID: instanceID, DesiredState: string(domain.StateHibernated),
		}); err != nil {
			return err
		}
		changed = true
		curState = string(domain.StateHibernated)
		return nil
	})
	return changed, curState, err
}
