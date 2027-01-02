package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type modelBudgetRow struct {
	val any
	err error
}

func (r modelBudgetRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type modelBudgetProjectKey struct {
	tenantID  string
	projectID string
}

type modelBudgetVKKey struct {
	tenantID     string
	virtualKeyID string
}

type modelBudgetRecordedProjectUsageQuery struct {
	dayStart   pgtype.Timestamptz
	monthStart pgtype.Timestamptz
	tenantID   string
	projectID  string
	before     pgtype.Timestamptz
}

type modelBudgetRecordedVKUsageQuery struct {
	dayStart     pgtype.Timestamptz
	monthStart   pgtype.Timestamptz
	tenantID     string
	virtualKeyID pgtype.Text
	before       pgtype.Timestamptz
}

type modelBudgetFakeDB struct {
	mu sync.Mutex

	projectBudgets map[modelBudgetProjectKey]sqlc.ProjectLlmBudget
	projectUsages  map[modelBudgetProjectKey]sqlc.GetProjectLLMUsageBudgetWindowRow
	vkUsages       map[modelBudgetVKKey]sqlc.GetVirtualKeyLLMUsageBudgetWindowRow

	budgetErr       error
	projectUsageErr error
	vkUsageErr      error

	queries           atomic.Int64
	budgetCalls       atomic.Int64
	projectUsageCalls atomic.Int64
	vkUsageCalls      atomic.Int64

	recordedBudgetParams       []sqlc.GetProjectLLMBudgetParams
	recordedProjectUsageParams []modelBudgetRecordedProjectUsageQuery
	recordedVKUsageParams      []modelBudgetRecordedVKUsageQuery
}

func (d *modelBudgetFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *modelBudgetFakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	return nil, fmt.Errorf("unexpected Query: %s", sql)
}

func (d *modelBudgetFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetProjectLLMBudgetAndUsage :one"):
		d.budgetCalls.Add(1)
		if len(args) != 5 {
			return modelBudgetRow{err: fmt.Errorf("GetProjectLLMBudgetAndUsage args len=%d, want 5", len(args))}
		}
		dayStart, _ := args[0].(pgtype.Timestamptz)
		tenantID := fmt.Sprint(args[1])
		projectID := fmt.Sprint(args[2])
		monthStart, _ := args[3].(pgtype.Timestamptz)
		before, _ := args[4].(pgtype.Timestamptz)
		key := modelBudgetProjectKey{tenantID: tenantID, projectID: projectID}

		d.mu.Lock()
		d.recordedBudgetParams = append(d.recordedBudgetParams, sqlc.GetProjectLLMBudgetParams{
			TenantID:  tenantID,
			ProjectID: projectID,
		})
		d.mu.Unlock()

		if d.budgetErr != nil {
			return modelBudgetRow{err: d.budgetErr}
		}
		d.mu.Lock()
		b, ok := d.projectBudgets[key]
		u := d.projectUsages[key]
		d.mu.Unlock()
		if !ok {
			return modelBudgetRow{err: pgx.ErrNoRows}
		}
		hasAnyLimit := b.BudgetUsdDaily.Valid || b.BudgetUsdMonthly.Valid || b.BudgetTokensDaily.Valid
		if !hasAnyLimit {
			return modelBudgetRow{val: sqlc.GetProjectLLMBudgetAndUsageRow{
				BudgetUsdDaily:    b.BudgetUsdDaily,
				BudgetUsdMonthly:  b.BudgetUsdMonthly,
				BudgetTokensDaily: b.BudgetTokensDaily,
			}}
		}
		d.projectUsageCalls.Add(1)
		effMonthStart := monthStart
		if !b.BudgetUsdMonthly.Valid && dayStart.Valid && monthStart.Valid && dayStart.Time.After(monthStart.Time) {
			effMonthStart = dayStart
		}
		d.mu.Lock()
		d.recordedProjectUsageParams = append(d.recordedProjectUsageParams, modelBudgetRecordedProjectUsageQuery{
			dayStart:   dayStart,
			monthStart: effMonthStart,
			tenantID:   tenantID,
			projectID:  projectID,
			before:     before,
		})
		d.mu.Unlock()
		if d.projectUsageErr != nil {
			return modelBudgetRow{err: d.projectUsageErr}
		}
		return modelBudgetRow{val: sqlc.GetProjectLLMBudgetAndUsageRow{
			BudgetUsdDaily:    b.BudgetUsdDaily,
			BudgetUsdMonthly:  b.BudgetUsdMonthly,
			BudgetTokensDaily: b.BudgetTokensDaily,
			UsdDaily:          u.UsdDaily,
			UsdMonthly:        u.UsdMonthly,
			TokensDaily:       u.TokensDaily,
		}}

	case strings.Contains(sql, "name: GetProjectLLMBudget :one"):
		d.budgetCalls.Add(1)
		if len(args) != 2 {
			return modelBudgetRow{err: fmt.Errorf("GetProjectLLMBudget args len=%d, want 2", len(args))}
		}
		key := modelBudgetProjectKey{tenantID: fmt.Sprint(args[0]), projectID: fmt.Sprint(args[1])}

		d.mu.Lock()
		d.recordedBudgetParams = append(d.recordedBudgetParams, sqlc.GetProjectLLMBudgetParams{
			TenantID:  key.tenantID,
			ProjectID: key.projectID,
		})
		d.mu.Unlock()

		if d.budgetErr != nil {
			return modelBudgetRow{err: d.budgetErr}
		}
		d.mu.Lock()
		b, ok := d.projectBudgets[key]
		d.mu.Unlock()
		if !ok {
			return modelBudgetRow{err: pgx.ErrNoRows}
		}
		return modelBudgetRow{val: b}

	case strings.Contains(sql, "name: GetProjectLLMUsageBudgetWindow :one"):
		d.projectUsageCalls.Add(1)
		if len(args) != 5 {
			return modelBudgetRow{err: fmt.Errorf("GetProjectLLMUsageBudgetWindow args len=%d, want 5", len(args))}
		}
		dayStart, _ := args[0].(pgtype.Timestamptz)
		monthStart, _ := args[1].(pgtype.Timestamptz)
		tenantID := fmt.Sprint(args[2])
		projectID := fmt.Sprint(args[3])
		before, _ := args[4].(pgtype.Timestamptz)

		d.mu.Lock()
		d.recordedProjectUsageParams = append(d.recordedProjectUsageParams, modelBudgetRecordedProjectUsageQuery{
			dayStart:   dayStart,
			monthStart: monthStart,
			tenantID:   tenantID,
			projectID:  projectID,
			before:     before,
		})
		d.mu.Unlock()

		if d.projectUsageErr != nil {
			return modelBudgetRow{err: d.projectUsageErr}
		}
		d.mu.Lock()
		u := d.projectUsages[modelBudgetProjectKey{tenantID: tenantID, projectID: projectID}]
		d.mu.Unlock()
		return modelBudgetRow{val: u}

	case strings.Contains(sql, "name: GetVirtualKeyLLMUsageBudgetWindow :one"):
		d.vkUsageCalls.Add(1)
		if len(args) != 5 {
			return modelBudgetRow{err: fmt.Errorf("GetVirtualKeyLLMUsageBudgetWindow args len=%d, want 5", len(args))}
		}
		dayStart, _ := args[0].(pgtype.Timestamptz)
		monthStart, _ := args[1].(pgtype.Timestamptz)
		tenantID := fmt.Sprint(args[2])
		vkID, _ := args[3].(pgtype.Text)
		before, _ := args[4].(pgtype.Timestamptz)

		d.mu.Lock()
		d.recordedVKUsageParams = append(d.recordedVKUsageParams, modelBudgetRecordedVKUsageQuery{
			dayStart:     dayStart,
			monthStart:   monthStart,
			tenantID:     tenantID,
			virtualKeyID: vkID,
			before:       before,
		})
		d.mu.Unlock()

		if d.vkUsageErr != nil {
			return modelBudgetRow{err: d.vkUsageErr}
		}
		d.mu.Lock()
		u := d.vkUsages[modelBudgetVKKey{tenantID: tenantID, virtualKeyID: vkID.String}]
		d.mu.Unlock()
		return modelBudgetRow{val: u}

	default:
		return modelBudgetRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type modelBudgetBaseStore struct {
	db *modelBudgetFakeDB

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *modelBudgetBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
}

func (s *modelBudgetBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *modelBudgetBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *modelBudgetBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)

	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()

	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *modelBudgetBaseStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.addRTT(2)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

type modelBudgetFallbackStore struct {
	modelBudgetBaseStore
}

type modelBudgetBatchStore struct {
	modelBudgetBaseStore
}

var (
	_ Store            = (*modelBudgetFallbackStore)(nil)
	_ Store            = (*modelBudgetBatchStore)(nil)
	_ scopeReadBatcher = (*modelBudgetBatchStore)(nil)
)

func (s *modelBudgetBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)

	s.mu.Lock()
	s.batchScopes = append(s.batchScopes, scope)
	s.batchStepCounts = append(s.batchStepCounts, len(steps))
	s.mu.Unlock()

	return storetest.RunReadBatch(s.db, func(_ []storetest.CapturedQuery) error {
		s.addRTT(1)
		return nil
	}, steps...)
}

type modelBudgetStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *modelBudgetFakeDB) (Store, *modelBudgetBaseStore)
}

