//go:build integration

package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func seedPolicyInstance(t *testing.T, db *store.Store) (domain.PolicyReceipt, func() sqlc.AgentInstance) {
	t.Helper()
	ctx := context.Background()
	tenant, instance, run := ids.New(ids.Tenant), ids.New(ids.Instance), ids.New(ids.Operation)
	scope := store.Scope{TenantID: tenant}
	receipt := domain.PolicyReceipt{
		ProjectionVersion: domain.ManagedProjectionVersion, Loaded: true, NormalizedDigest: strings.Repeat("a", 64),
		RunOpID: run, ConfigSeq: 8, BootEpoch: "epoch", PolicyGeneration: 2, CapabilityRevision: 7,
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		plan, user, project := ids.New(ids.Plan), ids.New(ids.User), ids.New(ids.Project)
		runtimeID, target, node := ids.New(ids.RuntimeVersion), ids.New(ids.Target), ids.New(ids.Node)
		const image = "img@sha256:0000000000000000000000000000000000000000000000000000000000000001"
		batch := &pgx.Batch{}
		batch.Queue(`INSERT INTO plans (id,key,name) VALUES ($1,'receipt-plan','test')`, plan)
		batch.Queue(`INSERT INTO tenants (id,slug,name,plan_id) VALUES ($1,'receipt','test',$2)`, tenant, plan)
		batch.Queue(`INSERT INTO users (id,email,name) VALUES ($1,'receipt@example.com','test')`, user)
		batch.Queue(`INSERT INTO projects (id,tenant_id,slug,name,created_by) VALUES ($1,$2,'proj','test',$3)`, project, tenant, user)
		batch.Queue(`INSERT INTO runtime_versions (id,version,image_ref,t3_version,status) VALUES ($1,'1.0.0',$2,'1.0.0','published')`, runtimeID, image)
		batch.Queue(`INSERT INTO execution_targets (id,tenant_id,name,type,visibility) VALUES ($1,$2,'receipt','docker','tenant')`, target, tenant)
		batch.Queue(`INSERT INTO target_nodes (id,tenant_id,target_id,hostname) VALUES ($1,$2,$3,'node')`, node, tenant, target)
		batch.Queue(`INSERT INTO agent_instances (id,tenant_id,project_id,owner_id,name,state,desired_state,target_id,node_id,runtime_version_id,
			instance_class,cpu_millis,memory_bytes,disk_bytes,image,runtime_run_op_id,t3_migration_observed_run_op_id,t3_migration_boot_epoch,
			t3_migration_config_seq,t3_migration_max_seen_boot_id,policy_generation,policy_receipt_seq,policy_receipt,capability_sync_revision)
			VALUES ($1,$2,$3,$4,'receipt','running','running',$5,$6,$7,'standard-2c4g',2000,4294967296,10737418240,$8,$9,$9,'epoch',8,5,2,8,$10,7)`,
			instance, tenant, project, user, target, node, runtimeID, image, run, raw)
		return tx.SendBatch(ctx, batch).Close()
	}); err != nil {
		t.Fatal(err)
	}
	load := func() sqlc.AgentInstance {
		t.Helper()
		var inst sqlc.AgentInstance
		if err := db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenant, ID: instance})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return inst
	}
	return receipt, load
}

