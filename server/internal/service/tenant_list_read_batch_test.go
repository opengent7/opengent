package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errTenantListBatchQueued = errors.New("test: sqlc query queued into tenant list read batch")

type tenantListCapturedQuery struct {
	sql  string
	args []any
}

type tenantListCaptureDBTX struct {
	queries []tenantListCapturedQuery
}

func (c *tenantListCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, tenantListCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errTenantListBatchQueued
}

func (c *tenantListCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, tenantListCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errTenantListBatchQueued
}

func (c *tenantListCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, tenantListCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return tenantListCaptureRow{}
}

type tenantListCaptureRow struct{}

func (tenantListCaptureRow) Scan(_ ...any) error { return errTenantListBatchQueued }

type tenantListErrorRow struct{ err error }

func (r tenantListErrorRow) Scan(_ ...any) error { return r.err }

type tenantListCountRow struct {
	count int64
	err   error
}

func (r tenantListCountRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("count row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*int64) = r.count
	return nil
}

func scanTenantListStruct(src any, dest []any) error {
	v := reflect.ValueOf(src)
	if v.Kind() != reflect.Struct {
		return fmt.Errorf("scanTenantListStruct: expected struct, got %T", src)
	}
	if len(dest) != v.NumField() {
		return fmt.Errorf("scanTenantListStruct(%T): got %d scan dests, want %d", src, len(dest), v.NumField())
	}
	for i := range v.NumField() {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer || dv.IsNil() {
			return fmt.Errorf("scanTenantListStruct(%T): dest[%d] is not a non-nil pointer", src, i)
		}
		dv.Elem().Set(v.Field(i))
	}
	return nil
}

type tenantListSliceRows[T any] struct {
	rows    []T
	idx     int
	rowsErr error
}

func (*tenantListSliceRows[T]) Close()                                       {}
func (r *tenantListSliceRows[T]) Err() error                                 { return r.rowsErr }
func (*tenantListSliceRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*tenantListSliceRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*tenantListSliceRows[T]) RawValues() [][]byte                          { return nil }
func (*tenantListSliceRows[T]) Conn() *pgx.Conn                              { return nil }
func (*tenantListSliceRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*tenantListSliceRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *tenantListSliceRows[T]) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *tenantListSliceRows[T]) Scan(dest ...any) error {
	return scanTenantListStruct(r.rows[r.idx-1], dest)
}

type tenantListReplayDBTX struct {
	db       *tenantListFakeDB
	captured []tenantListCapturedQuery
	used     int
}