func modelBudgetStoreModes() []modelBudgetStoreMode {
	return []modelBudgetStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *modelBudgetFakeDB) (Store, *modelBudgetBaseStore) {
				st := &modelBudgetBatchStore{modelBudgetBaseStore: modelBudgetBaseStore{db: db}}
				return st, &st.modelBudgetBaseStore
			},
		},
		{
			name:      "WithScopeFallback",
			usesBatch: false,
			make: func(db *modelBudgetFakeDB) (Store, *modelBudgetBaseStore) {
				st := &modelBudgetFallbackStore{modelBudgetBaseStore: modelBudgetBaseStore{db: db}}
				return st, &st.modelBudgetBaseStore
			},
		},
	}
}

func mustBudgetNumeric(t testing.TB, s string) pgtype.Numeric {
	t.Helper()
	var n pgtype.Numeric
	if err := n.Scan(s); err != nil {
		t.Fatalf("numeric scan %q: %v", s, err)
	}
	return n
}

func TestGetProjectBudgetAndUsage_MissingRow(t *testing.T) {
	dayStart := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)

	for _, mode := range modelBudgetStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &modelBudgetFakeDB{
				projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{},
				projectUsages: map[modelBudgetProjectKey]sqlc.GetProjectLLMUsageBudgetWindowRow{
					{tenantID: "tnt_1", projectID: "prj_1"}: {UsdDaily: 99, UsdMonthly: 999, TokensDaily: 9999},
				},
			}
			st, base := mode.make(db)
			svc := &CredentialService{store: st}

			lim, usage, err := svc.GetProjectBudgetAndUsage(context.Background(), "tnt_1", "prj_1", dayStart, monthStart, asOf)
			if err != nil {
				t.Fatalf("GetProjectBudgetAndUsage: %v", err)
			}
			if lim.BudgetUSDDaily != nil || lim.BudgetUSDMonthly != nil || lim.BudgetTokensDaily != nil || lim.MaxConcurrency != nil {
				t.Fatalf("expected zero limits, got %+v", lim)
			}
			if usage != (gateway.BudgetWindowUsage{}) {
				t.Fatalf("expected zero usage, got %+v", usage)
			}
			if got := db.budgetCalls.Load(); got != 1 {
				t.Fatalf("budgetCalls = %d, want 1", got)
			}
			if got := db.projectUsageCalls.Load(); got != 0 {
				t.Fatalf("projectUsageCalls = %d, want 0", got)
			}
			if mode.usesBatch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
				if got := base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("withScopeCalls = %d, want 0", got)
				}
				if got := base.rtts.Load(); got != 1 {
					t.Fatalf("rtts = %d, want 1", got)
				}
				if len(base.batchScopes) != 1 || base.batchScopes[0] != (store.Scope{TenantID: "tnt_1", ReadOnly: true}) {
					t.Fatalf("batchScopes = %+v, want [{TenantID:tnt_1 ReadOnly:true}]", base.batchScopes)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
				if got := base.batchCalls.Load(); got != 0 {
					t.Fatalf("batchCalls = %d, want 0", got)
				}
				if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != (store.Scope{TenantID: "tnt_1", ReadOnly: true}) {
					t.Fatalf("withScopeScopes = %+v, want [{TenantID:tnt_1 ReadOnly:true}]", base.withScopeScopes)
				}
			}
		})
	}
}

