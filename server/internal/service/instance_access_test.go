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
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

const accessTestGrantID = "bkg_01m905xemfyzgvfw5b4q8gkjhz"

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
	exec     func(query string, args ...any) (pgconn.CommandTag, error)
}

func (d mockQueryDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if d.exec != nil {
		return d.exec(query, args...)
	}
	return pgconn.NewCommandTag("OK"), nil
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
					return grantRow(accessTestGrantID, "tnt_1", "prj_1", "ins_1", tc.grantOwner, "usr_req", domain.BreakGlassActive, tc.grantKind, exp)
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
			dec, err := evaluateInstanceAccess(context.Background(), q, instanceAccessRow{
				ID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", OwnerID: tc.currentOwner,
				TenantStatus: "active", ProjectStatus: "active", MembershipStatus: "active", OwnerInProject: true,
			}, "usr_req", now, true)
			if err != nil {
				t.Fatalf("evaluateInstanceAccess err = %v", err)
			}
			got := dec.Kind != instanceAccessNone && dec.Reason == accessReasonAllowed
			if got != tc.wantAllowed {
				t.Fatalf("evaluateInstanceAccess allowed = %v (dec=%+v), want %v", got, dec, tc.wantAllowed)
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
				case strings.Contains(query, "-- name: GetPlatformT3Policy "), strings.Contains(query, "-- name: GetTenantT3Policy "):
					return allowRemotePolicyRow()
				case strings.Contains(query, "-- name: GetActiveSessionUser "):
					return loginTestRow()
				case strings.Contains(query, "-- name: GetBreakGlassGrant "):
					return grantRow(accessTestGrantID, "tnt_1", "prj_1", "ins_1", tc.grantOwner, "usr_req", domain.BreakGlassActive, tc.kind, exp)
				case strings.Contains(query, "-- name: GetInstanceForShare "):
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
			ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_req", SessionID: "ses_1"})
			ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: tc.tenantRole})
			_, err := svc.Connect(ctx, accessTestGrantID, true)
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
		name             string
		kind             string
		ownerStatus      string
		ownerInProject   bool
		granteeInProject bool
		wantCode         errs.Code
	}{
		{name: "share rejected when owner disabled", kind: domain.GrantKindShare, ownerStatus: "disabled", ownerInProject: true, granteeInProject: true, wantCode: errs.CodePermissionDenied},
		{name: "share rejected when owner removed from project", kind: domain.GrantKindShare, ownerStatus: "active", ownerInProject: false, granteeInProject: true, wantCode: errs.CodePermissionDenied},
		{name: "share rejected when grantee removed from project", kind: domain.GrantKindShare, ownerStatus: "active", ownerInProject: true, granteeInProject: false, wantCode: errs.CodeNotFound},
		{name: "share allowed when owner and grantee active in project", kind: domain.GrantKindShare, ownerStatus: "active", ownerInProject: true, granteeInProject: true},
		{name: "admin break_glass still allowed when owner offboarded", kind: domain.GrantKindBreakGlass, ownerStatus: "disabled", ownerInProject: false, granteeInProject: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(mockQueryDB{queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetPlatformT3Policy "), strings.Contains(query, "-- name: GetTenantT3Policy "):
					return allowRemotePolicyRow()
				case strings.Contains(query, "-- name: GetActiveSessionUser "):
					return loginTestRow()
				case strings.Contains(query, "-- name: GetActiveBreakGlassGrant "):
					return grantRow(accessTestGrantID, "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassActive, tc.kind, exp)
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
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					if !tc.granteeInProject {
						return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = authz.ProjectMember
						return nil
					}}
				default:
					t.Fatalf("unexpected query: %s", query)
					return nil
				}
			}})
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
			route, err := resolveRoute(context.Background(), q, row, InstanceRoute{UserID: "usr_req"}, now)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("finishRoute() err = %v, want nil", err)
				}
				wantLabel := BreakGlassLabel(accessTestGrantID)
				if tc.kind == domain.GrantKindShare {
					wantLabel = ShareLabel(accessTestGrantID)
				}
				if !route.Grant || route.GrantID != accessTestGrantID || route.SessionLabel != wantLabel ||
					!slices.Equal(route.AllowedScopes, domain.BreakGlassScopes(false)) {
					t.Fatalf("finishRoute() route = %+v, want test grant SessionLabel=%s", route, wantLabel)
				}
				return
			}
			if err == nil || errs.From(err).Code != tc.wantCode {
				t.Fatalf("finishRoute() err = %v, want %s", err, tc.wantCode)
			}
		})
	}
}

