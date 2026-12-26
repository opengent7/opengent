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
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type structScanRow[T any] struct {
	item T
	err  error
}

func (r structScanRow[T]) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	v := reflect.ValueOf(r.item)
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type authBatchCaptureDB struct {
	sentinel error
	queued   int
}

func (c *authBatchCaptureDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.queued++
	return pgconn.CommandTag{}, c.sentinel
}

func (c *authBatchCaptureDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	c.queued++
	return nil, c.sentinel
}

func (c *authBatchCaptureDB) QueryRow(context.Context, string, ...any) pgx.Row {
	c.queued++
	return structScanRow[struct{}]{err: c.sentinel}
}

type authTenantFakeDB struct {
	sessionUser    sqlc.User
	sessionErr     error
	tenantByID     sqlc.ResolveTenantByIDRow
	tenantByIDErr  error
	tenantBySlug   sqlc.ResolveTenantBySlugRow
	tenantSlugErr  error
	saTenantByID   sqlc.ResolveServiceAccountTenantByIDRow
	saTenantIDErr  error
	apiToken       sqlc.GetActiveApiTokenUserRow
	apiTokenErr    error
	apiTokenTenant sqlc.GetActiveApiTokenUserWithTenantByIDRow
	apiTokenTenErr error

	mu          sync.Mutex
	seenQueries []string
	touchCalls  atomic.Int64
	queries     atomic.Int64
	rttDelay    time.Duration
}

func (db *authTenantFakeDB) recordQuery(name string) {
	db.queries.Add(1)
	db.mu.Lock()
	db.seenQueries = append(db.seenQueries, name)
	db.mu.Unlock()
}

func (db *authTenantFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: TouchApiToken ") {
		db.touchCalls.Add(1)
		db.recordQuery("TouchApiToken")
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
}

func (db *authTenantFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (db *authTenantFakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if db.rttDelay > 0 {
		time.Sleep(db.rttDelay)
	}
	switch {
	case strings.Contains(query, "-- name: GetActiveSessionUser "):
		db.recordQuery("GetActiveSessionUser")
		return structScanRow[sqlc.User]{item: db.sessionUser, err: db.sessionErr}
	case strings.Contains(query, "-- name: ResolveTenantByID "):
		db.recordQuery("ResolveTenantByID")
		return structScanRow[sqlc.ResolveTenantByIDRow]{item: db.tenantByID, err: db.tenantByIDErr}
	case strings.Contains(query, "-- name: ResolveTenantBySlug "):
		db.recordQuery("ResolveTenantBySlug")
		return structScanRow[sqlc.ResolveTenantBySlugRow]{item: db.tenantBySlug, err: db.tenantSlugErr}
	case strings.Contains(query, "-- name: ResolveServiceAccountTenantByID "):
		db.recordQuery("ResolveServiceAccountTenantByID")
		return structScanRow[sqlc.ResolveServiceAccountTenantByIDRow]{item: db.saTenantByID, err: db.saTenantIDErr}
	case strings.Contains(query, "-- name: GetActiveApiTokenUser "):
		db.recordQuery("GetActiveApiTokenUser")
		return structScanRow[sqlc.GetActiveApiTokenUserRow]{item: db.apiToken, err: db.apiTokenErr}
	case strings.Contains(query, "-- name: GetActiveApiTokenUserWithTenantByID "):
		db.recordQuery("GetActiveApiTokenUserWithTenantByID")
		return structScanRow[sqlc.GetActiveApiTokenUserWithTenantByIDRow]{item: db.apiTokenTenant, err: db.apiTokenTenErr}
	default:
		return structScanRow[struct{}]{err: fmt.Errorf("unexpected queryRow: %s", query)}
	}
}

type authTenantBaseStore struct {
	db             *authTenantFakeDB
	rttDelay       time.Duration
	beginErr       error
	commitErr      error
	mu             sync.Mutex
	scopes         []store.Scope
	rtts           atomic.Int64
	batchCalls     atomic.Int64
	withScopeCalls atomic.Int64
	directQueries  atomic.Int64
}

func (s *authTenantBaseStore) recordScope(sc store.Scope) {
	s.mu.Lock()
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()
}

func (s *authTenantBaseStore) Queries() *sqlc.Queries {
	s.directQueries.Add(1)
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	return sqlc.New(s.db)
}

func (s *authTenantBaseStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *authTenantBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.recordScope(scope)
	if s.beginErr != nil {
		return fmt.Errorf("begin tx: %w", s.beginErr)
	}
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	if err := fn(sqlc.New(s.db)); err != nil {
		return err
	}
	if s.commitErr != nil {
		return fmt.Errorf("commit tx: %w", s.commitErr)
	}
	return nil
}

func (s *authTenantBaseStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.recordScope(scope)
	return fn(sqlc.New(s.db), nil)
}

type authTenantBatchStore struct {
	authTenantBaseStore
}

func (s *authTenantBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(*sqlc.Queries) error) error {
	s.batchCalls.Add(1)
	scope.ReadOnly = true
	s.recordScope(scope)

	sentinel := errors.New("fake batch capture sentinel")
	capDB := &authBatchCaptureDB{sentinel: sentinel}
	capQ := sqlc.New(capDB)
	for _, step := range steps {
		if err := step(capQ); err != nil && !errors.Is(err, sentinel) {
			return err
		}
	}
	if capDB.queued == 0 {
		return nil
	}
	if s.beginErr != nil {
		return fmt.Errorf("begin tx: %w", s.beginErr)
	}
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	repQ := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(repQ); err != nil {
			return err
		}
	}
	if s.commitErr != nil {
		return fmt.Errorf("commit tx: %w", s.commitErr)
	}
	return nil
}

