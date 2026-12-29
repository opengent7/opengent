//go:build integration

package test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (f *rolloutFixture) previewRuntime(id string) string {
	f.t.Helper()
	ctx := f.t.Context()
	inst := f.instanceRow(id)
	var preview sqlc.AgentInstance
	require.NoError(f.t, f.db.WithTenant(ctx, inst.TenantID, "", func(q *sqlc.Queries) error {
		var err error
		preview, _, err = lifecycle.PreviewPending(ctx, q, inst)
		return err
	}))
	return preview.RuntimeVersionID
}

func TestRuntimeRolloutImageRepublish(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"same", "new", "restore", "active_restore", "cancelled_restore", "cancel", "missing", "cancel_missing", "cancel_then_missing", "default_changed", "rollback_pending"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, images, img, previous, id := stoppedRolloutImage(t)
			lp := f.lp
			target := f.begin("on_next_start", 100)
			build, _ := images.seedBuild(img, 1, target)
			images.recordPass(build, target)
			f.sweep(f.now)
			before := f.instanceRow(id)
			require.Equal(t, target, before.PendingRuntimeVersionID.String)
			f.change("pause", http.StatusOK, "")
			if mode == "default_changed" {
				expect(t, lp.c.do(http.MethodPost, "/runtimes/"+f.old+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
			}
			if mode == "cancel_then_missing" {
				f.change("cancel", http.StatusOK, "")
			}
			missing := mode == "missing" || mode == "cancel_missing" || mode == "cancel_then_missing"
			revision := 1
			if mode == "new" || missing {
				revision = 2
				expect(t, lp.c.do(http.MethodPost, "/custom-images/"+img+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"jq", "git"}}}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA)), http.StatusCreated, "")
				if missing {
					alternate, _ := images.seedBuild(img, revision, f.old)
					images.recordPass(alternate, f.old)
				} else {
					build, _ = images.seedBuild(img, revision, target)
					images.recordPass(build, target)
				}
			}
			if mode == "restore" || mode == "active_restore" || mode == "cancelled_restore" {
				expect(t, lp.c.do(http.MethodPost, "/instances/"+id+":archive", map[string]any{"reason": "archive paused instance"}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA)), http.StatusAccepted, "")
				lp.waitState(t, id, "archived")
			} else {
				expect(t, lp.c.do(http.MethodPost, "/custom-images/"+img+":publish", map[string]any{"revision": revision, "rollout": "when_idle"}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA)), http.StatusOK, "")
			}
			after := f.instanceRow(id)
			assert.Empty(t, after.PendingImage)
			assert.Equal(t, f.rollout, after.LastRuntimeRolloutID)
			assert.Equal(t, before.RuntimeVersionMutationSeq, after.RuntimeVersionMutationSeq)
			assert.Equal(t, f.old, f.previewRuntime(id))
			if mode == "active_restore" || mode == "cancelled_restore" {
				if mode == "active_restore" {
					f.change("resume", http.StatusOK, "")
				} else {
					f.change("cancel", http.StatusOK, "")
				}
				require.Equal(t, target, f.previewRuntime(id))
				f.action(id, "restore")
				f.waitApplied(id, target)
				require.Equal(t, build, f.instanceRow(id).CustomImageBuildID.String)
				return
			}
			if mode == "restore" {
				f.action(id, "restore")
			} else {
				f.action(id, "start")
			}
			lp.waitState(t, id, "running")
			require.Equal(t, f.old, f.instanceRow(id).RuntimeVersionID)
			require.Equal(t, f.rollout, f.instanceRow(id).LastRuntimeRolloutID)
			if mode == "rollback_pending" {
				f.change("rollback", http.StatusOK, "")
				f.sweep(f.now)
				row, err := f.row(id)
				require.NoError(t, err)
				require.Equal(t, "skipped_not_applied", row.RollbackState)
				require.False(t, f.instanceRow(id).PendingRuntimeVersionID.Valid)
				require.Equal(t, previous, f.instanceRow(id).CustomImageBuildID.String)
				return
			}
			if mode == "default_changed" {
				f.change("resume", http.StatusConflict, "CONFLICT")
				expect(t, lp.c.do(http.MethodPost, "/runtimes/"+target+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
			}
			if mode == "cancel" || mode == "cancel_missing" {
				f.change("cancel", http.StatusOK, "")
			} else if mode != "cancel_then_missing" {
				f.change("resume", http.StatusOK, "")
			}
			if missing {
				lp.built.RuntimeRollouts.SetImageBuilds(true, nil)
				f.sweep(f.now)
				f.sweep(f.now)
				require.Equal(t, f.old, f.previewRuntime(id))
				require.Equal(t, "running", f.instanceRow(id).State)
				require.Equal(t, 1, images.count(`SELECT count(*) FROM custom_image_builds WHERE custom_image_id=$1 AND revision=2 AND runtime_version_id=$2 AND status='queued'`, img, target))
				images.exec(`UPDATE custom_image_builds SET status='succeeded', image_ref=$3, verification_status='skipped', finished_at=now() WHERE custom_image_id=$1 AND revision=2 AND runtime_version_id=$2`, img, target, fakeDigestImage())
				f.sweep(f.now)
			}
			require.Equal(t, target, f.previewRuntime(id))
			f.action(id, "restart")
			f.waitApplied(id, target)
			got := f.instanceRow(id)
			require.Equal(t, f.rollout, got.LastRuntimeRolloutID)
			if missing {
				require.Equal(t, 1, images.count(`SELECT count(*) FROM custom_image_builds WHERE id=$1 AND custom_image_id=$2 AND revision=2 AND runtime_version_id=$3`, got.CustomImageBuildID.String, img, target))
				require.Equal(t, 1, f.auditCount("rebuildCustomImage", img, "success"))
			} else {
				require.Equal(t, build, got.CustomImageBuildID.String)
			}
			row, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, previous, row.PreviousCustomImageBuildID.String)
			require.Equal(t, before.RuntimeVersionMutationSeq, row.AppliedMutationSeq)
			if mode == "new" || mode == "cancel" {
				f.change("rollback", http.StatusOK, "")
				f.sweep(f.now)
				eventually(t, "previous image restored", func() bool {
					now := f.instanceRow(id)
					return now.State == "running" && now.RuntimeVersionID == f.old && now.CustomImageBuildID.String == previous && now.Image == before.Image
				})
				f.sweep(f.now)
				row, err = f.row(id)
				require.NoError(t, err)
				require.Equal(t, "rolled_back", row.RollbackState)
			}
		})
	}
}

func TestRuntimeRolloutCancelledPending(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	id := f.create()
	f.action(id, "stop")
	f.lp.waitState(t, id, "stopped")
	target := f.begin("on_next_start", 100)
	f.sweep(f.now)
	require.Equal(t, target, f.instanceRow(id).PendingRuntimeVersionID.String)
	f.change("cancel", http.StatusOK, "")
	assert.Equal(t, target, f.previewRuntime(id))
	f.action(id, "start")
	f.lp.waitState(t, id, "running")
	got := f.instanceRow(id)
	require.Equal(t, target, got.RuntimeVersionID)
	require.False(t, got.PendingRuntimeVersionID.Valid)
	f.sweep(f.now)
	row, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, "applied", row.Status)
}

func TestRuntimeRolloutCancelledPendingReplacement(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"new_plan", "blocked_source", "stale_metadata", "manual"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			f.action(id, "stop")
			lp := f.lp
			lp.waitState(t, id, "stopped")
			target := f.begin("on_next_start", 100)
			f.sweep(f.now)
			before := f.instanceRow(id)
			require.Equal(t, target, before.PendingRuntimeVersionID.String)
			oldPlan := f.rollout
			if mode == "manual" {
				target = createPublishedRuntime(t, lp.c, lp.w.super, fakeDigestImage(), nil)
				expect(t, lp.c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"runtime_version_id": target}, bearer(lp.w.memberA), tenantHeader(lp.w.slugA)), http.StatusOK, "")
			}
			f.change("cancel", http.StatusOK, "")
			require.Equal(t, 1, f.auditCount("cancelRuntimeRollout", oldPlan, "success"))
			switch mode {
			case "new_plan":
				target = f.begin("on_next_start", 100)
				require.Equal(t, f.old, f.previewRuntime(id))
			case "blocked_source":
				expect(t, lp.c.do(http.MethodPost, "/runtimes/"+f.old+":block", map[string]any{"reason": "security fix"}, bearer(lp.w.super)), http.StatusOK, "")
			case "stale_metadata":
				_, err := f.exec("UPDATE runtime_versions SET metadata_revision=metadata_revision+1 WHERE id=$1", target)
				require.NoError(t, err)
				require.Equal(t, f.old, f.previewRuntime(id))
			}
			f.sweep(f.now)
			f.sweep(f.now)
			got := f.instanceRow(id)
			if mode == "stale_metadata" {
				require.False(t, got.PendingRuntimeVersionID.Valid)
				require.Equal(t, 1, f.auditCount("clearStaleRuntimeRolloutInstance", id, "success"))
				require.Empty(t, got.LastRuntimeRolloutID)
				return
			}
			if mode == "new_plan" {
				require.Equal(t, f.rollout, got.LastRuntimeRolloutID)
			} else {
				require.Empty(t, got.LastRuntimeRolloutID)
			}
			require.Equal(t, target, got.PendingRuntimeVersionID.String)
			require.Greater(t, got.RuntimeVersionMutationSeq, before.RuntimeVersionMutationSeq)
			if mode == "blocked_source" {
				require.Equal(t, 1, f.auditCount("upgradeBlockedRuntime", id, "success"))
			}
			f.action(id, "start")
			lp.waitState(t, id, "running")
			require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
		})
	}
}

func TestRuntimeRolloutCancelledPendingDuringRestart(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	id := f.create()
	f.active(id, nil, false)
	target := f.begin("when_idle", 100)
	func() {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		f.sweep(f.now)
		before, err := f.row(id)
		require.NoError(t, err)
		require.Equal(t, "upgrading", before.Status)
		require.True(t, before.OperationID.Valid)
		f.change("cancel", http.StatusOK, "")
		f.sweep(f.now)
		after, err := f.row(id)
		require.NoError(t, err)
		require.Equal(t, before, after)
		require.Equal(t, target, f.previewRuntime(id))
	}()
	f.waitApplied(id, target)
	require.Equal(t, 2, f.node.count(f.node.ensures, id))
}

func TestRuntimeRolloutBlockedAfterRollback(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	lp := f.lp
	id := f.create()
	f.active(id, nil, false)
	target := f.begin("on_next_start", 100)
	f.sweep(f.now)
	f.action(id, "restart")
	f.waitApplied(id, target)
	f.change("rollback", http.StatusOK, "")
	f.sweep(f.now)
	eventually(t, "previous runtime restored", func() bool {
		cur := f.instanceRow(id)
		return cur.State == "running" && cur.RuntimeVersionID == f.old
	})
	f.sweep(f.now)
	row, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, "rolled_back", row.RollbackState)
	require.Equal(t, f.rollout, f.instanceRow(id).LastRuntimeRolloutID)
	f.action(id, "stop")
	lp.waitState(t, id, "stopped")
	healthy := useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+f.old+":block", map[string]any{"reason": "security fix"}, bearer(lp.w.super)), http.StatusOK, "")
	f.sweep(f.now)
	f.sweep(f.now)
	require.Equal(t, healthy, f.instanceRow(id).PendingRuntimeVersionID.String)
	require.Equal(t, 1, f.auditCount("upgradeBlockedRuntime", id, "success"))
	f.action(id, "start")
	lp.waitState(t, id, "running")
	require.Equal(t, healthy, f.instanceRow(id).RuntimeVersionID)
}

