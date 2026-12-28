package service

import (
	"context"
	"encoding/json"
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
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type authRefreshAuditRecord struct {
	ID           string
	TenantID     pgtype.Text
	ActorType    string
	ActorID      string
	ActorRole    string
	IP           string
	UserAgent    string
	Action       string
	ResourceType string
	ResourceID   string
	Params       map[string]any
	Result       string
	CreatedAt    pgtype.Timestamptz
}

type authRefreshFakeDB struct {
	mu sync.Mutex

	lockFamilyID string
	lockErr      error
	sessionRow   sqlc.AuthSession
	userRow      sqlc.User
	getSessErr   error
	getUserErr   error

	revokeFamilyRows int64
	revokeFamilyErr  error
	revokeSessErr    error
	createSessErr    error
	auditErr         error

	skipHistory        bool
	revokeFamilyCalls  []sqlc.RevokeAuthSessionFamilyParams
	revokeSessionCalls []sqlc.RevokeAuthSessionParams
	createSessionCalls []sqlc.CreateAuthSessionParams
	auditRecords       []authRefreshAuditRecord
	idempotentAudits   int

	queries atomic.Int64
}

func authRefreshSQLName(query string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(query), "\n")
	if rest, ok := strings.CutPrefix(line, "-- name: "); ok {
		name, _, _ := strings.Cut(rest, " ")
		return name
	}
	return line
}

func (db *authRefreshFakeDB) scanAuthSession(dest []any, s sqlc.AuthSession) {
	*dest[0].(*string) = s.ID
	*dest[1].(*string) = s.UserID
	*dest[2].(*string) = s.RefreshTokenHash
	*dest[3].(*pgtype.Text) = s.RotatedFrom
	*dest[4].(*string) = s.Device
	*dest[5].(*string) = s.Ip
	*dest[6].(*string) = s.UserAgent
	*dest[7].(*pgtype.Timestamptz) = s.ExpiresAt
	*dest[8].(*pgtype.Timestamptz) = s.RevokedAt
	*dest[9].(*pgtype.Timestamptz) = s.CreatedAt
	*dest[10].(*pgtype.Timestamptz) = s.UpdatedAt
	*dest[11].(*string) = s.FamilyID
}

func (db *authRefreshFakeDB) scanUser(dest []any, u sqlc.User) {
	*dest[0].(*string) = u.ID
	*dest[1].(*string) = u.Email
	*dest[2].(*string) = u.Name
	*dest[3].(*pgtype.Text) = u.PasswordHash
	*dest[4].(*string) = u.Status
	*dest[5].(*bool) = u.IsSuperAdmin
	*dest[6].(*bool) = u.MustChangePassword
	*dest[7].(*pgtype.Text) = u.Locale
	*dest[8].(*pgtype.Text) = u.Timezone
	*dest[9].(*[]byte) = u.Preferences
	*dest[10].(*pgtype.Text) = u.LastTenantID
	*dest[11].(*pgtype.Timestamptz) = u.LastLoginAt
	*dest[12].(*pgtype.Timestamptz) = u.CreatedAt
	*dest[13].(*pgtype.Timestamptz) = u.UpdatedAt
	*dest[14].(*int32) = u.FailedLoginCount
	*dest[15].(*pgtype.Timestamptz) = u.LockedUntil
	*dest[16].(*pgtype.Timestamptz) = u.PasswordChangedAt
	*dest[17].(*pgtype.Timestamptz) = u.PreferencesUpdatedAt
	*dest[18].(*string) = u.Kind
}

