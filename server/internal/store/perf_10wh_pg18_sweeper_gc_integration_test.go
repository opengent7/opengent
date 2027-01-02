//go:build integration

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var perf10WHPG18SweeperGCIndexNames = []string{
	"custom_image_builds_tenant_image_ref",
	"agent_instances_tenant_custom_build_live",
	"agent_instances_tenant_pending_build_live",
	"agent_instances_tenant_sandbox_image_live",
}

func TestPerf10WHPG18SweeperGCIndexesExist(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()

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
	for _, want := range perf10WHPG18SweeperGCIndexNames {
		if !got[want] {
			t.Errorf("missing expected sweeper/gc index %q", want)
		}
	}
}

func TestPerf10WHPG18SweeperGCQueryParity(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, userA := seed(t, s)
	userB := ids.New(ids.User)
	projA1 := ids.New(ids.Project)
	projA2 := ids.New(ids.Project)
	projA3 := ids.New(ids.Project)
	projA4 := ids.New(ids.Project)
	projB1 := ids.New(ids.Project)
	rtv1 := ids.New(ids.RuntimeVersion)
	tgtDocker := ids.New(ids.Target)
	tgtSandboxA := ids.New(ids.Target)
	tgtSandboxB := ids.New(ids.Target)
	imgA1 := ids.New(ids.CustomImage)
	imgA2 := ids.New(ids.CustomImage)
	imgB1 := ids.New(ids.CustomImage)
	now := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	dig1 := "ghcr.io/opengent/ci@sha256:1000000000000000000000000000000000000000000000000000000000000001"
	dig2 := "ghcr.io/opengent/ci@sha256:1000000000000000000000000000000000000000000000000000000000000002"
	dig3 := "ghcr.io/opengent/ci@sha256:1000000000000000000000000000000000000000000000000000000000000003"
	dig4 := "ghcr.io/opengent/ci@sha256:1000000000000000000000000000000000000000000000000000000000000004"
	dig5 := "ghcr.io/opengent/ci@sha256:1000000000000000000000000000000000000000000000000000000000000005"
	dig6 := "ghcr.io/opengent/ci@sha256:1000000000000000000000000000000000000000000000000000000000000006"
	baseRef := "ghcr.io/opengent/rt@sha256:2000000000000000000000000000000000000000000000000000000000000001"

	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO users (id, email, name, status, kind) VALUES ($1, 'ub@example.com', 'User B', 'active', 'human')`, []any{userB}},
			{
				`INSERT INTO projects (id, tenant_id, name, slug) VALUES
				($1, $6, 'PA1', 'pa1'), ($2, $6, 'PA2', 'pa2'), ($3, $6, 'PA3', 'pa3'), ($4, $6, 'PA4', 'pa4'), ($5, $7, 'PB1', 'pb1')`,
				[]any{projA1, projA2, projA3, projA4, projB1, tenantA, tenantB},
			},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default) VALUES ($1, '1.0.0', $2, '1.0.0', 'published', true)`, []any{rtv1, baseRef}},
			{
				`INSERT INTO execution_targets (id, tenant_id, name, type, role, access_mode) VALUES
				($1, $4, 'docker-a', 'docker', 'instances', 'agent'),
				($2, $4, 'sb-a', 'sandbox', 'instances', 'agent'),
				($3, $5, 'sb-b', 'sandbox', 'instances', 'agent')`,
				[]any{tgtDocker, tgtSandboxA, tgtSandboxB, tenantA, tenantB},
			},
			{
				`INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, max_concurrency, healthy) VALUES
				($1, $3, 'e2b', 'self-hosted', 'http://sb-a.local', 10, true),
				($2, $4, 'e2b', 'self-hosted', 'http://sb-b.local', 10, true)`,
				[]any{tgtSandboxA, tgtSandboxB, tenantA, tenantB},
			},
			{
				`INSERT INTO custom_images (id, tenant_id, key, name) VALUES
				($1, $4, 'img-a1', 'Img A1'), ($2, $4, 'img-a2', 'Img A2'), ($3, $5, 'img-b1', 'Img B1')`,
				[]any{imgA1, imgA2, imgB1, tenantA, tenantB},
			},
			{
				`INSERT INTO custom_image_revisions (tenant_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status) VALUES
				($1, $3, 1, '{}'::jsonb, repeat('a', 64), 'FROM scratch', 'not_required'),
				($1, $4, 1, '{}'::jsonb, repeat('b', 64), 'FROM scratch', 'not_required'),
				($2, $5, 1, '{}'::jsonb, repeat('c', 64), 'FROM scratch', 'not_required')`,
				[]any{tenantA, tenantB, imgA1, imgA2, imgB1},
			},
		} {
			if _, err := tx.Exec(ctx, stmt.sql, stmt.args...); err != nil {
				return fmt.Errorf("seed %s: %w", stmt.sql, err)
			}
		}

		for _, b := range []struct {
			id, tid, img, status, ref string
			unreferenced              any
		}{
			{"cib_live_direct", tenantA, imgA1, "failed", dig1, now.Add(-48 * time.Hour)},
			{"cib_live_pending", tenantA, imgA1, "failed", dig2, now.Add(-48 * time.Hour)},
			{"cib_live_sandbox", tenantA, imgA1, "failed", dig3, now.Add(-48 * time.Hour)},
			{"cib_purged_only", tenantA, imgA1, "failed", dig4, now.Add(-48 * time.Hour)},
			{"cib_pruned_only", tenantA, imgA2, "pruned", dig5, now.Add(-72 * time.Hour)},
			{"cib_mixed_pruned", tenantA, imgA2, "pruned", dig6, now.Add(-72 * time.Hour)},
			{"cib_mixed_live", tenantA, imgA2, "succeeded", dig6, nil},
			{"cib_b_live_same_dig5", tenantB, imgB1, "succeeded", dig5, nil},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
				(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref, unreferenced_since, created_at, finished_at)
				VALUES ($1, $2, $3, 1, $4, $5, 'linux/amd64', 'manual', $6, $7, $8, $9, $9)`,
				b.id, b.tid, b.img, rtv1, baseRef, b.status, b.ref, b.unreferenced, now.Add(-96*time.Hour)); err != nil {
				return fmt.Errorf("seed build %s: %w", b.id, err)
			}
		}

		for _, tpl := range []struct {
			tgt, tid, name, img string
		}{
			{tgtSandboxA, tenantA, "tpl-pruned-a", dig5},
			{tgtSandboxA, tenantA, "tpl-mixed-a", dig6},
			{tgtSandboxA, tenantA, "tpl-base-a", baseRef},
			{tgtSandboxB, tenantB, "tpl-live-b", dig5},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO sandbox_templates
				(target_id, tenant_id, name, image, cpu_count, memory_mb, status, updated_at)
				VALUES ($1, $2, $3, $4, 2, 2048, 'ready', $5)`,
				tpl.tgt, tpl.tid, tpl.name, tpl.img, now.Add(-2*time.Hour)); err != nil {
				return fmt.Errorf("seed tpl %s: %w", tpl.name, err)
			}
		}

		for _, inst := range []struct {
			id, tid, proj, state        string
			cibID, pending, sbImg, sbRV any
		}{
			{"ins_rv_running", tenantA, projA1, "running", nil, nil, nil, nil},
			{"ins_rv_passed_live", tenantA, projA1, "stopped", nil, nil, nil, nil},
			{"ins_rv_passed_purged", tenantA, projA1, "purged", nil, nil, nil, nil},
			{"ins_gc_direct", tenantA, projA1, "running", "cib_live_direct", nil, nil, nil},
			{"ins_gc_pending", tenantA, projA1, "stopped", nil, `{"custom_image_build_id":"cib_live_pending"}`, nil, nil},
			{"ins_gc_sandbox", tenantA, projA1, "hibernated", nil, nil, dig3, rtv1},
			{"ins_gc_purged_all", tenantA, projA1, "purged", "cib_purged_only", `{"custom_image_build_id":"cib_purged_only"}`, dig4, rtv1},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, custom_image_build_id, pending_image, sandbox_image, sandbox_runtime_version_id)
				VALUES ($1, $2, $3, $4, $1, $5, $6, 'standard', 1000, 1073741824, 10737418240, $7, $8, $9, $10::jsonb, $11, $12)`,
				inst.id, inst.tid, inst.proj, userA, inst.state, tgtDocker, rtv1, baseRef, inst.cibID, inst.pending, inst.sbImg, inst.sbRV); err != nil {
				return fmt.Errorf("seed instance %s: %w", inst.id, err)
			}
		}

		for _, rv := range []struct {
			id, status string
			instID     any
			cibID      any
		}{
			{"rv_01_pending_nil", "pending", nil, "cib_live_direct"},
			{"rv_02_running_live", "running", "ins_rv_running", nil},
			{"rv_03_passed_live", "passed", "ins_rv_passed_live", nil},
			{"rv_04_failed_live", "failed", "ins_rv_passed_live", nil},
			{"rv_05_passed_purged", "passed", "ins_rv_passed_purged", nil},
			{"rv_06_failed_nil", "failed", nil, nil},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_verifications
				(id, runtime_version_id, status, instance_id, tenant_id, created_by, custom_image_build_id)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				rv.id, rtv1, rv.status, rv.instID, tenantA, userA, rv.cibID); err != nil {
				return fmt.Errorf("seed rv %s: %w", rv.id, err)
			}
		}

		if _, err := tx.Exec(ctx, `INSERT INTO project_llm_budgets (project_id, tenant_id, budget_usd_daily, budget_usd_monthly, budget_tokens_daily) VALUES
			($1, $4, NULL, NULL, NULL),
			($2, $4, 10.0000, NULL, 50000),
			($3, $4, 10.0000, 100.0000, 50000)`,
			projA2, projA3, projA4, tenantA); err != nil {
			return fmt.Errorf("seed project budgets: %w", err)
		}

		for _, ev := range []struct {
			id, proj string
			cost     float64
			inTok    int64
			at       time.Time
		}{
			{"ev_p2_old", projA2, 5.0, 1000, monthStart.Add(24 * time.Hour)},
			{"ev_p2_day", projA2, 2.0, 500, dayStart.Add(2 * time.Hour)},
			{"ev_p3_old", projA3, 7.5, 2000, monthStart.Add(24 * time.Hour)},
			{"ev_p3_day1", projA3, 1.25, 300, dayStart.Add(1 * time.Hour)},
			{"ev_p3_day_after_cutoff", projA3, 9.0, 900, dayStart.Add(13 * time.Hour)},
			{"ev_p4_old", projA4, 20.0, 4000, monthStart.Add(24 * time.Hour)},
			{"ev_p4_day", projA4, 3.5, 600, dayStart.Add(3 * time.Hour)},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO llm_usage_events (
				event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
				target_scope, requested_model, served_model, input_tokens, output_tokens, usage_status, status,
				error_class, method, protocol_path, status_code, latency_ms, bytes_in, bytes_out,
				client_aborted, cost_amount, cost_currency, cost_status, cost_source, occurred_at
			) VALUES (
				$1, 'request_terminal', 'rq_' || $1, $2, $3, $4, 'ins_1', 'instance',
				'tenant', 'gpt-5', 'gpt-5', $5, 0, 'complete', 'succeeded',
				'none', 'POST', 'responses', 200, 100, 10, 20,
				false, $6, 'USD', 'estimated', 'catalog', $7
			)`, ev.id, tenantA, ev.proj, userA, ev.inTok, ev.cost, ev.at); err != nil {
				return fmt.Errorf("seed llm_usage_events %s: %w", ev.id, err)
			}
		}

		for i, ur := range []struct {
			proj, user, inst, tgt, scope, cls, metric string
			val                                       float64
		}{
			{projA1, userA, "Key_Z", tgtDocker, "tenant", "small", "instance_running_seconds", 100},
			{projA1, userA, "Key_Z", tgtDocker, "tenant", "small", "vcpu_seconds", 200},
			{projA1, userA, "key_a", tgtDocker, "tenant", "small", "instance_running_seconds", 100},
			{projA1, userB, "Key_A", tgtDocker, "platform", "large", "instance_running_seconds", 100},
			{projA2, userB, "key_b", tgtSandboxA, "tenant", "medium", "instance_running_seconds", 250},
			{projA2, userB, "key_b", tgtSandboxA, "tenant", "medium", "wake_count", 3},
			{projA2, userA, "cib_live_direct", tgtDocker, "tenant", "small", "image_build_seconds", 45},
			{projA2, userA, imgA1, tgtDocker, "tenant", "small", "image_storage_gib_hours", 12.5},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO usage_records
				(id, tenant_id, project_id, user_id, instance_id, target_id, target_scope, instance_class, sandbox_level, metric, value, period_start, period_end)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'container', $9, $10, $11, $12)`,
				fmt.Sprintf("ur_%02d", i), tenantA, ur.proj, ur.user, ur.inst, ur.tgt, ur.scope, ur.cls, ur.metric, ur.val,
				dayStart.Add(time.Duration(i)*time.Minute), dayStart.Add(time.Duration(i)*time.Minute+time.Hour)); err != nil {
				return fmt.Errorf("seed usage_records %d: %w", i, err)
			}
		}

		for i, lh := range []struct {
			proj, user, inst, prov, model, served, rg, cur, status string
			reqs                                                   int64
			cost                                                   string
			at                                                     time.Time
		}{
			{projA1, userA, "ins_1", "prv_1", "gpt-5", "gpt-5-a", "rg_1", "USD", "estimated", 5, "1.25", dayStart.Add(1 * time.Hour)},
			{projA1, userA, "ins_1", "prv_1", "gpt-5", "gpt-5-b", "rg_1", "EUR", "estimated", 2, "0.50", dayStart.Add(2 * time.Hour)},
			{projA1, userB, "ins_2", "prv_2", "claude-4", "claude-4-s", "rg_2", "", "subscription", 4, "0", dayStart.Add(3 * time.Hour)},
			{projA2, userB, "ins_3", "prv_2", "claude-4", "claude-4-s", "rg_2", "", "unpriced", 3, "0", dayStart.Add(4 * time.Hour)},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO llm_usage_hourly (
				id, tenant_id, user_id, project_id, instance_id, provider_id, model, served_model, route_group_id,
				cost_currency, cost_status, target_scope, period_start, request_count, failed_count, denied_count,
				aborted_count, latency_ms, bytes_in, bytes_out, usage_reported_count, input_tokens, output_tokens,
				cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens, web_search_requests,
				cost_amount, attempt_count
			) VALUES (
				$1, $2, $3, $4, $5, $6, $7, $8, $9,
				NULLIF($10, ''), $11, 'tenant', $12, $13, 0, 0,
				0, 100, 10, 20, $13, 500, 200,
				0, 0, 0, 0, 1,
				$14::numeric, $13
			)`, fmt.Sprintf("luh_%02d", i), tenantA, lh.user, lh.proj, lh.inst, lh.prov, lh.model, lh.served, lh.rg,
				lh.cur, lh.status, lh.at, lh.reqs, lh.cost); err != nil {
				return fmt.Errorf("seed llm_usage_hourly %d: %w", i, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed parity fixtures: %v", err)
	}

	t.Run("ListUnfinishedRuntimeVerifications", func(t *testing.T) {
		if err := s.WithScopeTx(ctx, Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			var gotIDs []string
			afterID := ""
			for {
				page, err := q.ListUnfinishedRuntimeVerifications(ctx, sqlc.ListUnfinishedRuntimeVerificationsParams{
					AfterID: afterID,
					MaxRows: 2,
				})
				if err != nil {
					return err
				}
				for _, r := range page {
					gotIDs = append(gotIDs, r.ID)
				}
				if len(page) < 2 {
					break
				}
				afterID = page[len(page)-1].ID
			}
			want := []string{"rv_01_pending_nil", "rv_02_running_live", "rv_03_passed_live", "rv_04_failed_live"}
			if !slices.Equal(gotIDs, want) {
				t.Fatalf("ListUnfinishedRuntimeVerifications got=%v want=%v", gotIDs, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("PrunedSandboxTemplatesAndCountLiveBuilds", func(t *testing.T) {
		if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			pruned, err := q.ListPrunedSandboxTemplates(ctx, sqlc.ListPrunedSandboxTemplatesParams{
				RetryBefore: pgtype.Timestamptz{Time: now, Valid: true},
				MaxRows:     20,
			})
			if err != nil {
				return err
			}
			if len(pruned) != 1 || pruned[0].Name != "tpl-pruned-a" || pruned[0].TenantID != tenantA {
				t.Fatalf("ListPrunedSandboxTemplates got=%+v, want only tpl-pruned-a", pruned)
			}
			locked, err := q.LockPrunedSandboxTemplate(ctx, sqlc.LockPrunedSandboxTemplateParams{
				TenantID:        pruned[0].TenantID,
				TargetID:        pruned[0].TargetID,
				Name:            pruned[0].Name,
				TemplateVersion: pruned[0].TemplateVersion,
			})
			if err != nil || locked != "tpl-pruned-a" {
				t.Fatalf("LockPrunedSandboxTemplate = (%q, %v), want tpl-pruned-a", locked, err)
			}
			cntLive, err := q.CountLiveBuildsWithImageRef(ctx, sqlc.CountLiveBuildsWithImageRefParams{
				TenantID: tenantA,
				ImageRef: dig6,
				ID:       "cib_mixed_pruned",
			})
			if err != nil || cntLive != 1 {
				t.Fatalf("CountLiveBuildsWithImageRef(dig6) = (%d, %v), want 1", cntLive, err)
			}
			cntPrunedOnly, err := q.CountLiveBuildsWithImageRef(ctx, sqlc.CountLiveBuildsWithImageRefParams{
				TenantID: tenantA,
				ImageRef: dig5,
				ID:       "cib_pruned_only",
			})
			if err != nil || cntPrunedOnly != 0 {
				t.Fatalf("CountLiveBuildsWithImageRef(dig5) = (%d, %v), want 0", cntPrunedOnly, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("SweepImageBuildReferencesAndMarkImageBuildPruned", func(t *testing.T) {
		if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			if _, err := q.SweepImageBuildReferences(ctx, pgtype.Timestamptz{Time: now, Valid: true}); err != nil {
				return err
			}
			for _, retainedID := range []string{"cib_live_direct", "cib_live_pending", "cib_live_sandbox"} {
				var unref pgtype.Timestamptz
				if err := tx.QueryRow(ctx, `SELECT unreferenced_since FROM custom_image_builds WHERE id = $1`, retainedID).Scan(&unref); err != nil {
					return err
				}
				if unref.Valid {
					t.Fatalf("retained build %s still has unreferenced_since=%v", retainedID, unref.Time)
				}
				n, err := q.MarkImageBuildPruned(ctx, sqlc.MarkImageBuildPrunedParams{
					TenantID: tenantA,
					ID:       retainedID,
					Cutoff:   pgtype.Timestamptz{Time: now, Valid: true},
				})
				if err != nil || n != 0 {
					t.Fatalf("MarkImageBuildPruned(%s) = (%d, %v), want (0, nil)", retainedID, n, err)
				}
			}
			var purgedUnref pgtype.Timestamptz
			if err := tx.QueryRow(ctx, `SELECT unreferenced_since FROM custom_image_builds WHERE id = 'cib_purged_only'`).Scan(&purgedUnref); err != nil {
				return err
			}
			if !purgedUnref.Valid {
				t.Fatalf("cib_purged_only should stay unreferenced")
			}
			n, err := q.MarkImageBuildPruned(ctx, sqlc.MarkImageBuildPrunedParams{
				TenantID: tenantA,
				ID:       "cib_purged_only",
				Cutoff:   pgtype.Timestamptz{Time: now, Valid: true},
			})
			if err != nil || n != 1 {
				t.Fatalf("MarkImageBuildPruned(cib_purged_only) = (%d, %v), want (1, nil)", n, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("GetProjectLLMBudgetAndUsage", func(t *testing.T) {
		if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			_, err := q.GetProjectLLMBudgetAndUsage(ctx, sqlc.GetProjectLLMBudgetAndUsageParams{
				DayStart:   pgtype.Timestamptz{Time: dayStart, Valid: true},
				TenantID:   tenantA,
				ProjectID:  projA1,
				MonthStart: pgtype.Timestamptz{Time: monthStart, Valid: true},
				Before:     pgtype.Timestamptz{Time: now, Valid: true},
			})
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("missing budget err = %v, want pgx.ErrNoRows", err)
			}

			rNull, err := q.GetProjectLLMBudgetAndUsage(ctx, sqlc.GetProjectLLMBudgetAndUsageParams{
				DayStart:   pgtype.Timestamptz{Time: dayStart, Valid: true},
				TenantID:   tenantA,
				ProjectID:  projA2,
				MonthStart: pgtype.Timestamptz{Time: monthStart, Valid: true},
				Before:     pgtype.Timestamptz{Time: now, Valid: true},
			})
			if err != nil {
				return err
			}
			if rNull.BudgetUsdDaily.Valid || rNull.BudgetUsdMonthly.Valid || rNull.BudgetTokensDaily.Valid ||
				rNull.UsdDaily != 0 || rNull.UsdMonthly != 0 || rNull.TokensDaily != 0 {
				t.Fatalf("all-null budget row = %+v, want all nil limits and zero usage", rNull)
			}

			rDaily, err := q.GetProjectLLMBudgetAndUsage(ctx, sqlc.GetProjectLLMBudgetAndUsageParams{
				DayStart:   pgtype.Timestamptz{Time: dayStart, Valid: true},
				TenantID:   tenantA,
				ProjectID:  projA3,
				MonthStart: pgtype.Timestamptz{Time: monthStart, Valid: true},
				Before:     pgtype.Timestamptz{Time: now, Valid: true},
			})
			if err != nil {
				return err
			}
			if math.Abs(rDaily.UsdDaily-1.25) > 1e-9 || math.Abs(rDaily.UsdMonthly-1.25) > 1e-9 || rDaily.TokensDaily != 300 {
				t.Fatalf("daily-only budget row = %+v, want daily=1.25 monthly(clamped)=1.25 tokens=300", rDaily)
			}

			rMonthly, err := q.GetProjectLLMBudgetAndUsage(ctx, sqlc.GetProjectLLMBudgetAndUsageParams{
				DayStart:   pgtype.Timestamptz{Time: dayStart, Valid: true},
				TenantID:   tenantA,
				ProjectID:  projA4,
				MonthStart: pgtype.Timestamptz{Time: monthStart, Valid: true},
				Before:     pgtype.Timestamptz{Time: now, Valid: true},
			})
			if err != nil {
				return err
			}
			if math.Abs(rMonthly.UsdDaily-3.5) > 1e-9 || math.Abs(rMonthly.UsdMonthly-23.5) > 1e-9 || rMonthly.TokensDaily != 600 {
				t.Fatalf("monthly budget row = %+v, want daily=3.5 monthly=23.5 tokens=600", rMonthly)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("UsageReportPageParity", func(t *testing.T) {
		since := pgtype.Timestamptz{Time: dayStart, Valid: true}
		until := pgtype.Timestamptz{Time: dayStart.Add(24 * time.Hour), Valid: true}
		if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			for _, groupBy := range []string{"project", "member", "instance", "target", "target_scope", "custom_image", "instance_class"} {
				legacy, err := q.UsageReport(ctx, sqlc.UsageReportParams{
					GroupBy: groupBy, TenantID: tenantA, Since: since, Until: until,
				})
				if err != nil {
					return err
				}
				type rowAgg struct {
					key  string
					run  float64
					vcpu float64
				}
				byKey := map[string]*rowAgg{}
				for _, r := range legacy {
					a, ok := byKey[r.Key]
					if !ok {
						a = &rowAgg{key: r.Key}
						byKey[r.Key] = a
					}
					switch r.Metric {
					case "instance_running_seconds":
						a.run += r.Total
					case "vcpu_seconds":
						a.vcpu += r.Total
					}
				}
				want := make([]rowAgg, 0, len(byKey))
				for _, a := range byKey {
					want = append(want, *a)
				}
				sort.Slice(want, func(i, j int) bool {
					if want[i].run != want[j].run {
						return want[i].run > want[j].run
					}
					return want[i].key < want[j].key
				})

				var got []rowAgg
				var afterKey pgtype.Text
				var afterRun pgtype.Float8
				for {
					page, err := q.UsageReportPage(ctx, sqlc.UsageReportPageParams{
						GroupBy:             groupBy,
						TenantID:            tenantA,
						Since:               since,
						Until:               until,
						AfterKey:            afterKey,
						AfterRunningSeconds: afterRun,
						PageLimit:           pgtype.Int8{Int64: 3, Valid: true},
					})
					if err != nil {
						return err
					}
					if len(page) == 0 || !page[0].HasItem {
						break
					}
					limit := min(len(page), 2)
					for i := range limit {
						got = append(got, rowAgg{key: page[i].Key, run: page[i].InstanceRunningSeconds, vcpu: page[i].VcpuSeconds})
					}
					if len(page) <= 2 {
						break
					}
					afterKey = pgtype.Text{String: page[limit-1].Key, Valid: true}
					afterRun = pgtype.Float8{Float64: page[limit-1].InstanceRunningSeconds, Valid: true}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("UsageReportPage(%s) mismatch:\ngot:  %+v\nwant: %+v", groupBy, got, want)
				}
			}

			sentinel, err := q.UsageReportPage(ctx, sqlc.UsageReportPageParams{
				GroupBy: "instance", TenantID: tenantA, Since: since, Until: until, SkipPage: true,
			})
			if err != nil {
				return err
			}
			if len(sentinel) != 1 || sentinel[0].HasItem || sentinel[0].TotalInstanceRunningSeconds != 550 || sentinel[0].TotalGroups != 6 {
				t.Fatalf("UsageReportPage SkipPage sentinel = %+v, want 1 sentinel row with total=550 groups=6", sentinel)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("LLMUsageReportExportPageParity", func(t *testing.T) {
		since := pgtype.Timestamptz{Time: dayStart, Valid: true}
		until := pgtype.Timestamptz{Time: dayStart.Add(24 * time.Hour), Valid: true}
		if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			for _, groupBy := range []string{"member", "project", "provider", "model", "route_group", "day"} {
				legacy, err := q.LLMUsageReport(ctx, sqlc.LLMUsageReportParams{
					GroupBy: groupBy, Tz: "UTC", TenantID: tenantA, Since: since, Until: until,
				})
				if err != nil {
					return err
				}
				var got []sqlc.LLMUsageReportExportPageRow
				var afterKey pgtype.Text
				var afterReq pgtype.Int8
				for {
					page, err := q.LLMUsageReportExportPage(ctx, sqlc.LLMUsageReportExportPageParams{
						GroupBy:           groupBy,
						Tz:                "UTC",
						TenantID:          tenantA,
						Since:             since,
						Until:             until,
						AfterKey:          afterKey,
						AfterRequestCount: afterReq,
						PageLimit:         2,
					})
					if err != nil {
						return err
					}
					if len(page) == 0 || !page[0].HasItem {
						break
					}
					limit := min(len(page), 1)
					got = append(got, page[:limit]...)
					if len(page) <= 1 {
						break
					}
					afterKey = pgtype.Text{String: page[limit-1].Key, Valid: true}
					afterReq = pgtype.Int8{Int64: page[limit-1].RequestCount, Valid: true}
				}
				legacyKeys := map[string]int64{}
				for _, r := range legacy {
					legacyKeys[r.Key] += r.RequestCount
				}
				if len(got) != len(legacyKeys) {
					t.Fatalf("LLMUsageReportExportPage(%s) len=%d want=%d", groupBy, len(got), len(legacyKeys))
				}
				for _, r := range got {
					if r.RequestCount != legacyKeys[r.Key] {
						t.Fatalf("LLMUsageReportExportPage(%s) key=%s reqs=%d want=%d", groupBy, r.Key, r.RequestCount, legacyKeys[r.Key])
					}
					if !slices.Equal(r.Currencies, []string{"EUR", "USD"}) {
						t.Fatalf("LLMUsageReportExportPage(%s) currencies=%v want [EUR USD]", groupBy, r.Currencies)
					}
				}
				if groupBy == "model" {
					byKey := map[string]sqlc.LLMUsageReportExportPageRow{}
					for _, r := range got {
						byKey[r.Key] = r
					}
					if byKey["gpt-5"].ServedModel != "" {
						t.Fatalf("conflicting served_model for gpt-5 = %q, want empty", byKey["gpt-5"].ServedModel)
					}
					if byKey["claude-4"].ServedModel != "claude-4-s" {
						t.Fatalf("unique served_model for claude-4 = %q, want claude-4-s", byKey["claude-4"].ServedModel)
					}
					var est map[string]string
					if err := json.Unmarshal(byKey["gpt-5"].EstimatedCosts, &est); err != nil {
						return err
					}
					usd, ok := new(big.Rat).SetString(est["USD"])
					if !ok || usd.Cmp(big.NewRat(5, 4)) != 0 {
						t.Fatalf("gpt-5 USD cost = %q, want 1.25", est["USD"])
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPerf10WHPG18SweeperGCExplainBenchmarks(t *testing.T) {
	s, dbURL := startPostgres(t)
	ctx := context.Background()
	tenantA, _, userA := seed(t, s)
	projDaily := ids.New(ids.Project)
	projMonthly := ids.New(ids.Project)
	projAllNull := ids.New(ids.Project)
	projMissing := ids.New(ids.Project)
	rtvID := ids.New(ids.RuntimeVersion)
	tgtDocker := ids.New(ids.Target)
	tgtSandbox := ids.New(ids.Target)
	now := time.Date(2027, 1, 31, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	baseRef := "ghcr.io/opengent/rt@sha256:3000000000000000000000000000000000000000000000000000000000000001"

	adminConn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(func() { _ = adminConn.Close(context.Background()) })

	if _, err := adminConn.Exec(ctx, `SET synchronous_commit = on`); err != nil {
		t.Fatal(err)
	}
	if _, err := adminConn.Exec(ctx, `SELECT set_config('app.platform_scope', 'on', false)`); err != nil {
		t.Fatal(err)
	}

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{
			`INSERT INTO projects (id, tenant_id, name, slug) VALUES
			($1, $5, 'PDaily', 'pdaily'), ($2, $5, 'PMonthly', 'pmonthly'), ($3, $5, 'PNull', 'pnull'), ($4, $5, 'PMiss', 'pmiss')`,
			[]any{projDaily, projMonthly, projAllNull, projMissing, tenantA},
		},
		{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default)
			SELECT
				CASE WHEN g = 1 THEN $1 ELSE 'rtv_s_' || lpad(g::text, 3, '0') END,
				'1.' || g::text || '.0',
				CASE WHEN g = 1 THEN $2 ELSE 'ghcr.io/opengent/rt@sha256:300000000000000000000000000000000000000000000000000000000000' || lpad(g::text, 4, '0') END,
				'1.' || g::text || '.0',
				'published',
				g = 1
			FROM generate_series(1, 20) AS g`, []any{rtvID, baseRef}},
		{
			`INSERT INTO execution_targets (id, tenant_id, name, type, role, access_mode) VALUES
			($1, $3, 'tgt-d', 'docker', 'instances', 'agent'),
			($2, $3, 'tgt-s', 'sandbox', 'instances', 'agent')`,
			[]any{tgtDocker, tgtSandbox, tenantA},
		},
		{
			`INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, max_concurrency, healthy) VALUES
			($1, $2, 'e2b', 'self-hosted', 'http://sb.local', 100, true)`,
			[]any{tgtSandbox, tenantA},
		},
		{`INSERT INTO custom_images (id, tenant_id, key, name) SELECT 'cim_s_' || lpad(g::text, 4, '0'), $1, 'ci-s-' || g::text, 'CI ' || g::text FROM generate_series(1, 200) AS g`, []any{tenantA}},
		{`INSERT INTO custom_image_revisions (tenant_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status) SELECT $1, 'cim_s_' || lpad(g::text, 4, '0'), 1, '{}'::jsonb, repeat('a', 64), 'FROM scratch', 'not_required' FROM generate_series(1, 200) AS g`, []any{tenantA}},
	} {
		if _, err := adminConn.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed metadata (%s): %v", stmt.sql, err)
		}
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO custom_image_builds (
			id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform,
			trigger, status, image_ref, unreferenced_since, created_at, finished_at
		)
		SELECT
			'cib_s_' || lpad(g::text, 6, '0'),
			$1,
			'cim_s_' || lpad(((g % 200) + 1)::text, 4, '0'),
			1,
			CASE WHEN (g % 20) = 0 THEN $2 ELSE 'rtv_s_' || lpad(((g % 20) + 1)::text, 3, '0') END,
			$3,
			'linux/amd64',
			'manual',
			CASE
				WHEN g <= 20 THEN 'pruned'
				WHEN g <= 18000 THEN 'succeeded'
				ELSE 'failed'
			END,
			'ghcr.io/opengent/s@sha256:' || lpad(g::text, 64, '0'),
			CASE WHEN g BETWEEN 21 AND 100 THEN $4::timestamptz - interval '7 days' ELSE NULL END,
			$4::timestamptz - (g * interval '10 seconds'),
			$4::timestamptz - (g * interval '10 seconds')
		FROM generate_series(1, 20000) AS g
	`, tenantA, rtvID, baseRef, now); err != nil {
		t.Fatalf("seed 20k custom_image_builds: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO sandbox_templates (target_id, tenant_id, name, image, cpu_count, memory_mb, status, updated_at)
		SELECT
			$1, $2, 'tpl_' || lpad(g::text, 4, '0'),
			CASE
				WHEN g <= 20 THEN 'ghcr.io/opengent/s@sha256:' || lpad(g::text, 64, '0')
				ELSE 'ghcr.io/opengent/s@sha256:' || lpad((g + 100)::text, 64, '0')
			END,
			2, 2048, 'ready', $3::timestamptz - (g * interval '1 minute')
		FROM generate_series(1, 500) AS g
	`, tgtSandbox, tenantA, now); err != nil {
		t.Fatalf("seed 500 sandbox_templates: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `ALTER TABLE agent_instances DISABLE TRIGGER agent_instances_events`); err != nil {
		t.Fatalf("disable trigger: %v", err)
	}
	if _, err := adminConn.Exec(ctx, `
		INSERT INTO agent_instances (
			id, tenant_id, project_id, owner_id, name, state, target_id, instance_class,
			cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image,
			custom_image_build_id, pending_image, sandbox_image, sandbox_runtime_version_id
		)
		SELECT
			'ins_s_' || lpad(g::text, 6, '0'),
			$1, $2, $3,
			'inst-' || g::text,
			CASE WHEN g <= 2000 THEN 'running' ELSE 'purged' END,
			$4, 'standard', 1000, 1073741824, 10737418240, $5, $6,
			CASE
				WHEN g BETWEEN 1 AND 10 THEN 'cib_s_' || lpad((g + 200)::text, 6, '0')
				WHEN g BETWEEN 2001 AND 8000 THEN 'cib_s_' || lpad((((g - 2001) % 1000) + 1000)::text, 6, '0')
				ELSE NULL
			END,
			CASE
				WHEN g BETWEEN 11 AND 20 THEN jsonb_build_object('custom_image_build_id', 'cib_s_' || lpad((g + 200)::text, 6, '0'))
				WHEN g BETWEEN 8001 AND 12000 THEN jsonb_build_object('custom_image_build_id', 'cib_s_' || lpad((((g - 8001) % 1000) + 2000)::text, 6, '0'))
				ELSE NULL
			END,
			CASE
				WHEN g BETWEEN 21 AND 30 THEN 'ghcr.io/opengent/s@sha256:' || lpad((g + 200)::text, 64, '0')
				WHEN g BETWEEN 12001 AND 16000 THEN 'ghcr.io/opengent/s@sha256:' || lpad((((g - 12001) % 1000) + 3000)::text, 64, '0')
				ELSE NULL
			END,
			CASE
				WHEN g BETWEEN 21 AND 30 THEN $5
				WHEN g BETWEEN 12001 AND 16000 THEN $5
				ELSE NULL
			END
		FROM generate_series(1, 20000) AS g
	`, tenantA, projDaily, userA, tgtDocker, rtvID, baseRef); err != nil {
		t.Fatalf("seed 20k agent_instances (2k live + 18k purged): %v", err)
	}
	if _, err := adminConn.Exec(ctx, `ALTER TABLE agent_instances ENABLE TRIGGER agent_instances_events`); err != nil {
		t.Fatalf("enable trigger: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO runtime_verifications (
			id, runtime_version_id, status, instance_id, tenant_id, report, created_by, custom_image_build_id
		)
		SELECT
			'rv_s_' || lpad(g::text, 6, '0'),
			$1,
			CASE WHEN g <= 5 THEN 'running' ELSE 'passed' END,
			CASE
				WHEN g <= 10 THEN 'ins_s_' || lpad(g::text, 6, '0')
				ELSE 'ins_rv_hist_' || lpad(g::text, 6, '0')
			END,
			$2,
			jsonb_build_object(
				'checks', jsonb_build_array(
					jsonb_build_object('name', 'ssh_proxy', 'status', 'passed', 'detail', repeat('x', 500)),
					jsonb_build_object('name', 'workspace_io', 'status', 'passed', 'detail', repeat('y', 500)),
					jsonb_build_object('name', 'model_gateway', 'status', 'passed', 'detail', repeat('z', 500))
				)
			),
			$3,
			CASE WHEN g <= 5 THEN 'cib_s_' || lpad((g + 500)::text, 6, '0') ELSE NULL END
		FROM generate_series(1, 50000) AS g
	`, rtvID, tenantA, userA); err != nil {
		t.Fatalf("seed 50k runtime_verifications: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `INSERT INTO project_llm_budgets (project_id, tenant_id, budget_usd_daily, budget_usd_monthly, budget_tokens_daily) VALUES
		($1, $4, 100.0000, NULL, 1000000),
		($2, $4, 100.0000, 3000.0000, 1000000),
		($3, $4, NULL, NULL, NULL)`,
		projDaily, projMonthly, projAllNull, tenantA); err != nil {
		t.Fatalf("seed project budgets: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO llm_usage_events (
			event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
			virtual_key_id, target_scope, requested_model, served_model, input_tokens, output_tokens,
			cache_read_tokens, cache_write_tokens, usage_status, status, error_class, method, protocol_path,
			status_code, latency_ms, bytes_in, bytes_out, client_aborted, cost_amount, cost_currency,
			cost_status, cost_source, occurred_at
		)
		SELECT
			'ev_b_' || lpad(g::text, 7, '0'),
			'request_terminal',
			'rq_b_' || lpad(g::text, 7, '0'),
			$1,
			CASE WHEN g % 3 = 0 THEN $2 WHEN g % 3 = 1 THEN $3 ELSE $4 END,
			$5, '', 'virtual_key',
			'vk_hot',
			'tenant', 'gpt-5', 'gpt-5',
			500, 200, 50, 10,
			'complete', 'succeeded', 'none', 'POST', 'responses',
			200, 100, 128, 256, false, 0.01, 'USD', 'estimated', 'catalog',
			$6::timestamptz + (((g - 1) % 31) * interval '1 day') + (((g - 1) / 31) * interval '10 seconds')
		FROM generate_series(1, 62000) AS g
	`, tenantA, projDaily, projMonthly, projAllNull, userA, monthStart); err != nil {
		t.Fatalf("seed 62k llm_usage_events across 31 days: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO usage_records (
			id, tenant_id, project_id, user_id, instance_id, target_id, target_scope, instance_class,
			sandbox_level, metric, value, period_start, period_end
		)
		SELECT
			'ur_b_' || lpad(g::text, 7, '0'),
			$1, $2, $3,
			'ins_u_' || lpad(((g - 1) / 8)::text, 6, '0'),
			$4, 'tenant', 'standard', 'container',
			(ARRAY[
				'instance_running_seconds', 'vcpu_seconds', 'memory_gib_seconds', 'storage_gib_hours',
				'wake_count', 'snapshot_storage_gib_hours', 'image_build_seconds', 'image_storage_gib_hours'
			])[((g - 1) % 8) + 1],
			(((g - 1) / 8) % 1000 + 1)::float8,
			$5::timestamptz,
			$5::timestamptz + interval '1 hour'
		FROM generate_series(1, 100000) AS g
	`, tenantA, projDaily, userA, tgtDocker, dayStart); err != nil {
		t.Fatalf("seed 100k usage_records: %v", err)
	}

	for _, tbl := range []string{"custom_image_builds", "sandbox_templates", "agent_instances", "runtime_verifications", "project_llm_budgets", "llm_usage_events", "usage_records"} {
		if _, err := adminConn.Exec(ctx, "VACUUM (DISABLE_PAGE_SKIPPING, FREEZE, ANALYZE) "+tbl); err != nil {
			t.Fatalf("vacuum analyze %s: %v", tbl, err)
		}
	}

	qStr := func(v string) string { return "'" + v + "'" }
	tsStr := func(v time.Time) string { return "'" + v.UTC().Format(time.RFC3339) + "'::timestamptz" }

	legacyRVSQL := `
		SELECT v.* FROM runtime_verifications v
		WHERE ($1::text = '' OR v.id > $1)
		  AND (v.status IN ('pending', 'running') OR EXISTS (
		      SELECT 1 FROM agent_instances i WHERE i.tenant_id = v.tenant_id AND i.id = v.instance_id AND i.state <> 'purged'))
		ORDER BY v.id LIMIT $2`
	newRVSQL := `
		SELECT v.*
		FROM (
			SELECT u.id
			FROM (
				SELECT rv.id FROM runtime_verifications rv
				WHERE rv.status IN ('pending', 'running') AND ($1::text = '' OR rv.id > $1)
				UNION
				SELECT rv.id FROM agent_instances i
				JOIN runtime_verifications rv
				  ON rv.tenant_id = i.tenant_id AND rv.instance_id = i.id AND rv.instance_id IS NOT NULL
				WHERE i.state <> 'purged' AND ($1::text = '' OR rv.id > $1)
			) u
			ORDER BY u.id
			LIMIT $2
		) c
		JOIN runtime_verifications v ON v.id = c.id
		ORDER BY v.id`

	listPrunedTplSQL := `
		SELECT t.target_id, t.tenant_id, t.name, t.image, t.cpu_count, t.memory_mb,
		       t.resource_id, t.build_id, t.resource_scope, t.registered_revision, t.resource_account,
		       c.driver, c.configuration_revision, t.xmin::text AS template_version
		FROM sandbox_templates t
		JOIN target_sandbox_configs c ON c.tenant_id = t.tenant_id AND c.target_id = t.target_id
		WHERE t.image <> ''
		  AND EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.image_ref <> '' AND b.status = 'pruned')
		  AND NOT EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.image_ref <> '' AND b.status <> 'pruned')
		  AND (t.error NOT LIKE 'cleanup:%' OR t.updated_at < $1::timestamptz)
		ORDER BY t.updated_at, t.target_id, t.name
		LIMIT $2`
	legacyListPrunedTplSQL := `
		SELECT t.target_id, t.tenant_id, t.name, t.image, t.cpu_count, t.memory_mb,
		       t.resource_id, t.build_id, t.resource_scope, t.registered_revision, t.resource_account,
		       c.driver, c.configuration_revision, t.xmin::text AS template_version
		FROM sandbox_templates t
		JOIN target_sandbox_configs c ON c.tenant_id = t.tenant_id AND c.target_id = t.target_id
		WHERE EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.status = 'pruned')
		  AND NOT EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.status <> 'pruned')
		  AND (t.error NOT LIKE 'cleanup:%' OR t.updated_at < $1::timestamptz)
		ORDER BY t.updated_at, t.target_id, t.name
		LIMIT $2`

	countLiveRefSQL := `
		SELECT count(*) FROM custom_image_builds
		WHERE tenant_id = $1 AND image_ref = $2 AND image_ref <> '' AND id <> $3 AND status <> 'pruned'`

	legacyMarkPrunedCheckSQL := `
		SELECT b.id FROM custom_image_builds b
		WHERE b.tenant_id = $1 AND b.id = $2 AND b.status IN ('succeeded', 'built', 'rejected', 'failed')
		  AND b.image_ref <> '' AND b.unreferenced_since < $3::timestamptz
		  AND NOT EXISTS (
		      SELECT 1 FROM agent_instances i WHERE i.tenant_id = b.tenant_id AND i.state <> 'purged'
		        AND (i.custom_image_build_id = b.id
		             OR i.pending_image ->> 'custom_image_build_id' = b.id
		             OR (i.sandbox_image = b.image_ref AND i.sandbox_runtime_version_id = b.runtime_version_id))
		  )`
	newMarkPrunedCheckSQL := `
		SELECT b.id FROM custom_image_builds b
		WHERE b.tenant_id = $1 AND b.id = $2 AND b.status IN ('succeeded', 'built', 'rejected', 'failed')
		  AND b.image_ref <> '' AND b.unreferenced_since < $3::timestamptz
		  AND NOT EXISTS (
		      SELECT 1 FROM agent_instances i
		      WHERE i.tenant_id = b.tenant_id AND i.state <> 'purged'
		        AND i.custom_image_build_id IS NOT NULL AND i.custom_image_build_id = b.id
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM agent_instances i
		      WHERE i.tenant_id = b.tenant_id AND i.state <> 'purged'
		        AND i.pending_image IS NOT NULL AND (i.pending_image ->> 'custom_image_build_id') = b.id
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM agent_instances i
		      WHERE i.tenant_id = b.tenant_id AND i.state <> 'purged'
		        AND i.sandbox_image IS NOT NULL AND i.sandbox_image = b.image_ref
		        AND i.sandbox_runtime_version_id = b.runtime_version_id
		  )`

	legacySweepRetainedSQL := `
		SELECT b.id FROM custom_image_builds b
		WHERE b.image_ref <> '' AND EXISTS (
			SELECT 1 FROM agent_instances i WHERE i.tenant_id = b.tenant_id AND i.state <> 'purged'
			  AND (i.custom_image_build_id = b.id
			       OR i.pending_image ->> 'custom_image_build_id' = b.id
			       OR (i.sandbox_image = b.image_ref AND i.sandbox_runtime_version_id = b.runtime_version_id))
		)`
	newSweepRetainedSQL := `
		SELECT i.tenant_id, i.custom_image_build_id AS id
		FROM agent_instances i
		WHERE i.custom_image_build_id IS NOT NULL AND i.state <> 'purged'
		UNION
		SELECT i.tenant_id, (i.pending_image ->> 'custom_image_build_id') AS id
		FROM agent_instances i
		WHERE i.pending_image IS NOT NULL AND i.state <> 'purged'
		  AND (i.pending_image ->> 'custom_image_build_id') IS NOT NULL
		UNION
		SELECT b.tenant_id, b.id
		FROM (
			SELECT DISTINCT i.tenant_id, i.sandbox_image, i.sandbox_runtime_version_id
			FROM agent_instances i
			WHERE i.sandbox_image IS NOT NULL AND i.state <> 'purged'
		) s
		JOIN custom_image_builds b
		  ON b.tenant_id = s.tenant_id
		 AND b.image_ref = s.sandbox_image
		 AND b.runtime_version_id = s.sandbox_runtime_version_id
		WHERE b.image_ref <> ''`

	legacyLockPrunedTplSQL := `
		SELECT t.name FROM sandbox_templates t
		WHERE t.tenant_id = $1 AND t.target_id = $2 AND t.name = $3
		  AND EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.status = 'pruned')
		  AND NOT EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.status <> 'pruned')`
	newLockPrunedTplSQL := `
		SELECT t.name FROM sandbox_templates t
		WHERE t.tenant_id = $1 AND t.target_id = $2 AND t.name = $3 AND t.image <> ''
		  AND EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.image_ref <> '' AND b.status = 'pruned')
		  AND NOT EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.image_ref <> '' AND b.status <> 'pruned')`

	vkBudgetSQL := `
		SELECT
			coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= $1 AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision,
			coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= $2 AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision,
			coalesce(sum(coalesce(input_tokens, 0) + coalesce(output_tokens, 0) + coalesce(cache_read_tokens, 0) + coalesce(cache_write_tokens, 0)) FILTER (WHERE occurred_at >= $1), 0)::bigint
		FROM llm_usage_events
		WHERE tenant_id = $3 AND virtual_key_id = $4 AND occurred_at >= $2
		  AND ($5::timestamptz IS NULL OR occurred_at < $5::timestamptz)`

	projBudgetCombinedSQL := `
		SELECT
			b.budget_usd_daily, b.budget_usd_monthly, b.budget_tokens_daily,
			u.usd_daily, u.usd_monthly, u.tokens_daily
		FROM project_llm_budgets b
		CROSS JOIN LATERAL (
			SELECT
				coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= $1 AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::double precision AS usd_daily,
				coalesce(sum(e.cost_amount) FILTER (WHERE e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::double precision AS usd_monthly,
				coalesce(sum(coalesce(e.input_tokens, 0) + coalesce(e.output_tokens, 0) + coalesce(e.cache_read_tokens, 0) + coalesce(e.cache_write_tokens, 0)) FILTER (WHERE e.occurred_at >= $1), 0)::bigint AS tokens_daily
			FROM llm_usage_events e
			WHERE (b.budget_usd_daily IS NOT NULL OR b.budget_usd_monthly IS NOT NULL OR b.budget_tokens_daily IS NOT NULL)
			  AND e.tenant_id = $2 AND e.project_id = $3
			  AND e.occurred_at >= (CASE
			      WHEN b.budget_usd_monthly IS NULL AND $1::timestamptz > $4::timestamptz THEN $1::timestamptz
			      ELSE $4::timestamptz
			  END)
			  AND e.occurred_at < coalesce($5::timestamptz, 'infinity'::timestamptz)
		) u
		WHERE b.tenant_id = $2 AND b.project_id = $3`

	type explainCase struct {
		name         string
		scope        Scope
		beforeSQL    string
		beforeExec   string
		afterSQL     string
		afterExec    string
		dropIndexes  []string
		noSeqTables  []string
		wantAnyIndex []string
		maxBuffers   int64
		minRatio     float64
		minTimeRatio float64
	}

	cases := []explainCase{
		{
			name:         "ListUnfinishedRuntimeVerifications_50k_rv_2k_live",
			scope:        Scope{Platform: true, ReadOnly: true},
			beforeSQL:    legacyRVSQL,
			beforeExec:   `('', 100)`,
			afterSQL:     newRVSQL,
			afterExec:    `('', 100)`,
			noSeqTables:  []string{"runtime_verifications", "agent_instances"},
			wantAnyIndex: []string{"runtime_verifications_pending", "runtime_verifications_tenant_instance"},
			maxBuffers:   15000,
			minRatio:     1.5,
			minTimeRatio: 10.0,
		},
		{
			name:         "ListPrunedSandboxTemplates_20k_builds_500_tpls",
			scope:        Scope{Platform: true, ReadOnly: true},
			beforeSQL:    legacyListPrunedTplSQL,
			beforeExec:   fmt.Sprintf(`(%s, 50)`, tsStr(now)),
			afterSQL:     listPrunedTplSQL,
			afterExec:    fmt.Sprintf(`(%s, 50)`, tsStr(now)),
			dropIndexes:  []string{"custom_image_builds_tenant_image_ref"},
			noSeqTables:  []string{"custom_image_builds"},
			wantAnyIndex: []string{"custom_image_builds_tenant_image_ref"},
			maxBuffers:   3500,
			minRatio:     10.0,
		},
		{
			name:         "LockPrunedSandboxTemplate_20k_builds",
			scope:        Scope{TenantID: tenantA, ReadOnly: true},
			beforeSQL:    legacyLockPrunedTplSQL,
			beforeExec:   fmt.Sprintf(`(%s, %s, 'tpl_0001')`, qStr(tenantA), qStr(tgtSandbox)),
			afterSQL:     newLockPrunedTplSQL,
			afterExec:    fmt.Sprintf(`(%s, %s, 'tpl_0001')`, qStr(tenantA), qStr(tgtSandbox)),
			dropIndexes:  []string{"custom_image_builds_tenant_image_ref"},
			noSeqTables:  []string{"custom_image_builds"},
			wantAnyIndex: []string{"custom_image_builds_tenant_image_ref"},
			maxBuffers:   30,
			minRatio:     5.0,
		},
		{
			name:         "CountLiveBuildsWithImageRef_20k_builds",
			scope:        Scope{TenantID: tenantA, ReadOnly: true},
			beforeSQL:    `SELECT count(*) FROM custom_image_builds WHERE tenant_id = $1 AND image_ref = $2 AND id <> $3 AND status <> 'pruned'`,
			beforeExec:   fmt.Sprintf(`(%s, 'ghcr.io/opengent/s@sha256:0000000000000000000000000000000000000000000000000000000000000050', 'cib_s_000050')`, qStr(tenantA)),
			afterSQL:     countLiveRefSQL,
			afterExec:    fmt.Sprintf(`(%s, 'ghcr.io/opengent/s@sha256:0000000000000000000000000000000000000000000000000000000000000050', 'cib_s_000050')`, qStr(tenantA)),
			dropIndexes:  []string{"custom_image_builds_tenant_image_ref"},
			noSeqTables:  []string{"custom_image_builds"},
			wantAnyIndex: []string{"custom_image_builds_tenant_image_ref"},
			maxBuffers:   25,
			minRatio:     15.0,
		},
		{
			name:         "MarkImageBuildPruned_3way_OR_split",
			scope:        Scope{TenantID: tenantA, ReadOnly: true},
			beforeSQL:    legacyMarkPrunedCheckSQL,
			beforeExec:   fmt.Sprintf(`(%s, 'cib_s_000025', %s)`, qStr(tenantA), tsStr(now)),
			afterSQL:     newMarkPrunedCheckSQL,
			afterExec:    fmt.Sprintf(`(%s, 'cib_s_000025', %s)`, qStr(tenantA), tsStr(now)),
			dropIndexes:  []string{"agent_instances_tenant_custom_build_live", "agent_instances_tenant_pending_build_live", "agent_instances_tenant_sandbox_image_live"},
			noSeqTables:  []string{"agent_instances"},
			wantAnyIndex: []string{"agent_instances_tenant_custom_build_live", "agent_instances_tenant_pending_build_live", "agent_instances_tenant_sandbox_image_live"},
			maxBuffers:   50,
			minRatio:     20.0,
		},
		{
			name:         "SweepImageBuildReferences_retained_instances",
			scope:        Scope{Platform: true, ReadOnly: true},
			beforeSQL:    legacySweepRetainedSQL,
			beforeExec:   ``,
			afterSQL:     newSweepRetainedSQL,
			afterExec:    ``,
			dropIndexes:  []string{"agent_instances_tenant_custom_build_live", "agent_instances_tenant_pending_build_live", "agent_instances_tenant_sandbox_image_live", "custom_image_builds_tenant_image_ref"},
			noSeqTables:  []string{"agent_instances"},
			wantAnyIndex: []string{"agent_instances_tenant_custom_build_live", "agent_instances_tenant_pending_build_live", "agent_instances_tenant_sandbox_image_live"},
			maxBuffers:   1500,
			minRatio:     2.0,
			minTimeRatio: 20.0,
		},
		{
			name:         "VirtualKeyBudget_DailyOnlyClamp_1d_vs_31d",
			scope:        Scope{TenantID: tenantA, ReadOnly: true},
			beforeSQL:    vkBudgetSQL,
			beforeExec:   fmt.Sprintf(`(%s, %s, %s, 'vk_hot', %s)`, tsStr(dayStart), tsStr(monthStart), qStr(tenantA), tsStr(now.Add(12*time.Hour))),
			afterSQL:     vkBudgetSQL,
			afterExec:    fmt.Sprintf(`(%s, %s, %s, 'vk_hot', %s)`, tsStr(dayStart), tsStr(dayStart), qStr(tenantA), tsStr(now.Add(12*time.Hour))),
			noSeqTables:  []string{"llm_usage_events"},
			wantAnyIndex: []string{"llm_usage_events_tenant_vkey_budget_cov"},
			maxBuffers:   200,
			minRatio:     15.0,
		},
		{
			name:         "ProjectBudgetCombined_DailyOnly_1TX_vs_Monthly",
			scope:        Scope{TenantID: tenantA, ReadOnly: true},
			beforeSQL:    projBudgetCombinedSQL,
			beforeExec:   fmt.Sprintf(`(%s, %s, %s, %s, %s)`, tsStr(dayStart), qStr(tenantA), qStr(projMonthly), tsStr(monthStart), tsStr(now.Add(12*time.Hour))),
			afterSQL:     projBudgetCombinedSQL,
			afterExec:    fmt.Sprintf(`(%s, %s, %s, %s, %s)`, tsStr(dayStart), qStr(tenantA), qStr(projDaily), tsStr(monthStart), tsStr(now.Add(12*time.Hour))),
			noSeqTables:  []string{"llm_usage_events"},
			wantAnyIndex: []string{"llm_usage_events_tenant_project_budget_cov"},
			maxBuffers:   200,
			minRatio:     15.0,
		},
	}

	afterResults := make(map[string]explainSummary, len(cases))
	for i, tc := range cases {
		if err := s.WithScopeTx(ctx, tc.scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			afterResults[tc.name] = runPreparedExplain(ctx, t, tx, fmt.Sprintf("r27_after_%d", i), tc.afterSQL, tc.afterExec)
			return nil
		}); err != nil {
			t.Fatalf("%s AFTER failed: %v", tc.name, err)
		}
	}

	var missingSum, allNullSum explainSummary
	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		missingSum = runPreparedExplain(ctx, t, tx, "r27_proj_missing", projBudgetCombinedSQL,
			fmt.Sprintf(`(%s, %s, %s, %s, %s)`, tsStr(dayStart), qStr(tenantA), qStr(projMissing), tsStr(monthStart), tsStr(now)))
		allNullSum = runPreparedExplain(ctx, t, tx, "r27_proj_null", projBudgetCombinedSQL,
			fmt.Sprintf(`(%s, %s, %s, %s, %s)`, tsStr(dayStart), qStr(tenantA), qStr(projAllNull), tsStr(monthStart), tsStr(now)))
		return nil
	}); err != nil {
		t.Fatalf("short-circuit project budget explain: %v", err)
	}
	if missingSum.SharedBuffers > 10 || missingSum.IndexesUsed["llm_usage_events_tenant_project_budget_cov"] {
		t.Fatalf("missing project budget must short-circuit llm_usage_events: buffers=%d indexes=%v plan=%s",
			missingSum.SharedBuffers, missingSum.IndexesUsed, missingSum.TopNodes)
	}
	if allNullSum.SharedBuffers > 10 || allNullSum.IndexesUsed["llm_usage_events_tenant_project_budget_cov"] {
		t.Fatalf("all-null project budget must short-circuit llm_usage_events: buffers=%d indexes=%v plan=%s",
			allNullSum.SharedBuffers, allNullSum.IndexesUsed, allNullSum.TopNodes)
	}
	t.Logf("ProjectBudgetCombined short-circuit: missing=%d bufs (%.3fms) allNull=%d bufs (%.3fms)",
		missingSum.SharedBuffers, missingSum.ExecutionMs, allNullSum.SharedBuffers, allNullSum.ExecutionMs)

	var legacyUsageRows, pagedUsageRows int
	var legacyUsageMs, pagedUsageMs float64
	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, ReadOnly: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		since := pgtype.Timestamptz{Time: dayStart, Valid: true}
		until := pgtype.Timestamptz{Time: dayStart.Add(24 * time.Hour), Valid: true}
		t0 := time.Now()
		raw, err := q.UsageReport(ctx, sqlc.UsageReportParams{GroupBy: "instance", TenantID: tenantA, Since: since, Until: until})
		legacyUsageMs = float64(time.Since(t0).Microseconds()) / 1000.0
		if err != nil {
			return err
		}
		legacyUsageRows = len(raw)

		t1 := time.Now()
		paged, err := q.UsageReportPage(ctx, sqlc.UsageReportPageParams{
			GroupBy: "instance", TenantID: tenantA, Since: since, Until: until, PageLimit: pgtype.Int8{Int64: 51, Valid: true},
		})
		pagedUsageMs = float64(time.Since(t1).Microseconds()) / 1000.0
		if err != nil {
			return err
		}
		pagedUsageRows = len(paged)
		return nil
	}); err != nil {
		t.Fatalf("UsageReportPage benchmark: %v", err)
	}
	if legacyUsageRows != 100000 || pagedUsageRows != 51 {
		t.Fatalf("UsageReport rows = %d (want 100000), UsageReportPage rows = %d (want 51)", legacyUsageRows, pagedUsageRows)
	}
	t.Logf("UsageReport_100k_records: BEFORE=%d rows (%.2fms) -> AFTER=%d rows (%.2fms, %.1fx rows reduction)",
		legacyUsageRows, legacyUsageMs, pagedUsageRows, pagedUsageMs, float64(legacyUsageRows)/float64(pagedUsageRows))

	for i, tc := range cases {
		after := afterResults[tc.name]
		if errs := checkExplainBenchCase(benchCaseExpectation{
			name:         tc.name,
			noSeqTables:  tc.noSeqTables,
			wantAnyIndex: tc.wantAnyIndex,
			maxBuffers:   tc.maxBuffers,
		}, after); len(errs) > 0 {
			for _, msg := range errs {
				t.Error(msg)
			}
		}

		for _, idx := range tc.dropIndexes {
			if _, err := adminConn.Exec(ctx, "DROP INDEX IF EXISTS "+idx); err != nil {
				t.Fatalf("drop index %s for BEFORE baseline: %v", idx, err)
			}
		}
		var before explainSummary
		if err := s.WithScopeTx(ctx, tc.scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			before = runPreparedExplain(ctx, t, tx, fmt.Sprintf("r27_before_%d", i), tc.beforeSQL, tc.beforeExec)
			return nil
		}); err != nil {
			t.Fatalf("%s BEFORE failed: %v", tc.name, err)
		}
		for _, idx := range tc.dropIndexes {
			var ddl string
			switch idx {
			case "custom_image_builds_tenant_image_ref":
				ddl = `CREATE INDEX IF NOT EXISTS custom_image_builds_tenant_image_ref ON custom_image_builds (tenant_id, image_ref, status) WHERE image_ref <> ''`
			case "agent_instances_tenant_custom_build_live":
				ddl = `CREATE INDEX IF NOT EXISTS agent_instances_tenant_custom_build_live ON agent_instances (tenant_id, custom_image_build_id) WHERE custom_image_build_id IS NOT NULL AND state <> 'purged'`
			case "agent_instances_tenant_pending_build_live":
				ddl = `CREATE INDEX IF NOT EXISTS agent_instances_tenant_pending_build_live ON agent_instances (tenant_id, (pending_image ->> 'custom_image_build_id')) WHERE pending_image IS NOT NULL AND state <> 'purged'`
			case "agent_instances_tenant_sandbox_image_live":
				ddl = `CREATE INDEX IF NOT EXISTS agent_instances_tenant_sandbox_image_live ON agent_instances (tenant_id, sandbox_image, sandbox_runtime_version_id) WHERE sandbox_image IS NOT NULL AND state <> 'purged'`
			}
			if _, err := adminConn.Exec(ctx, ddl); err != nil {
				t.Fatalf("recreate index %s: %v", idx, err)
			}
		}

		_, credit := creditedIndexOnlyBuffers(after, tc.wantAnyIndex)
		adjAfterBuf := max(int64(1), after.SharedBuffers-credit)
		ratio := float64(before.SharedBuffers) / float64(adjAfterBuf)
		timeRatio := before.ExecutionMs / max(0.001, after.ExecutionMs)
		t.Logf("%-46s BEFORE: %7.3fms %6d bufs [%s] -> AFTER: %7.3fms %6d bufs (adj %d, %.1fx bufs, %.1fx ms) [%s]",
			tc.name, before.ExecutionMs, before.SharedBuffers, before.TopNodes,
			after.ExecutionMs, after.SharedBuffers, adjAfterBuf, ratio, timeRatio, after.TopNodes)
		if ratio < tc.minRatio {
			t.Errorf("%s buffer ratio = %.1fx < min %.1fx (before=%d after=%d adj=%d)",
				tc.name, ratio, tc.minRatio, before.SharedBuffers, after.SharedBuffers, adjAfterBuf)
		}
		if tc.minTimeRatio > 0 && timeRatio < tc.minTimeRatio {
			t.Errorf("%s latency ratio = %.1fx < min %.1fx (before=%.3fms after=%.3fms)",
				tc.name, timeRatio, tc.minTimeRatio, before.ExecutionMs, after.ExecutionMs)
		}
	}
}
