//go:build integration

package test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
)

// 国内身份提供方登录（M5 T5）：用本地假的开放平台走完飞书与钉钉的登录，绑定流程与 OIDC 相同。

// fakeOpenPlatform 模拟飞书与钉钉的接口。users 按授权码返回用户。
type fakeOpenPlatform struct {
	mu    sync.Mutex
	users map[string]map[string]string // code → {open_id, email, tenant_key, name}
	// verifiers 记录飞书令牌请求中的 PKCE verifier。
	verifiers []string
}

func (f *fakeOpenPlatform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	var body map[string]string
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/open-apis/auth/v3/app_access_token/internal":
		if body["app_secret"] != "feishu-secret" {
			reply(map[string]any{"code": 10014, "msg": "invalid"})
			return
		}
		reply(map[string]any{"code": 0})
	case "/open-apis/authen/v2/oauth/token":
		if _, ok := f.users[body["code"]]; !ok || body["client_secret"] != "feishu-secret" {
			reply(map[string]any{"code": 20003, "error": "invalid_grant"})
			return
		}
		f.verifiers = append(f.verifiers, body["code_verifier"])
		reply(map[string]any{"code": 0, "access_token": "at-" + body["code"]})
	case "/open-apis/authen/v1/user_info":
		u := f.users[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer at-")]
		reply(map[string]any{"code": 0, "data": map[string]any{
			"open_id": u["open_id"], "name": u["name"], "enterprise_email": u["email"], "tenant_key": u["tenant_key"],
		}})
	case "/v1.0/oauth2/userAccessToken":
		if _, ok := f.users[body["code"]]; !ok {
			w.WriteHeader(http.StatusBadRequest)
			reply(map[string]any{"code": "invalidCode"})
			return
		}
		reply(map[string]any{"accessToken": "at-" + body["code"], "corpId": f.users[body["code"]]["tenant_key"]})
	case "/v1.0/contact/users/me":
		u := f.users[strings.TrimPrefix(r.Header.Get("x-acs-dingtalk-access-token"), "at-")]
		reply(map[string]any{"unionId": u["open_id"], "nick": u["name"], "email": u["email"]})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func domesticSSOClient(t *testing.T) (*client, *mailpit, *fakeOpenPlatform) {
	t.Helper()
	mp := startMailpit(t)
	fake := &fakeOpenPlatform{users: map[string]map[string]string{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	c := newClient(t, func(cfg *config.Server) {
		cfg.Mode = config.ModeDevelopment
		cfg.HTTP.PublicURL = ssoPublicURL
		cfg.Mail = config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second}
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.IDP = config.IDP{
			FeishuAccountsURL: srv.URL, FeishuOpenURL: srv.URL, DingTalkLoginURL: srv.URL, DingTalkAPIURL: srv.URL,
		}
	})
	return c, mp, fake
}

// startDomesticLogin 调用 authorize，返回跳转地址中的 state。
func startDomesticLogin(t *testing.T, b *browser, slug, wantPath string) (state string, authURL *url.URL) {
	t.Helper()
	auth := b.get("/api/v1/auth/oidc/" + slug + "/authorize?return_to=" + url.QueryEscape("/projects"))
	if auth.Code != http.StatusFound {
		t.Fatalf("authorize: %d %s", auth.Code, auth.Body.String())
	}
	u, err := url.Parse(auth.Header().Get("Location"))
	if err != nil || u.Path != wantPath {
		t.Fatalf("authorize location: %v", auth.Header().Get("Location"))
	}
	if u.Query().Get("redirect_uri") != ssoPublicURL+"/api/v1/auth/oidc/"+slug+"/callback" {
		t.Fatalf("redirect_uri: %s", u)
	}
	return u.Query().Get("state"), u
}

func TestFeishuLoginEndToEnd(t *testing.T) {
	c, mp, fake := domesticSSOClient(t)
	w := setupWorld(t, c)
	b := &browser{t: t, c: c, mailbox: mp}
	path := "/tenants/" + w.slugA + "/sso"
	email := "feishu-" + w.slugA + "@example.com"
	fake.users["code-1"] = map[string]string{"open_id": "ou_" + w.slugA, "name": "飞书用户", "email": email, "tenant_key": "tk_acme"}
	fake.users["code-2"] = fake.users["code-1"]
	fake.users["code-other-org"] = map[string]string{"open_id": "ou_x", "name": "X", "email": "x-" + email, "tenant_key": "tk_other"}

	base := map[string]any{"protocol": "feishu", "client_id": "cli_a1", "client_secret": "feishu-secret", "role_mappings": []any{}, "enabled": true}
	// 国内协议没有组声明，必须设置默认角色。
	expect(t, c.do(http.MethodPut, path, base, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	wecom := map[string]any{"protocol": "wecom", "client_id": "ww_corp", "client_secret": "s", "role_mappings": []any{}, "enabled": true, "default_role": "member"}
	expect(t, c.do(http.MethodPut, path, wecom, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT") // 缺 agent_id
	unknown := map[string]any{"protocol": "okta", "client_id": "x", "client_secret": "s", "role_mappings": []any{}, "enabled": true, "default_role": "member"}
	expect(t, c.do(http.MethodPut, path, unknown, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")

	base["default_role"], base["org_id"] = "member", "tk_acme"
	r := c.do(http.MethodPut, path, base, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.str("protocol") != "feishu" || r.str("issuer") != "feishu:cli_a1" || r.str("org_id") != "tk_acme" || r.str("client_secret_last4") != "cret" {
		t.Fatalf("feishu config: %v", r.body)
	}
	if test := c.do(http.MethodPost, path+":test", nil, bearer(w.adminA)); test.body["ok"] != true {
		t.Fatalf("credential check: %v", test.body)
	}

	// 首次登录：需要邮箱验证，回调不下发 Cookie。
	state, authURL := startDomesticLogin(t, b, w.slugA, "/open-apis/authen/v1/authorize")
	if authURL.Query().Get("code_challenge_method") != "S256" || authURL.Query().Get("client_id") != "cli_a1" {
		t.Fatalf("feishu authorize: %s", authURL)
	}
	cb := b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?code=code-1&state=" + url.QueryEscape(state))
	if cb.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=verification_required" {
		t.Fatalf("first callback: %v", cb.Header())
	}
	verified := c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": mp.ssoToken(t, email)})
	expect(t, verified, http.StatusOK, "")
	if verified.str("access_token") == "" {
		t.Fatalf("verify: %v", verified.body)
	}
	// 再次登录直接成功，state 只能使用一次。
	state, _ = startDomesticLogin(t, b, w.slugA, "/open-apis/authen/v1/authorize")
	cb = b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?code=code-2&state=" + url.QueryEscape(state))
	if cb.Header().Get("Location") != ssoPublicURL+"/projects" || !strings.Contains(cb.Header().Get("Set-Cookie"), "__Host-og_refresh=") {
		t.Fatalf("second callback: %v", cb.Header())
	}
	cb = b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?code=code-2&state=" + url.QueryEscape(state))
	if !strings.HasSuffix(cb.Header().Get("Location"), "sso_error=invalid_state") {
		t.Fatalf("replayed state: %v", cb.Header())
	}
	if len(fake.verifiers) < 2 || fake.verifiers[0] == "" || fake.verifiers[0] == fake.verifiers[1] {
		t.Fatalf("each login must send its own PKCE verifier: %v", fake.verifiers)
	}
	// 其他组织的用户被拒绝；授权码无效时显示兑换失败。
	state, _ = startDomesticLogin(t, b, w.slugA, "/open-apis/authen/v1/authorize")
	cb = b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?code=code-other-org&state=" + url.QueryEscape(state))
	if !strings.HasSuffix(cb.Header().Get("Location"), "sso_error=org_mismatch") {
		t.Fatalf("other org: %v", cb.Header())
	}
	state, _ = startDomesticLogin(t, b, w.slugA, "/open-apis/authen/v1/authorize")
	cb = b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?code=nope&state=" + url.QueryEscape(state))
	if !strings.HasSuffix(cb.Header().Get("Location"), "sso_error=exchange_failed") {
		t.Fatalf("bad code: %v", cb.Header())
	}
}

func TestDingTalkLoginUsesAuthCode(t *testing.T) {
	c, mp, fake := domesticSSOClient(t)
	w := setupWorld(t, c)
	b := &browser{t: t, c: c, mailbox: mp}
	email := "ding-" + w.slugA + "@example.com"
	fake.users["ding-1"] = map[string]string{"open_id": "union_" + w.slugA, "name": "钉钉用户", "email": email, "tenant_key": "ding_corp"}
	fake.users["ding-noemail"] = map[string]string{"open_id": "union_2", "name": "无邮箱"}
	r := c.do(http.MethodPut, "/tenants/"+w.slugA+"/sso", map[string]any{
		"protocol": "dingtalk", "client_id": "dingapp", "client_secret": "ding-secret", "role_mappings": []any{},
		"enabled": true, "default_role": "member", "agent_id": "ignored",
	}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.str("issuer") != "dingtalk:dingapp" || r.body["agent_id"] != nil {
		t.Fatalf("dingtalk config: %v", r.body)
	}
	state, authURL := startDomesticLogin(t, b, w.slugA, "/oauth2/auth")
	if authURL.Query().Get("scope") != "openid corpid" {
		t.Fatalf("dingtalk authorize: %s", authURL)
	}
	// 钉钉回调参数名为 authCode。
	cb := b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?authCode=ding-1&state=" + url.QueryEscape(state))
	if cb.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=verification_required" {
		t.Fatalf("dingtalk callback: %v", cb.Header())
	}
	expect(t, c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": mp.ssoToken(t, email)}), http.StatusOK, "")

	state, _ = startDomesticLogin(t, b, w.slugA, "/oauth2/auth")
	cb = b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?authCode=ding-noemail&state=" + url.QueryEscape(state))
	if !strings.HasSuffix(cb.Header().Get("Location"), "sso_error=email_missing") {
		t.Fatalf("no email: %v", cb.Header())
	}
	if n := auditCount(t, "oidcLogin", w.tenantA, "failure"); n == 0 {
		t.Fatal("failed domestic logins must be audited")
	}
}