func TestRuntimeRolloutCancelledRestartFailure(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"before", "after", "default_changed", "cancel_after_failure", "retry_before_sweep"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			lp := f.lp
			id := f.create()
			f.active(id, nil, false)
			target := f.begin("when_idle", 100)
			setPolicy := func(policy string) {
				t.Helper()
				_, err := f.exec("UPDATE tenants SET t3_policy=$2::jsonb WHERE id=$1", lp.w.tenantA, policy)
				require.NoError(t, err)
			}
			func() {
				f.node.mu.Lock()
				defer f.node.mu.Unlock()
				f.sweep(f.now)
				if mode != "cancel_after_failure" {
					f.change("cancel", http.StatusOK, "")
				}
				if mode == "after" {
					f.node.failEnsure.Store(true)
				} else {
					setPolicy(`{"allowed_clients":["remote"]}`)
				}
			}()
			lp.waitState(t, id, "failed")
			f.node.failEnsure.Store(false)
			setPolicy("{}")
			if mode == "retry_before_sweep" {
				row, err := f.row(id)
				require.NoError(t, err)
				require.Equal(t, "upgrading", row.Status)
				require.True(t, row.OperationID.Valid)
				f.action(id, "retry")
				f.waitApplied(id, target)
				f.sweep(f.now)
				f.checkTransition(id, f.rollout, "forward", "upgrading", "pending", row.OperationID.String)
				return
			}
			if mode == "cancel_after_failure" {
				f.change("cancel", http.StatusOK, "")
			}
			f.sweep(f.now)
			f.sweep(f.now)
			row, err := f.row(id)
			require.NoError(t, err)
			if mode == "after" {
				require.Equal(t, "failed", row.Status)
				require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
				require.False(t, f.instanceRow(id).PendingRuntimeVersionID.Valid)
				return
			}
			require.Equal(t, f.old, f.instanceRow(id).RuntimeVersionID)
			require.Equal(t, target, f.instanceRow(id).PendingRuntimeVersionID.String)
			if mode == "default_changed" {
				useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
				f.sweep(f.now)
				require.False(t, f.instanceRow(id).PendingRuntimeVersionID.Valid)
				require.Equal(t, 1, f.auditCount("clearStaleRuntimeRolloutInstance", id, "success"))
				return
			}
			require.Equal(t, "failed", row.Status)
			require.True(t, row.OperationID.Valid)
			require.NoError(t, f.db.WithPlatformScope(t.Context(), func(q *sqlc.Queries) error {
				rows, err := q.ListCancelledRolloutChanges(t.Context(), sqlc.ListCancelledRolloutChangesParams{
					AfterRollout: f.rollout, TenantID: lp.w.tenantA, MaxRows: 1,
				})
				if len(rows) > 0 {
					assert.NotEqual(t, f.rollout, rows[0].RolloutID)
				}
				return err
			}))
			assert.Equal(t, target, f.previewRuntime(id))
			unchanged, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, row, unchanged)
			f.checkRetryAuditRollback(id, row)
			f.action(id, "retry")
			lp.waitState(t, id, "running")
			require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
			f.waitApplied(id, target)
			f.sweep(f.now)
			f.checkTransition(id, f.rollout, "forward", "failed", "pending", row.OperationID.String)
			require.Equal(t, 1, (imageFixture{t: t, lp: lp}).count(`SELECT count(*) FROM operations WHERE id=$1 AND instance_id=$2 AND status='failed'`, row.OperationID.String, id))
		})
	}
}

func stoppedRolloutImage(t *testing.T) (*rolloutFixture, imageFixture, string, string, string) {
	f := newRolloutFixture(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{
			Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk",
			Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: 10 * time.Minute,
		}
	})
	lp := f.lp
	images := imageFixture{t: t, lp: lp}
	img := images.createImage("rollout-republish")
	previous, _ := images.seedBuild(img, 1, f.old)
	images.recordPass(previous, f.old)
	images.publish(img, 1)
	r := images.create(lp.w.memberA, lp.w.p1, map[string]any{"custom_image_id": img, "target_id": f.target})
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	f.action(id, "stop")
	lp.waitState(t, id, "stopped")
	return f, images, img, previous, id
}

func TestRuntimeRolloutWaitingPublish(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"active", "paused", "restore", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, images, img, _, id := stoppedRolloutImage(t)
			lp := f.lp
			target := f.begin("on_next_start", 100)
			f.sweep(f.now)
			before := f.instanceRow(id)
			tr, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, "waiting_image", tr.Status)
			require.False(t, before.PendingRuntimeVersionID.Valid)
			if mode == "paused" || mode == "restore" {
				f.change("pause", http.StatusOK, "")
			}
			if mode == "restore" {
				expect(t, lp.c.do(http.MethodPost, "/instances/"+id+":archive", map[string]any{"reason": "archive waiting instance"}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA)), http.StatusAccepted, "")
				lp.waitState(t, id, "archived")
				f.action(id, "restore")
				lp.waitState(t, id, "running")
				require.Equal(t, f.rollout, f.instanceRow(id).LastRuntimeRolloutID)
			}
			if mode == "cancelled" {
				f.change("cancel", http.StatusOK, "")
			}
			expect(t, lp.c.do(http.MethodPost, "/custom-images/"+img+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"jq", "git"}}}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA)), http.StatusCreated, "")
			if mode == "cancelled" {
				target = f.old
			}
			build, _ := images.seedBuild(img, 2, target)
			images.recordPass(build, target)
			images.publish(img, 2)
			got := f.instanceRow(id)
			if mode == "cancelled" {
				require.Empty(t, got.LastRuntimeRolloutID)
				require.NotEmpty(t, got.PendingImage)
				f.sweep(f.now)
				after, err := f.row(id)
				require.NoError(t, err)
				assert.Equal(t, "superseded", after.Status)
				f.sweep(f.now)
				f.checkTransition(id, f.rollout, "forward", "waiting_image", "superseded", "")
				f.action(id, "start")
				lp.waitState(t, id, "running")
				require.Equal(t, build, f.instanceRow(id).CustomImageBuildID.String)
				return
			}
			require.Equal(t, f.rollout, got.LastRuntimeRolloutID)
			require.Equal(t, before.RuntimeVersionMutationSeq, got.RuntimeVersionMutationSeq)
			require.Empty(t, got.PendingImage)
			if mode != "active" {
				f.sweep(f.now)
				require.False(t, f.instanceRow(id).PendingRuntimeVersionID.Valid)
				f.change("resume", http.StatusOK, "")
			}
			f.sweep(f.now)
			f.sweep(f.now)
			f.checkTransition(id, f.rollout, "forward", "waiting_image", "pending", "")
			require.Equal(t, target, f.previewRuntime(id))
			if mode == "restore" {
				f.action(id, "restart")
			} else {
				f.action(id, "start")
			}
			f.waitApplied(id, target)
			require.Equal(t, build, f.instanceRow(id).CustomImageBuildID.String)
		})
	}
}

func TestRuntimeRolloutBlockedDuringPlan(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"active", "paused", "applied", "auto_pause"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			lp := f.lp
			id := f.create()
			f.create()
			target := f.begin("on_next_start", 100)
			f.sweep(f.now)
			blocked := f.old
			if mode == "applied" || mode == "auto_pause" {
				f.action(id, "restart")
				f.waitApplied(id, target)
				blocked = target
			}
			f.action(id, "stop")
			lp.waitState(t, id, "stopped")
			if mode != "active" {
				f.change("pause", http.StatusOK, "")
			}
			if blocked == target {
				target = useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
			}
			expect(t, lp.c.do(http.MethodPost, "/runtimes/"+blocked+":block", map[string]any{"reason": "security fix"}, bearer(lp.w.super)), http.StatusOK, "")
			if mode == "auto_pause" {
				_, err := f.exec("UPDATE runtime_rollouts SET status='active' WHERE id=$1", f.rollout)
				require.NoError(t, err)
			}
			f.sweep(f.now)
			f.sweep(f.now)
			got := f.instanceRow(id)
			require.Empty(t, got.LastRuntimeRolloutID)
			require.Equal(t, target, got.PendingRuntimeVersionID.String)
			require.Equal(t, 1, f.auditCount("upgradeBlockedRuntime", id, "success"))
			f.action(id, "start")
			lp.waitState(t, id, "running")
			require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
		})
	}
}

func (f *rolloutFixture) replaceWithIdleRollout(target string) {
	f.t.Helper()
	r := f.lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{
		"force": true, "reason": "apply idle strategy", "runtime_version_id": target, "strategy": "when_idle",
	}, bearer(f.lp.w.super))
	expect(f.t, r, http.StatusCreated, "")
	f.rollout = r.str("id")
}

func TestRuntimeRolloutReplaceStrategy(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	lp := f.lp
	id := f.create()
	f.active(id, nil, false)
	target := f.begin("on_next_start", 100)
	f.sweep(f.now)
	old := f.rollout
	f.change("cancel", http.StatusOK, "")
	f.replaceWithIdleRollout(target)
	f.sweep(f.now)
	require.Equal(t, f.rollout, f.instanceRow(id).LastRuntimeRolloutID)
	f.waitApplied(id, target)
	require.Equal(t, 1, (imageFixture{t: t, lp: lp}).count("SELECT count(*) FROM runtime_rollout_instances WHERE instance_id=$1 AND rollout_id=$2 AND status='superseded'", id, old))
	f.checkTransition(id, old, "forward", "pending", "superseded", "")
}

func TestRuntimeRolloutConcurrentEnsure(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"start", "cancelled", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			f.active(id, nil, false)
			target := f.begin("on_next_start", 100)
			f.sweep(f.now)
			if mode == "rollback" {
				f.action(id, "restart")
				f.waitApplied(id, target)
				f.change("rollback", http.StatusOK, "")
				target = f.old
			} else {
				f.action(id, "stop")
				f.lp.waitState(t, id, "stopped")
				if mode == "cancelled" {
					f.change("cancel", http.StatusOK, "")
				}
			}
			count := f.node.count(f.node.ensures, id)
			locked := false
			if mode == "rollback" {
				f.node.mu.Lock()
				locked = true
				defer func() {
					if locked {
						f.node.mu.Unlock()
					}
				}()
				f.sweep(f.now)
			}
			require.NoError(t, f.db.WithPlatformScope(t.Context(), func(q *sqlc.Queries) error {
				if _, err := q.LockRuntimeRollout(t.Context(), f.rollout); err != nil {
					return err
				}
				if locked {
					f.node.mu.Unlock()
					locked = false
				} else {
					f.action(id, "start")
				}
				eventually(t, "controller entered ensure", func() bool {
					op, err := q.GetActiveOperation(t.Context(), sqlc.GetActiveOperationParams{TenantID: f.lp.w.tenantA, InstanceID: id})
					return f.node.count(f.node.ensures, id) > count || (err == nil && op.Phase == "ensure")
				})
				assert.Never(t, func() bool { return f.node.count(f.node.ensures, id) > count }, 750*time.Millisecond, 25*time.Millisecond)
				return nil
			}))
			f.lp.waitState(t, id, "running")
			require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
			require.Equal(t, count+1, f.node.count(f.node.ensures, id))
			f.sweep(f.now)
			tr, err := f.row(id)
			require.NoError(t, err)
			if mode == "rollback" {
				require.Equal(t, "rolled_back", tr.RollbackState)
			} else {
				require.Equal(t, "applied", tr.Status)
			}
		})
	}
}

func TestRuntimeRolloutFailedOperationCleanup(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"forward", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			f.active(id, nil, false)
			if mode == "rollback" {
				target := f.begin("on_next_start", 100)
				f.sweep(f.now)
				f.action(id, "restart")
				f.waitApplied(id, target)
				f.change("rollback", http.StatusOK, "")
			} else {
				f.begin("when_idle", 100)
			}
			func() {
				f.node.mu.Lock()
				defer f.node.mu.Unlock()
				f.sweep(f.now)
				_, err := f.exec(`UPDATE tenants SET t3_policy='{"allowed_clients":["remote"]}' WHERE id=$1`, f.lp.w.tenantA)
				require.NoError(t, err)
			}()
			f.lp.waitState(t, id, "failed")
			_, err := f.exec("UPDATE tenants SET t3_policy='{}' WHERE id=$1", f.lp.w.tenantA)
			require.NoError(t, err)
			f.sweep(f.now)
			tr, err := f.row(id)
			require.NoError(t, err)
			if mode == "rollback" {
				require.Equal(t, "failed", tr.RollbackState)
				require.True(t, tr.RollbackOperationID.Valid)
			} else {
				require.Equal(t, "failed", tr.Status)
				require.True(t, tr.OperationID.Valid)
			}
			got := f.instanceRow(id)
			require.False(t, got.PendingRuntimeVersionID.Valid)
			require.Empty(t, got.PendingImage)
			require.Equal(t, f.rollout, got.LastRuntimeRolloutID)
			require.Equal(t, tr.AppliedMutationSeq, got.RuntimeVersionMutationSeq)
			f.sweep(f.now)
			require.Equal(t, 1, f.auditCount("clearStaleRuntimeRolloutInstance", id, "success"))
			f.action(id, "retry")
			f.lp.waitState(t, id, "running")
			require.Equal(t, got.RuntimeVersionID, f.instanceRow(id).RuntimeVersionID)
		})
	}
}

