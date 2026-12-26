//go:build integration

package storetest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

func TestStartPostgresEphemeralSettings(t *testing.T) {
	if strings.TrimSpace(os.Getenv("OPENGENT_TEST_DATABASE_URL")) != "" {
		t.Skip("OPENGENT_TEST_DATABASE_URL is set; server flags apply only to managed testcontainers")
	}
	ctx := context.Background()
	dbURL, terminate, err := StartPostgres(ctx)
	require.NoError(t, err)
	t.Cleanup(terminate)

	conn, err := pgx.Connect(ctx, dbURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	wantSettings := map[string]string{
		"fsync":              "off",
		"synchronous_commit": "off",
		"full_page_writes":   "off",
		"checkpoint_timeout": "1h",
		"max_wal_size":       "2GB",
	}
	for param, want := range wantSettings {
		var got string
		require.NoError(t, conn.QueryRow(ctx, "SHOW "+param).Scan(&got), "SHOW %s", param)
		require.Equal(t, want, got, "postgres setting %s", param)
	}
}

func TestPostgresPoolIsolationAndParallelCloning(t *testing.T) {
	pool := NewPostgresPool(func(ctx context.Context, dbURL string) error {
		conn, err := pgx.Connect(ctx, dbURL)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close(ctx) }()
		_, err = conn.Exec(ctx, `
			CREATE TABLE items (name text PRIMARY KEY);
			INSERT INTO items (name) VALUES ('from_template');
		`)
		return err
	})
	t.Cleanup(func() {
		require.NoError(t, pool.Close())
		require.NoError(t, pool.Close())
	})

	ctx := context.Background()

	emptyURL := pool.FreshEmptyDB(t)
	emptyConn, err := pgx.Connect(ctx, emptyURL)
	require.NoError(t, err)
	var exists bool
	require.NoError(t, emptyConn.QueryRow(ctx, `SELECT to_regclass('public.items') IS NOT NULL`).Scan(&exists))
	require.False(t, exists, "empty database must not contain template tables")
	require.NoError(t, emptyConn.Close(ctx))

	t.Run("parallel_clones", func(t *testing.T) {
		for i := range 4 {
			name := fmt.Sprintf("worker_%d", i)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dbURL := pool.FreshMigratedDB(t)
				conn, err := pgx.Connect(ctx, dbURL)
				require.NoError(t, err)
				defer func() { _ = conn.Close(context.Background()) }()

				_, err = conn.Exec(ctx, `INSERT INTO items (name) VALUES ($1)`, name)
				require.NoError(t, err)

				var count int
				require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM items`).Scan(&count))
				require.Equal(t, 2, count, "each cloned DB must see only template seed plus its own write")
			})
		}
	})
}

func TestPostgresPoolConcurrentCrossPoolRoleInitAndExternalCleanup(t *testing.T) {
	ctx := context.Background()
	sharedURL, terminate, err := StartPostgres(ctx)
	require.NoError(t, err)
	t.Cleanup(terminate)

	roleName := "og_cross_pool_role_" + newRunID()
	t.Setenv("OPENGENT_TEST_DATABASE_URL", sharedURL)

	migrateWithClusterRole := func(ctx context.Context, dbURL string) error {
		conn, err := pgx.Connect(ctx, dbURL)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close(ctx) }()
		_, err = conn.Exec(ctx, fmt.Sprintf(`
			DO $$
			BEGIN
				IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%s') THEN
					PERFORM pg_sleep(0.05);
					CREATE ROLE %s NOLOGIN;
				END IF;
			END
			$$;
			CREATE TABLE probe (id int PRIMARY KEY);
			INSERT INTO probe (id) VALUES (1);
		`, roleName, roleName))
		return err
	}

	poolA := NewPostgresPool(migrateWithClusterRole)
	poolB := NewPostgresPool(migrateWithClusterRole)
	t.Cleanup(func() {
		require.NoError(t, poolA.Close())
		require.NoError(t, poolB.Close())
	})

	t.Run("concurrent_init", func(t *testing.T) {
		startGate := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan error, 2)

		for _, pool := range []*PostgresPool{poolA, poolB} {
			wg.Add(1)
			go func(p *PostgresPool) {
				defer wg.Done()
				<-startGate
				dbURL := p.FreshMigratedDB(t)
				conn, err := pgx.Connect(ctx, dbURL)
				if err != nil {
					errs <- err
					return
				}
				defer func() { _ = conn.Close(context.Background()) }()
				var got int
				if err := conn.QueryRow(ctx, `SELECT id FROM probe`).Scan(&got); err != nil {
					errs <- err
					return
				}
				if got != 1 {
					errs <- fmt.Errorf("unexpected probe value %d", got)
				}
			}(pool)
		}

		close(startGate)
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
	})

	tplA, tplB := poolA.templateDB, poolB.templateDB
	require.NotEmpty(t, tplA)
	require.NotEmpty(t, tplB)
	require.NoError(t, poolA.Close())
	require.NoError(t, poolB.Close())

	adminConn, err := pgx.Connect(ctx, sharedURL)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = adminConn.Exec(context.Background(), "DROP ROLE IF EXISTS "+pgx.Identifier{roleName}.Sanitize())
		_ = adminConn.Close(context.Background())
	})

	var remainingTemplates int
	require.NoError(t, adminConn.QueryRow(ctx,
		`SELECT count(*) FROM pg_database WHERE datname = ANY($1)`,
		[]string{tplA, tplB},
	).Scan(&remainingTemplates))
	require.Equal(t, 0, remainingTemplates, "external template databases must be dropped on Close")
}
