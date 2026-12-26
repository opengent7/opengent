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

type quotaBytesRow struct{ val []byte }

func (r quotaBytesRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("bytes row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*[]byte) = append([]byte(nil), r.val...)
	return nil
}

type quotaStringRow struct{ val string }

func (r quotaStringRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("string row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*string) = r.val
	return nil
}

type quotaProjectRow struct{ p sqlc.Project }

func (r quotaProjectRow) Scan(dest ...any) error {
	if len(dest) != 16 {
		return fmt.Errorf("project row: got %d scan dests, want 16", len(dest))
	}
	*dest[0].(*string) = r.p.ID
	*dest[1].(*string) = r.p.TenantID
	*dest[2].(*string) = r.p.Name
	*dest[3].(*string) = r.p.Slug
	*dest[4].(*string) = r.p.Description
	*dest[5].(*string) = r.p.Status
	*dest[6].(*[]byte) = append([]byte(nil), r.p.QuotaOverrides...)
	*dest[7].(*[]string) = append([]string(nil), r.p.AllowedInstanceClasses...)
	*dest[8].(*pgtype.Text) = r.p.CreatedBy
	*dest[9].(*pgtype.Timestamptz) = r.p.CreatedAt
	*dest[10].(*pgtype.Timestamptz) = r.p.UpdatedAt
	*dest[11].(*pgtype.Text) = r.p.DefaultCustomImageID
	*dest[12].(*bool) = r.p.MemberImageChoice
	*dest[13].(*bool) = r.p.StandardImageChoice
	*dest[14].(*string) = r.p.ModelKeyIssuers
	*dest[15].(*[]byte) = append([]byte(nil), r.p.ModelGatewayDefaults...)
	return nil
}

func quotaPMSQLName(query string) string {
	for _, line := range strings.Split(query, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "-- name: ") {
			rest := strings.TrimPrefix(line, "-- name: ")
			if i := strings.IndexByte(rest, ' '); i > 0 {
				return rest[:i]
			}
			return rest
		}
	}
	return strings.TrimSpace(query)
}

type quotaPMFakeDB struct {
	mu sync.Mutex

	tenant              sqlc.Tenant
	plan                sqlc.Plan
	membershipQuota     []byte
	project             sqlc.Project
	projectMemberRole   string
	instanceUsage       sqlc.InstanceUsageRow
	snapshotUsage       sqlc.SnapshotUsageRow
	projectCustomImages int64
	setMemberQuotaRows  int64
	setProjectQuotaRows int64

	getMembershipQuotaErr       error
	getTenantWithPlanErr        error
	getTenantErr                error
	getPlanErr                  error
	getProjectErr               error
	getProjectMemberRoleErr     error
	instanceUsageErr            error
	snapshotUsageErr            error
	countProjectCustomImagesErr error

	skipHistory bool

	queries             atomic.Int64
	ops                 []string
	memberQuotaArgs     []sqlc.GetMembershipQuotaParams
	tenantArgs          []string
	projectArgs         []sqlc.GetProjectParams
	projectRoleArgs     []sqlc.GetProjectMemberRoleParams
	instUsageArgs       []sqlc.InstanceUsageParams
	snapUsageArgs       []sqlc.SnapshotUsageParams
	countProjImgArgs    []sqlc.CountProjectCustomImagesParams
	lockTenantArgs      []string
	setMemberQuotaArgs  []sqlc.SetMembershipQuotaParams
	setProjectQuotaArgs []sqlc.SetProjectQuotaParams
	auditActions        []string
}

func (db *quotaPMFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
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
	case strings.Contains(query, "-- name: SetMembershipQuota :execrows"):
		raw := append([]byte(nil), args[0].([]byte)...)
		db.mu.Lock()
		db.membershipQuota = raw
		n := db.setMemberQuotaRows
		if n == 0 {
			n = 1
		}
		if !db.skipHistory {
			db.ops = append(db.ops, "SetMembershipQuota")
			db.setMemberQuotaArgs = append(db.setMemberQuotaArgs, sqlc.SetMembershipQuotaParams{
				QuotaOverrides: raw,
				TenantID:       args[1].(string),
				UserID:         args[2].(string),
			})
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", n)), nil
	case strings.Contains(query, "-- name: SetProjectQuota :execrows"):
		raw := append([]byte(nil), args[0].([]byte)...)
		db.mu.Lock()
		db.project.QuotaOverrides = raw
		n := db.setProjectQuotaRows
		if n == 0 {
			n = 1
		}
		if !db.skipHistory {
			db.ops = append(db.ops, "SetProjectQuota")
			db.setProjectQuotaArgs = append(db.setProjectQuotaArgs, sqlc.SetProjectQuotaParams{
				QuotaOverrides: raw,
				TenantID:       args[1].(string),
				ID:             args[2].(string),
			})
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", n)), nil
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

func (db *quotaPMFakeDB) Query(ctx context.Context, query string, _ ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (db *quotaPMFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return quotaErrorRow{err: err}
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetMembershipQuota :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "GetMembershipQuota")
			db.memberQuotaArgs = append(db.memberQuotaArgs, sqlc.GetMembershipQuotaParams{
				TenantID: args[0].(string),
				UserID:   args[1].(string),
			})
		}
		raw, err := db.membershipQuota, db.getMembershipQuotaErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaBytesRow{val: raw}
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
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "GetPlan")
		}
		p, err := db.plan, db.getPlanErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaPlanRow{p: p}
	case strings.Contains(query, "-- name: GetProject :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "GetProject")
			db.projectArgs = append(db.projectArgs, sqlc.GetProjectParams{
				TenantID: args[0].(string),
				ID:       args[1].(string),
			})
		}
		proj, err := db.project, db.getProjectErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaProjectRow{p: proj}
	case strings.Contains(query, "-- name: GetProjectMemberRole :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "GetProjectMemberRole")
			db.projectRoleArgs = append(db.projectRoleArgs, sqlc.GetProjectMemberRoleParams{
				TenantID:  args[0].(string),
				ProjectID: args[1].(string),
				UserID:    args[2].(string),
			})
		}
		role, err := db.projectMemberRole, db.getProjectMemberRoleErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaStringRow{val: role}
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
	case strings.Contains(query, "-- name: CountProjectCustomImages :one"):
		db.mu.Lock()
		if !db.skipHistory {
			db.ops = append(db.ops, "CountProjectCustomImages")
			db.countProjImgArgs = append(db.countProjImgArgs, sqlc.CountProjectCustomImagesParams{
				TenantID:  args[0].(string),
				ProjectID: args[1].(string),
			})
		}
		val, err := db.projectCustomImages, db.countProjectCustomImagesErr
		db.mu.Unlock()
		if err != nil {
			return quotaErrorRow{err: err}
		}
		return quotaInt64Row{val: val}
	default:
		return quotaErrorRow{err: fmt.Errorf("unexpected queryRow: %s", query)}
	}
}

type quotaPMReplayDBTX struct {
	db       *quotaPMFakeDB
	captured []quotaCapturedQuery
	used     int
}

