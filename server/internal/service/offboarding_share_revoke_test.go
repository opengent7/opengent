package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type noopInstanceStopper struct{}

func (noopInstanceStopper) RequestStop(context.Context, *sqlc.Queries, pgx.Tx, lifecycle.StopFilter, lifecycle.Actor) (int, error) {
	return 0, nil
}

type projectRoleSliceRows struct {
	pgx.Rows
	items []sqlc.ListProjectRolesOfUserRow
	idx   int
}

func (r *projectRoleSliceRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *projectRoleSliceRows) Scan(dest ...any) error {
	row := r.items[r.idx-1]
	*dest[0].(*string) = row.ProjectID
	*dest[1].(*string) = row.Role
	return nil
}

func (r *projectRoleSliceRows) Close()     {}
func (r *projectRoleSliceRows) Err() error { return nil }

func memberRow(userID, role, status string) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = userID
		*dest[1].(*string) = role
		*dest[2].(*string) = status
		*dest[4].(*string) = userID + "@example.com"
		*dest[5].(*string) = userID
		return nil
	}}
}

func filterGrants(all []sqlc.BreakGlassGrant, userID string, status, kind pgtype.Text) []sqlc.BreakGlassGrant {
	var out []sqlc.BreakGlassGrant
	for _, g := range all {
		if g.RequesterID != userID && g.OwnerID != userID {
			continue
		}
		if status.Valid && g.Status != status.String {
			continue
		}
		if kind.Valid && g.Kind != kind.String {
			continue
		}
		out = append(out, g)
	}
	return out
}

type offboardingGrantQueryTrace struct {
	grants        []sqlc.BreakGlassGrant
	users         map[string]string
	roles         map[string]string
	absentProject map[string]bool
	currentGrant  string
	failUserID    string
	events        []string
}

func (o *offboardingGrantQueryTrace) row(query string, args ...any) (pgx.Row, bool) {
	switch {
	case strings.Contains(query, "-- name: GetBreakGlassGrantForUpdate "):
		id := args[1].(string)
		o.currentGrant = id
		o.events = append(o.events, "lock:"+id)
		for _, grant := range o.grants {
			if grant.ID == id {
				return breakGlassGrantTestRow(grant), true
			}
		}
		return instanceErrorRow{err: pgx.ErrNoRows}, true
	case strings.Contains(query, "-- name: GetUser "):
		id := args[0].(string)
		if o.currentGrant == "" {
			return instanceErrorRow{err: pgx.ErrNoRows}, true
		}
		o.events = append(o.events, "check:"+o.currentGrant)
		if id == o.failUserID {
			return instanceErrorRow{err: errors.New("qualification lookup failed")}, true
		}
		status := o.users[id]
		if status == "" {
			status = "active"
		}
		return breakGlassQualificationUserRow(id, status, "human", false), true
	case strings.Contains(query, "-- name: GetMembership "):
		id := args[1].(string)
		if o.currentGrant == "" {
			return instanceErrorRow{err: pgx.ErrNoRows}, true
		}
		role := o.roles[id]
		if role == "" {
			role = authz.Member
		}
		return breakGlassQualificationMembershipRow("tnt_1", id, role, "active"), true
	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		id := args[2].(string)
		if o.absentProject[id] {
			return instanceErrorRow{err: pgx.ErrNoRows}, true
		}
		role := o.roles[id]
		if role == "" {
			role = authz.ProjectMember
		}
		return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = role; return nil }}, true
	case strings.Contains(query, "-- name: RevokeBreakGlassGrant "):
		id := args[3].(string)
		o.events = append(o.events, "revoke:"+id)
		return grantRow(id, "tnt_1", "prj_1", "ins_1", "usr_peer", "usr_depart", domain.BreakGlassRevoked, domain.GrantKindShare, time.Now()), true
	default:
		return nil, false
	}
}