func TestRuntimeRolloutRetryBeforeSweep(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"before_sweep", "in_flight", "resume", "historical_cancel", "manual"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			f.active(id, nil, false)
			target := f.begin("when_idle", 100)
			func() {
				f.node.mu.Lock()
				defer f.node.mu.Unlock()
				f.sweep(f.now)
				_, err := f.exec(`UPDATE tenants SET t3_policy='{"allowed_clients":["remote"]}' WHERE id=$1`, f.lp.w.tenantA)
				require.NoError(t, err)
			}()
			f.lp.waitState(t, id, "failed")
			_, err := f.exec("UPDATE tenants SET t3_policy='{}' WHERE id=$1", f.lp.w.tenantA)
			require.NoError(t, err)
			before, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, "upgrading", before.Status)
			require.True(t, before.OperationID.Valid)
			require.Equal(t, target, f.instanceRow(id).PendingRuntimeVersionID.String)
			if mode == "historical_cancel" || mode == "manual" {
				_, err = f.exec("UPDATE runtime_rollout_instances SET status='failed' WHERE rollout_id=$1 AND instance_id=$2", f.rollout, id)
				require.NoError(t, err)
				f.change("pause", http.StatusOK, "")
				if mode == "historical_cancel" {
					f.change("cancel", http.StatusOK, "")
				}
			}
			if mode == "resume" {
				f.change("pause", http.StatusOK, "")
				require.Equal(t, f.old, f.previewRuntime(id))
				f.change("resume", http.StatusOK, "")
			}
			assert.Equal(t, f.old, f.previewRuntime(id))
			func() {
				f.node.mu.Lock()
				defer f.node.mu.Unlock()
				f.action(id, "retry")
				if mode == "in_flight" {
					f.sweep(f.now)
				}
			}()
			f.lp.waitState(t, id, "running")
			assert.Equal(t, f.old, f.instanceRow(id).RuntimeVersionID)
			if mode == "manual" {
				f.action(id, "stop")
				f.lp.waitState(t, id, "stopped")
				lp := f.lp
				expect(t, lp.c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"runtime_version_id": target}, bearer(lp.w.memberA), tenantHeader(lp.w.slugA)), http.StatusOK, "")
				f.change("cancel", http.StatusOK, "")
				f.sweep(f.now)
				require.Equal(t, target, f.previewRuntime(id))
				require.Empty(t, f.instanceRow(id).LastRuntimeRolloutID)
				require.Zero(t, f.auditCount("clearStaleRuntimeRolloutInstance", id, "success"))
				f.action(id, "start")
				lp.waitState(t, id, "running")
				require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
				f.change("rollback", http.StatusOK, "")
				f.sweep(f.now)
				tr, err := f.row(id)
				require.NoError(t, err)
				require.Equal(t, "skipped_overridden", tr.RollbackState)
				return
			}
			f.sweep(f.now)
			f.sweep(f.now)
			tr, err := f.row(id)
			require.NoError(t, err)
			got := f.instanceRow(id)
			assert.Equal(t, "failed", tr.Status)
			assert.Equal(t, before.OperationID, tr.OperationID)
			assert.Equal(t, f.old, got.RuntimeVersionID)
			assert.False(t, got.PendingRuntimeVersionID.Valid)
			assert.Equal(t, f.rollout, got.LastRuntimeRolloutID)
			assert.Equal(t, before.AppliedMutationSeq+1, got.RuntimeVersionMutationSeq)
			assert.Equal(t, tr.AppliedMutationSeq, got.RuntimeVersionMutationSeq)
			assert.Equal(t, 1, f.auditCount("clearStaleRuntimeRolloutInstance", id, "success"))
			f.change("rollback", http.StatusOK, "")
			f.sweep(f.now)
			tr, err = f.row(id)
			require.NoError(t, err)
			assert.Equal(t, "skipped_not_applied", tr.RollbackState)
			assert.Equal(t, before.OperationID, tr.OperationID)
		})
	}
}

func TestRuntimeRolloutRestartEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing", "other_instance", "wrong_type", "historical", "member", "deferred", "succeeded"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			target := f.begin("on_next_start", 100)
			f.sweep(f.now)
			inst := f.instanceRow(id)
			var opID string
			if mode != "missing" {
				opID = ids.New(ids.Operation)
				owner := id
				if mode == "other_instance" {
					owner = f.create()
				}
				_, err := f.exec(`INSERT INTO operations
				(id, tenant_id, project_id, instance_id, type, actor_type, status, error_code, created_at, finished_at)
				VALUES ($1, $2, $3, $4,
					CASE WHEN $5 = 'wrong_type' THEN 'stop' ELSE 'restart' END,
					CASE WHEN $5 = 'member' THEN 'user' ELSE 'system' END,
					CASE WHEN $5 = 'deferred' THEN 'failed' ELSE 'succeeded' END,
					CASE WHEN $5 = 'deferred' THEN 'IDLE_RESTART_DEFERRED' ELSE '' END,
					CASE WHEN $5 = 'historical' THEN now() - interval '1 day' ELSE now() END, now())`,
					opID, inst.TenantID, inst.ProjectID, owner, mode)
				require.NoError(t, err)
			}
			_, err := f.exec(`UPDATE runtime_rollout_instances SET status='upgrading', operation_id=NULLIF($3,'')
			WHERE rollout_id=$1 AND instance_id=$2`, f.rollout, id, opID)
			require.NoError(t, err)
			want := f.old
			if mode == "succeeded" || mode == "deferred" {
				want = target
				before, err := f.row(id)
				require.NoError(t, err)
				f.checkRetryAuditRollback(id, before)
			}
			assert.Equal(t, want, f.previewRuntime(id), mode)
			f.action(id, "restart")
			f.lp.waitState(t, id, "running")
			assert.Equal(t, want, f.instanceRow(id).RuntimeVersionID, mode)
			f.sweep(f.now)
			tr, err := f.row(id)
			require.NoError(t, err)
			if mode == "succeeded" || mode == "deferred" {
				assert.Equal(t, "applied", tr.Status, mode)
				assert.False(t, tr.OperationID.Valid, mode)
				f.sweep(f.now)
				f.checkTransition(id, f.rollout, "forward", "upgrading", "pending", opID)
			} else {
				assert.Equal(t, "failed", tr.Status, mode)
				assert.Equal(t, 1, f.auditCount("clearStaleRuntimeRolloutInstance", id, "success"), mode)
			}
			assert.False(t, f.instanceRow(id).PendingRuntimeVersionID.Valid, mode)
		})
	}
}

func TestRuntimeRolloutReplaceDuringStop(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	id := f.create()
	first := f.begin("on_next_start", 100)
	f.sweep(f.now)
	f.change("cancel", http.StatusOK, "")
	var next string
	func() {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		f.action(id, "stop")
		next = f.begin("on_next_start", 100)
		f.sweep(f.now)
		require.Equal(t, first, f.instanceRow(id).PendingRuntimeVersionID.String)
		plan := f.lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(f.lp.w.super))
		expect(t, plan, http.StatusOK, "")
		require.Equal(t, "active", plan.str("status"))
		require.GreaterOrEqual(t, plan.body["progress"].(map[string]any)["remaining_eligible"].(float64), float64(1))
	}()
	f.lp.waitState(t, id, "stopped")
	f.sweep(f.now)
	require.Equal(t, next, f.instanceRow(id).PendingRuntimeVersionID.String)
	require.Equal(t, f.rollout, f.instanceRow(id).LastRuntimeRolloutID)
	f.action(id, "start")
	f.waitApplied(id, next)
}

func TestRuntimeRolloutRepublishDuringRestart(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"cancel_first", "publish_first", "active", "pause_cancel", "pause_sweep_cancel", "pause_resume_cancel"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, images, img, _, id := stoppedRolloutImage(t)
			lp := f.lp
			f.action(id, "start")
			lp.waitState(t, id, "running")
			f.active(id, nil, false)
			target := f.begin("when_idle", 100)
			build, _ := images.seedBuild(img, 1, target)
			images.recordPass(build, target)
			expect(t, lp.c.do(http.MethodPost, "/custom-images/"+img+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"jq", "git"}}}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA)), http.StatusCreated, "")
			alternate, _ := images.seedBuild(img, 2, f.old)
			images.recordPass(alternate, f.old)
			func() {
				f.node.mu.Lock()
				defer f.node.mu.Unlock()
				f.sweep(f.now)
				row, err := f.row(id)
				require.NoError(t, err)
				require.Equal(t, "upgrading", row.Status)
				switch mode {
				case "cancel_first":
					f.change("cancel", http.StatusOK, "")
				case "pause_cancel", "pause_sweep_cancel", "pause_resume_cancel":
					f.change("pause", http.StatusOK, "")
				}
				images.publish(img, 2)
				if mode == "publish_first" {
					f.change("cancel", http.StatusOK, "")
				}
			}()
			lp.waitState(t, id, "running")
			require.Equal(t, f.old, f.instanceRow(id).RuntimeVersionID)
			lp.built.RuntimeRollouts.SetImageBuilds(true, nil)
			switch mode {
			case "pause_sweep_cancel":
				f.sweep(f.now)
				f.change("cancel", http.StatusOK, "")
			case "pause_resume_cancel":
				f.change("resume", http.StatusOK, "")
				f.change("cancel", http.StatusOK, "")
			case "pause_cancel":
				f.change("cancel", http.StatusOK, "")
			}
			f.sweep(f.now)
			f.sweep(f.now)
			row, err := f.row(id)
			require.NoError(t, err)
			if mode != "active" {
				require.Equal(t, "pending", row.Status)
				require.Equal(t, target, f.instanceRow(id).PendingRuntimeVersionID.String)
			} else {
				require.Equal(t, "waiting_image", row.Status)
			}
			require.Equal(t, 1, images.count("SELECT count(*) FROM custom_image_builds WHERE custom_image_id=$1 AND revision=2 AND runtime_version_id=$2 AND status='queued'", img, target))
			images.exec("UPDATE custom_image_builds SET status='succeeded', image_ref=$3, verification_status='skipped', finished_at=now() WHERE custom_image_id=$1 AND revision=2 AND runtime_version_id=$2", img, target, fakeDigestImage())
			f.sweep(f.now)
			require.Equal(t, target, f.previewRuntime(id))
			f.action(id, "restart")
			f.waitApplied(id, target)
			require.Equal(t, 1, images.count("SELECT count(*) FROM custom_image_builds WHERE id=$1 AND custom_image_id=$2 AND revision=2 AND runtime_version_id=$3", f.instanceRow(id).CustomImageBuildID.String, img, target))
		})
	}
}

func TestRuntimeRolloutCancelledFailureTakeover(t *testing.T) {
	t.Parallel()
	f, images, img, _, id := stoppedRolloutImage(t)
	lp := f.lp
	f.action(id, "start")
	lp.waitState(t, id, "running")
	f.active(id, nil, false)
	target := f.begin("when_idle", 100)
	owner := f.rollout
	build, _ := images.seedBuild(img, 1, target)
	images.recordPass(build, target)
	func() {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		f.sweep(f.now)
		f.change("cancel", http.StatusOK, "")
		images.exec(`UPDATE tenants SET t3_policy='{"allowed_clients":["remote"]}' WHERE id=$1`, lp.w.tenantA)
	}()
	lp.waitState(t, id, "failed")
	images.exec("UPDATE tenants SET t3_policy='{}' WHERE id=$1", lp.w.tenantA)
	f.sweep(f.now)
	tr, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, "failed", tr.Status)
	require.True(t, tr.OperationID.Valid)
	expect(t, lp.c.do(http.MethodPost, "/custom-images/"+img+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"jq", "git"}}}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA)), http.StatusCreated, "")
	alternate, _ := images.seedBuild(img, 2, f.old)
	images.recordPass(alternate, f.old)
	images.publish(img, 2)
	f.action(id, "retry")
	lp.waitState(t, id, "running")
	require.Equal(t, f.old, f.instanceRow(id).RuntimeVersionID)
	require.Equal(t, target, f.instanceRow(id).PendingRuntimeVersionID.String)
	f.replaceWithIdleRollout(target)
	f.sweep(f.now)
	require.Equal(t, f.rollout, f.instanceRow(id).LastRuntimeRolloutID)
	require.Equal(t, 1, images.count("SELECT count(*) FROM runtime_rollout_instances WHERE instance_id=$1 AND rollout_id=$2 AND status='failed' AND operation_id=$3", id, owner, tr.OperationID.String))
}

func TestRuntimeRolloutBlockedRepairCompatibility(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	lp := f.lp
	id := f.create()
	f.active(id, nil, false)
	bad := createPublishedRuntime(t, lp.c, lp.w.super, fakeDigestImage(), map[string]any{"t3_v2_migrations": []int{1}})
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+bad+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
	_, err := f.exec(`UPDATE agent_instances SET t3_recorded_migrations='[{"id":1,"name":"m1"},{"id":2,"name":"m2"}]'::jsonb WHERE id=$1`, id)
	require.NoError(t, err)
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+f.old+":block", map[string]any{"reason": "security fix"}, bearer(lp.w.super)), http.StatusOK, "")
	f.sweep(f.now)
	inst := f.instanceRow(id)
	require.False(t, inst.PendingRuntimeVersionID.Valid)
	require.Equal(t, "running", inst.State)
	require.Equal(t, 0, f.auditCount("upgradeBlockedRuntime", id, "success"))
	good := createPublishedRuntime(t, lp.c, lp.w.super, fakeDigestImage(), map[string]any{"t3_v2_migrations": []int{1, 2}})
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+good+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
	f.sweep(f.now)
	lp.waitState(t, id, "running")
	require.Equal(t, good, f.instanceRow(id).RuntimeVersionID)
	require.Equal(t, 1, f.auditCount("upgradeBlockedRuntime", id, "success"))
}