func (db *authRefreshFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	name := authRefreshSQLName(query)
	switch name {
	case "LockAuthSessionFamily":
		if db.lockErr != nil {
			return pgconn.NewCommandTag(""), db.lockErr
		}
		return pgconn.NewCommandTag("SELECT 1"), nil
	case "RevokeAuthSessionFamily":
		if !db.skipHistory {
			db.mu.Lock()
			db.revokeFamilyCalls = append(db.revokeFamilyCalls, sqlc.RevokeAuthSessionFamilyParams{
				Now:      args[0].(pgtype.Timestamptz),
				FamilyID: args[1].(string),
				UserID:   args[2].(string),
			})
			db.mu.Unlock()
		}
		if db.revokeFamilyErr != nil {
			return pgconn.NewCommandTag(""), db.revokeFamilyErr
		}
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", db.revokeFamilyRows)), nil
	case "RevokeAuthSession":
		if !db.skipHistory {
			db.mu.Lock()
			db.revokeSessionCalls = append(db.revokeSessionCalls, sqlc.RevokeAuthSessionParams{
				ID:        args[0].(string),
				RevokedAt: args[1].(pgtype.Timestamptz),
			})
			db.mu.Unlock()
		}
		if db.revokeSessErr != nil {
			return pgconn.NewCommandTag(""), db.revokeSessErr
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case "InsertAuditLog":
		if !db.skipHistory {
			var params map[string]any
			if raw, ok := args[10].([]byte); ok && len(raw) > 0 {
				_ = json.Unmarshal(raw, &params)
			}
			db.mu.Lock()
			db.auditRecords = append(db.auditRecords, authRefreshAuditRecord{
				ID:           args[0].(string),
				TenantID:     args[1].(pgtype.Text),
				ActorType:    args[2].(string),
				ActorID:      args[3].(string),
				ActorRole:    args[4].(string),
				IP:           args[5].(string),
				UserAgent:    args[6].(string),
				Action:       args[7].(string),
				ResourceType: args[8].(string),
				ResourceID:   args[9].(string),
				Params:       params,
				Result:       args[11].(string),
				CreatedAt:    args[12].(pgtype.Timestamptz),
			})
			db.mu.Unlock()
		}
		if db.auditErr != nil {
			return pgconn.NewCommandTag(""), db.auditErr
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case "InsertAuditLogIdempotent":
		db.mu.Lock()
		db.idempotentAudits++
		db.mu.Unlock()
		return pgconn.NewCommandTag(""), errors.New("InsertAuditLogIdempotent must not be called under empty Scope{}")
	default:
		return pgconn.NewCommandTag(""), fmt.Errorf("unexpected exec: %s", name)
	}
}

func (db *authRefreshFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	db.queries.Add(1)
	return nil, fmt.Errorf("unexpected query: %s", authRefreshSQLName(query))
}

func (db *authRefreshFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.queries.Add(1)
	name := authRefreshSQLName(query)
	switch name {
	case "GetAuthSessionFamilyByTokenHash":
		if db.lockErr != nil {
			return funcRow{scan: func(...any) error { return db.lockErr }}
		}
		famID := db.lockFamilyID
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = famID
			return nil
		}}
	case "LockAuthSessionFamilyByTokenHash":
		if db.lockErr != nil {
			return funcRow{scan: func(...any) error { return db.lockErr }}
		}
		famID := db.lockFamilyID
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = famID
			*dest[1].(*any) = ""
			return nil
		}}
	case "GetAuthSessionByTokenHash":
		if db.getSessErr != nil {
			return funcRow{scan: func(...any) error { return db.getSessErr }}
		}
		sess := db.sessionRow
		return funcRow{scan: func(dest ...any) error {
			db.scanAuthSession(dest, sess)
			return nil
		}}
	case "GetAuthSessionWithUserByTokenHash":
		if db.getSessErr != nil {
			return funcRow{scan: func(...any) error { return db.getSessErr }}
		}
		sess := db.sessionRow
		u := db.userRow
		return funcRow{scan: func(dest ...any) error {
			db.scanAuthSession(dest[:12], sess)
			db.scanUser(dest[12:], u)
			return nil
		}}
	case "GetUser":
		if db.getUserErr != nil {
			return funcRow{scan: func(...any) error { return db.getUserErr }}
		}
		u := db.userRow
		return funcRow{scan: func(dest ...any) error {
			db.scanUser(dest, u)
			return nil
		}}
	case "CreateAuthSession":
		p := sqlc.CreateAuthSessionParams{
			ID:               args[0].(string),
			FamilyID:         args[1].(string),
			UserID:           args[2].(string),
			RefreshTokenHash: args[3].(string),
			RotatedFrom:      args[4].(pgtype.Text),
			Device:           args[5].(string),
			Ip:               args[6].(string),
			UserAgent:        args[7].(string),
			ExpiresAt:        args[8].(pgtype.Timestamptz),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.createSessionCalls = append(db.createSessionCalls, p)
			db.mu.Unlock()
		}
		if db.createSessErr != nil {
			return funcRow{scan: func(...any) error { return db.createSessErr }}
		}
		created := sqlc.AuthSession{
			ID:               p.ID,
			FamilyID:         p.FamilyID,
			UserID:           p.UserID,
			RefreshTokenHash: p.RefreshTokenHash,
			RotatedFrom:      p.RotatedFrom,
			Device:           p.Device,
			Ip:               p.Ip,
			UserAgent:        p.UserAgent,
			ExpiresAt:        p.ExpiresAt,
		}
		return funcRow{scan: func(dest ...any) error {
			db.scanAuthSession(dest, created)
			return nil
		}}
	default:
		return funcRow{scan: func(...any) error {
			return fmt.Errorf("unexpected queryRow: %s", name)
		}}
	}
}

type authRefreshBatchStore struct {
	db          *authRefreshFakeDB
	enableTx    bool
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	withScopeTxScope []store.Scope
	batchQueryNames  [][]string
	directQueryNames []string

	txs        atomic.Int64
	committed  atomic.Int64
	rolledBack atomic.Int64
	rtts       atomic.Int64
	batches    atomic.Int64
}

func (s *authRefreshBatchStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *authRefreshBatchStore) Queries() *sqlc.Queries {
	return sqlc.New(&authRefreshDirectDBTX{store: s})
}

func (s *authRefreshBatchStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *authRefreshBatchStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&authRefreshDirectDBTX{store: s}))
	if err != nil {
		s.rolledBack.Add(1)
		s.addRTT(1)
		return err
	}
	s.committed.Add(1)
	s.addRTT(1)
	return nil
}

func (s *authRefreshBatchStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScope = append(s.withScopeTxScope, scope)
		s.mu.Unlock()
	}
	if !s.enableTx {
		return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return fn(q, nil)
		})
	}
	s.txs.Add(1)
	s.addRTT(2)
	tx := &authRefreshBatchTx{store: s}
	err := fn(sqlc.New(tx), tx)
	if err != nil {
		s.rolledBack.Add(1)
		s.addRTT(1)
		return err
	}
	s.committed.Add(1)
	s.addRTT(1)
	return nil
}

type authRefreshDirectDBTX struct {
	store *authRefreshBatchStore
}

func (d *authRefreshDirectDBTX) onDirect(query string) {
	d.store.addRTT(1)
	if !d.store.skipHistory {
		d.store.mu.Lock()
		d.store.directQueryNames = append(d.store.directQueryNames, authRefreshSQLName(query))
		d.store.mu.Unlock()
	}
}

func (d *authRefreshDirectDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.onDirect(query)
	return d.store.db.Exec(ctx, query, args...)
}

func (d *authRefreshDirectDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	d.onDirect(query)
	return d.store.db.Query(ctx, query, args...)
}

func (d *authRefreshDirectDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	d.onDirect(query)
	return d.store.db.QueryRow(ctx, query, args...)
}

type authRefreshBatchTx struct {
	pgx.Tx
	store *authRefreshBatchStore
}

func (t *authRefreshBatchTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return (&authRefreshDirectDBTX{store: t.store}).Exec(ctx, query, args...)
}

func (t *authRefreshBatchTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return (&authRefreshDirectDBTX{store: t.store}).Query(ctx, query, args...)
}

func (t *authRefreshBatchTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return (&authRefreshDirectDBTX{store: t.store}).QueryRow(ctx, query, args...)
}

func (t *authRefreshBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.store.batches.Add(1)
	t.store.addRTT(1)
	if !t.store.skipHistory {
		names := make([]string, 0, len(b.QueuedQueries))
		for _, qq := range b.QueuedQueries {
			names = append(names, authRefreshSQLName(qq.SQL))
		}
		t.store.mu.Lock()
		t.store.batchQueryNames = append(t.store.batchQueryNames, names)
		t.store.mu.Unlock()
	}
	return &authRefreshBatchResults{
		ctx:     ctx,
		store:   t.store,
		queries: b.QueuedQueries,
	}
}

type authRefreshBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	store   *authRefreshBatchStore
	queries []*pgx.QueuedQuery
	idx     int
	closed  bool
}

func (r *authRefreshBatchResults) next() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch replay consumed more queries than queued (%d)", len(r.queries))
	}
	qq := r.queries[r.idx]
	r.idx++
	return qq, nil
}

func (r *authRefreshBatchResults) Exec() (pgconn.CommandTag, error) {
	qq, err := r.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.store.db.Exec(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *authRefreshBatchResults) Query() (pgx.Rows, error) {
	qq, err := r.next()
	if err != nil {
		return nil, err
	}
	return r.store.db.Query(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *authRefreshBatchResults) QueryRow() pgx.Row {
	qq, err := r.next()
	if err != nil {
		return funcRow{scan: func(...any) error { return err }}
	}
	return r.store.db.QueryRow(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *authRefreshBatchResults) Close() error {
	r.closed = true
	return nil
}

type recordingLimiter struct {
	mu      sync.Mutex
	allow   bool
	retry   time.Duration
	keys    []string
	maxHits int
}

func (l *recordingLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keys = append(l.keys, key)
	if l.maxHits > 0 {
		if len(l.keys) > l.maxHits {
			return false, l.retry
		}
		return true, 0
	}
	return l.allow, l.retry
}

func newTestRefreshFixture(tb testing.TB, now time.Time) (string, sqlc.AuthSession, sqlc.User, *auth.TokenSigner) {
	tb.Helper()
	rt, hash, err := auth.NewRefreshToken()
	if err != nil {
		tb.Fatal(err)
	}
	seed, err := auth.GenerateSeed()
	if err != nil {
		tb.Fatal(err)
	}
	signer, err := auth.NewTokenSigner(seed, 15*time.Minute, fixedClock(now))
	if err != nil {
		tb.Fatal(err)
	}
	sess := sqlc.AuthSession{
		ID:               "ses_cur_1",
		FamilyID:         "ses_fam_1",
		UserID:           "usr_1",
		RefreshTokenHash: hash,
		Device:           "macOS-Chrome",
		Ip:               "198.51.100.10",
		UserAgent:        "Mozilla/5.0 Old",
		ExpiresAt:        pgtype.Timestamptz{Time: now.Add(24 * time.Hour), Valid: true},
	}
	user := sqlc.User{
		ID:                 "usr_1",
		Email:              "alice@example.com",
		Name:               "Alice",
		Status:             "active",
		MustChangePassword: true,
		Kind:               "human",
	}
	return rt, sess, user, signer
}

func TestAuthServiceRefreshRejectionOrderMatrix(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	const (
		grace      = 30 * time.Second
		refreshTTL = 7 * 24 * time.Hour
	)

	modes := []struct {
		name     string
		enableTx bool
	}{
		{name: "batched_WithScopeTx", enableTx: true},
		{name: "fallback_WithScope", enableTx: false},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("step1_ErrNoRows_even_if_step2_returns_row_rejects_unknown_and_rate_limits", func(t *testing.T) {
				rt, sess, user, signer := newTestRefreshFixture(t, now)
				db := &authRefreshFakeDB{
					lockErr:    pgx.ErrNoRows,
					sessionRow: sess,
					userRow:    user,
				}
				st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
				lim := &recordingLimiter{allow: true}
				svc := NewAuthService(st, nil, signer, lim, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
					RefreshTokenTTL:   refreshTTL,
					RefreshReuseGrace: grace,
				})
				ctx := clientinfo.With(context.Background(), clientinfo.Info{IP: "203.0.113.5", UserAgent: "TestUA/1"})

				got, err := svc.Refresh(ctx, rt, sess.FamilyID)
				if got != nil {
					t.Fatalf("Refresh() returned non-nil tokens (hasAccessToken=%v hasRefreshToken=%v), want nil",
						got.AccessToken != "", got.RefreshToken != "")
				}
				if errs.From(err).Code != errs.CodeUnauthenticated {
					t.Fatalf("Refresh() code = %q (%v), want UNAUTHENTICATED", errs.From(err).Code, err)
				}
				if len(lim.keys) != 1 || lim.keys[0] != "refresh:invalid:ip:203.0.113.5" {
					t.Fatalf("limiter keys = %v, want [refresh:invalid:ip:203.0.113.5]", lim.keys)
				}
				if len(db.revokeSessionCalls) != 0 || len(db.createSessionCalls) != 0 || len(db.revokeFamilyCalls) != 0 {
					t.Fatalf("expected zero session mutations when step 1 missed lock: revoke=%d create=%d family=%d",
						len(db.revokeSessionCalls), len(db.createSessionCalls), len(db.revokeFamilyCalls))
				}
				if len(db.auditRecords) != 1 || db.auditRecords[0].Action != "refreshToken" ||
					db.auditRecords[0].ActorID != "anonymous" || db.auditRecords[0].Params["reason"] != "unknown" {
					t.Fatalf("auditRecords = %+v, want single anonymous refreshToken reason=unknown", db.auditRecords)
				}
				if db.idempotentAudits != 0 {
					t.Fatalf("idempotentAudits = %d, want 0", db.idempotentAudits)
				}
				if st.committed.Load() != 1 || st.rolledBack.Load() != 0 {
					t.Fatalf("committed=%d rolledBack=%d, want 1/0", st.committed.Load(), st.rolledBack.Load())
				}
				if mode.enableTx {
					wantBatches := [][]string{{"LockAuthSessionFamilyByTokenHash", "GetAuthSessionWithUserByTokenHash"}}
					if !reflect.DeepEqual(st.batchQueryNames, wantBatches) {
						t.Fatalf("batchQueryNames = %v, want %v", st.batchQueryNames, wantBatches)
					}
				}

				db2 := &authRefreshFakeDB{lockErr: pgx.ErrNoRows, sessionRow: sess, userRow: user}
				st2 := &authRefreshBatchStore{db: db2, enableTx: mode.enableTx}
				lim2 := &recordingLimiter{allow: false, retry: 45 * time.Second}
				svc2 := NewAuthService(st2, nil, signer, lim2, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
					RefreshTokenTTL:   refreshTTL,
					RefreshReuseGrace: grace,
				})
				_, err = svc2.Refresh(ctx, rt, sess.FamilyID)
				if errs.From(err).Code != errs.CodeRateLimited {
					t.Fatalf("rate-limited Refresh() code = %q (%v), want RATE_LIMITED", errs.From(err).Code, err)
				}
				if len(db2.auditRecords) != 0 || len(db2.createSessionCalls) != 0 {
					t.Fatalf("expected zero audits/writes when rate-limited: audits=%d creates=%d",
						len(db2.auditRecords), len(db2.createSessionCalls))
				}
			})

			t.Run("step1_locks_step2_ErrNoRows_rejects_unknown", func(t *testing.T) {
				rt, sess, _, signer := newTestRefreshFixture(t, now)
				db := &authRefreshFakeDB{
					lockFamilyID: sess.FamilyID,
					getSessErr:   pgx.ErrNoRows,
				}
				st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
				lim := &recordingLimiter{allow: true}
				svc := NewAuthService(st, nil, signer, lim, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
					RefreshTokenTTL:   refreshTTL,
					RefreshReuseGrace: grace,
				})
				_, err := svc.Refresh(context.Background(), rt, sess.FamilyID)
				if errs.From(err).Code != errs.CodeUnauthenticated {
					t.Fatalf("Refresh() code = %q (%v), want UNAUTHENTICATED", errs.From(err).Code, err)
				}
				if len(lim.keys) != 1 {
					t.Fatalf("expected anonymous failure limiter call, got %v", lim.keys)
				}
				if len(db.auditRecords) != 1 || db.auditRecords[0].Params["reason"] != "unknown" {
					t.Fatalf("auditRecords = %+v, want reason=unknown", db.auditRecords)
				}
				if len(db.revokeSessionCalls) != 0 || len(db.createSessionCalls) != 0 || len(db.revokeFamilyCalls) != 0 {
					t.Fatalf("expected zero mutations on step 2 ErrNoRows")
				}
			})

			t.Run("revoked_within_grace_window_returns_rotated_without_revoking_family_and_precedes_later_checks", func(t *testing.T) {
				rt, sess, user, signer := newTestRefreshFixture(t, now)
				sess.RevokedAt = pgtype.Timestamptz{Time: now.Add(-grace), Valid: true}
				sess.ExpiresAt = pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true}
				user.Status = "disabled"
				user.LockedUntil = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}

				db := &authRefreshFakeDB{lockFamilyID: sess.FamilyID, sessionRow: sess, userRow: user}
				st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
				lim := &recordingLimiter{allow: true}
				svc := NewAuthService(st, nil, signer, lim, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
					RefreshTokenTTL:   refreshTTL,
					RefreshReuseGrace: grace,
				})
				_, err := svc.Refresh(context.Background(), rt, "ses_wrong_family")
				if errs.From(err).Code != errs.CodeUnauthenticated {
					t.Fatalf("Refresh() code = %q (%v), want UNAUTHENTICATED", errs.From(err).Code, err)
				}
				if len(db.revokeFamilyCalls) != 0 {
					t.Fatalf("grace-window reuse must NOT revoke family, got %+v", db.revokeFamilyCalls)
				}
				if len(lim.keys) != 1 {
					t.Fatalf("expected anonymous failure rate limit hit, got %v", lim.keys)
				}
				if len(db.auditRecords) != 1 || db.auditRecords[0].Action != "refreshToken" ||
					db.auditRecords[0].ActorID != sess.UserID || db.auditRecords[0].ResourceID != sess.FamilyID ||
					db.auditRecords[0].Params["reason"] != "rotated" {
					t.Fatalf("auditRecords = %+v, want refreshToken reason=rotated", db.auditRecords)
				}
				if st.committed.Load() != 1 {
					t.Fatalf("committed = %d, want 1", st.committed.Load())
				}
			})

			t.Run("revoked_outside_grace_window_distinguishes_revoked_vs_refreshTokenReuse", func(t *testing.T) {
				for _, tc := range []struct {
					name           string
					rowsAffected   int64
					wantAction     string
					wantReason     string
					wantLimitCalls int
				}{
					{
						name:           "0_rows_affected_audits_revoked_and_rate_limits",
						rowsAffected:   0,
						wantAction:     "refreshToken",
						wantReason:     "revoked",
						wantLimitCalls: 1,
					},
					{
						name:           "positive_rows_affected_audits_refreshTokenReuse_and_commits",
						rowsAffected:   2,
						wantAction:     "refreshTokenReuse",
						wantReason:     "",
						wantLimitCalls: 0,
					},
				} {
					t.Run(tc.name, func(t *testing.T) {
						rt, sess, user, signer := newTestRefreshFixture(t, now)
						sess.RevokedAt = pgtype.Timestamptz{Time: now.Add(-grace - time.Second), Valid: true}
						sess.ExpiresAt = pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true}
						user.Status = "disabled"
						user.LockedUntil = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}

						db := &authRefreshFakeDB{
							lockFamilyID:     sess.FamilyID,
							sessionRow:       sess,
							userRow:          user,
							revokeFamilyRows: tc.rowsAffected,
						}
						st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
						lim := &recordingLimiter{allow: true}
						svc := NewAuthService(st, nil, signer, lim, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
							RefreshTokenTTL:   refreshTTL,
							RefreshReuseGrace: grace,
						})
						_, err := svc.Refresh(context.Background(), rt, "ses_wrong_family")
						if errs.From(err).Code != errs.CodeUnauthenticated {
							t.Fatalf("Refresh() code = %q (%v), want UNAUTHENTICATED", errs.From(err).Code, err)
						}
						if len(db.revokeFamilyCalls) != 1 ||
							db.revokeFamilyCalls[0].FamilyID != sess.FamilyID ||
							db.revokeFamilyCalls[0].UserID != sess.UserID ||
							!db.revokeFamilyCalls[0].Now.Time.Equal(now) {
							t.Fatalf("revokeFamilyCalls = %+v, want family=%s user=%s now=%s",
								db.revokeFamilyCalls, sess.FamilyID, sess.UserID, now)
						}
						if len(lim.keys) != tc.wantLimitCalls {
							t.Fatalf("limiter calls = %d, want %d", len(lim.keys), tc.wantLimitCalls)
						}
						if len(db.auditRecords) != 1 || db.auditRecords[0].Action != tc.wantAction ||
							db.auditRecords[0].Result != audit.ResultFailure ||
							db.auditRecords[0].ActorID != sess.UserID ||
							db.auditRecords[0].ResourceID != sess.FamilyID {
							t.Fatalf("auditRecords = %+v, want action=%s failure", db.auditRecords, tc.wantAction)
						}
						if tc.wantReason != "" && db.auditRecords[0].Params["reason"] != tc.wantReason {
							t.Fatalf("audit reason = %v, want %q", db.auditRecords[0].Params["reason"], tc.wantReason)
						}
						if st.committed.Load() != 1 || st.rolledBack.Load() != 0 {
							t.Fatalf("committed=%d rolledBack=%d, want 1/0", st.committed.Load(), st.rolledBack.Load())
						}
					})
				}
			})

			t.Run("expectedSID_mismatch_precedes_expired_disabled_locked", func(t *testing.T) {
				rt, sess, user, signer := newTestRefreshFixture(t, now)
				sess.ExpiresAt = pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true}
				user.Status = "disabled"
				user.LockedUntil = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}

				db := &authRefreshFakeDB{lockFamilyID: sess.FamilyID, sessionRow: sess, userRow: user}
				st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
				lim := &recordingLimiter{allow: true}
				svc := NewAuthService(st, nil, signer, lim, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
					RefreshTokenTTL:   refreshTTL,
					RefreshReuseGrace: grace,
				})
				_, err := svc.Refresh(context.Background(), rt, "ses_other_family")
				if errs.From(err).Code != errs.CodeSessionChanged {
					t.Fatalf("Refresh() code = %q (%v), want SESSION_CHANGED", errs.From(err).Code, err)
				}
				if len(db.revokeFamilyCalls) != 0 || len(db.revokeSessionCalls) != 0 || len(db.createSessionCalls) != 0 || len(db.auditRecords) != 0 {
					t.Fatalf("expected zero mutations/audits on expectedSID mismatch")
				}
				if len(lim.keys) != 0 {
					t.Fatalf("expected zero limiter calls on SESSION_CHANGED, got %v", lim.keys)
				}
				if st.committed.Load() != 1 {
					t.Fatalf("committed = %d, want 1", st.committed.Load())
				}
			})

			t.Run("expired_session_precedes_disabled_and_locked", func(t *testing.T) {
				rt, sess, user, signer := newTestRefreshFixture(t, now)
				sess.ExpiresAt = pgtype.Timestamptz{Time: now, Valid: true}
				user.Status = "disabled"
				user.LockedUntil = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}

				db := &authRefreshFakeDB{lockFamilyID: sess.FamilyID, sessionRow: sess, userRow: user}
				st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
				lim := &recordingLimiter{allow: true}
				svc := NewAuthService(st, nil, signer, lim, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
					RefreshTokenTTL:   refreshTTL,
					RefreshReuseGrace: grace,
				})
				_, err := svc.Refresh(context.Background(), rt, sess.FamilyID)
				if errs.From(err).Code != errs.CodeUnauthenticated {
					t.Fatalf("Refresh() code = %q (%v), want UNAUTHENTICATED", errs.From(err).Code, err)
				}
				if len(lim.keys) != 1 {
					t.Fatalf("expected anonymous failure limiter call on expired, got %v", lim.keys)
				}
				if len(db.revokeFamilyCalls) != 0 || len(db.revokeSessionCalls) != 0 || len(db.createSessionCalls) != 0 {
					t.Fatalf("expected zero mutations on expired session")
				}
				if len(db.auditRecords) != 1 || db.auditRecords[0].Params["reason"] != "expired" {
					t.Fatalf("auditRecords = %+v, want reason=expired", db.auditRecords)
				}
			})

			t.Run("disabled_user_precedes_locked_revokes_family_and_handles_zero_rows_rate_limit", func(t *testing.T) {
				for _, tc := range []struct {
					name         string
					rowsAffected int64
					allowLimit   bool
					wantCode     errs.Code
					wantAudits   int
				}{
					{name: "revoked_active_rows", rowsAffected: 1, allowLimit: false, wantCode: errs.CodeAccountDisabled, wantAudits: 1},
					{name: "zero_rows_allowed", rowsAffected: 0, allowLimit: true, wantCode: errs.CodeAccountDisabled, wantAudits: 1},
					{name: "zero_rows_rate_limited", rowsAffected: 0, allowLimit: false, wantCode: errs.CodeRateLimited, wantAudits: 0},
				} {
					t.Run(tc.name, func(t *testing.T) {
						rt, sess, user, signer := newTestRefreshFixture(t, now)
						user.Status = "disabled"
						user.LockedUntil = pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}

						db := &authRefreshFakeDB{
							lockFamilyID:     sess.FamilyID,
							sessionRow:       sess,
							userRow:          user,
							revokeFamilyRows: tc.rowsAffected,
						}
						st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
						lim := &recordingLimiter{allow: tc.allowLimit, retry: 10 * time.Second}
						svc := NewAuthService(st, nil, signer, lim, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
							RefreshTokenTTL:   refreshTTL,
							RefreshReuseGrace: grace,
						})
						_, err := svc.Refresh(context.Background(), rt, sess.FamilyID)
						if errs.From(err).Code != tc.wantCode {
							t.Fatalf("Refresh() code = %q (%v), want %q", errs.From(err).Code, err, tc.wantCode)
						}
						if len(db.revokeFamilyCalls) != 1 {
							t.Fatalf("revokeFamilyCalls = %d, want 1", len(db.revokeFamilyCalls))
						}
						if len(db.auditRecords) != tc.wantAudits {
							t.Fatalf("auditRecords = %+v, want count %d", db.auditRecords, tc.wantAudits)
						}
						if tc.wantAudits == 1 && db.auditRecords[0].Params["reason"] != "account_disabled" {
							t.Fatalf("audit reason = %v, want account_disabled", db.auditRecords[0].Params["reason"])
						}
					})
				}
			})

			t.Run("locked_user_returns_ACCOUNT_LOCKED_without_mutating_sessions", func(t *testing.T) {
				rt, sess, user, signer := newTestRefreshFixture(t, now)
				user.LockedUntil = pgtype.Timestamptz{Time: now.Add(12 * time.Minute), Valid: true}

				db := &authRefreshFakeDB{lockFamilyID: sess.FamilyID, sessionRow: sess, userRow: user}
				st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
				svc := NewAuthService(st, nil, signer, &recordingLimiter{allow: true}, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
					RefreshTokenTTL:   refreshTTL,
					RefreshReuseGrace: grace,
				})
				_, err := svc.Refresh(context.Background(), rt, sess.FamilyID)
				if errs.From(err).Code != errs.CodeAccountLocked {
					t.Fatalf("Refresh() code = %q (%v), want ACCOUNT_LOCKED", errs.From(err).Code, err)
				}
				if len(db.revokeFamilyCalls) != 0 || len(db.revokeSessionCalls) != 0 || len(db.createSessionCalls) != 0 {
					t.Fatalf("expected zero session mutations for locked user")
				}
				if len(db.auditRecords) != 1 || db.auditRecords[0].Params["reason"] != "account_locked" {
					t.Fatalf("auditRecords = %+v, want reason=account_locked", db.auditRecords)
				}
				if st.committed.Load() != 1 {
					t.Fatalf("committed = %d, want 1", st.committed.Load())
				}
			})
		})
	}
}

