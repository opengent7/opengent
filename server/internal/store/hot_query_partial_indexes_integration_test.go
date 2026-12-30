//go:build integration

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestHotQueryPartialIndexesExist(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()

	wantIndexes := []string{
		"agent_instances_tenant_node_claimed",
		"llm_usage_events_tenant_instance",
		"llm_attempts_tenant_instance",
		"llm_usage_events_tenant_non_ok_status",
		"llm_usage_events_tenant_error_class",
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
			t.Errorf("missing expected partial index %q", want)
		}
	}
}

func TestSchedulableNodesAndPlacedNodeCapacityParity(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, userA := seed(t, s)
	now := time.Now().UTC().Truncate(time.Second)

	projA := ids.New(ids.Project)
	projB := ids.New(ids.Project)
	rtvID := ids.New(ids.RuntimeVersion)
	tgtA := ids.New(ids.Target)
	tgtAPIUnhealthy := ids.New(ids.Target)
	tgtPool := ids.New(ids.Target)
	nodeA := ids.New(ids.Node)
	nodeB := ids.New(ids.Node)
	nodeUnhealthy := ids.New(ids.Node)
	nodeAPI := ids.New(ids.Node)
	nodePool := ids.New(ids.Node)

	instRunningA := ids.New(ids.Instance)
	instProvA := ids.New(ids.Instance)
	instSchedOpA := ids.New(ids.Instance)
	instSchedOpPendingA := ids.New(ids.Instance)
	instEnsureOpA := ids.New(ids.Instance)
	instOverlapLeaseA := ids.New(ids.Instance)
	instMultiLeaseA := ids.New(ids.Instance)
	instCrossNodeAtoB := ids.New(ids.Instance)
	instStoppedWithLeaseB := ids.New(ids.Instance)
	instNullNodeWithLeaseB := ids.New(ids.Instance)
	instSchedOpWithLeaseA := ids.New(ids.Instance)
	instReleasedLeaseB := ids.New(ids.Instance)
	instFinishedLeaseB := ids.New(ids.Instance)
	instPoolA := ids.New(ids.Instance)
	instPoolB := ids.New(ids.Instance)
	instPoolLeaseB := ids.New(ids.Instance)
	instUnplacedA := ids.New(ids.Instance)

	err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'PA', 'pa'), ($3, $4, 'PB', 'pb')`,
			projA, tenantA, projB, tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default)
			VALUES ($1, '1.0.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000001', '1.0.0', 'published', true)`, rtvID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, role, access_mode) VALUES
			($1, $2, 'tgt-a', 'docker', 'instances', 'agent'),
			($3, $2, 'tgt-api', 'kubernetes', 'instances', 'api'),
			($4, app_pool_tenant(), 'tgt-pool', 'docker', 'instances', 'agent')`,
			tgtA, tenantA, tgtAPIUnhealthy, tgtPool); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_pool_grants (id, target_id, tenant_id) VALUES
			('tpg_pa', $1, $2), ('tpg_pb', $1, $3)`, tgtPool, tenantA, tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, firewall_healthy, firewall_status, created_at) VALUES
			($1, $2, $3, 'node-a', true, 'healthy', $7),
			($4, $2, $3, 'node-b', true, 'healthy', $8),
			($5, $2, $3, 'node-bad-fw', false, 'unhealthy', $9),
			($6, $2, $10, 'node-api', true, 'healthy', $9),
			($11, app_pool_tenant(), $12, 'node-pool', true, 'healthy', $7)`,
			nodeA, tenantA, tgtA, nodeB, nodeUnhealthy, nodeAPI,
			now.Add(-3*time.Minute), now.Add(-2*time.Minute), now.Add(-1*time.Minute),
			tgtAPIUnhealthy, nodePool, tgtPool); err != nil {
			return err
		}

		insertInst := func(id, tid, pid, state string, targetID, nodeID any, cpu, mem int64) error {
			_, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, target_id, node_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
				VALUES ($1, $2, $3, $4, $1, $5, $6, $7, 'standard', $8, $9, 10000, $10, 'img')`,
				id, tid, pid, userA, state, targetID, nodeID, cpu, mem, rtvID)
			return err
		}
		if err := insertInst(instRunningA, tenantA, projA, "running", tgtA, nodeA, 1000, 100); err != nil {
			return err
		}
		if err := insertInst(instProvA, tenantA, projA, "provisioning", tgtA, nodeA, 2000, 200); err != nil {
			return err
		}
		if err := insertInst(instSchedOpA, tenantA, projA, "starting", tgtA, nodeA, 3000, 300); err != nil {
			return err
		}
		if err := insertInst(instSchedOpPendingA, tenantA, projA, "waking", tgtA, nodeA, 4000, 400); err != nil {
			return err
		}
		if err := insertInst(instEnsureOpA, tenantA, projA, "starting", tgtA, nodeA, 500, 50); err != nil {
			return err
		}
		if err := insertInst(instOverlapLeaseA, tenantA, projA, "running", tgtA, nodeA, 700, 70); err != nil {
			return err
		}
		if err := insertInst(instMultiLeaseA, tenantA, projA, "running", tgtA, nodeA, 800, 80); err != nil {
			return err
		}
		if err := insertInst(instCrossNodeAtoB, tenantA, projA, "running", tgtA, nodeA, 900, 90); err != nil {
			return err
		}
		if err := insertInst(instStoppedWithLeaseB, tenantA, projA, "stopped", tgtA, nodeA, 1100, 110); err != nil {
			return err
		}
		if err := insertInst(instNullNodeWithLeaseB, tenantA, projA, "running", tgtA, nil, 1300, 130); err != nil {
			return err
		}
		if err := insertInst(instSchedOpWithLeaseA, tenantA, projA, "waking", tgtA, nodeA, 1500, 150); err != nil {
			return err
		}
		if err := insertInst(instReleasedLeaseB, tenantA, projA, "stopped", tgtA, nodeB, 1700, 170); err != nil {
			return err
		}
		if err := insertInst(instFinishedLeaseB, tenantA, projA, "hibernated", tgtA, nodeB, 1900, 190); err != nil {
			return err
		}
		if err := insertInst(instUnplacedA, tenantA, projA, "pending", tgtA, nil, 100, 10); err != nil {
			return err
		}
		if err := insertInst(instPoolA, tenantA, projA, "running", tgtPool, nodePool, 2500, 250); err != nil {
			return err
		}
		if err := insertInst(instPoolB, tenantB, projB, "running", tgtPool, nodePool, 3500, 350); err != nil {
			return err
		}
		if err := insertInst(instPoolLeaseB, tenantB, projB, "stopped", tgtPool, nil, 4500, 450); err != nil {
			return err
		}

		for _, op := range []struct {
			id, tid, pid, inst, typ, status, phase string
		}{
			{"op_sched_1", tenantA, projA, instSchedOpA, "start", "running", "schedule"},
			{"op_sched_2", tenantA, projA, instSchedOpPendingA, "wake", "pending", ""},
			{"op_ensure_1", tenantA, projA, instEnsureOpA, "start", "running", "ensure"},
			{"op_sched_lease", tenantA, projA, instSchedOpWithLeaseA, "wake", "running", "schedule"},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
				VALUES ($1, $2, $3, $4, $5, $6, $7, 'user')`,
				op.id, op.tid, op.pid, op.inst, op.typ, op.status, op.phase); err != nil {
				return err
			}
		}

		addLease := func(suffix, tid, pid, instID, tgtID, nID string, released bool, finished any) error {
			opID := "op_m_" + suffix
			migID := "itm_" + suffix
			leaseID := "nml_" + suffix
			if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
				VALUES ($1, $2, $3, $4, 'create', 'succeeded', 'ready', 'system')`,
				opID, tid, pid, instID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO instance_target_migrations
				(id, tenant_id, original_project_id, project_id, instance_id, operation_id, source_target_id, source_prior_state, destination_target_id, phase)
				VALUES ($1, $2, $3, $3, $4, $5, $6, 'running', $6, 'provision_candidate')`,
				migID, tid, pid, instID, opID, tgtID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO node_migration_leases
				(id, tenant_id, original_project_id, project_id, instance_id, migration_id, target_id, node_id, role, state, compute_released, finished_at)
				VALUES ($1, $2, $3, $3, $4, $5, $6, $7, 'CANDIDATE_ACTIVATE', 'active_running', $8, $9)`,
				leaseID, tid, pid, instID, migID, tgtID, nID, released, finished)
			return err
		}
		if err := addLease("ov1", tenantA, projA, instOverlapLeaseA, tgtA, nodeA, false, nil); err != nil {
			return err
		}
		if err := addLease("ml1", tenantA, projA, instMultiLeaseA, tgtA, nodeA, false, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO node_migration_leases
			(id, tenant_id, original_project_id, project_id, instance_id, migration_id, target_id, node_id, role, state, compute_released)
			VALUES ('nml_ml2', $1, $2, $2, $3, 'itm_ml1', $4, $5, 'SOURCE_CUTOVER_SEAL_VERIFY', 'sealed_active', false)`,
			tenantA, projA, instMultiLeaseA, tgtA, nodeA); err != nil {
			return err
		}
		if err := addLease("cn1", tenantA, projA, instCrossNodeAtoB, tgtA, nodeB, false, nil); err != nil {
			return err
		}
		if err := addLease("st1", tenantA, projA, instStoppedWithLeaseB, tgtA, nodeB, false, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO node_migration_leases
			(id, tenant_id, original_project_id, project_id, instance_id, migration_id, target_id, node_id, role, state, compute_released)
			VALUES ('nml_st2', $1, $2, $2, $3, 'itm_st1', $4, $5, 'SOURCE_TEMP_CAPTURE', 'active_running', false)`,
			tenantA, projA, instStoppedWithLeaseB, tgtA, nodeB); err != nil {
			return err
		}
		if err := addLease("nl1", tenantA, projA, instNullNodeWithLeaseB, tgtA, nodeB, false, nil); err != nil {
			return err
		}
		if err := addLease("sl1", tenantA, projA, instSchedOpWithLeaseA, tgtA, nodeA, false, nil); err != nil {
			return err
		}
		if err := addLease("rl1", tenantA, projA, instReleasedLeaseB, tgtA, nodeB, true, nil); err != nil {
			return err
		}
		if err := addLease("fl1", tenantA, projA, instFinishedLeaseB, tgtA, nodeB, false, now); err != nil {
			return err
		}
		if err := addLease("pl1", tenantB, projB, instPoolLeaseB, tgtPool, nodePool, false, nil); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed fixtures: %v", err)
	}

	const (
		wantNodeACPU, wantNodeAMem       int64 = 7400, 740
		wantNodeBCPU, wantNodeBMem       int64 = 3300, 330
		wantNodePoolCPU, wantNodePoolMem int64 = 10500, 1050
	)

	runningStates := domain.RunningStates()

	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		nodes, err := q.ListSchedulableNodes(ctx, sqlc.ListSchedulableNodesParams{
			TenantID:      tenantA,
			TargetIds:     []string{tgtA, tgtAPIUnhealthy},
			RunningStates: runningStates,
		})
		if err != nil {
			return err
		}
		if len(nodes) != 2 || nodes[0].ID != nodeA || nodes[1].ID != nodeB {
			t.Fatalf("ListSchedulableNodes returned %d nodes (%v), want [%s, %s]", len(nodes), nodes, nodeA, nodeB)
		}
		if nodes[0].AllocatedCpuMillis != wantNodeACPU || nodes[0].AllocatedMemoryBytes != wantNodeAMem {
			t.Fatalf("nodeA alloc = (%d, %d), want (%d, %d)", nodes[0].AllocatedCpuMillis, nodes[0].AllocatedMemoryBytes, wantNodeACPU, wantNodeAMem)
		}
		if nodes[1].AllocatedCpuMillis != wantNodeBCPU || nodes[1].AllocatedMemoryBytes != wantNodeBMem {
			t.Fatalf("nodeB alloc = (%d, %d), want (%d, %d)", nodes[1].AllocatedCpuMillis, nodes[1].AllocatedMemoryBytes, wantNodeBCPU, wantNodeBMem)
		}

		legacyRows, err := tx.Query(ctx, `
			SELECT n.id,
			       coalesce(alloc.cpu_millis, 0)::bigint,
			       coalesce(alloc.memory_bytes, 0)::bigint
			FROM target_nodes n
			LEFT JOIN LATERAL (
			    SELECT sum(i.cpu_millis) AS cpu_millis, sum(i.memory_bytes) AS memory_bytes
			    FROM agent_instances i
			    WHERE i.tenant_id = n.tenant_id
			      AND (
			          (i.node_id = n.id AND i.state = ANY($1::text[])
			           AND NOT EXISTS (
			               SELECT 1 FROM operations o
			               WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id
			                 AND o.status IN ('pending', 'running')
			                 AND o.type IN ('create', 'retry', 'start', 'wake')
			                 AND o.phase IN ('', 'schedule')
			           ))
			          OR EXISTS (
			              SELECT 1 FROM node_migration_leases l
			              WHERE l.tenant_id = n.tenant_id AND l.node_id = n.id
			                AND l.instance_id = i.id
			                AND l.finished_at IS NULL AND NOT l.compute_released
			          )
			      )
			) alloc ON true
			WHERE n.tenant_id = $2 AND n.target_id = ANY($3::text[])
			  AND n.firewall_healthy
			  AND EXISTS (SELECT 1 FROM execution_targets bt WHERE bt.tenant_id = n.tenant_id AND bt.id = n.target_id AND bt.role = 'instances')
			  AND NOT EXISTS (
			      SELECT 1 FROM execution_targets t
			      WHERE t.tenant_id = n.tenant_id AND t.id = n.target_id AND t.access_mode = 'api'
			        AND NOT EXISTS (SELECT 1 FROM target_k8s_credentials c WHERE c.tenant_id = t.tenant_id AND c.target_id = t.id AND c.healthy))
			ORDER BY n.created_at, n.id`, runningStates, tenantA, []string{tgtA, tgtAPIUnhealthy})
		if err != nil {
			return err
		}
		defer legacyRows.Close()
		var idx int
		for legacyRows.Next() {
			var id string
			var cpu, mem int64
			if err := legacyRows.Scan(&id, &cpu, &mem); err != nil {
				return err
			}
			if idx >= len(nodes) || nodes[idx].ID != id || nodes[idx].AllocatedCpuMillis != cpu || nodes[idx].AllocatedMemoryBytes != mem {
				t.Fatalf("legacy parity mismatch at idx %d: legacy=(%s,%d,%d) new=(%s,%d,%d)",
					idx, id, cpu, mem, nodes[idx].ID, nodes[idx].AllocatedCpuMillis, nodes[idx].AllocatedMemoryBytes)
			}
			idx++
		}
		if idx != len(nodes) {
			t.Fatalf("legacy row count = %d, new = %d", idx, len(nodes))
		}

		placedA, err := q.GetPlacedNodeCapacity(ctx, sqlc.GetPlacedNodeCapacityParams{
			TenantID: tenantA, InstanceID: instRunningA, RunningStates: runningStates,
		})
		if err != nil {
			return err
		}
		if placedA.ID != nodeA || placedA.AllocatedCpuMillis != wantNodeACPU || placedA.AllocatedMemoryBytes != wantNodeAMem {
			t.Fatalf("GetPlacedNodeCapacity(nodeA) = (%s,%d,%d), want (%s,%d,%d)",
				placedA.ID, placedA.AllocatedCpuMillis, placedA.AllocatedMemoryBytes, nodeA, wantNodeACPU, wantNodeAMem)
		}

		placedB, err := q.GetPlacedNodeCapacity(ctx, sqlc.GetPlacedNodeCapacityParams{
			TenantID: tenantA, InstanceID: instReleasedLeaseB, RunningStates: runningStates,
		})
		if err != nil {
			return err
		}
		if placedB.ID != nodeB || placedB.AllocatedCpuMillis != wantNodeBCPU || placedB.AllocatedMemoryBytes != wantNodeBMem {
			t.Fatalf("GetPlacedNodeCapacity(nodeB) = (%s,%d,%d), want (%s,%d,%d)",
				placedB.ID, placedB.AllocatedCpuMillis, placedB.AllocatedMemoryBytes, nodeB, wantNodeBCPU, wantNodeBMem)
		}

		placedPool, err := q.GetPlacedNodeCapacity(ctx, sqlc.GetPlacedNodeCapacityParams{
			TenantID: tenantA, InstanceID: instPoolA, RunningStates: runningStates,
		})
		if err != nil {
			return err
		}
		if placedPool.ID != nodePool || placedPool.AllocatedCpuMillis != wantNodePoolCPU || placedPool.AllocatedMemoryBytes != wantNodePoolMem {
			t.Fatalf("GetPlacedNodeCapacity(nodePool) = (%s,%d,%d), want (%s,%d,%d)",
				placedPool.ID, placedPool.AllocatedCpuMillis, placedPool.AllocatedMemoryBytes, nodePool, wantNodePoolCPU, wantNodePoolMem)
		}

		if _, err := q.GetPlacedNodeCapacity(ctx, sqlc.GetPlacedNodeCapacityParams{
			TenantID: tenantA, InstanceID: instUnplacedA, RunningStates: runningStates,
		}); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("GetPlacedNodeCapacity(unplaced) err = %v, want pgx.ErrNoRows", err)
		}

		planRows, err := tx.Query(ctx, `EXPLAIN (ANALYZE)
			WITH placed_node AS MATERIALIZED (
			    SELECT n.*
			    FROM agent_instances me
			    JOIN target_nodes n
			      ON (n.tenant_id = me.tenant_id OR n.tenant_id = app_pool_tenant())
			     AND n.id = me.node_id
			     AND n.target_id = me.target_id
			    WHERE me.tenant_id = $1 AND me.id = $2
			),
			pool_alloc AS (
			    SELECT p.id AS node_id, a.cpu_millis, a.memory_bytes
			    FROM (SELECT pn.id FROM placed_node pn WHERE pn.tenant_id = app_pool_tenant()) p
			    CROSS JOIN LATERAL app_pool_node_claimed(p.id, $3::text[]) a
			)
			SELECT n.id, pool_alloc.cpu_millis FROM placed_node n LEFT JOIN pool_alloc ON n.tenant_id = app_pool_tenant() AND pool_alloc.node_id = n.id`,
			tenantA, instRunningA, runningStates)
		if err != nil {
			return err
		}
		defer planRows.Close()
		var planLines []string
		for planRows.Next() {
			var line string
			if err := planRows.Scan(&line); err != nil {
				return err
			}
			planLines = append(planLines, line)
		}
		planText := strings.Join(planLines, "\n")
		if !strings.Contains(planText, "app_pool_node_claimed") || !strings.Contains(planText, "never executed") {
			t.Fatalf("expected app_pool_node_claimed to be (never executed) on tenant node, got plan:\n%s", planText)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestListLLMUsageRequestsUnionBranchParityAndGenericPlan(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, _, userA := seed(t, s)
	now := time.Now().UTC().Truncate(time.Second)

	projA := ids.New(ids.Project)
	inst1 := ids.New(ids.Instance)
	inst2 := ids.New(ids.Instance)

	type seedEvent struct {
		id, reqID, instID, callerKind, status, errClass string
		at                                              time.Time
		retried                                         bool
		hasPayload                                      bool
	}
	events := []seedEvent{
		{"ev_01", "mrq_01", inst1, "instance", "succeeded", "none", now.Add(-10 * time.Minute), false, true},
		{"ev_02", "mrq_02", inst1, "instance", "succeeded", "none", now.Add(-10 * time.Minute), true, true},
		{"ev_03", "mrq_03", inst1, "instance", "failed", "upstream_http", now.Add(-9 * time.Minute), false, true},
		{"ev_04", "mrq_04", inst1, "instance", "failed", "upstream_http", now.Add(-8 * time.Minute), true, false},
		{"ev_05", "mrq_05", inst1, "instance", "failed", "bad_request", now.Add(-7 * time.Minute), false, false},
		{"ev_06", "mrq_06", inst1, "instance", "failed", "internal", now.Add(-6 * time.Minute), true, false},
		{"ev_07", "mrq_07", inst2, "instance", "denied", "denied", now.Add(-5 * time.Minute), false, true},
		{"ev_08", "mrq_08", inst2, "instance", "denied", "denied", now.Add(-4 * time.Minute), true, false},
		{"ev_09", "mrq_09", "", "virtual_key", "aborted", "client_aborted", now.Add(-3 * time.Minute), false, false},
		{"ev_10", "mrq_10", "", "virtual_key", "succeeded", "none", now.Add(-2 * time.Minute), false, false},
		{"ev_11", "mrq_11", inst1, "virtual_key", "failed", "upstream_http", now.Add(-1 * time.Minute), true, false},
	}

	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'PA', 'pa')`, projA, tenantA); err != nil {
			return err
		}
		for i, ev := range events {
			statusCode := 200
			switch ev.status {
			case "denied":
				statusCode = 403
			case "failed":
				statusCode = 502
			}
			if _, err := tx.Exec(ctx, `INSERT INTO llm_usage_events (
				event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
				target_scope, requested_model, served_model, input_tokens, output_tokens, usage_status,
				status, error_class, method, protocol_path, status_code, latency_ms, bytes_in, bytes_out,
				client_aborted, cost_amount, cost_currency, cost_status, cost_source, occurred_at
			) VALUES (
				$1, 'request_terminal', $2, $3, $4, $5, $6, $7,
				'tenant', 'claude-sonnet-4-5', 'claude-sonnet-4-5', 100, 50, 'complete',
				$8, $9, 'POST', 'messages', $10, 200, 100, 200,
				$11, 0.01, 'USD', 'priced', 'catalog', $12
			)`, ev.id, ev.reqID, tenantA, projA, userA, ev.instID, ev.callerKind,
				ev.status, ev.errClass, statusCode, ev.status == "aborted", ev.at); err != nil {
				return err
			}
			att1Status := "succeeded"
			att1Err := "none"
			if ev.retried {
				att1Status = "failed"
				att1Err = "upstream_http"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO llm_attempts (
				attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind,
				target_scope, route_group_id, revision_id, provider_id, account_id, requested_model,
				status, error_class, status_code, wrote, first_byte_ms, latency_ms, started_at, finished_at
			) VALUES (
				$1, $2, $3, 1, $4, $5, $6, $7,
				'tenant', 'mrg_1', 'mrr_1', 'mgw_1', 'mga_1', 'claude-sonnet-4-5',
				$8, $9, 200, true, 50, 100, $10, $10
			)`, "att1_"+ev.id, tenantA, ev.reqID, projA, userA, ev.instID, ev.callerKind, att1Status, att1Err, ev.at); err != nil {
				return err
			}
			if ev.retried {
				if _, err := tx.Exec(ctx, `INSERT INTO llm_attempts (
					attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind,
					target_scope, route_group_id, revision_id, provider_id, account_id, requested_model,
					status, error_class, status_code, wrote, first_byte_ms, latency_ms, started_at, finished_at
				) VALUES (
					$1, $2, $3, 2, $4, $5, $6, $7,
					'tenant', 'mrg_1', 'mrr_1', 'mgw_1', 'mga_2', 'claude-sonnet-4-5',
					'succeeded', 'none', 200, true, 50, 100, $8, $8
				)`, "att2_"+ev.id, tenantA, ev.reqID, projA, userA, ev.instID, ev.callerKind, ev.at); err != nil {
					return err
				}
			}
			if ev.hasPayload {
				if _, err := tx.Exec(ctx, `INSERT INTO llm_request_payloads
					(request_id, tenant_id, project_id, user_id, occurred_at, request_body, expires_at)
					VALUES ($1, $2, $3, $4, $5, $6, $7)`,
					ev.reqID, tenantA, projA, userA, ev.at, `{"i":`+string(rune('0'+i%10))+`}`, now.Add(time.Hour)); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO llm_usage_hourly (
			id, tenant_id, user_id, project_id, instance_id, target_scope, period_start,
			request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out
		) VALUES ('luh_a', $1, $2, $3, $4, 'tenant', $5, 1, 0, 0, 0, 100, 100, 100)`,
			tenantA, userA, projA, inst1, now.Truncate(time.Hour).Add(-2*time.Hour)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO llm_usage_rollup_marks (tenant_id, period_start) VALUES ($1, $2)`,
			tenantA, now.Truncate(time.Hour).Add(-5*time.Hour)); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed llm fixtures: %v", err)
	}

	retriedOpts := []pgtype.Bool{
		{Valid: false},
		{Bool: false, Valid: true},
		{Bool: true, Valid: true},
	}
	statusOpts := []pgtype.Text{
		{Valid: false},
		{String: "", Valid: true},
		{String: "succeeded", Valid: true},
		{String: "failed", Valid: true},
		{String: "denied", Valid: true},
		{String: "aborted", Valid: true},
	}
	errClassOpts := []pgtype.Text{
		{Valid: false},
		{String: "", Valid: true},
		{String: "none", Valid: true},
		{String: "denied", Valid: true},
		{String: "upstream_http", Valid: true},
		{String: "bad_request", Valid: true},
		{String: "upstream_unreachable", Valid: true},
		{String: "client_aborted", Valid: true},
	}
	type cursorOpt struct {
		at pgtype.Timestamptz
		id pgtype.Text
	}
	cursorOpts := []cursorOpt{
		{},
		{at: pgtype.Timestamptz{Time: now.Add(-5 * time.Minute), Valid: true}, id: pgtype.Text{String: "ev_07", Valid: true}},
	}

	since := pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true}
	until := pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}

	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
			return err
		}
		for _, ro := range retriedOpts {
			for _, st := range statusOpts {
				for _, ec := range errClassOpts {
					for _, cur := range cursorOpts {
						gotRows, err := q.ListLLMUsageRequests(ctx, sqlc.ListLLMUsageRequestsParams{
							RetriedOnly:      ro,
							TenantID:         tenantA,
							Since:            since,
							Until:            until,
							Status:           st,
							ErrorClass:       ec,
							BeforeOccurredAt: cur.at,
							BeforeID:         cur.id,
							PageLimit:        50,
						})
						if err != nil {
							return err
						}
						gotIDs := make([]string, len(gotRows))
						for i, r := range gotRows {
							gotIDs[i] = r.EventID
						}

						refRows, err := tx.Query(ctx, `
							SELECT e.event_id
							FROM llm_usage_events e
							WHERE e.tenant_id = $1 AND e.occurred_at >= $2 AND e.occurred_at < $3
							  AND ($4::text IS NULL OR e.status = $4)
							  AND ($5::text IS NULL OR e.error_class = $5)
							  AND ($6::timestamptz IS NULL OR (e.occurred_at, e.event_id) < ($6::timestamptz, $7::text))
							  AND (NOT coalesce($8::boolean, false) OR EXISTS (
							      SELECT 1 FROM llm_attempts r
							      WHERE r.tenant_id = e.tenant_id AND r.request_id = e.request_id AND r.attempt_no = 2
							  ))
							ORDER BY e.occurred_at DESC, e.event_id DESC
							LIMIT 50`,
							tenantA, since, until, st, ec, cur.at, cur.id, ro)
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
							t.Fatalf("matrix parity mismatch (retried=%+v status=%+v errClass=%+v cursor=%+v): got=%v want=%v",
								ro, st, ec, cur, gotIDs, wantIDs)
						}
					}
				}
			}
		}

		ledger, err := q.SummarizeInstanceLLMLedgerForEval(ctx, sqlc.SummarizeInstanceLLMLedgerForEvalParams{
			TenantID: tenantA, InstanceID: inst1,
		})
		if err != nil {
			return err
		}
		if ledger.RequestCount != 6 || ledger.ErrorCount != 4 || ledger.InputTokens != 600 {
			t.Fatalf("SummarizeInstanceLLMLedgerForEval = %+v, want request_count=6 error_count=4 input_tokens=600", ledger)
		}

		atts, err := q.SummarizeInstanceLLMAttemptsForEval(ctx, sqlc.SummarizeInstanceLLMAttemptsForEvalParams{
			TenantID: tenantA, InstanceID: inst1,
		})
		if err != nil {
			return err
		}
		if atts.AttemptCount != 9 || atts.FailoverCount != 3 {
			t.Fatalf("SummarizeInstanceLLMAttemptsForEval = %+v, want attempt_count=9 failover_count=3", atts)
		}

		cnt1, err := q.CountLLMRequestPayloadsByInstance(ctx, sqlc.CountLLMRequestPayloadsByInstanceParams{
			TenantID: tenantA, InstanceID: inst1,
		})
		if err != nil {
			return err
		}
		if cnt1 != 3 {
			t.Fatalf("CountLLMRequestPayloadsByInstance(inst1) = %d, want 3", cnt1)
		}
		cnt2, err := q.CountLLMRequestPayloadsByInstance(ctx, sqlc.CountLLMRequestPayloadsByInstanceParams{
			TenantID: tenantA, InstanceID: inst2,
		})
		if err != nil {
			return err
		}
		if cnt2 != 1 {
			t.Fatalf("CountLLMRequestPayloadsByInstance(inst2) = %d, want 1", cnt2)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.WithScope(ctx, Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		work, err := q.ListModelUsageRollupWorkPlatform(ctx, sqlc.ListModelUsageRollupWorkPlatformParams{
			Floor: pgtype.Timestamptz{Time: now.Add(-30 * 24 * time.Hour), Valid: true},
			Until: pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true},
		})
		if err != nil {
			return err
		}
		var hours []time.Time
		for _, w := range work {
			if w.TenantID == tenantA {
				hours = append(hours, w.PeriodStart.Time.UTC())
			}
		}
		wantMark := now.Truncate(time.Hour).Add(-5 * time.Hour)
		wantRecent := now.Add(-1 * time.Minute).Truncate(time.Hour)
		if !slices.Contains(hours, wantMark) || !slices.Contains(hours, wantRecent) {
			t.Fatalf("ListModelUsageRollupWorkPlatform(%s) hours = %v, want to contain mark=%v and recent=%v",
				tenantA, hours, wantMark, wantRecent)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
