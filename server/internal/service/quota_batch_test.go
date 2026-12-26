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

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errQuotaBatchQueued = errors.New("test: sqlc query queued into quota read batch")

type quotaCapturedQuery struct {
	sql  string
	args []any
}

type quotaCaptureDBTX struct {
	queries []quotaCapturedQuery
}

func (c *quotaCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, quotaCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errQuotaBatchQueued
}

func (c *quotaCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, quotaCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errQuotaBatchQueued
}

func (c *quotaCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, quotaCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return quotaCaptureRow{}
}

type quotaCaptureRow struct{}

func (quotaCaptureRow) Scan(_ ...any) error { return errQuotaBatchQueued }

type quotaReplayDBTX struct {
	db       *quotaBatchFakeDB
	captured []quotaCapturedQuery
	used     int
}

func (r *quotaReplayDBTX) nextCaptured() (quotaCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return quotaCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *quotaReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *quotaReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *quotaReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return quotaErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type quotaCountingDBTX struct {
	db     *quotaBatchFakeDB
	onCall func()
}

func (c *quotaCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *quotaCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *quotaCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type quotaErrorRow struct{ err error }

func (r quotaErrorRow) Scan(_ ...any) error { return r.err }

type quotaInt64Row struct{ val int64 }

func (r quotaInt64Row) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("int64 row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*int64) = r.val
	return nil
}

func assignTenantFields(t sqlc.Tenant, dest []any) {
	*dest[0].(*string) = t.ID
	*dest[1].(*string) = t.Name
	*dest[2].(*string) = t.Slug
	*dest[3].(*string) = t.Status
	*dest[4].(*string) = t.PlanID
	*dest[5].(*[]byte) = append([]byte(nil), t.QuotaOverrides...)
	*dest[6].(*[]byte) = append([]byte(nil), t.Branding...)
	*dest[7].(*string) = t.DefaultLocale
	*dest[8].(*string) = t.DefaultTimezone
	*dest[9].(*[]byte) = append([]byte(nil), t.SecurityPolicy...)
	*dest[10].(*[]byte) = append([]byte(nil), t.Settings...)
	*dest[11].(*pgtype.Timestamptz) = t.DeleteAfter
	*dest[12].(*pgtype.Timestamptz) = t.CreatedAt
	*dest[13].(*pgtype.Timestamptz) = t.UpdatedAt
	*dest[14].(*[]byte) = append([]byte(nil), t.MemberQuotaDefaults...)
	*dest[15].(*pgtype.Text) = t.StatusBeforeDelete
	*dest[16].(*[]byte) = append([]byte(nil), t.MaintenanceWindow...)
	*dest[17].(*bool) = t.System
	*dest[18].(*pgtype.Text) = t.DefaultCustomImageID
	*dest[19].(*[]byte) = append([]byte(nil), t.ImagePolicy...)
	*dest[20].(*bool) = t.ModelProviderAutoTest
	*dest[21].(*[]byte) = append([]byte(nil), t.AgentPackagePolicy...)
	*dest[22].(*[]byte) = append([]byte(nil), t.T3Policy...)
}

func assignPlanFields(p sqlc.Plan, dest []any) {
	*dest[0].(*string) = p.ID
	*dest[1].(*string) = p.Key
	*dest[2].(*string) = p.Name
	*dest[3].(*[]byte) = append([]byte(nil), p.DefaultQuotas...)
	*dest[4].(*pgtype.Int4) = p.MaxProjects
	*dest[5].(*[]byte) = append([]byte(nil), p.Features...)
	*dest[6].(*bool) = p.IsDefault
	*dest[7].(*pgtype.Timestamptz) = p.CreatedAt
	*dest[8].(*pgtype.Timestamptz) = p.UpdatedAt
	*dest[9].(*bool) = p.AllowSaasSandbox
	*dest[10].(*bool) = p.SelfService
	*dest[11].(*[]byte) = append([]byte(nil), p.ImageQuotas...)
	*dest[12].(*bool) = p.AllowRelay
}

type quotaTenantRow struct{ t sqlc.Tenant }

func (r quotaTenantRow) Scan(dest ...any) error {
	if len(dest) != 23 {
		return fmt.Errorf("tenant row: got %d scan dests, want 23", len(dest))
	}
	assignTenantFields(r.t, dest)
	return nil
}

type quotaPlanRow struct{ p sqlc.Plan }

func (r quotaPlanRow) Scan(dest ...any) error {
	if len(dest) != 13 {
		return fmt.Errorf("plan row: got %d scan dests, want 13", len(dest))
	}
	assignPlanFields(r.p, dest)
	return nil
}

type quotaTenantWithPlanRow struct {
	t sqlc.Tenant
	p sqlc.Plan
}

func (r quotaTenantWithPlanRow) Scan(dest ...any) error {
	if len(dest) != 36 {
		return fmt.Errorf("tenant with plan row: got %d scan dests, want 36", len(dest))
	}
	assignTenantFields(r.t, dest[:23])
	assignPlanFields(r.p, dest[23:])
	return nil
}

type quotaInstanceUsageRow struct{ row sqlc.InstanceUsageRow }

func (r quotaInstanceUsageRow) Scan(dest ...any) error {
	if len(dest) != 15 {
		return fmt.Errorf("instance usage row: got %d scan dests, want 15", len(dest))
	}
	*dest[0].(*int64) = r.row.TenantInstances
	*dest[1].(*int64) = r.row.TenantRunning
	*dest[2].(*int64) = r.row.TenantCpuMillis
	*dest[3].(*int64) = r.row.TenantMemoryBytes
	*dest[4].(*int64) = r.row.TenantDiskBytes
	*dest[5].(*int64) = r.row.ProjectInstances
	*dest[6].(*int64) = r.row.ProjectRunning
	*dest[7].(*int64) = r.row.ProjectCpuMillis
	*dest[8].(*int64) = r.row.ProjectMemoryBytes
	*dest[9].(*int64) = r.row.ProjectDiskBytes
	*dest[10].(*int64) = r.row.MemberInstances
	*dest[11].(*int64) = r.row.MemberRunning
	*dest[12].(*int64) = r.row.MemberCpuMillis
	*dest[13].(*int64) = r.row.MemberMemoryBytes
	*dest[14].(*int64) = r.row.MemberDiskBytes
	return nil
}

type quotaSnapshotUsageRow struct{ row sqlc.SnapshotUsageRow }

func (r quotaSnapshotUsageRow) Scan(dest ...any) error {
	if len(dest) != 3 {
		return fmt.Errorf("snapshot usage row: got %d scan dests, want 3", len(dest))
	}
	*dest[0].(*int64) = r.row.TenantBytes
	*dest[1].(*int64) = r.row.ProjectBytes
	*dest[2].(*int64) = r.row.MemberBytes
	return nil
}

type quotaBatchFakeDB struct {
	mu sync.Mutex

	tenant        sqlc.Tenant
	plan          sqlc.Plan
	instanceUsage sqlc.InstanceUsageRow
	snapshotUsage sqlc.SnapshotUsageRow
	customImages  int64
	storageBytes  int64
	buildSeconds  int64

	getTenantWithPlanErr error
	getTenantErr         error
	getPlanErr           error
	instanceUsageErr     error
	snapshotUsageErr     error
	countCustomImagesErr error
	storageBytesErr      error
	buildSecondsErr      error

	skipHistory bool

	queries         atomic.Int64
	ops             []string
	tenantArgs      []string
	instUsageArgs   []sqlc.InstanceUsageParams
	snapUsageArgs   []sqlc.SnapshotUsageParams
	countImgArgs    []string
	storageImgArgs  []string
	buildSecArgs    []sqlc.TenantImageBuildSecondsParams
	lockTenantArgs  []string
	setDefaultsArgs [][]byte
	auditActions    []string
}

func (db *quotaBatchFakeDB) recordOp(name string) {
	if db.skipHistory {
		return
	}
	db.mu.Lock()
	db.ops = append(db.ops, name)
	db.mu.Unlock()
}

func (db *quotaBatchFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: LockTenantInstances :exec"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "LockTenantInstances")
			db.lockTenantArgs = append(db.lockTenantArgs, fmt.Sprint(args[0]))
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag("SELECT 1"), nil
	case strings.Contains(query, "-- name: SetMemberQuotaDefaults :exec"):
		raw := append([]byte(nil), args[1].([]byte)...)
		db.mu.Lock()
		db.tenant.MemberQuotaDefaults = raw
		if !db.skipHistory {
			db.ops = append(db.ops, "SetMemberQuotaDefaults")
			db.setDefaultsArgs = append(db.setDefaultsArgs, raw)
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "-- name: InsertAuditLog :exec"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "InsertAuditLog")
			if len(args) > 7 {
				db.auditActions = append(db.auditActions, fmt.Sprint(args[7]))
			}
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
	}
}

func (db *quotaBatchFakeDB) Query(ctx context.Context, query string, _ ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (db *quotaBatchFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return quotaErrorRow{err: err}
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetTenantWithPlan :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "GetTenantWithPlan")
			db.tenantArgs = append(db.tenantArgs, fmt.Sprint(args[0]))
		}
		t, p, err := db.tenant, db.plan, db.getTenantWithPlanErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaTenantWithPlanRow{t: t, p: p}
	case strings.Contains(query, "-- name: GetTenant :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "GetTenant")
			db.tenantArgs = append(db.tenantArgs, fmt.Sprint(args[0]))
		}
		t, err := db.tenant, db.getTenantErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaTenantRow{t: t}
	case strings.Contains(query, "-- name: GetPlan :one"):
		db.recordOp("GetPlan")
		db.mu.Lock()
		p, err := db.plan, db.getPlanErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaPlanRow{p: p}
	case strings.Contains(query, "-- name: InstanceUsage :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "InstanceUsage")
			db.instUsageArgs = append(db.instUsageArgs, sqlc.InstanceUsageParams{
				CountedStates: append([]string(nil), args[0].([]string)...),
				RunningStates: append([]string(nil), args[1].([]string)...),
				ProjectID:     args[2].(string),
				OwnerID:       args[3].(string),
				TenantID:      args[4].(string),
			})
		}
		row, err := db.instanceUsage, db.instanceUsageErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaInstanceUsageRow{row: row}
	case strings.Contains(query, "-- name: SnapshotUsage :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "SnapshotUsage")
			db.snapUsageArgs = append(db.snapUsageArgs, sqlc.SnapshotUsageParams{
				TenantID:  args[0].(string),
				ProjectID: args[1].(string),
				OwnerID:   args[2].(string),
			})
		}
		row, err := db.snapshotUsage, db.snapshotUsageErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaSnapshotUsageRow{row: row}
	case strings.Contains(query, "-- name: CountCustomImages :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "CountCustomImages")
			db.countImgArgs = append(db.countImgArgs, fmt.Sprint(args[0]))
		}
		val, err := db.customImages, db.countCustomImagesErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaInt64Row{val: val}
	case strings.Contains(query, "-- name: TenantImageStorageBytes :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "TenantImageStorageBytes")
			db.storageImgArgs = append(db.storageImgArgs, fmt.Sprint(args[0]))
		}
		val, err := db.storageBytes, db.storageBytesErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaInt64Row{val: val}
	case strings.Contains(query, "-- name: TenantImageBuildSeconds :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "TenantImageBuildSeconds")
			db.buildSecArgs = append(db.buildSecArgs, sqlc.TenantImageBuildSecondsParams{
				TenantID: args[0].(string),
				Since:    args[1].(pgtype.Timestamptz),
			})
		}
		val, err := db.buildSeconds, db.buildSecondsErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaInt64Row{val: val}
	default:
		return quotaErrorRow{err: fmt.Errorf("unexpected queryRow: %s", query)}
	}
}

