//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type rolloutSandboxDriver struct{ *entryRecordingPlatform }

func (rolloutSandboxDriver) Capabilities() provider.Capabilities {
	return (&opensandbox.Driver{}).Capabilities()
}

func (d rolloutSandboxDriver) Descriptor() domain.SandboxDriverDescriptor {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverOpenSandbox)
	return desc
}

func (d rolloutSandboxDriver) IsStopped(_ context.Context, _ sandbox.Target, inst provider.Instance) (bool, bool, error) {
	f := d.fakeSandboxPlatform
	f.mu.Lock()
	defer f.mu.Unlock()
	_, running := f.running[inst.ID]
	return !running, true, nil
}

func rolloutSandboxFixture(t *testing.T) (*rolloutFixture, *entryRecordingPlatform) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: fakeDigestImage()[0:8], SecretKey: fakeDigestImage()[0:16], Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: time.Hour}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	oldImage := fakeDigestImage()
	oldRuntime := useDefaultRuntime(t, c, w.super, oldImage)
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	platform := &entryRecordingPlatform{
		fakeSandboxPlatform: &fakeSandboxPlatform{t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{}},
		ensures:             map[string][]provider.EnsureRequest{},
	}
	driver := rolloutSandboxDriver{platform}
	registry, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: driver.Descriptor(), Driver: driver}})
	require.NoError(t, err)
	require.NoError(t, lp.built.Lifecycle.Sandboxes.SetRegistry(registry))
	require.NoError(t, lp.built.Targets.SetSandboxRegistry(registry))
	t.Cleanup(func() {
		platform.fakeSandboxPlatform.mu.Lock()
		defer platform.fakeSandboxPlatform.mu.Unlock()
		for _, cancel := range platform.running {
			cancel()
		}
	})
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://opensandbox.test:8090", "max_concurrency": 10,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if _, err := platformExec(`UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA); err != nil {
		t.Fatal(err)
	}

	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/plan", map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{"member_instances": 100, "member_running_instances": 100, "storage_gib": 10000}}, bearer(w.super)), 200, "")
	return &rolloutFixture{t: t, lp: lp, target: target, old: oldRuntime, now: time.Now().UTC()}, platform
}

func (f *rolloutFixture) instanceRow(id string) sqlc.AgentInstance {
	f.t.Helper()
	var inst sqlc.AgentInstance
	ctx := f.t.Context()
	require.NoError(f.t, db.WithTenant(ctx, f.lp.w.tenantA, "", func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.lp.w.tenantA, ID: id})
		return err
	}))
	return inst
}

func (f *rolloutFixture) change(action string, code int, reason string) {
	f.t.Helper()
	expect(f.t, f.lp.c.do(http.MethodPost, "/runtime-rollouts/"+f.rollout+":"+action, map[string]any{"reason": "rollout recovery fixture"}, bearer(f.lp.w.super)), code, reason)
}

func TestRuntimeRolloutRetainedSandbox(t *testing.T) {
	t.Run("rollback_first", func(t *testing.T) { checkRetainedSandbox(t, false) })
	t.Run("blocked_repair_first", func(t *testing.T) { checkRetainedSandbox(t, true) })
}

