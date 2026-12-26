package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	minBudgetUSD         = 0.0001
	maxBudgetUSDDaily    = 1_000_000.0
	maxBudgetUSDMonthly  = 10_000_000.0
	maxBudgetTokensDaily = 100_000_000_000
	maxKeyConcurrency    = 1000
)

type ProjectLLMBudgetView struct {
	ProjectID         string
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
	UsageUSDDaily     float64
	UsageUSDMonthly   float64
	UsageTokensDaily  int64
	UpdatedAt         *time.Time
}

type UpdateProjectLLMBudgetInput struct {
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
}

func utcBudgetWindowStarts(now time.Time) (dayStart, monthStart pgtype.Timestamptz) {
	u := now.UTC()
	day := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	month := time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
	return ts(day), ts(month)
}

func numericOptFloat64(n pgtype.Numeric) *float64 {
	if !n.Valid {
		return nil
	}
	f, err := n.Float64Value()
	if err != nil || !f.Valid || math.IsNaN(f.Float64) || math.IsInf(f.Float64, 0) {
		return nil
	}
	v := f.Float64
	return &v
}

func float64OptNumeric(v *float64) (pgtype.Numeric, error) {
	if v == nil || *v == 0 {
		return pgtype.Numeric{Valid: false}, nil
	}
	var n pgtype.Numeric
	if err := n.Scan(strconv.FormatFloat(*v, 'f', 4, 64)); err != nil {
		return pgtype.Numeric{}, err
	}
	return n, nil
}

func int8OptPtr(v pgtype.Int8) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

func int4OptPtr(v pgtype.Int4) *int32 {
	if !v.Valid {
		return nil
	}
	x := v.Int32
	return &x
}

func optInt8Positive(v *int64) pgtype.Int8 {
	if v == nil || *v <= 0 {
		return pgtype.Int8{Valid: false}
	}
	return pgtype.Int8{Int64: *v, Valid: true}
}

func optInt4Positive(v *int32) pgtype.Int4 {
	if v == nil || *v <= 0 {
		return pgtype.Int4{Valid: false}
	}
	return pgtype.Int4{Int32: *v, Valid: true}
}

func validateBudgetUSDBounded(field string, v *float64, maxVal float64) error {
	if v == nil || *v == 0 {
		return nil
	}
	if math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > maxVal {
		return invalidArgument(field, fmt.Errorf("%s must be between 0 and %.0f", field, maxVal))
	}
	if *v < minBudgetUSD {
		return invalidArgument(field, fmt.Errorf("%s must be 0 (unlimited) or at least %.4f", field, minBudgetUSD))
	}
	return nil
}

func validateBudgetTokens(field string, v *int64) error {
	if v == nil {
		return nil
	}
	if *v < 0 || *v > maxBudgetTokensDaily {
		return invalidArgument(field, fmt.Errorf("%s must be between 0 and %d", field, maxBudgetTokensDaily))
	}
	return nil
}

func validateMaxConcurrency(field string, v *int32) error {
	if v == nil {
		return nil
	}
	if *v < 0 || *v > maxKeyConcurrency {
		return invalidArgument(field, fmt.Errorf("%s must be between 0 and %d", field, maxKeyConcurrency))
	}
	return nil
}

func (s *ProjectService) GetLLMBudget(ctx context.Context, projectID string) (ProjectLLMBudgetView, error) {
	sc, principal, err := scopeAndPrincipal(ctx)
	if err != nil {
		return ProjectLLMBudgetView{}, err
	}
	now := time.Now().UTC()
	dayStart, monthStart := utcBudgetWindowStarts(now)
	scope := store.Scope{TenantID: sc.TenantID, UserID: principal.UserID, ReadOnly: true}

	var (
		proj sqlc.Project
		role string
	)
	err = withScopeReadBatch(ctx, s.store, scope,
		func(q *sqlc.Queries) error {
			p, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID})
			if err != nil {
				return notFoundOr(err, "project")
			}
			proj = p
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
				TenantID: sc.TenantID, ProjectID: projectID, UserID: principal.UserID,
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				return err
			}
			role = r
			return nil
		},
	)
	if err != nil {
		return ProjectLLMBudgetView{}, fmt.Errorf("project %s: %w", projectID, err)
	}
	if err := authz.CanProject(principal, role, authz.ProjectRead); err != nil {
		return ProjectLLMBudgetView{}, fmt.Errorf("project %s: %w", projectID, err)
	}

	var (
		budget      sqlc.ProjectLlmBudget
		budgetFound bool
		usage       sqlc.GetProjectLLMUsageBudgetWindowRow
	)
	err = withScopeReadBatch(ctx, s.store, scope,
		func(q *sqlc.Queries) error {
			b, err := q.GetProjectLLMBudget(ctx, sqlc.GetProjectLLMBudgetParams{
				TenantID: proj.TenantID, ProjectID: proj.ID,
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				return err
			}
			budget = b
			budgetFound = true
			return nil
		},
		func(q *sqlc.Queries) error {
			u, err := q.GetProjectLLMUsageBudgetWindow(ctx, sqlc.GetProjectLLMUsageBudgetWindowParams{
				DayStart:   dayStart,
				MonthStart: monthStart,
				TenantID:   proj.TenantID,
				ProjectID:  proj.ID,
			})
			if err != nil {
				return err
			}
			usage = u
			return nil
		},
	)
	if err != nil {
		return ProjectLLMBudgetView{}, fmt.Errorf("project %s: %w", projectID, err)
	}

	out := ProjectLLMBudgetView{
		ProjectID:        proj.ID,
		UsageUSDDaily:    usage.UsdDaily,
		UsageUSDMonthly:  usage.UsdMonthly,
		UsageTokensDaily: usage.TokensDaily,
	}
	if budgetFound {
		out.BudgetUSDDaily = numericOptFloat64(budget.BudgetUsdDaily)
		out.BudgetUSDMonthly = numericOptFloat64(budget.BudgetUsdMonthly)
		out.BudgetTokensDaily = int8OptPtr(budget.BudgetTokensDaily)
		out.UpdatedAt = utcTimePtr(budget.UpdatedAt)
	}
	return out, nil
}

