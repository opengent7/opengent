//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentPluginSecretCannotBeProjectRestricted(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	createSecret := func(name string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/secrets", map[string]any{
			"scope": "tenant", "name": name, "type": "env", "env_name": name, "value": "secret-value",
		}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}

	referenced := createSecret("PLUGIN_TOKEN")
	plugin := c.do(http.MethodPost, "/agent-plugins", map[string]any{
		"name": "secret-scope", "agent": "claude-code",
	}, bearer(w.adminA), h)
	expect(t, plugin, http.StatusCreated, "")
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin.str("id"), map[string]any{
		"secret_refs": []map[string]any{{"env_name": "PLUGIN_TOKEN", "secret_id": referenced}},
	}, bearer(w.adminA), h), http.StatusOK, "")

	expect(t, c.do(http.MethodPatch, "/secrets/"+referenced, map[string]any{
		"allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	r := c.do(http.MethodGet, "/secrets/"+referenced, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if allowed := r.body["allowed_project_ids"].([]any); len(allowed) != 0 {
		t.Fatalf("rejected restriction changed secret scope: %v", allowed)
	}

	// Clearing the restriction remains valid for plugin secrets.
	expect(t, c.do(http.MethodPatch, "/secrets/"+referenced, map[string]any{
		"allowed_project_ids": []string{},
	}, bearer(w.adminA), h), http.StatusOK, "")

	// Secrets without plugin references can still be limited to selected projects.
	unreferenced := createSecret("PROJECT_TOKEN")
	expect(t, c.do(http.MethodPatch, "/secrets/"+unreferenced, map[string]any{
		"allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h), http.StatusOK, "")

	// A concurrent plugin reference wins under the same secret row lock; the scope update resumes and rejects it.
	raceSecret := createSecret("RACE_TOKEN")
	result := make(chan response, 1)
	err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var blockerPID int32
		if err := tx.QueryRow(context.Background(), `SELECT pg_backend_pid() FROM secrets
			WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, w.tenantA, raceSecret).Scan(&blockerPID); err != nil {
			return err
		}
		if _, err := tx.Exec(context.Background(), `UPDATE agent_plugins
			SET secret_refs = $1::jsonb, secret_ids = ARRAY[$2]::text[] WHERE tenant_id = $3 AND id = $4`,
			`[{"env_name":"RACE_TOKEN","secret_id":"`+raceSecret+`"}]`, raceSecret, w.tenantA, plugin.str("id")); err != nil {
			return err
		}
		go func() {
			result <- c.do(http.MethodPatch, "/secrets/"+raceSecret, map[string]any{
				"allowed_project_ids": []string{w.p1},
			}, bearer(w.adminA), h)
		}()
		eventually(t, "secret scope update to wait for the reference lock", func() bool {
			var blocked bool
			if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, checkTx pgx.Tx) error {
				return checkTx.QueryRow(context.Background(), `SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
				)`, blockerPID).Scan(&blocked)
			}); err != nil {
				t.Fatal(err)
			}
			return blocked
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-result:
		expect(t, r, http.StatusConflict, "CONFLICT")
	case <-time.After(5 * time.Second):
		t.Fatal("secret scope update did not resume after reference commit")
	}

	// 反向并发：范围更新先持锁，插件选择必须等待并读取收窄后的范围。
	newSecret := createSecret("NEW_TOKEN")
	err = db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var blockerPID int32
		if err := tx.QueryRow(context.Background(), `SELECT pg_backend_pid() FROM secrets
			WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, w.tenantA, newSecret).Scan(&blockerPID); err != nil {
			return err
		}
		go func() {
			result <- c.do(http.MethodPatch, "/agent-plugins/"+plugin.str("id"), map[string]any{
				"secret_refs": []map[string]any{{"env_name": "PLUGIN_TOKEN", "secret_id": newSecret}},
			}, bearer(w.adminA), h)
		}()
		eventually(t, "plugin reference to wait for the scope lock", func() bool {
			var blocked bool
			if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, checkTx pgx.Tx) error {
				return checkTx.QueryRow(context.Background(), `SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
				)`, blockerPID).Scan(&blocked)
			}); err != nil {
				t.Fatal(err)
			}
			return blocked
		})
		_, err := tx.Exec(context.Background(), `UPDATE secrets SET allowed_project_ids = ARRAY[$3]::text[]
			WHERE tenant_id = $1 AND id = $2`, w.tenantA, newSecret, w.p1)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-result:
		expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	case <-time.After(5 * time.Second):
		t.Fatal("plugin reference did not resume after scope change")
	}

	// 旧服务留下的失效引用在批准新版本时也必须重验。
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE secrets SET allowed_project_ids = ARRAY[$3]::text[]
			WHERE tenant_id = $1 AND id = $2`, w.tenantA, raceSecret, w.p1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	v := c.upload("/agent-plugins/"+plugin.str("id")+"/versions", zipOf(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"secret-scope","version":"1.0.0"}`,
		"hooks/hooks.json":           `{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","command":"check $RACE_TOKEN"}]}]}}`,
	}), bearer(w.adminA), h)
	expect(t, v, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/agent-plugins/"+plugin.str("id")+"/versions/"+v.str("id")+":approve", nil,
		bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
}