func TestGetProjectBudgetAndUsage_AllNullLimits(t *testing.T) {
	dayStart := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)

	for _, mode := range modelBudgetStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &modelBudgetFakeDB{
				projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{
					{tenantID: "tnt_1", projectID: "prj_unlim"}: {
						ProjectID:         "prj_unlim",
						TenantID:          "tnt_1",
						BudgetUsdDaily:    pgtype.Numeric{Valid: false},
						BudgetUsdMonthly:  pgtype.Numeric{Valid: false},
						BudgetTokensDaily: pgtype.Int8{Valid: false},
					},
				},
				projectUsages: map[modelBudgetProjectKey]sqlc.GetProjectLLMUsageBudgetWindowRow{
					{tenantID: "tnt_1", projectID: "prj_unlim"}: {UsdDaily: 12.5, UsdMonthly: 120.5, TokensDaily: 42000},
				},
			}
			st, base := mode.make(db)
			svc := &CredentialService{store: st}

			lim, usage, err := svc.GetProjectBudgetAndUsage(context.Background(), "tnt_1", "prj_unlim", dayStart, monthStart, asOf)
			if err != nil {
				t.Fatalf("GetProjectBudgetAndUsage: %v", err)
			}
			if lim.BudgetUSDDaily != nil || lim.BudgetUSDMonthly != nil || lim.BudgetTokensDaily != nil {
				t.Fatalf("expected all-nil limits, got %+v", lim)
			}
			if usage != (gateway.BudgetWindowUsage{}) {
				t.Fatalf("expected zero usage (short-circuit), got %+v", usage)
			}
			if got := db.budgetCalls.Load(); got != 1 {
				t.Fatalf("budgetCalls = %d, want 1", got)
			}
			if got := db.projectUsageCalls.Load(); got != 0 {
				t.Fatalf("projectUsageCalls = %d, want 0", got)
			}
			if mode.usesBatch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
				if got := base.rtts.Load(); got != 1 {
					t.Fatalf("rtts = %d, want 1", got)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
			}
		})
	}
}

