//go:build integration

package lifecycle

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type dataDispatchControl struct {
	tunnel.NodeControl
	dispatched chan *tunnelv1.EnsureInstance
	sendErr    error
}

func (d *dataDispatchControl) Send(_ context.Context, _ string, msg *tunnelv1.ControlMessage) error {
	d.dispatched <- msg.GetEnsure()
	return d.sendErr
}

func seedNodeDataDispatch(t *testing.T, db *store.Store) func() (sqlc.Operation, sqlc.AgentInstance) {
	t.Helper()
	return seedDataDispatch(t, db, "durable")
}

func seedDataDispatch(t *testing.T, db *store.Store, dataClass string) func() (sqlc.Operation, sqlc.AgentInstance) {
	t.Helper()
	ctx := t.Context()
	planID := ids.New(ids.Plan)
	tntID := ids.New(ids.Tenant)
	prjID := ids.New(ids.Project)
	usrID := ids.New(ids.User)
	rtvID := ids.New(ids.RuntimeVersion)
	tgtID := ids.New(ids.Target)
	nodID := ids.New(ids.Node)
	instID := ids.New(ids.Instance)
	opID := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Test Plan')`, planID, "p-"+planID[4:10]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Test Tenant', $3)`, tntID, "t-"+tntID[4:10], planID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'User')`, usrID, "u-"+usrID[4:10]+"@example.com"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, 'proj', 'proj', $3)`, prjID, tntID, usrID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, '1.0.0', 'img@sha256:0000000000000000000000000000000000000000000000000000000000000001', '1.0.0', 'published')`, rtvID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'docker-tgt', 'docker', 'tenant')`, tgtID, tntID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, durable_stop_ack, firewall_healthy, firewall_status) VALUES ($1, $2, $3, 'nod-1', true, true, 'healthy')`, nodID, tntID, tgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id,tenant_id,project_id,owner_id,name,state,desired_state,target_id,node_id,runtime_version_id,instance_class,cpu_millis,memory_bytes,disk_bytes,image,data_class)
			VALUES ($1,$2,$3,$4,'data-cas','provisioning','running',$5,$6,$7,'standard-2c4g',2000,4294967296,10737418240,'image',$8)`,
			instID, tntID, prjID, usrID, tgtID, nodID, rtvID, dataClass); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO operations (id,tenant_id,project_id,instance_id,type,status,phase,actor_type)
			VALUES ($1,$2,$3,$4,'create','running','ensure','user')`, opID, tntID, prjID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return func() (sqlc.Operation, sqlc.AgentInstance) {
		t.Helper()
		var op sqlc.Operation
		var inst sqlc.AgentInstance
		if err := db.WithScope(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries) error {
			var err error
			op, err = q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tntID, ID: opID})
			if err != nil {
				return err
			}
			inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tntID, ID: instID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return op, inst
	}
}