func (r *quotaPMReplayDBTX) nextCaptured() (quotaCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return quotaCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *quotaPMReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *quotaPMReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *quotaPMReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return quotaErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type quotaPMDirectDBTX struct {
	base *quotaPMBaseStore
}

func (d *quotaPMDirectDBTX) onDirect() {
	d.base.directQueries.Add(1)
	d.base.addRTT(1)
}

func (d *quotaPMDirectDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.onDirect()
	return d.base.db.Exec(ctx, sql, args...)
}

func (d *quotaPMDirectDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.onDirect()
	return d.base.db.Query(ctx, sql, args...)
}

func (d *quotaPMDirectDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.onDirect()
	return d.base.db.QueryRow(ctx, sql, args...)
}

type quotaPMBatchTx struct {
	pgx.Tx
	base *quotaPMBaseStore
}

func (t *quotaPMBatchTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return (&quotaPMDirectDBTX{base: t.base}).Exec(ctx, sql, args...)
}

func (t *quotaPMBatchTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return (&quotaPMDirectDBTX{base: t.base}).Query(ctx, sql, args...)
}

func (t *quotaPMBatchTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return (&quotaPMDirectDBTX{base: t.base}).QueryRow(ctx, sql, args...)
}

func (t *quotaPMBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.base.sentBatches.Add(1)
	t.base.openBatches.Add(1)
	t.base.addRTT(1)
	if !t.base.skipHistory {
		names := make([]string, 0, len(b.QueuedQueries))
		for _, qq := range b.QueuedQueries {
			names = append(names, quotaPMSQLName(qq.SQL))
		}
		t.base.mu.Lock()
		t.base.txBatchSizes = append(t.base.txBatchSizes, b.Len())
		t.base.txBatchQueryNames = append(t.base.txBatchQueryNames, names)
		t.base.mu.Unlock()
	}
	return &quotaPMBatchResults{
		ctx:     ctx,
		base:    t.base,
		queries: b.QueuedQueries,
	}
}

type quotaPMBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	base    *quotaPMBaseStore
	queries []*pgx.QueuedQuery
	idx     int
	closed  bool
}

func (r *quotaPMBatchResults) nextQuery() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch replay consumed more queries than queued (%d)", len(r.queries))
	}
	qq := r.queries[r.idx]
	r.idx++
	return qq, nil
}

func (r *quotaPMBatchResults) Exec() (pgconn.CommandTag, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.base.db.Exec(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *quotaPMBatchResults) Query() (pgx.Rows, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return nil, err
	}
	return r.base.db.Query(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *quotaPMBatchResults) QueryRow() pgx.Row {
	qq, err := r.nextQuery()
	if err != nil {
		return quotaErrorRow{err: err}
	}
	return r.base.db.QueryRow(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *quotaPMBatchResults) Close() error {
	if !r.closed {
		r.closed = true
		r.base.closedBatches.Add(1)
	}
	return nil
}

type quotaPMBaseStore struct {
	db          *quotaPMFakeDB
	enableTx    bool
	rttDelay    time.Duration
	skipHistory bool

	mu                sync.Mutex
	withScopeScopes   []store.Scope
	withScopeTxScopes []store.Scope
	batchScopes       []store.Scope
	batchStepCounts   []int
	txBatchSizes      []int
	txBatchQueryNames [][]string

	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	readBatchCalls   atomic.Int64
	sentBatches      atomic.Int64
	openBatches      atomic.Int64
	closedBatches    atomic.Int64
	directQueries    atomic.Int64
	rtts             atomic.Int64
}

func (s *quotaPMBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *quotaPMBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *quotaPMBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *quotaPMBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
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
	err := fn(sqlc.New(&quotaPMDirectDBTX{base: s}))
	s.addRTT(1)
	return err
}

func (s *quotaPMBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScopes = append(s.withScopeTxScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(2)
	var err error
	if s.enableTx {
		tx := &quotaPMBatchTx{base: s}
		err = fn(sqlc.New(tx), tx)
	} else {
		err = fn(sqlc.New(&quotaPMDirectDBTX{base: s}), nil)
	}
	s.addRTT(1)
	return err
}

type quotaPMFallbackStore struct {
	quotaPMBaseStore
}

type quotaPMBatchStore struct {
	quotaPMBaseStore
}

func (s *quotaPMBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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
	s.readBatchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &quotaPMReplayDBTX{db: s.db, captured: capDB.queries}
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

type quotaPMMemberStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *quotaPMFakeDB) (Store, *quotaPMBaseStore)
}

func quotaPMMemberStoreModes() []quotaPMMemberStoreMode {
	return []quotaPMMemberStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *quotaPMFakeDB) (Store, *quotaPMBaseStore) {
				st := &quotaPMBatchStore{quotaPMBaseStore: quotaPMBaseStore{db: db, enableTx: true}}
				return st, &st.quotaPMBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *quotaPMFakeDB) (Store, *quotaPMBaseStore) {
				st := &quotaPMFallbackStore{quotaPMBaseStore: quotaPMBaseStore{db: db, enableTx: false}}
				return st, &st.quotaPMBaseStore
			},
		},
	}
}

type quotaPMProjectStoreMode struct {
	name     string
	enableTx bool
	make     func(db *quotaPMFakeDB) (Store, *quotaPMBaseStore)
}

func quotaPMProjectStoreModes() []quotaPMProjectStoreMode {
	return []quotaPMProjectStoreMode{
		{
			name:     "WithScopeTx_Batch",
			enableTx: true,
			make: func(db *quotaPMFakeDB) (Store, *quotaPMBaseStore) {
				st := &quotaPMBatchStore{quotaPMBaseStore: quotaPMBaseStore{db: db, enableTx: true}}
				return st, &st.quotaPMBaseStore
			},
		},
		{
			name:     "Fallback_NilTx",
			enableTx: false,
			make: func(db *quotaPMFakeDB) (Store, *quotaPMBaseStore) {
				st := &quotaPMFallbackStore{quotaPMBaseStore: quotaPMBaseStore{db: db, enableTx: false}}
				return st, &st.quotaPMBaseStore
			},
		},
	}
}

func quotaTenantRoleCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, IsSuperAdmin: superAdmin})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     domain.TenantActive,
		Role:       role,
		SuperAdmin: superAdmin,
	})
}

func sampleQuotaPMDB(tenantID, projectID string) *quotaPMFakeDB {
	now := time.Date(2026, 3, 18, 12, 0, 0, 0, time.UTC)
	stamp := pgtype.Timestamptz{Time: now, Valid: true}
	return &quotaPMFakeDB{
		tenant: sqlc.Tenant{
			ID:                  tenantID,
			Name:                "Acme Corp",
			Slug:                "acme",
			Status:              domain.TenantActive,
			PlanID:              "pln_pro",
			QuotaOverrides:      []byte(`{"instances":25,"storage_gib":400,"member_running_instances":5}`),
			Branding:            []byte(`{}`),
			DefaultLocale:       "en",
			DefaultTimezone:     "UTC",
			SecurityPolicy:      []byte(`{}`),
			Settings:            []byte(`{}`),
			CreatedAt:           stamp,
			UpdatedAt:           stamp,
			MemberQuotaDefaults: []byte(`{"instances":4,"cpu_cores":8,"storage_gib":120}`),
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
		membershipQuota: []byte(`{"instances":6,"memory_gib":32}`),
		project: sqlc.Project{
			ID:                     projectID,
			TenantID:               tenantID,
			Name:                   "Core Platform",
			Slug:                   "core-platform",
			Description:            "Main project",
			Status:                 "active",
			QuotaOverrides:         []byte(`{"instances":12,"running_instances":6,"cpu_cores":24,"memory_gib":64,"storage_gib":250,"custom_images":4}`),
			AllowedInstanceClasses: []string{"standard"},
			CreatedBy:              pgtype.Text{String: "usr_admin", Valid: true},
			CreatedAt:              stamp,
			UpdatedAt:              stamp,
			MemberImageChoice:      true,
			StandardImageChoice:    true,
		},
		projectMemberRole: authz.ProjectMember,
		instanceUsage: sqlc.InstanceUsageRow{
			TenantInstances:    7,
			TenantRunning:      4,
			TenantCpuMillis:    6500,
			TenantMemoryBytes:  16 << 30,
			TenantDiskBytes:    80 << 30,
			ProjectInstances:   3,
			ProjectRunning:     2,
			ProjectCpuMillis:   4500,
			ProjectMemoryBytes: 8 << 30,
			ProjectDiskBytes:   40 << 30,
			MemberInstances:    2,
			MemberRunning:      1,
			MemberCpuMillis:    2500,
			MemberMemoryBytes:  4 << 30,
			MemberDiskBytes:    18 << 30,
		},
		snapshotUsage: sqlc.SnapshotUsageRow{
			TenantBytes:  15 << 30,
			ProjectBytes: 7 << 30,
			MemberBytes:  3 << 30,
		},
		projectCustomImages: 3,
	}
}

func assertMemberQuotaScope(t *testing.T, base *quotaPMBaseStore, usesBatch bool, wantTenantID, wantUserID string) {
	t.Helper()
	wantScope := store.Scope{
		TenantID:       wantTenantID,
		UserID:         wantUserID,
		ReadOnly:       true,
		RepeatableRead: true,
	}
	if usesBatch {
		if base.readBatchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 || base.withScopeTxCalls.Load() != 0 {
			t.Fatalf("readBatch=%d withScope=%d withScopeTx=%d, want 1/0/0",
				base.readBatchCalls.Load(), base.withScopeCalls.Load(), base.withScopeTxCalls.Load())
		}
		if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
			t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
		}
		if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 4 {
			t.Fatalf("batchStepCounts = %v, want [4]", base.batchStepCounts)
		}
		if base.rtts.Load() != 1 {
			t.Fatalf("rtts = %d, want 1", base.rtts.Load())
		}
		return
	}
	if base.withScopeCalls.Load() != 1 || base.readBatchCalls.Load() != 0 || base.withScopeTxCalls.Load() != 0 {
		t.Fatalf("withScope=%d readBatch=%d withScopeTx=%d, want 1/0/0",
			base.withScopeCalls.Load(), base.readBatchCalls.Load(), base.withScopeTxCalls.Load())
	}
	if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
		t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
	}
}

