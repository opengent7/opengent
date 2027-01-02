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
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type meErrorRow struct{ err error }

func (r meErrorRow) Scan(...any) error { return r.err }

type meUserRow struct{ u sqlc.User }

func (r meUserRow) Scan(dest ...any) error {
	if len(dest) != 19 {
		return fmt.Errorf("unexpected GetUser scan count %d", len(dest))
	}
	*dest[0].(*string) = r.u.ID
	*dest[1].(*string) = r.u.Email
	*dest[2].(*string) = r.u.Name
	*dest[3].(*pgtype.Text) = r.u.PasswordHash
	*dest[4].(*string) = r.u.Status
	*dest[5].(*bool) = r.u.IsSuperAdmin
	*dest[6].(*bool) = r.u.MustChangePassword
	*dest[7].(*pgtype.Text) = r.u.Locale
	*dest[8].(*pgtype.Text) = r.u.Timezone
	*dest[9].(*[]byte) = r.u.Preferences
	*dest[10].(*pgtype.Text) = r.u.LastTenantID
	*dest[11].(*pgtype.Timestamptz) = r.u.LastLoginAt
	*dest[12].(*pgtype.Timestamptz) = r.u.CreatedAt
	*dest[13].(*pgtype.Timestamptz) = r.u.UpdatedAt
	*dest[14].(*int32) = r.u.FailedLoginCount
	*dest[15].(*pgtype.Timestamptz) = r.u.LockedUntil
	*dest[16].(*pgtype.Timestamptz) = r.u.PasswordChangedAt
	*dest[17].(*pgtype.Timestamptz) = r.u.PreferencesUpdatedAt
	*dest[18].(*string) = r.u.Kind
	return nil
}

type meMembershipRows struct {
	pgx.Rows
	rows []sqlc.ListMembershipsForUserRow
	idx  int
}

func (r *meMembershipRows) Close()                                       {}
func (r *meMembershipRows) Err() error                                   { return nil }
func (r *meMembershipRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (r *meMembershipRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *meMembershipRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *meMembershipRows) Scan(dest ...any) error {
	if len(dest) != 12 {
		return fmt.Errorf("unexpected ListMembershipsForUser scan count %d", len(dest))
	}
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.TenantID
	*dest[1].(*string) = row.UserID
	*dest[2].(*string) = row.Role
	*dest[3].(*string) = row.Status
	*dest[4].(*pgtype.Timestamptz) = row.LastActiveAt
	*dest[5].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[6].(*pgtype.Timestamptz) = row.UpdatedAt
	*dest[7].(*[]byte) = row.QuotaOverrides
	*dest[8].(*string) = row.TenantName
	*dest[9].(*string) = row.TenantSlug
	*dest[10].(*string) = row.TenantStatus
	*dest[11].(*bool) = row.ManagesProjects
	return nil
}

type meBatchFakeDB struct {
	mu sync.Mutex

	user           sqlc.User
	getUserErr     error
	memberships    []sqlc.ListMembershipsForUserRow
	membershipsErr error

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

	db.mu.Lock()
	db.sqls = append(db.sqls, query)
	if len(args) > 0 {
		db.memArgs = append(db.memArgs, fmt.Sprint(args[0]))
	}
	db.mu.Unlock()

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

	db.mu.Lock()
	db.sqls = append(db.sqls, query)
	if len(args) > 0 {
		db.userArgs = append(db.userArgs, fmt.Sprint(args[0]))
	}
	db.mu.Unlock()

	if strings.Contains(query, "GetUser") {
		if db.getUserErr != nil {
			return meErrorRow{err: db.getUserErr}
		}
		return meUserRow{u: db.user}
	}
	return meErrorRow{err: fmt.Errorf("unexpected queryRow: %s", query)}
}

type meBatchBaseStore struct {
	db *meBatchFakeDB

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

	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()

	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}))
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

	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()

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

	return storetest.RunReadBatch(s.db, func(_ []storetest.CapturedQuery) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		s.batchCalls.Add(1)

		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()

		s.addRTT(1)
		return nil
	}, steps...)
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
