//go:build integration

package lifecycle

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type pgBatchSeed struct {
	planID string
	tntID  string
	prjID  string
	usrID  string
	rtvID  string
	tgtID  string
	nodID  string
}

func seedBatchSweepTenant(t *testing.T, db *store.Store) pgBatchSeed {
	t.Helper()
	ctx := t.Context()
	s := pgBatchSeed{
		planID: ids.New(ids.Plan),
		tntID:  ids.New(ids.Tenant),
		prjID:  ids.New(ids.Project),
		usrID:  ids.New(ids.User),
		rtvID:  ids.New(ids.RuntimeVersion),
		tgtID:  ids.New(ids.Target),
		nodID:  ids.New(ids.Node),
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Batch Plan')`, s.planID, "p-"+s.planID[len(s.planID)-12:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Batch Tenant', $3)`, s.tntID, "t-"+s.tntID[len(s.tntID)-12:], s.planID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'Batch User')`, s.usrID, "u-"+s.usrID[len(s.usrID)-12:]+"@example.com"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, $3, 'proj', $4)`, s.prjID, s.tntID, "pr-"+s.prjID[len(s.prjID)-12:], s.usrID); err != nil {
			return err
		}
		digest := sha256.Sum256([]byte(s.rtvID))
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, $2, $3, '1.0.0', 'published')`,
			s.rtvID, "1.0."+s.rtvID[len(s.rtvID)-12:], "img@sha256:"+hex.EncodeToString(digest[:])); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'docker-tgt', 'docker', 'tenant')`, s.tgtID, s.tntID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, durable_stop_ack, firewall_healthy, firewall_status) VALUES ($1, $2, $3, 'nod-batch', true, true, 'healthy')`, s.nodID, s.tntID, s.tgtID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func seedBatchInstance(t *testing.T, db *store.Store, s pgBatchSeed, name, state string, stateChangedAt time.Time) sqlc.AgentInstance {
	t.Helper()
	ctx := t.Context()
	instID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id,tenant_id,project_id,owner_id,name,state,desired_state,state_changed_at,target_id,node_id,runtime_version_id,instance_class,cpu_millis,memory_bytes,disk_bytes,image,data_class)
			VALUES ($1,$2,$3,$4,$5,$6,'stopped',$7,$8,$9,$10,'standard-2c4g',2000,4294967296,10737418240,'image','durable')`,
			instID, s.tntID, s.prjID, s.usrID, name, state, stateChangedAt, s.tgtID, s.nodID, s.rtvID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var inst sqlc.AgentInstance
	if err := db.WithScope(ctx, store.Scope{TenantID: s.tntID}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: s.tntID, ID: instID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return inst
}

func TestCompleteSnapshotV2PackRefsBatchPG(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, _ := startQueueDB(t)
	s := seedBatchSweepTenant(t, db)
	other := seedBatchSweepTenant(t, db)
	now := time.Now().UTC()

	instA := seedBatchInstance(t, db, s, "inst-a", "stopped", now)
	instB := seedBatchInstance(t, db, s, "inst-b", "stopped", now)

	snapID := ids.New(ids.Snapshot)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: s.tntID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
			ID:               snapID,
			TenantID:         s.tntID,
			ProjectID:        s.prjID,
			InstanceID:       instA.ID,
			OwnerID:          s.usrID,
			Type:             "manual",
			ObjectKey:        "tenants/" + s.tntID + "/snapshots/" + snapID,
			RuntimeVersionID: pgtype.Text{String: s.rtvID, Valid: true},
			CreatedBy:        pgtype.Text{String: s.usrID, Valid: true},
		}); err != nil {
			return err
		}
		if err := q.SetSnapshotFormat(ctx, sqlc.SetSnapshotFormatParams{TenantID: s.tntID, ID: snapID, FormatVersion: snapshot.FormatV2}); err != nil {
			return err
		}
		_, err := q.StartSnapshotUpload(ctx, sqlc.StartSnapshotUploadParams{TenantID: s.tntID, ID: snapID})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var snap sqlc.Snapshot
	if err := db.WithScope(ctx, store.Scope{TenantID: s.tntID}, func(q *sqlc.Queries) error {
		var err error
		snap, err = q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: s.tntID, ID: snapID})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	const totalPacks = 620
	newPacks, refs, expectedRefBytes := makeNewPacksFixture(snapID, totalPacks)
	reversedWithDups := make([]string, 0, totalPacks+2)
	for i := len(refs) - 1; i >= 0; i-- {
		reversedWithDups = append(reversedWithDups, refs[i])
	}
	reversedWithDups = append(reversedWithDups, refs[0], refs[totalPacks-1])

	const indexBytes = int64(8192)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: s.tntID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return completeSnapshotV2(ctx, q, instA, snap, runtimeagent.JobStatus{
			NewPacks:   newPacks,
			Packs:      reversedWithDups,
			IndexBytes: indexBytes,
		})
	}); err != nil {
		t.Fatalf("completeSnapshotV2 620 packs: %v", err)
	}

	var (
		refCount     int
		sameInstRefs int
		doneSnap     sqlc.Snapshot
	)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: s.tntID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var err error
		doneSnap, err = q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: s.tntID, ID: snapID})
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE instance_id = $2) FROM snapshot_pack_refs WHERE tenant_id = $1 AND snapshot_id = $3`,
			s.tntID, instA.ID, snapID).Scan(&refCount, &sameInstRefs); err != nil {
			return err
		}
		n, err := q.CreateSnapshotPackRefsBatch(ctx, sqlc.CreateSnapshotPackRefsBatchParams{
			SnapshotID: snapID, TenantID: s.tntID, PackIds: refs[:10],
		})
		if err != nil {
			return fmt.Errorf("idempotent CreateSnapshotPackRefsBatch: %w", err)
		}
		if n != 10 {
			return fmt.Errorf("idempotent rows affected = %d, want 10", n)
		}
		otherPack := "snp_other-00000"
		if err := q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{
			ID: otherPack, TenantID: s.tntID, ProjectID: s.prjID, InstanceID: instB.ID, OwnerID: s.usrID,
			ObjectKey: "tenants/" + s.tntID + "/instances/" + instB.ID + "/packs/" + otherPack, SizeBytes: 512,
		}); err != nil {
			return err
		}
		nCross, err := q.CreateSnapshotPackRefsBatch(ctx, sqlc.CreateSnapshotPackRefsBatchParams{
			SnapshotID: snapID, TenantID: s.tntID, PackIds: []string{refs[0], otherPack},
		})
		if err != nil {
			return err
		}
		if nCross != 1 {
			return fmt.Errorf("cross-instance rows affected = %d, want 1", nCross)
		}
		delPack := "snp_del-00000"
		if err := q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{
			ID: delPack, TenantID: s.tntID, ProjectID: s.prjID, InstanceID: instA.ID, OwnerID: s.usrID,
			ObjectKey: "tenants/" + s.tntID + "/instances/" + instA.ID + "/packs/" + delPack, SizeBytes: 512,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE snapshot_packs SET deleting = true WHERE tenant_id = $1 AND id = $2`, s.tntID, delPack); err != nil {
			return err
		}
		nDel, err := q.CreateSnapshotPackRefsBatch(ctx, sqlc.CreateSnapshotPackRefsBatchParams{
			SnapshotID: snapID, TenantID: s.tntID, PackIds: []string{refs[0], delPack},
		})
		if err != nil {
			return err
		}
		if nDel != 1 {
			return fmt.Errorf("deleting pack rows affected = %d, want 1", nDel)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if refCount != totalPacks || sameInstRefs != totalPacks {
		t.Fatalf("refCount=%d sameInstRefs=%d, want %d/%d", refCount, sameInstRefs, totalPacks, totalPacks)
	}
	if doneSnap.Status != "available" || doneSnap.ReferencedBytes != expectedRefBytes+indexBytes {
		t.Fatalf("doneSnap status=%q refBytes=%d, want available/%d", doneSnap.Status, doneSnap.ReferencedBytes, expectedRefBytes+indexBytes)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: other.tntID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		n, err := q.CreateSnapshotPackRefsBatch(ctx, sqlc.CreateSnapshotPackRefsBatchParams{
			SnapshotID: snapID, TenantID: s.tntID, PackIds: refs[:5],
		})
		if err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("cross-tenant RLS allowed %d rows", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSweepFailedSnapshotCleanupsPG(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, logger := startQueueDB(t)
	s := seedBatchSweepTenant(t, db)
	now := time.Now().UTC()

	inst1 := seedBatchInstance(t, db, s, "q-inst-1", "stopped", now)
	inst2 := seedBatchInstance(t, db, s, "q-inst-2", "stopped", now)
	inst3 := seedBatchInstance(t, db, s, "q-inst-3", "stopped", now)

	snpQ1 := ids.New(ids.Snapshot)
	snpQ2 := ids.New(ids.Snapshot)
	snpWait := ids.New(ids.Snapshot)
	snpPin := ids.New(ids.Snapshot)
	snpDel1 := ids.New(ids.Snapshot)
	snpDel2 := ids.New(ids.Snapshot)
	snpDel3 := ids.New(ids.Snapshot)
	snpGrant := ids.New(ids.Snapshot)

	packsDir1, _ := packsPrefix(s.tntID, inst1.ID)
	packsDir2, _ := packsPrefix(s.tntID, inst2.ID)
	prefQ1 := "tenants/" + s.tntID + "/snapshots/" + snpQ1
	prefQ2 := "tenants/" + s.tntID + "/snapshots/" + snpQ2
	objStore := &memS3SnapshotStorage{
		objects: map[string]bool{
			prefQ1 + "/index":                  true,
			packsDir1 + "/" + snpQ1 + "-00001": true,
			packsDir1 + "/" + snpQ1 + "-00002": true,
			prefQ2 + "/index":                  true,
			packsDir2 + "/" + snpQ2 + "-00001": true,
		},
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		insertSnap := func(id, instID, status, objKey, presign string, format int, cleanupPending, delAfter bool, quiescedAt, maxExp *time.Time) error {
			_, err := tx.Exec(ctx, `INSERT INTO snapshots
				(id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, format_version,
				 presign_state, max_upload_url_expires_at, object_cleanup_pending, delete_after_cleanup, upload_quiesced_at,
				 runtime_version_id, created_by, updated_at)
				VALUES ($1,$2,$3,$4,$5,'manual',$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
				id, s.tntID, s.prjID, instID, s.usrID, status, objKey, format,
				presign, maxExp, cleanupPending, delAfter, quiescedAt, s.rtvID, s.usrID, now.Add(-4*time.Hour))
			return err
		}
		future := now.Add(time.Hour)
		past := now.Add(-10 * time.Minute)
		if err := insertSnap(snpQ1, inst1.ID, "failed", prefQ1, "never_presigned", 2, true, false, nil, nil); err != nil {
			return err
		}
		if err := insertSnap(snpQ2, inst2.ID, "failed", prefQ2, "never_presigned", 2, true, false, nil, nil); err != nil {
			return err
		}
		if err := insertSnap(snpWait, inst1.ID, "failed", "tenants/"+s.tntID+"/snapshots/"+snpWait, "presigned", 2, true, false, nil, &future); err != nil {
			return err
		}
		if err := q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{
			ID: snpQ1 + "-00001", TenantID: s.tntID, ProjectID: s.prjID, InstanceID: inst1.ID, OwnerID: s.usrID,
			ObjectKey: packsDir1 + "/" + snpQ1 + "-00001", SizeBytes: 1024,
		}); err != nil {
			return err
		}

		for _, id := range []string{snpPin, snpDel1, snpDel2} {
			if err := insertSnap(id, inst1.ID, "failed", "", "never_presigned", 2, false, true, &past, nil); err != nil {
				return err
			}
		}
		for _, id := range []string{snpDel3, snpGrant} {
			if err := insertSnap(id, inst2.ID, "failed", "", "never_presigned", 2, false, true, &past, nil); err != nil {
				return err
			}
		}

		opPin := ids.New(ids.Operation)
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
			VALUES ($1,$2,$3,$4,'create','running','ensure','user')`, opPin, s.tntID, s.prjID, inst1.ID); err != nil {
			return err
		}
		intentID := ids.New(ids.Operation)
		if _, err := tx.Exec(ctx, `INSERT INTO sandbox_creation_intents
			(id, tenant_id, original_project_id, project_id, instance_id, operation_id, target_id,
			 attempt_seq, data_class, data_generation, state, create_outcome_state,
			 destination_fingerprint, copy_proof_pin_snapshot_id, fence_seq)
			VALUES ($1,$2,$3,$4,$5,$6,$7,1,'durable',0,'reserved','dispatched_unknown','fp-test',$8,1)`,
			intentID, s.tntID, s.prjID, s.prjID, inst1.ID, opPin, s.tgtID, snpPin); err != nil {
			return err
		}

		opGrant := ids.New(ids.Operation)
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
			VALUES ($1,$2,$3,$4,'restore','running','restore','user')`, opGrant, s.tntID, s.prjID, inst3.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO snapshot_restore_grants
			(id, tenant_id, owner_id, source_snapshot_id, source_instance_id, dest_instance_id, operation_id, scope, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,'restore',$8)`,
			ids.New(ids.Operation), s.tntID, s.usrID, snpGrant, inst2.ID, inst3.ID, opGrant, now.Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	ctrl := NewController(Options{Store: db, Logger: logger, Snapshots: objStore})
	err := ctrl.SweepFailedSnapshotCleanups(ctx)
	if err == nil || !strings.Contains(err.Error(), "restore grant") {
		t.Fatalf("SweepFailedSnapshotCleanups err = %v, want isolated restore grant trigger error", err)
	}

	checkExists := func(id string) (exists bool, cleanupPending bool) {
		t.Helper()
		if qerr := db.WithScope(ctx, store.Scope{TenantID: s.tntID}, func(q *sqlc.Queries) error {
			snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: s.tntID, ID: id})
			if err != nil {
				if err == pgx.ErrNoRows {
					return nil
				}
				return err
			}
			exists = true
			cleanupPending = snap.ObjectCleanupPending
			return nil
		}); qerr != nil {
			t.Fatal(qerr)
		}
		return exists, cleanupPending
	}

	for _, id := range []string{snpQ1, snpQ2} {
		ex, pend := checkExists(id)
		if !ex || pend {
			t.Fatalf("quiesced snapshot %s: exists=%v pending=%v, want true/false", id, ex, pend)
		}
	}
	if ex, pend := checkExists(snpWait); !ex || !pend {
		t.Fatalf("non-quiesced snapshot %s: exists=%v pending=%v, want true/true", snpWait, ex, pend)
	}
	if ex, _ := checkExists(snpPin); !ex {
		t.Fatalf("copy-proof pinned snapshot %s must survive", snpPin)
	}
	for _, id := range []string{snpDel1, snpDel2, snpDel3} {
		if ex, _ := checkExists(id); ex {
			t.Fatalf("unpinned deferred snapshot %s must be deleted", id)
		}
	}
	if ex, _ := checkExists(snpGrant); !ex {
		t.Fatalf("restore-grant pinned snapshot %s must survive", snpGrant)
	}
	if !objStore.objects[packsDir1+"/"+snpQ1+"-00001"] {
		t.Fatal("registered pack must be preserved in object storage")
	}
	if objStore.objects[packsDir1+"/"+snpQ1+"-00002"] || objStore.objects[prefQ1+"/index"] || objStore.objects[prefQ2+"/index"] {
		t.Fatal("unregistered V2 objects must be deleted from object storage")
	}
}

func TestSweepStuckDeletingPrecheckPG(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, logger := startQueueDB(t)
	s := seedBatchSweepTenant(t, db)
	now := time.Now().UTC()

	ctrl := NewController(Options{Store: db, Logger: logger, Audit: audit.NewRecorder(clock.Real{})})
	q, _, err := NewQueue(db.Pool(), ctrl, 0, logger)
	if err != nil {
		t.Fatal(err)
	}
	ctrl.queue = q

	instLive := seedBatchInstance(t, db, s, "del-live", "deleting", now.Add(-2*time.Hour))
	instBackoff := seedBatchInstance(t, db, s, "del-backoff", "deleting", now.Add(-5*time.Second))
	instEligNoOp := seedBatchInstance(t, db, s, "del-elig-noop", "deleting", now.Add(-2*time.Hour))
	instEligDead := seedBatchInstance(t, db, s, "del-elig-dead", "deleting", now.Add(-2*time.Hour))

	opLive := ids.New(ids.Operation)
	opDead := ids.New(ids.Operation)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, updated_at)
			VALUES ($1,$2,$3,$4,'purge','running','purge_delete','system',$5)`, opLive, s.tntID, s.prjID, instLive.ID, now.Add(-2*time.Hour)); err != nil {
			return err
		}
		if err := q.EnqueueOperation(ctx, tx, s.tntID, opLive); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, updated_at)
			VALUES ($1,$2,$3,$4,'purge','running','purge_delete','system',$5)`, opDead, s.tntID, s.prjID, instEligDead.ID, now.Add(-2*time.Hour)); err != nil {
			return err
		}
		if err := q.EnqueueOperation(ctx, tx, s.tntID, opDead); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE river_job SET state = 'discarded', finalized_at = $1 WHERE kind = $2 AND args @> jsonb_build_object('operation_id', $3::text)`,
			now.Add(-2*time.Hour), OperationArgs{}.Kind(), opDead)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := ctrl.sweepStuckDeleting(ctx, now); err != nil {
		t.Fatalf("sweepStuckDeleting: %v", err)
	}

	var auditedIDs []string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: s.tntID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT resource_id FROM audit_logs WHERE tenant_id = $1 AND action = 'purgeInstance' ORDER BY resource_id`, s.tntID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rid string
			if err := rows.Scan(&rid); err != nil {
				return err
			}
			auditedIDs = append(auditedIDs, rid)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(auditedIDs) != 2 || !slices.Contains(auditedIDs, instEligNoOp.ID) || !slices.Contains(auditedIDs, instEligDead.ID) {
		t.Fatalf("audited purgeInstance IDs = %v, want [%s %s]", auditedIDs, instEligNoOp.ID, instEligDead.ID)
	}
	if slices.Contains(auditedIDs, instLive.ID) || slices.Contains(auditedIDs, instBackoff.ID) {
		t.Fatalf("non-eligible instances must not be retried/audited: %v", auditedIDs)
	}

	var liveReenqueued int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND state = 'available' AND args @> jsonb_build_object('operation_id', $2::text)`,
		OperationArgs{}.Kind(), opDead).Scan(&liveReenqueued); err != nil {
		t.Fatal(err)
	}
	if liveReenqueued != 1 {
		t.Fatalf("live reenqueued jobs for opDead = %d, want 1", liveReenqueued)
	}
}

