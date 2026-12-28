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
)

var errModelBudgetBatchQueued = errors.New("test: sqlc query queued into model budget read batch")

type modelBudgetCapturedQuery struct {
	sql  string
	args []any
}

type modelBudgetCaptureDBTX struct {
	queries []modelBudgetCapturedQuery
}

func (c *modelBudgetCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, modelBudgetCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errModelBudgetBatchQueued
}

func (c *modelBudgetCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, modelBudgetCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errModelBudgetBatchQueued
}

func (c *modelBudgetCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, modelBudgetCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return modelBudgetCaptureRow{}
}

type modelBudgetCaptureRow struct{}

func (modelBudgetCaptureRow) Scan(_ ...any) error { return errModelBudgetBatchQueued }

type modelBudgetReplayDBTX struct {
	db       *modelBudgetFakeDB
	captured []modelBudgetCapturedQuery
	used     int
}

func (r *modelBudgetReplayDBTX) nextCaptured() (modelBudgetCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return modelBudgetCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *modelBudgetReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *modelBudgetReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *modelBudgetReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return modelBudgetRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type modelBudgetCountingDBTX struct {
	db     *modelBudgetFakeDB
	onCall func()
}

func (c *modelBudgetCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *modelBudgetCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *modelBudgetCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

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

	skipHistory bool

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
	case strings.Contains(sql, "name: GetProjectLLMBudget :one"):
		d.budgetCalls.Add(1)
		if len(args) != 2 {
			return modelBudgetRow{err: fmt.Errorf("GetProjectLLMBudget args len=%d, want 2", len(args))}
		}
		key := modelBudgetProjectKey{tenantID: fmt.Sprint(args[0]), projectID: fmt.Sprint(args[1])}
		if !d.skipHistory {
			d.mu.Lock()
			d.recordedBudgetParams = append(d.recordedBudgetParams, sqlc.GetProjectLLMBudgetParams{
				TenantID:  key.tenantID,
				ProjectID: key.projectID,
			})
			d.mu.Unlock()
		}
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
		if !d.skipHistory {
			d.mu.Lock()
			d.recordedProjectUsageParams = append(d.recordedProjectUsageParams, modelBudgetRecordedProjectUsageQuery{
				dayStart:   dayStart,
				monthStart: monthStart,
				tenantID:   tenantID,
				projectID:  projectID,
				before:     before,
			})
			d.mu.Unlock()
		}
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
		if !d.skipHistory {
			d.mu.Lock()
			d.recordedVKUsageParams = append(d.recordedVKUsageParams, modelBudgetRecordedVKUsageQuery{
				dayStart:     dayStart,
				monthStart:   monthStart,
				tenantID:     tenantID,
				virtualKeyID: vkID,
				before:       before,
			})
			d.mu.Unlock()
		}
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
	db          *modelBudgetFakeDB
	rttDelay    time.Duration
	skipHistory bool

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
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *modelBudgetBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *modelBudgetBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&modelBudgetCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *modelBudgetBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&modelBudgetCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *modelBudgetBaseStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.addRTT(2)
	err := fn(sqlc.New(&modelBudgetCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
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
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	capDB := &modelBudgetCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errModelBudgetBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.addRTT(1)

	repDB := &modelBudgetReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	if repDB.used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, totalQueued)
	}
	return nil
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
					if got := base.batchCalls.Load(); got != 2 {
						t.Fatalf("batchCalls = %d, want 2", got)
					}
					if got := base.rtts.Load(); got != 2 {
						t.Fatalf("rtts = %d, want 2", got)
					}
				} else {
					if got := base.withScopeCalls.Load(); got != 2 {
						t.Fatalf("withScopeCalls = %d, want 2", got)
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
					if got := base.batchCalls.Load(); got != 2 {
						t.Fatalf("batchCalls = %d, want 2", got)
					}
					if got := base.rtts.Load(); got != 2 {
						t.Fatalf("rtts = %d, want 2", got)
					}
					if len(base.batchScopes) != 2 || base.batchScopes[0] != (store.Scope{TenantID: "tnt_1", ReadOnly: true}) || base.batchScopes[1] != (store.Scope{TenantID: "tnt_1", ReadOnly: true}) {
						t.Fatalf("batchScopes = %+v, want 2x {TenantID:tnt_1 ReadOnly:true}", base.batchScopes)
					}
				} else {
					if got := base.withScopeCalls.Load(); got != 2 {
						t.Fatalf("withScopeCalls = %d, want 2", got)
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
			if lim.BudgetUSDDaily == nil || *lim.BudgetUSDDaily != 10.0 {
				t.Fatalf("lim.BudgetUSDDaily = %v, want 10.0", lim.BudgetUSDDaily)
			}
			if usage != (gateway.BudgetWindowUsage{}) {
				t.Fatalf("expected zero usage on usage error, got %+v", usage)
			}
			if got := db.budgetCalls.Load(); got != 1 {
				t.Fatalf("budgetCalls = %d, want 1", got)
			}
			if got := db.projectUsageCalls.Load(); got != 1 {
				t.Fatalf("projectUsageCalls = %d, want 1", got)
			}
			if mode.usesBatch {
				if got := base.batchCalls.Load(); got != 2 {
					t.Fatalf("batchCalls = %d, want 2", got)
				}
			} else {
				if got := base.withScopeCalls.Load(); got != 2 {
					t.Fatalf("withScopeCalls = %d, want 2", got)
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

func legacyGetProjectBudgetAndUsage(ctx context.Context, st Store, tenantID, projectID string, dayStart, monthStart, asOf time.Time) (gateway.BudgetLimit, gateway.BudgetWindowUsage, error) {
	var (
		lim   gateway.BudgetLimit
		usage gateway.BudgetWindowUsage
	)
	err := st.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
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
		params := sqlc.GetProjectLLMUsageBudgetWindowParams{
			DayStart:   ts(dayStart),
			MonthStart: ts(monthStart),
			TenantID:   tenantID,
			ProjectID:  projectID,
		}
		if !asOf.IsZero() {
			params.Before = ts(asOf.UTC())
		}
		u, err := q.GetProjectLLMUsageBudgetWindow(ctx, params)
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

func legacyGetVirtualKeyUsageWindow(ctx context.Context, st Store, tenantID, virtualKeyID string, dayStart, monthStart, asOf time.Time) (gateway.BudgetWindowUsage, error) {
	var usage gateway.BudgetWindowUsage
	err := st.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		params := sqlc.GetVirtualKeyLLMUsageBudgetWindowParams{
			DayStart:     ts(dayStart),
			MonthStart:   ts(monthStart),
			TenantID:     tenantID,
			VirtualKeyID: optText(virtualKeyID),
		}
		if !asOf.IsZero() {
			params.Before = ts(asOf.UTC())
		}
		u, err := q.GetVirtualKeyLLMUsageBudgetWindow(ctx, params)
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

func BenchmarkModelBudgetStore(b *testing.B) {
	ctx := context.Background()
	dayStart := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)

	budgetedRow := sqlc.ProjectLlmBudget{
		ProjectID:         "prj_budgeted",
		TenantID:          "tnt_1",
		BudgetUsdDaily:    mustBudgetNumeric(b, "50.0000"),
		BudgetUsdMonthly:  mustBudgetNumeric(b, "1000.0000"),
		BudgetTokensDaily: pgtype.Int8{Int64: 5_000_000, Valid: true},
	}
	usageRow := sqlc.GetProjectLLMUsageBudgetWindowRow{
		UsdDaily:    12.5,
		UsdMonthly:  240.0,
		TokensDaily: 450_000,
	}
	vkRow := sqlc.GetVirtualKeyLLMUsageBudgetWindowRow{
		UsdDaily:    4.25,
		UsdMonthly:  91.75,
		TokensDaily: 180_000,
	}

	reportMetrics := func(b *testing.B, db *modelBudgetFakeDB, base *modelBudgetBaseStore, rttDelay time.Duration) {
		b.Helper()
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(base.batchCalls.Load())/float64(b.N), "batch_calls/op")
		if rttDelay > 0 {
			b.ReportMetric(float64(base.rtts.Load())/float64(b.N), "simulated_rtts/op")
		}
	}

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("ProjectUnbudgeted/Before_WithScope_3RTTs", func(b *testing.B) {
				db := &modelBudgetFakeDB{
					projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{},
					skipHistory:    true,
				}
				st := &modelBudgetBatchStore{
					modelBudgetBaseStore: modelBudgetBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true},
				}
				b.ResetTimer()
				for range b.N {
					if _, _, err := legacyGetProjectBudgetAndUsage(ctx, st, "tnt_1", "prj_missing", dayStart, monthStart, asOf); err != nil {
						b.Fatalf("legacyGetProjectBudgetAndUsage: %v", err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, &st.modelBudgetBaseStore, rtt.delay)
			})

			b.Run("ProjectUnbudgeted/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
				db := &modelBudgetFakeDB{
					projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{},
					skipHistory:    true,
				}
				st := &modelBudgetBatchStore{
					modelBudgetBaseStore: modelBudgetBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true},
				}
				svc := &CredentialService{store: st}
				b.ResetTimer()
				for range b.N {
					if _, _, err := svc.GetProjectBudgetAndUsage(ctx, "tnt_1", "prj_missing", dayStart, monthStart, asOf); err != nil {
						b.Fatalf("GetProjectBudgetAndUsage: %v", err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, &st.modelBudgetBaseStore, rtt.delay)
			})

			b.Run("ProjectBudgeted/Before_WithScope_4RTTs", func(b *testing.B) {
				db := &modelBudgetFakeDB{
					projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{
						{tenantID: "tnt_1", projectID: "prj_budgeted"}: budgetedRow,
					},
					projectUsages: map[modelBudgetProjectKey]sqlc.GetProjectLLMUsageBudgetWindowRow{
						{tenantID: "tnt_1", projectID: "prj_budgeted"}: usageRow,
					},
					skipHistory: true,
				}
				st := &modelBudgetBatchStore{
					modelBudgetBaseStore: modelBudgetBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true},
				}
				b.ResetTimer()
				for range b.N {
					if _, _, err := legacyGetProjectBudgetAndUsage(ctx, st, "tnt_1", "prj_budgeted", dayStart, monthStart, asOf); err != nil {
						b.Fatalf("legacyGetProjectBudgetAndUsage: %v", err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, &st.modelBudgetBaseStore, rtt.delay)
			})

			b.Run("ProjectBudgeted/After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
				db := &modelBudgetFakeDB{
					projectBudgets: map[modelBudgetProjectKey]sqlc.ProjectLlmBudget{
						{tenantID: "tnt_1", projectID: "prj_budgeted"}: budgetedRow,
					},
					projectUsages: map[modelBudgetProjectKey]sqlc.GetProjectLLMUsageBudgetWindowRow{
						{tenantID: "tnt_1", projectID: "prj_budgeted"}: usageRow,
					},
					skipHistory: true,
				}
				st := &modelBudgetBatchStore{
					modelBudgetBaseStore: modelBudgetBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true},
				}
				svc := &CredentialService{store: st}
				b.ResetTimer()
				for range b.N {
					if _, _, err := svc.GetProjectBudgetAndUsage(ctx, "tnt_1", "prj_budgeted", dayStart, monthStart, asOf); err != nil {
						b.Fatalf("GetProjectBudgetAndUsage: %v", err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, &st.modelBudgetBaseStore, rtt.delay)
			})

			b.Run("VirtualKeyUsageWindow/Before_WithScope_3RTTs", func(b *testing.B) {
				db := &modelBudgetFakeDB{
					vkUsages: map[modelBudgetVKKey]sqlc.GetVirtualKeyLLMUsageBudgetWindowRow{
						{tenantID: "tnt_1", virtualKeyID: "vk_1"}: vkRow,
					},
					skipHistory: true,
				}
				st := &modelBudgetBatchStore{
					modelBudgetBaseStore: modelBudgetBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true},
				}
				b.ResetTimer()
				for range b.N {
					if _, err := legacyGetVirtualKeyUsageWindow(ctx, st, "tnt_1", "vk_1", dayStart, monthStart, asOf); err != nil {
						b.Fatalf("legacyGetVirtualKeyUsageWindow: %v", err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, &st.modelBudgetBaseStore, rtt.delay)
			})

			b.Run("VirtualKeyUsageWindow/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
				db := &modelBudgetFakeDB{
					vkUsages: map[modelBudgetVKKey]sqlc.GetVirtualKeyLLMUsageBudgetWindowRow{
						{tenantID: "tnt_1", virtualKeyID: "vk_1"}: vkRow,
					},
					skipHistory: true,
				}
				st := &modelBudgetBatchStore{
					modelBudgetBaseStore: modelBudgetBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true},
				}
				svc := &CredentialService{store: st}
				b.ResetTimer()
				for range b.N {
					if _, err := svc.GetVirtualKeyUsageWindow(ctx, "tnt_1", "vk_1", dayStart, monthStart, asOf); err != nil {
						b.Fatalf("GetVirtualKeyUsageWindow: %v", err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, &st.modelBudgetBaseStore, rtt.delay)
			})
		})
	}
}
