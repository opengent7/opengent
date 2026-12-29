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
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errTenantGetBatchQueued = errors.New("test: sqlc query queued into tenant get read batch")

type tenantGetCapturedQuery struct {
	sql  string
	args []any
}

type tenantGetCaptureDBTX struct {
	queries []tenantGetCapturedQuery
}

func (c *tenantGetCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, tenantGetCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errTenantGetBatchQueued
}

func (c *tenantGetCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, tenantGetCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errTenantGetBatchQueued
}

func (c *tenantGetCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, tenantGetCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return tenantGetCaptureRow{}
}

type tenantGetCaptureRow struct{}

func (tenantGetCaptureRow) Scan(_ ...any) error { return errTenantGetBatchQueued }

type tenantGetErrorRow struct{ err error }

func (r tenantGetErrorRow) Scan(_ ...any) error { return r.err }

type tenantGetBytesRow struct {
	data []byte
	err  error
}

func (r tenantGetBytesRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("bytes row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*[]byte) = append([]byte(nil), r.data...)
	return nil
}

type tenantGetStructRow struct {
	fields []any
	err    error
}

func (r tenantGetStructRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.fields) {
		return fmt.Errorf("struct row: got %d scan dests, want %d", len(dest), len(r.fields))
	}
	for i, val := range r.fields {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer || dv.IsNil() {
			return fmt.Errorf("struct row: dest[%d] is not a non-nil pointer", i)
		}
		dv.Elem().Set(reflect.ValueOf(val))
	}
	return nil
}

func flattenStructFields(structs ...any) []any {
	var out []any
	for _, s := range structs {
		v := reflect.ValueOf(s)
		for i := range v.NumField() {
			out = append(out, v.Field(i).Interface())
		}
	}
	return out
}

type tenantGetReplayDBTX struct {
	db       *tenantGetFakeDB
	captured []tenantGetCapturedQuery
	used     int
}

