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
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errMeBatchQueued = errors.New("test: sqlc query queued into me read batch")

type meCapturedQuery struct {
	sql  string
	args []any
}

type meCaptureDBTX struct {
	queries []meCapturedQuery
}

func (c *meCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, meCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errMeBatchQueued
}

func (c *meCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, meCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errMeBatchQueued
}

func (c *meCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, meCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return meCaptureRow{}
}

type meCaptureRow struct{}

func (meCaptureRow) Scan(_ ...any) error { return errMeBatchQueued }

type meReplayDBTX struct {
	db       *meBatchFakeDB
	captured []meCapturedQuery
	used     int
}

func (r *meReplayDBTX) nextCaptured() (meCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return meCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *meReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *meReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *meReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return meErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type meCountingDBTX struct {
	db     *meBatchFakeDB
	onCall func()
}

func (c *meCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *meCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *meCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type meBatchFakeDB struct {
	mu sync.Mutex

	user           sqlc.User
	getUserErr     error
	memberships    []sqlc.ListMembershipsForUserRow
	membershipsErr error
	skipHistory    bool

	queries  atomic.Int64
	sqls     []string
	userArgs []string
	memArgs  []string
}

func (db *meBatchFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	return pgconn.NewCommandTag("OK"), nil
}

func (db *meBatchFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqls = append(db.sqls, query)
		if len(args) > 0 {
			db.memArgs = append(db.memArgs, fmt.Sprint(args[0]))
		}
		db.mu.Unlock()
	}
	if strings.Contains(query, "ListMembershipsForUser") {
		if db.membershipsErr != nil {
			return nil, db.membershipsErr
		}
		return &meMembershipRows{rows: db.memberships}, nil
	}
	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (db *meBatchFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return meErrorRow{err: err}
	}
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqls = append(db.sqls, query)
		if len(args) > 0 {
			db.userArgs = append(db.userArgs, fmt.Sprint(args[0]))
		}
		db.mu.Unlock()
	}
	if strings.Contains(query, "GetUser") {
		if db.getUserErr != nil {
			return meErrorRow{err: db.getUserErr}
		}
		return meUserRow{u: db.user}
	}
	return meErrorRow{err: fmt.Errorf("unexpected queryRow: %s", query)}
}

type meBatchBaseStore struct {
	db          *meBatchFakeDB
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

func (s *meBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *meBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *meBatchBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *meBatchBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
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
	err := fn(sqlc.New(&meCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *meBatchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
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

type meBatchFallbackStore struct {
	meBatchBaseStore
}

type meBatchStore struct {
	meBatchBaseStore
}

func (s *meBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &meCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errMeBatchQueued) {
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

	repDB := &meReplayDBTX{db: s.db, captured: capDB.queries}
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

type meStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *meBatchFakeDB) (Store, *meBatchBaseStore)
}

func meStoreModes() []meStoreMode {
	return []meStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *meBatchFakeDB) (Store, *meBatchBaseStore) {
				st := &meBatchStore{meBatchBaseStore: meBatchBaseStore{db: db}}
				return st, &st.meBatchBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *meBatchFakeDB) (Store, *meBatchBaseStore) {
				st := &meBatchFallbackStore{meBatchBaseStore: meBatchBaseStore{db: db}}
				return st, &st.meBatchBaseStore
			},
		},
	}
}