func checkRetainedSandbox(t *testing.T, repairFirst bool) {
	f, platform := rolloutSandboxFixture(t)
	lp := f.lp
	w, c := lp.w, lp.c
	stopped, sleeping, running, gone, pending, retained := f.create(), f.create(), f.create(), f.create(), f.create(), f.create()
	for _, id := range []string{stopped, sleeping, running, gone, retained} {
		f.action(id, "hibernate")
		lp.waitState(t, id, "hibernated")
	}
	target := f.begin("on_next_start", 100)
	f.sweep(f.now)
	expect(t, putSandboxUpgradeApply(c, w, w.adminA, "auto_rebuild"), http.StatusOK, "")
	for _, id := range []string{stopped, sleeping, running, gone} {
		f.action(id, "wake")
		f.waitApplied(id, target)
		inst := f.instanceRow(id)
		require.Equal(t, target, inst.SandboxRuntimeVersionID.String)
		require.Equal(t, inst.Image, inst.SandboxImage.String)
		if id == stopped {
			f.action(id, "stop")
			lp.waitState(t, id, "stopped")
		} else if id != running {
			f.action(id, "hibernate")
			lp.waitState(t, id, "hibernated")
		}
	}
	expect(t, putSandboxUpgradeApply(c, w, w.adminA, "on_rebuild"), http.StatusOK, "")
	tag, err := platformExec("UPDATE agent_instances SET sandbox_image=NULL,sandbox_runtime_version_id=NULL WHERE id=$1 AND tenant_id=$2 AND state='hibernated'", gone, w.tenantA)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
	f.action(retained, "wake")
	lp.waitState(t, retained, "running")
	f.sweep(f.now)
	row, err := f.row(retained)
	require.NoError(t, err)
	require.Equal(t, "failed", row.Status)
	retainedAfterWake := f.instanceRow(retained)
	require.Equal(t, target, retainedAfterWake.RuntimeVersionID)
	require.Equal(t, f.old, retainedAfterWake.SandboxRuntimeVersionID.String)
	count := func(id string) int {
		platform.mu.Lock()
		defer platform.mu.Unlock()
		return len(platform.ensures[id])
	}
	before := map[string]int{stopped: count(stopped), sleeping: count(sleeping), running: count(running)}
	retainedEnsures := count(retained)
	f.change("pause", http.StatusOK, "")
	healthy := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	expect(t, c.do(http.MethodPost, "/runtimes/"+target+":block", map[string]any{"reason": "regression"}, bearer(w.super)), http.StatusOK, "")
	if repairFirst {
		f.sweep(f.now)
	}
	f.change("rollback", http.StatusOK, "")
	f.sweep(f.now)
	require.Equal(t, 1, auditCount(t, "completeRuntimeRolloutRollback", f.rollout, "success"))
	if repairFirst {
		f.sweep(f.now.Add(24 * time.Hour))
		for _, id := range []string{stopped, sleeping, running, gone, retained} {
			tr, err := f.row(id)
			require.NoError(t, err)
			require.Equal(t, domain.RuntimeRolloutRollbackStateSkippedOverridden, tr.RollbackState)
			inst := f.instanceRow(id)
			require.Equal(t, healthy, inst.PendingRuntimeVersionID.String)
			require.Empty(t, inst.LastRuntimeRolloutID)
			require.Equal(t, 1, auditCount(t, "upgradeBlockedRuntime", id, "success"))
			require.Greater(t, inst.RuntimeVersionMutationSeq, tr.AppliedMutationSeq)
		}
		for id, n := range before {
			require.Equal(t, n, count(id))
			require.Equal(t, target, f.instanceRow(id).SandboxRuntimeVersionID.String)
		}
		require.Equal(t, retainedEnsures, count(retained))
		require.Equal(t, f.old, f.instanceRow(retained).SandboxRuntimeVersionID.String)
		require.False(t, f.instanceRow(pending).PendingRuntimeVersionID.Valid)
		return
	}
	for id, n := range before {
		inst := f.instanceRow(id)
		tr, err := f.row(id)
		require.NoError(t, err)
		require.Equal(t, domain.RuntimeRolloutRollbackStateFailed, tr.RollbackState)
		require.Equal(t, "sandbox_rebuild_required", tr.RollbackReason)
		require.Equal(t, target, inst.RuntimeVersionID)
		require.Equal(t, target, inst.SandboxRuntimeVersionID.String)
		require.Equal(t, inst.Image, inst.SandboxImage.String)
		require.Equal(t, f.rollout, inst.LastRuntimeRolloutID)
		require.Equal(t, tr.AppliedMutationSeq, inst.RuntimeVersionMutationSeq)
		require.False(t, inst.PendingRuntimeVersionID.Valid)
		require.Equal(t, n, count(id))
	}
	for _, id := range []string{pending, retained, gone} {
		tr, err := f.row(id)
		require.NoError(t, err)
		want := domain.RuntimeRolloutRollbackStateSkippedNotApplied
		if id == gone {
			want = domain.RuntimeRolloutRollbackStateRolledBack
		}
		require.Equal(t, want, tr.RollbackState)
		inst := f.instanceRow(id)
		if id == retained {
			require.Equal(t, "sandbox_retained_previous_image", tr.RollbackReason)
			require.Equal(t, retainedEnsures, count(id))
			require.Equal(t, tr.AppliedMutationSeq, inst.RuntimeVersionMutationSeq)
			require.Equal(t, f.old, inst.RuntimeVersionID)
			require.Equal(t, tr.PreviousImage, inst.Image)
			require.Equal(t, f.old, inst.SandboxRuntimeVersionID.String)
			require.Equal(t, f.rollout, inst.LastRuntimeRolloutID)
			require.False(t, inst.PendingRuntimeVersionID.Valid)
		} else {
			require.Equal(t, f.old, inst.RuntimeVersionID)
			require.False(t, inst.PendingRuntimeVersionID.Valid)
		}
	}
	f.sweep(f.now.Add(24 * time.Hour))
	for id, n := range before {
		inst := f.instanceRow(id)
		require.Equal(t, healthy, inst.PendingRuntimeVersionID.String)
		require.Equal(t, target, inst.SandboxRuntimeVersionID.String)
		require.Equal(t, n, count(id))
		tr, err := f.row(id)
		require.NoError(t, err)
		require.Equal(t, "sandbox_rebuild_required", tr.RollbackReason)
	}
	require.Equal(t, 1, auditCount(t, "completeRuntimeRolloutRollback", f.rollout, "success"))
	require.NoError(t, db.WithTx(t.Context(), func(q *sqlc.Queries) error {
		rv, err := q.GetDefaultRuntimeVersion(t.Context())
		require.Equal(t, healthy, rv.ID)
		return err
	}))
}