func allowRemotePolicyRow() pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*[]byte) = []byte("{}")
		return nil
	}}
}

func loginTestRow() pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[4].(*string) = "active"
		return nil
	}}
}

func instanceAccessTestRow(state, envIDStatus, tenantStatus, projectStatus, ownerStatus string, ownerInProject bool) pgx.Row {
	return funcRow{scan: func(dest ...any) error {
		*dest[0].(*string) = "ins_1"
		*dest[1].(*string) = "tnt_1"
		*dest[2].(*string) = "prj_1"
		*dest[3].(*string) = "usr_owner"
		*dest[4].(*string) = state
		*dest[5].(*pgtype.Text) = pgtype.Text{String: "nod_1", Valid: true}
		*dest[6].(*string) = envIDStatus
		*dest[13].(*string) = tenantStatus
		*dest[14].(*string) = projectStatus
		*dest[15].(*string) = ownerStatus
		*dest[16].(*bool) = ownerInProject
		return nil
	}}
}

func TestGetContentAccess(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	exp := now.Add(2 * time.Hour)
	gate := EnvironmentGate{
		rollout: domain.EnvironmentIDRolloutComplete,
		url:     func(id string) string { return "https://" + id + ".env.example.com" },
	}

	cases := []struct {
		name             string
		callerID         string
		state            string
		envIDStatus      string
		tenantStatus     string
		projectStatus    string
		ownerStatus      string
		ownerInProject   bool
		grantKind        string
		grantFS          bool
		granteeInProject bool
		gate             EnvironmentGate
		wantCode         errs.Code
		wantAccess       string
		wantScopes       []string
		wantPending      bool
	}{
		{
			name: "owner running allowed", callerID: "usr_owner", state: string(domain.StateRunning),
			envIDStatus: domain.EnvironmentIDApplied, tenantStatus: "active", projectStatus: "active",
			ownerStatus: "active", ownerInProject: true, gate: gate,
			wantAccess: "owner", wantScopes: oginit.MemberScopes,
		},
		{
			name: "owner hibernated read-only allowed without waking", callerID: "usr_owner", state: string(domain.StateHibernated),
			envIDStatus: domain.EnvironmentIDApplied, tenantStatus: "active", projectStatus: "active",
			ownerStatus: "active", ownerInProject: true, gate: gate,
			wantAccess: "owner", wantScopes: oginit.MemberScopes,
		},
		{
			name: "owner pending rollout marked pending", callerID: "usr_owner", state: string(domain.StateRunning),
			envIDStatus: domain.EnvironmentIDConfirming, tenantStatus: "active", projectStatus: "active",
			ownerStatus: "active", ownerInProject: true, gate: gate.Pending(),
			wantAccess: "owner", wantScopes: oginit.MemberScopes, wantPending: true,
		},
		{
			name: "owner removed from project returns NOT_FOUND", callerID: "usr_owner", state: string(domain.StateRunning),
			envIDStatus: domain.EnvironmentIDApplied, tenantStatus: "active", projectStatus: "active",
			ownerStatus: "active", ownerInProject: false, gate: gate,
			wantCode: errs.CodeNotFound,
		},
		{
			name: "delete_pending returns NOT_FOUND for W1", callerID: "usr_owner", state: string(domain.StateDeletePending),
			envIDStatus: domain.EnvironmentIDApplied, tenantStatus: "active", projectStatus: "active",
			ownerStatus: "active", ownerInProject: true, gate: gate,
			wantCode: errs.CodeNotFound,
		},
		{
			name: "deleting returns NOT_FOUND for W1", callerID: "usr_owner", state: string(domain.StateDeleting),
			envIDStatus: domain.EnvironmentIDApplied, tenantStatus: "active", projectStatus: "active",
			ownerStatus: "active", ownerInProject: true, gate: gate,
			wantCode: errs.CodeNotFound,
		},
		{
			name: "tenant suspended returns TENANT_SUSPENDED", callerID: "usr_owner", state: string(domain.StateRunning),
			envIDStatus: domain.EnvironmentIDApplied, tenantStatus: "suspended", projectStatus: "active",
			ownerStatus: "active", ownerInProject: true, gate: gate,
			wantCode: errs.CodeTenantSuspended,
		},
		{
			name: "share active in project returns share scopes", callerID: "usr_share", state: string(domain.StateHibernated),
			envIDStatus: domain.EnvironmentIDApplied, tenantStatus: "active", projectStatus: "active",
			ownerStatus: "active", ownerInProject: true, grantKind: domain.GrantKindShare, grantFS: true, granteeInProject: true, gate: gate,
			wantAccess: "share", wantScopes: domain.BreakGlassScopes(true),
		},
		{
			name: "share recipient removed from project returns NOT_FOUND", callerID: "usr_share", state: string(domain.StateRunning),
			envIDStatus: domain.EnvironmentIDApplied, tenantStatus: "active", projectStatus: "active",
			ownerStatus: "active", ownerInProject: true, grantKind: domain.GrantKindShare, granteeInProject: false, gate: gate,
			wantCode: errs.CodeNotFound,
		},
		{
			name: "break_glass is rejected with NOT_FOUND on content-access", callerID: "usr_admin", state: string(domain.StateRunning),
			envIDStatus: domain.EnvironmentIDApplied, tenantStatus: "active", projectStatus: "active",
			ownerStatus: "active", ownerInProject: true, grantKind: domain.GrantKindBreakGlass, granteeInProject: true, gate: gate,
			wantCode: errs.CodeNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(mockQueryDB{queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetPlatformT3Policy "), strings.Contains(query, "-- name: GetTenantT3Policy "):
					return allowRemotePolicyRow()
				case strings.Contains(query, "-- name: GetActiveSessionUser "):
					return loginTestRow()
				case strings.Contains(query, "-- name: GetInstanceAccessRow "):
					return instanceAccessTestRow(tc.state, tc.envIDStatus, tc.tenantStatus, tc.projectStatus, tc.ownerStatus, tc.ownerInProject)
				case strings.Contains(query, "-- name: GetActiveBreakGlassGrant "):
					if tc.grantKind == "" {
						return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = accessTestGrantID
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "prj_1"
						*dest[3].(*string) = "ins_1"
						*dest[4].(*string) = "usr_owner"
						*dest[5].(*string) = tc.callerID
						*dest[8].(*bool) = tc.grantFS
						*dest[10].(*string) = domain.BreakGlassActive
						*dest[13].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: exp, Valid: true}
						*dest[21].(*string) = tc.grantKind
						return nil
					}}
				case strings.Contains(query, "-- name: GetMembership "):
					role := authz.Member
					if tc.grantKind == domain.GrantKindBreakGlass {
						role = authz.TenantAdmin
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "tnt_1"
						*dest[1].(*string) = tc.callerID
						*dest[2].(*string) = role
						*dest[3].(*string) = "active"
						return nil
					}}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					if !tc.granteeInProject {
						return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = authz.ProjectMember
						return nil
					}}
				default:
					t.Fatalf("unexpected query: %s", query)
					return nil
				}
			}})
			svc := &InstanceService{store: instanceErrorStore{q: q}, clock: fixedClock(now)}
			ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: tc.callerID, SessionID: "ses_1"})
			ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.Member})
			got, err := svc.GetContentAccess(ctx, "ins_1", tc.gate)
			if tc.wantCode != "" {
				if err == nil || errs.From(err).Code != tc.wantCode {
					t.Fatalf("GetContentAccess() err = %v, want %s", err, tc.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetContentAccess() unexpected err: %v", err)
			}
			if got.Access != tc.wantAccess {
				t.Fatalf("Access = %q, want %q", got.Access, tc.wantAccess)
			}
			if !slices.Equal(got.Scopes, tc.wantScopes) {
				t.Fatalf("Scopes = %v, want %v", got.Scopes, tc.wantScopes)
			}
			if got.Instance.EnvironmentIDPending != tc.wantPending {
				t.Fatalf("EnvironmentIDPending = %v, want %v", got.Instance.EnvironmentIDPending, tc.wantPending)
			}
			if got.Instance.EnvironmentURL != "https://ins_1.env.example.com" || got.Instance.State != tc.state {
				t.Fatalf("Instance = %+v", got.Instance)
			}
			if tc.wantAccess == "share" {
				if got.GrantID != accessTestGrantID || got.ExpiresAt == nil || !got.ExpiresAt.Equal(exp) {
					t.Fatalf("share metadata = grant:%q exp:%v", got.GrantID, got.ExpiresAt)
				}
			}
		})
	}
}

