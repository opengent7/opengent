//go:build integration

package test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestD144RowsDoNotBlockTenantOrProjectDeletion guards against foreign keys that block the cascade
// used by project/tenant deletion (project delete requires all instances purged, then relies on cascade).
// Regression: ephemeral_instance_leases / snapshot_restore_grants once referenced agent_instances with
// ON DELETE RESTRICT, making any project that hosted a RuntimeVerification instance undeletable.
func TestD144RowsDoNotBlockTenantOrProjectDeletion(t *testing.T) {
	c := newClient(t, nil)
	ctx := context.Background()
	rv := useDefaultRuntime(t, c, setupWorld(t, c).super, fakeDigestImage())

	type scenario struct {
		name string
		seed func(tx pgx.Tx, tnt, prj, usr, tgt string) error
		del  func(tx pgx.Tx, tnt, prj string) error
	}
	exec := func(tx pgx.Tx, q string, a ...any) error { _, err := tx.Exec(ctx, q, a...); return err }
	inst := func(tx pgx.Tx, tnt, prj, usr, tgt string) (string, error) {
		id := ids.New(ids.Instance)
		return id, exec(tx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, target_id, instance_class,
			cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
			VALUES ($1,$2,$3,$4,$5,'stopped',$6,'standard',1000,1073741824,1073741824,$7,$8,'standard','ephemeral')`,
			id, tnt, prj, usr, "eph-"+id[len(id)-8:], tgt, rv, fakeDigestImage())
	}
	lease := func(tx pgx.Tx, tnt, insID, state string) error {
		return exec(tx, `INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, state, expires_at, delete_requested_at, purge_verified_at)
			VALUES ($1,$2,$3,'runtime_verification','rvf_x',$4, now(), now(), CASE WHEN $4='purged' THEN now() END)`,
			ids.New(ids.EphemeralLease), tnt, insID, state)
	}
	evalChain := func(tx pgx.Tx, tnt, prj, usr, tgt string, withApproval bool) error {
		suite, run, trial := ids.New(ids.EvalSuite), ids.New(ids.EvalRun), ids.New(ids.EvalTrial)
		if err := exec(tx, `INSERT INTO eval_suites (id, tenant_id, project_id, name, seed_ref) VALUES ($1,$2,$3,'s','ref')`, suite, tnt, prj); err != nil {
			return err
		}
		if err := exec(tx, `INSERT INTO eval_runs (id, tenant_id, suite_id) VALUES ($1,$2,$3)`, run, tnt, suite); err != nil {
			return err
		}
		var appr any
		if withApproval {
			a := ids.New(ids.PluginEvalApproval)
			if err := exec(tx, `INSERT INTO plugin_eval_approvals (id, tenant_id, plugin_id, spec, integrity_digest, tos_ack_actor, approved_by)
				VALUES ($1,$2,'mpp_x','spec','sha256-x',$3,$3)`, a, tnt, usr); err != nil {
				return err
			}
			appr = a
		}
		return exec(tx, `INSERT INTO eval_trials (id, tenant_id, run_id, suite_id, arm_key, target_id, eval_approval_id) VALUES ($1,$2,$3,$4,'a',$5,$6)`,
			trial, tnt, run, suite, tgt, appr)
	}
	delTenant := func(tx pgx.Tx, tnt, _ string) error {
		if err := exec(tx, `UPDATE tenants SET status='deleting' WHERE id=$1`, tnt); err != nil {
			return err
		}
		return exec(tx, `DELETE FROM tenants WHERE id=$1 AND status='deleting'`, tnt)
	}
	delProject := func(tx pgx.Tx, tnt, prj string) error {
		return exec(tx, `DELETE FROM projects WHERE tenant_id=$1 AND id=$2`, tnt, prj)
	}

	scenarios := []scenario{
		{"tenant delete / purged RV lease", func(tx pgx.Tx, tnt, prj, usr, tgt string) error {
			i, err := inst(tx, tnt, prj, usr, tgt)
			if err != nil {
				return err
			}
			return lease(tx, tnt, i, "purged")
		}, delTenant},
		{"tenant delete / eval trial on target (no approval)", func(tx pgx.Tx, tnt, prj, usr, tgt string) error {
			return evalChain(tx, tnt, prj, usr, tgt, false)
		}, delTenant},
		{"tenant delete / eval trial pinned to #31 approval", func(tx pgx.Tx, tnt, prj, usr, tgt string) error {
			return evalChain(tx, tnt, prj, usr, tgt, true)
		}, delTenant},
		{"project delete / purged RV lease", func(tx pgx.Tx, tnt, prj, usr, tgt string) error {
			i, err := inst(tx, tnt, prj, usr, tgt)
			if err != nil {
				return err
			}
			return lease(tx, tnt, i, "purged")
		}, delProject},
		{"project delete / still-active RV lease (sweeper never ran)", func(tx pgx.Tx, tnt, prj, usr, tgt string) error {
			i, err := inst(tx, tnt, prj, usr, tgt)
			if err != nil {
				return err
			}
			return lease(tx, tnt, i, "active")
		}, delProject},
		{"project delete / consumed cross-instance fork grant", func(tx pgx.Tx, tnt, prj, usr, tgt string) error {
			src, err := inst(tx, tnt, prj, usr, tgt)
			if err != nil {
				return err
			}
			dst, err := inst(tx, tnt, prj, usr, tgt)
			if err != nil {
				return err
			}
			snap, op := ids.New(ids.Snapshot), ids.New(ids.Operation)
			if err := exec(tx, `INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, object_key)
				VALUES ($1,$2,$3,$4,$5,'manual',$6)`, snap, tnt, prj, src, usr, "snapshots/"+src+"/"+snap); err != nil {
				return err
			}
			if err := exec(tx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type, requested_by)
				VALUES ($1,$2,$3,$4,'restore','succeeded','user',$5)`, op, tnt, prj, dst, usr); err != nil {
				return err
			}
			return exec(tx, `INSERT INTO snapshot_restore_grants (id, tenant_id, owner_id, source_snapshot_id, source_instance_id, dest_instance_id,
				operation_id, read_only, expires_at, consumed_at) VALUES ($1,$2,$3,$4,$5,$6,$7,true,now(),now())`,
				ids.New(ids.SnapshotRestoreGrant), tnt, usr, snap, src, dst, op)
		}, delProject},
	}

	for n, sc := range scenarios {
		tnt, prj, usr, tgt, plan := ids.New(ids.Tenant), ids.New(ids.Project), ids.New(ids.User), ids.New(ids.Target), ids.New(ids.Plan)
		err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			for _, s := range []struct {
				q string
				a []any
			}{
				{`INSERT INTO plans (id, key, name) VALUES ($1,$2,'p')`, []any{plan, fmt.Sprintf("p%d-%d", n, time.Now().UnixNano())}},
				{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1,$2,'t',$3)`, []any{tnt, fmt.Sprintf("rv%d-%d", n, time.Now().UnixNano()%1e9), plan}},
				{`INSERT INTO users (id, email, name) VALUES ($1,$2,'u')`, []any{usr, fmt.Sprintf("u%d-%d@x.test", n, time.Now().UnixNano())}},
				{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1,$2,'p1','p1')`, []any{prj, tnt}},
				{`INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1,$2,'d','docker')`, []any{tgt, tnt}},
			} {
				if err := exec(tx, s.q, s.a...); err != nil {
					return fmt.Errorf("base seed: %w", err)
				}
			}
			return sc.seed(tx, tnt, prj, usr, tgt)
		})
		if err != nil {
			t.Fatalf("%s: seed: %v", sc.name, err)
		}
		derr := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return sc.del(tx, tnt, prj)
		})
		if derr != nil {
			t.Errorf("%s: deletion blocked: %v", sc.name, derr)
		}
	}

	// Negative case: a lease whose provider cleanup is unverified must keep blocking project deletion.
	tnt, prj, usr, tgt, plan := ids.New(ids.Tenant), ids.New(ids.Project), ids.New(ids.User), ids.New(ids.Target), ids.New(ids.Plan)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, s := range []struct {
			q string
			a []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1,$2,'p')`, []any{plan, fmt.Sprintf("pn-%d", time.Now().UnixNano())}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1,$2,'t',$3)`, []any{tnt, fmt.Sprintf("rvn-%d", time.Now().UnixNano()%1e9), plan}},
			{`INSERT INTO users (id, email, name) VALUES ($1,$2,'u')`, []any{usr, fmt.Sprintf("un-%d@x.test", time.Now().UnixNano())}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1,$2,'p1','p1')`, []any{prj, tnt}},
			{`INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1,$2,'d','docker')`, []any{tgt, tnt}},
		} {
			if err := exec(tx, s.q, s.a...); err != nil {
				return err
			}
		}
		i, err := inst(tx, tnt, prj, usr, tgt)
		if err != nil {
			return err
		}
		return lease(tx, tnt, i, "cleanup_required")
	}); err != nil {
		t.Fatalf("seed cleanup_required lease: %v", err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return delProject(tx, tnt, prj)
	}); err == nil {
		t.Fatal("project deletion must stay blocked while an ephemeral lease is cleanup_required")
	}
}
