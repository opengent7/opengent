//go:build integration

package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRuntimeRolloutSweepDiscoverySQLParity(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()

	assertParity := func(label string, want sqlc.GetRuntimeRolloutSweepDiscoveryRow) {
		t.Helper()
		var (
			got  sqlc.GetRuntimeRolloutSweepDiscoveryRow
			orig sqlc.GetRuntimeRolloutSweepDiscoveryRow
		)
		err := s.WithScopeReadBatch(ctx, Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			got, err = q.GetRuntimeRolloutSweepDiscovery(ctx)
			return err
		})
		if err != nil {
			t.Fatalf("%s: GetRuntimeRolloutSweepDiscovery: %v", label, err)
		}
		err = s.WithScope(ctx, Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			blocked, err := q.ListBlockedRuntimeInstances(ctx, sqlc.ListBlockedRuntimeInstancesParams{AfterID: "", MaxRows: 200})
			if err != nil {
				return err
			}
			orig.HasBlocked = len(blocked) > 0

			cancelled, err := q.ListCancelledRolloutChanges(ctx, sqlc.ListCancelledRolloutChangesParams{MaxRows: 200})
			if err != nil {
				return err
			}
			orig.HasCancelled = len(cancelled) > 0

			builds, err := q.ListUnnotifiedFailedAutoBuilds(ctx)
			if err != nil {
				return err
			}
			orig.HasFailedAutoBuilds = len(builds) > 0

			whenIdle, err := q.ListWhenIdleImageInstances(ctx, sqlc.ListWhenIdleImageInstancesParams{AfterID: "", MaxRows: 200})
			if err != nil {
				return err
			}
			orig.HasWhenIdleImages = len(whenIdle) > 0

			rollingBack, err := q.ListRollingBackRuntimeRollouts(ctx)
			if err != nil {
				return err
			}
			orig.HasRollingBack = len(rollingBack) > 0

			_, err = q.GetOpenRuntimeRollout(ctx)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			orig.HasOpenRollout = err == nil
			return nil
		})
		if err != nil {
			t.Fatalf("%s: original 6 queries: %v", label, err)
		}
		if got != orig {
			t.Fatalf("%s: discovery=%+v diverged from original 6 queries=%+v", label, got, orig)
		}
		if got != want {
			t.Fatalf("%s: discovery=%+v, want %+v", label, got, want)
		}
	}

	assertParity("empty-db", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	tenantA, _, userA := seed(t, s)
	projA := ids.New(ids.Project)
	rtvPublished := ids.New(ids.RuntimeVersion)
	rtvBlocked := ids.New(ids.RuntimeVersion)
	imgID := ids.New(ids.CustomImage)
	instBlocked := ids.New(ids.Instance)
	instCancelled := ids.New(ids.Instance)
	instWhenIdle := ids.New(ids.Instance)
	rolloutCancelled := ids.New(ids.RuntimeRollout)
	rolloutRollingBack := ids.New(ids.RuntimeRollout)
	rolloutOpen := ids.New(ids.RuntimeRollout)
	opActive := ids.New(ids.Operation)

	execSQL := func(stmt string, args ...any) {
		t.Helper()
		if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt, args...)
			return err
		}); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}

	execSQL(`INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'RolloutP', 'rollout-p')`, projA, tenantA)
	execSQL(`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default, metadata_revision) VALUES
		($1, '1.0.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000011', '1.0.0', 'published', true, 1),
		($2, '0.9.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000012', '0.9.0', 'blocked', false, 1)`,
		rtvPublished, rtvBlocked)
	execSQL(`INSERT INTO custom_images (id, tenant_id, key, name) VALUES ($1, $2, 'ci-disc', 'CI Discovery')`, imgID, tenantA)
	execSQL(`INSERT INTO custom_image_revisions (tenant_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status)
		VALUES ($1, $2, 1, '{}'::jsonb, repeat('b', 64), 'FROM scratch', 'not_required')`, tenantA, imgID)

	execSQL(`INSERT INTO agent_instances
		(id, tenant_id, project_id, owner_id, name, state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
		VALUES ($1, $2, $3, $4, 'blocked-purged', 'purged', 'standard', 1000, 1024, 10000, $5, 'img')`,
		instBlocked, tenantA, projA, userA, rtvBlocked)
	assertParity("blocked-purged-excluded", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`UPDATE agent_instances SET state = 'stopped' WHERE id = $1`, instBlocked)
	assertParity("blocked-stopped-included", sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasBlocked: true})

	execSQL(`UPDATE agent_instances SET state = 'purged' WHERE id = $1`, instBlocked)
	assertParity("blocked-cleared", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, status, created_by, metadata_revision)
		VALUES ($1, $2, 'when_idle', 100, 20, 'cancelled', $3, 1)`,
		rolloutCancelled, rtvPublished, userA)
	execSQL(`INSERT INTO agent_instances
		(id, tenant_id, project_id, owner_id, name, state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, pending_runtime_version_id, last_runtime_rollout_id, runtime_version_mutation_seq)
		VALUES ($1, $2, $3, $4, 'cancelled-inst', 'running', 'standard', 1000, 1024, 10000, $5, 'img', $6, $7, 3)`,
		instCancelled, tenantA, projA, userA, rtvPublished, rtvPublished, rolloutCancelled)
	execSQL(`INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, applied_mutation_seq)
		VALUES ($1, $2, $3, 'pending', 3)`, tenantA, rolloutCancelled, instCancelled)
	assertParity("cancelled-pending-clean-excluded", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`UPDATE runtime_rollout_instances SET status = 'upgrading' WHERE rollout_id = $1 AND instance_id = $2`, rolloutCancelled, instCancelled)
	execSQL(`INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type)
		VALUES ($1, $2, $3, $4, 'restart', 'running', 'system')`, opActive, tenantA, projA, instCancelled)
	assertParity("cancelled-upgrading-with-active-op-excluded", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`UPDATE operations SET status = 'succeeded' WHERE id = $1`, opActive)
	assertParity("cancelled-upgrading-without-active-op-included", sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasCancelled: true})

	execSQL(`UPDATE runtime_rollout_instances SET status = 'waiting_image', applied_mutation_seq = 2 WHERE rollout_id = $1 AND instance_id = $2`, rolloutCancelled, instCancelled)
	assertParity("cancelled-waiting-image-seq-drift-included", sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasCancelled: true})

	execSQL(`UPDATE runtime_rollout_instances SET status = 'failed', applied_mutation_seq = 3 WHERE rollout_id = $1 AND instance_id = $2`, rolloutCancelled, instCancelled)
	execSQL(`UPDATE agent_instances SET runtime_version_id = $1, pending_runtime_version_id = $2, custom_image_id = $3 WHERE id = $4`,
		rtvBlocked, rtvPublished, imgID, instCancelled)
	assertParity("cancelled-failed-custom-image-included", sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasBlocked: true, HasCancelled: true})

	execSQL(`UPDATE agent_instances SET runtime_version_id = $1, custom_image_id = NULL WHERE id = $2`, rtvPublished, instCancelled)
	execSQL(`UPDATE runtime_rollout_instances SET status = 'applied' WHERE rollout_id = $1 AND instance_id = $2`, rolloutCancelled, instCancelled)
	assertParity("cancelled-cleared", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref)
		VALUES ('cib_manual_fail', $1, $2, 1, $3, 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000011', 'linux/amd64', 'manual', 'failed', '')`,
		tenantA, imgID, rtvPublished)
	assertParity("manual-failed-build-excluded", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref)
		VALUES ('cib_auto_fail', $1, $2, 1, $3, 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000011', 'linux/amd64', 'runtime_published', 'failed', '')`,
		tenantA, imgID, rtvPublished)
	assertParity("auto-failed-build-included", sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasFailedAutoBuilds: true})

	execSQL(`UPDATE custom_image_builds SET failure_notified_at = now() WHERE id = 'cib_auto_fail'`)
	assertParity("notified-auto-failed-build-excluded", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`INSERT INTO agent_instances
		(id, tenant_id, project_id, owner_id, name, state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, pending_image)
		VALUES ($1, $2, $3, $4, 'when-idle-inst', 'stopped', 'standard', 1000, 1024, 10000, $5, 'img', '{"when_idle": true}'::jsonb)`,
		instWhenIdle, tenantA, projA, userA, rtvPublished)
	assertParity("when-idle-stopped-excluded", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`UPDATE agent_instances SET state = 'running', pending_image = '{"when_idle": false}'::jsonb WHERE id = $1`, instWhenIdle)
	assertParity("when-idle-false-excluded", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`UPDATE agent_instances SET pending_image = '{"when_idle": true}'::jsonb WHERE id = $1`, instWhenIdle)
	assertParity("when-idle-running-included", sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasWhenIdleImages: true})

	execSQL(`UPDATE agent_instances SET pending_image = NULL WHERE id = $1`, instWhenIdle)
	assertParity("when-idle-cleared", sqlc.GetRuntimeRolloutSweepDiscoveryRow{})

	execSQL(`INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, status, rollback_status, created_by, metadata_revision)
		VALUES ($1, $2, 'when_idle', 100, 20, 'cancelled', 'rolling_back', $3, 1)`,
		rolloutRollingBack, rtvPublished, userA)
	assertParity("rolling-back-included", sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasRollingBack: true})

	execSQL(`INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, status, created_by, metadata_revision)
		VALUES ($1, $2, 'when_idle', 100, 20, 'paused', $3, 1)`,
		rolloutOpen, rtvPublished, userA)
	assertParity("rolling-back-and-open-included", sqlc.GetRuntimeRolloutSweepDiscoveryRow{HasRollingBack: true, HasOpenRollout: true})

	execSQL(`UPDATE agent_instances SET state = 'running' WHERE id = $1`, instBlocked)
	execSQL(`UPDATE runtime_rollout_instances SET status = 'upgrading' WHERE rollout_id = $1 AND instance_id = $2`, rolloutCancelled, instCancelled)
	execSQL(`UPDATE custom_image_builds SET failure_notified_at = NULL WHERE id = 'cib_auto_fail'`)
	execSQL(`UPDATE agent_instances SET pending_image = '{"when_idle": true}'::jsonb WHERE id = $1`, instWhenIdle)
	assertParity("all-six-true", sqlc.GetRuntimeRolloutSweepDiscoveryRow{
		HasBlocked:          true,
		HasCancelled:        true,
		HasFailedAutoBuilds: true,
		HasWhenIdleImages:   true,
		HasRollingBack:      true,
		HasOpenRollout:      true,
	})

	for _, sc := range []struct {
		name  string
		scope Scope
	}{
		{name: "tenant-scope", scope: Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}},
		{name: "empty-scope", scope: Scope{ReadOnly: true}},
	} {
		var row sqlc.GetRuntimeRolloutSweepDiscoveryRow
		err := s.WithScopeReadBatch(ctx, sc.scope, func(q *sqlc.Queries) error {
			var err error
			row, err = q.GetRuntimeRolloutSweepDiscovery(ctx)
			return err
		})
		if err != nil {
			t.Fatalf("%s: GetRuntimeRolloutSweepDiscovery: %v", sc.name, err)
		}
		if row != (sqlc.GetRuntimeRolloutSweepDiscoveryRow{}) {
			t.Fatalf("%s: expected all-false outside platform scope, got %+v", sc.name, row)
		}
	}
}