func assertProjectQuotaScope(t *testing.T, base *quotaPMBaseStore, wantTenantID, wantUserID string) {
	t.Helper()
	wantScope := store.Scope{
		TenantID:       wantTenantID,
		UserID:         wantUserID,
		ReadOnly:       true,
		RepeatableRead: true,
	}
	if base.withScopeTxCalls.Load() != 1 || base.withScopeCalls.Load() != 0 || base.readBatchCalls.Load() != 0 {
		t.Fatalf("withScopeTx=%d withScope=%d readBatch=%d, want 1/0/0",
			base.withScopeTxCalls.Load(), base.withScopeCalls.Load(), base.readBatchCalls.Load())
	}
	if len(base.withScopeTxScopes) != 1 || base.withScopeTxScopes[0] != wantScope {
		t.Fatalf("withScopeTxScopes = %+v, want [%+v]", base.withScopeTxScopes, wantScope)
	}
	if base.openBatches.Load() != base.closedBatches.Load() {
		t.Fatalf("unclosed batches: open=%d closed=%d", base.openBatches.Load(), base.closedBatches.Load())
	}
}

func TestQuotaServiceMember_BatchFallbackAndLegacyParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID   = "tnt_member_parity"
		callerID   = "usr_member_self"
		targetUser = "usr_member_self"
	)
	ctx := quotaTenantRoleCtx(tenantID, callerID, authz.Member, false)

	legacyDB := sampleQuotaPMDB(tenantID, "prj_unused")
	legacyStore := &quotaPMFallbackStore{quotaPMBaseStore: quotaPMBaseStore{db: legacyDB}}
	legacySvc := NewQuotaService(legacyStore, nil)
	wantLegacy, err := legacySvc.memberQuota(ctx, targetUser, nil)
	if err != nil {
		t.Fatalf("legacy memberQuota(ctx, userID, nil): %v", err)
	}
	if legacyDB.queries.Load() != 6 {
		t.Fatalf("legacy queries = %d, want 6", legacyDB.queries.Load())
	}
	if legacyStore.rtts.Load() != 8 {
		t.Fatalf("legacy rtts = %d, want 8", legacyStore.rtts.Load())
	}

	wantDTO := &MemberQuota{
		Override: domain.Limits{
			Instances: ptrInt64(6),
			MemoryGiB: ptrInt64(32),
		},
		Effective: domain.Limits{
			Instances:        ptrInt64(6),
			RunningInstances: ptrInt64(5),
			CPUCores:         ptrInt64(8),
			MemoryGiB:        ptrInt64(32),
			StorageGiB:       ptrInt64(120),
		},
		Usage: domain.ScopeUsage{
			Instances:   2,
			Running:     1,
			CPUMillis:   2500,
			MemoryBytes: 4 << 30,
			DiskBytes:   (18 << 30) + (3 << 30),
		},
	}
	if !reflect.DeepEqual(wantLegacy, wantDTO) {
		t.Fatalf("fixture sanity mismatch:\nlegacy=%+v\nwant=  %+v", wantLegacy, wantDTO)
	}

	var results []*MemberQuota
	for _, mode := range quotaPMMemberStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := sampleQuotaPMDB(tenantID, "prj_unused")
			st, base := mode.make(db)
			svc := NewQuotaService(st, nil)

			got, err := svc.Member(ctx, targetUser)
			if err != nil {
				t.Fatalf("QuotaService.Member: %v", err)
			}
			assertMemberQuotaScope(t, base, mode.usesBatch, tenantID, callerID)

			if db.queries.Load() != 4 {
				t.Fatalf("queries = %d, want 4", db.queries.Load())
			}
			wantOps := []string{
				"GetMembershipQuota",
				"GetTenantWithPlan",
				"InstanceUsage",
				"SnapshotUsage",
			}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("ops = %v, want %v", db.ops, wantOps)
			}
			wantMQArgs := []sqlc.GetMembershipQuotaParams{{TenantID: tenantID, UserID: targetUser}}
			if !reflect.DeepEqual(db.memberQuotaArgs, wantMQArgs) {
				t.Fatalf("GetMembershipQuota args = %+v, want %+v", db.memberQuotaArgs, wantMQArgs)
			}
			if !reflect.DeepEqual(db.tenantArgs, []string{tenantID}) {
				t.Fatalf("GetTenantWithPlan args = %v, want [%s]", db.tenantArgs, tenantID)
			}
			wantInstArgs := []sqlc.InstanceUsageParams{{
				TenantID:      tenantID,
				ProjectID:     "",
				OwnerID:       targetUser,
				CountedStates: QuotaCountedStates(),
				RunningStates: domain.RunningStates(),
			}}
			if !reflect.DeepEqual(db.instUsageArgs, wantInstArgs) {
				t.Fatalf("InstanceUsage args = %+v, want %+v", db.instUsageArgs, wantInstArgs)
			}
			wantSnapArgs := []sqlc.SnapshotUsageParams{{
				TenantID:  tenantID,
				ProjectID: "",
				OwnerID:   targetUser,
			}}
			if !reflect.DeepEqual(db.snapUsageArgs, wantSnapArgs) {
				t.Fatalf("SnapshotUsage args = %+v, want %+v", db.snapUsageArgs, wantSnapArgs)
			}
			if !reflect.DeepEqual(got, wantLegacy) {
				t.Fatalf("Member() != legacy memberQuota(ctx, userID, nil)\ngot:  %+v\nwant: %+v", got, wantLegacy)
			}
			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
	}
}

