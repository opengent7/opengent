//go:build integration

package store

import (
	"context"
	"errors"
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

// 模型网关虚拟 Key（P1）的迁移：两张表 ENABLE + FORCE RLS；跨租户与无作用域读写被拒绝；定位查询只在平台作用域内可见；
// 事件表只追加（应用账号没有 UPDATE / DELETE）；必须有过期时间、哈希格式受约束；回退删除两张表与尝试记录的新列，并能再次前进。
func TestModelVirtualKeysMigration(t *testing.T) {
	const previousVersion = int64(20261024070000)
	ctx := context.Background()
	url := startEmptyPostgres(t)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cfg)
	defer func() { _ = db.Close() }()
	migrator, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, url, 2, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tenantA, tenantB, user := seed(t, s)
	for _, table := range []string{"model_virtual_keys", "model_virtual_key_events"} {
		var enabled, forced bool
		if err := db.QueryRowContext(ctx, `SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = $1`, table).Scan(&enabled, &forced); err != nil || !enabled || !forced {
			t.Fatalf("%s rls enabled=%v forced=%v (%v)", table, enabled, forced, err)
		}
	}
	project := func(tenantID string) string {
		var id string
		if err := s.WithScopeTx(ctx, Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT id FROM projects WHERE tenant_id = $1`, tenantID).Scan(&id)
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	now := time.Now().UTC()
	create := func(scope Scope, tenantID, projectID string, expires time.Time) (string, error) {
		id := ids.New(ids.ModelVirtualKey)
		return id, s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			_, err := q.CreateModelVirtualKey(ctx, sqlc.CreateModelVirtualKeyParams{
				ID: id, TenantID: tenantID, UserID: user, ProjectID: projectID, RouteGroupIds: []string{}, ModelPatterns: []string{},
				SecretHash: strings.Repeat("ab", 32), Last4: "abcd", ExpiresAt: pgtype.Timestamptz{Time: expires, Valid: true},
				Now: pgtype.Timestamptz{Time: now, Valid: true},
			})
			return err
		})
	}
	keyA, err := create(Scope{TenantID: tenantA}, tenantA, project(tenantA), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("own tenant write: %v", err)
	}
	if _, err := create(Scope{TenantID: tenantA}, tenantB, project(tenantB), now.Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant write must be rejected: %v", err)
	}
	if _, err := create(Scope{}, tenantA, project(tenantA), now.Add(time.Hour)); err == nil {
		t.Fatal("a write without scope must be rejected")
	}
	if _, err := create(Scope{TenantID: tenantA}, tenantA, project(tenantA), now); err == nil || !strings.Contains(err.Error(), "check constraint") {
		t.Fatalf("an expiry at the creation time must be rejected: %v", err)
	}
	locate := func(scope Scope) error {
		return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			_, err := q.LocateModelVirtualKey(ctx, keyA)
			return err
		})
	}
	if err := locate(Scope{Platform: true}); err != nil {
		t.Fatalf("platform locate: %v", err)
	}
	for _, scope := range []Scope{{}, {TenantID: tenantB}} {
		if err := locate(scope); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("locate in %+v must see nothing: %v", scope, err)
		}
	}
	if err := s.WithScope(ctx, Scope{TenantID: tenantB}, func(q *sqlc.Queries) error {
		_, err := q.GetModelVirtualKeyAuth(ctx, sqlc.GetModelVirtualKeyAuthParams{TenantID: tenantA, ID: keyA})
		return err
	}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("tenant B must not read A's key: %v", err)
	}
	if err := s.WithScope(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		return q.InsertModelVirtualKeyEvent(ctx, sqlc.InsertModelVirtualKeyEventParams{
			ID: ids.New(ids.ModelVirtualKeyEvent), TenantID: tenantA, VirtualKeyID: keyA, Action: "issue",
		})
	}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`UPDATE model_virtual_key_events SET reason = 'x'`, `DELETE FROM model_virtual_key_events`} {
		err := s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("%s must be denied: %v", stmt, err)
		}
	}

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	var tables, cols int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_name IN ('model_virtual_keys', 'model_virtual_key_events')`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'llm_attempts' AND column_name = 'virtual_key_id'`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	if tables != 0 || cols != 0 {
		t.Fatalf("down left %d tables, %d columns", tables, cols)
	}
	if _, err := migrator.Up(ctx); err != nil && !errors.Is(err, goose.ErrNoNextVersion) {
		t.Fatal(err)
	}
}