type quotaBatchBaseStore struct {
	db          *quotaBatchFakeDB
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

func (s *quotaBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *quotaBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *quotaBatchBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *quotaBatchBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	// 1 RTT for pipelined BEGIN + set_config, 1 RTT per sequential query, 1 RTT for COMMIT.
	s.addRTT(1)
	err := fn(sqlc.New(&quotaCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *quotaBatchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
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

type quotaBatchFallbackStore struct {
	quotaBatchBaseStore
}

type quotaBatchStore struct {
	quotaBatchBaseStore
}

func (s *quotaBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &quotaCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errQuotaBatchQueued) {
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
	// 1 single pipelined RTT: BEGIN READ ONLY REPEATABLE READ + set_config + all steps + COMMIT.
	s.addRTT(1)

	repDB := &quotaReplayDBTX{db: s.db, captured: capDB.queries}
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

type quotaStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *quotaBatchFakeDB) (Store, *quotaBatchBaseStore)
}

func quotaStoreModes() []quotaStoreMode {
	return []quotaStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *quotaBatchFakeDB) (Store, *quotaBatchBaseStore) {
				st := &quotaBatchStore{quotaBatchBaseStore: quotaBatchBaseStore{db: db}}
				return st, &st.quotaBatchBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *quotaBatchFakeDB) (Store, *quotaBatchBaseStore) {
				st := &quotaBatchFallbackStore{quotaBatchBaseStore: quotaBatchBaseStore{db: db}}
				return st, &st.quotaBatchBaseStore
			},
		},
	}
}