func TestRuntimeRolloutReplaceDuringImageBuild(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"cancel_first", "publish_first", "active_idle", "waiting_only", "metadata_changed", "default_changed", "repeat", "manual", "build_disabled", "stale_before"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, images, img, previous, id := stoppedRolloutImage(t)
			lp := f.lp
			if mode == "active_idle" {
				f.action(id, "start")
				lp.waitState(t, id, "running")
				f.active(id, nil, false)
			}
			target := f.begin("on_next_start", 100)
			if mode != "waiting_only" {
				build, _ := images.seedBuild(img, 1, target)
				images.recordPass(build, target)
			}
			f.sweep(f.now)
			before := f.instanceRow(id)
			if mode == "waiting_only" {
				require.False(t, before.PendingRuntimeVersionID.Valid)
			} else {
				require.Equal(t, target, before.PendingRuntimeVersionID.String)
			}
			cancelFirst := mode != "publish_first" && mode != "waiting_only"
			if cancelFirst {
				f.change("cancel", http.StatusOK, "")
			}
			expect(t, lp.c.do(http.MethodPost, "/custom-images/"+img+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"jq", "git"}}}, bearer(lp.w.adminA), tenantHeader(lp.w.slugA)), http.StatusCreated, "")
			alternate, _ := images.seedBuild(img, 2, f.old)
			images.recordPass(alternate, f.old)
			images.publish(img, 2)
			if !cancelFirst {
				f.change("cancel", http.StatusOK, "")
			}
			if mode == "stale_before" {
				images.exec("UPDATE runtime_versions SET metadata_revision=metadata_revision+1 WHERE id=$1", target)
			}
			lp.built.RuntimeRollouts.SetImageBuilds(mode != "build_disabled", nil)
			ensures := f.node.count(f.node.ensures, id)
			f.replaceWithIdleRollout(target)
			f.sweep(f.now)
			if mode == "repeat" {
				f.change("cancel", http.StatusOK, "")
				f.replaceWithIdleRollout(target)
				f.sweep(f.now)
			}
			f.sweep(f.now)
			got := f.instanceRow(id)
			row, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, f.old, f.previewRuntime(id))
			require.Equal(t, before.State, got.State)
			require.Equal(t, ensures, f.node.count(f.node.ensures, id))
			if mode == "build_disabled" {
				require.Zero(t, images.count("SELECT count(*) FROM custom_image_builds WHERE custom_image_id=$1 AND revision=2 AND runtime_version_id=$2", img, target))
			}
			if mode == "waiting_only" || mode == "stale_before" {
				require.Equal(t, "waiting_image", row.Status)
				require.False(t, got.PendingRuntimeVersionID.Valid)
			} else {
				require.Equal(t, "pending", row.Status)
				require.Equal(t, target, got.PendingRuntimeVersionID.String)
				require.Equal(t, f.rollout, got.LastRuntimeRolloutID)
				require.Greater(t, got.RuntimeVersionMutationSeq, before.RuntimeVersionMutationSeq)
				require.Equal(t, got.RuntimeVersionMutationSeq, row.AppliedMutationSeq)
				require.Equal(t, previous, row.PreviousCustomImageBuildID.String)
				require.Equal(t, before.Image, row.PreviousImage)
				require.Equal(t, before.CustomImageID, row.PreviousCustomImageID)
				require.Equal(t, f.old, row.PreviousRuntimeVersionID.String)
				require.Equal(t, 1, images.count("SELECT count(*) FROM runtime_rollout_instances WHERE instance_id=$1 AND rollout_id=$2 AND status='superseded'", id, before.LastRuntimeRolloutID))
			}
			if mode != "active_idle" {
				f.change("cancel", http.StatusOK, "")
			}
			switch mode {
			case "manual":
				manual := createPublishedRuntime(t, lp.c, lp.w.super, fakeDigestImage(), nil)
				build, _ := images.seedBuild(img, 2, manual)
				images.recordPass(build, manual)
				expect(t, lp.c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"runtime_version_id": manual}, bearer(lp.w.memberA), tenantHeader(lp.w.slugA)), http.StatusOK, "")
				f.sweep(f.now)
				changed := f.instanceRow(id)
				require.Empty(t, changed.LastRuntimeRolloutID)
				require.Greater(t, changed.RuntimeVersionMutationSeq, got.RuntimeVersionMutationSeq)
				require.Equal(t, manual, f.previewRuntime(id))
				f.action(id, "start")
				lp.waitState(t, id, "running")
				require.Equal(t, build, f.instanceRow(id).CustomImageBuildID.String)
				return
			case "build_disabled":
				lp.built.RuntimeRollouts.SetImageBuilds(true, nil)
				f.sweep(f.now)
			case "metadata_changed":
				images.exec("UPDATE runtime_versions SET metadata_revision=metadata_revision+1 WHERE id=$1", target)
			case "default_changed":
				expect(t, lp.c.do(http.MethodPost, "/runtimes/"+f.old+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
			}
			require.Equal(t, 1, images.count("SELECT count(*) FROM custom_image_builds WHERE custom_image_id=$1 AND revision=2 AND runtime_version_id=$2 AND status='queued'", img, target))
			images.exec("UPDATE custom_image_builds SET status='succeeded', image_ref=$3, verification_status='skipped', finished_at=now() WHERE custom_image_id=$1 AND revision=2 AND runtime_version_id=$2", img, target, fakeDigestImage())
			f.sweep(f.now)
			require.Equal(t, 1, f.auditCount("rebuildCustomImage", img, "success"))
			switch mode {
			case "metadata_changed", "default_changed", "stale_before":
				require.Equal(t, 1, f.auditCount("clearStaleRuntimeRolloutInstance", id, "success"))
				require.False(t, f.instanceRow(id).PendingRuntimeVersionID.Valid)
				require.Equal(t, f.old, f.previewRuntime(id))
				return
			case "waiting_only":
				require.False(t, f.instanceRow(id).PendingRuntimeVersionID.Valid)
				require.Equal(t, f.old, f.previewRuntime(id))
				return
			}
			if mode != "active_idle" {
				require.Equal(t, target, f.previewRuntime(id))
				f.action(id, "start")
			}
			f.waitApplied(id, target)
			require.Equal(t, 1, images.count("SELECT count(*) FROM custom_image_builds WHERE id=$1 AND custom_image_id=$2 AND revision=2 AND runtime_version_id=$3", f.instanceRow(id).CustomImageBuildID.String, img, target))
		})
	}
}

func TestRuntimeRolloutReplaceLockedOwner(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	id := f.create()
	f.action(id, "stop")
	f.lp.waitState(t, id, "stopped")
	target := f.begin("on_next_start", 100)
	f.sweep(f.now)
	before := f.instanceRow(id)
	require.Equal(t, target, before.PendingRuntimeVersionID.String)
	f.change("cancel", http.StatusOK, "")
	f.replaceWithIdleRollout(target)
	require.NoError(t, f.db.WithPlatformScope(t.Context(), func(q *sqlc.Queries) error {
		if _, err := q.LockRuntimeRollout(t.Context(), before.LastRuntimeRolloutID); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := f.lp.built.RuntimeRollouts.Sweep(ctx, f.now); err != nil {
			return err
		}
		locked := f.instanceRow(id)
		assert.Equal(t, before.RuntimeVersionMutationSeq, locked.RuntimeVersionMutationSeq)
		assert.Equal(t, before.LastRuntimeRolloutID, locked.LastRuntimeRolloutID)
		return nil
	}))
	f.sweep(f.now)
	after := f.instanceRow(id)
	require.Equal(t, f.rollout, after.LastRuntimeRolloutID)
	require.Equal(t, target, after.PendingRuntimeVersionID.String)
	require.Greater(t, after.RuntimeVersionMutationSeq, before.RuntimeVersionMutationSeq)
}

func TestRuntimeRolloutCanaryFailureCleanup(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	lp := f.lp
	failed := []string{f.create(), f.create(), f.create()}
	for _, id := range failed {
		f.active(id, nil, false)
	}
	held := f.create()
	f.active(held, nil, true)
	target := f.begin("canary", 100)
	func() {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		f.sweep(f.now)
		_, err := f.exec(`UPDATE tenants SET t3_policy='{"allowed_clients":["remote"]}' WHERE id=$1`, lp.w.tenantA)
		require.NoError(t, err)
	}()
	for _, id := range failed {
		lp.waitState(t, id, "failed")
		require.Equal(t, target, f.instanceRow(id).PendingRuntimeVersionID.String)
	}
	_, err := f.exec("UPDATE tenants SET t3_policy='{}' WHERE id=$1", lp.w.tenantA)
	require.NoError(t, err)
	assert.Equal(t, f.old, f.previewRuntime(failed[1]))
	f.action(failed[1], "retry")
	lp.waitState(t, failed[1], "running")
	assert.Equal(t, f.old, f.instanceRow(failed[1]).RuntimeVersionID)
	func() {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		f.action(failed[2], "retry")
		f.sweep(f.now)
	}()
	lp.waitState(t, failed[2], "running")
	r := lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(lp.w.super))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, "paused", r.str("status"))
	require.Equal(t, "failure_threshold_exceeded", r.str("pause_reason"))
	require.Equal(t, target, f.instanceRow(held).PendingRuntimeVersionID.String)
	for _, id := range failed {
		tr, err := f.row(id)
		require.NoError(t, err)
		require.Equal(t, "failed", tr.Status)
		require.True(t, tr.OperationID.Valid)
		inst := f.instanceRow(id)
		assert.False(t, inst.PendingRuntimeVersionID.Valid)
		require.Equal(t, f.rollout, inst.LastRuntimeRolloutID)
		require.Equal(t, tr.AppliedMutationSeq, inst.RuntimeVersionMutationSeq)
		assert.Equal(t, 1, f.auditCount("clearStaleRuntimeRolloutInstance", id, "success"))
	}
	f.change("cancel", http.StatusOK, "")
	f.action(failed[0], "retry")
	lp.waitState(t, failed[0], "running")
	require.Equal(t, f.old, f.instanceRow(failed[0]).RuntimeVersionID)
	require.Equal(t, target, f.previewRuntime(held))
	assert.Equal(t, f.old, f.previewRuntime(failed[2]))
	f.action(failed[2], "restart")
	lp.waitState(t, failed[2], "running")
	assert.Equal(t, f.old, f.instanceRow(failed[2]).RuntimeVersionID)
}

func TestRuntimeRolloutPausedRestart(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"sweep", "cancel", "resume_cancel"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			lp := f.lp
			early := []string{f.create(), f.create(), f.create()}
			for _, id := range early {
				f.active(id, nil, false)
			}
			held := f.create()
			f.active(held, nil, true)
			node, targetID, _ := lp.setupFakeNode(t)
			f.target = targetID
			late := f.create()
			f.active(late, nil, false)
			target := f.begin("canary", 100)
			func() {
				node.mu.Lock()
				defer node.mu.Unlock()
				func() {
					f.node.mu.Lock()
					defer f.node.mu.Unlock()
					f.sweep(f.now)
					_, err := f.exec(`UPDATE tenants SET t3_policy='{"allowed_clients":["remote"]}' WHERE id=$1`, lp.w.tenantA)
					require.NoError(t, err)
				}()
				for _, id := range early {
					lp.waitState(t, id, "failed")
				}
				f.sweep(f.now)
				plan := lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(lp.w.super))
				expect(t, plan, http.StatusOK, "")
				require.Equal(t, "paused", plan.str("status"))
				require.Equal(t, "failure_threshold_exceeded", plan.str("pause_reason"))
			}()
			lp.waitState(t, late, "failed")
			_, err := f.exec("UPDATE tenants SET t3_policy='{}' WHERE id=$1", lp.w.tenantA)
			require.NoError(t, err)
			before, err := f.row(late)
			require.NoError(t, err)
			require.Equal(t, "upgrading", before.Status)
			require.True(t, before.OperationID.Valid)
			require.Equal(t, target, f.instanceRow(late).PendingRuntimeVersionID.String)
			switch mode {
			case "sweep":
				f.sweep(f.now)
				f.sweep(f.now)
				require.Equal(t, f.old, f.previewRuntime(held))
			case "resume_cancel":
				f.change("resume", http.StatusOK, "")
			}
			if mode != "sweep" {
				f.change("cancel", http.StatusOK, "")
			}
			tr, err := f.row(late)
			require.NoError(t, err)
			assert.Equal(t, "failed", tr.Status)
			assert.Equal(t, before.OperationID, tr.OperationID)
			assert.Equal(t, before.AppliedMutationSeq+1, tr.AppliedMutationSeq)
			assert.False(t, f.instanceRow(late).PendingRuntimeVersionID.Valid)
			assert.Equal(t, 1, f.auditCount("clearStaleRuntimeRolloutInstance", late, "success"))
			f.checkTransition(late, f.rollout, "forward", "upgrading", "failed", before.OperationID.String)
			if mode == "sweep" {
				f.change("cancel", http.StatusOK, "")
			}
			assert.Equal(t, target, f.previewRuntime(held))
			assert.Equal(t, f.old, f.previewRuntime(late))
			f.action(late, "retry")
			lp.waitState(t, late, "running")
			assert.Equal(t, f.old, f.instanceRow(late).RuntimeVersionID)
		})
	}
}

