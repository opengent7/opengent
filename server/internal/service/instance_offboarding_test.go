package service

import (
	"context"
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
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type txMockStore struct {
	Store
	q *sqlc.Queries
}

func (s txMockStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(s.q)
}

func (s txMockStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(s.q, nil)
}

type mockExecQueryDB struct {
	sqlc.DBTX
	queryRow func(query string, args ...any) pgx.Row
	query    func(query string, args ...any) (pgx.Rows, error)
	exec     func(query string, args ...any) (pgconn.CommandTag, error)
}

func (d mockExecQueryDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	return d.queryRow(query, args...)
}

func (d mockExecQueryDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	if d.query != nil {
		return d.query(query, args...)
	}
	return emptyRows{}, nil
}

func (d mockExecQueryDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if d.exec != nil {
		return d.exec(query, args...)
	}
	return pgconn.CommandTag{}, nil
}

type grantSliceRows struct {
	pgx.Rows
	items []sqlc.BreakGlassGrant
	idx   int
}

func (r *grantSliceRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *grantSliceRows) Scan(dest ...any) error {
	g := r.items[r.idx-1]
	*dest[0].(*string) = g.ID
	*dest[1].(*string) = g.TenantID
	*dest[2].(*string) = g.ProjectID
	*dest[3].(*string) = g.InstanceID
	*dest[4].(*string) = g.OwnerID
	*dest[5].(*string) = g.RequesterID
	*dest[10].(*string) = g.Status
	*dest[21].(*string) = g.Kind
	return nil
}

func (r *grantSliceRows) Close()     {}
func (r *grantSliceRows) Err() error { return nil }

func TestTransferRevokesGrantsAndEnforcesMemberQuotas(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	const gib = int64(1) << 30

	t.Run("revokes pending and active break-glass and share grants inside transfer tx", func(t *testing.T) {
		var revokedIDs []string
		pendingGrant := sqlc.BreakGlassGrant{ID: "bgg_pending", TenantID: "tnt_1", InstanceID: "ins_1", Status: domain.BreakGlassPending, Kind: domain.GrantKindBreakGlass}
		activeShare := sqlc.BreakGlassGrant{ID: "bgg_share", TenantID: "tnt_1", InstanceID: "ins_1", Status: domain.BreakGlassActive, Kind: domain.GrantKindShare}
		listedPending, listedActive := false, false

		q := sqlc.New(mockExecQueryDB{
			exec: func(string, ...any) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil },
			query: func(query string, args ...any) (pgx.Rows, error) {
				if strings.Contains(query, "-- name: ListBreakGlassGrants ") {
					status, _ := args[5].(pgtype.Text)
					switch status.String {
					case domain.BreakGlassPending:
						if !listedPending {
							listedPending = true
							return &grantSliceRows{items: []sqlc.BreakGlassGrant{pendingGrant}}, nil
						}
					case domain.BreakGlassActive:
						if !listedActive {
							listedActive = true
							return &grantSliceRows{items: []sqlc.BreakGlassGrant{activeShare}}, nil
						}
					}
					return emptyRows{}, nil
				}
				t.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			},
			queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: LockInstance "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ins_1"
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "prj_1"
						*dest[3].(*string) = "usr_old"
						*dest[5].(*string) = string(domain.StateStopped)
						*dest[12].(*int64) = 10 * gib
						return nil
					}}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = authz.ProjectMember; return nil }}
				case strings.Contains(query, "-- name: GetMembership "):
					uid, _ := args[1].(string)
					status := "active"
					if uid == "usr_old" {
						status = "disabled"
					}
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "tnt_1"
						*dest[1].(*string) = uid
						*dest[2].(*string) = authz.Member
						*dest[3].(*string) = status
						return nil
					}}
				case strings.Contains(query, "-- name: GetProject "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "prj_1"
						*dest[1].(*string) = "tnt_1"
						*dest[5].(*string) = domain.ProjectActive
						return nil
					}}
				case strings.Contains(query, "-- name: GetTenant "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "tnt_1"
						*dest[4].(*string) = "pln_default"
						return nil
					}}
				case strings.Contains(query, "-- name: GetPlan "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "pln_default"
						*dest[3].(*[]byte) = []byte(`{"member_instances":3}`)
						return nil
					}}
				case strings.Contains(query, "-- name: GetMembershipQuota "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = []byte(`{}`); return nil }}
				case strings.Contains(query, "-- name: TransferInstance "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ins_1"
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "prj_1"
						*dest[3].(*string) = "usr_new"
						*dest[5].(*string) = string(domain.StateStopped)
						return nil
					}}
				case strings.Contains(query, "-- name: InstanceUsage "):
					return funcRow{scan: func(dest ...any) error {
						*dest[10].(*int64) = 1
						*dest[14].(*int64) = 10 * gib
						return nil
					}}
				case strings.Contains(query, "-- name: SnapshotUsage "):
					return funcRow{scan: func(...any) error { return nil }}
				case strings.Contains(query, "-- name: RevokeBreakGlassGrant "):
					id, _ := args[3].(string)
					revokedIDs = append(revokedIDs, id)
					return grantRow(id, "tnt_1", "prj_1", "ins_1", "usr_old", "usr_req", domain.BreakGlassRevoked, domain.GrantKindBreakGlass, now)
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
		})
		svc := &InstanceService{store: txMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), clock: fixedClock(now)}
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
		ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

		view, err := svc.Transfer(ctx, "ins_1", "usr_new")
		if err != nil {
			t.Fatalf("Transfer() err = %v", err)
		}
		if view.OwnerID != "usr_new" {
			t.Fatalf("OwnerID = %q, want usr_new", view.OwnerID)
		}
		if len(revokedIDs) != 2 || revokedIDs[0] != "bgg_pending" || revokedIDs[1] != "bgg_share" {
			t.Fatalf("revoked grants = %v, want [bgg_pending bgg_share]", revokedIDs)
		}
	})

	t.Run("rejects self-transfer of another member's instance (AUTHZ-03)", func(t *testing.T) {
		q := sqlc.New(mockExecQueryDB{
			exec: func(string, ...any) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil },
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: LockInstance "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ins_1"
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "prj_1"
						*dest[3].(*string) = "usr_other"
						*dest[5].(*string) = string(domain.StateHibernated)
						return nil
					}}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = authz.ProjectMember; return nil }}
				default:
					t.Fatalf("unexpected QueryRow after self-transfer check: %s", query)
					return nil
				}
			},
		})
		svc := &InstanceService{store: txMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), clock: fixedClock(now)}
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
		ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

		_, err := svc.Transfer(ctx, "ins_1", "usr_admin")
		e := errs.From(err)
		if e.Code != errs.CodePermissionDenied || e.Details["reason"] != "self_transfer_forbidden" {
			t.Fatalf("self-transfer err = %v (code=%q details=%v), want PERMISSION_DENIED reason=self_transfer_forbidden", err, e.Code, e.Details)
		}
	})

	t.Run("allows noop transfer of admin's own instance", func(t *testing.T) {
		q := sqlc.New(mockExecQueryDB{
			exec: func(string, ...any) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil },
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: LockInstance "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = "ins_own"
						*dest[1].(*string) = "tnt_1"
						*dest[2].(*string) = "prj_1"
						*dest[3].(*string) = "usr_admin"
						*dest[5].(*string) = string(domain.StateStopped)
						return nil
					}}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = authz.ProjectMember; return nil }}
				default:
					t.Fatalf("unexpected QueryRow: %s", query)
					return nil
				}
			},
		})
		svc := &InstanceService{store: txMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), clock: fixedClock(now)}
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
		ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

		view, err := svc.Transfer(ctx, "ins_own", "usr_admin")
		if err != nil || view.OwnerID != "usr_admin" {
			t.Fatalf("noop self-transfer = %+v, err = %v", view, err)
		}
	})

	for _, tc := range []struct {
		name         string
		state        domain.InstanceState
		memberQuotas string
		memberInsts  int64
		memberDisk   int64
		snapBytes    int64
		wantQuota    string
	}{
		{
			name:  "rejects transfer exceeding new owner member instances quota",
			state: domain.StateStopped, memberQuotas: `{"instances":1}`, memberInsts: 2, memberDisk: 10 * gib, wantQuota: "instances",
		},
		{
			name:  "rejects transfer exceeding new owner member storage quota via snapshots",
			state: domain.StateArchived, memberQuotas: `{"instances":1,"storage_gib":5}`, memberInsts: 1, memberDisk: 0, snapBytes: 6 * gib, wantQuota: "storage_gib",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(mockExecQueryDB{
				exec: func(string, ...any) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil },
				queryRow: func(query string, args ...any) pgx.Row {
					switch {
					case strings.Contains(query, "-- name: LockInstance "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "ins_1"
							*dest[1].(*string) = "tnt_1"
							*dest[2].(*string) = "prj_1"
							*dest[3].(*string) = "usr_old"
							*dest[5].(*string) = string(tc.state)
							*dest[12].(*int64) = 10 * gib
							return nil
						}}
					case strings.Contains(query, "-- name: GetProjectMemberRole "):
						return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = authz.ProjectMember; return nil }}
					case strings.Contains(query, "-- name: GetMembership "):
						uid, _ := args[1].(string)
						status := "active"
						if uid == "usr_old" {
							status = "disabled"
						}
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "tnt_1"
							*dest[1].(*string) = uid
							*dest[2].(*string) = authz.Member
							*dest[3].(*string) = status
							return nil
						}}
					case strings.Contains(query, "-- name: GetProject "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "prj_1"
							*dest[1].(*string) = "tnt_1"
							*dest[5].(*string) = domain.ProjectActive
							return nil
						}}
					case strings.Contains(query, "-- name: GetTenant "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "tnt_1"
							*dest[4].(*string) = "pln_default"
							return nil
						}}
					case strings.Contains(query, "-- name: GetPlan "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "pln_default"
							*dest[3].(*[]byte) = []byte(`{}`)
							return nil
						}}
					case strings.Contains(query, "-- name: GetMembershipQuota "):
						return funcRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = []byte(tc.memberQuotas); return nil }}
					case strings.Contains(query, "-- name: TransferInstance "):
						return funcRow{scan: func(dest ...any) error {
							*dest[0].(*string) = "ins_1"
							*dest[1].(*string) = "tnt_1"
							*dest[2].(*string) = "prj_1"
							*dest[3].(*string) = "usr_new"
							*dest[5].(*string) = string(tc.state)
							return nil
						}}
					case strings.Contains(query, "-- name: InstanceUsage "):
						return funcRow{scan: func(dest ...any) error {
							*dest[10].(*int64) = tc.memberInsts
							*dest[14].(*int64) = tc.memberDisk
							return nil
						}}
					case strings.Contains(query, "-- name: SnapshotUsage "):
						return funcRow{scan: func(dest ...any) error {
							*dest[2].(*int64) = tc.snapBytes
							return nil
						}}
					default:
						t.Fatalf("unexpected QueryRow: %s", query)
						return nil
					}
				},
			})
			svc := &InstanceService{store: txMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), clock: fixedClock(now)}
			ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
			ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

			_, err := svc.Transfer(ctx, "ins_1", "usr_new")
			e := errs.From(err)
			if e.Code != errs.CodeQuotaExceeded || e.Details["quota"] != tc.wantQuota {
				t.Fatalf("Transfer() err = %v (code=%q details=%v), want QUOTA_EXCEEDED quota=%q", err, e.Code, e.Details, tc.wantQuota)
			}
		})
	}
}