func sampleMeFixture(userID string) (sqlc.User, []sqlc.ListMembershipsForUserRow) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ts := pgtype.Timestamptz{Time: now, Valid: true}
	user := sqlc.User{
		ID:                   userID,
		Email:                "alice@example.com",
		Name:                 "Alice",
		Status:               "active",
		IsSuperAdmin:         true,
		MustChangePassword:   false,
		Locale:               pgtype.Text{String: "en", Valid: true},
		Timezone:             pgtype.Text{String: "Asia/Shanghai", Valid: true},
		Preferences:          []byte(`{"theme":"dark","color_theme":"cobalt"}`),
		LastTenantID:         pgtype.Text{String: "tnt_01", Valid: true},
		PreferencesUpdatedAt: ts,
		CreatedAt:            ts,
		UpdatedAt:            ts,
		Kind:                 "human",
	}
	memberships := []sqlc.ListMembershipsForUserRow{
		{
			TenantID:        "tnt_01",
			UserID:          userID,
			Role:            "tenant_admin",
			Status:          "active",
			CreatedAt:       ts,
			UpdatedAt:       ts,
			TenantName:      "Acme Active",
			TenantSlug:      "acme-active",
			TenantStatus:    "active",
			ManagesProjects: true,
		},
		{
			TenantID:        "tnt_02",
			UserID:          userID,
			Role:            "member",
			Status:          "active",
			CreatedAt:       ts,
			UpdatedAt:       ts,
			TenantName:      "Beta Suspended",
			TenantSlug:      "beta-suspended",
			TenantStatus:    "suspended",
			ManagesProjects: false,
		},
		{
			TenantID:        "tnt_03",
			UserID:          userID,
			Role:            "member",
			Status:          "active",
			CreatedAt:       ts,
			UpdatedAt:       ts,
			TenantName:      "Gamma Deleting",
			TenantSlug:      "gamma-deleting",
			TenantStatus:    "deleting",
			ManagesProjects: true,
		},
		{
			TenantID:        "tnt_suspended_mem",
			UserID:          userID,
			Role:            "member",
			Status:          "suspended",
			CreatedAt:       ts,
			UpdatedAt:       ts,
			TenantName:      "Suspended Membership",
			TenantSlug:      "suspended-mem",
			TenantStatus:    "active",
			ManagesProjects: true,
		},
		{
			TenantID:        "tnt_archived_mem",
			UserID:          userID,
			Role:            "member",
			Status:          "archived",
			CreatedAt:       ts,
			UpdatedAt:       ts,
			TenantName:      "Archived Membership",
			TenantSlug:      "archived-mem",
			TenantStatus:    "active",
			ManagesProjects: false,
		},
		{
			TenantID:        "tnt_disabled_mem",
			UserID:          userID,
			Role:            "member",
			Status:          "disabled",
			CreatedAt:       ts,
			UpdatedAt:       ts,
			TenantName:      "Disabled Membership",
			TenantSlug:      "disabled-mem",
			TenantStatus:    "active",
			ManagesProjects: true,
		},
	}
	return user, memberships
}

func assertMeScope(t *testing.T, base *meBatchBaseStore, usesBatch bool, wantUserID string) {
	t.Helper()
	wantScope := store.Scope{UserID: wantUserID, ReadOnly: true}
	if usesBatch {
		if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
			t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
		}
		if len(base.batchScopes) != 1 {
			t.Fatalf("len(batchScopes)=%d, want 1", len(base.batchScopes))
		}
		got := base.batchScopes[0]
		if got != wantScope || got.UserID != wantUserID || !got.ReadOnly || got.Platform {
			t.Fatalf("batch scope = %+v, want %+v", got, wantScope)
		}
		if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 2 {
			t.Fatalf("batchStepCounts = %v, want [2]", base.batchStepCounts)
		}
		return
	}
	if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
		t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
	}
	if len(base.withScopeScopes) != 1 {
		t.Fatalf("len(withScopeScopes)=%d, want 1", len(base.withScopeScopes))
	}
	got := base.withScopeScopes[0]
	if got != wantScope || got.UserID != wantUserID || !got.ReadOnly || got.Platform {
		t.Fatalf("withScope scope = %+v, want %+v", got, wantScope)
	}
}