func (r *tenantGetReplayDBTX) nextCaptured() (tenantGetCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return tenantGetCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *tenantGetReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *tenantGetReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *tenantGetReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return tenantGetErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type tenantGetCountingDBTX struct {
	db     *tenantGetFakeDB
	onCall func()
}

func (c *tenantGetCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *tenantGetCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *tenantGetCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type tenantGetFakeDB struct {
	mu sync.Mutex

	tenant      sqlc.Tenant
	plan        sqlc.Plan
	settingsRaw []byte

	tenantWithPlanErr error
	settingsErr       error

	queries         atomic.Int64
	queryNames      []string
	tenantQueryArgs []string
}

func (db *tenantGetFakeDB) recordQuery(name string) {
	db.mu.Lock()
	db.queryNames = append(db.queryNames, name)
	db.mu.Unlock()
}

func (db *tenantGetFakeDB) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.queries.Add(1)
	return pgconn.NewCommandTag("OK"), nil
}

func (db *tenantGetFakeDB) Query(ctx context.Context, query string, _ ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (db *tenantGetFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return tenantGetErrorRow{err: err}
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetTenantWithPlan :one"):
		db.recordQuery("GetTenantWithPlan")
		if len(args) != 1 {
			return tenantGetErrorRow{err: fmt.Errorf("GetTenantWithPlan: got %d args, want 1", len(args))}
		}
		id, ok := args[0].(string)
		if !ok {
			return tenantGetErrorRow{err: fmt.Errorf("GetTenantWithPlan: arg0 type %T, want string", args[0])}
		}
		db.mu.Lock()
		db.tenantQueryArgs = append(db.tenantQueryArgs, id)
		db.mu.Unlock()
		if db.tenantWithPlanErr != nil {
			return tenantGetErrorRow{err: db.tenantWithPlanErr}
		}
		if id != db.tenant.ID {
			return tenantGetErrorRow{err: pgx.ErrNoRows}
		}
		return tenantGetStructRow{fields: flattenStructFields(db.tenant, db.plan)}
	case strings.Contains(query, "-- name: GetModelGatewaySettings :one"):
		db.recordQuery("GetModelGatewaySettings")
		if len(args) != 0 {
			return tenantGetErrorRow{err: fmt.Errorf("GetModelGatewaySettings: got %d args, want 0", len(args))}
		}
		if db.settingsErr != nil {
			return tenantGetErrorRow{err: db.settingsErr}
		}
		return tenantGetBytesRow{data: db.settingsRaw}
	case strings.Contains(query, "-- name: GetTenant :one"):
		db.recordQuery("GetTenant")
		if len(args) != 1 {
			return tenantGetErrorRow{err: fmt.Errorf("GetTenant: got %d args, want 1", len(args))}
		}
		id := args[0].(string)
		if id != db.tenant.ID {
			return tenantGetErrorRow{err: pgx.ErrNoRows}
		}
		return tenantGetStructRow{fields: flattenStructFields(db.tenant)}
	case strings.Contains(query, "-- name: GetPlan :one"):
		db.recordQuery("GetPlan")
		if len(args) != 1 {
			return tenantGetErrorRow{err: fmt.Errorf("GetPlan: got %d args, want 1", len(args))}
		}
		id := args[0].(string)
		if id != db.plan.ID {
			return tenantGetErrorRow{err: pgx.ErrNoRows}
		}
		return tenantGetStructRow{fields: flattenStructFields(db.plan)}
	default:
		return tenantGetErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type tenantGetBaseStore struct {
	db *tenantGetFakeDB

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *tenantGetBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *tenantGetBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *tenantGetBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()
	s.rtts.Add(1)
	err := fn(sqlc.New(&tenantGetCountingDBTX{db: s.db, onCall: func() { s.rtts.Add(1) }}))
	if err != nil {
		return err
	}
	s.rtts.Add(1)
	return nil
}

func (s *tenantGetBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()
	return fn(sqlc.New(s.db), nil)
}

type tenantGetFallbackStore struct {
	tenantGetBaseStore
}

type tenantGetBatchStore struct {
	tenantGetBaseStore
}

func (s *tenantGetBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &tenantGetCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errTenantGetBatchQueued) {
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
	s.mu.Lock()
	s.batchScopes = append(s.batchScopes, scope)
	s.batchStepCounts = append(s.batchStepCounts, len(steps))
	s.mu.Unlock()
	s.rtts.Add(1)

	repDB := &tenantGetReplayDBTX{db: s.db, captured: capDB.queries}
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

type tenantGetStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *tenantGetFakeDB) (Store, *tenantGetBaseStore)
}

func tenantGetStoreModes() []tenantGetStoreMode {
	return []tenantGetStoreMode{
		{
			name:      "batch",
			usesBatch: true,
			make: func(db *tenantGetFakeDB) (Store, *tenantGetBaseStore) {
				st := &tenantGetBatchStore{tenantGetBaseStore: tenantGetBaseStore{db: db}}
				return st, &st.tenantGetBaseStore
			},
		},
		{
			name:      "fallback",
			usesBatch: false,
			make: func(db *tenantGetFakeDB) (Store, *tenantGetBaseStore) {
				st := &tenantGetFallbackStore{tenantGetBaseStore: tenantGetBaseStore{db: db}}
				return st, &st.tenantGetBaseStore
			},
		},
	}
}

func tenantGetAuthCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     domain.TenantActive,
		Role:       role,
		SuperAdmin: superAdmin,
	})
}

