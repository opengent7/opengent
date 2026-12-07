//go:build integration

package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestLifecycleAndEnvironmentEventsMigrationDownUp(t *testing.T) {
	const previousVersion, version = int64(20261201120000), int64(20261202120000)
	ctx := context.Background()
	dbURL := startEmptyPostgres(t)

	cfg, err := pgx.ParseConfig(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	bootDB := stdlib.OpenDB(*cfg)
	bootMigrator, err := goose.NewProvider(goose.DialectPostgres, bootDB, mustSub(migrations, "migrations"))
	if err != nil {
		_ = bootDB.Close()
		t.Fatal(err)
	}
	if _, err := bootMigrator.UpTo(ctx, previousVersion); err != nil {
		_ = bootDB.Close()
		t.Fatal(err)
	}

	// 植入两个租户的旧版在途行（含 await_stop、await_stop_with_pending_session_revoke 与 restart），
	// 随后把表所有者角色降权为 NOSUPERUSER NOBYPASSRLS 并换新连接执行 20261202120000，验证 FORCE RLS 下跨租户回填生效。
	if _, err := bootDB.ExecContext(ctx, `
		INSERT INTO users (id, email, name) VALUES
			('usr_mig_a', 'miga@example.com', 'MA'),
			('usr_mig_b', 'migb@example.com', 'MB');
		INSERT INTO runtime_versions (id, version, image_ref, t3_version, agent_constraints)
		VALUES ('rtv_mig', '0.1.0', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', '0.1.0', '{}');
		INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone) VALUES
			('tnt_mig_a', 'MigA', 'mig-a', 'pln_default', 'zh-CN', 'Asia/Shanghai'),
			('tnt_mig_b', 'MigB', 'mig-b', 'pln_default', 'zh-CN', 'Asia/Shanghai');
		INSERT INTO projects (id, tenant_id, name, slug) VALUES
			('prj_mig_a', 'tnt_mig_a', 'PA', 'pa'),
			('prj_mig_b', 'tnt_mig_b', 'PB', 'pb');
		INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level) VALUES
			('ins_mig_a1', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'a1', 'waking', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_a2', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'a2', 'restarting', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_a3', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'a3', 'restarting', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_sched', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'sched', 'pending', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_rb_pre', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'rb-pre', 'rebuilding', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_rb_del', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'rb-del', 'failed', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_snap_pre', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'snap-pre', 'stopped', 'stopped', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_snap_sent', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'snap-sent', 'stopped', 'stopped', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_snap_res', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'snap-res', 'snapshotting', 'stopped', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_snap_fail_key', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'snap-fail-key', 'snapshotting', 'stopped', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_snap_unsched', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'snap-unsched', 'snapshotting', 'stopped', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_snap_unsched_del', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'snap-unsched-del', 'stopped', 'stopped', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_rb_unplaced', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'rb-unplaced', 'failed', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_rb_fb', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'rb-fb', 'rebuilding', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_snap_unplaced', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'snap-unplaced', 'stopped', 'stopped', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_snap_unavail', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'snap-unavail', 'stopped', 'stopped', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_snap_run', 'tnt_mig_a', 'prj_mig_a', 'usr_mig_a', 'snap-run', 'snapshotting', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard'),
			('ins_mig_b1', 'tnt_mig_b', 'prj_mig_b', 'usr_mig_b', 'b1', 'starting', 'running', 'c', 1000, 1000, 1000, 'rtv_mig', 'registry.test/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'standard');
		INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, status, wrapped_key, error, completed_at) VALUES
			('snp_mig_res', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_res', 'usr_mig_a', 'manual', 'available', NULL, '', now()),
			('snp_mig_fail_key', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_fail_key', 'usr_mig_a', 'manual', 'failed', '\x01020304'::bytea, 'upload failed', NULL),
			('snp_mig_unsched', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_unsched', 'usr_mig_a', 'manual', 'failed', NULL, 'NO_CAPACITY: UNSCHEDULABLE: 0/1 nodes are available', NULL),
			('snp_mig_rb_unplaced', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_rb_unplaced', 'usr_mig_a', 'pre_rebuild', 'failed', NULL, 'no snapshot is available to restore this instance', NULL),
			('snp_mig_rb_hist', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_rb_fb', 'usr_mig_a', 'manual', 'available', '\x01020304'::bytea, '', now()),
			('snp_mig_unplaced', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_unplaced', 'usr_mig_a', 'manual', 'failed', NULL, 'the node holding this instance has been removed', NULL),
			('snp_mig_unavail', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_unavail', 'usr_mig_a', 'manual', 'failed', NULL, 'NODE_UNAVAILABLE: the node is not connected', NULL);
		INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, snapshot_id, restore_snapshot_id, resume_state, error_code, error_message, started_at, cancel_requested_at, actor_type) VALUES
			('op_mig_a1', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_a1', 'wake', 'running', 'await_stop', 2, NULL, NULL, '', '', '', now(), now(), 'user'),
			('op_mig_a2', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_a2', 'restart', 'running', 'await_stop', 1, NULL, NULL, '', '', '', now(), NULL, 'user'),
			('op_mig_reset', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_a3', 'restart', 'running', 'await_stop', 1, NULL, NULL, '', '', '', now(), NULL, 'user'),
			('op_mig_sched', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_sched', 'create', 'running', 'schedule', 0, NULL, NULL, '', '', '', now(), NULL, 'user'),
			('op_mig_rb_pre', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_rb_pre', 'rebuild', 'running', 'rebuild_delete', 0, NULL, NULL, '', '', '', now(), NULL, 'user'),
			('op_mig_rb_del', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_rb_del', 'rebuild', 'failed', 'await_rebuild_delete', 3, NULL, NULL, '', '', '', now(), NULL, 'user'),
			('op_mig_rb_unplaced', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_rb_unplaced', 'rebuild', 'failed', 'rebuild_delete', 0, 'snp_mig_rb_unplaced', NULL, 'failed', 'RESTORE_FAILED', 'no snapshot is available to restore this instance', now(), NULL, 'user'),
			('op_mig_rb_fb', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_rb_fb', 'rebuild', 'running', 'rebuild_delete', 0, NULL, 'snp_mig_rb_hist', 'failed', '', '', now(), NULL, 'user'),
			('op_mig_snap_pre', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_pre', 'snapshot', 'running', 'snapshot_ensure', 0, NULL, NULL, 'stopped', '', '', now(), NULL, 'user'),
			('op_mig_snap_sent', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_sent', 'snapshot', 'running', 'await_snapshot_ensure', 1, NULL, NULL, 'stopped', '', '', now(), NULL, 'user'),
			('op_mig_snap_res', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_res', 'snapshot', 'running', 'snapshot_resume', 1, 'snp_mig_res', NULL, 'stopped', '', '', now(), NULL, 'user'),
			('op_mig_snap_fail_key', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_fail_key', 'snapshot', 'running', 'snapshot_resume', 0, 'snp_mig_fail_key', NULL, 'stopped', '', '', now(), NULL, 'user'),
			('op_mig_snap_unsched', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_unsched', 'snapshot', 'running', 'snapshot_resume', 0, 'snp_mig_unsched', NULL, 'stopped', '', '', now(), NULL, 'user'),
			('op_mig_snap_unsched_del', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_unsched_del', 'snapshot', 'failed', 'snapshot_resume', 0, NULL, NULL, 'stopped', 'SNAPSHOT_FAILED', 'NO_CAPACITY: UNSCHEDULABLE: 0/1 nodes are available', now(), NULL, 'user'),
			('op_mig_snap_unplaced', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_unplaced', 'snapshot', 'failed', 'snapshot_resume', 0, 'snp_mig_unplaced', NULL, 'stopped', 'SNAPSHOT_FAILED', 'the node holding this instance has been removed', now(), NULL, 'user'),
			('op_mig_snap_unavail', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_unavail', 'snapshot', 'running', 'snapshot_resume', 0, 'snp_mig_unavail', NULL, 'stopped', '', '', now(), NULL, 'user'),
			('op_mig_snap_run', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_run', 'snapshot', 'running', 'await_ready', 0, NULL, NULL, 'running', '', '', now(), NULL, 'user'),
			('op_mig_b1', 'tnt_mig_b', 'prj_mig_b', 'ins_mig_b1', 'start', 'running', 'await_stop_with_pending_session_revoke', 3, NULL, NULL, '', '', '', now(), now(), 'user');
		INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, status, wrapped_key, operation_id, error, completed_at)
		VALUES ('snp_mig_rb_pre_fail', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_rb_fb', 'usr_mig_a', 'pre_rebuild', 'failed', '\x01020304'::bytea, 'op_mig_rb_fb', 'SNAPSHOT_FAILED: upload failed', NULL);
		-- 在执行 20261202120000 迁移之前，模拟旧版 restart 的 stopped() 已把 attempts 从 1 清零（触发器尚未安装）。
		UPDATE operations SET phase = 'ensure', attempts = 0 WHERE id = 'op_mig_reset';
		CREATE ROLE og_owner LOGIN PASSWORD 'opengent' NOSUPERUSER NOBYPASSRLS;
		ALTER SCHEMA public OWNER TO og_owner;
		GRANT ALL ON SCHEMA public TO og_owner;
		DO $$
		DECLARE
			r record;
		BEGIN
			FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' LOOP
				EXECUTE format('ALTER TABLE public.%I OWNER TO og_owner', r.tablename);
			END LOOP;
			FOR r IN SELECT sequencename FROM pg_sequences WHERE schemaname = 'public' LOOP
				EXECUTE format('ALTER SEQUENCE public.%I OWNER TO og_owner', r.sequencename);
			END LOOP;
			FOR r IN SELECT oid::regprocedure AS fn FROM pg_proc WHERE pronamespace = 'public'::regnamespace LOOP
				EXECUTE format('ALTER FUNCTION %s OWNER TO og_owner', r.fn);
			END LOOP;
		END $$;
	`); err != nil {
		_ = bootDB.Close()
		t.Fatal(err)
	}
	_ = bootDB.Close()

	ownerCfg := *cfg
	ownerCfg.User = "og_owner"
	db := stdlib.OpenDB(ownerCfg)
	defer func() { _ = db.Close() }()

	var isSuper, bypassRLS bool
	if err := db.QueryRowContext(ctx, `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&isSuper, &bypassRLS); err != nil {
		t.Fatal(err)
	}
	if isSuper || bypassRLS {
		t.Fatalf("expected NOSUPERUSER NOBYPASSRLS owner role, got rolsuper=%v rolbypassrls=%v", isSuper, bypassRLS)
	}

	migrator, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}

	verifyTx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyTx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		_ = verifyTx.Rollback()
		t.Fatal(err)
	}
	type row struct {
		attempts         int
		phaseAttempts    int
		maxDispatched    int
		ensureDispatched bool
		withdraw         string
	}
	want := map[string]row{
		"op_mig_a1":               {attempts: 2, phaseAttempts: 2, maxDispatched: 100000, ensureDispatched: true, withdraw: "cancel"},
		"op_mig_a2":               {attempts: 1, phaseAttempts: 1, maxDispatched: 100000, ensureDispatched: false, withdraw: ""},
		"op_mig_reset":            {attempts: 0, phaseAttempts: 0, maxDispatched: 100000, ensureDispatched: false, withdraw: ""},
		"op_mig_sched":            {attempts: 0, phaseAttempts: 0, maxDispatched: 100000, ensureDispatched: false, withdraw: ""},
		"op_mig_rb_pre":           {attempts: 0, phaseAttempts: 0, maxDispatched: 100000, ensureDispatched: false, withdraw: ""},
		"op_mig_rb_del":           {attempts: 3, phaseAttempts: 0, maxDispatched: 3, ensureDispatched: false, withdraw: ""},
		"op_mig_rb_unplaced":      {attempts: 0, phaseAttempts: 0, maxDispatched: 0, ensureDispatched: false, withdraw: ""},
		"op_mig_rb_fb":            {attempts: 0, phaseAttempts: 0, maxDispatched: 100000, ensureDispatched: true, withdraw: ""},
		"op_mig_snap_pre":         {attempts: 0, phaseAttempts: 0, maxDispatched: 100000, ensureDispatched: false, withdraw: ""},
		"op_mig_snap_sent":        {attempts: 1, phaseAttempts: 1, maxDispatched: 100000, ensureDispatched: true, withdraw: ""},
		"op_mig_snap_res":         {attempts: 1, phaseAttempts: 1, maxDispatched: 100000, ensureDispatched: true, withdraw: ""},
		"op_mig_snap_fail_key":    {attempts: 0, phaseAttempts: 0, maxDispatched: 100000, ensureDispatched: true, withdraw: ""},
		"op_mig_snap_unsched":     {attempts: 0, phaseAttempts: 0, maxDispatched: 100000, ensureDispatched: true, withdraw: ""},
		"op_mig_snap_unsched_del": {attempts: 0, phaseAttempts: 0, maxDispatched: 0, ensureDispatched: true, withdraw: ""},
		"op_mig_snap_unplaced":    {attempts: 0, phaseAttempts: 0, maxDispatched: 0, ensureDispatched: false, withdraw: ""},
		"op_mig_snap_unavail":     {attempts: 0, phaseAttempts: 0, maxDispatched: 100000, ensureDispatched: false, withdraw: ""},
		"op_mig_snap_run":         {attempts: 0, phaseAttempts: 0, maxDispatched: 100000, ensureDispatched: false, withdraw: ""},
		"op_mig_b1":               {attempts: 3, phaseAttempts: 3, maxDispatched: 100000, ensureDispatched: true, withdraw: "cancel"},
	}
	for id, exp := range want {
		var got row
		if err := verifyTx.QueryRowContext(ctx,
			`SELECT attempts, phase_attempts, max_dispatched_attempt, ensure_dispatched, withdraw_reason FROM operations WHERE id = $1`, id,
		).Scan(&got.attempts, &got.phaseAttempts, &got.maxDispatched, &got.ensureDispatched, &got.withdraw); err != nil {
			_ = verifyTx.Rollback()
			t.Fatalf("query %s: %v", id, err)
		}
		if got != exp {
			_ = verifyTx.Rollback()
			t.Fatalf("backfill for %s under NOSUPERUSER NOBYPASSRLS = %+v, want %+v", id, got, exp)
		}
	}
	// 迁移前处于 schedule(attempts=0) 的 create 在升级后以 NO_CAPACITY 结束，即使 max_dispatched_attempt=100000，
	// 生产 InstanceHasEnsureHistory 查询仍必须返回 false，使首次 :retry 保留 AllowCreateData=true。
	if _, err := verifyTx.ExecContext(ctx, `
		UPDATE operations SET status = 'failed', error_code = 'NO_CAPACITY', finished_at = now()
		WHERE tenant_id = 'tnt_mig_a' AND id = 'op_mig_sched'
	`); err != nil {
		_ = verifyTx.Rollback()
		t.Fatal(err)
	}
	var schedEnsured, wokeEnsured bool
	if err := verifyTx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM operations o
			WHERE o.tenant_id = 'tnt_mig_a' AND o.instance_id = 'ins_mig_sched'
			  AND o.id <> 'op_mig_retry' AND o.ensure_dispatched
		)
	`).Scan(&schedEnsured); err != nil {
		_ = verifyTx.Rollback()
		t.Fatal(err)
	}
	if schedEnsured {
		_ = verifyTx.Rollback()
		t.Fatal("pre-migration schedule-only create must have ensure_dispatched=false so first :retry keeps AllowCreateData=true")
	}
	if err := verifyTx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM operations o
			WHERE o.tenant_id = 'tnt_mig_a' AND o.instance_id = 'ins_mig_a1'
			  AND o.id <> 'op_mig_next' AND o.ensure_dispatched
		)
	`).Scan(&wokeEnsured); err != nil {
		_ = verifyTx.Rollback()
		t.Fatal(err)
	}
	if !wokeEnsured {
		_ = verifyTx.Rollback()
		t.Fatal("operation that already entered await_stop after Ensure must have ensure_dispatched=true")
	}
	// 验证：迁移前已在途的 await_stop 仍按原 attempts=2 接受回报；迁移前已清零的 op_mig_reset 下一次分配新命令号 100001（不复用 op.1）。
	var nextAttempts, nextPhase int
	if err := verifyTx.QueryRowContext(ctx, `
		UPDATE operations
		SET phase = 'await_ensure', status = 'running', worker_version = 2,
		    attempts = GREATEST(attempts, max_dispatched_attempt) + 1,
		    max_dispatched_attempt = GREATEST(attempts, max_dispatched_attempt) + 1,
		    phase_attempts = phase_attempts + 1
		WHERE tenant_id = 'tnt_mig_a' AND id = 'op_mig_reset'
		RETURNING attempts, phase_attempts
	`).Scan(&nextAttempts, &nextPhase); err != nil {
		_ = verifyTx.Rollback()
		t.Fatal(err)
	}
	if nextAttempts != 100001 || nextPhase != 1 {
		_ = verifyTx.Rollback()
		t.Fatalf("post-migration command allocation after pre-migration reset = (%d, %d), want (100001, 1)", nextAttempts, nextPhase)
	}
	resTag, err := verifyTx.ExecContext(ctx, `
		UPDATE operations o
		SET node_result = 'ok'
		FROM agent_instances i
		WHERE o.id = 'op_mig_a1' AND o.attempts = 2 AND o.status = 'running' AND starts_with(o.phase, 'await_')
		  AND i.id = o.instance_id AND i.tenant_id = o.tenant_id AND i.node_id IS NULL
	`)
	if err != nil {
		_ = verifyTx.Rollback()
		t.Fatal(err)
	}
	if rows, _ := resTag.RowsAffected(); rows != 1 {
		_ = verifyTx.Rollback()
		t.Fatalf("in-flight await_stop result rows affected = %d, want 1", rows)
	}
	// 运行中实例的快照操作（attempts=0, resume_state=running）在迁移后按控制器完整推进至
	// drain_before_snapshot -> snapshot_upload -> await_snapshot -> snapshot_resume -> revoke_sessions_before_configure -> configure -> await_ready -> succeeded，
	// 触发器在任何阶段都不能把它误标为 ensure_dispatched=true。
	var preSnapDone bool
	if err := verifyTx.QueryRowContext(ctx,
		`UPDATE operations SET status = 'succeeded', finished_at = now() WHERE id = 'op_mig_snap_run' RETURNING ensure_dispatched`,
	).Scan(&preSnapDone); err != nil {
		_ = verifyTx.Rollback()
		t.Fatal(err)
	}
	if preSnapDone {
		_ = verifyTx.Rollback()
		t.Fatal("finishing pre-migration running-instance snapshot marked ensure_dispatched=true")
	}
	if _, err := verifyTx.ExecContext(ctx, `
		INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, resume_state, actor_type)
		VALUES ('op_post_snap_run', 'tnt_mig_a', 'prj_mig_a', 'ins_mig_snap_run', 'snapshot', 'running', '', 0, 'running', 'user')
	`); err != nil {
		_ = verifyTx.Rollback()
		t.Fatal(err)
	}
	for _, ph := range []string{
		"drain_before_snapshot", "snapshot_upload", "await_snapshot", "snapshot_resume",
		"revoke_sessions_before_configure", "configure", "await_ready",
	} {
		var ensuredNow bool
		if err := verifyTx.QueryRowContext(ctx,
			`UPDATE operations SET phase = $1 WHERE id = 'op_post_snap_run' RETURNING ensure_dispatched`, ph,
		).Scan(&ensuredNow); err != nil {
			_ = verifyTx.Rollback()
			t.Fatal(err)
		}
		if ensuredNow {
			_ = verifyTx.Rollback()
			t.Fatalf("running-instance snapshot marked ensure_dispatched=true at phase %s", ph)
		}
	}
	var ensuredDone bool
	if err := verifyTx.QueryRowContext(ctx,
		`UPDATE operations SET status = 'succeeded', finished_at = now() WHERE id = 'op_post_snap_run' RETURNING ensure_dispatched`,
	).Scan(&ensuredDone); err != nil {
		_ = verifyTx.Rollback()
		t.Fatal(err)
	}
	if ensuredDone {
		_ = verifyTx.Rollback()
		t.Fatal("completed running-instance snapshot marked ensure_dispatched=true")
	}
	_ = verifyTx.Commit()

	// 直接调用生产生成的 sqlc.Queries.InstanceHasEnsureHistory 核验首次建卷资格。
	appConn, err := pgx.ConnectConfig(ctx, &ownerCfg)
	if err != nil {
		t.Fatal(err)
	}
	pgTx, err := appConn.Begin(ctx)
	if err != nil {
		_ = appConn.Close(ctx)
		t.Fatal(err)
	}
	if _, err := pgTx.Exec(ctx, `SELECT set_config('app.tenant_id', 'tnt_mig_a', true)`); err != nil {
		_ = pgTx.Rollback(ctx)
		_ = appConn.Close(ctx)
		t.Fatal(err)
	}
	q := sqlc.New(pgTx)
	schedHasEnsure, err := q.InstanceHasEnsureHistory(ctx, sqlc.InstanceHasEnsureHistoryParams{
		TenantID: "tnt_mig_a", InstanceID: "ins_mig_sched", ExcludeOperationID: "op_mig_retry",
	})
	if err != nil || schedHasEnsure {
		_ = pgTx.Rollback(ctx)
		_ = appConn.Close(ctx)
		t.Fatalf("sqlc InstanceHasEnsureHistory(ins_mig_sched) = (%v, %v), want (false, nil)", schedHasEnsure, err)
	}
	a1HasEnsure, err := q.InstanceHasEnsureHistory(ctx, sqlc.InstanceHasEnsureHistoryParams{
		TenantID: "tnt_mig_a", InstanceID: "ins_mig_a1", ExcludeOperationID: "op_mig_next",
	})
	if err != nil || !a1HasEnsure {
		_ = pgTx.Rollback(ctx)
		_ = appConn.Close(ctx)
		t.Fatalf("sqlc InstanceHasEnsureHistory(ins_mig_a1) = (%v, %v), want (true, nil)", a1HasEnsure, err)
	}
	for _, tc := range []struct {
		instID string
		want   bool
	}{
		{instID: "ins_mig_rb_pre", want: false},
		{instID: "ins_mig_rb_del", want: false},
		{instID: "ins_mig_rb_unplaced", want: false},
		{instID: "ins_mig_snap_pre", want: false},
		{instID: "ins_mig_snap_sent", want: true},
		{instID: "ins_mig_snap_res", want: true},
		{instID: "ins_mig_snap_fail_key", want: true},
		{instID: "ins_mig_snap_unsched", want: true},
		{instID: "ins_mig_snap_unsched_del", want: true},
		{instID: "ins_mig_snap_unplaced", want: false},
		{instID: "ins_mig_snap_unavail", want: false},
	} {
		gotEnsure, err := q.InstanceHasEnsureHistory(ctx, sqlc.InstanceHasEnsureHistoryParams{
			TenantID: "tnt_mig_a", InstanceID: tc.instID, ExcludeOperationID: "op_mig_retry_check",
		})
		if err != nil || gotEnsure != tc.want {
			_ = pgTx.Rollback(ctx)
			_ = appConn.Close(ctx)
			t.Fatalf("sqlc InstanceHasEnsureHistory(%s) = (%v, %v), want (%v, nil)", tc.instID, gotEnsure, err, tc.want)
		}
	}
	_ = pgTx.Rollback(ctx)
	_ = appConn.Close(ctx)

	// 验证交错事务下（先开启的事务后提交，其 PostgreSQL now() 早于已提交事务）revision 与 updated_at 均严格单调递增，
	// 且 instance_events 中的 instance.updated 事件携带一致的单调 revision。
	earlyConn, err := pgx.ConnectConfig(ctx, &ownerCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = earlyConn.Close(ctx) }()
	lateConn, err := pgx.ConnectConfig(ctx, &ownerCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lateConn.Close(ctx) }()

	earlyTx, err := earlyConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := earlyTx.Exec(ctx, `SELECT set_config('app.tenant_id', 'tnt_mig_a', true), now()`); err != nil {
		_ = earlyTx.Rollback(ctx)
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)

	lateTx, err := lateConn.Begin(ctx)
	if err != nil {
		_ = earlyTx.Rollback(ctx)
		t.Fatal(err)
	}
	if _, err := lateTx.Exec(ctx, `SELECT set_config('app.tenant_id', 'tnt_mig_a', true), now()`); err != nil {
		_ = lateTx.Rollback(ctx)
		_ = earlyTx.Rollback(ctx)
		t.Fatal(err)
	}
	var pinnedTruePinned bool
	var pinnedTrueRev int64
	var pinnedTrueAt time.Time
	if err := lateTx.QueryRow(ctx,
		`UPDATE agent_instances SET pinned = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2 RETURNING pinned, revision, updated_at`,
		"tnt_mig_a", "ins_mig_a1", true,
	).Scan(&pinnedTruePinned, &pinnedTrueRev, &pinnedTrueAt); err != nil {
		_ = lateTx.Rollback(ctx)
		_ = earlyTx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := lateTx.Commit(ctx); err != nil {
		_ = earlyTx.Rollback(ctx)
		t.Fatal(err)
	}

	var pinnedFalsePinned bool
	var pinnedFalseRev int64
	var pinnedFalseAt time.Time
	if err := earlyTx.QueryRow(ctx,
		`UPDATE agent_instances SET pinned = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2 RETURNING pinned, revision, updated_at`,
		"tnt_mig_a", "ins_mig_a1", false,
	).Scan(&pinnedFalsePinned, &pinnedFalseRev, &pinnedFalseAt); err != nil {
		_ = earlyTx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := earlyTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if pinnedFalsePinned || pinnedFalseRev <= pinnedTrueRev || !pinnedFalseAt.After(pinnedTrueAt) {
		t.Fatalf("interleaved SetInstancePinned: first=(pinned=%v rev=%d at=%s) second=(pinned=%v rev=%d at=%s)",
			pinnedTruePinned, pinnedTrueRev, pinnedTrueAt.Format(time.RFC3339Nano),
			pinnedFalsePinned, pinnedFalseRev, pinnedFalseAt.Format(time.RFC3339Nano))
	}
	if _, err := lateConn.Exec(ctx, `SELECT set_config('app.tenant_id', 'tnt_mig_a', false)`); err != nil {
		t.Fatal(err)
	}
	var evRevs []int64
	evRows, err := lateConn.Query(ctx,
		`SELECT (data->>'revision')::bigint FROM instance_events WHERE instance_id = 'ins_mig_a1' AND type = 'instance.updated' AND data ? 'revision' ORDER BY seq DESC LIMIT 2`)
	if err != nil {
		t.Fatal(err)
	}
	for evRows.Next() {
		var r int64
		if err := evRows.Scan(&r); err != nil {
			evRows.Close()
			t.Fatal(err)
		}
		evRevs = append(evRevs, r)
	}
	evRows.Close()
	if len(evRevs) != 2 || evRevs[0] != pinnedFalseRev || evRevs[1] != pinnedTrueRev {
		t.Fatalf("instance_events revisions = %v, want [%d %d]", evRevs, pinnedFalseRev, pinnedTrueRev)
	}

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
}
