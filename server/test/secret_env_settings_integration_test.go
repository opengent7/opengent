//go:build integration

// 平台放行的 T3CODE_ 密钥变量名（待确认第 46 项，产品负责人 2026-10-24）：默认不放行；超级管理员只能从候选列表中放行，
// 写审计；放行后成员可以新建、绑定并注入 T3CODE_CODEX_LAUNCH_ARGS；撤销后不能再新建与绑定，已绑定的在下发时跳过。
package test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/lifecycle"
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

	// 只有超级管理员能读写；默认不放行任何变量名。
	expect(t, c.do(http.MethodGet, "/platform/secret-env-settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r := c.do(http.MethodGet, "/platform/secret-env-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if names, _ := r.body["bindable_t3code_env_names"].([]any); len(names) != 0 || len(r.body["candidates"].([]any)) != 1 {
		t.Fatalf("defaults: %v", r.body)
	}
	codexArgs := map[string]any{"scope": "user", "name": "codex-args", "type": "env", "env_name": "T3CODE_CODEX_LAUNCH_ARGS", "value": "--enable web_search"}
	expect(t, c.do(http.MethodPost, "/secrets", codexArgs, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 候选列表之外的名字（平台下发或能改变 T3 鉴权的变量）不能放行。
	put := func(token string, names []string) response {
		t.Helper()
		return c.do(http.MethodPut, "/platform/secret-env-settings", map[string]any{"bindable_t3code_env_names": names}, bearer(token))
	}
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
	if auditCount(t, "updateSecretEnvSettings", "secret_env", "success") != 1 {
		t.Fatal("the change must be audited")
	}

	// 放行后：成员可以新建并绑定，下发时注入。
	r = c.do(http.MethodPost, "/secrets", codexArgs, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	argsID := r.str("id")
	// 其他 T3CODE_ 名字仍然保留。
	expect(t, c.do(http.MethodPost, "/secrets", map[string]any{"scope": "user", "name": "t3-home", "type": "env", "env_name": "T3CODE_HOME", "value": "/x"}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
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
	injected := func() bool {
		t.Helper()
		cfg, err := svc.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{Substitute: true, UserIsolation: true})
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(cfg.Secrets, func(s runtimeagent.Secret) bool {
			return s.EnvName == "T3CODE_CODEX_LAUNCH_ARGS" && s.Value == "--enable web_search"
		})
	}
	if !injected() {
		t.Fatal("an allowed T3CODE_ secret must be delivered")
	}

	// 撤销放行：已绑定的密钥在下发时跳过；不能再绑定与新建；变量名不变时仍可修改描述。
	expect(t, put(w.super, []string{}), http.StatusOK, "")
	if injected() {
		t.Fatal("a revoked T3CODE_ secret must be skipped")
	}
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
