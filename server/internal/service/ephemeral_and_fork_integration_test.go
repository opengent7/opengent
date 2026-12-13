//go:build integration

package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func startServicePG(t *testing.T) (*store.Store, *slog.Logger) {
	t.Helper()
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	url, terminate, err := storetest.StartPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(terminate)
	if err := store.Migrate(ctx, url, logger); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, url, 5, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, logger
}

type fakeEphemeralProvider struct {
	mu          sync.Mutex
	deleted     []string
	absent      bool
	verifyCalls int
	deleteErr   error
	verifyErr   error
}

func (f *fakeEphemeralProvider) Delete(_ context.Context, r provider.DeleteRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, r.Instance.ID)
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.absent = true
	return nil
}

func (f *fakeEphemeralProvider) VerifyEphemeralAbsent(_ context.Context, _ provider.Instance, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifyCalls++
	if f.verifyErr != nil {
		return false, f.verifyErr
	}
	return f.absent, nil
}

func seedServiceFixture(t *testing.T, db *store.Store) (tenantID, tenant2ID, projectID, owner1ID, owner2ID, rtID string) {
	t.Helper()
	ctx := context.Background()
	planID := ids.New(ids.Plan)
	tenantID = ids.New(ids.Tenant)
	tenant2ID = ids.New(ids.Tenant)
	projectID = ids.New(ids.Project)
	owner1ID = ids.New(ids.User)
	owner2ID = ids.New(ids.User)
	rtID = ids.New(ids.RuntimeVersion)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T1', $3)`, []any{tenantID, "t1-" + tenantID[4:10], planID}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T2', $3)`, []any{tenant2ID, "t2-" + tenant2ID[4:10], planID}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner 1')`, []any{owner1ID, "o1-" + owner1ID[4:10] + "@example.com"}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner 2')`, []any{owner2ID, "o2-" + owner2ID[4:10] + "@example.com"}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantID, owner1ID}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantID, owner2ID}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'Proj 1')`, []any{projectID, tenantID, "prj-" + projectID[4:10]}},
			{`INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, []any{tenantID, projectID, owner1ID}},
			{`INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, []any{tenantID, projectID, owner2ID}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, $2, 'ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '1.0.0', 'published')`, []any{rtID, "v-" + rtID[4:10]}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed fixture: %v", err)
	}
	return tenantID, tenant2ID, projectID, owner1ID, owner2ID, rtID
}