func TestRuntimeRolloutPausedProgress(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	id, held := f.create(), f.create()
	f.active(id, nil, false)
	f.active(held, nil, true)
	target := f.begin("when_idle", 100)
	f.sweep(f.now)
	f.lp.waitState(t, id, "running")
	require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
	f.change("pause", http.StatusOK, "")
	f.active(held, nil, false)
	count := f.node.count(f.node.ensures, held)
	require.NoError(t, f.db.WithPlatformScope(t.Context(), func(q *sqlc.Queries) error {
		if _, err := q.LockInstance(t.Context(), sqlc.LockInstanceParams{TenantID: f.lp.w.tenantA, ID: held}); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		return f.lp.built.RuntimeRollouts.Sweep(ctx, f.now)
	}))
	tr, err := f.row(id)
	require.NoError(t, err)
	assert.Equal(t, "applied", tr.Status)
	require.Equal(t, target, f.instanceRow(held).PendingRuntimeVersionID.String)
	require.Equal(t, count, f.node.count(f.node.ensures, held))
	require.Equal(t, f.old, f.previewRuntime(held))
}

func TestRuntimeRolloutCancelledPurge(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"pending", "waiting_image", "upgrading", "failed"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			var f *rolloutFixture
			var id string
			if status == "waiting_image" {
				f, _, _, _, id = stoppedRolloutImage(t)
			} else {
				f = newRolloutFixture(t)
				id = f.create()
			}
			lp := f.lp
			if status == "upgrading" || status == "failed" {
				f.active(id, nil, false)
				f.begin("when_idle", 100)
				func() {
					f.node.mu.Lock()
					defer f.node.mu.Unlock()
					f.sweep(f.now)
					f.change("cancel", http.StatusOK, "")
					_, err := f.exec(`UPDATE tenants SET t3_policy='{"allowed_clients":["remote"]}' WHERE id=$1`, lp.w.tenantA)
					require.NoError(t, err)
				}()
				lp.waitState(t, id, "failed")
				_, err := f.exec("UPDATE tenants SET t3_policy='{}' WHERE id=$1", lp.w.tenantA)
				require.NoError(t, err)
				if status == "failed" {
					f.sweep(f.now)
				}
			} else {
				f.begin("on_next_start", 100)
				f.sweep(f.now)
				f.change("cancel", http.StatusOK, "")
			}
			tr, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, status, tr.Status)
			progress := func() float64 {
				t.Helper()
				r := lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(lp.w.super))
				expect(t, r, http.StatusOK, "")
				return r.body["progress"].(map[string]any)[status].(float64)
			}
			before := progress()
			require.GreaterOrEqual(t, before, float64(1))
			expect(t, lp.c.do(http.MethodDelete, "/instances/"+id, nil, bearer(lp.w.memberA), tenantHeader(lp.w.slugA)), http.StatusAccepted, "")
			eventually(t, "instance purged", func() bool { return lp.instance(lp.w.memberA, id).status == http.StatusNotFound })
			f.sweep(f.now)
			after, err := f.row(id)
			require.NoError(t, err)
			if status == "failed" {
				require.Equal(t, "failed", after.Status)
				require.Equal(t, tr.OperationID, after.OperationID)
			} else {
				assert.Equal(t, "superseded", after.Status)
				f.checkTransition(id, f.rollout, "forward", status, "superseded", tr.OperationID.String)
			}
			require.NoError(t, f.db.WithPlatformScope(t.Context(), func(q *sqlc.Queries) error {
				rows, err := q.ListCancelledRolloutChanges(t.Context(), sqlc.ListCancelledRolloutChangesParams{
					AfterRollout: f.rollout, TenantID: lp.w.tenantA, MaxRows: 1,
				})
				if err == nil && len(rows) > 0 {
					assert.NotEqual(t, f.rollout, rows[0].RolloutID)
				}
				return err
			}))
			if status == "failed" {
				require.Equal(t, before, progress())
			} else {
				require.Equal(t, before-1, progress())
			}
		})
	}
}

func (f *rolloutFixture) checkTransition(id, rollout, phase, from, to, op string) {
	f.t.Helper()
	n := (imageFixture{t: f.t, lp: f.lp}).count(`SELECT count(*) FROM audit_logs
		WHERE tenant_id=$1 AND resource_type='instance' AND resource_id=$2
		  AND actor_type='system' AND actor_id='system' AND result='success'
		  AND action='reconcileRuntimeRolloutInstance' AND params_digest->>'rollout_id'=$3
		  AND params_digest->>'phase'=$4 AND params_digest->>'from_status'=$5
		  AND params_digest->>'to_status'=$6 AND params_digest->>'reason'<>''
		  AND ($7='' OR params_digest->>'operation_id'=$7)`,
		f.lp.w.tenantA, id, rollout, phase, from, to, op)
	assert.Equal(f.t, 1, n, "%s %s -> %s", phase, from, to)
}

func TestRuntimeRolloutPausedMemberProgress(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	lp := f.lp
	stopped := func() string {
		t.Helper()
		id := f.create()
		f.action(id, "stop")
		lp.waitState(t, id, "stopped")
		return id
	}
	applied, failed, held, overridden, purged := stopped(), stopped(), stopped(), stopped(), stopped()
	target := f.begin("on_next_start", 100)
	f.sweep(f.now)
	progress := func(status string) map[string]any {
		t.Helper()
		resp := lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(lp.w.super))
		expect(t, resp, http.StatusOK, "")
		require.Equal(t, status, resp.str("status"))
		return resp.body["progress"].(map[string]any)
	}
	before := progress("active")
	f.action(applied, "start")
	lp.waitState(t, applied, "running")
	f.node.failEnsure.Store(true)
	f.action(failed, "start")
	lp.waitState(t, failed, "failed")
	f.node.failEnsure.Store(false)
	for _, id := range []string{applied, failed} {
		got := f.instanceRow(id)
		require.Equal(t, target, got.RuntimeVersionID)
		require.False(t, got.PendingRuntimeVersionID.Valid)
	}
	expect(t, lp.c.do(http.MethodPost, "/instances/"+overridden+":upgrade", map[string]any{"runtime_version_id": target}, bearer(lp.w.memberA), tenantHeader(lp.w.slugA)), http.StatusOK, "")
	require.Empty(t, f.instanceRow(overridden).LastRuntimeRolloutID)
	expect(t, lp.c.do(http.MethodDelete, "/instances/"+purged, nil, bearer(lp.w.memberA), tenantHeader(lp.w.slugA)), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(lp.w.memberA, purged).status == http.StatusNotFound })

	f.change("pause", http.StatusOK, "")
	count := f.node.count(f.node.ensures, held)
	paused := progress("paused")
	failing := service.NewRuntimeRolloutService(auditFailureStore{Store: f.db, resourceID: max(applied, failed, purged, overridden)}, nil, nil, audit.NewRecorder(clock.Real{}), discard)
	assert.ErrorIs(t, failing.Sweep(t.Context(), f.now), errAuditUnavailable)
	assert.Equal(t, paused, progress("paused"))
	for _, id := range []string{applied, failed, overridden, purged} {
		assert.Zero(t, f.auditCount("reconcileRuntimeRolloutInstance", id, "success"))
	}
	f.sweep(f.now)
	f.sweep(f.now)
	require.Equal(t, count, f.node.count(f.node.ensures, held))
	for id, want := range map[string]string{
		applied: "applied", failed: "failed", held: "pending", overridden: "superseded", purged: "superseded",
	} {
		row, err := f.row(id)
		require.NoError(t, err)
		assert.Equal(t, want, row.Status)
	}
	f.checkTransition(applied, f.rollout, "forward", "pending", "applied", f.instanceRow(applied).LastEnsureOpID.String)
	failedEnsure := f.instanceRow(failed).LastEnsureOpID
	require.True(t, failedEnsure.Valid)
	f.checkRolloutEvidence(failed, "forward", "pending", "failed", "runtime_apply_failed", failedEnsure.String)
	for _, id := range []string{overridden, purged} {
		f.checkTransition(id, f.rollout, "forward", "pending", "superseded", "")
	}
	assert.Zero(t, f.auditCount("reconcileRuntimeRolloutInstance", held, "success"))
	after := progress("paused")
	assert.Equal(t, before["pending"].(float64)-4, after["pending"])
	assert.Equal(t, before["applied"].(float64)+1, after["applied"])
	assert.Equal(t, before["failed"].(float64)+1, after["failed"])
	require.Equal(t, f.old, f.previewRuntime(held))
	require.Equal(t, target, f.previewRuntime(overridden))
}

func (f *rolloutFixture) checkRetryAuditRollback(id string, before sqlc.RuntimeRolloutInstance) {
	f.t.Helper()
	ctx := f.t.Context()
	inst := f.instanceRow(id)
	failing := auditFailureStore{Store: f.db, resourceID: id, action: "reconcileRuntimeRolloutInstance"}
	err := failing.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		_, _, err := lifecycle.ApplyPending(ctx, q, inst)
		return err
	})
	require.ErrorIs(f.t, err, errAuditUnavailable)
	row, err := f.row(id)
	require.NoError(f.t, err)
	require.Equal(f.t, before, row)
	current := f.instanceRow(id)
	require.Equal(f.t, inst.RuntimeVersionID, current.RuntimeVersionID)
	require.Equal(f.t, inst.PendingRuntimeVersionID, current.PendingRuntimeVersionID)
	require.Equal(f.t, inst.RuntimeVersionMutationSeq, current.RuntimeVersionMutationSeq)
}

func TestRuntimeRolloutDispatchAuditRollback(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	id := f.create()
	f.active(id, nil, true)
	target := f.begin("when_idle", 100)
	f.sweep(f.now)
	before, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, "pending", before.Status)
	f.active(id, nil, false)
	ctx := t.Context()
	var attempted string
	failing := auditFailureStore{Store: f.db, resourceID: id, action: "reconcileRuntimeRolloutInstance", onReject: func(tx pgx.Tx) {
		row, err := sqlc.New(tx).GetRuntimeRolloutInstance(ctx, sqlc.GetRuntimeRolloutInstanceParams{TenantID: before.TenantID, RolloutID: f.rollout, InstanceID: id})
		require.NoError(t, err)
		require.Equal(t, "upgrading", row.Status)
		attempted = row.OperationID.String
		var queued, claimed bool
		require.NoError(t, tx.QueryRow(ctx, `SELECT
            EXISTS(SELECT 1 FROM river_job WHERE args->>'operation_id'=$1),
            EXISTS(SELECT 1 FROM capability_drain_holders WHERE instance_id=$2 AND restart_op_id=$1 AND release_requested_at IS NULL)`,
			attempted, id).Scan(&queued, &claimed))
		assert.True(t, queued)
		assert.True(t, claimed)
	}}
	lc := f.lp.built.Lifecycle
	svc := service.NewRuntimeRolloutService(failing, lc.Queue, nil, audit.NewRecorder(clock.Real{}), discard)
	svc.SetActivity(lc.Controller)
	svc.SetIdleDrainer(lc.Controller)
	require.ErrorIs(t, svc.Sweep(ctx, f.now), errAuditUnavailable)
	require.NotEmpty(t, attempted)
	after, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, before, after)
	count := (imageFixture{t: t, lp: f.lp}).count
	assert.Zero(t, count("SELECT count(*) FROM operations WHERE id=$1", attempted))
	assert.Zero(t, count("SELECT count(*) FROM river_job WHERE args->>'operation_id'=$1", attempted))
	assert.Zero(t, count("SELECT count(*) FROM capability_drain_holders WHERE instance_id=$1 AND release_requested_at IS NULL", id))
	assert.Zero(t, f.auditCount("rolloutRestartInstance", id, "success"))
	assert.Zero(t, f.auditCount("reconcileRuntimeRolloutInstance", id, "success"))
	f.sweep(f.now)
	f.waitApplied(id, target)
	f.sweep(f.now)
	row, err := f.row(id)
	require.NoError(t, err)
	require.True(t, row.OperationID.Valid)
	require.NotEqual(t, attempted, row.OperationID.String)
	f.checkTransition(id, f.rollout, "forward", "pending", "upgrading", row.OperationID.String)
	assert.Equal(t, 1, f.auditCount("rolloutRestartInstance", id, "success"))
}

func TestRuntimeRolloutIncompatibleAfterTracking(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"pending", "waiting_image"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			var f *rolloutFixture
			var id string
			if status == "waiting_image" {
				f, _, _, _, id = stoppedRolloutImage(t)
			} else {
				f = newRolloutFixture(t)
				id = f.create()
			}
			f.begin("on_next_start", 100)
			f.sweep(f.now)
			before, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, status, before.Status)
			_, err = f.exec(`UPDATE agent_instances SET t3_recorded_migrations='[{"id":1,"name":"m1"}]'::jsonb WHERE id=$1`, id)
			require.NoError(t, err)
			f.sweep(f.now)
			f.sweep(f.now)
			after, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, "superseded", after.Status)
			require.False(t, f.instanceRow(id).PendingRuntimeVersionID.Valid)
			require.Equal(t, 1, f.auditCount("skipIncompatibleRuntimeRolloutInstance", id, "success"))
			f.checkTransition(id, f.rollout, "forward", status, "superseded", "")
		})
	}
}

