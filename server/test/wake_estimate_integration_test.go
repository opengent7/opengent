//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestWakeEstimate（客户端融合方案 6.13 W2）：成功的唤醒记录目标与唤醒方式（节点型目标为 cold）；样本满 3 条后休眠实例
// 返回 wake_estimate_seconds；无权与跨租户读取实例仍为 404。
func TestWakeEstimate(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "wake-est", "project_id": w.p1}, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	hibernate := func() {
		t.Helper()
		expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.adminA), h), http.StatusAccepted, "")
		lp.waitState(t, id, "hibernated")
	}
	wake := func() {
		t.Helper()
		expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.adminA), h), http.StatusAccepted, "")
		lp.waitState(t, id, "running")
	}
	for i := 0; i < 2; i++ {
		hibernate()
		wake()
	}
	hibernate()
	if got := lp.instance(w.adminA, id); got.body["wake_estimate_seconds"] != nil {
		t.Fatalf("two samples must not give an estimate: %v", got.body)
	}
	wake()
	hibernate()
	got := lp.instance(w.adminA, id)
	if _, ok := got.body["wake_estimate_seconds"].(float64); !ok {
		t.Fatalf("three samples must give an estimate: %v", got.body)
	}

	// 样本记录了目标与 cold。
	ctx := context.Background()
	var targetID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT target_id FROM agent_instances WHERE id = $1`, id).Scan(&targetID); err != nil {
			return err
		}
		rows, err := q.ListWakeSamples(ctx, sqlc.ListWakeSamplesParams{TenantID: w.tenantA, TargetIds: []string{targetID}})
		if err != nil {
			return err
		}
		if len(rows) != 3 {
			t.Fatalf("samples: %+v", rows)
		}
		for _, row := range rows {
			if row.WakeKind != "cold" || row.TargetID != targetID {
				t.Fatalf("sample: %+v", row)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 等待过容量的唤醒不作为样本：capacity_waited 在清除等待与结束操作后保留。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var projectID string
		if err := tx.QueryRow(ctx, `SELECT project_id FROM agent_instances WHERE id = $1`, id).Scan(&projectID); err != nil {
			return err
		}
		opID := ids.New(ids.Operation)
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, target_id)
			VALUES ($1, $2, $3, $4, 'wake', 'running', '', 'system', $5)`, opID, w.tenantA, projectID, id, targetID); err != nil {
			return err
		}
		if err := q.SetOperationWaiting(ctx, sqlc.SetOperationWaitingParams{TenantID: w.tenantA, ID: opID, WaitingReason: "NO_CAPACITY", WaitingMessage: "x"}); err != nil {
			return err
		}
		if _, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: w.tenantA, ID: opID, Phase: "ensure"}); err != nil {
			return err
		}
		var reason string
		if err := tx.QueryRow(ctx, `SELECT waiting_reason FROM operations WHERE id = $1`, opID).Scan(&reason); err != nil {
			return err
		}
		if reason != "" {
			t.Fatalf("phase change must clear waiting reason, got %q", reason)
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{TenantID: w.tenantA, ID: opID, Status: "succeeded"}); err != nil {
			return err
		}
		if err := q.RecordWakeSample(ctx, sqlc.RecordWakeSampleParams{TenantID: w.tenantA, ID: opID, TargetID: targetID, WakeKind: "cold"}); err != nil {
			return err
		}
		var waited bool
		if err := tx.QueryRow(ctx, `SELECT capacity_waited FROM operations WHERE id = $1`, opID).Scan(&waited); err != nil {
			return err
		}
		if !waited {
			t.Fatal("capacity_waited must survive clearing and finishing")
		}
		rows, err := q.ListWakeSamples(ctx, sqlc.ListWakeSamplesParams{TenantID: w.tenantA, TargetIds: []string{targetID}})
		if err != nil {
			return err
		}
		if len(rows) != 3 {
			t.Fatalf("capacity-waited wake must be excluded: %+v", rows)
		}
		// 旧版本创建的唤醒（创建时没有 target_id）完成时不记录样本。
		legacyID := ids.New(ids.Operation)
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
			VALUES ($1, $2, $3, $4, 'wake', 'running', '', 'system')`, legacyID, w.tenantA, projectID, id); err != nil {
			return err
		}
		if _, err := q.FinishOperation(ctx, sqlc.FinishOperationParams{TenantID: w.tenantA, ID: legacyID, Status: "succeeded"}); err != nil {
			return err
		}
		if err := q.RecordWakeSample(ctx, sqlc.RecordWakeSampleParams{TenantID: w.tenantA, ID: legacyID, TargetID: targetID, WakeKind: "cold"}); err != nil {
			return err
		}
		var legacyKind *string
		if err := tx.QueryRow(ctx, `SELECT wake_kind FROM operations WHERE id = $1`, legacyID).Scan(&legacyKind); err != nil {
			return err
		}
		if legacyKind != nil {
			t.Fatalf("legacy wake must not become a sample: %v", *legacyKind)
		}
		// 其他租户查不到这些样本。
		other, err := q.ListWakeSamples(ctx, sqlc.ListWakeSamplesParams{TenantID: w.tenantB, TargetIds: []string{targetID}})
		if err != nil {
			return err
		}
		if len(other) != 0 {
			t.Fatalf("cross-tenant samples: %+v", other)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 无权（同租户其他成员）与跨租户读取实例均为 404。
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
}

// TestWakeEstimateSandboxDriverUnregistered（6.13 W2）：沙箱目标上有 3 条 warm 样本时，驱动已注册则给出估计；驱动未注册后
// sandbox.wake 仍按既有规则展示，但不再给出 wake_estimate_seconds。
func TestWakeEstimateSandboxDriverUnregistered(t *testing.T) {
	c, built := newNodeClientWith(t, nil)
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())

	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb-est", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://opensandbox.test:8090", "max_concurrency": 4,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")

	ctx := context.Background()
	instanceID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, instance_class, cpu_millis, memory_bytes, disk_bytes,
			    runtime_version_id, image, sandbox_level, state, desired_state, actual_state, target_id)
			SELECT $1, $2, $3, $4, $1, 'standard-2c4g', 2000, 4294967296, 21474836480, id, image_ref, 'standard',
			    'hibernated', 'hibernated', 'hibernated', $5
			FROM runtime_versions WHERE is_default LIMIT 1`, instanceID, w.tenantA, w.p1, mustUserID(t, c, w.adminA), target); err != nil {
			return err
		}
		for i := 0; i < 3; i++ {
			if _, err := tx.Exec(ctx, `
				INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, target_id, wake_kind,
				    created_at, started_at, finished_at)
				VALUES ($1, $2, $3, $4, 'wake', 'succeeded', '', 'system', $5, 'warm',
				    now() - interval '10 seconds' * ($6 + 1) - interval '4 seconds', now() - interval '10 seconds' * ($6 + 1),
				    now() - interval '10 seconds' * ($6 + 1))`,
				ids.New(ids.Operation), w.tenantA, w.p1, instanceID, target, i); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	got := c.do(http.MethodGet, "/instances/"+instanceID, nil, bearer(w.adminA), h)
	expect(t, got, http.StatusOK, "")
	if got.body["wake_estimate_seconds"] != float64(4) {
		t.Fatalf("registered driver must give the estimate: %v", got.body)
	}

	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{})
	got = c.do(http.MethodGet, "/instances/"+instanceID, nil, bearer(w.adminA), h)
	expect(t, got, http.StatusOK, "")
	if _, ok := got.body["wake_estimate_seconds"]; ok {
		t.Fatalf("unregistered driver must not give an estimate: %v", got.body)
	}
	if sb, _ := got.body["sandbox"].(map[string]any); sb == nil || sb["wake"] == nil {
		t.Fatalf("sandbox.wake must still be shown: %v", got.body)
	}
}
