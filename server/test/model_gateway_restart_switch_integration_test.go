//go:build integration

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

	if push := pushAfter("on_next_start"); push.ApplyRemovals {
		t.Fatalf("the default must not apply removals: %+v", push)
	}
	time.Sleep(500 * time.Millisecond) // the job commits after the push
	if marker() || warnings() != 0 {
		t.Fatalf("on_next_start must not mark or warn: marked=%v warnings=%d", marker(), warnings())
	}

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

	setActive := func(ago time.Duration) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET last_active_at = now() - make_interval(secs => $2), state_changed_at = now() - make_interval(secs => $2) WHERE id = $1`, id, ago.Seconds())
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
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET model_platform_restarted_at = now() - interval '25 hours' WHERE id = $1`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	setActive(time.Hour)
	pushAfter("idle_restart")
	eventually(t, "restart after the interval", func() bool { return auditCount(t, "restartInstanceForModelChange", id, "success") == 2 })
	f.rt.modelsRestart.Store(false)
	lp.waitState(t, id, "running")
	eventually(t, "marker cleared", func() bool { return !marker() })
}

func TestLegacyModelProviderRestartHint(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.CredentialPublicAddr = "credentials.opengent.test:8446"
		cfg.ModelGateway.Enabled = true
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	// Disable model gateway so tenant A uses legacy non-gateway model providers with warn policy.
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":             "standard",
		"allow_member_capabilities":     true,
		"instance_model_gateway":        false,
		"model_gateway_restart_changes": "warn",
	}, bearer(w.adminA)), http.StatusOK, "")

	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy-restart-hint", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	// Initially model_restart_required_at must be absent on the running instance DTO.
	getInst := func() map[string]any {
		t.Helper()
		res := c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberA), h)
		expect(t, res, http.StatusOK, "")
		return res.body
	}
	if got := getInst()["model_restart_required_at"]; got != nil {
		t.Fatalf("expected nil model_restart_required_at initially, got %v", got)
	}

	warnings := func() int {
		t.Helper()
		var n int
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning' AND data->>'code' = 'model_restart_required'`, id).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Creating a legacy non-gateway provider scoped to p1 must mark model_restart_required_at and emit warning once.
	createProv := c.do(http.MethodPost, "/model-providers", map[string]any{
		"name":                "Legacy OpenAI",
		"type":                "openai",
		"api_key":             "sk-legacy-restart-test-1234567890",
		"allowed_project_ids": []string{w.p1},
		"models":              []map[string]any{{"slug": "gpt-5.4", "name": "GPT-5.4"}},
	}, bearer(w.adminA), h)
	expect(t, createProv, http.StatusCreated, "")
	if got := getInst()["model_restart_required_at"]; got == nil || got == "" {
		t.Fatalf("expected model_restart_required_at set after legacy provider create, got %v", got)
	}
	if n := warnings(); n != 1 {
		t.Fatalf("expected 1 model_restart_required warning after legacy provider create, got %d", n)
	}

	// Restarting the instance must clear model_restart_required_at.
	expect(t, c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	eventually(t, "model_restart_required_at cleared after restart", func() bool {
		return getInst()["model_restart_required_at"] == nil
	})

	// No-op runtime PATCH (only changing display name while resending identical models / allowed_project_ids / credential_mode,
	// matching Admin Web ProviderDialog) must NOT mark model_restart_required_at (D-151 Codex P1-10).
	provID := createProv.str("id")
	expect(t, c.do(http.MethodPatch, "/model-providers/"+provID, map[string]any{
		"name":                "Legacy OpenAI Renamed",
		"allowed_project_ids": []string{w.p1},
		"credential_mode":     "substitute",
		"models":              []map[string]any{{"slug": "gpt-5.4", "name": "GPT-5.4"}},
	}, bearer(w.adminA), h), http.StatusOK, "")
	if got := getInst()["model_restart_required_at"]; got != nil {
		t.Fatalf("name-only PATCH with unchanged runtime fields must not mark model_restart_required_at, got %v", got)
	}

	// Rotating a substitute provider key when allow_direct_model_keys=false must NOT mark model_restart_required_at (live /p/ substitution).
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":             "standard",
		"allow_member_capabilities":     true,
		"allow_direct_model_keys":       false,
		"instance_model_gateway":        false,
		"model_gateway_restart_changes": "warn",
	}, bearer(w.adminA)), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/model-providers/"+provID, map[string]any{
		"api_key": "sk-legacy-rotated-substitute-only-98765",
	}, bearer(w.adminA), h), http.StatusOK, "")
	if got := getInst()["model_restart_required_at"]; got != nil {
		t.Fatalf("substitute key rotation with allow_direct_model_keys=false must not mark restart, got %v", got)
	}

	// Toggling instance_model_gateway back to true must mark running instances as requiring restart.
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":             "standard",
		"allow_member_capabilities":     true,
		"instance_model_gateway":        true,
		"model_gateway_restart_changes": "on_next_start",
	}, bearer(w.adminA)), http.StatusOK, "")
	if got := getInst()["model_restart_required_at"]; got == nil || got == "" {
		t.Fatalf("expected model_restart_required_at set after toggling instance_model_gateway, got %v", got)
	}
	if n := warnings(); n != 1 {
		t.Fatalf("on_next_start mode must not emit additional active warnings, got %d", n)
	}
}

