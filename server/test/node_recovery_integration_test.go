//go:build integration

package test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type recoverySkip struct {
	state   string
	desired string
}

func TestNodeReconcileRecoversOnlyUnexpectedlyStoppedInstances(t *testing.T) {
	lp := startNodeRecoveryPlatform(t)
	c, w := lp.c, lp.w
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, targetID, nodeID := lp.setupFakeNode(t)

	recoverID := ids.New(ids.Instance)
	states := map[string]recoverySkip{
		ids.New(ids.Instance): {state: "stopped", desired: "stopped"},
		ids.New(ids.Instance): {state: "hibernated", desired: "hibernated"},
		ids.New(ids.Instance): {state: "delete_pending", desired: "stopped"},
		ids.New(ids.Instance): {state: "failed", desired: "running"},
		ids.New(ids.Instance): {state: "running", desired: "running"},
		ids.New(ids.Instance): {state: "running", desired: "running"},
	}
	var missingID, activeID string
	for id, state := range states {
		if state.state == "running" && missingID == "" {
			missingID = id
		} else if state.state == "running" {
			activeID = id
		}
	}
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_instances
			    (id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, instance_class,
			     cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, actual_state)
			SELECT $1, $2, $3, $4, $1, 'running', 'running', $5, $6, 'standard-2c4g',
			       2000, 4294967296, 21474836480, id, image_ref, 'standard', 'running'
			FROM runtime_versions WHERE is_default LIMIT 1`,
			recoverID, w.tenantA, w.p1, mustUserID(t, c, w.memberA), targetID, nodeID)
		if err != nil {
			return err
		}
		for id, state := range states {
			_, err = tx.Exec(ctx, `
				INSERT INTO agent_instances
				SELECT (jsonb_populate_record(NULL::agent_instances, to_jsonb(i) || jsonb_build_object(
				  'id', $1::text, 'name', $1::text, 'state', $2::text, 'desired_state', $3::text,
				  'actual_state', 'running', 'delete_after', CASE WHEN $2 = 'delete_pending' THEN to_jsonb(now()+interval '1 hour') ELSE 'null'::jsonb END))).*
				FROM agent_instances i WHERE i.tenant_id = $4 AND i.id = $5`,
				id, state.state, state.desired, w.tenantA, recoverID)
			if err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type)
			VALUES ($1, $2, $3, $4, 'start', 'running', 'system')`,
			ids.New(ids.Operation), w.tenantA, w.p1, activeID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	reported := []*tunnelv1.InstanceStatus{{InstanceId: recoverID, State: "stopped"}}
	for id := range states {
		if id != missingID {
			reported = append(reported, &tunnelv1.InstanceStatus{InstanceId: id, State: "stopped"})
		}
	}
	msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
		Reconcile: &tunnelv1.ReconcileReport{Instances: reported},
	}}
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, msg); err != nil {
		t.Fatal(err)
	}
	xmin, updatedAt := readInstanceWriteVersion(t, w.tenantA, recoverID)
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, msg); err != nil {
		t.Fatal(err)
	}
	if gotXmin, gotUpdatedAt := readInstanceWriteVersion(t, w.tenantA, recoverID); gotXmin != xmin || !gotUpdatedAt.Equal(updatedAt) {
		t.Fatalf("unchanged reconcile wrote instance: xmin %s->%s updated_at %s->%s", xmin, gotXmin, updatedAt, gotUpdatedAt)
	}
	assertRecoveryPendingConfirmation(t, w.tenantA, recoverID)
	makeNodeRecoveryDue(t, w.tenantA, recoverID)
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, msg); err != nil {
		t.Fatal(err)
	}
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, msg); err != nil {
		t.Fatal(err)
	}

	assertNodeRecoveryRows(t, w.tenantA, recoverID, missingID, states)
	if n := auditCount(t, "restartInstance", recoverID, "success"); n != 1 {
		t.Fatalf("node recovery audits = %d, want 1", n)
	}

	startLifecycleWorkers(t, lp.built)
	lp.waitState(t, recoverID, "running")
	if got := f.count(f.ensures, recoverID); got != 1 {
		t.Fatalf("node recovery ensure calls = %d, want 1", got)
	}
}