func TestIssueGatewayTicketAllowsShareAndOutOfProjectBreakGlass(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	exp := now.Add(time.Hour)

	for _, tc := range []struct {
		name             string
		callerID         string
		tenantRole       string
		grantKind        string
		granteeInProject bool
		wantCode         errs.Code
	}{
		{name: "share project_member allowed", callerID: "usr_share", tenantRole: authz.Member, grantKind: domain.GrantKindShare, granteeInProject: true},
		{name: "share removed from project denied", callerID: "usr_share", tenantRole: authz.Member, grantKind: domain.GrantKindShare, granteeInProject: false, wantCode: errs.CodeNotFound},
		{name: "out-of-project break_glass tenant_admin allowed", callerID: "usr_admin", tenantRole: authz.TenantAdmin, grantKind: domain.GrantKindBreakGlass, granteeInProject: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var createdTicket bool
			q := sqlc.New(mockQueryDB{
				queryRow: func(query string, _ ...any) pgx.Row {
					switch {
					case strings.Contains(query, "-- name: GetPlatformT3Policy "), strings.Contains(query, "-- name: GetTenantT3Policy "):
						return allowRemotePolicyRow()
					case strings.Contains(query, "-- name: GetActiveSessionUser "):
						return loginTestRow()
					case strings.Contains(query, "-- name: GetInstanceForShare "):
						return sandboxRenewInstanceRow{inst: sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", OwnerID: "usr_owner", ProjectID: "prj_1", State: "running", RuntimeVersionID: "rtv_1"}}
					case strings.Contains(query, "-- name: GetInstanceAccessRow "):
						return instanceAccessTestRow(string(domain.StateRunning), domain.EnvironmentIDApplied, "active", "active", "active", true)
					case strings.Contains(query, "-- name: GetActiveBreakGlassGrant "):
						return grantRow(accessTestGrantID, "tnt_1", "prj_1", "ins_1", "usr_owner", tc.callerID, domain.BreakGlassActive, tc.grantKind, exp)
					case strings.Contains(query, "-- name: GetMembership "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "tnt_1"
							*dest[1].(*string) = tc.callerID
							*dest[2].(*string) = tc.tenantRole
							*dest[3].(*string) = "active"
							return nil
						}}
					case strings.Contains(query, "-- name: GetProjectMemberRole "):
						if !tc.granteeInProject {
							return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
						}
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = authz.ProjectMember
							return nil
						}}
					default:
						t.Fatalf("unexpected query: %s", query)
						return nil
					}
				},
				exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
					if strings.Contains(query, "-- name: CreateGatewayTicket ") {
						createdTicket = true
					}
					return pgconn.NewCommandTag("OK"), nil
				},
			})
			svc := &InstanceService{
				store: instanceErrorStore{q: q},
				clock: fixedClock(now),
				audit: audit.NewRecorder(fixedClock(now)),
			}
			ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: tc.callerID, SessionID: "ses_1"})
			ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: tc.tenantRole})
			got, err := svc.IssueGatewayTicket(ctx, "ins_1")
			if tc.wantCode != "" {
				if err == nil || errs.From(err).Code != tc.wantCode {
					t.Fatalf("IssueGatewayTicket() err = %v, want %s", err, tc.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("IssueGatewayTicket() err = %v", err)
			}
			if !createdTicket || !strings.HasPrefix(got.Ticket, GatewayTicketPrefix) {
				t.Fatalf("unexpected ticket result: created=%v", createdTicket)
			}
		})
	}
}