type quotaSeqClock struct {
	mu    sync.Mutex
	times []time.Time
	calls int
}

func (c *quotaSeqClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	idx := c.calls
	c.calls++
	if idx >= len(c.times) {
		return c.times[len(c.times)-1]
	}
	return c.times[idx]
}

func (c *quotaSeqClock) Calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func quotaAdminCtx(tenantID, userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{
		TenantID: tenantID,
		Slug:     "acme",
		Status:   domain.TenantActive,
		Role:     authz.TenantAdmin,
	})
}

func sampleQuotaDB(tenantID string) *quotaBatchFakeDB {
	now := time.Date(2026, 3, 18, 12, 0, 0, 0, time.UTC)
	stamp := pgtype.Timestamptz{Time: now, Valid: true}
	return &quotaBatchFakeDB{
		tenant: sqlc.Tenant{
			ID:                  tenantID,
			Name:                "Acme Corp",
			Slug:                "acme",
			Status:              domain.TenantActive,
			PlanID:              "pln_pro",
			QuotaOverrides:      []byte(`{"instances":25,"storage_gib":400,"image_build_minutes":900}`),
			Branding:            []byte(`{}`),
			DefaultLocale:       "en",
			DefaultTimezone:     "UTC",
			SecurityPolicy:      []byte(`{}`),
			Settings:            []byte(`{}`),
			CreatedAt:           stamp,
			UpdatedAt:           stamp,
			MemberQuotaDefaults: []byte(`{"instances":4,"cpu_cores":8}`),
		},
		plan: sqlc.Plan{
			ID:            "pln_pro",
			Key:           "pro",
			Name:          "Pro",
			DefaultQuotas: []byte(`{"instances":10,"running_instances":8,"cpu_cores":32,"memory_gib":128,"storage_gib":200,"member_instances":3,"member_running_instances":2}`),
			ImageQuotas:   []byte(`{"custom_images":12,"image_storage_gib":60,"image_build_minutes":300}`),
			CreatedAt:     stamp,
			UpdatedAt:     stamp,
		},
		instanceUsage: sqlc.InstanceUsageRow{
			TenantInstances:    7,
			TenantRunning:      4,
			TenantCpuMillis:    6500,
			TenantMemoryBytes:  16 << 30,
			TenantDiskBytes:    80 << 30,
			ProjectInstances:   2,
			ProjectRunning:     1,
			ProjectCpuMillis:   2000,
			ProjectMemoryBytes: 4 << 30,
			ProjectDiskBytes:   20 << 30,
			MemberInstances:    1,
			MemberRunning:      1,
			MemberCpuMillis:    1000,
			MemberMemoryBytes:  2 << 30,
			MemberDiskBytes:    10 << 30,
		},
		snapshotUsage: sqlc.SnapshotUsageRow{
			TenantBytes:  15 << 30,
			ProjectBytes: 5 << 30,
			MemberBytes:  2 << 30,
		},
		customImages: 5,
		storageBytes: 12 << 30,
		buildSeconds: 4230,
	}
}

