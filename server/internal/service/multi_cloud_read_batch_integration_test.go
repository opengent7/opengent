//go:build integration

package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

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

func TestMultiCloudServiceReadBatchWireRTTCap(t *testing.T) {
	ctx := context.Background()
	_, rawURL := openIntegrationDB(t)
	proxiedURL, proxy := startServiceTCPDelayProxy(t, rawURL, 0)

	db, err := store.Open(ctx, proxiedURL, 1, "opengent_app")
	if err != nil {
		t.Fatalf("open via delay proxy: %v", err)
	}
	t.Cleanup(db.Close)

	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	targetID := ids.New(ids.Target)
	instID := ids.New(ids.Instance)
	plmID := ids.New(ids.Placement)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: "mc-wire@example.com", Name: "MC Wire"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'mc-wire', 'mc-wire', 'pln_default', 'en-US', 'UTC')`, tenantID); err != nil {
			return err
		}
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tenantID, UserID: userID, Role: authz.TenantAdmin}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version)
			VALUES ($1, '0.1.0-mc-wire', 'example.com/rt@sha256:' || repeat('c', 64), '0.1.0')`, rtID)
		return err
	}); err != nil {
		t.Fatalf("seed platform fixture: %v", err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, 'p-mc-wire', 'MC Wire')`, projectID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'byoc-tgt', 'sandbox')`, targetID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options)
			VALUES ($1, $2, 'e2b', 'saas', 'https://api.e2b.dev', 'https://api.e2b.dev', 'sandbox', 10, 'us-east', 'E2B', '{}'::jsonb)`,
			targetID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
			VALUES ($1, $2, $3, $4, 'inst-mc-wire', 'running', 'running', $5, 'small', 2000, 4000000000, 10000000000, $6, 'example.com/rt:mc-wire')`,
			instID, tenantID, projectID, userID, targetID, rtID); err != nil {
			return err
		}
		_, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
			ID: plmID, TenantID: tenantID, OriginalProjectID: projectID,
			ProjectID: pgtype.Text{String: projectID, Valid: true}, InstanceID: instID, TargetID: targetID,
			Role: "retired_byoc_pending_confirm", CleanupState: "pending_confirm", CreateOutcomeState: "created_verified",
			DataClass: "durable", DataGeneration: 1, ProviderHandle: "vm-wire-1", DestinationFingerprint: "fp-wire-1",
			QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
		})
		return err
	}); err != nil {
		t.Fatalf("seed tenant fixture: %v", err)
	}

	svc := NewMultiCloudService(db, audit.NewRecorder(clock.Real{}))
	tenantCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: userID}),
		tenant.Scope{TenantID: tenantID, Slug: "mc-wire", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)
	platformCtx := auth.WithIdentity(ctx, auth.Identity{UserID: userID, IsSuperAdmin: true})

	if _, err := svc.ListReclaimableResourcesFromAPI(tenantCtx, targetID); err != nil {
		t.Fatalf("warmup ListReclaimableResourcesFromAPI: %v", err)
	}
	if _, err := svc.GetMultiCloudRolloutStatus(platformCtx); err != nil {
		t.Fatalf("warmup GetMultiCloudRolloutStatus: %v", err)
	}

	const iters = 3

	proxy.turns.Store(0)
	for range iters {
		items, err := svc.ListReclaimableResourcesFromAPI(tenantCtx, targetID)
		if err != nil {
			t.Fatalf("ListReclaimableResourcesFromAPI: %v", err)
		}
		if len(items) != 1 || items[0].ResourceID != plmID || items[0].ReclaimKind != domain.ReclaimKindOrphanCleanup {
			t.Fatalf("unexpected reclaimable items: %+v", items)
		}
	}
	if got := float64(proxy.turns.Load()) / float64(iters); got > 1.1 {
		t.Fatalf("expected ListReclaimableResourcesFromAPI <= 1.1 wire RTTs, got %.2f", got)
	}

	proxy.turns.Store(0)
	for range iters {
		status, err := svc.GetMultiCloudRolloutStatus(platformCtx)
		if err != nil {
			t.Fatalf("GetMultiCloudRolloutStatus: %v", err)
		}
		if status.Blockers.OpenPlacements != 1 {
			t.Fatalf("OpenPlacements = %d, want 1", status.Blockers.OpenPlacements)
		}
	}
	if got := float64(proxy.turns.Load()) / float64(iters); got > 1.1 {
		t.Fatalf("expected GetMultiCloudRolloutStatus <= 1.1 wire RTTs, got %.2f", got)
	}

	_, err = svc.ListReclaimableResourcesFromAPI(tenantCtx, ids.New(ids.Target))
	wantNotFound := errs.From(errs.NotFound("target"))
	gotErr := errs.From(err)
	if gotErr.Code != wantNotFound.Code || gotErr.Message != wantNotFound.Message {
		t.Fatalf("missing target error = (%q, %q), want (%q, %q)", gotErr.Code, gotErr.Message, wantNotFound.Code, wantNotFound.Message)
	}
}
