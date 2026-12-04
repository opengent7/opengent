//go:build integration

// 租户设置（M1b 任务 G6）：品牌、品牌素材、安全策略。
package test

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const tinyPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGNgYGD4DwABBAEAwS2OUAAAAABJRU5ErkJggg=="

func TestTenantBranding(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	base := "/tenants/" + w.slugA

	// 未设置时品牌为空、安全策略为默认值。
	r := c.do(http.MethodGet, base, nil, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	if b := r.body["branding"].(map[string]any); len(b) != 0 {
		t.Fatalf("default branding: %v", b)
	}
	if p := r.body["security_policy"].(map[string]any); p["min_sandbox_level"] != "standard" || p["allow_member_capabilities"] != true || p["instance_model_gateway"] != true {
		t.Fatalf("default security policy: %v", p)
	}

	// 上传素材：租户管理员；成员 403；其他租户 404；SVG 与类型不符 400。
	png := map[string]any{"content_type": "image/png", "data": tinyPNGBase64}
	r = c.do(http.MethodPost, base+"/brand-assets", png, bearer(w.adminA))
	expect(t, r, http.StatusCreated, "")
	assetID, assetURL := r.str("id"), r.str("url")
	if !strings.HasPrefix(assetID, "ast_") || r.body["size_bytes"] != float64(70) || len(r.str("sha256")) != 64 {
		t.Fatalf("asset: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, base+"/brand-assets", png, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, base+"/brand-assets", png, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")
	svg := base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
	expect(t, c.do(http.MethodPost, base+"/brand-assets", map[string]any{"content_type": "image/svg+xml", "data": svg}, bearer(w.adminA)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, base+"/brand-assets", map[string]any{"content_type": "image/jpeg", "data": tinyPNGBase64}, bearer(w.adminA)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	big := base64.StdEncoding.EncodeToString(make([]byte, 300<<10))
	expect(t, c.do(http.MethodPost, base+"/brand-assets", map[string]any{"content_type": "image/png", "data": big}, bearer(w.adminA)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	huge := strings.Repeat("A", 2<<20)
	expect(t, c.do(http.MethodPost, base+"/brand-assets", map[string]any{"content_type": "image/png", "data": huge}, bearer(w.adminA)),
		http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE")

	// 素材公开读取，不可变缓存，禁止嗅探。
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, assetURL, nil))
	resp := rec.Result()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") ||
		base64.StdEncoding.EncodeToString(body) != tinyPNGBase64 {
		t.Fatalf("public asset: %d %v", resp.StatusCode, resp.Header)
	}
	expect(t, c.do(http.MethodGet, "/brand-assets/ast_missing", nil), http.StatusNotFound, "NOT_FOUND")

	// 设置品牌：租户管理员；主色规范为小写；只能引用本租户的素材。
	r = c.do(http.MethodPut, base+"/branding", map[string]any{
		"display_name": " Acme Dev ", "primary_color": "#4F46E5", "logo_light_asset_id": assetID,
	}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if b := r.body["branding"].(map[string]any); b["display_name"] != "Acme Dev" || b["primary_color"] != "#4f46e5" || b["logo_light_asset_id"] != assetID {
		t.Fatalf("branding: %v", b)
	}
	expect(t, c.do(http.MethodPut, base+"/branding", map[string]any{"primary_color": "red"}, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, base+"/branding", map[string]any{}, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugB+"/branding", map[string]any{}, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugB+"/branding", map[string]any{"logo_dark_asset_id": assetID}, bearer(w.super)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	if auditCount(t, "setTenantBranding", w.tenantA, "success") != 1 || auditCount(t, "createTenantBrandAsset", assetID, "success") != 1 {
		t.Fatal("branding writes must be audited")
	}
}

func TestTenantSecurityPolicy(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	base := "/tenants/" + w.slugA + "/security-policy"

	r := c.do(http.MethodPut, base, map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": false}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if p := r.body["security_policy"].(map[string]any); p["allow_member_capabilities"] != false {
		t.Fatalf("policy: %v", p)
	}
	// 默认规格都是 standard（允许 Docker），提高最低等级被拒绝并列出这些规格。
	r = c.do(http.MethodPut, base, map[string]any{"min_sandbox_level": "gvisor", "allow_member_capabilities": true}, bearer(w.adminA))
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if cls, _ := r.body["error"].(map[string]any)["details"].(map[string]any)["instance_classes"].([]any); len(cls) != 3 {
		t.Fatalf("weaker classes: %v", r.body)
	}
	expect(t, c.do(http.MethodPut, base, map[string]any{"min_sandbox_level": "vm", "allow_member_capabilities": true}, bearer(w.adminA)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, base, map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}, bearer(w.memberA)),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugB+"/security-policy", map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}, bearer(w.adminA)),
		http.StatusNotFound, "NOT_FOUND")
	r = c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA))
	if p := r.body["security_policy"].(map[string]any); p["min_sandbox_level"] != "standard" || p["allow_member_capabilities"] != false {
		t.Fatalf("rejected change must not persist: %v", p)
	}
	if auditCount(t, "setTenantSecurityPolicy", w.tenantA, "success") != 1 || auditCount(t, "setTenantSecurityPolicy", w.tenantA, "failure") != 3 {
		t.Fatal("security policy writes must be audited")
	}
}

// 用户偏好（需求文档 §10.4）：只修改本人资料，因此没有 403 / 跨租户场景；未认证 401。
func TestUpdateMe(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)

	r := c.do(http.MethodGet, "/me", nil, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	if u := r.body["user"].(map[string]any); u["preferences_updated_at"] != nil {
		t.Fatalf("fresh user has no preference timestamp: %v", u)
	}

	r = c.do(http.MethodPatch, "/me", map[string]any{
		"locale": "en-US", "timezone": "Europe/Berlin", "preferences": map[string]any{"theme": "dark", "color_theme": "violet"},
	}, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	u := r.body["user"].(map[string]any)
	if u["locale"] != "en-US" || u["timezone"] != "Europe/Berlin" || u["preferences_updated_at"] == nil {
		t.Fatalf("updated user: %v", u)
	}
	firstAt := u["preferences_updated_at"]
	if p := u["preferences"].(map[string]any); p["theme"] != "dark" || p["color_theme"] != "violet" {
		t.Fatalf("preferences: %v", p)
	}
	if len(r.body["tenants"].([]any)) == 0 {
		t.Fatal("response must include tenants like GET /me")
	}

	// 偏好按项合并；只改姓名时不更新偏好时间；空字符串清除语言。
	r = c.do(http.MethodPatch, "/me", map[string]any{"preferences": map[string]any{"color_theme": "green"}}, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	if p := r.body["user"].(map[string]any)["preferences"].(map[string]any); p["theme"] != "dark" || p["color_theme"] != "green" {
		t.Fatalf("merged preferences: %v", p)
	}
	secondAt := r.body["user"].(map[string]any)["preferences_updated_at"]
	r = c.do(http.MethodPatch, "/me", map[string]any{"name": "Member A", "locale": ""}, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	u = r.body["user"].(map[string]any)
	if u["name"] != "Member A" || u["locale"] != nil || u["timezone"] != "Europe/Berlin" || u["preferences_updated_at"] != secondAt {
		t.Fatalf("name-only update: %v (first %v)", u, firstAt)
	}

	for _, body := range []map[string]any{
		{"preferences": map[string]any{"theme": "sepia"}},
		{"timezone": "Mars/Olympus"},
		{"name": "   "},
	} {
		expect(t, c.do(http.MethodPatch, "/me", body, bearer(w.memberA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	expect(t, c.do(http.MethodPatch, "/me", map[string]any{"name": "x"}), http.StatusUnauthorized, "UNAUTHENTICATED")
	if auditCount(t, "updateMe", mustUserID(t, c, w.memberA), "success") != 3 {
		t.Fatal("updateMe must be audited")
	}
}