func TestQuotaServiceMember_EmptyOverridePreservesTenantAndPlanDefaults(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_member_defaults"
		userID   = "usr_self"
	)
	ctx := quotaTenantRoleCtx(tenantID, userID, authz.Member, false)

	for _, mode := range quotaPMMemberStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := sampleQuotaPMDB(tenantID, "prj_unused")
			db.membershipQuota = []byte(`{}`)
			st, base := mode.make(db)
			svc := NewQuotaService(st, nil)

			got, err := svc.Member(ctx, userID)
			if err != nil {
				t.Fatalf("QuotaService.Member: %v", err)
			}
			assertMemberQuotaScope(t, base, mode.usesBatch, tenantID, userID)
			if got.Override != (domain.Limits{}) {
				t.Fatalf("Override = %+v, want empty domain.Limits", got.Override)
			}
			wantEffective := domain.Limits{
				Instances:        ptrInt64(4),
				RunningInstances: ptrInt64(5),
				CPUCores:         ptrInt64(8),
				StorageGiB:       ptrInt64(120),
			}
			if !reflect.DeepEqual(got.Effective, wantEffective) {
				t.Fatalf("Effective = %+v, want %+v", got.Effective, wantEffective)
			}
		})
	}
}

func TestQuotaServiceMember_AuthAccessMatrix(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_member_auth"
		callerID = "usr_caller"
		otherID  = "usr_other"
	)

	allowCases := []struct {
		name       string
		ctx        context.Context
		targetUser string
		wantUserID string
	}{
		{
			name:       "SelfMember",
			ctx:        quotaTenantRoleCtx(tenantID, callerID, authz.Member, false),
			targetUser: callerID,
			wantUserID: callerID,
		},
		{
			name:       "SelfAuditor",
			ctx:        quotaTenantRoleCtx(tenantID, callerID, authz.Auditor, false),
			targetUser: callerID,
			wantUserID: callerID,
		},
		{
			name:       "TenantAdminQueriesOtherUser",
			ctx:        quotaTenantRoleCtx(tenantID, callerID, authz.TenantAdmin, false),
			targetUser: otherID,
			wantUserID: callerID,
		},
		{
			name:       "SuperAdminQueriesOtherUser",
			ctx:        quotaTenantRoleCtx(tenantID, callerID, "", true),
			targetUser: otherID,
			wantUserID: callerID,
		},
	}

	for _, mode := range quotaPMMemberStoreModes() {
		for _, tc := range allowCases {
			t.Run("Allow/"+mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaPMDB(tenantID, "prj_unused")
				st, base := mode.make(db)
				svc := NewQuotaService(st, nil)

				got, err := svc.Member(tc.ctx, tc.targetUser)
				if err != nil {
					t.Fatalf("expected allowed access, got err: %v", err)
				}
				if got == nil {
					t.Fatal("expected non-nil *MemberQuota")
				}
				assertMemberQuotaScope(t, base, mode.usesBatch, tenantID, tc.wantUserID)
				if len(db.memberQuotaArgs) != 1 || db.memberQuotaArgs[0].UserID != tc.targetUser {
					t.Fatalf("queried user = %+v, want %s", db.memberQuotaArgs, tc.targetUser)
				}
			})
		}
	}

	denyCases := []struct {
		name       string
		ctx        context.Context
		targetUser string
		wantCode   errs.Code
		wantAction string
	}{
		{
			name:       "MissingScope",
			ctx:        context.Background(),
			targetUser: otherID,
		},
		{
			name:       "MemberQueriesOtherUser",
			ctx:        quotaTenantRoleCtx(tenantID, callerID, authz.Member, false),
			targetUser: otherID,
			wantCode:   errs.CodePermissionDenied,
			wantAction: string(authz.QuotaManage),
		},
		{
			name:       "AuditorQueriesOtherUser",
			ctx:        quotaTenantRoleCtx(tenantID, callerID, authz.Auditor, false),
			targetUser: otherID,
			wantCode:   errs.CodePermissionDenied,
			wantAction: string(authz.QuotaManage),
		},
	}

	for _, mode := range quotaPMMemberStoreModes() {
		for _, tc := range denyCases {
			t.Run("Deny/"+mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaPMDB(tenantID, "prj_unused")
				st, base := mode.make(db)
				svc := NewQuotaService(st, nil)

				got, err := svc.Member(tc.ctx, tc.targetUser)
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				if got != nil {
					t.Fatalf("expected nil *MemberQuota, got %+v", got)
				}
				if tc.wantCode != "" {
					apiErr := errs.From(err)
					if apiErr.Code != tc.wantCode {
						t.Fatalf("code = %s, want %s (err=%v)", apiErr.Code, tc.wantCode, err)
					}
					if tc.wantAction != "" && apiErr.Details["action"] != tc.wantAction {
						t.Fatalf("details.action = %v, want %q", apiErr.Details["action"], tc.wantAction)
					}
				}
				if db.queries.Load() != 0 || base.readBatchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.withScopeTxCalls.Load() != 0 {
					t.Fatalf("expected ZERO DB/store calls on denied access, got queries=%d readBatch=%d withScope=%d withScopeTx=%d",
						db.queries.Load(), base.readBatchCalls.Load(), base.withScopeCalls.Load(), base.withScopeTxCalls.Load())
				}
			})
		}
	}
}

func TestQuotaServiceMember_MissingMemberReturnsNotFoundNotDefaults(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_missing_member"
		adminID  = "usr_admin"
		targetID = "usr_missing"
	)
	ctx := quotaAdminCtx(tenantID, adminID)
	downstreamErr := errors.New("tenant join exploded")

	legacyDB := sampleQuotaPMDB(tenantID, "prj_unused")
	legacyDB.getMembershipQuotaErr = pgx.ErrNoRows
	legacySvc := NewQuotaService(&quotaPMFallbackStore{quotaPMBaseStore: quotaPMBaseStore{db: legacyDB}}, nil)
	_, legacyErr := legacySvc.memberQuota(ctx, targetID, nil)
	if legacyErr == nil || errs.From(legacyErr).Code != errs.CodeNotFound {
		t.Fatalf("legacy expected NotFound, got %v", legacyErr)
	}

	for _, mode := range quotaPMMemberStoreModes() {
		for _, tc := range []struct {
			name                 string
			getTenantWithPlanErr error
		}{
			{name: "OnlyMissingMember"},
			{name: "PrecedesDownstreamTenantError", getTenantWithPlanErr: downstreamErr},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaPMDB(tenantID, "prj_unused")
				db.getMembershipQuotaErr = pgx.ErrNoRows
				db.getTenantWithPlanErr = tc.getTenantWithPlanErr
				st, base := mode.make(db)
				svc := NewQuotaService(st, nil)

				got, err := svc.Member(ctx, targetID)
				if err == nil {
					t.Fatalf("expected NotFound error, got %+v", got)
				}
				if got != nil {
					t.Fatalf("expected nil *MemberQuota, got %+v", got)
				}
				apiErr := errs.From(err)
				if apiErr.Code != errs.CodeNotFound {
					t.Fatalf("code = %s, want %s (err=%v)", apiErr.Code, errs.CodeNotFound, err)
				}
				if errors.Is(err, downstreamErr) {
					t.Fatalf("missing member NotFound must precede downstream error, got %v", err)
				}
				if err.Error() != legacyErr.Error() {
					t.Fatalf("error mismatch vs legacy: got %q, want %q", err.Error(), legacyErr.Error())
				}
				assertMemberQuotaScope(t, base, mode.usesBatch, tenantID, adminID)
			})
		}
	}
}