func TestAuthServiceRefreshHappyPathAndRollbackInvariants(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	const (
		grace      = 30 * time.Second
		refreshTTL = 7 * 24 * time.Hour
	)

	for _, mode := range []struct {
		name     string
		enableTx bool
	}{
		{name: "batched_WithScopeTx", enableTx: true},
		{name: "fallback_WithScope", enableTx: false},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Run("happy_path_single_token_cap_metadata_audit_and_6_RTTs", func(t *testing.T) {
				for _, expCase := range []struct {
					name        string
					sessExpires time.Time
					wantExpires time.Time
				}{
					{
						name:        "preserves_shorter_family_expiry",
						sessExpires: now.Add(24 * time.Hour),
						wantExpires: now.Add(24 * time.Hour),
					},
					{
						name:        "caps_expiry_at_now_plus_RefreshTokenTTL",
						sessExpires: now.Add(30 * 24 * time.Hour),
						wantExpires: now.Add(refreshTTL),
					},
				} {
					t.Run(expCase.name, func(t *testing.T) {
						rt, sess, user, signer := newTestRefreshFixture(t, now)
						sess.ExpiresAt = pgtype.Timestamptz{Time: expCase.sessExpires, Valid: true}

						db := &authRefreshFakeDB{
							lockFamilyID: sess.FamilyID,
							sessionRow:   sess,
							userRow:      user,
						}
						st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
						svc := NewAuthService(st, nil, signer, &recordingLimiter{allow: true}, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
							RefreshTokenTTL:   refreshTTL,
							RefreshReuseGrace: grace,
						})

						ctx := clientinfo.With(context.Background(), clientinfo.Info{
							IP:        "198.51.100.77",
							UserAgent: "OpenGent-Client/2.0",
						})
						ctx, tracker := audit.WithTracker(ctx)

						tokens, err := svc.Refresh(ctx, rt, sess.FamilyID)
						if err != nil {
							t.Fatalf("Refresh() err = %v", err)
						}
						if tokens == nil {
							t.Fatal("Refresh() returned nil tokens")
						}

						if len(st.withScopeTxScope) != 1 || st.withScopeTxScope[0] != (store.Scope{}) {
							t.Fatalf("WithScopeTx scopes = %+v, want [store.Scope{}]", st.withScopeTxScope)
						}

						if st.txs.Load() != 1 || st.committed.Load() != 1 || st.rolledBack.Load() != 0 {
							t.Fatalf("txs=%d committed=%d rolledBack=%d, want 1/1/0",
								st.txs.Load(), st.committed.Load(), st.rolledBack.Load())
						}

						if !auth.LooksLikeRefreshToken(tokens.RefreshToken) {
							t.Fatalf("returned refresh token failed format check (len=%d, hasPrefix=%v)",
								len(tokens.RefreshToken), strings.HasPrefix(tokens.RefreshToken, "ogr_"))
						}
						if len(db.createSessionCalls) != 1 {
							t.Fatalf("createSessionCalls = %d, want 1", len(db.createSessionCalls))
						}
						created := db.createSessionCalls[0]
						if gotHash := auth.HashToken(tokens.RefreshToken); created.RefreshTokenHash != gotHash {
							t.Fatalf("CreateAuthSession RefreshTokenHash = %q, want HashToken(returned)=%q (token regenerated across capture/replay!)",
								created.RefreshTokenHash, gotHash)
						}
						if !strings.HasPrefix(created.ID, string(ids.Session)+"_") || created.ID == sess.ID {
							t.Fatalf("created session ID = %q, want fresh %s_* distinct from %q", created.ID, ids.Session, sess.ID)
						}
						if created.FamilyID != sess.FamilyID || created.UserID != user.ID {
							t.Fatalf("created family/user = %s/%s, want %s/%s", created.FamilyID, created.UserID, sess.FamilyID, user.ID)
						}
						if !created.RotatedFrom.Valid || created.RotatedFrom.String != sess.ID {
							t.Fatalf("created RotatedFrom = %+v, want %q", created.RotatedFrom, sess.ID)
						}
						if created.Device != sess.Device || created.Ip != "198.51.100.77" || created.UserAgent != "OpenGent-Client/2.0" {
							t.Fatalf("created metadata device=%q ip=%q ua=%q, want %q/%q/%q",
								created.Device, created.Ip, created.UserAgent, sess.Device, "198.51.100.77", "OpenGent-Client/2.0")
						}
						if !created.ExpiresAt.Time.Equal(expCase.wantExpires) || !tokens.RefreshExpiresAt.Equal(expCase.wantExpires) {
							t.Fatalf("expiry created=%s token=%s, want %s",
								created.ExpiresAt.Time, tokens.RefreshExpiresAt, expCase.wantExpires)
						}
						if tokens.MustChangePassword != user.MustChangePassword {
							t.Fatalf("MustChangePassword = %v, want %v", tokens.MustChangePassword, user.MustChangePassword)
						}

						if len(db.revokeSessionCalls) != 1 ||
							db.revokeSessionCalls[0].ID != sess.ID ||
							!db.revokeSessionCalls[0].RevokedAt.Time.Equal(now) {
							t.Fatalf("revokeSessionCalls = %+v, want id=%s revokedAt=%s", db.revokeSessionCalls, sess.ID, now)
						}

						claims, err := signer.Verify(tokens.AccessToken)
						if err != nil {
							t.Fatalf("signer.Verify() err = %v", err)
						}
						if claims.Subject != user.ID || claims.SessionID != sess.FamilyID {
							t.Fatalf("claims sub=%q sid=%q, want %q/%q", claims.Subject, claims.SessionID, user.ID, sess.FamilyID)
						}

						if db.idempotentAudits != 0 {
							t.Fatalf("idempotentAudits = %d, want 0", db.idempotentAudits)
						}
						if len(db.auditRecords) != 1 {
							t.Fatalf("auditRecords = %+v, want 1 record", db.auditRecords)
						}
						rec := db.auditRecords[0]
						if !strings.HasPrefix(rec.ID, string(ids.AuditLog)+"_") ||
							rec.TenantID.Valid ||
							rec.ActorType != audit.ActorUser ||
							rec.ActorID != sess.UserID ||
							rec.Action != "refreshToken" ||
							rec.ResourceType != "session" ||
							rec.ResourceID != sess.FamilyID ||
							rec.Result != audit.ResultSuccess ||
							rec.IP != "198.51.100.77" ||
							rec.UserAgent != "OpenGent-Client/2.0" ||
							!rec.CreatedAt.Time.Equal(now) {
							t.Fatalf("unexpected audit record: %+v", rec)
						}
						okRec, failRec := tracker.Recorded()
						if !okRec || failRec {
							t.Fatalf("audit tracker recorded success=%v failure=%v, want true/false", okRec, failRec)
						}

						if mode.enableTx {
							wantBatches := [][]string{
								{"LockAuthSessionFamilyByTokenHash", "GetAuthSessionWithUserByTokenHash"},
								{"RevokeAuthSession", "CreateAuthSession"},
							}
							if !reflect.DeepEqual(st.batchQueryNames, wantBatches) {
								t.Fatalf("batchQueryNames = %v, want %v", st.batchQueryNames, wantBatches)
							}
							wantDirect := []string{"InsertAuditLog"}
							if !reflect.DeepEqual(st.directQueryNames, wantDirect) {
								t.Fatalf("directQueryNames = %v, want %v", st.directQueryNames, wantDirect)
							}
							if st.rtts.Load() != 6 {
								t.Fatalf("rtts = %d, want 6 (BeginTx + set_config + Stage1 batch + Stage2 batch + InsertAuditLog + Commit)", st.rtts.Load())
							}
							if db.queries.Load() != 5 {
								t.Fatalf("queries = %d, want 5", db.queries.Load())
							}
						} else {
							wantDirect := []string{
								"LockAuthSessionFamilyByTokenHash",
								"GetAuthSessionWithUserByTokenHash",
								"RevokeAuthSession",
								"CreateAuthSession",
								"InsertAuditLog",
							}
							if !reflect.DeepEqual(st.directQueryNames, wantDirect) {
								t.Fatalf("fallback directQueryNames = %v, want %v", st.directQueryNames, wantDirect)
							}
						}
					})
				}
			})

			t.Run("token_issue_failure_rolls_back_tx_and_skips_audit", func(t *testing.T) {
				rt, sess, user, signer := newTestRefreshFixture(t, now)
				db := &authRefreshFakeDB{
					lockFamilyID: sess.FamilyID,
					sessionRow:   sess,
					userRow:      user,
				}
				st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
				svc := NewAuthService(st, nil, signer, &recordingLimiter{allow: true}, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
					RefreshTokenTTL:   refreshTTL,
					RefreshReuseGrace: grace,
				})

				issueErr := errors.New("signing key unavailable")
				origIssue := issueRefreshAccessToken
				issueRefreshAccessToken = func(*auth.TokenSigner, string, string) (string, time.Time, error) {
					return "", time.Time{}, issueErr
				}
				defer func() { issueRefreshAccessToken = origIssue }()

				ctx, tracker := audit.WithTracker(context.Background())
				tokens, err := svc.Refresh(ctx, rt, sess.FamilyID)
				if tokens != nil {
					t.Fatalf("Refresh() returned non-nil tokens (hasAccessToken=%v hasRefreshToken=%v), want nil",
						tokens.AccessToken != "", tokens.RefreshToken != "")
				}
				if !errors.Is(err, issueErr) {
					t.Fatalf("Refresh() err = %v, want wrapping %v", err, issueErr)
				}
				if st.committed.Load() != 0 || st.rolledBack.Load() != 1 {
					t.Fatalf("committed=%d rolledBack=%d, want 0/1", st.committed.Load(), st.rolledBack.Load())
				}
				if len(db.auditRecords) != 0 {
					t.Fatalf("auditRecords = %+v, want 0 on token-issue failure", db.auditRecords)
				}
				okRec, failRec := tracker.Recorded()
				if okRec || failRec {
					t.Fatalf("tracker recorded success=%v failure=%v, want false/false", okRec, failRec)
				}
			})

			t.Run("stage2_CreateAuthSession_error_wraps_and_rolls_back", func(t *testing.T) {
				rt, sess, user, signer := newTestRefreshFixture(t, now)
				createErr := errors.New("unique violation")
				db := &authRefreshFakeDB{
					lockFamilyID:  sess.FamilyID,
					sessionRow:    sess,
					userRow:       user,
					createSessErr: createErr,
				}
				st := &authRefreshBatchStore{db: db, enableTx: mode.enableTx}
				svc := NewAuthService(st, nil, signer, &recordingLimiter{allow: true}, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
					RefreshTokenTTL:   refreshTTL,
					RefreshReuseGrace: grace,
				})
				_, err := svc.Refresh(context.Background(), rt, sess.FamilyID)
				if !errors.Is(err, createErr) || !strings.Contains(err.Error(), "create session:") {
					t.Fatalf("Refresh() err = %v, want wrapping 'create session: %v'", err, createErr)
				}
				if st.committed.Load() != 0 || st.rolledBack.Load() != 1 {
					t.Fatalf("committed=%d rolledBack=%d, want 0/1", st.committed.Load(), st.rolledBack.Load())
				}
				if len(db.auditRecords) != 0 {
					t.Fatalf("expected 0 audit records on CreateAuthSession error, got %d", len(db.auditRecords))
				}
			})
		})
	}
}