func TestEnqueuePendingDrainHoldersBatchPG(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, logger := startQueueDB(t)
	s := seedBatchSweepTenant(t, db)
	now := time.Now().UTC()
	inst := seedBatchInstance(t, db, s, "drain-inst", "running", now)

	ctrl := NewController(Options{Store: db, Logger: logger})
	q, _, err := NewQueue(db.Pool(), ctrl, 0, logger)
	if err != nil {
		t.Fatal(err)
	}
	ctrl.queue = q

	const holderCount = 600
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		holders := make([]string, holderCount)
		runOps := make([]string, holderCount)
		for i := range holderCount {
			holders[i] = fmt.Sprintf("idle:op_%04d", i)
			runOps[i] = fmt.Sprintf("op_run_%04d", i)
		}
		_, err := tx.Exec(ctx, `INSERT INTO capability_drain_holders (holder, tenant_id, instance_id, run_op_id, restart_op_id, release_requested_at)
			SELECT unnest($1::text[]), $2, $3, unnest($4::text[]), '', now()`,
			holders, s.tntID, inst.ID, runOps)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := ctrl.enqueuePendingDrainHolders(ctx); err != nil {
		t.Fatalf("first enqueuePendingDrainHolders: %v", err)
	}
	if err := ctrl.enqueuePendingDrainHolders(ctx); err != nil {
		t.Fatalf("second enqueuePendingDrainHolders: %v", err)
	}

	var totalJobs, keyedJobs int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE unique_key IS NOT NULL) FROM river_job WHERE kind = $1 AND queue = $2`,
		(CapabilityDrainReleaseArgs{}).Kind(), QueueCapabilityAutoRestart).Scan(&totalJobs, &keyedJobs); err != nil {
		t.Fatal(err)
	}
	if totalJobs != holderCount || keyedJobs != holderCount {
		t.Fatalf("river_job counts: total=%d keyed=%d, want %d/%d", totalJobs, keyedJobs, holderCount, holderCount)
	}
}
