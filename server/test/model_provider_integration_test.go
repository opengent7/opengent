//go:build integration

// 模型供应商（M1a 任务 B6）：租户管理员维护供应商，API Key 只写不读；实例启动时控制面把解密后的供应商配置
// 下发给 Runtime Agent，并写审计。
package test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func TestModelProviders(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	const key = "sk-ant-test-secret-abcd"
	body := map[string]any{
		"type": "anthropic", "name": "内部网关", "base_url": "https://llm.example.com/anthropic/", "api_key": key,
		"models": []map[string]any{{"slug": "glm-5.3-flash", "name": "GLM Flash"}, {"slug": "glm-5.3"}},
	}

	// 权限：成员 403，其他租户 404。
	expect(t, c.do(http.MethodPost, "/model-providers", body, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/model-providers", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/model-providers", body, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")

	r := c.do(http.MethodPost, "/model-providers", body, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	id := r.str("id")
	if r.str("api_key_last4") != "abcd" || r.str("base_url") != "https://llm.example.com/anthropic" || r.body["api_key"] != nil {
		t.Fatalf("create response: %v", r.body)
	}
	// 每种类型最多一个；校验。
	expect(t, c.do(http.MethodPost, "/model-providers", body, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	bad := map[string]any{"type": "openai", "name": "x", "api_key": "k", "models": []map[string]any{{"slug": "a b"}}}
	expect(t, c.do(http.MethodPost, "/model-providers", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = map[string]any{"type": "openai", "name": "x", "api_key": "k", "base_url": "ftp://x", "models": []map[string]any{{"slug": "a"}}}
	expect(t, c.do(http.MethodPost, "/model-providers", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 读取：任何接口都不返回密钥。
	for _, path := range []string{"/model-providers", "/model-providers/" + id} {
		r := c.do(http.MethodGet, path, nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		if strings.Contains(r.raw(), key) {
			t.Fatalf("%s leaks the api key", path)
		}
	}
	// 跨租户：另一租户的供应商 ID 在本租户中不存在。
	rb := c.do(http.MethodPost, "/model-providers", body, bearer(w.super), tenantHeader(w.slugB))
	expect(t, rb, http.StatusCreated, "")
	idB := rb.str("id")
	expect(t, c.do(http.MethodGet, "/model-providers/"+idB, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/model-providers/"+idB, map[string]any{"name": "x"}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/model-providers/"+idB, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	// 轮换密钥。
	r = c.do(http.MethodPatch, "/model-providers/"+id, map[string]any{"api_key": "sk-rotated-wxyz"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("api_key_last4") != "wxyz" || len(r.body["models"].([]any)) != 2 {
		t.Fatalf("rotate: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, "/model-providers/"+id, map[string]any{"name": "x"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")

	// 实例启动时下发解密后的供应商配置（单连接兼容模式，关闭 instance_model_gateway），并写审计。
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	cr := c.do(http.MethodPost, "/instances", map[string]any{"name": "llm", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	inst := instOf(cr)["id"].(string)
	lp.waitState(t, inst, "running")
	cfg := f.rt.lastConfig()
	if len(cfg.ModelProviders) != 1 {
		t.Fatalf("instance must receive the provider: %+v", cfg)
	}
	p := cfg.ModelProviders[0]
	if p.Type != "anthropic" || p.APIKey != "sk-rotated-wxyz" || p.BaseURL != "https://llm.example.com/anthropic" ||
		len(p.Models) != 2 || p.Models[0].Slug != "glm-5.3-flash" {
		t.Fatalf("provider config: %+v", p)
	}
	// 配置经适配层展开后，密钥只出现在环境变量中。
	ex, err := runtimeagent.Expand(cfg)
	if err != nil || ex.Env["ANTHROPIC_AUTH_TOKEN"] != "sk-rotated-wxyz" {
		t.Fatalf("expand: %v %v", ex.Env, err)
	}
	for _, file := range ex.Files {
		if strings.Contains(file.Content, "sk-rotated") {
			t.Fatalf("%s contains the api key", file.Path)
		}
	}
	if auditCount(t, "useModelProviderKeys", inst, "success") != 1 {
		t.Fatal("key use must be audited")
	}
	for _, a := range []string{"createModelProvider", "updateModelProvider"} {
		if auditCount(t, a, id, "success") != 1 {
			t.Fatalf("%s must be audited", a)
		}
	}
	// 审计参数不含密钥。
	if n := auditParamsContaining(t, "sk-"); n != 0 {
		t.Fatalf("audit params contain api keys (%d rows)", n)
	}

	expect(t, c.do(http.MethodDelete, "/model-providers/"+id, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/model-providers/"+id, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
}

// auditParamsContaining 统计参数中含有 s 的审计记录数。
func auditParamsContaining(t *testing.T, s string) int {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM audit_logs WHERE params_digest::text LIKE '%' || $1 || '%'`, s).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// raw 返回响应体的 JSON 文本。
func (r response) raw() string {
	b, _ := json.Marshal(r.body)
	return string(b)
}
