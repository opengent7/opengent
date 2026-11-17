//go:build integration

package store

import (
	"context"
	"database/sql"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/store/storetest"
)

// TestMigrationsRoundTrip 执行全部迁移、全部回滚、再全部执行（AGENTS.md §3.8：迁移同时写 up 与 down）。回滚后 public
// 中只剩 goose 的版本表：down 漏删的表、函数或类型会让第二次 up 失败或留在这里。
func TestMigrationsRoundTrip(t *testing.T) {
	ctx := context.Background()
	url, terminate, err := storetest.StartPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(terminate)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("first up: %v", err)
	}
	latest, err := provider.GetDBVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 0); err != nil {
		t.Fatalf("down to 0: %v", err)
	}
	if left := leftovers(ctx, t, db); len(left) > 0 {
		t.Errorf("objects left after rolling back every migration: %v", left)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("second up: %v", err)
	}
	if v, err := provider.GetDBVersion(ctx); err != nil || v != latest {
		t.Fatalf("second up reached version %d, want %d (%v)", v, latest, err)
	}
}

// leftovers 列出 public 中除 goose 版本表以外的表、视图、序列、函数与类型。
func leftovers(ctx context.Context, t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `
		SELECT 'relation ' || c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm', 'S')
		   AND c.relname NOT IN ('goose_db_version', 'goose_db_version_id_seq')
		UNION ALL
		SELECT 'function ' || p.proname FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		 WHERE n.nspname = 'public'
		UNION ALL
		SELECT 'type ' || ty.typname FROM pg_type ty JOIN pg_namespace n ON n.oid = ty.typnamespace
		 WHERE n.nspname = 'public' AND ty.typtype IN ('e', 'd', 'c')
		   AND NOT EXISTS (SELECT 1 FROM pg_class c WHERE c.reltype = ty.oid)
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
