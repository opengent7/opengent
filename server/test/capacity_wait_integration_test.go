//go:build integration

package test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/operator"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestCapacityWaitAndCancel(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Lifecycle.ScheduleTimeout = 20 * time.Second })
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, _, nodeID := lp.setupFakeNode(t)

	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO instance_classes (id, tenant_id, key, name, cpu_millis, memory_bytes, disk_bytes, allowed_target_types)
			VALUES ('icl_capacity_big', $1, 'big-6c12g', 'Big', 6000, 12884901888, 1073741824, '{docker}')`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	create := func(name string) (string, string) {
		t.Helper()
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1, "instance_class": "big-6c12g"}, bearer(w.adminA), h)
		expect(t, r, http.StatusAccepted, "")
		return instOf(r)["id"].(string), opOf(r)["id"].(string)
	}
	operation := func(id string) response {
		return c.do(http.MethodGet, "/operations/"+id, nil, bearer(w.adminA), h)
	}
	waitOp := func(id string, ok func(response) bool) response {
		t.Helper()
		var last response
		eventually(t, "operation "+id, func() bool { last = operation(id); return ok(last) })
		return last
	}
	waiting := func(r response) bool {
		return r.str("waiting_reason") == "NO_CAPACITY" && r.body["cancellable"] == true
	}

	first, _ := create("first")
	if got := lp.waitState(t, first, "running"); got.str("node_id") != nodeID {
		t.Fatalf("first: %v", got.body)
	}

	second, secondOp := create("second")
	op := waitOp(secondOp, waiting)
	if op.str("status") != "running" || op.str("waiting_since") == "" || !strings.Contains(op.str("waiting_message"), "free capacity") {
		t.Fatalf("waiting operation: %v", op.body)
	}
	if got := lp.instance(w.adminA, second); got.str("state") != "pending" {
		t.Fatalf("waiting instance: %v", got.body)
	}
	expect(t, c.do(http.MethodPost, "/operations/"+secondOp+":cancel", nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	r := c.do(http.MethodPost, "/operations/"+secondOp+":cancel", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	if r.str("cancel_requested_at") == "" || r.body["cancellable"] == true {
		t.Fatalf("cancel response: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/operations/"+secondOp+":cancel", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	failed := lp.waitState(t, second, "failed")
	if failed.str("status_reason") != "CANCELLED" {
		t.Fatalf("cancelled instance: %v", failed.body)
	}
	if op := operation(secondOp); op.str("status") != "failed" || op.str("error_code") != "CANCELLED" || op.str("waiting_reason") != "" {
		t.Fatalf("cancelled operation: %v", op.body)
	}
	if a := latestAudit(t, "cancelOperation", secondOp, "success"); a.resourceType != "operation" || !strings.Contains(a.params, second) {
		t.Fatalf("cancelOperation audit = %+v, want resourceType=operation with instance_id=%s", a, second)
	}

	third, thirdOp := create("third")
	waitOp(thirdOp, waiting)
	expect(t, c.do(http.MethodPost, "/instances/"+first+":hibernate", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, first, "hibernated")
	if got := lp.waitState(t, third, "running"); got.str("node_id") != nodeID {
		t.Fatalf("third: %v", got.body)
	}
	if op := operation(thirdOp); op.str("status") != "succeeded" || op.str("waiting_reason") != "" {
		t.Fatalf("third operation: %v", op.body)
	}
	expect(t, c.do(http.MethodPost, "/operations/"+thirdOp+":cancel", nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")

	r = c.do(http.MethodPost, "/instances/"+first+":wake", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	wakeOp := opOf(r)["id"].(string)
	waitOp(wakeOp, waiting)
	if got := lp.instance(w.adminA, first); got.str("state") != "waking" {
		t.Fatalf("waiting wake: %v", got.body)
	}
	expect(t, c.do(http.MethodPost, "/operations/"+wakeOp+":cancel", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, first, "hibernated"); got.str("status_reason") != "" {
		t.Fatalf("cancelled wake: %v", got.body)
	}
	if op := operation(wakeOp); op.str("error_code") != "CANCELLED" {
		t.Fatalf("cancelled wake operation: %v", op.body)
	}

	r = c.do(http.MethodPost, "/instances/"+first+":wake", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	if got := lp.waitState(t, first, "failed"); got.str("status_reason") != "NO_CAPACITY" || !strings.Contains(got.str("status_message"), "waited") {
		t.Fatalf("wake timeout: %v", got.body)
	}
	r = c.do(http.MethodPost, "/instances/"+third+":stop", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	expect(t, c.do(http.MethodPost, "/operations/"+opOf(r)["id"].(string)+":cancel", nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
}

func TestCapacityWaitTwoPlacedWakersAndDesiredStopped(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Lifecycle.ScheduleTimeout = 30 * time.Second })
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, targetID, nodeID := lp.setupFakeNode(t)

	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO instance_classes (id, tenant_id, key, name, cpu_millis, memory_bytes, disk_bytes, allowed_target_types)
			VALUES ('icl_capacity_slot', $1, 'slot-5c10g', 'Slot', 5000, 10737418240, 1073741824, '{docker}')`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	createAndHibernate := func(name string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1, "instance_class": "slot-5c10g"}, bearer(w.adminA), h)
		expect(t, r, http.StatusAccepted, "")
		id := instOf(r)["id"].(string)
		if got := lp.waitState(t, id, "running"); got.str("node_id") != nodeID {
			t.Fatalf("%s node = %q", name, got.str("node_id"))
		}
		expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.adminA), h), http.StatusAccepted, "")
		lp.waitState(t, id, "hibernated")
		return id
	}
	operation := func(id string) response {
		return c.do(http.MethodGet, "/operations/"+id, nil, bearer(w.adminA), h)
	}
	waitWaiting := func(id string) {
		t.Helper()
		eventually(t, "waiting "+id, func() bool {
			r := operation(id)
			return r.str("waiting_reason") == "NO_CAPACITY" && r.body["cancellable"] == true
		})
	}

	wakerA := createAndHibernate("waker-a")
	wakerB := createAndHibernate("waker-b")
	blockerResp := c.do(http.MethodPost, "/instances", map[string]any{"name": "blocker", "project_id": w.p1, "instance_class": "slot-5c10g"}, bearer(w.memberA), h)
	expect(t, blockerResp, http.StatusAccepted, "")
	blocker := instOf(blockerResp)["id"].(string)
	lp.waitState(t, blocker, "running")

	wakeAResp := c.do(http.MethodPost, "/instances/"+wakerA+":wake", nil, bearer(w.adminA), h)
	expect(t, wakeAResp, http.StatusAccepted, "")
	wakeOpA := opOf(wakeAResp)["id"].(string)
	wakeBResp := c.do(http.MethodPost, "/instances/"+wakerB+":wake", nil, bearer(w.adminA), h)
	expect(t, wakeBResp, http.StatusAccepted, "")
	wakeOpB := opOf(wakeBResp)["id"].(string)
	waitWaiting(wakeOpA)
	waitWaiting(wakeOpB)

	expect(t, c.do(http.MethodPost, "/instances/"+blocker+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, blocker, "stopped")

	var winner, loser, loserOp string
	eventually(t, "one waker acquires freed slot", func() bool {
		stA := lp.instance(w.adminA, wakerA).str("state")
		stB := lp.instance(w.adminA, wakerB).str("state")
		if stA == "running" && stB == "waking" {
			winner, loser, loserOp = wakerA, wakerB, wakeOpB
			return true
		}
		if stB == "running" && stA == "waking" {
			winner, loser, loserOp = wakerB, wakerA, wakeOpA
			return true
		}
		return false
	})
	_ = winner

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET desired_state = 'stopped' WHERE id = $1`, loser)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPost, "/operations/"+loserOp+":cancel", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	stopped := lp.waitState(t, loser, "stopped")
	if stopped.str("desired_state") != "stopped" {
		t.Fatalf("cancelled wake with desired_state=stopped: %v", stopped.body)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+winner+":hibernate", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, winner, "hibernated")
	expect(t, c.do(http.MethodPost, "/instances/"+blocker+":start", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, blocker, "running")
	expect(t, c.do(http.MethodPut, "/instance-classes/icl_capacity_slot", map[string]any{
		"name": "Slot", "cpu_millis": 5000, "memory_bytes": 10737418240, "disk_bytes": 1073741824,
		"allowed_target_types": []string{"kubernetes"},
	}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/targets/"+targetID+"/visibility", map[string]any{"mode": "projects", "project_ids": []string{w.p3}}, bearer(w.adminA), h), http.StatusOK, "")

	reWakeResp := c.do(http.MethodPost, "/instances/"+winner+":wake", nil, bearer(w.adminA), h)
	expect(t, reWakeResp, http.StatusAccepted, "")
	reWakeOp := opOf(reWakeResp)["id"].(string)
	waitWaiting(reWakeOp)
	if st := lp.instance(w.adminA, winner).str("state"); st != "waking" {
		t.Fatalf("placed instance state while original node is full = %q, want waking", st)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+blocker+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, blocker, "stopped")
	lp.waitState(t, winner, "running")
}

func TestCapacityWaitRollingUpgradeRestartAndAuditRegressions(t *testing.T) {
	ctx := context.Background()
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h, ph := tenantHeader(w.slugA), tenantHeader("platform-pool")
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, tenantTargetID, tenantNodeID := lp.setupFakeNode(t)
	raiseQuota(t, lp)

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO instance_classes (id, tenant_id, key, name, cpu_millis, memory_bytes, disk_bytes, allowed_target_types)
			VALUES ('icl_restart_slot', $1, 'slot-6c12g', 'Slot 6c12g', 6000, 12884901888, 1073741824, '{docker}')`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	r1 := c.do(http.MethodPost, "/instances", map[string]any{"name": "tenant-restarting", "project_id": w.p1, "instance_class": "slot-6c12g", "target_id": tenantTargetID}, bearer(w.adminA), h)
	expect(t, r1, http.StatusAccepted, "")
	instTenant := instOf(r1)["id"].(string)
	initialOpID := opOf(r1)["id"].(string)
	lp.waitState(t, instTenant, "running")

	expect(t, c.do(http.MethodPost, "/operations/"+initialOpID+":cancel", nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
	var ownFailParams []byte
	if err := platformRow(`SELECT params_digest FROM audit_logs WHERE action = 'cancelOperation' AND resource_type = 'operation' AND resource_id = $1 AND result = 'failure' ORDER BY created_at DESC LIMIT 1`, initialOpID).Scan(&ownFailParams); err != nil {
		t.Fatalf("authorized cancel failure audit missing: %v", err)
	}
	var ownDigest map[string]any
	_ = json.Unmarshal(ownFailParams, &ownDigest)
	if ownDigest["instance_id"] != instTenant || ownDigest["code"] != "INVALID_STATE" {
		t.Fatalf("authorized cancel failure audit params = %v, want instance_id=%s and code=INVALID_STATE", ownDigest, instTenant)
	}

	expect(t, c.do(http.MethodPost, "/operations/"+initialOpID+":cancel", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	var crossFailParams []byte
	if err := platformRow(`SELECT params_digest FROM audit_logs WHERE action = 'cancelOperation' AND resource_type = 'operation' AND resource_id = $1 AND result = 'failure' ORDER BY created_at DESC LIMIT 1`, initialOpID).Scan(&crossFailParams); err != nil {
		t.Fatalf("cross-tenant cancel failure audit missing: %v", err)
	}
	var crossDigest map[string]any
	_ = json.Unmarshal(crossFailParams, &crossDigest)
	if _, leaked := crossDigest["instance_id"]; leaked {
		t.Fatalf("cross-tenant cancel failure audit must not leak instance_id: %v", crossDigest)
	}

	runningStates := make([]string, len(domain.RunningStates()))
	for i, s := range domain.RunningStates() {
		runningStates[i] = string(s)
	}
	pendingRestartOp := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'restarting' WHERE id = $1`, instTenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'restart', 'pending', '', 'user')`,
			pendingRestartOp, w.tenantA, w.p1, instTenant); err != nil {
			return err
		}
		nodes, err := q.ListSchedulableNodes(ctx, sqlc.ListSchedulableNodesParams{
			TenantID: w.tenantA, TargetIds: []string{tenantTargetID}, RunningStates: runningStates,
		})
		if err != nil {
			return err
		}
		if len(nodes) != 1 || nodes[0].ID != tenantNodeID || nodes[0].AllocatedCpuMillis != 6000 {
			t.Fatalf("tenant node allocated CPU while restart is pending (phase='') = %+v, want 6000", nodes)
		}
		_, err = tx.Exec(ctx, `DELETE FROM operations WHERE id = $1`, pendingRestartOp)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE id = $1`, instTenant)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	poolTargetResp := c.do(http.MethodPost, "/targets", map[string]any{"name": "pool-restart-" + ids.New(ids.Target)[4:], "type": "docker"}, bearer(w.super), ph)
	expect(t, poolTargetResp, http.StatusCreated, "")
	poolTargetID := poolTargetResp.str("id")
	regTok := c.do(http.MethodPost, "/targets/"+poolTargetID+"/registration-tokens", nil, bearer(w.super), ph).str("token")
	poolFake := &fakeNode{sandboxRuntimes: []string{"runc", "runsc"}}
	poolFake.runtime, poolFake.rt = startFakeRuntimeAgent(t, lp.nodePlatform)
	poolNodeID := lp.runFakeNode(regTok, poolFake)
	eventually(t, "pool node ready", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+poolTargetID+"/nodes", nil, bearer(w.super), ph).body["items"].([]any)
		return len(items) == 1 && items[0].(map[string]any)["status"] == "ready"
	})
	expect(t, c.do(http.MethodPost, "/pool-grants", map[string]any{"target_id": poolTargetID, "tenant_id": w.tenantA}, bearer(w.super)), http.StatusCreated, "")

	rPool := c.do(http.MethodPost, "/instances", map[string]any{"name": "pool-restarting", "project_id": w.p1, "instance_class": "slot-6c12g", "target_id": poolTargetID}, bearer(w.adminA), h)
	expect(t, rPool, http.StatusAccepted, "")
	instPool := instOf(rPool)["id"].(string)
	lp.waitState(t, instPool, "running")

	poolRestartOp := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'restarting' WHERE id = $1`, instPool); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'restart', 'pending', '', 'user')`,
			poolRestartOp, w.tenantA, w.p1, instPool); err != nil {
			return err
		}
		poolNodes, err := q.ListSchedulablePoolNodes(ctx, sqlc.ListSchedulablePoolNodesParams{
			TenantID: w.tenantA, TargetIds: []string{poolTargetID}, RunningStates: runningStates,
		})
		if err != nil {
			return err
		}
		if len(poolNodes) != 1 || poolNodes[0].ID != poolNodeID || poolNodes[0].AllocatedCpuMillis != 6000 {
			t.Fatalf("pool node claimed CPU while restart is pending (phase='') = %+v, want 6000", poolNodes)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM operations WHERE id = $1`, poolRestartOp); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE id = $1`, instPool)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+instTenant+":hibernate", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instTenant, "hibernated")

	legacyOpID := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'waking', desired_state = 'running' WHERE id = $1`, instTenant); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, phase_attempts, withdraw_reason, cancel_requested_at, actor_type, started_at, phase_started_at)
			VALUES ($1, $2, $3, $4, 'wake', 'running', 'stop', 1, 0, '', now(), 'user', now(), now())`,
			legacyOpID, w.tenantA, w.p1, instTenant)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var nextAttempts int32
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		updated, err := q.BeginOperationCommand(ctx, sqlc.BeginOperationCommandParams{
			TenantID: w.tenantA, ID: legacyOpID, Phase: "await_stop",
		})
		if err != nil {
			return err
		}
		nextAttempts = updated.Attempts
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if nextAttempts != 2 {
		t.Fatalf("new worker stop command after old worker op.1: attempts = %d, want 2", nextAttempts)
	}
	if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rowsNew, err := q.RecordOperationNodeResult(ctx, sqlc.RecordOperationNodeResultParams{
			ID: legacyOpID, Attempts: 1, NodeID: pgtype.Text{String: tenantNodeID, Valid: true}, NodeResult: "ok",
		})
		if err != nil || rowsNew != 0 {
			t.Fatalf("new replica must reject late Ensure op.1: rows=%d err=%v", rowsNew, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		tagLate, err := tx.Exec(ctx, `
			UPDATE operations o SET node_result = 'ok', node_error = ''
			FROM agent_instances i
			WHERE o.id = $1 AND o.attempts = $2 AND o.status = 'running'
			  AND i.id = o.instance_id AND i.tenant_id = o.tenant_id AND i.node_id = $3`, legacyOpID, int32(1), tenantNodeID)
		if err != nil || tagLate.RowsAffected() != 0 {
			t.Fatalf("old replica SQL must reject late Ensure op.1: rows=%d err=%v", tagLate.RowsAffected(), err)
		}
		tagStop, err := tx.Exec(ctx, `
			UPDATE operations o SET node_result = 'ok', node_error = ''
			FROM agent_instances i
			WHERE o.id = $1 AND o.attempts = $2 AND o.status = 'running'
			  AND i.id = o.instance_id AND i.tenant_id = o.tenant_id AND i.node_id = $3`, legacyOpID, int32(2), tenantNodeID)
		if err != nil || tagStop.RowsAffected() != 1 {
			t.Fatalf("old replica SQL must accept new worker Stop op.2: rows=%d err=%v", tagStop.RowsAffected(), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := lp.built.Lifecycle.Controller.Advance(ctx, w.tenantA, legacyOpID); err != nil {
		t.Fatalf("advance legacy cancel withdrawal: %v", err)
	}
	gotInst := lp.instance(w.adminA, instTenant)
	if gotInst.str("state") != "hibernated" {
		t.Fatalf("legacy cancel withdrawal left instance in %q, want hibernated", gotInst.str("state"))
	}
	gotLegacyOp := c.do(http.MethodGet, "/operations/"+legacyOpID, nil, bearer(w.adminA), h)
	if gotLegacyOp.str("status") != "failed" || gotLegacyOp.str("error_code") != "CANCELLED" {
		t.Fatalf("legacy cancel withdrawal op = %v, want failed/CANCELLED", gotLegacyOp.body)
	}

	for _, resetCase := range []struct {
		name   string
		opType string
		state  string
	}{
		{name: "restart", opType: "restart", state: "restarting"},
		{name: "firewall-pause", opType: "start", state: "starting"},
	} {
		resetOpID := ids.New(ids.Operation)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = $2, desired_state = 'running' WHERE id = $1`, instTenant, resetCase.state); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, worker_version, actor_type, started_at, phase_started_at)
				VALUES ($1, $2, $3, $4, $5, 'running', 'await_ensure', 1, 1, 'user', now(), now())`,
				resetOpID, w.tenantA, w.p1, instTenant, resetCase.opType); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `
				UPDATE operations
				SET phase = 'ensure', status = 'running', attempts = 0, node_result = '', node_error = '',
				    waiting_reason = '', waiting_message = '', waiting_since = NULL, phase_started_at = now(), updated_at = now()
				WHERE tenant_id = $1 AND id = $2`, w.tenantA, resetOpID)
			return err
		}); err != nil {
			t.Fatalf("%s seed: %v", resetCase.name, err)
		}
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.ClaimOperationV2(ctx, sqlc.ClaimOperationV2Params{TenantID: w.tenantA, ID: resetOpID}); err != nil {
				return err
			}
			nextCmd, err := q.BeginOperationCommand(ctx, sqlc.BeginOperationCommandParams{
				TenantID: w.tenantA, ID: resetOpID, Phase: "await_ensure",
			})
			if err != nil {
				return err
			}
			if nextCmd.Attempts != 2 || nextCmd.PhaseAttempts != 1 {
				t.Fatalf("%s: after N-1 reset to 0, BeginOperationCommand attempts=%d phase_attempts=%d, want 2/1",
					resetCase.name, nextCmd.Attempts, nextCmd.PhaseAttempts)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			rows, err := q.RecordOperationNodeResult(ctx, sqlc.RecordOperationNodeResultParams{
				ID: resetOpID, Attempts: 1, NodeID: pgtype.Text{String: tenantNodeID, Valid: true}, NodeResult: "ok",
			})
			if err != nil || rows != 0 {
				t.Fatalf("%s: late op.1 must be rejected after N-1 reset handoff: rows=%d err=%v", resetCase.name, rows, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `DELETE FROM operations WHERE id = $1`, resetOpID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'stopped', desired_state = 'stopped' WHERE id = $1`, instTenant)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	snapID := ids.New(ids.Snapshot)
	snapOpID := ids.New(ids.Operation)
	ownerID := userIDOf(t, c, w.adminA)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'snapshotting', desired_state = 'stopped' WHERE id = $1`, instTenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, status)
			VALUES ($1, $2, $3, $4, $5, 'manual', 'pending')`,
			snapID, w.tenantA, w.p1, instTenant, ownerID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, max_dispatched_attempt, phase_attempts, worker_version,
			                        snapshot_id, resume_state, withdraw_reason, withdraw_message, node_result, actor_type, started_at, phase_started_at)
			VALUES ($1, $2, $3, $4, 'snapshot', 'running', 'await_stop', 2, 2, 1, 2, $5, 'stopped', 'unschedulable_snapshot',
			        'UNSCHEDULABLE: [withdraw_pending] 0/1 nodes available', 'ok', 'user', now(), now())`,
			snapOpID, w.tenantA, w.p1, instTenant, snapID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "snapshot withdraw reaches terminal failed", func() bool {
		if err := lp.built.Lifecycle.Controller.Advance(ctx, w.tenantA, snapOpID); err != nil && !strings.HasPrefix(err.Error(), "JobSnoozeError:") {
			t.Fatalf("advance unschedulable_snapshot: %v", err)
		}
		return c.do(http.MethodGet, "/operations/"+snapOpID, nil, bearer(w.adminA), h).str("status") == "failed"
	})
	if st := lp.instance(w.adminA, instTenant).str("state"); st != "stopped" {
		t.Fatalf("instance state after unschedulable_snapshot withdraw = %q, want stopped", st)
	}
	var snapAttempts int32
	var snapWithdraw string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT attempts, withdraw_reason FROM operations WHERE id = $1`, snapOpID).Scan(&snapAttempts, &snapWithdraw)
	}); err != nil {
		t.Fatal(err)
	}
	if snapWithdraw != "" || snapAttempts > 3 {
		t.Fatalf("unschedulable_snapshot must consume withdraw_reason and bound Stop commands: withdraw=%q attempts=%d", snapWithdraw, snapAttempts)
	}
}

