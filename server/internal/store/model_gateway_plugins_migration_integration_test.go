//go:build integration

package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 模型网关插件目录的迁移：四个插件以固定 ID 登记（平台允许）；已有某插件连接的租户该插件记为启用（升级后照常工作），其他租户
// 没有记录（取默认值）；租户启用表强制 RLS，跨租户读不到、写不进；请求账本接受 plugin_disabled；回退删除两张表并恢复约束，
// 并能再次前进。
func TestModelGatewayPluginsMigration(t *testing.T) {
	const previousVersion, version = int64(20261023230000), int64(20261024010000)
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
	if _, err := migrator.UpTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, url, 2, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tenantA, tenantB, _ := seed(t, s)
	// platform scope: the tables force row level security even for their owner
	platform := func(fn func(tx *sql.Tx) error) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return err
		}
		return tx.Commit()
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	secret := ids.New(ids.Secret)
	must(platform(func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, upstream_provider)
			VALUES ($1, $2, 'opengent', 'native', 'n', 'anthropic')`, ids.New(ids.ModelGatewayProvider), tenantA); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO secrets (id, tenant_id, scope, name, type, value_enc, last4, purpose)
			VALUES ($1, $2, 'tenant', 'inf', 'api_key', '\x01', 'abcd', 'backend_inference')`, secret, tenantA); err != nil {
			return err
		}
		for _, name := range []string{"cpa-1", "cpa-2"} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name,
				inference_base_url, inference_secret_id) VALUES ($1, $2, 'cliproxyapi', 'external_connector', $3, 'https://cpa.example.com', $4)`,
				ids.New(ids.ModelGatewayProvider), tenantA, name, secret); err != nil {
				return err
			}
		}
		return nil
	}))

	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	var plugins, enabled []string
	must(platform(func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id || ' ' || plugin_key || ' ' || platform_status FROM model_gateway_plugins ORDER BY id`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			plugins = append(plugins, v)
		}
		rows2, err := tx.QueryContext(ctx, `SELECT t.tenant_id || ' ' || g.plugin_key || ' ' || t.status FROM tenant_model_gateway_plugins t
			JOIN model_gateway_plugins g ON g.id = t.plugin_id ORDER BY g.plugin_key`)
		if err != nil {
			return err
		}
		defer func() { _ = rows2.Close() }()
		for rows2.Next() {
			var v string
			if err := rows2.Scan(&v); err != nil {
				return err
			}
			enabled = append(enabled, v)
		}
		return nil
	}))
	wantPlugins := []string{
		"mgp_00000000000000000000000001 opengent allowed", "mgp_00000000000000000000000002 cliproxyapi allowed",
		"mgp_00000000000000000000000003 new-api allowed", "mgp_00000000000000000000000004 sub2api allowed",
	}
	wantEnabled := []string{tenantA + " cliproxyapi enabled", tenantA + " opengent enabled"}
	if !slices.Equal(plugins, wantPlugins) || !slices.Equal(enabled, wantEnabled) {
		t.Fatalf("plugins %v\nenabled %v", plugins, enabled)
	}
	for _, p := range plugins {
		if !ids.Valid(ids.ModelGatewayPlugin, strings.Fields(p)[0]) {
			t.Fatalf("plugin ID %s", p)
		}
	}

	// 之后的查询按最新的表结构生成：继续前进到 20261024180000（D-084 第 91 项的租户默认值列），回填为原来的固定默认值。
	// (and to 20261025030000 for allow_dedicated_management, read by the plugin state queries)
	if _, err := migrator.UpTo(ctx, 20261025030000); err != nil {
		t.Fatal(err)
	}
	var defaults []string
	must(s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT plugin_key || ' ' || tenant_default_status FROM model_gateway_plugins ORDER BY plugin_key`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			defaults = append(defaults, v)
		}
		return rows.Err()
	}))
	if want := []string{"cliproxyapi disabled", "new-api disabled", "opengent enabled", "sub2api disabled"}; !slices.Equal(defaults, want) {
		t.Fatalf("tenant defaults %v", defaults)
	}

	// RLS：租户 B 看不到租户 A 的启用记录，也不能替租户 A 写入；没有作用域时读不到任何记录。
	must(s.WithScope(ctx, Scope{TenantID: tenantB}, func(q *sqlc.Queries) error {
		states, err := q.ListTenantModelGatewayPluginStates(ctx, tenantA)
		if err != nil {
			return err
		}
		for _, st := range states {
			if st.TenantStatus.Valid {
				t.Errorf("tenant B sees tenant A's state %+v", st)
			}
		}
		return nil
	}))
	err = s.WithScope(ctx, Scope{TenantID: tenantB}, func(q *sqlc.Queries) error {
		_, err := q.UpsertTenantModelGatewayPlugin(ctx, sqlc.UpsertTenantModelGatewayPluginParams{
			TenantID: tenantA, PluginID: "mgp_00000000000000000000000003", Status: "enabled",
		})
		return err
	})
	if err == nil {
		t.Fatal("writing another tenant's plugin state must be rejected")
	}
	must(s.WithScope(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		st, err := q.GetTenantModelGatewayPluginState(ctx, sqlc.GetTenantModelGatewayPluginStateParams{TenantID: tenantA, PluginKey: "cliproxyapi"})
		if err != nil || st.TenantStatus.String != "enabled" {
			t.Errorf("tenant A state %+v %v", st, err)
		}
		_, err = q.UpsertTenantModelGatewayPlugin(ctx, sqlc.UpsertTenantModelGatewayPluginParams{
			TenantID: tenantA, PluginID: "mgp_00000000000000000000000003", Status: "enabled",
		})
		return err
	}))
	var unscoped int
	must(s.Pool().QueryRow(ctx, `SELECT count(*) FROM tenant_model_gateway_plugins`).Scan(&unscoped))
	if unscoped != 0 {
		t.Fatalf("unscoped reads see %d rows", unscoped)
	}
	// 应用账号不能删除平台插件登记。
	err = s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM model_gateway_plugins WHERE id = 'mgp_00000000000000000000000004'`)
		return err
	})
	if err == nil {
		t.Fatal("the app role must not delete plugin registrations")
	}
	var def string
	must(db.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'llm_usage_events_error_class_check'`).Scan(&def))
	if !strings.Contains(def, "plugin_disabled") {
		t.Fatalf("error class constraint %s", def)
	}

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	must(db.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'llm_usage_events_error_class_check'`).Scan(&def))
	var tables int
	must(db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE table_name IN ('model_gateway_plugins', 'tenant_model_gateway_plugins')`).Scan(&tables))
	if tables != 0 || strings.Contains(def, "plugin_disabled") {
		t.Fatalf("down: %d tables, constraint %s", tables, def)
	}
	if _, err := migrator.Up(ctx); err != nil && !errors.Is(err, goose.ErrNoNextVersion) {
		t.Fatal(err)
	}
}
