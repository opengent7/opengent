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
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errTenantDomainReadBatchQueued = errors.New("test: sqlc query queued into tenant domain read batch")

type tenantDomainReadCapturedQuery struct {
	sql  string
	args []any
}

type tenantDomainReadCaptureDBTX struct {
	queries []tenantDomainReadCapturedQuery
}

func (c *tenantDomainReadCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, tenantDomainReadCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errTenantDomainReadBatchQueued
}

func (c *tenantDomainReadCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, tenantDomainReadCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errTenantDomainReadBatchQueued
}

func (c *tenantDomainReadCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, tenantDomainReadCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return tenantDomainReadCaptureRow{}
}

type tenantDomainReadCaptureRow struct{}

func (tenantDomainReadCaptureRow) Scan(_ ...any) error { return errTenantDomainReadBatchQueued }

type tenantDomainReadErrorRow struct{ err error }

func (r tenantDomainReadErrorRow) Scan(_ ...any) error { return r.err }

type tenantDomainReadReplayDBTX struct {
	db       *tenantDomainReadFakeDB
	captured []tenantDomainReadCapturedQuery
	used     int
}

func (r *tenantDomainReadReplayDBTX) nextCaptured() (tenantDomainReadCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return tenantDomainReadCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *tenantDomainReadReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *tenantDomainReadReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *tenantDomainReadReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return tenantDomainReadErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type tenantDomainReadCountingDBTX struct {
	db     *tenantDomainReadFakeDB
	onCall func()
}

func (c *tenantDomainReadCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *tenantDomainReadCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *tenantDomainReadCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

func scanTenantDomain(row sqlc.TenantDomain, dest []any) error {
	if len(dest) != 11 {
		return fmt.Errorf("tenant domain row: got %d scan dests, want 11", len(dest))
	}
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Domain
	*dest[3].(*string) = row.VerificationToken
	*dest[4].(*string) = row.Status
	*dest[5].(*pgtype.Timestamptz) = row.VerifiedAt
	*dest[6].(*bool) = row.AutoJoin
	*dest[7].(*bool) = row.RequireSso
	*dest[8].(*string) = row.CreatedBy
	*dest[9].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[10].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

type tenantDomainRow struct {
	row     sqlc.TenantDomain
	scanErr error
}

func (r tenantDomainRow) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanTenantDomain(r.row, dest)
}

type ssoRouteRow struct {
	row     sqlc.GetSSORouteRow
	scanErr error
}

func (r ssoRouteRow) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if len(dest) != 2 {
		return fmt.Errorf("sso route row: got %d scan dests, want 2", len(dest))
	}
	*dest[0].(*string) = r.row.TenantSlug
	*dest[1].(*bool) = r.row.RequireSso
	return nil
}

type tenantDomainRows struct {
	rows    []sqlc.TenantDomain
	idx     int
	rowsErr error
	scanErr error
}

func (*tenantDomainRows) Close()                                       {}
func (r *tenantDomainRows) Err() error                                 { return r.rowsErr }
func (*tenantDomainRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*tenantDomainRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*tenantDomainRows) RawValues() [][]byte                          { return nil }
func (*tenantDomainRows) Conn() *pgx.Conn                              { return nil }
func (*tenantDomainRows) TypeMap() *pgtype.Map                         { return nil }
func (*tenantDomainRows) Values() ([]any, error)                       { return nil, nil }
func (r *tenantDomainRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *tenantDomainRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanTenantDomain(r.rows[r.idx-1], dest)
}

type fakeSSORouteFixture struct {
	Domain       string
	TenantSlug   string
	RequireSso   bool
	SSOEnabled   bool
	TenantActive bool
}

type recordedTenantDomainAudit struct {
	Action       string
	ResourceType string
	ResourceID   string
}

type tenantDomainReadFakeDB struct {
	mu sync.Mutex

	domains   []sqlc.TenantDomain
	ssoRoutes []fakeSSORouteFixture

	getSSORouteErr  error
	listDomainsErr  error
	getDomainErr    error
	verifyDomainErr error
	insertAuditErr  error
	rowsErr         error
	scanErr         error
	skipHistory     bool

	queries            atomic.Int64
	getSSORouteParams  []sqlc.GetSSORouteParams
	listDomainsParams  []sqlc.ListTenantDomainsParams
	getDomainParams    []sqlc.GetTenantDomainParams
	verifyDomainParams []sqlc.VerifyTenantDomainParams
	auditRecords       []recordedTenantDomainAudit
}

func (db *tenantDomainReadFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.queries.Add(1)
	if strings.Contains(query, "-- name: InsertAuditLog :exec") || strings.Contains(query, "-- name: InsertAuditLogIdempotent :exec") {
		if len(args) != 13 {
			return pgconn.CommandTag{}, fmt.Errorf("InsertAuditLog: got %d args, want 13", len(args))
		}
		if db.insertAuditErr != nil {
			return pgconn.CommandTag{}, db.insertAuditErr
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.auditRecords = append(db.auditRecords, recordedTenantDomainAudit{
				Action:       args[7].(string),
				ResourceType: args[8].(string),
				ResourceID:   args[9].(string),
			})
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in tenant domain read test: %s", query)
}

func (db *tenantDomainReadFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	if strings.Contains(query, "-- name: ListTenantDomains :many") {
		if len(args) != 4 {
			return nil, fmt.Errorf("ListTenantDomains: got %d args, want 4", len(args))
		}
		params := sqlc.ListTenantDomainsParams{
			TenantID:       args[0].(string),
			AfterCreatedAt: args[1].(pgtype.Timestamptz),
			AfterID:        args[2].(pgtype.Text),
			PageLimit:      args[3].(int32),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.listDomainsParams = append(db.listDomainsParams, params)
			db.mu.Unlock()
		}
		if db.listDomainsErr != nil {
			return nil, db.listDomainsErr
		}
		filtered := make([]sqlc.TenantDomain, 0, len(db.domains))
		for _, d := range db.domains {
			if d.TenantID != params.TenantID {
				continue
			}
			if params.AfterCreatedAt.Valid {
				after := params.AfterCreatedAt.Time
				if d.CreatedAt.Time.Before(after) {
					continue
				}
				if d.CreatedAt.Time.Equal(after) && d.ID <= params.AfterID.String {
					continue
				}
			}
			filtered = append(filtered, d)
			if len(filtered) >= int(params.PageLimit) {
				break
			}
		}
		return &tenantDomainRows{
			rows:    filtered,
			rowsErr: db.rowsErr,
			scanErr: db.scanErr,
		}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (db *tenantDomainReadFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return tenantDomainReadErrorRow{err: err}
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetSSORoute :one"):
		if len(args) != 2 {
			return tenantDomainReadErrorRow{err: fmt.Errorf("GetSSORoute: got %d args, want 2", len(args))}
		}
		params := sqlc.GetSSORouteParams{
			Domain:       args[0].(string),
			RequiredOnly: args[1].(bool),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.getSSORouteParams = append(db.getSSORouteParams, params)
			db.mu.Unlock()
		}
		if db.getSSORouteErr != nil {
			return tenantDomainReadErrorRow{err: db.getSSORouteErr}
		}
		for _, r := range db.ssoRoutes {
			if strings.ToLower(r.Domain) != params.Domain {
				continue
			}
			if (params.RequiredOnly && r.RequireSso) || (!params.RequiredOnly && r.SSOEnabled && r.TenantActive) {
				return ssoRouteRow{
					row:     sqlc.GetSSORouteRow{TenantSlug: r.TenantSlug, RequireSso: r.RequireSso},
					scanErr: db.scanErr,
				}
			}
		}
		return tenantDomainReadErrorRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: GetTenantDomain :one"):
		if len(args) != 2 {
			return tenantDomainReadErrorRow{err: fmt.Errorf("GetTenantDomain: got %d args, want 2", len(args))}
		}
		params := sqlc.GetTenantDomainParams{
			TenantID: args[0].(string),
			ID:       args[1].(string),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.getDomainParams = append(db.getDomainParams, params)
			db.mu.Unlock()
		}
		if db.getDomainErr != nil {
			return tenantDomainReadErrorRow{err: db.getDomainErr}
		}
		db.mu.Lock()
		defer db.mu.Unlock()
		for _, d := range db.domains {
			if d.TenantID == params.TenantID && d.ID == params.ID {
				return tenantDomainRow{row: d, scanErr: db.scanErr}
			}
		}
		return tenantDomainReadErrorRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: VerifyTenantDomain :one"):
		if len(args) != 3 {
			return tenantDomainReadErrorRow{err: fmt.Errorf("VerifyTenantDomain: got %d args, want 3", len(args))}
		}
		params := sqlc.VerifyTenantDomainParams{
			TenantID:   args[0].(string),
			ID:         args[1].(string),
			VerifiedAt: args[2].(pgtype.Timestamptz),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.verifyDomainParams = append(db.verifyDomainParams, params)
			db.mu.Unlock()
		}
		if db.verifyDomainErr != nil {
			return tenantDomainReadErrorRow{err: db.verifyDomainErr}
		}
		db.mu.Lock()
		defer db.mu.Unlock()
		for i := range db.domains {
			if db.domains[i].TenantID == params.TenantID && db.domains[i].ID == params.ID {
				db.domains[i].Status = "verified"
				if !db.domains[i].VerifiedAt.Valid {
					db.domains[i].VerifiedAt = params.VerifiedAt
				}
				db.domains[i].UpdatedAt = params.VerifiedAt
				return tenantDomainRow{row: db.domains[i], scanErr: db.scanErr}
			}
		}
		return tenantDomainReadErrorRow{err: pgx.ErrNoRows}

	default:
		return tenantDomainReadErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type tenantDomainReadBaseStore struct {
	db          *tenantDomainReadFakeDB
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

func (s *tenantDomainReadBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *tenantDomainReadBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *tenantDomainReadBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *tenantDomainReadBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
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
	err := fn(sqlc.New(&tenantDomainReadCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *tenantDomainReadBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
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

type tenantDomainReadFallbackStore struct {
	tenantDomainReadBaseStore
}

type tenantDomainReadBatchStore struct {
	tenantDomainReadBaseStore
}

func (s *tenantDomainReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &tenantDomainReadCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errTenantDomainReadBatchQueued) {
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

	repDB := &tenantDomainReadReplayDBTX{db: s.db, captured: capDB.queries}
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

type tenantDomainReadStoreMode struct {
	name      string
	usesBatch bool
	wantRTTs  int64
	make      func(db *tenantDomainReadFakeDB) (Store, *tenantDomainReadBaseStore)
}

func tenantDomainReadStoreModes() []tenantDomainReadStoreMode {
	return []tenantDomainReadStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			wantRTTs:  1,
			make: func(db *tenantDomainReadFakeDB) (Store, *tenantDomainReadBaseStore) {
				st := &tenantDomainReadBatchStore{tenantDomainReadBaseStore: tenantDomainReadBaseStore{db: db}}
				return st, &st.tenantDomainReadBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			wantRTTs:  3,
			make: func(db *tenantDomainReadFakeDB) (Store, *tenantDomainReadBaseStore) {
				st := &tenantDomainReadFallbackStore{tenantDomainReadBaseStore: tenantDomainReadBaseStore{db: db}}
				return st, &st.tenantDomainReadBaseStore
			},
		},
	}
}

type tenantDomainFixedClock struct{ now time.Time }

func (c tenantDomainFixedClock) Now() time.Time { return c.now }

type fakeTXTResolver struct {
	mu      sync.Mutex
	calls   atomic.Int64
	names   []string
	records []string
	err     error
}

func (r *fakeTXTResolver) LookupTXT(_ context.Context, name string) ([]string, error) {
	r.calls.Add(1)
	r.mu.Lock()
	r.names = append(r.names, name)
	r.mu.Unlock()
	return r.records, r.err
}

func tenantDomainCtx(tenantID, userID, role string, superAdmin bool, tokenID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
		TokenID:      tokenID,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     "active",
		Role:       role,
		SuperAdmin: superAdmin,
	})
}

func assertSingleReadScope(t *testing.T, base *tenantDomainReadBaseStore, mode tenantDomainReadStoreMode, wantScope store.Scope) {
	t.Helper()
	if mode.usesBatch {
		if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
			t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
		}
		if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
			t.Fatalf("batchScopes=%+v, want [%+v]", base.batchScopes, wantScope)
		}
		if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 1 {
			t.Fatalf("batchStepCounts=%v, want [1]", base.batchStepCounts)
		}
		return
	}
	if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
		t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
	}
	if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
		t.Fatalf("withScopeScopes=%+v, want [%+v]", base.withScopeScopes, wantScope)
	}
}

func sampleTenantDomains(tenantID string) []sqlc.TenantDomain {
	t1 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	return []sqlc.TenantDomain{
		{
			ID:                "tdm_1",
			TenantID:          tenantID,
			Domain:            "acme.com",
			VerificationToken: "tok_verify_1",
			Status:            "verified",
			VerifiedAt:        pgtype.Timestamptz{Time: t1.Add(5 * time.Minute), Valid: true},
			AutoJoin:          true,
			RequireSso:        true,
			CreatedBy:         "usr_admin_1",
			CreatedAt:         pgtype.Timestamptz{Time: t1, Valid: true},
			UpdatedAt:         pgtype.Timestamptz{Time: t1.Add(10 * time.Minute), Valid: true},
		},
		{
			ID:                "tdm_2",
			TenantID:          tenantID,
			Domain:            "beta.acme.com",
			VerificationToken: "tok_verify_2",
			Status:            "pending",
			AutoJoin:          false,
			RequireSso:        false,
			CreatedBy:         "usr_admin_1",
			CreatedAt:         pgtype.Timestamptz{Time: t2, Valid: true},
			UpdatedAt:         pgtype.Timestamptz{Time: t2, Valid: true},
		},
		{
			ID:                "tdm_3",
			TenantID:          tenantID,
			Domain:            "gamma.acme.com",
			VerificationToken: "tok_verify_3",
			Status:            "pending",
			AutoJoin:          false,
			RequireSso:        false,
			CreatedBy:         "usr_admin_2",
			CreatedAt:         pgtype.Timestamptz{Time: t3, Valid: true},
			UpdatedAt:         pgtype.Timestamptz{Time: t3, Valid: true},
		},
		{
			ID:                "tdm_other",
			TenantID:          "tnt_other",
			Domain:            "other.example.com",
			VerificationToken: "tok_other",
			Status:            "verified",
			VerifiedAt:        pgtype.Timestamptz{Time: t1, Valid: true},
			AutoJoin:          true,
			RequireSso:        false,
			CreatedBy:         "usr_other",
			CreatedAt:         pgtype.Timestamptz{Time: t1, Valid: true},
			UpdatedAt:         pgtype.Timestamptz{Time: t1, Valid: true},
		},
	}
}

func sampleSSORoutes() []fakeSSORouteFixture {
	return []fakeSSORouteFixture{
		{
			Domain:       "acme.com",
			TenantSlug:   "acme",
			RequireSso:   true,
			SSOEnabled:   true,
			TenantActive: true,
		},
		{
			Domain:       "optional.example.com",
			TenantSlug:   "optional-co",
			RequireSso:   false,
			SSOEnabled:   true,
			TenantActive: true,
		},
		{
			Domain:       "locked-disabled.example.com",
			TenantSlug:   "locked-co",
			RequireSso:   true,
			SSOEnabled:   false,
			TenantActive: true,
		},
	}
}

func TestSSORouteLookupReadBatchParity(t *testing.T) {
	t.Parallel()

	t.Run("invalid_email_short_circuits_before_db", func(t *testing.T) {
		t.Parallel()
		invalidEmails := []string{
			"",
			"not-an-email",
			"user@",
			"@acme.com",
			"user@co.uk",
			"user@github.io",
			"user@a_b.example",
			"user@a@acme.com",
			"user name@acme.com",
			"user@localhost",
		}
		for _, email := range invalidEmails {
			t.Run(fmt.Sprintf("%q", email), func(t *testing.T) {
				t.Parallel()
				for _, mode := range tenantDomainReadStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := &tenantDomainReadFakeDB{
							ssoRoutes:      sampleSSORoutes(),
							getSSORouteErr: errors.New("db should not be called"),
						}
						st, base := mode.make(db)

						got, err := lookupSSORoute(context.Background(), st, email, false)
						if !errors.Is(err, pgx.ErrNoRows) {
							t.Fatalf("err = %v, want pgx.ErrNoRows", err)
						}
						if got != (sqlc.GetSSORouteRow{}) {
							t.Fatalf("got = %+v, want zero value", got)
						}
						if db.queries.Load() != 0 {
							t.Fatalf("queries = %d, want 0", db.queries.Load())
						}
						if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 0 {
							t.Fatalf("expected 0 store calls/RTTs, got batch=%d withScope=%d rtts=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
						}
					})
				}
			})
		}
	})

	routeCases := []struct {
		name         string
		email        string
		requiredOnly bool
		wantDomain   string
		wantRow      sqlc.GetSSORouteRow
		wantNotFound bool
	}{
		{
			name:         "required_sso_found_when_requiredOnly_false",
			email:        " Alice@ACME.COM. ",
			requiredOnly: false,
			wantDomain:   "acme.com",
			wantRow:      sqlc.GetSSORouteRow{TenantSlug: "acme", RequireSso: true},
		},
		{
			name:         "required_sso_found_when_requiredOnly_true",
			email:        "alice@acme.com",
			requiredOnly: true,
			wantDomain:   "acme.com",
			wantRow:      sqlc.GetSSORouteRow{TenantSlug: "acme", RequireSso: true},
		},
		{
			name:         "optional_sso_found_when_requiredOnly_false",
			email:        "bob@optional.example.com",
			requiredOnly: false,
			wantDomain:   "optional.example.com",
			wantRow:      sqlc.GetSSORouteRow{TenantSlug: "optional-co", RequireSso: false},
		},
		{
			name:         "optional_sso_not_found_when_requiredOnly_true",
			email:        "bob@optional.example.com",
			requiredOnly: true,
			wantDomain:   "optional.example.com",
			wantNotFound: true,
		},
		{
			name:         "required_only_ignores_sso_enabled_flag",
			email:        "carol@locked-disabled.example.com",
			requiredOnly: true,
			wantDomain:   "locked-disabled.example.com",
			wantRow:      sqlc.GetSSORouteRow{TenantSlug: "locked-co", RequireSso: true},
		},
		{
			name:         "requiredOnly_false_requires_sso_enabled",
			email:        "carol@locked-disabled.example.com",
			requiredOnly: false,
			wantDomain:   "locked-disabled.example.com",
			wantNotFound: true,
		},
		{
			name:         "missing_domain_returns_raw_ErrNoRows",
			email:        "dave@missing.example.com",
			requiredOnly: false,
			wantDomain:   "missing.example.com",
			wantNotFound: true,
		},
	}

	for _, tc := range routeCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			type outcome struct {
				row sqlc.GetSSORouteRow
				err string
			}
			var results []outcome

			for _, mode := range tenantDomainReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &tenantDomainReadFakeDB{ssoRoutes: sampleSSORoutes()}
					st, base := mode.make(db)

					got, err := lookupSSORoute(context.Background(), st, tc.email, tc.requiredOnly)
					if tc.wantNotFound {
						if !errors.Is(err, pgx.ErrNoRows) {
							t.Fatalf("err = %v, want raw pgx.ErrNoRows", err)
						}
						var appErr *errs.Error
						if errors.As(err, &appErr) {
							t.Fatalf("expected raw pgx.ErrNoRows, not wrapped *errs.Error: %v", err)
						}
						if got != (sqlc.GetSSORouteRow{}) {
							t.Fatalf("got = %+v, want zero value", got)
						}
						// Fallback WithScope rolls back on error (BEGIN + query = 2 RTTs); batch executes in 1 RTT.
						wantRTTs := int64(2)
						if mode.usesBatch {
							wantRTTs = 1
						}
						if base.rtts.Load() != wantRTTs {
							t.Fatalf("rtts = %d, want %d", base.rtts.Load(), wantRTTs)
						}
					} else {
						if err != nil {
							t.Fatalf("unexpected error: %v", err)
						}
						if got != tc.wantRow {
							t.Fatalf("got = %+v, want %+v", got, tc.wantRow)
						}
						if base.rtts.Load() != mode.wantRTTs {
							t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
						}
					}

					assertSingleReadScope(t, base, mode, store.Scope{Platform: true, ReadOnly: true})
					if db.queries.Load() != 1 {
						t.Fatalf("queries = %d, want 1", db.queries.Load())
					}
					wantParams := []sqlc.GetSSORouteParams{{Domain: tc.wantDomain, RequiredOnly: tc.requiredOnly}}
					if !reflect.DeepEqual(db.getSSORouteParams, wantParams) {
						t.Fatalf("getSSORouteParams = %+v, want %+v", db.getSSORouteParams, wantParams)
					}

					errStr := ""
					if err != nil {
						errStr = err.Error()
					}
					results = append(results, outcome{row: got, err: errStr})
				})
			}

			if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}

	t.Run("db_error_and_scan_error_parity", func(t *testing.T) {
		t.Parallel()
		dbErr := errors.New("pg: connection reset")
		scanErr := errors.New("pg: corrupt column")

		cases := []struct {
			name    string
			db      func() *tenantDomainReadFakeDB
			wantErr error
		}{
			{
				name:    "query_error",
				db:      func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{getSSORouteErr: dbErr} },
				wantErr: dbErr,
			},
			{
				name: "scan_error",
				db: func() *tenantDomainReadFakeDB {
					return &tenantDomainReadFakeDB{ssoRoutes: sampleSSORoutes(), scanErr: scanErr}
				},
				wantErr: scanErr,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range tenantDomainReadStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := tc.db()
						st, base := mode.make(db)

						got, err := lookupSSORoute(context.Background(), st, "alice@acme.com", false)
						if !errors.Is(err, tc.wantErr) {
							t.Fatalf("err = %v, want %v", err, tc.wantErr)
						}
						if errors.Is(err, errTenantDomainReadBatchQueued) {
							t.Fatalf("capture sentinel leaked: %v", err)
						}
						if got != (sqlc.GetSSORouteRow{}) {
							t.Fatalf("got = %+v, want zero value on error", got)
						}
						assertSingleReadScope(t, base, mode, store.Scope{Platform: true, ReadOnly: true})
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("batch vs fallback error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})

	t.Run("context_canceled_before_db", func(t *testing.T) {
		t.Parallel()
		var errMsgs []string
		for _, mode := range tenantDomainReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &tenantDomainReadFakeDB{ssoRoutes: sampleSSORoutes()}
				st, base := mode.make(db)
				ctx, cancel := context.WithCancel(context.Background())
				cancel()

				got, err := lookupSSORoute(ctx, st, "alice@acme.com", false)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want context.Canceled", err)
				}
				if got != (sqlc.GetSSORouteRow{}) {
					t.Fatalf("got = %+v, want zero value", got)
				}
				if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("expected 0 DB/store calls on canceled ctx, got queries=%d batch=%d withScope=%d",
						db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				errMsgs = append(errMsgs, err.Error())
			})
		}
		if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
			t.Fatalf("batch vs fallback canceled error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
		}
	})
}

