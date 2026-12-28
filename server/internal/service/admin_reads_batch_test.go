package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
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
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errAdminReadsBatchQueued = errors.New("test: sqlc query queued into admin read batch")

type adminReadsCapturedQuery struct {
	sql  string
	args []any
}

type adminReadsCaptureDBTX struct {
	queries []adminReadsCapturedQuery
}

func (c *adminReadsCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, adminReadsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errAdminReadsBatchQueued
}

func (c *adminReadsCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, adminReadsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errAdminReadsBatchQueued
}

func (c *adminReadsCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, adminReadsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return adminReadsCaptureRow{}
}

type adminReadsCaptureRow struct{}

func (adminReadsCaptureRow) Scan(_ ...any) error { return errAdminReadsBatchQueued }

type adminReadsStructRow[T any] struct {
	val T
}

func (r adminReadsStructRow[T]) Scan(dest ...any) error {
	return scanStructFields(r.val, dest...)
}

type adminReadsErrRow struct {
	err error
}

func (r adminReadsErrRow) Scan(_ ...any) error { return r.err }

type adminReadsReplayDBTX struct {
	db       *adminReadsFakeDB
	captured []adminReadsCapturedQuery
	used     int
}

func (r *adminReadsReplayDBTX) nextCaptured() (adminReadsCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return adminReadsCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *adminReadsReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *adminReadsReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *adminReadsReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return adminReadsErrRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type adminReadsCountingDBTX struct {
	db     *adminReadsFakeDB
	onCall func()
}

func (c *adminReadsCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *adminReadsCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *adminReadsCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type adminRecordedAudit struct {
	ID           string
	TenantID     string
	ActorType    string
	ActorID      string
	ActorRole    string
	Action       string
	ResourceType string
	ResourceID   string
	Result       string
	ParamsJSON   string
}

type adminReadsFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	serviceAccountRows []sqlc.ListServiceAccountsRow
	serviceAccounts    []sqlc.ServiceAccount
	apiTokens          []sqlc.ApiToken
	members            map[string][]sqlc.ListMembersPageRow
	invitations        []sqlc.TenantInvitation
	auditLogs          []sqlc.AuditLog

	listServiceAccountsErr error
	getServiceAccountErr   error
	listUserAPITokensErr   error
	listMembersErr         error
	listInvitationsErr     error
	listAuditLogsErr       error
	insertAuditLogErr      error

	lastListSAParams      []sqlc.ListServiceAccountsParams
	lastGetSAParams       []sqlc.GetServiceAccountParams
	lastListTokenParams   []sqlc.ListUserApiTokensParams
	lastListMembersParams []sqlc.ListMembersPageParams
	lastListInviteParams  []sqlc.ListPendingInvitationsParams
	lastListAuditParams   []sqlc.ListAuditLogsPageParams
	recordedAudits        []adminRecordedAudit

	queries                  atomic.Int64
	listServiceAccountsCalls atomic.Int64
	getServiceAccountCalls   atomic.Int64
	listUserAPITokensCalls   atomic.Int64
	listMembersCalls         atomic.Int64
	listInvitationsCalls     atomic.Int64
	listAuditLogsCalls       atomic.Int64
	insertAuditLogCalls      atomic.Int64
}

func (d *adminReadsFakeDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	d.queries.Add(1)
	if strings.Contains(sql, "name: InsertAuditLog :exec") {
		d.insertAuditLogCalls.Add(1)
		d.mu.Lock()
		err := d.insertAuditLogErr
		if err == nil && !d.skipHistory && len(args) == 13 {
			id, _ := args[0].(string)
			tid, _ := args[1].(pgtype.Text)
			actorType, _ := args[2].(string)
			actorID, _ := args[3].(string)
			actorRole, _ := args[4].(string)
			action, _ := args[7].(string)
			resType, _ := args[8].(string)
			resID, _ := args[9].(string)
			paramsDigest, _ := args[10].([]byte)
			result, _ := args[11].(string)
			d.recordedAudits = append(d.recordedAudits, adminRecordedAudit{
				ID:           id,
				TenantID:     tid.String,
				ActorType:    actorType,
				ActorID:      actorID,
				ActorRole:    actorRole,
				Action:       action,
				ResourceType: resType,
				ResourceID:   resID,
				Result:       result,
				ParamsJSON:   string(paramsDigest),
			})
		}
		d.mu.Unlock()
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *adminReadsFakeDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return adminReadsErrRow{err: err}
	}
	d.queries.Add(1)
	if strings.Contains(sql, "name: GetServiceAccount :one") {
		d.getServiceAccountCalls.Add(1)
		if len(args) != 2 {
			return adminReadsErrRow{err: fmt.Errorf("GetServiceAccount args=%d, want 2", len(args))}
		}
		p := sqlc.GetServiceAccountParams{
			TenantID: args[0].(string),
			ID:       args[1].(string),
		}
		d.mu.Lock()
		if !d.skipHistory {
			d.lastGetSAParams = append(d.lastGetSAParams, p)
		}
		qErr := d.getServiceAccountErr
		sas := slices.Clone(d.serviceAccounts)
		d.mu.Unlock()
		if qErr != nil {
			return adminReadsErrRow{err: qErr}
		}
		for _, sa := range sas {
			if sa.TenantID == p.TenantID && sa.ID == p.ID {
				return adminReadsStructRow[sqlc.ServiceAccount]{val: sa}
			}
		}
		return adminReadsErrRow{err: pgx.ErrNoRows}
	}
	return adminReadsErrRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
}

func (d *adminReadsFakeDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.queries.Add(1)

	switch {
	case strings.Contains(sql, "name: ListServiceAccounts :many"):
		d.listServiceAccountsCalls.Add(1)
		if len(args) != 3 {
			return nil, fmt.Errorf("ListServiceAccounts args=%d, want 3", len(args))
		}
		p := sqlc.ListServiceAccountsParams{
			Now:      args[0].(pgtype.Timestamptz),
			TenantID: args[1].(string),
			ID:       args[2].(pgtype.Text),
		}
		d.mu.Lock()
		if !d.skipHistory {
			d.lastListSAParams = append(d.lastListSAParams, p)
		}
		qErr := d.listServiceAccountsErr
		src := d.serviceAccountRows
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		out := make([]sqlc.ListServiceAccountsRow, 0, len(src))
		for _, r := range src {
			if r.TenantID != p.TenantID {
				continue
			}
			if p.ID.Valid && r.ID != p.ID.String {
				continue
			}
			out = append(out, r)
		}
		return &structRows[sqlc.ListServiceAccountsRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListUserApiTokens :many"):
		// Mirrors real SQL: filters ONLY by user_id, revoked_at IS NULL, expires_at > now (no tenant_id filter).
		d.listUserAPITokensCalls.Add(1)
		if len(args) != 2 {
			return nil, fmt.Errorf("ListUserApiTokens args=%d, want 2", len(args))
		}
		p := sqlc.ListUserApiTokensParams{
			UserID: args[0].(string),
			Now:    args[1].(pgtype.Timestamptz),
		}
		d.mu.Lock()
		if !d.skipHistory {
			d.lastListTokenParams = append(d.lastListTokenParams, p)
		}
		qErr := d.listUserAPITokensErr
		src := d.apiTokens
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		out := make([]sqlc.ApiToken, 0, len(src))
		for _, tok := range src {
			if tok.UserID != p.UserID || tok.RevokedAt.Valid {
				continue
			}
			if p.Now.Valid && !tok.ExpiresAt.Time.After(p.Now.Time) {
				continue
			}
			out = append(out, tok)
		}
		return &structRows[sqlc.ApiToken]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListMembersPage :many"):
		d.listMembersCalls.Add(1)
		if len(args) != 6 {
			return nil, fmt.Errorf("ListMembersPage args=%d, want 6", len(args))
		}
		p := sqlc.ListMembersPageParams{
			TenantID:       args[0].(string),
			Q:              args[1].(pgtype.Text),
			UserIds:        args[2].([]string),
			AfterCreatedAt: args[3].(pgtype.Timestamptz),
			AfterID:        args[4].(pgtype.Text),
			PageLimit:      args[5].(int32),
		}
		d.mu.Lock()
		if !d.skipHistory {
			d.lastListMembersParams = append(d.lastListMembersParams, p)
		}
		qErr := d.listMembersErr
		src := d.members[p.TenantID]
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		out := make([]sqlc.ListMembersPageRow, 0, len(src))
		needle := ""
		if p.Q.Valid {
			needle = strings.ToLower(unescapeLikeForTest(p.Q.String))
		}
		for _, m := range src {
			if needle != "" &&
				!strings.Contains(strings.ToLower(m.Email), needle) &&
				!strings.Contains(strings.ToLower(m.Name), needle) {
				continue
			}
			if len(p.UserIds) > 0 && !slices.Contains(p.UserIds, m.UserID) {
				continue
			}
			if p.AfterCreatedAt.Valid {
				if m.CreatedAt.Time.Before(p.AfterCreatedAt.Time) {
					continue
				}
				if m.CreatedAt.Time.Equal(p.AfterCreatedAt.Time) && m.UserID <= p.AfterID.String {
					continue
				}
			}
			out = append(out, m)
			if len(out) >= int(p.PageLimit) {
				break
			}
		}
		return &structRows[sqlc.ListMembersPageRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListPendingInvitations :many"):
		d.listInvitationsCalls.Add(1)
		if len(args) != 2 {
			return nil, fmt.Errorf("ListPendingInvitations args=%d, want 2", len(args))
		}
		p := sqlc.ListPendingInvitationsParams{
			TenantID: args[0].(string),
			Now:      args[1].(pgtype.Timestamptz),
		}
		d.mu.Lock()
		if !d.skipHistory {
			d.lastListInviteParams = append(d.lastListInviteParams, p)
		}
		qErr := d.listInvitationsErr
		src := d.invitations
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		out := make([]sqlc.TenantInvitation, 0, len(src))
		for _, inv := range src {
			if inv.TenantID != p.TenantID || inv.AcceptedAt.Valid || inv.RevokedAt.Valid {
				continue
			}
			if p.Now.Valid && !inv.ExpiresAt.Time.After(p.Now.Time) {
				continue
			}
			out = append(out, inv)
		}
		return &structRows[sqlc.TenantInvitation]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListAuditLogsPage :many"):
		d.listAuditLogsCalls.Add(1)
		if len(args) != 11 {
			return nil, fmt.Errorf("ListAuditLogsPage args=%d, want 11", len(args))
		}
		p := sqlc.ListAuditLogsPageParams{
			TenantID:        args[0].(pgtype.Text),
			Since:           args[1].(pgtype.Timestamptz),
			Until:           args[2].(pgtype.Timestamptz),
			ActorID:         args[3].(pgtype.Text),
			Action:          args[4].(pgtype.Text),
			ResourceType:    args[5].(pgtype.Text),
			ResourceID:      args[6].(pgtype.Text),
			Result:          args[7].(pgtype.Text),
			BeforeCreatedAt: args[8].(pgtype.Timestamptz),
			BeforeID:        args[9].(pgtype.Text),
			PageLimit:       args[10].(int32),
		}
		d.mu.Lock()
		if !d.skipHistory {
			d.lastListAuditParams = append(d.lastListAuditParams, p)
		}
		qErr := d.listAuditLogsErr
		src := d.auditLogs
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		out := make([]sqlc.AuditLog, 0, len(src))
		for _, l := range src {
			if p.TenantID.Valid && l.TenantID.String != p.TenantID.String {
				continue
			}
			if p.Since.Valid && l.CreatedAt.Time.Before(p.Since.Time) {
				continue
			}
			if p.Until.Valid && !l.CreatedAt.Time.Before(p.Until.Time) {
				continue
			}
			if p.ActorID.Valid && l.ActorID != p.ActorID.String {
				continue
			}
			if p.Action.Valid && l.Action != p.Action.String {
				continue
			}
			if p.ResourceType.Valid && l.ResourceType != p.ResourceType.String {
				continue
			}
			if p.ResourceID.Valid && l.ResourceID != p.ResourceID.String {
				continue
			}
			if p.Result.Valid && l.Result != p.Result.String {
				continue
			}
			if p.BeforeCreatedAt.Valid {
				if l.CreatedAt.Time.After(p.BeforeCreatedAt.Time) {
					continue
				}
				if l.CreatedAt.Time.Equal(p.BeforeCreatedAt.Time) && l.ID >= p.BeforeID.String {
					continue
				}
			}
			out = append(out, l)
			if len(out) >= int(p.PageLimit) {
				break
			}
		}
		return &structRows[sqlc.AuditLog]{rows: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func unescapeLikeForTest(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

type adminReadsBaseStore struct {
	db          *adminReadsFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	withScopeTxScope []store.Scope
	batchScopes      []store.Scope
	batchStepCounts  []int
	batchCapturedSQL [][]string

	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	batchCalls       atomic.Int64
	rtts             atomic.Int64
}

func (s *adminReadsBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *adminReadsBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *adminReadsBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *adminReadsBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	// store.WithScope pipelines BEGIN + set_config in 1 RTT, then 1 RTT per query, then 1 RTT for COMMIT.
	s.addRTT(1)
	err := fn(sqlc.New(&adminReadsCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *adminReadsBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScope = append(s.withScopeTxScope, scope)
		s.mu.Unlock()
	}
	// store.WithScopeTx runs BeginTx (1 RTT) + set_config (1 RTT) + 1 RTT per query + Commit (1 RTT).
	s.addRTT(2)
	err := fn(sqlc.New(&adminReadsCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

type adminReadsFallbackStore struct {
	adminReadsBaseStore
}

type adminReadsBatchStore struct {
	adminReadsBaseStore
}

func (s *adminReadsBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &adminReadsCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errAdminReadsBatchQueued) {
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
		capturedSQL := make([]string, len(capDB.queries))
		for i, q := range capDB.queries {
			capturedSQL[i] = q.sql
		}
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.batchCapturedSQL = append(s.batchCapturedSQL, capturedSQL)
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &adminReadsReplayDBTX{db: s.db, captured: capDB.queries}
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

type adminReadsStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *adminReadsFakeDB) (Store, *adminReadsBaseStore)
}

func adminReadsStoreModes() []adminReadsStoreMode {
	return []adminReadsStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *adminReadsFakeDB) (Store, *adminReadsBaseStore) {
				st := &adminReadsBatchStore{adminReadsBaseStore: adminReadsBaseStore{db: db}}
				return st, &st.adminReadsBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *adminReadsFakeDB) (Store, *adminReadsBaseStore) {
				st := &adminReadsFallbackStore{adminReadsBaseStore: adminReadsBaseStore{db: db}}
				return st, &st.adminReadsBaseStore
			},
		},
	}
}

type adminReadsCountingClock struct {
	base  time.Time
	calls atomic.Int64
}

func (c *adminReadsCountingClock) Now() time.Time {
	n := c.calls.Add(1)
	return c.base.Add(time.Duration(n-1) * time.Second)
}

func adminReadsCtx(tenantID, userID, role string, superAdmin bool, tokenID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
		TokenID:      tokenID,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     domain.TenantActive,
		Role:       role,
		SuperAdmin: superAdmin,
	})
}

func makeAdminReadsFixture(now time.Time) *adminReadsFakeDB {
	t0 := now.Add(-4 * time.Hour).UTC()
	t1 := now.Add(-3 * time.Hour).UTC()
	t2 := now.Add(-2 * time.Hour).UTC()
	t3 := now.Add(-1 * time.Hour).UTC()
	expFuture := now.Add(24 * time.Hour).UTC()
	expPast := now.Add(-10 * time.Minute).UTC()

	return &adminReadsFakeDB{
		serviceAccountRows: []sqlc.ListServiceAccountsRow{
			{
				ID:          "sa_01",
				TenantID:    "tnt_1",
				Name:        "CI Deployer",
				Description: "Runs automated builds",
				Role:        SARoleProjectAdmin,
				Scopes:      []string{ScopeRead, ScopeWrite},
				Status:      "active",
				CreatedBy:   pgtype.Text{String: "usr_admin", Valid: true},
				CreatedAt:   ts(t1),
				UpdatedAt:   ts(t2),
				ProjectIds:  []string{"prj_1", "prj_2"},
				KeyCount:    2,
				LastUsedAt:  ts(t3),
			},
			{
				ID:          "sa_02",
				TenantID:    "tnt_1",
				Name:        "Audit Reader",
				Description: "Read-only automation",
				Role:        SARoleTenantAdmin,
				Scopes:      []string{ScopeRead},
				Status:      "active",
				CreatedBy:   pgtype.Text{String: "usr_admin", Valid: true},
				CreatedAt:   ts(t2),
				UpdatedAt:   ts(t3),
				ProjectIds:  []string{},
				KeyCount:    0,
			},
			{
				ID:         "sa_foreign",
				TenantID:   "tnt_other",
				Name:       "Foreign SA",
				Role:       SARoleTenantAdmin,
				Scopes:     []string{ScopeRead},
				Status:     "active",
				CreatedAt:  ts(t0),
				UpdatedAt:  ts(t0),
				ProjectIds: []string{},
				KeyCount:   1,
			},
		},
		serviceAccounts: []sqlc.ServiceAccount{
			{
				ID:        "sa_01",
				TenantID:  "tnt_1",
				Name:      "CI Deployer",
				Role:      SARoleProjectAdmin,
				Scopes:    []string{ScopeRead, ScopeWrite},
				Status:    "active",
				CreatedBy: pgtype.Text{String: "usr_admin", Valid: true},
				CreatedAt: ts(t1),
				UpdatedAt: ts(t2),
			},
			{
				ID:        "sa_02",
				TenantID:  "tnt_1",
				Name:      "Audit Reader",
				Role:      SARoleTenantAdmin,
				Scopes:    []string{ScopeRead},
				Status:    "active",
				CreatedBy: pgtype.Text{String: "usr_admin", Valid: true},
				CreatedAt: ts(t2),
				UpdatedAt: ts(t3),
			},
			{
				ID:        "sa_foreign",
				TenantID:  "tnt_other",
				Name:      "Foreign SA",
				Role:      SARoleTenantAdmin,
				Scopes:    []string{ScopeRead},
				Status:    "active",
				CreatedAt: ts(t0),
				UpdatedAt: ts(t0),
			},
		},
		apiTokens: []sqlc.ApiToken{
			{
				ID:         "tok_01",
				UserID:     "sa_01",
				Name:       "primary-key",
				TokenHash:  "redacted-hash-01",
				Prefix:     "ogsa_abcd",
				Last4:      "1111",
				Scopes:     []string{ScopeRead, ScopeWrite},
				ExpiresAt:  ts(expFuture),
				LastUsedAt: ts(t3),
				CreatedAt:  ts(t2),
				UpdatedAt:  ts(t2),
			},
			{
				ID:        "tok_02",
				UserID:    "sa_01",
				Name:      "backup-key",
				TokenHash: "redacted-hash-02",
				Prefix:    "ogsa_efgh",
				Last4:     "2222",
				Scopes:    []string{ScopeRead},
				ExpiresAt: ts(expFuture),
				CreatedAt: ts(t1),
				UpdatedAt: ts(t1),
			},
			{
				ID:        "tok_expired",
				UserID:    "sa_01",
				Name:      "expired-key",
				TokenHash: "redacted-hash-exp",
				Prefix:    "ogsa_xxxx",
				Last4:     "0000",
				Scopes:    []string{ScopeRead},
				ExpiresAt: ts(expPast),
				CreatedAt: ts(t0),
				UpdatedAt: ts(t0),
			},
			{
				// Foreign SA token: must NEVER be queried when tenant tnt_1 calls ListKeys("sa_foreign").
				ID:        "tok_foreign",
				UserID:    "sa_foreign",
				Name:      "foreign-key",
				TokenHash: "redacted-hash-foreign",
				Prefix:    "ogsa_forn",
				Last4:     "9999",
				Scopes:    []string{ScopeRead, ScopeWrite},
				ExpiresAt: ts(expFuture),
				CreatedAt: ts(t1),
				UpdatedAt: ts(t1),
			},
		},
		members: map[string][]sqlc.ListMembersPageRow{
			"tnt_1": {
				{
					UserID:      "usr_1",
					Role:        authz.TenantAdmin,
					Status:      "active",
					CreatedAt:   ts(t0),
					Email:       "alice_100%@example.com",
					Name:        "Alice Admin",
					LastLoginAt: ts(t3),
				},
				{
					UserID:      "usr_2",
					Role:        authz.Member,
					Status:      "active",
					CreatedAt:   ts(t1),
					Email:       "bob_ops\\1@example.com",
					Name:        "Bob Operator",
					LastLoginAt: ts(t2),
				},
				{
					UserID:    "usr_3",
					Role:      authz.Auditor,
					Status:    "active",
					CreatedAt: ts(t2),
					Email:     "carol@example.com",
					Name:      "Carol Auditor",
				},
			},
		},
		invitations: []sqlc.TenantInvitation{
			{
				ID:         "inv_01",
				TenantID:   "tnt_1",
				Email:      "dave@example.com",
				Role:       authz.Member,
				ProjectIds: []string{"prj_1"},
				TokenHash:  "redacted-invite-hash-01",
				InvitedBy:  pgtype.Text{String: "usr_admin", Valid: true},
				ExpiresAt:  ts(expFuture),
				CreatedAt:  ts(t1),
				UpdatedAt:  ts(t1),
			},
			{
				ID:         "inv_02",
				TenantID:   "tnt_1",
				Email:      "eve@example.com",
				Role:       authz.Auditor,
				ProjectIds: []string{},
				TokenHash:  "redacted-invite-hash-02",
				InvitedBy:  pgtype.Text{String: "usr_admin", Valid: true},
				ExpiresAt:  ts(expFuture),
				CreatedAt:  ts(t2),
				UpdatedAt:  ts(t2),
			},
			{
				ID:         "inv_expired",
				TenantID:   "tnt_1",
				Email:      "expired@example.com",
				Role:       authz.Member,
				ProjectIds: []string{},
				TokenHash:  "redacted-invite-hash-exp",
				ExpiresAt:  ts(expPast),
				CreatedAt:  ts(t0),
				UpdatedAt:  ts(t0),
			},
			{
				ID:         "inv_other_tenant",
				TenantID:   "tnt_other",
				Email:      "other@example.com",
				Role:       authz.Member,
				ProjectIds: []string{},
				TokenHash:  "redacted-invite-hash-other",
				ExpiresAt:  ts(expFuture),
				CreatedAt:  ts(t1),
				UpdatedAt:  ts(t1),
			},
		},
		auditLogs: []sqlc.AuditLog{
			{
				ID:           "aud_03",
				TenantID:     pgtype.Text{String: "tnt_1", Valid: true},
				ActorType:    audit.ActorUser,
				ActorID:      "usr_admin",
				ActorRole:    authz.TenantAdmin,
				Ip:           "198.51.100.10",
				UserAgent:    "og-test/1.0",
				Action:       "updateMember",
				ResourceType: "user",
				ResourceID:   "usr_2",
				ParamsDigest: []byte(`{"role":"member"}`),
				Result:       audit.ResultSuccess,
				CreatedAt:    ts(t3),
			},
			{
				ID:           "aud_02",
				TenantID:     pgtype.Text{String: "tnt_1", Valid: true},
				ActorType:    audit.ActorUser,
				ActorID:      "usr_admin",
				ActorRole:    authz.TenantAdmin,
				Ip:           "198.51.100.10",
				UserAgent:    "og-test/1.0",
				Action:       "createServiceAccount",
				ResourceType: "service_account",
				ResourceID:   "sa_01",
				ParamsDigest: []byte(`{"name":"CI Deployer"}`),
				Result:       audit.ResultSuccess,
				CreatedAt:    ts(t2),
			},
			{
				ID:           "aud_01",
				TenantID:     pgtype.Text{String: "tnt_1", Valid: true},
				ActorType:    audit.ActorUser,
				ActorID:      "usr_2",
				ActorRole:    authz.Member,
				Ip:           "198.51.100.11",
				UserAgent:    "og-test/1.0",
				Action:       "updateMember",
				ResourceType: "user",
				ResourceID:   "usr_3",
				ParamsDigest: []byte(`{"reason":"denied"}`),
				Result:       audit.ResultFailure,
				CreatedAt:    ts(t1),
			},
			{
				ID:           "aud_other",
				TenantID:     pgtype.Text{String: "tnt_other", Valid: true},
				ActorType:    audit.ActorUser,
				ActorID:      "usr_other",
				ActorRole:    authz.TenantAdmin,
				Action:       "updateMember",
				ResourceType: "user",
				ResourceID:   "usr_x",
				ParamsDigest: []byte(`{}`),
				Result:       audit.ResultSuccess,
				CreatedAt:    ts(t3),
			},
		},
	}
}

func assertAdminReadSingleBatchScope(t *testing.T, base *adminReadsBaseStore, usesBatch bool, wantScope store.Scope, wantSQLMarker string) {
	t.Helper()
	if usesBatch {
		if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 || base.withScopeTxCalls.Load() != 0 {
			t.Fatalf("calls batch=%d withScope=%d withScopeTx=%d, want 1/0/0",
				base.batchCalls.Load(), base.withScopeCalls.Load(), base.withScopeTxCalls.Load())
		}
		if base.rtts.Load() != 1 {
			t.Fatalf("rtts=%d, want 1", base.rtts.Load())
		}
		if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
			t.Fatalf("batchScopes=%+v, want [%+v]", base.batchScopes, wantScope)
		}
		if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 1 {
			t.Fatalf("batchStepCounts=%v, want [1]", base.batchStepCounts)
		}
		if len(base.batchCapturedSQL) != 1 || len(base.batchCapturedSQL[0]) != 1 || !strings.Contains(base.batchCapturedSQL[0][0], wantSQLMarker) {
			t.Fatalf("batchCapturedSQL=%v, want 1 query containing %q", base.batchCapturedSQL, wantSQLMarker)
		}
		return
	}
	if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 || base.withScopeTxCalls.Load() != 0 {
		t.Fatalf("calls batch=%d withScope=%d withScopeTx=%d, want 0/1/0",
			base.batchCalls.Load(), base.withScopeCalls.Load(), base.withScopeTxCalls.Load())
	}
	if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
		t.Fatalf("withScopeScopes=%+v, want [%+v]", base.withScopeScopes, wantScope)
	}
}

func TestAdminReadsBatch_SAServiceList(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	adminCtx := adminReadsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false, "")
	wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}

	var results [][]SAView
	for _, mode := range adminReadsStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeAdminReadsFixture(now)
			st, base := mode.make(db)
			clk := &adminReadsCountingClock{base: now}
			svc := NewSAService(st, nil, clk)

			got, err := svc.List(adminCtx)
			if err != nil {
				t.Fatalf("SAService.List: %v", err)
			}
			assertAdminReadSingleBatchScope(t, base, mode.usesBatch, wantScope, "name: ListServiceAccounts :many")
			if db.listServiceAccountsCalls.Load() != 1 {
				t.Fatalf("listServiceAccountsCalls=%d, want 1", db.listServiceAccountsCalls.Load())
			}
			if clk.calls.Load() != 1 {
				t.Fatalf("clock.Now calls=%d, want 1 (single clock capture outside batch)", clk.calls.Load())
			}
			if len(db.lastListSAParams) != 1 || !db.lastListSAParams[0].Now.Time.Equal(now) || db.lastListSAParams[0].ID.Valid {
				t.Fatalf("unexpected ListServiceAccounts params: %+v", db.lastListSAParams)
			}
			if len(got) != 2 || got[0].ID != "sa_01" || got[1].ID != "sa_02" {
				t.Fatalf("unexpected SA views: %+v", got)
			}
			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("SAService.List parity mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
	}

	t.Run("EmptyListReturnsNonNilSlice", func(t *testing.T) {
		db := &adminReadsFakeDB{}
		st := &adminReadsBatchStore{adminReadsBaseStore: adminReadsBaseStore{db: db}}
		svc := NewSAService(st, nil, clocktest.New(now))
		got, err := svc.List(adminCtx)
		if err != nil {
			t.Fatalf("SAService.List: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("expected non-nil empty slice, got %#v", got)
		}
	})

	t.Run("AuthAndHumanOnlyWriteBoundary", func(t *testing.T) {
		db := makeAdminReadsFixture(now)
		st := &adminReadsBatchStore{adminReadsBaseStore: adminReadsBaseStore{db: db}}
		svc := NewSAService(st, nil, clocktest.New(now))

		// Member without ServiceAccountManage is denied before touching the store.
		memberCtx := adminReadsCtx("tnt_1", "usr_2", authz.Member, false, "")
		if _, err := svc.List(memberCtx); errs.From(err).Code != errs.CodePermissionDenied {
			t.Fatalf("member List err=%v (code=%s), want permission_denied", err, errs.From(err).Code)
		}
		if db.queries.Load() != 0 || st.batchCalls.Load() != 0 {
			t.Fatalf("expected 0 DB/batch calls on auth failure, got queries=%d batch=%d", db.queries.Load(), st.batchCalls.Load())
		}

		// Token-authenticated tenant_admin IS allowed to read (human-only stays write-only).
		tokenAdminCtx := adminReadsCtx("tnt_1", "sa_admin", authz.TenantAdmin, false, "tok_active_1")
		got, err := svc.List(tokenAdminCtx)
		if err != nil {
			t.Fatalf("token-authenticated List failed: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("token-authenticated List len=%d, want 2", len(got))
		}
	})

	t.Run("DBErrorWrapped", func(t *testing.T) {
		boom := errors.New("sa list db error")
		for _, mode := range adminReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeAdminReadsFixture(now)
				db.listServiceAccountsErr = boom
				st, _ := mode.make(db)
				svc := NewSAService(st, nil, clocktest.New(now))
				got, err := svc.List(adminCtx)
				if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "service account: ") {
					t.Fatalf("List err=%v, want wrapped %v", err, boom)
				}
				if got != nil {
					t.Fatalf("expected nil slice on error, got %+v", got)
				}
			})
		}
	})
}