func TestQuotaServiceMember_ErrorPriorityMatrix(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_member_err"
		userID   = "usr_member_err"
	)
	ctx := quotaTenantRoleCtx(tenantID, userID, authz.Member, false)

	errMQ := errors.New("membership quota failed")
	errTenant := errors.New("tenant join failed")
	errInst := errors.New("instance usage failed")
	errSnap := errors.New("snapshot usage failed")

	cases := []struct {
		name      string
		setup     func(db *quotaPMFakeDB)
		wantErr   error
		wantSub   string
		forbidErr error
		noAPIErr  bool
	}{
		{
			name: "Step1_GetMembershipQuotaDBErr_PrecedesAll",
			setup: func(db *quotaPMFakeDB) {
				db.getMembershipQuotaErr = errMQ
				db.getTenantWithPlanErr = errTenant
				db.instanceUsageErr = errInst
			},
			wantErr:   errMQ,
			wantSub:   "quota: ",
			forbidErr: errTenant,
		},
		{
			name: "Step1_InvalidMemberOverride_PrecedesTenantAndUsage",
			setup: func(db *quotaPMFakeDB) {
				db.membershipQuota = []byte(`{invalid`)
				db.getTenantWithPlanErr = errTenant
				db.instanceUsageErr = errInst
			},
			wantSub:   "quota: ",
			forbidErr: errTenant,
		},
		{
			name: "Step2_GetTenantWithPlanNoRows_NotMappedToNotFound",
			setup: func(db *quotaPMFakeDB) {
				db.getTenantWithPlanErr = pgx.ErrNoRows
				db.instanceUsageErr = errInst
			},
			wantErr:   pgx.ErrNoRows,
			wantSub:   "quota: load tenant " + tenantID,
			forbidErr: errInst,
			noAPIErr:  true,
		},
		{
			name: "Step2_GetTenantWithPlanErr_PrecedesUsage",
			setup: func(db *quotaPMFakeDB) {
				db.getTenantWithPlanErr = errTenant
				db.instanceUsageErr = errInst
			},
			wantErr:   errTenant,
			wantSub:   "quota: load tenant " + tenantID,
			forbidErr: errInst,
		},
		{
			name: "Step2_InvalidPlanQuotas_PrecedesUsage",
			setup: func(db *quotaPMFakeDB) {
				db.plan.DefaultQuotas = []byte(`{invalid`)
				db.instanceUsageErr = errInst
			},
			wantSub:   "quota: plan pln_pro default quotas:",
			forbidErr: errInst,
		},
		{
			name: "Step2_InvalidTenantOverrides_PrecedesUsage",
			setup: func(db *quotaPMFakeDB) {
				db.tenant.QuotaOverrides = []byte(`{invalid`)
				db.instanceUsageErr = errInst
			},
			wantSub:   "quota: tenant " + tenantID + " quota overrides:",
			forbidErr: errInst,
		},
		{
			name: "Step2_InvalidMemberDefaults_PrecedesUsage",
			setup: func(db *quotaPMFakeDB) {
				db.tenant.MemberQuotaDefaults = []byte(`{invalid`)
				db.instanceUsageErr = errInst
			},
			wantSub:   "quota: tenant " + tenantID + " member defaults:",
			forbidErr: errInst,
		},
		{
			name: "Step3_InstanceUsage_PrecedesSnapshotUsage",
			setup: func(db *quotaPMFakeDB) {
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
			},
			wantErr:   errInst,
			wantSub:   "quota: ",
			forbidErr: errSnap,
		},
		{
			name: "Step4_SnapshotUsage",
			setup: func(db *quotaPMFakeDB) {
				db.snapshotUsageErr = errSnap
			},
			wantErr: errSnap,
			wantSub: "quota: ",
		},
	}

	for _, mode := range quotaPMMemberStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaPMDB(tenantID, "prj_unused")
				tc.setup(db)
				st, base := mode.make(db)
				svc := NewQuotaService(st, nil)

				got, err := svc.Member(ctx, userID)
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				if got != nil {
					t.Fatalf("expected nil *MemberQuota, got %+v", got)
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
				if tc.noAPIErr {
					var apiErr *errs.Error
					if errors.As(err, &apiErr) {
						t.Fatalf("expected non-*errs.Error, got %+v", apiErr)
					}
				}
				assertMemberQuotaScope(t, base, mode.usesBatch, tenantID, userID)
			})
		}
	}
}

func TestQuotaServiceMember_ContextCanceled(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_member_canceled"
		userID   = "usr_member_canceled"
	)
	baseCtx := quotaTenantRoleCtx(tenantID, userID, authz.Member, false)

	for _, mode := range quotaPMMemberStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := sampleQuotaPMDB(tenantID, "prj_unused")
			st, base := mode.make(db)
			svc := NewQuotaService(st, nil)

			ctx, cancel := context.WithCancel(baseCtx)
			cancel()

			got, err := svc.Member(ctx, userID)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if got != nil {
				t.Fatalf("expected nil *MemberQuota, got %+v", got)
			}
			if db.queries.Load() != 0 || base.readBatchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
				t.Fatalf("expected 0 db/tx calls on canceled context, got queries=%d readBatch=%d withScope=%d",
					db.queries.Load(), base.readBatchCalls.Load(), base.withScopeCalls.Load())
			}
		})
	}
}

func TestQuotaServiceSetMember_WriteLockAuditUnaffected(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_set_member"
		adminID  = "usr_admin"
		targetID = "usr_target"
	)
	fixedNow := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	clk := &quotaSeqClock{times: []time.Time{fixedNow}}
	ctx := quotaAdminCtx(tenantID, adminID)

	db := sampleQuotaPMDB(tenantID, "prj_unused")
	st := &quotaPMBatchStore{quotaPMBaseStore: quotaPMBaseStore{db: db, enableTx: true}}
	svc := NewQuotaService(st, audit.NewRecorder(clk))

	updated := domain.Limits{
		Instances:        ptrInt64(9),
		RunningInstances: ptrInt64(5),
		CPUCores:         ptrInt64(16),
	}
	got, err := svc.SetMember(ctx, targetID, updated)
	if err != nil {
		t.Fatalf("SetMember: %v", err)
	}
	if st.readBatchCalls.Load() != 0 || st.withScopeTxCalls.Load() != 0 || st.withScopeCalls.Load() != 1 {
		t.Fatalf("SetMember must use WithScope only: readBatch=%d withScopeTx=%d withScope=%d",
			st.readBatchCalls.Load(), st.withScopeTxCalls.Load(), st.withScopeCalls.Load())
	}
	wantScope := store.Scope{TenantID: tenantID, UserID: adminID}
	if len(st.withScopeScopes) != 1 || st.withScopeScopes[0] != wantScope {
		t.Fatalf("SetMember scope = %+v, want [%+v]", st.withScopeScopes, wantScope)
	}
	wantOps := []string{
		"GetMembershipQuota",
		"LockTenantInstances",
		"GetMembershipQuota",
		"SetMembershipQuota",
		"InsertAuditLog",
		"GetMembershipQuota",
		"GetTenant",
		"GetPlan",
		"GetMembershipQuota",
		"InstanceUsage",
		"SnapshotUsage",
	}
	if !reflect.DeepEqual(db.ops, wantOps) {
		t.Fatalf("SetMember SQL sequence changed!\ngot:  %v\nwant: %v", db.ops, wantOps)
	}
	if !reflect.DeepEqual(db.lockTenantArgs, []string{tenantID}) {
		t.Fatalf("LockTenantInstances args = %v, want [%s]", db.lockTenantArgs, tenantID)
	}
	if !reflect.DeepEqual(db.auditActions, []string{"setMemberQuota"}) {
		t.Fatalf("auditActions = %v, want [setMemberQuota]", db.auditActions)
	}
	if !reflect.DeepEqual(got.Override, updated) {
		t.Fatalf("Override = %+v, want %+v", got.Override, updated)
	}
}