func TestTenantDomainListReadBatchParity(t *testing.T) {
	t.Parallel()
	const (
		tenantID = "tnt_domain_list"
		userID   = "usr_domain_admin"
	)

	t.Run("happy_path_paginated_two_pages", func(t *testing.T) {
		t.Parallel()
		type outcome struct {
			page1 *TenantDomainPage
			page2 *TenantDomainPage
		}
		var results []outcome

		for _, mode := range tenantDomainReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &tenantDomainReadFakeDB{domains: sampleTenantDomains(tenantID)}
				st, base := mode.make(db)
				svc := NewTenantDomainService(st, nil, tenantDomainFixedClock{now: time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)})
				ctx := tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")

				p1, err := svc.List(ctx, 2, "")
				if err != nil {
					t.Fatalf("List page 1 failed: %v", err)
				}
				if len(p1.Items) != 2 {
					t.Fatalf("page 1 len = %d, want 2", len(p1.Items))
				}
				if p1.Items[0].ID != "tdm_1" || p1.Items[1].ID != "tdm_2" {
					t.Fatalf("page 1 IDs = [%s, %s], want [tdm_1, tdm_2]", p1.Items[0].ID, p1.Items[1].ID)
				}
				if p1.Items[0].TXTRecordName != "_opengent-verification.acme.com" ||
					p1.Items[0].TXTRecordValue != "opengent-verification=tok_verify_1" {
					t.Fatalf("unexpected TXT metadata on item 0: %+v", p1.Items[0])
				}
				if p1.NextPageToken == "" {
					t.Fatalf("expected non-empty NextPageToken on page 1")
				}
				assertSingleReadScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true})
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("page 1 rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}

				p2, err := svc.List(ctx, 2, p1.NextPageToken)
				if err != nil {
					t.Fatalf("List page 2 failed: %v", err)
				}
				if len(p2.Items) != 1 || p2.Items[0].ID != "tdm_3" || p2.NextPageToken != "" {
					t.Fatalf("unexpected page 2: %+v", p2)
				}
				if base.rtts.Load() != 2*mode.wantRTTs {
					t.Fatalf("total rtts = %d, want %d", base.rtts.Load(), 2*mode.wantRTTs)
				}
				if len(db.listDomainsParams) != 2 {
					t.Fatalf("len(listDomainsParams) = %d, want 2", len(db.listDomainsParams))
				}
				if db.listDomainsParams[0].PageLimit != 3 || db.listDomainsParams[0].AfterCreatedAt.Valid {
					t.Fatalf("unexpected page 1 params: %+v", db.listDomainsParams[0])
				}
				if !db.listDomainsParams[1].AfterCreatedAt.Valid || db.listDomainsParams[1].AfterID.String != "tdm_2" || db.listDomainsParams[1].PageLimit != 3 {
					t.Fatalf("unexpected page 2 params: %+v", db.listDomainsParams[1])
				}

				results = append(results, outcome{page1: p1, page2: p2})
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback paginated list mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
		}
	})

	t.Run("empty_list", func(t *testing.T) {
		t.Parallel()
		var results []*TenantDomainPage
		for _, mode := range tenantDomainReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &tenantDomainReadFakeDB{domains: sampleTenantDomains("tnt_different")}
				st, base := mode.make(db)
				svc := NewTenantDomainService(st, nil, tenantDomainFixedClock{now: time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)})
				ctx := tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")

				got, err := svc.List(ctx, 20, "")
				if err != nil {
					t.Fatalf("List empty failed: %v", err)
				}
				if got == nil || got.Items == nil || len(got.Items) != 0 || got.NextPageToken != "" {
					t.Fatalf("unexpected empty page: %+v", got)
				}
				assertSingleReadScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true})
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback empty list mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("error_precedence_auth_vs_pagination_vs_db", func(t *testing.T) {
		t.Parallel()
		dbErr := errors.New("pg: list domains unavailable")
		badTimestampToken := pagination.Encode(pagination.Cursor{CreatedAt: "not-a-timestamp", ID: "tdm_1"})

		cases := []struct {
			name             string
			ctx              func() context.Context
			pageToken        string
			db               func() *tenantDomainReadFakeDB
			wantCode         errs.Code
			wantErrIs        error
			wantErrSubstr    string
			wantField        string
			wantQueries      int64
			wantStoreTouched bool
		}{
			{
				name:          "missing_context_scope_beats_invalid_pagination_and_db_error",
				ctx:           context.Background,
				pageToken:     "!!!invalid-base64!!!",
				db:            func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{listDomainsErr: dbErr} },
				wantErrSubstr: "tenant scope missing from context",
			},
			{
				name: "missing_tenant_scope_beats_invalid_pagination_and_db_error",
				ctx: func() context.Context {
					return auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
				},
				pageToken:     "!!!invalid-base64!!!",
				db:            func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{listDomainsErr: dbErr} },
				wantErrSubstr: "tenant scope missing from context",
			},
			{
				name: "non_admin_member_beats_invalid_pagination_and_db_error",
				ctx: func() context.Context {
					return tenantDomainCtx(tenantID, userID, authz.Member, false, "")
				},
				pageToken: "!!!invalid-base64!!!",
				db:        func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{listDomainsErr: dbErr} },
				wantCode:  errs.CodePermissionDenied,
			},
			{
				name: "invalid_base64_page_token_beats_db_error_with_zero_db_calls",
				ctx: func() context.Context {
					return tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				},
				pageToken: "!!!invalid-base64!!!",
				db:        func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{listDomainsErr: dbErr} },
				wantCode:  errs.CodeInvalidArgument,
				wantField: "page_token",
			},
			{
				name: "invalid_cursor_timestamp_beats_db_error_with_zero_db_calls",
				ctx: func() context.Context {
					return tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				},
				pageToken: badTimestampToken,
				db:        func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{listDomainsErr: dbErr} },
				wantCode:  errs.CodeInvalidArgument,
			},
			{
				name: "valid_auth_and_pagination_surfaces_db_query_error",
				ctx: func() context.Context {
					return tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				},
				pageToken:        "",
				db:               func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{listDomainsErr: dbErr} },
				wantErrIs:        dbErr,
				wantQueries:      1,
				wantStoreTouched: true,
			},
			{
				name: "valid_auth_and_pagination_surfaces_scan_error",
				ctx: func() context.Context {
					return tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				},
				pageToken: "",
				db: func() *tenantDomainReadFakeDB {
					return &tenantDomainReadFakeDB{domains: sampleTenantDomains(tenantID), scanErr: dbErr}
				},
				wantErrIs:        dbErr,
				wantQueries:      1,
				wantStoreTouched: true,
			},
			{
				name: "valid_auth_and_pagination_surfaces_rows_err",
				ctx: func() context.Context {
					return tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				},
				pageToken: "",
				db: func() *tenantDomainReadFakeDB {
					return &tenantDomainReadFakeDB{domains: sampleTenantDomains(tenantID), rowsErr: dbErr}
				},
				wantErrIs:        dbErr,
				wantQueries:      1,
				wantStoreTouched: true,
			},
			{
				name: "pg_unique_violation_maps_to_conflict",
				ctx: func() context.Context {
					return tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				},
				pageToken: "",
				db: func() *tenantDomainReadFakeDB {
					return &tenantDomainReadFakeDB{listDomainsErr: &pgconn.PgError{Code: "23505"}}
				},
				wantCode:         errs.CodeConflict,
				wantQueries:      1,
				wantStoreTouched: true,
			},
			{
				name: "context_canceled_before_db",
				ctx: func() context.Context {
					ctx, cancel := context.WithCancel(tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, ""))
					cancel()
					return ctx
				},
				pageToken: "",
				db:        func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{domains: sampleTenantDomains(tenantID)} },
				wantErrIs: context.Canceled,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				type errOutcome struct {
					code errs.Code
					msg  string
				}
				var results []errOutcome

				for _, mode := range tenantDomainReadStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := tc.db()
						st, base := mode.make(db)
						svc := NewTenantDomainService(st, nil, tenantDomainFixedClock{now: time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)})

						got, err := svc.List(tc.ctx(), 20, tc.pageToken)
						if err == nil {
							t.Fatalf("expected error, got page=%+v", got)
						}
						if errors.Is(err, errTenantDomainReadBatchQueued) {
							t.Fatalf("capture sentinel leaked: %v", err)
						}
						if got == nil || len(got.Items) != 0 || got.NextPageToken != "" {
							t.Fatalf("expected zero page on error, got %+v", got)
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
							t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErrIs)
						}
						if tc.wantErrSubstr != "" && !strings.Contains(err.Error(), tc.wantErrSubstr) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrSubstr)
						}
						if tc.wantField != "" {
							var appErr *errs.Error
							if !errors.As(err, &appErr) || appErr.Details["field"] != tc.wantField {
								t.Fatalf("expected error details field=%q, got %+v", tc.wantField, err)
							}
						}
						if db.queries.Load() != tc.wantQueries {
							t.Fatalf("queries = %d, want %d", db.queries.Load(), tc.wantQueries)
						}
						if tc.wantStoreTouched {
							assertSingleReadScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true})
						} else if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("expected 0 store calls, got batch=%d withScope=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load())
						}

						results = append(results, errOutcome{code: errs.From(err).Code, msg: err.Error()})
					})
				}

				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback error mismatch: batch=%+v fallback=%+v", results[0], results[1])
				}
			})
		}
	})
}