func sampleTenantGetFixture() *tenantGetFakeDB {
	createdAt := time.Date(2026, 11, 15, 8, 30, 0, 0, time.UTC)
	deleteAfter := time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC)
	return &tenantGetFakeDB{
		plan: sqlc.Plan{
			ID:               "pln_enterprise",
			Key:              "enterprise",
			Name:             "Enterprise",
			DefaultQuotas:    []byte(`{"instances":20,"running_instances":10,"cpu_cores":32,"memory_gib":64,"storage_gib":500}`),
			ImageQuotas:      []byte(`{"custom_images":12,"image_storage_gib":200,"image_build_minutes":600}`),
			MaxProjects:      pgtype.Int4{Int32: 50, Valid: true},
			Features:         []byte(`{"sso":true}`),
			IsDefault:        false,
			CreatedAt:        pgtype.Timestamptz{Time: createdAt, Valid: true},
			UpdatedAt:        pgtype.Timestamptz{Time: createdAt, Valid: true},
			AllowSaasSandbox: true,
			SelfService:      false,
			AllowRelay:       true,
		},
		tenant: sqlc.Tenant{
			ID:                    "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7",
			Name:                  "Acme Corp",
			Slug:                  "acme",
			Status:                domain.TenantActive,
			PlanID:                "pln_enterprise",
			QuotaOverrides:        []byte(`{"instances":30,"custom_images":24}`),
			Branding:              []byte(`{"display_name":"Acme Cloud","primary_color":"#112233"}`),
			DefaultLocale:         "zh-CN",
			DefaultTimezone:       "Asia/Shanghai",
			SecurityPolicy:        []byte(`{"min_sandbox_level":"gvisor","model_virtual_key_max_ttl_days":90,"model_gateway_body_capture":true}`),
			Settings:              []byte(`{}`),
			DeleteAfter:           pgtype.Timestamptz{Time: deleteAfter, Valid: true},
			CreatedAt:             pgtype.Timestamptz{Time: createdAt, Valid: true},
			UpdatedAt:             pgtype.Timestamptz{Time: createdAt, Valid: true},
			MemberQuotaDefaults:   []byte(`{"instances":5}`),
			StatusBeforeDelete:    pgtype.Text{String: domain.TenantActive, Valid: true},
			MaintenanceWindow:     []byte(`{"days":[0,6],"start":"02:00","duration_minutes":120}`),
			System:                false,
			DefaultCustomImageID:  pgtype.Text{String: "img_01j9z3k6x8q2w5e7r9t1y3u5i7", Valid: true},
			ImagePolicy:           []byte(`{}`),
			ModelProviderAutoTest: true,
			AgentPackagePolicy:    []byte(`{}`),
			T3Policy:              []byte(`{}`),
		},
		settingsRaw: []byte(`{"new_tenant_allow_model_virtual_keys":true,"allow_body_capture":true,"allow_otlp_body_export":true,"effort_rounding":"down","body_capture_max_bytes":131072,"body_capture_retention_days":14}`),
	}
}

