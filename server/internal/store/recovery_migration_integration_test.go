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
	tenant, _, owner := seed(t, app)
	project, runtime := ids.New(ids.Project), ids.New(ids.RuntimeVersion)
	image := "registry.test/runtime@sha256:" + strings.Repeat("a", 64)
	if err := app.WithScope(ctx, Scope{TenantID: tenant}, func(q *sqlc.Queries) error {
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, TenantID: tenant, Name: "recovery-migration", Slug: "recovery-migration"}); err != nil {
			return err
		}
		_, err := q.CreateRuntimeVersion(ctx, sqlc.CreateRuntimeVersionParams{ID: runtime, Version: "test", ImageRef: image, T3Version: "test", AgentConstraints: []byte("{}")})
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
		err := app.WithScopeTx(ctx, Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{ID: tc.id, TenantID: tenant, ProjectID: project, OwnerID: owner, Name: tc.name, InstanceClass: "standard-2c4g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: runtime, Image: image, SandboxLevel: "standard"}); err != nil {
				return err
			}
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: tenant, ID: tc.id, State: tc.state}); err != nil {
				return err
			}
			for _, snap := range tc.snapshots {
				if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{ID: snap, TenantID: tenant, ProjectID: project, InstanceID: tc.id, OwnerID: owner, Type: "pre_rebuild"}); err != nil {
					return err
				}
				if _, err := q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{TenantID: tenant, ID: snap, SizeBytes: 100, Segments: 1}); err != nil {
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
			if err := app.WithScope(ctx, Scope{TenantID: tenant}, func(q *sqlc.Queries) error {
				got, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: tenant, InstanceID: tc.id})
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
