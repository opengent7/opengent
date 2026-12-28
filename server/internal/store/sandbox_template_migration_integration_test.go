//go:build integration

package store

import (
	"database/sql"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func sandboxTemplateMigrationDB(t *testing.T) (*Store, string, *sql.DB, *goose.Provider) {
	t.Helper()
	s, url := startPostgres(t)
	tenant, _, _ := seed(t, s)
	cfg, err := pgx.ParseConfig(url)
	require.NoError(t, err)
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	migrator, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	require.NoError(t, err)
	return s, tenant, db, migrator
}

func TestSandboxTemplateProofDowngrade(t *testing.T) {
	t.Parallel()
	const version = 20261224012000
	ctx := t.Context()
	s, _, migrator := startMigratedPostgresAt(t, version)
	tenant, _, _ := seed(t, s)
	require.NoError(t, s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id,tenant_id,name,type) VALUES ('target',$1,'name','sandbox')`, tenant); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO sandbox_templates (target_id,tenant_id,name,image,cpu_count,memory_mb,status,resource_id,resource_scope,build_id)
            VALUES ('target',$1,'template','image',1,512,'building','original',decode(repeat('aa',32),'hex'),'job')`, tenant)
		return err
	}))
	_, err := migrator.DownTo(ctx, version-1)
	require.ErrorContains(t, err, "Sandbox templates still require their ownership proofs")
	require.NoError(t, s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var resourceID, buildID string
		err := tx.QueryRow(ctx, `SELECT resource_id, build_id FROM sandbox_templates
			WHERE tenant_id = $1 AND target_id = 'target' AND name = 'template'`, tenant).Scan(&resourceID, &buildID)
		if err != nil {
			return err
		}
		require.Equal(t, "original", resourceID)
		require.Equal(t, "job", buildID)
		deleted, err := q.DeleteSandboxTemplate(ctx, sqlc.DeleteSandboxTemplateParams{TenantID: tenant, TargetID: "target", Name: "template"})
		require.Equal(t, int64(1), deleted)
		return err
	}))
	_, err = migrator.DownTo(ctx, version-1)
	require.NoError(t, err)
	_, err = migrator.Up(ctx)
	require.NoError(t, err)
}

func TestSandboxTemplateAccountsMigration(t *testing.T) {
	t.Parallel()
	const version = 20261224045000
	ctx := t.Context()
	s, db, migrator := startMigratedPostgresAt(t, version-1)
	tenant, _, _ := seed(t, s)

	_, err := db.ExecContext(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type)
		VALUES ('v', $1, 'vercel', 'sandbox'), ('d', $1, 'daytona', 'sandbox')`, tenant)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO target_sandbox_configs
		(target_id, tenant_id, driver, hosting, endpoint, region, data_processor, max_concurrency, configuration_revision)
		VALUES ('v', $1, 'vercel', 'saas', 'https://v.example', 'us', 'vercel', 1, 7),
		       ('d', $1, 'daytona', 'saas', 'https://d.example', 'us', 'daytona', 1, 12)`, tenant)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO sandbox_templates
		(target_id, tenant_id, name, image, cpu_count, memory_mb, status, resource_id, resource_scope)
		VALUES ('v', $1, 'bound', 'img', 1, 512, 'ready', 'project', decode(repeat('aa',32),'hex')),
		       ('v', $1, 'legacy', 'img', 1, 512, 'ready', '', NULL),
		       ('d', $1, 'bound', 'img', 1, 512, 'ready', 'snapshot', decode(repeat('bb',32),'hex'))`, tenant)
	require.NoError(t, err)

	checkRevision := func(target string, config, credential int64) {
		t.Helper()
		var gotConfig, gotCredential int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT configuration_revision, credential_revision
			FROM target_sandbox_configs WHERE target_id = $1`, target).Scan(&gotConfig, &gotCredential))
		require.Equal(t, config, gotConfig, target)
		require.Equal(t, credential, gotCredential, target)
	}
	checkProof := func(target, name, id, account string) {
		t.Helper()
		var gotID, gotAccount string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT resource_id, resource_account
			FROM sandbox_templates WHERE target_id = $1 AND name = $2`, target, name).Scan(&gotID, &gotAccount))
		require.Equal(t, id, gotID)
		require.Equal(t, account, gotAccount)
	}
	_, err = migrator.UpTo(ctx, version)
	require.NoError(t, err)
	checkRevision("v", 7, 7)
	checkRevision("d", 12, 12)
	checkProof("v", "bound", "project", "project")
	checkProof("v", "legacy", "", "")
	checkProof("d", "bound", "snapshot", "")

	_, err = db.ExecContext(ctx, `UPDATE sandbox_templates SET resource_account = 'organization' WHERE target_id = 'd'`)
	require.NoError(t, err)
	_, err = migrator.DownTo(ctx, version-1)
	require.ErrorContains(t, err, "Sandbox templates still require their account proofs")
	checkProof("d", "bound", "snapshot", "organization")
	checkProof("v", "bound", "project", "project")
	checkRevision("d", 12, 12)

	_, err = db.ExecContext(ctx, `DELETE FROM sandbox_templates WHERE target_id = 'd' AND resource_account = 'organization'`)
	require.NoError(t, err)

	for _, step := range []struct {
		change             string
		config, credential int64
	}{
		{"UPDATE target_sandbox_configs SET max_concurrency = 2 WHERE target_id = 'd'", 13, 12},
		{"UPDATE target_sandbox_configs SET credential_enc = decode('01','hex') WHERE target_id = 'd'", 14, 14},
		{"UPDATE target_sandbox_configs SET credential_enc = decode('01','hex') WHERE target_id = 'd'", 15, 14},
		{"UPDATE target_sandbox_configs SET credential_enc = decode('02','hex') WHERE target_id = 'd'", 16, 16},
		{"UPDATE target_sandbox_configs SET endpoint = 'https://new.example' WHERE target_id = 'd'", 17, 17},
		{"UPDATE target_sandbox_configs SET sandbox_url = 'https://sandbox.example' WHERE target_id = 'd'", 18, 18},
		{"UPDATE target_sandbox_configs SET driver = 'e2b' WHERE target_id = 'd'", 19, 19},
		{"UPDATE target_sandbox_configs SET hosting = 'self-hosted' WHERE target_id = 'd'", 20, 20},
		{"UPDATE target_sandbox_configs SET credential_enc = NULL WHERE target_id = 'd'", 21, 21},
	} {
		_, err = db.ExecContext(ctx, step.change)
		require.NoError(t, err, step.change)
		checkRevision("d", step.config, step.credential)
	}

	_, err = migrator.DownTo(ctx, version-1)
	require.NoError(t, err)
	var remaining int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public' AND (table_name, column_name) IN
		(('target_sandbox_configs', 'credential_revision'), ('sandbox_templates', 'resource_account'))`).Scan(&remaining))
	require.Zero(t, remaining)
	var revision int64
	require.NoError(t, db.QueryRowContext(ctx, `UPDATE target_sandbox_configs SET credential_enc = decode('03','hex')
		WHERE target_id = 'v' RETURNING configuration_revision`).Scan(&revision))
	require.Equal(t, int64(8), revision)
	_, err = migrator.Up(ctx)
	require.NoError(t, err)
	checkRevision("v", 8, 8)
	checkRevision("d", 21, 21)
	checkProof("v", "bound", "project", "project")
	checkProof("v", "legacy", "", "")
}