func TestTenantDomainVerifyReadBatchParity(t *testing.T) {
	t.Parallel()
	const (
		tenantID = "tnt_domain_verify"
		userID   = "usr_domain_admin"
	)
	fixedNow := time.Date(2026, 12, 26, 16, 30, 0, 0, time.UTC)

	t.Run("happy_path_phase1_batch_dns_once_phase2_writable", func(t *testing.T) {
		t.Parallel()
		var results []TenantDomainView

		for _, mode := range tenantDomainReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &tenantDomainReadFakeDB{domains: sampleTenantDomains(tenantID)}
				st, base := mode.make(db)
				clk := tenantDomainFixedClock{now: fixedNow}
				svc := NewTenantDomainService(st, audit.NewRecorder(clk), clk)
				resolver := &fakeTXTResolver{records: []string{"other-record", "opengent-verification=tok_verify_2"}}
				svc.SetTXTResolver(resolver)

				ctx := tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				got, err := svc.Verify(ctx, "tdm_2")
				if err != nil {
					t.Fatalf("Verify failed: %v", err)
				}
				if got.ID != "tdm_2" || got.Status != "verified" || got.VerifiedAt == nil || !got.VerifiedAt.Equal(fixedNow) {
					t.Fatalf("unexpected verified view: %+v", got)
				}

				// DNS lookup MUST run strictly once, outside capture/replay and outside any DB tx/batch.
				if resolver.calls.Load() != 1 {
					t.Fatalf("DNS LookupTXT calls = %d, want 1", resolver.calls.Load())
				}
				wantDNSNames := []string{"_opengent-verification.beta.acme.com"}
				if !reflect.DeepEqual(resolver.names, wantDNSNames) {
					t.Fatalf("DNS queried names = %v, want %v", resolver.names, wantDNSNames)
				}

				// Verify Phase 1 read scope (ReadOnly: true) vs Phase 2 write scope (ReadOnly: false).
				wantReadScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}
				wantWriteScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: false}
				if mode.usesBatch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 1 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/1", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantReadScope}) {
						t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantReadScope)
					}
					if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{wantWriteScope}) {
						t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantWriteScope)
					}
					// Phase 1 batch (1 RTT) + Phase 2 writable tx (BEGIN + VerifyTenantDomain + InsertAuditLog + COMMIT = 4 RTTs) = 5 RTTs.
					if base.rtts.Load() != 5 {
						t.Fatalf("rtts = %d, want 5 (1 batch + 4 write tx)", base.rtts.Load())
					}
				} else {
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 2 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 0/2", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{wantReadScope, wantWriteScope}) {
						t.Fatalf("withScopeScopes = %+v, want [%+v, %+v]", base.withScopeScopes, wantReadScope, wantWriteScope)
					}
					// Phase 1 fallback (3 RTTs) + Phase 2 writable tx (4 RTTs) = 7 RTTs.
					if base.rtts.Load() != 7 {
						t.Fatalf("rtts = %d, want 7 (3 fallback read + 4 write tx)", base.rtts.Load())
					}
				}

				// Verify SQL queries & audit record.
				wantGet := []sqlc.GetTenantDomainParams{{TenantID: tenantID, ID: "tdm_2"}}
				if !reflect.DeepEqual(db.getDomainParams, wantGet) {
					t.Fatalf("getDomainParams = %+v, want %+v", db.getDomainParams, wantGet)
				}
				if len(db.verifyDomainParams) != 1 || db.verifyDomainParams[0].ID != "tdm_2" || db.verifyDomainParams[0].TenantID != tenantID {
					t.Fatalf("verifyDomainParams = %+v, want 1 entry for tdm_2", db.verifyDomainParams)
				}
				wantAudit := []recordedTenantDomainAudit{{Action: "verifyTenantDomain", ResourceType: "tenant_domain", ResourceID: "tdm_2"}}
				if !reflect.DeepEqual(db.auditRecords, wantAudit) {
					t.Fatalf("auditRecords = %+v, want %+v", db.auditRecords, wantAudit)
				}

				results = append(results, got)
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback Verify mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("already_verified_skips_dns_and_runs_phase2_writable", func(t *testing.T) {
		t.Parallel()
		var results []TenantDomainView
		for _, mode := range tenantDomainReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &tenantDomainReadFakeDB{domains: sampleTenantDomains(tenantID)}
				st, base := mode.make(db)
				clk := tenantDomainFixedClock{now: fixedNow}
				svc := NewTenantDomainService(st, audit.NewRecorder(clk), clk)
				resolver := &fakeTXTResolver{err: errors.New("DNS should not be called for already verified domain")}
				svc.SetTXTResolver(resolver)

				ctx := tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				got, err := svc.Verify(ctx, "tdm_1")
				if err != nil {
					t.Fatalf("Verify already verified failed: %v", err)
				}
				if resolver.calls.Load() != 0 {
					t.Fatalf("DNS calls = %d, want 0", resolver.calls.Load())
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 1 || base.withScopeScopes[0].ReadOnly {
						t.Fatalf("expected 1 read batch + 1 writable withScope, got batch=%d withScope=%d scopes=%+v",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.withScopeScopes)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback already-verified mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("not_found_short_circuits_before_dns_and_phase2", func(t *testing.T) {
		t.Parallel()
		type errOutcome struct {
			code errs.Code
			msg  string
		}
		var results []errOutcome

		for _, mode := range tenantDomainReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &tenantDomainReadFakeDB{domains: sampleTenantDomains(tenantID)}
				st, base := mode.make(db)
				clk := tenantDomainFixedClock{now: fixedNow}
				svc := NewTenantDomainService(st, audit.NewRecorder(clk), clk)
				resolver := &fakeTXTResolver{err: errors.New("DNS should not be called")}
				svc.SetTXTResolver(resolver)

				ctx := tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				got, err := svc.Verify(ctx, "tdm_missing")
				if err == nil {
					t.Fatalf("expected NotFound error, got %+v", got)
				}
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
				}
				if got != (TenantDomainView{}) {
					t.Fatalf("expected zero view on NotFound, got %+v", got)
				}
				if resolver.calls.Load() != 0 {
					t.Fatalf("DNS calls = %d, want 0", resolver.calls.Load())
				}
				assertSingleReadScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true})
				if len(db.verifyDomainParams) != 0 || len(db.auditRecords) != 0 {
					t.Fatalf("Phase 2 should not run on NotFound: verify=%+v audit=%+v", db.verifyDomainParams, db.auditRecords)
				}
				results = append(results, errOutcome{code: errs.From(err).Code, msg: err.Error()})
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback NotFound mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("require_human_session_and_authz_before_db", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name          string
			ctx           context.Context
			wantCode      errs.Code
			wantErrSubstr string
			wantReason    string
		}{
			{
				name:       "api_token_rejected_before_db_and_authz",
				ctx:        tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "tok_api_123"),
				wantCode:   errs.CodePermissionDenied,
				wantReason: "session_required",
			},
			{
				name:       "api_token_non_admin_still_hits_session_required_first",
				ctx:        tenantDomainCtx(tenantID, userID, authz.Member, false, "tok_api_456"),
				wantCode:   errs.CodePermissionDenied,
				wantReason: "session_required",
			},
			{
				name:     "human_non_admin_rejected_by_authz_before_db",
				ctx:      tenantDomainCtx(tenantID, userID, authz.Member, false, ""),
				wantCode: errs.CodePermissionDenied,
			},
			{
				name:          "missing_scope_rejected_before_db",
				ctx:           context.Background(),
				wantErrSubstr: "tenant scope missing from context",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				type errOutcome struct {
					code errs.Code
					msg  string
				}
				var results []errOutcome

				for _, mode := range tenantDomainReadStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := &tenantDomainReadFakeDB{
							domains:      sampleTenantDomains(tenantID),
							getDomainErr: errors.New("DB should not be called"),
						}
						st, base := mode.make(db)
						clk := tenantDomainFixedClock{now: fixedNow}
						svc := NewTenantDomainService(st, audit.NewRecorder(clk), clk)
						resolver := &fakeTXTResolver{err: errors.New("DNS should not be called")}
						svc.SetTXTResolver(resolver)

						got, err := svc.Verify(tc.ctx, "tdm_2")
						if err == nil {
							t.Fatalf("expected error, got %+v", got)
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if tc.wantErrSubstr != "" && !strings.Contains(err.Error(), tc.wantErrSubstr) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrSubstr)
						}
						if tc.wantReason != "" {
							var appErr *errs.Error
							if !errors.As(err, &appErr) || appErr.Details["reason"] != tc.wantReason {
								t.Fatalf("expected details.reason=%q, got %+v", tc.wantReason, err)
							}
						}
						if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || resolver.calls.Load() != 0 {
							t.Fatalf("expected 0 DB/store/DNS calls, got queries=%d batch=%d withScope=%d dns=%d",
								db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), resolver.calls.Load())
						}
						results = append(results, errOutcome{code: errs.From(err).Code, msg: err.Error()})
					})
				}

				if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
					t.Fatalf("batch vs fallback auth error mismatch: batch=%+v fallback=%+v", results[0], results[1])
				}
			})
		}
	})

	t.Run("dns_mismatch_blocks_phase2_write", func(t *testing.T) {
		t.Parallel()
		type errOutcome struct {
			code errs.Code
			msg  string
		}
		var results []errOutcome

		for _, mode := range tenantDomainReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &tenantDomainReadFakeDB{domains: sampleTenantDomains(tenantID)}
				st, base := mode.make(db)
				clk := tenantDomainFixedClock{now: fixedNow}
				svc := NewTenantDomainService(st, audit.NewRecorder(clk), clk)
				resolver := &fakeTXTResolver{records: []string{"wrong-token"}}
				svc.SetTXTResolver(resolver)

				ctx := tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
				got, err := svc.Verify(ctx, "tdm_2")
				if err == nil {
					t.Fatalf("expected CodeInvalidState, got %+v", got)
				}
				if errs.From(err).Code != errs.CodeInvalidState {
					t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeInvalidState, err)
				}
				if resolver.calls.Load() != 1 {
					t.Fatalf("DNS calls = %d, want 1", resolver.calls.Load())
				}
				assertSingleReadScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true})
				if len(db.verifyDomainParams) != 0 || len(db.auditRecords) != 0 {
					t.Fatalf("Phase 2 write should not run when DNS TXT does not match")
				}
				results = append(results, errOutcome{code: errs.From(err).Code, msg: err.Error()})
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback DNS mismatch error differs: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("phase1_db_error_and_phase2_conflict_error", func(t *testing.T) {
		t.Parallel()
		phase1Err := errors.New("pg: phase1 read timeout")

		t.Run("phase1_db_error", func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range tenantDomainReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &tenantDomainReadFakeDB{getDomainErr: phase1Err}
					st, base := mode.make(db)
					clk := tenantDomainFixedClock{now: fixedNow}
					svc := NewTenantDomainService(st, audit.NewRecorder(clk), clk)
					resolver := &fakeTXTResolver{records: []string{"opengent-verification=tok_verify_2"}}
					svc.SetTXTResolver(resolver)

					ctx := tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
					got, err := svc.Verify(ctx, "tdm_2")
					if !errors.Is(err, phase1Err) {
						t.Fatalf("err = %v, want %v", err, phase1Err)
					}
					if errors.Is(err, errTenantDomainReadBatchQueued) {
						t.Fatalf("capture sentinel leaked: %v", err)
					}
					if got != (TenantDomainView{}) {
						t.Fatalf("expected zero view on error, got %+v", got)
					}
					if resolver.calls.Load() != 0 {
						t.Fatalf("DNS calls = %d, want 0", resolver.calls.Load())
					}
					assertSingleReadScope(t, base, mode, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true})
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback phase1 error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
			}
		})

		t.Run("phase2_unique_violation_maps_to_conflict", func(t *testing.T) {
			t.Parallel()
			var codes []errs.Code
			for _, mode := range tenantDomainReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &tenantDomainReadFakeDB{
						domains:         sampleTenantDomains(tenantID),
						verifyDomainErr: &pgconn.PgError{Code: "23505"},
					}
					st, base := mode.make(db)
					clk := tenantDomainFixedClock{now: fixedNow}
					svc := NewTenantDomainService(st, audit.NewRecorder(clk), clk)
					resolver := &fakeTXTResolver{records: []string{"opengent-verification=tok_verify_2"}}
					svc.SetTXTResolver(resolver)

					ctx := tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
					_, err := svc.Verify(ctx, "tdm_2")
					if errs.From(err).Code != errs.CodeConflict {
						t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeConflict, err)
					}
					if resolver.calls.Load() != 1 {
						t.Fatalf("DNS calls = %d, want 1", resolver.calls.Load())
					}
					if mode.usesBatch && (base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 1 || base.withScopeScopes[0].ReadOnly) {
						t.Fatalf("expected 1 read batch + 1 writable withScope, got batch=%d withScope=%d scopes=%+v",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.withScopeScopes)
					}
					codes = append(codes, errs.From(err).Code)
				})
			}
			if len(codes) == 2 && codes[0] != codes[1] {
				t.Fatalf("batch vs fallback phase2 conflict code mismatch: batch=%q fallback=%q", codes[0], codes[1])
			}
		})
	})
}

