package service

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var _ gateway.BudgetStore = (*CredentialService)(nil)

func (s *CredentialService) GetProjectBudgetAndUsage(ctx context.Context, tenantID, projectID string, dayStart, monthStart, asOf time.Time) (gateway.BudgetLimit, gateway.BudgetWindowUsage, error) {
	var (
		lim     gateway.BudgetLimit
		usage   gateway.BudgetWindowUsage
		b       sqlc.ProjectLlmBudget
		missing bool
	)
	scope := store.Scope{TenantID: tenantID, ReadOnly: true}
	err := withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
		row, gerr := q.GetProjectLLMBudget(ctx, sqlc.GetProjectLLMBudgetParams{TenantID: tenantID, ProjectID: projectID})
		if errors.Is(gerr, pgx.ErrNoRows) {
			missing = true
			return nil
		}
		if gerr != nil {
			return gerr
		}
		b = row
		missing = false
		return nil
	})
	if err != nil {
		return lim, usage, err
	}
	if missing {
		return lim, usage, nil
	}
	lim = gateway.BudgetLimit{
		BudgetUSDDaily:    numericOptFloat64(b.BudgetUsdDaily),
		BudgetUSDMonthly:  numericOptFloat64(b.BudgetUsdMonthly),
		BudgetTokensDaily: int8OptPtr(b.BudgetTokensDaily),
	}
	if lim.BudgetUSDDaily == nil && lim.BudgetUSDMonthly == nil && lim.BudgetTokensDaily == nil {
		return lim, usage, nil
	}
	queryMonthStart := monthStart
	if lim.BudgetUSDMonthly == nil && dayStart.After(monthStart) {
		queryMonthStart = dayStart
	}
	params := sqlc.GetProjectLLMUsageBudgetWindowParams{
		DayStart:   ts(dayStart),
		MonthStart: ts(queryMonthStart),
		TenantID:   tenantID,
		ProjectID:  projectID,
	}
	if !asOf.IsZero() {
		params.Before = ts(asOf.UTC())
	}
	err = withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
		u, gerr := q.GetProjectLLMUsageBudgetWindow(ctx, params)
		if gerr != nil {
			return gerr
		}
		usage = gateway.BudgetWindowUsage{
			USDDaily:    u.UsdDaily,
			USDMonthly:  u.UsdMonthly,
			TokensDaily: u.TokensDaily,
		}
		return nil
	})
	return lim, usage, err
}

func (s *CredentialService) GetVirtualKeyUsageWindow(ctx context.Context, tenantID, virtualKeyID string, dayStart, monthStart, asOf time.Time) (gateway.BudgetWindowUsage, error) {
	var usage gateway.BudgetWindowUsage
	params := sqlc.GetVirtualKeyLLMUsageBudgetWindowParams{
		DayStart:     ts(dayStart),
		MonthStart:   ts(monthStart),
		TenantID:     tenantID,
		VirtualKeyID: optText(virtualKeyID),
	}
	if !asOf.IsZero() {
		params.Before = ts(asOf.UTC())
	}
	err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		u, gerr := q.GetVirtualKeyLLMUsageBudgetWindow(ctx, params)
		if gerr != nil {
			return gerr
		}
		usage = gateway.BudgetWindowUsage{
			USDDaily:    u.UsdDaily,
			USDMonthly:  u.UsdMonthly,
			TokensDaily: u.TokensDaily,
		}
		return nil
	})
	return usage, err
}