func assertQuotaScope(t *testing.T, base *quotaBatchBaseStore, usesBatch bool, wantTenantID, wantUserID string) {
	t.Helper()
	wantScope := store.Scope{
		TenantID:       wantTenantID,
		UserID:         wantUserID,
		ReadOnly:       true,
		RepeatableRead: true,
	}
	if usesBatch {
		if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
			t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
		}
		if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
			t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
		}
		if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 6 {
			t.Fatalf("batchStepCounts = %v, want [6]", base.batchStepCounts)
		}
		if base.rtts.Load() != 1 {
			t.Fatalf("rtts = %d, want 1", base.rtts.Load())
		}
		return
	}
	if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
		t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
	}
	if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
		t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
	}
}

func ptrInt64(v int64) *int64 { return &v }

func TestQuotaServiceTenant_BatchFallbackAndLegacyParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_quota_parity"
		userID   = "usr_quota_admin"
	)
	fixedNow := time.Date(2026, 3, 18, 15, 30, 0, 0, time.UTC)
	wantMonthStart := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	ctx := quotaAdminCtx(tenantID, userID)

	// Reference output from the legacy sequential 7-query path (tenantQuota(ctx, nil)).
	legacyDB := sampleQuotaDB(tenantID)
	legacyStore := &quotaBatchFallbackStore{quotaBatchBaseStore: quotaBatchBaseStore{db: legacyDB}}
	legacySvc := NewQuotaService(legacyStore, nil)
	legacySvc.SetClock(&quotaSeqClock{times: []time.Time{fixedNow}})
	wantLegacy, err := legacySvc.tenantQuota(ctx, nil)
	if err != nil {
		t.Fatalf("legacy tenantQuota(ctx, nil): %v", err)
	}
	if legacyDB.queries.Load() != 7 {
		t.Fatalf("legacy queries = %d, want 7", legacyDB.queries.Load())
	}
	if legacyStore.rtts.Load() != 9 {
		t.Fatalf("legacy rtts = %d, want 9", legacyStore.rtts.Load())
	}

	wantDTO := &TenantQuota{
		Tenant: ScopeQuota{
			Limits: domain.Limits{
				Instances:        ptrInt64(25), // overridden by tenant quota_overrides
				RunningInstances: ptrInt64(8),  // inherited from plan
				CPUCores:         ptrInt64(32), // inherited from plan
				MemoryGiB:        ptrInt64(128),
				StorageGiB:       ptrInt64(400), // overridden by tenant quota_overrides
				CustomImages:     ptrInt64(12),  // from plan image_quotas
			},
			Usage: domain.ScopeUsage{
				Instances:   7,
				Running:     4,
				CPUMillis:   6500,
				MemoryBytes: 16 << 30,
				DiskBytes:   (80 << 30) + (15 << 30), // instance disk + snapshot tenant bytes
			},
			CustomImages: 5,
		},
		MemberDefaults: domain.Limits{
			Instances:        ptrInt64(4), // overridden by tenant member_quota_defaults
			RunningInstances: ptrInt64(2), // inherited from plan member_running_instances
			CPUCores:         ptrInt64(8), // set by tenant member_quota_defaults
		},
		AdminMemberDefaults: domain.Limits{
			Instances: ptrInt64(4),
			CPUCores:  ptrInt64(8),
		},
		Images: TenantImageQuota{
			CustomImages:      5,
			CustomImagesLimit: ptrInt64(12),
			StorageBytes:      12 << 30,
			StorageLimitGiB:   ptrInt64(60),
			BuildSeconds:      4230,
			BuildMinutesLimit: ptrInt64(900), // overridden by tenant quota_overrides
			BuildPeriodStart:  wantMonthStart,
		},
	}
	if !reflect.DeepEqual(wantLegacy, wantDTO) {
		t.Fatalf("fixture sanity mismatch: legacy=%+v want=%+v", wantLegacy, wantDTO)
	}

	var results []*TenantQuota
	for _, mode := range quotaStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := sampleQuotaDB(tenantID)
			st, base := mode.make(db)
			clk := &quotaSeqClock{times: []time.Time{fixedNow}}
			svc := NewQuotaService(st, nil)
			svc.SetClock(clk)

			got, err := svc.Tenant(ctx)
			if err != nil {
				t.Fatalf("QuotaService.Tenant: %v", err)
			}
			assertQuotaScope(t, base, mode.usesBatch, tenantID, userID)

			if db.queries.Load() != 6 {
				t.Fatalf("queries = %d, want 6", db.queries.Load())
			}
			wantOps := []string{
				"GetTenantWithPlan",
				"InstanceUsage",
				"SnapshotUsage",
				"CountCustomImages",
				"TenantImageStorageBytes",
				"TenantImageBuildSeconds",
			}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("ops = %v, want %v", db.ops, wantOps)
			}
			if !reflect.DeepEqual(db.tenantArgs, []string{tenantID}) {
				t.Fatalf("GetTenantWithPlan args = %v, want [%s]", db.tenantArgs, tenantID)
			}
			wantInstArgs := []sqlc.InstanceUsageParams{{
				TenantID:      tenantID,
				ProjectID:     "",
				OwnerID:       "",
				CountedStates: QuotaCountedStates(),
				RunningStates: domain.RunningStates(),
			}}
			if !reflect.DeepEqual(db.instUsageArgs, wantInstArgs) {
				t.Fatalf("InstanceUsage args = %+v, want %+v", db.instUsageArgs, wantInstArgs)
			}
			wantSnapArgs := []sqlc.SnapshotUsageParams{{
				TenantID:  tenantID,
				ProjectID: "",
				OwnerID:   "",
			}}
			if !reflect.DeepEqual(db.snapUsageArgs, wantSnapArgs) {
				t.Fatalf("SnapshotUsage args = %+v, want %+v", db.snapUsageArgs, wantSnapArgs)
			}
			if !reflect.DeepEqual(db.countImgArgs, []string{tenantID}) || !reflect.DeepEqual(db.storageImgArgs, []string{tenantID}) {
				t.Fatalf("image args count=%v storage=%v, want [%s]", db.countImgArgs, db.storageImgArgs, tenantID)
			}
			if len(db.buildSecArgs) != 1 || db.buildSecArgs[0].TenantID != tenantID || !db.buildSecArgs[0].Since.Valid || !db.buildSecArgs[0].Since.Time.Equal(wantMonthStart) {
				t.Fatalf("buildSecArgs = %+v, want tenant=%s since=%v", db.buildSecArgs, tenantID, wantMonthStart)
			}
			if !reflect.DeepEqual(got, wantLegacy) {
				t.Fatalf("Tenant() != legacy tenantQuota(ctx, nil)\ngot:  %+v\nwant: %+v", got, wantLegacy)
			}
			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
	}
}