func TestMeServiceGet_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const userID = "usr_batch_parity"
	user, memberships := sampleMeFixture(userID)

	var results []*Me
	for _, mode := range meStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &meBatchFakeDB{user: user, memberships: memberships}
			st, base := mode.make(db)
			svc := NewMeService(st, nil).SetPortPreviewsEnabled(true)

			me, err := svc.Get(context.Background(), auth.Identity{UserID: userID})
			if err != nil {
				t.Fatalf("MeService.Get: %v", err)
			}
			assertMeScope(t, base, mode.usesBatch, userID)
			if db.queries.Load() != 2 {
				t.Fatalf("queries = %d, want 2", db.queries.Load())
			}
			if !reflect.DeepEqual(db.userArgs, []string{userID}) || !reflect.DeepEqual(db.memArgs, []string{userID}) {
				t.Fatalf("query args user=%v mem=%v, want [%s]", db.userArgs, db.memArgs, userID)
			}
			if !me.PortPreviewsEnabled {
				t.Fatal("expected PortPreviewsEnabled=true")
			}
			if me.User.ID != userID || me.User.Email != "alice@example.com" || me.User.Name != "Alice" || !me.User.IsSuperAdmin {
				t.Fatalf("unexpected me.User: %+v", me.User)
			}
			if me.User.Preferences == nil || me.User.Preferences.Theme != "dark" || me.User.Preferences.ColorTheme != "cobalt" {
				t.Fatalf("unexpected me.User.Preferences: %+v", me.User.Preferences)
			}

			wantTenants := []TenantMembership{
				{
					TenantID:        "tnt_01",
					TenantSlug:      "acme-active",
					TenantName:      "Acme Active",
					TenantStatus:    "active",
					Role:            "tenant_admin",
					ManagesProjects: true,
				},
				{
					TenantID:        "tnt_02",
					TenantSlug:      "beta-suspended",
					TenantName:      "Beta Suspended",
					TenantStatus:    "suspended",
					Role:            "member",
					ManagesProjects: false,
				},
				{
					TenantID:        "tnt_03",
					TenantSlug:      "gamma-deleting",
					TenantName:      "Gamma Deleting",
					TenantStatus:    "deleting",
					Role:            "member",
					ManagesProjects: true,
				},
			}
			if !reflect.DeepEqual(me.Tenants, wantTenants) {
				t.Fatalf("me.Tenants = %+v, want %+v", me.Tenants, wantTenants)
			}
			results = append(results, me)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback output parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
	}
}

func TestMeServiceGet_EmptyMembershipsNonNilSlice(t *testing.T) {
	t.Parallel()

	const userID = "usr_empty"
	user, allMemberships := sampleMeFixture(userID)
	inactiveOnly := allMemberships[3:]

	cases := []struct {
		name        string
		memberships []sqlc.ListMembershipsForUserRow
	}{
		{name: "NilRows", memberships: nil},
		{name: "InactiveRowsOnly", memberships: inactiveOnly},
	}

	for _, mode := range meStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := &meBatchFakeDB{user: user, memberships: tc.memberships}
				st, base := mode.make(db)
				svc := NewMeService(st, nil)

				me, err := svc.Get(context.Background(), auth.Identity{UserID: userID})
				if err != nil {
					t.Fatalf("MeService.Get: %v", err)
				}
				assertMeScope(t, base, mode.usesBatch, userID)
				if me.Tenants == nil {
					t.Fatal("expected non-nil empty slice for me.Tenants, got nil")
				}
				if len(me.Tenants) != 0 {
					t.Fatalf("expected 0 tenants, got %d (%+v)", len(me.Tenants), me.Tenants)
				}
			})
		}
	}
}

func TestMeServiceGet_GetUserNotFoundPrecedence(t *testing.T) {
	t.Parallel()

	const userID = "usr_missing"
	_, memberships := sampleMeFixture(userID)
	listErr := errors.New("memberships query exploded")

	cases := []struct {
		name           string
		memberships    []sqlc.ListMembershipsForUserRow
		membershipsErr error
	}{
		{name: "WithMembershipRows", memberships: memberships},
		{name: "WithMembershipError", membershipsErr: listErr},
	}

	for _, mode := range meStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := &meBatchFakeDB{
					getUserErr:     pgx.ErrNoRows,
					memberships:    tc.memberships,
					membershipsErr: tc.membershipsErr,
				}
				st, base := mode.make(db)
				svc := NewMeService(st, nil)

				me, err := svc.Get(context.Background(), auth.Identity{UserID: userID})
				if err == nil {
					t.Fatalf("expected error, got me=%+v", me)
				}
				if me != nil {
					t.Fatalf("expected nil *Me on error, got %+v", me)
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("expected errors.Is(err, pgx.ErrNoRows), got %v", err)
				}
				if errors.Is(err, listErr) {
					t.Fatalf("GetUser pgx.ErrNoRows must take precedence over ListMembershipsForUser error, got %v", err)
				}
				if want := "load me " + userID; !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q missing prefix %q", err.Error(), want)
				}
				assertMeScope(t, base, mode.usesBatch, userID)
			})
		}
	}
}