func (s *ProjectService) UpdateLLMBudget(ctx context.Context, projectID string, in UpdateProjectLLMBudgetInput) (ProjectLLMBudgetView, error) {
	if err := validateBudgetUSDBounded("budget_usd_daily", in.BudgetUSDDaily, maxBudgetUSDDaily); err != nil {
		return ProjectLLMBudgetView{}, err
	}
	if err := validateBudgetUSDBounded("budget_usd_monthly", in.BudgetUSDMonthly, maxBudgetUSDMonthly); err != nil {
		return ProjectLLMBudgetView{}, err
	}
	if err := validateBudgetTokens("budget_tokens_daily", in.BudgetTokensDaily); err != nil {
		return ProjectLLMBudgetView{}, err
	}
	dailyNum, err := float64OptNumeric(in.BudgetUSDDaily)
	if err != nil {
		return ProjectLLMBudgetView{}, invalidArgument("budget_usd_daily", err)
	}
	monthlyNum, err := float64OptNumeric(in.BudgetUSDMonthly)
	if err != nil {
		return ProjectLLMBudgetView{}, invalidArgument("budget_usd_monthly", err)
	}
	tokensDaily := optInt8Positive(in.BudgetTokensDaily)

	var out ProjectLLMBudgetView
	now := time.Now().UTC()
	dayStart, monthStart := utcBudgetWindowStarts(now)
	err = s.withProject(ctx, projectID, authz.ProjectUpdate, func(q *sqlc.Queries, p sqlc.Project) error {
		uid := currentUserID(ctx)
		saved, err := q.UpsertProjectLLMBudget(ctx, sqlc.UpsertProjectLLMBudgetParams{
			ProjectID:         p.ID,
			TenantID:          p.TenantID,
			BudgetUsdDaily:    dailyNum,
			BudgetUsdMonthly:  monthlyNum,
			BudgetTokensDaily: tokensDaily,
			UpdatedBy:         optText(uid),
		})
		if err != nil {
			return err
		}
		if s.audit != nil {
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action:       "updateProjectLlmBudget",
				ResourceType: "project",
				ResourceID:   p.ID,
				Params: map[string]any{
					"budget_usd_daily":    numericOptFloat64(saved.BudgetUsdDaily),
					"budget_usd_monthly":  numericOptFloat64(saved.BudgetUsdMonthly),
					"budget_tokens_daily": int8OptPtr(saved.BudgetTokensDaily),
				},
			}); err != nil {
				return err
			}
		}
		usage, err := q.GetProjectLLMUsageBudgetWindow(ctx, sqlc.GetProjectLLMUsageBudgetWindowParams{
			DayStart:   dayStart,
			MonthStart: monthStart,
			TenantID:   p.TenantID,
			ProjectID:  p.ID,
		})
		if err != nil {
			return err
		}
		out = ProjectLLMBudgetView{
			ProjectID:         p.ID,
			BudgetUSDDaily:    numericOptFloat64(saved.BudgetUsdDaily),
			BudgetUSDMonthly:  numericOptFloat64(saved.BudgetUsdMonthly),
			BudgetTokensDaily: int8OptPtr(saved.BudgetTokensDaily),
			UsageUSDDaily:     usage.UsdDaily,
			UsageUSDMonthly:   usage.UsdMonthly,
			UsageTokensDaily:  usage.TokensDaily,
			UpdatedAt:         utcTimePtr(saved.UpdatedAt),
		}
		return nil
	})
	return out, err
}