func TestQuotaServiceProject_StagedBatchFallbackAndLegacyParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "tnt_project_parity"
		projectID = "prj_core"
		userID    = "usr_proj_member"
	)
	ctx := quotaTenantRoleCtx(tenantID, userID, authz.Member, false)

	legacyDB := sampleQuotaPMDB(tenantID, projectID)
	legacyStore := &quotaPMFallbackStore{quotaPMBaseStore: quotaPMBaseStore{db: legacyDB}}
	legacySvc := NewQuotaService(legacyStore, nil)
	wantLegacy, err := legacySvc.projectQuota(ctx, projectID, nil)
	if err != nil {
		t.Fatalf("legacy projectQuota(ctx, projectID, nil): %v", err)
	}
	if legacyDB.queries.Load() != 6 {
		t.Fatalf("legacy queries = %d, want 6", legacyDB.queries.Load())
	}
	if legacyStore.rtts.Load() != 8 {
		t.Fatalf("legacy rtts = %d, want 8", legacyStore.rtts.Load())
	}

	wantDTO := &ScopeQuota{
		Limits: domain.Limits{
			Instances:        ptrInt64(12),
			RunningInstances: ptrInt64(6),
			CPUCores:         ptrInt64(24),
			MemoryGiB:        ptrInt64(64),
			StorageGiB:       ptrInt64(250),
			CustomImages:     ptrInt64(4),
		},
		Usage: domain.ScopeUsage{
			Instances:   3,
			Running:     2,
			CPUMillis:   4500,
			MemoryBytes: 8 << 30,
			DiskBytes:   (40 << 30) + (7 << 30),
		},
		CustomImages: 3,
	}
	if !reflect.DeepEqual(wantLegacy, wantDTO) {
		t.Fatalf("fixture sanity mismatch:\nlegacy=%+v\nwant=  %+v", wantLegacy, wantDTO)
	}

	var results []*ScopeQuota
	for _, mode := range quotaPMProjectStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := sampleQuotaPMDB(tenantID, projectID)
			st, base := mode.make(db)
			svc := NewQuotaService(st, nil)

			got, err := svc.Project(ctx, projectID)
			if err != nil {
				t.Fatalf("QuotaService.Project: %v", err)
			}
			assertProjectQuotaScope(t, base, tenantID, userID)

			if db.queries.Load() != 5 {
				t.Fatalf("queries = %d, want 5", db.queries.Load())
			}
			wantOps := []string{
				"GetProject",
				"GetProjectMemberRole",
				"InstanceUsage",
				"SnapshotUsage",
				"CountProjectCustomImages",
			}
			if !reflect.DeepEqual(db.ops, wantOps) {
				t.Fatalf("ops = %v, want %v", db.ops, wantOps)
			}
			if len(db.tenantArgs) != 0 {
				t.Fatalf("Project GET must not query tenant/plan, got tenantArgs=%v", db.tenantArgs)
			}
			if mode.enableTx {
				if base.sentBatches.Load() != 2 || base.directQueries.Load() != 0 {
					t.Fatalf("sentBatches=%d directQueries=%d, want 2/0", base.sentBatches.Load(), base.directQueries.Load())
				}
				if !reflect.DeepEqual(base.txBatchSizes, []int{2, 3}) {
					t.Fatalf("txBatchSizes = %v, want [2 3]", base.txBatchSizes)
				}
				wantBatchNames := [][]string{
					{"GetProject", "GetProjectMemberRole"},
					{"InstanceUsage", "SnapshotUsage", "CountProjectCustomImages"},
				}
				if !reflect.DeepEqual(base.txBatchQueryNames, wantBatchNames) {
					t.Fatalf("txBatchQueryNames = %v, want %v", base.txBatchQueryNames, wantBatchNames)
				}
				if base.rtts.Load() != 5 {
					t.Fatalf("rtts = %d, want 5 (BeginTx + set_config + 2 staged batches + Commit)", base.rtts.Load())
				}
			} else {
				if base.sentBatches.Load() != 0 || base.directQueries.Load() != 5 {
					t.Fatalf("fallback sentBatches=%d directQueries=%d, want 0/5", base.sentBatches.Load(), base.directQueries.Load())
				}
			}

			wantProjArgs := []sqlc.GetProjectParams{{TenantID: tenantID, ID: projectID}}
			if !reflect.DeepEqual(db.projectArgs, wantProjArgs) {
				t.Fatalf("GetProject args = %+v, want %+v", db.projectArgs, wantProjArgs)
			}
			wantRoleArgs := []sqlc.GetProjectMemberRoleParams{{TenantID: tenantID, ProjectID: projectID, UserID: userID}}
			if !reflect.DeepEqual(db.projectRoleArgs, wantRoleArgs) {
				t.Fatalf("GetProjectMemberRole args = %+v, want %+v", db.projectRoleArgs, wantRoleArgs)
			}
			wantInstArgs := []sqlc.InstanceUsageParams{{
				TenantID:      tenantID,
				ProjectID:     projectID,
				OwnerID:       "",
				CountedStates: QuotaCountedStates(),
				RunningStates: domain.RunningStates(),
			}}
			if !reflect.DeepEqual(db.instUsageArgs, wantInstArgs) {
				t.Fatalf("InstanceUsage args = %+v, want %+v", db.instUsageArgs, wantInstArgs)
			}
			wantSnapArgs := []sqlc.SnapshotUsageParams{{
				TenantID:  tenantID,
				ProjectID: projectID,
				OwnerID:   "",
			}}
			if !reflect.DeepEqual(db.snapUsageArgs, wantSnapArgs) {
				t.Fatalf("SnapshotUsage args = %+v, want %+v", db.snapUsageArgs, wantSnapArgs)
			}
			wantImgArgs := []sqlc.CountProjectCustomImagesParams{{TenantID: tenantID, ProjectID: projectID}}
			if !reflect.DeepEqual(db.countProjImgArgs, wantImgArgs) {
				t.Fatalf("CountProjectCustomImages args = %+v, want %+v", db.countProjImgArgs, wantImgArgs)
			}
			if !reflect.DeepEqual(got, wantLegacy) {
				t.Fatalf("Project() != legacy projectQuota(ctx, projectID, nil)\ngot:  %+v\nwant: %+v", got, wantLegacy)
			}
			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
	}
}

