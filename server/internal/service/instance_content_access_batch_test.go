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

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errContentAccessBatchQueued = errors.New("test: content access query queued into batch")

type contentAccessCapturedQuery struct {
	query string
	args  []any
}

type contentAccessCaptureRow struct{}

func (contentAccessCaptureRow) Scan(_ ...any) error { return errContentAccessBatchQueued }

type contentAccessCaptureDBTX struct {
	queries []contentAccessCapturedQuery
}

func (c *contentAccessCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, contentAccessCapturedQuery{query: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errContentAccessBatchQueued
}

func (c *contentAccessCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, contentAccessCapturedQuery{query: sql, args: append([]any(nil), args...)})
	return nil, errContentAccessBatchQueued
}

func (c *contentAccessCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, contentAccessCapturedQuery{query: sql, args: append([]any(nil), args...)})
	return contentAccessCaptureRow{}
}

type contentAccessReplayRow struct {
	inner   pgx.Row
	onError func(error)
}

func (r contentAccessReplayRow) Scan(dest ...any) error {
	err := r.inner.Scan(dest...)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) && r.onError != nil {
		r.onError(err)
	}
	return err
}

type contentAccessReplayDBTX struct {
	db        *contentAccessFakeDB
	captured  []contentAccessCapturedQuery
	used      int
	txAborted bool
}

func (r *contentAccessReplayDBTX) next(sql string) (contentAccessCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return contentAccessCapturedQuery{}, fmt.Errorf("store.WithScopeReadBatch: step issued more queries than queued (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	if q.query != sql {
		return contentAccessCapturedQuery{}, fmt.Errorf("store.WithScopeReadBatch: replay SQL mismatch: got %q, want %q", sql, q.query)
	}
	return q, nil
}

func (r *contentAccessReplayDBTX) Exec(ctx context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.next(sql)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.query, q.args...)
}

func (r *contentAccessReplayDBTX) Query(ctx context.Context, sql string, _ ...any) (pgx.Rows, error) {
	q, err := r.next(sql)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.query, q.args...)
}

func (r *contentAccessReplayDBTX) QueryRow(ctx context.Context, sql string, _ ...any) pgx.Row {
	q, err := r.next(sql)
	if err != nil {
		return instanceErrorRow{err: err}
	}
	return contentAccessReplayRow{
		inner: r.db.QueryRow(ctx, q.query, q.args...),
		onError: func(error) {
			r.txAborted = true
		},
	}
}

type contentAccessCountingDBTX struct {
	db     *contentAccessFakeDB
	onCall func()
}

func (c *contentAccessCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *contentAccessCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *contentAccessCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type contentAccessFakeDB struct {
	skipHistory bool

	accessRow sqlc.GetInstanceAccessRowRow
	accessErr error

	platformPolicyRaw []byte
	platformPolicyErr error

	tenantPolicyRaw []byte
	tenantPolicyErr error

	grant    *sqlc.BreakGlassGrant
	grantErr error

	membership    *sqlc.Membership
	membershipErr error

	projectRole    string
	projectRoleErr error

	runtimeVersions   map[string]sqlc.RuntimeVersion
	runtimeVersionErr error

	queries          atomic.Int64
	mu               sync.Mutex
	sqls             []string
	runtimeArgCalled []string
}

func (db *contentAccessFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected write exec in read-only GetContentAccess")
}

func (db *contentAccessFakeDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected multi-row query in GetContentAccess")
}

func (db *contentAccessFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return instanceErrorRow{err: err}
	}
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqls = append(db.sqls, query)
		db.mu.Unlock()
	}
	switch {
	case strings.Contains(query, "-- name: GetInstanceAccessRow "):
		if db.accessErr != nil {
			return instanceErrorRow{err: db.accessErr}
		}
		r := db.accessRow
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = r.ID
			*dest[1].(*string) = r.TenantID
			*dest[2].(*string) = r.ProjectID
			*dest[3].(*string) = r.OwnerID
			*dest[4].(*string) = r.State
			*dest[5].(*pgtype.Text) = r.NodeID
			*dest[6].(*string) = r.EnvironmentIDStatus
			*dest[7].(*string) = r.RuntimeVersionID
			*dest[8].(*pgtype.Text) = r.SandboxRuntimeVersionID
			*dest[9].(*pgtype.Text) = r.RuntimeRunOpID
			*dest[10].(*bool) = r.PolicyRemotePending
			*dest[11].(*int64) = r.PolicyGeneration
			*dest[12].(*int64) = r.RuntimeVersionMutationSeq
			*dest[13].(*string) = r.TenantStatus
			*dest[14].(*string) = r.ProjectStatus
			*dest[15].(*string) = r.MembershipStatus
			*dest[16].(*bool) = r.OwnerInProject
			return nil
		}}
	case strings.Contains(query, "-- name: GetPlatformT3Policy "):
		if db.platformPolicyErr != nil {
			return instanceErrorRow{err: db.platformPolicyErr}
		}
		raw := db.platformPolicyRaw
		if raw == nil {
			raw = []byte(`{"allowed_clients":["local-browser","remote"]}`)
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = append([]byte(nil), raw...)
			return nil
		}}
	case strings.Contains(query, "-- name: GetTenantT3Policy "):
		if db.tenantPolicyErr != nil {
			return instanceErrorRow{err: db.tenantPolicyErr}
		}
		raw := db.tenantPolicyRaw
		if raw == nil {
			raw = []byte(`{"allowed_clients":["local-browser","remote"]}`)
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = append([]byte(nil), raw...)
			return nil
		}}
	case strings.Contains(query, "-- name: GetActiveBreakGlassGrant "):
		if db.grantErr != nil {
			return instanceErrorRow{err: db.grantErr}
		}
		if db.grant == nil {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		g := *db.grant
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = g.ID
			*dest[1].(*string) = g.TenantID
			*dest[2].(*string) = g.ProjectID
			*dest[3].(*string) = g.InstanceID
			*dest[4].(*string) = g.OwnerID
			*dest[5].(*string) = g.RequesterID
			*dest[6].(*string) = g.Reason
			*dest[7].(*int32) = g.DurationMinutes
			*dest[8].(*bool) = g.IncludeFilesystem
			*dest[9].(*string) = g.ApprovalMode
			*dest[10].(*string) = g.Status
			*dest[11].(*pgtype.Timestamptz) = g.ApprovalDeadline
			*dest[12].(*pgtype.Timestamptz) = g.ActivatedAt
			*dest[13].(*pgtype.Timestamptz) = g.ExpiresAt
			*dest[14].(*pgtype.Timestamptz) = g.DecidedAt
			*dest[15].(*pgtype.Text) = g.DecidedBy
			*dest[16].(*pgtype.Timestamptz) = g.RevokedAt
			*dest[17].(*pgtype.Text) = g.RevokedBy
			*dest[18].(*bool) = g.SessionsRevoked
			*dest[19].(*pgtype.Timestamptz) = g.CreatedAt
			*dest[20].(*pgtype.Timestamptz) = g.UpdatedAt
			*dest[21].(*string) = g.Kind
			*dest[22].(*pgtype.Timestamptz) = g.LegacyResweepAfter
			*dest[23].(*pgtype.Timestamptz) = g.RevokeNextAttemptAt
			*dest[24].(*int32) = g.RevokeAttempts
			return nil
		}}
	case strings.Contains(query, "-- name: GetMembership "):
		if db.membershipErr != nil {
			return instanceErrorRow{err: db.membershipErr}
		}
		if db.membership == nil {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		m := *db.membership
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = m.TenantID
			*dest[1].(*string) = m.UserID
			*dest[2].(*string) = m.Role
			*dest[3].(*string) = m.Status
			*dest[4].(*pgtype.Timestamptz) = m.LastActiveAt
			*dest[5].(*pgtype.Timestamptz) = m.CreatedAt
			*dest[6].(*pgtype.Timestamptz) = m.UpdatedAt
			*dest[7].(*[]byte) = m.QuotaOverrides
			return nil
		}}
	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		if db.projectRoleErr != nil {
			return instanceErrorRow{err: db.projectRoleErr}
		}
		if db.projectRole == "" {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		role := db.projectRole
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}
	case strings.Contains(query, "-- name: GetRuntimeVersionByID "):
		rtID := ""
		if len(args) > 0 {
			rtID, _ = args[0].(string)
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.runtimeArgCalled = append(db.runtimeArgCalled, rtID)
			db.mu.Unlock()
		}
		if db.runtimeVersionErr != nil {
			return instanceErrorRow{err: db.runtimeVersionErr}
		}
		if rv, ok := db.runtimeVersions[rtID]; ok {
			return runtimeVersionTestRow{rv: rv}
		}
		return instanceErrorRow{err: pgx.ErrNoRows}
	default:
		return instanceErrorRow{err: fmt.Errorf("unexpected queryRow: %s", query)}
	}
}