func TestGetProjectBudgetAndUsage_ZeroLimitsAreNonNil(t *testing.T) {
	dayStart := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		budget sqlc.ProjectLlmBudget
		assert func(t *testing.T, lim gateway.BudgetLimit)
	}{
		{
			name: "zero_daily_usd",
			budget: sqlc.ProjectLlmBudget{
				ProjectID:      "prj_zero",
				TenantID:       "tnt_1",
				BudgetUsdDaily: mustBudgetNumeric(t, "0.0000"),
			},
			assert: func(t *testing.T, lim gateway.BudgetLimit) {
				t.Helper()
				if lim.BudgetUSDDaily == nil || *lim.BudgetUSDDaily != 0 {
					t.Fatalf("BudgetUSDDaily = %v, want non-nil 0.0", lim.BudgetUSDDaily)
				}
				if lim.BudgetUSDMonthly != nil || lim.BudgetTokensDaily != nil {
					t.Fatalf("expected monthly/tokens nil, got %+v", lim)
				}
			},
		},
		{
			name: "zero_monthly_usd",
			budget: sqlc.ProjectLlmBudget{
				ProjectID:        "prj_zero",
				TenantID:         "tnt_1",
				BudgetUsdMonthly: mustBudgetNumeric(t, "0"),
			},
			assert: func(t *testing.T, lim gateway.BudgetLimit) {
				t.Helper()
				if lim.BudgetUSDMonthly == nil || *lim.BudgetUSDMonthly != 0 {
					t.Fatalf("BudgetUSDMonthly = %v, want non-nil 0.0", lim.BudgetUSDMonthly)
				}
				if lim.BudgetUSDDaily != nil || lim.BudgetTokensDaily != nil {
					t.Fatalf("expected daily/tokens nil, got %+v", lim)
				}
			},
		},
		{
			name: "zero_daily_tokens",
			budget: sqlc.ProjectLlmBudget{
				ProjectID:         "prj_zero",
				TenantID:          "tnt_1",
				BudgetTokensDaily: pgtype.Int8{Int64: 0, Valid: true},
			},
			assert: func(t *testing.T, lim gateway.BudgetLimit) {
				t.Helper()
				if lim.BudgetTokensDaily == nil || *lim.BudgetTokensDaily != 0 {
					t.Fatalf("BudgetTokensDaily = %v, want non-nil 0", lim.BudgetTokensDaily)
				}
				if lim.BudgetUSDDaily != nil || lim.BudgetUSDMonthly != nil {
					t.Fatalf("expected usd limits nil, got %+v", lim)
				}
			},
		},
	}

	for _, tc := range cases {
		for _, mode := range modelBudgetStoreModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				wantUsage := gateway.BudgetWindowUsage{USDDaily: 3.25, USDMonthly: 18.75, TokensDaily: 12500}
				db := &modelBudgetFakeDB{
					projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{
						{tenantID: "tnt_1", projectID: "prj_zero"}: tc.budget,
					},
					projectUsages: map[modelBudgetProjectKey]sqlc.GetProjectLLMUsageBudgetWindowRow{
						{tenantID: "tnt_1", projectID: "prj_zero"}: {
							UsdDaily:    wantUsage.USDDaily,
							UsdMonthly:  wantUsage.USDMonthly,
							TokensDaily: wantUsage.TokensDaily,
						},
					},
				}
				st, base := mode.make(db)
				svc := &CredentialService{store: st}

				lim, usage, err := svc.GetProjectBudgetAndUsage(context.Background(), "tnt_1", "prj_zero", dayStart, monthStart, asOf)
				if err != nil {
					t.Fatalf("GetProjectBudgetAndUsage: %v", err)
				}
				tc.assert(t, lim)
				if usage != wantUsage {
					t.Fatalf("usage = %+v, want %+v", usage, wantUsage)
				}
				if got := db.budgetCalls.Load(); got != 1 {
					t.Fatalf("budgetCalls = %d, want 1", got)
				}
				if got := db.projectUsageCalls.Load(); got != 1 {
					t.Fatalf("projectUsageCalls = %d, want 1", got)
				}
				if mode.usesBatch {
					if got := base.batchCalls.Load(); got != 1 {
						t.Fatalf("batchCalls = %d, want 1", got)
					}
					if got := base.rtts.Load(); got != 1 {
						t.Fatalf("rtts = %d, want 1", got)
					}
				} else {
					if got := base.withScopeCalls.Load(); got != 1 {
						t.Fatalf("withScopeCalls = %d, want 1", got)
					}
				}
			})
		}
	}
}

