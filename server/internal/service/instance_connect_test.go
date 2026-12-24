package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
				case strings.Contains(query, "-- name: GetPlatformT3Policy "), strings.Contains(query, "-- name: GetTenantT3Policy "):
					return allowRemotePolicyRow()
				case strings.Contains(query, "-- name: GetActiveSessionUser "):
					return loginTestRow()
				case strings.Contains(query, "-- name: GetInstanceForShare "):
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
		ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_owner", SessionID: "ses_1"})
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

func TestInstanceConnectClientVersionEnforcement(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	runtimes := map[string]sqlc.RuntimeVersion{
		"rtv_old": {ID: "rtv_old", Version: "v0.1.0", MinClientVersion: "1.0.0"},
		"rtv_new": {ID: "rtv_new", Version: "v0.2.0", MinClientVersion: "2.0.0"},
	}

	makeService := func(inst sqlc.AgentInstance, probed *bool, queriedRT *[]string) *InstanceService {
		q := sqlc.New(mockQueryDB{
			queryRow: func(query string, args ...any) pgx.Row {
				switch {
				case strings.Contains(query, "-- name: GetPlatformT3Policy "), strings.Contains(query, "-- name: GetTenantT3Policy "):
					return allowRemotePolicyRow()
				case strings.Contains(query, "-- name: GetActiveSessionUser "):
					return loginTestRow()
				case strings.Contains(query, "-- name: GetInstanceForShare "):
					return sandboxRenewInstanceRow{inst: inst}
				case strings.Contains(query, "-- name: GetProjectMemberRole "):
					return funcRow{scan: func(dest ...any) error {
						*dest[0].(*string) = authz.ProjectMember
						return nil
					}}
				case strings.Contains(query, "-- name: GetInstanceAccessRow "):
					return instanceAccessTestRow(inst.State, domain.EnvironmentIDApplied, "active", "active", "active", true)
				case strings.Contains(query, "-- name: GetRuntimeVersionByID "):
					rtID := args[0].(string)
					if queriedRT != nil {
						*queriedRT = append(*queriedRT, rtID)
					}
					rv, ok := runtimes[rtID]
					if !ok {
						return instanceErrorRow{err: pgx.ErrNoRows}
					}
					return runtimeVersionTestRow{rv: rv}
				default:
					return instanceErrorRow{err: pgx.ErrNoRows}
				}
			},
		})
		return NewInstanceService(
			instanceErrorStore{q: q},
			nil, fixedClock(now), nil,
			ConnectOptions{
				Pairing:   staticPairingIssuer{},
				EnvDomain: "env.example",
				TunnelProbe: func(context.Context, sqlc.AgentInstance) error {
					if probed != nil {
						*probed = true
					}
					return errors.New("stop after check")
				},
			},
		)
	}

	baseInst := sqlc.AgentInstance{
		ID:               "ins_1",
		TenantID:         "tnt_1",
		ProjectID:        "prj_1",
		OwnerID:          "usr_owner",
		State:            string(domain.StateRunning),
		TargetID:         pgtype.Text{String: "tgt_sbx", Valid: true},
		RuntimeVersionID: "rtv_new",
	}
	ownerCtx := tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_owner", SessionID: "ses_1"}),
		tenant.Scope{TenantID: "tnt_1", Role: authz.Member},
	)

	t.Run("below_minimum_returns_409_client_upgrade_required", func(t *testing.T) {
		probed := false
		var queried []string
		svc := makeService(baseInst, &probed, &queried)

		_, err := svc.Connect(WithClientVersion(ownerCtx, "1.9.9"), "ins_1", false)
		require.Error(t, err)
		ae := errs.From(err)
		assert.Equal(t, errs.CodeClientUpgradeRequired, ae.Code)
		assert.Equal(t, 409, ae.Status())
		assert.Equal(t, "1.9.9", ae.Details["client_version"])
		assert.Equal(t, "2.0.0", ae.Details["min_client_version"])
		assert.False(t, probed)
		assert.Equal(t, []string{"rtv_new"}, queried)
	})

	t.Run("sandbox_runtime_version_takes_precedence_over_runtime_version_id", func(t *testing.T) {
		probed := false
		var queried []string
		inst := baseInst
		inst.RuntimeVersionID = "rtv_new"
		inst.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_old", Valid: true}
		svc := makeService(inst, &probed, &queried)

		_, err := svc.Connect(WithClientVersion(ownerCtx, "1.5.0"), "ins_1", false)
		require.Error(t, err)
		assert.Equal(t, errs.CodeUnavailable, errs.From(err).Code)
		assert.True(t, probed)
		assert.Equal(t, []string{"rtv_old"}, queried)

		probed = false
		queried = nil
		inst.RuntimeVersionID = "rtv_old"
		inst.SandboxRuntimeVersionID = pgtype.Text{String: "rtv_new", Valid: true}
		svc = makeService(inst, &probed, &queried)

		_, err = svc.Connect(WithClientVersion(ownerCtx, "1.5.0"), "ins_1", false)
		require.Error(t, err)
		ae := errs.From(err)
		assert.Equal(t, errs.CodeClientUpgradeRequired, ae.Code)
		assert.Equal(t, "2.0.0", ae.Details["min_client_version"])
		assert.False(t, probed)
		assert.Equal(t, []string{"rtv_new"}, queried)
	})

	t.Run("malformed_client_version_returns_400", func(t *testing.T) {
		probed := false
		svc := makeService(baseInst, &probed, nil)
		_, err := svc.Connect(WithClientVersion(ownerCtx, "not-a-semver"), "ins_1", false)
		require.Error(t, err)
		assert.Equal(t, errs.CodeInvalidArgument, errs.From(err).Code)
		assert.False(t, probed)
	})

	t.Run("unauthorized_caller_fails_authz_before_client_version_check", func(t *testing.T) {
		var queried []string
		svc := makeService(baseInst, nil, &queried)
		otherCtx := tenant.With(
			auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_other"}),
			tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin},
		)
		_, err := svc.Connect(WithClientVersion(otherCtx, "0.1.0"), "ins_1", false)
		require.Error(t, err)
		assert.Equal(t, errs.CodePermissionDenied, errs.From(err).Code)
		assert.Empty(t, queried)
	})

	t.Run("missing_client_version_header_skips_runtime_lookup", func(t *testing.T) {
		probed := false
		var queried []string
		svc := makeService(baseInst, &probed, &queried)
		_, err := svc.Connect(ownerCtx, "ins_1", false)
		require.Error(t, err)
		assert.Equal(t, errs.CodeUnavailable, errs.From(err).Code)
		assert.True(t, probed)
		assert.Empty(t, queried)
	})
}