type contentAccessBaseStore struct {
	db          *contentAccessFakeDB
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

func (s *contentAccessBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *contentAccessBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *contentAccessBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *contentAccessBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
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
	if err := fn(sqlc.New(&contentAccessCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }})); err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *contentAccessBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type contentAccessFallbackStore struct {
	contentAccessBaseStore
}

type contentAccessBatchStore struct {
	contentAccessBaseStore
	directBatchErr           func(scope store.Scope, call int64) error
	simulatePGCommitRollback bool
}

func (s *contentAccessBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &contentAccessCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errContentAccessBatchQueued) {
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
	call := s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	if s.directBatchErr != nil {
		if err := s.directBatchErr(scope, call); err != nil {
			s.addRTT(1)
			return err
		}
	}

	s.addRTT(1)

	repDB := &contentAccessReplayDBTX{db: s.db, captured: capDB.queries}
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
	if s.simulatePGCommitRollback && repDB.txAborted {
		return fmt.Errorf("commit tx: %w", pgx.ErrTxCommitRollback)
	}
	return nil
}

func getContentAccessLegacy(ctx context.Context, s *InstanceService, instanceID string, gate EnvironmentGate) (*InstanceContentAccess, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	expected, err := parseExpectedContentAccess(ctx)
	if err != nil {
		return nil, err
	}
	var (
		row sqlc.GetInstanceAccessRowRow
		dec instanceAccessDecision
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		row, dec, err = loadAccessDecision(ctx, q, sc.TenantID, instanceID, p.UserID, s.clock.Now(), false)
		if err != nil {
			return err
		}
		if dec.Reason == accessReasonTenantSuspended {
			return errs.New(errs.CodeTenantSuspended, "tenant is suspended")
		}
		if dec.Reason != accessReasonAllowed || (dec.Kind != instanceAccessOwner && dec.Kind != instanceAccessShare) {
			return errs.NotFound("instance")
		}
		state := domain.InstanceState(row.State)
		if state == domain.StateDeletePending || state == domain.StateDeleting || state == domain.StatePurged {
			return errs.NotFound("instance")
		}
		actual := string(dec.Kind)
		if dec.Grant != nil {
			actual += "/" + dec.Grant.ID
		}
		if expected != "" && expected != actual {
			return errs.NotFound("instance")
		}
		return checkClientVersionForInstance(ctx, q, sqlc.AgentInstance{
			ID: row.ID, TenantID: row.TenantID, RuntimeVersionID: row.RuntimeVersionID,
			SandboxRuntimeVersionID: row.SandboxRuntimeVersionID, PolicyRemotePending: row.PolicyRemotePending,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("content access for %s: %w", instanceID, err)
	}
	status, pending := domain.EnvironmentIDStatusFor(gate.rollout, row.EnvironmentIDStatus)
	inst := InstanceContentAccessInstance{
		State:                row.State,
		EnvironmentID:        envid.ForInstance(row.ID),
		EnvironmentIDStatus:  status,
		EnvironmentIDPending: pending,
	}
	if gate.url != nil {
		inst.EnvironmentURL = gate.url(row.ID)
	}
	out := &InstanceContentAccess{Instance: inst}
	if dec.Kind == instanceAccessOwner {
		out.Access = string(instanceAccessOwner)
		out.Scopes = slices.Clone(oginit.MemberScopes)
		return out, nil
	}
	out.Access = string(instanceAccessShare)
	out.Scopes = domain.BreakGlassScopes(dec.Grant.IncludeFilesystem)
	out.GrantID = dec.Grant.ID
	if dec.Grant.ExpiresAt.Valid {
		exp := dec.Grant.ExpiresAt.Time.UTC()
		out.ExpiresAt = &exp
	}
	return out, nil
}

func defaultContentAccessRow() sqlc.GetInstanceAccessRowRow {
	return sqlc.GetInstanceAccessRowRow{
		ID:                  "ins_1",
		TenantID:            "tnt_1",
		ProjectID:           "prj_1",
		OwnerID:             "usr_owner",
		State:               string(domain.StateRunning),
		EnvironmentIDStatus: domain.EnvironmentIDApplied,
		RuntimeVersionID:    "rtv_base",
		TenantStatus:        "active",
		ProjectStatus:       "active",
		MembershipStatus:    "active",
		OwnerInProject:      true,
	}
}

func defaultShareGrant(now time.Time, requesterID string, includeFS bool) *sqlc.BreakGlassGrant {
	return &sqlc.BreakGlassGrant{
		ID:                accessTestGrantID,
		TenantID:          "tnt_1",
		ProjectID:         "prj_1",
		InstanceID:        "ins_1",
		OwnerID:           "usr_owner",
		RequesterID:       requesterID,
		IncludeFilesystem: includeFS,
		Status:            domain.BreakGlassActive,
		ExpiresAt:         pgtype.Timestamptz{Time: now.Add(2 * time.Hour), Valid: true},
		Kind:              domain.GrantKindShare,
	}
}

func defaultActiveMembership(userID, role string) *sqlc.Membership {
	return &sqlc.Membership{
		TenantID: "tnt_1",
		UserID:   userID,
		Role:     role,
		Status:   "active",
	}
}

func contentAccessCtx(callerID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: callerID, SessionID: "ses_1"})
	return tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.Member})
}