func TestQuotaServiceProject_AuthorizationMatrixAndZeroUsageOnDenied(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "tnt_proj_auth"
		projectID = "prj_secret"
		userID    = "usr_actor"
	)

	allowCases := []struct {
		name    string
		ctx     context.Context
		role    string
		roleErr error
	}{
		{
			name: "ProjectMember",
			ctx:  quotaTenantRoleCtx(tenantID, userID, authz.Member, false),
			role: authz.ProjectMember,
		},
		{
			name: "ProjectAdmin",
			ctx:  quotaTenantRoleCtx(tenantID, userID, authz.Member, false),
			role: authz.ProjectAdmin,
		},
		{
			name:    "TenantAdminWithMissingProjectRole",
			ctx:     quotaTenantRoleCtx(tenantID, userID, authz.TenantAdmin, false),
			roleErr: pgx.ErrNoRows,
		},
		{
			name:    "SuperAdminWithMissingProjectRole",
			ctx:     quotaTenantRoleCtx(tenantID, userID, "", true),
			roleErr: pgx.ErrNoRows,
		},
	}

	for _, mode := range quotaPMProjectStoreModes() {
		for _, tc := range allowCases {
			t.Run("Allow/"+mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaPMDB(tenantID, projectID)
				db.projectMemberRole = tc.role
				db.getProjectMemberRoleErr = tc.roleErr
				st, base := mode.make(db)
				svc := NewQuotaService(st, nil)

				got, err := svc.Project(tc.ctx, projectID)
				if err != nil {
					t.Fatalf("expected allowed project quota read, got err: %v", err)
				}
				if got == nil {
					t.Fatal("expected non-nil *ScopeQuota")
				}
				assertProjectQuotaScope(t, base, tenantID, userID)
				if db.queries.Load() != 5 {
					t.Fatalf("queries = %d, want 5", db.queries.Load())
				}
			})
		}
	}

	denyCases := []struct {
		name             string
		ctx              context.Context
		invalidOverrides bool
	}{
		{
			name: "NonMemberRegularMember",
			ctx:  quotaTenantRoleCtx(tenantID, userID, authz.Member, false),
		},
		{
			name: "NonMemberAuditor",
			ctx:  quotaTenantRoleCtx(tenantID, userID, authz.Auditor, false),
		},
		{
			name:             "NonMemberWithInvalidProjectOverridesStillGetsNotFound",
			ctx:              quotaTenantRoleCtx(tenantID, userID, authz.Member, false),
			invalidOverrides: true,
		},
	}

	for _, mode := range quotaPMProjectStoreModes() {
		for _, tc := range denyCases {
			t.Run("Deny/"+mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaPMDB(tenantID, projectID)
				db.getProjectMemberRoleErr = pgx.ErrNoRows
				if tc.invalidOverrides {
					db.project.QuotaOverrides = []byte(`{invalid`)
				}
				st, base := mode.make(db)
				svc := NewQuotaService(st, nil)

				got, err := svc.Project(tc.ctx, projectID)
				if err == nil {
					t.Fatalf("expected NotFound error, got %+v", got)
				}
				if got != nil {
					t.Fatalf("expected nil *ScopeQuota, got %+v", got)
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("code = %s, want %s (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
				}
				assertProjectQuotaScope(t, base, tenantID, userID)

				if len(db.instUsageArgs) != 0 || len(db.snapUsageArgs) != 0 || len(db.countProjImgArgs) != 0 {
					t.Fatalf("unauthorized caller executed Stage 2 usage queries! inst=%d snap=%d img=%d",
						len(db.instUsageArgs), len(db.snapUsageArgs), len(db.countProjImgArgs))
				}
				wantOps := []string{"GetProject", "GetProjectMemberRole"}
				if !reflect.DeepEqual(db.ops, wantOps) {
					t.Fatalf("ops = %v, want %v (no Stage 2 queries)", db.ops, wantOps)
				}
				if mode.enableTx && base.sentBatches.Load() != 1 {
					t.Fatalf("sentBatches = %d, want 1 (Stage 2 must not be sent)", base.sentBatches.Load())
				}
			})
		}
	}
}

func TestQuotaServiceProject_TenantAuthFailureSkipsStore(t *testing.T) {
	t.Parallel()

	for _, mode := range quotaPMProjectStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := sampleQuotaPMDB("tnt_missing", "prj_1")
			st, base := mode.make(db)
			svc := NewQuotaService(st, nil)

			got, err := svc.Project(context.Background(), "prj_1")
			if err == nil {
				t.Fatalf("expected error, got %+v", got)
			}
			if got != nil {
				t.Fatalf("expected nil *ScopeQuota, got %+v", got)
			}
			if strings.HasPrefix(err.Error(), "quota: ") {
				t.Fatalf("tenantAuth error should not be wrapped with 'quota: ', got %q", err.Error())
			}
			if db.queries.Load() != 0 || base.withScopeTxCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
				t.Fatalf("expected 0 db/store calls, got queries=%d withScopeTx=%d withScope=%d",
					db.queries.Load(), base.withScopeTxCalls.Load(), base.withScopeCalls.Load())
			}
		})
	}
}

func TestQuotaServiceProject_ErrorPrecedenceAndZeroUsageOnStage1Failure(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "tnt_proj_err"
		projectID = "prj_err"
		userID    = "usr_member"
	)
	memberCtx := quotaTenantRoleCtx(tenantID, userID, authz.Member, false)
	adminCtx := quotaTenantRoleCtx(tenantID, userID, authz.TenantAdmin, false)

	errProj := errors.New("get project failed")
	errRole := errors.New("get project member role failed")
	errInst := errors.New("instance usage failed")
	errSnap := errors.New("snapshot usage failed")
	errImg := errors.New("count project custom images failed")

	cases := []struct {
		name            string
		ctx             context.Context
		setup           func(db *quotaPMFakeDB)
		wantCode        errs.Code
		wantErr         error
		wantSub         string
		forbidErr       error
		forbidStage2    bool
		wantStage2Batch bool
	}{
		{
			name: "Stage1_MissingProject_ReturnsNotFound_NoStage2",
			ctx:  memberCtx,
			setup: func(db *quotaPMFakeDB) {
				db.getProjectErr = pgx.ErrNoRows
				db.getProjectMemberRoleErr = errRole
			},
			wantCode:     errs.CodeNotFound,
			wantSub:      "quota: ",
			forbidErr:    errRole,
			forbidStage2: true,
		},
		{
			name: "Stage1_GetProjectDBErr_PrecedesRoleErr_NoStage2",
			ctx:  memberCtx,
			setup: func(db *quotaPMFakeDB) {
				db.getProjectErr = errProj
				db.getProjectMemberRoleErr = errRole
			},
			wantErr:      errProj,
			wantSub:      "quota: ",
			forbidErr:    errRole,
			forbidStage2: true,
		},
		{
			name: "Stage1_GetProjectMemberRoleDBErr_Member_NoStage2",
			ctx:  memberCtx,
			setup: func(db *quotaPMFakeDB) {
				db.getProjectMemberRoleErr = errRole
			},
			wantErr:      errRole,
			wantSub:      "quota: ",
			forbidStage2: true,
		},
		{
			name: "Stage1_GetProjectMemberRoleDBErr_TenantAdmin_NoStage2",
			ctx:  adminCtx,
			setup: func(db *quotaPMFakeDB) {
				db.getProjectMemberRoleErr = errRole
			},
			wantErr:      errRole,
			wantSub:      "quota: ",
			forbidStage2: true,
		},
		{
			name: "Stage1_InvalidProjectOverrides_NoStage2",
			ctx:  memberCtx,
			setup: func(db *quotaPMFakeDB) {
				db.project.QuotaOverrides = []byte(`{invalid`)
				db.instanceUsageErr = errInst
			},
			wantSub:      "quota: ",
			forbidErr:    errInst,
			forbidStage2: true,
		},
		{
			name: "Stage2_InstanceUsage_PrecedesSnapshotAndImages",
			ctx:  memberCtx,
			setup: func(db *quotaPMFakeDB) {
				db.instanceUsageErr = errInst
				db.snapshotUsageErr = errSnap
				db.countProjectCustomImagesErr = errImg
			},
			wantErr:         errInst,
			wantSub:         "quota: ",
			forbidErr:       errSnap,
			wantStage2Batch: true,
		},
		{
			name: "Stage2_SnapshotUsage_PrecedesImages",
			ctx:  memberCtx,
			setup: func(db *quotaPMFakeDB) {
				db.snapshotUsageErr = errSnap
				db.countProjectCustomImagesErr = errImg
			},
			wantErr:         errSnap,
			wantSub:         "quota: ",
			forbidErr:       errImg,
			wantStage2Batch: true,
		},
		{
			name: "Stage2_CountProjectCustomImages",
			ctx:  memberCtx,
			setup: func(db *quotaPMFakeDB) {
				db.countProjectCustomImagesErr = errImg
			},
			wantErr:         errImg,
			wantSub:         "quota: ",
			wantStage2Batch: true,
		},
	}

	for _, mode := range quotaPMProjectStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleQuotaPMDB(tenantID, projectID)
				tc.setup(db)
				st, base := mode.make(db)
				svc := NewQuotaService(st, nil)

				got, err := svc.Project(tc.ctx, projectID)
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				if got != nil {
					t.Fatalf("expected nil *ScopeQuota, got %+v", got)
				}
				if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
					t.Fatalf("code = %s, want %s (err=%v)", errs.From(err).Code, tc.wantCode, err)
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
				assertProjectQuotaScope(t, base, tenantID, userID)

				if tc.forbidStage2 {
					if len(db.instUsageArgs) != 0 || len(db.snapUsageArgs) != 0 || len(db.countProjImgArgs) != 0 {
						t.Fatalf("expected ZERO Stage 2 usage queries, got inst=%d snap=%d img=%d",
							len(db.instUsageArgs), len(db.snapUsageArgs), len(db.countProjImgArgs))
					}
					if mode.enableTx && base.sentBatches.Load() != 1 {
						t.Fatalf("sentBatches = %d, want 1", base.sentBatches.Load())
					}
				}
				if tc.wantStage2Batch && mode.enableTx && base.sentBatches.Load() != 2 {
					t.Fatalf("sentBatches = %d, want 2", base.sentBatches.Load())
				}
			})
		}
	}
}