func TestQuotaServiceTenant_MonthStartEvaluatedOnceAcrossBoundary(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_month_boundary"
		userID   = "usr_quota_admin"
	)
	ctx := quotaAdminCtx(tenantID, userID)
	beforeMidnight := time.Date(2026, 3, 31, 23, 59, 59, 0, time.UTC)
	afterMidnight := time.Date(2026, 4, 1, 0, 0, 1, 0, time.UTC)
	wantMonthStart := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	for _, mode := range quotaStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := sampleQuotaDB(tenantID)
			st, base := mode.make(db)
			clk := &quotaSeqClock{times: []time.Time{beforeMidnight, afterMidnight}}
			svc := NewQuotaService(st, nil)
			svc.SetClock(clk)

			got, err := svc.Tenant(ctx)
			if err != nil {
				t.Fatalf("QuotaService.Tenant: %v", err)
			}
			assertQuotaScope(t, base, mode.usesBatch, tenantID, userID)
			if clk.Calls() != 1 {
				t.Fatalf("clock.Now() called %d times, want 1", clk.Calls())
			}
			if len(db.buildSecArgs) != 1 || !db.buildSecArgs[0].Since.Time.Equal(wantMonthStart) {
				t.Fatalf("TenantImageBuildSeconds Since = %+v, want %v", db.buildSecArgs, wantMonthStart)
			}
			if !got.Images.BuildPeriodStart.Equal(wantMonthStart) {
				t.Fatalf("BuildPeriodStart = %v, want %v", got.Images.BuildPeriodStart, wantMonthStart)
			}
			if !db.buildSecArgs[0].Since.Time.Equal(got.Images.BuildPeriodStart) {
				t.Fatalf("Since (%v) != BuildPeriodStart (%v)", db.buildSecArgs[0].Since.Time, got.Images.BuildPeriodStart)
			}
		})
	}
}