func TestGetProjectBudgetAndUsage_LimitsAndAsOf(t *testing.T) {
	dayStart := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	shanghai := time.FixedZone("CST", 8*3600)
	asOfNonZero := time.Date(2026, 12, 26, 22, 15, 30, 0, shanghai)

	cases := []struct {
		name string
		asOf time.Time
	}{
		{name: "non_zero_asOf_normalized_to_UTC", asOf: asOfNonZero},
		{name: "zero_asOf_null_before", asOf: time.Time{}},
	}

	for _, tc := range cases {
		for _, mode := range modelBudgetStoreModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				db := &modelBudgetFakeDB{
					projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{
						{tenantID: "tnt_1", projectID: "prj_1"}: {
							ProjectID:         "prj_1",
							TenantID:          "tnt_1",
							BudgetUsdDaily:    mustBudgetNumeric(t, "25.5000"),
							BudgetUsdMonthly:  mustBudgetNumeric(t, "500.2500"),
							BudgetTokensDaily: pgtype.Int8{Int64: 2_000_000, Valid: true},
						},
					},
					projectUsages: map[modelBudgetProjectKey]sqlc.GetProjectLLMUsageBudgetWindowRow{
						{tenantID: "tnt_1", projectID: "prj_1"}: {
							UsdDaily:    10.125,
							UsdMonthly:  210.5,
							TokensDaily: 750_000,
						},
					},
				}
				st, base := mode.make(db)
				svc := &CredentialService{store: st}

				lim, usage, err := svc.GetProjectBudgetAndUsage(context.Background(), "tnt_1", "prj_1", dayStart, monthStart, tc.asOf)
				if err != nil {
					t.Fatalf("GetProjectBudgetAndUsage: %v", err)
				}
				if lim.BudgetUSDDaily == nil || *lim.BudgetUSDDaily != 25.5 {
					t.Fatalf("BudgetUSDDaily = %v, want 25.5", lim.BudgetUSDDaily)
				}
				if lim.BudgetUSDMonthly == nil || *lim.BudgetUSDMonthly != 500.25 {
					t.Fatalf("BudgetUSDMonthly = %v, want 500.25", lim.BudgetUSDMonthly)
				}
				if lim.BudgetTokensDaily == nil || *lim.BudgetTokensDaily != 2_000_000 {
					t.Fatalf("BudgetTokensDaily = %v, want 2000000", lim.BudgetTokensDaily)
				}
				wantUsage := gateway.BudgetWindowUsage{USDDaily: 10.125, USDMonthly: 210.5, TokensDaily: 750_000}
				if usage != wantUsage {
					t.Fatalf("usage = %+v, want %+v", usage, wantUsage)
				}

				if len(db.recordedProjectUsageParams) != 1 {
					t.Fatalf("recordedProjectUsageParams len = %d, want 1", len(db.recordedProjectUsageParams))
				}
				gotParams := db.recordedProjectUsageParams[0]
				if !gotParams.dayStart.Valid || !gotParams.dayStart.Time.Equal(dayStart) {
					t.Fatalf("dayStart = %+v, want %v", gotParams.dayStart, dayStart)
				}
				if !gotParams.monthStart.Valid || !gotParams.monthStart.Time.Equal(monthStart) {
					t.Fatalf("monthStart = %+v, want %v", gotParams.monthStart, monthStart)
				}
				if gotParams.tenantID != "tnt_1" || gotParams.projectID != "prj_1" {
					t.Fatalf("tenant/project = %s/%s, want tnt_1/prj_1", gotParams.tenantID, gotParams.projectID)
				}
				if tc.asOf.IsZero() {
					if gotParams.before.Valid {
						t.Fatalf("expected NULL before when asOf is zero, got %+v", gotParams.before)
					}
				} else {
					if !gotParams.before.Valid || !gotParams.before.Time.Equal(tc.asOf.UTC()) || gotParams.before.Time.Location() != time.UTC {
						t.Fatalf("before = %+v (loc=%v), want UTC %v", gotParams.before, gotParams.before.Time.Location(), tc.asOf.UTC())
					}
				}

				if mode.usesBatch {
					if got := base.batchCalls.Load(); got != 1 {
						t.Fatalf("batchCalls = %d, want 1", got)
					}
					if got := base.rtts.Load(); got != 1 {
						t.Fatalf("rtts = %d, want 1", got)
					}
					if len(base.batchScopes) != 1 || base.batchScopes[0] != (store.Scope{TenantID: "tnt_1", ReadOnly: true}) {
						t.Fatalf("batchScopes = %+v, want 1x {TenantID:tnt_1 ReadOnly:true}", base.batchScopes)
					}
				} else {
					if got := base.withScopeCalls.Load(); got != 1 {
						t.Fatalf("withScopeCalls = %d, want 1", got)
					}
				}
			})
		}
	}
}