func (o *offboardingGrantQueryTrace) assertLockBeforeQualification(t *testing.T) {
	t.Helper()
	locks, checks, revokes := map[string]int{}, map[string]int{}, map[string]int{}
	for i, event := range o.events {
		kind, id, ok := strings.Cut(event, ":")
		if !ok {
			t.Fatalf("invalid query trace event %q", event)
		}
		switch kind {
		case "lock":
			locks[id] = i
		case "check":
			if checks[id] == 0 {
				checks[id] = i + 1
			}
		case "revoke":
			revokes[id] = i + 1
		}
	}
	for id, revoke := range revokes {
		check := checks[id] - 1
		if lock, ok := locks[id]; !ok || check < lock || revoke <= check {
			t.Errorf("grant %s query order does not lock then qualify then revoke: %v", id, o.events)
		}
	}
}

func TestRemoveMemberRevokesOutgoingSharesAndPreservesAdminBreakGlass(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	grants := []sqlc.BreakGlassGrant{
		{ID: "bgg_out_share_active", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_depart", RequesterID: "usr_peer", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		{ID: "bgg_out_share_pending", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_depart", RequesterID: "usr_peer2", Status: domain.BreakGlassPending, Kind: domain.GrantKindShare},
		{ID: "bgg_out_share_other_proj", TenantID: "tnt_1", ProjectID: "prj_2", InstanceID: "ins_2", OwnerID: "usr_depart", RequesterID: "usr_peer", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		{ID: "bgg_admin_bg_on_depart", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_depart", RequesterID: "usr_admin", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
		{ID: "bgg_in_share", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_3", OwnerID: "usr_peer", RequesterID: "usr_depart", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		{ID: "bgg_in_bg", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_3", OwnerID: "usr_peer", RequesterID: "usr_depart", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
	}

	for _, tc := range []struct {
		name        string
		tenantRole  string
		wantRevoked []string
	}{
		{
			name:        "regular member removal revokes outgoing shares and incoming grants while preserving admin break-glass",
			tenantRole:  authz.Member,
			wantRevoked: []string{"bgg_in_bg", "bgg_in_share", "bgg_out_share_active", "bgg_out_share_pending"},
		},
		{
			name:        "active tenant admin removed from project still revokes outgoing and incoming shares while keeping break-glass",
			tenantRole:  authz.TenantAdmin,
			wantRevoked: []string{"bgg_in_share", "bgg_out_share_active", "bgg_out_share_pending"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var revokedIDs []string
			trace := &offboardingGrantQueryTrace{grants: grants, absentProject: map[string]bool{"usr_depart": true}}
			q := sqlc.New(mockExecQueryDB{
				queryRow: func(query string, args ...any) pgx.Row {
					if row, ok := trace.row(query, args...); ok {
						if strings.Contains(query, "RevokeBreakGlassGrant") {
							revokedIDs = append(revokedIDs, args[3].(string))
						}
						return row
					}
					switch {
					case strings.Contains(query, "-- name: GetProject "):
						return projectRow("prj_1", "tnt_1", "demo")
					case strings.Contains(query, "-- name: GetProjectMemberRole "):
						return instanceErrorRow{err: pgx.ErrNoRows}
					case strings.Contains(query, "-- name: GetMember "):
						return memberRow("usr_depart", tc.tenantRole, "active")
					case strings.Contains(query, "-- name: RevokeBreakGlassGrant "):
						id := args[3].(string)
						revokedIDs = append(revokedIDs, id)
						return grantRow(id, "tnt_1", "prj_1", "ins_1", "usr_depart", "usr_peer", domain.BreakGlassRevoked, domain.GrantKindShare, now)
					default:
						t.Fatalf("unexpected QueryRow: %s", query)
						return nil
					}
				},
				query: func(query string, args ...any) (pgx.Rows, error) {
					switch {
					case strings.Contains(query, "-- name: RevokeModelVirtualKeysFor "):
						return emptyRows{}, nil
					case strings.Contains(query, "-- name: ListBreakGlassGrants "):
						userID := args[2].(string)
						status := args[5].(pgtype.Text)
						kind := args[6].(pgtype.Text)
						return &grantSliceRows{items: filterGrants(grants, userID, status, kind)}, nil
					default:
						t.Fatalf("unexpected Query: %s", query)
						return emptyRows{}, nil
					}
				},
				exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
					switch {
					case strings.Contains(query, "-- name: RemoveProjectMember "):
						return pgconn.NewCommandTag("DELETE 1"), nil
					case strings.Contains(query, "-- name: RevokeModelVirtualKeysByScope "):
						return pgconn.NewCommandTag("UPDATE 0"), nil
					case strings.Contains(query, "-- name: InsertAuditLog "):
						return pgconn.NewCommandTag("INSERT 1"), nil
					default:
						t.Fatalf("unexpected Exec: %s", query)
						return pgconn.CommandTag{}, nil
					}
				},
			})
			svc := NewProjectService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), noopInstanceStopper{}, nil)

			if err := svc.RemoveMember(ctx, "prj_1", "usr_depart"); err != nil {
				t.Fatalf("RemoveMember() err = %v", err)
			}
			slices.Sort(revokedIDs)
			trace.assertLockBeforeQualification(t)
			if !slices.Equal(revokedIDs, tc.wantRevoked) {
				t.Fatalf("revoked = %v, want %v", revokedIDs, tc.wantRevoked)
			}
		})
	}
}