func TestAdminReadsBatch_SAServiceGet(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	adminCtx := adminReadsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false, "")
	wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}

	t.Run("Hit", func(t *testing.T) {
		var results []SAView
		for _, mode := range adminReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeAdminReadsFixture(now)
				st, base := mode.make(db)
				clk := &adminReadsCountingClock{base: now}
				svc := NewSAService(st, nil, clk)

				got, err := svc.Get(adminCtx, "sa_01")
				if err != nil {
					t.Fatalf("SAService.Get: %v", err)
				}
				assertAdminReadSingleBatchScope(t, base, mode.usesBatch, wantScope, "name: ListServiceAccounts :many")
				if clk.calls.Load() != 1 {
					t.Fatalf("clock.Now calls=%d, want 1", clk.calls.Load())
				}
				if len(db.lastListSAParams) != 1 || db.lastListSAParams[0].ID != text("sa_01") {
					t.Fatalf("unexpected Get params: %+v", db.lastListSAParams)
				}
				if got.ID != "sa_01" || got.KeyCount != 2 || !slices.Equal(got.ProjectIDs, []string{"prj_1", "prj_2"}) {
					t.Fatalf("unexpected SAView: %+v", got)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("SAService.Get hit parity mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
		}
	})

	t.Run("NotFoundFromEmptyRows", func(t *testing.T) {
		var codes []errs.Code
		for _, mode := range adminReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeAdminReadsFixture(now)
				st, base := mode.make(db)
				svc := NewSAService(st, nil, clocktest.New(now))

				got, err := svc.Get(adminCtx, "sa_foreign")
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("Get missing/foreign SA err=%v (code=%s), want not_found", err, errs.From(err).Code)
				}
				if !strings.HasPrefix(err.Error(), "service account: ") {
					t.Fatalf("Get NotFound err=%q, want prefix %q", err.Error(), "service account: ")
				}
				if got.ID != "" {
					t.Fatalf("expected zero SAView on NotFound, got %+v", got)
				}
				assertAdminReadSingleBatchScope(t, base, mode.usesBatch, wantScope, "name: ListServiceAccounts :many")
				codes = append(codes, errs.From(err).Code)
			})
		}
		if len(codes) == 2 && codes[0] != codes[1] {
			t.Fatalf("SAService.Get NotFound parity mismatch: %v", codes)
		}
	})
}