func TestGetProjectBudgetAndUsage_Errors(t *testing.T) {
	dayStart := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	budgetErr := errors.New("db budget lookup failed")
	usageErr := errors.New("db project usage window failed")

	for _, mode := range modelBudgetStoreModes() {
		t.Run("budget_error/"+mode.name, func(t *testing.T) {
			db := &modelBudgetFakeDB{
				budgetErr: budgetErr,
			}
			st, base := mode.make(db)
			svc := &CredentialService{store: st}

			lim, usage, err := svc.GetProjectBudgetAndUsage(context.Background(), "tnt_1", "prj_1", dayStart, monthStart, asOf)
			if !errors.Is(err, budgetErr) {
				t.Fatalf("err = %v, want %v", err, budgetErr)
			}
			if lim != (gateway.BudgetLimit{}) || usage != (gateway.BudgetWindowUsage{}) {
				t.Fatalf("expected zero lim/usage on budget error, got lim=%+v usage=%+v", lim, usage)
			}
			if got := db.projectUsageCalls.Load(); got != 0 {
				t.Fatalf("projectUsageCalls = %d, want 0", got)
			}
			if mode.usesBatch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
			}
		})

		t.Run("usage_error/"+mode.name, func(t *testing.T) {
			db := &modelBudgetFakeDB{
				projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{
					{tenantID: "tnt_1", projectID: "prj_1"}: {
						ProjectID:      "prj_1",
						TenantID:       "tnt_1",
						BudgetUsdDaily: mustBudgetNumeric(t, "10.0000"),
					},
				},
				projectUsageErr: usageErr,
			}
			st, base := mode.make(db)
			svc := &CredentialService{store: st}

			lim, usage, err := svc.GetProjectBudgetAndUsage(context.Background(), "tnt_1", "prj_1", dayStart, monthStart, asOf)
			if !errors.Is(err, usageErr) {
				t.Fatalf("err = %v, want %v", err, usageErr)
			}
			if lim != (gateway.BudgetLimit{}) || usage != (gateway.BudgetWindowUsage{}) {
				t.Fatalf("expected zero lim/usage on combined query error, got lim=%+v usage=%+v", lim, usage)
			}
			if got := db.budgetCalls.Load(); got != 1 {
				t.Fatalf("budgetCalls = %d, want 1", got)
			}
			if got := db.projectUsageCalls.Load(); got != 1 {
				t.Fatalf("projectUsageCalls = %d, want 1", got)
			}
			if mode.usesBatch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
			}
		})
	}
}