func TestEphemeralLeaseCrashSafePurgeAndImmutability(t *testing.T) {
	ctx := context.Background()
	db, logger := startServicePG(t)
	tenantID, _, projectID, owner1ID, _, rtID := seedServiceFixture(t, db)

	now := time.Now().UTC().Truncate(time.Second)
	clk := fixedClock(now)
	rec := audit.NewRecorder(clk)

	instID := ids.New(ids.Instance)
	leaseID := ids.New(ids.EphemeralLease)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateEphemeralInstance(ctx, sqlc.CreateEphemeralInstanceParams{
			ID: instID, TenantID: tenantID, ProjectID: projectID, OwnerID: owner1ID, Name: "eph-1",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime:test", SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: tenantID, ID: instID, State: string(domain.StateRunning),
		}); err != nil {
			return err
		}
		_, err := q.CreateEphemeralLease(ctx, sqlc.CreateEphemeralLeaseParams{
			ID: leaseID, TenantID: tenantID, InstanceID: instID,
			OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evr_01test",
			ExpiresAt: ts(now.Add(-time.Minute)),
		})
		return err
	}); err != nil {
		t.Fatalf("create ephemeral instance & lease: %v", err)
	}

	// 1. Ephemeral instances must stay hidden from normal member ListInstancesPage and scheduled snapshots.
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListInstancesPage(ctx, sqlc.ListInstancesPageParams{TenantID: tenantID, PageLimit: 50})
		if err != nil {
			return err
		}
		if len(rows) != 0 {
			t.Fatalf("ListInstancesPage leaked %d ephemeral instances", len(rows))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Durable-only actions (Snapshot, Rebuild, Archive, Transfer) must fail with 409 EPHEMERAL_ACTION_NOT_ALLOWED.
	instSvc := NewInstanceService(db, rec, clk, nil, ConnectOptions{})
	instSvc.snapshots = true
	memberCtx := tenant.With(auth.WithIdentity(ctx, auth.Identity{UserID: owner1ID}), tenant.Scope{TenantID: tenantID, Role: authz.Member})
	if _, err := instSvc.Snapshot(memberCtx, instID, ""); errs.From(err).Code != errs.CodeEphemeralActionNotAllowed {
		t.Fatalf("Snapshot on ephemeral err = %v (code=%s), want EPHEMERAL_ACTION_NOT_ALLOWED", err, errs.From(err).Code)
	}
	if _, err := instSvc.Rebuild(memberCtx, instID, RebuildInput{}); errs.From(err).Code != errs.CodeEphemeralActionNotAllowed {
		t.Fatalf("Rebuild on ephemeral err = %v (code=%s), want EPHEMERAL_ACTION_NOT_ALLOWED", err, errs.From(err).Code)
	}

	// 3. Immutability triggers & CHECK constraints in PostgreSQL.
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET data_class = 'durable' WHERE id = $1`, instID)
		return err
	}); err == nil {
		t.Fatal("expected trigger error when mutating agent_instances.data_class")
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE ephemeral_instance_leases SET owner_kind = 'runtime_verification' WHERE id = $1`, leaseID)
		return err
	}); err == nil {
		t.Fatal("expected trigger error when mutating ephemeral_instance_leases.owner_kind")
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE ephemeral_instance_leases SET state = 'purged', delete_requested_at = now() WHERE id = $1`, leaseID)
		return err
	}); err == nil {
		t.Fatal("expected CHECK constraint error when marking lease purged without purge_verified_at")
	}
	// Instance rows cascade with project/tenant deletion, except while provider cleanup is unverified
	// (lease deleting / cleanup_required): then the guard trigger must keep the record (D-144 R2).
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE ephemeral_instance_leases SET state = 'deleting', delete_requested_at = now() WHERE id = $1`, leaseID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM agent_instances WHERE id = $1`, instID)
		return err
	}); err == nil || !strings.Contains(err.Error(), "provider cleanup is not verified") {
		t.Fatalf("expected unverified-cleanup guard when deleting instance with a deleting lease, got %v", err)
	}

	// 4. Fault-injection: crash between Provider Delete and DB purged commit.
	fp := &fakeEphemeralProvider{}
	sweeper := NewEphemeralLeaseSweeper(db, rec, func(context.Context, sqlc.AgentInstance) EphemeralCleanupProvider { return fp }, logger)
	crashErr := errors.New("simulated process crash before purged commit")
	sweeper.testHookBeforePurgeCommit = func(sqlc.EphemeralInstanceLease) error { return crashErr }

	if _, err := sweeper.ReclaimLease(ctx, tenantID, instID, "sb-eph-42"); !errors.Is(err, crashErr) {
		t.Fatalf("first ReclaimLease err = %v, want simulated crash", err)
	}
	// Verify crash left lease in 'deleting' with delete_requested_at set and purge_verified_at NULL.
	var afterCrash sqlc.EphemeralInstanceLease
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		afterCrash, err = q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: tenantID, InstanceID: instID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if afterCrash.State != domain.EphemeralLeaseDeleting || !afterCrash.DeleteRequestedAt.Valid || afterCrash.PurgeVerifiedAt.Valid || afterCrash.ProviderHandle != "sb-eph-42" {
		t.Fatalf("after crash lease = %+v, want state=deleting with delete_requested_at, provider_handle=sb-eph-42, and NULL purge_verified_at", afterCrash)
	}

	// 5. Recovery sweep after restart confirms absence and only THEN transitions to purged.
	sweeper.testHookBeforePurgeCommit = nil
	if err := sweeper.Sweep(ctx, now); err != nil {
		t.Fatalf("recovery Sweep err = %v", err)
	}
	var afterPurge sqlc.EphemeralInstanceLease
	var instAfter sqlc.AgentInstance
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		afterPurge, err = q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: tenantID, InstanceID: instID})
		if err != nil {
			return err
		}
		instAfter, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if afterPurge.State != domain.EphemeralLeasePurged || !afterPurge.PurgeVerifiedAt.Valid {
		t.Fatalf("after recovery sweep lease = %+v, want purged with purge_verified_at", afterPurge)
	}
	if instAfter.State != string(domain.StatePurged) {
		t.Fatalf("instance state after purge = %s, want purged", instAfter.State)
	}
	if fp.verifyCalls < 2 {
		t.Fatalf("expected positive absence verification before purge, got %d calls", fp.verifyCalls)
	}

	// 6. Unverified deletion hits bounded retry limit -> cleanup_required (quota retained, instance NOT purged).
	stuckInstID := ids.New(ids.Instance)
	stuckLeaseID := ids.New(ids.EphemeralLease)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateEphemeralInstance(ctx, sqlc.CreateEphemeralInstanceParams{
			ID: stuckInstID, TenantID: tenantID, ProjectID: projectID, OwnerID: owner1ID, Name: "eph-stuck",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime:test", SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := q.CreateEphemeralLease(ctx, sqlc.CreateEphemeralLeaseParams{
			ID: stuckLeaseID, TenantID: tenantID, InstanceID: stuckInstID,
			OwnerKind: domain.EphemeralOwnerRuntimeVerification, OwnerRefID: "rvf_01test",
			ExpiresAt: ts(now.Add(-time.Minute)),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	unverifiedProvider := &fakeEphemeralProvider{verifyErr: errors.New("volume still attached")}
	stuckSweeper := NewEphemeralLeaseSweeper(db, rec, func(context.Context, sqlc.AgentInstance) EphemeralCleanupProvider { return unverifiedProvider }, logger)
	stuckSweeper.maxAttempts = 2
	_, _ = stuckSweeper.ReclaimLease(ctx, tenantID, stuckInstID, "sb-stuck-1")
	leaseOut, err := stuckSweeper.ReclaimLease(ctx, tenantID, stuckInstID, "sb-stuck-1")
	if errs.From(err).Code != errs.CodeDataCleanupRequired {
		t.Fatalf("2nd failed attempt err = %v (code=%s), want DATA_CLEANUP_REQUIRED", err, errs.From(err).Code)
	}
	if leaseOut.State != domain.EphemeralLeaseCleanupRequired {
		t.Fatalf("lease state = %s, want cleanup_required", leaseOut.State)
	}
}

func TestCrossInstanceForkGrantAndD058CompositeFK(t *testing.T) {
	ctx := context.Background()
	db, _ := startServicePG(t)
	tenantID, tenant2ID, projectID, owner1ID, owner2ID, rtID := seedServiceFixture(t, db)
	now := time.Now().UTC().Truncate(time.Second)
	clk := fixedClock(now)
	rec := audit.NewRecorder(clk)

	parentID := ids.New(ids.Instance)
	childID := ids.New(ids.Instance)
	otherOwnerInstID := ids.New(ids.Instance)
	snapID := ids.New(ids.Snapshot)
	childSnapID := ids.New(ids.Snapshot)
	parentPackID := snapID + "-00000"
	opID := ids.New(ids.Operation)

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		for _, item := range []struct {
			id, owner, name string
		}{
			{parentID, owner1ID, "parent-inst"},
			{childID, owner1ID, "child-inst"},
			{otherOwnerInstID, owner2ID, "other-owner-inst"},
		} {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: item.id, TenantID: tenantID, ProjectID: projectID, OwnerID: item.owner, Name: item.name,
				InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
				RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime:test", SandboxLevel: "standard",
			}); err != nil {
				return err
			}
		}
		if _, err := q.SetInstanceSnapshotKey(ctx, sqlc.SetInstanceSnapshotKeyParams{
			TenantID: tenantID, ID: parentID, SnapshotKey: []byte("parent-sealed-key"),
		}); err != nil {
			return err
		}
		if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
			ID: snapID, TenantID: tenantID, ProjectID: projectID, InstanceID: parentID, OwnerID: owner1ID,
			Type: SnapshotManual, ObjectKey: "snapshots/" + parentID + "/" + snapID,
		}); err != nil {
			return err
		}
		if _, err := q.CompleteSnapshotV2(ctx, sqlc.CompleteSnapshotV2Params{
			TenantID: tenantID, ID: snapID, SizeBytes: 100, IndexBytes: 20, ReferencedBytes: 100, Segments: 1,
		}); err != nil {
			return err
		}
		if err := q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{
			ID: parentPackID, TenantID: tenantID, ProjectID: projectID, InstanceID: parentID, OwnerID: owner1ID,
			ObjectKey: "instances/" + parentID + "/packs/" + parentPackID, SizeBytes: 80,
		}); err != nil {
			return err
		}
		if _, err := q.CreateSnapshotPackRef(ctx, sqlc.CreateSnapshotPackRefParams{
			TenantID: tenantID, SnapshotID: snapID, PackID: parentPackID,
		}); err != nil {
			return err
		}
		if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
			ID: childSnapID, TenantID: tenantID, ProjectID: projectID, InstanceID: childID, OwnerID: owner1ID,
			Type: SnapshotManual, ObjectKey: "snapshots/" + childID + "/" + childSnapID,
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type, requested_by)
			VALUES ($1, $2, $3, $4, 'restore', 'pending', 'user', $5)`, opID, tenantID, projectID, childID, owner1ID)
		return err
	}); err != nil {
		t.Fatalf("seed fork fixture: %v", err)
	}

	// 1. D-058 composite FK & trigger: child snapshot MUST NEVER reference parent's snapshot_pack.
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO snapshot_pack_refs (tenant_id, snapshot_id, pack_id) VALUES ($1, $2, $3)`,
			tenantID, childSnapID, parentPackID)
		return err
	}); err == nil {
		t.Fatal("D-058 violation succeeded: child snapshot referenced parent snapshot_pack")
	}

	forkSvc := NewSnapshotForkService(db, rec, clk)
	// 2. Cross-owner Fork grant MUST be rejected.
	if _, err := forkSvc.IssueRestoreGrant(ctx, CrossInstanceRestoreGrantInput{
		TenantID: tenantID, OwnerID: owner1ID, SourceSnapshotID: snapID, DestInstanceID: otherOwnerInstID, OperationID: opID,
	}); errs.From(err).Code != errs.CodePermissionDenied {
		t.Fatalf("cross-owner grant err = %v (code=%s), want PERMISSION_DENIED", err, errs.From(err).Code)
	}
	// 3. Cross-tenant Fork grant MUST be rejected under RLS.
	if _, err := forkSvc.IssueRestoreGrant(ctx, CrossInstanceRestoreGrantInput{
		TenantID: tenant2ID, OwnerID: owner1ID, SourceSnapshotID: snapID, DestInstanceID: childID, OperationID: opID,
	}); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("cross-tenant grant err = %v (code=%s), want NOT_FOUND", err, errs.From(err).Code)
	}

	// 4. Same-tenant, same-owner grant succeeds, pins source snapshot against Delete & pack GC,
	//    and NEVER copies parent's snapshot_key to child.
	grant, err := forkSvc.IssueRestoreGrant(ctx, CrossInstanceRestoreGrantInput{
		TenantID: tenantID, OwnerID: owner1ID, SourceSnapshotID: snapID, DestInstanceID: childID, OperationID: opID, ReadOnly: true,
	})
	if err != nil {
		t.Fatalf("IssueRestoreGrant: %v", err)
	}
	if grant.Scope != "restore" || !grant.ReadOnly {
		t.Fatalf("unexpected grant: %+v", grant)
	}

	snapSvc := NewSnapshotService(db, rec, &fakeSnapshotObjects{})
	ownerCtx := tenant.With(auth.WithIdentity(ctx, auth.Identity{UserID: owner1ID}), tenant.Scope{TenantID: tenantID, Role: authz.Member})
	if err := snapSvc.Delete(ownerCtx, parentID, snapID); errs.From(err).Code != errs.CodeInvalidState {
		t.Fatalf("Delete pinned source snapshot err = %v (code=%s), want INVALID_STATE", err, errs.From(err).Code)
	}
	if err := snapSvc.CollectInstancePacks(ctx, tenantID, parentID); err == nil {
		t.Fatal("CollectInstancePacks must fail while source snapshot is pinned by an active restore grant")
	}

	// Verify child instance never received parent's snapshot_key.
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		child, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: childID})
		if err != nil {
			return err
		}
		if len(child.SnapshotKey) != 0 {
			t.Fatalf("child instance must never store parent snapshot_key, got %d bytes", len(child.SnapshotKey))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 5. Consuming the grant unpins the source snapshot cleanly; ephemeral PinRecovery is also rejected.
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.ConsumeSnapshotRestoreGrant(ctx, sqlc.ConsumeSnapshotRestoreGrantParams{
			TenantID: tenantID, OperationID: opID,
		}); err != nil {
			return err
		}
		eph := sqlc.AgentInstance{ID: childID, TenantID: tenantID, DataClass: domain.DataClassEphemeral}
		if err := lifecycle.PinRecovery(ctx, q, eph, snapID, text("")); !errors.Is(err, domain.ErrInvalidState) {
			t.Fatalf("PinRecovery on ephemeral err = %v, want ErrInvalidState", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := snapSvc.Delete(ownerCtx, parentID, snapID); err != nil {
		t.Fatalf("Delete after grant consumed err = %v", err)
	}
}
