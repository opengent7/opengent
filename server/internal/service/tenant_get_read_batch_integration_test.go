//go:build integration

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestTenantServiceGetWireRTTCap(t *testing.T) {
	ctx := context.Background()
	_, rawURL := openIntegrationDB(t)
	proxiedURL, proxy := startServiceTCPDelayProxy(t, rawURL, 0)

	db, err := store.Open(ctx, proxiedURL, 1, "opengent_app")
	if err != nil {
		t.Fatalf("open via delay proxy: %v", err)
	}
	t.Cleanup(db.Close)

	planID := ids.New(ids.Plan)
	tenantID := ids.New(ids.Tenant)
	userID := ids.New(ids.User)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, name, default_quotas, image_quotas, is_default)
			VALUES ($1, $2, 'Wire RTT Plan', '{"instances":15,"running_instances":8}'::jsonb, '{"custom_images":12,"image_storage_gib":150,"image_build_minutes":450}'::jsonb, false)`,
			planID, "wire-rtt-"+planID); err != nil {
			return err
		}
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: "tenant-get-wire@example.com", Name: "Tenant Get Wire"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id, quota_overrides, maintenance_window, default_locale, default_timezone)
			VALUES ($1, 'Tenant Get Wire', 'tenant-get-wire', 'active', $2, '{"instances":25}'::jsonb, '{"days":[0,6],"start":"03:00","duration_minutes":90}'::jsonb, 'en-US', 'UTC')`,
			tenantID, planID); err != nil {
			return err
		}
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tenantID, UserID: userID, Role: authz.Member}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO platform_settings (id, model_gateway)
			VALUES ('default', '{"allow_body_capture":true,"effort_rounding":"down"}'::jsonb)
			ON CONFLICT (id) DO UPDATE SET model_gateway = EXCLUDED.model_gateway`)
		return err
	}); err != nil {
		t.Fatalf("seed tenant get wire fixture: %v", err)
	}

	svc := NewTenantService(db, audit.NewRecorder(clock.Real{}), nil, nil)
	tenantCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: userID}),
		tenant.Scope{TenantID: tenantID, Slug: "tenant-get-wire", Status: domain.TenantActive, Role: authz.Member},
	)

	if _, err := svc.Get(tenantCtx); err != nil {
		t.Fatalf("warmup TenantService.Get: %v", err)
	}

	const iters = 5
	proxy.turns.Store(0)
	for range iters {
		v, err := svc.Get(tenantCtx)
		if err != nil {
			t.Fatalf("TenantService.Get: %v", err)
		}
		if v.ID != tenantID || v.PlanID != planID {
			t.Fatalf("unexpected view identity: id=%s plan=%s", v.ID, v.PlanID)
		}
		if v.Quotas.Instances == nil || *v.Quotas.Instances != 25 {
			t.Fatalf("Quotas.Instances = %v, want 25", v.Quotas.Instances)
		}
		if v.Quotas.CustomImages == nil || *v.Quotas.CustomImages != 12 {
			t.Fatalf("Quotas.CustomImages = %v, want 12", v.Quotas.CustomImages)
		}
		if v.MaintenanceWindow == nil || v.MaintenanceWindow.DurationMinutes != 90 || v.MaintenanceWindow.Start != "03:00" {
			t.Fatalf("unexpected MaintenanceWindow: %#v", v.MaintenanceWindow)
		}
		if v.PlatformModelGatewayD129 == nil || !v.PlatformModelGatewayD129.AllowBodyCapture || v.PlatformModelGatewayD129.EffortRounding != domain.EffortRoundDown {
			t.Fatalf("unexpected PlatformModelGatewayD129: %#v", v.PlatformModelGatewayD129)
		}
	}
	turns := proxy.turns.Load()
	avgRTT := float64(turns) / float64(iters)
	t.Logf("TenantService.Get wire RTT: avg=%.2f (turns=%d, iters=%d)", avgRTT, turns, iters)
	if avgRTT <= 0 || avgRTT > 1.1 {
		t.Fatalf("expected 0 < avgRTT <= 1.1 for TenantService.Get, got %.2f", avgRTT)
	}

	missingCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: userID}),
		tenant.Scope{TenantID: ids.New(ids.Tenant), Slug: "missing", Status: domain.TenantActive, Role: authz.Member},
	)
	_, err = svc.Get(missingCtx)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing tenant error = %v, want wrapped pgx.ErrNoRows", err)
	}
	if errs.From(err).Code == errs.CodeNotFound {
		t.Fatalf("missing tenant error must not convert ErrNoRows to NotFound: %v", err)
	}

	adminConn, err := pgx.Connect(ctx, rawURL)
	if err != nil {
		t.Fatalf("connect admin pg: %v", err)
	}
	defer func() { _ = adminConn.Close(ctx) }()
	if _, err := adminConn.Exec(ctx, `DELETE FROM platform_settings WHERE id = 'default'`); err != nil {
		t.Fatalf("delete platform_settings default row: %v", err)
	}

	proxy.turns.Store(0)
	vNoSettings, err := svc.Get(tenantCtx)
	if err != nil {
		t.Fatalf("TenantService.Get without platform_settings row: %v", err)
	}
	if vNoSettings.PlatformModelGatewayD129 != nil {
		t.Fatalf("PlatformModelGatewayD129 = %#v, want nil when platform_settings missing", vNoSettings.PlatformModelGatewayD129)
	}
	if got := float64(proxy.turns.Load()); got <= 0 || got > 1.1 {
		t.Fatalf("expected 0 < RTT <= 1.1 without platform_settings row, got %.2f", got)
	}
}