func TestAdminReadsBatch_SAServiceListKeys(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	adminCtx := adminReadsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false, "")
	wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}

	t.Run("ValidServiceAccount_2RTTs", func(t *testing.T) {
		var results [][]APITokenView
		for _, mode := range adminReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeAdminReadsFixture(now)
				st, base := mode.make(db)
				clk := &adminReadsCountingClock{base: now}
				svc := NewSAService(st, nil, clk)

				got, err := svc.ListKeys(adminCtx, "sa_01")
				if err != nil {
					t.Fatalf("SAService.ListKeys: %v", err)
				}
				if db.getServiceAccountCalls.Load() != 1 || db.listUserAPITokensCalls.Load() != 1 {
					t.Fatalf("query calls getSA=%d listTokens=%d, want 1/1",
						db.getServiceAccountCalls.Load(), db.listUserAPITokensCalls.Load())
				}
				if clk.calls.Load() != 1 {
					t.Fatalf("clock.Now calls=%d, want 1", clk.calls.Load())
				}
				if mode.usesBatch {
					if base.batchCalls.Load() != 2 || base.withScopeCalls.Load() != 0 || base.withScopeTxCalls.Load() != 0 {
						t.Fatalf("calls batch=%d withScope=%d withScopeTx=%d, want 2/0/0",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.withScopeTxCalls.Load())
					}
					if base.rtts.Load() != 2 {
						t.Fatalf("rtts=%d, want 2 (strict 2-stage auth-before-token-read)", base.rtts.Load())
					}
					if len(base.batchScopes) != 2 || base.batchScopes[0] != wantScope || base.batchScopes[1] != wantScope {
						t.Fatalf("batchScopes=%+v, want 2x %+v", base.batchScopes, wantScope)
					}
					if len(base.batchCapturedSQL) != 2 ||
						!strings.Contains(base.batchCapturedSQL[0][0], "name: GetServiceAccount :one") ||
						!strings.Contains(base.batchCapturedSQL[1][0], "name: ListUserApiTokens :many") {
						t.Fatalf("unexpected 2-stage SQL capture: %v", base.batchCapturedSQL)
					}
				} else {
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 2 || base.withScopeTxCalls.Load() != 0 {
						t.Fatalf("fallback calls batch=%d withScope=%d withScopeTx=%d, want 0/2/0",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.withScopeTxCalls.Load())
					}
				}
				if len(got) != 2 || got[0].ID != "tok_01" || got[0].Last4 != "1111" || got[1].ID != "tok_02" || got[1].Last4 != "2222" {
					t.Fatalf("unexpected key views (id/last4 mismatch): len=%d", len(got))
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("SAService.ListKeys parity mismatch: batch len=%d fallback len=%d", len(results[0]), len(results[1]))
		}
	})

	// CRITICAL Red-Team security boundary: missing and cross-tenant SAs must fail in Stage 1
	// with 0 ListUserApiTokens queries even when api_tokens contains rows for that foreign user_id.
	for _, tc := range []struct {
		name string
		saID string
	}{
		{name: "MissingServiceAccount_1RTT_ZeroTokenQueries", saID: "sa_nonexistent"},
		{name: "CrossTenantServiceAccount_1RTT_ZeroTokenQueries", saID: "sa_foreign"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var codes []errs.Code
			for _, mode := range adminReadsStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := makeAdminReadsFixture(now)
					st, base := mode.make(db)
					clk := &adminReadsCountingClock{base: now}
					svc := NewSAService(st, nil, clk)

					got, err := svc.ListKeys(adminCtx, tc.saID)
					if errs.From(err).Code != errs.CodeNotFound {
						t.Fatalf("ListKeys(%s) err=%v (code=%s), want not_found", tc.saID, err, errs.From(err).Code)
					}
					if !strings.HasPrefix(err.Error(), "service account: ") {
						t.Fatalf("ListKeys(%s) err=%q, want prefix %q", tc.saID, err.Error(), "service account: ")
					}
					if got != nil {
						t.Fatalf("expected nil key slice on NotFound, got len=%d", len(got))
					}
					if db.getServiceAccountCalls.Load() != 1 {
						t.Fatalf("getServiceAccountCalls=%d, want 1", db.getServiceAccountCalls.Load())
					}
					if db.listUserAPITokensCalls.Load() != 0 {
						t.Fatalf("SECURITY VIOLATION: listUserAPITokensCalls=%d for %s, MUST be 0", db.listUserAPITokensCalls.Load(), tc.saID)
					}
					if clk.calls.Load() != 0 {
						t.Fatalf("clock.Now calls=%d on Stage 1 failure, want 0", clk.calls.Load())
					}
					if mode.usesBatch {
						if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 {
							t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
						}
					} else {
						if base.withScopeCalls.Load() != 1 {
							t.Fatalf("withScopeCalls=%d, want 1", base.withScopeCalls.Load())
						}
					}
					codes = append(codes, errs.From(err).Code)
				})
			}
			if len(codes) == 2 && codes[0] != codes[1] {
				t.Fatalf("ListKeys(%s) parity mismatch: %v", tc.saID, codes)
			}
		})
	}

	t.Run("Stage1DBErrorSkipsStage2", func(t *testing.T) {
		boom := errors.New("stage 1 db error")
		for _, mode := range adminReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeAdminReadsFixture(now)
				db.getServiceAccountErr = boom
				st, _ := mode.make(db)
				svc := NewSAService(st, nil, clocktest.New(now))

				_, err := svc.ListKeys(adminCtx, "sa_01")
				if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "service account: ") {
					t.Fatalf("ListKeys Stage1 err=%v, want wrapped %v", err, boom)
				}
				if db.listUserAPITokensCalls.Load() != 0 {
					t.Fatalf("listUserAPITokensCalls=%d, want 0 on Stage 1 error", db.listUserAPITokensCalls.Load())
				}
			})
		}
	})

	t.Run("Stage2DBErrorWrapped", func(t *testing.T) {
		boom := errors.New("stage 2 db error")
		for _, mode := range adminReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeAdminReadsFixture(now)
				db.listUserAPITokensErr = boom
				st, _ := mode.make(db)
				svc := NewSAService(st, nil, clocktest.New(now))

				_, err := svc.ListKeys(adminCtx, "sa_01")
				if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "service account: ") {
					t.Fatalf("ListKeys Stage2 err=%v, want wrapped %v", err, boom)
				}
				if db.getServiceAccountCalls.Load() != 1 || db.listUserAPITokensCalls.Load() != 1 {
					t.Fatalf("calls getSA=%d listTokens=%d, want 1/1", db.getServiceAccountCalls.Load(), db.listUserAPITokensCalls.Load())
				}
			})
		}
	})
}