type fakeBreakGlassRuntime struct {
	issuePairing func(ctx context.Context, inst sqlc.AgentInstance, scopes []string, label string) (runtimeagent.Pairing, error)
	revokeErr    error
	revoked      []string
	aborted      []string
}

func (f *fakeBreakGlassRuntime) IssueBreakGlassPairing(ctx context.Context, inst sqlc.AgentInstance, scopes []string, label string) (runtimeagent.Pairing, error) {
	if f.issuePairing != nil {
		return f.issuePairing(ctx, inst, scopes, label)
	}
	return runtimeagent.Pairing{ID: "raw_pair_id_1", Credential: "tok_1", Scopes: scopes}, nil
}

func (f *fakeBreakGlassRuntime) RevokeBreakGlassSessions(_ context.Context, _ sqlc.AgentInstance, label string) error {
	f.revoked = append(f.revoked, label)
	return f.revokeErr
}

func (f *fakeBreakGlassRuntime) AbortBreakGlassPairing(_ context.Context, _ sqlc.AgentInstance, pairingID string) error {
	f.aborted = append(f.aborted, pairingID)
	return nil
}

func TestBreakGlassConnectAbortsPairingOnRecheckFailure(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	exp := now.Add(time.Hour)
	rt := &fakeBreakGlassRuntime{}

	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetPlatformT3Policy "), strings.Contains(query, "-- name: GetTenantT3Policy "):
				return allowRemotePolicyRow()
			case strings.Contains(query, "-- name: GetActiveSessionUser "):
				return loginTestRow()
			case strings.Contains(query, "-- name: GetBreakGlassGrant "):
				return grantRow(accessTestGrantID, "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassActive, domain.GrantKindShare, exp)
			case strings.Contains(query, "-- name: GetBreakGlassGrantForUpdate "):
				return grantRow(accessTestGrantID, "tnt_1", "prj_1", "ins_1", "usr_owner", "usr_req", domain.BreakGlassRevoked, domain.GrantKindShare, exp)
			case strings.Contains(query, "-- name: GetInstanceForShare "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "ins_1"
					*dest[1].(*string) = "tnt_1"
					*dest[2].(*string) = "prj_1"
					*dest[3].(*string) = "usr_owner"
					*dest[5].(*string) = string(domain.StateRunning)
					return nil
				}}
			case strings.Contains(query, "-- name: GetTenant "):
				return funcRow{scan: func(dest ...any) error { *dest[3].(*string) = "active"; return nil }}
			case strings.Contains(query, "-- name: GetProject "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "prj_1"
					*dest[1].(*string) = "tnt_1"
					*dest[5].(*string) = domain.ProjectActive
					return nil
				}}
			case strings.Contains(query, "-- name: GetMembership "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "tnt_1"
					*dest[1].(*string) = "usr_owner"
					*dest[2].(*string) = authz.Member
					*dest[3].(*string) = "active"
					return nil
				}}
			case strings.Contains(query, "-- name: GetMembershipForShare "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "tnt_1"
					*dest[1].(*string) = "usr_owner"
					*dest[2].(*string) = authz.Member
					*dest[3].(*string) = "active"
					return nil
				}}
			case strings.Contains(query, "-- name: GetProjectMemberRole "),
				strings.Contains(query, "-- name: GetProjectMemberRoleForShare "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = authz.ProjectMember
					return nil
				}}
			default:
				t.Fatalf("unexpected query: %s", query)
				return nil
			}
		},
	})
	svc := &BreakGlassService{
		store:   instanceErrorStore{q: q},
		clock:   fixedClock(now),
		runtime: rt,
		audit:   audit.NewRecorder(fixedClock(now)),
	}
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_req", SessionID: "ses_1"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.Member})
	_, err := svc.Connect(ctx, accessTestGrantID, false)
	if err == nil {
		t.Fatal("Connect() unexpectedly succeeded after grant revoked during recheck")
	}
	if !slices.Equal(rt.aborted, []string{"raw_pair_id_1"}) {
		t.Fatalf("aborted = %v, want [raw_pair_id_1]", rt.aborted)
	}
	if len(rt.revoked) != 0 {
		t.Fatalf("RevokeBreakGlassSessions must NOT be called on connect recheck failure, got %v", rt.revoked)
	}
}