func TestTenantServiceGet_ReadBatchRTTScopeAndLoadViewParity(t *testing.T) {
	t.Parallel()

	refDB := sampleTenantGetFixture()
	wantView, err := loadView(context.Background(), sqlc.New(refDB), refDB.tenant.ID)
	if err != nil {
		t.Fatalf("reference loadView failed: %v", err)
	}
	wantMG, err := modelGatewaySettings(context.Background(), sqlc.New(refDB))
	if err != nil {
		t.Fatalf("reference modelGatewaySettings failed: %v", err)
	}
	wantView.PlatformModelGatewayD129 = &wantMG

	results := make(map[string]*TenantView, 2)
	for _, mode := range tenantGetStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := sampleTenantGetFixture()
			st, base := mode.make(db)
			svc := NewTenantService(st, nil, nil, nil)
			const userID = "usr_member_1"

			got, err := svc.Get(tenantGetAuthCtx(db.tenant.ID, userID, authz.Member, false))
			if err != nil {
				t.Fatalf("TenantService.Get failed: %v", err)
			}
			results[mode.name] = got

			if !reflect.DeepEqual(got, wantView) {
				t.Fatalf("TenantView mismatch vs loadView:\ngot  = %#v\nwant = %#v", got, wantView)
			}
			if got.DefaultCustomImageID != "img_01j9z3k6x8q2w5e7r9t1y3u5i7" {
				t.Fatalf("DefaultCustomImageID = %q, want img_01j9z3k6x8q2w5e7r9t1y3u5i7", got.DefaultCustomImageID)
			}
			if got.MaintenanceWindow == nil || got.MaintenanceWindow.DurationMinutes != 120 || got.MaintenanceWindow.Start != "02:00" {
				t.Fatalf("unexpected MaintenanceWindow: %#v", got.MaintenanceWindow)
			}
			if got.Quotas.CustomImages == nil || *got.Quotas.CustomImages != 24 {
				t.Fatalf("Quotas.CustomImages = %v, want 24", got.Quotas.CustomImages)
			}
			if got.Quotas.ImageStorageGiB == nil || *got.Quotas.ImageStorageGiB != 200 {
				t.Fatalf("Quotas.ImageStorageGiB = %v, want 200", got.Quotas.ImageStorageGiB)
			}
			if got.Quotas.ImageBuildMinutes == nil || *got.Quotas.ImageBuildMinutes != 600 {
				t.Fatalf("Quotas.ImageBuildMinutes = %v, want 600", got.Quotas.ImageBuildMinutes)
			}
			if got.PlatformModelGatewayD129 == nil || !got.PlatformModelGatewayD129.AllowBodyCapture || got.PlatformModelGatewayD129.EffortRounding != domain.EffortRoundDown {
				t.Fatalf("unexpected PlatformModelGatewayD129: %#v", got.PlatformModelGatewayD129)
			}

			if db.queries.Load() != 2 {
				t.Fatalf("SQL query count = %d, want 2", db.queries.Load())
			}
			wantQueries := []string{"GetTenantWithPlan", "GetModelGatewaySettings"}
			if !reflect.DeepEqual(db.queryNames, wantQueries) {
				t.Fatalf("query sequence = %v, want %v", db.queryNames, wantQueries)
			}
			if !reflect.DeepEqual(db.tenantQueryArgs, []string{db.tenant.ID}) {
				t.Fatalf("GetTenantWithPlan args = %v, want [%s]", db.tenantQueryArgs, db.tenant.ID)
			}

			wantScope := store.Scope{TenantID: db.tenant.ID, UserID: userID, ReadOnly: true, Platform: false}
			if mode.usesBatch {
				if base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
				if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1 and 0", base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
					t.Fatalf("batch scope = %+v, want [%+v]", base.batchScopes, wantScope)
				}
				if base.batchScopes[0].Platform {
					t.Fatalf("batch scope must have Platform=false, got %+v", base.batchScopes[0])
				}
				if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 2 {
					t.Fatalf("batch step counts = %v, want [2]", base.batchStepCounts)
				}
			} else {
				if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
					t.Fatalf("batchCalls=%d withScopeCalls=%d, want 0 and 1", base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if base.rtts.Load() != 4 {
					t.Fatalf("fallback RTTs = %d, want 4", base.rtts.Load())
				}
				if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
					t.Fatalf("fallback scope = %+v, want [%+v]", base.withScopeScopes, wantScope)
				}
				if base.withScopeScopes[0].Platform {
					t.Fatalf("fallback scope must have Platform=false, got %+v", base.withScopeScopes[0])
				}
			}
		})
	}

	if !reflect.DeepEqual(results["batch"], results["fallback"]) {
		t.Fatalf("batch vs fallback output mismatch:\nbatch    = %#v\nfallback = %#v", results["batch"], results["fallback"])
	}
}