func authServiceRefreshSequentialBaseline(ctx context.Context, s *AuthService, refreshToken, expectedSID string) (*Tokens, error) {
	now := s.clock.Now()
	var (
		tokens *Tokens
		result error
	)
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		hash := auth.HashToken(refreshToken)
		familyID, err := q.GetAuthSessionFamilyByTokenHash(ctx, hash)
		if errors.Is(err, pgx.ErrNoRows) {
			if result = s.allowAnonymousRefreshFailure(ctx); result != nil {
				return nil
			}
			result = errInvalidSession
			return s.recordRefreshFailure(ctx, q, "", "", "unknown")
		}
		if err != nil {
			return err
		}
		if err := q.LockAuthSessionFamily(ctx, familyID); err != nil {
			return err
		}
		sess, err := q.GetAuthSessionByTokenHash(ctx, hash)
		if errors.Is(err, pgx.ErrNoRows) {
			if result = s.allowAnonymousRefreshFailure(ctx); result != nil {
				return nil
			}
			result = errInvalidSession
			return s.recordRefreshFailure(ctx, q, "", "", "unknown")
		}
		if err != nil {
			return err
		}
		if sess.RevokedAt.Valid {
			if !domain.RefreshReuseIsTheft(sess.RevokedAt.Time, now, s.cfg.RefreshReuseGrace) {
				result = errInvalidSession
				return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "rotated")
			}
			n, err := q.RevokeAuthSessionFamily(ctx, sqlc.RevokeAuthSessionFamilyParams{
				FamilyID: sess.FamilyID, UserID: sess.UserID, Now: ts(now),
			})
			if err != nil {
				return err
			}
			result = errInvalidSession
			if n == 0 {
				return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "revoked")
			}
			return s.audit.Record(ctx, q, audit.Entry{
				ActorType: audit.ActorUser, ActorID: sess.UserID,
				Action: "refreshTokenReuse", ResourceType: "session", ResourceID: sess.FamilyID,
				Result: audit.ResultFailure,
			})
		}
		if expectedSID != "" && sess.FamilyID != expectedSID {
			result = errSessionChanged
			return nil
		}
		if !sess.ExpiresAt.Time.After(now) {
			result = errInvalidSession
			return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "expired")
		}
		user, err := q.GetUser(ctx, sess.UserID)
		if err != nil {
			return err
		}
		if user.Status != "active" {
			result = errAccountDisabled
			return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "account_disabled")
		}
		if d := domain.LockedFor(timePtr(user.LockedUntil), now); d > 0 {
			result = accountLocked(d)
			return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "account_locked")
		}
		if err := q.RevokeAuthSession(ctx, sqlc.RevokeAuthSessionParams{ID: sess.ID, RevokedAt: ts(now)}); err != nil {
			return err
		}
		familyExp := sess.ExpiresAt.Time
		if maxExp := now.Add(s.cfg.RefreshTokenTTL); familyExp.After(maxExp) {
			familyExp = maxExp
		}
		tokens, err = s.createSession(ctx, q, user, ids.New(ids.Session), sess.FamilyID, sess.ID, sess.Device, familyExp)
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorUser, ActorID: sess.UserID,
			Action: "refreshToken", ResourceType: "session", ResourceID: sess.FamilyID,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("refresh session: %w", err)
	}
	if result != nil {
		return nil, result
	}
	return tokens, nil
}