func TestBreakGlassRevokeSessionsLegacyResweepAndBackoff(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	t.Run("legacy_first_sweep_schedules_5m30s_resweep", func(t *testing.T) {
		var gotResweep pgtype.Timestamptz
		var marked bool
		q := sqlc.New(mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				if strings.Contains(query, "-- name: GetRuntimeVersionByID ") {
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "rtv_legacy"
						*dest[19].(*bool) = true
						return nil
					}}
				}
				return instanceErrorRow{err: pgx.ErrNoRows}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: MarkBreakGlassSessionsRevokedWithLegacyResweep ") {
					marked = true
					gotResweep = args[0].(pgtype.Timestamptz)
				}
				return pgconn.NewCommandTag("UPDATE 1"), nil
			},
		})
		rt := &fakeBreakGlassRuntime{}
		svc := &BreakGlassService{store: instanceErrorStore{q: q}, clock: fixedClock(now), runtime: rt}
		svc.revokeSessions(
			context.Background(),
			sqlc.BreakGlassGrant{ID: accessTestGrantID, InstanceID: "ins_1", TenantID: "tnt_1", Kind: domain.GrantKindShare},
			sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), RuntimeVersionID: "rtv_legacy"},
		)
		if !marked || !gotResweep.Valid || !gotResweep.Time.Equal(now.Add(5*time.Minute+30*time.Second)) {
			t.Fatalf("marked=%v resweep=%+v, want %v", marked, gotResweep, now.Add(5*time.Minute+30*time.Second))
		}
		if !slices.Equal(rt.revoked, []string{"opengent-share-" + accessTestGrantID}) {
			t.Fatalf("revoked = %v, want the grant-specific share label", rt.revoked)
		}
	})

	t.Run("legacy_second_resweep_clears_legacy_resweep_after", func(t *testing.T) {
		var gotResweep pgtype.Timestamptz
		var marked bool
		q := sqlc.New(mockQueryDB{
			queryRow: func(string, ...any) pgx.Row {
				return funcRow{scan: func(dest ...any) error { *dest[19].(*bool) = true; return nil }}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: MarkBreakGlassSessionsRevokedWithLegacyResweep ") {
					marked = true
					gotResweep = args[0].(pgtype.Timestamptz)
				}
				return pgconn.NewCommandTag("UPDATE 1"), nil
			},
		})
		svc := &BreakGlassService{store: instanceErrorStore{q: q}, clock: fixedClock(now), runtime: &fakeBreakGlassRuntime{}}
		svc.revokeSessions(
			context.Background(),
			sqlc.BreakGlassGrant{ID: accessTestGrantID, InstanceID: "ins_1", TenantID: "tnt_1", Kind: domain.GrantKindBreakGlass, SessionsRevoked: true},
			sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), RuntimeVersionID: "rtv_legacy"},
		)
		if !marked || gotResweep.Valid {
			t.Fatalf("marked=%v resweep=%+v, want NULL", marked, gotResweep)
		}
	})

	t.Run("controlled_access_v2_skips_legacy_resweep", func(t *testing.T) {
		var gotResweep pgtype.Timestamptz
		var marked bool
		q := sqlc.New(mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				if strings.Contains(query, "-- name: GetRuntimeVersionByID ") {
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "rtv_v2"
						*dest[18].(*bool) = true
						return nil
					}}
				}
				return instanceErrorRow{err: pgx.ErrNoRows}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				if strings.Contains(query, "-- name: MarkBreakGlassSessionsRevokedWithLegacyResweep ") {
					marked = true
					gotResweep = args[0].(pgtype.Timestamptz)
				}
				return pgconn.NewCommandTag("UPDATE 1"), nil
			},
		})
		svc := &BreakGlassService{store: instanceErrorStore{q: q}, clock: fixedClock(now), runtime: &fakeBreakGlassRuntime{}}
		svc.revokeSessions(
			context.Background(),
			sqlc.BreakGlassGrant{ID: accessTestGrantID, InstanceID: "ins_1", TenantID: "tnt_1", Kind: domain.GrantKindBreakGlass},
			sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), RuntimeVersionID: "rtv_v2"},
		)
		if !marked || gotResweep.Valid {
			t.Fatalf("marked=%v resweep=%+v, want NULL for controlled_access_v2", marked, gotResweep)
		}
	})

	t.Run("revoke_failure_advances_exponential_backoff", func(t *testing.T) {
		var gotAttempts int32
		var gotNext pgtype.Timestamptz
		var marked bool
		q := sqlc.New(mockQueryDB{
			queryRow: func(string, ...any) pgx.Row {
				return funcRow{scan: func(dest ...any) error { *dest[19].(*bool) = true; return nil }}
			},
			exec: func(query string, args ...any) (pgconn.CommandTag, error) {
				switch {
				case strings.Contains(query, "-- name: AdvanceBreakGlassRevokeBackoff "):
					gotAttempts = args[0].(int32)
					gotNext = args[1].(pgtype.Timestamptz)
				case strings.Contains(query, "-- name: MarkBreakGlassSessionsRevoked"):
					marked = true
				}
				return pgconn.NewCommandTag("UPDATE 1"), nil
			},
		})
		svc := &BreakGlassService{
			store:   instanceErrorStore{q: q},
			clock:   fixedClock(now),
			runtime: &fakeBreakGlassRuntime{revokeErr: errors.New("tunnel down")},
		}
		svc.revokeSessions(
			context.Background(),
			sqlc.BreakGlassGrant{ID: accessTestGrantID, InstanceID: "ins_1", TenantID: "tnt_1", Kind: domain.GrantKindBreakGlass, RevokeAttempts: 2},
			sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), RuntimeVersionID: "rtv_legacy"},
		)
		if marked {
			t.Fatal("failed revocation must not mark sessions revoked")
		}
		if gotAttempts != 3 || !gotNext.Valid || !gotNext.Time.Equal(now.Add(2*time.Minute)) {
			t.Fatalf("backoff = (attempts=%d, next=%v), want (3, %v)", gotAttempts, gotNext, now.Add(2*time.Minute))
		}
	})
}

