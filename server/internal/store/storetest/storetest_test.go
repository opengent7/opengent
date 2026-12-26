//go:build integration

package storetest

import (
	"context"
	"fmt"
	"os"
	"strings"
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
		pool.Close()
		pool.Close()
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