func TestMeServiceGet_GetUserErrorPrecedenceOverMembershipsError(t *testing.T) {
	t.Parallel()

	const userID = "usr_err_prec"
	getUserErr := errors.New("get user db timeout")
	listErr := errors.New("list memberships db timeout")

	for _, mode := range meStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := &meBatchFakeDB{
				getUserErr:     getUserErr,
				membershipsErr: listErr,
			}
			st, base := mode.make(db)
			svc := NewMeService(st, nil)

			me, err := svc.Get(context.Background(), auth.Identity{UserID: userID})
			if err == nil {
				t.Fatalf("expected error, got me=%+v", me)
			}
			if me != nil {
				t.Fatalf("expected nil *Me on error, got %+v", me)
			}
			if !errors.Is(err, getUserErr) {
				t.Fatalf("expected errors.Is(err, getUserErr), got %v", err)
			}
			if errors.Is(err, listErr) {
				t.Fatalf("GetUser error must take precedence over ListMembershipsForUser error, got %v", err)
			}
			if want := "load me " + userID; !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q missing prefix %q", err.Error(), want)
			}
			assertMeScope(t, base, mode.usesBatch, userID)
		})
	}
}

func TestMeServiceGet_ListMembershipsError(t *testing.T) {
	t.Parallel()

	const userID = "usr_mem_err"
	user, _ := sampleMeFixture(userID)
	listErr := errors.New("list memberships failed")

	for _, mode := range meStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := &meBatchFakeDB{
				user:           user,
				membershipsErr: listErr,
			}
			st, base := mode.make(db)
			svc := NewMeService(st, nil)

			me, err := svc.Get(context.Background(), auth.Identity{UserID: userID})
			if err == nil {
				t.Fatalf("expected error, got me=%+v", me)
			}
			if me != nil {
				t.Fatalf("expected nil *Me on error, got %+v", me)
			}
			if !errors.Is(err, listErr) {
				t.Fatalf("expected errors.Is(err, listErr), got %v", err)
			}
			if want := "load me " + userID; !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q missing prefix %q", err.Error(), want)
			}
			assertMeScope(t, base, mode.usesBatch, userID)
		})
	}
}

func TestMeServiceGet_ContextCanceledBatchAndFallback(t *testing.T) {
	t.Parallel()

	const userID = "usr_canceled"
	user, memberships := sampleMeFixture(userID)

	for _, mode := range meStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := &meBatchFakeDB{user: user, memberships: memberships}
			st, base := mode.make(db)
			svc := NewMeService(st, nil)

			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			me, err := svc.Get(ctx, auth.Identity{UserID: userID})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if me != nil {
				t.Fatalf("expected nil *Me on canceled context, got %+v", me)
			}
			if db.queries.Load() != 0 {
				t.Fatalf("expected 0 DB queries on canceled context, got %d", db.queries.Load())
			}
			if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
				t.Fatalf("expected 0 store tx calls on canceled context, got batch=%d withScope=%d",
					base.batchCalls.Load(), base.withScopeCalls.Load())
			}
		})
	}
}

func BenchmarkMeServiceGet(b *testing.B) {
	const userID = "usr_bench"
	user, memberships := sampleMeFixture(userID)
	id := auth.Identity{UserID: userID}
	ctx := context.Background()

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_WithScope_4RTTs", func(b *testing.B) {
				db := &meBatchFakeDB{
					user:        user,
					memberships: memberships,
					skipHistory: true,
				}
				st := &meBatchFallbackStore{
					meBatchBaseStore: meBatchBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewMeService(st, nil).SetPortPreviewsEnabled(true)

				b.ResetTimer()
				for range b.N {
					if _, err := svc.Get(ctx, id); err != nil {
						b.Fatalf("MeService.Get: %v", err)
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
				db := &meBatchFakeDB{
					user:        user,
					memberships: memberships,
					skipHistory: true,
				}
				st := &meBatchStore{
					meBatchBaseStore: meBatchBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewMeService(st, nil).SetPortPreviewsEnabled(true)

				b.ResetTimer()
				for range b.N {
					if _, err := svc.Get(ctx, id); err != nil {
						b.Fatalf("MeService.Get: %v", err)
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
