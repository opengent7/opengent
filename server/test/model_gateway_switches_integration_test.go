//go:build integration

// 模型网关已确认默认做法的管理员开关（D-084 第 91、92、148、150、151、152、155 项）：每个开关的两个取值、默认值与开关出现
// 之前相同、修改写审计、非管理员 403、跨租户 404。
package test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/tenant"
)

// restoreModelGatewaySettings puts the global platform row back after the test (other tests read the defaults).
func restoreModelGatewaySettings(t *testing.T) {
	t.Helper()
	var raw []byte
	scan(t, store.Scope{Platform: true}, `SELECT model_gateway FROM platform_settings WHERE id = 'default'`, nil, &raw)
	t.Cleanup(func() {
		execSQL(t, store.Scope{Platform: true}, `UPDATE platform_settings SET model_gateway = $1 WHERE id = 'default'`, raw)
	})
}

// TestModelGatewayPlatformSettings: the platform settings default to the confirmed behaviour, only super admins
// read and change them, invalid values are refused and every change is audited (items 148, 150, 152, 155).
func TestModelGatewayPlatformSettings(t *testing.T) {
	restoreModelGatewaySettings(t)
	c := newClient(t, nil)
	w := setupWorld(t, c)
	execSQL(t, store.Scope{Platform: true}, `UPDATE platform_settings SET model_gateway = '{}' WHERE id = 'default'`)

	r := c.do(http.MethodGet, "/platform/model-gateway-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["new_tenant_allow_model_virtual_keys"] != false || r.body["personal_tokens_manage_model_keys"] != false ||
		r.body["audit_virtual_key_requests"] != false || r.str("effort_rounding") != "up" {
		t.Fatalf("defaults: %v", r.body)
	}
	for _, tok := range []string{w.adminA, w.memberA} {
		expect(t, c.do(http.MethodGet, "/platform/model-gateway-settings", nil, bearer(tok)), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"effort_rounding": "down"}, bearer(tok)),
			http.StatusForbidden, "PERMISSION_DENIED")
	}
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"effort_rounding": "inherit"}, bearer(w.super)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"effort_rounding": "down", "audit_virtual_key_requests": true}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("effort_rounding") != "down" || r.body["audit_virtual_key_requests"] != true || r.body["personal_tokens_manage_model_keys"] != false {
		t.Fatalf("patched: %v", r.body)
	}
	// omitted keys keep their values; unknown stored keys are ignored
	execSQL(t, store.Scope{Platform: true}, `UPDATE platform_settings SET model_gateway = model_gateway || '{"later_switch": 1}' WHERE id = 'default'`)
	r = c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"personal_tokens_manage_model_keys": true}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("effort_rounding") != "down" || r.body["audit_virtual_key_requests"] != true || r.body["personal_tokens_manage_model_keys"] != true {
		t.Fatalf("partial patch: %v", r.body)
	}
	if a := pluginAudits(t, "updateModelGatewaySettings", "model_gateway", ""); len(a) != 2 || !strings.Contains(a[0], `"effort_rounding": "down"`) {
		t.Fatalf("audits: %v", a)
	}
}

// TestNewTenantModelVirtualKeyDefault: new_tenant_allow_model_virtual_keys only sets the policy of tenants created
// afterwards (both values); existing tenants keep theirs (item 148).
func TestNewTenantModelVirtualKeyDefault(t *testing.T) {
	restoreModelGatewaySettings(t)
	c := newClient(t, nil)
	w := setupWorld(t, c)
	create := func() (string, map[string]any) {
		t.Helper()
		slug := uniqueSlug("vkdef")
		r := c.do(http.MethodPost, "/tenants", map[string]any{"name": slug, "slug": slug, "admin": map[string]any{"email": slug + "@example.com"}}, bearer(w.super))
		expect(t, r, http.StatusCreated, "")
		tn := r.body["tenant"].(map[string]any)
		return tn["id"].(string), tn["security_policy"].(map[string]any)
	}
	_, pol := create()
	if pol["allow_model_virtual_keys"] != false {
		t.Fatalf("default off: %v", pol)
	}
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"new_tenant_allow_model_virtual_keys": true}, bearer(w.super)), http.StatusOK, "")
	id, pol := create()
	if pol["allow_model_virtual_keys"] != true || pol["allow_direct_model_keys"] != true || pol["model_virtual_key_max_ttl_days"].(float64) != 90 {
		t.Fatalf("new tenant with the default on: %v", pol)
	}
	var raw string
	scan(t, store.Scope{Platform: true}, `SELECT security_policy::text FROM tenants WHERE id = $1`, []any{id}, &raw)
	if raw != `{"allow_model_virtual_keys": true}` {
		t.Fatalf("only the one key is written: %s", raw)
	}
	if a := pluginAudits(t, "createTenant", id, id); len(a) != 1 || !strings.Contains(a[0], `"allow_model_virtual_keys": true`) {
		t.Fatalf("create audit: %v", a)
	}
	// existing tenants are unchanged
	r := c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["allow_model_virtual_keys"] != false {
		t.Fatalf("existing tenant: %v", r.body["security_policy"])
	}
}

