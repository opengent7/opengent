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

func (s *CredentialService) GetProjectBudgetAndUsage(ctx context.Context, tenantID, projectID string, dayStart, monthStart time.Time) (gateway.BudgetLimit, gateway.BudgetWindowUsage, error) {
	var (
		lim   gateway.BudgetLimit
		usage gateway.BudgetWindowUsage
	)
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		b, err := q.GetProjectLLMBudget(ctx, sqlc.GetProjectLLMBudgetParams{TenantID: tenantID, ProjectID: projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		lim = gateway.BudgetLimit{
			BudgetUSDDaily:    numericOptFloat64(b.BudgetUsdDaily),
			BudgetUSDMonthly:  numericOptFloat64(b.BudgetUsdMonthly),
			BudgetTokensDaily: int8OptPtr(b.BudgetTokensDaily),
		}
		if lim.BudgetUSDDaily == nil && lim.BudgetUSDMonthly == nil && lim.BudgetTokensDaily == nil {
			return nil
		}
		u, err := q.GetProjectLLMUsageBudgetWindow(ctx, sqlc.GetProjectLLMUsageBudgetWindowParams{
			DayStart:   ts(dayStart),
			MonthStart: ts(monthStart),
			TenantID:   tenantID,
			ProjectID:  projectID,
		})
		if err != nil {
			return err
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

func (s *CredentialService) GetVirtualKeyUsageWindow(ctx context.Context, tenantID, virtualKeyID string, dayStart, monthStart time.Time) (gateway.BudgetWindowUsage, error) {
	var usage gateway.BudgetWindowUsage
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		u, err := q.GetVirtualKeyLLMUsageBudgetWindow(ctx, sqlc.GetVirtualKeyLLMUsageBudgetWindowParams{
			DayStart:     ts(dayStart),
			MonthStart:   ts(monthStart),
			TenantID:     tenantID,
			VirtualKeyID: optText(virtualKeyID),
		})
		if err != nil {
			return err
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
