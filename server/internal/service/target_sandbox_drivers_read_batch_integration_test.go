//go:build integration

package service

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestTargetServiceListSandboxDriversWithRelayWireRTTCap(t *testing.T) {
	ctx := context.Background()
	_, rawURL := openIntegrationDB(t)
	proxiedURL, proxy := startServiceTCPDelayProxy(t, rawURL, 0)

	db, err := store.Open(ctx, proxiedURL, 1, "opengent_app")
	if err != nil {
		t.Fatalf("open via delay proxy: %v", err)
	}
	t.Cleanup(db.Close)

	tenantID := ids.New(ids.Tenant)
	adminID := ids.New(ids.User)
	superID := ids.New(ids.User)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: adminID, Email: "sb-admin@example.com", Name: "SB Admin"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, is_super_admin)
			VALUES ($1, 'sb-super@example.com', 'SB Super', 'human', 'active', true)`, superID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'sb-wire', 'sb-wire', 'pln_default', 'en-US', 'UTC')`, tenantID); err != nil {
			return err
		}
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tenantID, UserID: adminID, Role: authz.TenantAdmin}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE plans SET allow_saas_sandbox = true, allow_relay = true WHERE id = 'pln_default'`); err != nil {
			return err
		}
		_, err := q.SetRelaySettings(ctx, []byte(`{"platform_entry_chooser":"tenant_admin","cert_renewal":"auto"}`))
		return err
	}); err != nil {
		t.Fatalf("seed fixture: %v", err)
	}

	svc := NewTargetService(db, nil, clock.Real{}, InstallInfo{
		Relay: PlatformAddrs{Enroll: "relay.example.com:443"},
	}, nil)
	svc.SetSandboxDrivers(map[string]SandboxDriver{
		domain.SandboxDriverE2B:         targetBatchStubDriver{},
		domain.SandboxDriverOpenSandbox: targetBatchStubDriver{},
	})

	adminCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: adminID}),
		tenant.Scope{TenantID: tenantID, Slug: "sb-wire", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)
	superCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: superID, IsSuperAdmin: true}),
		tenant.Scope{TenantID: tenantID, Slug: "sb-wire", Status: domain.TenantActive, Role: authz.TenantAdmin, SuperAdmin: true},
	)
	poolCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: superID, IsSuperAdmin: true}),
		tenant.Scope{TenantID: ids.PoolTenant, Slug: "platform-pool", Status: domain.TenantActive, Role: authz.TenantAdmin, SuperAdmin: true},
	)

	assertParity := func(t *testing.T, callCtx context.Context, got SandboxDriverListView) {
		t.Helper()
		wantDrivers, err := svc.ListSandboxDrivers(callCtx)
		if err != nil {
			t.Fatalf("reference ListSandboxDrivers: %v", err)
		}
		wantSelectable, err := svc.RelaySelectable(callCtx)
		if err != nil {
			t.Fatalf("reference RelaySelectable: %v", err)
		}
		want := SandboxDriverListView{
			Drivers:         wantDrivers,
			RelayAvailable:  svc.RelayAvailable(),
			RelaySelectable: wantSelectable,
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("parity mismatch:\ngot:  %#v\nwant: %#v", got, want)
		}
	}

	const iters = 3

	t.Run("non_by_plan_1stage", func(t *testing.T) {
		warmup, err := svc.ListSandboxDriversWithRelay(adminCtx)
		if err != nil {
			t.Fatalf("warmup: %v", err)
		}
		assertParity(t, adminCtx, warmup)

		proxy.turns.Store(0)
		for range iters {
			got, err := svc.ListSandboxDriversWithRelay(adminCtx)
			if err != nil {
				t.Fatalf("ListSandboxDriversWithRelay: %v", err)
			}
			if !got.RelayAvailable || !got.RelaySelectable || len(got.Drivers) == 0 {
				t.Fatalf("unexpected result: %+v", got)
			}
		}
		avgRTT := float64(proxy.turns.Load()) / float64(iters)
		if avgRTT <= 0 || avgRTT > 1.1 {
			t.Fatalf("expected 1-stage non-ByPlan 0 < avgRTT <= 1.1, got %.2f", avgRTT)
		}
	})

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.SetRelaySettings(ctx, []byte(`{"platform_entry_chooser":"by_plan","cert_renewal":"auto"}`))
		return err
	}); err != nil {
		t.Fatalf("set by_plan relay settings: %v", err)
	}

	t.Run("by_plan_superadmin_1stage", func(t *testing.T) {
		warmup, err := svc.ListSandboxDriversWithRelay(superCtx)
		if err != nil {
			t.Fatalf("warmup: %v", err)
		}
		assertParity(t, superCtx, warmup)

		proxy.turns.Store(0)
		for range iters {
			got, err := svc.ListSandboxDriversWithRelay(superCtx)
			if err != nil {
				t.Fatalf("ListSandboxDriversWithRelay: %v", err)
			}
			if !got.RelaySelectable {
				t.Fatalf("expected superadmin RelaySelectable=true, got %+v", got)
			}
		}
		avgRTT := float64(proxy.turns.Load()) / float64(iters)
		if avgRTT <= 0 || avgRTT > 1.1 {
			t.Fatalf("expected 1-stage ByPlan superadmin 0 < avgRTT <= 1.1, got %.2f", avgRTT)
		}
	})

	t.Run("by_plan_pool_tenant_platform_scope_1stage", func(t *testing.T) {
		warmup, err := svc.ListSandboxDriversWithRelay(poolCtx)
		if err != nil {
			t.Fatalf("warmup pool tenant: %v", err)
		}
		assertParity(t, poolCtx, warmup)

		proxy.turns.Store(0)
		for range iters {
			if _, err := svc.ListSandboxDriversWithRelay(poolCtx); err != nil {
				t.Fatalf("pool tenant ListSandboxDriversWithRelay: %v", err)
			}
		}
		avgRTT := float64(proxy.turns.Load()) / float64(iters)
		if avgRTT <= 0 || avgRTT > 1.1 {
			t.Fatalf("expected 1-stage pool tenant 0 < avgRTT <= 1.1, got %.2f", avgRTT)
		}
	})

	t.Run("by_plan_non_superadmin_2stage", func(t *testing.T) {
		warmup, err := svc.ListSandboxDriversWithRelay(adminCtx)
		if err != nil {
			t.Fatalf("warmup: %v", err)
		}
		assertParity(t, adminCtx, warmup)

		proxy.turns.Store(0)
		for range iters {
			got, err := svc.ListSandboxDriversWithRelay(adminCtx)
			if err != nil {
				t.Fatalf("ListSandboxDriversWithRelay: %v", err)
			}
			if !got.RelaySelectable {
				t.Fatalf("expected RelaySelectable=true for allow_relay plan, got %+v", got)
			}
		}
		avgRTT := float64(proxy.turns.Load()) / float64(iters)
		if avgRTT <= 0 || avgRTT > 2.1 {
			t.Fatalf("expected 2-stage ByPlan 0 < avgRTT <= 2.1, got %.2f", avgRTT)
		}
	})
}