func TestAdminReadsBatch_MemberServiceList(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	memberCtx := adminReadsCtx("tnt_1", "usr_2", authz.Member, false, "")
	wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_2", ReadOnly: true}

	t.Run("PaginationFilterAndLikeEscapeParity", func(t *testing.T) {
		type outcome struct {
			page1 *MemberPage
			page2 *MemberPage
			esc   *MemberPage
		}
		var results []outcome

		for _, mode := range adminReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeAdminReadsFixture(now)
				st, base := mode.make(db)
				svc := NewMemberService(st, nil, nil, clocktest.New(now), nil, nil, nil, nil)

				// Page 1 (size 2 of 3 members) -> should return 2 items + NextPageToken.
				p1, err := svc.List(memberCtx, "", nil, 2, "")
				if err != nil {
					t.Fatalf("MemberService.List page 1: %v", err)
				}
				assertAdminReadSingleBatchScope(t, base, mode.usesBatch, wantScope, "name: ListMembersPage :many")
				if len(p1.Items) != 2 || p1.Items[0].UserID != "usr_1" || p1.Items[1].UserID != "usr_2" || p1.NextPageToken == "" {
					t.Fatalf("unexpected page 1: %+v", p1)
				}

				// Page 2 using NextPageToken.
				p2, err := svc.List(memberCtx, "", nil, 2, p1.NextPageToken)
				if err != nil {
					t.Fatalf("MemberService.List page 2: %v", err)
				}
				if len(p2.Items) != 1 || p2.Items[0].UserID != "usr_3" || p2.NextPageToken != "" {
					t.Fatalf("unexpected page 2: %+v", p2)
				}

				// Query with LIKE metacharacters + UserIDs filter.
				escPage, err := svc.List(memberCtx, `100%_`, []string{"usr_1", "usr_2"}, 10, "")
				if err != nil {
					t.Fatalf("MemberService.List likeEscape: %v", err)
				}
				lastParam := db.lastListMembersParams[len(db.lastListMembersParams)-1]
				if wantQ := likeEscape(`100%_`); !lastParam.Q.Valid || lastParam.Q.String != wantQ {
					t.Fatalf("escaped Q=%+v, want %q", lastParam.Q, wantQ)
				}
				if !slices.Equal(lastParam.UserIds, []string{"usr_1", "usr_2"}) {
					t.Fatalf("UserIds=%v, want [usr_1 usr_2]", lastParam.UserIds)
				}

				// Match literal backslash + underscore in bob's email.
				bobPage, err := svc.List(memberCtx, `bob_ops\1`, []string{"usr_2"}, 10, "")
				if err != nil {
					t.Fatalf("MemberService.List bob escape: %v", err)
				}
				if len(bobPage.Items) != 1 || bobPage.Items[0].UserID != "usr_2" {
					t.Fatalf("unexpected bob escape page: %+v", bobPage)
				}

				if mode.usesBatch && base.rtts.Load() != 4 {
					t.Fatalf("4 calls in batch mode rtts=%d, want 4", base.rtts.Load())
				}
				if !mode.usesBatch && base.rtts.Load() != 12 {
					t.Fatalf("4 calls in fallback mode rtts=%d, want 12 (3 RTTs each)", base.rtts.Load())
				}
				results = append(results, outcome{page1: p1, page2: p2, esc: escPage})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("MemberService.List parity mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
		}
	})

	t.Run("InvalidPageTokenAndDBError", func(t *testing.T) {
		db := makeAdminReadsFixture(now)
		st := &adminReadsBatchStore{adminReadsBaseStore: adminReadsBaseStore{db: db}}
		svc := NewMemberService(st, nil, nil, clocktest.New(now), nil, nil, nil, nil)

		if _, err := svc.List(memberCtx, "", nil, 10, "not-a-valid-cursor"); errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("invalid pageToken err=%v (code=%s), want invalid_argument", err, errs.From(err).Code)
		}
		if db.queries.Load() != 0 || st.batchCalls.Load() != 0 {
			t.Fatalf("expected 0 DB calls on invalid pageToken, got queries=%d batch=%d", db.queries.Load(), st.batchCalls.Load())
		}

		boom := errors.New("members query boom")
		db.listMembersErr = boom
		_, err := svc.List(memberCtx, "", nil, 10, "")
		if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "list members of tnt_1: ") {
			t.Fatalf("List err=%v, want wrapped %v", err, boom)
		}
	})
}