func (f *rolloutFixture) checkRolloutEvidence(id, phase, from, to, reason, op string) {
	f.t.Helper()
	f.checkTransition(id, f.rollout, phase, from, to, "")
	count := (imageFixture{t: f.t, lp: f.lp}).count
	assert.Equal(f.t, 1, count(`SELECT count(*) FROM audit_logs
        WHERE tenant_id=$1 AND resource_id=$2 AND action='reconcileRuntimeRolloutInstance'
          AND params_digest->>'rollout_id'=$3 AND params_digest->>'phase'=$8
          AND params_digest->>'from_status'=$4 AND params_digest->>'to_status'=$5
          AND params_digest->>'reason'=$6 AND params_digest->>'operation_id' IS NOT DISTINCT FROM NULLIF($7::text,'')`,
		f.lp.w.tenantA, id, f.rollout, from, to, reason, op, phase), "%s -> %s: %s", from, to, reason)
}

func TestRuntimeRolloutRollbackMemberOperationAudit(t *testing.T) {
	t.Parallel()
	for _, strategy := range []string{"on_next_start", "when_idle"} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			f.active(id, nil, false)
			target := f.begin(strategy, 100)
			f.sweep(f.now)
			if strategy == "when_idle" {
				f.waitApplied(id, target)
			}
			before, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, strategy == "when_idle", before.OperationID.Valid)
			ctx := auth.WithIdentity(t.Context(), auth.Identity{UserID: mustUserID(t, f.lp.c, f.lp.w.super), IsSuperAdmin: true})
			svc := service.NewRuntimeRolloutService(auditFailureStore{Store: f.db, resourceID: id, action: "reconcileRuntimeRolloutInstance"}, nil, nil, audit.NewRecorder(clock.Real{}), discard)
			func() {
				f.node.mu.Lock()
				defer f.node.mu.Unlock()
				f.action(id, "stop")
				var stop sqlc.Operation
				require.NoError(t, f.db.WithTenant(ctx, before.TenantID, "", func(q *sqlc.Queries) error {
					var err error
					stop, err = q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: before.TenantID, InstanceID: id})
					return err
				}))
				require.Equal(t, lifecycle.OpStop, stop.Type)
				require.NotEmpty(t, stop.ID)
				require.NotEqual(t, before.OperationID.String, stop.ID)
				_, err = svc.Rollback(ctx, f.rollout, "audit rollback test")
				require.ErrorIs(t, err, errAuditUnavailable)
				unchanged, err := f.row(id)
				require.NoError(t, err)
				require.Equal(t, before, unchanged)
				require.Zero(t, f.auditCount("rollbackRuntimeRollout", f.rollout, "success"))

				f.change("rollback", http.StatusOK, "")
				f.sweep(f.now)
				f.sweep(f.now)
				waiting, err := f.row(id)
				require.NoError(t, err)
				require.Equal(t, "waiting_active_op", waiting.RollbackState)
				require.False(t, waiting.RollbackOperationID.Valid)
				require.Equal(t, before.OperationID, waiting.OperationID)
				from := ""
				if strategy == "when_idle" {
					from = "pending"
				}
				f.checkRolloutEvidence(id, "rollback", from, "waiting_active_op", "active_operation", stop.ID)

				deadline := f.now.Add(25 * time.Hour)
				require.ErrorIs(t, svc.Sweep(ctx, deadline), errAuditUnavailable)
				unchanged, err = f.row(id)
				require.NoError(t, err)
				require.Equal(t, waiting, unchanged)
				f.sweep(deadline)
				f.sweep(deadline)
				failed, err := f.row(id)
				require.NoError(t, err)
				require.Equal(t, "failed", failed.RollbackState)
				require.False(t, failed.RollbackOperationID.Valid)
				require.Equal(t, before.OperationID, failed.OperationID)
				f.checkRolloutEvidence(id, "rollback", "waiting_active_op", "failed", "operation_timeout_manual_recovery", stop.ID)
			}()
			f.lp.waitState(t, id, "stopped")
		})
	}
}

func TestRuntimeRolloutPrepareFailureAudit(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	f.lp.built.Lifecycle.Controller.SetRegistryAuth(func(_ context.Context, inst sqlc.AgentInstance) (*provider.RegistryAuth, error) {
		if inst.LastRuntimeRolloutID != "" {
			return nil, errors.New("test registry unavailable")
		}
		return nil, nil
	})
	id := f.create()
	f.action(id, "stop")
	f.lp.waitState(t, id, "stopped")
	prior := f.instanceRow(id).LastEnsureOpID
	require.True(t, prior.Valid)
	dispatched := f.node.count(f.node.ensures, id)
	target := f.begin("on_next_start", 100)
	f.sweep(f.now)
	before, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, "pending", before.Status)
	f.action(id, "start")
	f.lp.waitState(t, id, "failed")
	inst := f.instanceRow(id)
	require.Equal(t, target, inst.RuntimeVersionID)
	require.False(t, inst.PendingRuntimeVersionID.Valid)
	require.Equal(t, prior, inst.LastEnsureOpID)
	require.Equal(t, dispatched, f.node.count(f.node.ensures, id))
	ctx := t.Context()
	latest := func() sqlc.Operation {
		t.Helper()
		var op sqlc.Operation
		require.NoError(t, f.db.WithTenant(ctx, inst.TenantID, "", func(q *sqlc.Queries) error {
			var err error
			op, err = q.GetLatestOperation(ctx, sqlc.GetLatestOperationParams{TenantID: inst.TenantID, InstanceID: id})
			return err
		}))
		return op
	}
	op := latest()
	require.Equal(t, lifecycle.OpStart, op.Type)
	require.Equal(t, lifecycle.OpStatusFailed, op.Status)
	require.Equal(t, lifecycle.ReasonNodeUnavailable, op.ErrorCode)
	require.False(t, op.EnsureDispatched)
	require.NotEmpty(t, op.ID)
	require.NotEqual(t, prior.String, op.ID)
	require.Equal(t, inst.StateChangedAt, op.FinishedAt)
	failing := service.NewRuntimeRolloutService(auditFailureStore{Store: f.db, resourceID: id, action: "reconcileRuntimeRolloutInstance"}, nil, nil, audit.NewRecorder(clock.Real{}), discard)
	require.ErrorIs(t, failing.Sweep(ctx, f.now), errAuditUnavailable)
	unchanged, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, before, unchanged)
	f.sweep(f.now)
	f.sweep(f.now)
	after, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, "failed", after.Status)
	require.False(t, after.OperationID.Valid)
	f.checkRolloutEvidence(id, "forward", "pending", "failed", "runtime_apply_failed", op.ID)

	f.change("rollback", http.StatusOK, "")
	f.sweep(f.now)
	scheduled, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, "scheduled_on_next_start", scheduled.RollbackReason)
	f.action(id, "retry")
	f.lp.waitState(t, id, "failed")
	retry := latest()
	require.Equal(t, lifecycle.OpRetry, retry.Type)
	require.Equal(t, lifecycle.OpStatusFailed, retry.Status)
	require.False(t, retry.EnsureDispatched)
	require.NotEqual(t, op.ID, retry.ID)
	failed := f.instanceRow(id)
	require.Equal(t, prior, failed.LastEnsureOpID)
	require.Equal(t, f.old, failed.RuntimeVersionID)
	require.False(t, failed.PendingRuntimeVersionID.Valid)
	assert.ErrorIs(t, failing.Sweep(ctx, f.now), errAuditUnavailable)
	unchanged, err = f.row(id)
	require.NoError(t, err)
	require.Equal(t, scheduled, unchanged)
	f.sweep(f.now)
	f.sweep(f.now)
	rolled, err := f.row(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", rolled.RollbackState)
	assert.Equal(t, retry.ID, rolled.RollbackOperationID.String)
	f.checkRolloutEvidence(id, "rollback", "rolling_back", "failed", "rollback_operation_failed", retry.ID)
}

func TestRuntimeRolloutOfflineRollbackAudit(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	id := f.create()
	f.active(id, nil, false)
	target := f.begin("when_idle", 100)
	f.sweep(f.now)
	f.waitApplied(id, target)
	before, err := f.row(id)
	require.NoError(t, err)
	require.True(t, before.OperationID.Valid)
	f.action(id, "stop")
	f.lp.waitState(t, id, "stopped")
	f.change("rollback", http.StatusOK, "")
	f.sweep(f.now)
	f.sweep(f.now)
	after, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, "rolled_back", after.RollbackState)
	require.Equal(t, before.OperationID, after.OperationID)
	require.False(t, after.RollbackOperationID.Valid)
	f.checkRolloutEvidence(id, "rollback", "", "pending", "rollback_requested", "")
	f.checkRolloutEvidence(id, "rollback", "pending", "rolling_back", "rollback_progress", "")
	f.checkRolloutEvidence(id, "rollback", "rolling_back", "rolled_back", "applied_while_offline", "")
}

func (f *rolloutFixture) actionAcrossSweep(id, action string) string {
	f.t.Helper()
	ctx := f.t.Context()
	inst := f.instanceRow(id)
	key := ids.New(ids.Operation)
	tx, err := f.db.Pool().Begin(ctx)
	require.NoError(f.t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(f.t, sqlc.New(tx).LockInstanceIdempotencyKey(ctx, sqlc.LockInstanceIdempotencyKeyParams{
		TenantID: inst.TenantID, UserID: inst.OwnerID, IdempotencyKey: key,
	}))
	done := make(chan response, 1)
	go func() {
		done <- f.lp.c.do(http.MethodPost, "/instances/"+id+":"+action, nil, bearer(f.lp.w.memberA), tenantHeader(f.lp.w.slugA),
			func(r *http.Request) { r.Header.Set("Idempotency-Key", key) })
	}()
	waitForBlockedSQLOn(f.t, f.db, "%LockInstanceIdempotencyKey%", 1)
	f.sweep(f.now)
	require.NoError(f.t, tx.Commit(ctx))
	select {
	case r := <-done:
		expect(f.t, r, http.StatusAccepted, "")
		return opOf(r)["id"].(string)
	case <-time.After(10 * time.Second):
		f.t.Fatal("member action did not resume after the rollout sweep")
		return ""
	}
}

func TestRuntimeRolloutMemberTransactionOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		failStart, failRetry bool
	}{
		{"start", false, false},
		{"retry", true, false},
		{"retry_failure", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			f.lp.built.Lifecycle.Controller.SetRegistryAuth(func(_ context.Context, inst sqlc.AgentInstance) (*provider.RegistryAuth, error) {
				if inst.LastRuntimeRolloutID != "" && tc.failStart && (inst.RuntimeVersionID != f.old || tc.failRetry) {
					return nil, errors.New("test registry unavailable")
				}
				return nil, nil
			})
			id := f.create()
			f.action(id, "stop")
			f.lp.waitState(t, id, "stopped")
			target := f.begin("on_next_start", 100)
			start := f.actionAcrossSweep(id, "start")
			failing := service.NewRuntimeRolloutService(auditFailureStore{Store: f.db, resourceID: id, action: "reconcileRuntimeRolloutInstance"}, nil, nil, audit.NewRecorder(clock.Real{}), discard)
			reconcile := func(runtimeID string, failed bool) sqlc.RuntimeRolloutInstance {
				t.Helper()
				state := "running"
				if failed {
					state = "failed"
				}
				f.lp.waitState(t, id, state)
				inst := f.instanceRow(id)
				require.Equal(t, runtimeID, inst.RuntimeVersionID)
				require.False(t, inst.PendingRuntimeVersionID.Valid)
				before, err := f.row(id)
				require.NoError(t, err)
				assert.ErrorIs(t, failing.Sweep(t.Context(), f.now), errAuditUnavailable)
				unchanged, err := f.row(id)
				require.NoError(t, err)
				require.Equal(t, before, unchanged)
				f.sweep(f.now)
				f.sweep(f.now)
				after, err := f.row(id)
				require.NoError(t, err)
				return after
			}
			forward := reconcile(target, tc.failStart)
			if !tc.failStart {
				assert.Equal(t, "applied", forward.Status)
				f.checkRolloutEvidence(id, "forward", "pending", "applied", "runtime_applied", start)
				return
			}
			assert.Equal(t, "failed", forward.Status)
			f.checkRolloutEvidence(id, "forward", "pending", "failed", "runtime_apply_failed", start)
			f.change("rollback", http.StatusOK, "")
			retry := f.actionAcrossSweep(id, "retry")
			back := reconcile(f.old, tc.failRetry)
			assert.Equal(t, retry, back.RollbackOperationID.String)
			if tc.failRetry {
				assert.Equal(t, "failed", back.RollbackState)
				f.checkRolloutEvidence(id, "rollback", "rolling_back", "failed", "rollback_operation_failed", retry)
			} else {
				assert.Equal(t, "rolled_back", back.RollbackState)
				f.checkRolloutEvidence(id, "rollback", "rolling_back", "rolled_back", "verified_after_restart", retry)
			}
		})
	}
}