func TestManagedPolicySyncReceiptCAS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)
	receipt, load := seedPolicyInstance(t, db)
	initial := load()
	tenant, instance, run := initial.TenantID, initial.ID, receipt.RunOpID
	scope := store.Scope{TenantID: tenant}
	var calls atomic.Int32
	var revision atomic.Int64
	var configureCalls atomic.Int32
	revision.Store(7)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/status":
			observed := receipt
			if calls.Load() == 2 {
				observed.ConfigSeq = 10
				observed.Loaded = false
				observed.Retryable = true
			}
			_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
				Ready: true, RuntimeRunning: true, ConfigApplied: observed.Loaded, ManagedPolicy: true, ManagedProjectionVersion: domain.ManagedProjectionVersion, DrainRunID: run, AppliedPolicyRunOpID: run,
				OgInitBootEpoch: "epoch", ObservedConfigSeq: 8, CredentialProxy: runtimeagent.CredentialProxyReady, ModelGateway: true, MCPGateway: true, PolicyReceipt: &observed,
			})
		case "/v1/capabilities":
			_ = json.NewEncoder(w).Encode(runtimeagent.SyncResult{PolicyReceipt: &receipt})
		case "/v1/config":
			var req runtimeagent.ConfigRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			attempt := configureCalls.Add(1)
			if req.AllowWarm || req.PolicyGeneration != 3 || req.ConfigSeq != 12+int64(attempt) || req.RunOpID == run {
				t.Errorf("unexpected cold configuration: warm=%v generation=%d seq=%d run=%q", req.AllowWarm, req.PolicyGeneration, req.ConfigSeq, req.RunOpID)
			}
			next := receipt
			next.ConfigSeq = req.ConfigSeq
			next.PolicyGeneration = req.PolicyGeneration
			next.RunOpID = req.RunOpID
			next.CapabilityRevision = req.Capabilities.Revision
			if attempt == 1 {
				next.PolicyGeneration--
			}
			_ = json.NewEncoder(w).Encode(runtimeagent.SyncResult{
				EffectiveRunOpID: req.RunOpID, AppliedPolicyRunOpID: req.RunOpID,
				ObservedConfigSeq: req.ConfigSeq, OgInitBootEpoch: "epoch", ManagedPolicyDigest: "applied", PolicyReceipt: &next,
			})
		case "/v1/models":
			var req runtimeagent.ModelsRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			attempt := calls.Add(1)
			if req.RunOpID != run || req.PolicyGeneration != 2 || req.ConfigSeq != 8+int64(attempt) {
				t.Errorf("incorrect outgoing model handshake: run=%q gen=%d seq=%d", req.RunOpID, req.PolicyGeneration, req.ConfigSeq)
			}
			next := receipt
			next.ConfigSeq = req.ConfigSeq
			next.NormalizedDigest = strings.Repeat("b", 64)
			switch attempt {
			case 1:
				w.WriteHeader(http.StatusUnprocessableEntity)
			case 2:
				next.Loaded = false
			case 3:
				_ = json.NewEncoder(w).Encode(runtimeagent.SyncResult{})
				return
			}
			_ = json.NewEncoder(w).Encode(runtimeagent.SyncResult{PolicyReceipt: &next, EffectiveRunOpID: run, AppliedPolicyRunOpID: run, ObservedConfigSeq: req.ConfigSeq, OgInitBootEpoch: "epoch"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	ctrl := NewController(Options{Store: db, Logger: logger, Nodes: nodes, PlatformCert: server.TLS.Certificates[0], Audit: audit.NewRecorder(clock.Real{})})
	ctrl.SetCapabilitySource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (*runtimeagent.Capabilities, error) {
		return &runtimeagent.Capabilities{Revision: revision.Load()}, nil
	})
	resolveErr := errors.New("ACP access check failed")
	ctrl.SetModelSource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ModelsRequest, bool, error) {
		if resolveErr != nil {
			return runtimeagent.ModelsRequest{}, false, resolveErr
		}
		return runtimeagent.ModelsRequest{}, true, nil
	})
	if err := ctrl.syncCapabilities(ctx, tenant, instance); !errors.Is(err, resolveErr) {
		t.Fatalf("missing model lookup failure: %v", err)
	}
	if current := load(); current.T3MigrationConfigSeq != 8 || current.PolicyReceiptSeq != 8 || calls.Load() != 0 {
		t.Fatal("failed ACP lookup advanced model sequence or receipt")
	}
	resolveErr = nil
	for attempt := int64(1); attempt <= 4; attempt++ {
		err := ctrl.syncCapabilities(ctx, tenant, instance)
		if (err != nil) != (attempt < 4) {
			t.Fatalf("sync %d: %v", attempt, err)
		}
		inst := load()
		if inst.T3MigrationConfigSeq != 8+attempt || inst.T3MigrationMaxSeenBootID != 5 || inst.T3MigrationBootEpoch != "epoch" || inst.CapabilitySyncRevision != 7 {
			t.Fatalf("sync %d changed boot evidence or revision, seq=%d boot=%d epoch=%q rev=%d err=%v", attempt, inst.T3MigrationConfigSeq, inst.T3MigrationMaxSeenBootID, inst.T3MigrationBootEpoch, inst.CapabilitySyncRevision, err)
		}
		if attempt < 4 && inst.PolicyReceiptSeq != 8 {
			t.Fatalf("failed sync %d advanced confirmed sequence to %d", attempt, inst.PolicyReceiptSeq)
		}
	}
	inst := load()
	if !policyReceiptMatchesInstance(inst, 2) || inst.PolicyReceiptSeq != 12 {
		t.Fatal("retry did not confirm latest receipt")
	}
	conflict := receipt
	conflict.ConfigSeq = 12
	if err := ctrl.confirmPolicyReceipt(ctx, inst, runtimeagent.SyncResult{PolicyReceipt: &conflict}); !errors.Is(err, errManagedPolicyReceiptUnavailable) {
		t.Fatalf("same-sequence digest conflict: %v", err)
	}
	revision.Store(8)
	if err := ctrl.syncCapabilities(ctx, tenant, instance); !errors.Is(err, errManagedPolicyReceiptUnavailable) {
		t.Fatalf("restart without queue: %v", err)
	}
	if got := load(); got.CapabilitySyncRevision != 7 || !got.CapabilityRestartRequiredAt.Valid || calls.Load() != 4 {
		t.Fatal("deferred restart advanced revision or pushed models")
	}
	opID := ids.New(ids.Operation)
	var op sqlc.Operation
	if err := db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.AdvanceTenantPolicyGeneration(ctx, sqlc.AdvanceTenantPolicyGenerationParams{TenantID: tenant, BlockRemote: true}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'restarting', capability_revocation_pending = true WHERE tenant_id = $1 AND id = $2`, tenant, instance); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, phase_started_at)
			VALUES ($1, $2, $3, $4, 'restart', 'running', 'configure', 'system', now())`, opID, tenant, inst.ProjectID, instance); err != nil {
			return err
		}
		var err error
		op, err = q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: tenant, ID: opID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.confirmPolicyReceipt(ctx, inst, runtimeagent.SyncResult{PolicyReceipt: &conflict}); !errors.Is(err, errManagedPolicyReceiptUnavailable) {
		t.Fatalf("prior generation acknowledged after tightening: %v", err)
	}
	ctrl.o.Config = func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
		return runtimeagent.ConfigRequest{ManagedPolicy: true, Capabilities: &runtimeagent.Capabilities{Revision: 8}}, nil
	}
	if n, err := ctrl.configure(ctx, op, load()); err != nil || n.wait == 0 || n.done {
		t.Fatalf("stale cold receipt did not retry: %+v %v", n, err)
	}
	if got := load(); !got.PolicyRemotePending || !got.CapabilityRevocationPending || got.PolicyReceiptSeq != 12 || got.CapabilitySyncRevision != 7 || got.RuntimeRunOpID.String != run {
		t.Fatal("stale cold receipt changed pending state, capability revision or run")
	}
	if n, err := ctrl.configure(ctx, op, load()); err != nil || n.wait != 0 || n.done {
		t.Fatalf("valid cold configuration failed: %+v %v", n, err)
	}
	if got := load(); got.PolicyRemotePending || got.CapabilityRevocationPending || !policyReceiptMatchesInstance(got, 3) || got.CapabilitySyncRevision != 8 || got.RuntimeRunOpID.String != opID ||
		got.DesiredManagedPolicyDigest != "" || got.AppliedManagedPolicyDigest != "applied" {
		t.Fatal("cold receipt did not atomically update run, revision, pending and applied digest")
	}
	if err := db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE tenants SET t3_policy = '{"allowed_clients":["remote"]}' WHERE id = $1`, tenant); err != nil {
			return err
		}
		return checkRunnablePolicy(ctx, q, tenant)
	}); !errors.Is(err, errManagedPolicyNotRunnable) {
		t.Fatalf("unrunnable policy was accepted: %v", err)
	}
}

func TestManagedPolicyFirstConfiguration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)
	_, load := seedPolicyInstance(t, db)
	initial := load()
	scope := store.Scope{TenantID: initial.TenantID}
	start := func(generation int64, pending bool) sqlc.Operation {
		t.Helper()
		var op sqlc.Operation
		opID := ids.New(ids.Operation)
		if err := db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE operations SET status='failed' WHERE tenant_id=$1 AND instance_id=$2`, initial.TenantID, initial.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state='starting', policy_generation=$3, policy_remote_pending=$4,
				policy_receipt=NULL, policy_receipt_seq=0, capability_sync_revision=0, t3_migration_config_seq=0, t3_migration_boot_epoch='',
				t3_migration_observed_run_op_id='', runtime_run_op_id=NULL, desired_managed_policy_digest='expected'
				WHERE tenant_id=$1 AND id=$2`, initial.TenantID, initial.ID, generation, pending); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO operations (id,tenant_id,project_id,instance_id,type,status,phase,actor_type,phase_started_at)
				VALUES ($1,$2,$3,$4,'start','running','configure','system',now())`, opID, initial.TenantID, initial.ProjectID, initial.ID); err != nil {
				return err
			}
			var err error
			op, err = q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: initial.TenantID, ID: opID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return op
	}
	var version, puts atomic.Int32
	var omitReceipt atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"managed_policy": true, "managed_projection_version": version.Load(), "og_init_boot_epoch": "epoch"})
		case "/v1/config":
			puts.Add(1)
			var req runtimeagent.ConfigRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			if req.AllowWarm || req.RunOpID == "" || req.ConfigSeq == 0 || req.PolicyGeneration != int64(version.Load()) {
				t.Errorf("configuration run=%q seq=%d generation=%d warm=%v", req.RunOpID, req.ConfigSeq, req.PolicyGeneration, req.AllowWarm)
			}
			res := runtimeagent.SyncResult{
				EffectiveRunOpID: req.RunOpID, AppliedPolicyRunOpID: req.RunOpID,
				ObservedConfigSeq: req.ConfigSeq, OgInitBootEpoch: "epoch", ManagedPolicyDigest: "expected",
			}
			if !omitReceipt.Load() && req.PolicyGeneration > 0 {
				res.PolicyReceipt = &domain.PolicyReceipt{
					ProjectionVersion: domain.ManagedProjectionVersion, Loaded: true,
					RunOpID: req.RunOpID, BootEpoch: "epoch", ConfigSeq: req.ConfigSeq, PolicyGeneration: req.PolicyGeneration,
					CapabilityRevision: req.Capabilities.Revision, NormalizedDigest: strings.Repeat("c", 64),
				}
			}
			_ = json.NewEncoder(w).Encode(res)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	ctrl := NewController(Options{
		Store: db, Logger: logger, Nodes: nodes, PlatformCert: server.TLS.Certificates[0], Audit: audit.NewRecorder(clock.Real{}),
		Config: func(_ context.Context, inst sqlc.AgentInstance, _ ConfigOptions) (runtimeagent.ConfigRequest, error) {
			current := load()
			if inst.T3MigrationConfigSeq != current.T3MigrationConfigSeq || inst.PolicyGeneration != current.PolicyGeneration {
				t.Fatal("config source received a stale sequence or policy generation")
			}
			return runtimeagent.ConfigRequest{ManagedPolicy: true, Capabilities: &runtimeagent.Capabilities{Revision: 7}}, nil
		},
	})
	if _, _, err := NewQueue(db.Pool(), ctrl, 0, logger); err != nil {
		t.Fatal(err)
	}
	awaitingReady := func(t *testing.T, id string) sqlc.Operation {
		t.Helper()
		var op sqlc.Operation
		if err := db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			op, err = q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: initial.TenantID, ID: id})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if op.Phase != phaseAwaitReady || op.Status != "running" {
			t.Fatalf("unexpected operation phase=%s status=%s", op.Phase, op.Status)
		}
		return op
	}
	t.Run("old managed policy stays legacy", func(t *testing.T) {
		op := start(0, false)
		if n, err := ctrl.configure(ctx, op, load()); err != nil || n != proceed || load().PolicyGeneration != 0 || puts.Load() != 1 {
			t.Fatalf("legacy configure=%+v err=%v", n, err)
		}
	})
	t.Run("first projection is sticky after failed load", func(t *testing.T) {
		version.Store(domain.ManagedProjectionVersion)
		omitReceipt.Store(true)
		op := start(0, false)
		n, err := ctrl.configure(ctx, op, load())
		got := load()
		if err != nil || n.wait == 0 || got.PolicyGeneration != 1 || got.T3MigrationConfigSeq != 1 || got.PolicyReceiptSeq != 0 || got.CapabilitySyncRevision != 0 {
			t.Fatalf("missing receipt: next=%+v err=%v generation=%d seq=%d confirmed=%d revision=%d", n, err, got.PolicyGeneration, got.T3MigrationConfigSeq, got.PolicyReceiptSeq, got.CapabilitySyncRevision)
		}
		omitReceipt.Store(false)
		if n, err := ctrl.configure(ctx, op, got); err != nil || n != proceed {
			t.Fatalf("retry: next=%+v err=%v", n, err)
		}
		if got := load(); !policyReceiptMatchesInstance(got, 1) || got.PolicyReceiptSeq != 2 || got.DesiredManagedPolicyDigest != "expected" {
			t.Fatal("successful retry must preserve the initialized generation and expected digest")
		}
	})
	t.Run("legacy after tightening requires upgrade", func(t *testing.T) {
		version.Store(0)
		before := puts.Load()
		op := start(3, true)
		n, err := ctrl.configure(ctx, op, load())
		got := load()
		if err != nil || !n.done || !strings.Contains(got.StatusMessage, "upgrade") || !got.PolicyRemotePending || got.PolicyGeneration != 3 || puts.Load() != before {
			t.Fatalf("downgrade: next=%+v err=%v pending=%v generation=%d dispatched=%v", n, err, got.PolicyRemotePending, got.PolicyGeneration, puts.Load() != before)
		}
	})
	t.Run("tightening after readiness invalidates the running transition", func(t *testing.T) {
		version.Store(domain.ManagedProjectionVersion)
		op := start(1, false)
		if n, err := ctrl.configure(ctx, op, load()); err != nil || n != proceed {
			t.Fatalf("configure: next=%+v err=%v", n, err)
		}
		observed := load()
		op = awaitingReady(t, op.ID)
		if err := db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			_, err := q.AdvanceTenantPolicyGeneration(ctx, sqlc.AdvanceTenantPolicyGenerationParams{TenantID: initial.TenantID, BlockRemote: true})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		n, err := ctrl.running(ctx, op, observed, runtimeagent.StatusResponse{})
		got := load()
		if err != nil || n.done || got.State != "starting" || !got.PolicyRemotePending || got.PolicyGeneration != 2 {
			t.Fatalf("late readiness: next=%+v err=%v state=%s pending=%v generation=%d", n, err, got.State, got.PolicyRemotePending, got.PolicyGeneration)
		}
		awaitingReady(t, op.ID)
	})
	t.Run("withdrawal while already remote pending fences the in-flight receipt", func(t *testing.T) {
		version.Store(domain.ManagedProjectionVersion)
		op := start(1, true)
		config := ctrl.o.Config
		t.Cleanup(func() { ctrl.o.Config = config })
		ctrl.o.Config = func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ConfigRequest, error) {
			cfg, err := config(ctx, inst, opts)
			if err != nil || inst.T3MigrationConfigSeq != 1 {
				return cfg, err
			}
			err = db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE agent_instances SET capability_revocation_pending=true WHERE id=$1`, inst.ID)
				return err
			})
			return cfg, err
		}
		if n, err := ctrl.configure(ctx, op, load()); err != nil || n.wait == 0 || n.done {
			t.Fatalf("in-flight configuration was not retried: next=%+v err=%v", n, err)
		}
		if got := load(); !got.PolicyRemotePending || !got.CapabilityRevocationPending || got.PolicyReceiptSeq != 0 || got.RuntimeRunOpID.Valid {
			t.Fatal("in-flight receipt cleared a newer fence")
		}
		if n, err := ctrl.configure(ctx, op, load()); err != nil || n != proceed {
			t.Fatalf("fresh configuration: next=%+v err=%v", n, err)
		}
		if got := load(); got.PolicyRemotePending || got.CapabilityRevocationPending || got.PolicyReceiptSeq != 2 || got.RuntimeRunOpID.String != op.ID {
			t.Fatal("new cold configuration did not clear both fences")
		}
	})
	t.Run("same generation retries stale capabilities and rejects superseded receipts", func(t *testing.T) {
		version.Store(domain.ManagedProjectionVersion)
		before := puts.Load()
		op := start(1, true)
		config := ctrl.o.Config
		t.Cleanup(func() { ctrl.o.Config = config })
		ctrl.o.Config = func(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ConfigRequest, error) {
			switch inst.T3MigrationConfigSeq {
			case 1:
				return runtimeagent.ConfigRequest{}, fmt.Errorf("resolve capabilities: %w", runtimeagent.ErrStaleCapabilities)
			case 2:
				cfg, err := config(ctx, inst, opts)
				if err != nil {
					return cfg, err
				}
				err = db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
					rows, err := q.SetInstanceCapabilityDesired(ctx, sqlc.SetInstanceCapabilityDesiredParams{
						TenantID: inst.TenantID, ID: inst.ID, Revision: 8, Digest: make([]byte, 32),
					})
					if err == nil && rows != 1 {
						return errors.New("failed to advance desired revision")
					}
					return err
				})
				return cfg, err
			default:
				return runtimeagent.ConfigRequest{ManagedPolicy: true, Capabilities: &runtimeagent.Capabilities{Revision: inst.CapabilityDesiredRevision}}, nil
			}
		}
		for attempt := int32(1); attempt <= 2; attempt++ {
			n, err := ctrl.configure(ctx, op, load())
			got := load()
			if err != nil || n.done || n.wait == 0 || got.State != "starting" || !got.PolicyRemotePending ||
				got.PolicyGeneration != 1 || got.T3MigrationConfigSeq != int64(attempt) || got.PolicyReceiptSeq != 0 ||
				got.CapabilitySyncRevision != 0 || got.RuntimeRunOpID.Valid || puts.Load()-before != attempt-1 {
				t.Fatalf("attempt %d: next=%+v err=%v state=%s pending=%v seq=%d revision=%d puts=%d", attempt, n, err,
					got.State, got.PolicyRemotePending, got.T3MigrationConfigSeq, got.CapabilitySyncRevision, puts.Load()-before)
			}
		}
		if n, err := ctrl.configure(ctx, op, load()); err != nil || n != proceed {
			t.Fatalf("fresh revision: next=%+v err=%v", n, err)
		}
		got := load()
		if !policyReceiptMatchesInstance(got, 1) || got.PolicyReceiptSeq != 3 || got.CapabilitySyncRevision != 8 ||
			got.CapabilityDesiredRevision != 8 || got.RuntimeRunOpID.String != op.ID || puts.Load()-before != 2 {
			t.Fatal("only the fresh revision should confirm the run and clear pending")
		}
		if n, err := ctrl.running(ctx, awaitingReady(t, op.ID), got, runtimeagent.StatusResponse{}); err != nil || !n.done || load().State != "running" {
			t.Fatalf("confirmed readiness: next=%+v err=%v", n, err)
		}
	})
}