func TestGetVirtualKeyUsageWindow_ActiveAndAsOf(t *testing.T) {
	dayStart := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	shanghai := time.FixedZone("CST", 8*3600)
	asOfNonZero := time.Date(2026, 12, 26, 22, 30, 0, 0, shanghai)

	cases := []struct {
		name string
		asOf time.Time
	}{
		{name: "non_zero_asOf_normalized_to_UTC", asOf: asOfNonZero},
		{name: "zero_asOf_null_before", asOf: time.Time{}},
	}

	for _, tc := range cases {
		for _, mode := range modelBudgetStoreModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				wantUsage := gateway.BudgetWindowUsage{USDDaily: 4.75, USDMonthly: 88.125, TokensDaily: 310_000}
				db := &modelBudgetFakeDB{
					vkUsages: map[modelBudgetVKKey]sqlc.GetVirtualKeyLLMUsageBudgetWindowRow{
						{tenantID: "tnt_1", virtualKeyID: "vk_123"}: {
							UsdDaily:    wantUsage.USDDaily,
							UsdMonthly:  wantUsage.USDMonthly,
							TokensDaily: wantUsage.TokensDaily,
						},
					},
				}
				st, base := mode.make(db)
				svc := &CredentialService{store: st}

				usage, err := svc.GetVirtualKeyUsageWindow(context.Background(), "tnt_1", "vk_123", dayStart, monthStart, tc.asOf)
				if err != nil {
					t.Fatalf("GetVirtualKeyUsageWindow: %v", err)
				}
				if usage != wantUsage {
					t.Fatalf("usage = %+v, want %+v", usage, wantUsage)
				}
				if got := db.vkUsageCalls.Load(); got != 1 {
					t.Fatalf("vkUsageCalls = %d, want 1", got)
				}
				if len(db.recordedVKUsageParams) != 1 {
					t.Fatalf("recordedVKUsageParams len = %d, want 1", len(db.recordedVKUsageParams))
				}
				gotParams := db.recordedVKUsageParams[0]
				if !gotParams.dayStart.Valid || !gotParams.dayStart.Time.Equal(dayStart) {
					t.Fatalf("dayStart = %+v, want %v", gotParams.dayStart, dayStart)
				}
				if !gotParams.monthStart.Valid || !gotParams.monthStart.Time.Equal(monthStart) {
					t.Fatalf("monthStart = %+v, want %v", gotParams.monthStart, monthStart)
				}
				if gotParams.tenantID != "tnt_1" {
					t.Fatalf("tenantID = %q, want tnt_1", gotParams.tenantID)
				}
				if !gotParams.virtualKeyID.Valid || gotParams.virtualKeyID.String != "vk_123" {
					t.Fatalf("virtualKeyID = %+v, want valid vk_123", gotParams.virtualKeyID)
				}
				if tc.asOf.IsZero() {
					if gotParams.before.Valid {
						t.Fatalf("expected NULL before when asOf is zero, got %+v", gotParams.before)
					}
				} else {
					if !gotParams.before.Valid || !gotParams.before.Time.Equal(tc.asOf.UTC()) || gotParams.before.Time.Location() != time.UTC {
						t.Fatalf("before = %+v (loc=%v), want UTC %v", gotParams.before, gotParams.before.Time.Location(), tc.asOf.UTC())
					}
				}
				if mode.usesBatch {
					if got := base.batchCalls.Load(); got != 1 {
						t.Fatalf("batchCalls = %d, want 1", got)
					}
					if got := base.withScopeCalls.Load(); got != 0 {
						t.Fatalf("withScopeCalls = %d, want 0", got)
					}
					if got := base.rtts.Load(); got != 1 {
						t.Fatalf("rtts = %d, want 1", got)
					}
					if len(base.batchScopes) != 1 || base.batchScopes[0] != (store.Scope{TenantID: "tnt_1", ReadOnly: true}) {
						t.Fatalf("batchScopes = %+v, want [{TenantID:tnt_1 ReadOnly:true}]", base.batchScopes)
					}
				} else {
					if got := base.withScopeCalls.Load(); got != 1 {
						t.Fatalf("withScopeCalls = %d, want 1", got)
					}
					if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != (store.Scope{TenantID: "tnt_1", ReadOnly: true}) {
						t.Fatalf("withScopeScopes = %+v, want [{TenantID:tnt_1 ReadOnly:true}]", base.withScopeScopes)
					}
				}
			})
		}
	}
}