func TestNodeRecoveryBackoffPersistsUntilStableRunning(t *testing.T) {
	lp := startNodeRecoveryPlatform(t)
	c, w := lp.c, lp.w
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, targetID, nodeID := lp.setupFakeNode(t)
	instanceID := insertRecoverableInstance(t, w, targetID, nodeID, mustUserID(t, c, w.memberA))
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state='running' WHERE tenant_id=$1 AND id=$2`, w.tenantA, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stopped := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{Reconcile: &tunnelv1.ReconcileReport{
		Instances: []*tunnelv1.InstanceStatus{{InstanceId: instanceID, State: "stopped"}},
	}}}
	running := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: &tunnelv1.InstanceStatus{
		InstanceId: instanceID, State: "running",
	}}}
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, stopped); err != nil {
		t.Fatal(err)
	}
	makeNodeRecoveryDue(t, w.tenantA, instanceID)
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, stopped); err != nil {
		t.Fatal(err)
	}
	finishRecoveryOperation(t, w.tenantA, instanceID)
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, running); err != nil {
		t.Fatal(err)
	}
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, stopped); err != nil {
		t.Fatal(err)
	}
	assertRecoveryBackoff(t, w.tenantA, instanceID, 1, 25*time.Second, 35*time.Second)

	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, running); err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state_changed_at=now()-interval '6 minutes' WHERE tenant_id=$1 AND id=$2`, w.tenantA, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, running); err != nil {
		t.Fatal(err)
	}
	assertRecoveryBackoff(t, w.tenantA, instanceID, 0, 0, 0)
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, stopped); err != nil {
		t.Fatal(err)
	}
	assertRecoveryBackoff(t, w.tenantA, instanceID, 0, 10*time.Second, 20*time.Second)
}

func TestNodeReconcileRepairsRunningIdentityMissingInPlace(t *testing.T) {
	lp := startNodeRecoveryPlatform(t)
	c, w := lp.c, lp.w
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, targetID, nodeID := lp.setupFakeNode(t)
	instanceID := insertRecoverableInstance(t, w, targetID, nodeID, mustUserID(t, c, w.memberA))
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state='running', actual_detail='' WHERE tenant_id=$1 AND id=$2`, w.tenantA, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	identityMissing := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{Reconcile: &tunnelv1.ReconcileReport{
		Instances: []*tunnelv1.InstanceStatus{{InstanceId: instanceID, State: "running", Detail: "identity_missing"}},
	}}}
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, identityMissing); err != nil {
		t.Fatal(err)
	}
	assertRecoveryBackoff(t, w.tenantA, instanceID, 0, 10*time.Second, 20*time.Second)
	makeNodeRecoveryDue(t, w.tenantA, instanceID)
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, identityMissing); err != nil {
		t.Fatal(err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var state, opType, idempKey string
		if err := tx.QueryRow(ctx, `
			SELECT i.state, o.type, coalesce(o.idempotency_key, '')
			FROM agent_instances i
			JOIN operations o ON o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.status IN ('pending', 'running')
			WHERE i.tenant_id=$1 AND i.id=$2`, w.tenantA, instanceID).Scan(&state, &opType, &idempKey); err != nil {
			return err
		}
		if state != "running" {
			t.Fatalf("in-place identity repair must keep instance state running, got %q", state)
		}
		if opType != lifecycle.OpStart || len(idempKey) <= len(lifecycle.IdentityRepairIdempotencyPrefix) ||
			idempKey[:len(lifecycle.IdentityRepairIdempotencyPrefix)] != lifecycle.IdentityRepairIdempotencyPrefix {
			t.Fatalf("unexpected operation for identity_missing: type=%q idempotency_key=%q", opType, idempKey)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state_changed_at=now()-interval '6 minutes' WHERE tenant_id=$1 AND id=$2`, w.tenantA, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: &tunnelv1.InstanceStatus{
		InstanceId: instanceID, State: "running", Detail: "identity_missing",
	}}}); err != nil {
		t.Fatal(err)
	}
	assertRecoveryBackoff(t, w.tenantA, instanceID, 1, 20*time.Second, 35*time.Second)

	healthy := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: &tunnelv1.InstanceStatus{
		InstanceId: instanceID, State: "running", Detail: "",
	}}}
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, healthy); err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state_changed_at=now()-interval '6 minutes' WHERE tenant_id=$1 AND id=$2`, w.tenantA, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, healthy); err != nil {
		t.Fatal(err)
	}
	assertRecoveryBackoff(t, w.tenantA, instanceID, 0, 0, 0)
}

func finishRecoveryOperation(t *testing.T, tenantID, instanceID string) {
	t.Helper()
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE operations SET status='succeeded', finished_at=now()
			WHERE tenant_id=$1 AND instance_id=$2 AND type='restart' AND status IN ('pending','running')`, tenantID, instanceID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state='running' WHERE tenant_id=$1 AND id=$2`, tenantID, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func assertRecoveryBackoff(t *testing.T, tenantID, instanceID string, wantAttempts int, minDelay, maxDelay time.Duration) {
	t.Helper()
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var attempts int
		var notBefore *time.Time
		if err := tx.QueryRow(ctx, `
			SELECT node_recovery_attempts, node_recovery_not_before
			FROM agent_instances WHERE tenant_id=$1 AND id=$2`, tenantID, instanceID).Scan(&attempts, &notBefore); err != nil {
			return err
		}
		if attempts != wantAttempts {
			t.Fatalf("recovery attempts = %d, want %d", attempts, wantAttempts)
		}
		if minDelay == 0 && maxDelay == 0 {
			if notBefore != nil {
				t.Fatalf("recovery not_before = %s, want NULL", *notBefore)
			}
			return nil
		}
		if notBefore == nil {
			t.Fatal("recovery not_before is NULL")
		}
		delay := time.Until(*notBefore)
		if delay < minDelay || delay > maxDelay {
			t.Fatalf("recovery delay = %s, want [%s,%s]", delay, minDelay, maxDelay)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func readInstanceWriteVersion(t *testing.T, tenantID, instanceID string) (string, time.Time) {
	t.Helper()
	ctx := context.Background()
	var xmin string
	var updatedAt time.Time
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT xmin::text, updated_at FROM agent_instances WHERE tenant_id=$1 AND id=$2`, tenantID, instanceID).
			Scan(&xmin, &updatedAt)
	}); err != nil {
		t.Fatal(err)
	}
	return xmin, updatedAt
}

