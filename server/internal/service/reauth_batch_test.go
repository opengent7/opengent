package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type reauthTokenRecord struct {
	ID        string
	UserID    string
	Scopes    []string
	Revoked   bool
	ExpiresAt *time.Time
}

type reauthBuildLogRecord struct {
	TenantID string
	BuildID  string
	Seq      int32
	Chunk    []byte
}

type reauthFakeDB struct {
	mu sync.Mutex

	users        map[string]sqlc.User
	sessions     map[string]string
	tokens       map[string]reauthTokenRecord
	tenants      map[string]sqlc.Tenant
	memberships  map[string]sqlc.Membership
	projectRoles map[string][]sqlc.ListProjectRolesOfUserRow
	rollout      sqlc.GetEnvironmentIDRolloutStateRow
	builds       map[string]sqlc.CustomImageBuild
	images       map[string]sqlc.CustomImage
	logs         []reauthBuildLogRecord

	tokenErr error
	imageErr error

	rttDelay time.Duration

	queries          []string
	rtts             int
	batches          int
	tokenRowsScanned int
}

func newReauthFakeDB(now time.Time) *reauthFakeDB {
	exp := now.Add(time.Hour)
	return &reauthFakeDB{
		users: map[string]sqlc.User{
			"usr_1": {ID: "usr_1", Email: "u1@example.com", Status: "active"},
		},
		sessions: map[string]string{
			"ses_1": "usr_1",
		},
		tokens: map[string]reauthTokenRecord{
			"tok_1": {ID: "tok_1", UserID: "usr_1", Scopes: []string{ScopeRead, ScopeWrite}, ExpiresAt: &exp},
		},
		tenants: map[string]sqlc.Tenant{
			"tnt_1": {ID: "tnt_1", Slug: "acme", Status: domain.TenantActive},
		},
		memberships: map[string]sqlc.Membership{
			"tnt_1:usr_1": {TenantID: "tnt_1", UserID: "usr_1", Role: authz.Member, Status: "active"},
		},
		projectRoles: map[string][]sqlc.ListProjectRolesOfUserRow{
			"tnt_1:usr_1": {{ProjectID: "prj_1", Role: authz.ProjectAdmin}},
		},
		rollout: sqlc.GetEnvironmentIDRolloutStateRow{
			EnvironmentIDRollout:   domain.EnvironmentIDRolloutComplete,
			EnvironmentIDResyncSeq: 0,
		},
		builds: map[string]sqlc.CustomImageBuild{
			"cib_1": {ID: "cib_1", TenantID: "tnt_1", CustomImageID: "img_1", Status: domain.BuildBuilding},
		},
		images: map[string]sqlc.CustomImage{
			"img_1": {
				ID:        "img_1",
				TenantID:  "tnt_1",
				ProjectID: pgtype.Text{String: "prj_1", Valid: true},
				Status:    domain.CustomImageActive,
			},
		},
		logs: []reauthBuildLogRecord{
			{TenantID: "tnt_1", BuildID: "cib_1", Seq: 1, Chunk: []byte("step 1\n")},
			{TenantID: "tnt_1", BuildID: "cib_1", Seq: 2, Chunk: []byte("step 2\n")},
		},
	}
}

func (d *reauthFakeDB) snapshotCounters() (queries []string, rtts, batches, tokenRows int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.queries...), d.rtts, d.batches, d.tokenRowsScanned
}