type authTenantFallbackStore struct {
	authTenantBaseStore
}

func newTestSigner(t testing.TB, now time.Time) *auth.TokenSigner {
	t.Helper()
	seed, err := auth.GenerateSeed()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := auth.NewTokenSigner(seed, 15*time.Minute, fixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestAuthServiceAuthenticateWithTenant_JWTMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	signer := newTestSigner(t, now)
	validTID := ids.New(ids.Tenant)
	const (
		userID    = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		saID      = "sa_01j9z3k6x8q2w5e7r9t1y3u5i7"
		sessionID = "ses_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)

	jwtFor := func(sub string) string {
		tok, _, err := signer.Issue(sub, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	userToken := jwtFor(userID)
	saToken := jwtFor(saID)

	activeUser := sqlc.User{ID: userID, Email: "u@example.test", Status: "active"}
	superUser := sqlc.User{ID: userID, Email: "super@example.test", Status: "active", IsSuperAdmin: true}
	mustChangeUser := sqlc.User{ID: userID, Email: "u@example.test", Status: "active", MustChangePassword: true}
	disabledUser := sqlc.User{ID: userID, Email: "u@example.test", Status: "disabled"}
	lockedUser := sqlc.User{
		ID: userID, Email: "u@example.test", Status: "active",
		LockedUntil: pgtype.Timestamptz{Time: now.Add(5 * time.Minute), Valid: true},
	}

	cases := []struct {
		name           string
		token          string
		ref            string
		setupDB        func(*authTenantFakeDB)
		beginErr       error
		commitErr      error
		wantAuthCode   errs.Code
		wantAuthSubstr string
		wantResolved   bool
		wantTenantCode errs.Code
		wantScope      tenant.Scope
		wantUserID     string
		wantMustChange bool
		wantBatchRTTs  int64
	}{
		{
			name:  "jwt + tenant ID active member (1 RTT)",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member, MembershipStatus: "active",
				}
			},
			wantResolved:  true,
			wantScope:     tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member},
			wantUserID:    userID,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + tenant slug active member (1 RTT)",
			token: userToken,
			ref:   "acme",
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
				db.tenantBySlug = sqlc.ResolveTenantBySlugRow{
					ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.TenantAdmin, MembershipStatus: "active",
				}
			},
			wantResolved:  true,
			wantScope:     tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.TenantAdmin},
			wantUserID:    userID,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + non-member (step1 ErrNoRows -> stashed NotFound, 1 RTT)",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
				db.tenantByIDErr = pgx.ErrNoRows
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     userID,
			wantBatchRTTs:  1,
		},
		{
			name:  "jwt + disabled membership -> stashed NotFound",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member, MembershipStatus: "disabled",
				}
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     userID,
			wantBatchRTTs:  1,
		},
		{
			name:  "jwt + super-admin member resolved in 1 RTT",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = superUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantSuspended, Role: authz.Member, MembershipStatus: "active",
				}
			},
			wantResolved:  true,
			wantScope:     tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantSuspended, Role: authz.Member, SuperAdmin: true},
			wantUserID:    userID,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + super-admin non-member (step1 ErrNoRows -> fallback Resolved=false)",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = superUser
				db.tenantByIDErr = pgx.ErrNoRows
			},
			wantResolved:  false,
			wantUserID:    userID,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + suspended tenant regular member -> stashed TenantSuspended",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantSuspended, Role: authz.TenantAdmin, MembershipStatus: "active",
				}
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeTenantSuspended,
			wantUserID:     userID,
			wantBatchRTTs:  1,
		},
		{
			name:  "jwt + deleting tenant regular member -> stashed TenantSuspended",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantDeleting, Role: authz.Member, MembershipStatus: "active",
				}
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeTenantSuspended,
			wantUserID:     userID,
			wantBatchRTTs:  1,
		},
		{
			name:  "jwt + deleting tenant admin -> scope returned for op check in resolveTenant",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantDeleting, Role: authz.TenantAdmin, MembershipStatus: "active",
				}
			},
			wantResolved:  true,
			wantScope:     tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantDeleting, Role: authz.TenantAdmin},
			wantUserID:    userID,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + pool tenant super-admin member -> scope returned for allowlist in resolveTenant",
			token: userToken,
			ref:   ids.PoolTenant,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = superUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: ids.PoolTenant, Slug: "pool", Status: domain.TenantActive, Role: "", MembershipStatus: "",
				}
			},
			wantResolved:  true,
			wantScope:     tenant.Scope{TenantID: ids.PoolTenant, Slug: "pool", Status: domain.TenantActive, Role: "", SuperAdmin: true},
			wantUserID:    userID,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + MustChangePassword preserves flag and stashes tenant error for middleware precedence",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = mustChangeUser
				db.tenantByIDErr = pgx.ErrNoRows
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     userID,
			wantMustChange: true,
			wantBatchRTTs:  1,
		},
		{
			name:  "jwt + invalid session (step0 ErrNoRows) + valid tenant -> 401 and no tenant published",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionErr = pgx.ErrNoRows
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member, MembershipStatus: "active",
				}
			},
			wantAuthCode:  errs.CodeUnauthenticated,
			wantResolved:  false,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + disabled user + valid tenant -> ACCOUNT_DISABLED",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = disabledUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member, MembershipStatus: "active",
				}
			},
			wantAuthCode:  errs.CodeAccountDisabled,
			wantResolved:  false,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + locked user + valid tenant -> ACCOUNT_LOCKED",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = lockedUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member, MembershipStatus: "active",
				}
			},
			wantAuthCode:  errs.CodeAccountLocked,
			wantResolved:  false,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + step0 succeeds + step1 non-ErrNoRows DB error -> auth succeeds, Resolved=false (not 401)",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
				db.tenantByIDErr = errors.New("db timeout on tenant lookup")
			},
			wantResolved:  false,
			wantUserID:    userID,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + step0 disabled user + step1 DB error -> ACCOUNT_DISABLED precedence",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = disabledUser
				db.tenantByIDErr = errors.New("db timeout on tenant lookup")
			},
			wantAuthCode:  errs.CodeAccountDisabled,
			wantResolved:  false,
			wantBatchRTTs: 1,
		},
		{
			name:  "jwt + begin/conn error -> internal auth error, no tenant published",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
			},
			beginErr:       errors.New("conn refused"),
			wantAuthSubstr: "load session",
			wantResolved:   false,
		},
		{
			name:  "jwt + commit error -> internal auth error, no tenant published",
			token: userToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
				db.tenantByID = sqlc.ResolveTenantByIDRow{
					ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member, MembershipStatus: "active",
				}
			},
			commitErr:      errors.New("commit failed"),
			wantAuthSubstr: "load session",
			wantResolved:   false,
			wantBatchRTTs:  1,
		},
		{
			name:         "jwt + invalid signature -> 401 with 0 DB calls",
			token:        "not-a-jwt",
			ref:          validTID,
			setupDB:      func(*authTenantFakeDB) {},
			wantAuthCode: errs.CodeUnauthenticated,
			wantResolved: false,
		},
		{
			name:  "jwt + empty ref -> normal Authenticate only (Resolved=false)",
			token: userToken,
			ref:   "",
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = activeUser
			},
			wantResolved: false,
			wantUserID:   userID,
		},
		{
			name:  "jwt + SA subject -> skips fused tenant cache (Resolved=false)",
			token: saToken,
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.sessionUser = sqlc.User{ID: saID, Email: "sa@example.test", Status: "active"}
			},
			wantResolved: false,
			wantUserID:   saID,
		},
	}

	modes := []struct {
		name      string
		usesBatch bool
		make      func(*authTenantFakeDB, error, error) (Store, *authTenantBaseStore)
	}{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *authTenantFakeDB, beginErr, commitErr error) (Store, *authTenantBaseStore) {
				st := &authTenantBatchStore{authTenantBaseStore: authTenantBaseStore{db: db, beginErr: beginErr, commitErr: commitErr}}
				return st, &st.authTenantBaseStore
			},
		},
		{
			name:      "WithScopeFallback",
			usesBatch: false,
			make: func(db *authTenantFakeDB, beginErr, commitErr error) (Store, *authTenantBaseStore) {
				st := &authTenantFallbackStore{authTenantBaseStore: authTenantBaseStore{db: db, beginErr: beginErr, commitErr: commitErr}}
				return st, &st.authTenantBaseStore
			},
		},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					db := &authTenantFakeDB{}
					tc.setupDB(db)
					st, base := mode.make(db, tc.beginErr, tc.commitErr)
					svc := &AuthService{store: st, signer: signer, clock: fixedClock(now)}

					id, res, err := svc.AuthenticateWithTenant(context.Background(), tc.token, tc.ref)
					if tc.wantAuthCode != "" {
						if err == nil || errs.From(err).Code != tc.wantAuthCode {
							t.Fatalf("err = %v, want code %s", err, tc.wantAuthCode)
						}
						if res.Resolved || res.Scope.TenantID != "" || res.Err != nil {
							t.Fatalf("expected empty resolution on auth error, got %+v", res)
						}
						return
					}
					if tc.wantAuthSubstr != "" {
						if err == nil || !strings.Contains(err.Error(), tc.wantAuthSubstr) {
							t.Fatalf("err = %v, want substring %q", err, tc.wantAuthSubstr)
						}
						if res.Resolved || res.Scope.TenantID != "" || res.Err != nil {
							t.Fatalf("expected empty resolution on batch error, got %+v", res)
						}
						return
					}
					if err != nil {
						t.Fatalf("unexpected auth err: %v", err)
					}
					if id.UserID != tc.wantUserID || id.MustChangePassword != tc.wantMustChange {
						t.Fatalf("identity = %+v, want userID=%q mustChange=%v", id, tc.wantUserID, tc.wantMustChange)
					}
					if res.Resolved != tc.wantResolved {
						t.Fatalf("res.Resolved = %v, want %v (res=%+v)", res.Resolved, tc.wantResolved, res)
					}
					if tc.wantTenantCode != "" {
						if res.Err == nil || errs.From(res.Err).Code != tc.wantTenantCode {
							t.Fatalf("res.Err = %v, want code %s", res.Err, tc.wantTenantCode)
						}
					} else if tc.wantResolved {
						if res.Err != nil {
							t.Fatalf("unexpected res.Err: %v", res.Err)
						}
						if res.Scope != tc.wantScope {
							t.Fatalf("res.Scope = %+v, want %+v", res.Scope, tc.wantScope)
						}
					}
					if tc.wantBatchRTTs > 0 {
						if got := base.rtts.Load(); got != tc.wantBatchRTTs {
							t.Fatalf("rtts = %d, want %d", got, tc.wantBatchRTTs)
						}
						if len(base.scopes) != 1 || base.scopes[0].UserID != userID || !base.scopes[0].ReadOnly || base.scopes[0].Platform || base.scopes[0].TenantID != "" {
							t.Fatalf("unexpected scopes: %+v", base.scopes)
						}
					}
				})
			}
		})
	}
}