func TestNodeDataDispatchCAS(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, logger := startQueueDB(t)
	load := seedNodeDataDispatch(t, db)
	op, inst := load()
	opID, tntID, instID := op.ID, op.TenantID, inst.ID
	c := NewController(Options{Store: db, Logger: logger, MaxAttempts: 8})
	dispatched := make(chan *tunnelv1.EnsureInstance, 4)
	send := func(op sqlc.Operation, inst sqlc.AgentInstance, sendErr error) {
		ctrl := NewController(Options{Store: db, Logger: logger, MaxAttempts: 8, Nodes: &dataDispatchControl{dispatched: dispatched, sendErr: sendErr}})
		_, err := ctrl.sendEnsure(ctx, op, inst)
		if err != nil {
			t.Errorf("dispatch: %v", err)
		}
	}
	check := func(attempt string, allow bool) {
		t.Helper()
		if len(dispatched) != 1 {
			t.Fatalf("dispatched %d commands", len(dispatched))
		}
		r := <-dispatched
		if r.AllowCreateData == nil || r.GetAllowCreateData() != allow || r.DataOwnerOpId != opID || r.DataGeneration != 0 || r.OperationId != opID+attempt || r.FenceSeq == 0 {
			t.Fatalf("attempt=%s allow=%t owner=%s generation=%d fence=%d", r.OperationId, r.GetAllowCreateData(), r.DataOwnerOpId, r.DataGeneration, r.FenceSeq)
		}
	}
	c.o.TunnelBootstrap = func(context.Context, sqlc.AgentInstance, bool) (map[string]string, error) {
		return nil, errors.New("bootstrap not ready")
	}
	if _, err := c.sendEnsure(ctx, op, inst); err != nil {
		t.Fatal(err)
	}
	op, inst = load()
	if op.Attempts != 0 || op.EnsureDispatched || inst.DataDispatched || inst.DataOwnerOpID != "" {
		t.Fatal("preparation failure consumed the first dispatch")
	}
	send(op, inst, errors.Join(tunnel.ErrExplicitRejection, tunnel.ErrDataProtectionRequired))
	check(".1", true)
	op, inst = load()
	if inst.DataDispatched || inst.DataVerified || op.Phase != phaseEnsure {
		t.Fatal("explicit rejection left an outstanding dispatch")
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { send(op, inst, context.DeadlineExceeded) })
	}
	wg.Wait()
	check(".2", true)
	op, inst = load()
	if !inst.DataDispatched || inst.DataVerified || op.Phase != phaseAwaitEnsure || op.Attempts != 2 {
		t.Fatal("ambiguous delivery lost its outstanding attempt")
	}
	if _, err := c.setPhaseFor(ctx, op, inst, phaseEnsure, op.PhaseAttempts); err != nil {
		t.Fatal(err)
	}
	op, inst = load()
	send(op, inst, tunnel.ErrExplicitRejection)
	check(".3", false)
	op, inst = load()
	if !inst.DataDispatched || inst.DataOwnerOpID != opID {
		t.Fatal("rejected verification released a prior ambiguous creation")
	}
	send(op, inst, nil)
	check(".4", false)
	op, inst = load()
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		proof := sqlc.RecordOperationNodeResultWithProofParams{
			ID: opID, NodeID: inst.NodeID, Attempts: op.Attempts, NodeResult: "ok",
			NodeDataGeneration: inst.DataGeneration, NodeDataVerified: true, NodeDataOwnerOpID: opID,
		}
		stale := proof
		stale.Attempts--
		if _, err := q.RecordOperationNodeResultWithProof(ctx, stale); !errors.Is(err, pgx.ErrNoRows) {
			return errors.New("late attempt occupied current receipt")
		}
		stale = proof
		stale.NodeID.String = ids.New(ids.Node)
		if _, err := q.RecordOperationNodeResultWithProof(ctx, stale); !errors.Is(err, pgx.ErrNoRows) {
			return errors.New("wrong node occupied current receipt")
		}
		row, err := q.RecordOperationNodeResultWithProof(ctx, proof)
		if err != nil {
			return err
		}
		if row.Phase != phaseAwaitEnsure || row.DataOwnerOpID != opID || row.NodeDataOwnerOpID != opID || row.NodeDataGeneration != row.DataGeneration || !row.NodeDataVerified {
			return errors.New("accepted receipt did not match dispatched generation")
		}
		if _, err := q.RecordOperationNodeResultWithProof(ctx, proof); !errors.Is(err, pgx.ErrNoRows) {
			return errors.New("duplicate receipt overwrote first result")
		}
		verify := sqlc.MarkInstanceDataVerifiedParams{TenantID: tntID, ID: instID, DataOwnerOpID: opID, DataGeneration: inst.DataGeneration}
		mismatch := verify
		mismatch.DataGeneration++
		if n, err := q.MarkInstanceDataVerified(ctx, mismatch); n != 0 || err != nil {
			return errors.New("wrong generation accepted")
		}
		mismatch = verify
		mismatch.DataOwnerOpID = ids.New(ids.Operation)
		if n, err := q.MarkInstanceDataVerified(ctx, mismatch); n != 0 || err != nil {
			return errors.New("wrong owner accepted")
		}
		if n, err := q.MarkInstanceDataVerified(ctx, verify); n != 1 || err != nil {
			return errors.New("current proof failed CAS")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	op, inst = load()
	if !inst.DataVerified || op.NodeResult != "ok" || !op.NodeDataVerified {
		t.Fatal("current verification did not persist")
	}
}