func TestQuotaServiceTenant_AuthChecksSkipStore(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		ctx      context.Context
		wantCode errs.Code
	}{
		{
			name: "MissingScope",
			ctx:  context.Background(),
		},
		{
			name: "MemberDenied",
			ctx: tenant.With(
				auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_member"}),
				tenant.Scope{TenantID: "tnt_auth", Status: domain.TenantActive, Role: authz.Member},
			),
			wantCode: errs.CodePermissionDenied,
		},
	}

	for _, mode := range quotaStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaDB("tnt_auth")
				st, base := mode.make(db)
				clk := &quotaSeqClock{times: []time.Time{time.Date(2026, 3, 18, 0, 0, 0, 0, time.UTC)}}
				svc := NewQuotaService(st, nil)
				svc.SetClock(clk)

				got, err := svc.Tenant(tc.ctx)
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				if got != nil {
					t.Fatalf("expected nil result on auth error, got %+v", got)
				}
				if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
					t.Fatalf("error code mismatch: got %v (code %s), want code %s", err, errs.From(err).Code, tc.wantCode)
				}
				if strings.HasPrefix(err.Error(), "quota: ") {
					t.Fatalf("auth error should not be wrapped with 'quota: ', got %q", err.Error())
				}
				if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || clk.Calls() != 0 {
					t.Fatalf("expected zero store/db/clock calls on auth failure, got queries=%d batch=%d withScope=%d clock=%d",
						db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), clk.Calls())
				}
			})
		}
	}
}

func TestQuotaServiceTenant_GetTenantErrNoRowsNotMappedToNotFound(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_missing"
		userID   = "usr_quota_admin"
	)
	ctx := quotaAdminCtx(tenantID, userID)
	downstreamErr := errors.New("instance usage exploded")

	// Verify exact parity with legacy tenantQuota(ctx, nil).
	legacyDB := sampleQuotaDB(tenantID)
	legacyDB.getTenantErr = pgx.ErrNoRows
	legacyStore := &quotaBatchFallbackStore{quotaBatchBaseStore: quotaBatchBaseStore{db: legacyDB}}
	legacySvc := NewQuotaService(legacyStore, nil)
	_, legacyErr := legacySvc.tenantQuota(ctx, nil)
	if legacyErr == nil {
		t.Fatal("expected legacy error for pgx.ErrNoRows")
	}

	for _, mode := range quotaStoreModes() {
		for _, tc := range []struct {
			name             string
			instanceUsageErr error
		}{
			{name: "OnlyGetTenantNoRows"},
			{name: "TakesPrecedenceOverDownstreamError", instanceUsageErr: downstreamErr},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaDB(tenantID)
				db.getTenantWithPlanErr = pgx.ErrNoRows
				db.instanceUsageErr = tc.instanceUsageErr
				st, base := mode.make(db)
				svc := NewQuotaService(st, nil)

				got, err := svc.Tenant(ctx)
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				if got != nil {
					t.Fatalf("expected nil *TenantQuota on error, got %+v", got)
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("expected errors.Is(err, pgx.ErrNoRows), got %v", err)
				}
				var apiErr *errs.Error
				if errors.As(err, &apiErr) {
					t.Fatalf("pgx.ErrNoRows must NOT be mapped to *errs.Error (e.g. NotFound), got %+v", apiErr)
				}
				if errors.Is(err, downstreamErr) {
					t.Fatalf("GetTenantWithPlan error must take precedence over downstream error, got %v", err)
				}
				if err.Error() != legacyErr.Error() {
					t.Fatalf("error string mismatch vs legacy: got %q, want %q", err.Error(), legacyErr.Error())
				}
				assertQuotaScope(t, base, mode.usesBatch, tenantID, userID)
			})
		}
	}
}

