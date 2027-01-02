//go:build integration

package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSweepSnapshotsBatchStatsPreFilterPG18(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, url, 8, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	now := time.Now().UTC().Truncate(time.Second)

	planID := ids.New(ids.Plan)
	tntID := ids.New(ids.Tenant)
	prjID := ids.New(ids.Project)
	usrID := ids.New(ids.User)
	rtvID := ids.New(ids.RuntimeVersion)
	tgtID := ids.New(ids.Target)
	nodID := ids.New(ids.Node)

	instNonDue := ids.New(ids.Instance)
	instOverRetain := ids.New(ids.Instance)
	instDue := ids.New(ids.Instance)
	instNeverSnapRecent := ids.New(ids.Instance)
	excessSnapID := ids.New(ids.Snapshot)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Snap Plan')`, planID, "sp-"+planID[len(planID)-10:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Snap Tenant', $3)`, tntID, "st-"+tntID[len(tntID)-10:], planID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'Snap User')`, usrID, "su-"+usrID[len(usrID)-10:]+"@example.com"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, $3, 'proj', $4)`, prjID, tntID, "spr-"+prjID[len(prjID)-10:], usrID); err != nil {
			return err
		}
		digest := sha256.Sum256([]byte(rtvID))
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, $2, $3, '1.0.0', 'published')`,
			rtvID, "1.0."+rtvID[len(rtvID)-10:], "img@sha256:"+hex.EncodeToString(digest[:])); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'docker-tgt', 'docker', 'tenant')`, tgtID, tntID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, durable_stop_ack, firewall_healthy, firewall_status) VALUES ($1, $2, $3, 'nod-snap', true, true, 'healthy')`, nodID, tntID, tgtID); err != nil {
			return err
		}
		settings := domain.LifecycleSettings{
			SnapshotIntervalHours: int64Ptr(24),
			SnapshotRetain:        int64Ptr(2),
		}.JSON()
		if _, err := tx.Exec(ctx, `INSERT INTO lifecycle_policies (id, tenant_id, level, scope_id, settings, updated_by) VALUES ($1, $2, 'tenant', $2, $3, $4)`,
			ids.New(ids.LifecyclePolicy), tntID, settings, usrID); err != nil {
			return err
		}
		insertInst := func(id, name, state string, createdAt, lastActive time.Time) error {
			_, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image, data_class, created_at, last_active_at)
				VALUES ($1,$2,$3,$4,$5,$6,'running',$7,$8,$9,'standard-2c4g',2000,4294967296,10737418240,'image','durable',$10,$11)`,
				id, tntID, prjID, usrID, name, state, tgtID, nodID, rtvID, createdAt, lastActive)
			return err
		}
		if err := insertInst(instNonDue, "snap-nondue", "stopped", now.Add(-72*time.Hour), now.Add(-1*time.Hour)); err != nil {
			return err
		}
		if err := insertInst(instOverRetain, "snap-over", "stopped", now.Add(-72*time.Hour), now.Add(-1*time.Hour)); err != nil {
			return err
		}
		if err := insertInst(instDue, "snap-due", "stopped", now.Add(-72*time.Hour), now.Add(-1*time.Hour)); err != nil {
			return err
		}
		if err := insertInst(instNeverSnapRecent, "snap-recent", "stopped", now.Add(-10*time.Hour), now.Add(-1*time.Hour)); err != nil {
			return err
		}

		insertSnap := func(id, instID string, completedAt time.Time) error {
			_, err := tx.Exec(ctx, `INSERT INTO snapshots
				(id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, runtime_version_id, completed_at)
				VALUES ($1,$2,$3,$4,$5,'scheduled','available','k',$6,$7)`,
				id, tntID, prjID, instID, usrID, rtvID, completedAt)
			return err
		}
		if err := insertSnap(ids.New(ids.Snapshot), instNonDue, now.Add(-2*time.Hour)); err != nil {
			return err
		}
		if err := insertSnap(ids.New(ids.Snapshot), instOverRetain, now.Add(-2*time.Hour)); err != nil {
			return err
		}
		if err := insertSnap(ids.New(ids.Snapshot), instOverRetain, now.Add(-3*time.Hour)); err != nil {
			return err
		}
		if err := insertSnap(excessSnapID, instOverRetain, now.Add(-4*time.Hour)); err != nil {
			return err
		}
		if err := insertSnap(ids.New(ids.Snapshot), instDue, now.Add(-30*time.Hour)); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.DiscardHandler)
	q, _, err := lifecycle.NewQueue(db.Pool(), lifecycle.NewController(lifecycle.Options{Store: db, Logger: logger}), 0, logger)
	if err != nil {
		t.Fatal(err)
	}
	rec := audit.NewRecorder(clock.Real{})
	snapSvc := NewSnapshotService(db, rec, nil)
	svc := NewSnapshotScheduleService(db, q, snapSvc, rec, logger)

	if err := svc.SweepSnapshots(ctx, now); err != nil {
		t.Fatalf("SweepSnapshots PG18: %v", err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var dueState, nonDueState, overState, recentState string
		if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, instDue).Scan(&dueState); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, instNonDue).Scan(&nonDueState); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, instOverRetain).Scan(&overState); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, instNeverSnapRecent).Scan(&recentState); err != nil {
			return err
		}
		if dueState != string(domain.StateSnapshotting) {
			t.Fatalf("instDue state = %q, want snapshotting", dueState)
		}
		if nonDueState != string(domain.StateStopped) || overState != string(domain.StateStopped) || recentState != string(domain.StateStopped) {
			t.Fatalf("non-due states changed unexpectedly: nonDue=%q over=%q recent=%q", nonDueState, overState, recentState)
		}
		var excessExists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM snapshots WHERE id = $1 AND status = 'available')`, excessSnapID).Scan(&excessExists); err != nil {
			return err
		}
		if excessExists {
			t.Fatalf("excess scheduled snapshot %s must be removed/marked deleting", excessSnapID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