func TestRebuildUnavailableChecksRunningQuota(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	const gib = int64(1) << 30
	q := sqlc.New(mockExecQueryDB{
		exec: func(string, ...any) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil },
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: LockInstance "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "ins_1"
					*dest[1].(*string) = "tnt_1"
					*dest[2].(*string) = "prj_1"
					*dest[3].(*string) = "usr_owner"
					*dest[5].(*string) = string(domain.StateUnavailable)
					*dest[10].(*int64) = 2000
					*dest[11].(*int64) = 4 * gib
					*dest[12].(*int64) = 20 * gib
					return nil
				}}
			case strings.Contains(query, "-- name: GetProjectMemberRole "):
				return instanceErrorRow{err: pgx.ErrNoRows}
			case strings.Contains(query, "-- name: GetProject "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "prj_1"
					*dest[1].(*string) = "tnt_1"
					*dest[5].(*string) = domain.ProjectActive
					return nil
				}}
			case strings.Contains(query, "-- name: GetInstanceRecovery "):
				return instanceErrorRow{err: pgx.ErrNoRows}
			case strings.Contains(query, "-- name: LatestAvailableSnapshot "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "snp_1"
					*dest[6].(*string) = SnapshotAvailable
					return nil
				}}
			case strings.Contains(query, "-- name: GetTenant "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "tnt_1"
					*dest[4].(*string) = "pln_default"
					return nil
				}}
			case strings.Contains(query, "-- name: GetPlan "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "pln_default"
					*dest[3].(*[]byte) = []byte(`{"member_running_instances":1}`)
					return nil
				}}
			case strings.Contains(query, "-- name: GetMembershipQuota "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = []byte(`{}`); return nil }}
			case strings.Contains(query, "-- name: InstanceUsage "):
				return funcRow{scan: func(dest ...any) error {
					*dest[11].(*int64) = 1 // already at running_instances limit=1
					return nil
				}}
			case strings.Contains(query, "-- name: SnapshotUsage "):
				return funcRow{scan: func(...any) error { return nil }}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
	})
	svc := &InstanceService{store: txMockStore{q: q}, snapshots: true, clock: fixedClock(now)}
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	_, err := svc.Rebuild(ctx, "ins_1", RebuildInput{})
	e := errs.From(err)
	if e.Code != errs.CodeQuotaExceeded || e.Details["quota"] != "running_instances" {
		t.Fatalf("Rebuild(unavailable) err = %v (code=%q details=%v), want QUOTA_EXCEEDED running_instances", err, e.Code, e.Details)
	}
}

