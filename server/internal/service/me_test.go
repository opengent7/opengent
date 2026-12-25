package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type meFakeStore struct {
	scopes []store.Scope
	db     *meFakeDB
}

func (s *meFakeStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *meFakeStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.scopes = append(s.scopes, scope)
	return fn(sqlc.New(s.db))
}

func (s *meFakeStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.scopes = append(s.scopes, scope)
	return fn(sqlc.New(s.db), nil)
}

func (s *meFakeStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

type meFakeDB struct {
	user        sqlc.User
	memberships []sqlc.ListMembershipsForUserRow
	queries     []string
}

func (db *meFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (db *meFakeDB) Query(ctx context.Context, query string, _ ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries = append(db.queries, query)
	if strings.Contains(query, "ListMembershipsForUser") {
		return &meMembershipRows{rows: db.memberships}, nil
	}
	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (db *meFakeDB) QueryRow(ctx context.Context, query string, _ ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return meErrorRow{err: err}
	}
	db.queries = append(db.queries, query)
	if strings.Contains(query, "GetUser") {
		return meUserRow{u: db.user}
	}
	return meErrorRow{err: fmt.Errorf("unexpected queryRow: %s", query)}
}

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

func TestMeServiceGetSingleTransaction(t *testing.T) {
	now := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
	memberships := make([]sqlc.ListMembershipsForUserRow, 0, 51)
	for i := range 50 {
		memberships = append(memberships, sqlc.ListMembershipsForUserRow{
			TenantID:        fmt.Sprintf("tnt_%03d", i),
			UserID:          "usr_1",
			Role:            "member",
			Status:          "active",
			CreatedAt:       now,
			UpdatedAt:       now,
			TenantName:      fmt.Sprintf("Tenant %03d", i),
			TenantSlug:      fmt.Sprintf("tenant-%03d", i),
			TenantStatus:    "active",
			ManagesProjects: i%2 == 0,
		})
	}
	memberships = append(memberships, sqlc.ListMembershipsForUserRow{
		TenantID:        "tnt_disabled",
		UserID:          "usr_1",
		Role:            "member",
		Status:          "disabled",
		CreatedAt:       now,
		UpdatedAt:       now,
		TenantName:      "Disabled Tenant",
		TenantSlug:      "disabled-tenant",
		TenantStatus:    "active",
		ManagesProjects: true,
	})

	fs := &meFakeStore{
		db: &meFakeDB{
			user: sqlc.User{
				ID:          "usr_1",
				Email:       "alice@example.com",
				Name:        "Alice",
				Status:      "active",
				Preferences: []byte(`{}`),
				Kind:        "human",
			},
			memberships: memberships,
		},
	}
	svc := NewMeService(fs, nil).SetPortPreviewsEnabled(true)

	me, err := svc.Get(context.Background(), auth.Identity{UserID: "usr_1"})
	if err != nil {
		t.Fatalf("MeService.Get: %v", err)
	}
	if len(fs.scopes) != 1 {
		t.Fatalf("expected exactly 1 WithScope tx, got %d", len(fs.scopes))
	}
	wantScope := store.Scope{UserID: "usr_1", ReadOnly: true}
	if fs.scopes[0] != wantScope {
		t.Fatalf("unexpected scope: got %+v, want %+v", fs.scopes[0], wantScope)
	}
	if len(fs.db.queries) != 2 {
		t.Fatalf("expected 2 SQL statements (GetUser + ListMembershipsForUser), got %d", len(fs.db.queries))
	}
	if !me.PortPreviewsEnabled {
		t.Fatal("expected PortPreviewsEnabled=true")
	}
	if len(me.Tenants) != 50 {
		t.Fatalf("expected 50 active tenants (disabled filtered out), got %d", len(me.Tenants))
	}
	for i, tm := range me.Tenants {
		wantManages := i%2 == 0
		if tm.ManagesProjects != wantManages {
			t.Fatalf("tenant %s ManagesProjects=%v, want %v", tm.TenantID, tm.ManagesProjects, wantManages)
		}
	}
}

func TestMeServiceGetContextCanceled(t *testing.T) {
	fs := &meFakeStore{db: &meFakeDB{}}
	svc := NewMeService(fs, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := svc.Get(ctx, auth.Identity{UserID: "usr_1"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(fs.scopes) != 0 {
		t.Fatalf("expected 0 scopes opened on canceled context, got %d", len(fs.scopes))
	}
}
