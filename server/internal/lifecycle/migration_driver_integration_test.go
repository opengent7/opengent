//go:build integration

package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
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
)

type stubSourceCapturer struct {
	db     *store.Store
	rtID   string
	userID string
	stale  bool
}

func (s *stubSourceCapturer) CaptureSourceSnapshot(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationCaptureResult, error) {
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
	restored []string
}

func (s *stubCandidateRestorer) RestoreCandidateSnapshot(_ context.Context, _ sqlc.InstanceTargetMigration, snapID string) error {
	s.restored = append(s.restored, snapID)
	return nil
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

func newFakeNativeSandboxServer(t *testing.T) (*httptest.Server, *atomic.Int32, *atomic.Int32, *atomic.Int32, *atomic.Bool) {
	t.Helper()
	var createCalls, stopCalls, deleteCalls atomic.Int32
	var forceEmptyID atomic.Bool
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
			if forceEmptyID.Load() {
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "", "state": "running"})
				return
			}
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
	return srv, &createCalls, &stopCalls, &deleteCalls, &forceEmptyID
}

func TestDefaultMigrationDriverSandboxAndNodeEndToEndPG(t *testing.T) {
	ctx := context.Background()
	db, logger := startQueueDB(t)

	srv, createCalls, stopCalls, deleteCalls, forceEmptyID := newFakeNativeSandboxServer(t)
	regs := append([]sandbox.Registration{computesdk.Registration(srv.Client(), false, nil)}, nativesandbox.Registrations(srv.Client(), srv.Client())...)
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
		mig.SourceCleanSnapshotID = pgtype.Text{String: f.snapID, Valid: true}
		mig.CandidatePlacementID = pgtype.Text{String: f.dstPlmID, Valid: true}
		if err := drv.RestoreCandidate(ctx, mig); !errors.Is(err, ErrMigrationCandidateRestoreUnsupported) {
			t.Fatalf("expected fail-closed restore error, got %v", err)
		}
		if _, err := drv.VerifyCandidateAndSourceSeal(ctx, mig); !errors.Is(err, ErrMigrationSourceSealUnsupported) {
			t.Fatalf("expected fail-closed sandbox seal error, got %v", err)
		}
	})

	t.Run("sandbox_to_sandbox_online_and_idempotent_provision_and_stale_capture_rejected", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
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
			_, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options)
				VALUES ($1, $2, 'modal', 'saas', $3, $3, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb),
				       ($4, $2, 'modal', 'saas', $3, $3, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb)
				ON CONFLICT (target_id) DO UPDATE SET driver = EXCLUDED.driver, endpoint = EXCLUDED.endpoint`,
				f.srcTgtID, f.tenantID, srv.URL, f.dstTgtID)
			return err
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
		staleDrv := NewDefaultMigrationDriver(ctrl, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID, userID: f.userID, stale: true})
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries) error {
			var qerr error
			mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return qerr
		}); err != nil {
			t.Fatalf("get migration: %v", err)
		}
		if _, err := staleDrv.FreezeAndCaptureSource(ctx, mig); err == nil || !strings.Contains(err.Error(), "predates migration creation") {
			t.Fatalf("expected stale snapshot to be rejected for fresh_capture, got %v", err)
		}

		restorer := &stubCandidateRestorer{}
		drv := NewDefaultMigrationDriver(ctrl, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID, userID: f.userID}).
			WithCandidateRestorer(restorer).
			WithSandboxSealer(&stubSandboxSealer{digest: "sha256:verified-sbx-seal"})
		ctrl.SetMigrationDriver(drv)

		beforeCreates := createCalls.Load()
		if err := ctrl.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration: %v", err)
		}
		if createCalls.Load()-beforeCreates != 2 {
			t.Fatalf("expected 2 sandbox ensures (provision + activate), got %d", createCalls.Load()-beforeCreates)
		}
		if len(restorer.restored) != 1 {
			t.Fatalf("expected candidate restorer called once, got %d", len(restorer.restored))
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

	t.Run("unknown_create_outcome_binds_candidate_and_cleanup_deletes_and_closes_ledger", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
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
			_, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options)
				VALUES ($1, $2, 'modal', 'saas', $3, $3, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb),
				       ($4, $2, 'modal', 'saas', $3, $3, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb)
				ON CONFLICT (target_id) DO UPDATE SET driver = EXCLUDED.driver, endpoint = EXCLUDED.endpoint`,
				f.srcTgtID, f.tenantID, srv.URL, f.dstTgtID)
			return err
		}); err != nil {
			t.Fatalf("prepare unknown-outcome fixture: %v", err)
		}
		router := &sandbox.Router{
			Lookup: func(_ context.Context, tenantID, targetID string) (sandbox.Target, error) {
				return sandbox.Target{ID: targetID, TenantID: tenantID, Driver: domain.SandboxDriverModal, Hosting: domain.SandboxSaaS, Endpoint: srv.URL, APIKey: "sk-modal-test"}, nil
			},
		}
		if err := router.SetRegistry(reg); err != nil {
			t.Fatalf("SetRegistry: %v", err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID, userID: f.userID})
		ctrl.SetMigrationDriver(drv)

		beforeDeletes := deleteCalls.Load()
		forceEmptyID.Store(true)
		defer forceEmptyID.Store(false)
		if err := ctrl.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration rollback: %v", err)
		}
		if deleteCalls.Load() <= beforeDeletes {
			t.Fatal("expected CleanupCandidate to invoke provider Delete for unknown-outcome candidate placement")
		}
		var phase, cleanupState string
		var finished bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT phase FROM instance_target_migrations WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.migID).Scan(&phase); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT cleanup_state, (finished_at IS NOT NULL) FROM sandbox_instance_placements WHERE tenant_id = $1 AND instance_id = $2 AND role = 'migration_candidate'`,
				f.tenantID, f.instID).Scan(&cleanupState, &finished)
		}); err != nil {
			t.Fatalf("read unknown-outcome rollback state: %v", err)
		}
		if phase != string(domain.MigrationPhaseFailed) || cleanupState != "deleted_verified" || !finished {
			t.Fatalf("unexpected rollback state: phase=%s cleanup=%s finished=%v", phase, cleanupState, finished)
		}
	})

	t.Run("sandbox_to_sandbox_offline_parking_stops_candidate_and_uses_observed_watermark", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOfflinePark, false)
		var rtID string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT runtime_version_id FROM agent_instances WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.instID).Scan(&rtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'sandbox' WHERE tenant_id = $1 AND id IN ($2, $3)`, f.tenantID, f.srcTgtID, f.dstTgtID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options)
				VALUES ($1, $2, 'modal', 'saas', $3, $3, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb),
				       ($4, $2, 'modal', 'saas', $3, $3, 'sandbox', 10, 'us-east', 'Modal', '{}'::jsonb)
				ON CONFLICT (target_id) DO UPDATE SET driver = EXCLUDED.driver, endpoint = EXCLUDED.endpoint`,
				f.srcTgtID, f.tenantID, srv.URL, f.dstTgtID)
			return err
		}); err != nil {
			t.Fatalf("prepare offline target: %v", err)
		}
		router := &sandbox.Router{
			Lookup: func(_ context.Context, tenantID, targetID string) (sandbox.Target, error) {
				return sandbox.Target{ID: targetID, TenantID: tenantID, Driver: domain.SandboxDriverModal, Hosting: domain.SandboxSaaS, Endpoint: srv.URL, APIKey: "sk-modal-test"}, nil
			},
		}
		if err := router.SetRegistry(reg); err != nil {
			t.Fatalf("SetRegistry: %v", err)
		}
		ctrl := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		drv := NewDefaultMigrationDriver(ctrl, router, nil).
			WithSourceCapturer(&stubSourceCapturer{db: db, rtID: rtID, userID: f.userID}).
			WithCandidateRestorer(&stubCandidateRestorer{}).
			WithSandboxSealer(&stubSandboxSealer{digest: "sha256:offline-seal"}).
			WithOfflineParkObserver(stubParkObserver{})
		ctrl.SetMigrationDriver(drv)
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
	})
}
