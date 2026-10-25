//go:build integration

// 运行中实例的模型变更需要重启时的租户策略 model_gateway_restart_changes（`用户待确认下.md` 第 219、220、239 项，D-083 / D-084：确认的
// 做法为默认）：on_next_start（默认）只记日志、不写库、不通知；warn 给所有者发一次实例警告 model_restart_required；idle_restart 在实例
// 空闲时由平台重启（审计 restartInstanceForModelChange），启动类操作完成后清空标记；后两种取值的模型推送带 apply_removals。
package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayRestartChangesPolicy(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.CredentialPublicAddr = "credentials.opengent.test:8446"
		cfg.ModelGateway.Enabled = true
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	setPolicy := func(token, slug string, extra map[string]any) response {
		t.Helper()
		body := map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": true}
		for k, v := range extra {
			body[k] = v
		}
		return c.do(http.MethodPut, "/tenants/"+slug+"/security-policy", body, bearer(token))
	}
	r := setPolicy(w.adminA, w.slugA, nil)
	expect(t, r, http.StatusOK, "")
	if got := r.body["security_policy"].(map[string]any)["model_gateway_restart_changes"]; got != "on_next_start" {
		t.Fatalf("default model_gateway_restart_changes: %v", got)
	}
	expect(t, setPolicy(w.adminA, w.slugA, map[string]any{"model_gateway_restart_changes": "always"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setPolicy(w.memberA, w.slugA, map[string]any{"model_gateway_restart_changes": "warn"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, setPolicy(w.adminA, w.slugB, map[string]any{"model_gateway_restart_changes": "warn"}), http.StatusNotFound, "NOT_FOUND")

	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	f.rt.modelGateway.Store(true)
	f.rt.modelsRestart.Store(true)
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "restart-policy", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	marker := func() bool {
		t.Helper()
		var marked bool
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT model_restart_required_at IS NOT NULL FROM agent_instances WHERE id = $1`, id).Scan(&marked)
		}); err != nil {
			t.Fatal(err)
		}
		return marked
	}
	warnings := func() int {
		t.Helper()
		var n int
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning'
AND data->>'code' = 'model_restart_required'`, id).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// pushAfter changes the policy (which reconciles the running instances) and waits for the next model push.
	pushAfter := func(mode string) runtimeagent.ModelsRequest {
		t.Helper()
		before := len(f.rt.modelPushes())
		expect(t, setPolicy(w.adminA, w.slugA, map[string]any{"model_gateway_restart_changes": mode}), http.StatusOK, "")
		var pushes []runtimeagent.ModelsRequest
		eventually(t, "model push after "+mode, func() bool {
			pushes = f.rt.modelPushes()
			return len(pushes) > before
		})
		return pushes[len(pushes)-1]
	}

	// 默认：推送不带 apply_removals，Runtime Agent 报告需要重启时只记日志——不标记、不发警告、不重启。
	if push := pushAfter("on_next_start"); push.ApplyRemovals {
		t.Fatalf("the default must not apply removals: %+v", push)
	}
	time.Sleep(500 * time.Millisecond) // the job commits after the push
	if marker() || warnings() != 0 {
		t.Fatalf("on_next_start must not mark or warn: marked=%v warnings=%d", marker(), warnings())
	}

	// warn：标记一次、只发一次警告；再次对账不重复。
	if push := pushAfter("warn"); !push.ApplyRemovals {
		t.Fatalf("warn must apply removals: %+v", push)
	}
	eventually(t, "restart warning", func() bool { return warnings() == 1 && marker() })
	if auditParamsContaining(t, `"model_gateway_restart_changes": "warn"`) == 0 {
		t.Fatal("the switch change must be audited")
	}
	pushAfter("warn")
	time.Sleep(500 * time.Millisecond)
	if n := warnings(); n != 1 {
		t.Fatalf("the warning must be sent once until the next start: %d", n)
	}

	// idle_restart：实例最近有活动时不重启；空闲后由平台重启，启动类操作完成后清空标记。
	setActive := func(ago time.Duration) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET last_active_at = now() - make_interval(secs => $2) WHERE id = $1`, id, ago.Seconds())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setActive(time.Minute)
	pushAfter("idle_restart")
	time.Sleep(500 * time.Millisecond)
	if n := auditCount(t, "restartInstanceForModelChange", id, "success"); n != 0 {
		t.Fatalf("a busy instance must not be restarted: %d", n)
	}
	setActive(time.Hour)
	// no recent access, but an Agent turn still runs in the instance (the browser was closed): not idle
	f.rt.activity.Store(&runtimeagent.Activity{Known: true, ActiveRuns: 1})
	pushAfter("idle_restart")
	time.Sleep(500 * time.Millisecond)
	if n := auditCount(t, "restartInstanceForModelChange", id, "success"); n != 0 {
		t.Fatalf("an instance with an active turn must not be restarted: %d", n)
	}
	f.rt.activity.Store(&runtimeagent.Activity{Known: false})
	pushAfter("idle_restart")
	time.Sleep(500 * time.Millisecond)
	if n := auditCount(t, "restartInstanceForModelChange", id, "success"); n != 0 {
		t.Fatalf("an instance with unknown activity must not be restarted: %d", n)
	}
	f.rt.activity.Store(nil)
	configs := f.rt.configs.Load()
	pushAfter("idle_restart")
	eventually(t, "idle restart", func() bool { return auditCount(t, "restartInstanceForModelChange", id, "success") == 1 })
	eventually(t, "restarted with the new configuration", func() bool { return f.rt.configs.Load() > configs })
	lp.waitState(t, id, "running")
	eventually(t, "marker cleared", func() bool { return !marker() })

	// 重启上限（第 327 项）：重启后 Runtime Agent 仍报告需要重启（例如较旧的 Runtime）时，24 小时内不再重启，改为按 warn 提醒一次
	// 并写失败审计（原因 restart_limit）；再次对账不重复提醒。
	setActive(time.Hour)
	warned := warnings()
	pushAfter("idle_restart")
	eventually(t, "restart limit warning", func() bool { return warnings() == warned+1 && marker() })
	if n := auditCount(t, "restartInstanceForModelChange", id, "failure"); n != 1 {
		t.Fatalf("the restart limit must be audited once: %d", n)
	}
	var reason string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT data->>'reason' FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning'
AND data->>'code' = 'model_restart_required' ORDER BY seq DESC LIMIT 1`, id).Scan(&reason)
	}); err != nil {
		t.Fatal(err)
	}
	if reason != "restart_limit" {
		t.Fatalf("the warning must carry the reason: %q", reason)
	}
	pushAfter("idle_restart")
	time.Sleep(500 * time.Millisecond)
	if n := auditCount(t, "restartInstanceForModelChange", id, "success"); n != 1 || warnings() != warned+1 {
		t.Fatalf("no second restart or warning within the interval: restarts=%d warnings=%d", n, warnings())
	}
	// 上一次平台重启已满 24 小时：再次重启。
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET model_platform_restarted_at = now() - interval '25 hours' WHERE id = $1`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	setActive(time.Hour)
	pushAfter("idle_restart")
	eventually(t, "restart after the interval", func() bool { return auditCount(t, "restartInstanceForModelChange", id, "success") == 2 })
	f.rt.modelsRestart.Store(false) // the new start applied the change
	lp.waitState(t, id, "running")
	eventually(t, "marker cleared", func() bool { return !marker() })
}