func BenchmarkAuthServiceRefresh(b *testing.B) {
	now := time.Unix(1_800_000_000, 0).UTC()
	const simRTT = time.Millisecond

	rt, sess, user, signer := newTestRefreshFixture(b, now)
	ctx := clientinfo.With(context.Background(), clientinfo.Info{
		IP:        "198.51.100.77",
		UserAgent: "OpenGent-Bench/1.0",
	})

	for _, tc := range []struct {
		name    string
		batched bool
	}{
		{name: "Before_Sequential_9RTT_1msRTT", batched: false},
		{name: "After_Batched_6RTT_1msRTT", batched: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			db := &authRefreshFakeDB{
				lockFamilyID: sess.FamilyID,
				sessionRow:   sess,
				userRow:      user,
				skipHistory:  true,
			}
			st := &authRefreshBatchStore{
				db:          db,
				enableTx:    tc.batched,
				rttDelay:    simRTT,
				skipHistory: true,
			}
			svc := NewAuthService(st, nil, signer, nil, audit.NewRecorder(fixedClock(now)), fixedClock(now), AuthConfig{
				RefreshTokenTTL:   7 * 24 * time.Hour,
				RefreshReuseGrace: 30 * time.Second,
			})

			b.ResetTimer()
			for range b.N {
				var (
					tokens *Tokens
					err    error
				)
				if tc.batched {
					tokens, err = svc.Refresh(ctx, rt, sess.FamilyID)
				} else {
					tokens, err = authServiceRefreshSequentialBaseline(ctx, svc, rt, sess.FamilyID)
				}
				if err != nil || tokens == nil {
					b.Fatalf("Refresh failed: tokensNonNil=%v err=%v", tokens != nil, err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
		})
	}
}
