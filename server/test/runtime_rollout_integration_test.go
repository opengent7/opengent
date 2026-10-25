//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type rolloutFixture struct {
	t                    *testing.T
	lp                   *lifecyclePlatform
	node                 *fakeNode
	old, target, rollout string
	now                  time.Time
	seq                  int
}

func newRolloutFixture(t *testing.T) *rolloutFixture {
	t.Helper()
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Lifecycle.IdleCheckInterval = time.Hour })
	f := &rolloutFixture{t: t, lp: lp, now: time.Now().UTC()}
	f.old = useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
	f.node, f.target, _ = lp.setupFakeNode(t)
	expect(t, lp.c.do(http.MethodPut, "/tenants/"+lp.w.slugA+"/plan", map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{"member_instances": 100, "member_running_instances": 100, "storage_gib": 10000}}, bearer(lp.w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		if f.rollout != "" {
			r := lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(lp.w.super))
			if r.str("status") == "active" || r.str("status") == "paused" {
				expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":cancel", nil, bearer(lp.w.super)), http.StatusOK, "")
			}
		}
	})
	return f
}

func (f *rolloutFixture) create() string {
	f.t.Helper()
	f.seq++
	r := f.lp.c.do(http.MethodPost, "/instances", map[string]any{"name": fmt.Sprintf("rollout-%d", f.seq), "project_id": f.lp.w.p1, "target_id": f.target}, bearer(f.lp.w.memberA), tenantHeader(f.lp.w.slugA))
	expect(f.t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	f.lp.waitState(f.t, id, "running")
	return id
}

func (f *rolloutFixture) action(id, action string) {
	f.t.Helper()
	expect(f.t, f.lp.c.do(http.MethodPost, "/instances/"+id+":"+action, nil, bearer(f.lp.w.memberA), tenantHeader(f.lp.w.slugA)), http.StatusAccepted, "")
}

func (f *rolloutFixture) active(id string, at *time.Time, pinned bool) {
	f.t.Helper()
	err := db.WithScopeTx(context.Background(), store.Scope{TenantID: f.lp.w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE agent_instances SET last_active_at=$3, pinned=$4 WHERE tenant_id=$1 AND id=$2`, f.lp.w.tenantA, id, at, pinned)
		return err
	})
	require.NoError(f.t, err)
}

func (f *rolloutFixture) begin(strategy string, percent int) string {
	f.t.Helper()
	target := useDefaultRuntime(f.t, f.lp.c, f.lp.w.super, fakeDigestImage())
	// Restore the old default first, proving creation itself performs the default switch.
	expect(f.t, f.lp.c.do(http.MethodPost, "/runtimes/"+f.old+":set-default", runtimeTestOverride(), bearer(f.lp.w.super)), http.StatusOK, "")
	r := f.lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{"force": true, "reason": "Rollout integration fixture", "runtime_version_id": target, "strategy": strategy, "canary_percent": percent}, bearer(f.lp.w.super))
	expect(f.t, r, http.StatusCreated, "")
	f.rollout = r.str("id")
	require.True(f.t, ids.Valid(ids.RuntimeRollout, f.rollout))
	var current sqlc.RuntimeVersion
	require.NoError(f.t, db.WithTx(context.Background(), func(q *sqlc.Queries) error {
		var err error
		current, err = q.GetDefaultRuntimeVersion(context.Background())
		return err
	}))
	require.Equal(f.t, target, current.ID)
	return target
}

func (f *rolloutFixture) sweep(at time.Time) {
	f.t.Helper()
	require.NoError(f.t, f.lp.built.RuntimeRollouts.Sweep(context.Background(), at))
}

func (f *rolloutFixture) row(id string) (sqlc.RuntimeRolloutInstance, error) {
	var out sqlc.RuntimeRolloutInstance
	err := db.WithTenant(context.Background(), f.lp.w.tenantA, "", func(q *sqlc.Queries) error {
		var err error
		out, err = q.GetRuntimeRolloutInstance(context.Background(), sqlc.GetRuntimeRolloutInstanceParams{TenantID: f.lp.w.tenantA, RolloutID: f.rollout, InstanceID: id})
		return err
	})
	return out, err
}

func (f *rolloutFixture) waitApplied(id, target string) {
	f.t.Helper()
	eventually(f.t, "rollout instance applied", func() bool {
		r := f.lp.instance(f.lp.w.memberA, id)
		return r.str("state") == "running" && r.str("runtime_version_id") == target && r.body["pending_runtime_version_id"] == nil
	})
	f.sweep(f.now)
	r, err := f.row(id)
	require.NoError(f.t, err)
	require.Equal(f.t, "applied", r.Status)
}

func TestRuntimeRollouts(t *testing.T) {
	t.Run("on_next_start and permissions", func(t *testing.T) {
		f := newRolloutFixture(t)
		lp := f.lp
		running, stopped := f.create(), f.create()
		f.action(stopped, "stop")
		lp.waitState(t, stopped, "stopped")
		target := f.begin("on_next_start", 100)
		count := f.node.count(f.node.ensures, running)
		f.sweep(f.now)
		require.Equal(t, count, f.node.count(f.node.ensures, running))
		for _, id := range []string{running, stopped} {
			r := lp.instance(lp.w.memberA, id)
			require.Equal(t, target, r.str("pending_runtime_version_id"))
			require.Equal(t, f.old, r.str("runtime_version_id"))
			row, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, "pending", row.Status)
		}
		f.action(stopped, "start")
		f.waitApplied(stopped, target)
		for _, token := range []string{lp.w.adminA, lp.w.memberB} {
			expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{"force": true, "reason": "Rollout integration fixture", "runtime_version_id": target, "strategy": "on_next_start"}, bearer(token)), http.StatusForbidden, "PERMISSION_DENIED")
			expect(t, lp.c.do(http.MethodGet, "/runtime-rollouts", nil, bearer(token)), http.StatusForbidden, "PERMISSION_DENIED")
			expect(t, lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(token)), http.StatusForbidden, "PERMISSION_DENIED")
			for _, a := range []string{"pause", "resume", "cancel", "promote"} {
				expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":"+a, map[string]any{"canary_percent": 100}, bearer(token)), http.StatusForbidden, "PERMISSION_DENIED")
			}
		}
		for _, body := range []map[string]any{
			{"runtime_version_id": target, "strategy": "canary", "canary_percent": 0},
			{"runtime_version_id": target, "strategy": "canary", "failure_threshold_percent": 101},
			{"runtime_version_id": target, "strategy": "unknown"},
		} {
			expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts", body, bearer(lp.w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
		}
		draft := lp.c.do(http.MethodPost, "/runtimes", map[string]any{"version": "draft-" + ids.New(ids.RuntimeVersion), "image": fakeDigestImage(), "t3_version": "test"}, bearer(lp.w.super))
		expect(t, draft, http.StatusCreated, "")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{"force": true, "reason": "Rollout integration fixture", "runtime_version_id": draft.str("id"), "strategy": "on_next_start"}, bearer(lp.w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")

		// Unique-open conflict rolls back the attempted default switch.
		another := useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
		expect(t, lp.c.do(http.MethodPost, "/runtimes/"+target+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{"force": true, "reason": "Rollout integration fixture", "runtime_version_id": another, "strategy": "on_next_start"}, bearer(lp.w.super)), http.StatusConflict, "CONFLICT")
		require.NoError(t, db.WithTx(context.Background(), func(q *sqlc.Queries) error {
			r, err := q.GetDefaultRuntimeVersion(context.Background())
			require.Equal(t, target, r.ID)
			return err
		}))
		// Pause/resume serialize scheduling, and paused releases still reserve the singleton slot.
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":pause", nil, bearer(lp.w.super)), http.StatusOK, "")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{"force": true, "reason": "Rollout integration fixture", "runtime_version_id": another, "strategy": "on_next_start"}, bearer(lp.w.super)), http.StatusConflict, "CONFLICT")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":resume", nil, bearer(lp.w.super)), http.StatusOK, "")
		list := lp.c.do(http.MethodGet, "/runtime-rollouts?page_size=1", nil, bearer(lp.w.super))
		expect(t, list, http.StatusOK, "")
		require.Len(t, list.body["items"].([]any), 1)
		expect(t, lp.c.do(http.MethodGet, "/runtime-rollouts?page_token=bad", nil, bearer(lp.w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
		expect(t, lp.c.do(http.MethodGet, "/runtime-rollouts/"+ids.New(ids.RuntimeRollout), nil, bearer(lp.w.super)), http.StatusNotFound, "NOT_FOUND")
		// RLS must deny cross-tenant reads and inserts even if identifiers are known.
		require.NoError(t, db.WithTenant(context.Background(), lp.w.tenantB, "", func(q *sqlc.Queries) error {
			_, err := q.GetRuntimeRolloutInstance(context.Background(), sqlc.GetRuntimeRolloutInstanceParams{TenantID: lp.w.tenantA, RolloutID: f.rollout, InstanceID: running})
			require.ErrorIs(t, err, pgx.ErrNoRows)
			return nil
		}))
		err := db.WithTenant(context.Background(), lp.w.tenantB, "", func(q *sqlc.Queries) error {
			return q.TrackRuntimeRolloutInstance(context.Background(), sqlc.TrackRuntimeRolloutInstanceParams{TenantID: lp.w.tenantA, RolloutID: f.rollout, InstanceID: stopped})
		})
		require.Error(t, err)
		require.Equal(t, 1, auditCount(t, "createRuntimeRollout", f.rollout, "success"))
	})
	t.Run("when_idle", func(t *testing.T) {
		f := newRolloutFixture(t)
		idle, active, pinned := f.create(), f.create(), f.create()
		old, recent := f.now.Add(-40*time.Minute), f.now.Add(-10*time.Minute)
		f.active(idle, &old, false)
		f.active(active, &recent, false)
		f.active(pinned, nil, true)
		target := f.begin("when_idle", 100)
		activeEnsures, pinnedEnsures := f.node.count(f.node.ensures, active), f.node.count(f.node.ensures, pinned)
		// 第 329 项：没有最近访问，但实例内仍有进行中的回合或活跃度未知时不重启（只设置待生效版本）。
		idleEnsures := f.node.count(f.node.ensures, idle)
		for _, a := range []runtimeagent.Activity{{Known: true, ActiveRuns: 1}, {Known: false}} {
			f.node.rt.activity.Store(&a)
			f.sweep(f.now)
			require.Equal(t, idleEnsures, f.node.count(f.node.ensures, idle), "an instance in use is not restarted: %+v", a)
			require.Equal(t, target, f.lp.instance(f.lp.w.memberA, idle).str("pending_runtime_version_id"))
		}
		f.node.rt.activity.Store(nil)
		f.sweep(f.now)
		f.waitApplied(idle, target)
		require.Equal(t, activeEnsures, f.node.count(f.node.ensures, active))
		require.Equal(t, pinnedEnsures, f.node.count(f.node.ensures, pinned))
		for _, id := range []string{active, pinned} {
			require.Equal(t, target, f.lp.instance(f.lp.w.memberA, id).str("pending_runtime_version_id"))
		}
		// An idle running instance with an existing operation is staged, without another restart.
		var held sqlc.Operation
		require.NoError(t, db.WithTenant(context.Background(), f.lp.w.tenantA, "", func(q *sqlc.Queries) error {
			var err error
			inst, err := q.GetInstance(context.Background(), sqlc.GetInstanceParams{TenantID: f.lp.w.tenantA, ID: active})
			if err != nil {
				return err
			}
			held, err = q.CreateOperation(context.Background(), sqlc.CreateOperationParams{ID: ids.New(ids.Operation), TenantID: inst.TenantID, ProjectID: inst.ProjectID, InstanceID: inst.ID, Type: "snapshot", Status: "running", ActorType: "system"})
			return err
		}))
		f.active(active, nil, false)
		f.sweep(f.now)
		require.Equal(t, activeEnsures, f.node.count(f.node.ensures, active))
		rowActive, err := f.row(active)
		require.NoError(t, err)
		require.Equal(t, "pending", rowActive.Status)
		require.NoError(t, db.WithScopeTx(context.Background(), store.Scope{TenantID: f.lp.w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE operations SET status='failed' WHERE tenant_id=$1 AND id=$2`, f.lp.w.tenantA, held.ID)
			return err
		}))

		row, err := f.row(idle)
		require.NoError(t, err)
		require.True(t, row.OperationID.Valid)
	})
	t.Run("scheduled", func(t *testing.T) {
		f := newRolloutFixture(t)
		lp := f.lp
		id := f.create()
		f.active(id, nil, false)
		target := f.begin("scheduled", 100)
		count := f.node.count(f.node.ensures, id)
		f.sweep(f.now)
		require.Equal(t, count, f.node.count(f.node.ensures, id)) // No window only stages pending.
		window := map[string]any{"days": []int{1}, "start": "02:00", "duration_minutes": 60}
		patch := func(token, tenant string, body map[string]any) response {
			return lp.c.do(http.MethodPatch, "/tenants/"+tenant, body, bearer(token))
		}
		r := patch(lp.w.adminA, lp.w.slugA, map[string]any{"maintenance_window": window, "default_timezone": "Asia/Shanghai"})
		expect(t, r, http.StatusOK, "")
		require.NotNil(t, r.body["maintenance_window"])
		expect(t, patch(lp.w.memberA, lp.w.slugA, map[string]any{"maintenance_window": window}), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, patch(lp.w.memberB, lp.w.slugA, map[string]any{"maintenance_window": window}), http.StatusNotFound, "NOT_FOUND")
		expect(t, patch(lp.w.adminA, lp.w.slugA, map[string]any{"maintenance_window": map[string]any{"days": []int{7}, "start": "02:00", "duration_minutes": 60}}), http.StatusBadRequest, "INVALID_ARGUMENT")
		expect(t, patch(lp.w.adminA, lp.w.slugA, map[string]any{"name": "window preserved"}), http.StatusOK, "")
		r = lp.c.do(http.MethodGet, "/tenants/"+lp.w.slugA, nil, bearer(lp.w.adminA))
		require.NotNil(t, r.body["maintenance_window"])
		outside := time.Date(2026, 10, 18, 17, 30, 0, 0, time.UTC) // Monday 01:30 Shanghai.
		inside := outside.Add(time.Hour)
		f.sweep(outside)
		require.Equal(t, count, f.node.count(f.node.ensures, id))
		f.sweep(inside)
		f.waitApplied(id, target)
		r = patch(lp.w.adminA, lp.w.slugA, map[string]any{"maintenance_window": nil})
		expect(t, r, http.StatusOK, "")
		require.Nil(t, r.body["maintenance_window"])
	})
	t.Run("canary", func(t *testing.T) {
		f := newRolloutFixture(t)
		lp := f.lp
		var selected, excluded []string
		for i := 0; i < 40 && (len(selected) < 3 || len(excluded) == 0); i++ {
			id := f.create()
			if domain.RuntimeRolloutBucket(id) < 50 && len(selected) < 3 {
				selected = append(selected, id)
				f.active(id, nil, false)
			} else {
				excluded = append(excluded, id)
				f.action(id, "stop")
				lp.waitState(t, id, "stopped")
			}
		}
		require.Len(t, selected, 3)
		require.NotEmpty(t, excluded)
		target := f.begin("canary", 50)
		f.node.failEnsure.Store(true)
		f.sweep(f.now)
		for _, id := range excluded {
			if domain.RuntimeRolloutBucket(id) >= 50 {
				r := lp.instance(lp.w.memberA, id)
				require.Nil(t, r.body["pending_runtime_version_id"])
				_, err := f.row(id)
				require.ErrorIs(t, err, pgx.ErrNoRows)
			}
		}
		for _, id := range selected {
			lp.waitState(t, id, "failed")
		}
		f.sweep(f.now)
		r := lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(lp.w.super))
		expect(t, r, http.StatusOK, "")
		require.Equal(t, "paused", r.str("status"))
		require.Equal(t, "failure_threshold_exceeded", r.str("pause_reason"))
		require.GreaterOrEqual(t, r.body["progress"].(map[string]any)["failed"].(float64), float64(3))
		for _, id := range selected {
			row, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, "failed", row.Status)
		}
		require.Equal(t, 1, auditCount(t, "autoPauseRuntimeRollout", f.rollout, "success"))
		notifications := lp.c.do(http.MethodGet, "/me/notifications", nil, bearer(lp.w.super))
		found := false
		for _, n := range notifications.body["items"].([]any) {
			if n.(map[string]any)["type"] == "runtime_rollout.paused" {
				found = true
			}
		}
		require.True(t, found)
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":resume", nil, bearer(lp.w.super)), http.StatusOK, "")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":promote", map[string]any{"canary_percent": 49}, bearer(lp.w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
		r = lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":promote", map[string]any{"canary_percent": 100}, bearer(lp.w.super))
		expect(t, r, http.StatusOK, "")
		require.Equal(t, float64(100), r.body["canary_percent"])
		f.node.failEnsure.Store(false)
		// Cancel leaves the new default and already assigned pending versions in place.
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":cancel", nil, bearer(lp.w.super)), http.StatusOK, "")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":resume", nil, bearer(lp.w.super)), http.StatusConflict, "INVALID_STATE")
		require.NotEmpty(t, target)
	})
	t.Run("blocked", func(t *testing.T) {
		f := newRolloutFixture(t)
		lp := f.lp
		id, active := f.create(), f.create()
		recent := f.now.Add(-time.Minute)
		f.active(id, nil, false)
		f.active(active, &recent, false)
		target := useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
		expect(t, lp.c.do(http.MethodPost, "/runtimes/"+f.old+":block", map[string]any{"reason": "security fix"}, bearer(lp.w.super)), http.StatusOK, "")
		f.sweep(f.now)
		f.sweep(f.now)
		eventually(t, "blocked idle instance upgraded", func() bool {
			return lp.instance(lp.w.memberA, id).str("state") == "running" && lp.instance(lp.w.memberA, id).str("runtime_version_id") == target
		})
		require.Equal(t, target, lp.instance(lp.w.memberA, active).str("pending_runtime_version_id"))
		require.Equal(t, f.old, lp.instance(lp.w.memberA, active).str("runtime_version_id"))
		r := lp.c.do(http.MethodGet, "/me/notifications", nil, bearer(lp.w.memberA))
		expect(t, r, http.StatusOK, "")
		count := 0
		for _, it := range r.body["items"].([]any) {
			if it.(map[string]any)["type"] == "runtime.blocked" {
				count++
			}
		}
		require.Equal(t, 2, count)
		err := db.WithTenant(context.Background(), lp.w.tenantB, "", func(q *sqlc.Queries) error {
			_, err := q.RecordBlockedRuntimeNotice(context.Background(), sqlc.RecordBlockedRuntimeNoticeParams{TenantID: lp.w.tenantA, InstanceID: id, RuntimeVersionID: f.old})
			return err
		})
		require.Error(t, err)
	})
}
