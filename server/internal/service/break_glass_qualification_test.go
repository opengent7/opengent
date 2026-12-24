package service

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func breakGlassQualificationUserRow(id, status, kind string, superAdmin bool) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = id
		*dest[4].(*string) = status
		*dest[5].(*bool) = superAdmin
		*dest[18].(*string) = kind
		return nil
	}}
}

func breakGlassQualificationMembershipRow(tenantID, userID, role, status string) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = tenantID
		*dest[1].(*string) = userID
		*dest[2].(*string) = role
		*dest[3].(*string) = status
		return nil
	}}
}

func TestGrantStillAuthorizedRechecksAlternativeQualifications(t *testing.T) {
	tests := []struct {
		name       string
		kind       string
		requester  string
		owner      string
		userStatus map[string]string
		userRole   map[string]string
		project    map[string]bool
		want       bool
	}{
		{
			name:       "tenant admin remains eligible after project role change",
			kind:       domain.GrantKindBreakGlass,
			requester:  "usr_admin",
			owner:      "usr_owner",
			userStatus: map[string]string{"usr_admin": "active", "usr_owner": "active"},
			userRole:   map[string]string{"usr_admin": authz.TenantAdmin},
			want:       true,
		},
		{
			name:       "member without an eligible role loses break-glass",
			kind:       domain.GrantKindBreakGlass,
			requester:  "usr_member",
			owner:      "usr_owner",
			userStatus: map[string]string{"usr_member": "active", "usr_owner": "active"},
			userRole:   map[string]string{"usr_member": authz.Member},
			want:       false,
		},
		{
			name:       "disabled requester loses share",
			kind:       domain.GrantKindShare,
			requester:  "usr_member",
			owner:      "usr_owner",
			userStatus: map[string]string{"usr_member": "disabled", "usr_owner": "active"},
			userRole:   map[string]string{"usr_member": authz.Member, "usr_owner": authz.Member},
			project:    map[string]bool{"usr_member": true, "usr_owner": true},
			want:       false,
		},
		{
			name:       "owner leaving the project loses share",
			kind:       domain.GrantKindShare,
			requester:  "usr_member",
			owner:      "usr_owner",
			userStatus: map[string]string{"usr_member": "active", "usr_owner": "active"},
			userRole:   map[string]string{"usr_member": authz.Member, "usr_owner": authz.Member},
			project:    map[string]bool{"usr_member": true},
			want:       false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(mockQueryDB{queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetUser "):
					id := args[0].(string)
					return breakGlassQualificationUserRow(id, tc.userStatus[id], "human", false)
				case strings.Contains(query, "-- name: GetMembership "):
					id := args[1].(string)
					return breakGlassQualificationMembershipRow("tnt_1", id, tc.userRole[id], "active")
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					id := args[2].(string)
					if !tc.project[id] {
						return instanceErrorRow{err: pgx.ErrNoRows}
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = tc.userRole[id]
						return nil
					}}
				default:
					t.Fatalf("unexpected query: %s", query)
					return instanceErrorRow{err: pgx.ErrNoRows}
				}
			}})

			got, err := grantStillAuthorized(context.Background(), q, sqlc.BreakGlassGrant{
				ID: "bkg_1", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: tc.owner,
				RequesterID: tc.requester, Kind: tc.kind,
			})
			if err != nil {
				t.Fatalf("grantStillAuthorized() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("grantStillAuthorized() = %v, want %v", got, tc.want)
			}
		})
	}
}
