//go:build integration

package lifecycle

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestPhase1BControllerPickSandboxAndFallbackGatePG(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)

	tenantID := ids.New(ids.Tenant)
	projID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	modalTgtID := ids.New(ids.Target)
	csdkTgtID := ids.New(ids.Target)
	e2bTgtID := ids.New(ids.Target)
	instID := ids.New(ids.Instance)
	opID := ids.New(ids.Operation)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: "p1b-gate@example.com", Name: "P1B"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'p1b', 'p1b', 'pln_default', 'en-US', 'UTC')`, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version)
			VALUES ($1, '0.1.0-p1b', 'example.com/rt@sha256:' || repeat('c', 64), '0.1.0')`, rtID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE platform_settings SET multi_cloud_v1_rollout = 'enabled', quarantined_drivers = '[]'::jsonb`)
		return err
	}); err != nil {
		t.Fatalf("seed platform: %v", err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, 'proj-p1b', 'P1B')`, projID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES
			($1, $2, 'modal-t', 'sandbox'),
			($3, $2, 'csdk-t', 'sandbox'),
			($4, $2, 'e2b-t', 'sandbox')`,
			modalTgtID, tenantID, csdkTgtID, e2bTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, healthy, region, data_processor, extra_options) VALUES
			($1, $2, 'modal', 'saas', 'https://api.modal.com', 'https://api.modal.com', 'sandbox', 10, true, 'us-east', 'Modal', '{}'::jsonb),
			($3, $2, 'computesdk', 'saas', 'https://api.computesdk.com', 'https://api.computesdk.com', 'sandbox', 10, true, 'us-east', 'ComputeSDK', '{"sub_provider":"beam"}'::jsonb),
			($4, $2, 'e2b', 'saas', 'https://api.e2b.dev', 'https://api.e2b.dev', 'sandbox', 10, true, 'us-east', 'E2B', '{}'::jsonb)`,
			modalTgtID, tenantID, csdkTgtID, e2bTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, data_generation)
			VALUES ($1, $2, $3, $4, 'inst-p1b', 'provisioning', 'running', 'small', 2000, 4000000000, 10000000000, $5, 'example.com/rt:p1b', 1)`,
			instID, tenantID, projID, userID, rtID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by)
			VALUES ($1, $2, $3, $4, 'create', 'running', 'schedule', 'user', $5)`, opID, tenantID, projID, instID, userID)
		return err
	}); err != nil {
		t.Fatalf("seed tenant targets: %v", err)
	}

	ctrl := NewController(Options{
		Logger: logger,
		Store:  db,
		Audit:  audit.NewRecorder(clock.Real{}),
		SandboxCapabilities: func(sandbox.Target) provider.Capabilities {
			return provider.Capabilities{
				Access:      provider.AccessInstanceTunnel,
				Persistence: provider.PersistenceDisk,
				Egress:      provider.EgressTunnel,
			}
		},
		SandboxLimits: func(_ sandbox.Target, _ *provider.ResourceLimits) provider.ResourceLimits {
			return provider.ResourceLimits{MaxCPUMillis: 8000, MaxMemoryBytes: 16000000000, MaxDiskBytes: 50000000000}
		},
	})

	var inst sqlc.AgentInstance
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var qerr error
		inst, qerr = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instID})
		return qerr
	}); err != nil {
		t.Fatalf("get instance: %v", err)
	}

	ctrl.SetProductionMode(true)
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if _, err := ctrl.pickSandbox(ctx, q, inst, []string{modalTgtID}, ""); err == nil {
			t.Fatal("expected pickSandbox to skip Stage 1 modal in production mode")
		}
		if _, err := ctrl.pickSandbox(ctx, q, inst, []string{csdkTgtID}, ""); err == nil {
			t.Fatal("expected pickSandbox to skip Stage 1 computesdk in production mode")
		}
		picked, err := ctrl.pickSandbox(ctx, q, inst, []string{modalTgtID, csdkTgtID, e2bTgtID}, "")
		if err != nil || picked != e2bTgtID {
			t.Fatalf("expected pickSandbox in production to select Stage 3 e2b target %s, got %q err=%v", e2bTgtID, picked, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("pickSandbox prod scope: %v", err)
	}

	if _, err := ctrl.CreateSandboxHopIntent(ctx, SandboxHopIntentInput{
		TenantID: tenantID, ProjectID: projID, InstanceID: instID, TargetID: modalTgtID, OperationID: opID, DataGeneration: 1,
	}); err == nil || !strings.Contains(err.Error(), "DRIVER_STAGE_NOT_PRODUCTION_READY") {
		t.Fatalf("expected 4-hop fallback to reject Stage 1 modal in production, got %v", err)
	}

	ctrl.SetProductionMode(false)
	qBytes, _ := json.Marshal([]string{"modal", "beam"})
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE platform_settings SET quarantined_drivers = $1`, qBytes)
		return err
	}); err != nil {
		t.Fatalf("set quarantined drivers: %v", err)
	}

	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if _, err := ctrl.pickSandbox(ctx, q, inst, []string{modalTgtID}, ""); err == nil {
			t.Fatal("expected pickSandbox to skip quarantined modal driver")
		}
		if _, err := ctrl.pickSandbox(ctx, q, inst, []string{csdkTgtID}, ""); err == nil {
			t.Fatal("expected pickSandbox to skip computesdk target with quarantined sub_provider=beam")
		}
		picked, err := ctrl.pickSandbox(ctx, q, inst, []string{modalTgtID, csdkTgtID, e2bTgtID}, "")
		if err != nil || picked != e2bTgtID {
			t.Fatalf("expected pickSandbox to select non-quarantined e2b target %s, got %q err=%v", e2bTgtID, picked, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("pickSandbox quarantine scope: %v", err)
	}

	if _, err := ctrl.CreateSandboxHopIntent(ctx, SandboxHopIntentInput{
		TenantID: tenantID, ProjectID: projID, InstanceID: instID, TargetID: modalTgtID, OperationID: opID, DataGeneration: 1,
	}); err == nil || !strings.Contains(err.Error(), "DRIVER_QUARANTINED") {
		t.Fatalf("expected 4-hop fallback to reject quarantined modal driver, got %v", err)
	}
	if _, err := ctrl.CreateSandboxHopIntent(ctx, SandboxHopIntentInput{
		TenantID: tenantID, ProjectID: projID, InstanceID: instID, TargetID: csdkTgtID, OperationID: opID, DataGeneration: 1,
	}); err == nil || !strings.Contains(err.Error(), "DRIVER_QUARANTINED") {
		t.Fatalf("expected 4-hop fallback to reject computesdk target with quarantined sub_provider=beam, got %v", err)
	}
	if _, err := ctrl.CreateSandboxHopIntent(ctx, SandboxHopIntentInput{
		TenantID: tenantID, ProjectID: projID, InstanceID: instID, TargetID: ids.New(ids.Target), OperationID: opID, DataGeneration: 1,
	}); err == nil || !strings.Contains(err.Error(), "TARGET_NOT_FOUND") {
		t.Fatalf("expected 4-hop fallback to reject nonexistent target, got %v", err)
	}
}