func TestAdminReadsBatch_MemberServiceListInvitations(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	adminCtx := adminReadsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false, "")
	wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}

	var results [][]InvitationView
	for _, mode := range adminReadsStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeAdminReadsFixture(now)
			st, base := mode.make(db)
			clk := &adminReadsCountingClock{base: now}
			svc := NewMemberService(st, nil, nil, clk, nil, nil, nil, nil)

			got, err := svc.ListInvitations(adminCtx)
			if err != nil {
				t.Fatalf("MemberService.ListInvitations: %v", err)
			}
			assertAdminReadSingleBatchScope(t, base, mode.usesBatch, wantScope, "name: ListPendingInvitations :many")
			if !mode.usesBatch && base.rtts.Load() != 3 {
				t.Fatalf("fallback rtts=%d, want 3", base.rtts.Load())
			}
			if clk.calls.Load() != 1 {
				t.Fatalf("clock.Now calls=%d, want 1", clk.calls.Load())
			}
			if len(db.lastListInviteParams) != 1 || !db.lastListInviteParams[0].Now.Time.Equal(now) {
				t.Fatalf("unexpected ListPendingInvitations params: %+v", db.lastListInviteParams)
			}
			if len(got) != 2 || got[0].ID != "inv_01" || got[0].Email != "dave@example.com" || got[1].ID != "inv_02" {
				t.Fatalf("unexpected InvitationViews: %+v", got)
			}
			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("MemberService.ListInvitations parity mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
	}

	t.Run("AuthEmptyAndDBError", func(t *testing.T) {
		db := makeAdminReadsFixture(now)
		st := &adminReadsBatchStore{adminReadsBaseStore: adminReadsBaseStore{db: db}}
		svc := NewMemberService(st, nil, nil, clocktest.New(now), nil, nil, nil, nil)

		memberCtx := adminReadsCtx("tnt_1", "usr_2", authz.Member, false, "")
		if _, err := svc.ListInvitations(memberCtx); errs.From(err).Code != errs.CodePermissionDenied {
			t.Fatalf("member ListInvitations err=%v (code=%s), want permission_denied", err, errs.From(err).Code)
		}
		if db.queries.Load() != 0 || st.batchCalls.Load() != 0 {
			t.Fatalf("expected 0 DB/batch calls on auth failure")
		}

		db.invitations = nil
		got, err := svc.ListInvitations(adminCtx)
		if err != nil {
			t.Fatalf("empty ListInvitations: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("expected non-nil empty slice, got %#v", got)
		}

		boom := errors.New("invitations db boom")
		db.listInvitationsErr = boom
		_, err = svc.ListInvitations(adminCtx)
		if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "list invitations of tnt_1: ") {
			t.Fatalf("ListInvitations err=%v, want wrapped %v", err, boom)
		}
	})
}