func TestAuthServiceAuthenticateWithTenant_APITokenAndSAMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	validTID := ids.New(ids.Tenant)
	const (
		userID = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		saID   = "sa_01j9z3k6x8q2w5e7r9t1y3u5i7"
		tokID  = "apt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)
	recentTouch := pgtype.Timestamptz{Time: now.Add(-10 * time.Second), Valid: true}
	staleTouch := pgtype.Timestamptz{Time: now.Add(-2 * time.Minute), Valid: true}

	baseRow := func(uid string, super bool, touch pgtype.Timestamptz) sqlc.GetActiveApiTokenUserWithTenantByIDRow {
		return sqlc.GetActiveApiTokenUserWithTenantByIDRow{
			TokenID:            tokID,
			Scopes:             []string{ScopeRead, ScopeWrite},
			LastUsedAt:         touch,
			ID:                 uid,
			Email:              uid + "@example.test",
			Status:             "active",
			IsSuperAdmin:       super,
			MustChangePassword: false,
			TenantID:           validTID,
			TenantSlug:         "acme",
			TenantStatus:       domain.TenantActive,
			Role:               authz.Member,
			MembershipStatus:   "active",
		}
	}

	cases := []struct {
		name           string
		token          string
		ref            string
		setupDB        func(*authTenantFakeDB)
		beginErr       error
		commitErr      error
		wantAuthCode   errs.Code
		wantAuthSubstr string
		wantResolved   bool
		wantTenantCode errs.Code
		wantScope      tenant.Scope
		wantUserID     string
		wantTouchCalls int64
		wantTenantOnly bool
	}{
		{
			name:  "ogt_ member + tenant ID (recent touch -> 1 RTT, 0 TouchApiToken)",
			token: APITokenPrefix + "secret1",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.apiTokenTenant = baseRow(userID, false, recentTouch)
			},
			wantResolved:   true,
			wantScope:      tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member},
			wantUserID:     userID,
			wantTouchCalls: 0,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ member + tenant ID (stale touch -> TouchApiToken preserved)",
			token: APITokenPrefix + "secret2",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.apiTokenTenant = baseRow(userID, false, staleTouch)
			},
			wantResolved:   true,
			wantScope:      tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member},
			wantUserID:     userID,
			wantTouchCalls: 1,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ member + tenant ID (never touched -> TouchApiToken preserved)",
			token: APITokenPrefix + "secret3",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.apiTokenTenant = baseRow(userID, false, pgtype.Timestamptz{})
			},
			wantResolved:   true,
			wantScope:      tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member},
			wantUserID:     userID,
			wantTouchCalls: 1,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ non-member of existing tenant -> auth OK, stashed NotFound",
			token: APITokenPrefix + "secret4",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(userID, false, recentTouch)
				r.Role, r.MembershipStatus = "", ""
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     userID,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ disabled membership -> auth OK, stashed NotFound",
			token: APITokenPrefix + "secret5",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(userID, false, recentTouch)
				r.MembershipStatus = "disabled"
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     userID,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ non-existent tenant (LEFT JOIN null -> tenant_id empty) -> auth OK, stashed NotFound",
			token: APITokenPrefix + "secret6",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(userID, false, recentTouch)
				r.TenantID, r.TenantSlug, r.TenantStatus, r.Role, r.MembershipStatus = "", "", "", "", ""
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     userID,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ super-admin non-member of existing tenant -> 1 RTT SuperAdmin scope",
			token: APITokenPrefix + "secret7",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(userID, true, recentTouch)
				r.TenantStatus = domain.TenantSuspended
				r.Role, r.MembershipStatus = "", ""
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantScope:      tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantSuspended, Role: "", SuperAdmin: true},
			wantUserID:     userID,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ super-admin non-existent tenant -> stashed NotFound",
			token: APITokenPrefix + "secret8",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(userID, true, recentTouch)
				r.TenantID, r.TenantSlug, r.TenantStatus, r.Role, r.MembershipStatus = "", "", "", "", ""
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     userID,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ suspended tenant member -> stashed TenantSuspended",
			token: APITokenPrefix + "secret9",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(userID, false, recentTouch)
				r.TenantStatus = domain.TenantSuspended
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeTenantSuspended,
			wantUserID:     userID,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ deleting tenant admin -> scope returned for op check in resolveTenant",
			token: APITokenPrefix + "secret10",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(userID, false, recentTouch)
				r.TenantStatus = domain.TenantDeleting
				r.Role = authz.TenantAdmin
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantScope:      tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantDeleting, Role: authz.TenantAdmin},
			wantUserID:     userID,
			wantTenantOnly: true,
		},
		{
			name:  "ogsa_ SA same-tenant active membership + service_account_found -> 1 RTT",
			token: ServiceAccountKeyPrefix + "secret1",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(saID, false, recentTouch)
				r.ServiceAccountFound = true
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantScope:      tenant.Scope{TenantID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member},
			wantUserID:     saID,
			wantTenantOnly: true,
		},
		{
			name:  "ogsa_ SA wrong-tenant (service_account_found=false) -> stashed NotFound",
			token: ServiceAccountKeyPrefix + "secret2",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(saID, false, recentTouch)
				r.Role, r.MembershipStatus = "", ""
				r.ServiceAccountFound = false
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     saID,
			wantTenantOnly: true,
		},
		{
			name:  "ogsa_ SA wrong-tenant EVEN WITH is_super_admin=true -> stashed NotFound",
			token: ServiceAccountKeyPrefix + "secret3",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(saID, true, recentTouch)
				r.ServiceAccountFound = false
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     saID,
			wantTenantOnly: true,
		},
		{
			name:  "ogsa_ SA orphan membership (active membership but service_account_found=false) -> stashed NotFound",
			token: ServiceAccountKeyPrefix + "secret4",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(saID, false, recentTouch)
				r.ServiceAccountFound = false
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     saID,
			wantTenantOnly: true,
		},
		{
			name:  "ogsa_ SA disabled membership -> stashed NotFound",
			token: ServiceAccountKeyPrefix + "secret5",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(saID, false, recentTouch)
				r.MembershipStatus = "disabled"
				r.ServiceAccountFound = true
				db.apiTokenTenant = r
			},
			wantResolved:   true,
			wantTenantCode: errs.CodeNotFound,
			wantUserID:     saID,
			wantTenantOnly: true,
		},
		{
			name:  "ogt_ revoked/expired/unknown token (ErrNoRows) -> 401, no TouchApiToken, no tenant",
			token: APITokenPrefix + "bad",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.apiTokenTenErr = pgx.ErrNoRows
			},
			wantAuthCode:   errs.CodeUnauthenticated,
			wantResolved:   false,
			wantTouchCalls: 0,
		},
		{
			name:  "ogt_ disabled user -> ACCOUNT_DISABLED, no TouchApiToken, no tenant",
			token: APITokenPrefix + "disabled",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				r := baseRow(userID, false, staleTouch)
				r.Status = "disabled"
				db.apiTokenTenant = r
			},
			wantAuthCode:   errs.CodeAccountDisabled,
			wantResolved:   false,
			wantTouchCalls: 0,
		},
		{
			name:  "ogt_ slug ref -> falls back to authenticateAPIToken (Resolved=false)",
			token: APITokenPrefix + "slug",
			ref:   "acme",
			setupDB: func(db *authTenantFakeDB) {
				db.apiToken = sqlc.GetActiveApiTokenUserRow{
					TokenID: tokID, Scopes: []string{ScopeRead}, LastUsedAt: recentTouch,
					ID: userID, Email: "u@example.test", Status: "active",
				}
			},
			wantResolved:   false,
			wantUserID:     userID,
			wantTouchCalls: 0,
		},
		{
			name:  "ogt_ batch commit error -> internal auth error, no TouchApiToken, no tenant",
			token: APITokenPrefix + "commit-err",
			ref:   validTID,
			setupDB: func(db *authTenantFakeDB) {
				db.apiTokenTenant = baseRow(userID, false, staleTouch)
			},
			commitErr:      errors.New("commit boom"),
			wantAuthSubstr: "load API token",
			wantResolved:   false,
			wantTouchCalls: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := &authTenantFakeDB{}
			tc.setupDB(db)
			st := &authTenantBatchStore{authTenantBaseStore: authTenantBaseStore{db: db, beginErr: tc.beginErr, commitErr: tc.commitErr}}
			svc := &AuthService{store: st, clock: fixedClock(now)}

			id, res, err := svc.AuthenticateWithTenant(context.Background(), tc.token, tc.ref)
			if tc.wantAuthCode != "" {
				if err == nil || errs.From(err).Code != tc.wantAuthCode {
					t.Fatalf("err = %v, want code %s", err, tc.wantAuthCode)
				}
				if res.Resolved || res.Scope.TenantID != "" || res.Err != nil {
					t.Fatalf("expected empty resolution on auth error, got %+v", res)
				}
				if got := db.touchCalls.Load(); got != tc.wantTouchCalls {
					t.Fatalf("touchCalls = %d, want %d", got, tc.wantTouchCalls)
				}
				return
			}
			if tc.wantAuthSubstr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantAuthSubstr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantAuthSubstr)
				}
				if res.Resolved || res.Scope.TenantID != "" || res.Err != nil {
					t.Fatalf("expected empty resolution on error, got %+v", res)
				}
				if got := db.touchCalls.Load(); got != tc.wantTouchCalls {
					t.Fatalf("touchCalls = %d, want %d", got, tc.wantTouchCalls)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected auth err: %v", err)
			}
			if id.UserID != tc.wantUserID || id.TokenID != tokID {
				t.Fatalf("identity = %+v, want userID=%q tokenID=%q", id, tc.wantUserID, tokID)
			}
			if res.Resolved != tc.wantResolved {
				t.Fatalf("res.Resolved = %v, want %v (res=%+v)", res.Resolved, tc.wantResolved, res)
			}
			if tc.wantTenantCode != "" {
				if res.Err == nil || errs.From(res.Err).Code != tc.wantTenantCode {
					t.Fatalf("res.Err = %v, want code %s", res.Err, tc.wantTenantCode)
				}
			} else if tc.wantResolved {
				if res.Err != nil {
					t.Fatalf("unexpected res.Err: %v", res.Err)
				}
				if res.Scope != tc.wantScope {
					t.Fatalf("res.Scope = %+v, want %+v", res.Scope, tc.wantScope)
				}
			}
			if got := db.touchCalls.Load(); got != tc.wantTouchCalls {
				t.Fatalf("touchCalls = %d, want %d", got, tc.wantTouchCalls)
			}
			if tc.wantTenantOnly {
				if len(st.scopes) != 1 || st.scopes[0].TenantID != validTID || !st.scopes[0].ReadOnly || st.scopes[0].Platform || st.scopes[0].UserID != "" {
					t.Fatalf("unexpected scopes: %+v", st.scopes)
				}
				wantRTTs := int64(1) + tc.wantTouchCalls
				if got := st.rtts.Load(); got != wantRTTs {
					t.Fatalf("rtts = %d, want %d", got, wantRTTs)
				}
			}
		})
	}
}