func mustJSONBytes(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

func assertContentAccessErrorParity(t *testing.T, label string, got, want error) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("%s: err presence mismatch: got=%v, want=%v", label, got, want)
	}
	if got == nil {
		return
	}
	if got.Error() != want.Error() {
		t.Fatalf("%s: err text mismatch: got=%q, want=%q", label, got.Error(), want.Error())
	}
	gotApp, wantApp := errs.From(got), errs.From(want)
	if gotApp.Code != wantApp.Code || gotApp.Message != wantApp.Message {
		t.Fatalf("%s: app err mismatch: got=(%s, %q), want=(%s, %q)", label, gotApp.Code, gotApp.Message, wantApp.Code, wantApp.Message)
	}
	if !reflect.DeepEqual(gotApp.Details, wantApp.Details) {
		t.Fatalf("%s: app err details mismatch: got=%#v, want=%#v", label, gotApp.Details, wantApp.Details)
	}
}

func TestGetContentAccessReadBatchParity(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_800_000_000, 0).UTC()
	gate := EnvironmentGate{
		rollout: domain.EnvironmentIDRolloutComplete,
		url:     func(id string) string { return "https://" + id + ".env.example.com" },
	}
	gateNoURL := EnvironmentGate{rollout: domain.EnvironmentIDRolloutComplete}
	otherGrantID := "bkg_01m905xemfyzgvfw5b4q8gkjh0"

	nonRunnablePlatform := mustJSONBytes(t, map[string]any{"allowed_clients": []string{"local-browser"}})
	remoteDisabledTenant := mustJSONBytes(t, map[string]any{"allowed_clients": []string{"local-browser"}})
	nonRunnableTenant := mustJSONBytes(t, map[string]any{"allowed_clients": []string{"remote"}})

	type scenario struct {
		name              string
		callerID          string
		mutateCtx         func(context.Context) context.Context
		gate              EnvironmentGate
		makeDB            func() *contentAccessFakeDB
		wantCode          errs.Code
		wantReason        string
		wantAccess        string
		wantBatchCalls    int64
		wantBatchRTTs     int64
		wantRuntimeArg    string
		wantNoRuntimeCall bool
	}

	scenarios := []scenario{
		{
			name:     "owner running without client version uses 1 RTT",
			callerID: "usr_owner",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{accessRow: defaultContentAccessRow()}
			},
			wantAccess:        "owner",
			wantBatchCalls:    1,
			wantBatchRTTs:     1,
			wantNoRuntimeCall: true,
		},
		{
			name:     "owner hibernated without URL gate",
			callerID: "usr_owner",
			gate:     gateNoURL,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.State = string(domain.StateHibernated)
				return &contentAccessFakeDB{accessRow: r}
			},
			wantAccess:        "owner",
			wantBatchCalls:    1,
			wantBatchRTTs:     1,
			wantNoRuntimeCall: true,
		},
		{
			name:     "owner pending rollout",
			callerID: "usr_owner",
			gate:     gate.Pending(),
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.EnvironmentIDStatus = domain.EnvironmentIDConfirming
				return &contentAccessFakeDB{accessRow: r}
			},
			wantAccess:     "owner",
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "owner expected_access matches owner",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithExpectedContentAccessRaw(ctx, "expected_access=owner")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{accessRow: defaultContentAccessRow()}
			},
			wantAccess:     "owner",
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "owner expected_access mismatch share returns NOT_FOUND in 1 RTT",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithExpectedContentAccessRaw(ctx, "expected_access=share/"+accessTestGrantID)
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{accessRow: defaultContentAccessRow()}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "invalid expected_access fails before DB",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithExpectedContentAccessRaw(ctx, "expected_access=invalid")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{accessRow: defaultContentAccessRow()}
			},
			wantCode:       errs.CodeInvalidArgument,
			wantBatchCalls: 0,
			wantBatchRTTs:  0,
		},
		{
			name:     "owner suspended tenant returns TENANT_SUSPENDED in 1 RTT",
			callerID: "usr_owner",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.TenantStatus = "suspended"
				return &contentAccessFakeDB{accessRow: r}
			},
			wantCode:       errs.CodeTenantSuspended,
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "owner archived project returns NOT_FOUND",
			callerID: "usr_owner",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.ProjectStatus = "archived"
				return &contentAccessFakeDB{accessRow: r}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "owner membership disabled returns NOT_FOUND",
			callerID: "usr_owner",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.MembershipStatus = "disabled"
				return &contentAccessFakeDB{accessRow: r}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "owner removed from project returns NOT_FOUND",
			callerID: "usr_owner",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.OwnerInProject = false
				return &contentAccessFakeDB{accessRow: r}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "owner delete_pending returns NOT_FOUND",
			callerID: "usr_owner",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.State = string(domain.StateDeletePending)
				return &contentAccessFakeDB{accessRow: r}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "owner deleting returns NOT_FOUND",
			callerID: "usr_owner",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.State = string(domain.StateDeleting)
				return &contentAccessFakeDB{accessRow: r}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "owner purged returns NOT_FOUND",
			callerID: "usr_owner",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.State = string(domain.StatePurged)
				return &contentAccessFakeDB{accessRow: r}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 1,
			wantBatchRTTs:  1,
		},
		{
			name:     "owner PolicyRemotePending blocked in 1 RTT",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.0.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.PolicyRemotePending = true
				return &contentAccessFakeDB{accessRow: r}
			},
			wantCode:          errs.CodeT3PolicyBlocked,
			wantReason:        "policy_generation_pending",
			wantBatchCalls:    1,
			wantBatchRTTs:     1,
			wantNoRuntimeCall: true,
		},
		{
			name:     "owner T3 policy not runnable blocked in 1 RTT",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.0.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:         defaultContentAccessRow(),
					platformPolicyRaw: nonRunnablePlatform,
					tenantPolicyRaw:   nonRunnableTenant,
				}
			},
			wantCode:          errs.CodeT3PolicyBlocked,
			wantReason:        "policy_not_runnable",
			wantBatchCalls:    1,
			wantBatchRTTs:     1,
			wantNoRuntimeCall: true,
		},
		{
			name:     "owner T3 remote client disabled blocked in 1 RTT",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.0.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:       defaultContentAccessRow(),
					tenantPolicyRaw: remoteDisabledTenant,
				}
			},
			wantCode:          errs.CodeT3PolicyBlocked,
			wantReason:        "remote_client_disabled",
			wantBatchCalls:    1,
			wantBatchRTTs:     1,
			wantNoRuntimeCall: true,
		},
		{
			name:     "owner client version meets minimum uses 2 RTTs and base runtime",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.1.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow: defaultContentAccessRow(),
					runtimeVersions: map[string]sqlc.RuntimeVersion{
						"rtv_base": {ID: "rtv_base", MinClientVersion: "2.0.0"},
					},
				}
			},
			wantAccess:     "owner",
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
			wantRuntimeArg: "rtv_base",
		},
		{
			name:     "owner client version below minimum rejected with upgrade required",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "1.9.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow: defaultContentAccessRow(),
					runtimeVersions: map[string]sqlc.RuntimeVersion{
						"rtv_base": {ID: "rtv_base", MinClientVersion: "2.0.0"},
					},
				}
			},
			wantCode:       errs.CodeClientUpgradeRequired,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
			wantRuntimeArg: "rtv_base",
		},
		{
			name:     "owner SandboxRuntimeVersionID takes precedence over RuntimeVersionID",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.5.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_sandbox", Valid: true}
				return &contentAccessFakeDB{
					accessRow: r,
					runtimeVersions: map[string]sqlc.RuntimeVersion{
						"rtv_base":    {ID: "rtv_base", MinClientVersion: "1.0.0"},
						"rtv_sandbox": {ID: "rtv_sandbox", MinClientVersion: "3.0.0"},
					},
				}
			},
			wantCode:       errs.CodeClientUpgradeRequired,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
			wantRuntimeArg: "rtv_sandbox",
		},
		{
			name:     "owner invalid client version with empty MinClientVersion allowed",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "not-a-semver")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow: defaultContentAccessRow(),
					runtimeVersions: map[string]sqlc.RuntimeVersion{
						"rtv_base": {ID: "rtv_base", MinClientVersion: ""},
					},
				}
			},
			wantAccess:     "owner",
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
			wantRuntimeArg: "rtv_base",
		},
		{
			name:     "owner invalid client version with valid MinClientVersion rejected",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "not-a-semver")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow: defaultContentAccessRow(),
					runtimeVersions: map[string]sqlc.RuntimeVersion{
						"rtv_base": {ID: "rtv_base", MinClientVersion: "2.0.0"},
					},
				}
			},
			wantCode:       errs.CodeInvalidArgument,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
			wantRuntimeArg: "rtv_base",
		},
		{
			name:     "owner ambiguous client version fails in 1 RTT without runtime query",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.0.0, 2.1.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{accessRow: defaultContentAccessRow()}
			},
			wantCode:          errs.CodeInvalidArgument,
			wantBatchCalls:    1,
			wantBatchRTTs:     1,
			wantNoRuntimeCall: true,
		},
		{
			name:     "owner invalid gateway version binding fails in 1 RTT without runtime query",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return gateway.WithBinding(ctx, InstanceRoute{
					Version: domain.ClientVersionEvidence{State: "bogus"},
				})
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{accessRow: defaultContentAccessRow()}
			},
			wantCode:          errs.CodeUnauthenticated,
			wantBatchCalls:    1,
			wantBatchRTTs:     1,
			wantNoRuntimeCall: true,
		},
		{
			name:     "share active with filesystem uses 2 RTTs",
			callerID: "usr_share",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantAccess:        "share",
			wantBatchCalls:    2,
			wantBatchRTTs:     2,
			wantNoRuntimeCall: true,
		},
		{
			name:     "share active without filesystem and matching expected_access",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithExpectedContentAccessRaw(ctx, "expected_access=share/"+accessTestGrantID)
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       defaultShareGrant(now, "usr_share", false),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantAccess:     "share",
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "share expected_access mismatch wrong grant ID returns NOT_FOUND",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithExpectedContentAccessRaw(ctx, "expected_access=share/"+otherGrantID)
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "share expected_access owner mismatch returns NOT_FOUND without runtime query",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithExpectedContentAccessRaw(WithClientVersion(ctx, "2.0.0"), "expected_access=owner")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:          errs.CodeNotFound,
			wantBatchCalls:    2,
			wantBatchRTTs:     2,
			wantNoRuntimeCall: true,
		},
		{
			name:     "share with client version allowed pipelines runtime check into Batch 2 (2 RTTs total)",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.5.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_sandbox", Valid: true}
				return &contentAccessFakeDB{
					accessRow:   r,
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
					runtimeVersions: map[string]sqlc.RuntimeVersion{
						"rtv_sandbox": {ID: "rtv_sandbox", MinClientVersion: "2.0.0"},
					},
				}
			},
			wantAccess:     "share",
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
			wantRuntimeArg: "rtv_sandbox",
		},
		{
			name:     "share with client version below minimum rejected in 2 RTTs",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "1.0.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
					runtimeVersions: map[string]sqlc.RuntimeVersion{
						"rtv_base": {ID: "rtv_base", MinClientVersion: "2.0.0"},
					},
				}
			},
			wantCode:       errs.CodeClientUpgradeRequired,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
			wantRuntimeArg: "rtv_base",
		},
		{
			name:     "share with suspended tenant returns TENANT_SUSPENDED even if expected_access is owner",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithExpectedContentAccessRaw(ctx, "expected_access=owner")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.TenantStatus = "suspended"
				return &contentAccessFakeDB{
					accessRow:   r,
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:          errs.CodeTenantSuspended,
			wantBatchCalls:    2,
			wantBatchRTTs:     2,
			wantNoRuntimeCall: true,
		},
		{
			name:     "non-member on suspended tenant returns NOT_FOUND not TENANT_SUSPENDED",
			callerID: "usr_stranger",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.TenantStatus = "suspended"
				return &contentAccessFakeDB{accessRow: r}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "share with archived project returns NOT_FOUND",
			callerID: "usr_share",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.ProjectStatus = "archived"
				return &contentAccessFakeDB{
					accessRow:   r,
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "share with owner removed from project returns NOT_FOUND",
			callerID: "usr_share",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.OwnerInProject = false
				return &contentAccessFakeDB{
					accessRow:   r,
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "share grantee removed from project returns NOT_FOUND",
			callerID: "usr_share",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:  defaultContentAccessRow(),
					grant:      defaultShareGrant(now, "usr_share", true),
					membership: defaultActiveMembership("usr_share", authz.Member),
				}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "share grantee membership inactive returns NOT_FOUND",
			callerID: "usr_share",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				m := defaultActiveMembership("usr_share", authz.Member)
				m.Status = "disabled"
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  m,
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "share grantee membership missing returns NOT_FOUND",
			callerID: "usr_share",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       defaultShareGrant(now, "usr_share", true),
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "break_glass grant rejected on content-access",
			callerID: "usr_admin",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				g := defaultShareGrant(now, "usr_admin", true)
				g.Kind = domain.GrantKindBreakGlass
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       g,
					membership:  defaultActiveMembership("usr_admin", authz.TenantAdmin),
					projectRole: authz.ProjectAdmin,
				}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "expired share grant rejected",
			callerID: "usr_share",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				g := defaultShareGrant(now, "usr_share", true)
				g.ExpiresAt = pgtype.Timestamptz{Time: now, Valid: true}
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       g,
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "share grant with mismatched owner rejected",
			callerID: "usr_share",
			gate:     gate,
			makeDB: func() *contentAccessFakeDB {
				g := defaultShareGrant(now, "usr_share", true)
				g.OwnerID = "usr_old_owner"
				return &contentAccessFakeDB{
					accessRow:   defaultContentAccessRow(),
					grant:       g,
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:       errs.CodeNotFound,
			wantBatchCalls: 2,
			wantBatchRTTs:  2,
		},
		{
			name:     "share PolicyRemotePending blocked without runtime query",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.0.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.PolicyRemotePending = true
				return &contentAccessFakeDB{
					accessRow:   r,
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
			wantCode:          errs.CodeT3PolicyBlocked,
			wantReason:        "policy_generation_pending",
			wantBatchCalls:    2,
			wantBatchRTTs:     2,
			wantNoRuntimeCall: true,
		},
		{
			name:     "share T3 remote client disabled blocked without runtime query",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.0.0")
			},
			gate: gate,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:       defaultContentAccessRow(),
					tenantPolicyRaw: remoteDisabledTenant,
					grant:           defaultShareGrant(now, "usr_share", true),
					membership:      defaultActiveMembership("usr_share", authz.Member),
					projectRole:     authz.ProjectMember,
				}
			},
			wantCode:          errs.CodeT3PolicyBlocked,
			wantReason:        "remote_client_disabled",
			wantBatchCalls:    2,
			wantBatchRTTs:     2,
			wantNoRuntimeCall: true,
		},
	}

	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := contentAccessCtx(tc.callerID)
			if tc.mutateCtx != nil {
				ctx = tc.mutateCtx(ctx)
			}

			legacyDB := tc.makeDB()
			legacyStore := &contentAccessFallbackStore{contentAccessBaseStore: contentAccessBaseStore{db: legacyDB}}
			legacySvc := &InstanceService{store: legacyStore, clock: fixedClock(now)}
			legacyOut, legacyErr := getContentAccessLegacy(ctx, legacySvc, "ins_1", tc.gate)

			batchDB := tc.makeDB()
			batchStore := &contentAccessBatchStore{contentAccessBaseStore: contentAccessBaseStore{db: batchDB}}
			batchSvc := &InstanceService{store: batchStore, clock: fixedClock(now)}
			batchOut, batchErr := batchSvc.GetContentAccess(ctx, "ins_1", tc.gate)

			fallbackDB := tc.makeDB()
			fallbackStore := &contentAccessFallbackStore{contentAccessBaseStore: contentAccessBaseStore{db: fallbackDB}}
			fallbackSvc := &InstanceService{store: fallbackStore, clock: fixedClock(now)}
			fallbackOut, fallbackErr := fallbackSvc.GetContentAccess(ctx, "ins_1", tc.gate)

			assertContentAccessErrorParity(t, "WithScopeReadBatch vs Legacy", batchErr, legacyErr)
			assertContentAccessErrorParity(t, "FallbackWithScope vs Legacy", fallbackErr, legacyErr)
			if !reflect.DeepEqual(batchOut, legacyOut) {
				t.Fatalf("WithScopeReadBatch output mismatch:\ngot:  %+v\nwant: %+v", batchOut, legacyOut)
			}
			if !reflect.DeepEqual(fallbackOut, legacyOut) {
				t.Fatalf("FallbackWithScope output mismatch:\ngot:  %+v\nwant: %+v", fallbackOut, legacyOut)
			}

			if tc.wantCode != "" {
				if batchErr == nil || errs.From(batchErr).Code != tc.wantCode {
					t.Fatalf("err = %v, want code %s", batchErr, tc.wantCode)
				}
				if tc.wantReason != "" {
					if gotReason, _ := errs.From(batchErr).Details["reason"].(string); gotReason != tc.wantReason {
						t.Fatalf("reason = %q, want %q", gotReason, tc.wantReason)
					}
				}
			} else {
				if batchErr != nil {
					t.Fatalf("unexpected err: %v", batchErr)
				}
				if batchOut.Access != tc.wantAccess {
					t.Fatalf("Access = %q, want %q", batchOut.Access, tc.wantAccess)
				}
			}

			if batchStore.batchCalls.Load() != tc.wantBatchCalls {
				t.Fatalf("batchCalls = %d, want %d", batchStore.batchCalls.Load(), tc.wantBatchCalls)
			}
			if batchStore.rtts.Load() != tc.wantBatchRTTs {
				t.Fatalf("batch RTTs = %d, want %d", batchStore.rtts.Load(), tc.wantBatchRTTs)
			}
			for i, sc := range batchStore.batchScopes {
				if sc.TenantID != "tnt_1" || sc.UserID != tc.callerID || !sc.ReadOnly || !sc.RepeatableRead || sc.Platform {
					t.Fatalf("batchScope[%d] = %+v, want TenantID=tnt_1 UserID=%s ReadOnly=true RepeatableRead=true Platform=false",
						i, sc, tc.callerID)
				}
			}
			if tc.wantRuntimeArg != "" {
				if !slices.Equal(batchDB.runtimeArgCalled, []string{tc.wantRuntimeArg}) {
					t.Fatalf("runtimeArgCalled (batch) = %v, want [%s]", batchDB.runtimeArgCalled, tc.wantRuntimeArg)
				}
				if !slices.Equal(fallbackDB.runtimeArgCalled, []string{tc.wantRuntimeArg}) {
					t.Fatalf("runtimeArgCalled (fallback) = %v, want [%s]", fallbackDB.runtimeArgCalled, tc.wantRuntimeArg)
				}
			}
			if tc.wantNoRuntimeCall {
				if len(batchDB.runtimeArgCalled) != 0 {
					t.Fatalf("unexpected GetRuntimeVersionByID calls (batch): %v", batchDB.runtimeArgCalled)
				}
				if len(fallbackDB.runtimeArgCalled) != 0 {
					t.Fatalf("unexpected GetRuntimeVersionByID calls (fallback): %v", fallbackDB.runtimeArgCalled)
				}
			}
		})
	}
}