func TestAdminReadsBatch_AuditLogServiceList_NonSuperAdmin(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	adminCtx := adminReadsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false, "")
	wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}

	t.Run("BatchAndFallbackParityWithFiltersAndPagination", func(t *testing.T) {
		type outcome struct {
			page1    *AuditLogPage
			page2    *AuditLogPage
			filtered *AuditLogPage
		}
		var results []outcome

		for _, mode := range adminReadsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := makeAdminReadsFixture(now)
				st, base := mode.make(db)
				svc := NewAuditLogService(st, audit.NewRecorder(clocktest.New(now)))

				p1, err := svc.List(adminCtx, AuditLogFilter{}, 2, "")
				if err != nil {
					t.Fatalf("AuditLogService.List page 1: %v", err)
				}
				assertAdminReadSingleBatchScope(t, base, mode.usesBatch, wantScope, "name: ListAuditLogsPage :many")
				if !mode.usesBatch && base.rtts.Load() != 3 {
					t.Fatalf("fallback rtts=%d, want 3", base.rtts.Load())
				}
				if db.insertAuditLogCalls.Load() != 0 {
					t.Fatalf("non-super_admin must not call InsertAuditLog, got %d", db.insertAuditLogCalls.Load())
				}
				if len(p1.Items) != 2 || p1.Items[0].ID != "aud_03" || p1.Items[1].ID != "aud_02" || p1.NextPageToken == "" {
					t.Fatalf("unexpected page 1: %+v", p1)
				}

				p2, err := svc.List(adminCtx, AuditLogFilter{}, 2, p1.NextPageToken)
				if err != nil {
					t.Fatalf("AuditLogService.List page 2: %v", err)
				}
				if len(p2.Items) != 1 || p2.Items[0].ID != "aud_01" || p2.NextPageToken != "" {
					t.Fatalf("unexpected page 2: %+v", p2)
				}

				flt := AuditLogFilter{
					Since:        now.Add(-3 * time.Hour),
					Until:        now,
					ActorID:      "usr_admin",
					Action:       "updateMember",
					ResourceType: "user",
					ResourceID:   "usr_2",
					Result:       audit.ResultSuccess,
				}
				filtered, err := svc.List(adminCtx, flt, 10, "")
				if err != nil {
					t.Fatalf("AuditLogService.List filtered: %v", err)
				}
				if len(filtered.Items) != 1 || filtered.Items[0].ID != "aud_03" {
					t.Fatalf("unexpected filtered result: %+v", filtered)
				}
				if db.insertAuditLogCalls.Load() != 0 {
					t.Fatalf("non-super_admin insertAuditLogCalls=%d, want 0", db.insertAuditLogCalls.Load())
				}
				results = append(results, outcome{page1: p1, page2: p2, filtered: filtered})
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("AuditLogService.List non-super_admin parity mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
		}
	})

	t.Run("ValidationAuthAndDBError", func(t *testing.T) {
		db := makeAdminReadsFixture(now)
		st := &adminReadsBatchStore{adminReadsBaseStore: adminReadsBaseStore{db: db}}
		svc := NewAuditLogService(st, audit.NewRecorder(clocktest.New(now)))

		memberCtx := adminReadsCtx("tnt_1", "usr_2", authz.Member, false, "")
		if _, err := svc.List(memberCtx, AuditLogFilter{}, 10, ""); errs.From(err).Code != errs.CodePermissionDenied {
			t.Fatalf("member AuditLogService.List err=%v (code=%s), want permission_denied", err, errs.From(err).Code)
		}
		if _, err := svc.List(adminCtx, AuditLogFilter{Result: "bogus"}, 10, ""); errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("invalid result err=%v (code=%s), want invalid_argument", err, errs.From(err).Code)
		}
		if _, err := svc.List(adminCtx, AuditLogFilter{}, 10, "bad-token"); errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("invalid pageToken err=%v (code=%s), want invalid_argument", err, errs.From(err).Code)
		}
		if db.queries.Load() != 0 || st.batchCalls.Load() != 0 {
			t.Fatalf("expected 0 DB/batch calls on pre-query failures")
		}

		// Auditor role is permitted and also uses 1-RTT read-only batch.
		auditorCtx := adminReadsCtx("tnt_1", "usr_3", authz.Auditor, false, "")
		page, err := svc.List(auditorCtx, AuditLogFilter{}, 10, "")
		if err != nil {
			t.Fatalf("auditor AuditLogService.List: %v", err)
		}
		if len(page.Items) != 3 || st.batchCalls.Load() != 1 || st.withScopeCalls.Load() != 0 {
			t.Fatalf("auditor unexpected items=%d batch=%d withScope=%d", len(page.Items), st.batchCalls.Load(), st.withScopeCalls.Load())
		}

		boom := errors.New("audit list boom")
		db.listAuditLogsErr = boom
		_, err = svc.List(adminCtx, AuditLogFilter{}, 10, "")
		if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "list audit logs in tnt_1: ") {
			t.Fatalf("List err=%v, want wrapped %v", err, boom)
		}
	})
}