func TestQuotaServiceTenant_ErrorPropagationAndPriorityMatrix(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_err_matrix"
		userID   = "usr_quota_admin"
	)
	ctx := quotaAdminCtx(tenantID, userID)

	errTenant := errors.New("tenant join failed")
	errInst := errors.New("instance usage failed")
	errSnap := errors.New("snapshot usage failed")
	errCount := errors.New("count custom images failed")
	errStorage := errors.New("storage bytes failed")
	errBuild := errors.New("build seconds failed")

	cases := []struct {
		name      string
		setup     func(db *quotaBatchFakeDB)
		wantErr   error
		wantSub   string
		forbidErr error
	}{
		{
			name: "Step1_GetTenantWithPlan_PrecedesAll",
			setup: func(db *quotaBatchFakeDB) {
				db.getTenantWithPlanErr = errTenant
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErr:   errTenant,
			wantSub:   "quota: load tenant " + tenantID,
			forbidErr: errInst,
		},
		{
			name: "Step1_InvalidPlanQuotas_PrecedesUsageError",
			setup: func(db *quotaBatchFakeDB) {
				db.plan.DefaultQuotas = []byte(`{invalid`)
				db.instanceUsageErr = errInst
			},
			wantSub:   "quota: plan pln_pro default quotas:",
			forbidErr: errInst,
		},
		{
			name: "Step1_InvalidTenantOverrides_PrecedesUsageError",
			setup: func(db *quotaBatchFakeDB) {
				db.tenant.QuotaOverrides = []byte(`{invalid`)
				db.instanceUsageErr = errInst
			},
			wantSub:   "quota: tenant " + tenantID + " quota overrides:",
			forbidErr: errInst,
		},
		{
			name: "Step1_InvalidMemberDefaults_PrecedesUsageError",
			setup: func(db *quotaBatchFakeDB) {
				db.tenant.MemberQuotaDefaults = []byte(`{invalid`)
				db.instanceUsageErr = errInst
			},
			wantSub:   "quota: ",
			forbidErr: errInst,
		},
		{
			name: "Step2_InstanceUsage_PrecedesSnapshotUsage",
			setup: func(db *quotaBatchFakeDB) {
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErr:   errInst,
			wantSub:   "quota: ",
			forbidErr: errSnap,
		},
		{
			name: "Step3_SnapshotUsage_PrecedesCountCustomImages",
			setup: func(db *quotaBatchFakeDB) {
				db.snapshotUsageErr = errSnap
				db.countCustomImagesErr = errCount
			},
			wantErr:   errSnap,
			wantSub:   "quota: ",
			forbidErr: errCount,
		},
		{
			name: "Step4_CountCustomImages_PrecedesStorageBytes",
			setup: func(db *quotaBatchFakeDB) {
				db.countCustomImagesErr = errCount
				db.storageBytesErr = errStorage
			},
			wantErr:   errCount,
			wantSub:   "quota: ",
			forbidErr: errStorage,
		},
		{
			name: "Step5_TenantImageStorageBytes_PrecedesBuildSeconds",
			setup: func(db *quotaBatchFakeDB) {
				db.storageBytesErr = errStorage
				db.buildSecondsErr = errBuild
			},
			wantErr:   errStorage,
			wantSub:   "quota: ",
			forbidErr: errBuild,
		},
		{
			name: "Step6_TenantImageBuildSeconds",
			setup: func(db *quotaBatchFakeDB) {
				db.buildSecondsErr = errBuild
			},
			wantErr: errBuild,
			wantSub: "quota: ",
		},
	}

	for _, mode := range quotaStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaDB(tenantID)
				tc.setup(db)
				st, base := mode.make(db)
				svc := NewQuotaService(st, nil)

				got, err := svc.Tenant(ctx)
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				if got != nil {
					t.Fatalf("expected nil *TenantQuota, got %+v", got)
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
				}
				if tc.forbidErr != nil && errors.Is(err, tc.forbidErr) {
					t.Fatalf("unexpected lower-priority error %v returned as %v", tc.forbidErr, err)
				}
				if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("error %q missing substring %q", err.Error(), tc.wantSub)
				}
				assertQuotaScope(t, base, mode.usesBatch, tenantID, userID)
			})
		}
	}
}

func TestQuotaServiceTenant_ContextCanceled(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_canceled"
		userID   = "usr_quota_admin"
	)
	baseCtx := quotaAdminCtx(tenantID, userID)

	for _, mode := range quotaStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := sampleQuotaDB(tenantID)
			st, base := mode.make(db)
			svc := NewQuotaService(st, nil)

			ctx, cancel := context.WithCancel(baseCtx)
			cancel()

			got, err := svc.Tenant(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if got != nil {
				t.Fatalf("expected nil *TenantQuota, got %+v", got)
			}
			if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
				t.Fatalf("expected 0 db/tx calls on canceled context, got queries=%d batch=%d withScope=%d",
					db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
			}
		})
	}
}

