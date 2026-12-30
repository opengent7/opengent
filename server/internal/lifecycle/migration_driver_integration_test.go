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
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/computesdk"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/nativesandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type stubSourceCapturer struct {
	db     *store.Store
	rtID   string
	userID string
	stale  bool
	calls  atomic.Int32
}

func (s *stubSourceCapturer) CaptureSourceSnapshot(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationCaptureResult, error) {
	s.calls.Add(1)
	snapID := ids.New(ids.Snapshot)
	createdAt := time.Now().UTC().Add(time.Second)
	if s.stale {
		createdAt = mig.CreatedAt.Time.Add(-time.Hour)
	}
	err := s.db.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, runtime_version_id, created_at, completed_at)
			VALUES ($1, $2, $3, $4, $5, 'manual', 'available', 'k-fresh', $6, $7, $7)`,
			snapID, mig.TenantID, mig.OriginalProjectID, mig.InstanceID, s.userID, s.rtID, createdAt)
		return err
	})
	if err != nil {
		return MigrationCaptureResult{}, err
	}
	return MigrationCaptureResult{SnapshotID: snapID, CleanProofValid: true}, nil
}

type stubCandidateRestorer struct {
	db       *store.Store
	restored []string
	override func(mig sqlc.InstanceTargetMigration, snapID string) (MigrationRestoreProof, error)
}

func (s *stubCandidateRestorer) RestoreCandidateSnapshot(ctx context.Context, mig sqlc.InstanceTargetMigration, snapID string) (MigrationRestoreProof, error) {
	s.restored = append(s.restored, snapID)
	if s.override != nil {
		return s.override(mig, snapID)
	}
	proof := MigrationRestoreProof{
		RestoreJobID:   "rjob_" + ids.New(ids.Operation),
		SnapshotID:     snapID,
		DataGeneration: mig.DestinationGeneration,
	}
	if mig.CandidatePlacementID.Valid && mig.CandidatePlacementID.String != "" {
		proof.PlacementID = mig.CandidatePlacementID.String
		if s.db != nil {
			_ = s.db.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT provider_handle FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`,
					mig.TenantID, proof.PlacementID).Scan(&proof.ProviderHandle)
			})
		}
	}
	if mig.CandidateNodeLeaseID.Valid && mig.CandidateNodeLeaseID.String != "" {
		proof.NodeLeaseID = mig.CandidateNodeLeaseID.String
	}
	return proof, nil
}

type stubSandboxSealer struct {
	digest string
}

func (s *stubSandboxSealer) VerifySandboxSourceSeal(_ context.Context, _ sqlc.InstanceTargetMigration, _ sqlc.SandboxInstancePlacement) (MigrationVerifyResult, error) {
	return MigrationVerifyResult{
		SourceSealDigest: s.digest,
		VerifyDeadline:   time.Now().UTC().Add(MigrationVerifyMaxWindow),
	}, nil
}

type stubParkObserver struct{}

func (stubParkObserver) ObserveOfflineParkWatermark(_ context.Context, mig sqlc.InstanceTargetMigration) (domain.CleanBootWatermark, error) {
	return domain.CleanBootWatermark{
		ComputeObjectID:  "sbx_" + mig.InstanceID,
		MonotonicBootSeq: int64(mig.DestinationGeneration),
		LastStartedAt:    time.Now().UTC().Truncate(time.Millisecond),
	}, nil
}

type noHandleStubDriver struct {
	creates atomic.Int32
}

func (d *noHandleStubDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause,
		Access: provider.AccessInstanceTunnel, Egress: provider.EgressTunnel, Hosting: domain.SandboxSelfHosted,
	}
}

func (d *noHandleStubDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func (d *noHandleStubDriver) Ensure(context.Context, sandbox.Target, provider.EnsureRequest) error {
	d.creates.Add(1)
	return nil
}

func (d *noHandleStubDriver) Stop(context.Context, sandbox.Target, provider.StopRequest) error {
	return nil
}

func (d *noHandleStubDriver) Delete(context.Context, sandbox.Target, provider.DeleteRequest) error {
	return nil
}

type fakeTunnelNodes struct {
	mu     sync.Mutex
	sent   []*tunnelv1.ControlMessage
	onSend func(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error
}

func (f *fakeTunnelNodes) Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	f.mu.Lock()
	f.sent = append(f.sent, msg)
	cb := f.onSend
	f.mu.Unlock()
	if cb != nil {
		return cb(ctx, nodeID, msg)
	}
	return nil
}

func (f *fakeTunnelNodes) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, errors.New("not implemented")
}

type fakeSandboxServer struct {
	srv                      *httptest.Server
	mu                       sync.Mutex
	byHandle                 map[string]string
	nameToHandle             map[string]string
	createCalls              atomic.Int32
	startCalls               atomic.Int32
	stopCalls                atomic.Int32
	deleteCalls              atomic.Int32
	deleteTargets            []string
	lastCreatePayload        map[string]any
	forceEmptyID             atomic.Bool
	returnWrongID            atomic.Bool
	overrideGetState         string
	asyncDelete202           atomic.Bool
	unbindAliasOnDelete202   atomic.Bool
	failStart                atomic.Bool
	stopReturn404            atomic.Bool
	stopAsync202State        string
	stopTransitionAfterPolls int
	stopPolls                int
}