func assertRecoveryPendingConfirmation(t *testing.T, tenantID, instanceID string) {
	t.Helper()
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var state, actual string
		var attempts, operations int
		var notBefore time.Time
		if err := tx.QueryRow(ctx, `
			SELECT state, actual_state, node_recovery_attempts, node_recovery_not_before,
			       (SELECT count(*) FROM operations o WHERE o.tenant_id=i.tenant_id AND o.instance_id=i.id AND o.type='restart')
			FROM agent_instances i WHERE i.tenant_id=$1 AND i.id=$2`, tenantID, instanceID).
			Scan(&state, &actual, &attempts, &notBefore, &operations); err != nil {
			return err
		}
		if state != "running" || actual != "stopped" || attempts != 0 || operations != 0 || !notBefore.After(time.Now().Add(-time.Second)) {
			t.Fatalf("pending confirmation = %s/%s attempts=%d operations=%d not_before=%s", state, actual, attempts, operations, notBefore)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func makeNodeRecoveryDue(t *testing.T, tenantID, instanceID string) {
	t.Helper()
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET node_recovery_not_before=now()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, tenantID, instanceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func startNodeRecoveryPlatform(t *testing.T) *lifecyclePlatform {
	t.Helper()
	controlLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Tunnel.ControlAddr = controlLis.Addr().String()
		cfg.Secrets.MasterKey = testMasterKey
		cfg.Lifecycle.StopGrace = 2 * time.Second
		cfg.Lifecycle.ReadyTimeout = 30 * time.Second
		cfg.Lifecycle.EnsureTimeout = 30 * time.Second
	})
	np := startNodePlatform(t, built)
	cert, err := built.CA.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(cert, built.CA))...)
	(&tunnel.ControlServer{Nodes: np.hub, Logger: discard}).Register(server)
	go func() { _ = server.Serve(controlLis) }()
	t.Cleanup(server.Stop)
	return &lifecyclePlatform{nodePlatform: np, c: c, w: setupWorld(t, c)}
}

func assertNodeRecoveryRows(t *testing.T, tenantID, recoverID, missingID string, skipped map[string]recoverySkip) {
	t.Helper()
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var state string
		var operations int
		if err := tx.QueryRow(ctx, `
			SELECT state, (SELECT count(*) FROM operations o WHERE o.tenant_id=$1 AND o.instance_id=i.id AND o.type='restart')
			FROM agent_instances i WHERE i.tenant_id=$1 AND i.id=$2`, tenantID, recoverID).Scan(&state, &operations); err != nil {
			return err
		}
		if state != "restarting" || operations != 1 {
			t.Fatalf("recovery instance = state %s, restart operations %d", state, operations)
		}
		for id, want := range skipped {
			var gotState, actual string
			var restartOperations int
			if err := tx.QueryRow(ctx, `
				SELECT state, actual_state,
				       (SELECT count(*) FROM operations o WHERE o.tenant_id=$1 AND o.instance_id=i.id AND o.type='restart')
				FROM agent_instances i WHERE i.tenant_id=$1 AND i.id=$2`, tenantID, id).
				Scan(&gotState, &actual, &restartOperations); err != nil {
				return err
			}
			wantActual := "stopped"
			if id == missingID {
				wantActual = "missing"
			}
			if gotState != want.state || actual != wantActual || restartOperations != 0 {
				t.Fatalf("skipped instance %s = %s/%s restart=%d, want %s/%s restart=0",
					id, gotState, actual, restartOperations, want.state, wantActual)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