func TestQuotaServiceSetMemberDefaults_WriteLockPathUnaffected(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_write_unchanged"
		userID   = "usr_quota_admin"
	)
	fixedNow := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	clk := &quotaSeqClock{times: []time.Time{fixedNow}}
	ctx := quotaAdminCtx(tenantID, userID)

	db := sampleQuotaDB(tenantID)
	st := &quotaBatchStore{quotaBatchBaseStore: quotaBatchBaseStore{db: db}}
	svc := NewQuotaService(st, audit.NewRecorder(clk))
	svc.SetClock(clk)

	updatedLimits := domain.Limits{
		Instances:        ptrInt64(6),
		RunningInstances: ptrInt64(5),
		CPUCores:         ptrInt64(12),
	}
	got, err := svc.SetMemberDefaults(ctx, updatedLimits)
	if err != nil {
		t.Fatalf("SetMemberDefaults: %v", err)
	}

	if st.batchCalls.Load() != 0 || st.withScopeCalls.Load() != 1 {
		t.Fatalf("SetMemberDefaults must use WithScope (not WithScopeReadBatch): batch=%d withScope=%d",
			st.batchCalls.Load(), st.withScopeCalls.Load())
	}
	wantScope := store.Scope{TenantID: tenantID, UserID: userID}
	if len(st.withScopeScopes) != 1 || st.withScopeScopes[0] != wantScope {
		t.Fatalf("SetMemberDefaults scope = %+v, want [%+v] (ReadOnly=false, RepeatableRead=false)",
			st.withScopeScopes, wantScope)
	}
	wantOps := []string{
		"GetTenant",
		"LockTenantInstances",
		"GetTenant",
		"SetMemberQuotaDefaults",
		"InsertAuditLog",
		"GetTenant",
		"GetPlan",
		"InstanceUsage",
		"SnapshotUsage",
		"CountCustomImages",
		"TenantImageStorageBytes",
		"TenantImageBuildSeconds",
	}
	if !reflect.DeepEqual(db.ops, wantOps) {
		t.Fatalf("SetMemberDefaults SQL sequence changed!\ngot:  %v\nwant: %v", db.ops, wantOps)
	}
	if !reflect.DeepEqual(db.lockTenantArgs, []string{tenantID}) {
		t.Fatalf("LockTenantInstances args = %v, want [%s]", db.lockTenantArgs, tenantID)
	}
	if !reflect.DeepEqual(db.auditActions, []string{"setMemberQuotaDefaults"}) {
		t.Fatalf("audit actions = %v, want [setMemberQuotaDefaults]", db.auditActions)
	}
	if !reflect.DeepEqual(got.AdminMemberDefaults, updatedLimits) {
		t.Fatalf("AdminMemberDefaults = %+v, want %+v", got.AdminMemberDefaults, updatedLimits)
	}
	if !reflect.DeepEqual(got.MemberDefaults, updatedLimits) {
		t.Fatalf("MemberDefaults = %+v, want %+v", got.MemberDefaults, updatedLimits)
	}
}

func BenchmarkQuotaServiceTenant(b *testing.B) {
	const (
		tenantID = "tnt_bench"
		userID   = "usr_bench"
	)
	fixedNow := time.Date(2026, 3, 18, 15, 30, 0, 0, time.UTC)
	ctx := quotaAdminCtx(tenantID, userID)

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_WithScope_9RTTs", func(b *testing.B) {
				db := sampleQuotaDB(tenantID)
				db.skipHistory = true
				st := &quotaBatchFallbackStore{
					quotaBatchBaseStore: quotaBatchBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewQuotaService(st, nil)
				svc.SetClock(&quotaSeqClock{times: []time.Time{fixedNow}})

				b.ResetTimer()
				for range b.N {
					if _, err := svc.tenantQuota(ctx, nil); err != nil {
						b.Fatalf("legacy tenantQuota: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				if rtt.delay > 0 {
					b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				}
			})

			b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
				db := sampleQuotaDB(tenantID)
				db.skipHistory = true
				st := &quotaBatchStore{
					quotaBatchBaseStore: quotaBatchBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewQuotaService(st, nil)
				svc.SetClock(&quotaSeqClock{times: []time.Time{fixedNow}})

				b.ResetTimer()
				for range b.N {
					if _, err := svc.Tenant(ctx); err != nil {
						b.Fatalf("QuotaService.Tenant: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				if rtt.delay > 0 {
					b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				}
			})
		})
	}
}