func (r *tenantListReplayDBTX) nextCaptured() (tenantListCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return tenantListCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *tenantListReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *tenantListReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *tenantListReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return tenantListErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type tenantListCountingDBTX struct {
	db     *tenantListFakeDB
	onCall func()
}

func (c *tenantListCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *tenantListCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *tenantListCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type tenantListFakeDB struct {
	mu sync.Mutex

	tenants []sqlc.Tenant
	plans   []sqlc.Plan

	listTenantsErr  error
	countTenantsErr error
	listPlansErr    error
	skipHistory     bool

	queries          atomic.Int64
	countTenantCalls atomic.Int64
	listParams       []sqlc.ListTenantsParams
	countParams      []sqlc.CountTenantsParams
}

func filterFakeTenants(all []sqlc.Tenant, q pgtype.Text, status pgtype.Text, planID pgtype.Text, ids []string) []sqlc.Tenant {
	idSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		idSet[id] = true
	}
	out := make([]sqlc.Tenant, 0, len(all))
	for _, t := range all {
		if t.System {
			continue
		}
		if q.Valid && q.String != "" {
			needle := strings.ToLower(strings.ReplaceAll(q.String, `\\`, `\`))
			needle = strings.ReplaceAll(needle, `\%`, `%`)
			needle = strings.ReplaceAll(needle, `\_`, `_`)
			if !strings.Contains(strings.ToLower(t.Name), needle) && !strings.Contains(strings.ToLower(t.Slug), needle) {
				continue
			}
		}
		if status.Valid && t.Status != status.String {
			continue
		}
		if planID.Valid && t.PlanID != planID.String {
			continue
		}
		if len(idSet) > 0 && !idSet[t.ID] {
			continue
		}
		out = append(out, t)
	}
	return out
}

func (db *tenantListFakeDB) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.queries.Add(1)
	return pgconn.NewCommandTag("OK"), nil
}

func (db *tenantListFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: ListTenants :many"):
		if len(args) != 7 {
			return nil, fmt.Errorf("ListTenants: got %d args, want 7", len(args))
		}
		p := sqlc.ListTenantsParams{
			Q:              args[0].(pgtype.Text),
			Status:         args[1].(pgtype.Text),
			PlanID:         args[2].(pgtype.Text),
			Ids:            args[3].([]string),
			AfterCreatedAt: args[4].(pgtype.Timestamptz),
			AfterID:        args[5].(pgtype.Text),
			PageLimit:      args[6].(int32),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.listParams = append(db.listParams, p)
			db.mu.Unlock()
		}
		if db.listTenantsErr != nil {
			return nil, db.listTenantsErr
		}
		filtered := filterFakeTenants(db.tenants, p.Q, p.Status, p.PlanID, p.Ids)
		paged := make([]sqlc.Tenant, 0, len(filtered))
		for _, t := range filtered {
			if p.AfterCreatedAt.Valid {
				if t.CreatedAt.Time.Before(p.AfterCreatedAt.Time) {
					continue
				}
				if t.CreatedAt.Time.Equal(p.AfterCreatedAt.Time) && t.ID <= p.AfterID.String {
					continue
				}
			}
			paged = append(paged, t)
			if len(paged) >= int(p.PageLimit) {
				break
			}
		}
		return &tenantListSliceRows[sqlc.Tenant]{rows: paged}, nil
	case strings.Contains(query, "-- name: ListPlans :many"):
		if db.listPlansErr != nil {
			return nil, db.listPlansErr
		}
		return &tenantListSliceRows[sqlc.Plan]{rows: db.plans}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (db *tenantListFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return tenantListErrorRow{err: err}
	}
	db.queries.Add(1)
	if strings.Contains(query, "-- name: CountTenants :one") {
		db.countTenantCalls.Add(1)
		if len(args) != 4 {
			return tenantListErrorRow{err: fmt.Errorf("CountTenants: got %d args, want 4", len(args))}
		}
		p := sqlc.CountTenantsParams{
			Q:      args[0].(pgtype.Text),
			Status: args[1].(pgtype.Text),
			PlanID: args[2].(pgtype.Text),
			Ids:    args[3].([]string),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.countParams = append(db.countParams, p)
			db.mu.Unlock()
		}
		if db.countTenantsErr != nil {
			return tenantListCountRow{err: db.countTenantsErr}
		}
		filtered := filterFakeTenants(db.tenants, p.Q, p.Status, p.PlanID, p.Ids)
		return tenantListCountRow{count: int64(len(filtered))}
	}
	return tenantListErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
}

type tenantListBaseStore struct {
	db          *tenantListFakeDB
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

func (s *tenantListBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *tenantListBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *tenantListBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *tenantListBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&tenantListCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *tenantListBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	return fn(sqlc.New(s.db), nil)
}

type tenantListFallbackStore struct {
	tenantListBaseStore
}

type tenantListBatchStore struct {
	tenantListBaseStore
}

func (s *tenantListBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &tenantListCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errTenantListBatchQueued) {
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

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &tenantListReplayDBTX{db: s.db, captured: capDB.queries}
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
	return nil
}

type tenantListStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *tenantListFakeDB) (Store, *tenantListBaseStore)
}

func tenantListStoreModes() []tenantListStoreMode {
	return []tenantListStoreMode{
		{
			name:      "batch",
			usesBatch: true,
			make: func(db *tenantListFakeDB) (Store, *tenantListBaseStore) {
				st := &tenantListBatchStore{tenantListBaseStore: tenantListBaseStore{db: db}}
				return st, &st.tenantListBaseStore
			},
		},
		{
			name:      "fallback",
			usesBatch: false,
			make: func(db *tenantListFakeDB) (Store, *tenantListBaseStore) {
				st := &tenantListFallbackStore{tenantListBaseStore: tenantListBaseStore{db: db}}
				return st, &st.tenantListBaseStore
			},
		},
	}
}

func tenantListPlatformAdminCtx(userID string) context.Context {
	return auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: true,
	})
}

func sampleTenantListFixture() *tenantListFakeDB {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return &tenantListFakeDB{
		plans: []sqlc.Plan{
			{
				ID:            "pln_starter",
				Key:           "starter",
				Name:          "Starter",
				DefaultQuotas: []byte(`{"instances":5,"running_instances":2,"cpu_cores":4}`),
				ImageQuotas:   []byte(`{}`),
				IsDefault:     true,
			},
			{
				ID:            "pln_pro",
				Key:           "pro",
				Name:          "Pro",
				DefaultQuotas: []byte(`{"instances":25,"running_instances":10,"cpu_cores":16}`),
				ImageQuotas:   []byte(`{}`),
			},
		},
		tenants: []sqlc.Tenant{
			{
				ID:              "tnt_1",
				Name:            "Acme Corp",
				Slug:            "acme",
				Status:          domain.TenantActive,
				PlanID:          "pln_starter",
				QuotaOverrides:  []byte(`{"instances":8}`),
				Branding:        []byte(`{}`),
				SecurityPolicy:  []byte(`{}`),
				DefaultLocale:   "en-US",
				DefaultTimezone: "UTC",
				CreatedAt:       pgtype.Timestamptz{Time: t0, Valid: true},
			},
			{
				ID:              "tnt_2",
				Name:            "Beta Labs",
				Slug:            "beta",
				Status:          domain.TenantActive,
				PlanID:          "pln_pro",
				QuotaOverrides:  []byte(`{}`),
				Branding:        []byte(`{}`),
				SecurityPolicy:  []byte(`{}`),
				DefaultLocale:   "en-US",
				DefaultTimezone: "UTC",
				CreatedAt:       pgtype.Timestamptz{Time: t0.Add(time.Minute), Valid: true},
			},
			{
				ID:              "tnt_3",
				Name:            "Gamma Inc",
				Slug:            "gamma",
				Status:          domain.TenantSuspended,
				PlanID:          "pln_pro",
				QuotaOverrides:  []byte(`{"running_instances":12}`),
				Branding:        []byte(`{}`),
				SecurityPolicy:  []byte(`{}`),
				DefaultLocale:   "zh-CN",
				DefaultTimezone: "Asia/Shanghai",
				CreatedAt:       pgtype.Timestamptz{Time: t0.Add(2 * time.Minute), Valid: true},
			},
		},
	}
}

func TestTenantServiceList_BatchRTTAndPlanMapping(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name             string
		includeTotal     bool
		wantQueries      int64
		wantBatchSteps   int
		wantFallbackRTTs int64
		wantCountCalls   int64
	}{
		{
			name:             "include_total_true",
			includeTotal:     true,
			wantQueries:      3,
			wantBatchSteps:   3,
			wantFallbackRTTs: 5,
			wantCountCalls:   1,
		},
		{
			name:             "include_total_false",
			includeTotal:     false,
			wantQueries:      2,
			wantBatchSteps:   2,
			wantFallbackRTTs: 4,
			wantCountCalls:   0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			results := make(map[string]*TenantPage, 2)
			for _, mode := range tenantListStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleTenantListFixture()
					st, base := mode.make(db)
					svc := NewTenantService(st, nil, nil, nil)

					page, err := svc.List(tenantListPlatformAdminCtx("usr_sa"), TenantListInput{
						IncludeTotal: tc.includeTotal,
						PageSize:     10,
					})
					if err != nil {
						t.Fatalf("TenantService.List failed: %v", err)
					}
					results[mode.name] = page

					if len(page.Items) != 3 {
						t.Fatalf("len(Items) = %d, want 3", len(page.Items))
					}
					if page.NextPageToken != "" {
						t.Fatalf("NextPageToken = %q, want empty", page.NextPageToken)
					}
					if tc.includeTotal {
						if page.Total == nil || *page.Total != 3 {
							t.Fatalf("Total = %v, want 3", page.Total)
						}
					} else if page.Total != nil {
						t.Fatalf("Total = %v, want nil when IncludeTotal=false", *page.Total)
					}

					if page.Items[0].ID != "tnt_1" ||
						page.Items[0].Quotas.Instances == nil || *page.Items[0].Quotas.Instances != 8 ||
						page.Items[0].Quotas.RunningInstances == nil || *page.Items[0].Quotas.RunningInstances != 2 {
						t.Fatalf("tnt_1 plan overlay mismatch: %+v", page.Items[0].Quotas)
					}
					if page.Items[1].ID != "tnt_2" ||
						page.Items[1].Quotas.Instances == nil || *page.Items[1].Quotas.Instances != 25 ||
						page.Items[1].Quotas.RunningInstances == nil || *page.Items[1].Quotas.RunningInstances != 10 {
						t.Fatalf("tnt_2 plan mapping mismatch: %+v", page.Items[1].Quotas)
					}
					if page.Items[2].ID != "tnt_3" ||
						page.Items[2].Quotas.Instances == nil || *page.Items[2].Quotas.Instances != 25 ||
						page.Items[2].Quotas.RunningInstances == nil || *page.Items[2].Quotas.RunningInstances != 12 {
						t.Fatalf("tnt_3 plan overlay mismatch: %+v", page.Items[2].Quotas)
					}

					if db.queries.Load() != tc.wantQueries {
						t.Fatalf("queries = %d, want %d", db.queries.Load(), tc.wantQueries)
					}
					if db.countTenantCalls.Load() != tc.wantCountCalls {
						t.Fatalf("countTenantCalls = %d, want %d", db.countTenantCalls.Load(), tc.wantCountCalls)
					}
					wantScope := store.Scope{Platform: true, ReadOnly: true}
					if mode.usesBatch {
						if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("expected 1 batch call and 0 withScope calls, got batch=%d withScope=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if !reflect.DeepEqual(base.batchStepCounts, []int{tc.wantBatchSteps}) {
							t.Fatalf("batchStepCounts = %v, want [%d]", base.batchStepCounts, tc.wantBatchSteps)
						}
						if base.rtts.Load() != 1 {
							t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
						}
						if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
					} else {
						if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
							t.Fatalf("expected 0 batch calls and 1 withScope call, got batch=%d withScope=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if base.rtts.Load() != tc.wantFallbackRTTs {
							t.Fatalf("fallback rtts = %d, want %d", base.rtts.Load(), tc.wantFallbackRTTs)
						}
						if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}
				})
			}

			if !reflect.DeepEqual(results["batch"], results["fallback"]) {
				t.Fatalf("batch vs fallback page mismatch:\nbatch:    %+v\nfallback: %+v", results["batch"], results["fallback"])
			}
		})
	}
}

func TestTenantServiceList_EmptyPageAndMultiPagePagination(t *testing.T) {
	t.Parallel()

	t.Run("empty_page", func(t *testing.T) {
		t.Parallel()
		for _, mode := range tenantListStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := sampleTenantListFixture()
				st, base := mode.make(db)
				svc := NewTenantService(st, nil, nil, nil)

				page, err := svc.List(tenantListPlatformAdminCtx("usr_sa"), TenantListInput{
					Query:        "no-match-tenant",
					IncludeTotal: true,
					PageSize:     10,
				})
				if err != nil {
					t.Fatalf("List empty page failed: %v", err)
				}
				if len(page.Items) != 0 {
					t.Fatalf("len(Items) = %d, want 0", len(page.Items))
				}
				if page.NextPageToken != "" {
					t.Fatalf("NextPageToken = %q, want empty", page.NextPageToken)
				}
				if page.Total == nil || *page.Total != 0 {
					t.Fatalf("Total = %v, want 0", page.Total)
				}
				if mode.usesBatch && base.rtts.Load() != 1 {
					t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
				}
			})
		}
	})

	t.Run("multi_page_pagination", func(t *testing.T) {
		t.Parallel()
		for _, mode := range tenantListStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := sampleTenantListFixture()
				st, base := mode.make(db)
				svc := NewTenantService(st, nil, nil, nil)
				ctx := tenantListPlatformAdminCtx("usr_sa")

				p1, err := svc.List(ctx, TenantListInput{PageSize: 2, IncludeTotal: true})
				if err != nil {
					t.Fatalf("page 1 failed: %v", err)
				}
				if len(p1.Items) != 2 || p1.Items[0].ID != "tnt_1" || p1.Items[1].ID != "tnt_2" {
					t.Fatalf("page 1 items = %+v", p1.Items)
				}
				if p1.NextPageToken == "" {
					t.Fatalf("expected non-empty NextPageToken on page 1")
				}
				if p1.Total == nil || *p1.Total != 3 {
					t.Fatalf("page 1 Total = %v, want 3", p1.Total)
				}

				p2, err := svc.List(ctx, TenantListInput{PageSize: 2, PageToken: p1.NextPageToken, IncludeTotal: false})
				if err != nil {
					t.Fatalf("page 2 failed: %v", err)
				}
				if len(p2.Items) != 1 || p2.Items[0].ID != "tnt_3" {
					t.Fatalf("page 2 items = %+v", p2.Items)
				}
				if p2.NextPageToken != "" {
					t.Fatalf("page 2 NextPageToken = %q, want empty", p2.NextPageToken)
				}
				if p2.Total != nil {
					t.Fatalf("page 2 Total = %v, want nil", *p2.Total)
				}

				if mode.usesBatch {
					if base.batchCalls.Load() != 2 || base.rtts.Load() != 2 {
						t.Fatalf("expected 2 batch calls and 2 RTTs across 2 pages, got batch=%d rtts=%d",
							base.batchCalls.Load(), base.rtts.Load())
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{3, 2}) {
						t.Fatalf("batchStepCounts = %v, want [3 2]", base.batchStepCounts)
					}
				}
			})
		}
	})
}

func TestTenantServiceList_ErrorPropagation(t *testing.T) {
	t.Parallel()

	listErr := errors.New("list tenants db failure")
	countErr := errors.New("count tenants db failure")
	plansErr := errors.New("list plans db failure")

	cases := []struct {
		name         string
		includeTotal bool
		configure    func(db *tenantListFakeDB)
		wantErr      error
	}{
		{
			name:         "list_tenants_error_precedes_count_and_plans",
			includeTotal: true,
			configure: func(db *tenantListFakeDB) {
				db.listTenantsErr = listErr
				db.countTenantsErr = countErr
				db.listPlansErr = plansErr
			},
			wantErr: listErr,
		},
		{
			name:         "count_tenants_error_precedes_plans",
			includeTotal: true,
			configure: func(db *tenantListFakeDB) {
				db.countTenantsErr = countErr
				db.listPlansErr = plansErr
			},
			wantErr: countErr,
		},
		{
			name:         "list_plans_error_with_total",
			includeTotal: true,
			configure: func(db *tenantListFakeDB) {
				db.listPlansErr = plansErr
			},
			wantErr: plansErr,
		},
		{
			name:         "list_plans_error_without_total",
			includeTotal: false,
			configure: func(db *tenantListFakeDB) {
				db.listPlansErr = plansErr
			},
			wantErr: plansErr,
		},
		{
			name:         "invalid_tenant_json_error",
			includeTotal: false,
			configure: func(db *tenantListFakeDB) {
				db.tenants[0].QuotaOverrides = []byte(`{invalid-json`)
			},
		},
	}

	for _, mode := range tenantListStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleTenantListFixture()
				tc.configure(db)
				st, _ := mode.make(db)
				svc := NewTenantService(st, nil, nil, nil)

				page, err := svc.List(tenantListPlatformAdminCtx("usr_sa"), TenantListInput{
					IncludeTotal: tc.includeTotal,
					PageSize:     10,
				})
				if err == nil {
					t.Fatalf("expected error, got page=%+v", page)
				}
				if page != nil {
					t.Fatalf("expected nil page on error, got %+v", page)
				}
				if !strings.Contains(err.Error(), "list tenants:") {
					t.Fatalf("error %q missing 'list tenants:' prefix", err.Error())
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			})
		}
	}
}

func TestTenantServiceList_AuthInvalidTokenAndCanceledContext(t *testing.T) {
	t.Parallel()

	t.Run("non_superadmin_denied_no_db_call", func(t *testing.T) {
		t.Parallel()
		db := sampleTenantListFixture()
		st := &tenantListBatchStore{tenantListBaseStore: tenantListBaseStore{db: db}}
		svc := NewTenantService(st, nil, nil, nil)

		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_regular"})
		_, err := svc.List(ctx, TenantListInput{IncludeTotal: true})
		if got := errs.From(err).Code; got != errs.CodePermissionDenied {
			t.Fatalf("err code = %q, want %q (err=%v)", got, errs.CodePermissionDenied, err)
		}
		if db.queries.Load() != 0 || st.batchCalls.Load() != 0 || st.withScopeCalls.Load() != 0 {
			t.Fatalf("expected 0 DB/store calls on denied auth")
		}
	})

	t.Run("invalid_page_token_no_db_call", func(t *testing.T) {
		t.Parallel()
		db := sampleTenantListFixture()
		st := &tenantListBatchStore{tenantListBaseStore: tenantListBaseStore{db: db}}
		svc := NewTenantService(st, nil, nil, nil)

		_, err := svc.List(tenantListPlatformAdminCtx("usr_sa"), TenantListInput{PageToken: "!!!not-valid-base64!!!"})
		if got := errs.From(err).Code; got != errs.CodeInvalidArgument {
			t.Fatalf("err code = %q, want %q (err=%v)", got, errs.CodeInvalidArgument, err)
		}
		if db.queries.Load() != 0 || st.batchCalls.Load() != 0 || st.withScopeCalls.Load() != 0 {
			t.Fatalf("expected 0 DB/store calls on invalid page token")
		}
	})

	for _, mode := range tenantListStoreModes() {
		t.Run("canceled_"+mode.name, func(t *testing.T) {
			t.Parallel()
			db := sampleTenantListFixture()
			st, base := mode.make(db)
			svc := NewTenantService(st, nil, nil, nil)

			ctx, cancel := context.WithCancel(tenantListPlatformAdminCtx("usr_sa"))
			cancel()
			page, err := svc.List(ctx, TenantListInput{IncludeTotal: true})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if page != nil {
				t.Fatalf("expected nil page on canceled ctx, got %+v", page)
			}
			if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
				t.Fatalf("expected 0 DB/store calls on canceled ctx")
			}
		})
	}
}

func benchmarkTenantListReadModes(b *testing.B, beforeLabel string, in TenantListInput) {
	b.Helper()
	const rttDelay = 2 * time.Millisecond
	ctx := tenantListPlatformAdminCtx("usr_sa_bench")

	b.Run("2msRTT", func(b *testing.B) {
		b.Run(beforeLabel, func(b *testing.B) {
			db := sampleTenantListFixture()
			db.skipHistory = true
			st := &tenantListFallbackStore{
				tenantListBaseStore: tenantListBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewTenantService(st, nil, nil, nil)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.List(ctx, in); err != nil {
					b.Fatalf("TenantService.List failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := sampleTenantListFixture()
			db.skipHistory = true
			st := &tenantListBatchStore{
				tenantListBaseStore: tenantListBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewTenantService(st, nil, nil, nil)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.List(ctx, in); err != nil {
					b.Fatalf("TenantService.List failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}

func BenchmarkTenantServiceList_IncludeTotal(b *testing.B) {
	benchmarkTenantListReadModes(b, "Before_WithScope_5RTTs", TenantListInput{IncludeTotal: true, PageSize: 20})
}

func BenchmarkTenantServiceList_NoTotal(b *testing.B) {
	benchmarkTenantListReadModes(b, "Before_WithScope_4RTTs", TenantListInput{IncludeTotal: false, PageSize: 20})
}
