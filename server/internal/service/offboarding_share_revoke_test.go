package service

import (
	"context"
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

func TestRemoveMemberRevokesOutgoingSharesAndPreservesAdminBreakGlass(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	grants := []sqlc.BreakGlassGrant{
		// Outgoing share owned by departed member in prj_1 -> MUST be revoked.
		{ID: "bgg_out_share_active", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_depart", RequesterID: "usr_peer", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		{ID: "bgg_out_share_pending", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_depart", RequesterID: "usr_peer2", Status: domain.BreakGlassPending, Kind: domain.GrantKindShare},
		// Outgoing share owned by departed member in ANOTHER project -> MUST be preserved on project removal.
		{ID: "bgg_out_share_other_proj", TenantID: "tnt_1", ProjectID: "prj_2", InstanceID: "ins_2", OwnerID: "usr_depart", RequesterID: "usr_peer", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		// Admin break-glass on departed member's instance in prj_1 -> MUST be preserved!
		{ID: "bgg_admin_bg_on_depart", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_depart", RequesterID: "usr_admin", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
		// Incoming share requested by departed member in prj_1 -> MUST be revoked.
		{ID: "bgg_in_share", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_3", OwnerID: "usr_peer", RequesterID: "usr_depart", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		// Incoming break-glass requested by departed member in prj_1 -> revoked for normal member, preserved for active tenant_admin.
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
			q := sqlc.New(mockExecQueryDB{
				queryRow: func(query string, args ...any) pgx.Row {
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
		// Admin break-glass on disabled member's instance must NOT be revoked.
		{ID: "bgg_admin_bg_on_disabled", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_disabled", RequesterID: "usr_admin", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
		{ID: "bgg_in_share", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_3", OwnerID: "usr_peer", RequesterID: "usr_disabled", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		{ID: "bgg_in_bg", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_3", OwnerID: "usr_peer", RequesterID: "usr_disabled", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
	}

	var revokedIDs []string
	q := sqlc.New(mockExecQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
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
	if !slices.Equal(revokedIDs, want) {
		t.Fatalf("revoked = %v, want %v", revokedIDs, want)
	}
}

func TestRoleDowngradeDoesNotRevokeOutgoingShares(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	grants := []sqlc.BreakGlassGrant{
		// Outgoing share owned by downgraded user -> MUST NOT be revoked!
		{ID: "bgg_out_share", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_demoted", RequesterID: "usr_peer", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare},
		// Incoming break-glass requested by downgraded user in prj_1 -> MUST be revoked.
		{ID: "bgg_in_bg", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_2", OwnerID: "usr_peer", RequesterID: "usr_demoted", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
		// Admin break-glass on downgraded user's instance -> MUST NOT be revoked.
		{ID: "bgg_admin_bg", TenantID: "tnt_1", ProjectID: "prj_1", InstanceID: "ins_1", OwnerID: "usr_demoted", RequesterID: "usr_admin", Status: domain.BreakGlassActive, Kind: domain.GrantKindBreakGlass},
	}

	t.Run("project role downgrade preserves outgoing shares", func(t *testing.T) {
		var revokedIDs []string
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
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
		if !slices.Equal(revokedIDs, []string{"bgg_in_bg"}) {
			t.Fatalf("revoked = %v, want [bgg_in_bg]", revokedIDs)
		}
	})

	t.Run("tenant admin downgrade preserves outgoing shares", func(t *testing.T) {
		var revokedIDs []string
		q := sqlc.New(mockExecQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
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
		if !slices.Equal(revokedIDs, []string{"bgg_in_bg"}) {
			t.Fatalf("revoked = %v, want [bgg_in_bg]", revokedIDs)
		}
	})
}