func benchmarkTenantDomainReadModes(b *testing.B, dbFixture func() *tenantDomainReadFakeDB, invoke func(st Store) error) {
	b.Helper()
	const rttDelay = 5 * time.Millisecond

	b.Run("5msRTT", func(b *testing.B) {
		b.Run("Before_WithScope_3RTTs", func(b *testing.B) {
			db := dbFixture()
			db.skipHistory = true
			st := &tenantDomainReadFallbackStore{
				tenantDomainReadBaseStore: tenantDomainReadBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}

			b.ResetTimer()
			for range b.N {
				if err := invoke(st); err != nil {
					b.Fatalf("benchmark invocation failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := dbFixture()
			db.skipHistory = true
			st := &tenantDomainReadBatchStore{
				tenantDomainReadBaseStore: tenantDomainReadBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}

			b.ResetTimer()
			for range b.N {
				if err := invoke(st); err != nil {
					b.Fatalf("benchmark invocation failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}

func BenchmarkLookupSSORoute(b *testing.B) {
	routes := sampleSSORoutes()
	ctx := context.Background()

	benchmarkTenantDomainReadModes(b,
		func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{ssoRoutes: routes} },
		func(st Store) error {
			_, err := lookupSSORoute(ctx, st, "alice@acme.com", false)
			return err
		},
	)
}

func BenchmarkTenantDomainList(b *testing.B) {
	const (
		tenantID = "tnt_domain_bench"
		userID   = "usr_domain_bench"
	)
	domains := sampleTenantDomains(tenantID)
	ctx := tenantDomainCtx(tenantID, userID, authz.TenantAdmin, false, "")
	clk := tenantDomainFixedClock{now: time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)}

	benchmarkTenantDomainReadModes(b,
		func() *tenantDomainReadFakeDB { return &tenantDomainReadFakeDB{domains: domains} },
		func(st Store) error {
			svc := NewTenantDomainService(st, nil, clk)
			_, err := svc.List(ctx, 20, "")
			return err
		},
	)
}
