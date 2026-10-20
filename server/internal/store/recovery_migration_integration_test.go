//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestRecoveryMigrationPreservesHistoricalSources upgrades a populated old schema,
// including actions the old controller allowed after an incomplete restore.
func TestRecoveryMigrationPreservesHistoricalSources(t *testing.T) {
	const previousVersion, recoveryVersion = int64(20261020010000), int64(20261020020000)
	ctx := context.Background()
	url := startEmptyPostgres(t)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	migrationDB := stdlib.OpenDB(*cfg)
	defer func() { _ = migrationDB.Close() }()
	migrator, err := goose.NewProvider(goose.DialectPostgres, migrationDB, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	app, err := Open(ctx, url, 2, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	// 旧 schema 上的数据一律用该版本已有的列以 SQL 写入与读取：sqlc 查询跟随最新 schema（例如之后才加的 tenants.system、
	// runtime_versions.features），在旧 schema 上会失败。
	tenant, owner := ids.New(ids.Tenant), ids.New(ids.User)
	project, runtime := ids.New(ids.Project), ids.New(ids.RuntimeVersion)
	image := "registry.test/runtime@sha256:" + strings.Repeat("a", 64)
	if err := app.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, 'u@example.com', 'U')`, owner); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, agent_constraints)
			VALUES ($1, 'test', $2, 'test', '{}')`, runtime, image); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'recovery', 'recovery', 'pln_default', 'zh-CN', 'Asia/Shanghai')`, tenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'member')`, tenant, owner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'recovery-migration', 'recovery-migration')`, project, tenant)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	type history struct {
		kind, status, phase string
		source, backup      int
	}
	failed := history{"rebuild", "failed", "await_restore", 0, 1}
	succeeded := history{"restore", "succeeded", "await_ready", 0, -1}
	type fixture struct {
		name, state            string
		history                []history
		wantSource, wantBackup int
		id                     string
		snapshots              [2]string
	}
	// -1 means no recovery marker; -2 means an explicit marker with an unknown source.
	cases := []fixture{
		{name: "failed", state: "failed", history: []history{failed}, wantSource: 0, wantBackup: 1},
		{name: "stopped", state: "stopped", history: []history{failed, {"stop", "succeeded", "await_stop", -1, -1}}, wantSource: 0, wantBackup: 1},
		{name: "soft-deleted", state: "delete_pending", history: []history{failed, {"delete", "succeeded", "await_stop", -1, -1}}, wantSource: 0, wantBackup: 1},
		{name: "hibernated", state: "hibernated", history: []history{failed, {"hibernate", "succeeded", "await_stop", -1, -1}}, wantSource: 0, wantBackup: 1},
		{name: "unavailable", state: "unavailable", history: []history{failed}, wantSource: 0, wantBackup: 1},
		{name: "archived", state: "archived", history: []history{failed, {"reclaim", "succeeded", "await_reclaim_delete", 1, -1}}, wantSource: 0, wantBackup: 1},
		{name: "repeated-failure", state: "failed", history: []history{failed, {"rebuild", "failed", "await_restore", 1, 1}}, wantSource: 0, wantBackup: 1},
		{name: "retry-capturing-partial-data", state: "rebuilding", history: []history{failed, {"rebuild", "running", "snapshot_upload", 1, -1}}, wantSource: 0, wantBackup: 1},
		{name: "source-lost", state: "stopped", history: []history{{"restore", "failed", "restore", -1, -1}}, wantSource: -2, wantBackup: -1},
		{name: "completed-restoration", state: "running", history: []history{failed, succeeded}, wantSource: -1},
		{name: "partial-snapshot-restored-successfully", state: "running", history: []history{failed, {"rebuild", "succeeded", "await_ready", 1, 1}}, wantSource: 0, wantBackup: 1},
		{name: "different-source-restored-configure-failed", state: "failed", history: []history{failed, {"restore", "failed", "configure", 1, -1}}, wantSource: 0, wantBackup: 1},
		{name: "lost-source-not-proven-by-success", state: "running", history: []history{{"restore", "failed", "restore", -1, -1}, succeeded}, wantSource: -2, wantBackup: -1},
		{name: "restored-but-configuration-failed", state: "failed", history: []history{failed, {"restore", "failed", "configure", 0, -1}}, wantSource: -1},
		{name: "restored-then-stopped", state: "stopped", history: []history{failed, {"restore", "succeeded", "await_stop", 0, -1}}, wantSource: -1},
		{name: "new-failure-after-recovery", state: "failed", history: []history{failed, succeeded, {"rebuild", "failed", "ensure", 1, 1}}, wantSource: 1, wantBackup: 1},
		{name: "pre-snapshot-failure", state: "failed", history: []history{{"rebuild", "failed", "snapshot_upload", 0, 1}}, wantSource: -1},
		{name: "ordinary-provision-failure", state: "failed", history: []history{{"retry", "failed", "ensure", -1, -1}}, wantSource: -1},
		{name: "purged", state: "purged", history: []history{failed, {"purge", "succeeded", "await_delete", -1, -1}}, wantSource: -1},
	}
	for _, kind := range []string{"create", "start", "retry", "wake", "restart"} {
		cases = append(cases, fixture{name: "ordinary-" + kind + "-succeeded", state: "running", history: []history{failed, {kind, "succeeded", "await_ready", -1, -1}}, wantSource: 0, wantBackup: 1})
	}
	for _, phase := range []string{"revoke_sessions_before_configure", "await_ready", "drain_before_stop", "revoke_sessions_before_stop", "stop", "await_stop", "stop_with_pending_session_revoke", "await_stop_with_pending_session_revoke"} {
		cases = append(cases, fixture{name: "restored-at-" + phase, state: "failed", history: []history{failed, {"rebuild", "failed", phase, 0, 1}}, wantSource: -1})
	}
	base := time.Date(2026, time.October, 18, 0, 0, 0, 0, time.UTC)
	for i := range cases {
		tc := &cases[i]
		tc.id = ids.New(ids.Instance)
		tc.snapshots = [2]string{ids.New(ids.Snapshot), ids.New(ids.Snapshot)}
		err := app.WithScopeTx(ctx, Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, instance_class,
				cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level)
				VALUES ($1, $2, $3, $4, $5, $6, 'standard-2c4g', 1000, $7, $8, $9, $10, 'standard')`,
				tc.id, tenant, project, owner, tc.name, tc.state, int64(2<<30), int64(10<<30), runtime, image); err != nil {
				return err
			}
			for _, snap := range tc.snapshots {
				if _, err := tx.Exec(ctx, `INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, status, size_bytes, segments, completed_at)
					VALUES ($1, $2, $3, $4, $5, 'pre_rebuild', 'available', 100, 1, now())`, snap, tenant, project, tc.id, owner); err != nil {
					return err
				}
			}
			for j, op := range tc.history {
				var source, backup pgtype.Text
				if op.source >= 0 {
					source = pgtype.Text{String: tc.snapshots[op.source], Valid: true}
				}
				if op.backup >= 0 {
					backup = pgtype.Text{String: tc.snapshots[op.backup], Valid: true}
				}
				_, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, restore_snapshot_id, snapshot_id, created_at)
                    VALUES ($1,$2,$3,$4,$5,$6,$7,'system',$8,$9,$10)`, ids.New(ids.Operation), tenant, project, tc.id, op.kind, op.status, op.phase, source, backup, base.Add(time.Duration(j)*time.Minute))
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("seed %s: %v", tc.name, err)
		}
	}
	verify := func() {
		t.Helper()
		for _, tc := range cases {
			if err := app.WithScopeTx(ctx, Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				var got struct {
					TenantID, ProjectID          string
					SnapshotID, BackupSnapshotID pgtype.Text
				}
				err := tx.QueryRow(ctx, `SELECT tenant_id, project_id, snapshot_id, backup_snapshot_id FROM instance_recoveries
					WHERE tenant_id = $1 AND instance_id = $2`, tenant, tc.id).Scan(&got.TenantID, &got.ProjectID, &got.SnapshotID, &got.BackupSnapshotID)
				if tc.wantSource == -1 {
					if !errors.Is(err, pgx.ErrNoRows) {
						return fmt.Errorf("unexpected recovery marker: %+v (%v)", got, err)
					}
					return nil
				}
				if err != nil {
					return err
				}
				if tc.wantSource == -2 {
					if got.SnapshotID.Valid {
						return fmt.Errorf("lost source silently replaced: %v", got.SnapshotID)
					}
				} else if got.SnapshotID.String != tc.snapshots[tc.wantSource] {
					return fmt.Errorf("source %s, want %s", got.SnapshotID.String, tc.snapshots[tc.wantSource])
				}
				if tc.wantBackup >= 0 && got.BackupSnapshotID.String != tc.snapshots[tc.wantBackup] {
					return fmt.Errorf("backup %s, want %s", got.BackupSnapshotID.String, tc.snapshots[tc.wantBackup])
				}
				if got.TenantID != tenant || got.ProjectID != project {
					return fmt.Errorf("recovery scope changed: %+v", got)
				}
				return nil
			}); err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
		}
	}
	if _, err := migrator.UpTo(ctx, recoveryVersion); err != nil {
		t.Fatal(err)
	}
	verify()
	// Down/Up must leave all original snapshots available and reconstruct the same protection.
	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	if err := app.WithScopeTx(ctx, Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var count int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM snapshots WHERE tenant_id = $1 AND status = 'available'", tenant).Scan(&count); err != nil {
			return err
		}
		if count != 2*len(cases) {
			return fmt.Errorf("rollback changed snapshots: got %d", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, recoveryVersion); err != nil {
		t.Fatal(err)
	}
	verify()
}
