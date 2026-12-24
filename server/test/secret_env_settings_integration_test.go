//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSecretEnvSettingsT3CodeAllowList(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	expect(t, c.do(http.MethodGet, "/platform/secret-env-settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r := c.do(http.MethodGet, "/platform/secret-env-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if names, ok := r.body["bindable_t3code_env_names"].([]any); !ok || len(names) != 0 || len(r.body["candidates"].([]any)) != 1 {
		t.Fatal("expected an empty default allowlist with one candidate")
	}
	codexArgs := map[string]any{"scope": "user", "name": "codex-args", "type": "env", "env_name": "T3CODE_CODEX_LAUNCH_ARGS", "value": "--enable web_search"}
	expect(t, c.do(http.MethodPost, "/secrets", codexArgs, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	put := func(token string, names []string) response {
		t.Helper()
		return c.do(http.MethodPut, "/platform/secret-env-settings", map[string]any{"bindable_t3code_env_names": names}, bearer(token))
	}
	revoked := false
	t.Cleanup(func() {
		if !revoked {
			expect(t, put(w.super, []string{}), http.StatusOK, "")
		}
	})
	actorID := mustUserID(t, c, w.super)
	changes := func() int {
		t.Helper()
		var count int
		scan(t, store.Scope{Platform: true}, `SELECT count(*) FROM audit_logs
			WHERE actor_id = $1 AND action = 'updateSecretEnvSettings' AND resource_id = 'secret_env' AND result = 'success'`,
			[]any{actorID}, &count)
		return count
	}
	before := changes()
	expect(t, put(w.adminA, []string{"T3CODE_CODEX_LAUNCH_ARGS"}), http.StatusForbidden, "PERMISSION_DENIED")
	for _, bad := range []string{"T3CODE_HOME", "T3CODE_OPENGENT_PLATFORM", "T3CODE_DEV_AUTH_TOKEN", "GH_TOKEN"} {
		r = put(w.super, []string{bad})
		expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
		if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["field"] != "bindable_t3code_env_names" {
			t.Fatalf("details: %v", d)
		}
	}
	r = put(w.super, []string{"T3CODE_CODEX_LAUNCH_ARGS", "T3CODE_CODEX_LAUNCH_ARGS"})
	expect(t, r, http.StatusOK, "")
	if names := r.body["bindable_t3code_env_names"].([]any); len(names) != 1 || names[0] != "T3CODE_CODEX_LAUNCH_ARGS" {
		t.Fatalf("allowed: %v", r.body)
	}
	if changes() != before+1 {
		t.Fatal("the change must be audited")
	}

	r = c.do(http.MethodPost, "/secrets", codexArgs, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	argsID := r.str("id")
	expect(t, c.do(http.MethodPost, "/secrets", map[string]any{"scope": "user", "name": "t3-home", "type": "env", "env_name": "T3CODE_HOME", "value": "/x"}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	rv := createPublishedRuntime(t, c, w.super, fakeDigestImage(), nil)
	memberID := mustUserID(t, c, w.memberA)
	id := ids.New(ids.Instance)
	var inst sqlc.AgentInstance
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		inst, err = q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: id, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "t3env-" + id[len(id)-6:], InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPut, "/instances/"+inst.ID+"/secret-bindings", map[string]any{"secret_ids": []string{argsID}}, bearer(w.memberA), h), http.StatusOK, "")
	key, _ := secret.ParseMasterKey("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewModelProviderService(db, audit.NewRecorder(clock.Real{}), box)
	checkDelivery := func(allowed bool) {
		t.Helper()
		for _, tc := range secretDeliveryCases {
			opts := tc.opts
			opts.Substitute = true
			cfg, err := svc.InstanceConfig(ctx, inst, opts)
			if err != nil {
				t.Fatal(err)
			}
			ex, err := runtimeagent.Expand(cfg)
			if err != nil {
				t.Fatal(err)
			}
			const name = "T3CODE_CODEX_LAUNCH_ARGS"
			value, present := ex.Env[name]
			if !allowed || !tc.deliver {
				if len(cfg.Secrets) != 0 || present {
					t.Fatalf("unexpected T3CODE secret delivery: allowed=%t isolation=%t injection=%t", allowed, opts.UserIsolation, opts.SecretInjectionReady)
				}
				continue
			}
			if len(cfg.Secrets) != 1 || cfg.Secrets[0].EnvName != name || cfg.Secrets[0].Value != codexArgs["value"] || value != codexArgs["value"] {
				t.Fatal("an allowed T3CODE_ secret must be delivered and expanded")
			}
		}
	}
	checkDelivery(true)

	before = changes()
	expect(t, put(w.super, []string{}), http.StatusOK, "")
	if changes() != before+1 {
		t.Fatal("revocation must be audited")
	}
	checkDelivery(false)
	revoked = true
	r = c.do(http.MethodPut, "/instances/"+inst.ID+"/secret-bindings", map[string]any{"secret_ids": []string{argsID}}, bearer(w.memberA), h)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "reserved_env_name" {
		t.Fatalf("details: %v", d)
	}
	codexArgs["name"] = "codex-args-2"
	expect(t, c.do(http.MethodPost, "/secrets", codexArgs, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/secrets/"+argsID, map[string]any{"description": "kept"}, bearer(w.memberA), h), http.StatusOK, "")
	if auditParamsContaining(t, "--enable web_search") != 0 {
		t.Fatal("audit must not contain secret values")
	}
}
