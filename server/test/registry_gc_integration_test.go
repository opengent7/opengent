//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func waitForImageWriter(ctx context.Context, tx pgx.Tx, done chan response) error {
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks
			WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil || waiting {
			return err
		}
		select {
		case r := <-done:
			done <- r
			return fmt.Errorf("writer returned HTTP %d while GC held the lock", r.status)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func raceImageGC(t *testing.T, tenant, build string, prune bool, write func() response) response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan response, 1)
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.GetCustomImageBuildForUpdate(ctx, sqlc.GetCustomImageBuildForUpdateParams{TenantID: tenant, ID: build}); err != nil {
			return err
		}
		go func() { done <- write() }()
		if err := waitForImageWriter(ctx, tx, done); err != nil {
			t.Error(err)
			return nil
		}
		if prune {
			n, err := q.MarkImageBuildPruned(ctx, sqlc.MarkImageBuildPrunedParams{
				TenantID: tenant, ID: build, Cutoff: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			})
			if err != nil || n != 1 {
				return fmt.Errorf("GC marked %d candidates: %v", n, err)
			}
		}
		return nil
	}))
	select {
	case r := <-done:
		return r
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return response{}
	}
}

func TestRegistryImageGCReferenceRaces(t *testing.T) {
	ctx := t.Context()
	c := newClient(t, func(cfg *config.Server) {
		cfg.Registry = newRegistryEnv(t, "registry.test", "").cfg
		cfg.ImageBuild.Enabled = true
		cfg.Secrets.MasterKey = testMasterKey
	})
	w := setupWorld(t, c)
	f := imageFixture{t: t, lp: &lifecyclePlatform{c: c, w: w}}
	runtimeID := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	tenant := w.tenantA
	header := tenantHeader(w.slugA)
	seed := func(key string) (string, string) {
		t.Helper()
		img := f.createImage(key)
		old, _ := f.seedBuild(img, 1, runtimeID)
		expect(t, c.do(http.MethodPost, "/custom-images/"+img+"/revisions",
			map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"git"}}},
			bearer(w.adminA), header), http.StatusCreated, "")
		for range 3 {
			f.seedBuild(img, 2, runtimeID)
		}
		f.publish(img, 2)
		f.exec(`UPDATE custom_image_builds SET finished_at=now()-interval '30 days',
			unreferenced_since=now()-interval '10 days' WHERE id=$1`, old)
		return img, old
	}
	publish := func(img string) response {
		return c.do(http.MethodPost, "/custom-images/"+img+":publish", map[string]any{"revision": 1}, bearer(w.adminA), header)
	}
	checkQueuedRetention := func(t *testing.T, build string, retained bool) {
		t.Helper()
		f.exec(`UPDATE custom_image_builds SET unreferenced_since=now()-interval '10 days' WHERE id=$1`, build)
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SAVEPOINT probe"); err != nil {
				return err
			}
			n, err := q.MarkImageBuildPruned(ctx, sqlc.MarkImageBuildPrunedParams{
				TenantID: tenant, ID: build, Cutoff: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			})
			if err != nil {
				return err
			}
			if (n == 0) != retained {
				t.Errorf("MarkImageBuildPruned(%s) = %d, retained = %t", build, n, retained)
			}
			_, err = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT probe")
			return err
		}))
		require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
			_, err := q.SweepImageBuildReferences(ctx, pgtype.Timestamptz{Time: time.Now(), Valid: true})
			return err
		}))
		var cleared bool
		require.NoError(t, platformRow(`SELECT unreferenced_since IS NULL FROM custom_image_builds WHERE id=$1`, build).Scan(&cleared))
		require.Equal(t, retained, cleared, "sweep %s", build)
	}
	t.Run("only usable build remains selectable", func(t *testing.T) {
		img, old := seed("gc-evidence")
		f.exec("UPDATE custom_image_builds SET verification_exempt=true WHERE id=$1", old)
		f.publish(img, 1)
		for range 3 {
			invalid, _ := f.seedBuild(img, 1, runtimeID)
			f.exec("UPDATE custom_image_builds SET verification_status='passed' WHERE id=$1", invalid)
		}
		require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: tenant}, func(q *sqlc.Queries) error {
			rows, err := q.ListResolvableImageBuilds(ctx, sqlc.ListResolvableImageBuildsParams{
				TenantID: tenant, CustomImageID: img, Revision: 1,
			})
			if err != nil {
				return err
			}
			if len(rows) != 1 || rows[0].ID != old {
				return fmt.Errorf("expected only build %s to be selectable, got %v", old, rows)
			}
			return nil
		}))
		checkQueuedRetention(t, old, true)
		newer, _ := f.seedBuild(img, 1, runtimeID)
		f.exec("UPDATE custom_image_builds SET verification_exempt=true WHERE id=$1", newer)
		checkQueuedRetention(t, old, false)
	})
	t.Run("republish protects every architecture", func(t *testing.T) {
		img, old := seed("gc-republish")
		arm, _ := f.seedBuild(img, 1, runtimeID)
		f.exec(`UPDATE custom_image_builds SET platform='linux/arm64', finished_at=now()-interval '31 days',
			unreferenced_since=now()-interval '10 days' WHERE id=$1`, arm)
		checkQueuedRetention(t, old, false)
		checkQueuedRetention(t, arm, false)
		expect(t, raceImageGC(t, tenant, arm, false, func() response { return publish(img) }), http.StatusOK, "")
		checkQueuedRetention(t, old, true)
		checkQueuedRetention(t, arm, true)
		f.seedBuild(img, 1, runtimeID)
		checkQueuedRetention(t, old, false)
		checkQueuedRetention(t, arm, true)
	})
	t.Run("publish waits for instances before taking build locks", func(t *testing.T) {
		img, old := seed("gc-lock-order")
		instance := ids.New(ids.Instance)
		f.exec(`INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, instance_class, cpu_millis, memory_bytes, disk_bytes,
			runtime_version_id, image, sandbox_level, custom_image_id, state, desired_state, actual_state)
			SELECT $1,$2,$3,$4,$1,'standard-2c4g',2000,4294967296,21474836480,id,image_ref,'standard',$6,'stopped','stopped','stopped'
			FROM runtime_versions WHERE id=$5`, instance, tenant, w.p1, mustUserID(t, c, w.memberA), runtimeID, img)
		t.Cleanup(func() { f.exec("DELETE FROM agent_instances WHERE id=$1", instance) })
		wait, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		done := make(chan response, 1)
		err := db.WithScopeTx(wait, store.Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.LockInstance(wait, sqlc.LockInstanceParams{TenantID: tenant, ID: instance}); err != nil {
				return err
			}
			go func() { done <- publish(img) }()
			if err := waitForImageWriter(wait, tx, done); err != nil {
				return err
			}
			if _, err := tx.Exec(wait, "SELECT FROM custom_image_builds WHERE id=$1 FOR UPDATE NOWAIT", old); err != nil {
				return err
			}
			_, err := tx.Exec(wait, "SELECT FROM custom_images WHERE id=$1 FOR KEY SHARE NOWAIT", img)
			return err
		})
		select {
		case r := <-done:
			expect(t, r, http.StatusOK, "")
		case <-wait.Done():
			t.Fatal(wait.Err())
		}
		require.NoError(t, err)
		require.Equal(t, 1, f2count(t, "SELECT count(*) FROM agent_instances WHERE id=$1 AND pending_image->>'custom_image_id'=$2", instance, img))
	})
	for _, action := range []string{"publish", "rescan"} {
		t.Run(action+" locks runtime before build", func(t *testing.T) {
			img, old := seed("gc-runtime-" + action)
			wait, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			done := make(chan response, 1)
			err := db.WithScopeTx(wait, store.Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
				if _, err := q.LockRuntimeVersionByID(wait, runtimeID); err != nil {
					return err
				}
				go func() {
					if action == "publish" {
						done <- publish(img)
					} else {
						done <- c.do(http.MethodPost, "/custom-image-builds/"+old+":rescan", nil, bearer(w.adminA), header)
					}
				}()
				if err := waitForImageWriter(wait, tx, done); err != nil {
					return err
				}
				_, err := tx.Exec(wait, "SELECT FROM custom_image_builds WHERE id=$1 FOR UPDATE NOWAIT", old)
				return err
			})
			select {
			case r := <-done:
				if action == "publish" {
					expect(t, r, http.StatusOK, "")
				} else {
					expect(t, r, http.StatusAccepted, "")
					f.exec("UPDATE custom_image_builds SET status='cancelled' WHERE id=$1", r.str("id"))
				}
			case <-wait.Done():
				t.Fatal(wait.Err())
			}
			require.NoError(t, err)
		})
	}
	t.Run("published revision follows runtime eligibility", func(t *testing.T) {
		img, _ := seed("gc-runtime-status")
		other := createPublishedRuntime(t, c, w.super, fakeDigestImage(), nil)
		build, _ := f.seedBuild(img, 1, other)
		f.exec("UPDATE custom_image_builds SET finished_at=NULL WHERE id=$1", build)
		checkQueuedRetention(t, build, false)
		f.publish(img, 1)
		checkQueuedRetention(t, build, true)
		f.exec("UPDATE runtime_versions SET status='deprecated' WHERE id=$1", other)
		checkQueuedRetention(t, build, true)
		f.exec("UPDATE runtime_versions SET status='blocked' WHERE id=$1", other)
		checkQueuedRetention(t, build, false)
	})
	t.Run("newer builds no longer successful", func(t *testing.T) {
		img, old := seed("gc-top-three")
		checkQueuedRetention(t, old, false)
		f.exec(`UPDATE custom_image_builds SET status='failed' WHERE id=(
			SELECT id FROM custom_image_builds WHERE custom_image_id=$1 AND revision=2 LIMIT 1)`, img)
		checkQueuedRetention(t, old, true)
	})
	t.Run("GC wins publish", func(t *testing.T) {
		img, old := seed("gc-publish-lost")
		expect(t, raceImageGC(t, tenant, old, true, func() response { return publish(img) }), http.StatusConflict, "IMAGE_NOT_READY")
		require.Equal(t, 2, f2count(t, "SELECT published_revision FROM custom_images WHERE id=$1", img))
	})
	t.Run("GC wins rescan", func(t *testing.T) {
		_, old := seed("gc-rescan-lost")
		r := raceImageGC(t, tenant, old, true, func() response {
			return c.do(http.MethodPost, "/custom-image-builds/"+old+":rescan", nil, bearer(w.adminA), header)
		})
		expect(t, r, http.StatusConflict, "INVALID_STATE")
		require.Zero(t, f2count(t, "SELECT count(*) FROM custom_image_builds WHERE source_build_id=$1", old))
	})
	t.Run("rollback protects only active same-tenant references", func(t *testing.T) {
		img, old := seed("gc-rollback")
		instance, rollout := ids.New(ids.Instance), ids.New(ids.RuntimeRollout)
		f.exec(`INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, instance_class, cpu_millis, memory_bytes, disk_bytes,
			runtime_version_id, image, sandbox_level, state, desired_state, actual_state)
			SELECT $1,$2,$3,$4,$1,'standard-2c4g',2000,4294967296,21474836480,id,image_ref,'standard','starting','running','stopped'
			FROM runtime_versions WHERE id=$5`, instance, tenant, w.p1, mustUserID(t, c, w.memberA), runtimeID)
		f.exec(`INSERT INTO runtime_rollouts (id, runtime_version_id, metadata_revision, strategy, status, created_by)
			SELECT $1,id,metadata_revision,'on_next_start','completed',$2 FROM runtime_versions WHERE id=$3`,
			rollout, mustUserID(t, c, w.super), runtimeID)
		t.Cleanup(func() {
			f.exec("DELETE FROM runtime_rollouts WHERE id=$1", rollout)
			f.exec("DELETE FROM agent_instances WHERE id=$1", instance)
		})
		f.exec(`INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, previous_runtime_version_id,
			previous_custom_image_id, previous_custom_image_build_id, previous_image)
			SELECT $1,$2,$3,runtime_version_id,$4,id,image_ref FROM custom_image_builds WHERE id=$5`, tenant, rollout, instance, img, old)
		checkQueuedRetention(t, old, false)
		r := raceImageGC(t, tenant, old, false, func() response {
			return c.do(http.MethodPost, "/runtime-rollouts/"+rollout+":rollback", nil, bearer(w.super))
		})
		expect(t, r, http.StatusOK, "")
		require.Equal(t, 1, f2count(t, `SELECT count(*) FROM runtime_rollout_instances WHERE rollout_id=$1 AND rollback_state='waiting_active_op'`, rollout))
		checkQueuedRetention(t, old, true)
		for _, state := range []string{"pending", "rolling_back", "rolled_back", "failed", "skipped_overridden"} {
			f.exec("UPDATE runtime_rollout_instances SET rollback_state=$2 WHERE rollout_id=$1", rollout, state)
			checkQueuedRetention(t, old, state == "pending" || state == "rolling_back")
		}
		f.exec("UPDATE runtime_rollout_instances SET rollback_state='pending',tenant_id=$2 WHERE rollout_id=$1", rollout, w.tenantB)
		checkQueuedRetention(t, old, false)
		f.exec("UPDATE runtime_rollout_instances SET tenant_id=$2 WHERE rollout_id=$1", rollout, tenant)
		f.exec("UPDATE runtime_rollouts SET rollback_status='rolled_back' WHERE id=$1", rollout)
		checkQueuedRetention(t, old, false)
	})
}