func TestAdminReadsBatch_AuditLogServiceList_SuperAdminWritableAndAudited(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	superCtx := adminReadsCtx("tnt_1", "usr_super", "", true, "")
	wantWritableScope := store.Scope{TenantID: "tnt_1", UserID: "usr_super", ReadOnly: false}

	// Both store implementations (even when WithScopeReadBatch is available!) MUST keep the
	// super_admin path on writable WithScope and record listAuditLogs in the same transaction.
	var results []*AuditLogPage
	for _, mode := range adminReadsStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeAdminReadsFixture(now)
			st, base := mode.make(db)
			svc := NewAuditLogService(st, audit.NewRecorder(clocktest.New(now)))

			flt := AuditLogFilter{Action: "updateMember", Result: audit.ResultSuccess}
			got, err := svc.List(superCtx, flt, 10, "")
			if err != nil {
				t.Fatalf("super_admin AuditLogService.List: %v", err)
			}
			if base.batchCalls.Load() != 0 {
				t.Fatalf("AUDIT RED LINE VIOLATION: super_admin used WithScopeReadBatch (%d calls), must stay on writable WithScope", base.batchCalls.Load())
			}
			if base.withScopeCalls.Load() != 1 {
				t.Fatalf("withScopeCalls=%d, want 1", base.withScopeCalls.Load())
			}
			if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantWritableScope {
				t.Fatalf("withScopeScopes=%+v, want [%+v] (ReadOnly MUST be false)", base.withScopeScopes, wantWritableScope)
			}
			if db.listAuditLogsCalls.Load() != 1 || db.insertAuditLogCalls.Load() != 1 {
				t.Fatalf("queries list=%d insert=%d, want 1/1", db.listAuditLogsCalls.Load(), db.insertAuditLogCalls.Load())
			}
			if len(db.recordedAudits) != 1 {
				t.Fatalf("recordedAudits len=%d, want 1", len(db.recordedAudits))
			}
			rec := db.recordedAudits[0]
			if rec.TenantID != "tnt_1" || rec.ActorID != "usr_super" || rec.ActorRole != "super_admin" ||
				rec.Action != "listAuditLogs" || rec.ResourceType != "tenant" || rec.ResourceID != "tnt_1" ||
				rec.Result != audit.ResultSuccess {
				t.Fatalf("unexpected super_admin audit record: %+v", rec)
			}
			var params map[string]any
			if err := json.Unmarshal([]byte(rec.ParamsJSON), &params); err != nil {
				t.Fatalf("unmarshal audit params: %v", err)
			}
			if params["action"] != "updateMember" || params["result"] != audit.ResultSuccess {
				t.Fatalf("unexpected super_admin audit params: %+v", params)
			}
			if len(got.Items) != 1 || got.Items[0].ID != "aud_03" {
				t.Fatalf("unexpected super_admin AuditLogPage: %+v", got)
			}
			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("super_admin AuditLogService.List parity mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
	}

	t.Run("ReadErrorSkipsAuditWrite", func(t *testing.T) {
		boom := errors.New("audit read failed")
		db := makeAdminReadsFixture(now)
		db.listAuditLogsErr = boom
		st := &adminReadsBatchStore{adminReadsBaseStore: adminReadsBaseStore{db: db}}
		svc := NewAuditLogService(st, audit.NewRecorder(clocktest.New(now)))

		if _, err := svc.List(superCtx, AuditLogFilter{}, 10, ""); !errors.Is(err, boom) {
			t.Fatalf("err=%v, want %v", err, boom)
		}
		if db.insertAuditLogCalls.Load() != 0 {
			t.Fatalf("insertAuditLogCalls=%d on read failure, want 0", db.insertAuditLogCalls.Load())
		}
	})

	t.Run("AuditWriteErrorReturned", func(t *testing.T) {
		boom := errors.New("audit insert failed")
		db := makeAdminReadsFixture(now)
		db.insertAuditLogErr = boom
		st := &adminReadsBatchStore{adminReadsBaseStore: adminReadsBaseStore{db: db}}
		svc := NewAuditLogService(st, audit.NewRecorder(clocktest.New(now)))

		_, err := svc.List(superCtx, AuditLogFilter{}, 10, "")
		if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "list audit logs in tnt_1: ") {
			t.Fatalf("err=%v, want wrapped %v", err, boom)
		}
	})
}