// TestModelVirtualKeySwitches covers personal API tokens (item 150), who may issue (item 151: tenant policy and
// project override, both values) and the per-member limit, and the request audit (item 152, both values).
//
//nolint:gosec // 测试用的假密钥
func TestModelVirtualKeySwitches(t *testing.T) {
	restoreModelGatewaySettings(t)
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = vkMasterKey
		cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL = true, vkPublicURL
	})
	w := setupWorld(t, c)
	ctx := context.Background()
	h, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)
	setPolicy := func(token string, body map[string]any) response {
		t.Helper()
		in := map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_model_virtual_keys": true}
		for k, v := range body {
			in[k] = v
		}
		return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", in, bearer(token))
	}
	expect(t, setPolicy(w.adminA, nil), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugB+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_model_virtual_keys": true,
	}, bearer(w.super)), http.StatusOK, "")

	// --- 150：个人 API Token。默认拒绝（reason=personal_token）；开启后可以签发、轮换、吊销；关闭后又拒绝。
	pat := c.do(http.MethodPost, "/me/api-tokens", map[string]any{"name": "pat", "scopes": []string{"read", "write"}, "expires_in_days": 1}, bearer(w.memberA))
	expect(t, pat, http.StatusCreated, "")
	patToken := pat.str("token")
	r := c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1}, bearer(patToken), h)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "personal_token" {
		t.Fatalf("reason: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"personal_tokens_manage_model_keys": true}, bearer(w.super)), http.StatusOK, "")
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "name": "via-pat"}, bearer(patToken), h)
	expect(t, r, http.StatusCreated, "")
	patKey := r.str("id")
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+patKey+":rotate", nil, bearer(patToken), h), http.StatusOK, "")
	// a personal token still only reaches its own keys and its own tenants
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.pB}, bearer(patToken), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"personal_tokens_manage_model_keys": false}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+patKey+":revoke", nil, bearer(patToken), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+patKey+":revoke", nil, bearer(w.memberA), h), http.StatusOK, "")

	// --- 151：签发人范围。默认 all_members：项目成员（p1）可以签发。
	r = c.do(http.MethodGet, "/me/model-keys", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if pol := r.body["policy"].(map[string]any); pol["issuers"] != "all_members" || pol["member_limit"].(float64) != 20 {
		t.Fatalf("policy defaults: %v", pol)
	}
	r = c.do(http.MethodGet, "/projects/"+w.p1, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("model_key_issuers") != "inherit" {
		t.Fatalf("project default: %v", r.body)
	}
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "name": "m1"}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	memberKey := r.str("id")
	// 租户策略只能由租户管理员修改；非法取值 400。
	expect(t, setPolicy(w.memberA, map[string]any{"model_virtual_key_issuers": "project_admins"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, setPolicy(w.adminA, map[string]any{"model_virtual_key_issuers": "inherit"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setPolicy(w.adminA, map[string]any{"model_virtual_key_member_limit": 0}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = setPolicy(w.adminA, map[string]any{"model_virtual_key_issuers": "project_admins"})
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["model_virtual_key_issuers"] != "project_admins" {
		t.Fatalf("policy: %v", r.body["security_policy"])
	}
	// project_admins：p1 的成员不能签发或轮换，p2 的项目管理员（同一成员）可以，吊销不受限制。
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "project_admins_only" {
		t.Fatalf("reason: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+memberKey+":rotate", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p2, "name": "admin-key"}, bearer(w.memberA), h), http.StatusCreated, "")
	// 服务账号不受签发人范围限制。
	r = c.do(http.MethodPost, "/service-accounts", map[string]any{"name": "bot", "role": "project_member", "project_ids": []string{w.p1}, "scopes": []string{"read", "write"}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	r = c.do(http.MethodPost, "/service-accounts/"+r.str("id")+"/keys", map[string]any{"name": "k", "expires_in_days": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "name": "robot"}, bearer(r.str("token")), h), http.StatusCreated, "")

	// 项目覆盖：p2 的项目管理员只能收紧或回到继承；租户策略为 project_admins 时放宽为 all_members 需要租户管理员。
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p2, map[string]any{"model_key_issuers": "all_members"}, bearer(w.memberA), h),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p2, map[string]any{"model_key_issuers": "project_admins"}, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"model_key_issuers": "project_admins"}, bearer(w.memberA), h),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"model_key_issuers": "everyone"}, bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.pB, map[string]any{"model_key_issuers": "all_members"}, bearer(w.adminA), h),
		http.StatusNotFound, "NOT_FOUND")
	r = c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"model_key_issuers": "all_members"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("model_key_issuers") != "all_members" {
		t.Fatalf("override: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+memberKey+":rotate", nil, bearer(w.memberA), h), http.StatusOK, "")
	// 租户策略回到 all_members、项目覆盖为 project_admins 时同样拒绝成员。
	expect(t, setPolicy(w.adminA, map[string]any{"model_virtual_key_issuers": "all_members"}), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"model_key_issuers": "project_admins"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"model_key_issuers": "inherit"}, bearer(w.adminA), h), http.StatusOK, "")
	if a := pluginAudits(t, "updateProject", w.p1, w.tenantA); len(a) < 3 || !strings.Contains(a[len(a)-1], `"model_key_issuers": "inherit"`) {
		t.Fatalf("project audits: %v", a)
	}

	// 每人上限：memberA 现在有 2 个有效 Key（m1、admin-key）。上限 2 时第三个 QUOTA_EXCEEDED（details.limit=2）；默认 20 时可以。
	r = setPolicy(w.adminA, map[string]any{"model_virtual_key_member_limit": 2})
	expect(t, r, http.StatusOK, "")
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["limit"].(float64) != 2 {
		t.Fatalf("limit: %v", r.body)
	}
	expect(t, setPolicy(w.adminA, map[string]any{"model_virtual_key_member_limit": 20}), http.StatusOK, "")
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "name": "third"}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	token := r.str("token")
	keyID := r.str("id")
	// the policy change is audited with both values
	if a := pluginAudits(t, "setTenantSecurityPolicy", w.tenantA, w.tenantA); !strings.Contains(a[len(a)-1], `"model_virtual_key_member_limit": 20`) ||
		!strings.Contains(a[len(a)-1], `"model_virtual_key_issuers": "all_members"`) {
		t.Fatalf("policy audits: %v", a)
	}

	// --- 152：推理请求审计。默认不写；开启后每次认证成功写一条（不含令牌与哈希）；关闭后不再写。
	keys := service.NewModelVirtualKeyAuthService(db, clock.Real{}, slog.New(slog.DiscardHandler)).WithAudit(audit.NewRecorder(clock.Real{}))
	authOnce := func() {
		t.Helper()
		if _, err := keys.AuthenticateVirtualKey(ctx, token); err != nil {
			t.Fatalf("authenticate: %v", err)
		}
	}
	authOnce()
	if a := pluginAudits(t, "modelVirtualKeyRequest", keyID, w.tenantA); len(a) != 0 {
		t.Fatalf("audited while off: %v", a)
	}
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"audit_virtual_key_requests": true}, bearer(w.super)), http.StatusOK, "")
	authOnce()
	authOnce()
	a := pluginAudits(t, "modelVirtualKeyRequest", keyID, w.tenantA)
	secret := strings.Split(token, ".")[2]
	if len(a) != 2 || !strings.Contains(a[0], `"project_id": "`+w.p1+`"`) || strings.Contains(a[0], secret) ||
		strings.Contains(a[0], auth.HashToken(token)) {
		t.Fatalf("request audits: %v", a)
	}
	var actor string
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT actor_type || ':' || actor_id FROM audit_logs WHERE action = 'modelVirtualKeyRequest' AND resource_id = $1 LIMIT 1`,
		[]any{keyID}, &actor)
	if actor != "user:"+mustUserID(t, c, w.memberA) {
		t.Fatalf("actor %q", actor)
	}
	// a denied key is not audited as a request
	if _, err := keys.AuthenticateVirtualKey(ctx, "ogvk."+keyID+".AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"); err != gateway.ErrVirtualKeyDenied {
		t.Fatalf("wrong secret: %v", err)
	}
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"audit_virtual_key_requests": false}, bearer(w.super)), http.StatusOK, "")
	authOnce()
	if a := pluginAudits(t, "modelVirtualKeyRequest", keyID, w.tenantA); len(a) != 2 {
		t.Fatalf("audits after turning it off: %v", a)
	}
}

// TestModelGatewayPluginTenantDefault: the per-plugin default for tenants that never configured it (item 91):
// super admin only, both values, a tenant's own setting wins, platform deny still wins, audited.
func TestModelGatewayPluginTenantDefault(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = vkMasterKey })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	cpa := domain.GatewayPluginIDs["cliproxyapi"]
	t.Cleanup(func() {
		execSQL(t, store.Scope{Platform: true}, `UPDATE model_gateway_plugins SET tenant_default_status = 'disabled', platform_status = 'allowed' WHERE id = $1`, cpa)
	})
	r := c.do(http.MethodGet, "/platform/model-gateway/plugins", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if p := pluginItem(t, r, "cliproxyapi"); p["tenant_default_status"] != "disabled" || p["integrity"] != "verified" ||
		p["tenants_using_default"].(float64) < 2 {
		t.Fatalf("platform view: %v", p)
	}
	if p := pluginItem(t, r, "opengent"); p["tenant_default_status"] != "enabled" {
		t.Fatalf("native default: %v", p)
	}
	set := func(token, status string) response {
		return c.do(http.MethodPost, "/platform/model-gateway/plugins/"+cpa+":set-tenant-default", map[string]any{"tenant_default_status": status}, bearer(token))
	}
	expect(t, set(w.adminA, "enabled"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, set(w.super, "maybe"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/platform/model-gateway/plugins/mgp_00000000000000000000000099:set-tenant-default",
		map[string]any{"tenant_default_status": "enabled"}, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")
	createConn := func(token string, hdr opt) response {
		return c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
			"plugin_key": "cliproxyapi", "name": "cpa-" + uniqueSlug("c"), "inference_base_url": "https://cpa.example.com",
			"inference_api_key": "sk-cpa-test-0001",
		}, bearer(token), hdr)
	}
	// default disabled: tenant A can't create a connection
	expect(t, createConn(w.adminA, h), http.StatusConflict, "MODEL_GATEWAY_PLUGIN_DISABLED")
	// tenant B explicitly disables it before the default changes
	expect(t, c.do(http.MethodPost, "/model-gateway/plugins/"+cpa+":disable", nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusOK, "")

	r = set(w.super, "enabled")
	expect(t, r, http.StatusOK, "")
	if r.str("tenant_default_status") != "enabled" {
		t.Fatalf("set: %v", r.body)
	}
	r = c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if p := pluginItem(t, r, "cliproxyapi"); p["status"] != "enabled" || p["status_source"] != "default" || p["default_status"] != "enabled" ||
		p["available"] != true {
		t.Fatalf("tenant A with the default enabled: %v", p)
	}
	expect(t, createConn(w.adminA, h), http.StatusCreated, "")
	r = c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.super), tenantHeader(w.slugB))
	expect(t, r, http.StatusOK, "")
	if p := pluginItem(t, r, "cliproxyapi"); p["status"] != "disabled" || p["status_source"] != "tenant" {
		t.Fatalf("tenant B's own setting wins: %v", p)
	}
	// platform deny still wins over the default
	expect(t, c.do(http.MethodPost, "/platform/model-gateway/plugins/"+cpa+":deny", nil, bearer(w.super)), http.StatusOK, "")
	r = c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.adminA), h)
	if p := pluginItem(t, r, "cliproxyapi"); p["available"] != false || p["unavailable_reason"] != "platform_denied" {
		t.Fatalf("denied: %v", p)
	}
	expect(t, c.do(http.MethodPost, "/platform/model-gateway/plugins/"+cpa+":allow", nil, bearer(w.super)), http.StatusOK, "")
	// back to disabled: tenants without a setting lose it (connections kept)
	expect(t, set(w.super, "disabled"), http.StatusOK, "")
	r = c.do(http.MethodGet, "/model-gateway/plugins", nil, bearer(w.adminA), h)
	if p := pluginItem(t, r, "cliproxyapi"); p["status"] != "disabled" || p["status_source"] != "default" || p["connection_count"].(float64) != 1 {
		t.Fatalf("default back to disabled: %v", p)
	}
	if a := pluginAudits(t, "setModelGatewayPluginTenantDefault", cpa, ""); len(a) != 2 || !strings.Contains(a[0], `"changed": true`) ||
		!strings.Contains(a[0], `"previous": "disabled"`) {
		t.Fatalf("audits: %v", a)
	}
}

// TestModelGatewayPluginDigestMismatchDisables: with model_gateway.plugin_digest_mismatch=disable_plugin a plugin
// whose digest did not match is shown as digest_mismatch, can't be enabled or get connections, and its route
// members are skipped (403 plugin_disabled); without failures (the default fail policy's only running state)
// everything works (item 92).
func TestModelGatewayPluginDigestMismatchDisables(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = vkMasterKey })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := tenant.With(auth.WithIdentity(context.Background(), auth.Identity{UserID: mustUserID(t, c, w.adminA)}),
		tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})
	entries, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	for i := range entries {
		if entries[i].Manifest.PluginKey == "opengent" {
			entries[i].Integrity, entries[i].BuiltDigest = catalog.IntegrityDigestMismatch, "sha256:built"
		}
	}
	rec := audit.NewRecorder(clock.Real{})
	plugins := service.NewModelGatewayPluginService(db, rec, entries)
	list, err := plugins.ListTenantPlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.Entry.Manifest.PluginKey == "opengent" && (p.Available || p.Reason != domain.GatewayPluginReasonDigestMismatch) {
			t.Fatalf("mismatched native plugin: %+v", p)
		}
	}
	if _, err := plugins.EnableTenantPlugin(ctx, domain.GatewayPluginIDs["opengent"]); errs.From(err).Code != errs.CodeModelGatewayPluginNotAllowed {
		t.Fatalf("enable: %v", err)
	}
	gw := service.NewModelGatewayService(db, rec, nil)
	native := service.GatewayProviderInput{PluginKey: "opengent", UpstreamProvider: "anthropic"}
	name := "native-ok"
	native.Name = &name
	if _, err := gw.CreateProvider(ctx, native); err != nil {
		t.Fatalf("create without failures: %v", err)
	}
	name2 := "native-blocked"
	native.Name = &name2
	if _, err := gw.WithPluginIntegrityFailures([]string{"opengent"}).CreateProvider(ctx, native); errs.From(err).Code != errs.CodeModelGatewayPluginNotAllowed {
		t.Fatalf("create with a mismatched plugin: %v", err)
	}

	// routing: a published route group over the native connection
	r := c.do(http.MethodGet, "/model-gateway/providers", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	providerID := r.body["items"].([]any)[0].(map[string]any)["id"].(string)
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-ant-DIGEST-TEST"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/models", map[string]any{
		"backend_model": "claude-x", "model_slug": "claude-x", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "dg", "model_slug": "claude-digest", "members": []any{map[string]any{"provider_id": providerID, "backend_model": "claude-x", "protocol": "anthropic"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+r.str("id")+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")
	creds := service.NewCredentialService(db, nil)
	caller := gateway.Upstream{TenantID: w.tenantA, ProjectID: w.p1}
	rt, err := creds.ResolveModelRoute(context.Background(), caller, "claude-digest")
	if err != nil || len(rt.Members) != 1 || len(rt.Skipped) != 0 {
		t.Fatalf("route without failures: %+v %v", rt, err)
	}
	creds.SetPluginIntegrityFailures([]string{"opengent"})
	rt, err = creds.ResolveModelRoute(context.Background(), caller, "claude-digest")
	if err != nil || len(rt.Members) != 0 || len(rt.Skipped) != 1 || rt.Skipped[0].Reason != domain.GatewayPluginReasonDigestMismatch {
		t.Fatalf("route with the plugin disabled: %+v %v", rt, err)
	}
	probe, err := creds.ModelConnectionProbe(context.Background(), w.tenantA, providerID)
	if err != nil || probe.Active {
		t.Fatalf("probe: %+v %v", probe, err)
	}
}

// TestModelGatewayEffortRounding: Codex's medium on glm-5.3-flash goes high by default, low with the platform
// set to down, high again with the connection overriding up (item 155). Connection override: tenant admin only,
// other tenants 404, invalid values 400, audited.
//
//nolint:gosec // 测试用的假密钥
func TestModelGatewayEffortRounding(t *testing.T) {
	restoreModelGatewaySettings(t)
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = vkMasterKey
		cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL = true, vkPublicURL
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 16)
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seen <- string(raw)
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write(fixture)
	}))
	defer upstream.Close()
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_model_virtual_keys": true,
	}, bearer(w.adminA)), http.StatusOK, "")
	r := c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "zai", "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerID := r.str("id")
	if r.str("effort_rounding") != "inherit" {
		t.Fatalf("connection default: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-zai-EFFORT"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+providerID+"/models", map[string]any{
		"backend_model": "glm-5.3-flash", "model_slug": "glm-5.3-flash", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "glm", "model_slug": "glm-flash", "members": []any{map[string]any{"provider_id": providerID, "backend_model": "glm-5.3-flash", "protocol": "anthropic"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+r.str("id")+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")
	execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
		w.tenantA, upstream.URL, providerID)
	r = c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	token := r.str("token")

	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	gcfg := &config.Gateway{
		Tunnel: config.Tunnel{ServerName: "localhost", NodeCertTTL: time.Hour}, Secrets: config.Secrets{MasterKey: vkMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 1, AffinityTTL: time.Hour, PublicURL: vkPublicURL,
		},
	}
	proxy, err := app.NewCredentialProxy(gcfg, db, ca, clock.Real{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	entryHandler, err := app.NewModelKeyEntry(gcfg.ModelGateway, proxy, db, clock.Real{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	entry := httptest.NewServer(entryHandler)
	defer entry.Close()
	effortSent := func() string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, entry.URL+"/m/responses/v1/responses",
			strings.NewReader(`{"model":"glm-flash","input":"hi","stream":true,"reasoning":{"effort":"medium"}}`))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		select {
		case body := <-seen:
			for _, e := range []string{"low", "medium", "high"} {
				if strings.Contains(body, `"output_config":{"effort":"`+e+`"}`) {
					return e
				}
			}
			t.Fatalf("no effort in %s", body)
		case <-time.After(5 * time.Second):
			t.Fatal("upstream not called")
		}
		return ""
	}
	if e := effortSent(); e != "high" {
		t.Fatalf("default: %s", e)
	}
	expect(t, c.do(http.MethodPatch, "/platform/model-gateway-settings", map[string]any{"effort_rounding": "down"}, bearer(w.super)), http.StatusOK, "")
	if e := effortSent(); e != "low" {
		t.Fatalf("platform down: %s", e)
	}
	// connection override
	// the test upstream is plain http on loopback, which an update would revalidate: point the connection at a
	// valid address while it is patched
	patch := func(token string, hdr opt, v string) response {
		t.Helper()
		execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_gateway_providers SET upstream_base_url = 'https://upstream.example.com' WHERE tenant_id = $1 AND id = $2`,
			w.tenantA, providerID)
		defer execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
			w.tenantA, upstream.URL, providerID)
		return c.do(http.MethodPatch, "/model-gateway/providers/"+providerID, map[string]any{"effort_rounding": v}, bearer(token), hdr)
	}
	expect(t, patch(w.memberA, h, "up"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, patch(w.super, tenantHeader(w.slugB), "up"), http.StatusNotFound, "NOT_FOUND")
	expect(t, patch(w.adminA, h, "sideways"), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = patch(w.adminA, h, "up")
	expect(t, r, http.StatusOK, "")
	if r.str("effort_rounding") != "up" {
		t.Fatalf("override: %v", r.body)
	}
	if e := effortSent(); e != "high" {
		t.Fatalf("connection up over platform down: %s", e)
	}
	expect(t, patch(w.adminA, h, "inherit"), http.StatusOK, "")
	if e := effortSent(); e != "low" {
		t.Fatalf("inherit again: %s", e)
	}
	if a := pluginAudits(t, "updateModelGatewayProvider", providerID, w.tenantA); len(a) < 2 || !strings.Contains(a[len(a)-2], `"effort_rounding": "up"`) {
		t.Fatalf("audits: %v", a)
	}
}