func TestDisableMemberRevokesOutgoingSharesAndPreservesAdminBreakGlass(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	grants := []sqlc.BreakGlassGrant{
		{ID: "bgg_out_share_p1", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_disabled", RequesterID: "usr_peer", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		{ID: "bgg_out_share_p2", TenantID: "tnt_1", ProjectID: "prj_2", InstanceID: "ins_2", OwnerID: "usr_disabled", RequesterID: "usr_peer", Status: domain.BreakGlassPending, Kind: domain.GrantKindShare},
		{ID: "bgg_admin_bg_on_disabled", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_disabled", RequesterID: "usr_admin", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
		{ID: "bgg_in_share", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_3", OwnerID: "usr_peer", RequesterID: "usr_disabled", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		{ID: "bgg_in_bg", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_3", OwnerID: "usr_peer", RequesterID: "usr_disabled", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
	}

	var revokedIDs []string
	trace := &offboardingGrantQueryTrace{grants: grants, users: map[string]string{"usr_disabled": "disabled"}}
	q := sqlc.New(mockExecQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			if row, ok := trace.row(query, args...); ok {
				if strings.Contains(query, "RevokeBreakGlassGrant") {
					revokedIDs = append(revokedIDs, args[3].(string))
				}
				return row
			}
			switch {
			case strings.Contains(query, "-- name: GetMember "):
				return memberRow("usr_disabled", authz.Member, "active")
			case strings.Contains(query, "-- name: CountActiveTenantAdmins "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = 2; return nil }}
			case strings.Contains(query, "-- name: RevokeBreakGlassGrant "):
				id := args[3].(string)
				revokedIDs = append(revokedIDs, id)
				return grantRow(id, "tnt_1", "prj_1", "ins_1", "usr_disabled", "usr_peer", domain.BreakGlassRevoked, domain.GrantKindShare, now)
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
		query: func(query string, args ...any) (pgx.Rows, error) {
			switch {
			case strings.Contains(query, "-- name: RevokeModelVirtualKeysFor "):
				return emptyRows{}, nil
			case strings.Contains(query, "-- name: ListBreakGlassGrants "):
				userID := args[2].(string)
				status := args[5].(pgtype.Text)
				kind := args[6].(pgtype.Text)
				return &grantSliceRows{items: filterGrants(grants, userID, status, kind)}, nil
			default:
				t.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			switch {
			case strings.Contains(query, "-- name: LockTenantAdmins "),
				strings.Contains(query, "-- name: UpdateMembership "),
				strings.Contains(query, "-- name: RevokeModelVirtualKeysByScope "),
				strings.Contains(query, "-- name: InsertAuditLog "):
				return pgconn.NewCommandTag("OK 1"), nil
			default:
				t.Fatalf("unexpected Exec: %s", query)
				return pgconn.CommandTag{}, nil
			}
		},
	})
	svc := NewMemberService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), nil, fixedClock(now), nil, noopInstanceStopper{}, nil, nil)

	disabled := "disabled"
	if _, err := svc.Update(ctx, "usr_disabled", MemberUpdate{Status: &disabled}); err != nil {
		t.Fatalf("Update(disabled) err = %v", err)
	}
	slices.Sort(revokedIDs)
	want := []string{"bgg_in_bg", "bgg_in_share", "bgg_out_share_p1", "bgg_out_share_p2"}
	trace.assertLockBeforeQualification(t)
	if !slices.Equal(revokedIDs, want) {
		t.Fatalf("revoked = %v, want %v", revokedIDs, want)
	}
}

func TestRoleDowngradeDoesNotRevokeOutgoingShares(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	grants := []sqlc.BreakGlassGrant{
		{ID: "bgg_out_share", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_demoted", RequesterID: "usr_peer", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		{ID: "bgg_in_bg", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_2", OwnerID: "usr_peer", RequesterID: "usr_demoted", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
		{ID: "bgg_admin_bg", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_demoted", RequesterID: "usr_admin", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
	}

	t.Run("project role downgrade preserves outgoing shares", func(t *testing.T) {
		var revokedIDs []string
		trace := &offboardingGrantQueryTrace{grants: grants, roles: map[string]string{"usr_demoted": authz.ProjectMember}}
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
				if row, ok := trace.row(query, args...); ok {
					if strings.Contains(query, "RevokeBreakGlassGrant") {
						revokedIDs = append(revokedIDs, args[3].(string))
					}
					return row
				}
				switch {
				case strings.Contains(query, "-- name: GetProject "):
					return projectRow("prj_1", "tnt_1", "demo")
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return instanceErrorRow{err: pgx.ErrNoRows}
				case strings.Contains(query, "-- name: GetMember "):
					return memberRow("usr_demoted", authz.Member, "active")
				case strings.Contains(query, "-- name: RevokeBreakGlassGrant "):
					id := args[3].(string)
					revokedIDs = append(revokedIDs, id)
					return grantRow(id, "tnt_1", "prj_1", "ins_2", "usr_peer", "usr_demoted", domain.BreakGlassRevoked, domain.GrantKindBreakGlass, now)
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			query: func(query string, args ...any) (pgx.Rows, error) {
				if strings.Contains(query, "-- name: ListBreakGlassGrants ") {
					userID := args[2].(string)
					status := args[5].(pgtype.Text)
					kind := args[6].(pgtype.Text)
					return &grantSliceRows{items: filterGrants(grants, userID, status, kind)}, nil
				}
				t.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: UpdateProjectMemberRole "):
					return pgconn.NewCommandTag("UPDATE 1"), nil
				case strings.Contains(query, "-- name: InsertAuditLog "):
					return pgconn.NewCommandTag("INSERT 1"), nil
				default:
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				}
			},
		})
		svc := NewProjectService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), noopInstanceStopper{}, nil)

		if err := svc.UpdateMemberRole(ctx, "prj_1", "usr_demoted", authz.ProjectMember); err != nil {
			t.Fatalf("UpdateMemberRole() err = %v", err)
		}
		trace.assertLockBeforeQualification(t)
		if !slices.Equal(revokedIDs, []string{"bgg_in_bg"}) {
			t.Fatalf("revoked = %v, want [bgg_in_bg]", revokedIDs)
		}
	})

	t.Run("tenant admin downgrade preserves outgoing shares", func(t *testing.T) {
		var revokedIDs []string
		trace := &offboardingGrantQueryTrace{grants: grants, roles: map[string]string{"usr_demoted": authz.ProjectMember}, absentProject: map[string]bool{}}
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
				if row, ok := trace.row(query, args...); ok {
					if strings.Contains(query, "RevokeBreakGlassGrant") {
						revokedIDs = append(revokedIDs, args[3].(string))
					}
					return row
				}
				switch {
				case strings.Contains(query, "-- name: GetMember "):
					return memberRow("usr_demoted", authz.TenantAdmin, "active")
				case strings.Contains(query, "-- name: CountActiveTenantAdmins "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*int64) = 2; return nil }}
				case strings.Contains(query, "-- name: RevokeBreakGlassGrant "):
					id := args[3].(string)
					revokedIDs = append(revokedIDs, id)
					return grantRow(id, "tnt_1", "prj_1", "ins_2", "usr_peer", "usr_demoted", domain.BreakGlassRevoked, domain.GrantKindBreakGlass, now)
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
			query: func(query string, args ...any) (pgx.Rows, error) {
				switch {
				case strings.Contains(query, "-- name: ListProjectRolesOfUser "):
					return &projectRoleSliceRows{items: []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_1", Role: authz.ProjectMember}}}, nil
				case strings.Contains(query, "-- name: ListBreakGlassGrants "):
					userID := args[2].(string)
					status := args[5].(pgtype.Text)
					kind := args[6].(pgtype.Text)
					return &grantSliceRows{items: filterGrants(grants, userID, status, kind)}, nil
				default:
					t.Fatalf("unexpected Query: %s", query)
					return emptyRows{}, nil
				}
			},
			exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: LockTenantAdmins "),
					strings.Contains(query, "-- name: UpdateMembership "),
					strings.Contains(query, "-- name: InsertAuditLog "):
					return pgconn.NewCommandTag("OK 1"), nil
				default:
					t.Fatalf("unexpected Exec: %s", query)
					return pgconn.CommandTag{}, nil
				}
			},
		})
		svc := NewMemberService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), nil, fixedClock(now), nil, noopInstanceStopper{}, nil, nil)

		memberRole := authz.Member
		if _, err := svc.Update(ctx, "usr_demoted", MemberUpdate{Role: &memberRole}); err != nil {
			t.Fatalf("Update(member) err = %v", err)
		}
		trace.assertLockBeforeQualification(t)
		if !slices.Equal(revokedIDs, []string{"bgg_in_bg"}) {
			t.Fatalf("revoked = %v, want [bgg_in_bg]", revokedIDs)
		}
	})
}