func TestRuntimeRolloutRejectsExpiredMetadataGeneration(t *testing.T) {
	f := newRolloutFixture(t)
	id := f.create()
	target := f.begin("on_next_start", 100)
	f.sweep(f.now)
	before := f.instanceRow(id)
	require.Equal(t, target, before.PendingRuntimeVersionID.String)
	tag, err := platformExec("UPDATE runtime_versions SET metadata_revision=metadata_revision+1 WHERE id=$1", target)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
	require.NoError(t, db.WithTenant(t.Context(), before.TenantID, "", func(q *sqlc.Queries) error {
		inst, err := q.LockInstance(t.Context(), sqlc.LockInstanceParams{TenantID: before.TenantID, ID: id})
		if err != nil {
			return err
		}
		eff, _, err := lifecycle.EffectiveEnsureInstance(t.Context(), q, inst)
		require.NoError(t, err)
		require.Equal(t, f.old, eff.RuntimeVersionID)
		cur, res, err := lifecycle.ApplyPending(t.Context(), q, inst)
		require.NoError(t, err)
		require.True(t, res.Waiting)
		require.Equal(t, before.RuntimeVersionMutationSeq, cur.RuntimeVersionMutationSeq)
		require.Equal(t, before.PendingRuntimeVersionID, cur.PendingRuntimeVersionID)
		return nil
	}))
	f.sweep(f.now)
	f.change("resume", http.StatusConflict, "CONFLICT")
	r := f.lp.c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, bearer(f.lp.w.super))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, "paused", r.str("status"))
	var rollout sqlc.RuntimeRollout
	require.NoError(t, db.WithTx(f.t.Context(), func(q *sqlc.Queries) error {
		var err error
		rollout, err = q.GetRuntimeRollout(f.t.Context(), f.rollout)
		return err
	}))
	var runtime sqlc.RuntimeVersion
	require.NoError(t, db.WithTx(f.t.Context(), func(q *sqlc.Queries) error {
		var err error
		runtime, err = q.GetRuntimeVersionByID(f.t.Context(), target)
		return err
	}))
	require.Equal(t, rollout.MetadataRevision+1, runtime.MetadataRevision)
}

