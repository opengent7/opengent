package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

type funcRow struct {
	scan func(dest ...any) error
}

func (r funcRow) Scan(dest ...any) error { return r.scan(dest...) }

type emptyRows struct{ pgx.Rows }

func (emptyRows) Close()     {}
func (emptyRows) Err() error { return nil }
func (emptyRows) Next() bool { return false }

type mockQueryDB struct {
	sqlc.DBTX
	queryRow func(query string, args ...any) pgx.Row
	query    func(query string, args ...any) (pgx.Rows, error)
}

func (d mockQueryDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	return d.queryRow(query, args...)
}

func (d mockQueryDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	if d.query != nil {
		return d.query(query, args...)
	}
	return emptyRows{}, nil
}

func grantRow(id, tenantID, projectID, instID, ownerID, requesterID, status, kind string, expires time.Time) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = id
		*dest[1].(*string) = tenantID
		*dest[2].(*string) = projectID
		*dest[3].(*string) = instID
		*dest[4].(*string) = ownerID
		*dest[5].(*string) = requesterID
		*dest[10].(*string) = status
		*dest[13].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: expires, Valid: true}
		*dest[21].(*string) = kind
		return nil
	}}
}

func TestSecretAccessCanWriteAuditorDenied(t *testing.T) {
	cases := []struct {
		name     string
		p        authz.Principal
		wantCode errs.Code
	}{
		{"auditor denied user secret write", authz.Principal{UserID: "usr_aud", TenantRole: authz.Auditor}, errs.CodePermissionDenied},
		{"member allowed own user secret write", authz.Principal{UserID: "usr_mem", TenantRole: authz.Member}, ""},
		{"tenant admin allowed own user secret write", authz.Principal{UserID: "usr_adm", TenantRole: authz.TenantAdmin}, ""},
		{"super admin allowed own user secret write", authz.Principal{UserID: "usr_sup", SuperAdmin: true, TenantRole: authz.Auditor}, ""},
		{"outsider gets not found", authz.Principal{UserID: "usr_out"}, errs.CodeNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := secretAccess{tenantID: "tnt_1", p: tc.p, roles: map[string]string{}}
			err := a.canWrite(domain.SecretScopeUser, "", tc.p.UserID)
			var got errs.Code
			if err != nil {
				got = errs.From(err).Code
			}
			if got != tc.wantCode {
				t.Fatalf("canWrite(user) code = %q (err=%v), want %q", got, err, tc.wantCode)
			}
		})
	}
}

func TestActiveBreakGlassRoleAndOwnerRevalidation(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	exp := now.Add(time.Hour)

	cases := []struct {
		name          string
		grantKind     string
		grantOwner    string
		currentOwner  string
		memberStatus  string
		memberRole    string
		noMembership  bool
		isSuperAdmin  bool
		projectRole   string
		noProjectRole bool
		wantAllowed   bool
	}{
		{
			name:      "demoted tenant admin loses break-glass access",
			grantKind: domain.GrantKindBreakGlass, grantOwner: "usr_owner", currentOwner: "usr_owner",
			memberStatus: "active", memberRole: authz.Member, noProjectRole: true, wantAllowed: false,
		},
		{
			name:      "demoted project admin (now project_member) loses break-glass access",
			grantKind: domain.GrantKindBreakGlass, grantOwner: "usr_owner", currentOwner: "usr_owner",
			memberStatus: "active", memberRole: authz.Member, projectRole: authz.ProjectMember, wantAllowed: false,
		},
		{
			name:      "active tenant admin keeps break-glass access",
			grantKind: domain.GrantKindBreakGlass, grantOwner: "usr_owner", currentOwner: "usr_owner",
			memberStatus: "active", memberRole: authz.TenantAdmin, noProjectRole: true, wantAllowed: true,
		},
		{
			name:      "active project admin keeps break-glass access",
			grantKind: domain.GrantKindBreakGlass, grantOwner: "usr_owner", currentOwner: "usr_owner",
			memberStatus: "active", memberRole: authz.Member, projectRole: authz.ProjectAdmin, wantAllowed: true,
		},
		{
			name:      "super admin without tenant membership keeps break-glass access",
			grantKind: domain.GrantKindBreakGlass, grantOwner: "usr_owner", currentOwner: "usr_owner",
			noMembership: true, isSuperAdmin: true, wantAllowed: true,
		},
		{
			name:      "transferred instance invalidates old owner grant",
			grantKind: domain.GrantKindBreakGlass, grantOwner: "usr_old_owner", currentOwner: "usr_new_owner",
			memberStatus: "active", memberRole: authz.TenantAdmin, wantAllowed: false,
		},
		{
			name:      "transferred instance invalidates old owner share",
			grantKind: domain.GrantKindShare, grantOwner: "usr_old_owner", currentOwner: "usr_new_owner",
			memberStatus: "active", memberRole: authz.Member, projectRole: authz.ProjectMember, wantAllowed: false,
		},
		{
			name:      "active share with active membership allowed",
			grantKind: domain.GrantKindShare, grantOwner: "usr_owner", currentOwner: "usr_owner",
			memberStatus: "active", memberRole: authz.Member, projectRole: authz.ProjectMember, wantAllowed: true,
		},
		{
			name:      "disabled tenant member denied share",
			grantKind: domain.GrantKindShare, grantOwner: "usr_owner", currentOwner: "usr_owner",
			memberStatus: "disabled", memberRole: authz.Member, projectRole: authz.ProjectMember, wantAllowed: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(mockQueryDB{queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetActiveBreakGlassGrant "):
					return grantRow("bgg_1", "tnt_1", "prj_1", "ins_1", tc.grantOwner, "usr_req", domain.BreakGlassActive, tc.grantKind, exp)
				case strings.Contains(query, "-- name: GetMembership "):
					if tc.noMembership {
						return instanceErrorRow{err: pgx.ErrNoRows}
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "tnt_1"
						*dest[1].(*string) = "usr_req"
						*dest[2].(*string) = tc.memberRole
						*dest[3].(*string) = tc.memberStatus
						return nil
					}}
				case strings.Contains(query, "-- name: GetUser "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "usr_req"
						*dest[4].(*string) = "active"
						*dest[5].(*bool) = tc.isSuperAdmin
						return nil
					}}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					if tc.noProjectRole {
						return instanceErrorRow{err: pgx.ErrNoRows}
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = tc.projectRole
						return nil
					}}
				default:
					t.Fatalf("unexpected query: %s", query)
					return nil
				}
			}})
			svc := &InstanceAccessService{store: instanceErrorStore{q: q}, clock: fixedClock(now)}
			got, _, err := svc.activeBreakGlass(context.Background(), "tnt_1", "ins_1", tc.currentOwner, "usr_req")
			if err != nil {
				t.Fatalf("activeBreakGlass err = %v", err)
			}
			if got != tc.wantAllowed {
				t.Fatalf("activeBreakGlass = %v, want %v", got, tc.wantAllowed)
			}
		})
	}
}