func TestDirectFallbackModelProviderRestartDetection(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.CredentialPublicAddr = "credentials.opengent.test:8446"
		cfg.ModelGateway.Enabled = true
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)

	// Legacy non-gateway providers with proxy configured on the server, allow_direct_model_keys=true,
	// and an OLD runtime instance whose credentialProxy is unavailable (actual direct-injection fallback).
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level":             "standard",
		"allow_member_capabilities":     true,
		"allow_direct_model_keys":       true,
		"instance_model_gateway":        false,
		"model_gateway_restart_changes": "warn",
	}, bearer(w.adminA)), http.StatusOK, "")

	sec1Res := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant",
		"name":  "df-sec-1-" + uniqueSlug("s"),
		"type":  "api_key",
		"value": "sk-direct-fallback-1-1234567890",
	}, bearer(w.adminA), h)
	expect(t, sec1Res, http.StatusCreated, "")
	sec1ID := sec1Res.str("id")

	sec2Res := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant",
		"name":  "df-sec-2-" + uniqueSlug("s"),
		"type":  "api_key",
		"value": "sk-direct-fallback-2-1234567890",
	}, bearer(w.adminA), h)
	expect(t, sec2Res, http.StatusCreated, "")
	sec2ID := sec2Res.str("id")

	provRes := c.do(http.MethodPost, "/model-providers", map[string]any{
		"name":                "Direct Fallback OpenAI",
		"type":                "openai",
		"base_url":            "https://api.openai.com/v1",
		"secret_id":           sec1ID,
		"credential_mode":     "substitute",
		"allowed_project_ids": []string{w.p1},
		"models":              []map[string]any{{"slug": "gpt-5.4", "name": "GPT-5.4"}},
	}, bearer(w.adminA), h)
	expect(t, provRes, http.StatusCreated, "")
	provID := provRes.str("id")

	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	// Leave credentialProxy empty ("") to simulate an old runtime without credential proxy -> direct-injection fallback (!opts.Substitute).
	_, _, _ = lp.setupFakeNode(t)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "df-fallback-box", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	getInst := func() map[string]any {
		t.Helper()
		res := c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberA), h)
		expect(t, res, http.StatusOK, "")
		return res.body
	}
	restartAndWaitClear := func() {
		t.Helper()
		expect(t, c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
		lp.waitState(t, id, "running")
		eventually(t, "model_restart_required_at cleared after restart", func() bool {
			return getInst()["model_restart_required_at"] == nil
		})
	}

	// 1. Secret metadata-only edit (description) MUST NOT cause a false positive restart mark (Codex P1-11).
	expect(t, c.do(http.MethodPatch, "/secrets/"+sec1ID, map[string]any{
		"description": "updated description without rotating value",
	}, bearer(w.adminA), h), http.StatusOK, "")
	// Trigger a no-op name-only provider PATCH so capability sync actually runs against the instance.
	expect(t, c.do(http.MethodPatch, "/model-providers/"+provID, map[string]any{
		"name": "Direct Fallback OpenAI Renamed",
	}, bearer(w.adminA), h), http.StatusOK, "")
	time.Sleep(500 * time.Millisecond)
	if got := getInst()["model_restart_required_at"]; got != nil {
		t.Fatalf("secret metadata edit + name-only provider PATCH must NOT mark restart, got %v", got)
	}

	// 2. Same-target Base URL path change (/v1 -> /v1beta shares CredentialDestinationKey) MUST mark direct-fallback instance for restart (Codex P1-11).
	expect(t, c.do(http.MethodPatch, "/model-providers/"+provID, map[string]any{
		"base_url": "https://api.openai.com/v1beta",
	}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "same-target base_url path change marks direct-fallback restart", func() bool {
		return getInst()["model_restart_required_at"] != nil
	})
	restartAndWaitClear()

	// 3. Switching to a pre-existing Secret created BEFORE instance start MUST mark direct-fallback restart (Codex P1-11).
	expect(t, c.do(http.MethodPatch, "/model-providers/"+provID, map[string]any{
		"secret_id": sec2ID,
	}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "switching to pre-existing secret marks direct-fallback restart", func() bool {
		return getInst()["model_restart_required_at"] != nil
	})
	restartAndWaitClear()

	// 4. Rotating the bound Secret value MUST mark direct-fallback restart (Codex P1-11).
	expect(t, c.do(http.MethodPatch, "/secrets/"+sec2ID, map[string]any{
		"value": "sk-direct-fallback-2-rotated-987654321",
	}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "secret value rotation marks direct-fallback restart", func() bool {
		return getInst()["model_restart_required_at"] != nil
	})
}
