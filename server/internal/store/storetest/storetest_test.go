//go:build integration

package storetest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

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
	if strings.TrimSpace(os.Getenv("OPENGENT_TEST_PG_TMPFS")) != "0" {
		wantSettings["data_directory"] = "/var/lib/postgresql/data"
	}
	for param, want := range wantSettings {
		var got string
		require.NoError(t, conn.QueryRow(ctx, "SHOW "+param).Scan(&got), "SHOW %s", param)
		require.Equal(t, want, got, "postgres setting %s", param)
	}

	var mounts string
	require.NoError(t, conn.QueryRow(ctx, "SELECT pg_read_file('/proc/self/mounts')").Scan(&mounts))
	hasTmpfsMount := strings.Contains(mounts, " /var/lib/postgresql/data tmpfs ")
	if strings.TrimSpace(os.Getenv("OPENGENT_TEST_PG_TMPFS")) != "0" {
		require.True(t, hasTmpfsMount, "expected /var/lib/postgresql/data tmpfs mount in /proc/self/mounts")
	} else {
		require.False(t, hasTmpfsMount, "OPENGENT_TEST_PG_TMPFS=0 must not mount tmpfs on /var/lib/postgresql/data")
	}
}

func TestStartPostgresTmpfsDisabled(t *testing.T) {
	if strings.TrimSpace(os.Getenv("OPENGENT_TEST_DATABASE_URL")) != "" {
		t.Skip("OPENGENT_TEST_DATABASE_URL is set; server flags apply only to managed testcontainers")
	}
	t.Setenv("OPENGENT_TEST_PG_TMPFS", "0")
	ctx := context.Background()
	dbURL, terminate, err := StartPostgres(ctx)
	require.NoError(t, err)
	t.Cleanup(terminate)

	conn, err := pgx.Connect(ctx, dbURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	var mounts string
	require.NoError(t, conn.QueryRow(ctx, "SELECT pg_read_file('/proc/self/mounts')").Scan(&mounts))
	require.False(t, strings.Contains(mounts, " /var/lib/postgresql/data tmpfs "), "OPENGENT_TEST_PG_TMPFS=0 must omit tmpfs mount")
}

func TestNewRunIDHonorsRunPrefix(t *testing.T) {
	t.Setenv("OPENGENT_TEST_DB_RUN_PREFIX", "l_a1b2c3d4")
	got := newRunID()
	require.True(t, strings.HasPrefix(got, "l_a1b2c3d4_"), "got %q", got)
	require.LessOrEqual(t, len("og_migrated_template_"+got), 63)

	t.Setenv("OPENGENT_TEST_DB_RUN_PREFIX", "invalid-prefix!")
	invalid := newRunID()
	require.False(t, strings.Contains(invalid, "invalid"), "invalid prefix must be ignored, got %q", invalid)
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
	adminConn, err := pgx.Connect(ctx, sharedURL)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, dropErr := adminConn.Exec(cleanCtx, "DROP ROLE IF EXISTS "+pgx.Identifier{roleName}.Sanitize()); dropErr != nil {
			t.Errorf("drop test role %s: %v", roleName, dropErr)
		}
		if closeErr := adminConn.Close(cleanCtx); closeErr != nil {
			t.Errorf("close admin conn: %v", closeErr)
		}
	})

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
	t.Cleanup(func() {
		if closeErr := poolA.Close(); closeErr != nil {
			t.Errorf("close poolA: %v", closeErr)
		}
	})
	poolB := NewPostgresPool(migrateWithClusterRole)
	t.Cleanup(func() {
		if closeErr := poolB.Close(); closeErr != nil {
			t.Errorf("close poolB: %v", closeErr)
		}
	})

	type workerResult struct {
		pool   *PostgresPool
		dbName string
		err    error
	}

	results := make(chan workerResult, 2)
	startGate := make(chan struct{})
	var wg sync.WaitGroup

	for _, pool := range []*PostgresPool{poolA, poolB} {
		wg.Add(1)
		go func(p *PostgresPool) {
			defer wg.Done()
			<-startGate
			dbName, dbURL, err := p.freshMigratedDB(ctx)
			if err != nil {
				results <- workerResult{pool: p, err: err}
				return
			}
			conn, err := pgx.Connect(ctx, dbURL)
			if err != nil {
				results <- workerResult{pool: p, dbName: dbName, err: err}
				return
			}
			defer func() { _ = conn.Close(context.Background()) }()
			var got int
			if err := conn.QueryRow(ctx, `SELECT id FROM probe`).Scan(&got); err != nil {
				results <- workerResult{pool: p, dbName: dbName, err: err}
				return
			}
			if got != 1 {
				results <- workerResult{pool: p, dbName: dbName, err: fmt.Errorf("unexpected probe value %d", got)}
				return
			}
			results <- workerResult{pool: p, dbName: dbName}
		}(pool)
	}

	close(startGate)
	wg.Wait()
	close(results)

	for res := range results {
		if res.dbName != "" {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			if dropErr := res.pool.dropDB(cleanCtx, res.dbName); dropErr != nil {
				t.Errorf("drop worker db %s: %v", res.dbName, dropErr)
			}
			cancel()
		}
		if res.err != nil {
			t.Errorf("concurrent pool init failed: %v", res.err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	tplA, tplB := poolA.templateDB, poolB.templateDB
	require.NotEmpty(t, tplA)
	require.NotEmpty(t, tplB)
	require.NoError(t, poolA.Close())
	require.NoError(t, poolB.Close())

	var remainingTemplates int
	require.NoError(t, adminConn.QueryRow(ctx,
		`SELECT count(*) FROM pg_database WHERE datname = ANY($1)`,
		[]string{tplA, tplB},
	).Scan(&remainingTemplates))
	require.Equal(t, 0, remainingTemplates, "external template databases must be dropped on Close")
}

func TestPostgresPoolConcurrentEmptyAndMigratedAppRoleInit(t *testing.T) {
	ctx := context.Background()
	sharedURL, terminate, err := StartPostgres(ctx)
	require.NoError(t, err)
	t.Cleanup(terminate)

	t.Setenv("OPENGENT_TEST_DATABASE_URL", sharedURL)

	appRoleMigration := func(ctx context.Context, dbURL string) error {
		conn, err := pgx.Connect(ctx, dbURL)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close(ctx) }()
		_, err = conn.Exec(ctx, `
			DO $$
			BEGIN
				IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'opengent_app') THEN
					PERFORM pg_sleep(0.05);
					CREATE ROLE opengent_app NOLOGIN;
				END IF;
			END
			$$;
			GRANT USAGE ON SCHEMA public TO opengent_app;
		`)
		return err
	}

	emptyPool := NewPostgresPool(nil)
	t.Cleanup(func() {
		if closeErr := emptyPool.Close(); closeErr != nil {
			t.Errorf("close emptyPool: %v", closeErr)
		}
	})
	migratedPool := NewPostgresPool(appRoleMigration)
	t.Cleanup(func() {
		if closeErr := migratedPool.Close(); closeErr != nil {
			t.Errorf("close migratedPool: %v", closeErr)
		}
	})

	type outcome struct {
		pool   *PostgresPool
		dbName string
		err    error
	}

	outcomes := make(chan outcome, 2)
	startGate := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(2)
	go func() {
		defer wg.Done()
		<-startGate
		dbName, dbURL, err := emptyPool.freshEmptyDB(ctx)
		if err != nil {
			outcomes <- outcome{pool: emptyPool, err: err}
			return
		}
		if err := appRoleMigration(ctx, dbURL); err != nil {
			outcomes <- outcome{pool: emptyPool, dbName: dbName, err: err}
			return
		}
		outcomes <- outcome{pool: emptyPool, dbName: dbName}
	}()
	go func() {
		defer wg.Done()
		<-startGate
		dbName, dbURL, err := migratedPool.freshMigratedDB(ctx)
		if err != nil {
			outcomes <- outcome{pool: migratedPool, err: err}
			return
		}
		conn, err := pgx.Connect(ctx, dbURL)
		if err != nil {
			outcomes <- outcome{pool: migratedPool, dbName: dbName, err: err}
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		var canLogin bool
		if err := conn.QueryRow(ctx, `SELECT rolcanlogin FROM pg_roles WHERE rolname = 'opengent_app'`).Scan(&canLogin); err != nil {
			outcomes <- outcome{pool: migratedPool, dbName: dbName, err: err}
			return
		}
		if canLogin {
			outcomes <- outcome{pool: migratedPool, dbName: dbName, err: fmt.Errorf("opengent_app must be NOLOGIN")}
			return
		}
		outcomes <- outcome{pool: migratedPool, dbName: dbName}
	}()

	close(startGate)
	wg.Wait()
	close(outcomes)

	for out := range outcomes {
		if out.dbName != "" {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			if dropErr := out.pool.dropDB(cleanCtx, out.dbName); dropErr != nil {
				t.Errorf("drop worker db %s: %v", out.dbName, dropErr)
			}
			cancel()
		}
		if out.err != nil {
			t.Errorf("concurrent empty/migrated init failed: %v", out.err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}
