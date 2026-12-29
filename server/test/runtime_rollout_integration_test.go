//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	db                   *store.Store
	lp                   *lifecyclePlatform
	node                 *fakeNode
	old, target, rollout string
	now                  time.Time
	seq                  int
}

func newRolloutFixture(t *testing.T, configure ...func(*config.Server)) *rolloutFixture {
	t.Helper()
	isoDB := openIsolatedTestStore(t)
	lp := startLifecyclePlatformWithDB(t, isoDB, nil, append(configure, func(cfg *config.Server) { cfg.Lifecycle.IdleCheckInterval = time.Hour })...)
	f := &rolloutFixture{t: t, db: isoDB, lp: lp, now: time.Now().UTC()}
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

func (f *rolloutFixture) exec(query string, args ...any) (pgconn.CommandTag, error) {
	var tag pgconn.CommandTag
	err := f.db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var err error
		tag, err = tx.Exec(context.Background(), query, args...)
		return err
	})
	return tag, err
}

func (f *rolloutFixture) auditCount(action, resourceID, result string) int {
	f.t.Helper()
	return auditCountOn(f.t, f.db, action, resourceID, result)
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
	stateChangedAt := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if at != nil {
		stateChangedAt = *at
	}
	err := f.db.WithScopeTx(context.Background(), store.Scope{TenantID: f.lp.w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE agent_instances SET last_active_at=$3, state_changed_at=$4, pinned=$5 WHERE tenant_id=$1 AND id=$2`, f.lp.w.tenantA, id, at, stateChangedAt, pinned)
		return err
	})
	require.NoError(f.t, err)
}

func createPublishedRuntime(t *testing.T, c *client, super, image string, extra map[string]any) string {
	t.Helper()
	body := map[string]any{"version": "test-" + ids.New(ids.RuntimeVersion)[4:16], "image": image, "t3_version": "test"}
	for k, v := range extra {
		body[k] = v
	}
	r := c.do(http.MethodPost, "/runtimes", body, bearer(super))
	expect(t, r, http.StatusCreated, "")
	id := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+id+":publish", nil, bearer(super)), http.StatusOK, "")
	return id
}

func (f *rolloutFixture) begin(strategy string, percent int) string {
	f.t.Helper()
	target := useDefaultRuntime(f.t, f.lp.c, f.lp.w.super, fakeDigestImage())
	expect(f.t, f.lp.c.do(http.MethodPost, "/runtimes/"+f.old+":set-default", runtimeTestOverride(), bearer(f.lp.w.super)), http.StatusOK, "")
	r := f.lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{"force": true, "reason": "Rollout integration fixture", "runtime_version_id": target, "strategy": strategy, "canary_percent": percent}, bearer(f.lp.w.super))
	expect(f.t, r, http.StatusCreated, "")
	f.rollout = r.str("id")
	require.True(f.t, ids.Valid(ids.RuntimeRollout, f.rollout))
	var current sqlc.RuntimeVersion
	require.NoError(f.t, f.db.WithTx(context.Background(), func(q *sqlc.Queries) error {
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
	err := f.db.WithTenant(context.Background(), f.lp.w.tenantA, "", func(q *sqlc.Queries) error {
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
	t.Parallel()
	t.Run("on_next_start and permissions", func(t *testing.T) {
		t.Parallel()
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

		another := createPublishedRuntime(t, lp.c, lp.w.super, fakeDigestImage(), nil)
		expect(t, lp.c.do(http.MethodPost, "/runtimes/"+another+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusConflict, "CONFLICT")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{"force": true, "reason": "Rollout integration fixture", "runtime_version_id": another, "strategy": "on_next_start"}, bearer(lp.w.super)), http.StatusConflict, "CONFLICT")
		require.NoError(t, f.db.WithTx(context.Background(), func(q *sqlc.Queries) error {
			r, err := q.GetDefaultRuntimeVersion(context.Background())
			require.Equal(t, target, r.ID)
			return err
		}))
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":pause", nil, bearer(lp.w.super)), http.StatusOK, "")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{"force": true, "reason": "Rollout integration fixture", "runtime_version_id": another, "strategy": "on_next_start"}, bearer(lp.w.super)), http.StatusConflict, "CONFLICT")
		expect(t, lp.c.do(http.MethodPost, "/runtimes/"+another+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":resume", nil, bearer(lp.w.super)), http.StatusConflict, "CONFLICT")
		expect(t, lp.c.do(http.MethodPost, "/runtimes/"+target+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":resume", nil, bearer(lp.w.super)), http.StatusOK, "")
		list := lp.c.do(http.MethodGet, "/runtime-rollouts?page_size=1", nil, bearer(lp.w.super))
		expect(t, list, http.StatusOK, "")
		require.Len(t, list.body["items"].([]any), 1)
		expect(t, lp.c.do(http.MethodGet, "/runtime-rollouts?page_token=bad", nil, bearer(lp.w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
		expect(t, lp.c.do(http.MethodGet, "/runtime-rollouts/"+ids.New(ids.RuntimeRollout), nil, bearer(lp.w.super)), http.StatusNotFound, "NOT_FOUND")
		require.NoError(t, f.db.WithTenant(context.Background(), lp.w.tenantB, "", func(q *sqlc.Queries) error {
			_, err := q.GetRuntimeRolloutInstance(context.Background(), sqlc.GetRuntimeRolloutInstanceParams{TenantID: lp.w.tenantA, RolloutID: f.rollout, InstanceID: running})
			require.ErrorIs(t, err, pgx.ErrNoRows)
			return nil
		}))
		err := f.db.WithTenant(context.Background(), lp.w.tenantB, "", func(q *sqlc.Queries) error {
			return q.TrackRuntimeRolloutInstance(context.Background(), sqlc.TrackRuntimeRolloutInstanceParams{TenantID: lp.w.tenantA, RolloutID: f.rollout, InstanceID: stopped})
		})
		require.Error(t, err)
		require.Equal(t, 1, f.auditCount("createRuntimeRollout", f.rollout, "success"))
	})
	t.Run("when_idle", func(t *testing.T) {
		t.Parallel()
		f := newRolloutFixture(t)
		idle, active, pinned := f.create(), f.create(), f.create()
		old, recent := f.now.Add(-40*time.Minute), f.now.Add(-10*time.Minute)
		f.active(idle, &old, false)
		f.active(active, &recent, false)
		f.active(pinned, nil, true)
		target := f.begin("when_idle", 100)
		activeEnsures, pinnedEnsures := f.node.count(f.node.ensures, active), f.node.count(f.node.ensures, pinned)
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
		var held sqlc.Operation
		require.NoError(t, f.db.WithTenant(context.Background(), f.lp.w.tenantA, "", func(q *sqlc.Queries) error {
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
		require.NoError(t, f.db.WithScopeTx(context.Background(), store.Scope{TenantID: f.lp.w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE operations SET status='failed' WHERE tenant_id=$1 AND id=$2`, f.lp.w.tenantA, held.ID)
			return err
		}))

		row, err := f.row(idle)
		require.NoError(t, err)
		require.True(t, row.OperationID.Valid)
		f.checkTransition(idle, f.rollout, "forward", "pending", "upgrading", row.OperationID.String)
	})
	t.Run("scheduled", func(t *testing.T) {
		t.Parallel()
		f := newRolloutFixture(t)
		lp := f.lp
		id := f.create()
		f.active(id, nil, false)
		target := f.begin("scheduled", 100)
		count := f.node.count(f.node.ensures, id)
		f.sweep(f.now)
		require.Equal(t, count, f.node.count(f.node.ensures, id))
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
		outside := time.Date(2026, 10, 18, 17, 30, 0, 0, time.UTC)
		inside := outside.Add(time.Hour)
		f.sweep(outside)
		require.Equal(t, count, f.node.count(f.node.ensures, id))
		f.sweep(inside)
		f.waitApplied(id, target)
		row, err := f.row(id)
		require.NoError(t, err)
		require.True(t, row.OperationID.Valid)
		f.checkTransition(id, f.rollout, "forward", "pending", "upgrading", row.OperationID.String)
		r = patch(lp.w.adminA, lp.w.slugA, map[string]any{"maintenance_window": nil})
		expect(t, r, http.StatusOK, "")
		require.Nil(t, r.body["maintenance_window"])
	})
	t.Run("canary", func(t *testing.T) {
		t.Parallel()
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
			require.True(t, row.OperationID.Valid)
			f.checkTransition(id, f.rollout, "forward", "pending", "upgrading", row.OperationID.String)
		}
		require.Equal(t, 1, f.auditCount("autoPauseRuntimeRollout", f.rollout, "success"))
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
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":cancel", nil, bearer(lp.w.super)), http.StatusOK, "")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":resume", nil, bearer(lp.w.super)), http.StatusConflict, "INVALID_STATE")
		require.NotEmpty(t, target)
	})
	t.Run("blocked", func(t *testing.T) {
		t.Parallel()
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
		err := f.db.WithTenant(context.Background(), lp.w.tenantB, "", func(q *sqlc.Queries) error {
			_, err := q.RecordBlockedRuntimeNotice(context.Background(), sqlc.RecordBlockedRuntimeNoticeParams{TenantID: lp.w.tenantA, InstanceID: id, RuntimeVersionID: f.old})
			return err
		})
		require.Error(t, err)
	})
	t.Run("rollback and migration compatibility", func(t *testing.T) {
		t.Parallel()
		f := newRolloutFixture(t)
		lp := f.lp
		require.NoError(t, f.db.WithTx(context.Background(), func(q *sqlc.Queries) error {
			_, err := q.SetRuntimeVersionT3Metadata(context.Background(), sqlc.SetRuntimeVersionT3MetadataParams{
				ID:             f.old,
				T3V2Migrations: []byte(`[1,2]`),
			})
			return err
		}))
		pendingInst := f.create()
		incompatInst := f.create()
		target := createPublishedRuntime(t, lp.c, lp.w.super, fakeDigestImage(), map[string]any{
			"t3_v2_migrations":     []int{1, 2, 3},
			"controlled_access_v2": true,
		})
		r := lp.c.do(http.MethodPost, "/runtime-rollouts", map[string]any{
			"force": true, "reason": "Rollback integration test", "runtime_version_id": target, "strategy": "on_next_start",
		}, bearer(lp.w.super))
		expect(t, r, http.StatusCreated, "")
		f.rollout = r.str("id")
		f.sweep(f.now)

		require.NoError(t, f.db.WithScopeTx(context.Background(), store.Scope{TenantID: lp.w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE agent_instances
				SET runtime_version_id = $3, pending_runtime_version_id = NULL,
				    t3_recorded_migrations = '[{"id":1,"name":"m1"},{"id":2,"name":"m2"},{"id":3,"name":"m3"}]'::jsonb
				WHERE tenant_id = $1 AND id = $2`, lp.w.tenantA, incompatInst, target)
			return err
		}))

		rb := lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":rollback", map[string]any{"reason": "regression"}, bearer(lp.w.super))
		expect(t, rb, http.StatusOK, "")
		require.Equal(t, "cancelled", rb.str("status"))
		require.Equal(t, "rolling_back", rb.str("rollback_status"))

		expect(t, lp.c.do(http.MethodPost, "/runtimes/"+f.old+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusConflict, "CONFLICT")
		expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":rollback", map[string]any{"reason": "duplicate"}, bearer(lp.w.super)), http.StatusConflict, "INVALID_STATE")

		f.sweep(f.now)
		done := lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(lp.w.super))
		expect(t, done, http.StatusOK, "")
		require.Equal(t, "rolled_back", done.str("rollback_status"))
		summary, ok := done.body["rollback_summary"].(map[string]any)
		require.True(t, ok)
		require.GreaterOrEqual(t, summary["skipped_not_applied"].(float64), float64(1))
		require.Equal(t, float64(1), summary["skipped_incompatible"])
		pendingRow, err := f.row(pendingInst)
		require.NoError(t, err)
		require.Equal(t, domain.RuntimeRolloutRollbackStateSkippedNotApplied, pendingRow.RollbackState)
		incompatRow, err := f.row(incompatInst)
		require.NoError(t, err)
		require.Equal(t, domain.RuntimeRolloutRollbackStateSkippedIncompatible, incompatRow.RollbackState)
		require.Nil(t, lp.instance(lp.w.memberA, pendingInst).body["pending_runtime_version_id"])
		require.Equal(t, 1, f.auditCount("rollbackRuntimeRollout", f.rollout, "success"))
		require.Equal(t, 1, f.auditCount("completeRuntimeRolloutRollback", f.rollout, "success"))

		expect(t, lp.c.do(http.MethodPost, "/instances/"+incompatInst+":upgrade", map[string]any{"runtime_version_id": f.old}, bearer(lp.w.memberA), tenantHeader(lp.w.slugA)), http.StatusConflict, "RUNTIME_UPGRADE_REQUIRED")
	})
	t.Run("client version header enforcement", func(t *testing.T) {
		t.Parallel()
		f := newRolloutFixture(t)
		lp := f.lp
		gatedRT := createPublishedRuntime(t, lp.c, lp.w.super, fakeDigestImage(), map[string]any{"min_client_version": "0.2.0"})
		expect(t, lp.c.do(http.MethodPost, "/runtimes/"+gatedRT+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
		instID := f.create()
		expect(t, lp.c.do(http.MethodPost, "/instances/"+instID+":connect", nil, bearer(lp.w.memberA), tenantHeader(lp.w.slugA), func(req *http.Request) {
			req.Header.Set("X-OpenGent-Client-Version", "0.1.9")
		}), http.StatusConflict, "CLIENT_UPGRADE_REQUIRED")
		expect(t, lp.c.do(http.MethodPost, "/instances/"+instID+":connect", nil, bearer(lp.w.memberA), tenantHeader(lp.w.slugA), func(req *http.Request) {
			req.Header.Set("X-OpenGent-Client-Version", "0.2.0")
		}), http.StatusOK, "")
	})
}
