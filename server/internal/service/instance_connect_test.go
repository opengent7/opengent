package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestSkipFreshSandboxRenew(t *testing.T) {
	now := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	mk := func(state domain.InstanceState, age time.Duration, valid bool) sqlc.AgentInstance {
		var changed pgtype.Timestamptz
		if valid {
			changed = pgtype.Timestamptz{Time: now.Add(-age), Valid: true}
		}
		return sqlc.AgentInstance{
			ID:             "ins_test",
			State:          string(state),
			StateChangedAt: changed,
		}
	}

	if !skipFreshSandboxRenew(mk(domain.StateRunning, 5*time.Second, true), now) {
		t.Fatal("expected recently woken running sandbox (5s) to skip redundant renew")
	}
	if skipFreshSandboxRenew(mk(domain.StateRunning, 61*time.Second, true), now) {
		t.Fatal("expected running sandbox older than 60s to renew")
	}
	if skipFreshSandboxRenew(mk(domain.StateRunning, 0, false), now) {
		t.Fatal("expected invalid StateChangedAt not to skip renew")
	}
	if skipFreshSandboxRenew(mk(domain.StateHibernated, 5*time.Second, true), now) {
		t.Fatal("expected non-running state not to skip renew")
	}
}

type staticPairingIssuer struct{}

func (staticPairingIssuer) IssuePairing(context.Context, sqlc.AgentInstance) (runtimeagent.Pairing, error) {
	return runtimeagent.Pairing{ID: "pair_1", Credential: "tok_1", Scopes: []string{"env:read"}}, nil
}

func TestInstanceConnectProbesActiveTunnelAfterAuthz(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()

	makeStore := func(ownerID string, targetID, nodeID pgtype.Text) Store {
		q := sqlc.New(mockQueryDB{
			queryRow: func(query string, _ ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetInstance "):
					return sandboxRenewInstanceRow{inst: sqlc.AgentInstance{
						ID:        "ins_1",
						TenantID:  "tnt_1",
						ProjectID: "prj_1",
						OwnerID:   ownerID,
						State:     string(domain.StateRunning),
						TargetID:  targetID,
						NodeID:    nodeID,
					}}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = authz.ProjectMember
						return nil
					}}
				case strings.Contains(query, "-- name: GetInstanceAccessRow "):
					return instanceAccessTestRow(string(domain.StateRunning), domain.EnvironmentIDApplied, "active", "active", "active", true)
				default:
					return instanceErrorRow{err: pgx.ErrNoRows}
				}
			},
		})
		return instanceErrorStore{q: q}
	}

	t.Run("unauthorized_caller_never_probes_tunnel", func(t *testing.T) {
		probed := false
		svc := NewInstanceService(
			makeStore("usr_owner", pgtype.Text{String: "tgt_sbx", Valid: true}, pgtype.Text{}),
			nil, fixedClock(now), nil,
			ConnectOptions{
				Pairing:   staticPairingIssuer{},
				EnvDomain: "env.example",
				TunnelProbe: func(context.Context, sqlc.AgentInstance) error {
					probed = true
					return errors.New("unreachable")
				},
			},
		)
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_other"})
		ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})
		_, err := svc.Connect(ctx, "ins_1", false)
		if got := errs.From(err).Code; got != errs.CodePermissionDenied {
			t.Fatalf("Connect() code = %q (err=%v), want CodePermissionDenied", got, err)
		}
		if probed {
			t.Fatal("TunnelProbe must not run before authz succeeds")
		}
	})

	t.Run("active_tunnel_unreachable_returns_503_unavailable", func(t *testing.T) {
		probed := false
		svc := NewInstanceService(
			makeStore("usr_owner", pgtype.Text{String: "tgt_sbx", Valid: true}, pgtype.Text{}),
			nil, fixedClock(now), nil,
			ConnectOptions{
				Pairing:   staticPairingIssuer{},
				EnvDomain: "env.example",
				TunnelProbe: func(context.Context, sqlc.AgentInstance) error {
					probed = true
					return errors.New("control stream unreachable")
				},
			},
		)
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_owner"})
		ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.Member})
		_, err := svc.Connect(ctx, "ins_1", false)
		if !probed {
			t.Fatal("expected TunnelProbe to be invoked for active tunnel instance")
		}
		if got := errs.From(err).Code; got != errs.CodeUnavailable {
			t.Fatalf("Connect() code = %q (err=%v), want CodeUnavailable", got, err)
		}
	})
}