func TestRuntimeRolloutEmergencyRollback(t *testing.T) {
	for _, mode := range []string{"default_changed", "blocked", "blocked_before_sweep"} {
		t.Run(mode, func(t *testing.T) {
			f := newRolloutFixture(t)
			c, super := f.lp.c, bearer(f.lp.w.super)
			target := f.begin("canary", 10)
			f.change("pause", http.StatusOK, "")
			expect(t, c.do(http.MethodPost, "/runtimes/"+f.old+":set-default", runtimeTestOverride(), super), http.StatusOK, "")
			if mode != "default_changed" {
				expect(t, c.do(http.MethodPost, "/runtimes/"+target+":block", map[string]any{"reason": "regression"}, super), http.StatusOK, "")
			}
			if mode == "blocked_before_sweep" {
				_, err := platformExec("UPDATE runtime_rollouts SET status='active' WHERE id=$1", f.rollout)
				require.NoError(t, err)
				f.sweep(f.now)
				f.sweep(f.now)
				r := c.do(http.MethodGet, "/runtime-rollouts/"+f.rollout, nil, super)
				require.Equal(t, "target_runtime_blocked", r.str("pause_reason"))
				require.Equal(t, 1, auditCount(t, "autoPauseRuntimeRollout", f.rollout, "success"))
			}
			f.change("resume", http.StatusConflict, "CONFLICT")
			f.change("rollback", http.StatusOK, "")
			f.sweep(f.now)
			require.NoError(t, db.WithTx(t.Context(), func(q *sqlc.Queries) error {
				rv, err := q.GetDefaultRuntimeVersion(t.Context())
				require.Equal(t, f.old, rv.ID)
				return err
			}))
		})
	}
}

func TestRuntimeRolloutDeadlineKeepsOperationEvidence(t *testing.T) {
	f := newRolloutFixture(t)
	id := f.create()
	f.begin("on_next_start", 100)
	f.sweep(f.now)
	inst := f.instanceRow(id)
	opID := ids.New(ids.Operation)
	require.NoError(t, db.WithTenant(t.Context(), inst.TenantID, "", func(q *sqlc.Queries) error {
		op, err := q.CreateOperation(t.Context(), sqlc.CreateOperationParams{
			ID: opID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, InstanceID: id, TargetID: inst.TargetID,
			Type: lifecycle.OpRestart, Status: lifecycle.OpStatusRunning, Phase: "restart", ActorType: "system",
		})
		if err != nil {
			return err
		}
		_, err = q.MarkRuntimeRolloutUpgrading(t.Context(), sqlc.MarkRuntimeRolloutUpgradingParams{
			TenantID: inst.TenantID, InstanceID: id, RolloutID: f.rollout, OperationID: pgtype.Text{Valid: true, String: op.ID},
		})
		return err
	}))
	f.change("rollback", http.StatusOK, "")
	f.sweep(f.now.Add(time.Hour))
	tr, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, domain.RuntimeRolloutRollbackStateWaitingActiveOp, tr.RollbackState)
	f.sweep(f.now.Add(25 * time.Hour))
	tr, err = f.row(id)
	require.NoError(t, err)
	require.Equal(t, domain.RuntimeRolloutRollbackStateFailed, tr.RollbackState)
	require.Equal(t, "operation_timeout_manual_recovery", tr.RollbackReason)
	require.Equal(t, opID, tr.OperationID.String)
	require.Equal(t, 1, auditCount(t, "completeRuntimeRolloutRollback", f.rollout, "success"))
	require.Equal(t, inst.PendingRuntimeVersionID, f.instanceRow(id).PendingRuntimeVersionID)
	_, err = platformExec("UPDATE operations SET status='failed' WHERE id=$1 AND instance_id=$2", opID, id)
	require.NoError(t, err)
	f.sweep(f.now.Add(26 * time.Hour))
	require.False(t, f.instanceRow(id).PendingRuntimeVersionID.Valid)
	require.Equal(t, 1, auditCount(t, "clearStaleRuntimeRolloutInstance", id, "success"))
	after, err := f.row(id)
	require.NoError(t, err)
	require.Equal(t, tr.OperationID, after.OperationID)
	require.Equal(t, tr.RollbackReason, after.RollbackReason)
	f.checkTransition(id, f.rollout, "rollback", domain.RuntimeRolloutRollbackStateWaitingActiveOp, domain.RuntimeRolloutRollbackStateFailed, opID)
}