func (f *rolloutFixture) memberOperation(id, action string) string {
	f.t.Helper()
	r := f.lp.c.do(http.MethodPost, "/instances/"+id+":"+action, nil, bearer(f.lp.w.memberA), tenantHeader(f.lp.w.slugA))
	expect(f.t, r, http.StatusAccepted, "")
	return opOf(r)["id"].(string)
}

func (f *rolloutFixture) stopInstance(id string) {
	f.t.Helper()
	f.action(id, "stop")
	f.lp.waitState(f.t, id, "stopped")
}

func TestRuntimeRolloutSnapshotEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{
		"start", "snapshot_failure", "restart", "rollback", "retry", "start_failure",
		"superseded", "legacy", "second_start", "second_snapshot", "restart_superseded", "rollback_failure", "legacy_rollback",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t, func(cfg *config.Server) {
				cfg.ObjectStore = config.ObjectStore{
					Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk",
					Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: 10 * time.Minute,
				}
			})
			id := f.create()
			restart := mode == "restart" || mode == "restart_superseded"
			retry := mode == "retry" || mode == "rollback_failure"
			strategy := "on_next_start"
			if restart {
				f.active(id, nil, false)
				strategy = "when_idle"
			} else {
				f.stopInstance(id)
			}
			target := f.begin(strategy, 100)
			f.sweep(f.now)
			failed := mode == "start_failure" || retry
			if failed {
				f.lp.built.Lifecycle.Controller.SetRegistryAuth(func(_ context.Context, inst sqlc.AgentInstance) (*provider.RegistryAuth, error) {
					if (inst.RuntimeVersionID == target || mode == "rollback_failure") && inst.State != "snapshotting" {
						return nil, errors.New("test registry unavailable")
					}
					return nil, nil
				})
			}
			var executor string
			if restart {
				row, err := f.row(id)
				require.NoError(t, err)
				executor = row.OperationID.String
			} else {
				executor = f.memberOperation(id, "start")
			}
			if failed {
				f.lp.waitState(t, id, "failed")
			} else {
				f.lp.waitState(t, id, "running")
			}
			require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
			if retry || mode == "rollback" || mode == "legacy_rollback" {
				f.sweep(f.now)
				f.change("rollback", http.StatusOK, "")
				f.sweep(f.now)
				if retry {
					executor = f.memberOperation(id, "retry")
				} else {
					row, err := f.row(id)
					require.NoError(t, err)
					executor = row.RollbackOperationID.String
				}
				if mode == "rollback_failure" {
					f.lp.waitState(t, id, "failed")
				} else {
					f.lp.waitState(t, id, "running")
				}
				require.Equal(t, f.old, f.instanceRow(id).RuntimeVersionID)
			}
			require.NotEmpty(t, executor)
			if mode != "start_failure" && mode != "rollback_failure" {
				f.stopInstance(id)
			}
			if mode == "second_start" {
				f.memberOperation(id, "start")
				f.lp.waitState(t, id, "running")
				f.stopInstance(id)
			}
			if mode == "second_snapshot" {
				f.memberOperation(id, "snapshot")
				f.lp.waitState(t, id, "stopped")
			}
			if mode == "legacy" || mode == "legacy_rollback" {
				_, err := f.exec("UPDATE operations SET applied_rollout_id=NULL, applied_rollout_seq=NULL WHERE id=$1", executor)
				require.NoError(t, err)
			}
			f.node.rt.snapshotFails.Store(mode == "snapshot_failure")
			snapshot := f.memberOperation(id, "snapshot")
			f.lp.waitState(t, id, "stopped")
			inst := f.instanceRow(id)
			require.Equal(t, snapshot, inst.LastEnsureOpID.String)
			require.NotEqual(t, snapshot, executor)
			result := f.lp.c.do(http.MethodGet, "/operations/"+snapshot, nil, bearer(f.lp.w.memberA), tenantHeader(f.lp.w.slugA))
			expect(t, result, http.StatusOK, "")
			if mode == "snapshot_failure" {
				require.Equal(t, "failed", result.str("status"))
			} else {
				require.Equal(t, "succeeded", result.str("status"))
			}
			if mode == "superseded" || mode == "restart_superseded" {
				_, err := f.exec("UPDATE agent_instances SET runtime_version_mutation_seq=runtime_version_mutation_seq+1, last_runtime_rollout_id='' WHERE id=$1", id)
				require.NoError(t, err)
			}
			before, err := f.row(id)
			require.NoError(t, err)
			failing := service.NewRuntimeRolloutService(auditFailureStore{Store: f.db, resourceID: id, action: "reconcileRuntimeRolloutInstance"}, nil, nil, audit.NewRecorder(clock.Real{}), discard)
			assert.ErrorIs(t, failing.Sweep(t.Context(), f.now), errAuditUnavailable)
			unchanged, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, before, unchanged)
			f.sweep(f.now)
			f.sweep(f.now)
			row, err := f.row(id)
			require.NoError(t, err)
			switch mode {
			case "rollback", "retry", "legacy_rollback":
				assert.Equal(t, "rolled_back", row.RollbackState)
				f.checkRolloutEvidence(id, "rollback", "rolling_back", "rolled_back", "verified_after_restart", executor)
			case "restart":
				assert.Equal(t, "applied", row.Status)
				f.checkRolloutEvidence(id, "forward", "upgrading", "applied", "restart_result", executor)
			case "rollback_failure":
				assert.Equal(t, "failed", row.RollbackState)
				f.checkRolloutEvidence(id, "rollback", "rolling_back", "failed", "rollback_operation_failed", executor)
			case "start_failure":
				assert.Equal(t, "failed", row.Status)
				f.checkRolloutEvidence(id, "forward", "pending", "failed", "runtime_apply_failed", executor)
			case "superseded", "restart_superseded":
				assert.Equal(t, "superseded", row.Status)
			default:
				assert.Equal(t, "applied", row.Status)
				f.checkRolloutEvidence(id, "forward", "pending", "applied", "runtime_applied", executor)
			}
		})
	}
}

func TestRuntimeRolloutSubsequentOperation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                                 string
		action                                               string
		fail, after, override, forward, bindEarly, automatic bool
	}{
		{name: "restart", action: "restart"},
		{name: "restart_failure", action: "restart", fail: true},
		{name: "start", action: "start"},
		{name: "start_failure", action: "start", fail: true},
		{name: "restart_finished", action: "restart", fail: true, after: true},
		{name: "override", action: "restart", override: true},
		{name: "forward_restart_failure", action: "restart", fail: true, forward: true},
		{name: "automatic_forward", action: "start", forward: true, automatic: true, fail: true},
		{name: "automatic_rollback", action: "start", automatic: true, fail: true},
		{name: "bound_retry", action: "restart", fail: true, bindEarly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			var executor, want string
			if tc.automatic {
				f.active(id, nil, false)
				want = f.begin("when_idle", 100)
				f.sweep(f.now)
				row, err := f.row(id)
				require.NoError(t, err)
				executor = row.OperationID.String
				if !tc.forward {
					f.lp.waitState(t, id, "running")
					f.sweep(f.now)
					f.change("rollback", http.StatusOK, "")
					f.sweep(f.now)
					row, err = f.row(id)
					require.NoError(t, err)
					executor = row.RollbackOperationID.String
					want = f.old
				}
			} else {
				f.stopInstance(id)
				target := f.begin("on_next_start", 100)
				f.sweep(f.now)
				if !tc.forward {
					f.lp.built.Lifecycle.Controller.SetRegistryAuth(func(_ context.Context, inst sqlc.AgentInstance) (*provider.RegistryAuth, error) {
						if inst.RuntimeVersionID == target {
							return nil, errors.New("test registry unavailable")
						}
						return nil, nil
					})
				}
				executor = f.memberOperation(id, "start")
				want = target
				if !tc.forward {
					f.lp.waitState(t, id, "failed")
					f.sweep(f.now)
					f.change("rollback", http.StatusOK, "")
					f.sweep(f.now)
					func() {
						f.node.mu.Lock()
						defer f.node.mu.Unlock()
						executor = f.memberOperation(id, "retry")
						if tc.bindEarly {
							f.sweep(f.now)
						}
					}()
					want = f.old
				}
			}
			require.NotEmpty(t, executor)
			f.lp.waitState(t, id, "running")
			require.Equal(t, want, f.instanceRow(id).RuntimeVersionID)
			if tc.action == "start" {
				f.stopInstance(id)
			}
			before, err := f.row(id)
			require.NoError(t, err)
			if tc.bindEarly {
				require.Equal(t, executor, before.RollbackOperationID.String)
			}
			f.node.failEnsure.Store(tc.fail)
			func() {
				f.node.mu.Lock()
				defer f.node.mu.Unlock()
				next := f.memberOperation(id, tc.action)
				require.NotEqual(t, executor, next)
				if tc.after {
					return
				}
				if tc.action == "start" {
					eventually(t, "next start dispatched", func() bool {
						return f.instanceRow(id).LastEnsureOpID.String == next
					})
				}
				f.sweep(f.now)
				inFlight, err := f.row(id)
				require.NoError(t, err)
				assert.Equal(t, before.RollbackState, inFlight.RollbackState)
				assert.Equal(t, before.Status, inFlight.Status)
				assert.NotEqual(t, next, inFlight.RollbackOperationID.String)
			}()
			state := "running"
			if tc.fail {
				state = "failed"
			}
			f.lp.waitState(t, id, state)
			require.Equal(t, want, f.instanceRow(id).RuntimeVersionID)
			if tc.override {
				_, err = f.exec("UPDATE agent_instances SET runtime_version_mutation_seq=runtime_version_mutation_seq+1, last_runtime_rollout_id='' WHERE id=$1", id)
				require.NoError(t, err)
			}
			current, err := f.row(id)
			require.NoError(t, err)
			failing := service.NewRuntimeRolloutService(auditFailureStore{Store: f.db, resourceID: id, action: "reconcileRuntimeRolloutInstance"}, nil, nil, audit.NewRecorder(clock.Real{}), discard)
			assert.ErrorIs(t, failing.Sweep(t.Context(), f.now), errAuditUnavailable)
			unchanged, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, current, unchanged)
			f.sweep(f.now)
			f.sweep(f.now)
			row, err := f.row(id)
			require.NoError(t, err)
			switch {
			case tc.forward && tc.automatic:
				assert.Equal(t, "applied", row.Status)
				f.checkRolloutEvidence(id, "forward", "upgrading", "applied", "restart_result", executor)
			case tc.forward:
				assert.Equal(t, "applied", row.Status)
				f.checkRolloutEvidence(id, "forward", "pending", "applied", "runtime_applied", executor)
			case tc.override:
				assert.Equal(t, "skipped_overridden", row.RollbackState)
			default:
				assert.Equal(t, "rolled_back", row.RollbackState)
				assert.Equal(t, executor, row.RollbackOperationID.String)
				f.checkRolloutEvidence(id, "rollback", "rolling_back", "rolled_back", "verified_after_restart", executor)
			}
		})
	}
}

func TestRuntimeRolloutRecoveredExecution(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"forward", "rollback", "bound_rollback", "forward_restart"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			f.stopInstance(id)
			want := f.begin("on_next_start", 100)
			f.sweep(f.now)
			f.node.failEnsure.Store(true)
			f.action(id, "start")
			f.lp.waitState(t, id, "failed")
			require.Equal(t, want, f.instanceRow(id).RuntimeVersionID)
			rollback := mode == "rollback" || mode == "bound_rollback"
			if rollback {
				f.sweep(f.now)
				f.change("rollback", http.StatusOK, "")
				f.sweep(f.now)
				func() {
					f.node.mu.Lock()
					defer f.node.mu.Unlock()
					f.action(id, "retry")
					if mode == "bound_rollback" {
						f.sweep(f.now)
					}
				}()
				f.lp.waitState(t, id, "failed")
				want = f.old
				require.Equal(t, want, f.instanceRow(id).RuntimeVersionID)
			}
			f.node.failEnsure.Store(false)
			executor := f.memberOperation(id, "retry")
			f.lp.waitState(t, id, "running")
			require.Equal(t, want, f.instanceRow(id).RuntimeVersionID)
			if mode == "forward_restart" {
				f.action(id, "restart")
				f.lp.waitState(t, id, "running")
			}
			f.sweep(f.now)
			f.sweep(f.now)
			row, err := f.row(id)
			require.NoError(t, err)
			if rollback {
				assert.Equal(t, "rolled_back", row.RollbackState)
				assert.Equal(t, executor, row.RollbackOperationID.String)
				f.checkRolloutEvidence(id, "rollback", "rolling_back", "rolled_back", "verified_after_restart", executor)
			} else {
				assert.Equal(t, "applied", row.Status)
				f.checkRolloutEvidence(id, "forward", "pending", "applied", "runtime_applied", executor)
			}
		})
	}
}

