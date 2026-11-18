package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// CreatePoolGrantInput 是分配参数：TenantID 与 PlanID 二选一。
type CreatePoolGrantInput struct {
	TargetID, TenantID, PlanID string
}

// ListPoolGrants 列出资源池分配（超级管理员）；targetID 非空时只列这台机器的。
func (s *PlatformService) ListPoolGrants(ctx context.Context, targetID string) ([]PoolGrant, error) {
	var rows []sqlc.ListPoolGrantsRow
	err := s.platform(ctx, authz.PlatformManagePool, func(q *sqlc.Queries, _ string) error {
		arg := pgtype.Text{}
		if targetID != "" {
			arg = text(targetID)
		}
		var err error
		rows, err = q.ListPoolGrants(ctx, arg)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list pool grants: %w", err)
	}
	out := make([]PoolGrant, 0, len(rows))
	for _, r := range rows {
		out = append(out, newPoolGrant(r))
	}
	return out, nil
}

// CreatePoolGrant 把资源池机器分配给租户或套餐（超级管理员）。
func (s *PlatformService) CreatePoolGrant(ctx context.Context, in CreatePoolGrantInput) (*PoolGrant, error) {
	if (in.TenantID == "") == (in.PlanID == "") {
		return nil, invalidArgument("tenant_id", errors.New("exactly one of tenant_id and plan_id is required"))
	}
	var out *PoolGrant
	err := s.platform(ctx, authz.PlatformManagePool, func(q *sqlc.Queries, userID string) error {
		if _, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: ids.PoolTenant, ID: in.TargetID}); errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		} else if err != nil {
			return err
		}
		arg := sqlc.CreatePoolGrantParams{ID: ids.New(ids.PoolGrant), TargetID: in.TargetID, CreatedBy: text(userID)}
		params := map[string]any{"target_id": in.TargetID}
		if in.TenantID != "" {
			t, err := q.GetTenant(ctx, in.TenantID)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && t.System) {
				return errs.NotFound("tenant")
			}
			if err != nil {
				return err
			}
			arg.TenantID, params["tenant_id"] = text(t.ID), t.ID
		} else {
			if _, err := q.GetPlan(ctx, in.PlanID); errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("plan")
			} else if err != nil {
				return err
			}
			arg.PlanID, params["plan_id"] = text(in.PlanID), in.PlanID
		}
		g, err := q.CreatePoolGrant(ctx, arg)
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "this target is already granted to the tenant or plan")
		}
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "createPoolGrant", ResourceType: "pool_grant", ResourceID: g.ID, Params: params,
		}); err != nil {
			return err
		}
		rows, err := q.ListPoolGrants(ctx, text(in.TargetID))
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.ID == g.ID {
				v := newPoolGrant(r)
				out = &v
			}
		}
		if out == nil {
			return fmt.Errorf("pool grant %s not found after insert", g.ID)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("create pool grant: %w", err)
	}
	return out, nil
}

// DeletePoolGrant 撤销资源池分配（超级管理员）。已放置在这台机器上的实例继续运行，但不能再调度到这里（§6.8.7）。
func (s *PlatformService) DeletePoolGrant(ctx context.Context, grantID string) error {
	err := s.platform(ctx, authz.PlatformManagePool, func(q *sqlc.Queries, _ string) error {
		g, err := q.DeletePoolGrant(ctx, grantID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("pool_grant")
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "deletePoolGrant", ResourceType: "pool_grant", ResourceID: g.ID,
			Params: map[string]any{"target_id": g.TargetID, "tenant_id": g.TenantID.String, "plan_id": g.PlanID.String},
		})
	})
	if err != nil {
		return fmt.Errorf("delete pool grant %s: %w", grantID, err)
	}
	return nil
}