func TestBreakGlassConnectRevalidation(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	exp := now.Add(time.Hour)

	cases := []struct {
		name               string
		kind               string
		grantOwner         string
		instOwner          string
		projectStatus      string
		tenantRole         string
		projectRole        string
		noProjectRole      bool
		ownerMemberStatus  string
		ownerNoProjectRole bool
		wantCode           errs.Code
	}{
		{
			name: "share rejected when grantee removed from project",
			kind: domain.GrantKindShare, grantOwner: "usr_owner", instOwner: "usr_owner",
			projectStatus: domain.ProjectActive, tenantRole: authz.Member, noProjectRole: true,
			wantCode: errs.CodePermissionDenied,
		},
		{
			name: "share rejected when owner disabled",
			kind: domain.GrantKindShare, grantOwner: "usr_owner", instOwner: "usr_owner",
			projectStatus: domain.ProjectActive, tenantRole: authz.Member, projectRole: authz.ProjectMember,
			ownerMemberStatus: "disabled",
			wantCode:          errs.CodePermissionDenied,
		},
		{
			name: "share rejected when owner removed from project",
			kind: domain.GrantKindShare, grantOwner: "usr_owner", instOwner: "usr_owner",
			projectStatus: domain.ProjectActive, tenantRole: authz.Member, projectRole: authz.ProjectMember,
			ownerMemberStatus: "active", ownerNoProjectRole: true,
			wantCode: errs.CodePermissionDenied,
		},
		{
			name: "share rejected when project is archived",
			kind: domain.GrantKindShare, grantOwner: "usr_owner", instOwner: "usr_owner",
			projectStatus: domain.ProjectArchived, tenantRole: authz.Member, projectRole: authz.ProjectMember,
			wantCode: errs.CodeInvalidState,
		},
		{
			name: "break_glass rejected when admin demoted to member",
			kind: domain.GrantKindBreakGlass, grantOwner: "usr_owner", instOwner: "usr_owner",
			projectStatus: domain.ProjectActive, tenantRole: authz.Member, projectRole: authz.ProjectMember,
			wantCode: errs.CodePermissionDenied,
		},
		{
			name: "break_glass rejected after instance transfer",
			kind: domain.GrantKindBreakGlass, grantOwner: "usr_old", instOwner: "usr_new",
			projectStatus: domain.ProjectActive, tenantRole: authz.TenantAdmin, noProjectRole: true,
			wantCode: errs.CodePermissionDenied,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(mockQueryDB{queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetBreakGlassGrant "):
					return grantRow("bgg_1", "tnt_1", "prj_1", "ins_1", tc.grantOwner, "usr_req", domain.BreakGlassActive, tc.kind, exp)
				case strings.Contains(query, "-- name: GetInstance "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ins_1"
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "prj_1"
						*dest[3].(*string) = tc.instOwner
						*dest[5].(*string) = string(domain.StateRunning)
						return nil
					}}
				case strings.Contains(query, "-- name: GetProject "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "prj_1"
						*dest[1].(*string) = "tnt_1"
						*dest[5].(*string) = tc.projectStatus
						return nil
					}}
				case strings.Contains(query, "-- name: GetMembership "):
					status := tc.ownerMemberStatus
					if status == "" {
						status = "active"
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "tnt_1"
						*dest[1].(*string) = tc.instOwner
						*dest[2].(*string) = authz.Member
						*dest[3].(*string) = status
						return nil
					}}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					userArg, _ := args[2].(string)
					if userArg == tc.instOwner && tc.ownerNoProjectRole {
						return instanceErrorRow{err: pgx.ErrNoRows}
					}
					if userArg == "usr_req" && tc.noProjectRole {
						return instanceErrorRow{err: pgx.ErrNoRows}
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = tc.projectRole
						return nil
					}}
				default:
					t.Fatalf("unexpected query: %s", query)
					return nil
				}
			}})
			svc := &BreakGlassService{store: instanceErrorStore{q: q}, clock: fixedClock(now)}
			ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_req"})
			ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: tc.tenantRole})
			_, err := svc.Connect(ctx, "bgg_1", true)
			if got := errs.From(err).Code; got != tc.wantCode {
				t.Fatalf("Connect() code = %q (err=%v), want %q", got, err, tc.wantCode)
			}
		})
	}
}

