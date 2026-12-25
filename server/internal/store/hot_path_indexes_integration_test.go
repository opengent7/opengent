//go:build integration

package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestHotPathAdditiveIndexesExist(t *testing.T) {
	s, _ := startPostgres(t)
	ctx := context.Background()

	wantIndexes := []string{
		"custom_image_builds_failed_finished",
		"agent_instances_deleting_state_changed",
		"agent_instances_archived_expiry",
		"agent_instances_purged_archive_snapshot",
		"agent_instances_idle_candidates",
		"agent_instances_when_idle_image",
		"agent_instances_tenant_active_usage",
		"runtime_verifications_tenant_instance",
		"audit_logs_tenant_action_created",
		"audit_logs_tenant_result_created",
		"notifications_user_unread_created",
		"snapshots_tenant_instance_available_completed",
		"auth_sessions_active_family_user",
		"auth_sessions_active_user_created",
		"memberships_tenant_created_user",
		"projects_tenant_created_id",
		"project_members_tenant_project_created_user",
		"users_human_created_id",
		"tenants_non_system_created_id",
		"operations_platform_wake_daily",
		"break_glass_grants_active_expires",
		"break_glass_grants_pending_deadline",
		"mcp_proxy_requests_occurred_at",
		"alert_deliveries_created_at",
		"http_idempotency_records_tenant_user_expires",
		"eval_trials_target_tenant",
		"target_pool_grants_target_id",
		"target_project_assignments_project_id",
		"capability_drain_holders_instance_id",
	}

	rows, err := s.Pool().Query(ctx, `SELECT indexname FROM pg_indexes WHERE schemaname = 'public'`)
	if err != nil {
		t.Fatalf("query pg_indexes: %v", err)
	}
	defer rows.Close()
	got := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, want := range wantIndexes {
		if !got[want] {
			t.Errorf("missing expected additive index %q", want)
		}
	}
}