func TestTenantServiceGet_AuthBeforeDB(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		ctx      context.Context
		wantCode errs.Code
	}{
		{
			name:     "missing_identity",
			ctx:      tenant.With(context.Background(), tenant.Scope{TenantID: "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7", Role: authz.Member}),
			wantCode: errs.CodeInternal,
		},
		{
			name:     "missing_tenant_scope",
			ctx:      auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1"}),
			wantCode: errs.CodeInternal,
		},
		{
			name:     "outsider_without_role",
			ctx:      tenantGetAuthCtx("tnt_01j9z3k6x8q2w5e7r9t1y3u5i7", "usr_outsider", "", false),
			wantCode: errs.CodeNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, mode := range tenantGetStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleTenantGetFixture()
					st, base := mode.make(db)
					svc := NewTenantService(st, nil, nil, nil)

					v, err := svc.Get(tc.ctx)
					if err == nil {
						t.Fatalf("expected auth error, got view %#v", v)
					}
					if got := errs.From(err).Code; got != tc.wantCode {
						t.Fatalf("error code = %q, want %q (err=%v)", got, tc.wantCode, err)
					}
					if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 0 {
						t.Fatalf("expected zero DB access before auth failure: queries=%d batch=%d withScope=%d rtts=%d",
							db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
					}
				})
			}
		})
	}
}