func BenchmarkAuthAndTenantResolve1msRTT(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	signer := newTestSigner(b, now)
	validTID := ids.New(ids.Tenant)
	const (
		userID    = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		sessionID = "ses_01j9z3k6x8q2w5e7r9t1y3u5i7"
		tokID     = "apt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)
	jwtTok, _, err := signer.Issue(userID, sessionID)
	if err != nil {
		b.Fatal(err)
	}
	apiTok := APITokenPrefix + "bench-secret-token"
	recentTouch := pgtype.Timestamptz{Time: now.Add(-10 * time.Second), Valid: true}

	makeFixtures := func() *authTenantFakeDB {
		return &authTenantFakeDB{
			sessionUser: sqlc.User{ID: userID, Email: "bench@example.test", Status: "active"},
			tenantByID: sqlc.ResolveTenantByIDRow{
				ID: validTID, Slug: "acme", Status: domain.TenantActive, Role: authz.Member, MembershipStatus: "active",
			},
			apiToken: sqlc.GetActiveApiTokenUserRow{
				TokenID: tokID, Scopes: []string{ScopeRead, ScopeWrite}, LastUsedAt: recentTouch,
				ID: userID, Email: "bench@example.test", Status: "active",
			},
			apiTokenTenant: sqlc.GetActiveApiTokenUserWithTenantByIDRow{
				TokenID: tokID, Scopes: []string{ScopeRead, ScopeWrite}, LastUsedAt: recentTouch,
				ID: userID, Email: "bench@example.test", Status: "active",
				TenantID: validTID, TenantSlug: "acme", TenantStatus: domain.TenantActive,
				Role: authz.Member, MembershipStatus: "active",
			},
		}
	}

	ctx := context.Background()

	b.Run("JWT_TenantID_Before_2RTTs", func(b *testing.B) {
		db := makeFixtures()
		st := &authTenantBatchStore{authTenantBaseStore: authTenantBaseStore{db: db, rttDelay: time.Millisecond}}
		authSvc := &AuthService{store: st, signer: signer, clock: fixedClock(now)}
		tenantSvc := NewTenantService(st, nil, nil, nil)

		b.ResetTimer()
		for range b.N {
			id, err := authSvc.Authenticate(ctx, jwtTok)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := tenantSvc.Resolve(ctx, id, validTID); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})

	b.Run("JWT_TenantID_After_1RTT", func(b *testing.B) {
		db := makeFixtures()
		st := &authTenantBatchStore{authTenantBaseStore: authTenantBaseStore{db: db, rttDelay: time.Millisecond}}
		authSvc := &AuthService{store: st, signer: signer, clock: fixedClock(now)}

		b.ResetTimer()
		for range b.N {
			_, res, err := authSvc.AuthenticateWithTenant(ctx, jwtTok, validTID)
			if err != nil || !res.Resolved || res.Err != nil {
				b.Fatalf("err=%v res=%+v", err, res)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})

	b.Run("APIToken_TenantID_Before_2RTTs", func(b *testing.B) {
		db := makeFixtures()
		st := &authTenantBatchStore{authTenantBaseStore: authTenantBaseStore{db: db, rttDelay: time.Millisecond}}
		authSvc := &AuthService{store: st, clock: fixedClock(now)}
		tenantSvc := NewTenantService(st, nil, nil, nil)

		b.ResetTimer()
		for range b.N {
			id, err := authSvc.Authenticate(ctx, apiTok)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := tenantSvc.Resolve(ctx, id, validTID); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})

	b.Run("APIToken_TenantID_After_1RTT", func(b *testing.B) {
		db := makeFixtures()
		st := &authTenantBatchStore{authTenantBaseStore: authTenantBaseStore{db: db, rttDelay: time.Millisecond}}
		authSvc := &AuthService{store: st, clock: fixedClock(now)}

		b.ResetTimer()
		for range b.N {
			_, res, err := authSvc.AuthenticateWithTenant(ctx, apiTok, validTID)
			if err != nil || !res.Resolved || res.Err != nil {
				b.Fatalf("err=%v res=%+v", err, res)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})
}
