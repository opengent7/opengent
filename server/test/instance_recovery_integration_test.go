//go:build integration

package test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// Exercise the real API, PG, queue and lifecycle controller against a Runtime Agent
// that fails after partial writes. A failed attempt must not turn those writes into
// the next recovery source or release its snapshot to manual/retention deletion.
func TestRebuildRecoverySurvivesRepeatedFailure(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk", Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: time.Hour}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	initialRuntime := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "recovery-retry", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	act := func(action string, body any) response {
		return c.do(http.MethodPost, "/instances/"+id+":"+action, body, bearer(w.memberA), h)
	}
	waitOp := func(opID, want string) {
		t.Helper()
		eventually(t, "recovery attempt finishes", func() bool {
			op := c.do(http.MethodGet, "/operations/"+opID, nil, bearer(w.memberA), h)
			return op.str("status") == want
		})
	}
	// Image changes are only allowed while resuming an already protected recovery.
	expect(t, act("rebuild", map[string]any{"runtime_version_id": initialRuntime}), http.StatusConflict, "INVALID_STATE")
	f.rt.restoreFails.Store(true)
	r = act("rebuild", nil)
	expect(t, r, http.StatusAccepted, "")
	source := opOf(r)["snapshot_id"].(string)
	waitOp(opOf(r)["id"].(string), "failed")
	lp.waitState(t, id, "failed")

	protected := func() {
		t.Helper()
		err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			recovery, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: w.tenantA, InstanceID: id})
			if err != nil {
				return err
			}
			if recovery.SnapshotID.String != source || recovery.BackupSnapshotID.String != source {
				t.Fatalf("original source was replaced: %+v", recovery)
			}
			snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: w.tenantA, ID: source})
			if err != nil {
				return err
			}
			if snap.Status != "available" {
				t.Fatalf("source changed: %s", snap.Status)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, c.do(http.MethodDelete, "/instances/"+id+"/snapshots/"+source, nil, bearer(w.memberA), h), http.StatusConflict, "INVALID_STATE")
		svc := service.NewSnapshotService(db, audit.NewRecorder(clock.Real{}), nil)
		var apiErr *errs.Error
		if err := svc.RemoveSystem(ctx, w.tenantA, source, "scheduled snapshot retention"); !errors.As(err, &apiErr) || apiErr.Code != errs.CodeInvalidState {
			t.Fatalf("retention did not protect failed recovery: %v", err)
		}
	}
	protected()
	// Reject unverified and blocked images without changing the pin or instance image.
	candidateVersion := uniqueSlug("recovery-runtime")
	candidate := c.do(http.MethodPost, "/runtimes", map[string]any{"version": candidateVersion, "image": fakeDigestImage(), "t3_version": "0.0.46-nightly.20261010.2922"}, bearer(w.super))
	expect(t, candidate, http.StatusCreated, "")
	candidateID := candidate.str("id")
	expect(t, act("rebuild", map[string]any{"runtime_version_id": candidateID}), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, "/runtimes/"+candidateVersion+":publish", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+candidateVersion+":block", map[string]any{"reason": "unsafe image"}, bearer(w.super)), http.StatusOK, "")
	expect(t, act("rebuild", map[string]any{"runtime_version_id": candidateID}), http.StatusConflict, "INVALID_STATE")
	current := c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberA), h)
	expect(t, current, http.StatusOK, "")
	if current.str("runtime_version_id") != initialRuntime {
		t.Fatal("rejected recovery runtime changed the instance image")
	}
	protected()
	expect(t, act("rebuild", map[string]any{"snapshot_id": "snp_different"}), http.StatusConflict, "INVALID_STATE")
	for _, action := range []string{"retry", "snapshot"} {
		expect(t, act(action, nil), http.StatusConflict, "INVALID_STATE")
	}
	// RLS remains effective even if the query uses another tenant's ID explicitly.
	err := db.WithScope(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries) error {
		_, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: w.tenantA, InstanceID: id})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("cross-tenant recovery visible: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	err = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO instance_recoveries (tenant_id, project_id, instance_id, snapshot_id) VALUES ($1,$2,$3,$4)", w.tenantA, w.p1, id, source)
		return err
	})
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != "42501" {
		t.Fatalf("cross-tenant recovery write was not denied by RLS: %v", err)
	}
	// The database also prevents deleting the record underneath an unfinished recovery.
	err = db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		return q.DeleteSnapshot(ctx, sqlc.DeleteSnapshotParams{TenantID: w.tenantA, ID: source})
	})
	if !errors.As(err, &pgerr) || pgerr.Code != "23503" {
		t.Fatalf("recovery source was not protected by a foreign key: %v", err)
	}

	// Poisoning snapshot creation exposes any regression that takes a snapshot of
	// the partial target. Every retry uses a fresh operation/idempotency context.
	f.rt.snapshotFails.Store(true)
	for range 3 {
		r = act("rebuild", nil)
		expect(t, r, http.StatusAccepted, "")
		if opOf(r)["snapshot_id"] != nil || opOf(r)["restore_snapshot_id"] != source {
			t.Fatalf("retry replaced its source: %v", opOf(r))
		}
		waitOp(opOf(r)["id"].(string), "failed")
		lp.waitState(t, id, "failed")
		protected()
	}
	// An unrecognised success response cannot release the recovery source either.
	f.rt.restoreFails.Store(false)
	f.rt.restoreUnknown.Store(true)
	r = act("rebuild", nil)
	expect(t, r, http.StatusAccepted, "")
	waitOp(opOf(r)["id"].(string), "failed")
	protected()

	f.rt.restoreUnknown.Store(false)
	// An old Runtime can still run normally, but cannot safely restore retained volumes.
	f.rt.legacyRestoreCapability.Store(true)
	restoreCount := func() int {
		count := 0
		for _, event := range f.rt.eventSnapshot() {
			if event == "restore" {
				count++
			}
		}
		return count
	}
	beforeLegacy := restoreCount()
	r = act("rebuild", nil)
	expect(t, r, http.StatusAccepted, "")
	waitOp(opOf(r)["id"].(string), "failed")
	protected()
	if restoreCount() != beforeLegacy {
		t.Fatal("legacy runtime was allowed to overwrite the recovery target")
	}
	f.rt.legacyRestoreCapability.Store(false)

	// An already accepted old job reporting success without staged completion must
	// also leave its source pinned, even when the current status advertises support.
	f.rt.legacyRestoreCompletion.Store(true)
	r = act("rebuild", nil)
	expect(t, r, http.StatusAccepted, "")
	waitOp(opOf(r)["id"].(string), "failed")
	protected()
	f.rt.legacyRestoreCompletion.Store(false)
	// Recovery can select a newly published image without replacing the pinned data source.
	newImage := fakeDigestImage()
	newRuntime := useDefaultRuntime(t, c, w.super, newImage)
	// Simulate an upgrade queued before recovery failed. The explicit recovery
	// runtime must replace it atomically, including across controller retries.
	err = db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		_, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
			TenantID: w.tenantA, ID: id, RuntimeVersionID: pgtype.Text{String: initialRuntime, Valid: true},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	r = act("rebuild", map[string]any{"runtime_version_id": newRuntime})
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["runtime_version_id"] != newRuntime || instOf(r)["pending_runtime_version_id"] != nil ||
		opOf(r)["restore_snapshot_id"] != source || opOf(r)["snapshot_id"] != nil {
		t.Fatalf("runtime upgrade changed the recovery source or kept the old image: %v", r.body)
	}
	waitOp(opOf(r)["id"].(string), "succeeded")
	lp.waitState(t, id, "running")
	f.mu.Lock()
	ensuredImage := f.lastEnsure.GetImage()
	f.mu.Unlock()
	if ensuredImage != newImage {
		t.Fatalf("provider ensured image %s, want %s", ensuredImage, newImage)
	}
	current = c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberA), h)
	expect(t, current, http.StatusOK, "")
	if current.str("runtime_version_id") != newRuntime || current.body["pending_runtime_version_id"] != nil {
		t.Fatalf("queued upgrade overrode the explicit recovery runtime: %v", current.body)
	}
	events := f.rt.eventSnapshot()
	if count := len(slices.DeleteFunc(slices.Clone(events), func(event string) bool { return event != "snapshot" })); count != 1 {
		t.Fatalf("partial data was snapshotted: %v", events)
	}
	err = db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		_, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: w.tenantA, InstanceID: id})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("completed recovery still pinned: %v", err)
		}
		pinned, err := q.SnapshotRecoveryReferenced(ctx, sqlc.SnapshotRecoveryReferencedParams{TenantID: w.tenantA, InstanceID: id, SnapshotID: pgtype.Text{String: source, Valid: true}})
		if pinned {
			t.Fatal("source remains marked as restoring after verified success")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A legacy retry may already be uploading partial target data when an upgrade
// restores the original recovery pin. The mismatch must finish as failed so the
// owner can retry from that source, instead of leaving the operation running.
func TestLegacyRebuildSnapshotConflictFinishesFailed(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk", Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: time.Hour}
	})
	c, w := lp.c, lp.w
	ctx := context.Background()
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy-recovery-conflict", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	r = c.do(http.MethodPost, "/instances/"+id+":snapshot", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	source, snapshotOp := opOf(r)["snapshot_id"].(string), opOf(r)["id"].(string)
	eventually(t, "original snapshot completes", func() bool {
		return c.do(http.MethodGet, "/operations/"+snapshotOp, nil, bearer(w.memberA), h).str("status") == "succeeded"
	})
	lp.waitState(t, id, "running")
	partial, legacyOp := ids.New(ids.Snapshot), ids.New(ids.Operation)
	err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: w.tenantA, ID: id})
		if err != nil {
			return err
		}
		if _, err := q.PinInstanceRecovery(ctx, sqlc.PinInstanceRecoveryParams{TenantID: w.tenantA, InstanceID: id, SnapshotID: source}); err != nil {
			return err
		}
		if _, err := q.CreateOperation(ctx, sqlc.CreateOperationParams{ID: legacyOp, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: id, Type: lifecycle.OpRebuild, Status: lifecycle.OpStatusRunning, Phase: "await_snapshot", ActorType: "system"}); err != nil {
			return err
		}
		if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{ID: partial, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: id, OwnerID: inst.OwnerID, Type: "pre_rebuild", OperationID: pgtype.Text{String: legacyOp, Valid: true}}); err != nil {
			return err
		}
		if _, err := q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{TenantID: w.tenantA, ID: legacyOp, SnapshotID: pgtype.Text{String: partial, Valid: true}, ResumeState: "failed"}); err != nil {
			return err
		}
		_, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: w.tenantA, ID: id, State: "rebuilding"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f.rt.mu.Lock()
	f.rt.jobs["snapshot"] = partial
	f.rt.mu.Unlock()
	deletes := f.count(f.deletes, id)
	if err := lp.built.Lifecycle.Controller.Advance(ctx, w.tenantA, legacyOp); err != nil {
		t.Fatalf("business conflict was returned for queue retry: %v", err)
	}
	err = db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: w.tenantA, ID: legacyOp})
		if err != nil {
			return err
		}
		if op.Status != lifecycle.OpStatusFailed || op.ErrorCode != lifecycle.ReasonSnapshotFailed {
			t.Fatalf("conflicting legacy operation not terminal: %+v", op)
		}
		recovery, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: w.tenantA, InstanceID: id})
		if err != nil {
			return err
		}
		if recovery.SnapshotID.String != source {
			t.Fatalf("original recovery source was replaced: %+v", recovery)
		}
		for _, snap := range []struct{ id, status string }{{source, "available"}, {partial, "failed"}} {
			got, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: w.tenantA, ID: snap.id})
			if err != nil {
				return err
			}
			if got.Status != snap.status {
				t.Fatalf("snapshot %s status %s, want %s", snap.id, got.Status, snap.status)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	lp.waitState(t, id, "failed")
	if f.count(f.deletes, id) != deletes {
		t.Fatal("conflicting legacy operation deleted the instance")
	}

	// A control-plane upgrade can also resume directly at await_restore, without
	// ever calling the new startRestore capability check for this old job.
	legacyRestore := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateOperation(ctx, sqlc.CreateOperationParams{ID: legacyRestore, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: id, Type: lifecycle.OpRebuild, Status: lifecycle.OpStatusRunning, Phase: "await_restore", ActorType: "system"}); err != nil {
			return err
		}
		if _, err := q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{TenantID: w.tenantA, ID: legacyRestore, RestoreSnapshotID: pgtype.Text{String: source, Valid: true}, ResumeState: "failed"}); err != nil {
			return err
		}
		_, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: w.tenantA, ID: id, State: "rebuilding"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.rt.legacyRestoreCapability.Store(true)
	f.rt.legacyRestoreCompletion.Store(true)
	f.rt.mu.Lock()
	f.rt.jobs["restore"] = source
	f.rt.mu.Unlock()
	if err := lp.built.Lifecycle.Controller.Advance(ctx, w.tenantA, legacyRestore); err != nil {
		t.Fatal(err)
	}
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: w.tenantA, ID: legacyRestore})
		if err != nil {
			return err
		}
		if op.Status != lifecycle.OpStatusFailed || op.ErrorCode != lifecycle.ReasonRestoreFailed {
			t.Fatalf("old in-flight restore success accepted: %+v", op)
		}
		pin, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: w.tenantA, InstanceID: id})
		if err == nil && pin.SnapshotID.String != source {
			t.Fatal("old restore replaced recovery source")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