func TestTenantServiceGet_ErrorContractAndSettingsHandling(t *testing.T) {
	t.Parallel()

	tenantDBErr := errors.New("tenant join connection reset")
	settingsDBErr := errors.New("platform_settings read failed")

	legacyLoadView := func(t *testing.T, db *tenantGetFakeDB) *TenantView {
		t.Helper()
		q := sqlc.New(db)
		v, err := loadView(context.Background(), q, db.tenant.ID)
		if err != nil {
			t.Fatalf("reference loadView failed: %v", err)
		}
		if mg, serr := modelGatewaySettings(context.Background(), q); serr == nil {
			v.PlatformModelGatewayD129 = &mg
		}
		return v
	}

	settingsParityCases := []struct {
		name           string
		configure      func(db *tenantGetFakeDB)
		wantNilD129    bool
		wantDefaultD12 bool
	}{
		{
			name: "settings_err_no_rows_swallowed_nil_d129",
			configure: func(db *tenantGetFakeDB) {
				db.settingsErr = pgx.ErrNoRows
			},
			wantNilD129: true,
		},
		{
			name: "settings_non_no_rows_error_swallowed_nil_d129",
			configure: func(db *tenantGetFakeDB) {
				db.settingsErr = settingsDBErr
			},
			wantNilD129: true,
		},
		{
			name: "settings_corrupt_json_falls_back_to_defaults",
			configure: func(db *tenantGetFakeDB) {
				db.settingsRaw = []byte(`{corrupt-json`)
			},
			wantDefaultD12: true,
		},
	}

	for _, tc := range settingsParityCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			refDB := sampleTenantGetFixture()
			tc.configure(refDB)
			wantView := legacyLoadView(t, refDB)

			results := make(map[string]*TenantView, 2)
			for _, mode := range tenantGetStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleTenantGetFixture()
					tc.configure(db)
					st, base := mode.make(db)
					svc := NewTenantService(st, nil, nil, nil)

					got, err := svc.Get(tenantGetAuthCtx(db.tenant.ID, "usr_1", authz.TenantAdmin, false))
					if err != nil {
						t.Fatalf("expected nil error matching loadView, got %v", err)
					}
					results[mode.name] = got
					if tc.wantNilD129 && got.PlatformModelGatewayD129 != nil {
						t.Fatalf("PlatformModelGatewayD129 = %#v, want nil", got.PlatformModelGatewayD129)
					}
					if tc.wantDefaultD12 {
						wantDef := domain.DefaultModelGatewaySettings()
						if got.PlatformModelGatewayD129 == nil || !reflect.DeepEqual(*got.PlatformModelGatewayD129, wantDef) {
							t.Fatalf("PlatformModelGatewayD129 = %#v, want default %#v", got.PlatformModelGatewayD129, wantDef)
						}
					}
					if !reflect.DeepEqual(got, wantView) {
						t.Fatalf("TenantView mismatch vs loadView:\ngot  = %#v\nwant = %#v", got, wantView)
					}
					if mode.usesBatch && base.rtts.Load() != 1 {
						t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
					}
				})
			}

			if !reflect.DeepEqual(results["batch"], results["fallback"]) {
				t.Fatalf("batch vs fallback mismatch:\nbatch    = %#v\nfallback = %#v", results["batch"], results["fallback"])
			}
		})
	}

	t.Run("tenant_with_plan_no_rows_preserves_loadView_wrapping", func(t *testing.T) {
		t.Parallel()

		for _, mode := range tenantGetStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleTenantGetFixture()
				db.tenantWithPlanErr = pgx.ErrNoRows
				st, _ := mode.make(db)
				svc := NewTenantService(st, nil, nil, nil)

				got, err := svc.Get(tenantGetAuthCtx(db.tenant.ID, "usr_1", authz.Member, false))
				if err == nil {
					t.Fatalf("expected error on GetTenantWithPlan ErrNoRows, got view %#v", got)
				}
				if got != nil {
					t.Fatalf("expected nil view on error, got %#v", got)
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("expected pgx.ErrNoRows to stay wrapped, got %v", err)
				}
				if code := errs.From(err).Code; code == errs.CodeNotFound {
					t.Fatalf("pgx.ErrNoRows must NOT be converted to NotFound, got code %q (err=%v)", code, err)
				}
				wantPrefix := fmt.Sprintf("get tenant %s: load tenant %s:", db.tenant.ID, db.tenant.ID)
				if !strings.HasPrefix(err.Error(), wantPrefix) {
					t.Fatalf("error = %q, want prefix %q", err.Error(), wantPrefix)
				}
			})
		}
	})

	t.Run("tenant_with_plan_error_precedes_settings_error", func(t *testing.T) {
		t.Parallel()

		for _, mode := range tenantGetStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleTenantGetFixture()
				db.tenantWithPlanErr = tenantDBErr
				db.settingsErr = settingsDBErr
				st, _ := mode.make(db)
				svc := NewTenantService(st, nil, nil, nil)

				_, err := svc.Get(tenantGetAuthCtx(db.tenant.ID, "usr_1", authz.Member, false))
				if !errors.Is(err, tenantDBErr) {
					t.Fatalf("expected GetTenantWithPlan error to take precedence, got %v", err)
				}
				if errors.Is(err, settingsDBErr) {
					t.Fatalf("unexpected settings error when step 1 failed: %v", err)
				}
			})
		}
	})

	t.Run("view_parse_error_precedes_settings_error", func(t *testing.T) {
		t.Parallel()

		for _, mode := range tenantGetStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleTenantGetFixture()
				db.tenant.MaintenanceWindow = []byte(`{invalid-json`)
				db.settingsErr = settingsDBErr
				st, _ := mode.make(db)
				svc := NewTenantService(st, nil, nil, nil)

				_, err := svc.Get(tenantGetAuthCtx(db.tenant.ID, "usr_1", authz.Member, false))
				if err == nil {
					t.Fatalf("expected maintenance window parse error")
				}
				if errors.Is(err, settingsDBErr) {
					t.Fatalf("expected newTenantView error to take precedence over settings error, got %v", err)
				}
				if !strings.Contains(err.Error(), "maintenance window") {
					t.Fatalf("expected maintenance window error, got %v", err)
				}
			})
		}
	})

	t.Run("canceled_context", func(t *testing.T) {
		t.Parallel()

		for _, mode := range tenantGetStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleTenantGetFixture()
				st, _ := mode.make(db)
				svc := NewTenantService(st, nil, nil, nil)

				ctx, cancel := context.WithCancel(tenantGetAuthCtx(db.tenant.ID, "usr_1", authz.Member, false))
				cancel()

				_, err := svc.Get(ctx)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
			})
		}
	})
}