func TestGetVirtualKeyUsageWindow_Error(t *testing.T) {
	dayStart := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	vkErr := errors.New("db virtual key usage window failed")

	for _, mode := range modelBudgetStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &modelBudgetFakeDB{vkUsageErr: vkErr}
			st, base := mode.make(db)
			svc := &CredentialService{store: st}

			usage, err := svc.GetVirtualKeyUsageWindow(context.Background(), "tnt_1", "vk_123", dayStart, monthStart, asOf)
			if !errors.Is(err, vkErr) {
				t.Fatalf("err = %v, want %v", err, vkErr)
			}
			if usage != (gateway.BudgetWindowUsage{}) {
				t.Fatalf("expected zero usage on error, got %+v", usage)
			}
			if mode.usesBatch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
			}
		})
	}
}

func TestGetProjectBudgetAndUsage_DailyOnlyNarrowsMonthStart(t *testing.T) {
	dayStart := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	firstOfMonth := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)

	cases := []struct {
		name           string
		dayStart       time.Time
		monthStart     time.Time
		budget         sqlc.ProjectLlmBudget
		wantMonthStart time.Time
	}{
		{
			name:       "daily_usd_only_uses_day_start",
			dayStart:   dayStart,
			monthStart: monthStart,
			budget: sqlc.ProjectLlmBudget{
				ProjectID:      "prj_1",
				TenantID:       "tnt_1",
				BudgetUsdDaily: mustBudgetNumeric(t, "10.0000"),
			},
			wantMonthStart: dayStart,
		},
		{
			name:       "daily_tokens_only_uses_day_start",
			dayStart:   dayStart,
			monthStart: monthStart,
			budget: sqlc.ProjectLlmBudget{
				ProjectID:         "prj_1",
				TenantID:          "tnt_1",
				BudgetTokensDaily: pgtype.Int8{Int64: 500_000, Valid: true},
			},
			wantMonthStart: dayStart,
		},
		{
			name:       "daily_usd_and_tokens_without_monthly_uses_day_start",
			dayStart:   dayStart,
			monthStart: monthStart,
			budget: sqlc.ProjectLlmBudget{
				ProjectID:         "prj_1",
				TenantID:          "tnt_1",
				BudgetUsdDaily:    mustBudgetNumeric(t, "10.0000"),
				BudgetTokensDaily: pgtype.Int8{Int64: 500_000, Valid: true},
			},
			wantMonthStart: dayStart,
		},
		{
			name:       "monthly_set_preserves_month_start",
			dayStart:   dayStart,
			monthStart: monthStart,
			budget: sqlc.ProjectLlmBudget{
				ProjectID:        "prj_1",
				TenantID:         "tnt_1",
				BudgetUsdDaily:   mustBudgetNumeric(t, "10.0000"),
				BudgetUsdMonthly: mustBudgetNumeric(t, "200.0000"),
			},
			wantMonthStart: monthStart,
		},
		{
			name:       "first_of_month_daily_only_keeps_same_start",
			dayStart:   firstOfMonth,
			monthStart: firstOfMonth,
			budget: sqlc.ProjectLlmBudget{
				ProjectID:      "prj_1",
				TenantID:       "tnt_1",
				BudgetUsdDaily: mustBudgetNumeric(t, "10.0000"),
			},
			wantMonthStart: firstOfMonth,
		},
	}

	for _, tc := range cases {
		for _, mode := range modelBudgetStoreModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				db := &modelBudgetFakeDB{
					projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{
						{tenantID: "tnt_1", projectID: "prj_1"}: tc.budget,
					},
					projectUsages: map[modelBudgetProjectKey]sqlc.GetProjectLLMUsageBudgetWindowRow{
						{tenantID: "tnt_1", projectID: "prj_1"}: {UsdDaily: 2.5, UsdMonthly: 2.5, TokensDaily: 1000},
					},
				}
				st, _ := mode.make(db)
				svc := &CredentialService{store: st}

				if _, _, err := svc.GetProjectBudgetAndUsage(context.Background(), "tnt_1", "prj_1", tc.dayStart, tc.monthStart, asOf); err != nil {
					t.Fatalf("GetProjectBudgetAndUsage: %v", err)
				}
				if len(db.recordedProjectUsageParams) != 1 {
					t.Fatalf("recordedProjectUsageParams len = %d, want 1", len(db.recordedProjectUsageParams))
				}
				got := db.recordedProjectUsageParams[0]
				if !got.dayStart.Valid || !got.dayStart.Time.Equal(tc.dayStart) {
					t.Fatalf("dayStart = %+v, want %v", got.dayStart, tc.dayStart)
				}
				if !got.monthStart.Valid || !got.monthStart.Time.Equal(tc.wantMonthStart) {
					t.Fatalf("monthStart = %+v, want %v", got.monthStart, tc.wantMonthStart)
				}
			})
		}
	}
}
