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
		row     sqlc.GetProjectLLMBudgetAndUsageRow
		missing bool
	)
	params := sqlc.GetProjectLLMBudgetAndUsageParams{
		DayStart:   ts(dayStart),
		TenantID:   tenantID,
		ProjectID:  projectID,
		MonthStart: ts(monthStart),
	}
	if !asOf.IsZero() {
		params.Before = ts(asOf.UTC())
	}
	scope := store.Scope{TenantID: tenantID, ReadOnly: true}
	err := withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
		r, gerr := q.GetProjectLLMBudgetAndUsage(ctx, params)
		if errors.Is(gerr, pgx.ErrNoRows) {
			missing = true
			return nil
		}
		if gerr != nil {
			return gerr
		}
		row = r
		missing = false
		return nil
	})
	if err != nil || missing {
		return lim, usage, err
	}
	lim = gateway.BudgetLimit{
		BudgetUSDDaily:    numericOptFloat64(row.BudgetUsdDaily),
		BudgetUSDMonthly:  numericOptFloat64(row.BudgetUsdMonthly),
		BudgetTokensDaily: int8OptPtr(row.BudgetTokensDaily),
	}
	if lim.BudgetUSDDaily == nil && lim.BudgetUSDMonthly == nil && lim.BudgetTokensDaily == nil {
		return lim, usage, nil
	}
	usage = gateway.BudgetWindowUsage{
		USDDaily:    row.UsdDaily,
		USDMonthly:  row.UsdMonthly,
		TokensDaily: row.TokensDaily,
	}
	return lim, usage, nil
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