func TestGetContentAccessReadBatchErrorPrecedence(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_800_000_000, 0).UTC()
	gate := EnvironmentGate{rollout: domain.EnvironmentIDRolloutComplete}
	errAccess := errors.New("access row boom")
	errPlat := errors.New("platform policy boom")
	errTen := errors.New("tenant policy boom")
	errGrant := errors.New("grant boom")
	errMem := errors.New("membership boom")
	errProjRole := errors.New("project role boom")
	errRuntime := errors.New("runtime version boom")
	errDirect := errors.New("begin tx boom")

	type errCase struct {
		name           string
		callerID       string
		mutateCtx      func(context.Context) context.Context
		makeDB         func() *contentAccessFakeDB
		simulatePGRoll bool
		wantErrTarget  error
		wantCode       errs.Code
		wantSubstr     string
	}

	cases := []errCase{
		{
			name:     "GetInstanceAccessRow ErrNoRows beats policy DB errors",
			callerID: "usr_owner",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessErr:         pgx.ErrNoRows,
					platformPolicyErr: errPlat,
					tenantPolicyErr:   errTen,
				}
			},
			wantCode: errs.CodeNotFound,
		},
		{
			name:     "GetInstanceAccessRow DB error beats policy DB errors",
			callerID: "usr_owner",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessErr:         errAccess,
					platformPolicyErr: errPlat,
					tenantPolicyErr:   errTen,
				}
			},
			wantErrTarget: errAccess,
		},
		{
			name:     "owner suspended tenant beats platform policy DB error",
			callerID: "usr_owner",
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.TenantStatus = "suspended"
				return &contentAccessFakeDB{accessRow: r, platformPolicyErr: errPlat}
			},
			wantCode: errs.CodeTenantSuspended,
		},
		{
			name:     "owner PolicyRemotePending beats platform policy DB error",
			callerID: "usr_owner",
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.PolicyRemotePending = true
				return &contentAccessFakeDB{accessRow: r, platformPolicyErr: errPlat}
			},
			wantCode: errs.CodeT3PolicyBlocked,
		},
		{
			name:     "owner platform policy DB error beats tenant policy DB error",
			callerID: "usr_owner",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:         defaultContentAccessRow(),
					platformPolicyErr: errPlat,
					tenantPolicyErr:   errTen,
				}
			},
			wantErrTarget: errPlat,
		},
		{
			name:     "owner platform policy ErrNoRows returns raw ErrNoRows",
			callerID: "usr_owner",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:         defaultContentAccessRow(),
					platformPolicyErr: pgx.ErrNoRows,
				}
			},
			wantErrTarget: pgx.ErrNoRows,
		},
		{
			name:     "owner platform policy invalid JSON beats tenant policy DB error",
			callerID: "usr_owner",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:         defaultContentAccessRow(),
					platformPolicyRaw: []byte(`{bad json`),
					tenantPolicyErr:   errTen,
				}
			},
			wantSubstr: "content access for ins_1:",
		},
		{
			name:     "owner tenant policy ErrNoRows maps to NotFound tenant",
			callerID: "usr_owner",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:       defaultContentAccessRow(),
					tenantPolicyErr: pgx.ErrNoRows,
				}
			},
			wantCode:   errs.CodeNotFound,
			wantSubstr: "tenant not found",
		},
		{
			name:     "owner tenant policy DB error propagates",
			callerID: "usr_owner",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:       defaultContentAccessRow(),
					tenantPolicyErr: errTen,
				}
			},
			wantErrTarget: errTen,
		},
		{
			name:     "owner runtime version DB error propagates with load runtime wrapper",
			callerID: "usr_owner",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.0.0")
			},
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:         defaultContentAccessRow(),
					runtimeVersionErr: errRuntime,
				}
			},
			wantErrTarget: errRuntime,
			wantSubstr:    "load runtime rtv_base for client version check:",
		},
		{
			name:           "non-owner without grant ignores platform policy DB error even with PG commit rollback",
			callerID:       "usr_stranger",
			simulatePGRoll: true,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:         defaultContentAccessRow(),
					platformPolicyErr: errPlat,
				}
			},
			wantCode: errs.CodeNotFound,
		},
		{
			name:           "non-owner share with PolicyRemotePending ignores platform policy DB error even with PG commit rollback",
			callerID:       "usr_share",
			simulatePGRoll: true,
			makeDB: func() *contentAccessFakeDB {
				r := defaultContentAccessRow()
				r.PolicyRemotePending = true
				return &contentAccessFakeDB{
					accessRow:         r,
					platformPolicyErr: errPlat,
					grant:             defaultShareGrant(now, "usr_share", true),
					membership:        defaultActiveMembership("usr_share", authz.Member),
					projectRole:       authz.ProjectMember,
				}
			},
			wantCode: errs.CodeT3PolicyBlocked,
		},
		{
			name:           "non-owner valid share surfaces platform policy DB error even with PG commit rollback",
			callerID:       "usr_share",
			simulatePGRoll: true,
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:         defaultContentAccessRow(),
					platformPolicyErr: errPlat,
					grant:             defaultShareGrant(now, "usr_share", true),
					membership:        defaultActiveMembership("usr_share", authz.Member),
					projectRole:       authz.ProjectMember,
				}
			},
			wantErrTarget: errPlat,
		},
		{
			name:     "non-owner valid share tenant policy ErrNoRows maps to NotFound tenant",
			callerID: "usr_share",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:       defaultContentAccessRow(),
					tenantPolicyErr: pgx.ErrNoRows,
					grant:           defaultShareGrant(now, "usr_share", true),
					membership:      defaultActiveMembership("usr_share", authz.Member),
					projectRole:     authz.ProjectMember,
				}
			},
			wantCode:   errs.CodeNotFound,
			wantSubstr: "tenant not found",
		},
		{
			name:     "non-owner grant DB error propagates",
			callerID: "usr_share",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow: defaultContentAccessRow(),
					grantErr:  errGrant,
				}
			},
			wantErrTarget: errGrant,
		},
		{
			name:     "non-owner membership DB error propagates",
			callerID: "usr_share",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:     defaultContentAccessRow(),
					grant:         defaultShareGrant(now, "usr_share", true),
					membershipErr: errMem,
				}
			},
			wantErrTarget: errMem,
		},
		{
			name:     "non-owner project role DB error propagates",
			callerID: "usr_share",
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:      defaultContentAccessRow(),
					grant:          defaultShareGrant(now, "usr_share", true),
					membership:     defaultActiveMembership("usr_share", authz.Member),
					projectRoleErr: errProjRole,
				}
			},
			wantErrTarget: errProjRole,
		},
		{
			name:     "non-owner share expected mismatch beats runtime version DB error",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithExpectedContentAccessRaw(WithClientVersion(ctx, "2.0.0"), "expected_access=share/bkg_01m905xemfyzgvfw5b4q8gkjh0")
			},
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:         defaultContentAccessRow(),
					grant:             defaultShareGrant(now, "usr_share", true),
					membership:        defaultActiveMembership("usr_share", authz.Member),
					projectRole:       authz.ProjectMember,
					runtimeVersionErr: errRuntime,
				}
			},
			wantCode: errs.CodeNotFound,
		},
		{
			name:     "non-owner valid share runtime version DB error propagates",
			callerID: "usr_share",
			mutateCtx: func(ctx context.Context) context.Context {
				return WithClientVersion(ctx, "2.0.0")
			},
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					accessRow:         defaultContentAccessRow(),
					grant:             defaultShareGrant(now, "usr_share", true),
					membership:        defaultActiveMembership("usr_share", authz.Member),
					projectRole:       authz.ProjectMember,
					runtimeVersionErr: errRuntime,
				}
			},
			wantErrTarget: errRuntime,
			wantSubstr:    "load runtime rtv_base for client version check:",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := contentAccessCtx(tc.callerID)
			if tc.mutateCtx != nil {
				ctx = tc.mutateCtx(ctx)
			}

			legacySvc := &InstanceService{
				store: &contentAccessFallbackStore{contentAccessBaseStore: contentAccessBaseStore{db: tc.makeDB()}},
				clock: fixedClock(now),
			}
			_, legacyErr := getContentAccessLegacy(ctx, legacySvc, "ins_1", gate)

			batchSvc := &InstanceService{
				store: &contentAccessBatchStore{
					contentAccessBaseStore:   contentAccessBaseStore{db: tc.makeDB()},
					simulatePGCommitRollback: tc.simulatePGRoll,
				},
				clock: fixedClock(now),
			}
			_, batchErr := batchSvc.GetContentAccess(ctx, "ins_1", gate)

			fallbackSvc := &InstanceService{
				store: &contentAccessFallbackStore{contentAccessBaseStore: contentAccessBaseStore{db: tc.makeDB()}},
				clock: fixedClock(now),
			}
			_, fallbackErr := fallbackSvc.GetContentAccess(ctx, "ins_1", gate)

			assertContentAccessErrorParity(t, "WithScopeReadBatch vs Legacy", batchErr, legacyErr)
			assertContentAccessErrorParity(t, "FallbackWithScope vs Legacy", fallbackErr, legacyErr)

			if tc.wantErrTarget != nil && !errors.Is(batchErr, tc.wantErrTarget) {
				t.Fatalf("err = %v, want errors.Is(%v)", batchErr, tc.wantErrTarget)
			}
			if tc.wantCode != "" && errs.From(batchErr).Code != tc.wantCode {
				t.Fatalf("code = %s, want %s (err=%v)", errs.From(batchErr).Code, tc.wantCode, batchErr)
			}
			if tc.wantSubstr != "" && !strings.Contains(batchErr.Error(), tc.wantSubstr) {
				t.Fatalf("err = %q, want substring %q", batchErr.Error(), tc.wantSubstr)
			}
		})
	}

	t.Run("DirectBatchErrorPropagates", func(t *testing.T) {
		t.Parallel()
		st := &contentAccessBatchStore{
			contentAccessBaseStore: contentAccessBaseStore{db: &contentAccessFakeDB{accessRow: defaultContentAccessRow()}},
			directBatchErr:         func(store.Scope, int64) error { return errDirect },
		}
		svc := &InstanceService{store: st, clock: fixedClock(now)}
		_, err := svc.GetContentAccess(contentAccessCtx("usr_owner"), "ins_1", gate)
		if !errors.Is(err, errDirect) {
			t.Fatalf("err = %v, want errors.Is(%v)", err, errDirect)
		}
		if !strings.Contains(err.Error(), "content access for ins_1:") {
			t.Fatalf("err = %q, want content access wrapper", err.Error())
		}
	})

	t.Run("CanceledContextDoesZeroQueries", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(contentAccessCtx("usr_owner"))
		cancel()
		db := &contentAccessFakeDB{accessRow: defaultContentAccessRow()}
		st := &contentAccessBatchStore{contentAccessBaseStore: contentAccessBaseStore{db: db}}
		svc := &InstanceService{store: st, clock: fixedClock(now)}
		_, err := svc.GetContentAccess(ctx, "ins_1", gate)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if db.queries.Load() != 0 {
			t.Fatalf("queries = %d, want 0", db.queries.Load())
		}
	})

	t.Run("MissingScopeOrPrincipalSkipsStore", func(t *testing.T) {
		t.Parallel()
		db := &contentAccessFakeDB{accessRow: defaultContentAccessRow()}
		st := &contentAccessBatchStore{contentAccessBaseStore: contentAccessBaseStore{db: db}}
		svc := &InstanceService{store: st, clock: fixedClock(now)}
		_, err := svc.GetContentAccess(context.Background(), "ins_1", gate)
		if err == nil || !strings.Contains(err.Error(), "tenant scope missing from context") {
			t.Fatalf("err = %v, want tenant scope missing from context", err)
		}
		if st.batchCalls.Load() != 0 || db.queries.Load() != 0 {
			t.Fatalf("expected 0 store/db calls, got batch=%d queries=%d", st.batchCalls.Load(), db.queries.Load())
		}
	})
}