func newFakeNativeSandboxServer(t *testing.T) *fakeSandboxServer {
	t.Helper()
	fs := &fakeSandboxServer{
		byHandle:     map[string]string{},
		nameToHandle: map[string]string{},
	}
	fs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			fs.createCalls.Add(1)
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			fs.lastCreatePayload = payload
			name, _ := payload["name"].(string)
			handle := "sbx_" + name
			fs.byHandle[handle] = "running"
			fs.nameToHandle[name] = handle
			if fs.forceEmptyID.Load() {
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "", "state": "running"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": handle, "state": "running"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			fs.startCalls.Add(1)
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/start")
			if fs.failStart.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if h, ok := fs.nameToHandle[id]; ok {
				id = h
			}
			if _, ok := fs.byHandle[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fs.byHandle[id] = "running"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			fs.stopCalls.Add(1)
			if fs.stopReturn404.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/stop")
			if h, ok := fs.nameToHandle[id]; ok {
				id = h
			}
			if _, ok := fs.byHandle[id]; ok {
				if fs.stopAsync202State != "" {
					fs.byHandle[id] = fs.stopAsync202State
					fs.stopPolls = 0
					w.WriteHeader(http.StatusAccepted)
					return
				}
				fs.byHandle[id] = "stopped"
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			fs.deleteCalls.Add(1)
			id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
			fs.deleteTargets = append(fs.deleteTargets, id)
			if _, ok := fs.byHandle[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if fs.asyncDelete202.Load() {
				fs.byHandle[id] = "deleting"
				if fs.unbindAliasOnDelete202.Load() {
					for name, h := range fs.nameToHandle {
						if h == id {
							delete(fs.nameToHandle, name)
						}
					}
				}
				w.WriteHeader(http.StatusAccepted)
				return
			}
			delete(fs.byHandle, id)
			for name, h := range fs.nameToHandle {
				if h == id {
					delete(fs.nameToHandle, name)
				}
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
			resolved := id
			if h, ok := fs.nameToHandle[id]; ok {
				resolved = h
			}
			st, ok := fs.byHandle[resolved]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if fs.stopAsync202State != "" && st == fs.stopAsync202State && fs.stopTransitionAfterPolls > 0 {
				fs.stopPolls++
				if fs.stopPolls >= fs.stopTransitionAfterPolls {
					st = "stopped"
					fs.byHandle[resolved] = "stopped"
				}
			}
			respID := resolved
			if fs.returnWrongID.Load() {
				respID = "sbx_wrong_replacement"
			}
			if fs.overrideGetState != "" {
				st = fs.overrideGetState
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": respID, "state": st})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fs.srv.Close)
	return fs
}

func seedSandboxTargets(ctx context.Context, t *testing.T, db *store.Store, f migFixture, driver, endpoint, credVerID string) string {
	t.Helper()
	var rtID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT runtime_version_id FROM agent_instances WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.instID).Scan(&rtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'sandbox' WHERE tenant_id = $1 AND id IN ($2, $3)`, f.tenantID, f.srcTgtID, f.dstTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.dstPlmID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options, configuration_revision)
			VALUES ($1, $2, $3, 'saas', $4, $4, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb, 1),
			       ($5, $2, $3, 'saas', $4, $4, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb, 1)
			ON CONFLICT (target_id) DO UPDATE SET driver = EXCLUDED.driver, endpoint = EXCLUDED.endpoint, configuration_revision = 1`,
			f.srcTgtID, f.tenantID, driver, endpoint, f.dstTgtID); err != nil {
			return err
		}
		if credVerID != "" {
			for _, tgtID := range []string{f.srcTgtID, f.dstTgtID} {
				cid := credVerID + "_" + tgtID[len(tgtID)-4:]
				if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_credential_versions (id, tenant_id, target_id, destination_fingerprint, credential_enc, key_last4)
					VALUES ($1, $2, $3, $4, '\x01'::bytea, '1234') ON CONFLICT (id) DO NOTHING`, cid, f.tenantID, tgtID, "fp_"+cid); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE target_sandbox_configs SET current_credential_version_id = $3 WHERE tenant_id = $1 AND target_id = $2`,
					f.tenantID, tgtID, cid); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seedSandboxTargets: %v", err)
	}
	return rtID
}

func newDBLookupRouter(t *testing.T, db *store.Store, reg *sandbox.Registry, apiKey string) *sandbox.Router {
	t.Helper()
	r := &sandbox.Router{
		Lookup: func(ctx context.Context, tenantID, targetID string) (sandbox.Target, error) {
			var out sandbox.Target
			err := db.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
				cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
				if err != nil {
					return err
				}
				out = sandbox.Target{
					ID:                    cfg.TargetID,
					TenantID:              cfg.TenantID,
					Driver:                cfg.Driver,
					Hosting:               cfg.Hosting,
					Endpoint:              cfg.Endpoint,
					APIKey:                apiKey,
					ConfigurationRevision: cfg.ConfigurationRevision,
					CredentialVersionID:   cfg.CurrentCredentialVersionID.String,
				}
				return nil
			})
			return out, err
		},
	}
	if err := r.SetRegistry(reg); err != nil {
		t.Fatalf("SetRegistry: %v", err)
	}
	return r
}

func TestDefaultMigrationDriverSandboxAndNodeEndToEndPG(t *testing.T) {
	ctx := context.Background()
	db, logger := startQueueDB(t)

	fs := newFakeNativeSandboxServer(t)
	regs := append([]sandbox.Registration{computesdk.Registration(fs.srv.Client(), false, nil)}, nativesandbox.Registrations(fs.srv.Client(), fs.srv.Client())...)
	reg, err := sandbox.NewRegistry(regs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	t.Run("fail_closed_when_capture_restore_seal_park_executors_unconfigured", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, nil, nil)
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatalf("get migration: %v", err)
		}
		if _, err := drv.FreezeAndCaptureSource(ctx, mig); !errors.Is(err, ErrMigrationSourceCaptureUnsupported) {
			t.Fatalf("expected fail-closed capture error, got %v", err)
		}
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'restore_candidate', source_clean_snapshot_id = $3, candidate_placement_id = $4 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID, f.snapID, f.dstPlmID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		if err := drv.RestoreCandidate(ctx, mig); !errors.Is(err, ErrMigrationCandidateRestoreUnsupported) {
			t.Fatalf("expected fail-closed restore error, got %v", err)
		}
		if _, err := drv.VerifyCandidateAndSourceSeal(ctx, mig); err == nil || !strings.Contains(err.Error(), "restore proof is missing") {
			t.Fatalf("expected missing restore proof error before seal check, got %v", err)
		}
	})

	t.Run("unsupported_driver_rejected_before_remote_creation", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, fs.srv.URL, "")
		noHandle := &noHandleStubDriver{}
		router := &sandbox.Router{
			Drivers: map[string]sandbox.Driver{domain.SandboxDriverModal: noHandle},
			Lookup: func(_ context.Context, tenantID, targetID string) (sandbox.Target, error) {
				return sandbox.Target{ID: targetID, TenantID: tenantID, Driver: domain.SandboxDriverModal, ConfigurationRevision: 1}, nil
			},
		}
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'provision_candidate' WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.migID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, router, nil)
		if _, err := drv.ProvisionCandidate(ctx, mig); !errors.Is(err, ErrMigrationDriverHandleUnsupported) {
			t.Fatalf("expected ErrMigrationDriverHandleUnsupported, got %v", err)
		}
		if noHandle.creates.Load() != 0 {
			t.Fatalf("unsupported driver must be rejected BEFORE creating any remote resource, creates=%d", noHandle.creates.Load())
		}
	})

	t.Run("sandbox_to_sandbox_online_binds_handle_never_recreates_and_rejects_bad_activation", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		rtID := seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, fs.srv.URL, "crd_online")
		router := newDBLookupRouter(t, db, reg, "sk-modal-test")
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})

		fs.mu.Lock()
		fs.byHandle["sbx_src_"+f.instID] = "running"
		fs.nameToHandle[f.instID] = "sbx_src_" + f.instID
		fs.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.srcPlmID, "sbx_src_"+f.instID)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		staleDrv := NewDefaultMigrationDriver(ctrl, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID, userID: f.userID, stale: true})
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := staleDrv.FreezeAndCaptureSource(ctx, mig); err == nil || !strings.Contains(err.Error(), "predates migration creation") {
			t.Fatalf("expected stale snapshot to be rejected, got %v", err)
		}

		fs.mu.Lock()
		delete(fs.nameToHandle, f.instID)
		fs.mu.Unlock()
		restorer := &stubCandidateRestorer{db: db}
		drv := NewDefaultMigrationDriver(ctrl, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID, userID: f.userID}).
			WithCandidateRestorer(restorer).
			WithSandboxSealer(&stubSandboxSealer{digest: "sha256:verified-sbx-seal"})
		ctrl.SetMigrationDriver(drv)

		beforeCreates := fs.createCalls.Load()
		if err := ctrl.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration: %v", err)
		}
		if got := fs.createCalls.Load() - beforeCreates; got != 1 {
			t.Fatalf("expected exactly 1 sandbox create (provision only; activate must bind handle without recreating), got %d", got)
		}
		if len(restorer.restored) != 1 {
			t.Fatalf("expected candidate restorer called once, got %d", len(restorer.restored))
		}
		var phase, targetID, instState, candPlmID string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT phase, coalesce(candidate_placement_id,'') FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID).Scan(&phase, &candPlmID); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT coalesce(target_id,''), state FROM agent_instances WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.instID).Scan(&targetID, &instState)
		}); err != nil {
			t.Fatal(err)
		}
		if phase != string(domain.MigrationPhaseSucceeded) || targetID != f.dstTgtID || instState != string(domain.StateRunning) {
			t.Fatalf("final state: phase=%s target=%s state=%s", phase, targetID, instState)
		}

		fNeg := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, fNeg, domain.SandboxDriverModal, fs.srv.URL, "crd_actneg")
		negHandle := "sbx_act_neg_" + fNeg.instID
		fs.mu.Lock()
		fs.byHandle[negHandle] = "running"
		fs.mu.Unlock()
		var negPlmID string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fNeg.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			negPlmID = ids.New(ids.Placement)
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET role = 'retired_terminal', finished_at = now() WHERE tenant_id = $1 AND id = $2`,
				fNeg.tenantID, fNeg.srcPlmID); err != nil {
				return err
			}
			if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
				ID: negPlmID, TenantID: fNeg.tenantID, OriginalProjectID: fNeg.projID,
				ProjectID: pgtype.Text{String: fNeg.projID, Valid: true}, InstanceID: fNeg.instID,
				TargetID: fNeg.dstTgtID, Role: "active", CleanupState: "none",
				CreateOutcomeState: "created_verified", DataClass: domain.DataClassDurable,
				DataGeneration: 2, ProviderHandle: negHandle, DestinationFingerprint: "fp",
				QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'activating_destination', candidate_placement_id = $3 WHERE tenant_id = $1 AND id = $2`,
				fNeg.tenantID, fNeg.migID, negPlmID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var negMig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: fNeg.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			negMig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: fNeg.tenantID, ID: fNeg.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		beforeNegCreates := fs.createCalls.Load()
		fs.returnWrongID.Store(true)
		if err := drv.ActivateDestination(ctx, negMig); err == nil {
			t.Fatal("ActivateDestination must reject different sandbox ID B != A")
		}
		fs.returnWrongID.Store(false)
		fs.mu.Lock()
		fs.overrideGetState = "provisioning"
		fs.mu.Unlock()
		if err := drv.ActivateDestination(ctx, negMig); err == nil {
			t.Fatal("ActivateDestination must reject provisioning state")
		}
		fs.mu.Lock()
		fs.overrideGetState = "failed"
		fs.mu.Unlock()
		if err := drv.ActivateDestination(ctx, negMig); err == nil {
			t.Fatal("ActivateDestination must reject failed state")
		}
		fs.mu.Lock()
		fs.overrideGetState = ""
		delete(fs.byHandle, negHandle)
		fs.mu.Unlock()
		if err := drv.ActivateDestination(ctx, negMig); err == nil {
			t.Fatal("ActivateDestination must reject missing upstream handle without recreating")
		}
		if fs.createCalls.Load() != beforeNegCreates {
			t.Fatalf("ActivateDestination must NEVER call POST /v1/sandboxes, got %d creates", fs.createCalls.Load()-beforeNegCreates)
		}
	})

	t.Run("sandbox_cleanup_deletes_by_handle_verifies_absence_handles_202_and_dispatched_unknown", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, fs.srv.URL, "crd_cleanup")
		router := newDBLookupRouter(t, db, reg, "sk-modal-test")
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, router, nil)

		candHandle := "sbx_cand_cleanup_" + f.instID
		candPlmID := ids.New(ids.Placement)
		fs.mu.Lock()
		fs.byHandle[candHandle] = "running"
		fs.deleteTargets = nil
		fs.mu.Unlock()
		fs.asyncDelete202.Store(true)
		defer fs.asyncDelete202.Store(false)

		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
				ID: candPlmID, TenantID: f.tenantID, OriginalProjectID: f.projID,
				ProjectID: pgtype.Text{String: f.projID, Valid: true}, InstanceID: f.instID,
				TargetID: f.dstTgtID, Role: "migration_candidate", CleanupState: "none",
				CreateOutcomeState: "created_verified", DataClass: domain.DataClassDurable,
				DataGeneration: 2, ProviderHandle: candHandle, DestinationFingerprint: "fp",
				QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', candidate_placement_id = $3 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID, candPlmID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}

		if err := drv.CleanupCandidate(ctx, mig); err == nil {
			t.Fatal("CleanupCandidate must NOT mark deleted_verified while GET still returns state=deleting after 202 Accepted")
		}
		fs.mu.Lock()
		targets := append([]string(nil), fs.deleteTargets...)
		fs.mu.Unlock()
		if len(targets) == 0 || targets[0] != candHandle {
			t.Fatalf("CleanupCandidate must delete by persisted ProviderHandle %q, got deleteTargets=%v", candHandle, targets)
		}
		var cleanupState string
		var finished, absentVerified bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT cleanup_state, (finished_at IS NOT NULL), (compute_absent_verified_at IS NOT NULL) FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, candPlmID).Scan(&cleanupState, &finished, &absentVerified)
		}); err != nil {
			t.Fatal(err)
		}
		if cleanupState != "destroying" || finished || absentVerified {
			t.Fatalf("after 202+deleting: cleanup_state=%q finished=%v absentVerified=%v, want destroying/false/false", cleanupState, finished, absentVerified)
		}

		fs.asyncDelete202.Store(false)
		fs.mu.Lock()
		delete(fs.byHandle, candHandle)
		fs.mu.Unlock()
		if err := drv.CleanupCandidate(ctx, mig); err != nil {
			t.Fatalf("CleanupCandidate after 404: %v", err)
		}
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT cleanup_state, (finished_at IS NOT NULL), (compute_absent_verified_at IS NOT NULL) FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, candPlmID).Scan(&cleanupState, &finished, &absentVerified)
		}); err != nil {
			t.Fatal(err)
		}
		if cleanupState != "deleted_verified" || !finished || !absentVerified {
			t.Fatalf("after 404 verification: cleanup_state=%q finished=%v absentVerified=%v", cleanupState, finished, absentVerified)
		}

		fUnk := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		rtID := seedSandboxTargets(ctx, t, db, fUnk, domain.SandboxDriverModal, fs.srv.URL, "crd_unk")
		srcUnkHandle := "sbx_unk_src_" + fUnk.instID
		fs.mu.Lock()
		fs.byHandle[srcUnkHandle] = "running"
		delete(fs.nameToHandle, fUnk.instID)
		fs.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fUnk.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				fUnk.tenantID, fUnk.srcPlmID, srcUnkHandle)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		ctrlUnk := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drvUnk := NewDefaultMigrationDriver(ctrlUnk, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID, userID: fUnk.userID})
		ctrlUnk.SetMigrationDriver(drvUnk)
		fs.forceEmptyID.Store(true)
		defer fs.forceEmptyID.Store(false)
		beforeDel := fs.deleteCalls.Load()
		if err := ctrlUnk.DriveTargetMigration(ctx, fUnk.tenantID, fUnk.migID); err != nil {
			t.Fatalf("DriveTargetMigration dispatched_unknown rollback: %v", err)
		}
		if fs.deleteCalls.Load() <= beforeDel {
			t.Fatal("dispatched_unknown rollback must discover and delete lingering candidate sandbox")
		}
		var unkCleanup string
		var unkFinished, unkAbsent bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fUnk.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT cleanup_state, (finished_at IS NOT NULL), (compute_absent_verified_at IS NOT NULL)
				FROM sandbox_instance_placements WHERE tenant_id = $1 AND instance_id = $2 AND role = 'migration_candidate'`,
				fUnk.tenantID, fUnk.instID).Scan(&unkCleanup, &unkFinished, &unkAbsent)
		}); err != nil {
			t.Fatal(err)
		}
		if unkCleanup != "deleted_verified" || !unkFinished || !unkAbsent {
			t.Fatalf("dispatched_unknown final placement: cleanup=%q finished=%v absent=%v", unkCleanup, unkFinished, unkAbsent)
		}
	})

	t.Run("node_candidate_cleanup_never_dispatched_and_dispatched_tunnel_delete", func(t *testing.T) {
		fA := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		dstNodeA := ids.New(ids.Node)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fA.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'docker' WHERE tenant_id = $1 AND id = $2`, fA.tenantID, fA.dstTgtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`, fA.tenantID, fA.dstPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'dst-node-a')`,
				dstNodeA, fA.tenantID, fA.dstTgtID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET rpo_mode = 'explicit_snapshot', source_clean_snapshot_id = $3, source_prior_state = 'stopped' WHERE tenant_id = $1 AND id = $2`,
				fA.tenantID, fA.migID, fA.snapID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		ackSync := func(sctx context.Context, tenantID string, msg *tunnelv1.ControlMessage) {
			if syncMsg := msg.GetSyncMigrationLease(); syncMsg != nil {
				_ = db.WithScopeTx(sctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					_, err := tx.Exec(sctx, `
						UPDATE node_migration_leases
						SET resolution_note = $3,
						    provision_barrier_drained = CASE WHEN $4 THEN true ELSE provision_barrier_drained END,
						    updated_at = now()
						WHERE tenant_id = $1 AND id = $2 AND fence_seq = $5
						  AND resolution_note = $6`,
						tenantID, syncMsg.GetMigrationLeaseId(), "sync_ack:"+syncMsg.GetRequestId(), syncMsg.GetRevoke(),
						int64(syncMsg.GetMigrationFenceSeq()), "sync_pending:"+syncMsg.GetRequestId()) //nolint:gosec // test fence seq fits in int64
					return err
				})
			}
		}
		nodesA := &fakeTunnelNodes{
			onSend: func(sctx context.Context, _ string, msg *tunnelv1.ControlMessage) error {
				ackSync(sctx, fA.tenantID, msg)
				return nil
			},
		}
		ctrlA := NewController(Options{Logger: logger, Store: db, Nodes: nodesA, Audit: audit.NewRecorder(clock.Real{})})
		ncA := NewTunnelMigrationNodeControl(ctrlA)
		ncA.pollInterval = 10 * time.Millisecond
		ncA.pollTimeout = 2 * time.Second
		drvA := NewDefaultMigrationDriver(ctrlA, nil, ncA)
		ctrlA.SetMigrationDriver(drvA)
		if err := ctrlA.DriveTargetMigration(ctx, fA.tenantID, fA.migID); err != nil {
			t.Fatalf("DriveTargetMigration never-dispatched node rollback: %v", err)
		}
		var leaseStateA, migPhaseA string
		var leaseReleasedA, leaseFinishedA bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fA.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT phase FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`, fA.tenantID, fA.migID).Scan(&migPhaseA); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT state, compute_released, (finished_at IS NOT NULL) FROM node_migration_leases WHERE tenant_id = $1 AND migration_id = $2`,
				fA.tenantID, fA.migID).Scan(&leaseStateA, &leaseReleasedA, &leaseFinishedA)
		}); err != nil {
			t.Fatal(err)
		}
		if migPhaseA != string(domain.MigrationPhaseFailed) || leaseStateA != "aborted_terminal" || !leaseReleasedA || !leaseFinishedA {
			t.Fatalf("Case A never-dispatched node cleanup: phase=%s leaseState=%s released=%v finished=%v",
				migPhaseA, leaseStateA, leaseReleasedA, leaseFinishedA)
		}

		fB := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		dstNodeB := ids.New(ids.Node)
		leaseIDB := ids.New(ids.NodeMigrationLease)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fB.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'docker' WHERE tenant_id = $1 AND id = $2`, fB.tenantID, fB.dstTgtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`, fB.tenantID, fB.dstPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'dst-node-b')`,
				dstNodeB, fB.tenantID, fB.dstTgtID); err != nil {
				return err
			}
			if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID: leaseIDB, TenantID: fB.tenantID, OriginalProjectID: fB.projID,
				ProjectID: pgtype.Text{String: fB.projID, Valid: true}, InstanceID: fB.instID,
				MigrationID: fB.migID, TargetID: fB.dstTgtID, NodeID: dstNodeB,
				Role: "CANDIDATE_RESTORE_ONLY", State: "active_restore", FenceSeq: 1, ComputeReleased: false,
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE node_migration_leases SET ensure_dispatched_at = now(), ensure_run_op_id = 'op_ensure.1' WHERE tenant_id = $1 AND id = $2`,
				fB.tenantID, leaseIDB); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', destination_node_id = $3, candidate_node_lease_id = $4, source_prior_state = 'stopped' WHERE tenant_id = $1 AND id = $2`,
				fB.tenantID, fB.migID, dstNodeB, leaseIDB)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		var sawDeleteMsg atomic.Bool
		nodesB := &fakeTunnelNodes{
			onSend: func(sctx context.Context, _ string, msg *tunnelv1.ControlMessage) error {
				ackSync(sctx, fB.tenantID, msg)
				if del := msg.GetDelete(); del != nil {
					if del.GetMigrationId() == fB.migID && del.GetMigrationLeaseId() == leaseIDB &&
						del.GetMigrationLeaseRole() == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP &&
						!del.GetKeepVolume() {
						sawDeleteMsg.Store(true)
					}
				}
				return nil
			},
		}
		ctrlB := NewController(Options{Logger: logger, Store: db, Nodes: nodesB, Audit: audit.NewRecorder(clock.Real{})})
		ncB := NewTunnelMigrationNodeControl(ctrlB)
		ncB.pollInterval = 15 * time.Millisecond
		ncB.pollTimeout = 80 * time.Millisecond
		drvB := NewDefaultMigrationDriver(ctrlB, nil, ncB)
		var migB sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: fB.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			migB, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: fB.tenantID, ID: fB.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		if err := drvB.CleanupCandidate(ctx, migB); err == nil {
			t.Fatal("CleanupCandidate must fail without StorageAbsentVerified receipt")
		}
		if !sawDeleteMsg.Load() {
			t.Fatal("CleanupNodeCandidate must send real ControlMessage_Delete with migration fields")
		}
		var stateMid string
		var finMid bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fB.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT state, (finished_at IS NOT NULL) FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`,
				fB.tenantID, leaseIDB).Scan(&stateMid, &finMid)
		}); err != nil {
			t.Fatal(err)
		}
		if stateMid != "deleting" || finMid {
			t.Fatalf("unverified delete must stay deleting with finished_at=NULL, got state=%q finished=%v", stateMid, finMid)
		}

		var revokedAfterDelete atomic.Bool
		nodesB.mu.Lock()
		nodesB.onSend = func(sctx context.Context, _ string, msg *tunnelv1.ControlMessage) error {
			ackSync(sctx, fB.tenantID, msg)
			if del := msg.GetDelete(); del != nil {
				go func(opID string) {
					time.Sleep(15 * time.Millisecond)
					_ = db.WithScopeTx(sctx, store.Scope{TenantID: fB.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
						_, err := tx.Exec(sctx, `
							UPDATE node_migration_leases
							SET state = 'deleted_verified', compute_released = true, finished_at = now(), updated_at = now()
							WHERE tenant_id = $1 AND id = $2 AND delete_attempt_id = $3 AND finished_at IS NULL`,
							fB.tenantID, leaseIDB, opID)
						return err
					})
				}(del.GetOperationId())
			}
			if syncMsg := msg.GetSyncMigrationLease(); syncMsg != nil && syncMsg.GetRevoke() {
				revokedAfterDelete.Store(true)
			}
			return nil
		}
		nodesB.mu.Unlock()
		ncB.pollTimeout = 2 * time.Second
		ctrlB.SetMigrationDriver(drvB)
		if err := ctrlB.DriveTargetMigration(ctx, fB.tenantID, fB.migID); err != nil {
			t.Fatalf("DriveTargetMigration dispatched node cleanup convergence: %v", err)
		}
		if !revokedAfterDelete.Load() {
			t.Fatal("expected SyncMigrationLease(revoke=true) after deleted_verified convergence")
		}
		var stateDone, migPhaseB string
		var relDone, finDone bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fB.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT phase FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`, fB.tenantID, fB.migID).Scan(&migPhaseB); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT state, compute_released, (finished_at IS NOT NULL) FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`,
				fB.tenantID, leaseIDB).Scan(&stateDone, &relDone, &finDone)
		}); err != nil {
			t.Fatal(err)
		}
		if migPhaseB != string(domain.MigrationPhaseFailed) || stateDone != "deleted_verified" || !relDone || !finDone {
			t.Fatalf("Case B dispatched cleanup final: phase=%s state=%s released=%v finished=%v", migPhaseB, stateDone, relDone, finDone)
		}
	})

	t.Run("target_config_credential_and_quarantine_mutation_between_lookup_and_verify_aborts_dispatch", func(t *testing.T) {
		for _, mode := range []string{"config_rev", "cred_version", "quarantine"} {
			t.Run(mode, func(t *testing.T) {
				f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
				seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, fs.srv.URL, "crd_mutate_"+mode)
				if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'provision_candidate' WHERE tenant_id = $1 AND id = $2`,
						f.tenantID, f.migID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				var lookupCount atomic.Int32
				router := &sandbox.Router{
					Lookup: func(lctx context.Context, tenantID, targetID string) (sandbox.Target, error) {
						var out sandbox.Target
						if err := db.WithScope(lctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
							cfg, err := q.GetTargetSandboxConfig(lctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
							if err != nil {
								return err
							}
							out = sandbox.Target{
								ID:                    cfg.TargetID,
								TenantID:              cfg.TenantID,
								Driver:                cfg.Driver,
								Hosting:               cfg.Hosting,
								Endpoint:              cfg.Endpoint,
								APIKey:                "sk-modal-test",
								ConfigurationRevision: cfg.ConfigurationRevision,
								CredentialVersionID:   cfg.CurrentCredentialVersionID.String,
							}
							return nil
						}); err != nil {
							return sandbox.Target{}, err
						}
						if lookupCount.Add(1) == 2 {
							_ = db.WithScopeTx(lctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
								switch mode {
								case "config_rev":
									_, err := tx.Exec(lctx, `UPDATE target_sandbox_configs SET configuration_revision = configuration_revision + 1 WHERE tenant_id = $1 AND target_id = $2`,
										tenantID, targetID)
									return err
								case "cred_version":
									newCred := "crd_rot_" + ids.New(ids.Operation)
									if _, err := tx.Exec(lctx, `INSERT INTO target_sandbox_credential_versions (id, tenant_id, target_id, destination_fingerprint, credential_enc, key_last4)
										VALUES ($1, $2, $3, $4, '\x02'::bytea, '9999')`, newCred, tenantID, targetID, "fp_"+newCred); err != nil {
										return err
									}
									_, err := tx.Exec(lctx, `UPDATE target_sandbox_configs SET current_credential_version_id = $3 WHERE tenant_id = $1 AND target_id = $2`,
										tenantID, targetID, newCred)
									return err
								case "quarantine":
									_, err := tx.Exec(lctx, `UPDATE platform_settings SET quarantined_drivers = '["modal"]'::jsonb`)
									return err
								}
								return nil
							})
						}
						return out, nil
					},
				}
				if err := router.SetRegistry(reg); err != nil {
					t.Fatal(err)
				}
				if mode == "quarantine" {
					t.Cleanup(func() {
						_ = db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
							_, err := tx.Exec(context.Background(), `UPDATE platform_settings SET quarantined_drivers = '[]'::jsonb`)
							return err
						})
					})
				}
				var mig sqlc.InstanceTargetMigration
				if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
					var qerr error
					mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
					return qerr
				}); err != nil {
					t.Fatal(err)
				}
				ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
				drv := NewDefaultMigrationDriver(ctrl, router, nil)
				beforeCreates := fs.createCalls.Load()
				if _, err := drv.ProvisionCandidate(ctx, mig); !errors.Is(err, sandbox.ErrPlacementDispatchUnauthorized) {
					t.Fatalf("%s: expected ErrPlacementDispatchUnauthorized, got %v", mode, err)
				}
				if fs.createCalls.Load() != beforeCreates {
					t.Fatalf("%s: remote HTTP create MUST NOT fire after mutation between Lookup and verify", mode)
				}
			})
		}
	})

	t.Run("running_source_state_preserved_on_pre_freeze_failure_and_verified_after_freeze", func(t *testing.T) {
		router := newDBLookupRouter(t, db, reg, "sk-modal-test")

		f1 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, f1, domain.SandboxDriverModal, fs.srv.URL, "crd_prefreeze_1")
		srcHandle1 := "sbx_prefreeze_1_" + f1.instID
		fs.mu.Lock()
		fs.byHandle[srcHandle1] = "running"
		fs.nameToHandle[f1.instID] = srcHandle1
		fs.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f1.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET source_prior_state = 'running' WHERE tenant_id = $1 AND id = $2`,
				f1.tenantID, f1.migID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				f1.tenantID, f1.srcPlmID, srcHandle1)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		ctrl1 := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv1 := NewDefaultMigrationDriver(ctrl1, router, nil)
		ctrl1.SetMigrationDriver(drv1)
		if err := ctrl1.DriveTargetMigration(ctx, f1.tenantID, f1.migID); err != nil {
			t.Fatalf("pre-freeze rollback: %v", err)
		}
		var state1, tempCap1 string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f1.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE tenant_id = $1 AND id = $2`, f1.tenantID, f1.instID).Scan(&state1); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT source_temp_capture_state FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`, f1.tenantID, f1.migID).Scan(&tempCap1)
		}); err != nil {
			t.Fatal(err)
		}
		if state1 != string(domain.StateRunning) || tempCap1 != "none" {
			t.Fatalf("pre-freeze rollback must preserve running state and temp_capture_state=none, got state=%q tempCap=%q", state1, tempCap1)
		}

		fsSrc2 := newFakeNativeSandboxServer(t)
		fsDst2 := newFakeNativeSandboxServer(t)
		f2 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		rtID2 := seedSandboxTargets(ctx, t, db, f2, domain.SandboxDriverModal, fsDst2.srv.URL, "crd_prefreeze_2")
		srcHandle2 := "sbx_prefreeze_2_" + f2.instID
		fsSrc2.mu.Lock()
		fsSrc2.byHandle[srcHandle2] = "running"
		fsSrc2.nameToHandle[f2.instID] = srcHandle2
		fsSrc2.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f2.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE target_sandbox_configs SET endpoint = $3, sandbox_url = $3 WHERE tenant_id = $1 AND target_id = $2`,
				f2.tenantID, f2.srcTgtID, fsSrc2.srv.URL); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET source_prior_state = 'running' WHERE tenant_id = $1 AND id = $2`,
				f2.tenantID, f2.migID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				f2.tenantID, f2.srcPlmID, srcHandle2)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		fsSrc2.failStart.Store(true)
		ctrl2 := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv2 := NewDefaultMigrationDriver(ctrl2, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID2, userID: f2.userID})
		ctrl2.SetMigrationDriver(drv2)
		if err := ctrl2.DriveTargetMigration(ctx, f2.tenantID, f2.migID); err != nil {
			t.Fatalf("post-freeze rollback: %v", err)
		}
		var state2, tempCap2 string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f2.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE tenant_id = $1 AND id = $2`, f2.tenantID, f2.instID).Scan(&state2); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT source_temp_capture_state FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`, f2.tenantID, f2.migID).Scan(&tempCap2)
		}); err != nil {
			t.Fatal(err)
		}
		if state2 != string(domain.StateStopped) || tempCap2 != "stopped_verified" {
			t.Fatalf("post-freeze rollback with confirmed stopped source: state=%q tempCap=%q, want stopped/stopped_verified", state2, tempCap2)
		}

		fsSrc3 := newFakeNativeSandboxServer(t)
		fsDst3 := newFakeNativeSandboxServer(t)
		f3 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		rtID3 := seedSandboxTargets(ctx, t, db, f3, domain.SandboxDriverModal, fsDst3.srv.URL, "crd_prefreeze_3")
		srcHandle3 := "sbx_prefreeze_3_" + f3.instID
		fsSrc3.mu.Lock()
		fsSrc3.byHandle[srcHandle3] = "running"
		fsSrc3.nameToHandle[f3.instID] = srcHandle3
		fsSrc3.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f3.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE target_sandbox_configs SET endpoint = $3, sandbox_url = $3 WHERE tenant_id = $1 AND target_id = $2`,
				f3.tenantID, f3.srcTgtID, fsSrc3.srv.URL); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET source_prior_state = 'running' WHERE tenant_id = $1 AND id = $2`,
				f3.tenantID, f3.migID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				f3.tenantID, f3.srcPlmID, srcHandle3)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		ctrl3 := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv3 := NewDefaultMigrationDriver(ctrl3, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID3, userID: f3.userID})
		ctrl3.SetMigrationDriver(drv3)
		if err := ctrl3.DriveTargetMigration(ctx, f3.tenantID, f3.migID); err != nil {
			t.Fatalf("post-freeze restart rollback: %v", err)
		}
		var state3 string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f3.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE tenant_id = $1 AND id = $2`, f3.tenantID, f3.instID).Scan(&state3)
		}); err != nil {
			t.Fatal(err)
		}
		if state3 != string(domain.StateRunning) {
			t.Fatalf("post-freeze rollback with verified restart must return running, got %q", state3)
		}

		f4 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		srcNode4 := ids.New(ids.Node)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f4.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'q-node')`,
				srcNode4, f4.tenantID, f4.srcTgtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`, f4.tenantID, f4.dstPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', source_node_id = $3, source_prior_state = 'running' WHERE tenant_id = $1 AND id = $2`,
				f4.tenantID, f4.migID, srcNode4); err != nil {
				return err
			}
			_, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID: ids.New(ids.NodeMigrationLease), TenantID: f4.tenantID, OriginalProjectID: f4.projID,
				ProjectID: pgtype.Text{String: f4.projID, Valid: true}, InstanceID: f4.instID,
				MigrationID: f4.migID, TargetID: f4.srcTgtID, NodeID: srcNode4,
				Role: "SOURCE_CUTOVER_SEAL_VERIFY", State: "quarantined_post_cutover_modified", FenceSeq: 1,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		ctrl4 := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		ctrl4.SetMigrationDriver(NewDefaultMigrationDriver(ctrl4, router, nil))
		if err := ctrl4.DriveTargetMigration(ctx, f4.tenantID, f4.migID); err != nil {
			t.Fatalf("quarantined rollback: %v", err)
		}
		var state4 string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f4.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE tenant_id = $1 AND id = $2`, f4.tenantID, f4.instID).Scan(&state4)
		}); err != nil {
			t.Fatal(err)
		}
		if state4 != string(domain.StateFailed) {
			t.Fatalf("quarantined source MUST commit failed, got %q", state4)
		}
	})

	t.Run("capturer_nil_router_and_restorer_proof_postconditions", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		rtID := seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, fs.srv.URL, "")
		capStub := &stubSourceCapturer{db: db, rtID: rtID, userID: f.userID}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drvNilRouter := NewDefaultMigrationDriver(ctrl, nil, nil).WithSourceCapturer(capStub)
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := drvNilRouter.FreezeAndCaptureSource(ctx, mig); err == nil {
			t.Fatal("expected fail-closed error when sandbox router is nil")
		}
		if capStub.calls.Load() != 0 {
			t.Fatalf("sourceCapturer MUST NOT be called when sandbox router is nil, calls=%d", capStub.calls.Load())
		}

		candPlmID := ids.New(ids.Placement)
		candHandle := "sbx_proof_" + f.instID
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
				ID: candPlmID, TenantID: f.tenantID, OriginalProjectID: f.projID,
				ProjectID: pgtype.Text{String: f.projID, Valid: true}, InstanceID: f.instID,
				TargetID: f.dstTgtID, Role: "migration_candidate", CleanupState: "none",
				CreateOutcomeState: "created_verified", DataClass: domain.DataClassDurable,
				DataGeneration: 2, ProviderHandle: candHandle, DestinationFingerprint: "fp",
				QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'restore_candidate', source_clean_snapshot_id = $3, candidate_placement_id = $4 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID, f.snapID, candPlmID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}

		badProofs := []MigrationRestoreProof{
			{},
			{RestoreJobID: "rj1", SnapshotID: "wrong_snap", PlacementID: candPlmID, DataGeneration: 2, ProviderHandle: candHandle},
			{RestoreJobID: "rj1", SnapshotID: f.snapID, PlacementID: "wrong_plm", DataGeneration: 2, ProviderHandle: candHandle},
			{RestoreJobID: "rj1", SnapshotID: f.snapID, PlacementID: candPlmID, DataGeneration: 99, ProviderHandle: candHandle},
			{RestoreJobID: "rj1", SnapshotID: f.snapID, PlacementID: candPlmID, DataGeneration: 2, ProviderHandle: "wrong_handle"},
		}
		for i, bp := range badProofs {
			badDrv := NewDefaultMigrationDriver(ctrl, nil, nil).WithCandidateRestorer(&stubCandidateRestorer{
				override: func(sqlc.InstanceTargetMigration, string) (MigrationRestoreProof, error) {
					return bp, nil
				},
			})
			if err := badDrv.RestoreCandidate(ctx, mig); err == nil {
				t.Fatalf("bad proof #%d (%+v) must be rejected by RestoreCandidate", i, bp)
			}
		}
		if _, err := drvNilRouter.VerifyCandidateAndSourceSeal(ctx, mig); err == nil || !strings.Contains(err.Error(), "restore proof is missing") {
			t.Fatalf("VerifyCandidateAndSourceSeal must block candidate without committed restore proof, got %v", err)
		}
	})

	t.Run("sandbox_to_sandbox_offline_parking_stops_candidate_and_uses_observed_watermark", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOfflinePark, false)
		rtID := seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, fs.srv.URL, "crd_off")
		srcHandle := "sbx_off_src_" + f.instID
		fs.mu.Lock()
		fs.byHandle[srcHandle] = "running"
		delete(fs.nameToHandle, f.instID)
		fs.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.srcPlmID, srcHandle)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		router := newDBLookupRouter(t, db, reg, "sk-modal-test")
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID, userID: f.userID}).
			WithCandidateRestorer(&stubCandidateRestorer{db: db}).
			WithSandboxSealer(&stubSandboxSealer{digest: "sha256:offline-seal"}).
			WithOfflineParkObserver(stubParkObserver{})
		ctrl.SetMigrationDriver(drv)
		beforeStops := fs.stopCalls.Load()
		if err := ctrl.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration offline: %v", err)
		}
		if fs.stopCalls.Load() <= beforeStops {
			t.Fatalf("expected offline parking to invoke sandbox Stop")
		}
		var phase, instState string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT phase FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.migID).Scan(&phase); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.instID).Scan(&instState)
		}); err != nil {
			t.Fatal(err)
		}
		if phase != string(domain.MigrationPhaseSucceeded) || instState != string(domain.StateStopped) {
			t.Fatalf("offline final state: phase=%s instState=%s", phase, instState)
		}
	})

	t.Run("dispatched_unknown_persists_discovered_handle_and_verifies_handle_not_alias", func(t *testing.T) {
		localFS := newFakeNativeSandboxServer(t)
		localRegs := nativesandbox.Registrations(localFS.srv.Client(), localFS.srv.Client())
		localReg, err := sandbox.NewRegistry(localRegs)
		if err != nil {
			t.Fatal(err)
		}
		localRouter := newDBLookupRouter(t, db, localReg, "sk-modal-test")
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, localFS.srv.URL, "crd_disc_handle")
		realHandle := "sbx_real_B_" + f.instID
		candPlmID := ids.New(ids.Placement)
		localFS.mu.Lock()
		localFS.byHandle[realHandle] = "running"
		localFS.nameToHandle[f.instID] = realHandle
		localFS.mu.Unlock()
		localFS.asyncDelete202.Store(true)
		localFS.unbindAliasOnDelete202.Store(true)

		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
				ID: candPlmID, TenantID: f.tenantID, OriginalProjectID: f.projID,
				ProjectID: pgtype.Text{String: f.projID, Valid: true}, InstanceID: f.instID,
				TargetID: f.dstTgtID, Role: "migration_candidate", CleanupState: "none",
				CreateOutcomeState: "dispatched_unknown", DataClass: domain.DataClassDurable,
				DataGeneration: 2, ProviderHandle: "", DestinationFingerprint: "fp",
				QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET create_dispatched_at = now() WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, candPlmID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', candidate_placement_id = $3 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID, candPlmID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, localRouter, nil)

		if err := drv.CleanupCandidate(ctx, mig); err == nil {
			t.Fatal("CleanupCandidate MUST NOT close ledger when alias returns 404 while discovered realHandle is still deleting")
		}
		localFS.mu.Lock()
		targets := append([]string(nil), localFS.deleteTargets...)
		localFS.mu.Unlock()
		if len(targets) != 1 || targets[0] != realHandle {
			t.Fatalf("expected exactly one DELETE on discovered handle %q (never fallback to alias), got %v", realHandle, targets)
		}
		var persistedHandle, cleanupState string
		var finished bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT provider_handle, cleanup_state, (finished_at IS NOT NULL) FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, candPlmID).Scan(&persistedHandle, &cleanupState, &finished)
		}); err != nil {
			t.Fatal(err)
		}
		if persistedHandle != realHandle || cleanupState != "destroying" || finished {
			t.Fatalf("mid-cleanup ledger: handle=%q cleanup=%q finished=%v, want %q/destroying/false", persistedHandle, cleanupState, finished, realHandle)
		}

		localFS.mu.Lock()
		delete(localFS.byHandle, realHandle)
		localFS.mu.Unlock()
		if err := drv.CleanupCandidate(ctx, mig); err != nil {
			t.Fatalf("CleanupCandidate after realHandle 404: %v", err)
		}
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT cleanup_state, (finished_at IS NOT NULL) FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, candPlmID).Scan(&cleanupState, &finished)
		}); err != nil {
			t.Fatal(err)
		}
		if cleanupState != "deleted_verified" || !finished {
			t.Fatalf("final ledger after realHandle 404: cleanup=%q finished=%v", cleanupState, finished)
		}
	})

	t.Run("quarantined_driver_blocks_activate_and_rollback_restart", func(t *testing.T) {
		localFS := newFakeNativeSandboxServer(t)
		localRegs := nativesandbox.Registrations(localFS.srv.Client(), localFS.srv.Client())
		localReg, err := sandbox.NewRegistry(localRegs)
		if err != nil {
			t.Fatal(err)
		}
		localRouter := newDBLookupRouter(t, db, localReg, "sk-modal-test")
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, localFS.srv.URL, "crd_quarantined")
		candHandle := "sbx_q_act_" + f.instID
		srcHandle := "sbx_q_src_" + f.instID
		candPlmID := ids.New(ids.Placement)
		localFS.mu.Lock()
		localFS.byHandle[candHandle] = "stopped"
		localFS.byHandle[srcHandle] = "stopped"
		localFS.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3, role = 'retired_terminal' WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.srcPlmID, srcHandle); err != nil {
				return err
			}
			if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
				ID: candPlmID, TenantID: f.tenantID, OriginalProjectID: f.projID,
				ProjectID: pgtype.Text{String: f.projID, Valid: true}, InstanceID: f.instID,
				TargetID: f.dstTgtID, Role: "active", CleanupState: "none",
				CreateOutcomeState: "created_verified", DataClass: domain.DataClassDurable,
				DataGeneration: 2, ProviderHandle: candHandle, DestinationFingerprint: "fp",
				QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'activating_destination', candidate_placement_id = $3, source_prior_state = 'running', source_temp_capture_state = 'stopped_verified', source_post_capture_stopped_at = now() WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID, candPlmID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE platform_settings SET quarantined_drivers = '["modal"]'::jsonb`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, err := tx.Exec(context.Background(), `UPDATE platform_settings SET quarantined_drivers = '[]'::jsonb`)
				return err
			})
		})
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, localRouter, nil)
		if err := drv.ActivateDestination(ctx, mig); !errors.Is(err, sandbox.ErrPlacementDispatchUnauthorized) {
			t.Fatalf("quarantined destination MUST block ActivateDestination, got %v", err)
		}
		if localFS.startCalls.Load() != 0 {
			t.Fatalf("quarantined ActivateDestination must not call start, got %d", localFS.startCalls.Load())
		}

		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET role = 'migration_candidate' WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, candPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET role = 'active' WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.srcPlmID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source' WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		srcTgt, err := drv.loadTargetRow(ctx, f.tenantID, f.srcTgtID)
		if err != nil {
			t.Fatal(err)
		}
		if err := drv.tryRestartSourceSandboxOnRollback(ctx, mig, srcTgt); !errors.Is(err, sandbox.ErrPlacementDispatchUnauthorized) {
			t.Fatalf("quarantined source MUST block rollback restart, got %v", err)
		}
		if localFS.startCalls.Load() != 0 {
			t.Fatalf("quarantined rollback restart must not call start, got %d", localFS.startCalls.Load())
		}
		res, err := drv.RestoreSourceAfterRollback(ctx, mig)
		if err != nil || res.VerifiedState != domain.StateStopped {
			t.Fatalf("RestoreSourceAfterRollback on quarantined stopped source = (%+v, %v), want stopped/nil", res, err)
		}
	})

	t.Run("rollback_never_commits_false_stopped_or_running", func(t *testing.T) {
		fNode := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fNode.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'docker' WHERE tenant_id = $1 AND id = $2`, fNode.tenantID, fNode.srcTgtID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', source_prior_state = 'running', source_temp_capture_state = 'stopping_reconcile', source_post_capture_stopped_at = NULL WHERE tenant_id = $1 AND id = $2`,
				fNode.tenantID, fNode.migID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var migNode sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: fNode.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			migNode, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: fNode.tenantID, ID: fNode.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drvNil := NewDefaultMigrationDriver(ctrl, nil, nil)
		if _, err := drvNil.RestoreSourceAfterRollback(ctx, migNode); err == nil {
			t.Fatal("node stopping_reconcile without verified stop MUST return retryable error rather than committing false stopped")
		}

		fPre := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, fPre, domain.SandboxDriverModal, fs.srv.URL, "crd_rb_pre")
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fPre.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', source_prior_state = 'running', source_temp_capture_state = 'none', source_post_capture_stopped_at = NULL WHERE tenant_id = $1 AND id = $2`,
				fPre.tenantID, fPre.migID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var migPre sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: fPre.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			migPre, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: fPre.tenantID, ID: fPre.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		preRes, err := drvNil.RestoreSourceAfterRollback(ctx, migPre)
		if err != nil || preRes.VerifiedState != domain.StateRunning {
			t.Fatalf("untouched pre-freeze sandbox with nil router must preserve running, got (%+v, %v)", preRes, err)
		}

		fsTrans := newFakeNativeSandboxServer(t)
		regsTrans := nativesandbox.Registrations(fsTrans.srv.Client(), fsTrans.srv.Client())
		regTrans, err := sandbox.NewRegistry(regsTrans)
		if err != nil {
			t.Fatal(err)
		}
		routerTrans := newDBLookupRouter(t, db, regTrans, "sk-modal-test")
		fTrans := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, fTrans, domain.SandboxDriverModal, fsTrans.srv.URL, "crd_rb_trans")
		transHandle := "sbx_trans_" + fTrans.instID
		fsTrans.mu.Lock()
		fsTrans.byHandle[transHandle] = "starting"
		fsTrans.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fTrans.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				fTrans.tenantID, fTrans.srcPlmID, transHandle); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', source_prior_state = 'running', source_temp_capture_state = 'none' WHERE tenant_id = $1 AND id = $2`,
				fTrans.tenantID, fTrans.migID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var migTrans sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: fTrans.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			migTrans, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: fTrans.tenantID, ID: fTrans.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		drvTrans := NewDefaultMigrationDriver(ctrl, routerTrans, nil)
		if _, err := drvTrans.RestoreSourceAfterRollback(ctx, migTrans); err == nil {
			t.Fatal("transitioning source handle state ('starting') MUST return retryable error rather than committing false running/stopped")
		}
	})

	t.Run("sandbox_stop_202_polling_and_404_fail_closed", func(t *testing.T) {
		localFS := newFakeNativeSandboxServer(t)
		localRegs := nativesandbox.Registrations(localFS.srv.Client(), localFS.srv.Client())
		localReg, err := sandbox.NewRegistry(localRegs)
		if err != nil {
			t.Fatal(err)
		}
		localRouter := newDBLookupRouter(t, db, localReg, "sk-modal-test")
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})

		fStuck := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		rtStuck := seedSandboxTargets(ctx, t, db, fStuck, domain.SandboxDriverModal, localFS.srv.URL, "crd_stop_202")
		stuckHandle := "sbx_stuck_" + fStuck.instID
		localFS.mu.Lock()
		localFS.byHandle[stuckHandle] = "running"
		localFS.stopAsync202State = "stopping"
		localFS.stopTransitionAfterPolls = 0
		localFS.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fStuck.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				fStuck.tenantID, fStuck.srcPlmID, stuckHandle)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var migStuck sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: fStuck.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			migStuck, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: fStuck.tenantID, ID: fStuck.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		capStuck := &stubSourceCapturer{db: db, rtID: rtStuck, userID: fStuck.userID}
		drvStuck := NewDefaultMigrationDriver(ctrl, localRouter, nil).
			WithSourceCapturer(capStuck).
			WithStopPollConfig(10*time.Millisecond, 60*time.Millisecond)
		if _, err := drvStuck.FreezeAndCaptureSource(ctx, migStuck); err == nil {
			t.Fatal("POST /stop 202 stuck in stopping MUST fail without calling capturer")
		}
		if capStuck.calls.Load() != 0 {
			t.Fatalf("capturer MUST NOT run when stop never reached stopped state, calls=%d", capStuck.calls.Load())
		}
		var tempState string
		var stoppedAtSet bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fStuck.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT source_temp_capture_state, (source_post_capture_stopped_at IS NOT NULL) FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`,
				fStuck.tenantID, fStuck.migID).Scan(&tempState, &stoppedAtSet)
		}); err != nil {
			t.Fatal(err)
		}
		if tempState != "stopping_reconcile" || stoppedAtSet {
			t.Fatalf("stuck stop must remain stopping_reconcile with NULL stopped_at, got %q / %v", tempState, stoppedAtSet)
		}

		localFS.mu.Lock()
		localFS.byHandle[stuckHandle] = "stopping"
		localFS.stopAsync202State = "stopping"
		localFS.stopTransitionAfterPolls = 2
		localFS.stopPolls = 0
		localFS.mu.Unlock()
		drvConv := NewDefaultMigrationDriver(ctrl, localRouter, nil).
			WithSourceCapturer(capStuck).
			WithStopPollConfig(10*time.Millisecond, 500*time.Millisecond)
		if res, err := drvConv.FreezeAndCaptureSource(ctx, migStuck); err != nil || !res.CleanProofValid {
			t.Fatalf("POST /stop 202 transitioning stopping->stopped should converge and capture, got (%+v, %v)", res, err)
		}
		if capStuck.calls.Load() != 1 {
			t.Fatalf("capturer should be called once after verified stop, got %d", capStuck.calls.Load())
		}

		f404 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		rt404 := seedSandboxTargets(ctx, t, db, f404, domain.SandboxDriverModal, localFS.srv.URL, "crd_stop_404")
		h404 := "sbx_404_" + f404.instID
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f404.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				f404.tenantID, f404.srcPlmID, h404)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var mig404 sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f404.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig404, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f404.tenantID, ID: f404.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		localFS.stopReturn404.Store(true)
		defer localFS.stopReturn404.Store(false)
		cap404 := &stubSourceCapturer{db: db, rtID: rt404, userID: f404.userID}
		drv404 := NewDefaultMigrationDriver(ctrl, localRouter, nil).WithSourceCapturer(cap404)
		if _, err := drv404.FreezeAndCaptureSource(ctx, mig404); err == nil {
			t.Fatal("POST /stop 404 MUST fail closed")
		}
		if cap404.calls.Load() != 0 {
			t.Fatalf("capturer must not run after 404 stop, calls=%d", cap404.calls.Load())
		}
	})

	t.Run("provision_candidate_propagates_image_resources_without_token_leak", func(t *testing.T) {
		localFS := newFakeNativeSandboxServer(t)
		localRegs := nativesandbox.Registrations(localFS.srv.Client(), localFS.srv.Client())
		localReg, err := sandbox.NewRegistry(localRegs)
		if err != nil {
			t.Fatal(err)
		}
		localRouter := newDBLookupRouter(t, db, localReg, "sk-modal-test")
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, localFS.srv.URL, "crd_prop_img")
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET image = 'registry.example/agent:v9' WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.instID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'provision_candidate' WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, localRouter, nil)
		if _, err := drv.ProvisionCandidate(ctx, mig); err != nil {
			t.Fatalf("ProvisionCandidate: %v", err)
		}
		localFS.mu.Lock()
		payload := localFS.lastCreatePayload
		localFS.mu.Unlock()
		if gotImg, _ := payload["image"].(string); gotImg != "registry.example/agent:v9" {
			t.Fatalf("candidate create payload image = %q, want registry.example/agent:v9", gotImg)
		}
		if envMap, ok := payload["env"].(map[string]any); ok && len(envMap) != 0 {
			t.Fatalf("candidate create payload must not leak runtime env/tokens, got %v", envMap)
		}
	})

	t.Run("handle_mutation_during_or_after_restore_blocks_commit_and_cutover", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, fs.srv.URL, "crd_mut_handle")
		candPlmID := ids.New(ids.Placement)
		handleA := "sbx_mut_A_" + f.instID
		handleB := "sbx_mut_B_" + f.instID
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
				ID: candPlmID, TenantID: f.tenantID, OriginalProjectID: f.projID,
				ProjectID: pgtype.Text{String: f.projID, Valid: true}, InstanceID: f.instID,
				TargetID: f.dstTgtID, Role: "migration_candidate", CleanupState: "none",
				CreateOutcomeState: "created_verified", DataClass: domain.DataClassDurable,
				DataGeneration: 2, ProviderHandle: handleA, DestinationFingerprint: "fp",
				QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'restore_candidate', rpo_mode = 'explicit_snapshot', source_clean_snapshot_id = $3, candidate_placement_id = $4 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID, f.snapID, candPlmID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		mutatingDrv := NewDefaultMigrationDriver(ctrl, nil, nil).WithCandidateRestorer(&stubCandidateRestorer{
			override: func(m sqlc.InstanceTargetMigration, snapID string) (MigrationRestoreProof, error) {
				if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
						f.tenantID, candPlmID, handleB)
					return err
				}); err != nil {
					return MigrationRestoreProof{}, err
				}
				return MigrationRestoreProof{
					RestoreJobID:   "rjob_mut",
					SnapshotID:     snapID,
					PlacementID:    candPlmID,
					DataGeneration: m.DestinationGeneration,
					ProviderHandle: handleA,
				}, nil
			},
		})
		if err := mutatingDrv.RestoreCandidate(ctx, mig); err == nil {
			t.Fatal("RestoreCandidate MUST reject proof commit when placement handle mutated A -> B during restore")
		}

		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, candPlmID, handleA)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		goodDrv := NewDefaultMigrationDriver(ctrl, nil, nil).WithCandidateRestorer(&stubCandidateRestorer{db: db})
		if err := goodDrv.RestoreCandidate(ctx, mig); err != nil {
			t.Fatalf("RestoreCandidate happy path: %v", err)
		}
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, candPlmID, handleB)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := goodDrv.VerifyCandidateAndSourceSeal(ctx, mig); err == nil || !strings.Contains(err.Error(), "restore proof does not match") {
			t.Fatalf("VerifyCandidateAndSourceSeal must reject mutated handle B after restore, got %v", err)
		}

		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'atomic_cutover', verify_deadline_at = now() + interval '5 minutes' WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		if err := ctrl.stepMigrationAtomicCutover(ctx, mig); err != nil {
			t.Fatalf("stepMigrationAtomicCutover: %v", err)
		}
		var phaseAfter, errCodeAfter string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT phase, last_error_code FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID).Scan(&phaseAfter, &errCodeAfter)
		}); err != nil {
			t.Fatal(err)
		}
		if phaseAfter != string(domain.MigrationPhaseRollbackSource) || errCodeAfter != "CUTOVER_RESTORE_PROOF_MISMATCH" {
			t.Fatalf("cutover with mutated handle must rollback with CUTOVER_RESTORE_PROOF_MISMATCH, got phase=%q errCode=%q", phaseAfter, errCodeAfter)
		}
	})

	t.Run("cleanup_cas_conflict_and_persist_before_delete", func(t *testing.T) {
		localFS := newFakeNativeSandboxServer(t)
		localRegs := nativesandbox.Registrations(localFS.srv.Client(), localFS.srv.Client())
		localReg, err := sandbox.NewRegistry(localRegs)
		if err != nil {
			t.Fatal(err)
		}
		localRouter := newDBLookupRouter(t, db, localReg, "sk-modal-test")
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, localFS.srv.URL, "crd_cas_clean")
		candPlmID := ids.New(ids.Placement)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
				ID: candPlmID, TenantID: f.tenantID, OriginalProjectID: f.projID,
				ProjectID: pgtype.Text{String: f.projID, Valid: true}, InstanceID: f.instID,
				TargetID: f.dstTgtID, Role: "migration_candidate", CleanupState: "none",
				CreateOutcomeState: "dispatched_unknown", DataClass: domain.DataClassDurable,
				DataGeneration: 2, ProviderHandle: "sbx_H2", DestinationFingerprint: "fp",
				QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', candidate_placement_id = $3 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID, candPlmID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, localRouter, nil)

		if err := drv.persistDiscoveredCandidateHandle(ctx, f.tenantID, candPlmID, "sbx_H1"); err == nil || !strings.Contains(err.Error(), "provider_handle conflict") {
			t.Fatalf("CAS conflict H1 vs live H2 must fail closed, got %v", err)
		}
		if err := drv.persistDiscoveredCandidateHandle(ctx, f.tenantID, candPlmID, "sbx_H2"); err != nil {
			t.Fatalf("idempotent persist of same live handle H2 should succeed, got %v", err)
		}

		fLate := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, fLate, domain.SandboxDriverModal, localFS.srv.URL, "crd_late_clean")
		latePlmID := ids.New(ids.Placement)
		lateHandle := "sbx_late_" + fLate.instID
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fLate.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
				ID: latePlmID, TenantID: fLate.tenantID, OriginalProjectID: fLate.projID,
				ProjectID: pgtype.Text{String: fLate.projID, Valid: true}, InstanceID: fLate.instID,
				TargetID: fLate.dstTgtID, Role: "migration_candidate", CleanupState: "none",
				CreateOutcomeState: "dispatched_unknown", DataClass: domain.DataClassDurable,
				DataGeneration: 2, ProviderHandle: "", DestinationFingerprint: "fp",
				QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET create_dispatched_at = now() WHERE tenant_id = $1 AND id = $2`,
				fLate.tenantID, latePlmID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', candidate_placement_id = $3 WHERE tenant_id = $1 AND id = $2`,
				fLate.tenantID, fLate.migID, latePlmID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var lookupCalls atomic.Int32
		lateRouter := &sandbox.Router{
			Lookup: func(lctx context.Context, tenantID, targetID string) (sandbox.Target, error) {
				if lookupCalls.Add(1) == 2 {
					localFS.mu.Lock()
					localFS.byHandle[lateHandle] = "running"
					localFS.nameToHandle[fLate.instID] = lateHandle
					localFS.mu.Unlock()
				}
				return localRouter.Lookup(lctx, tenantID, targetID)
			},
		}
		if err := lateRouter.SetRegistry(localReg); err != nil {
			t.Fatal(err)
		}
		var migLate sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: fLate.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			migLate, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: fLate.tenantID, ID: fLate.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		drvLate := NewDefaultMigrationDriver(ctrl, lateRouter, nil)
		if err := drvLate.CleanupCandidate(ctx, migLate); err != nil {
			t.Fatalf("late-discovered cleanup must persist-before-delete and converge: %v", err)
		}
		var gotHandle, gotCleanup string
		var gotFin bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fLate.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT provider_handle, cleanup_state, (finished_at IS NOT NULL) FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`,
				fLate.tenantID, latePlmID).Scan(&gotHandle, &gotCleanup, &gotFin)
		}); err != nil {
			t.Fatal(err)
		}
		if gotHandle != lateHandle || gotCleanup != "deleted_verified" || !gotFin {
			t.Fatalf("late-discovered final ledger: handle=%q cleanup=%q finished=%v", gotHandle, gotCleanup, gotFin)
		}
	})

	t.Run("source_seal_release_revoke_only_retry", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		srcNode := ids.New(ids.Node)
		leaseID := ids.New(ids.NodeMigrationLease)
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'kubernetes' WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.srcTgtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'k8s-src-revoke')`,
				srcNode, f.tenantID, f.srcTgtID); err != nil {
				return err
			}
			if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID: leaseID, TenantID: f.tenantID, OriginalProjectID: f.projID,
				ProjectID: pgtype.Text{String: f.projID, Valid: true}, InstanceID: f.instID,
				MigrationID: f.migID, TargetID: f.srcTgtID, NodeID: srcNode,
				Role: "SOURCE_CUTOVER_SEAL_VERIFY", State: "seal_released_terminal", FenceSeq: 2, ComputeReleased: true,
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE node_migration_leases SET finished_at = now(), provision_barrier_drained = false WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, leaseID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', source_node_id = $3, source_prior_state = 'stopped' WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID, srcNode)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var allowAck atomic.Bool
		var revokeAttempts atomic.Int32
		nodes := &fakeTunnelNodes{
			onSend: func(sctx context.Context, _ string, msg *tunnelv1.ControlMessage) error {
				if sm := msg.GetSyncMigrationLease(); sm != nil && sm.GetRevoke() {
					revokeAttempts.Add(1)
					if allowAck.Load() {
						_ = db.WithScopeTx(sctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
							_, err := tx.Exec(sctx, `
								UPDATE node_migration_leases
								SET resolution_note = $3, provision_barrier_drained = true, updated_at = now()
								WHERE tenant_id = $1 AND id = $2 AND resolution_note = $4`,
								f.tenantID, leaseID, "sync_ack:"+sm.GetRequestId(), "sync_pending:"+sm.GetRequestId())
							return err
						})
					} else {
						_ = db.WithScopeTx(sctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
							_, err := tx.Exec(sctx, `
								UPDATE node_migration_leases
								SET resolution_note = $3, updated_at = now()
								WHERE tenant_id = $1 AND id = $2 AND resolution_note = $4`,
								f.tenantID, leaseID, "sync_err:"+sm.GetRequestId()+":WAL_BUSY", "sync_pending:"+sm.GetRequestId())
							return err
						})
					}
				}
				return nil
			},
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Nodes: nodes, Audit: audit.NewRecorder(clock.Real{})})
		nc := NewTunnelMigrationNodeControl(ctrl)
		nc.pollInterval = 10 * time.Millisecond
		nc.pollTimeout = 500 * time.Millisecond
		drv := NewDefaultMigrationDriver(ctrl, nil, nc)
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := drv.RestoreSourceAfterRollback(ctx, mig); err == nil {
			t.Fatal("first rollback must fail when seal_released_terminal revoke ACK fails")
		}
		allowAck.Store(true)
		if res, err := drv.RestoreSourceAfterRollback(ctx, mig); err != nil || res.VerifiedState != domain.StateStopped {
			t.Fatalf("second rollback must complete revoke-only ACK and succeed, got (%+v, %v)", res, err)
		}
		if revokeAttempts.Load() != 2 {
			t.Fatalf("expected 2 revoke attempts, got %d", revokeAttempts.Load())
		}
		var drained bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT provision_barrier_drained FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, leaseID).Scan(&drained)
		}); err != nil {
			t.Fatal(err)
		}
		if !drained {
			t.Fatal("expected provision_barrier_drained = true after revoke retry")
		}
	})

	t.Run("rollback_restart_live_inspects_after_attempt_gate_replay", func(t *testing.T) {
		localFS := newFakeNativeSandboxServer(t)
		localRegs := nativesandbox.Registrations(localFS.srv.Client(), localFS.srv.Client())
		localReg, err := sandbox.NewRegistry(localRegs)
		if err != nil {
			t.Fatal(err)
		}
		localRouter := newDBLookupRouter(t, db, localReg, "sk-modal-test")
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		seedSandboxTargets(ctx, t, db, f, domain.SandboxDriverModal, localFS.srv.URL, "crd_rb_inspect")
		srcHandle := "sbx_rb_inspect_" + f.instID
		localFS.mu.Lock()
		localFS.byHandle[srcHandle] = "stopped"
		localFS.mu.Unlock()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET provider_handle = $3 WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.srcPlmID, srcHandle); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = 'rollback_source', source_prior_state = 'running', source_temp_capture_state = 'stopped_verified', source_post_capture_stopped_at = now() WHERE tenant_id = $1 AND id = $2`,
				f.tenantID, f.migID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, localRouter, nil)

		res1, err := drv.RestoreSourceAfterRollback(ctx, mig)
		if err != nil || res1.VerifiedState != domain.StateRunning {
			t.Fatalf("1st rollback restart: got (%+v, %v), want running/nil", res1, err)
		}
		localFS.mu.Lock()
		localFS.byHandle[srcHandle] = "stopped"
		localFS.mu.Unlock()
		res2, err := drv.RestoreSourceAfterRollback(ctx, mig)
		if err != nil || res2.VerifiedState != domain.StateStopped {
			t.Fatalf("2nd rollback after remote stopped MUST live-inspect and return stopped (not cached running), got (%+v, %v)", res2, err)
		}
	})
}