func TestRuntimeRolloutMemberOverride(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                               string
		automatic, bindEarly, image, start bool
	}{
		{name: "deferred"},
		{name: "bound", bindEarly: true},
		{name: "automatic", automatic: true},
		{name: "deferred_image", image: true},
		{name: "bound_image", bindEarly: true, image: true},
		{name: "automatic_image", automatic: true, image: true},
		{name: "bound_image_start", bindEarly: true, image: true, start: true},
		{name: "deferred_start", start: true},
		{name: "bound_start", bindEarly: true, start: true},
		{name: "automatic_start", automatic: true, start: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			f.stopInstance(id)
			target := f.begin("on_next_start", 100)
			f.sweep(f.now)
			f.node.failEnsure.Store(!tc.automatic)
			f.action(id, "start")
			if tc.automatic {
				f.lp.waitState(t, id, "running")
			} else {
				f.lp.waitState(t, id, "failed")
			}
			f.sweep(f.now)
			f.change("rollback", http.StatusOK, "")
			f.sweep(f.now)
			if !tc.automatic {
				f.node.failEnsure.Store(false)
				func() {
					f.node.mu.Lock()
					defer f.node.mu.Unlock()
					retry := f.memberOperation(id, "retry")
					if tc.bindEarly {
						f.sweep(f.now)
						bound, err := f.row(id)
						require.NoError(t, err)
						require.Equal(t, retry, bound.RollbackOperationID.String)
					}
				}()
			}
			f.lp.waitState(t, id, "running")
			require.Equal(t, f.old, f.instanceRow(id).RuntimeVersionID)
			f.stopInstance(id)
			before, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, "rolling_back", before.RollbackState)
			require.Equal(t, tc.automatic || tc.bindEarly, before.RollbackOperationID.Valid)
			lp := f.lp
			beforeRollout := lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(lp.w.super))
			expect(t, beforeRollout, http.StatusOK, "")
			beforeSkippedOverridden := beforeRollout.body["rollback_summary"].(map[string]any)["skipped_overridden"].(float64)
			version, image := target, ""
			body := map[string]any{"runtime_version_id": version}
			if tc.image {
				images := imageFixture{t: t, lp: lp}
				version = f.old
				image = images.createImage("member-override")
				for _, runtimeID := range []string{f.old, target} {
					build, _ := images.seedBuild(image, 1, runtimeID)
					images.recordPass(build, runtimeID)
				}
				images.publish(image, 1)
				body = map[string]any{"runtime_version_id": version, "custom_image_id": image}
			}
			expect(t, lp.c.do(http.MethodPost, "/instances/"+id+":upgrade", body, bearer(lp.w.memberA), tenantHeader(lp.w.slugA)), http.StatusOK, "")
			selected := f.instanceRow(id)
			require.Empty(t, selected.LastRuntimeRolloutID)
			require.Greater(t, selected.RuntimeVersionMutationSeq, before.AppliedMutationSeq)
			if tc.image {
				require.NotEmpty(t, selected.PendingImage)
			} else {
				require.Equal(t, target, selected.PendingRuntimeVersionID.String)
			}
			if tc.start {
				func() {
					f.node.mu.Lock()
					defer f.node.mu.Unlock()
					start := f.memberOperation(id, "start")
					eventually(t, "manual start dispatched", func() bool { return f.instanceRow(id).LastEnsureOpID.String == start })
					f.sweep(f.now)
					progress, err := f.row(id)
					require.NoError(t, err)
					assert.Equal(t, before, progress)
				}()
				lp.waitState(t, id, "running")
				selected = f.instanceRow(id)
				require.Equal(t, version, selected.RuntimeVersionID)
				require.Equal(t, image, selected.CustomImageID.String)
			}
			failing := service.NewRuntimeRolloutService(auditFailureStore{Store: f.db, resourceID: id, action: "reconcileRuntimeRolloutInstance"}, nil, nil, audit.NewRecorder(clock.Real{}), discard)
			assert.ErrorIs(t, failing.Sweep(t.Context(), f.now), errAuditUnavailable)
			preserved, err := f.row(id)
			require.NoError(t, err)
			assert.Equal(t, before, preserved)
			f.sweep(f.now)
			f.sweep(f.now)
			after, err := f.row(id)
			require.NoError(t, err)
			assert.Equal(t, "skipped_overridden", after.RollbackState)
			assert.Equal(t, "external_runtime_or_image_change", after.RollbackReason)
			assert.Equal(t, before.RollbackOperationID, after.RollbackOperationID)
			f.checkRolloutEvidence(id, "rollback", "rolling_back", "skipped_overridden", "external_runtime_or_image_change", before.RollbackOperationID.String)
			inst := f.instanceRow(id)
			assert.Equal(t, selected.RuntimeVersionMutationSeq, inst.RuntimeVersionMutationSeq)
			assert.Equal(t, selected.PendingRuntimeVersionID, inst.PendingRuntimeVersionID)
			assert.Equal(t, selected.PendingImage, inst.PendingImage)
			assert.Equal(t, selected.RuntimeVersionID, inst.RuntimeVersionID)
			assert.Equal(t, selected.CustomImageID, inst.CustomImageID)
			assert.Equal(t, selected.CustomImageBuildID, inst.CustomImageBuildID)
			done := lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(lp.w.super))
			expect(t, done, http.StatusOK, "")
			summary := done.body["rollback_summary"].(map[string]any)
			assert.Equal(t, beforeSkippedOverridden+1, summary["skipped_overridden"])
			assert.Equal(t, float64(0), summary["failed"])
		})
	}
}

func TestRuntimeRolloutAutomaticRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, strategy                                  string
		rollback, inFlight, restart, failAgain, noRetry bool
	}{
		{name: "forward", strategy: "when_idle"},
		{name: "canary_retry", strategy: "canary", inFlight: true},
		{name: "forward_restart", strategy: "when_idle", restart: true},
		{name: "forward_restart_failed", strategy: "when_idle", restart: true, failAgain: true},
		{name: "forward_failed", strategy: "when_idle", noRetry: true},
		{name: "rollback", strategy: "when_idle", rollback: true, inFlight: true},
		{name: "rollback_restart", strategy: "when_idle", rollback: true, restart: true},
		{name: "rollback_restart_failed", strategy: "when_idle", rollback: true, restart: true, failAgain: true},
		{name: "rollback_failed", strategy: "when_idle", rollback: true, noRetry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRolloutFixture(t)
			id := f.create()
			f.active(id, nil, false)
			want := f.begin(tc.strategy, 100)
			f.node.failEnsure.Store(!tc.rollback)
			f.sweep(f.now)
			if tc.rollback {
				f.lp.waitState(t, id, "running")
				f.sweep(f.now)
				f.change("rollback", http.StatusOK, "")
				f.node.failEnsure.Store(true)
				f.sweep(f.now)
				want = f.old
			}
			f.lp.waitState(t, id, "failed")
			require.Equal(t, want, f.instanceRow(id).RuntimeVersionID)
			before, err := f.row(id)
			require.NoError(t, err)
			executor := before.OperationID.String
			if tc.rollback {
				executor = before.RollbackOperationID.String
			}
			require.NotEmpty(t, executor)
			if !tc.noRetry {
				f.node.failEnsure.Store(false)
				func() {
					f.node.mu.Lock()
					defer f.node.mu.Unlock()
					executor = f.memberOperation(id, "retry")
					if tc.inFlight {
						eventually(t, "retry dispatched", func() bool { return f.instanceRow(id).LastEnsureOpID.String == executor })
						f.sweep(f.now)
						row, err := f.row(id)
						require.NoError(t, err)
						assert.Equal(t, before.Status, row.Status)
						assert.Equal(t, before.RollbackState, row.RollbackState)
						assert.Equal(t, before.OperationID, row.OperationID)
						assert.Equal(t, before.RollbackOperationID, row.RollbackOperationID)
					}
				}()
				f.lp.waitState(t, id, "running")
				running := f.instanceRow(id)
				require.Equal(t, want, running.RuntimeVersionID)
				f.node.mu.Lock()
				sent := f.node.lastEnsure
				f.node.mu.Unlock()
				require.Equal(t, executor+".1", sent.GetOperationId())
				require.Equal(t, running.Image, sent.GetImage())
				if tc.restart {
					f.node.failEnsure.Store(tc.failAgain)
					f.action(id, "restart")
					state := "running"
					if tc.failAgain {
						state = "failed"
					}
					f.lp.waitState(t, id, state)
				}
			}
			if !tc.inFlight && !tc.noRetry {
				failing := service.NewRuntimeRolloutService(auditFailureStore{Store: f.db, resourceID: id, action: "reconcileRuntimeRolloutInstance"}, nil, nil, audit.NewRecorder(clock.Real{}), discard)
				assert.ErrorIs(t, failing.Sweep(t.Context(), f.now), errAuditUnavailable)
				preserved, err := f.row(id)
				require.NoError(t, err)
				assert.Equal(t, before, preserved)
			}
			f.sweep(f.now)
			f.sweep(f.now)
			got, err := f.row(id)
			require.NoError(t, err)
			if tc.rollback {
				assert.Equal(t, executor, got.RollbackOperationID.String)
				if tc.noRetry {
					assert.Equal(t, "failed", got.RollbackState)
					return
				}
				assert.Equal(t, "rolled_back", got.RollbackState)
				f.checkRolloutEvidence(id, "rollback", "rolling_back", "rolled_back", "verified_after_restart", executor)
			} else {
				assert.Equal(t, executor, got.OperationID.String)
				if tc.noRetry {
					assert.Equal(t, "failed", got.Status)
					return
				}
				assert.Equal(t, "applied", got.Status)
				f.checkRolloutEvidence(id, "forward", "upgrading", "applied", "restart_result", executor)
				r := f.lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(f.lp.w.super))
				expect(t, r, http.StatusOK, "")
				assert.NotEqual(t, "failure_threshold_exceeded", r.str("pause_reason"))
			}
		})
	}
}

func TestRuntimeRolloutCanaryRecoveredBatch(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	batch := []string{f.create(), f.create(), f.create()}
	for _, id := range batch {
		f.active(id, nil, false)
	}
	target := f.begin("canary", 100)
	f.node.failEnsure.Store(true)
	f.sweep(f.now)
	for _, id := range batch {
		f.lp.waitState(t, id, "failed")
		require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
	}
	f.node.failEnsure.Store(false)
	retries := map[string]string{}
	for _, id := range batch {
		retries[id] = f.memberOperation(id, "retry")
	}
	for _, id := range batch {
		f.lp.waitState(t, id, "running")
		require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
	}
	f.sweep(f.now)
	f.sweep(f.now)
	r := f.lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(f.lp.w.super))
	expect(t, r, http.StatusOK, "")
	assert.NotEqual(t, "paused", r.str("status"))
	assert.Empty(t, r.str("pause_reason"))
	assert.Zero(t, f.auditCount("autoPauseRuntimeRollout", f.rollout, "success"))
	progress := r.body["progress"].(map[string]any)
	assert.Equal(t, float64(0), progress["failed"])
	for _, id := range batch {
		row, err := f.row(id)
		require.NoError(t, err)
		assert.Equal(t, "applied", row.Status)
		assert.Equal(t, retries[id], row.OperationID.String)
		f.checkRolloutEvidence(id, "forward", "upgrading", "applied", "restart_result", retries[id])
	}
}

func TestRuntimeRolloutRollbackDuringMemberOperation(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"restart", "retry"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			fail := action == "retry"
			f := newRolloutFixture(t)
			id := f.create()
			f.active(id, nil, false)
			target := f.begin("when_idle", 100)
			f.node.failEnsure.Store(fail)
			f.sweep(f.now)

			state := "running"
			if fail {
				state = "failed"
			}
			f.lp.waitState(t, id, state)
			before, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, target, f.instanceRow(id).RuntimeVersionID)
			f.node.failEnsure.Store(false)
			func() {
				f.node.mu.Lock()
				defer f.node.mu.Unlock()
				next := f.memberOperation(id, action)
				if fail {
					eventually(t, "retry dispatched", func() bool { return f.instanceRow(id).LastEnsureOpID.String == next })
				}
				f.change("rollback", http.StatusOK, "")
				f.sweep(f.now)
				row, err := f.row(id)
				require.NoError(t, err)
				assert.Equal(t, "waiting_active_op", row.RollbackState)
				assert.Equal(t, before.OperationID, row.OperationID)
				f.checkTransition(id, f.rollout, "rollback", "pending", "waiting_active_op", next)
				f.sweep(f.now.Add(25 * time.Hour))
				f.checkRolloutEvidence(id, "rollback", "waiting_active_op", "failed", "operation_timeout_manual_recovery", next)
			}()
			f.lp.waitState(t, id, "running")
		})
	}
}