func TestMixedArchKubernetesClusterSchedulesMatchingCustomImage(t *testing.T) {
	regEnv := newRegistryEnv(t, "internal-registry.test", "")
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Lifecycle.ScheduleTimeout = 20 * time.Second
		cfg.ImageBuild.Enabled = true
		cfg.ImageBuild.AllowTenantBuilders = true
		cfg.Registry = regEnv.cfg
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	rtID := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	raiseQuota(t, lp)

	targetResp := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-mixed-" + ids.New(ids.Target)[4:], "type": "kubernetes",
	}, bearer(w.adminA), h)
	expect(t, targetResp, http.StatusCreated, "")
	targetID := targetResp.str("id")
	expect(t, c.do(http.MethodPost, "/instance-classes", map[string]any{
		"key": "k8s-2c4g", "name": "K8s 2c4g", "cpu_millis": 2000, "memory_bytes": 4 << 30, "disk_bytes": 20 << 30,
		"sandbox_level": "standard", "allowed_target_types": []string{"kubernetes"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	regToken := c.do(http.MethodPost, "/targets/"+targetID+"/registration-tokens", nil, bearer(w.adminA), h).str("token")

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-0-arm64"},
			Status: corev1.NodeStatus{
				NodeInfo:    corev1.NodeSystemInfo{Architecture: "arm64", KernelVersion: "6.8.0"},
				Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
				Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-1-amd64"},
			Status: corev1.NodeStatus{
				NodeInfo:    corev1.NodeSystemInfo{Architecture: "amd64", KernelVersion: "6.8.0"},
				Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
				Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			},
		},
	).Build()
	info := (&operator.ClusterInfo{Reader: k8sClient, ClusterName: "mixed-cluster", AgentVersion: "0.1.0-test", Logger: discard}).NodeInfo(context.Background())

	f := &fakeNode{state: map[string]string{}, ensures: map[string]int{}, deletes: map[string]int{}}
	f.runtime, f.rt = startFakeRuntimeAgent(t, lp.nodePlatform)
	ectx, ecancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer ecancel()
	enrolled, err := tunnel.Enroll(ectx, lp.enrollAddr, "localhost", tunnel.CertificateFingerprint(lp.built.CA.Certificate()), regToken, info)
	if err != nil {
		t.Fatalf("enroll mixed-arch k8s node: %v", err)
	}
	f.agent = tunnel.NewAgent(tunnel.AgentConfig{
		Address: lp.hubAddr, ServerName: "localhost", CA: enrolled.CA, Certs: tunnel.NewMemoryCertStore(enrolled.Cert),
		Node: func() *tunnelv1.NodeInfo { return info },
		Heartbeat: func() *tunnelv1.Heartbeat {
			return &tunnelv1.Heartbeat{HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1}}
		},
		Handler: f,
		Dial: func(ctx context.Context, _ string, port uint32) (net.Conn, error) {
			if port != runtimeagent.ControlPort {
				return nil, fmt.Errorf("port %d is not served", port)
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", f.runtime)
		},
		Backoff: tunnel.Backoff{Initial: 50 * time.Millisecond, Max: 300 * time.Millisecond},
		Logger:  discard,
	})
	actx, acancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = f.agent.Run(actx); close(done) }()
	t.Cleanup(func() { acancel(); <-done })

	eventually(t, "mixed k8s node ready", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+targetID+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		return slices.ContainsFunc(items, func(item any) bool {
			node, _ := item.(map[string]any)
			return node["id"] == enrolled.NodeID && node["status"] == "ready"
		})
	})

	img := imageFixture{t: t, lp: lp}
	imgID := img.createImage("mixed-k8s-amd64")
	img.seedBuild(imgID, 1, rtID)
	img.publish(imgID, 1)

	r1 := img.create(w.adminA, w.p1, map[string]any{"custom_image_id": imgID, "instance_class": "k8s-2c4g"})
	expect(t, r1, http.StatusAccepted, "")
	inst1 := instOf(r1)["id"].(string)
	if got := lp.waitState(t, inst1, "running"); got.str("node_id") != enrolled.NodeID {
		t.Fatalf("inst1 node = %q, want %q", got.str("node_id"), enrolled.NodeID)
	}
	if gotArch := img.lastEnsureArch(f); gotArch != "amd64" {
		t.Fatalf("Ensure arch = %q, want amd64", gotArch)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+inst1+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, inst1, "stopped")

	img.exec(`UPDATE target_nodes SET arch = 'arm64' WHERE id = $1`, enrolled.NodeID)
	r2 := img.create(w.adminA, w.p1, map[string]any{"custom_image_id": imgID, "target_id": targetID, "instance_class": "k8s-2c4g"})
	expect(t, r2, http.StatusAccepted, "")
	inst2 := instOf(r2)["id"].(string)
	if got := lp.waitState(t, inst2, "running"); got.str("node_id") != enrolled.NodeID {
		t.Fatalf("inst2 node = %q, want %q", got.str("node_id"), enrolled.NodeID)
	}
	if op := c.do(http.MethodGet, "/operations/"+opOf(r2)["id"].(string), nil, bearer(w.adminA), h); op.str("waiting_reason") != "" {
		t.Fatalf("operation waiting_reason = %q, want empty", op.str("waiting_reason"))
	}

	expect(t, c.do(http.MethodPost, "/instances/"+inst2+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, inst2, "stopped")
	img.exec(`UPDATE execution_targets SET build_enabled = true WHERE id = $1`, targetID)
	img.exec(`UPDATE target_nodes SET sandbox_runtimes = '{runc,runsc}' WHERE id = $1`, enrolled.NodeID)
	activeBuildID := ids.New(ids.CustomImageBuild)
	img.exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger,
	          status, builder_target_id, builder_node_id, started_at)
	          SELECT $1, $2, $3, 1, rv.id, rv.image_ref, 'linux/amd64', 'manual', 'building', $4, $5, now()
	          FROM runtime_versions rv WHERE rv.id = $6`, activeBuildID, w.tenantA, imgID, targetID, enrolled.NodeID, rtID)
	if err := db.WithScope(context.Background(), store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListImageBuilderNodes(context.Background(), pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), Valid: true})
		if err != nil {
			return err
		}
		var cands []domain.BuilderNode
		for _, r := range rows {
			if r.ID == enrolled.NodeID {
				cands = append(cands, domain.BuilderNode{
					ID: r.ID, TenantID: r.TenantID, TargetID: r.TargetID, TargetType: r.TargetType,
					Arch: strings.Join(lifecycle.CandidateArches(r.Arch, r.Cluster), ","), SandboxRuntimes: r.SandboxRuntimes,
					CPUMillis: 8000, MemoryBytes: 16 << 30, Members: lifecycle.ClusterBuilderMembers(r.Cluster),
					Role: r.Role, BuildEnabled: r.BuildEnabled, ActiveBuilds: int(r.ActiveBuilds),
					ActiveByPlatform: map[string]int{
						domain.PlatformAMD64: int(r.ActiveAmd64Builds),
						domain.PlatformARM64: int(r.ActiveArm64Builds),
					},
				})
			}
		}
		picked, _, ok := domain.SelectBuilder(cands, domain.BuilderRequirements{
			TenantID: w.tenantA, PoolTenantID: ids.PoolTenant, Platform: "linux/arm64",
			CPUMillis: 4000, MemoryBytes: 8 << 30, RequireSandbox: true, AllowTenantBuilders: true,
		})
		if !ok || picked.ID != enrolled.NodeID {
			t.Fatalf("SelectBuilder for arm64 while 1 amd64 build is active = (%+v, %v), want %s", picked, ok, enrolled.NodeID)
		}
		if _, _, ok := domain.SelectBuilder(cands, domain.BuilderRequirements{
			TenantID: w.tenantA, PoolTenantID: ids.PoolTenant, Platform: "linux/amd64",
			CPUMillis: 4000, MemoryBytes: 8 << 30, RequireSandbox: true, AllowTenantBuilders: true,
		}); ok {
			t.Fatal("SelectBuilder for second 4c8g amd64 build on saturated amd64 member should be false")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var savedBuildSettings []byte
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(context.Background(), `SELECT image_build FROM platform_settings WHERE id = 'default'`).Scan(&savedBuildSettings); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(),
			`UPDATE platform_settings
			 SET image_build = image_build || '{"cpu_cores":4,"memory_gib":8,"max_concurrent_per_tenant":100}'::jsonb
			 WHERE id = 'default'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE platform_settings SET image_build = $1 WHERE id = 'default'`, savedBuildSettings)
			return err
		})
	})
	baseQueuedAt := time.Now().UTC().Add(-10 * time.Minute)
	var blockedAMD64IDs []string
	for rev := 2; rev <= 56; rev++ {
		img.exec(`INSERT INTO custom_image_revisions (custom_image_id, tenant_id, revision, spec, spec_hash, dockerfile, approval_status)
		          SELECT custom_image_id, tenant_id, $2, spec, spec_hash, dockerfile, 'not_required' FROM custom_image_revisions WHERE custom_image_id = $1 AND revision = 1`, imgID, rev)
		bid := ids.New(ids.CustomImageBuild)
		blockedAMD64IDs = append(blockedAMD64IDs, bid)
		tsAt := baseQueuedAt.Add(time.Duration(rev) * time.Second)
		img.exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, created_at, updated_at)
		          SELECT $1, $2, $3, $4, rv.id, rv.image_ref, 'linux/amd64', 'manual', 'queued', $5, $5
		          FROM runtime_versions rv WHERE rv.id = $6`, bid, w.tenantA, imgID, rev, tsAt, rtID)
	}
	armTailID := ids.New(ids.CustomImageBuild)
	armTailAt := baseQueuedAt.Add(60 * time.Second)
	img.exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, created_at, updated_at)
	          SELECT $1, $2, $3, 1, rv.id, rv.image_ref, 'linux/arm64', 'manual', 'queued', $4, $4
	          FROM runtime_versions rv WHERE rv.id = $5`, armTailID, w.tenantA, imgID, armTailAt, rtID)
	var buildLogs syncBuffer
	builds := service.NewImageBuildService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, service.ImageBuildConfig{
		RequireSandbox: true, AllowTenantBuilders: true,
	}, lp.built.Lifecycle.Nodes, regEnv.svc, nil, newTestLogger(&buildLogs))
	if err := builds.SweepImageBuilds(context.Background(), time.Now()); err != nil {
		t.Fatalf("SweepImageBuilds: %v (logs: %s)", err, buildLogs.String())
	}
	var tailStatus, tailNode string
	var stillQueuedAMD64 int
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(context.Background(), `SELECT status, coalesce(builder_node_id, '') FROM custom_image_builds WHERE id = $1`, armTailID).Scan(&tailStatus, &tailNode); err != nil {
			return err
		}
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM custom_image_builds WHERE id = ANY($1::text[]) AND status = 'queued'`, blockedAMD64IDs).Scan(&stillQueuedAMD64)
	}); err != nil {
		t.Fatal(err)
	}
	if tailStatus != "preparing" || tailNode != enrolled.NodeID || stillQueuedAMD64 != len(blockedAMD64IDs) {
		t.Fatalf("tail arm64 build = (%q, %q) stillQueuedAMD64 = %d, want (preparing, %q, %d); logs:\n%s",
			tailStatus, tailNode, stillQueuedAMD64, enrolled.NodeID, len(blockedAMD64IDs), buildLogs.String())
	}
	img.exec(`DELETE FROM custom_image_builds WHERE custom_image_id = $1 AND status <> 'succeeded'`, imgID)
	img.exec(`DELETE FROM custom_image_revisions WHERE custom_image_id = $1 AND revision > 1`, imgID)

	ph := tenantHeader("platform-pool")
	poolTarget := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "pool-arm64-" + ids.New(ids.Target)[4:], "type": "docker",
	}, bearer(w.super), ph)
	expect(t, poolTarget, http.StatusCreated, "")
	poolTargetID := poolTarget.str("id")
	poolReg := c.do(http.MethodPost, "/targets/"+poolTargetID+"/registration-tokens", nil, bearer(w.super), ph).str("token")
	poolFake := &fakeNode{sandboxRuntimes: []string{"runc", "runsc"}}
	poolFake.runtime, poolFake.rt = startFakeRuntimeAgent(t, lp.nodePlatform)
	poolNodeID := lp.runFakeNode(poolReg, poolFake)
	eventually(t, "arm64 pool node ready", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+poolTargetID+"/nodes", nil, bearer(w.super), ph).body["items"].([]any)
		return len(items) == 1 && items[0].(map[string]any)["status"] == "ready"
	})
	img.exec(`UPDATE target_nodes SET arch = 'arm64' WHERE id = $1`, poolNodeID)
	expect(t, c.do(http.MethodPost, "/pool-grants", map[string]any{"target_id": poolTargetID, "tenant_id": w.tenantA}, bearer(w.super)), http.StatusCreated, "")

	armImgID := img.createImage("pool-arm64-only")
	armBuildID := ids.New(ids.CustomImageBuild)
	armRef := fmt.Sprintf("registry.test/opengent/t-%s/arm@sha256:%064x", w.tenantA[4:], time.Now().UnixNano())
	img.exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger,
	          status, image_ref, scan_status, verification_status, started_at, finished_at)
	          SELECT $1, $2, $3, 1, rv.id, rv.image_ref, 'linux/arm64', 'manual', 'succeeded', $4, 'passed', 'skipped', now(), now()
	          FROM runtime_versions rv WHERE rv.id = $5`, armBuildID, w.tenantA, armImgID, armRef, rtID)
	img.publish(armImgID, 1)

	rPool := img.create(w.adminA, w.p1, map[string]any{"custom_image_id": armImgID, "target_id": poolTargetID})
	expect(t, rPool, http.StatusAccepted, "")
	instPool := instOf(rPool)["id"].(string)
	if got := lp.waitState(t, instPool, "running"); got.str("node_id") != poolNodeID {
		t.Fatalf("pool arm64 instance node = %q, want %q", got.str("node_id"), poolNodeID)
	}
	if gotArch := img.lastEnsureArch(poolFake); gotArch != "arm64" {
		t.Fatalf("pool arm64 Ensure arch = %q, want arm64", gotArch)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+instPool+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instPool, "stopped")

	dualArmBuildID := ids.New(ids.CustomImageBuild)
	dualArmRef := fmt.Sprintf("registry.test/opengent/t-%s/mixed-arm@sha256:%064x", w.tenantA[4:], time.Now().UnixNano())
	img.exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger,
	          status, image_ref, scan_status, verification_status, started_at, finished_at)
	          SELECT $1, $2, $3, 1, rv.id, rv.image_ref, 'linux/arm64', 'manual', 'succeeded', $4, 'passed', 'skipped', now(), now()
	          FROM runtime_versions rv WHERE rv.id = $5`, dualArmBuildID, w.tenantA, imgID, dualArmRef, rtID)
	img.exec(`UPDATE target_nodes
	          SET arch = 'amd64,arm64',
	              cluster = jsonb_set(cluster, '{nodes,1,requested}', '{"cpu_millis":4000,"memory_bytes":8589934592}'::jsonb, true)
	          WHERE id = $1`, enrolled.NodeID)
	img.exec(`UPDATE target_nodes SET arch = 'amd64' WHERE id = $1`, poolNodeID)

	rExplicit := img.create(w.adminA, w.p1, map[string]any{"custom_image_id": imgID, "target_id": targetID, "instance_class": "k8s-2c4g"})
	expect(t, rExplicit, http.StatusAccepted, "")
	instExplicit := instOf(rExplicit)["id"].(string)
	gotExplicit := lp.waitState(t, instExplicit, "running")
	if gotExplicit.str("node_id") != enrolled.NodeID || gotExplicit.str("custom_image_build_id") != dualArmBuildID {
		t.Fatalf("explicit mixed-arch K8s instance = (node=%q, build=%q), want (%q, %q)",
			gotExplicit.str("node_id"), gotExplicit.str("custom_image_build_id"), enrolled.NodeID, dualArmBuildID)
	}
	if gotArch := img.lastEnsureArch(f); gotArch != "arm64" {
		t.Fatalf("explicit mixed-arch K8s Ensure arch = %q, want arm64", gotArch)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+instExplicit+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instExplicit, "stopped")

	img.exec(`UPDATE instance_classes SET allowed_target_types = '{docker,kubernetes}' WHERE tenant_id = $1 AND key = 'k8s-2c4g'`, w.tenantA)
	rAuto := img.create(w.adminA, w.p1, map[string]any{"custom_image_id": imgID, "instance_class": "k8s-2c4g"})
	expect(t, rAuto, http.StatusAccepted, "")
	instAuto := instOf(rAuto)["id"].(string)
	gotAuto := lp.waitState(t, instAuto, "running")
	if gotAuto.str("node_id") != enrolled.NodeID || gotAuto.str("custom_image_build_id") != dualArmBuildID {
		t.Fatalf("auto-placed instance = (node=%q, build=%q), want tenant own node (%q, %q) instead of pool %q",
			gotAuto.str("node_id"), gotAuto.str("custom_image_build_id"), enrolled.NodeID, dualArmBuildID, poolNodeID)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+instAuto+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instAuto, "stopped")

	bigTargetResp := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-501-" + ids.New(ids.Target)[4:], "type": "kubernetes",
	}, bearer(w.adminA), h)
	expect(t, bigTargetResp, http.StatusCreated, "")
	bigTargetID := bigTargetResp.str("id")
	bigRegToken := c.do(http.MethodPost, "/targets/"+bigTargetID+"/registration-tokens", nil, bearer(w.adminA), h).str("token")

	clusterNodes501 := make([]*tunnelv1.ClusterNode, 0, 501)
	for i := range 500 {
		clusterNodes501 = append(clusterNodes501, &tunnelv1.ClusterNode{
			Name: fmt.Sprintf("arm-%03d", i), Ready: true, Arch: "arm64", OsImage: "Linux", Kernel: "6.8.0", ContainerRuntime: "containerd",
			Allocatable: &tunnelv1.Resources{CpuMillis: 4000, MemoryBytes: 8 << 30},
		})
	}
	clusterNodes501 = append(clusterNodes501, &tunnelv1.ClusterNode{
		Name: "amd-500", Ready: true, Arch: "amd64", OsImage: "Linux", Kernel: "6.8.0", ContainerRuntime: "containerd",
		Allocatable: &tunnelv1.Resources{CpuMillis: 4000, MemoryBytes: 8 << 30},
	})
	legacyOpInfo := &tunnelv1.NodeInfo{
		DataProtection: true,
		Hostname:       "big-mixed-cluster", AgentVersion: "0.0.9-legacy", Os: "linux", Arch: "arm64", Kernel: "6.8.0",
		FormFactor: "kubernetes", SandboxRuntimes: []string{"runc"},
		Capacity: &tunnelv1.Resources{CpuMillis: 501 * 4000, MemoryBytes: 501 * (8 << 30)},
		Cluster:  &tunnelv1.ClusterInfo{Version: "v1.32.0", Nodes: clusterNodes501},
	}
	bigFake := &fakeNode{state: map[string]string{}, ensures: map[string]int{}, deletes: map[string]int{}}
	bigFake.runtime, bigFake.rt = startFakeRuntimeAgent(t, lp.nodePlatform)
	bectx, becancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer becancel()
	bigEnrolled, err := tunnel.Enroll(bectx, lp.enrollAddr, "localhost", tunnel.CertificateFingerprint(lp.built.CA.Certificate()), bigRegToken, legacyOpInfo)
	if err != nil {
		t.Fatalf("enroll 501-node k8s cluster: %v", err)
	}
	bigFake.agent = tunnel.NewAgent(tunnel.AgentConfig{
		Address: lp.hubAddr, ServerName: "localhost", CA: bigEnrolled.CA, Certs: tunnel.NewMemoryCertStore(bigEnrolled.Cert),
		Node: func() *tunnelv1.NodeInfo { return legacyOpInfo },
		Heartbeat: func() *tunnelv1.Heartbeat {
			return &tunnelv1.Heartbeat{HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1}}
		},
		Handler: bigFake,
		Dial: func(ctx context.Context, _ string, port uint32) (net.Conn, error) {
			if port != runtimeagent.ControlPort {
				return nil, fmt.Errorf("port %d is not served", port)
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", bigFake.runtime)
		},
		Backoff: tunnel.Backoff{Initial: 50 * time.Millisecond, Max: 300 * time.Millisecond},
		Logger:  discard,
	})
	bactx, bacancel := context.WithCancel(context.Background())
	bdone := make(chan struct{})
	go func() { _ = bigFake.agent.Run(bactx); close(bdone) }()
	t.Cleanup(func() { bacancel(); <-bdone })

	var bigNodeDTO map[string]any
	eventually(t, "501-node k8s cluster ready", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+bigTargetID+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		for _, item := range items {
			node, _ := item.(map[string]any)
			if node["id"] == bigEnrolled.NodeID && node["status"] == "ready" {
				bigNodeDTO = node
				return true
			}
		}
		return false
	})
	bigClusterDTO, _ := bigNodeDTO["cluster"].(map[string]any)
	bigNodesSlice, _ := bigClusterDTO["nodes"].([]any)
	if len(bigNodesSlice) != 500 || bigClusterDTO["nodes_truncated"] != true ||
		bigClusterDTO["node_count"] != float64(501) || bigClusterDTO["ready_node_count"] != float64(501) {
		t.Fatalf("501-node cluster DTO = (shown=%d, truncated=%v, total=%v, ready=%v), want (500, true, 501, 501)",
			len(bigNodesSlice), bigClusterDTO["nodes_truncated"], bigClusterDTO["node_count"], bigClusterDTO["ready_node_count"])
	}

	amdOnlyImgID := img.createImage("big-cluster-amd64-only")
	img.seedBuild(amdOnlyImgID, 1, rtID)
	img.publish(amdOnlyImgID, 1)

	rBig := img.create(w.adminA, w.p1, map[string]any{"custom_image_id": amdOnlyImgID, "target_id": bigTargetID, "instance_class": "k8s-2c4g"})
	expect(t, rBig, http.StatusAccepted, "")
	instBig := instOf(rBig)["id"].(string)
	if got := lp.waitState(t, instBig, "running"); got.str("node_id") != bigEnrolled.NodeID {
		t.Fatalf("501-node instance node = %q, want %q", got.str("node_id"), bigEnrolled.NodeID)
	}
	if gotArch := img.lastEnsureArch(bigFake); gotArch != "amd64" {
		t.Fatalf("501-node Ensure arch = %q, want amd64", gotArch)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+instBig+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instBig, "stopped")

	img.exec(`UPDATE target_nodes
	          SET arch = 'arm64',
	              cluster = cluster - 'nodes_truncated' - 'node_count' - 'ready_node_count' - 'ready_arches'
	          WHERE id = $1`, bigEnrolled.NodeID)
	legacyNodeItems, _ := c.do(http.MethodGet, "/targets/"+bigTargetID+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
	legacyClusterDTO, _ := legacyNodeItems[0].(map[string]any)["cluster"].(map[string]any)
	if legacyClusterDTO["nodes_truncated"] != true || legacyClusterDTO["node_count"] != nil {
		t.Fatalf("legacy 500-node cluster DTO = (truncated=%v, node_count=%v), want (true, nil)",
			legacyClusterDTO["nodes_truncated"], legacyClusterDTO["node_count"])
	}
	rLegacy := img.create(w.adminA, w.p1, map[string]any{"custom_image_id": amdOnlyImgID, "target_id": bigTargetID, "instance_class": "k8s-2c4g"})
	expect(t, rLegacy, http.StatusAccepted, "")
	instLegacy := instOf(rLegacy)["id"].(string)
	if got := lp.waitState(t, instLegacy, "running"); got.str("node_id") != bigEnrolled.NodeID {
		t.Fatalf("legacy 500-node instance node = %q, want %q", got.str("node_id"), bigEnrolled.NodeID)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+instLegacy+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instLegacy, "stopped")

	rLegacyArm := img.create(w.adminA, w.p1, map[string]any{"custom_image_id": armImgID, "target_id": bigTargetID, "instance_class": "k8s-2c4g"})
	expect(t, rLegacyArm, http.StatusAccepted, "")
	instLegacyArm := instOf(rLegacyArm)["id"].(string)
	if got := lp.waitState(t, instLegacyArm, "running"); got.str("node_id") != bigEnrolled.NodeID {
		t.Fatalf("legacy 500-node arm64 instance node = %q, want %q", got.str("node_id"), bigEnrolled.NodeID)
	}
	if gotArch := img.lastEnsureArch(bigFake); gotArch != "arm64" {
		t.Fatalf("legacy 500-node arm64 Ensure arch = %q, want arm64", gotArch)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+instLegacyArm+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instLegacyArm, "stopped")

	img.exec(`UPDATE execution_targets SET build_enabled = false WHERE id = $1`, targetID)
	img.exec(`UPDATE execution_targets SET build_enabled = true WHERE id = $1`, bigTargetID)
	img.exec(`UPDATE target_nodes
	          SET arch = 'arm64', sandbox_runtimes = '{runc,runsc}',
	              cluster = cluster - 'nodes_truncated' - 'node_count' - 'ready_node_count' - 'ready_arches'
	          WHERE id = $1`, bigEnrolled.NodeID)
	legacyBuildImgID := img.createImage("legacy-501-builder-amd64")
	legacyBuildID := ids.New(ids.CustomImageBuild)
	img.exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status)
	          SELECT $1, $2, $3, 1, rv.id, rv.image_ref, 'linux/amd64', 'manual', 'queued'
	          FROM runtime_versions rv WHERE rv.id = $4`, legacyBuildID, w.tenantA, legacyBuildImgID, rtID)
	if err := builds.SweepImageBuilds(context.Background(), time.Now()); err != nil {
		t.Fatalf("SweepImageBuilds on legacy 500-node cluster: %v", err)
	}
	var legacyBuildStatus, legacyBuildNode string
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT status, coalesce(builder_node_id, '') FROM custom_image_builds WHERE id = $1`, legacyBuildID).Scan(&legacyBuildStatus, &legacyBuildNode)
	}); err != nil {
		t.Fatal(err)
	}
	if legacyBuildStatus != "preparing" || legacyBuildNode != bigEnrolled.NodeID {
		t.Fatalf("legacy 500-node amd64 build = (%q, %q), want (preparing, %q)", legacyBuildStatus, legacyBuildNode, bigEnrolled.NodeID)
	}

	img.exec(`UPDATE target_nodes
	          SET arch = 'arm64',
	              cluster = jsonb_set(cluster, '{ready_arches}', '["arm64"]'::jsonb, true)
	          WHERE id = $1`, bigEnrolled.NodeID)
	ensuresBeforeStart := bigFake.count(bigFake.ensures, instBig)
	rStartBlocked := c.do(http.MethodPost, "/instances/"+instBig+":start", nil, bearer(w.adminA), h)
	expect(t, rStartBlocked, http.StatusAccepted, "")
	startOpID := rStartBlocked.body["operation"].(map[string]any)["id"].(string)
	eventually(t, "placed amd64 start waits on arm64-only ready_arches", func() bool {
		op := c.do(http.MethodGet, "/operations/"+startOpID, nil, bearer(w.adminA), h)
		return op.str("waiting_reason") == "NO_CAPACITY"
	})
	if got := bigFake.count(bigFake.ensures, instBig); got != ensuresBeforeStart {
		t.Fatalf("placed amd64 start dispatched Ensure (%d -> %d) despite ready_arches=[arm64]", ensuresBeforeStart, got)
	}
	expect(t, c.do(http.MethodPost, "/operations/"+startOpID+":cancel", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instBig, "stopped")

	expect(t, c.do(http.MethodPost, "/instances/"+instBig+":upgrade", map[string]any{"custom_image_id": nil}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/instances/"+instBig+":start", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	gotStd := lp.waitState(t, instBig, "running")
	if gotStd.str("custom_image_id") != "" {
		t.Fatalf("switched-to-standard instance custom_image_id = %q, want empty", gotStd.str("custom_image_id"))
	}
	expect(t, c.do(http.MethodPost, "/instances/"+instBig+":stop", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, instBig, "stopped")
}