func TestRuntimeRolloutRestorePriorVersionAfterDefaultChange(t *testing.T) {
	f := newRolloutFixture(t)
	lp := f.lp
	running, stopped, legacy, overridden := f.create(), f.create(), f.create(), f.create()
	target := f.begin("on_next_start", 100)
	f.sweep(f.now)
	for _, id := range []string{running, stopped, legacy} {
		f.action(id, "restart")
		f.waitApplied(id, target)
	}
	f.action(stopped, "stop")
	lp.waitState(t, stopped, "stopped")
	f.change("pause", http.StatusOK, "")
	healthy := useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
	_, err := platformExec("UPDATE runtime_rollout_instances SET previous_image='' WHERE rollout_id=$1 AND instance_id=$2", f.rollout, legacy)
	require.NoError(t, err)
	_, err = platformExec("UPDATE agent_instances SET runtime_version_mutation_seq=runtime_version_mutation_seq+1 WHERE id=$1", overridden)
	require.NoError(t, err)
	f.change("rollback", http.StatusOK, "")
	f.sweep(f.now)
	eventually(t, "rollback restart confirmed", func() bool {
		f.sweep(f.now)
		tr, err := f.row(running)
		return err == nil && tr.RollbackState == domain.RuntimeRolloutRollbackStateRolledBack
	})
	for id, want := range map[string]string{
		running: domain.RuntimeRolloutRollbackStateRolledBack, stopped: domain.RuntimeRolloutRollbackStateRolledBack,
		legacy: domain.RuntimeRolloutRollbackStateSkippedIncompatible, overridden: domain.RuntimeRolloutRollbackStateSkippedOverridden,
	} {
		tr, err := f.row(id)
		require.NoError(t, err)
		require.Equal(t, want, tr.RollbackState, tr.RollbackReason)
		inst := f.instanceRow(id)
		if id == overridden {
			require.Equal(t, target, inst.PendingRuntimeVersionID.String)
			require.Equal(t, f.old, inst.RuntimeVersionID)
			continue
		}
		require.False(t, inst.PendingRuntimeVersionID.Valid)
		if id == legacy {
			require.Equal(t, target, inst.RuntimeVersionID)
		} else {
			require.Equal(t, f.old, inst.RuntimeVersionID)
			require.Equal(t, tr.PreviousImage, inst.Image)
		}
		switch id {
		case running:
			require.True(t, tr.RollbackOperationID.Valid)
			require.Equal(t, tr.RollbackOperationID, inst.LastEnsureOpID)
		case stopped:
			require.Equal(t, string(domain.StateStopped), inst.State)
			require.False(t, tr.RollbackOperationID.Valid)
		}
	}
	require.NoError(t, db.WithTx(t.Context(), func(q *sqlc.Queries) error {
		rv, err := q.GetDefaultRuntimeVersion(t.Context())
		require.Equal(t, healthy, rv.ID)
		return err
	}))
	for _, runtimeID := range []string{f.old, target} {
		expect(t, lp.c.do(http.MethodPost, "/runtimes/"+runtimeID+":block", map[string]any{"reason": "security fix"}, bearer(lp.w.super)), http.StatusOK, "")
	}
	for _, id := range []string{running, legacy} {
		f.active(id, nil, false)
	}
	f.sweep(f.now)
	f.sweep(f.now)
	for _, id := range []string{running, legacy} {
		lp.waitState(t, id, "running")
		require.Equal(t, healthy, f.instanceRow(id).RuntimeVersionID)
		require.Equal(t, 1, auditCount(t, "upgradeBlockedRuntime", id, "success"))
	}
	require.Equal(t, healthy, f.instanceRow(stopped).PendingRuntimeVersionID.String)
}
