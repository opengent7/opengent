package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SelfServicePlans 返回租户管理员可以自选的套餐（需求文档 §6.8.4 多套餐与自助升级，P1；M5 T4）。
func (s *TenantService) SelfServicePlans(ctx context.Context) ([]PlanView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return nil, err
	}
	var rows []sqlc.Plan
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		rows, err = q.ListSelfServicePlans(ctx)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list self-service plans: %w", err)
	}
	return newPlanViews(rows)
}

// ChangePlan 由租户管理员把当前租户切换到一个自助套餐；超级管理员设置的配额覆盖保持不变。不涉及计费。
func (s *TenantService) ChangePlan(ctx context.Context, planID string) (*TenantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return nil, err
	}
	var v *TenantView
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		plan, err := q.GetPlan(ctx, planID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !plan.SelfService) {
			return errs.NotFound("plan")
		}
		if err != nil {
			return err
		}
		t, err := q.GetTenant(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		if t.PlanID == plan.ID {
			return errs.New(errs.CodeInvalidState, "the tenant already uses this plan")
		}
		if _, err := q.UpdateTenantPlan(ctx, sqlc.UpdateTenantPlanParams{ID: t.ID, PlanID: plan.ID, QuotaOverrides: t.QuotaOverrides}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "changeTenantPlan", ResourceType: "tenant", ResourceID: t.ID,
			Params: map[string]any{"from": t.PlanID, "to": plan.ID},
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, t.ID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("change plan of %s: %w", sc.TenantID, err)
	}
	return v, nil
}
