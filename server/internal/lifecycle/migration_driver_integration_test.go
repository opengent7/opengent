//go:build integration

package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/computesdk"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/nativesandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type recordingNodeControl struct {
	mu          sync.Mutex
	sent        []*tunnelv1.ControlMessage
	onSend      func(nodeID string, msg *tunnelv1.ControlMessage) error
	syncCount   atomic.Int32
	sealCount   atomic.Int32
	revokeCount atomic.Int32
}

func (r *recordingNodeControl) Send(_ context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	r.mu.Lock()
	r.sent = append(r.sent, msg)
	r.mu.Unlock()
	if syncMsg := msg.GetSyncMigrationLease(); syncMsg != nil {
		r.syncCount.Add(1)
		if syncMsg.GetRevoke() {
			r.revokeCount.Add(1)
		}
	}
	if msg.GetVerifySourceVolumeSeal() != nil {
		r.sealCount.Add(1)
	}
	if r.onSend != nil {
		return r.onSend(nodeID, msg)
	}
	return nil
}

func (r *recordingNodeControl) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, errors.New("not implemented")
}

func newFakeNativeSandboxServer(t *testing.T) (*httptest.Server, *atomic.Int32, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var createCalls, stopCalls, deleteCalls atomic.Int32
	var mu sync.Mutex
	states := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			createCalls.Add(1)
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			name, _ := payload["name"].(string)
			states[name] = "running"
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "sbx_" + name, "state": "running"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			stopCalls.Add(1)
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/stop")
			states[id] = "stopped"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			deleteCalls.Add(1)
			id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
			delete(states, id)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
			st, ok := states[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "state": st})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &createCalls, &stopCalls, &deleteCalls
}