// legacySAServiceList reproduces the pre-batch SAService.List implementation (WithScopeTx: 4 RTTs)
// with strictly symmetric auth, clock, query, and view-mapping work for apples-to-apples benchmarking.
func legacySAServiceList(ctx context.Context, s *SAService) ([]SAView, error) {
	var out []SAView
	err := s.manage(ctx, false, func(q *sqlc.Queries, sc tenantScope) error {
		rows, err := q.ListServiceAccounts(ctx, sqlc.ListServiceAccountsParams{Now: ts(s.clock.Now()), TenantID: sc.tenantID})
		if err != nil {
			return err
		}
		out = make([]SAView, 0, len(rows))
		for _, r := range rows {
			out = append(out, newSAView(r))
		}
		return nil
	})
	return out, err
}

// legacySAServiceListKeys reproduces the pre-batch SAService.ListKeys implementation (WithScopeTx: 5 RTTs)
// with strictly symmetric auth, clock, query, and view-mapping work for apples-to-apples benchmarking.
func legacySAServiceListKeys(ctx context.Context, s *SAService, id string) ([]APITokenView, error) {
	var out []APITokenView
	err := s.manage(ctx, false, func(q *sqlc.Queries, sc tenantScope) error {
		if _, err := q.GetServiceAccount(ctx, sqlc.GetServiceAccountParams{TenantID: sc.tenantID, ID: id}); err != nil {
			return notFoundIfNoRows(err)
		}
		rows, err := q.ListUserApiTokens(ctx, sqlc.ListUserApiTokensParams{UserID: id, Now: ts(s.clock.Now())})
		if err != nil {
			return err
		}
		out = newAPITokenViews(rows)
		return nil
	})
	return out, err
}

func BenchmarkAdminReadsBatch(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	adminCtx := adminReadsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false, "")
	memberCtx := adminReadsCtx("tnt_1", "usr_2", authz.Member, false, "")

	newBenchDB := func() *adminReadsFakeDB {
		db := makeAdminReadsFixture(now)
		db.skipHistory = true
		return db
	}
	report := func(b *testing.B, db *adminReadsFakeDB, st *adminReadsBaseStore) {
		b.Helper()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
		b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
		b.ReportMetric(float64(st.withScopeTxCalls.Load())/float64(b.N), "with_scope_tx_calls/op")
	}

	b.Run("SAService_List/Before_WithScopeTx_4RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &adminReadsFallbackStore{
			adminReadsBaseStore: adminReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSAService(st, nil, clocktest.New(now))

		b.ResetTimer()
		for range b.N {
			if _, err := legacySAServiceList(adminCtx, svc); err != nil {
				b.Fatalf("legacySAServiceList: %v", err)
			}
		}
		b.StopTimer()
		report(b, db, &st.adminReadsBaseStore)
	})

	b.Run("SAService_List/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
		db := newBenchDB()
		st := &adminReadsBatchStore{
			adminReadsBaseStore: adminReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSAService(st, nil, clocktest.New(now))

		b.ResetTimer()
		for range b.N {
			if _, err := svc.List(adminCtx); err != nil {
				b.Fatalf("SAService.List: %v", err)
			}
		}
		b.StopTimer()
		report(b, db, &st.adminReadsBaseStore)
	})

	b.Run("SAService_ListKeys/Before_WithScopeTx_5RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &adminReadsFallbackStore{
			adminReadsBaseStore: adminReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSAService(st, nil, clocktest.New(now))

		b.ResetTimer()
		for range b.N {
			if _, err := legacySAServiceListKeys(adminCtx, svc, "sa_01"); err != nil {
				b.Fatalf("legacySAServiceListKeys: %v", err)
			}
		}
		b.StopTimer()
		report(b, db, &st.adminReadsBaseStore)
	})

	b.Run("SAService_ListKeys/After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &adminReadsBatchStore{
			adminReadsBaseStore: adminReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSAService(st, nil, clocktest.New(now))

		b.ResetTimer()
		for range b.N {
			if _, err := svc.ListKeys(adminCtx, "sa_01"); err != nil {
				b.Fatalf("SAService.ListKeys: %v", err)
			}
		}
		b.StopTimer()
		report(b, db, &st.adminReadsBaseStore)
	})

	b.Run("MemberService_List/Before_WithScope_3RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &adminReadsFallbackStore{
			adminReadsBaseStore: adminReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewMemberService(st, nil, nil, clocktest.New(now), nil, nil, nil, nil)

		b.ResetTimer()
		for range b.N {
			if _, err := svc.List(memberCtx, "", nil, 20, ""); err != nil {
				b.Fatalf("MemberService.List: %v", err)
			}
		}
		b.StopTimer()
		report(b, db, &st.adminReadsBaseStore)
	})

	b.Run("MemberService_List/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
		db := newBenchDB()
		st := &adminReadsBatchStore{
			adminReadsBaseStore: adminReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewMemberService(st, nil, nil, clocktest.New(now), nil, nil, nil, nil)

		b.ResetTimer()
		for range b.N {
			if _, err := svc.List(memberCtx, "", nil, 20, ""); err != nil {
				b.Fatalf("MemberService.List: %v", err)
			}
		}
		b.StopTimer()
		report(b, db, &st.adminReadsBaseStore)
	})

	b.Run("AuditLogService_List_NonSuperAdmin/Before_WithScope_3RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &adminReadsFallbackStore{
			adminReadsBaseStore: adminReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewAuditLogService(st, audit.NewRecorder(clocktest.New(now)))

		b.ResetTimer()
		for range b.N {
			if _, err := svc.List(adminCtx, AuditLogFilter{}, 20, ""); err != nil {
				b.Fatalf("AuditLogService.List: %v", err)
			}
		}
		b.StopTimer()
		report(b, db, &st.adminReadsBaseStore)
	})

	b.Run("AuditLogService_List_NonSuperAdmin/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
		db := newBenchDB()
		st := &adminReadsBatchStore{
			adminReadsBaseStore: adminReadsBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewAuditLogService(st, audit.NewRecorder(clocktest.New(now)))

		b.ResetTimer()
		for range b.N {
			if _, err := svc.List(adminCtx, AuditLogFilter{}, 20, ""); err != nil {
				b.Fatalf("AuditLogService.List: %v", err)
			}
		}
		b.StopTimer()
		report(b, db, &st.adminReadsBaseStore)
	})
}