func TestQuotaServiceProject_ContextCanceled(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "tnt_proj_canceled"
		projectID = "prj_canceled"
		userID    = "usr_proj_canceled"
	)
	baseCtx := quotaTenantRoleCtx(tenantID, userID, authz.Member, false)

	for _, mode := range quotaPMProjectStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := sampleQuotaPMDB(tenantID, projectID)
			st, base := mode.make(db)
			svc := NewQuotaService(st, nil)

			ctx, cancel := context.WithCancel(baseCtx)
			cancel()

			got, err := svc.Project(ctx, projectID)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if got != nil {
				t.Fatalf("expected nil *ScopeQuota, got %+v", got)
			}
			if db.queries.Load() != 0 || base.withScopeTxCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
				t.Fatalf("expected 0 db/tx calls on canceled context, got queries=%d withScopeTx=%d withScope=%d",
					db.queries.Load(), base.withScopeTxCalls.Load(), base.withScopeCalls.Load())
			}
		})
	}
}

func TestQuotaServiceSetProject_WriteLockAuditUnaffected(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "tnt_set_project"
		projectID = "prj_write"
		adminID   = "usr_admin"
	)
	fixedNow := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	clk := &quotaSeqClock{times: []time.Time{fixedNow}}
	ctx := quotaAdminCtx(tenantID, adminID)

	db := sampleQuotaPMDB(tenantID, projectID)
	db.getProjectMemberRoleErr = pgx.ErrNoRows
	st := &quotaPMBatchStore{quotaPMBaseStore: quotaPMBaseStore{db: db, enableTx: true}}
	svc := NewQuotaService(st, audit.NewRecorder(clk))

	updated := domain.Limits{
		Instances:        ptrInt64(20),
		RunningInstances: ptrInt64(10),
		CPUCores:         ptrInt64(32),
		CustomImages:     ptrInt64(8),
	}
	got, err := svc.SetProject(ctx, projectID, updated)
	if err != nil {
		t.Fatalf("SetProject: %v", err)
	}
	if st.readBatchCalls.Load() != 0 || st.withScopeTxCalls.Load() != 0 || st.withScopeCalls.Load() != 1 {
		t.Fatalf("SetProject must use WithScope only: readBatch=%d withScopeTx=%d withScope=%d",
			st.readBatchCalls.Load(), st.withScopeTxCalls.Load(), st.withScopeCalls.Load())
	}
	wantScope := store.Scope{TenantID: tenantID, UserID: adminID}
	if len(st.withScopeScopes) != 1 || st.withScopeScopes[0] != wantScope {
		t.Fatalf("SetProject scope = %+v, want [%+v]", st.withScopeScopes, wantScope)
	}
	wantOps := []string{
		"GetProject",
		"LockTenantInstances",
		"GetProject",
		"SetProjectQuota",
		"InsertAuditLog",
		"GetProject",
		"GetProjectMemberRole",
		"GetProject",
		"InstanceUsage",
		"SnapshotUsage",
		"CountProjectCustomImages",
	}
	if !reflect.DeepEqual(db.ops, wantOps) {
		t.Fatalf("SetProject SQL sequence changed!\ngot:  %v\nwant: %v", db.ops, wantOps)
	}
	if !reflect.DeepEqual(db.lockTenantArgs, []string{tenantID}) {
		t.Fatalf("LockTenantInstances args = %v, want [%s]", db.lockTenantArgs, tenantID)
	}
	if !reflect.DeepEqual(db.auditActions, []string{"setProjectQuota"}) {
		t.Fatalf("auditActions = %v, want [setProjectQuota]", db.auditActions)
	}
	if !reflect.DeepEqual(got.Limits, updated) {
		t.Fatalf("Limits = %+v, want %+v", got.Limits, updated)
	}
}

func BenchmarkQuotaServiceMember(b *testing.B) {
	const (
		tenantID = "tnt_bench_member"
		userID   = "usr_bench_member"
	)
	ctx := quotaTenantRoleCtx(tenantID, userID, authz.Member, false)

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_WithScope_8RTTs", func(b *testing.B) {
				db := sampleQuotaPMDB(tenantID, "prj_unused")
				db.skipHistory = true
				st := &quotaPMFallbackStore{
					quotaPMBaseStore: quotaPMBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewQuotaService(st, nil)

				b.ResetTimer()
				for range b.N {
					if _, err := svc.memberQuota(ctx, userID, nil); err != nil {
						b.Fatalf("legacy memberQuota: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.readBatchCalls.Load())/float64(b.N), "read_batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
			})

			b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
				db := sampleQuotaPMDB(tenantID, "prj_unused")
				db.skipHistory = true
				st := &quotaPMBatchStore{
					quotaPMBaseStore: quotaPMBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewQuotaService(st, nil)

				b.ResetTimer()
				for range b.N {
					if _, err := svc.Member(ctx, userID); err != nil {
						b.Fatalf("QuotaService.Member: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.readBatchCalls.Load())/float64(b.N), "read_batch_calls/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
			})
		})
	}
}

func BenchmarkQuotaServiceProject(b *testing.B) {
	const (
		tenantID  = "tnt_bench_project"
		projectID = "prj_bench_project"
		userID    = "usr_bench_project"
	)
	ctx := quotaTenantRoleCtx(tenantID, userID, authz.Member, false)

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_WithScope_8RTTs", func(b *testing.B) {
				db := sampleQuotaPMDB(tenantID, projectID)
				db.skipHistory = true
				st := &quotaPMFallbackStore{
					quotaPMBaseStore: quotaPMBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewQuotaService(st, nil)

				b.ResetTimer()
				for range b.N {
					if _, err := svc.projectQuota(ctx, projectID, nil); err != nil {
						b.Fatalf("legacy projectQuota: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.sentBatches.Load())/float64(b.N), "batches/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
			})

			b.Run("After_WithScopeTx_StagedBatch_5RTTs", func(b *testing.B) {
				db := sampleQuotaPMDB(tenantID, projectID)
				db.skipHistory = true
				st := &quotaPMBatchStore{
					quotaPMBaseStore: quotaPMBaseStore{
						db:          db,
						enableTx:    true,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewQuotaService(st, nil)

				b.ResetTimer()
				for range b.N {
					if _, err := svc.Project(ctx, projectID); err != nil {
						b.Fatalf("QuotaService.Project: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.sentBatches.Load())/float64(b.N), "batches/op")
				b.ReportMetric(float64(st.withScopeTxCalls.Load())/float64(b.N), "with_scope_tx_calls/op")
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
			})
		})
	}
}