func TestOffboardingGrantQualificationFailureRetainsGrant(t *testing.T) {
	grant := sqlc.BreakGlassGrant{ID: "bgg_active_share", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_depart", RequesterID: "usr_peer", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare}
	trace := &offboardingGrantQueryTrace{grants: []sqlc.BreakGlassGrant{grant}, failUserID: "usr_peer"}
	q := sqlc.New(mockExecQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			if row, ok := trace.row(query, args...); ok {
				return row
			}
			return instanceErrorRow{err: pgx.ErrNoRows}
		},
		query: func(query string, args ...any) (pgx.Rows, error) {
			if strings.Contains(query, "-- name: ListBreakGlassGrants ") {
				return &grantSliceRows{items: filterGrants([]sqlc.BreakGlassGrant{grant}, args[2].(string), args[5].(pgtype.Text), args[6].(pgtype.Text))}, nil
			}
			return emptyRows{}, nil
		},
		exec: func(string, ...any) (pgconn.CommandTag, error) {
			t.Fatal("qualification lookup failure must prevent grant revocation")
			return pgconn.CommandTag{}, nil
		},
	})
	_, err := revokeBreakGlassGrantsFor(context.Background(), q, "tnt_1", "prj_1", "usr_depart", "", nil, true, time.Now(), "usr_admin")
	if err == nil || !strings.Contains(err.Error(), "qualification lookup failed") {
		t.Fatalf("revokeBreakGlassGrantsFor error=%v, want qualification failure", err)
	}
	if !slices.Equal(trace.events, []string{"lock:" + grant.ID, "check:" + grant.ID}) {
		t.Fatalf("query order after failed qualification=%v", trace.events)
	}
}
