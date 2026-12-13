package app

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// evalTargetLookup resolves strictly existing tenant execution targets visible to the project.
// It NEVER provisions, auto-scales, or deletes Compute Fleet hosts/disks (PRD §18.2 #28-#30).
type evalTargetLookup struct {
	db *store.Store
}

func (l evalTargetLookup) LookupTenantTarget(ctx context.Context, tenantID, projectID, targetID string) (eval.TenantTarget, error) {
	var out eval.TenantTarget
	err := l.db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rows, qerr := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
			TenantID:   tenantID,
			ProjectIds: []string{projectID},
			TargetID:   pgtype.Text{String: targetID, Valid: true},
		})
		if qerr != nil {
			return qerr
		}
		for _, r := range rows {
			if r.ID == targetID {
				out = eval.TenantTarget{
					ID:         r.ID,
					TenantID:   r.TenantID,
					ProjectIDs: []string{projectID},
					Ready:      true,
				}
				return nil
			}
		}
		return errs.NotFound("execution target")
	})
	return out, err
}

// evalQuotaChecker enforces existing tenant & project instance quotas without Fleet auto-scaling.
type evalQuotaChecker struct {
	db *store.Store
}

func (c evalQuotaChecker) CheckTenantQuota(ctx context.Context, tenantID, projectID string, requestedTrials int) error {
	return c.db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		t, err := q.GetTenant(ctx, tenantID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("tenant")
			}
			return err
		}
		plan, err := q.GetPlan(ctx, t.PlanID)
		if err != nil {
			return err
		}
		proj, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("project")
			}
			return err
		}
		base, err := domain.ParsePlanQuotas(plan.DefaultQuotas, plan.ImageQuotas)
		if err != nil {
			return err
		}
		overrides, err := domain.ParseQuotas(t.QuotaOverrides)
		if err != nil {
			return err
		}
		projLimits, err := domain.ParseLimits(proj.QuotaOverrides)
		if err != nil {
			return err
		}
		tLimits := base.Overlay(overrides).TenantLimits()
		usage, err := q.InstanceUsage(ctx, sqlc.InstanceUsageParams{
			TenantID:      tenantID,
			ProjectID:     projectID,
			OwnerID:       "",
			CountedStates: domain.CountedStates(),
			RunningStates: domain.RunningStates(),
		})
		if err != nil {
			return err
		}
		req := int64(requestedTrials)
		if tLimits.Instances != nil && usage.TenantInstances+req > *tLimits.Instances {
			return errs.New(errs.CodeQuotaExceeded, "tenant instance quota exceeded for eval trial")
		}
		if tLimits.RunningInstances != nil && usage.TenantRunning+req > *tLimits.RunningInstances {
			return errs.New(errs.CodeQuotaExceeded, "tenant running instance quota exceeded for eval trial")
		}
		if projLimits.Instances != nil && usage.ProjectInstances+req > *projLimits.Instances {
			return errs.New(errs.CodeQuotaExceeded, "project instance quota exceeded for eval trial")
		}
		if projLimits.RunningInstances != nil && usage.ProjectRunning+req > *projLimits.RunningInstances {
			return errs.New(errs.CodeQuotaExceeded, "project running instance quota exceeded for eval trial")
		}
		return nil
	})
}

// evalVerifyExecutor bridges eval.VerifyExecutor to lifecycle.Controller.RunVerify over mTLS ControlPort.
type evalVerifyExecutor struct {
	db         *store.Store
	controller *lifecycle.Controller
}

func (e evalVerifyExecutor) RunVerify(ctx context.Context, tenantID, instanceID string, req oginit.VerifyRequest) (*oginit.VerifyResult, error) {
	if e.controller == nil || e.db == nil {
		return nil, errs.New(errs.CodeUnavailable, "lifecycle controller unavailable for eval verification")
	}
	var inst sqlc.AgentInstance
	if err := e.db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var qerr error
		inst, qerr = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{
			TenantID: tenantID,
			ID:       instanceID,
		})
		return qerr
	}); err != nil {
		return nil, err
	}
	return e.controller.RunVerify(ctx, inst, req)
}