func (d *reauthFakeDB) sleepRTT(ctx context.Context) {
	if d.rttDelay <= 0 {
		return
	}
	timer := time.NewTimer(d.rttDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func parseSQLQueryName(query string) string {
	line := query
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	const prefix = "-- name: "
	if idx := strings.Index(line, prefix); idx >= 0 {
		rest := line[idx+len(prefix):]
		if sp := strings.IndexByte(rest, ' '); sp >= 0 {
			return rest[:sp]
		}
		return strings.TrimSpace(rest)
	}
	return strings.TrimSpace(line)
}

func (d *reauthFakeDB) Exec(ctx context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.sleepRTT(ctx)
	d.mu.Lock()
	d.rtts++
	d.queries = append(d.queries, parseSQLQueryName(sql))
	d.mu.Unlock()
	return pgconn.NewCommandTag("OK"), nil
}

func (d *reauthFakeDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.sleepRTT(ctx)
	d.mu.Lock()
	d.rtts++
	d.mu.Unlock()
	return d.execQueryRow(sql, args...)
}

func (d *reauthFakeDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.sleepRTT(ctx)
	d.mu.Lock()
	d.rtts++
	d.mu.Unlock()
	return d.execQuery(sql, args...)
}

func (d *reauthFakeDB) execQueryRow(sql string, args ...any) pgx.Row {
	d.mu.Lock()
	defer d.mu.Unlock()
	name := parseSQLQueryName(sql)
	d.queries = append(d.queries, name)

	switch name {
	case "GetActiveSessionUser":
		familyID, _ := args[0].(string)
		userID, _ := args[1].(string)
		if owner, ok := d.sessions[familyID]; !ok || owner != userID {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		u, ok := d.users[userID]
		if !ok {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(u)}
	case "GetUser":
		userID, _ := args[0].(string)
		u, ok := d.users[userID]
		if !ok {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(u)}
	case "GetActiveApiTokenByID":
		if d.tokenErr != nil {
			return instanceErrorRow{err: d.tokenErr}
		}
		id, _ := args[0].(string)
		userID, _ := args[1].(string)
		nowTS, _ := args[2].(pgtype.Timestamptz)
		tok, ok := d.tokens[id]
		if !ok || tok.UserID != userID || tok.Revoked {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		if tok.ExpiresAt != nil && !tok.ExpiresAt.After(nowTS.Time) {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		d.tokenRowsScanned++
		row := sqlc.GetActiveApiTokenByIDRow{
			ID:     tok.ID,
			Scopes: append([]string(nil), tok.Scopes...),
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = row.ID
			*dest[1].(*[]string) = row.Scopes
			return nil
		}}
	case "GetTenant":
		tenantID, _ := args[0].(string)
		t, ok := d.tenants[tenantID]
		if !ok {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(t)}
	case "GetMembership":
		tenantID, _ := args[0].(string)
		userID, _ := args[1].(string)
		m, ok := d.memberships[tenantID+":"+userID]
		if !ok {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(m)}
	case "GetEnvironmentIDRolloutState":
		rs := d.rollout
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = rs.EnvironmentIDRollout
			*dest[1].(*int64) = rs.EnvironmentIDResyncSeq
			return nil
		}}
	case "GetCustomImageBuild":
		tenantID, _ := args[0].(string)
		buildID, _ := args[1].(string)
		b, ok := d.builds[buildID]
		if !ok || b.TenantID != tenantID {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(b)}
	case "GetCustomImage":
		if d.imageErr != nil {
			return instanceErrorRow{err: d.imageErr}
		}
		tenantID, _ := args[0].(string)
		imgID, _ := args[1].(string)
		img, ok := d.images[imgID]
		if !ok || img.TenantID != tenantID {
			return instanceErrorRow{err: pgx.ErrNoRows}
		}
		return rolloutStructRow{vals: rolloutStructValues(img)}
	default:
		return instanceErrorRow{err: fmt.Errorf("unexpected QueryRow %q: %s", name, sql)}
	}
}

func (d *reauthFakeDB) execQuery(sql string, args ...any) (pgx.Rows, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	name := parseSQLQueryName(sql)
	d.queries = append(d.queries, name)

	switch name {
	case "ListProjectRolesOfUser":
		tenantID, _ := args[0].(string)
		userID, _ := args[1].(string)
		roles := append([]sqlc.ListProjectRolesOfUserRow(nil), d.projectRoles[tenantID+":"+userID]...)
		return &fakeProjectRoleRows{items: roles}, nil
	case "ListUserApiTokens":
		userID, _ := args[0].(string)
		nowTS, _ := args[1].(pgtype.Timestamptz)
		var out []sqlc.ApiToken
		for _, tok := range d.tokens {
			if tok.UserID != userID || tok.Revoked {
				continue
			}
			if tok.ExpiresAt != nil && !tok.ExpiresAt.After(nowTS.Time) {
				continue
			}
			d.tokenRowsScanned++
			var exp pgtype.Timestamptz
			if tok.ExpiresAt != nil {
				exp = ts(*tok.ExpiresAt)
			}
			out = append(out, sqlc.ApiToken{
				ID:        tok.ID,
				UserID:    tok.UserID,
				Scopes:    append([]string(nil), tok.Scopes...),
				ExpiresAt: exp,
			})
		}
		return newPR9StructRows(out), nil
	case "ListImageBuildLogs":
		tenantID, _ := args[0].(string)
		buildID, _ := args[1].(string)
		afterSeq, _ := args[2].(int32)
		maxRows, _ := args[3].(int32)
		var out []sqlc.ListImageBuildLogsRow
		for _, row := range d.logs {
			if row.TenantID == tenantID && row.BuildID == buildID && row.Seq > afterSeq {
				out = append(out, sqlc.ListImageBuildLogsRow{Seq: row.Seq, Chunk: row.Chunk})
				if int32(len(out)) >= maxRows { //nolint:gosec // small test slice
					break
				}
			}
		}
		return &reauthBuildLogRows{items: out}, nil
	default:
		return nil, fmt.Errorf("unexpected Query %q: %s", name, sql)
	}
}

type reauthBuildLogRows struct {
	pgx.Rows
	items []sqlc.ListImageBuildLogsRow
	idx   int
}

func (r *reauthBuildLogRows) Close()     {}
func (r *reauthBuildLogRows) Err() error { return nil }
func (r *reauthBuildLogRows) Next() bool { r.idx++; return r.idx <= len(r.items) }
func (r *reauthBuildLogRows) Scan(dest ...any) error {
	item := r.items[r.idx-1]
	*dest[0].(*int32) = item.Seq
	*dest[1].(*[]byte) = item.Chunk
	return nil
}

type reauthBatchTx struct {
	pgx.Tx
	db *reauthFakeDB
}

func (t *reauthBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.db.sleepRTT(ctx)
	t.db.mu.Lock()
	t.db.rtts++
	t.db.batches++
	t.db.mu.Unlock()
	return &reauthBatchResults{db: t.db, queries: b.QueuedQueries}
}

type reauthBatchResults struct {
	pgx.BatchResults
	db      *reauthFakeDB
	queries []*pgx.QueuedQuery
	idx     int
}

func (r *reauthBatchResults) next() *pgx.QueuedQuery {
	q := r.queries[r.idx]
	r.idx++
	return q
}

func (r *reauthBatchResults) QueryRow() pgx.Row {
	q := r.next()
	return r.db.execQueryRow(q.SQL, q.Arguments...)
}

func (r *reauthBatchResults) Query() (pgx.Rows, error) {
	q := r.next()
	return r.db.execQuery(q.SQL, q.Arguments...)
}

func (r *reauthBatchResults) Exec() (pgconn.CommandTag, error) {
	_ = r.next()
	return pgconn.NewCommandTag("OK"), nil
}

func (r *reauthBatchResults) Close() error { return nil }

type reauthBatchedStore struct {
	Store
	db *reauthFakeDB
}

func (s *reauthBatchedStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *reauthBatchedStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *reauthBatchedStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), &reauthBatchTx{db: s.db})
}

func (s *reauthBatchedStore) WithScopeReadBatch(ctx context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	return store.Batch(ctx, &reauthBatchTx{db: s.db}, nil, steps...)
}

type reauthSequentialStore struct {
	Store
	db *reauthFakeDB
}