func BenchmarkGetContentAccess(b *testing.B) {
	now := time.Unix(1_800_000_000, 0).UTC()
	gate := EnvironmentGate{
		rollout: domain.EnvironmentIDRolloutComplete,
		url:     func(id string) string { return "https://" + id + ".env.example.com" },
	}
	runtimes := map[string]sqlc.RuntimeVersion{
		"rtv_base": {ID: "rtv_base", MinClientVersion: "2.0.0"},
	}

	type benchScenario struct {
		name        string
		beforeLabel string
		afterLabel  string
		ctx         context.Context
		makeDB      func() *contentAccessFakeDB
	}

	scenarios := []benchScenario{
		{
			name:        "OwnerNoClientVersion",
			beforeLabel: "Before_SequentialWithScope_5RTTs",
			afterLabel:  "After_WithScopeReadBatch_1RTT",
			ctx:         contentAccessCtx("usr_owner"),
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					skipHistory: true,
					accessRow:   defaultContentAccessRow(),
				}
			},
		},
		{
			name:        "OwnerWithClientVersion",
			beforeLabel: "Before_SequentialWithScope_6RTTs",
			afterLabel:  "After_WithScopeReadBatch_2RTTs",
			ctx:         WithClientVersion(contentAccessCtx("usr_owner"), "2.5.0"),
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					skipHistory:     true,
					accessRow:       defaultContentAccessRow(),
					runtimeVersions: runtimes,
				}
			},
		},
		{
			name:        "ShareNoClientVersion",
			beforeLabel: "Before_SequentialWithScope_8RTTs",
			afterLabel:  "After_WithScopeReadBatch_2RTTs",
			ctx:         contentAccessCtx("usr_share"),
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					skipHistory: true,
					accessRow:   defaultContentAccessRow(),
					grant:       defaultShareGrant(now, "usr_share", true),
					membership:  defaultActiveMembership("usr_share", authz.Member),
					projectRole: authz.ProjectMember,
				}
			},
		},
		{
			name:        "ShareWithClientVersion",
			beforeLabel: "Before_SequentialWithScope_9RTTs",
			afterLabel:  "After_WithScopeReadBatch_2RTTs",
			ctx:         WithClientVersion(contentAccessCtx("usr_share"), "2.5.0"),
			makeDB: func() *contentAccessFakeDB {
				return &contentAccessFakeDB{
					skipHistory:     true,
					accessRow:       defaultContentAccessRow(),
					grant:           defaultShareGrant(now, "usr_share", true),
					membership:      defaultActiveMembership("usr_share", authz.Member),
					projectRole:     authz.ProjectMember,
					runtimeVersions: runtimes,
				}
			},
		},
	}

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			for _, sc := range scenarios {
				b.Run(sc.name, func(b *testing.B) {
					b.Run(sc.beforeLabel, func(b *testing.B) {
						db := sc.makeDB()
						st := &contentAccessFallbackStore{
							contentAccessBaseStore: contentAccessBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						svc := &InstanceService{store: st, clock: fixedClock(now)}

						b.ResetTimer()
						for range b.N {
							if _, err := getContentAccessLegacy(sc.ctx, svc, "ins_1", gate); err != nil {
								b.Fatalf("getContentAccessLegacy: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
						b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})

					b.Run(sc.afterLabel, func(b *testing.B) {
						db := sc.makeDB()
						st := &contentAccessBatchStore{
							contentAccessBaseStore: contentAccessBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						svc := &InstanceService{store: st, clock: fixedClock(now)}

						b.ResetTimer()
						for range b.N {
							if _, err := svc.GetContentAccess(sc.ctx, "ins_1", gate); err != nil {
								b.Fatalf("GetContentAccess: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
						b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})
				})
			}
		})
	}
}
