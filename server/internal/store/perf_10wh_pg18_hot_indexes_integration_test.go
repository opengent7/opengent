//go:build integration

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var perf10WHPG18IndexNames = []string{
	"llm_usage_events_tenant_project_budget_cov",
	"llm_usage_events_tenant_vkey_budget_cov",
	"audit_logs_failure_created_id",
	"llm_usage_events_tenant_provider_occurred_event",
	"llm_usage_events_tenant_route_group_occurred_event",
	"custom_image_builds_tagged_winner",
	"custom_image_builds_untagged_succeeded",
	"agent_instances_tunnel_egress",
	"agent_instances_reclaim_unpinned_id",
	"agent_instances_environment_confirming",
	"instance_events_tenant_owner_seq",
	"instance_events_tenant_project_seq",
	"instance_events_tenant_prev_owner_seq",
}

func TestPerf10WHPG18HotIndexesExist(t *testing.T) {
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
	for _, want := range perf10WHPG18IndexNames {
		if !got[want] {
			t.Errorf("missing expected perf index %q", want)
		}
	}
}

func TestPerf10WHPG18QueryResultParity(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, userA := seed(t, s)
	userB := ids.New(ids.User)
	userC := ids.New(ids.User)
	projA1 := ids.New(ids.Project)
	projA2 := ids.New(ids.Project)
	projA3 := ids.New(ids.Project)
	projB1 := ids.New(ids.Project)
	rtvID := ids.New(ids.RuntimeVersion)
	imgA1 := ids.New(ids.CustomImage)
	imgA2 := ids.New(ids.CustomImage)
	imgB1 := ids.New(ids.CustomImage)
	inst1 := ids.New(ids.Instance)
	inst2 := ids.New(ids.Instance)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, status, kind) VALUES
			($1, 'ub@example.com', 'User B', 'active', 'human'),
			($2, 'uc@example.com', 'User C', 'active', 'human')`, userB, userC); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES
			($1, $5, 'PA1', 'pa1'), ($2, $5, 'PA2', 'pa2'), ($3, $5, 'PA3', 'pa3'), ($4, $6, 'PB1', 'pb1')`,
			projA1, projA2, projA3, projB1, tenantA, tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default)
			VALUES ($1, '1.0.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001', '1.0.0', 'published', true)`, rtvID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_images (id, tenant_id, key, name) VALUES
			($1, $4, 'img-a1', 'Img A1'), ($2, $4, 'img-a2', 'Img A2'), ($3, $5, 'img-b1', 'Img B1')`,
			imgA1, imgA2, imgB1, tenantA, tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_revisions (tenant_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status) VALUES
			($1, $3, 1, '{}'::jsonb, repeat('a', 64), 'FROM scratch', 'not_required'),
			($1, $4, 1, '{}'::jsonb, repeat('b', 64), 'FROM scratch', 'not_required'),
			($2, $5, 1, '{}'::jsonb, repeat('c', 64), 'FROM scratch', 'not_required')`,
			tenantA, tenantB, imgA1, imgA2, imgB1); err != nil {
			return err
		}

		audits := []struct {
			id      string
			tid     any
			actor   string
			action  string
			resType string
			resID   string
			result  string
			at      time.Time
		}{
			{"aud_01", tenantA, userA, "createInstance", "instance", inst1, "success", now.Add(-10 * time.Minute)},
			{"aud_02", tenantA, userA, "createInstance", "instance", inst1, "failure", now.Add(-10 * time.Minute)},
			{"aud_03", tenantA, userB, "deleteInstance", "instance", inst2, "failure", now.Add(-8 * time.Minute)},
			{"aud_04", tenantA, userB, "updateProject", "project", projA1, "success", now.Add(-6 * time.Minute)},
			{"aud_05", tenantA, userA, "updateProject", "project", projA2, "failure", now.Add(-4 * time.Minute)},
			{"aud_06", tenantB, userA, "createInstance", "instance", inst1, "failure", now.Add(-3 * time.Minute)},
			{"aud_07", nil, userA, "platformSetting", "platform", "default", "failure", now.Add(-2 * time.Minute)},
			{"aud_08", nil, userB, "platformSetting", "platform", "default", "success", now.Add(-1 * time.Minute)},
		}
		for _, a := range audits {
			if _, err := tx.Exec(ctx, `INSERT INTO audit_logs
				(id, tenant_id, actor_type, actor_id, actor_role, action, resource_type, resource_id, result, created_at)
				VALUES ($1, $2, 'user', $3, 'member', $4, $5, $6, $7, $8)`,
				a.id, a.tid, a.actor, a.action, a.resType, a.resID, a.result, a.at); err != nil {
				return err
			}
		}

		type llmSeed struct {
			id, reqID, proj, user, inst, caller, status, errClass string
			vk, prov, rg                                          any
			at                                                    time.Time
			retryStart                                            *time.Time
		}
		tRetryEightHoursBeforeSince := now.Add(-9 * time.Hour)
		tRetrySame := now.Add(-4 * time.Minute)
		tRetryAfterUntilAndCursor := now.Add(2 * time.Hour)
		llmSeeds := []llmSeed{
			{"ev_01", "rq_01", projA1, userA, inst1, "instance", "succeeded", "none", nil, "prv_1", "rg_1", now.Add(-10 * time.Minute), nil},
			{"ev_02", "rq_02", projA1, userB, inst1, "instance", "succeeded", "none", nil, "prv_1", "rg_2", now.Add(-10 * time.Minute), nil},
			{"ev_03", "rq_03", projA2, userA, "", "virtual_key", "succeeded", "none", "vk_1", "prv_2", "rg_1", now.Add(-8 * time.Minute), nil},
			{"ev_04", "rq_04", projA2, userB, inst2, "instance", "failed", "upstream_http", nil, "prv_2", "rg_2", now.Add(-6 * time.Minute), &tRetryEightHoursBeforeSince},
			{"ev_05", "rq_05", projA1, userB, inst1, "virtual_key", "denied", "denied", "vk_2", "prv_1", nil, now.Add(-4 * time.Minute), &tRetrySame},
			{"ev_06", "rq_06", projA1, userC, "", "virtual_key", "succeeded", "none", "vk_1", nil, nil, now.Add(-2 * time.Minute), nil},
			{"ev_07", "rq_07", projA1, userC, "", "virtual_key", "succeeded", "none", "vk_2", "prv_1", "rg_1", now.Add(-5 * time.Minute), &tRetryAfterUntilAndCursor},
		}
		for _, e := range llmSeeds {
			if _, err := tx.Exec(ctx, `INSERT INTO llm_usage_events (
				event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
				virtual_key_id, target_scope, provider_id, route_group_id, requested_model, served_model,
				input_tokens, output_tokens, usage_status, status, error_class, method, protocol_path,
				status_code, latency_ms, bytes_in, bytes_out, client_aborted, cost_amount, cost_currency,
				cost_status, cost_source, occurred_at
			) VALUES (
				$1, 'request_terminal', $2, $3, $4, $5, $6, $7,
				$8, 'tenant', $9, $10, 'claude-sonnet-4-5', 'claude-sonnet-4-5',
				100, 50, 'complete', $11, $12, 'POST', 'messages',
				200, 120, 64, 128, false, 0.05, 'USD',
				'estimated', 'catalog', $13
			)`, e.id, e.reqID, tenantA, e.proj, e.user, e.inst, e.caller, e.vk, e.prov, e.rg, e.status, e.errClass, e.at); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO llm_attempts (
				attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind,
				target_scope, route_group_id, revision_id, provider_id, account_id, requested_model,
				status, error_class, status_code, wrote, first_byte_ms, latency_ms, started_at, finished_at
			) VALUES ($1, $2, $3, 1, $4, $5, $6, $7, 'tenant', 'rg_1', 'rev_1', 'prv_1', 'acc_1', 'claude-sonnet-4-5',
				'succeeded', 'none', 200, true, 10, 50, $8, $8)`,
				"att1_"+e.id, tenantA, e.reqID, e.proj, e.user, e.inst, e.caller, e.at); err != nil {
				return err
			}
			if e.retryStart != nil {
				if _, err := tx.Exec(ctx, `INSERT INTO llm_attempts (
					attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind,
					target_scope, route_group_id, revision_id, provider_id, account_id, requested_model,
					status, error_class, status_code, wrote, first_byte_ms, latency_ms, started_at, finished_at
				) VALUES ($1, $2, $3, 2, $4, $5, $6, $7, 'tenant', 'rg_1', 'rev_1', 'prv_1', 'acc_2', 'claude-sonnet-4-5',
					'succeeded', 'none', 200, true, 10, 50, $8, $9)`,
					"att2_"+e.id, tenantA, e.reqID, e.proj, e.user, e.inst, e.caller, *e.retryStart, e.at); err != nil {
					return err
				}
			}
		}

		dig1 := "ghcr.io/opengent/c@sha256:0000000000000000000000000000000000000000000000000000000000000001"
		dig2 := "ghcr.io/opengent/c@sha256:0000000000000000000000000000000000000000000000000000000000000002"
		dig3 := "ghcr.io/opengent/c@sha256:0000000000000000000000000000000000000000000000000000000000000003"
		baseRef := "ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001"
		type buildSeed struct {
			id, tid, img, status, ref, tag string
			created                        time.Time
			finished                       any
		}
		buildSeeds := []buildSeed{
			{"cib_dup_old", tenantA, imgA1, "succeeded", dig1, "r1-1.0.0-amd64", now.Add(-30 * time.Minute), now.Add(-20 * time.Minute)},
			{"cib_dup_win_nullfin", tenantA, imgA1, "succeeded", dig2, "r1-1.0.0-amd64", now.Add(-5 * time.Minute), nil},
			{"cib_tie_a", tenantA, imgA1, "succeeded", dig1, "r1-tie-amd64", now.Add(-15 * time.Minute), now.Add(-10 * time.Minute)},
			{"cib_tie_b", tenantA, imgA1, "succeeded", dig2, "r1-tie-amd64", now.Add(-15 * time.Minute), now.Add(-10 * time.Minute)},
			{"cib_same_ref_1", tenantA, imgA1, "succeeded", dig1, "r1-same-amd64", now.Add(-20 * time.Minute), now.Add(-18 * time.Minute)},
			{"cib_same_ref_2", tenantA, imgA1, "succeeded", dig1, "r1-same-amd64", now.Add(-15 * time.Minute), now.Add(-12 * time.Minute)},
			{"cib_mixed_ok", tenantA, imgA2, "succeeded", dig2, "r1-mixed-amd64", now.Add(-10 * time.Minute), now.Add(-9 * time.Minute)},
			{"cib_mixed_pruned", tenantA, imgA2, "pruned", dig1, "r1-mixed-amd64", now.Add(-20 * time.Minute), now.Add(-19 * time.Minute)},
			{"cib_only_fail_1", tenantA, imgA2, "failed", dig1, "r1-fail-amd64", now.Add(-10 * time.Minute), now.Add(-9 * time.Minute)},
			{"cib_only_fail_2", tenantA, imgA2, "rejected", dig2, "r1-fail-amd64", now.Add(-8 * time.Minute), now.Add(-7 * time.Minute)},
			{"cib_untagged_1", tenantA, imgA2, "succeeded", dig3, "", now.Add(-3 * time.Minute), now.Add(-2 * time.Minute)},
			{"cib_b_old", tenantB, imgB1, "succeeded", dig1, "r1-b-amd64", now.Add(-20 * time.Minute), now.Add(-15 * time.Minute)},
			{"cib_b_new", tenantB, imgB1, "succeeded", dig3, "r1-b-amd64", now.Add(-10 * time.Minute), now.Add(-5 * time.Minute)},
		}
		for _, b := range buildSeeds {
			if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds
				(id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref, image_tag, created_at, finished_at)
				VALUES ($1, $2, $3, 1, $4, $5, 'linux/amd64', 'manual', $6, $7, $8, $9, $10)`,
				b.id, b.tid, b.img, rtvID, baseRef, b.status, b.ref, b.tag, b.created, b.finished); err != nil {
				return err
			}
		}

		evSeeds := []struct {
			proj, owner string
			prevOwner   any
		}{
			{projA1, userA, nil},
			{projA1, userB, nil},
			{projA2, userA, nil},
			{projA2, userB, userA},
			{projA3, userB, userA},
			{projA3, userC, nil},
			{projA1, userA, userA},
			{projA2, userC, userB},
		}
		for i, ev := range evSeeds {
			if _, err := tx.Exec(ctx, `INSERT INTO instance_events
				(tenant_id, project_id, instance_id, owner_id, previous_owner_id, type, data)
				VALUES ($1, $2, $3, $4, $5, 'instance.updated', '{}'::jsonb)`,
				tenantA, ev.proj, fmt.Sprintf("ins_%02d", i), ev.owner, ev.prevOwner); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed parity fixtures: %v", err)
	}

	t.Run("ListAuditLogsPage", func(t *testing.T) {
		optTexts := []pgtype.Text{{Valid: false}, {String: userA, Valid: true}, {String: userB, Valid: true}}
		actTexts := []pgtype.Text{{Valid: false}, {String: "createInstance", Valid: true}, {String: "updateProject", Valid: true}}
		rtTexts := []pgtype.Text{{Valid: false}, {String: "instance", Valid: true}, {String: "project", Valid: true}}
		riTexts := []pgtype.Text{{Valid: false}, {String: inst1, Valid: true}, {String: projA1, Valid: true}}
		resTexts := []pgtype.Text{{Valid: false}, {String: "success", Valid: true}, {String: "failure", Valid: true}}
		cursors := []struct {
			at pgtype.Timestamptz
			id pgtype.Text
		}{
			{},
			{at: pgtype.Timestamptz{Time: now.Add(-10 * time.Minute), Valid: true}, id: pgtype.Text{String: "aud_02", Valid: true}},
			{at: pgtype.Timestamptz{Time: now.Add(-4 * time.Minute), Valid: true}, id: pgtype.Text{String: "aud_05", Valid: true}},
		}

		if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			for _, actor := range optTexts {
				for _, act := range actTexts {
					for _, rt := range rtTexts {
						for _, ri := range riTexts {
							for _, res := range resTexts {
								for _, cur := range cursors {
									gotRows, err := q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{
										TenantID:        pgtype.Text{String: tenantA, Valid: true},
										ActorID:         actor,
										Action:          act,
										ResourceType:    rt,
										ResourceID:      ri,
										Result:          res,
										BeforeCreatedAt: cur.at,
										BeforeID:        cur.id,
										PageLimit:       20,
									})
									if err != nil {
										return err
									}
									gotIDs := make([]string, len(gotRows))
									for i, r := range gotRows {
										gotIDs[i] = r.ID
									}
									refRows, err := tx.Query(ctx, `
										SELECT id FROM audit_logs
										WHERE tenant_id = $1
										  AND ($2::text IS NULL OR actor_id = $2)
										  AND ($3::text IS NULL OR action = $3)
										  AND ($4::text IS NULL OR resource_type = $4)
										  AND ($5::text IS NULL OR resource_id = $5)
										  AND ($6::text IS NULL OR result = $6)
										  AND ($7::timestamptz IS NULL OR (created_at, id) < ($7::timestamptz, $8::text))
										ORDER BY created_at DESC, id DESC LIMIT 20`,
										tenantA, actor, act, rt, ri, res, cur.at, cur.id)
									if err != nil {
										return err
									}
									var wantIDs []string
									for refRows.Next() {
										var id string
										if err := refRows.Scan(&id); err != nil {
											refRows.Close()
											return err
										}
										wantIDs = append(wantIDs, id)
									}
									refRows.Close()
									if !slices.Equal(gotIDs, wantIDs) {
										t.Fatalf("audit parity mismatch (actor=%v act=%v rt=%v ri=%v res=%v cur=%v): got=%v want=%v",
											actor, act, rt, ri, res, cur, gotIDs, wantIDs)
									}
								}
							}
						}
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ListPlatformAuditLogsPage", func(t *testing.T) {
		tenants := []pgtype.Text{{Valid: false}, {String: tenantA, Valid: true}, {String: tenantB, Valid: true}}
		results := []pgtype.Text{{Valid: false}, {String: "success", Valid: true}, {String: "failure", Valid: true}}
		actions := []pgtype.Text{{Valid: false}, {String: "createInstance", Valid: true}, {String: "platformSetting", Valid: true}}

		if err := s.WithScopeTx(ctx, Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			for _, tid := range tenants {
				for _, res := range results {
					for _, act := range actions {
						gotRows, err := q.ListPlatformAuditLogsPage(ctx, sqlc.ListPlatformAuditLogsPageParams{
							TenantID:  tid,
							Action:    act,
							Result:    res,
							PageLimit: 20,
						})
						if err != nil {
							return err
						}
						gotIDs := make([]string, len(gotRows))
						for i, r := range gotRows {
							gotIDs[i] = r.ID
						}
						refRows, err := tx.Query(ctx, `
							SELECT id FROM audit_logs
							WHERE ($1::text IS NULL OR tenant_id = $1)
							  AND ($2::text IS NULL OR action = $2)
							  AND ($3::text IS NULL OR result = $3)
							ORDER BY created_at DESC, id DESC LIMIT 20`,
							tid, act, res)
						if err != nil {
							return err
						}
						var wantIDs []string
						for refRows.Next() {
							var id string
							if err := refRows.Scan(&id); err != nil {
								refRows.Close()
								return err
							}
							wantIDs = append(wantIDs, id)
						}
						refRows.Close()
						if !slices.Equal(gotIDs, wantIDs) {
							t.Fatalf("platform audit parity mismatch (tid=%v act=%v res=%v): got=%v want=%v",
								tid, act, res, gotIDs, wantIDs)
						}
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ListLLMUsageRequests_AllBranches", func(t *testing.T) {
		since := pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true}
		until := pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}

		cases := []sqlc.ListLLMUsageRequestsParams{
			{TenantID: tenantA, Since: since, Until: until, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, UserID: pgtype.Text{String: userA, Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, UserID: pgtype.Text{String: userC, Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, VirtualKeyID: pgtype.Text{String: "vk_1", Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, VirtualKeyID: pgtype.Text{String: "vk_1", Valid: true}, UserID: pgtype.Text{String: userA, Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, ProjectID: pgtype.Text{String: projA1, Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, RouteGroupID: pgtype.Text{String: "rg_1", Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, ProviderID: pgtype.Text{String: "prv_2", Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, Status: pgtype.Text{String: "denied", Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, ErrorClass: pgtype.Text{String: "upstream_http", Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, RetriedOnly: pgtype.Bool{Bool: true, Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, RetriedOnly: pgtype.Bool{Bool: true, Valid: true}, BeforeOccurredAt: pgtype.Timestamptz{Time: now.Add(-4 * time.Minute), Valid: true}, BeforeID: pgtype.Text{String: "ev_05", Valid: true}, PageLimit: 20},
			{TenantID: tenantA, Since: since, Until: until, ProjectID: pgtype.Text{String: projA1, Valid: true}, BeforeOccurredAt: pgtype.Timestamptz{Time: now.Add(-10 * time.Minute), Valid: true}, BeforeID: pgtype.Text{String: "ev_02", Valid: true}, PageLimit: 20},
		}

		if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			for idx, p := range cases {
				gotRows, err := q.ListLLMUsageRequests(ctx, p)
				if err != nil {
					return err
				}
				gotIDs := make([]string, len(gotRows))
				for i, r := range gotRows {
					gotIDs[i] = r.EventID
				}
				refRows, err := tx.Query(ctx, `
					SELECT e.event_id FROM llm_usage_events e
					WHERE e.tenant_id = $1 AND e.occurred_at >= $2 AND e.occurred_at < $3
					  AND ($4::text IS NULL OR e.project_id = $4)
					  AND ($5::text IS NULL OR e.user_id = $5)
					  AND ($6::text IS NULL OR e.status = $6)
					  AND ($7::text IS NULL OR e.provider_id = $7)
					  AND ($8::text IS NULL OR e.route_group_id = $8)
					  AND ($9::text IS NULL OR e.virtual_key_id = $9)
					  AND ($10::text IS NULL OR e.error_class = $10)
					  AND ($11::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($11::timestamptz, $12::text))
					  AND (NOT coalesce($13::boolean, false) OR EXISTS (
					      SELECT 1 FROM llm_attempts r
					      WHERE r.tenant_id = e.tenant_id AND r.request_id = e.request_id AND r.attempt_no = 2
					  ))
					ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $14`,
					p.TenantID, p.Since, p.Until, p.ProjectID, p.UserID, p.Status, p.ProviderID, p.RouteGroupID,
					p.VirtualKeyID, p.ErrorClass, p.BeforeOccurredAt, p.BeforeID, p.RetriedOnly, p.PageLimit)
				if err != nil {
					return err
				}
				var wantIDs []string
				for refRows.Next() {
					var id string
					if err := refRows.Scan(&id); err != nil {
						refRows.Close()
						return err
					}
					wantIDs = append(wantIDs, id)
				}
				refRows.Close()
				if !slices.Equal(gotIDs, wantIDs) {
					t.Fatalf("case %d parity mismatch: got=%v want=%v (params=%+v)", idx, gotIDs, wantIDs, p)
				}
			}

			retriedAll, err := q.ListLLMUsageRequests(ctx, sqlc.ListLLMUsageRequestsParams{
				TenantID: tenantA, Since: since, Until: until, RetriedOnly: pgtype.Bool{Bool: true, Valid: true}, PageLimit: 20,
			})
			if err != nil {
				return err
			}
			retriedAllIDs := make([]string, len(retriedAll))
			for i, r := range retriedAll {
				retriedAllIDs[i] = r.EventID
			}
			if !slices.Equal(retriedAllIDs, []string{"ev_05", "ev_07", "ev_04"}) {
				t.Fatalf("retried boundary parity mismatch: got=%v want=[ev_05 ev_07 ev_04]", retriedAllIDs)
			}

			retriedCursor, err := q.ListLLMUsageRequests(ctx, sqlc.ListLLMUsageRequestsParams{
				TenantID:         tenantA,
				Since:            since,
				Until:            until,
				RetriedOnly:      pgtype.Bool{Bool: true, Valid: true},
				BeforeOccurredAt: pgtype.Timestamptz{Time: now.Add(-4 * time.Minute), Valid: true},
				BeforeID:         pgtype.Text{String: "ev_05", Valid: true},
				PageLimit:        20,
			})
			if err != nil {
				return err
			}
			retriedCursorIDs := make([]string, len(retriedCursor))
			for i, r := range retriedCursor {
				retriedCursorIDs[i] = r.EventID
			}
			if !slices.Equal(retriedCursorIDs, []string{"ev_07", "ev_04"}) {
				t.Fatalf("retried cursor boundary parity mismatch: got=%v want=[ev_07 ev_04]", retriedCursorIDs)
			}

			batch, err := q.SummarizeInstanceLLMLedgerForEvalBatch(ctx, sqlc.SummarizeInstanceLLMLedgerForEvalBatchParams{
				TenantID:    tenantA,
				InstanceIds: []string{inst1, inst2, ""},
			})
			if err != nil {
				return err
			}
			byInst := map[string]sqlc.SummarizeInstanceLLMLedgerForEvalBatchRow{}
			for _, r := range batch {
				byInst[r.InstanceID] = r
			}
			if len(byInst) != 2 || byInst[inst1].RequestCount != 2 || byInst[inst2].RequestCount != 1 || byInst[inst2].ErrorCount != 1 {
				t.Fatalf("SummarizeInstanceLLMLedgerForEvalBatch unexpected: %+v", byInst)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ListDuplicateImageBuildTagWinners", func(t *testing.T) {
		if err := s.WithScopeTx(ctx, Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			var gotAll []sqlc.ListDuplicateImageBuildTagWinnersRow
			var afterT, afterImg, afterTag pgtype.Text
			for {
				page, err := q.ListDuplicateImageBuildTagWinners(ctx, sqlc.ListDuplicateImageBuildTagWinnersParams{
					AfterTenantID:      afterT,
					AfterCustomImageID: afterImg,
					AfterImageTag:      afterTag,
					MaxRows:            2,
				})
				if err != nil {
					return err
				}
				gotAll = append(gotAll, page...)
				if len(page) < 2 {
					break
				}
				last := page[len(page)-1]
				afterT = pgtype.Text{String: last.TenantID, Valid: true}
				afterImg = pgtype.Text{String: last.CustomImageID, Valid: true}
				afterTag = pgtype.Text{String: last.ImageTag, Valid: true}
			}

			refRows, err := tx.Query(ctx, `
				WITH winners AS (
				    SELECT DISTINCT ON (b.tenant_id, b.custom_image_id, b.image_tag)
				           b.id, b.tenant_id, b.custom_image_id, b.image_ref, b.image_tag
				    FROM custom_image_builds b
				    WHERE b.status = 'succeeded' AND b.image_tag <> '' AND b.image_ref <> ''
				    ORDER BY b.tenant_id, b.custom_image_id, b.image_tag, COALESCE(b.finished_at, b.created_at) DESC, b.id DESC
				)
				SELECT w.id, w.tenant_id, w.custom_image_id, w.image_ref, w.image_tag
				FROM winners w
				WHERE EXISTS (
				    SELECT 1 FROM custom_image_builds older
				    WHERE older.tenant_id = w.tenant_id
				      AND older.custom_image_id = w.custom_image_id
				      AND older.image_tag = w.image_tag
				      AND older.id <> w.id
				      AND older.image_ref <> w.image_ref
				)
				ORDER BY w.tenant_id, w.custom_image_id, w.image_tag`)
			if err != nil {
				return err
			}
			defer refRows.Close()
			var wantAll []sqlc.ListDuplicateImageBuildTagWinnersRow
			for refRows.Next() {
				var r sqlc.ListDuplicateImageBuildTagWinnersRow
				if err := refRows.Scan(&r.ID, &r.TenantID, &r.CustomImageID, &r.ImageRef, &r.ImageTag); err != nil {
					return err
				}
				wantAll = append(wantAll, r)
			}
			if !slices.Equal(gotAll, wantAll) {
				t.Fatalf("duplicate winners parity mismatch:\ngot:  %+v\nwant: %+v", gotAll, wantAll)
			}
			if len(gotAll) != 4 {
				t.Fatalf("expected 4 duplicate tag winners, got %d: %+v", len(gotAll), gotAll)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ListVisibleInstanceEventsAfter", func(t *testing.T) {
		projectSets := [][]string{
			nil,
			{},
			{projA1},
			{projA1, projA1},
			{projA1, projA2},
			{projA2, projA3},
		}
		users := []string{userA, userB, userC}
		limits := []int32{2, 20}

		if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
				return err
			}
			for _, allVis := range []bool{false, true} {
				for _, superAdm := range []bool{false, true} {
					for _, u := range users {
						for _, admProjs := range projectSets {
							for _, memProjs := range projectSets {
								for _, lim := range limits {
									gotRows, err := q.ListVisibleInstanceEventsAfter(ctx, sqlc.ListVisibleInstanceEventsAfterParams{
										TenantID:       tenantA,
										AfterSeq:       0,
										AllVisible:     allVis,
										AdminProjects:  admProjs,
										UserID:         u,
										SuperAdmin:     superAdm,
										MemberProjects: memProjs,
										MaxRows:        lim,
									})
									if err != nil {
										return err
									}
									gotSeqs := make([]int64, len(gotRows))
									for i, r := range gotRows {
										gotSeqs[i] = r.Seq
									}
									refRows, err := tx.Query(ctx, `
										SELECT seq FROM instance_events
										WHERE tenant_id = $1 AND seq > 0
										  AND (
										    $2::boolean
										    OR project_id = ANY($3::text[])
										    OR (owner_id = $4 AND ($5::boolean OR project_id = ANY($6::text[])))
										    OR previous_owner_id = $4
										  )
										ORDER BY seq LIMIT $7`,
										tenantA, allVis, admProjs, u, superAdm, memProjs, lim)
									if err != nil {
										return err
									}
									var wantSeqs []int64
									for refRows.Next() {
										var seq int64
										if err := refRows.Scan(&seq); err != nil {
											refRows.Close()
											return err
										}
										wantSeqs = append(wantSeqs, seq)
									}
									refRows.Close()
									if !slices.Equal(gotSeqs, wantSeqs) {
										t.Fatalf("SSE visibility parity mismatch (all=%v super=%v user=%s adm=%v mem=%v lim=%d): got=%v want=%v",
											allVis, superAdm, u, admProjs, memProjs, lim, gotSeqs, wantSeqs)
									}
								}
							}
						}
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

type explainPlanNode struct {
	NodeType          string            `json:"Node Type"`
	RelationName      string            `json:"Relation Name"`
	IndexName         string            `json:"Index Name"`
	ActualRows        float64           `json:"Actual Rows"`
	ActualLoops       float64           `json:"Actual Loops"`
	SharedHitBlocks   int64             `json:"Shared Hit Blocks"`
	SharedReadBlocks  int64             `json:"Shared Read Blocks"`
	HeapFetches       int64             `json:"Heap Fetches"`
	TempReadBlocks    int64             `json:"Temp Read Blocks"`
	TempWrittenBlocks int64             `json:"Temp Written Blocks"`
	SortSpaceType     string            `json:"Sort Space Type"`
	Plans             []explainPlanNode `json:"Plans"`
}

type explainResult struct {
	Plan          explainPlanNode `json:"Plan"`
	ExecutionTime float64         `json:"Execution Time"`
}

type explainSummary struct {
	ExecutionMs               float64
	SharedBuffers             int64
	TempBlocks                int64
	TopNodes                  string
	HasSeqScan                map[string]bool
	HasDiskSort               bool
	IndexesUsed               map[string]bool
	IndexOnlyHeapFetches      map[string]int64
	IndexOnlyHeapFetchCredit  map[string]int64
	TotalIndexOnlyHeapFetches int64
	RawText                   string
}

type benchCaseExpectation struct {
	name         string
	noSeqTables  []string
	wantAnyIndex []string
	maxBuffers   int64
}

func walkExplainNode(n explainPlanNode, sum *explainSummary, nodes *[]string) {
	if n.ActualLoops > 0 {
		label := n.NodeType
		if n.IndexName != "" {
			label += "(" + n.IndexName + ")"
			sum.IndexesUsed[n.IndexName] = true
		} else if n.RelationName != "" {
			label += "(" + n.RelationName + ")"
		}
		*nodes = append(*nodes, label)
		if n.NodeType == "Seq Scan" && n.RelationName != "" {
			sum.HasSeqScan[n.RelationName] = true
		}
		if n.NodeType == "Index Only Scan" && n.IndexName != "" && n.HeapFetches > 0 {
			sum.IndexOnlyHeapFetches[n.IndexName] += n.HeapFetches
			sum.TotalIndexOnlyHeapFetches += n.HeapFetches
			var childBuffers int64
			for _, child := range n.Plans {
				if child.ActualLoops > 0 {
					childBuffers += max(int64(0), child.SharedHitBlocks) + max(int64(0), child.SharedReadBlocks)
				}
			}
			nodeBuffers := max(int64(0), n.SharedHitBlocks) + max(int64(0), n.SharedReadBlocks)
			selfBuffers := max(int64(0), nodeBuffers-childBuffers)
			sum.IndexOnlyHeapFetchCredit[n.IndexName] += min(n.HeapFetches, selfBuffers)
		}
		if strings.EqualFold(n.SortSpaceType, "Disk") {
			sum.HasDiskSort = true
		}
	}
	for _, child := range n.Plans {
		walkExplainNode(child, sum, nodes)
	}
}

func summarizeExplainResult(res explainResult, raw string) explainSummary {
	sum := explainSummary{
		ExecutionMs:              res.ExecutionTime,
		SharedBuffers:            res.Plan.SharedHitBlocks + res.Plan.SharedReadBlocks,
		TempBlocks:               res.Plan.TempReadBlocks + res.Plan.TempWrittenBlocks,
		HasSeqScan:               map[string]bool{},
		IndexesUsed:              map[string]bool{},
		IndexOnlyHeapFetches:     map[string]int64{},
		IndexOnlyHeapFetchCredit: map[string]int64{},
		RawText:                  raw,
	}
	var nodes []string
	walkExplainNode(res.Plan, &sum, &nodes)
	if len(nodes) > 4 {
		nodes = nodes[:4]
	}
	sum.TopNodes = strings.Join(nodes, " -> ")
	return sum
}

func creditedIndexOnlyBuffers(got explainSummary, wantAnyIndex []string) (rawHeapFetches, credit int64) {
	seen := make(map[string]struct{}, len(wantAnyIndex))
	for _, idxName := range wantAnyIndex {
		if idxName == "" {
			continue
		}
		if _, dup := seen[idxName]; dup {
			continue
		}
		seen[idxName] = struct{}{}
		rawHeapFetches += got.IndexOnlyHeapFetches[idxName]
		credit += got.IndexOnlyHeapFetchCredit[idxName]
	}
	return rawHeapFetches, min(credit, max(int64(0), got.SharedBuffers))
}

func checkExplainBenchCase(exp benchCaseExpectation, got explainSummary) []string {
	var errs []string
	for _, tbl := range exp.noSeqTables {
		if got.HasSeqScan[tbl] {
			errs = append(errs, fmt.Sprintf("%s AFTER still did Seq Scan on %s (plan: %s)", exp.name, tbl, got.TopNodes))
		}
	}
	if len(exp.wantAnyIndex) > 0 {
		matched := false
		for _, idxName := range exp.wantAnyIndex {
			if got.IndexesUsed[idxName] {
				matched = true
				break
			}
		}
		if !matched {
			errs = append(errs, fmt.Sprintf("%s AFTER did not use any expected index %v (used=%v, plan=%s)", exp.name, exp.wantAnyIndex, got.IndexesUsed, got.TopNodes))
		}
	}
	if got.HasDiskSort {
		errs = append(errs, fmt.Sprintf("%s AFTER spilled sort to disk (temp=%d, plan: %s)", exp.name, got.TempBlocks, got.TopNodes))
	}
	rawHF, credit := creditedIndexOnlyBuffers(got, exp.wantAnyIndex)
	adjustedBuffers := max(int64(0), got.SharedBuffers-credit)
	if adjustedBuffers > exp.maxBuffers {
		errs = append(errs, fmt.Sprintf("%s AFTER buffers=%d (adjusted=%d, heap_fetches=%d, credited=%d) exceeds cap=%d (time=%.3fms, plan=%s)",
			exp.name, got.SharedBuffers, adjustedBuffers, rawHF, credit, exp.maxBuffers, got.ExecutionMs, got.TopNodes))
	}
	return errs
}

func runPreparedExplain(ctx context.Context, t *testing.T, tx pgx.Tx, stmtName, prepareSQL, executeSQL string) explainSummary {
	t.Helper()
	if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
		t.Fatalf("set force_generic_plan: %v", err)
	}
	if _, err := tx.Exec(ctx, "PREPARE "+stmtName+" AS "+prepareSQL); err != nil {
		t.Fatalf("prepare %s: %v\nSQL:\n%s", stmtName, err, prepareSQL)
	}
	defer func() {
		_, _ = tx.Exec(ctx, "DEALLOCATE "+stmtName)
	}()
	warmRows, err := tx.Query(ctx, "EXECUTE "+stmtName+executeSQL)
	if err != nil {
		t.Fatalf("warmup %s: %v", stmtName, err)
	}
	for warmRows.Next() {
	}
	if err := warmRows.Err(); err != nil {
		warmRows.Close()
		t.Fatalf("warmup err %s: %v", stmtName, err)
	}
	warmRows.Close()

	var raw string
	if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) EXECUTE "+stmtName+executeSQL).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", stmtName, err)
	}
	var parsed []explainResult
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || len(parsed) == 0 {
		t.Fatalf("unmarshal explain %s: %v\nraw=%s", stmtName, err, raw)
	}
	return summarizeExplainResult(parsed[0], raw)
}

func TestPerf10WHPG18ExplainAnalyzeBenchmarks(t *testing.T) {
	s, dbURL := startPostgres(t)
	ctx := context.Background()
	tenantA, _, userA := seed(t, s)
	userQuiet := ids.New(ids.User)
	projA1 := ids.New(ids.Project)
	projA2 := ids.New(ids.Project)
	rtvID := ids.New(ids.RuntimeVersion)
	tgtID := ids.New(ids.Target)
	nodeID := ids.New(ids.Node)
	evalInst := ids.New(ids.Instance)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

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
		{`INSERT INTO users (id, email, name, status, kind) VALUES ($1, 'quiet@example.com', 'Quiet', 'active', 'human')`, []any{userQuiet}},
		{`INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $3, 'P1', 'p1'), ($2, $3, 'P2', 'p2')`, []any{projA1, projA2, tenantA}},
		{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default) VALUES ($1, '1.0.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001', '1.0.0', 'published', true)`, []any{rtvID}},
		{`INSERT INTO execution_targets (id, tenant_id, name, type, role, access_mode) VALUES ($1, $2, 'tgt', 'docker', 'instances', 'agent')`, []any{tgtID, tenantA}},
		{`INSERT INTO target_nodes (id, tenant_id, target_id, hostname, firewall_healthy, firewall_status) VALUES ($1, $2, $3, 'node-1', true, 'healthy')`, []any{nodeID, tenantA, tgtID}},
		{`INSERT INTO custom_images (id, tenant_id, key, name) SELECT 'cim_b_' || lpad(g::text, 4, '0'), $1, 'ci-b-' || g::text, 'CI ' || g::text FROM generate_series(1, 200) AS g`, []any{tenantA}},
		{`INSERT INTO custom_image_revisions (tenant_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status) SELECT $1, 'cim_b_' || lpad(g::text, 4, '0'), 1, '{}'::jsonb, repeat('a', 64), 'FROM scratch', 'not_required' FROM generate_series(1, 200) AS g`, []any{tenantA}},
	} {
		if _, err := adminConn.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed base metadata (%s): %v", stmt.sql, err)
		}
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO llm_usage_events (
			event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
			virtual_key_id, target_scope, provider_id, route_group_id, requested_model, served_model,
			input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_status, status,
			error_class, method, protocol_path, status_code, latency_ms, bytes_in, bytes_out,
			client_aborted, cost_amount, cost_currency, cost_status, cost_source, occurred_at
		)
		SELECT
			'ev_' || lpad(g::text, 7, '0'),
			'request_terminal',
			'rq_' || lpad(g::text, 7, '0'),
			$1,
			CASE WHEN g % 10 = 0 THEN $2 WHEN g % 10 = 1 THEN $3 ELSE 'prj_other_' || (g % 10)::text END,
			CASE WHEN g <= 23 THEN $4 ELSE 'usr_busy_' || (g % 80)::text END,
			CASE WHEN g <= 150 THEN $5 ELSE '' END,
			CASE WHEN g <= 150 THEN 'instance' ELSE 'virtual_key' END,
			CASE WHEN g <= 150 THEN NULL ELSE 'vk_' || (g % 50)::text END,
			'tenant',
			'prv_' || (g % 20)::text,
			'rg_' || (g % 25)::text,
			'claude-sonnet-4-5',
			'claude-sonnet-4-5',
			1000, 200, 50, 10,
			'complete', 'succeeded', 'none', 'POST', 'messages',
			200, 150, 512, 1024, false, 0.0125, 'USD', 'estimated', 'catalog',
			$6::timestamptz - ((g::numeric / 150000.0) * 30 * 86400) * interval '1 second'
		FROM generate_series(1, 150000) AS g
	`, tenantA, projA1, projA2, userQuiet, evalInst, now); err != nil {
		t.Fatalf("seed 150k llm_usage_events: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO llm_attempts (
			attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind,
			target_scope, route_group_id, revision_id, provider_id, account_id, requested_model,
			status, error_class, status_code, wrote, first_byte_ms, latency_ms, started_at, finished_at
		)
		SELECT
			'att1_' || lpad(g::text, 6, '0'),
			$1,
			'rq_' || lpad((g * 3)::text, 7, '0'),
			1,
			$2, $3, '', 'virtual_key',
			'tenant', 'rg_1', 'rev_1', 'prv_1', 'acc_1', 'claude-sonnet-4-5',
			'succeeded', 'none', 200, true, 10, 50,
			$4::timestamptz - (((g * 3)::numeric / 150000.0) * 30 * 86400) * interval '1 second',
			$4::timestamptz - (((g * 3)::numeric / 150000.0) * 30 * 86400) * interval '1 second'
		FROM generate_series(1, 50000) AS g
	`, tenantA, projA1, userA, now); err != nil {
		t.Fatalf("seed 50k attempt_no=1 llm_attempts: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO llm_attempts (
			attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind,
			target_scope, route_group_id, revision_id, provider_id, account_id, requested_model,
			status, error_class, status_code, wrote, first_byte_ms, latency_ms, started_at, finished_at
		)
		SELECT
			'att2_' || lpad(g::text, 6, '0'),
			$1,
			'rq_' || lpad((g * 30)::text, 7, '0'),
			2,
			$2, $3, '', 'virtual_key',
			'tenant', 'rg_1', 'rev_1', 'prv_1', 'acc_2', 'claude-sonnet-4-5',
			'succeeded', 'none', 200, true, 10, 50,
			$4::timestamptz - (((g * 30)::numeric / 150000.0) * 30 * 86400) * interval '1 second',
			$4::timestamptz - (((g * 30)::numeric / 150000.0) * 30 * 86400) * interval '1 second'
		FROM generate_series(1, 5000) AS g
	`, tenantA, projA1, userA, now); err != nil {
		t.Fatalf("seed 5k retried llm_attempts: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO audit_logs (
			id, tenant_id, actor_type, actor_id, actor_role, action, resource_type, resource_id, result, created_at
		)
		SELECT
			'aud_' || lpad(g::text, 7, '0'),
			$1,
			'user',
			CASE WHEN g % 3000 = 0 THEN $2 ELSE 'usr_aud_' || (g % 80)::text END,
			'member',
			CASE WHEN g % 3750 = 0 THEN 'rareAction' ELSE 'action_' || (g % 40)::text END,
			'instance',
			'ins_' || (g % 5000)::text,
			CASE WHEN g % 2000 = 0 THEN 'failure' ELSE 'success' END,
			$3::timestamptz - (g * interval '1 second')
		FROM generate_series(1, 150000) AS g
	`, tenantA, userQuiet, now); err != nil {
		t.Fatalf("seed 150k audit_logs: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO custom_image_builds (
			id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform,
			trigger, status, image_ref, image_tag, created_at, finished_at
		)
		SELECT
			'cib_' || lpad(g::text, 6, '0'),
			$1, 'cim_b_' || lpad(((g % 200) + 1)::text, 4, '0'), 1, $2,
			'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001',
			'linux/amd64',
			'manual',
			CASE WHEN g <= 35000 THEN 'succeeded' ELSE 'failed' END,
			CASE WHEN g <= 35000 THEN 'ghcr.io/opengent/c@sha256:' || lpad(g::text, 64, '0') ELSE '' END,
			CASE WHEN g <= 35000 THEN 'r1-1.0.' || g::text || '-amd64' ELSE '' END,
			$3::timestamptz - (g * interval '1 second'),
			$3::timestamptz - (g * interval '1 second')
		FROM generate_series(1, 40000) AS g
	`, tenantA, rtvID, now); err != nil {
		t.Fatalf("seed 40k custom_image_builds: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `ALTER TABLE agent_instances DISABLE TRIGGER agent_instances_events`); err != nil {
		t.Fatalf("disable trigger: %v", err)
	}
	if _, err := adminConn.Exec(ctx, `
		INSERT INTO agent_instances (
			id, tenant_id, project_id, owner_id, name, state, target_id, node_id, instance_class,
			cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, tunnel_cert_serial,
			pinned, environment_id_status, environment_id_run_op_id, created_at, last_active_at
		)
		SELECT
			'ins_' || lpad(g::text, 6, '0'),
			$1, $2, $3,
			'inst-' || g::text,
			CASE
				WHEN g % 2 = 0 THEN 'purged'
				WHEN g <= 100 THEN 'running'
				WHEN g <= 5000 THEN 'archived'
				WHEN g <= 10000 THEN 'hibernated'
				WHEN g <= 10040 THEN 'hibernated'
				ELSE 'running'
			END,
			$4,
			CASE
				WHEN g % 2 = 0 THEN NULL
				WHEN g <= 100 THEN NULL
				ELSE $5
			END,
			'standard',
			1000, 1073741824, 10737418240, $6, 'img',
			CASE
				WHEN g % 2 = 0 AND g % 10 = 0 THEN 'stale_cert_' || g::text
				WHEN g % 2 = 1 AND g <= 100 THEN 'cert_' || g::text
				ELSE ''
			END,
			CASE WHEN g % 2 = 1 AND g > 5000 AND g <= 10000 THEN true ELSE false END,
			CASE WHEN g % 2 = 1 AND g <= 10 THEN 'confirming' ELSE 'applied' END,
			CASE WHEN g % 2 = 1 AND g <= 10 THEN 'op_' || g::text ELSE NULL END,
			CASE WHEN g % 2 = 1 AND g > 10000 AND g <= 10040 THEN $7::timestamptz - interval '60 days' ELSE $7::timestamptz - interval '1 day' END,
			CASE WHEN g % 2 = 1 AND g > 10000 AND g <= 10040 THEN $7::timestamptz - interval '60 days' ELSE $7::timestamptz END
		FROM generate_series(1, 50000) AS g
	`, tenantA, projA1, userA, tgtID, nodeID, rtvID, now); err != nil {
		t.Fatalf("seed 50k agent_instances: %v", err)
	}
	if _, err := adminConn.Exec(ctx, `ALTER TABLE agent_instances ENABLE TRIGGER agent_instances_events`); err != nil {
		t.Fatalf("enable trigger: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `
		INSERT INTO instance_events (tenant_id, project_id, instance_id, owner_id, type, data)
		SELECT $1,
		       CASE WHEN g % 10 = 0 THEN $2 ELSE 'prj_ev_' || (g % 10)::text END,
		       'ins_' || (g % 1000)::text,
		       'usr_ev_' || (g % 80)::text,
		       'instance.updated',
		       '{}'::jsonb
		FROM generate_series(1, 120000) AS g
	`, tenantA, projA1); err != nil {
		t.Fatalf("seed 120k instance_events: %v", err)
	}

	for _, tbl := range []string{"llm_usage_events", "llm_attempts", "audit_logs", "custom_image_builds", "agent_instances", "instance_events"} {
		if _, err := adminConn.Exec(ctx, "VACUUM (DISABLE_PAGE_SKIPPING, FREEZE, ANALYZE) "+tbl); err != nil {
			t.Fatalf("vacuum analyze %s: %v", tbl, err)
		}
	}

	type benchCase struct {
		name         string
		scope        Scope
		afterSQL     string
		afterExec    string
		beforeSQL    string
		beforeExec   string
		noSeqTables  []string
		wantAnyIndex []string
		maxBuffers   int64
	}

	qStr := func(v string) string { return "'" + v + "'" }
	tsStr := func(v time.Time) string { return "'" + v.UTC().Format(time.RFC3339) + "'::timestamptz" }
	since24h := now.Add(-24 * time.Hour)
	untilNow := now.Add(time.Minute)

	budgetProjectSQL := `
		SELECT
			coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= $1 AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision,
			coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= $2 AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision,
			coalesce(sum(coalesce(input_tokens, 0) + coalesce(output_tokens, 0) + coalesce(cache_read_tokens, 0) + coalesce(cache_write_tokens, 0)) FILTER (WHERE occurred_at >= $1), 0)::bigint
		FROM llm_usage_events
		WHERE tenant_id = $3 AND project_id = $4 AND occurred_at >= $2
		  AND ($5::timestamptz IS NULL OR occurred_at < $5::timestamptz)`

	budgetVKeySQL := `
		SELECT
			coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= $1 AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision,
			coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= $2 AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision,
			coalesce(sum(coalesce(input_tokens, 0) + coalesce(output_tokens, 0) + coalesce(cache_read_tokens, 0) + coalesce(cache_write_tokens, 0)) FILTER (WHERE occurred_at >= $1), 0)::bigint
		FROM llm_usage_events
		WHERE tenant_id = $3 AND virtual_key_id = $4 AND occurred_at >= $2
		  AND ($5::timestamptz IS NULL OR occurred_at < $5::timestamptz)`

	legacyAuditSQL := `
		SELECT * FROM audit_logs
		WHERE tenant_id = $1
		  AND ($2::timestamptz IS NULL OR created_at >= $2)
		  AND ($3::timestamptz IS NULL OR created_at < $3)
		  AND ($4::text IS NULL OR actor_id = $4)
		  AND ($5::text IS NULL OR action = $5)
		  AND ($6::text IS NULL OR resource_type = $6)
		  AND ($7::text IS NULL OR resource_id = $7)
		  AND ($8::text IS NULL OR result = $8)
		  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
		ORDER BY created_at DESC, id DESC LIMIT $11`

	newAuditSQL := `
		WITH by_tenant AS (
			SELECT id, created_at FROM audit_logs
			WHERE tenant_id = $1 AND ($2::timestamptz IS NULL OR created_at >= $2) AND ($3::timestamptz IS NULL OR created_at < $3)
			  AND $4::text IS NULL AND $5::text IS NULL AND ($6::text IS NULL OR $7::text IS NULL) AND $8::text IS NULL
			  AND ($6::text IS NULL OR resource_type = $6) AND ($7::text IS NULL OR resource_id = $7)
			  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
			ORDER BY created_at DESC, id DESC LIMIT $11
		),
		by_resource AS (
			SELECT id, created_at FROM audit_logs
			WHERE $6::text IS NOT NULL AND $7::text IS NOT NULL AND tenant_id = $1 AND resource_type = $6 AND resource_id = $7
			  AND ($2::timestamptz IS NULL OR created_at >= $2) AND ($3::timestamptz IS NULL OR created_at < $3)
			  AND ($4::text IS NULL OR actor_id = $4) AND ($5::text IS NULL OR action = $5) AND ($8::text IS NULL OR result = $8)
			  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
			ORDER BY created_at DESC, id DESC LIMIT $11
		),
		by_action AS (
			SELECT id, created_at FROM audit_logs
			WHERE ($6::text IS NULL OR $7::text IS NULL) AND $5::text IS NOT NULL AND tenant_id = $1 AND action = $5
			  AND ($2::timestamptz IS NULL OR created_at >= $2) AND ($3::timestamptz IS NULL OR created_at < $3)
			  AND ($4::text IS NULL OR actor_id = $4) AND ($6::text IS NULL OR resource_type = $6) AND ($7::text IS NULL OR resource_id = $7)
			  AND ($8::text IS NULL OR result = $8)
			  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
			ORDER BY created_at DESC, id DESC LIMIT $11
		),
		by_failure AS (
			SELECT id, created_at FROM audit_logs
			WHERE ($6::text IS NULL OR $7::text IS NULL) AND $5::text IS NULL AND $8::text = 'failure'
			  AND tenant_id = $1 AND result = 'failure'
			  AND ($2::timestamptz IS NULL OR created_at >= $2) AND ($3::timestamptz IS NULL OR created_at < $3)
			  AND ($4::text IS NULL OR actor_id = $4) AND ($6::text IS NULL OR resource_type = $6) AND ($7::text IS NULL OR resource_id = $7)
			  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
			ORDER BY created_at DESC, id DESC LIMIT $11
		),
		by_actor AS (
			SELECT id, created_at FROM audit_logs
			WHERE ($6::text IS NULL OR $7::text IS NULL) AND $5::text IS NULL AND ($8::text IS NULL OR $8::text <> 'failure') AND $4::text IS NOT NULL
			  AND tenant_id = $1 AND actor_id = $4
			  AND ($2::timestamptz IS NULL OR created_at >= $2) AND ($3::timestamptz IS NULL OR created_at < $3)
			  AND ($6::text IS NULL OR resource_type = $6) AND ($7::text IS NULL OR resource_id = $7) AND ($8::text IS NULL OR result = $8)
			  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
			ORDER BY created_at DESC, id DESC LIMIT $11
		),
		by_result AS (
			SELECT id, created_at FROM audit_logs
			WHERE ($6::text IS NULL OR $7::text IS NULL) AND $5::text IS NULL AND $4::text IS NULL AND $8::text IS NOT NULL AND $8::text <> 'failure'
			  AND tenant_id = $1 AND result = $8
			  AND ($2::timestamptz IS NULL OR created_at >= $2) AND ($3::timestamptz IS NULL OR created_at < $3)
			  AND ($6::text IS NULL OR resource_type = $6) AND ($7::text IS NULL OR resource_id = $7)
			  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
			ORDER BY created_at DESC, id DESC LIMIT $11
		),
		page AS (
			SELECT id, created_at FROM by_tenant UNION ALL SELECT id, created_at FROM by_resource
			UNION ALL SELECT id, created_at FROM by_action UNION ALL SELECT id, created_at FROM by_failure
			UNION ALL SELECT id, created_at FROM by_actor UNION ALL SELECT id, created_at FROM by_result
		)
		SELECT a.* FROM page p JOIN audit_logs a ON a.tenant_id = $1 AND a.id = p.id ORDER BY a.created_at DESC, a.id DESC`

	legacyPlatformAuditSQL := `
		SELECT * FROM audit_logs
		WHERE ($1::text IS NULL OR tenant_id = $1)
		  AND ($2::timestamptz IS NULL OR created_at >= $2)
		  AND ($3::timestamptz IS NULL OR created_at < $3)
		  AND ($4::text IS NULL OR actor_id = $4)
		  AND ($5::text IS NULL OR action = $5)
		  AND ($6::text IS NULL OR resource_type = $6)
		  AND ($7::text IS NULL OR resource_id = $7)
		  AND ($8::text IS NULL OR result = $8)
		  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
		ORDER BY created_at DESC, id DESC LIMIT $11`

	newPlatformAuditSQL := `
		WITH p_by_failure AS (
			SELECT id, created_at FROM audit_logs
			WHERE $1::text IS NULL AND $8::text = 'failure' AND result = 'failure'
			  AND ($2::timestamptz IS NULL OR created_at >= $2) AND ($3::timestamptz IS NULL OR created_at < $3)
			  AND ($4::text IS NULL OR actor_id = $4) AND ($5::text IS NULL OR action = $5)
			  AND ($6::text IS NULL OR resource_type = $6) AND ($7::text IS NULL OR resource_id = $7)
			  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
			ORDER BY created_at DESC, id DESC LIMIT $11
		),
		p_all AS (
			SELECT id, created_at FROM audit_logs
			WHERE $1::text IS NULL AND ($8::text IS NULL OR $8::text <> 'failure')
			  AND ($2::timestamptz IS NULL OR created_at >= $2) AND ($3::timestamptz IS NULL OR created_at < $3)
			  AND ($4::text IS NULL OR actor_id = $4) AND ($5::text IS NULL OR action = $5)
			  AND ($6::text IS NULL OR resource_type = $6) AND ($7::text IS NULL OR resource_id = $7)
			  AND ($8::text IS NULL OR result = $8)
			  AND ($9::timestamptz IS NULL OR (created_at, id) < ($9::timestamptz, $10::text))
			ORDER BY created_at DESC, id DESC LIMIT $11
		),
		page AS (SELECT id, created_at FROM p_by_failure UNION ALL SELECT id, created_at FROM p_all)
		SELECT a.* FROM page p JOIN audit_logs a ON a.id = p.id ORDER BY a.created_at DESC, a.id DESC`

	legacyLLMReqSQL := `
		WITH page_all AS (
			SELECT e.event_id, e.request_id, e.tenant_id, e.occurred_at FROM llm_usage_events e
			WHERE coalesce($1::boolean, false) = false
			  AND e.tenant_id = $2 AND e.occurred_at >= $3 AND e.occurred_at < $4
			  AND ($5::text IS NULL OR e.project_id = $5)
			  AND ($6::text[] IS NULL OR e.project_id = ANY($6::text[]))
			  AND ($7::text IS NULL OR e.user_id = $7)
			  AND ($8::text IS NULL OR strpos(lower(coalesce(e.requested_model, '')), lower($8)) > 0)
			  AND ($9::text IS NULL OR $9::text = 'succeeded')
			  AND ($9::text IS NULL OR e.status = $9)
			  AND ($10::text IS NULL OR e.provider_id = $10)
			  AND ($11::text IS NULL OR e.route_group_id = $11)
			  AND ($12::text IS NULL OR e.virtual_key_id = $12)
			  AND ($13::text IS NULL OR $13::text = 'none')
			  AND ($13::text IS NULL OR e.error_class = $13)
			  AND ($14::int IS NULL OR e.status_code = $14)
			  AND ($15::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($15::timestamptz, $16::text))
			ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $17
		),
		page_retried AS (
			SELECT e.event_id, e.request_id, e.tenant_id, e.occurred_at
			FROM llm_attempts r
			JOIN llm_usage_events e ON e.tenant_id = r.tenant_id AND e.request_id = r.request_id
			WHERE coalesce($1::boolean, false) = true
			  AND r.tenant_id = $2 AND r.attempt_no = 2
			  AND e.tenant_id = $2 AND e.occurred_at >= $3 AND e.occurred_at < $4
			ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $17
		)
		SELECT * FROM page_all UNION ALL SELECT * FROM page_retried`

	newLLMReqSQL := `
		WITH page_all AS (
			SELECT e.event_id, e.request_id, e.tenant_id, e.occurred_at FROM llm_usage_events e
			WHERE coalesce($1::boolean, false) = false
			  AND e.tenant_id = $2 AND e.occurred_at >= $3 AND e.occurred_at < $4
			  AND $5::text IS NULL AND ($6::text[] IS NULL OR e.project_id = ANY($6::text[]))
			  AND $7::text IS NULL
			  AND ($8::text IS NULL OR strpos(lower(coalesce(e.requested_model, '')), lower($8)) > 0)
			  AND ($9::text IS NULL OR $9::text = 'succeeded') AND ($9::text IS NULL OR e.status = $9)
			  AND $10::text IS NULL AND $11::text IS NULL AND $12::text IS NULL
			  AND ($13::text IS NULL OR $13::text = 'none') AND ($13::text IS NULL OR e.error_class = $13)
			  AND ($14::int IS NULL OR e.status_code = $14)
			  AND e.occurred_at <= COALESCE($15::timestamptz, 'infinity'::timestamptz)
			  AND ($15::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($15::timestamptz, $16::text))
			ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $17
		),
		page_virtual_key AS (
			SELECT e.event_id, e.request_id, e.tenant_id, e.occurred_at FROM llm_usage_events e
			WHERE coalesce($1::boolean, false) = false
			  AND ($13::text IS NULL OR $13::text = 'none') AND ($9::text IS NULL OR $9::text = 'succeeded')
			  AND $12::text IS NOT NULL
			  AND e.tenant_id = $2 AND e.virtual_key_id = $12 AND e.occurred_at >= $3 AND e.occurred_at < $4
			  AND ($5::text IS NULL OR e.project_id = $5) AND ($6::text[] IS NULL OR e.project_id = ANY($6::text[]))
			  AND ($7::text IS NULL OR e.user_id = $7) AND ($9::text IS NULL OR e.status = $9)
			  AND ($10::text IS NULL OR e.provider_id = $10) AND ($11::text IS NULL OR e.route_group_id = $11)
			  AND ($13::text IS NULL OR e.error_class = $13) AND ($14::int IS NULL OR e.status_code = $14)
			  AND e.occurred_at <= COALESCE($15::timestamptz, 'infinity'::timestamptz)
			  AND ($15::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($15::timestamptz, $16::text))
			ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $17
		),
		page_user AS (
			SELECT e.event_id, e.request_id, e.tenant_id, e.occurred_at FROM llm_usage_events e
			WHERE coalesce($1::boolean, false) = false
			  AND ($13::text IS NULL OR $13::text = 'none') AND ($9::text IS NULL OR $9::text = 'succeeded')
			  AND $12::text IS NULL AND $7::text IS NOT NULL
			  AND e.tenant_id = $2 AND e.user_id = $7 AND e.occurred_at >= $3 AND e.occurred_at < $4
			  AND ($5::text IS NULL OR e.project_id = $5) AND ($6::text[] IS NULL OR e.project_id = ANY($6::text[]))
			  AND ($9::text IS NULL OR e.status = $9) AND ($10::text IS NULL OR e.provider_id = $10)
			  AND ($11::text IS NULL OR e.route_group_id = $11) AND ($13::text IS NULL OR e.error_class = $13)
			  AND ($14::int IS NULL OR e.status_code = $14)
			  AND e.occurred_at <= COALESCE($15::timestamptz, 'infinity'::timestamptz)
			  AND ($15::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($15::timestamptz, $16::text))
			ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $17
		),
		page_project AS (
			SELECT e.event_id, e.request_id, e.tenant_id, e.occurred_at FROM llm_usage_events e
			WHERE coalesce($1::boolean, false) = false
			  AND ($13::text IS NULL OR $13::text = 'none') AND ($9::text IS NULL OR $9::text = 'succeeded')
			  AND $12::text IS NULL AND $7::text IS NULL AND $5::text IS NOT NULL
			  AND e.tenant_id = $2 AND e.project_id = $5 AND e.occurred_at >= $3 AND e.occurred_at < $4
			  AND ($6::text[] IS NULL OR e.project_id = ANY($6::text[]))
			  AND ($9::text IS NULL OR e.status = $9) AND ($10::text IS NULL OR e.provider_id = $10)
			  AND ($11::text IS NULL OR e.route_group_id = $11) AND ($13::text IS NULL OR e.error_class = $13)
			  AND ($14::int IS NULL OR e.status_code = $14)
			  AND e.occurred_at <= COALESCE($15::timestamptz, 'infinity'::timestamptz)
			  AND ($15::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($15::timestamptz, $16::text))
			ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $17
		),
		page_route_group AS (
			SELECT e.event_id, e.request_id, e.tenant_id, e.occurred_at FROM llm_usage_events e
			WHERE coalesce($1::boolean, false) = false
			  AND ($13::text IS NULL OR $13::text = 'none') AND ($9::text IS NULL OR $9::text = 'succeeded')
			  AND $12::text IS NULL AND $7::text IS NULL AND $5::text IS NULL AND $11::text IS NOT NULL
			  AND e.tenant_id = $2 AND e.route_group_id = $11 AND e.occurred_at >= $3 AND e.occurred_at < $4
			  AND ($6::text[] IS NULL OR e.project_id = ANY($6::text[]))
			  AND ($9::text IS NULL OR e.status = $9) AND ($10::text IS NULL OR e.provider_id = $10)
			  AND ($13::text IS NULL OR e.error_class = $13) AND ($14::int IS NULL OR e.status_code = $14)
			  AND e.occurred_at <= COALESCE($15::timestamptz, 'infinity'::timestamptz)
			  AND ($15::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($15::timestamptz, $16::text))
			ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $17
		),
		page_provider AS (
			SELECT e.event_id, e.request_id, e.tenant_id, e.occurred_at FROM llm_usage_events e
			WHERE coalesce($1::boolean, false) = false
			  AND ($13::text IS NULL OR $13::text = 'none') AND ($9::text IS NULL OR $9::text = 'succeeded')
			  AND $12::text IS NULL AND $7::text IS NULL AND $5::text IS NULL AND $11::text IS NULL AND $10::text IS NOT NULL
			  AND e.tenant_id = $2 AND e.provider_id = $10 AND e.occurred_at >= $3 AND e.occurred_at < $4
			  AND ($6::text[] IS NULL OR e.project_id = ANY($6::text[]))
			  AND ($9::text IS NULL OR e.status = $9) AND ($13::text IS NULL OR e.error_class = $13)
			  AND ($14::int IS NULL OR e.status_code = $14)
			  AND e.occurred_at <= COALESCE($15::timestamptz, 'infinity'::timestamptz)
			  AND ($15::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($15::timestamptz, $16::text))
			ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $17
		),
		page_retried AS (
			SELECT e.event_id, e.request_id, e.tenant_id, e.occurred_at
			FROM llm_attempts r
			JOIN llm_usage_events e ON e.tenant_id = r.tenant_id AND e.request_id = r.request_id
			WHERE coalesce($1::boolean, false) = true
			  AND r.tenant_id = $2 AND r.attempt_no = 2
			  AND e.tenant_id = $2 AND e.occurred_at >= $3 AND e.occurred_at < $4
			  AND e.occurred_at <= COALESCE($15::timestamptz, 'infinity'::timestamptz)
			  AND ($15::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($15::timestamptz, $16::text))
			ORDER BY e.occurred_at DESC, e.event_id DESC LIMIT $17
		)
		SELECT * FROM page_all
		UNION ALL SELECT * FROM page_virtual_key
		UNION ALL SELECT * FROM page_user
		UNION ALL SELECT * FROM page_project
		UNION ALL SELECT * FROM page_route_group
		UNION ALL SELECT * FROM page_provider
		UNION ALL SELECT * FROM page_retried`

	legacyEvalBatchSQL := `
		SELECT instance_id, count(*)::bigint, COALESCE(sum(input_tokens), 0)::bigint
		FROM llm_usage_events
		WHERE tenant_id = $1 AND instance_id = ANY($2::text[]) AND caller_kind = 'instance'
		GROUP BY instance_id`
	newEvalBatchSQL := `
		SELECT instance_id, count(*)::bigint, COALESCE(sum(input_tokens), 0)::bigint
		FROM llm_usage_events
		WHERE tenant_id = $1 AND instance_id = ANY($2::text[]) AND instance_id <> '' AND caller_kind = 'instance'
		GROUP BY instance_id`

	legacyDupTagsSQL := `
		WITH winners AS (
			SELECT DISTINCT ON (b.tenant_id, b.custom_image_id, b.image_tag)
			       b.id, b.tenant_id, b.custom_image_id, b.image_ref, b.image_tag
			FROM custom_image_builds b
			WHERE b.status = 'succeeded' AND b.image_tag <> '' AND b.image_ref <> ''
			ORDER BY b.tenant_id, b.custom_image_id, b.image_tag, COALESCE(b.finished_at, b.created_at) DESC, b.id DESC
		)
		SELECT w.id, w.tenant_id, w.custom_image_id, w.image_ref, w.image_tag
		FROM winners w
		WHERE ($1::text IS NULL OR (w.tenant_id, w.custom_image_id, w.image_tag) > ($1::text, $2::text, $3::text))
		  AND EXISTS (
			  SELECT 1 FROM custom_image_builds older
			  WHERE older.tenant_id = w.tenant_id AND older.custom_image_id = w.custom_image_id
			    AND older.image_tag = w.image_tag AND older.id <> w.id AND older.image_ref <> w.image_ref
		  )
		ORDER BY w.tenant_id, w.custom_image_id, w.image_tag LIMIT $4`

	newDupTagsSQL := `
		WITH dup_groups AS (
			SELECT b.tenant_id, b.custom_image_id, b.image_tag
			FROM custom_image_builds b
			WHERE b.image_tag <> ''
			  AND ($1::text IS NULL OR (b.tenant_id, b.custom_image_id, b.image_tag) > ($1::text, $2::text, $3::text))
			GROUP BY b.tenant_id, b.custom_image_id, b.image_tag
			HAVING bool_or(b.status = 'succeeded' AND b.image_ref <> '') AND min(b.image_ref) <> max(b.image_ref)
			ORDER BY b.tenant_id, b.custom_image_id, b.image_tag LIMIT $4
		)
		SELECT w.id, w.tenant_id, w.custom_image_id, w.image_ref, w.image_tag
		FROM dup_groups g
		CROSS JOIN LATERAL (
			SELECT b.id, b.tenant_id, b.custom_image_id, b.image_ref, b.image_tag
			FROM custom_image_builds b
			WHERE b.tenant_id = g.tenant_id AND b.custom_image_id = g.custom_image_id
			  AND b.image_tag = g.image_tag AND b.image_tag <> '' AND b.status = 'succeeded' AND b.image_ref <> ''
			ORDER BY COALESCE(b.finished_at, b.created_at) DESC, b.id DESC LIMIT 1
		) w
		ORDER BY w.tenant_id, w.custom_image_id, w.image_tag`

	untaggedSQL := `
		SELECT b.id, b.tenant_id, b.custom_image_id, b.revision, b.runtime_version_id, b.platform, b.image_ref,
		       COALESCE(b.finished_at, b.created_at)::timestamptz AS sort_at, rv.version AS runtime_version
		FROM custom_image_builds b
		JOIN runtime_versions rv ON rv.id = b.runtime_version_id
		WHERE b.status = 'succeeded' AND b.image_tag = '' AND b.image_ref <> ''
		  AND NOT EXISTS (
			  SELECT 1 FROM custom_image_builds newer
			  WHERE newer.tenant_id = b.tenant_id AND newer.custom_image_id = b.custom_image_id
			    AND newer.status = 'succeeded'
			    AND newer.image_tag = left('r' || b.revision::text || '-' || COALESCE(NULLIF(btrim(regexp_replace(rv.version, '[^A-Za-z0-9_.-]+', '-', 'g'), '-.'), ''), 'runtime') || '-' || CASE WHEN strpos(b.platform, '/') > 0 THEN substr(b.platform, strpos(b.platform, '/') + 1) ELSE '' END, 128)
			    AND (COALESCE(newer.finished_at, newer.created_at), newer.id) > (COALESCE(b.finished_at, b.created_at), b.id)
		  )
		  AND ($1::timestamptz IS NULL OR (COALESCE(b.finished_at, b.created_at), b.id) < ($1::timestamptz, $2::text))
		ORDER BY COALESCE(b.finished_at, b.created_at) DESC, b.id DESC LIMIT $3`

	tunnelEgressSQL := `
		SELECT id, tenant_id, project_id FROM agent_instances
		WHERE node_id IS NULL AND tunnel_cert_serial <> '' AND state = ANY($1::text[])
		ORDER BY id`

	reclaimSQL := `
		SELECT * FROM agent_instances
		WHERE state IN ('hibernated', 'stopped') AND NOT pinned
		  AND GREATEST(coalesce(last_active_at, '-infinity'), created_at) < $1
		  AND ($2::text IS NULL OR id > $2)
		ORDER BY id LIMIT $3`

	envConfirmSQL := `
		SELECT tenant_id, id, environment_id_run_op_id::text AS run_id FROM agent_instances
		WHERE state = 'running' AND environment_id_status = 'confirming' AND environment_id_run_op_id IS NOT NULL
		  AND (tenant_id, id) > ($1::text, $2::text)
		ORDER BY tenant_id, id LIMIT $3`

	legacyEventsSQL := `
		SELECT * FROM instance_events
		WHERE tenant_id = $1 AND seq > $2
		  AND ($3::boolean OR project_id = ANY($4::text[])
		       OR (owner_id = $5 AND ($6::boolean OR project_id = ANY($7::text[])))
		       OR previous_owner_id = $5)
		ORDER BY seq LIMIT $8`

	newEventsSQL := `
		WITH by_all AS (
			SELECT ie.seq FROM instance_events ie
			WHERE ie.tenant_id = $1 AND ie.seq > $2 AND $3::boolean
			  AND ($4::text[] IS NULL OR true) AND ($5::text IS NULL OR true)
			  AND ($6::boolean IS NULL OR true) AND ($7::text[] IS NULL OR true)
			ORDER BY ie.seq LIMIT $8
		),
		by_admin AS (
			SELECT e.seq FROM (
				SELECT DISTINCT ap.project_id FROM unnest($4::text[]) AS ap(project_id)
				WHERE NOT $3::boolean AND coalesce(cardinality($4::text[]), 0) > 0
			) p
			CROSS JOIN LATERAL (
				SELECT ie.seq FROM instance_events ie
				WHERE ie.tenant_id = $1 AND ie.project_id = p.project_id AND ie.seq > $2
				ORDER BY ie.seq LIMIT $8
			) e
		),
		by_owner AS (
			SELECT ie.seq FROM instance_events ie
			WHERE NOT $3::boolean AND ($6::boolean OR coalesce(cardinality($7::text[]), 0) > 0)
			  AND ie.tenant_id = $1 AND ie.owner_id = $5 AND ie.seq > $2
			  AND ($6::boolean OR ie.project_id = ANY($7::text[]))
			ORDER BY ie.seq LIMIT $8
		),
		by_prev_owner AS (
			SELECT ie.seq FROM instance_events ie
			WHERE NOT $3::boolean AND ie.tenant_id = $1 AND ie.previous_owner_id = $5 AND ie.seq > $2
			ORDER BY ie.seq LIMIT $8
		),
		visible AS (
			SELECT DISTINCT u.seq FROM (
				SELECT a.seq FROM by_all a UNION ALL SELECT ad.seq FROM by_admin ad
				UNION ALL SELECT o.seq FROM by_owner o UNION ALL SELECT po.seq FROM by_prev_owner po
			) u ORDER BY u.seq LIMIT $8
		)
		SELECT e.* FROM visible v JOIN instance_events e ON e.tenant_id = $1 AND e.seq = v.seq ORDER BY e.seq`

	tScope := Scope{TenantID: tenantA, UserID: userQuiet, ReadOnly: true}
	pScope := Scope{Platform: true, ReadOnly: true}

	cases := []benchCase{
		{
			name:         "1a_BudgetWindow_Project_30d",
			scope:        tScope,
			afterSQL:     budgetProjectSQL,
			afterExec:    fmt.Sprintf("(%s, %s, %s, %s, %s)", tsStr(dayStart), tsStr(monthStart), qStr(tenantA), qStr(projA1), tsStr(untilNow)),
			beforeSQL:    budgetProjectSQL,
			beforeExec:   fmt.Sprintf("(%s, %s, %s, %s, %s)", tsStr(dayStart), tsStr(monthStart), qStr(tenantA), qStr(projA1), tsStr(untilNow)),
			noSeqTables:  []string{"llm_usage_events"},
			wantAnyIndex: []string{"llm_usage_events_tenant_project_budget_cov"},
			maxBuffers:   1200,
		},
		{
			name:         "1b_BudgetWindow_Project_DailyOnly_1d",
			scope:        tScope,
			afterSQL:     budgetProjectSQL,
			afterExec:    fmt.Sprintf("(%s, %s, %s, %s, %s)", tsStr(dayStart), tsStr(dayStart), qStr(tenantA), qStr(projA1), tsStr(untilNow)),
			beforeSQL:    budgetProjectSQL,
			beforeExec:   fmt.Sprintf("(%s, %s, %s, %s, %s)", tsStr(dayStart), tsStr(monthStart), qStr(tenantA), qStr(projA1), tsStr(untilNow)),
			noSeqTables:  []string{"llm_usage_events"},
			wantAnyIndex: []string{"llm_usage_events_tenant_project_budget_cov"},
			maxBuffers:   250,
		},
		{
			name:         "1c_BudgetWindow_VirtualKey_30d",
			scope:        tScope,
			afterSQL:     budgetVKeySQL,
			afterExec:    fmt.Sprintf("(%s, %s, %s, 'vk_7', %s)", tsStr(dayStart), tsStr(monthStart), qStr(tenantA), tsStr(untilNow)),
			beforeSQL:    budgetVKeySQL,
			beforeExec:   fmt.Sprintf("(%s, %s, %s, 'vk_7', %s)", tsStr(dayStart), tsStr(monthStart), qStr(tenantA), tsStr(untilNow)),
			noSeqTables:  []string{"llm_usage_events"},
			wantAnyIndex: []string{"llm_usage_events_tenant_vkey_budget_cov"},
			maxBuffers:   300,
		},
		{
			name:         "2a_ListAuditLogsPage_Failure",
			scope:        tScope,
			afterSQL:     newAuditSQL,
			afterExec:    fmt.Sprintf("(%s, NULL, NULL, NULL, NULL, NULL, NULL, 'failure', NULL, NULL, 50)", qStr(tenantA)),
			beforeSQL:    legacyAuditSQL,
			beforeExec:   fmt.Sprintf("(%s, NULL, NULL, NULL, NULL, NULL, NULL, 'failure', NULL, NULL, 50)", qStr(tenantA)),
			noSeqTables:  []string{"audit_logs"},
			wantAnyIndex: []string{"audit_logs_tenant_result_created", "audit_logs_failure_created_id"},
			maxBuffers:   350,
		},
		{
			name:         "2b_ListAuditLogsPage_Action",
			scope:        tScope,
			afterSQL:     newAuditSQL,
			afterExec:    fmt.Sprintf("(%s, NULL, NULL, NULL, 'rareAction', NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA)),
			beforeSQL:    legacyAuditSQL,
			beforeExec:   fmt.Sprintf("(%s, NULL, NULL, NULL, 'rareAction', NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA)),
			noSeqTables:  []string{"audit_logs"},
			wantAnyIndex: []string{"audit_logs_tenant_action_created"},
			maxBuffers:   350,
		},
		{
			name:         "2c_ListAuditLogsPage_Actor",
			scope:        tScope,
			afterSQL:     newAuditSQL,
			afterExec:    fmt.Sprintf("(%s, NULL, NULL, %s, NULL, NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), qStr(userQuiet)),
			beforeSQL:    legacyAuditSQL,
			beforeExec:   fmt.Sprintf("(%s, NULL, NULL, %s, NULL, NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), qStr(userQuiet)),
			noSeqTables:  []string{"audit_logs"},
			wantAnyIndex: []string{"audit_logs_tenant_actor"},
			maxBuffers:   350,
		},
		{
			name:         "2d_ListPlatformAuditLogs_Failure",
			scope:        pScope,
			afterSQL:     newPlatformAuditSQL,
			afterExec:    "(NULL, NULL, NULL, NULL, NULL, NULL, NULL, 'failure', NULL, NULL, 50)",
			beforeSQL:    legacyPlatformAuditSQL,
			beforeExec:   "(NULL, NULL, NULL, NULL, NULL, NULL, NULL, 'failure', NULL, NULL, 50)",
			noSeqTables:  []string{"audit_logs"},
			wantAnyIndex: []string{"audit_logs_failure_created_id"},
			maxBuffers:   350,
		},
		{
			name:         "3a_ListLLMUsageRequests_MyRequests",
			scope:        tScope,
			afterSQL:     newLLMReqSQL,
			afterExec:    fmt.Sprintf("(false, %s, %s, %s, NULL, NULL, %s, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), tsStr(monthStart), tsStr(untilNow), qStr(userQuiet)),
			beforeSQL:    legacyLLMReqSQL,
			beforeExec:   fmt.Sprintf("(false, %s, %s, %s, NULL, NULL, %s, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), tsStr(monthStart), tsStr(untilNow), qStr(userQuiet)),
			noSeqTables:  []string{"llm_usage_events"},
			wantAnyIndex: []string{"llm_usage_events_tenant_user_occurred"},
			maxBuffers:   100,
		},
		{
			name:         "3b_ListLLMUsageRequests_RouteGroup",
			scope:        tScope,
			afterSQL:     newLLMReqSQL,
			afterExec:    fmt.Sprintf("(false, %s, %s, %s, NULL, NULL, NULL, NULL, NULL, NULL, 'rg_7', NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), tsStr(monthStart), tsStr(untilNow)),
			beforeSQL:    legacyLLMReqSQL,
			beforeExec:   fmt.Sprintf("(false, %s, %s, %s, NULL, NULL, NULL, NULL, NULL, NULL, 'rg_7', NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), tsStr(monthStart), tsStr(untilNow)),
			noSeqTables:  []string{"llm_usage_events"},
			wantAnyIndex: []string{"llm_usage_events_tenant_route_group_occurred_event"},
			maxBuffers:   150,
		},
		{
			name:         "3c_ListLLMUsageRequests_Provider",
			scope:        tScope,
			afterSQL:     newLLMReqSQL,
			afterExec:    fmt.Sprintf("(false, %s, %s, %s, NULL, NULL, NULL, NULL, NULL, 'prv_7', NULL, NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), tsStr(monthStart), tsStr(untilNow)),
			beforeSQL:    legacyLLMReqSQL,
			beforeExec:   fmt.Sprintf("(false, %s, %s, %s, NULL, NULL, NULL, NULL, NULL, 'prv_7', NULL, NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), tsStr(monthStart), tsStr(untilNow)),
			noSeqTables:  []string{"llm_usage_events"},
			wantAnyIndex: []string{"llm_usage_events_tenant_provider_occurred_event"},
			maxBuffers:   150,
		},
		{
			name:         "3d_ListLLMUsageRequests_Retried24h",
			scope:        tScope,
			afterSQL:     newLLMReqSQL,
			afterExec:    fmt.Sprintf("(true, %s, %s, %s, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), tsStr(since24h), tsStr(untilNow)),
			beforeSQL:    legacyLLMReqSQL,
			beforeExec:   fmt.Sprintf("(true, %s, %s, %s, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, 50)", qStr(tenantA), tsStr(since24h), tsStr(untilNow)),
			noSeqTables:  []string{"llm_usage_events", "llm_attempts"},
			wantAnyIndex: []string{"llm_attempts_tenant_retry_started", "llm_attempts_tenant_id_request_id_attempt_no_key"},
			maxBuffers:   6000,
		},
		{
			name:         "4_EvalLedgerBatch",
			scope:        tScope,
			afterSQL:     newEvalBatchSQL,
			afterExec:    fmt.Sprintf("(%s, ARRAY[%s]::text[])", qStr(tenantA), qStr(evalInst)),
			beforeSQL:    legacyEvalBatchSQL,
			beforeExec:   fmt.Sprintf("(%s, ARRAY[%s]::text[])", qStr(tenantA), qStr(evalInst)),
			noSeqTables:  []string{"llm_usage_events"},
			wantAnyIndex: []string{"llm_usage_events_tenant_instance"},
			maxBuffers:   100,
		},
		{
			name:         "5a_ListDuplicateImageBuildTagWinners",
			scope:        pScope,
			afterSQL:     newDupTagsSQL,
			afterExec:    "(NULL, NULL, NULL, 25)",
			beforeSQL:    legacyDupTagsSQL,
			beforeExec:   "(NULL, NULL, NULL, 25)",
			noSeqTables:  []string{"custom_image_builds"},
			wantAnyIndex: []string{"custom_image_builds_tagged_winner"},
			maxBuffers:   6500,
		},
		{
			name:         "5b_ListUntaggedImageBuilds",
			scope:        pScope,
			afterSQL:     untaggedSQL,
			afterExec:    "(NULL, NULL, 50)",
			beforeSQL:    untaggedSQL,
			beforeExec:   "(NULL, NULL, 50)",
			noSeqTables:  []string{"custom_image_builds"},
			wantAnyIndex: []string{"custom_image_builds_untagged_succeeded"},
			maxBuffers:   10,
		},
		{
			name:         "6a_ListTunnelEgress_InterleavedPurgedStale",
			scope:        pScope,
			afterSQL:     tunnelEgressSQL,
			afterExec:    "(ARRAY['running','starting','waking']::text[])",
			beforeSQL:    tunnelEgressSQL,
			beforeExec:   "(ARRAY['running','starting','waking']::text[])",
			noSeqTables:  []string{"agent_instances"},
			wantAnyIndex: []string{"agent_instances_tunnel_egress"},
			maxBuffers:   1200,
		},
		{
			name:         "6b_ListReclaim_InterleavedPurgedArchived",
			scope:        pScope,
			afterSQL:     reclaimSQL,
			afterExec:    fmt.Sprintf("(%s, NULL, 100)", tsStr(now.Add(-30*24*time.Hour))),
			beforeSQL:    reclaimSQL,
			beforeExec:   fmt.Sprintf("(%s, NULL, 100)", tsStr(now.Add(-30*24*time.Hour))),
			noSeqTables:  []string{"agent_instances"},
			wantAnyIndex: []string{"agent_instances_reclaim_unpinned_id"},
			maxBuffers:   50,
		},
		{
			name:         "6c_ListEnvConfirming_InterleavedPurged",
			scope:        pScope,
			afterSQL:     envConfirmSQL,
			afterExec:    "('', '', 100)",
			beforeSQL:    envConfirmSQL,
			beforeExec:   "('', '', 100)",
			noSeqTables:  []string{"agent_instances"},
			wantAnyIndex: []string{"agent_instances_environment_confirming"},
			maxBuffers:   15,
		},
		{
			name:         "7_ListVisibleInstanceEventsAfter_QuietSSE",
			scope:        tScope,
			afterSQL:     newEventsSQL,
			afterExec:    fmt.Sprintf("(%s, 0, false, ARRAY[]::text[], %s, false, ARRAY[%s]::text[], 201)", qStr(tenantA), qStr(userQuiet), qStr(projA1)),
			beforeSQL:    legacyEventsSQL,
			beforeExec:   fmt.Sprintf("(%s, 0, false, ARRAY[]::text[], %s, false, ARRAY[%s]::text[], 201)", qStr(tenantA), qStr(userQuiet), qStr(projA1)),
			noSeqTables:  []string{"instance_events"},
			wantAnyIndex: []string{"instance_events_tenant_owner_seq"},
			maxBuffers:   20,
		},
	}

	afterResults := make([]explainSummary, len(cases))
	for i, tc := range cases {
		if err := s.WithScopeTx(ctx, tc.scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			afterResults[i] = runPreparedExplain(ctx, t, tx, fmt.Sprintf("after_%d", i), tc.afterSQL, tc.afterExec)
			return nil
		}); err != nil {
			t.Fatalf("after %s: %v", tc.name, err)
		}
		got := afterResults[i]
		for _, errMsg := range checkExplainBenchCase(benchCaseExpectation{
			name:         tc.name,
			noSeqTables:  tc.noSeqTables,
			wantAnyIndex: tc.wantAnyIndex,
			maxBuffers:   tc.maxBuffers,
		}, got) {
			t.Error(errMsg)
		}
	}

	for _, idx := range perf10WHPG18IndexNames {
		if _, err := adminConn.Exec(ctx, "DROP INDEX IF EXISTS "+idx); err != nil {
			t.Fatalf("drop index %s for before baseline: %v", idx, err)
		}
	}
	for _, tbl := range []string{"llm_usage_events", "llm_attempts", "audit_logs", "custom_image_builds", "agent_instances", "instance_events"} {
		if _, err := adminConn.Exec(ctx, "ANALYZE "+tbl); err != nil {
			t.Fatalf("analyze %s: %v", tbl, err)
		}
	}

	var report strings.Builder
	report.WriteString("\nPG18 EXPLAIN (ANALYZE, BUFFERS) force_generic_plan + RLS Before -> After (warm):\n")
	for i, tc := range cases {
		var before explainSummary
		if err := s.WithScopeTx(ctx, tc.scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			before = runPreparedExplain(ctx, t, tx, fmt.Sprintf("before_%d", i), tc.beforeSQL, tc.beforeExec)
			return nil
		}); err != nil {
			t.Fatalf("before %s: %v", tc.name, err)
		}
		after := afterResults[i]
		speedup := before.ExecutionMs / max(after.ExecutionMs, 0.001)
		hfSuffix := ""
		if after.TotalIndexOnlyHeapFetches > 0 {
			hfSuffix = fmt.Sprintf(" (heap_fetches=%d)", after.TotalIndexOnlyHeapFetches)
		}
		fmt.Fprintf(&report, "  %-44s | buffers %7d -> %5d | temp %4d -> %2d | %8.3fms -> %6.3fms (%6.1fx) | AFTER: %s%s\n",
			tc.name, before.SharedBuffers, after.SharedBuffers, before.TempBlocks, after.TempBlocks,
			before.ExecutionMs, after.ExecutionMs, speedup, after.TopNodes, hfSuffix)
	}
	t.Log(report.String())
}

func TestPerf10WHPG18ExplainHeapFetchCrediting(t *testing.T) {
	t.Parallel()

	rawJSON := `[{
		"Plan": {
			"Node Type": "Index Only Scan",
			"Index Name": "agent_instances_tunnel_egress",
			"Relation Name": "agent_instances",
			"Actual Rows": 50,
			"Actual Loops": 1,
			"Shared Hit Blocks": 1660,
			"Shared Read Blocks": 3,
			"Heap Fetches": 2400,
			"Plans": [
				{
					"Node Type": "Result",
					"Actual Rows": 1,
					"Actual Loops": 1,
					"Shared Hit Blocks": 0,
					"Shared Read Blocks": 0
				}
			]
		},
		"Execution Time": 0.838
	}]`
	var parsed []explainResult
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil || len(parsed) != 1 {
		t.Fatalf("unmarshal sample explain json: %v", err)
	}
	parsedSum := summarizeExplainResult(parsed[0], rawJSON)
	if parsedSum.SharedBuffers != 1663 {
		t.Fatalf("parsed SharedBuffers = %d, want 1663", parsedSum.SharedBuffers)
	}
	if parsedSum.IndexOnlyHeapFetches["agent_instances_tunnel_egress"] != 2400 {
		t.Fatalf("parsed IndexOnlyHeapFetches = %v, want 2400", parsedSum.IndexOnlyHeapFetches)
	}
	if parsedSum.TotalIndexOnlyHeapFetches != 2400 {
		t.Fatalf("parsed TotalIndexOnlyHeapFetches = %d, want 2400", parsedSum.TotalIndexOnlyHeapFetches)
	}
	if parsedSum.IndexOnlyHeapFetchCredit["agent_instances_tunnel_egress"] != 1663 {
		t.Fatalf("parsed IndexOnlyHeapFetchCredit = %v, want 1663", parsedSum.IndexOnlyHeapFetchCredit)
	}
	if errs := checkExplainBenchCase(benchCaseExpectation{
		name:         "6a_json_sample",
		noSeqTables:  []string{"agent_instances"},
		wantAnyIndex: []string{"agent_instances_tunnel_egress"},
		maxBuffers:   1200,
	}, parsedSum); len(errs) != 0 {
		t.Fatalf("expected dirty-VM sample to pass, got errs=%v", errs)
	}

	matrix := []struct {
		name           string
		plan           explainPlanNode
		exp            benchCaseExpectation
		wantTotalHF    int64
		wantRawHF      int64
		wantCredit     int64
		wantErrCount   int
		wantErrSubstrs []string
	}{
		{
			name: "expected_index_only_clean_under_cap",
			plan: explainPlanNode{
				NodeType:        "Index Only Scan",
				IndexName:       "idx_expected",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 66,
				HeapFetches:     0,
			},
			exp: benchCaseExpectation{
				name:         "clean_ok",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   200,
			},
			wantTotalHF:  0,
			wantRawHF:    0,
			wantCredit:   0,
			wantErrCount: 0,
		},
		{
			name: "expected_index_only_clean_over_cap_fails",
			plan: explainPlanNode{
				NodeType:        "Index Only Scan",
				IndexName:       "idx_expected",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 250,
				HeapFetches:     0,
			},
			exp: benchCaseExpectation{
				name:         "clean_over",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   200,
			},
			wantTotalHF:    0,
			wantRawHF:      0,
			wantCredit:     0,
			wantErrCount:   1,
			wantErrSubstrs: []string{"buffers=250 (adjusted=250, heap_fetches=0, credited=0) exceeds cap=200"},
		},
		{
			name: "expected_index_only_dirty_vm_credited",
			plan: explainPlanNode{
				NodeType:         "Index Only Scan",
				IndexName:        "idx_expected",
				RelationName:     "tbl",
				ActualLoops:      1,
				SharedHitBlocks:  1500,
				SharedReadBlocks: 163,
				HeapFetches:      5050,
			},
			exp: benchCaseExpectation{
				name:         "dirty_ok",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:  5050,
			wantRawHF:    5050,
			wantCredit:   1663,
			wantErrCount: 0,
		},
		{
			name: "expected_index_only_excess_non_heap_fetch_buffers_fails",
			plan: explainPlanNode{
				NodeType:        "Index Only Scan",
				IndexName:       "idx_expected",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 2000,
				HeapFetches:     500,
			},
			exp: benchCaseExpectation{
				name:         "excess_non_hf",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    500,
			wantRawHF:      500,
			wantCredit:     500,
			wantErrCount:   1,
			wantErrSubstrs: []string{"buffers=2000 (adjusted=1500, heap_fetches=500, credited=500) exceeds cap=1200"},
		},
		{
			name: "index_scan_never_credited",
			plan: explainPlanNode{
				NodeType:        "Index Scan",
				IndexName:       "idx_expected",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 2000,
				HeapFetches:     2000,
			},
			exp: benchCaseExpectation{
				name:         "index_scan",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    0,
			wantRawHF:      0,
			wantCredit:     0,
			wantErrCount:   1,
			wantErrSubstrs: []string{"buffers=2000 (adjusted=2000, heap_fetches=0, credited=0) exceeds cap=1200"},
		},
		{
			name: "bitmap_heap_scan_never_credited",
			plan: explainPlanNode{
				NodeType:        "Bitmap Heap Scan",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 2000,
				HeapFetches:     2000,
				Plans: []explainPlanNode{
					{
						NodeType:        "Bitmap Index Scan",
						IndexName:       "idx_expected",
						ActualLoops:     1,
						SharedHitBlocks: 100,
						HeapFetches:     2000,
					},
				},
			},
			exp: benchCaseExpectation{
				name:         "bitmap_scan",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    0,
			wantRawHF:      0,
			wantCredit:     0,
			wantErrCount:   1,
			wantErrSubstrs: []string{"buffers=2000 (adjusted=2000, heap_fetches=0, credited=0) exceeds cap=1200"},
		},
		{
			name: "seq_scan_never_credited_and_fails_noseq",
			plan: explainPlanNode{
				NodeType:        "Seq Scan",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 2000,
				HeapFetches:     2000,
			},
			exp: benchCaseExpectation{
				name:         "seq_scan",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    0,
			wantRawHF:      0,
			wantCredit:     0,
			wantErrCount:   3,
			wantErrSubstrs: []string{"Seq Scan on tbl", "did not use any expected index", "adjusted=2000"},
		},
		{
			name: "wrong_index_only_scan_never_credited",
			plan: explainPlanNode{
				NodeType:        "Index Only Scan",
				IndexName:       "idx_wrong",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 2000,
				HeapFetches:     2000,
			},
			exp: benchCaseExpectation{
				name:         "wrong_idx",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    2000,
			wantRawHF:      0,
			wantCredit:     0,
			wantErrCount:   2,
			wantErrSubstrs: []string{"did not use any expected index", "adjusted=2000, heap_fetches=0, credited=0"},
		},
		{
			name: "unexpected_sibling_index_only_scan_not_credited",
			plan: explainPlanNode{
				NodeType:        "Nested Loop",
				ActualLoops:     1,
				SharedHitBlocks: 2050,
				Plans: []explainPlanNode{
					{
						NodeType:        "Index Only Scan",
						IndexName:       "idx_expected",
						RelationName:    "tbl",
						ActualLoops:     1,
						SharedHitBlocks: 50,
						HeapFetches:     0,
					},
					{
						NodeType:        "Index Only Scan",
						IndexName:       "idx_unexpected",
						RelationName:    "other",
						ActualLoops:     1,
						SharedHitBlocks: 2000,
						HeapFetches:     2000,
					},
				},
			},
			exp: benchCaseExpectation{
				name:         "unexpected_sibling",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    2000,
			wantRawHF:      0,
			wantCredit:     0,
			wantErrCount:   1,
			wantErrSubstrs: []string{"adjusted=2050, heap_fetches=0, credited=0"},
		},
		{
			name: "zero_loops_index_only_scan_ignored",
			plan: explainPlanNode{
				NodeType:        "Append",
				ActualLoops:     1,
				SharedHitBlocks: 2000,
				Plans: []explainPlanNode{
					{
						NodeType:        "Index Only Scan",
						IndexName:       "idx_expected",
						RelationName:    "tbl",
						ActualLoops:     0,
						SharedHitBlocks: 2000,
						HeapFetches:     2000,
					},
					{
						NodeType:        "Index Scan",
						IndexName:       "idx_expected",
						RelationName:    "tbl",
						ActualLoops:     1,
						SharedHitBlocks: 2000,
					},
				},
			},
			exp: benchCaseExpectation{
				name:         "zero_loops",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    0,
			wantRawHF:      0,
			wantCredit:     0,
			wantErrCount:   1,
			wantErrSubstrs: []string{"adjusted=2000, heap_fetches=0, credited=0"},
		},
		{
			name: "excess_heap_fetches_capped_to_node_self_buffers_no_sibling_subsidy",
			plan: explainPlanNode{
				NodeType:        "Nested Loop",
				ActualLoops:     1,
				SharedHitBlocks: 3100,
				Plans: []explainPlanNode{
					{
						NodeType:        "Index Only Scan",
						IndexName:       "idx_expected",
						RelationName:    "tbl",
						ActualLoops:     1,
						SharedHitBlocks: 100,
						HeapFetches:     5000,
					},
					{
						NodeType:        "Index Scan",
						IndexName:       "idx_other",
						RelationName:    "other",
						ActualLoops:     1,
						SharedHitBlocks: 3000,
					},
				},
			},
			exp: benchCaseExpectation{
				name:         "no_sibling_subsidy",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    5000,
			wantRawHF:      5000,
			wantCredit:     100,
			wantErrCount:   1,
			wantErrSubstrs: []string{"buffers=3100 (adjusted=3000, heap_fetches=5000, credited=100) exceeds cap=1200"},
		},
		{
			name: "initplan_child_buffers_excluded_from_index_only_self_credit",
			plan: explainPlanNode{
				NodeType:        "Index Only Scan",
				IndexName:       "idx_expected",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 2600,
				HeapFetches:     5000,
				Plans: []explainPlanNode{
					{
						NodeType:        "Aggregate",
						ActualLoops:     1,
						SharedHitBlocks: 2500,
					},
				},
			},
			exp: benchCaseExpectation{
				name:         "initplan_excluded",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    5000,
			wantRawHF:      5000,
			wantCredit:     100,
			wantErrCount:   1,
			wantErrSubstrs: []string{"buffers=2600 (adjusted=2500, heap_fetches=5000, credited=100) exceeds cap=1200"},
		},
		{
			name: "two_nodes_same_index_no_cross_node_subsidy",
			plan: explainPlanNode{
				NodeType:        "Append",
				ActualLoops:     1,
				SharedHitBlocks: 2050,
				Plans: []explainPlanNode{
					{
						NodeType:        "Index Only Scan",
						IndexName:       "idx_expected",
						RelationName:    "tbl",
						ActualLoops:     1,
						SharedHitBlocks: 50,
						HeapFetches:     2000,
					},
					{
						NodeType:        "Index Only Scan",
						IndexName:       "idx_expected",
						RelationName:    "tbl",
						ActualLoops:     1,
						SharedHitBlocks: 2000,
						HeapFetches:     0,
					},
				},
			},
			exp: benchCaseExpectation{
				name:         "same_idx_two_nodes",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    2000,
			wantRawHF:      2000,
			wantCredit:     50,
			wantErrCount:   1,
			wantErrSubstrs: []string{"buffers=2050 (adjusted=2000, heap_fetches=2000, credited=50) exceeds cap=1200"},
		},
		{
			name: "duplicate_want_index_not_double_credited",
			plan: explainPlanNode{
				NodeType:        "Index Only Scan",
				IndexName:       "idx_expected",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 2000,
				HeapFetches:     700,
			},
			exp: benchCaseExpectation{
				name:         "dup_want",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected", "idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    700,
			wantRawHF:      700,
			wantCredit:     700,
			wantErrCount:   1,
			wantErrSubstrs: []string{"buffers=2000 (adjusted=1300, heap_fetches=700, credited=700) exceeds cap=1200"},
		},
		{
			name: "empty_want_index_never_credits",
			plan: explainPlanNode{
				NodeType:        "Index Only Scan",
				IndexName:       "idx_any",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 2000,
				HeapFetches:     2000,
			},
			exp: benchCaseExpectation{
				name:       "empty_want",
				maxBuffers: 1200,
			},
			wantTotalHF:    2000,
			wantRawHF:      0,
			wantCredit:     0,
			wantErrCount:   1,
			wantErrSubstrs: []string{"adjusted=2000, heap_fetches=0, credited=0"},
		},
		{
			name: "disk_sort_still_fails_with_dirty_vm_credit",
			plan: explainPlanNode{
				NodeType:        "Sort",
				SortSpaceType:   "Disk",
				ActualLoops:     1,
				SharedHitBlocks: 1600,
				TempReadBlocks:  10,
				Plans: []explainPlanNode{
					{
						NodeType:        "Index Only Scan",
						IndexName:       "idx_expected",
						RelationName:    "tbl",
						ActualLoops:     1,
						SharedHitBlocks: 1600,
						HeapFetches:     2000,
					},
				},
			},
			exp: benchCaseExpectation{
				name:         "disk_sort",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    2000,
			wantRawHF:      2000,
			wantCredit:     1600,
			wantErrCount:   1,
			wantErrSubstrs: []string{"spilled sort to disk"},
		},
		{
			name: "negative_heap_fetches_ignored",
			plan: explainPlanNode{
				NodeType:        "Index Only Scan",
				IndexName:       "idx_expected",
				RelationName:    "tbl",
				ActualLoops:     1,
				SharedHitBlocks: 2000,
				HeapFetches:     -500,
			},
			exp: benchCaseExpectation{
				name:         "neg_hf",
				noSeqTables:  []string{"tbl"},
				wantAnyIndex: []string{"idx_expected"},
				maxBuffers:   1200,
			},
			wantTotalHF:    0,
			wantRawHF:      0,
			wantCredit:     0,
			wantErrCount:   1,
			wantErrSubstrs: []string{"adjusted=2000, heap_fetches=0, credited=0"},
		},
	}

	for _, tc := range matrix {
		t.Run(tc.name, func(t *testing.T) {
			got := summarizeExplainResult(explainResult{Plan: tc.plan, ExecutionTime: 1.0}, "")
			if got.TotalIndexOnlyHeapFetches != tc.wantTotalHF {
				t.Errorf("TotalIndexOnlyHeapFetches = %d, want %d", got.TotalIndexOnlyHeapFetches, tc.wantTotalHF)
			}
			rawHF, credit := creditedIndexOnlyBuffers(got, tc.exp.wantAnyIndex)
			if rawHF != tc.wantRawHF || credit != tc.wantCredit {
				t.Errorf("creditedIndexOnlyBuffers = (raw=%d, credit=%d), want (raw=%d, credit=%d)",
					rawHF, credit, tc.wantRawHF, tc.wantCredit)
			}
			errs := checkExplainBenchCase(tc.exp, got)
			if len(errs) != tc.wantErrCount {
				t.Fatalf("len(errs) = %d, want %d; errs=%v", len(errs), tc.wantErrCount, errs)
			}
			joined := strings.Join(errs, "\n")
			for _, sub := range tc.wantErrSubstrs {
				if !strings.Contains(joined, sub) {
					t.Errorf("expected error substring %q in %q", sub, joined)
				}
			}
		})
	}
}

func TestPerf10WHPG18IndexOnlyDirtyVM(t *testing.T) {
	t.Parallel()
	s, dbURL := startPostgres(t)
	ctx := context.Background()
	tenantA, _, userA := seed(t, s)
	projA1 := ids.New(ids.Project)
	rtvID := ids.New(ids.RuntimeVersion)
	tgtID := ids.New(ids.Target)
	nodeID := ids.New(ids.Node)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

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
		{`INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'P1', 'p1')`, []any{projA1, tenantA}},
		{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default) VALUES ($1, '1.0.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001', '1.0.0', 'published', true)`, []any{rtvID}},
		{`INSERT INTO execution_targets (id, tenant_id, name, type, role, access_mode) VALUES ($1, $2, 'tgt', 'docker', 'instances', 'agent')`, []any{tgtID, tenantA}},
		{`INSERT INTO target_nodes (id, tenant_id, target_id, hostname, firewall_healthy, firewall_status) VALUES ($1, $2, $3, 'node-1', true, 'healthy')`, []any{nodeID, tenantA, tgtID}},
	} {
		if _, err := adminConn.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed metadata: %v", err)
		}
	}

	holdConn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect hold: %v", err)
	}
	t.Cleanup(func() { _ = holdConn.Close(context.Background()) })

	holdTx, err := holdConn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin hold tx: %v", err)
	}
	holdOpen := true
	t.Cleanup(func() {
		if holdOpen {
			_ = holdTx.Rollback(context.Background())
		}
	})
	var tenantCount int
	if err := holdTx.QueryRow(ctx, `SELECT count(*) FROM tenants`).Scan(&tenantCount); err != nil {
		t.Fatalf("pin OldestXmin snapshot: %v", err)
	}

	if _, err := adminConn.Exec(ctx, `ALTER TABLE agent_instances DISABLE TRIGGER agent_instances_events`); err != nil {
		t.Fatalf("disable trigger: %v", err)
	}
	if _, err := adminConn.Exec(ctx, `
		INSERT INTO agent_instances (
			id, tenant_id, project_id, owner_id, name, state, target_id, node_id, instance_class,
			cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, tunnel_cert_serial,
			pinned, environment_id_status, environment_id_run_op_id, created_at, last_active_at
		)
		SELECT
			'ins_' || lpad(g::text, 6, '0'),
			$1, $2, $3,
			'inst-' || g::text,
			CASE WHEN g % 2 = 0 THEN 'purged' ELSE 'running' END,
			$4,
			CASE WHEN g % 2 = 0 OR g <= 100 THEN NULL ELSE $5 END,
			'standard',
			1000, 1073741824, 10737418240, $6, 'img',
			CASE
				WHEN g % 2 = 0 AND g % 10 = 0 THEN 'stale_cert_' || g::text
				WHEN g % 2 = 1 AND g <= 100 THEN 'cert_' || g::text
				ELSE ''
			END,
			false, 'applied', NULL, $7::timestamptz - interval '1 day', $7::timestamptz
		FROM generate_series(1, 15000) AS g
	`, tenantA, projA1, userA, tgtID, nodeID, rtvID, now); err != nil {
		t.Fatalf("seed 15k agent_instances: %v", err)
	}
	if _, err := adminConn.Exec(ctx, `ALTER TABLE agent_instances ENABLE TRIGGER agent_instances_events`); err != nil {
		t.Fatalf("enable trigger: %v", err)
	}
	if _, err := adminConn.Exec(ctx, `VACUUM (DISABLE_PAGE_SKIPPING, FREEZE, ANALYZE) agent_instances`); err != nil {
		t.Fatalf("vacuum with pinned OldestXmin: %v", err)
	}

	var dirtyPages, dirtyAllVis int32
	if err := adminConn.QueryRow(ctx, `SELECT relpages, relallvisible FROM pg_class WHERE relname = 'agent_instances'`).Scan(&dirtyPages, &dirtyAllVis); err != nil {
		t.Fatalf("query dirty relallvisible: %v", err)
	}
	if dirtyPages < 500 || dirtyAllVis != 0 {
		t.Fatalf("expected non-all-visible table under pinned OldestXmin, got relpages=%d relallvisible=%d", dirtyPages, dirtyAllVis)
	}

	tunnelEgressSQL := `
		SELECT id, tenant_id, project_id FROM agent_instances
		WHERE node_id IS NULL AND tunnel_cert_serial <> '' AND state = ANY($1::text[])
		ORDER BY id`
	tunnelEgressExec := `(ARRAY['running','starting','waking']::text[])`
	pScope := Scope{Platform: true, ReadOnly: true}
	const tightCap int64 = 200

	var dirty explainSummary
	if err := s.WithScopeTx(ctx, pScope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		dirty = runPreparedExplain(ctx, t, tx, "dirty_6a", tunnelEgressSQL, tunnelEgressExec)
		return nil
	}); err != nil {
		t.Fatalf("explain dirty 6a: %v", err)
	}
	if !dirty.IndexesUsed["agent_instances_tunnel_egress"] {
		t.Fatalf("expected Index Only Scan on agent_instances_tunnel_egress, got plan=%s", dirty.TopNodes)
	}
	if dirty.IndexOnlyHeapFetches["agent_instances_tunnel_egress"] == 0 {
		t.Fatalf("expected nonzero Heap Fetches under pinned OldestXmin, got %+v", dirty.IndexOnlyHeapFetches)
	}
	if dirty.SharedBuffers <= tightCap {
		t.Fatalf("expected raw dirty SharedBuffers (%d) > tightCap (%d) to reproduce flake", dirty.SharedBuffers, tightCap)
	}
	if errs := checkExplainBenchCase(benchCaseExpectation{
		name:         "6a_dirty_vm",
		noSeqTables:  []string{"agent_instances"},
		wantAnyIndex: []string{"agent_instances_tunnel_egress"},
		maxBuffers:   tightCap,
	}, dirty); len(errs) != 0 {
		t.Fatalf("dirty-VM Index Only Scan should pass with Heap Fetches credit, got errs=%v", errs)
	}

	if errs := checkExplainBenchCase(benchCaseExpectation{
		name:         "6a_wrong_index",
		noSeqTables:  []string{"agent_instances"},
		wantAnyIndex: []string{"agent_instances_reclaim_unpinned_id"},
		maxBuffers:   tightCap,
	}, dirty); len(errs) != 2 {
		t.Fatalf("wrong expected index must fail both index and buffer checks, got errs=%v", errs)
	}

	var degradedSeq explainSummary
	if err := s.WithScopeTx(ctx, pScope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_indexscan = off; SET LOCAL enable_indexonlyscan = off; SET LOCAL enable_bitmapscan = off`); err != nil {
			return err
		}
		degradedSeq = runPreparedExplain(ctx, t, tx, "dirty_6a_seq", tunnelEgressSQL, tunnelEgressExec)
		return nil
	}); err != nil {
		t.Fatalf("explain degraded seq scan: %v", err)
	}
	if !degradedSeq.HasSeqScan["agent_instances"] || degradedSeq.TotalIndexOnlyHeapFetches != 0 {
		t.Fatalf("expected Seq Scan with 0 Index Only Heap Fetches, got seq=%v hf=%d plan=%s",
			degradedSeq.HasSeqScan, degradedSeq.TotalIndexOnlyHeapFetches, degradedSeq.TopNodes)
	}
	if errs := checkExplainBenchCase(benchCaseExpectation{
		name:         "6a_degraded_seq",
		noSeqTables:  []string{"agent_instances"},
		wantAnyIndex: []string{"agent_instances_tunnel_egress"},
		maxBuffers:   tightCap,
	}, degradedSeq); len(errs) != 3 {
		t.Fatalf("degraded Seq Scan must fail seq, index, and buffer checks, got errs=%v", errs)
	}

	if err := holdTx.Rollback(ctx); err != nil {
		t.Fatalf("rollback hold tx: %v", err)
	}
	holdOpen = false
	if _, err := adminConn.Exec(ctx, `VACUUM (DISABLE_PAGE_SKIPPING, FREEZE, ANALYZE) agent_instances`); err != nil {
		t.Fatalf("clean vacuum: %v", err)
	}
	var cleanPages, cleanAllVis int32
	if err := adminConn.QueryRow(ctx, `SELECT relpages, relallvisible FROM pg_class WHERE relname = 'agent_instances'`).Scan(&cleanPages, &cleanAllVis); err != nil {
		t.Fatalf("query clean relallvisible: %v", err)
	}
	if cleanAllVis != cleanPages {
		t.Fatalf("expected 100%% all-visible after releasing OldestXmin, got relpages=%d relallvisible=%d", cleanPages, cleanAllVis)
	}

	var clean explainSummary
	if err := s.WithScopeTx(ctx, pScope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		clean = runPreparedExplain(ctx, t, tx, "clean_6a", tunnelEgressSQL, tunnelEgressExec)
		return nil
	}); err != nil {
		t.Fatalf("explain clean 6a: %v", err)
	}
	if clean.TotalIndexOnlyHeapFetches != 0 {
		t.Fatalf("expected 0 Heap Fetches on clean VM, got %d", clean.TotalIndexOnlyHeapFetches)
	}
	if clean.SharedBuffers == 0 || clean.SharedBuffers >= tightCap {
		t.Fatalf("expected clean SharedBuffers in (0, %d), got %d", tightCap, clean.SharedBuffers)
	}
	if errs := checkExplainBenchCase(benchCaseExpectation{
		name:         "6a_clean_ok",
		noSeqTables:  []string{"agent_instances"},
		wantAnyIndex: []string{"agent_instances_tunnel_egress"},
		maxBuffers:   tightCap,
	}, clean); len(errs) != 0 {
		t.Fatalf("clean VM Index Only Scan should pass, got errs=%v", errs)
	}
	if errs := checkExplainBenchCase(benchCaseExpectation{
		name:         "6a_clean_tighter_cap",
		noSeqTables:  []string{"agent_instances"},
		wantAnyIndex: []string{"agent_instances_tunnel_egress"},
		maxBuffers:   clean.SharedBuffers - 1,
	}, clean); len(errs) != 1 {
		t.Fatalf("excess non-heap-fetch buffers on clean VM must still fail, got errs=%v", errs)
	}
	t.Logf("dirty VM (allvis=%d/%d): buffers=%d heap_fetches=%d; clean VM (allvis=%d/%d): buffers=%d heap_fetches=%d",
		dirtyAllVis, dirtyPages, dirty.SharedBuffers, dirty.TotalIndexOnlyHeapFetches,
		cleanAllVis, cleanPages, clean.SharedBuffers, clean.TotalIndexOnlyHeapFetches)
}
