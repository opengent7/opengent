//go:build integration

// 三作用域密钥（M1b 任务 G4，需求文档 §6.5）：租户 / 项目 / 成员作用域的维护权限与可见范围，只写不读；实例绑定只能
// 绑定对该实例可用的密钥；启动时只注入仍然可用的密钥；模型供应商引用租户级 api_key 密钥并按项目限定。
package test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSecrets(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	create := func(token string, body map[string]any) response {
		t.Helper()
		return c.do(http.MethodPost, "/secrets", body, bearer(token), h)
	}

	// 租户级：只有租户管理员能建；限定到 p1。
	tenantBody := map[string]any{
		"scope": "tenant", "name": "npm-token", "type": "env", "env_name": "NPM_TOKEN",
		"value": "npm-TENANT-VALUE-1234", "allowed_project_ids": []string{w.p1},
	}
	expect(t, create(w.memberA, tenantBody), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(w.memberB, tenantBody), http.StatusNotFound, "NOT_FOUND")
	r := create(w.adminA, tenantBody)
	expect(t, r, http.StatusCreated, "")
	tenantSecret := r.str("id")
	if r.str("last4") != "1234" || strings.Contains(r.raw(), "TENANT-VALUE") {
		t.Fatalf("create response must not include the value: %s", r.raw())
	}
	expect(t, create(w.adminA, tenantBody), http.StatusConflict, "CONFLICT")
	bad := map[string]any{"scope": "tenant", "name": "x", "type": "env", "env_name": "PATH", "value": "v"}
	expect(t, create(w.adminA, bad), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = map[string]any{"scope": "tenant", "name": "x", "type": "env", "env_name": "X", "value": "v", "allowed_project_ids": []string{w.pB}}
	expect(t, create(w.adminA, bad), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 项目级：项目管理员（memberA 是 p2 的项目管理员）可以建；项目成员 403；非成员 404。
	projBody := func(project string) map[string]any {
		return map[string]any{"scope": "project", "project_id": project, "name": "deploy-key", "type": "file", "value": "-----KEY-----"}
	}
	r = create(w.memberA, projBody(w.p2))
	expect(t, r, http.StatusCreated, "")
	p2Secret := r.str("id")
	if r.str("file_name") != "deploy-key" {
		t.Fatalf("file name defaults to the name: %v", r.body)
	}
	expect(t, create(w.memberA, projBody(w.p1)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(w.memberA, projBody(w.p3)), http.StatusNotFound, "NOT_FOUND")
	r = create(w.adminA, projBody(w.p1))
	expect(t, r, http.StatusCreated, "")
	p1Secret := r.str("id")

	// 成员级：只有本人可见。
	r = create(w.memberA, map[string]any{"scope": "user", "name": "my-openai", "type": "env", "env_name": "OPENAI_API_KEY", "value": "sk-MEMBER-OWN-9876"})
	expect(t, r, http.StatusCreated, "")
	userSecret := r.str("id")
	expect(t, c.do(http.MethodGet, "/secrets/"+userSecret, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/secrets/"+userSecret, map[string]any{"value": "x"}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/secrets/"+userSecret, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 可见范围：memberA 看到 p1 可用的租户级密钥、p1 / p2 的项目级密钥与自己的密钥；按项目筛选。
	ids := func(token, query string) map[string]bool {
		t.Helper()
		r := c.do(http.MethodGet, "/secrets"+query, nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		if strings.Contains(r.raw(), "VALUE") || strings.Contains(r.raw(), "MEMBER-OWN") {
			t.Fatalf("list leaks values: %s", r.raw())
		}
		out := map[string]bool{}
		for _, it := range r.body["items"].([]any) {
			out[it.(map[string]any)["id"].(string)] = true
		}
		return out
	}
	if got := ids(w.memberA, ""); !got[tenantSecret] || !got[p1Secret] || !got[p2Secret] || !got[userSecret] || len(got) != 4 {
		t.Fatalf("member visibility: %v", got)
	}
	if got := ids(w.memberA, "?project_id="+w.p2); got[tenantSecret] || got[p1Secret] || !got[p2Secret] || !got[userSecret] {
		t.Fatalf("project filter: %v", got)
	}
	if got := ids(w.adminA, ""); !got[tenantSecret] || !got[p1Secret] || !got[p2Secret] || got[userSecret] {
		t.Fatalf("tenant admin visibility: %v", got)
	}
	expect(t, c.do(http.MethodGet, "/secrets?project_id="+w.p3, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/secrets/"+tenantSecret, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 轮换：只返回新的末 4 位；成员不能改租户级密钥。
	expect(t, c.do(http.MethodPatch, "/secrets/"+tenantSecret, map[string]any{"value": "x"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPatch, "/secrets/"+tenantSecret, map[string]any{"value": "npm-ROTATED-5678"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("last4") != "5678" {
		t.Fatalf("rotate: %v", r.body)
	}

	// 审计记录了写操作，参数中没有任何密钥值。
	var leaked int
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND resource_type = 'secret'
			AND (params_digest::text LIKE '%VALUE%' OR params_digest::text LIKE '%ROTATED%' OR params_digest::text LIKE '%MEMBER-OWN%')`, w.tenantA).Scan(&leaked)
	}); err != nil || leaked != 0 {
		t.Fatalf("audit leaks secret values: %d %v", leaked, err)
	}

	// 撤销：成员只能撤销自己的密钥。
	other := create(w.adminA, map[string]any{"scope": "tenant", "name": "tmp", "type": "file", "value": "v"})
	expect(t, other, http.StatusCreated, "")
	expect(t, c.do(http.MethodDelete, "/secrets/"+other.str("id"), nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/secrets/"+other.str("id"), nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/secrets/"+other.str("id"), nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
}

func TestSecretBindingsAndInjection(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	secret := func(token string, body map[string]any) string {
		t.Helper()
		r := c.do(http.MethodPost, "/secrets", body, bearer(token), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	tenantAll := secret(w.adminA, map[string]any{"scope": "tenant", "name": "npm", "type": "env", "env_name": "NPM_TOKEN", "value": "npm-value"})
	tenantP3 := secret(w.adminA, map[string]any{
		"scope": "tenant", "name": "p3only", "type": "env", "env_name": "P3_TOKEN", "value": "p3",
		"allowed_project_ids": []string{w.p3},
	})
	p2Secret := secret(w.memberA, map[string]any{"scope": "project", "project_id": w.p2, "name": "p2key", "type": "file", "value": "p2"})
	own := secret(w.memberA, map[string]any{"scope": "user", "name": "ssh", "type": "file", "file_name": "id_ed25519", "value": "PRIVATE-KEY"})

	// 模型供应商（兼容模式）：只对 p1 开放，API Key 保存为租户级 api_key 密钥，不能删除也不能绑定。
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "OAI", "api_key": "sk-provider-key", "allowed_project_ids": []string{w.p1},
		"models": []map[string]any{{"slug": "gpt-6-luna"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerKey := r.str("secret_id")
	if providerKey == "" || r.str("api_key_last4") != "-key" || len(r.body["allowed_project_ids"].([]any)) != 1 {
		t.Fatalf("provider: %v", r.body)
	}
	var legacyCompatible bool
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT api_key_enc IS NOT NULL AND api_key_last4 = '-key'
			FROM model_providers WHERE id = $1`, r.str("id")).Scan(&legacyCompatible)
	}); err != nil || !legacyCompatible {
		t.Fatalf("new provider must retain the previous-version key columns: %v", err)
	}
	expect(t, c.do(http.MethodDelete, "/secrets/"+providerKey, nil, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	if got := c.do(http.MethodGet, "/secrets", nil, bearer(w.memberA), h); strings.Contains(got.raw(), providerKey) {
		t.Fatal("members must not see api_key secrets")
	}

	// 新建实例时绑定：不可用的密钥（只对 p3 开放、p2 的项目级、供应商密钥）一律 INVALID_ARGUMENT。
	for _, bad := range []string{tenantP3, p2Secret, providerKey, "sec_01doesnotexist00000000000"} {
		expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "bad", "project_id": w.p1, "secret_ids": []string{bad}},
			bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "with-secrets", "project_id": w.p1, "secret_ids": []string{tenantAll, own}},
		bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	// 下发的配置：本项目可用的供应商、绑定的密钥（env 同时注入环境变量）。
	cfg := f.rt.lastConfig()
	if len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].APIKey != "sk-provider-key" {
		t.Fatalf("model providers: %+v", cfg.ModelProviders)
	}
	got := map[string]string{}
	for _, s := range cfg.Secrets {
		got[s.FileName+"|"+s.EnvName] = s.Value
	}
	if len(got) != 2 || got["npm|NPM_TOKEN"] != "npm-value" || got["id_ed25519|"] != "PRIVATE-KEY" {
		t.Fatalf("secrets: %v", got)
	}
	// 供应商和它引用的密钥都必须对项目开放；密钥收窄到 p3 后，p1 实例不再收到该供应商。
	expect(t, c.do(http.MethodPatch, "/secrets/"+providerKey, map[string]any{"allowed_project_ids": []string{w.p3}}, bearer(w.adminA), h), http.StatusOK, "")
	before := f.rt.configs.Load()
	expect(t, c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	eventually(t, "provider config re-applied", func() bool { return f.rt.configs.Load() > before })
	lp.waitState(t, id, "running")
	if cfg = f.rt.lastConfig(); len(cfg.ModelProviders) != 0 {
		t.Fatalf("provider with project-restricted secret must be skipped: %+v", cfg.ModelProviders)
	}

	// 绑定只由所有者维护：租户管理员 403，其他租户 404；重复的环境变量名不能同时绑定。
	expect(t, c.do(http.MethodGet, "/instances/"+id+"/secret-bindings", nil, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/instances/"+id+"/secret-bindings", map[string]any{"secret_ids": []string{}}, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/instances/"+id+"/secret-bindings", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	dup := secret(w.memberA, map[string]any{"scope": "user", "name": "npm2", "type": "env", "env_name": "NPM_TOKEN", "value": "x"})
	expect(t, c.do(http.MethodPut, "/instances/"+id+"/secret-bindings", map[string]any{"secret_ids": []string{tenantAll, dup}}, bearer(w.memberA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	// 已绑定密钥的注入目标不能改名；同值更新仍允许。
	expect(t, c.do(http.MethodPatch, "/secrets/"+tenantAll, map[string]any{"env_name": "NPM_TOKEN"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/secrets/"+tenantAll, map[string]any{"env_name": "RENAMED_TOKEN"}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPatch, "/secrets/"+own, map[string]any{"file_name": "id_ed25519"}, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/secrets/"+own, map[string]any{"file_name": "other_key"}, bearer(w.memberA), h), http.StatusConflict, "CONFLICT")

	// 绑定会等待并发改名提交，再按提交后的名称检查冲突。
	raceA := secret(w.memberA, map[string]any{"scope": "user", "name": "race-a", "type": "file", "file_name": "race_a", "value": "a"})
	time.Sleep(time.Millisecond)
	raceB := secret(w.memberA, map[string]any{"scope": "user", "name": "race-b", "type": "file", "file_name": "shared", "value": "b"})
	bound := make(chan response, 1)
	err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `UPDATE secrets SET file_name = 'shared' WHERE id = $1`, raceA); err != nil {
			return err
		}
		go func() {
			bound <- c.do(http.MethodPut, "/instances/"+id+"/secret-bindings", map[string]any{"secret_ids": []string{raceA, raceB}}, bearer(w.memberA), h)
		}()
		select {
		case r := <-bound:
			return fmt.Errorf("binding completed before rename commit: status %d", r.status)
		case <-time.After(200 * time.Millisecond):
			return nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-bound:
		expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	case <-time.After(5 * time.Second):
		t.Fatal("binding did not resume after rename commit")
	}

	// 租户级密钥不再对 p1 开放后：绑定仍在但不可用，重启后不再注入。
	expect(t, c.do(http.MethodPatch, "/secrets/"+tenantAll, map[string]any{"allowed_project_ids": []string{w.p3}}, bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodGet, "/instances/"+id+"/secret-bindings", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	usable := map[string]bool{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		usable[m["secret_id"].(string)] = m["usable"].(bool)
	}
	if len(usable) != 2 || usable[tenantAll] || !usable[own] {
		t.Fatalf("bindings: %v", usable)
	}
	before = f.rt.configs.Load()
	expect(t, c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	eventually(t, "config re-applied", func() bool { return f.rt.configs.Load() > before })
	lp.waitState(t, id, "running")
	cfg = f.rt.lastConfig()
	if len(cfg.Secrets) != 1 || cfg.Secrets[0].Value != "PRIVATE-KEY" {
		t.Fatalf("revoked access must not be injected: %+v", cfg.Secrets)
	}

	// 撤销密钥后绑定解除。
	expect(t, c.do(http.MethodDelete, "/secrets/"+own, nil, bearer(w.memberA), h), http.StatusNoContent, "")
	r = c.do(http.MethodGet, "/instances/"+id+"/secret-bindings", nil, bearer(w.memberA), h)
	if items := r.body["items"].([]any); len(items) != 1 {
		t.Fatalf("binding of a deleted secret must be removed: %v", items)
	}
}

// TestMigrateLegacyProviderKeys：G4 之前供应商自己保存的 API Key 在控制面启动时迁移为租户级 api_key 密钥（幂等）。
func TestMigrateLegacyProviderKeys(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()
	key, _ := secret.ParseMasterKey("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	providerID := ids.New(ids.ModelProvider)
	enc, err := box.Seal([]byte("sk-legacy-abcd"), "model_provider:"+w.tenantA+":"+providerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO model_providers (id, tenant_id, type, name, api_key_enc, api_key_last4, models)
			VALUES ($1, $2, 'anthropic', 'legacy', $3, 'abcd', '[{"slug":"m"}]')`, providerID, w.tenantA, enc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	svc := service.NewModelProviderService(db, audit.NewRecorder(clock.Real{}), box)
	// 滚动升级期间旧进程新建的供应商还没有 secret_id，新进程也必须立即可用。
	cfg, err := svc.InstanceConfig(ctx, sqlc.AgentInstance{ID: ids.New(ids.Instance), TenantID: w.tenantA, ProjectID: w.p1}, lifecycle.ConfigOptions{UserIsolation: true})
	if err != nil || len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].APIKey != "sk-legacy-abcd" {
		t.Fatalf("legacy create compatibility: %+v %v", cfg.ModelProviders, err)
	}
	for i, want := range []int{1, 0} {
		n, err := svc.MigrateLegacyKeys(ctx)
		if err != nil || n != want {
			t.Fatalf("run %d: migrated %d, want %d (%v)", i, n, want, err)
		}
	}
	var secretID string
	var value, legacyValue []byte
	var legacyLast4 string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT s.id, s.value_enc, p.api_key_enc, p.api_key_last4
			FROM model_providers p JOIN secrets s ON s.id = p.secret_id
			WHERE p.id = $1 AND s.type = 'api_key' AND s.scope = 'tenant'`, providerID).
			Scan(&secretID, &value, &legacyValue, &legacyLast4)
	}); err != nil {
		t.Fatalf("provider must reference a tenant api_key secret: %v", err)
	}
	plain, err := box.Open(value, "secret:"+w.tenantA+":"+secretID)
	if err != nil || string(plain) != "sk-legacy-abcd" {
		t.Fatalf("migrated value: %q %v", plain, err)
	}
	legacyPlain, err := box.Open(legacyValue, "model_provider:"+w.tenantA+":"+providerID)
	if err != nil || string(legacyPlain) != "sk-legacy-abcd" || legacyLast4 != "abcd" {
		t.Fatalf("legacy compatibility value: %q %q %v", legacyPlain, legacyLast4, err)
	}

	// 修复旧 G4 版本已清空的兼容密文，并保持幂等。
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_providers SET api_key_enc = NULL, api_key_last4 = '' WHERE id = $1`, providerID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{1, 0} {
		n, err := svc.MigrateLegacyKeys(ctx)
		if err != nil || n != want {
			t.Fatalf("repair run %d: repaired %d, want %d (%v)", i, n, want, err)
		}
	}

	// 旧版本只更新密钥表时，过期的兼容列不能影响 API 或实例配置。
	secretOnly := "sk-secret-only-ijkl"
	secretOnlyEnc, err := box.Seal([]byte(secretOnly), "secret:"+w.tenantA+":"+secretID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE secrets SET value_enc = $2, last4 = 'ijkl' WHERE id = $1`, secretID, secretOnlyEnc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := c.do(http.MethodGet, "/model-providers/"+providerID, nil, bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, r, http.StatusOK, "")
	if r.str("api_key_last4") != "ijkl" {
		t.Fatalf("provider view must use the referenced secret: %v", r.body)
	}
	cfg, err = svc.InstanceConfig(ctx, sqlc.AgentInstance{ID: ids.New(ids.Instance), TenantID: w.tenantA, ProjectID: w.p1}, lifecycle.ConfigOptions{UserIsolation: true})
	if err != nil || len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].APIKey != secretOnly {
		t.Fatalf("referenced secret authority: %+v %v", cfg.ModelProviders, err)
	}
}

func TestModelProviderReferenceWaitsForSecretRotation(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	r := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "concurrent-provider-key", "type": "api_key", "value": "sk-before-abcd",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	secretID := r.str("id")

	key, err := secret.ParseMasterKey("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	rotated := "sk-after-wxyz"
	rotatedEnc, err := box.Seal([]byte(rotated), "secret:"+w.tenantA+":"+secretID)
	if err != nil {
		t.Fatal(err)
	}

	created := make(chan response, 1)
	err = db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var blockerPID int32
		if err := tx.QueryRow(context.Background(), `SELECT pg_backend_pid() FROM secrets WHERE id = $1 FOR UPDATE`, secretID).Scan(&blockerPID); err != nil {
			return err
		}
		go func() {
			created <- c.do(http.MethodPost, "/model-providers", map[string]any{
				"type": "openai", "name": "OpenAI", "secret_id": secretID,
				"models": []map[string]any{{"slug": "gpt-6-luna"}},
			}, bearer(w.adminA), h)
		}()
		eventually(t, "provider reference to wait for the secret lock", func() bool {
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
		_, err := tx.Exec(context.Background(), `UPDATE secrets SET value_enc = $2, last4 = 'wxyz' WHERE id = $1`, secretID, rotatedEnc)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case r = <-created:
		expect(t, r, http.StatusCreated, "")
	case <-time.After(5 * time.Second):
		t.Fatal("provider reference did not resume after secret rotation")
	}
	if r.str("api_key_last4") != "wxyz" {
		t.Fatalf("provider response used stale secret metadata: %v", r.body)
	}
	providerID := r.str("id")

	var legacyEnc []byte
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT api_key_enc FROM model_providers WHERE id = $1`, providerID).Scan(&legacyEnc)
	}); err != nil {
		t.Fatal(err)
	}
	legacy, err := box.Open(legacyEnc, "model_provider:"+w.tenantA+":"+providerID)
	if err != nil || string(legacy) != rotated {
		t.Fatalf("compatibility key was stale: %q %v", legacy, err)
	}
	svc := service.NewModelProviderService(db, audit.NewRecorder(clock.Real{}), box)
	cfg, err := svc.InstanceConfig(context.Background(), sqlc.AgentInstance{
		ID: ids.New(ids.Instance), TenantID: w.tenantA, ProjectID: w.p1,
	}, lifecycle.ConfigOptions{UserIsolation: true})
	if err != nil || len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].APIKey != rotated {
		t.Fatalf("instance config used stale key: %+v %v", cfg.ModelProviders, err)
	}
}
