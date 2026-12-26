package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type instanceErrorRow struct{ err error }

func (r instanceErrorRow) Scan(...any) error { return r.err }

type instanceErrorDB struct {
	sqlc.DBTX
	queryRow func(string) pgx.Row
}

func (d instanceErrorDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	return d.queryRow(query)
}

type instanceErrorStore struct {
	Store
	q *sqlc.Queries
}

func (s instanceErrorStore) WithScope(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(s.q)
}

func (s instanceErrorStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(s.q, nil)
}

func TestWakeFailureQueryErrors(t *testing.T) {
	queryErr := errors.New("database unavailable")
	for _, tc := range []struct {
		name  string
		state domain.InstanceState
		err   error
		want  error
	}{
		{name: "database failure", state: domain.StateFailed, err: queryErr, want: queryErr},
		{name: "cancellation", state: domain.StateFailed, err: context.Canceled, want: context.Canceled},
		{name: "no operation", state: domain.StateFailed, err: pgx.ErrNoRows},
		{name: "other operation", state: domain.StateFailed},
		{name: "running", state: domain.StateRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(instanceErrorDB{queryRow: func(query string) pgx.Row {
				if tc.state != domain.StateFailed || !strings.Contains(query, "-- name: GetLatestOperation ") {
					t.Fatalf("unexpected query: %s", query)
				}
				return instanceErrorRow{err: tc.err}
			}})
			err := wakeFailure(context.Background(), q, sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", State: string(tc.state)})
			if !errors.Is(err, tc.want) {
				t.Fatalf("wakeFailure error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestGetOperationAccessQueryErrors(t *testing.T) {
	queryErr := errors.New("database unavailable")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "database failure", err: queryErr},
		{name: "cancellation", err: context.Canceled},
		{name: "not visible", err: pgx.ErrNoRows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(instanceErrorDB{queryRow: func(query string) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetOperation "), strings.Contains(query, "-- name: GetInstanceAnyState "):
					return instanceErrorRow{}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return instanceErrorRow{err: tc.err}
				default:
					t.Fatalf("unexpected query: %s", query)
					return nil
				}
			}})
			svc := InstanceService{store: instanceErrorStore{q: q}}
			ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_test"})
			ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_test", Role: authz.Member})
			_, err := svc.GetOperation(ctx, "op_test")
			if errors.Is(tc.err, pgx.ErrNoRows) {
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("invisible operation error = %v, want not found", err)
				}
			} else if !errors.Is(err, tc.err) {
				t.Fatalf("GetOperation error = %v, want %v", err, tc.err)
			}
		})
	}
}

type stubScanRow struct {
	err  error
	scan func(dest ...any) error
}

func (r stubScanRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if r.scan != nil {
		return r.scan(dest...)
	}
	return nil
}

func TestGetOperationPurgedAndAccessMatrix(t *testing.T) {
	for _, tc := range []struct {
		name        string
		userID      string
		tenantRole  string
		projectRole string
		projectErr  error
		instState   domain.InstanceState
		wantCode    errs.Code
		wantPurged  bool
	}{
		{
			name:       "tenant_admin sees purged instance operation",
			userID:     "usr_tadmin",
			tenantRole: authz.TenantAdmin,
			instState:  domain.StatePurged,
			wantPurged: true,
		},
		{
			name:       "tenant_admin sees active instance operation as non-purged",
			userID:     "usr_tadmin",
			tenantRole: authz.TenantAdmin,
			instState:  domain.StateRunning,
			wantPurged: false,
		},
		{
			name:       "pure auditor cannot read another member operation",
			userID:     "usr_auditor",
			tenantRole: authz.Auditor,
			projectErr: pgx.ErrNoRows,
			instState:  domain.StatePurged,
			wantCode:   errs.CodeNotFound,
		},
		{
			name:        "project_member cannot read another member operation",
			userID:      "usr_other",
			tenantRole:  authz.Member,
			projectRole: authz.ProjectMember,
			instState:   domain.StatePurged,
			wantCode:    errs.CodeNotFound,
		},
		{
			name:        "project_admin reads purged instance operation in their project",
			userID:      "usr_padmin",
			tenantRole:  authz.Member,
			projectRole: authz.ProjectAdmin,
			instState:   domain.StatePurged,
			wantPurged:  true,
		},
		{
			name:        "owner with project_member role reads own purged instance operation",
			userID:      "usr_owner",
			tenantRole:  authz.Member,
			projectRole: authz.ProjectMember,
			instState:   domain.StatePurged,
			wantPurged:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(instanceErrorDB{queryRow: func(query string) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetOperation "):
					return stubScanRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "op_1"
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "prj_1"
						*dest[3].(*string) = "ins_1"
						*dest[4].(*string) = "delete"
						*dest[5].(*string) = "succeeded"
						return nil
					}}
				case strings.Contains(query, "-- name: GetInstanceAnyState "):
					return stubScanRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ins_1"
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "prj_1"
						*dest[3].(*string) = "usr_owner"
						*dest[4].(*string) = "deleted-box"
						*dest[5].(*string) = string(tc.instState)
						return nil
					}}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					if tc.projectErr != nil {
						return stubScanRow{err: tc.projectErr}
					}
					return stubScanRow{scan: func(dest ...any) error {
						*dest[0].(*string) = tc.projectRole
						return nil
					}}
				default:
					t.Fatalf("unexpected query: %s", query)
					return nil
				}
			}})
			svc := InstanceService{store: instanceErrorStore{q: q}}
			ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: tc.userID})
			ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: tc.tenantRole})
			got, err := svc.GetOperation(ctx, "op_1")
			if tc.wantCode != "" {
				if err == nil || errs.From(err).Code != tc.wantCode {
					t.Fatalf("GetOperation err = %v, want code %s", err, tc.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetOperation unexpected err: %v", err)
			}
			if got.InstancePurged != tc.wantPurged || got.InstanceName != "deleted-box" {
				t.Fatalf("GetOperation view = %+v, want InstancePurged=%v InstanceName=deleted-box", got, tc.wantPurged)
			}
		})
	}
}

func TestIssueGatewayTicketGrantQueryErrors(t *testing.T) {
	queryErr := errors.New("database unavailable")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "database failure", err: queryErr},
		{name: "cancellation", err: context.Canceled},
		{name: "no grant", err: pgx.ErrNoRows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(instanceErrorDB{queryRow: func(query string) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetInstanceForShare "):
					return sandboxRenewInstanceRow{inst: sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", ProjectID: "prj_test", OwnerID: "usr_owner", State: "running"}}
				case strings.Contains(query, "-- name: GetInstanceAccessRow "):
					return instanceAccessTestRow(string(domain.StateRunning), domain.EnvironmentIDApplied, "active", "active", "active", true)
				case strings.Contains(query, "-- name: GetActiveBreakGlassGrant "):
					return instanceErrorRow{err: tc.err}
				default:
					t.Fatalf("unexpected query: %s", query)
					return nil
				}
			}})
			svc := InstanceService{store: instanceErrorStore{q: q}, clock: clock.Real{}}
			ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin", SessionID: "session_test"})
			ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_test", Role: authz.TenantAdmin})
			_, err := svc.IssueGatewayTicket(ctx, "ins_test")
			if errors.Is(tc.err, pgx.ErrNoRows) {
				if errs.From(err).Code != errs.CodeNotFound {
					t.Fatalf("missing grant error = %v, want NOT_FOUND", err)
				}
			} else if !errors.Is(err, tc.err) {
				t.Fatalf("IssueGatewayTicket error = %v, want %v", err, tc.err)
			}
		})
	}
}