func TestInstanceBoundRunAndVersion(t *testing.T) {
	row := sqlc.GetInstanceRouteRow{ID: "ins_a", OwnerID: "usr_owner", TenantID: "tnt_1", TenantStatus: "active", ProjectStatus: "active", MembershipStatus: "active", OwnerInProject: true, State: "running", RuntimeVersionID: "rtv_1", RuntimeRunOpID: pgtype.Text{Valid: true, String: "op_1"}, RuntimeVersionMutationSeq: 3, PolicyGeneration: 2}
	owner := InstanceRoute{UserID: row.OwnerID, SessionID: "ses_1"}
	now := time.Now()
	for _, tc := range []struct {
		name, version, current, minimum string
		change                          func(*InstanceRoute)
		want                            errs.Code
	}{
		{"valid", "2.0.0", "", "2", nil, ""},
		{"invalid without minimum", "bad", "", "", nil, ""},
		{"invalid legacy minimum", "bad", "", "legacy", nil, ""},
		{"replaced header", "1.5.0", "3.0", "2", nil, errs.CodeClientUpgradeRequired},
		{"explicit lower", "3", "1.9", "2", nil, errs.CodeClientUpgradeRequired},
		{"invalid", "bad", "3", "2", nil, errs.CodeInvalidArgument},
		{"operation changed", "2", "", "2", func(r *InstanceRoute) { r.Run.OperationID = "op_2" }, errs.CodeUnauthenticated},
		{"runtime changed", "2", "", "2", func(r *InstanceRoute) { r.Run.RuntimeID = "rtv_2" }, errs.CodeUnauthenticated},
		{"mutation changed", "2", "", "2", func(r *InstanceRoute) { r.Run.MutationSeq++ }, errs.CodeUnauthenticated},
		{"policy changed", "2", "", "2", func(r *InstanceRoute) { r.Run.PolicyGeneration++ }, errs.CodeUnauthenticated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(mockQueryDB{queryRow: func(query string, _ ...any) pgx.Row {
				if strings.Contains(query, "GetRuntimeVersionByID") {
					return runtimeVersionTestRow{rv: sqlc.RuntimeVersion{MinClientVersion: tc.minimum}}
				}
				return allowRemotePolicyRow()
			}})
			r, err := resolveRoute(context.Background(), q, row, owner, now)
			if err != nil {
				t.Fatal(err)
			}
			r.Version = domain.ParseClientVersionEvidence(tc.version)
			if tc.change != nil {
				tc.change(&r)
			}
			_, err = resolveRoute(gateway.WithBinding(WithClientVersion(context.Background(), tc.current), r), q, row, owner, now)
			if (err == nil) != (tc.want == "") || (err != nil && errs.From(err).Code != tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}