func TestPlatformOverviewAndHotPathQuerySemantics(t *testing.T) {
	s, _ := startPostgres(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	if err := s.WithScope(ctx, Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		c, err := q.PlatformOverviewCounts(ctx)
		if err != nil {
			return err
		}
		if c.TenantsTotal != 0 || c.ProjectsTotal != 0 || c.UsersTotal != 0 || c.SignupRequestsPending != 0 {
			t.Fatalf("expected all-zero overview counts on empty DB, got %+v", c)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	tenantA, tenantB, userA := seed(t, s)
	userDisabled := ids.New(ids.User)
	userSA := "sa_" + ids.New(ids.User)[4:]
	projActive := ids.New(ids.Project)
	projArchived := ids.New(ids.Project)
	rtvID := ids.New(ids.RuntimeVersion)
	imgID := ids.New(ids.CustomImage)
	instIdle := ids.New(ids.Instance)
	instRecentActive := ids.New(ids.Instance)
	instKeepAwake := ids.New(ids.Instance)
	instPurged := ids.New(ids.Instance)
	instRV := ids.New(ids.Instance)

	err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE tenants SET status = 'suspended' WHERE id = $1`, tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, status, kind) VALUES ($1, 'dis@example.com', 'Dis', 'disabled', 'human'), ($2, 'sa@example.com', 'SA', 'active', 'service_account')`,
			userDisabled, userSA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1, $2, 'Active', 'active-p', 'active'), ($3, $2, 'Archived', 'archived-p', 'archived')`,
			projActive, tenantA, projArchived); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO signup_requests (id, email, name, password_hash, tenant_name, tenant_slug, token_hash, status, expires_at) VALUES ('sgr_1', 's1@example.com', 'S1', 'h', 'T1', 't-s1', 'th1', 'pending_approval', $1), ('sgr_2', 's2@example.com', 'S2', 'h', 'T2', 't-s2', 'th2', 'approved', $1)`,
			now.Add(time.Hour)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default) VALUES ($1, '1.0.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001', '1.0.0', 'published', true)`, rtvID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_images (id, tenant_id, key, name) VALUES ($1, $2, 'ci-1', 'CI 1')`, imgID, tenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_revisions (tenant_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status) VALUES ($1, $2, 1, '{}'::jsonb, repeat('a', 64), 'FROM scratch', 'not_required')`, tenantA, imgID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref, finished_at) VALUES
			('cib_1', $1, $2, 1, $3, 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001', 'linux/amd64', 'manual', 'building', '', NULL),
			('cib_2', $1, $2, 1, $3, 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001', 'linux/amd64', 'manual', 'failed', '', $4),
			('cib_3', $1, $2, 1, $3, 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001', 'linux/amd64', 'manual', 'rejected', '', $5),
			('cib_4', $1, $2, 1, $3, 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001', 'linux/amd64', 'manual', 'succeeded', 'ghcr.io/opengent/c@sha256:0000000000000000000000000000000000000000000000000000000000000002', $4)`,
			tenantA, imgID, rtvID, now.Add(-2*time.Hour), now.Add(-48*time.Hour)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, data_class, state_changed_at, last_active_at, keep_awake_until) VALUES
			($1, $6, $7, $8, 'idle', 'running', 'standard', 2000, 4096, 10000, $9, 'img', 'durable', $10, NULL, NULL),
			($2, $6, $7, $8, 'active', 'running', 'standard', 1000, 2048, 10000, $9, 'img', 'durable', $10, $11, NULL),
			($3, $6, $7, $8, 'awake', 'running', 'standard', 1000, 2048, 10000, $9, 'img', 'durable', $10, NULL, $12),
			($4, $6, $7, $8, 'purged', 'purged', 'standard', 9000, 9999, 99999, $9, 'img', 'durable', $10, NULL, NULL),
			($5, $6, $7, $8, 'rv', 'hibernated', 'standard', 500, 1024, 5000, $9, 'img', 'durable', $10, NULL, NULL)`,
			instIdle, instRecentActive, instKeepAwake, instPurged, instRV,
			tenantA, projActive, userA, rtvID,
			now.Add(-4*time.Hour), now.Add(-10*time.Minute), now.Add(time.Hour)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_verifications (id, runtime_version_id, status, instance_id, tenant_id, created_by) VALUES ('rvf_1', $1, 'passed', $2, $3, $4)`,
			rtvID, instRV, tenantA, userA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO http_idempotency_records (tenant_id, user_id, idempotency_key, request_fingerprint, authorization_fingerprint, status, expires_at) VALUES
			($1, $2, 'k_exp_1', 'fp1', 'af1', 'completed', $3),
			($1, $2, 'k_exp_2', 'fp2', 'af2', 'completed', $3),
			($1, $2, 'k_live',  'fp3', 'af3', 'completed', $4)`,
			tenantA, userA, now.Add(-time.Minute), now.Add(time.Hour)); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed fixtures: %v", err)
	}

	err = s.WithScopeTx(ctx, Scope{Platform: true, UserID: userA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var (
			counts sqlc.PlatformOverviewCountsRow
			states []sqlc.PlatformCountInstancesByStateRow
			builds sqlc.PlatformImageBuildSummaryRow
			top    []sqlc.PlatformTopTenantsRow
		)
		if err := Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				var err error
				counts, err = bq.PlatformOverviewCounts(ctx)
				return err
			},
			func(bq *sqlc.Queries) error {
				var err error
				states, err = bq.PlatformCountInstancesByState(ctx)
				return err
			},
			func(bq *sqlc.Queries) error {
				var err error
				builds, err = bq.PlatformImageBuildSummary(ctx, pgtype.Timestamptz{Time: now.Add(-24 * time.Hour), Valid: true})
				return err
			},
			func(bq *sqlc.Queries) error {
				var err error
				top, err = bq.PlatformTopTenants(ctx, sqlc.PlatformTopTenantsParams{
					RunningStates: domain.RunningStates(),
					LimitCount:    6,
				})
				return err
			},
		); err != nil {
			return err
		}

		if counts.TenantsTotal != 2 || counts.TenantsActive != 1 || counts.TenantsSuspended != 1 ||
			counts.SignupRequestsPending != 1 || counts.ProjectsTotal != 4 || counts.ProjectsActive != 3 ||
			counts.UsersTotal != 2 || counts.UsersActive != 1 {
			t.Fatalf("unexpected PlatformOverviewCounts: %+v", counts)
		}
		if builds.Active != 1 || builds.Failed24h != 1 {
			t.Fatalf("unexpected PlatformImageBuildSummary: %+v", builds)
		}
		byState := map[string]sqlc.PlatformCountInstancesByStateRow{}
		for _, r := range states {
			byState[r.State] = r
		}
		if byState["running"].Count != 3 || byState["running"].CpuMillis != 4000 || byState["running"].MemoryBytes != 8192 {
			t.Fatalf("unexpected running state stats: %+v", byState["running"])
		}
		if _, hasPurged := byState["purged"]; hasPurged {
			t.Fatalf("purged instances must be excluded from PlatformCountInstancesByState")
		}
		if len(top) != 2 || top[0].ID != tenantA || top[0].ProjectsCount != 3 || top[0].InstancesTotal != 4 || top[0].RunningInstances != 3 {
			t.Fatalf("unexpected PlatformTopTenants: %+v", top)
		}

		idle, err := q.ListIdleCandidates(ctx, sqlc.ListIdleCandidatesParams{
			Cutoff:  pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
			MaxRows: 50,
		})
		if err != nil {
			return err
		}
		if len(idle) != 1 || idle[0].ID != instIdle {
			t.Fatalf("ListIdleCandidates = %v, want only [%s]", idle, instIdle)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("platform verification tx: %v", err)
	}

	err = s.WithScope(ctx, Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}, func(q *sqlc.Queries) error {
		u, err := q.InstanceUsage(ctx, sqlc.InstanceUsageParams{
			TenantID:      tenantA,
			ProjectID:     projActive,
			OwnerID:       userA,
			CountedStates: domain.CountedStates(),
			RunningStates: domain.RunningStates(),
		})
		if err != nil {
			return err
		}
		if u.TenantInstances != 3 || u.TenantRunning != 3 || u.TenantCpuMillis != 4000 || u.TenantMemoryBytes != 8192 {
			t.Fatalf("unexpected InstanceUsage: %+v", u)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("InstanceUsage tx: %v", err)
	}

	err = s.WithScope(ctx, Scope{TenantID: tenantA, UserID: userA}, func(q *sqlc.Queries) error {
		if err := q.DeleteExpiredHTTPIdempotency(ctx, sqlc.DeleteExpiredHTTPIdempotencyParams{
			TenantID: tenantA, UserID: userA, IdempotencyKey: "k_exp_1",
			Now: pgtype.Timestamptz{Time: now, Valid: true},
		}); err != nil {
			return err
		}
		if _, err := q.GetHTTPIdempotency(ctx, sqlc.GetHTTPIdempotencyParams{
			TenantID: tenantA, UserID: userA, IdempotencyKey: "k_exp_1",
		}); err == nil {
			t.Fatal("expected k_exp_1 to be deleted")
		}
		if _, err := q.GetHTTPIdempotency(ctx, sqlc.GetHTTPIdempotencyParams{
			TenantID: tenantA, UserID: userA, IdempotencyKey: "k_exp_2",
		}); err != nil {
			t.Fatalf("expected unrelated expired k_exp_2 to remain untouched: %v", err)
		}
		if _, err := q.GetHTTPIdempotency(ctx, sqlc.GetHTTPIdempotencyParams{
			TenantID: tenantA, UserID: userA, IdempotencyKey: "k_live",
		}); err != nil {
			t.Fatalf("expected live key to remain untouched: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("idempotency scope tx: %v", err)
	}
}