func TestInstanceReachableHibernatedReturnsUnavailable(t *testing.T) {
	for _, st := range []domain.InstanceState{domain.StateHibernated, domain.StateHibernating} {
		err := InstanceReachable("ins_1", st)
		if err == nil {
			t.Fatalf("InstanceReachable(%s) = nil", st)
		}
		e := errs.From(err)
		if e.Code != errs.CodeInstanceUnavailable || e.Details["state"] != string(st) {
			t.Fatalf("InstanceReachable(%s) = code %q details %v, want INSTANCE_UNAVAILABLE", st, e.Code, e.Details)
		}
	}
	for _, st := range []domain.InstanceState{domain.StatePending, domain.StateProvisioning, domain.StateStarting, domain.StateWaking, domain.StateRestarting} {
		if got := errs.From(InstanceReachable("ins_1", st)).Code; got != errs.CodeInstanceWaking {
			t.Fatalf("InstanceReachable(%s) = %q, want INSTANCE_WAKING", st, got)
		}
	}
}

func TestFinishRouteShareRequiresActiveOwnerMembership(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	exp := now.Add(time.Hour)

	cases := []struct {
		name           string
		kind           string
		ownerStatus    string
		ownerInProject bool
		wantAllowed    bool
	}{
		{name: "share rejected when owner disabled", kind: domain.GrantKindShare, ownerStatus: "disabled", ownerInProject: true, wantAllowed: false},
		{name: "share rejected when owner removed from project", kind: domain.GrantKindShare, ownerStatus: "active", ownerInProject: false, wantAllowed: false},
		{name: "share allowed when owner active in project", kind: domain.GrantKindShare, ownerStatus: "active", ownerInProject: true, wantAllowed: true},
		{name: "admin break_glass still allowed when owner offboarded", kind: domain.GrantKindBreakGlass, ownerStatus: "disabled", ownerInProject: false, wantAllowed: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(mockQueryDB{queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetActiveBreakGlassGrant "):
					return grantRow("bgg_1", "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassActive, tc.kind, exp)
				case strings.Contains(query, "-- name: GetMembership "):
					role := authz.Member
					if tc.kind == domain.GrantKindBreakGlass {
						role = authz.TenantAdmin
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "tnt_1"
						*dest[1].(*string) = "usr_req"
						*dest[2].(*string) = role
						*dest[3].(*string) = "active"
						return nil
					}}
				default:
					t.Fatalf("unexpected query: %s", query)
					return nil
				}
			}})
			svc := &InstanceAccessService{store: instanceErrorStore{q: q}, clock: fixedClock(now)}
			row := sqlc.GetInstanceRouteRow{
				ID:               "ins_1",
				TenantID:         "tnt_1",
				ProjectID:        "prj_1",
				OwnerID:          "usr_owner",
				State:            string(domain.StateRunning),
				TenantStatus:     "active",
				ProjectStatus:    "active",
				MembershipStatus: tc.ownerStatus,
				OwnerInProject:   tc.ownerInProject,
			}
			_, err := svc.finishRoute(context.Background(), row, "usr_req", false)
			if tc.wantAllowed && err != nil {
				t.Fatalf("finishRoute() err = %v, want nil", err)
			}
			if !tc.wantAllowed && errs.From(err).Code != errs.CodePermissionDenied {
				t.Fatalf("finishRoute() err = %v, want PERMISSION_DENIED", err)
			}
		})
	}
}
