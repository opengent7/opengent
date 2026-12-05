//go:build integration

// 模型网关数据模型与管理接口（M6 L 阶段 1，plan-model-gateway-plugins.md §5、§8）：租户管理员维护供应商配置 / 外部连接、
// 账户、模型目录与路由组；成员 403、其他租户 404；凭据只写不读，不出现在响应、密钥接口、审计参数与日志中；路由组发布生成
// 不可变版本，草稿修改不影响已发布版本，并发发布按预期版本 409；新表开启 FORCE RLS。
package test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const gatewayMasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

// newGatewayClient 同 newClient，另外返回服务端日志，用来断言凭据不进入日志。
func newGatewayClient(t *testing.T) (*client, *syncBuffer) {
	t.Helper()
	cfg := testConfig()
	cfg.Secrets.MasterKey = gatewayMasterKey
	logs := &syncBuffer{}
	h, err := app.NewServerHandler(context.Background(), cfg, db, fastArgon, newTestLogger(logs))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { checkAuditLogs(t, logs) })
	return &client{t: t, h: h}, logs
}

func items(r response) []map[string]any {
	raw, _ := r.body["items"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		out = append(out, it.(map[string]any))
	}
	return out
}

func TestModelGatewayProvidersAndAccounts(t *testing.T) {
	c, logs := newGatewayClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	const (
		inferenceKey  = "cpa-INFERENCE-SECRET-1111"
		managementKey = "cpa-MANAGEMENT-SECRET-2222"
		upstreamKey   = "sk-ant-UPSTREAM-SECRET-3333"
		rotatedKey    = "sk-ant-ROTATED-SECRET-4444"
	)
	native := map[string]any{"plugin_key": "opengent", "name": "Anthropic 主账号", "upstream_provider": "anthropic"}

	// 权限：成员与审计员 403（包括 p2 的项目管理员），其他租户的成员 404。
	for _, tok := range []string{w.memberA, w.auditorA} {
		expect(t, c.do(http.MethodPost, "/model-gateway/providers", native, bearer(tok), h), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, c.do(http.MethodGet, "/model-gateway/providers", nil, bearer(tok), h), http.StatusForbidden, "PERMISSION_DENIED")
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")

	r := c.do(http.MethodPost, "/model-gateway/providers", native, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeID := r.str("id")
	if r.str("provider_kind") != "native" || !ids.Valid(ids.ModelGatewayProvider, nativeID) {
		t.Fatalf("native provider: %v", r.body)
	}
	// 同一类型可以有多条；名称唯一。
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", native, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	second := map[string]any{"plugin_key": "opengent", "name": "Anthropic 备用", "upstream_provider": "anthropic"}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", second, bearer(w.adminA), h), http.StatusCreated, "")
	// 字段组合校验。
	for _, bad := range []map[string]any{
		{"plugin_key": "opengent", "name": "x1"},
		{"plugin_key": "opengent", "name": "x2", "upstream_provider": "anthropic", "inference_api_key": "k"},
		{"plugin_key": "cliproxyapi", "name": "x3", "inference_base_url": "https://cpa.example.com"},
		{"plugin_key": "cliproxyapi", "name": "x5", "inference_base_url": "https://cpa.example.com", "inference_api_key": "k", "management_api_key": "m"},
	} {
		expect(t, c.do(http.MethodPost, "/model-gateway/providers", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	// 云元数据地址是红线：ADDRESS_NOT_ALLOWED（带字段）。
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "cliproxyapi", "name": "x4", "inference_base_url": "http://169.254.169.254", "inference_api_key": "k",
	}, bearer(w.adminA), h), http.StatusBadRequest, "ADDRESS_NOT_ALLOWED")

	// 外部 connector 默认不对租户启用：启用前新建连接被拒绝（插件目录）。
	ext := map[string]any{
		"plugin_key": "cliproxyapi", "name": "CLIProxy", "inference_base_url": "https://cpa.example.com/",
		"inference_api_key": inferenceKey, "management_base_url": "https://cpa.example.com/admin", "management_api_key": managementKey,
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers", ext, bearer(w.adminA), h), http.StatusConflict, "MODEL_GATEWAY_PLUGIN_DISABLED")
	enableGatewayPlugin(t, c, w.adminA, h, "cliproxyapi")
	r = c.do(http.MethodPost, "/model-gateway/providers", ext, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	extID := r.str("id")
	if r.str("inference_key_last4") != "1111" || r.str("management_key_last4") != "2222" || r.str("inference_base_url") != "https://cpa.example.com" {
		t.Fatalf("external provider: %v", r.body)
	}
	// 外部连接不能在 OpenGent 中创建账户。
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+extID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "k"}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	// 移除管理连接。
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+extID, map[string]any{"management_base_url": ""}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("management_key_last4") != "" || r.str("management_base_url") != "" || r.str("inference_key_last4") != "1111" {
		t.Fatalf("remove management: %v", r.body)
	}

	// 账户：API Key 只写不读。
	acct := map[string]any{"account_label": "研发主 Key", "auth_kind": "api_key", "api_key": upstreamKey}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts", acct, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts", acct, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	acctID := r.str("id")
	if r.str("credential_last4") != "3333" {
		t.Fatalf("account: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts", acct, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts",
		map[string]any{"account_label": "oauth", "auth_kind": "oauth_subscription", "api_key": "k"}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, map[string]any{"api_key": rotatedKey}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("credential_last4") != "4444" {
		t.Fatalf("rotate: %v", r.body)
	}
	// 账户调度限制：省略为配置默认值（limits 为空对象），0 为不限；PATCH 的 limits 整体替换，超出范围 400。
	if lim, ok := r.body["limits"].(map[string]any); !ok || len(lim) != 0 {
		t.Fatalf("default limits: %v", r.body)
	}
	for _, bad := range []map[string]any{{"max_concurrency": 1001}, {"max_rpm": 10001}, {"max_concurrency": -1}} {
		expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, map[string]any{"limits": bad}, bearer(w.adminA), h),
			http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID,
		map[string]any{"limits": map[string]any{"max_concurrency": 2, "max_rpm": 0}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if lim := r.body["limits"].(map[string]any); lim["max_concurrency"] != float64(2) || lim["max_rpm"] != float64(0) {
		t.Fatalf("set limits: %v", r.body)
	}
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, map[string]any{"status": "active"}, bearer(w.adminA), h)
	if lim := r.body["limits"].(map[string]any); lim["max_concurrency"] != float64(2) {
		t.Fatalf("a patch without limits must keep them: %v", r.body)
	}
	r = c.do(http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, map[string]any{"limits": map[string]any{"max_rpm": 30}}, bearer(w.adminA), h)
	if lim := r.body["limits"].(map[string]any); len(lim) != 1 || lim["max_rpm"] != float64(30) {
		t.Fatalf("limits are replaced as a whole: %v", r.body)
	}
	r = c.do(http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts", map[string]any{
		"account_label": "limited", "auth_kind": "api_key", "api_key": "sk-limited-0000", "limits": map[string]any{"max_concurrency": 5},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	if lim := r.body["limits"].(map[string]any); len(lim) != 1 || lim["max_concurrency"] != float64(5) {
		t.Fatalf("create with limits: %v", r.body)
	}
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+nativeID+"/accounts/"+r.str("id"), nil, bearer(w.adminA), h), http.StatusNoContent, "")
	// 账户只能经所属连接访问。
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+extID+"/accounts/"+acctID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	// 模型网关的密钥不出现在密钥接口，也不能被模型供应商引用。
	secretID := gatewayAccountSecret(t, w.tenantA, acctID)
	secrets := c.do(http.MethodGet, "/secrets", nil, bearer(w.adminA), h)
	expect(t, secrets, http.StatusOK, "")
	if strings.Contains(secrets.raw(), secretID) {
		t.Fatalf("gateway secrets must not be listed: %s", secrets.raw())
	}
	expect(t, c.do(http.MethodGet, "/secrets/"+secretID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/secrets/"+secretID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "anthropic", "name": "borrow", "secret_id": secretID, "models": []map[string]any{{"slug": "m"}},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 跨租户：另一租户的连接与账户在本租户不存在。
	rb := c.do(http.MethodPost, "/model-gateway/providers", native, bearer(w.super), tenantHeader(w.slugB))
	expect(t, rb, http.StatusCreated, "")
	idB := rb.str("id")
	for _, m := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		expect(t, c.do(m, "/model-gateway/providers/"+idB, map[string]any{"name": "x"}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	}
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+nativeID, nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+idB+"/accounts", nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	// 列表分页。
	r = c.do(http.MethodGet, "/model-gateway/providers?page_size=2", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if len(items(r)) != 2 || r.str("next_page_token") == "" {
		t.Fatalf("page 1: %v", r.body)
	}
	r2 := c.do(http.MethodGet, "/model-gateway/providers?page_size=2&page_token="+r.str("next_page_token"), nil, bearer(w.adminA), h)
	expect(t, r2, http.StatusOK, "")
	if len(items(r2)) != 1 || r2.body["next_page_token"] != nil {
		t.Fatalf("page 2: %v", r2.body)
	}

	// 任何响应、审计参数与日志中都没有凭据明文。
	for _, path := range []string{"/model-gateway/providers", "/model-gateway/providers/" + extID, "/model-gateway/providers/" + nativeID + "/accounts"} {
		rr := c.do(http.MethodGet, path, nil, bearer(w.adminA), h)
		expect(t, rr, http.StatusOK, "")
		for _, k := range []string{inferenceKey, managementKey, upstreamKey, rotatedKey} {
			if strings.Contains(rr.raw(), k) {
				t.Fatalf("%s leaks a credential", path)
			}
		}
	}
	for _, k := range []string{"INFERENCE-SECRET", "MANAGEMENT-SECRET", "UPSTREAM-SECRET", "ROTATED-SECRET"} {
		if n := auditParamsContaining(t, k); n != 0 {
			t.Fatalf("audit params contain %s (%d rows)", k, n)
		}
		if strings.Contains(logs.String(), k) {
			t.Fatalf("logs contain %s", k)
		}
	}
	for action, id := range map[string]string{
		"createModelGatewayProvider": extID, "updateModelGatewayProvider": extID, "createModelGatewayAccount": acctID,
		"updateModelGatewayAccount": acctID,
	} {
		// 账户被修改了多次（轮换、限额）：每次一条。
		if want := map[bool]int{true: 4, false: 1}[action == "updateModelGatewayAccount"]; auditCount(t, action, id, "success") != want {
			t.Fatalf("%s must be audited", action)
		}
	}

	// 删除连接同时删除账户与凭据。
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+nativeID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/model-gateway/providers/"+nativeID+"/accounts/"+acctID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	if gatewaySecretCount(t, w.tenantA, secretID) != 0 {
		t.Fatal("the account secret must be deleted with the provider")
	}
	if auditCount(t, "deleteModelGatewayProvider", nativeID, "success") != 1 {
		t.Fatal("delete must be audited")
	}
}

func TestModelRouteGroupRevisions(t *testing.T) {
	c, _ := newGatewayClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	mk := func(name string) string {
		r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{"plugin_key": "opengent", "name": name, "upstream_provider": "anthropic"}, bearer(w.adminA), h)
		expect(t, r, http.StatusCreated, "")
		id := r.str("id")
		expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+id+"/models", map[string]any{
			"backend_model": "claude-sonnet-5", "model_slug": "claude-sonnet", "protocols": []string{"anthropic", "chat"},
		}, bearer(w.adminA), h), http.StatusCreated, "")
		return id
	}
	pA, pB := mk("primary"), mk("secondary")
	// 目录条目：同一 (后端模型, 后端路由) 只能有一条；自有供应商不能用后端路由。
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pA+"/models", map[string]any{
		"backend_model": "claude-sonnet-5", "model_slug": "x", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pA+"/models", map[string]any{
		"backend_model": "m2", "backend_route_ref": "g", "model_slug": "x", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	cat := c.do(http.MethodGet, "/model-gateway/providers/"+pA+"/models", nil, bearer(w.adminA), h)
	expect(t, cat, http.StatusOK, "")
	entryA := items(cat)[0]["id"].(string)

	member := func(p string) map[string]any {
		return map[string]any{"provider_id": p, "backend_model": "claude-sonnet-5", "protocol": "anthropic"}
	}
	body := map[string]any{"name": "Claude", "model_slug": "claude-sonnet", "members": []any{member(pA), member(pB)}}
	expect(t, c.do(http.MethodPost, "/model-route-groups", body, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/model-route-groups", body, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	// 成员必须引用目录中的模型与支持的协议。
	bad := map[string]any{"name": "bad", "model_slug": "bad", "members": []any{map[string]any{"provider_id": pA, "backend_model": "nope", "protocol": "anthropic"}}}
	expect(t, c.do(http.MethodPost, "/model-route-groups", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = map[string]any{"name": "bad", "model_slug": "bad", "members": []any{map[string]any{"provider_id": pA, "backend_model": "claude-sonnet-5", "protocol": "responses"}}}
	expect(t, c.do(http.MethodPost, "/model-route-groups", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	r := c.do(http.MethodPost, "/model-route-groups", body, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	gid := r.str("id")
	if r.str("status") != "draft" || r.body["draft_version"].(float64) != 1 || len(r.body["members"].([]any)) != 2 {
		t.Fatalf("create group: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-route-groups", body, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")

	// 发布：预期版本不符 409；成功生成版本 1。
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 7}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 1}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	group, rev := r.body["route_group"].(map[string]any), r.body["revision"].(map[string]any)
	rev1 := rev["id"].(string)
	if group["status"] != "published" || group["published_revision_id"] != rev1 || rev["revision_no"].(float64) != 1 ||
		len(rev["members"].([]any)) != 2 || group["draft_version"].(float64) != 2 {
		t.Fatalf("publish: %v", r.body)
	}
	// 同一预期版本再次发布（并发发布的后到者）409。
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")

	// 修改草稿不影响已发布版本。
	r = c.do(http.MethodPatch, "/model-route-groups/"+gid, map[string]any{"expected_version": 2, "members": []any{member(pB)}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["draft_version"].(float64) != 3 || r.str("published_revision_id") != rev1 || len(r.body["members"].([]any)) != 1 {
		t.Fatalf("edit draft: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+gid, map[string]any{"expected_version": 2, "name": "x"}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	r = c.do(http.MethodGet, "/model-route-groups/"+gid+"/revisions/"+rev1, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if ms := r.body["members"].([]any); len(ms) != 2 || ms[0].(map[string]any)["provider_id"] != pA || ms[0].(map[string]any)["plugin_key"] != "opengent" {
		t.Fatalf("revision 1 must keep its snapshot: %v", r.body)
	}
	// 被版本引用的目录条目与连接不能删除，也不能静默改指向。
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+pA+"/models/"+entryA, nil, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+pA, nil, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pA, map[string]any{"upstream_base_url": "https://other.example.com"}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")

	// 发布校验当前状态：停用的连接不能发布。
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pB, map[string]any{"status": "disabled"}, bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 3}, bearer(w.adminA), h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPatch, "/model-gateway/providers/"+pB, map[string]any{"status": "active"}, bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": 3}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	rev2 := r.body["revision"].(map[string]any)["id"].(string)
	if r.body["revision"].(map[string]any)["revision_no"].(float64) != 2 {
		t.Fatalf("second publish: %v", r.body)
	}
	// 版本列表从新到旧并分页。
	r = c.do(http.MethodGet, "/model-route-groups/"+gid+"/revisions?page_size=1", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if its := items(r); len(its) != 1 || its[0]["id"] != rev2 || r.str("next_page_token") == "" {
		t.Fatalf("revisions page 1: %v", r.body)
	}
	r = c.do(http.MethodGet, "/model-route-groups/"+gid+"/revisions?page_size=1&page_token="+r.str("next_page_token"), nil, bearer(w.adminA), h)
	if its := items(r); len(its) != 1 || its[0]["id"] != rev1 {
		t.Fatalf("revisions page 2: %v", r.body)
	}
	// pA 只在旧版本中引用：现在可以删除。
	expect(t, c.do(http.MethodDelete, "/model-gateway/providers/"+pA, nil, bearer(w.adminA), h), http.StatusNoContent, "")

	// weighted 策略：权重 1–100，发布版本记录策略与权重；不认识的策略 400。
	wm := func(p string, weight int) map[string]any { m := member(p); m["weight"] = weight; return m }
	expect(t, c.do(http.MethodPost, "/model-route-groups", map[string]any{"name": "w", "model_slug": "w", "strategy": "smart"}, bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "w", "model_slug": "w", "strategy": "weighted", "members": []any{wm(pB, 101)},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	pC := mk("tertiary")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "w", "model_slug": "w", "strategy": "weighted", "members": []any{wm(pB, 3), wm(pC, 1)},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	wid := r.str("id")
	if r.str("strategy") != "weighted" {
		t.Fatalf("weighted group: %v", r.body)
	}
	r = c.do(http.MethodPost, "/model-route-groups/"+wid+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	wrev := r.body["revision"].(map[string]any)
	if ms := wrev["members"].([]any); wrev["strategy"] != "weighted" || len(ms) != 2 ||
		ms[0].(map[string]any)["weight"] != float64(3) || ms[1].(map[string]any)["weight"] != float64(1) {
		t.Fatalf("weighted revision: %v", wrev)
	}
	// 改回 order 需要再次发布；当前发布版本仍是 weighted。
	r = c.do(http.MethodPatch, "/model-route-groups/"+wid, map[string]any{"strategy": "order"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("strategy") != "order" {
		t.Fatalf("switch strategy: %v", r.body)
	}
	r = c.do(http.MethodGet, "/model-route-groups/"+wid+"/revisions/"+wrev["id"].(string), nil, bearer(w.adminA), h)
	if r.str("strategy") != "weighted" {
		t.Fatalf("the published revision keeps its strategy: %v", r.body)
	}

	// Swapping two supplied member IDs while keeping field values at each position
	// MUST mark the published route group draft dirty (draft_version != published_draft_version).
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "swap-clean", "model_slug": "swap-clean", "strategy": "manual",
		"members": []any{member(pB), member(pC)},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	sid := r.str("id")
	sms := r.body["members"].([]any)
	m0ID := sms[0].(map[string]any)["id"].(string)
	m1ID := sms[1].(map[string]any)["id"].(string)
	r = c.do(http.MethodPatch, "/model-route-groups/"+sid, map[string]any{
		"expected_version": 1, "manual_member_ref": m0ID, "publish": true,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	pubVer := r.body["draft_version"].(float64)
	if r.body["published_draft_version"] != pubVer {
		t.Fatalf("expected published_draft_version=%v after publish, got %v", pubVer, r.body)
	}
	// Ordinary rename with unchanged members & manual_member_ref keeps published_draft_version clean.
	r = c.do(http.MethodPatch, "/model-route-groups/"+sid, map[string]any{
		"expected_version": int(pubVer), "name": "swap-clean-renamed",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	pubVer = r.body["draft_version"].(float64)
	if r.body["published_draft_version"] != pubVer {
		t.Fatalf("rename-only must keep published_draft_version clean: %v", r.body)
	}
	// Swapping supplied IDs across positions (pB gets m1ID, pC gets m0ID) remaps manual_member_ref m0ID->m1ID -> MUST mark dirty.
	mSwap0 := member(pB)
	mSwap0["id"] = m1ID
	mSwap1 := member(pC)
	mSwap1["id"] = m0ID
	r = c.do(http.MethodPatch, "/model-route-groups/"+sid, map[string]any{
		"expected_version": int(pubVer), "members": []any{mSwap0, mSwap1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("manual_member_ref") != m1ID || r.body["published_draft_version"] == r.body["draft_version"] {
		t.Fatalf("swapped member IDs remapping manual_member_ref must mark draft dirty: %v", r.body)
	}

	// 跨租户。
	rb := c.do(http.MethodPost, "/model-route-groups", map[string]any{"name": "b", "model_slug": "b"}, bearer(w.super), tenantHeader(w.slugB))
	expect(t, rb, http.StatusCreated, "")
	for _, p := range []string{"/model-route-groups/" + rb.str("id"), "/model-route-groups/" + rb.str("id") + "/revisions"} {
		expect(t, c.do(http.MethodGet, p, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	}
	expect(t, c.do(http.MethodGet, "/model-route-groups/"+gid+"/revisions/"+rev1, nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	// 其他租户的连接不能作为成员。
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+rb.str("id"), map[string]any{"members": []any{member(pB)}}, bearer(w.super), tenantHeader(w.slugB)),
		http.StatusBadRequest, "INVALID_ARGUMENT")

	// 发布版本不可修改（应用角色没有 UPDATE 权限）。
	err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE model_route_revisions SET members_snapshot = '[]' WHERE id = $1`, rev1)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("revisions must be immutable, got %v", err)
	}

	// 已发布的路由组要先停用再删除。
	expect(t, c.do(http.MethodDelete, "/model-route-groups/"+gid, nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
	r = c.do(http.MethodPatch, "/model-route-groups/"+gid, map[string]any{"status": "disabled"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+gid+":publish", map[string]any{"expected_version": r.body["draft_version"]}, bearer(w.adminA), h),
		http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodDelete, "/model-route-groups/"+gid, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	for _, a := range []string{"createModelRouteGroup", "updateModelRouteGroup", "publishModelRouteGroup", "deleteModelRouteGroup"} {
		if auditCount(t, a, gid, "success") == 0 {
			t.Fatalf("%s must be audited", a)
		}
	}
}

// 新表开启 FORCE RLS：其他租户与无作用域读不到，跨租户写入被拒绝。
func TestModelGatewayRLS(t *testing.T) {
	c, _ := newGatewayClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{"plugin_key": "opengent", "name": "p", "upstream_provider": "openai"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	pid := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pid+"/accounts", map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-rls-0000"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+pid+"/models", map[string]any{"backend_model": "gpt", "model_slug": "gpt", "protocols": []string{"responses"}}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{"name": "g", "model_slug": "gpt", "members": []any{
		map[string]any{"provider_id": pid, "backend_model": "gpt", "protocol": "responses"},
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+r.str("id")+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")

	ctx := context.Background()
	count := func(scope store.Scope, table string) int {
		var n int
		if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()+` WHERE tenant_id = $1`, w.tenantA).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, table := range []string{"model_gateway_providers", "model_gateway_accounts", "model_catalog_entries", "model_route_groups", "model_route_members", "model_route_revisions"} {
		if count(store.Scope{TenantID: w.tenantA}, table) == 0 {
			t.Fatalf("%s: tenant A must see its rows", table)
		}
		if n := count(store.Scope{TenantID: w.tenantB}, table); n != 0 {
			t.Fatalf("%s: tenant B reads %d rows of tenant A", table, n)
		}
		if n := count(store.Scope{}, table); n != 0 {
			t.Fatalf("%s: no scope reads %d rows", table, n)
		}
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM `+pgx.Identifier{table}.Sanitize()+` WHERE tenant_id = $1`, w.tenantA)
			if err == nil && tag.RowsAffected() != 0 {
				return fmt.Errorf("deleted %d rows of another tenant", tag.RowsAffected())
			}
			return err
		})
		if err != nil {
			t.Fatalf("%s: cross-tenant delete: %v", table, err)
		}
	}
	err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, upstream_provider)
			VALUES ($1, $2, 'opengent', 'native', 'evil', 'openai')`, ids.New(ids.ModelGatewayProvider), w.tenantA)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
	}
}

// gatewayAccountSecret 返回账户引用的密钥 ID（平台作用域直接读库）。
func gatewayAccountSecret(t *testing.T, tenantID, accountID string) string {
	t.Helper()
	var id string
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT s.id FROM model_gateway_accounts a JOIN secrets s ON s.id = a.secret_id
			WHERE a.tenant_id = $1 AND a.id = $2 AND s.purpose = 'upstream_credential'`, tenantID, accountID).Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func gatewaySecretCount(t *testing.T, tenantID, secretID string) int {
	t.Helper()
	var n int
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM secrets WHERE tenant_id = $1 AND id = $2`, tenantID, secretID).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}