func TestNodeEnsureChecksPolicyBeforeBootstrap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, logger := startQueueDB(t)
	load := seedNodeDataDispatch(t, db)
	op, inst := load()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tenants SET t3_policy = '{"allowed_clients":["remote"]}' WHERE id = $1`, inst.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := NewController(Options{Store: db, Logger: logger, TunnelBootstrap: func(context.Context, sqlc.AgentInstance, bool) (map[string]string, error) {
		t.Fatal("unrunnable policy reached bootstrap")
		return nil, nil
	}})
	if n, err := c.sendEnsure(ctx, op, inst); err != nil || !n.done {
		t.Fatalf("unrunnable policy: %+v, %v", n, err)
	}
	op, inst = load()
	if op.Status != OpStatusFailed || op.ErrorCode != ReasonRuntimeNotReady || op.Attempts != 0 || op.EnsureDispatched || inst.DataDispatched || inst.LastEnsureOpID.Valid {
		t.Fatalf("rejection status=%s code=%s attempts=%d dispatched=%t", op.Status, op.ErrorCode, op.Attempts, inst.DataDispatched)
	}
}

func TestNodeRecoveryDataGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, phase, state string }{
		{OpRebuild, phaseAwaitRebuildDelete, "rebuilding"},
		{OpRebuild, phaseAwaitRebuildKeepDelete, "rebuilding"},
		{OpReclaim, phaseAwaitReclaimDelete, "reclaiming"},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, logger := startQueueDB(t)
			load := seedNodeDataDispatch(t, db)
			op, inst := load()
			c := NewController(Options{Store: db, Logger: logger})
			snapID := ids.New(ids.Snapshot)
			if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
				if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
					ID: snapID, TenantID: inst.TenantID, InstanceID: inst.ID, ProjectID: inst.ProjectID, OwnerID: inst.OwnerID,
					ObjectKey: snapID, Type: "reclaim",
				}); err != nil {
					return err
				}
				if _, err := q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{ID: snapID, TenantID: inst.TenantID, SizeBytes: 1, Segments: 1}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state=$2, data_dispatched=true, data_verified=true,
					data_owner_op_id=$3, data_generation=3 WHERE id=$1`, inst.ID, tc.state, ids.New(ids.Operation)); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE operations SET type=$2, phase=$3, node_result='ok', attempts=2, snapshot_id=$4 WHERE id=$1`, op.ID, tc.kind, tc.phase, snapID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			op, inst = load()
			complete := c.rebuildDeleted
			if tc.phase == phaseAwaitRebuildKeepDelete {
				complete = c.rebuildKeptDeleted
			}
			if tc.kind == OpReclaim {
				complete = c.reclaimDeleted
			}
			stale := op
			stale.Attempts--
			if _, err := complete(ctx, stale, inst); err != nil {
				t.Fatal(err)
			}
			if cur, got := load(); cur.Phase != op.Phase || cur.Status != op.Status || !got.NodeID.Valid || got.DataGeneration != inst.DataGeneration || !got.DataVerified {
				t.Fatal("stale completion changed placement or data")
			}
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() {
					if _, err := complete(ctx, op, inst); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			cur, got := load()
			if got.DataGeneration != inst.DataGeneration+1 || got.DataOwnerOpID != "" || got.DataDispatched || got.DataVerified || got.NodeID.Valid {
				t.Fatalf("post-delete generation=%d owner=%q dispatched=%t verified=%t placed=%t", got.DataGeneration, got.DataOwnerOpID, got.DataDispatched, got.DataVerified, got.NodeID.Valid)
			}
			if tc.kind == OpReclaim {
				if cur.Status != OpStatusSucceeded || got.State != "archived" || got.ArchiveSnapshotID.String != snapID {
					t.Fatal("archive did not commit with the new generation")
				}
			} else if cur.Phase != phaseSchedule {
				t.Fatal("rebuild did not schedule with the new generation")
			}
		})
	}
}

func TestModeBDeleteVerificationUsesNormalRetryFence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		modeB, absent bool
		err           error
		wantRetry     bool
	}{
		{name: "mode B resource still exists", modeB: true, absent: false, wantRetry: true},
		{name: "mode B lookup failed", err: errors.New("target lookup failed"), wantRetry: true},
		{name: "non mode B node", modeB: false, wantRetry: false},
		{name: "mode B resource absent", modeB: true, absent: true, wantRetry: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, logger := startQueueDB(t)
			load := seedNodeDataDispatch(t, db)
			op, _ := load()
			if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE operations SET type='purge',status='running',phase='await_delete',attempts=2,phase_attempts=1,node_result='ok' WHERE id=$1`, op.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			op, inst := load()
			c := NewController(Options{Store: db, Logger: logger, MaxAttempts: 8})
			calls := 0
			c.o.K8sModeBVerifier = func(context.Context, sqlc.AgentInstance) (bool, bool, error) {
				calls++
				return tc.modeB, tc.absent, tc.err
			}
			completed := 0
			n, err := c.awaitNode(ctx, op, inst, time.Minute, phaseDelete, func(context.Context, sqlc.Operation, sqlc.AgentInstance) (next, error) {
				completed++
				return finished, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantRetry {
				if n.wait == 0 || completed != 0 || calls != 1 {
					t.Fatalf("retry next=%+v completed=%d verifier calls=%d", n, completed, calls)
				}
				cur, _ := load()
				if cur.Phase != phaseDelete || cur.Attempts != op.Attempts || cur.PhaseAttempts != op.PhaseAttempts || cur.NodeResult != "" {
					t.Fatalf("retry state phase=%q attempts=%d phase_attempts=%d result=%q", cur.Phase, cur.Attempts, cur.PhaseAttempts, cur.NodeResult)
				}
			} else if !n.done || completed != 1 || calls != 1 {
				t.Fatalf("successful absence next=%+v completed=%d verifier calls=%d", n, completed, calls)
			}
		})
	}
}

func TestCustomImageDispatchEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                 string
		nodes, verifying, block, runtimeOnly bool
	}{
		{"node", true, false, false, false},
		{"external", false, false, false, false},
		{"verification", true, true, false, false},
		{"blocked-verification-node", true, true, true, false},
		{"blocked-verification-external", false, true, true, false},
		{"blocked-build", true, false, true, false},
		{"blocked-runtime", true, true, true, true},
		{"stale-runtime", false, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, logger := startQueueDB(t)
			dataClass := "durable"
			if tc.runtimeOnly {
				dataClass = "ephemeral"
			}
			load := seedDataDispatch(t, db, dataClass)
			_, inst := load()
			imageID, buildID, proofID := ids.New(ids.CustomImage), ids.New(ids.CustomImageBuild), ids.New(ids.RuntimeVerification)
			const ref = "registry.test/custom@sha256:0000000000000000000000000000000000000000000000000000000000000002"
			status, verification := "succeeded", "passed"
			if tc.verifying {
				status, verification = "verifying", "running"
			}
			scope := store.Scope{Platform: true}
			if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
				if tc.runtimeOnly {
					if _, err := tx.Exec(ctx, `INSERT INTO runtime_verifications (id,runtime_version_id,tenant_id,status,created_by,instance_id)
						VALUES ($1,$2,$3,'running','test',$4)`, proofID, inst.RuntimeVersionID, inst.TenantID, inst.ID); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `INSERT INTO ephemeral_instance_leases (id,tenant_id,instance_id,owner_kind,owner_ref_id,expires_at)
						VALUES ('lease',$1,$2,'runtime_verification',$3,now()+interval '30 minutes')`, inst.TenantID, inst.ID, proofID); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `UPDATE agent_instances SET image=(SELECT image_ref FROM runtime_versions WHERE id=$1),
						node_id=CASE WHEN $2 THEN node_id END WHERE id=$3`, inst.RuntimeVersionID, tc.nodes, inst.ID)
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO custom_images (id,tenant_id,key,name) VALUES ($1,$2,'custom','custom')`, imageID, inst.TenantID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO custom_image_revisions (tenant_id,custom_image_id,revision,spec,spec_hash,dockerfile,approval_status)
					VALUES ($1,$2,1,'{}',repeat('a',64),'','not_required')`, inst.TenantID, imageID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds (id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,trigger,status,image_ref,verification_status,verification_id)
					SELECT $1,$2,$3,1,id,image_ref,'manual',$4,$5,$6,$7 FROM runtime_versions WHERE id=$8`, buildID, inst.TenantID, imageID, status, ref, verification, proofID, inst.RuntimeVersionID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO runtime_verifications (id,runtime_version_id,tenant_id,status,created_by,custom_image_build_id,instance_id)
					VALUES ($1,$2,$3,$4,'test',$5,$6)`, proofID, inst.RuntimeVersionID, inst.TenantID, verification, buildID, inst.ID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE agent_instances SET custom_image_id=$1, custom_image_build_id=$2, image=$3,
					node_id=CASE WHEN $4 THEN node_id END WHERE id=$5`, imageID, buildID, ref, tc.nodes, inst.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			op, inst := load()
			rec := &recordingProvider{caps: provider.Capabilities{Nodes: tc.nodes}}
			ctrl := NewController(Options{Store: db, Logger: logger, ProviderFor: func(context.Context, sqlc.AgentInstance) Provider { return rec }})
			prepared := false
			ctrl.SetRegistryAuth(func(ctx context.Context, inst sqlc.AgentInstance) (*provider.RegistryAuth, error) {
				err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
					change := `UPDATE runtime_versions SET metadata_revision=metadata_revision+1 WHERE id=$1`
					if tc.block {
						change = `UPDATE runtime_versions SET status='blocked' WHERE id=$1`
					}
					_, err := tx.Exec(ctx, change, inst.RuntimeVersionID)
					return err
				})
				prepared = err == nil
				return nil, err
			})
			if _, err := ctrl.sendEnsure(ctx, op, inst); err != nil {
				t.Fatal(err)
			}
			op, inst = load()
			if !prepared || len(rec.ensures) != 0 || op.Attempts != 0 || op.EnsureDispatched || inst.DataDispatched || inst.DataOwnerOpID != "" || op.Status != OpStatusFailed || op.ErrorCode != ReasonImagePrepareFailed {
				t.Fatalf("prepared=%t ensures=%d attempts=%d dispatched=%t data=%t status=%s code=%s", prepared, len(rec.ensures), op.Attempts, op.EnsureDispatched, inst.DataDispatched, op.Status, op.ErrorCode)
			}
		})
	}
}