// 回归验证 AUTHZ-03：管理员既不可将他人实例转给自己，也不可在原所有者仍为项目活跃成员时将其转给其他受控账号。
func TestTransferRejectsActiveOwnerAndSelfTransfer(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	const gib = int64(1) << 30
	q := sqlc.New(mockExecQueryDB{
		exec: func(string, ...any) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil },
		queryRow: func(query string, args ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: LockInstance "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "ins_1"
					*dest[1].(*string) = "tnt_1"
					*dest[2].(*string) = "prj_1"
					*dest[3].(*string) = "usr_active_owner"
					*dest[5].(*string) = string(domain.StateStopped)
					*dest[12].(*int64) = 10 * gib
					return nil
				}}
			case strings.Contains(query, "-- name: GetMembership "):
				uid, _ := args[1].(string)
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "tnt_1"
					*dest[1].(*string) = uid
					*dest[2].(*string) = authz.Member
					*dest[3].(*string) = "active"
					return nil
				}}
			case strings.Contains(query, "-- name: GetProjectMemberRole "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*string) = authz.ProjectMember; return nil }}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
	})
	svc := &InstanceService{store: txMockStore{q: q}, audit: audit.NewRecorder(fixedClock(now)), clock: fixedClock(now)}
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	if _, err := svc.Transfer(ctx, "ins_1", "usr_admin"); errs.From(err).Code != errs.CodePermissionDenied || errs.From(err).Details["reason"] != "self_transfer_forbidden" {
		t.Fatalf("self transfer err = %v, want 403 self_transfer_forbidden", err)
	}
	if _, err := svc.Transfer(ctx, "ins_1", "usr_sockpuppet"); errs.From(err).Code != errs.CodePermissionDenied || errs.From(err).Details["reason"] != "active_owner_transfer_forbidden" {
		t.Fatalf("active owner transfer err = %v, want 403 active_owner_transfer_forbidden", err)
	}
}