func TestDefaultMigrationDriverSandboxAndNodeEndToEndPG(t *testing.T) {
	ctx := context.Background()
	db, logger := startQueueDB(t)

	srv, createCalls, stopCalls, deleteCalls := newFakeNativeSandboxServer(t)
	regs := append([]sandbox.Registration{computesdk.Registration(srv.Client(), false, nil)}, nativesandbox.Registrations(srv.Client(), srv.Client())...)
	reg, err := sandbox.NewRegistry(regs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	t.Run("sandbox_to_sandbox_online_and_idempotent_provision", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'sandbox' WHERE tenant_id = $1 AND id IN ($2, $3)`, f.tenantID, f.srcTgtID, f.dstTgtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.dstPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options)
				VALUES ($1, $2, 'modal', 'saas', $3, $3, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb)
				ON CONFLICT (target_id) DO UPDATE SET driver = EXCLUDED.driver, endpoint = EXCLUDED.endpoint`,
				f.dstTgtID, f.tenantID, srv.URL); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("prepare sandbox target config: %v", err)
		}
		router := &sandbox.Router{
			Lookup: func(_ context.Context, tenantID, targetID string) (sandbox.Target, error) {
				return sandbox.Target{
					ID:       targetID,
					TenantID: tenantID,
					Driver:   domain.SandboxDriverModal,
					Hosting:  domain.SandboxSaaS,
					Endpoint: srv.URL,
					APIKey:   "sk-modal-test",
				}, nil
			},
		}
		if err := router.SetRegistry(reg); err != nil {
			t.Fatalf("SetRegistry: %v", err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, router, nil)
		ctrl.SetMigrationDriver(drv)

		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatalf("get migration: %v", err)
		}
		p1, err := drv.ProvisionCandidate(ctx, mig)
		if err != nil || p1.DestinationPlacementID == "" {
			t.Fatalf("first ProvisionCandidate: %+v err=%v", p1, err)
		}
		p2, err := drv.ProvisionCandidate(ctx, mig)
		if err != nil || p2.DestinationPlacementID != p1.DestinationPlacementID {
			t.Fatalf("idempotent ProvisionCandidate: got %q want %q err=%v", p2.DestinationPlacementID, p1.DestinationPlacementID, err)
		}
		if createCalls.Load() != 1 {
			t.Fatalf("expected exactly 1 sandbox create across idempotent retry, got %d", createCalls.Load())
		}

		if err := ctrl.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration: %v", err)
		}
		var phase, targetID, instState string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT phase FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.migID).Scan(&phase); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT coalesce(target_id,''), state FROM agent_instances WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.instID).Scan(&targetID, &instState)
		}); err != nil {
			t.Fatalf("read final state: %v", err)
		}
		if phase != string(domain.MigrationPhaseSucceeded) || targetID != f.dstTgtID || instState != string(domain.StateRunning) {
			t.Fatalf("final state: phase=%s target=%s state=%s", phase, targetID, instState)
		}
	})

	t.Run("sandbox_to_sandbox_offline_parking_stops_candidate", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOfflinePark, false)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'sandbox' WHERE tenant_id = $1 AND id IN ($2, $3)`, f.tenantID, f.srcTgtID, f.dstTgtID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options)
				VALUES ($1, $2, 'modal', 'saas', $3, $3, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb)
				ON CONFLICT (target_id) DO UPDATE SET driver = EXCLUDED.driver, endpoint = EXCLUDED.endpoint`,
				f.dstTgtID, f.tenantID, srv.URL)
			return err
		}); err != nil {
			t.Fatalf("prepare offline target: %v", err)
		}
		router := &sandbox.Router{
			Lookup: func(_ context.Context, tenantID, targetID string) (sandbox.Target, error) {
				return sandbox.Target{
					ID:       targetID,
					TenantID: tenantID,
					Driver:   domain.SandboxDriverModal,
					Hosting:  domain.SandboxSaaS,
					Endpoint: srv.URL,
					APIKey:   "sk-modal-test",
				}, nil
			},
		}
		if err := router.SetRegistry(reg); err != nil {
			t.Fatalf("SetRegistry: %v", err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		ctrl.SetMigrationDriver(NewDefaultMigrationDriver(ctrl, router, nil))
		beforeStops := stopCalls.Load()
		if err := ctrl.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration offline: %v", err)
		}
		if stopCalls.Load() <= beforeStops {
			t.Fatalf("expected offline parking to invoke sandbox Stop")
		}
		var phase, instState string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT phase FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.migID).Scan(&phase); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.instID).Scan(&instState)
		}); err != nil {
			t.Fatalf("read offline final state: %v", err)
		}
		if phase != string(domain.MigrationPhaseSucceeded) || instState != string(domain.StateStopped) {
			t.Fatalf("offline final state: phase=%s instState=%s", phase, instState)
		}
		_ = deleteCalls.Load()
	})

	t.Run("node_source_seal_via_tunnel_control_and_quarantine_and_release", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		srcNodeID := ids.New(ids.Node)
		dstNodeID := ids.New(ids.Node)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'ssh' WHERE tenant_id = $1 AND id IN ($2, $3)`, f.tenantID, f.srcTgtID, f.dstTgtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'src-n1'), ($4, $2, $5, 'dst-n1')`,
				srcNodeID, f.tenantID, f.srcTgtID, dstNodeID, f.dstTgtID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET source_node_id = $3 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID, srcNodeID)
			return err
		}); err != nil {
			t.Fatalf("seed node targets: %v", err)
		}

		nodes := &recordingNodeControl{}
		nodes.onSend = func(_ string, msg *tunnelv1.ControlMessage) error {
			seal := msg.GetVerifySourceVolumeSeal()
			if seal == nil || seal.GetAction() == tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE {
				return nil
			}
			go func(leaseID string) {
				_ = db.WithScopeTx(context.Background(), store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					_, uerr := tx.Exec(context.Background(), `
						UPDATE node_migration_leases
						SET state = 'sealed_with_digest', expected_volume_digest = 'sha256:node-seal-verified-1', updated_at = now()
						WHERE tenant_id = $1 AND id = $2`,
						f.tenantID, leaseID)
					return uerr
				})
			}(seal.GetMigrationLeaseId())
			return nil
		}

		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{}), Nodes: nodes})
		nodeCtrl := NewTunnelMigrationNodeControl(ctrl)
		nodeCtrl.pollInterval = 10 * time.Millisecond
		nodeCtrl.pollTimeout = 3 * time.Second
		drv := NewDefaultMigrationDriver(ctrl, nil, nodeCtrl)

		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatalf("get migration: %v", err)
		}
		mig.SourceCleanSnapshotID = pgtype.Text{String: f.snapID, Valid: true}

		cand, err := drv.ProvisionCandidate(ctx, mig)
		if err != nil || cand.DestinationNodeID != dstNodeID || cand.DestinationNodeLeaseID == "" {
			t.Fatalf("node ProvisionCandidate: %+v err=%v", cand, err)
		}
		mig.DestinationNodeID = pgtype.Text{String: cand.DestinationNodeID, Valid: true}
		mig.CandidateNodeLeaseID = pgtype.Text{String: cand.DestinationNodeLeaseID, Valid: true}
		if err := drv.RestoreCandidate(ctx, mig); err != nil {
			t.Fatalf("node RestoreCandidate: %v", err)
		}
		vres, err := drv.VerifyCandidateAndSourceSeal(ctx, mig)
		if err != nil {
			t.Fatalf("VerifyCandidateAndSourceSeal: %v", err)
		}
		if vres.SourceSealDigest != "sha256:node-seal-verified-1" {
			t.Fatalf("SourceSealDigest = %q, want sha256:node-seal-verified-1", vres.SourceSealDigest)
		}
		if nodes.syncCount.Load() < 2 || nodes.sealCount.Load() < 1 {
			t.Fatalf("expected SyncMigrationLease + VerifySourceVolumeSeal messages, got sync=%d seal=%d", nodes.syncCount.Load(), nodes.sealCount.Load())
		}

		if err := drv.RestoreSourceAfterRollback(ctx, mig); err != nil {
			t.Fatalf("RestoreSourceAfterRollback: %v", err)
		}
		if nodes.revokeCount.Load() < 1 {
			t.Fatalf("expected RestoreSourceAfterRollback to revoke source seal lease")
		}

		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE node_migration_leases SET state = 'quarantined_post_cutover_modified', last_error = 'SOURCE_VOLUME_MODIFIED_POST_CUTOVER'
				WHERE tenant_id = $1 AND migration_id = $2 AND role = 'SOURCE_CUTOVER_SEAL_VERIFY'`, f.tenantID, f.migID)
			return err
		}); err != nil {
			t.Fatalf("mark lease quarantined: %v", err)
		}
		if _, err := drv.VerifyCandidateAndSourceSeal(ctx, mig); err == nil {
			t.Fatal("expected VerifyCandidateAndSourceSeal to reject already-quarantined seal lease")
		}

		noNodeDrv := NewDefaultMigrationDriver(ctrl, nil, nil)
		if _, err := noNodeDrv.VerifyCandidateAndSourceSeal(ctx, mig); err == nil {
			t.Fatal("expected fail-closed error when nodeControl is nil for node source")
		}
	})
}