func (s *reauthSequentialStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *reauthSequentialStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *reauthSequentialStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestCheckRouteIdentityAPITokenPointLookup(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	future := now.Add(time.Hour)
	past := now.Add(-time.Minute)
	dbErr := errors.New("token lookup timeout")

	cases := []struct {
		name        string
		setup       func(db *reauthFakeDB)
		identity    InstanceRoute
		wantCode    errs.Code
		wantErr     error
		wantQueries []string
	}{
		{
			name: "valid active token uses point query instead of list scan",
			setup: func(db *reauthFakeDB) {
				for i := range 20 {
					id := fmt.Sprintf("tok_extra_%02d", i)
					db.tokens[id] = reauthTokenRecord{ID: id, UserID: "usr_1", Scopes: []string{ScopeRead, ScopeWrite}, ExpiresAt: &future}
				}
			},
			identity:    InstanceRoute{UserID: "usr_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead, ScopeWrite}},
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "valid token with NULL expires_at accepted",
			setup: func(db *reauthFakeDB) {
				db.tokens["tok_noexp"] = reauthTokenRecord{ID: "tok_noexp", UserID: "usr_1", Scopes: []string{ScopeRead, ScopeWrite}, ExpiresAt: nil}
			},
			identity:    InstanceRoute{UserID: "usr_1", APITokenID: "tok_noexp", APITokenScopes: []string{ScopeRead, ScopeWrite}},
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "revoked token rejected",
			setup: func(db *reauthFakeDB) {
				tok := db.tokens["tok_1"]
				tok.Revoked = true
				db.tokens["tok_1"] = tok
			},
			identity:    InstanceRoute{UserID: "usr_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead, ScopeWrite}},
			wantCode:    errs.CodeUnauthenticated,
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "expired token rejected",
			setup: func(db *reauthFakeDB) {
				tok := db.tokens["tok_1"]
				tok.ExpiresAt = &past
				db.tokens["tok_1"] = tok
			},
			identity:    InstanceRoute{UserID: "usr_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead, ScopeWrite}},
			wantCode:    errs.CodeUnauthenticated,
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "wrong user rejected",
			setup: func(db *reauthFakeDB) {
				db.users["usr_2"] = sqlc.User{ID: "usr_2", Status: "active"}
			},
			identity:    InstanceRoute{UserID: "usr_2", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead, ScopeWrite}},
			wantCode:    errs.CodeUnauthenticated,
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "wrong scope rejected",
			setup: func(db *reauthFakeDB) {
				tok := db.tokens["tok_1"]
				tok.Scopes = []string{ScopeRead}
				db.tokens["tok_1"] = tok
			},
			identity:    InstanceRoute{UserID: "usr_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead, ScopeWrite}},
			wantCode:    errs.CodeUnauthenticated,
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name:        "identity missing write scope rejected without DB queries",
			identity:    InstanceRoute{UserID: "usr_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead}},
			wantCode:    errs.CodeUnauthenticated,
			wantQueries: nil,
		},
		{
			name:        "API token combined with session ID rejected without DB queries",
			identity:    InstanceRoute{UserID: "usr_1", SessionID: "ses_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeWrite}},
			wantCode:    errs.CodeUnauthenticated,
			wantQueries: nil,
		},
		{
			name: "disabled user returns account disabled before querying token",
			setup: func(db *reauthFakeDB) {
				u := db.users["usr_1"]
				u.Status = "disabled"
				db.users["usr_1"] = u
			},
			identity:    InstanceRoute{UserID: "usr_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead, ScopeWrite}},
			wantCode:    errs.CodeAccountDisabled,
			wantQueries: []string{"GetUser"},
		},
		{
			name: "must change password returns password change required before querying token",
			setup: func(db *reauthFakeDB) {
				u := db.users["usr_1"]
				u.MustChangePassword = true
				db.users["usr_1"] = u
			},
			identity:    InstanceRoute{UserID: "usr_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead, ScopeWrite}},
			wantCode:    errs.CodePasswordChangeRequired,
			wantQueries: []string{"GetUser"},
		},
		{
			name: "DB error on point lookup propagated",
			setup: func(db *reauthFakeDB) {
				db.tokenErr = dbErr
			},
			identity:    InstanceRoute{UserID: "usr_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead, ScopeWrite}},
			wantErr:     dbErr,
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newReauthFakeDB(now)
			if tc.setup != nil {
				tc.setup(db)
			}
			err := checkRouteIdentity(context.Background(), sqlc.New(db), tc.identity, now)
			queries, _, _, scanned := db.snapshotCounters()
			require.Equal(t, tc.wantQueries, queries)
			require.NotContains(t, queries, "ListUserApiTokens", "point lookup must replace full ListUserApiTokens scan")
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			if tc.wantCode == "" {
				require.NoError(t, err)
				require.Equal(t, 1, scanned, "point lookup must scan exactly 1 token row")
				return
			}
			require.Error(t, err)
			require.Equal(t, tc.wantCode, errs.From(err).Code)
		})
	}
}

func TestValidateStreamIdentityAPITokenPointLookup(t *testing.T) {
	now := time.Now()
	future := now.Add(time.Hour)
	past := now.Add(-time.Minute)
	dbErr := errors.New("token db unavailable")

	cases := []struct {
		name        string
		setup       func(db *reauthFakeDB)
		identity    auth.Identity
		wantErrText string
		wantErr     error
		wantQueries []string
	}{
		{
			name: "valid API token returns loaded user via point query",
			setup: func(db *reauthFakeDB) {
				u := db.users["usr_1"]
				u.IsSuperAdmin = true
				db.users["usr_1"] = u
				for i := range 15 {
					id := fmt.Sprintf("tok_extra_%02d", i)
					db.tokens[id] = reauthTokenRecord{ID: id, UserID: "usr_1", Scopes: []string{ScopeRead}, ExpiresAt: &future}
				}
			},
			identity:    auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "revoked API token rejected",
			setup: func(db *reauthFakeDB) {
				tok := db.tokens["tok_1"]
				tok.Revoked = true
				db.tokens["tok_1"] = tok
			},
			identity:    auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
			wantErrText: "stream API token is no longer active",
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "expired API token rejected",
			setup: func(db *reauthFakeDB) {
				tok := db.tokens["tok_1"]
				tok.ExpiresAt = &past
				db.tokens["tok_1"] = tok
			},
			identity:    auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
			wantErrText: "stream API token is no longer active",
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "wrong user API token rejected",
			setup: func(db *reauthFakeDB) {
				db.users["usr_2"] = sqlc.User{ID: "usr_2", Status: "active"}
			},
			identity:    auth.Identity{UserID: "usr_2", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
			wantErrText: "stream API token is no longer active",
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "API token scope change rejected",
			setup: func(db *reauthFakeDB) {
				tok := db.tokens["tok_1"]
				tok.Scopes = []string{ScopeRead}
				db.tokens["tok_1"] = tok
			},
			identity:    auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
			wantErrText: "stream API token scopes changed",
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
		{
			name: "inactive user rejected before token query",
			setup: func(db *reauthFakeDB) {
				u := db.users["usr_1"]
				u.Status = "disabled"
				db.users["usr_1"] = u
			},
			identity:    auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
			wantErrText: "stream user is inactive",
			wantQueries: []string{"GetUser"},
		},
		{
			name:        "valid session returns loaded user in 1 query",
			identity:    auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
			wantQueries: []string{"GetActiveSessionUser"},
		},
		{
			name:        "missing session and token fails without DB query",
			identity:    auth.Identity{UserID: "usr_1"},
			wantErrText: "stream session identity is missing",
			wantQueries: nil,
		},
		{
			name: "DB error propagated",
			setup: func(db *reauthFakeDB) {
				db.tokenErr = dbErr
			},
			identity:    auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
			wantErr:     dbErr,
			wantQueries: []string{"GetUser", "GetActiveApiTokenByID"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newReauthFakeDB(now)
			if tc.setup != nil {
				tc.setup(db)
			}
			user, err := validateStreamIdentity(context.Background(), sqlc.New(db), tc.identity)
			queries, _, _, _ := db.snapshotCounters()
			require.Equal(t, tc.wantQueries, queries)
			require.NotContains(t, queries, "ListUserApiTokens")
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			if tc.wantErrText != "" {
				require.ErrorContains(t, err, tc.wantErrText)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.identity.UserID, user.ID)
			require.Equal(t, "active", user.Status)
		})
	}
}

func TestEventStreamRefreshAuthorizationSQLCountRTTAndSemantics(t *testing.T) {
	now := time.Now()

	t.Run("session auth executes 5 queries in 1 batched RTT with zero duplicate GetUser", func(t *testing.T) {
		db := newReauthFakeDB(now)
		st := &EventStream{
			store:       &reauthBatchedStore{db: db},
			scope:       "tenant",
			identity:    auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
			hasIdentity: true,
			filter: eventFilter{
				tenantID: "tnt_1",
				userID:   "usr_1",
				active:   true,
				member:   map[string]bool{"prj_1": true},
				projects: map[string]bool{"prj_1": true},
			},
			rollout: domain.EnvironmentIDRolloutComplete,
		}

		filterChanged, rolloutChanged, err := st.refreshAuthorization(context.Background())
		require.NoError(t, err)
		require.False(t, filterChanged)
		require.False(t, rolloutChanged)
		require.True(t, st.filter.active)

		queries, rtts, batches, _ := db.snapshotCounters()
		require.Equal(t, []string{
			"GetActiveSessionUser",
			"GetTenant",
			"GetMembership",
			"ListProjectRolesOfUser",
			"GetEnvironmentIDRolloutState",
		}, queries)
		require.NotContains(t, queries, "GetUser", "session refresh must not issue duplicate GetUser")
		require.Equal(t, 1, rtts, "all 5 reads must execute in a single WithScopeReadBatch RTT")
		require.Equal(t, 1, batches)
	})

	t.Run("API token auth executes 6 queries in 1 batched RTT with single GetUser and point token lookup", func(t *testing.T) {
		db := newReauthFakeDB(now)
		st := &EventStream{
			store:       &reauthBatchedStore{db: db},
			scope:       "tenant",
			identity:    auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
			hasIdentity: true,
			filter: eventFilter{
				tenantID: "tnt_1",
				userID:   "usr_1",
				active:   true,
				member:   map[string]bool{"prj_1": true},
				projects: map[string]bool{"prj_1": true},
			},
			rollout: domain.EnvironmentIDRolloutComplete,
		}

		filterChanged, rolloutChanged, err := st.refreshAuthorization(context.Background())
		require.NoError(t, err)
		require.False(t, filterChanged)
		require.False(t, rolloutChanged)

		queries, rtts, batches, scanned := db.snapshotCounters()
		require.Equal(t, []string{
			"GetUser",
			"GetActiveApiTokenByID",
			"GetTenant",
			"GetMembership",
			"ListProjectRolesOfUser",
			"GetEnvironmentIDRolloutState",
		}, queries)
		require.Equal(t, 1, countString(queries, "GetUser"), "API token refresh must query GetUser exactly once")
		require.NotContains(t, queries, "ListUserApiTokens")
		require.Equal(t, 1, rtts, "all 6 reads must execute in a single WithScopeReadBatch RTT")
		require.Equal(t, 1, batches)
		require.Equal(t, 1, scanned)
	})

	for _, storeMode := range []struct {
		name  string
		build func(db *reauthFakeDB) Store
	}{
		{name: "batched", build: func(db *reauthFakeDB) Store { return &reauthBatchedStore{db: db} }},
		{name: "sequential_fallback", build: func(db *reauthFakeDB) Store { return &reauthSequentialStore{db: db} }},
	} {
		t.Run(storeMode.name, func(t *testing.T) {
			cases := []struct {
				name               string
				identity           auth.Identity
				setup              func(db *reauthFakeDB)
				wantErr            string
				wantActive         bool
				wantFilterChanged  bool
				wantRolloutChanged bool
				wantAll            bool
				wantSuperAdmin     bool
			}{
				{
					name:     "revoked session fails refresh",
					identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
					setup:    func(db *reauthFakeDB) { delete(db.sessions, "ses_1") },
					wantErr:  pgx.ErrNoRows.Error(),
				},
				{
					name:     "disabled user fails refresh",
					identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
					setup: func(db *reauthFakeDB) {
						u := db.users["usr_1"]
						u.Status = "disabled"
						db.users["usr_1"] = u
					},
					wantErr: "stream user is inactive",
				},
				{
					name:     "revoked API token fails refresh",
					identity: auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
					setup: func(db *reauthFakeDB) {
						tok := db.tokens["tok_1"]
						tok.Revoked = true
						db.tokens["tok_1"] = tok
					},
					wantErr: "stream API token is no longer active",
				},
				{
					name:     "API token scope change fails refresh",
					identity: auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}},
					setup: func(db *reauthFakeDB) {
						tok := db.tokens["tok_1"]
						tok.Scopes = []string{ScopeRead}
						db.tokens["tok_1"] = tok
					},
					wantErr: "stream API token scopes changed",
				},
				{
					name:     "disabled membership deactivates stream filter",
					identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
					setup: func(db *reauthFakeDB) {
						m := db.memberships["tnt_1:usr_1"]
						m.Status = "disabled"
						db.memberships["tnt_1:usr_1"] = m
					},
					wantActive:        false,
					wantFilterChanged: true,
				},
				{
					name:     "suspended tenant deactivates regular member stream",
					identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
					setup: func(db *reauthFakeDB) {
						tnt := db.tenants["tnt_1"]
						tnt.Status = "suspended"
						db.tenants["tnt_1"] = tnt
					},
					wantActive:        false,
					wantFilterChanged: true,
				},
				{
					name:     "suspended tenant keeps superadmin stream active",
					identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
					setup: func(db *reauthFakeDB) {
						u := db.users["usr_1"]
						u.IsSuperAdmin = true
						db.users["usr_1"] = u
						tnt := db.tenants["tnt_1"]
						tnt.Status = "suspended"
						db.tenants["tnt_1"] = tnt
						delete(db.memberships, "tnt_1:usr_1")
					},
					wantActive:        true,
					wantFilterChanged: true,
					wantAll:           true,
					wantSuperAdmin:    true,
				},
				{
					name:     "project role change triggers filterChanged resync",
					identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
					setup: func(db *reauthFakeDB) {
						db.projectRoles["tnt_1:usr_1"] = []sqlc.ListProjectRolesOfUserRow{
							{ProjectID: "prj_1", Role: authz.ProjectMember},
						}
					},
					wantActive:        true,
					wantFilterChanged: true,
				},
				{
					name:     "promotion to tenant_admin enables all visibility",
					identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
					setup: func(db *reauthFakeDB) {
						m := db.memberships["tnt_1:usr_1"]
						m.Role = authz.TenantAdmin
						db.memberships["tnt_1:usr_1"] = m
					},
					wantActive:        true,
					wantFilterChanged: true,
					wantAll:           true,
				},
				{
					name:     "rollout state change triggers rolloutChanged resync",
					identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"},
					setup: func(db *reauthFakeDB) {
						db.rollout = sqlc.GetEnvironmentIDRolloutStateRow{
							EnvironmentIDRollout:   domain.EnvironmentIDRolloutPending,
							EnvironmentIDResyncSeq: 42,
						}
					},
					wantActive:         true,
					wantRolloutChanged: true,
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					db := newReauthFakeDB(now)
					if tc.setup != nil {
						tc.setup(db)
					}
					st := &EventStream{
						store:       storeMode.build(db),
						scope:       "tenant",
						identity:    tc.identity,
						hasIdentity: true,
						filter: eventFilter{
							tenantID: "tnt_1",
							userID:   "usr_1",
							active:   true,
							member:   map[string]bool{"prj_1": true},
							projects: map[string]bool{"prj_1": true},
						},
						rollout: domain.EnvironmentIDRolloutComplete,
					}
					filterChanged, rolloutChanged, err := st.refreshAuthorization(context.Background())
					if tc.wantErr != "" {
						require.ErrorContains(t, err, tc.wantErr)
						return
					}
					require.NoError(t, err)
					require.Equal(t, tc.wantActive, st.filter.active)
					require.Equal(t, tc.wantFilterChanged, filterChanged)
					require.Equal(t, tc.wantRolloutChanged, rolloutChanged)
					require.Equal(t, tc.wantAll, st.filter.all)
					require.Equal(t, tc.wantSuperAdmin, st.filter.superAdmin)
				})
			}
		})
	}
}

func TestBuildLogReaderReadSQLCountAndAuthSemantics(t *testing.T) {
	now := time.Now()

	t.Run("tenant admin session uses 6 SQL queries in 3 RTTs with zero GetUser and zero ListProjectRolesOfUser", func(t *testing.T) {
		db := newReauthFakeDB(now)
		db.memberships["tnt_1:usr_1"] = sqlc.Membership{TenantID: "tnt_1", UserID: "usr_1", Role: authz.TenantAdmin, Status: "active"}

		id := auth.Identity{UserID: "usr_1", SessionID: "ses_1"}
		reader := &BuildLogReader{store: &reauthBatchedStore{db: db}, tenantID: "tnt_1", buildID: "cib_1", identity: id, hasIdentity: true}
		ctx := tenant.With(auth.WithIdentity(context.Background(), id), tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

		page, err := reader.Read(ctx, 0, 10)
		require.NoError(t, err)
		require.Len(t, page.Items, 2)
		require.Equal(t, int32(2), page.NextSeq)
		require.Equal(t, domain.BuildBuilding, page.Status)
		require.False(t, page.Complete)

		queries, rtts, batches, _ := db.snapshotCounters()
		require.Equal(t, []string{
			"GetActiveSessionUser",
			"GetCustomImageBuild",
			"GetCustomImage",
			"GetTenant",
			"GetMembership",
			"ListImageBuildLogs",
		}, queries)
		require.Equal(t, 6, len(queries))
		require.Equal(t, 3, rtts, "Phase 1 batch + Phase 2 batch + ListImageBuildLogs = 3 RTTs")
		require.Equal(t, 2, batches)
	})

	t.Run("super admin session uses 5 SQL queries in 3 RTTs", func(t *testing.T) {
		db := newReauthFakeDB(now)
		u := db.users["usr_1"]
		u.IsSuperAdmin = true
		db.users["usr_1"] = u
		delete(db.memberships, "tnt_1:usr_1")

		id := auth.Identity{UserID: "usr_1", SessionID: "ses_1", IsSuperAdmin: true}
		reader := &BuildLogReader{store: &reauthBatchedStore{db: db}, tenantID: "tnt_1", buildID: "cib_1", identity: id, hasIdentity: true}
		ctx := tenant.With(auth.WithIdentity(context.Background(), id), tenant.Scope{TenantID: "tnt_1", SuperAdmin: true})

		page, err := reader.Read(ctx, 0, 10)
		require.NoError(t, err)
		require.Len(t, page.Items, 2)

		queries, rtts, batches, _ := db.snapshotCounters()
		require.Equal(t, []string{
			"GetActiveSessionUser",
			"GetCustomImageBuild",
			"GetCustomImage",
			"GetTenant",
			"ListImageBuildLogs",
		}, queries)
		require.Equal(t, 5, len(queries))
		require.Equal(t, 3, rtts)
		require.Equal(t, 2, batches)
	})

	t.Run("project admin session queries ListProjectRolesOfUser once and zero GetUser (7 SQL queries, 3 RTTs)", func(t *testing.T) {
		db := newReauthFakeDB(now)
		id := auth.Identity{UserID: "usr_1", SessionID: "ses_1"}
		reader := &BuildLogReader{store: &reauthBatchedStore{db: db}, tenantID: "tnt_1", buildID: "cib_1", identity: id, hasIdentity: true}
		ctx := tenant.With(auth.WithIdentity(context.Background(), id), tenant.Scope{TenantID: "tnt_1", Role: authz.Member})

		page, err := reader.Read(ctx, 0, 10)
		require.NoError(t, err)
		require.Len(t, page.Items, 2)

		queries, rtts, batches, _ := db.snapshotCounters()
		require.Equal(t, []string{
			"ListProjectRolesOfUser",
			"GetActiveSessionUser",
			"GetCustomImageBuild",
			"GetCustomImage",
			"GetTenant",
			"GetMembership",
			"ListImageBuildLogs",
		}, queries)
		require.Equal(t, 1, countString(queries, "ListProjectRolesOfUser"), "must not query ListProjectRolesOfUser twice")
		require.NotContains(t, queries, "GetUser", "must reuse user loaded by GetActiveSessionUser")
		require.Equal(t, 3, rtts)
		require.Equal(t, 2, batches)
	})

	t.Run("tenant admin API token uses point token lookup, single GetUser, and 3 RTTs (7 SQL queries)", func(t *testing.T) {
		db := newReauthFakeDB(now)
		db.memberships["tnt_1:usr_1"] = sqlc.Membership{TenantID: "tnt_1", UserID: "usr_1", Role: authz.TenantAdmin, Status: "active"}

		id := auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}}
		reader := &BuildLogReader{store: &reauthBatchedStore{db: db}, tenantID: "tnt_1", buildID: "cib_1", identity: id, hasIdentity: true}
		ctx := tenant.With(auth.WithIdentity(context.Background(), id), tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

		page, err := reader.Read(ctx, 0, 10)
		require.NoError(t, err)
		require.Len(t, page.Items, 2)

		queries, rtts, _, scanned := db.snapshotCounters()
		require.Equal(t, []string{
			"GetUser",
			"GetActiveApiTokenByID",
			"GetCustomImageBuild",
			"GetCustomImage",
			"GetTenant",
			"GetMembership",
			"ListImageBuildLogs",
		}, queries)
		require.Equal(t, 1, countString(queries, "GetUser"))
		require.NotContains(t, queries, "ListUserApiTokens")
		require.Equal(t, 3, rtts)
		require.Equal(t, 1, scanned)
	})

	t.Run("demoted tenant admin mid-stream falls back to live ListProjectRolesOfUser and denies when not project admin", func(t *testing.T) {
		db := newReauthFakeDB(now)
		db.memberships["tnt_1:usr_1"] = sqlc.Membership{TenantID: "tnt_1", UserID: "usr_1", Role: authz.Member, Status: "active"}
		db.projectRoles["tnt_1:usr_1"] = []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_1", Role: authz.ProjectMember}}

		id := auth.Identity{UserID: "usr_1", SessionID: "ses_1"}
		reader := &BuildLogReader{store: &reauthBatchedStore{db: db}, tenantID: "tnt_1", buildID: "cib_1", identity: id, hasIdentity: true}
		ctx := tenant.With(auth.WithIdentity(context.Background(), id), tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

		_, err := reader.Read(ctx, 0, 10)
		require.Error(t, err)
		require.Equal(t, errs.CodeNotFound, errs.From(err).Code)
		require.Equal(t, "custom image build", errs.From(err).Details["resource"])

		queries, _, _, _ := db.snapshotCounters()
		require.Contains(t, queries, "ListProjectRolesOfUser", "demoted admin must check live project roles")
		require.NotContains(t, queries, "ListImageBuildLogs", "unauthorized read must never fetch log chunks")
	})

	t.Run("demoted tenant admin who retains project_admin on image project still allowed", func(t *testing.T) {
		db := newReauthFakeDB(now)
		db.memberships["tnt_1:usr_1"] = sqlc.Membership{TenantID: "tnt_1", UserID: "usr_1", Role: authz.Member, Status: "active"}
		db.projectRoles["tnt_1:usr_1"] = []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_1", Role: authz.ProjectAdmin}}

		id := auth.Identity{UserID: "usr_1", SessionID: "ses_1"}
		reader := &BuildLogReader{store: &reauthBatchedStore{db: db}, tenantID: "tnt_1", buildID: "cib_1", identity: id, hasIdentity: true}
		ctx := tenant.With(auth.WithIdentity(context.Background(), id), tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

		page, err := reader.Read(ctx, 0, 10)
		require.NoError(t, err)
		require.Len(t, page.Items, 2)
	})

	t.Run("revoked API token denies before loading image or logs", func(t *testing.T) {
		db := newReauthFakeDB(now)
		tok := db.tokens["tok_1"]
		tok.Revoked = true
		db.tokens["tok_1"] = tok

		id := auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}}
		reader := &BuildLogReader{store: &reauthBatchedStore{db: db}, tenantID: "tnt_1", buildID: "cib_1", identity: id, hasIdentity: true}
		ctx := tenant.With(auth.WithIdentity(context.Background(), id), tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

		_, err := reader.Read(ctx, 0, 10)
		require.ErrorContains(t, err, "stream API token is no longer active")

		queries, _, _, _ := db.snapshotCounters()
		require.NotContains(t, queries, "GetCustomImage")
		require.NotContains(t, queries, "ListImageBuildLogs")
	})

	t.Run("batched GetCustomImage NotFound remaps to custom image build and preserves DB errors", func(t *testing.T) {
		dbErr := errors.New("db connection dropped")
		for _, tc := range []struct {
			name     string
			imageErr error
			wantCode errs.Code
			wantErr  error
		}{
			{name: "not found remapped", imageErr: pgx.ErrNoRows, wantCode: errs.CodeNotFound},
			{name: "db error preserved", imageErr: dbErr, wantErr: dbErr},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := newReauthFakeDB(now)
				db.imageErr = tc.imageErr
				id := auth.Identity{UserID: "usr_1", SessionID: "ses_1"}
				reader := &BuildLogReader{store: &reauthBatchedStore{db: db}, tenantID: "tnt_1", buildID: "cib_1", identity: id, hasIdentity: true}
				ctx := tenant.With(auth.WithIdentity(context.Background(), id), tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

				_, err := reader.Read(ctx, 0, 10)
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr)
					return
				}
				e := errs.From(err)
				require.Equal(t, tc.wantCode, e.Code)
				require.Equal(t, "custom image build", e.Details["resource"])
			})
		}
	})

	t.Run("tenant mismatch rejects with zero DB queries", func(t *testing.T) {
		db := newReauthFakeDB(now)
		id := auth.Identity{UserID: "usr_1", SessionID: "ses_1"}
		reader := &BuildLogReader{store: &reauthBatchedStore{db: db}, tenantID: "tnt_other", buildID: "cib_1", identity: id, hasIdentity: true}
		ctx := tenant.With(auth.WithIdentity(context.Background(), id), tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

		_, err := reader.Read(ctx, 0, 10)
		require.Equal(t, errs.CodeNotFound, errs.From(err).Code)
		queries, rtts, _, _ := db.snapshotCounters()
		require.Empty(t, queries)
		require.Zero(t, rtts)
	})
}

func countString(xs []string, target string) int {
	n := 0
	for _, x := range xs {
		if x == target {
			n++
		}
	}
	return n
}

func legacyCheckRouteIdentityAPIToken(ctx context.Context, q *sqlc.Queries, identity InstanceRoute, now time.Time) error {
	user, err := q.GetUser(ctx, identity.UserID)
	if err := validateSessionUser(user, err, ""); err != nil {
		return err
	}
	tokens, err := q.ListUserApiTokens(ctx, sqlc.ListUserApiTokensParams{UserID: identity.UserID, Now: ts(now)})
	if err != nil {
		return err
	}
	for _, token := range tokens {
		if token.ID == identity.APITokenID && slices.Equal(token.Scopes, identity.APITokenScopes) {
			return nil
		}
	}
	return errInvalidSession
}

func legacyRefreshAuthorization(ctx context.Context, st Store, tenantID, userID, scope string, identity auth.Identity) error {
	return st.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, func(q *sqlc.Queries) error {
		now := ts(time.Now())
		if identity.TokenID == "" {
			u, err := q.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{FamilyID: identity.SessionID, UserID: identity.UserID, Now: now})
			if err != nil || u.Status != "active" {
				return errors.New("inactive")
			}
		} else {
			u, err := q.GetUser(ctx, identity.UserID)
			if err != nil || u.Status != "active" {
				return errors.New("inactive")
			}
			tokens, err := q.ListUserApiTokens(ctx, sqlc.ListUserApiTokensParams{UserID: identity.UserID, Now: now})
			if err != nil {
				return err
			}
			found := false
			for _, tok := range tokens {
				if tok.ID == identity.TokenID && slices.Equal(tok.Scopes, identity.Scopes) {
					found = true
					break
				}
			}
			if !found {
				return errors.New("token inactive")
			}
		}
		if _, err := loadEventFilter(ctx, q, tenantID, userID, scope); err != nil {
			return err
		}
		_, err := q.GetEnvironmentIDRolloutState(ctx)
		return err
	})
}

func legacyBuildLogReaderRead(ctx context.Context, st Store, tenantID, buildID string, identity auth.Identity) error {
	svc := &CustomImageService{store: st}
	return svc.withAccess(ctx, func(q *sqlc.Queries, access imageAccess) error {
		now := ts(time.Now())
		if identity.TokenID == "" {
			u, err := q.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{FamilyID: identity.SessionID, UserID: identity.UserID, Now: now})
			if err != nil || u.Status != "active" {
				return errors.New("inactive")
			}
		} else {
			u, err := q.GetUser(ctx, identity.UserID)
			if err != nil || u.Status != "active" {
				return errors.New("inactive")
			}
			tokens, err := q.ListUserApiTokens(ctx, sqlc.ListUserApiTokensParams{UserID: identity.UserID, Now: now})
			if err != nil {
				return err
			}
			found := false
			for _, tok := range tokens {
				if tok.ID == identity.TokenID && slices.Equal(tok.Scopes, identity.Scopes) {
					found = true
					break
				}
			}
			if !found {
				return errors.New("token inactive")
			}
		}
		b, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: tenantID, ID: buildID})
		if err != nil {
			return err
		}
		img, err := svc.loadImage(ctx, q, access, b.CustomImageID, false)
		if err != nil {
			return err
		}
		filter, err := loadEventFilter(ctx, q, tenantID, identity.UserID, "tenant")
		if err != nil {
			return err
		}
		if !filter.active || !canManageImageWithFilter(filter, img) {
			return errs.NotFound("custom image build")
		}
		_, err = q.ListImageBuildLogs(ctx, sqlc.ListImageBuildLogsParams{TenantID: tenantID, BuildID: buildID, AfterSeq: 0, MaxRows: 10})
		return err
	})
}

func BenchmarkReauth_APITokenLookup(b *testing.B) {
	now := time.Unix(1_800_000_000, 0).UTC()
	future := now.Add(time.Hour)
	seed := func() *reauthFakeDB {
		db := newReauthFakeDB(now)
		for i := range 20 {
			id := fmt.Sprintf("tok_extra_%02d", i)
			db.tokens[id] = reauthTokenRecord{ID: id, UserID: "usr_1", Scopes: []string{ScopeRead, ScopeWrite}, ExpiresAt: &future}
		}
		return db
	}
	identity := InstanceRoute{UserID: "usr_1", APITokenID: "tok_1", APITokenScopes: []string{ScopeRead, ScopeWrite}}

	b.Run("Before_ListUserApiTokens_21Tokens", func(b *testing.B) {
		db := seed()
		q := sqlc.New(db)
		b.ResetTimer()
		for range b.N {
			if err := legacyCheckRouteIdentityAPIToken(b.Context(), q, identity, now); err != nil {
				b.Fatal(err)
			}
		}
		queries, rtts, _, scanned := db.snapshotCounters()
		b.ReportMetric(float64(len(queries))/float64(b.N), "sql_queries/op")
		b.ReportMetric(float64(rtts)/float64(b.N), "db_rtts/op")
		b.ReportMetric(float64(scanned)/float64(b.N), "token_rows_scanned/op")
	})

	b.Run("After_GetActiveApiTokenByID_PointQuery", func(b *testing.B) {
		db := seed()
		q := sqlc.New(db)
		b.ResetTimer()
		for range b.N {
			if err := checkRouteIdentity(b.Context(), q, identity, now); err != nil {
				b.Fatal(err)
			}
		}
		queries, rtts, _, scanned := db.snapshotCounters()
		b.ReportMetric(float64(len(queries))/float64(b.N), "sql_queries/op")
		b.ReportMetric(float64(rtts)/float64(b.N), "db_rtts/op")
		b.ReportMetric(float64(scanned)/float64(b.N), "token_rows_scanned/op")
	})
}

func BenchmarkReauth_EventStreamRefreshAuthorization_500usRTT(b *testing.B) {
	const simulatedRTT = 500 * time.Microsecond
	now := time.Now()
	future := now.Add(time.Hour)

	for _, mode := range []struct {
		name     string
		identity auth.Identity
	}{
		{name: "Session", identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}},
		{name: "APIToken", identity: auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}}},
	} {
		b.Run("Before_"+mode.name, func(b *testing.B) {
			db := newReauthFakeDB(now)
			for i := range 20 {
				id := fmt.Sprintf("tok_extra_%02d", i)
				db.tokens[id] = reauthTokenRecord{ID: id, UserID: "usr_1", Scopes: []string{ScopeRead, ScopeWrite}, ExpiresAt: &future}
			}
			db.rttDelay = simulatedRTT
			st := &reauthSequentialStore{db: db}
			b.ResetTimer()
			for range b.N {
				if err := legacyRefreshAuthorization(b.Context(), st, "tnt_1", "usr_1", "tenant", mode.identity); err != nil {
					b.Fatal(err)
				}
			}
			queries, rtts, _, scanned := db.snapshotCounters()
			b.ReportMetric(float64(len(queries))/float64(b.N), "sql_queries/op")
			b.ReportMetric(float64(rtts)/float64(b.N), "db_rtts/op")
			b.ReportMetric(float64(scanned)/float64(b.N), "token_rows_scanned/op")
		})

		b.Run("After_"+mode.name, func(b *testing.B) {
			db := newReauthFakeDB(now)
			for i := range 20 {
				id := fmt.Sprintf("tok_extra_%02d", i)
				db.tokens[id] = reauthTokenRecord{ID: id, UserID: "usr_1", Scopes: []string{ScopeRead, ScopeWrite}, ExpiresAt: &future}
			}
			db.rttDelay = simulatedRTT
			stream := &EventStream{
				store:       &reauthBatchedStore{db: db},
				scope:       "tenant",
				identity:    mode.identity,
				hasIdentity: true,
				filter: eventFilter{
					tenantID: "tnt_1",
					userID:   "usr_1",
					active:   true,
					member:   map[string]bool{"prj_1": true},
					projects: map[string]bool{"prj_1": true},
				},
				rollout: domain.EnvironmentIDRolloutComplete,
			}
			b.ResetTimer()
			for range b.N {
				if _, _, err := stream.refreshAuthorization(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
			queries, rtts, _, scanned := db.snapshotCounters()
			b.ReportMetric(float64(len(queries))/float64(b.N), "sql_queries/op")
			b.ReportMetric(float64(rtts)/float64(b.N), "db_rtts/op")
			b.ReportMetric(float64(scanned)/float64(b.N), "token_rows_scanned/op")
		})
	}
}

func BenchmarkReauth_BuildLogReaderRead_500usRTT(b *testing.B) {
	const simulatedRTT = 500 * time.Microsecond
	now := time.Now()
	future := now.Add(time.Hour)

	for _, mode := range []struct {
		name     string
		role     string
		identity auth.Identity
	}{
		{name: "TenantAdmin_Session", role: authz.TenantAdmin, identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}},
		{name: "TenantAdmin_APIToken", role: authz.TenantAdmin, identity: auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead, ScopeWrite}}},
		{name: "ProjectAdmin_Session", role: authz.Member, identity: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}},
	} {
		seed := func() *reauthFakeDB {
			db := newReauthFakeDB(now)
			db.memberships["tnt_1:usr_1"] = sqlc.Membership{TenantID: "tnt_1", UserID: "usr_1", Role: mode.role, Status: "active"}
			for i := range 20 {
				id := fmt.Sprintf("tok_extra_%02d", i)
				db.tokens[id] = reauthTokenRecord{ID: id, UserID: "usr_1", Scopes: []string{ScopeRead, ScopeWrite}, ExpiresAt: &future}
			}
			db.rttDelay = simulatedRTT
			return db
		}
		ctx := tenant.With(auth.WithIdentity(context.Background(), mode.identity), tenant.Scope{TenantID: "tnt_1", Role: mode.role})

		b.Run("Before_"+mode.name, func(b *testing.B) {
			db := seed()
			st := &reauthSequentialStore{db: db}
			b.ResetTimer()
			for range b.N {
				if err := legacyBuildLogReaderRead(ctx, st, "tnt_1", "cib_1", mode.identity); err != nil {
					b.Fatal(err)
				}
			}
			queries, rtts, _, scanned := db.snapshotCounters()
			b.ReportMetric(float64(len(queries))/float64(b.N), "sql_queries/op")
			b.ReportMetric(float64(rtts)/float64(b.N), "db_rtts/op")
			b.ReportMetric(float64(scanned)/float64(b.N), "token_rows_scanned/op")
		})

		b.Run("After_"+mode.name, func(b *testing.B) {
			db := seed()
			reader := &BuildLogReader{
				store:       &reauthBatchedStore{db: db},
				tenantID:    "tnt_1",
				buildID:     "cib_1",
				identity:    mode.identity,
				hasIdentity: true,
			}
			b.ResetTimer()
			for range b.N {
				if _, err := reader.Read(ctx, 0, 10); err != nil {
					b.Fatal(err)
				}
			}
			queries, rtts, _, scanned := db.snapshotCounters()
			b.ReportMetric(float64(len(queries))/float64(b.N), "sql_queries/op")
			b.ReportMetric(float64(rtts)/float64(b.N), "db_rtts/op")
			b.ReportMetric(float64(scanned)/float64(b.N), "token_rows_scanned/op")
		})
	}
}
