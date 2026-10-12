//go:build integration

// 租户 OIDC 的端到端集成测试（M1a 任务 A6）：真实的 Dex 身份提供方（mockCallback 连接器，
// 身份 kilgore@kilgore.trout、组 authors），走完授权码 + PKCE 登录、组到角色映射与失败路径。
package test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	ssoPublicURL    = "http://opengent.test"
	dexClientSecret = "opengent-dex-secret-value"
	dexEmail        = "kilgore@kilgore.trout"
)

// startDex 启动 Dex，issuer 固定为 http://127.0.0.1:<端口>/dex，并登记各 slug 的回调地址。
func startDex(t *testing.T, slugs ...string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()
	issuer := "http://127.0.0.1:" + port + "/dex"
	var redirects []string
	for _, s := range slugs {
		redirects = append(redirects, fmt.Sprintf("'%s/api/v1/auth/oidc/%s/callback'", ssoPublicURL, s))
	}
	cfg := fmt.Sprintf(`issuer: %s
storage:
  type: memory
web:
  http: 0.0.0.0:5556
oauth2:
  skipApprovalScreen: true
connectors:
  - type: mockCallback
    id: mock
    name: Mock
staticClients:
  - id: opengent
    secret: %s
    name: OpenGent
    redirectURIs: [%s]
`, issuer, dexClientSecret, strings.Join(redirects, ", "))
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "ghcr.io/dexidp/dex:v2.41.1",
			Cmd:          []string{"dex", "serve", "/etc/dex/opengent.yaml"},
			ExposedPorts: []string{"5556/tcp"},
			Files:        []testcontainers.ContainerFile{{Reader: strings.NewReader(cfg), ContainerFilePath: "/etc/dex/opengent.yaml", FileMode: 0o644}},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.PortBindings = network.PortMap{
					network.MustParsePort("5556/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: port}},
				}
			},
			WaitingFor: wait.ForHTTP("/dex/.well-known/openid-configuration").WithPort("5556/tcp").WithStartupTimeout(90 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start dex: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	return issuer
}

// browser 模拟浏览器：平台接口经测试处理链调用，访问身份提供方时走真实网络，直到被重定向回平台为止。
type browser struct {
	t *testing.T
	c *client
}

// get 访问平台路径并返回响应（不跟随重定向）。
func (b *browser) get(pathAndQuery string) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequest(http.MethodGet, pathAndQuery, nil)
	rec := httptest.NewRecorder()
	b.c.h.ServeHTTP(rec, req)
	return rec
}

// followIdP 从身份提供方地址开始跟随重定向，返回回到平台时的 URL。
func (b *browser) followIdP(start string) *url.URL {
	b.t.Helper()
	var back *url.URL
	hc := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		if req.URL.Host == "opengent.test" {
			back = req.URL
			return http.ErrUseLastResponse
		}
		return nil
	}}
	resp, err := hc.Get(start) //nolint:noctx // 测试
	if err != nil {
		b.t.Fatalf("follow idp: %v", err)
	}
	_ = resp.Body.Close()
	if back == nil {
		b.t.Fatalf("idp did not redirect back (status %d at %s)", resp.StatusCode, resp.Request.URL)
	}
	return back
}

// login 走完整个 SSO 登录，返回回调响应。
func (b *browser) login(slug, returnTo string) *httptest.ResponseRecorder {
	b.t.Helper()
	auth := b.get("/api/v1/auth/oidc/" + slug + "/authorize?return_to=" + url.QueryEscape(returnTo))
	if auth.Code != http.StatusFound {
		b.t.Fatalf("authorize: %d %s", auth.Code, auth.Body.String())
	}
	loc := auth.Header().Get("Location")
	if strings.HasPrefix(loc, ssoPublicURL) {
		b.t.Fatalf("authorize redirected to an error page: %s", loc)
	}
	if u, _ := url.Parse(loc); u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("nonce") == "" {
		b.t.Fatalf("authorize URL must use PKCE S256 and a nonce: %s", loc)
	}
	back := b.followIdP(loc)
	return b.get(back.RequestURI())
}

func ssoClient(t *testing.T) *client {
	return newClient(t, func(cfg *config.Server) {
		cfg.HTTP.PublicURL = ssoPublicURL
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
}

func putSSO(t *testing.T, c *client, token, slug, issuer string, mappings []map[string]any, defaultRole string) response {
	t.Helper()
	return c.do(http.MethodPut, "/tenants/"+slug+"/sso", map[string]any{
		"issuer": issuer, "client_id": "opengent", "client_secret": dexClientSecret,
		"role_mappings": mappings, "default_role": defaultRole, "enabled": true,
	}, bearer(token))
}

func TestSSOConfiguration(t *testing.T) {
	c := ssoClient(t)
	w := setupWorld(t, c)
	path := "/tenants/" + w.slugA + "/sso"
	expect(t, c.do(http.MethodGet, path, nil, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")

	body := map[string]any{"issuer": "https://login.acme.example", "client_id": "opengent", "role_mappings": []any{}, "enabled": true}
	expect(t, c.do(http.MethodPut, path, body, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT") // 首次必须提供 secret
	body["client_secret"] = "super-secret-1234"
	expect(t, c.do(http.MethodPut, path, body, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, path, body, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")
	bad := map[string]any{"issuer": "http://login.acme.example", "client_id": "x", "client_secret": "y", "role_mappings": []any{}, "enabled": true}
	expect(t, c.do(http.MethodPut, path, bad, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")

	r := c.do(http.MethodPut, path, body, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.str("client_secret_last4") != "1234" || r.body["client_secret"] != nil || r.str("callback_url") != ssoPublicURL+"/api/v1/auth/oidc/"+w.slugA+"/callback" {
		t.Fatalf("sso config: %v", r.body)
	}
	// 省略 secret 表示沿用。
	delete(body, "client_secret")
	body["client_id"] = "opengent-2"
	if r = c.do(http.MethodPut, path, body, bearer(w.adminA)); r.str("client_secret_last4") != "1234" || r.str("client_id") != "opengent-2" {
		t.Fatalf("update without secret: %v", r.body)
	}
	// 数据库中不存明文。
	var raw []byte
	tx, _ := db.DB().Begin()
	_, _ = tx.Exec(`SELECT set_config('app.platform_scope', 'on', true)`)
	_ = tx.QueryRow(`SELECT client_secret_enc FROM tenant_sso_providers WHERE tenant_id = $1`, w.tenantA).Scan(&raw)
	_ = tx.Rollback()
	if len(raw) == 0 || strings.Contains(string(raw), "super-secret-1234") {
		t.Fatalf("client secret must be stored encrypted, got %d bytes", len(raw))
	}
	// 审计参数不含 secret。
	if n := auditCount(t, "putTenantSSO", w.tenantA, "success"); n != 2 {
		t.Fatalf("putTenantSSO audits: %d", n)
	}
	// Issuer 不可达：测试结果为失败，但接口本身成功。
	test := c.do(http.MethodPost, path+":test", nil, bearer(w.adminA))
	expect(t, test, http.StatusOK, "")
	if test.body["ok"] != false || test.str("error") == "" {
		t.Fatalf("test of unreachable issuer: %v", test.body)
	}
}

func TestSSOLoginEndToEnd(t *testing.T) {
	c := ssoClient(t)
	w := setupWorld(t, c)
	issuer := startDex(t, w.slugA, w.slugB)
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, []map[string]any{{"group": "authors", "role": "member"}}, ""), http.StatusOK, "")
	if r := c.do(http.MethodPost, "/tenants/"+w.slugA+"/sso:test", nil, bearer(w.adminA)); r.body["ok"] != true {
		t.Fatalf("sso test against dex: %v", r.body)
	}
	b := &browser{t: t, c: c}

	// 首次登录：创建账号，按组 authors 映射为 member，跳回 return_to 并下发 Refresh Token Cookie。
	cb := b.login(w.slugA, "/projects?view=mine")
	if cb.Code != http.StatusFound || cb.Header().Get("Location") != ssoPublicURL+"/projects?view=mine" {
		t.Fatalf("callback: %d %v", cb.Code, cb.Header())
	}
	refresh := (&http.Response{Header: cb.Header()}).Cookies()
	if len(refresh) != 1 || refresh[0].Name != "__Host-og_refresh" {
		t.Fatalf("callback must set the refresh cookie: %v", cb.Header())
	}
	tok := c.do(http.MethodPost, "/auth/refresh", nil, cookie(refresh[0].Value))
	expect(t, tok, http.StatusOK, "")
	me := c.do(http.MethodGet, "/me", nil, bearer(tok.str("access_token")))
	if me.body["user"].(map[string]any)["email"] != dexEmail {
		t.Fatalf("me: %v", me.body)
	}
	roles := map[string]string{}
	for _, it := range me.body["tenants"].([]any) {
		m := it.(map[string]any)
		roles[m["slug"].(string)] = m["role"].(string)
	}
	if roles[w.slugA] != "member" {
		t.Fatalf("mapped role: %v", roles)
	}
	// SSO 账号没有本地密码。
	expect(t, c.login(dexEmail, "anything-at-all"), http.StatusUnauthorized, "INVALID_CREDENTIALS")

	// 映射改为 tenant_admin：再次登录时同步角色（身份提供方为准）。
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, []map[string]any{{"group": "authors", "role": "tenant_admin"}}, ""), http.StatusOK, "")
	again := (&http.Response{Header: b.login(w.slugA, "/").Header()}).Cookies()
	if len(again) != 1 {
		t.Fatal("second sso login must set the refresh cookie")
	}
	me = c.do(http.MethodGet, "/me", nil, bearer(c.do(http.MethodPost, "/auth/refresh", nil, cookie(again[0].Value)).str("access_token")))
	for _, it := range me.body["tenants"].([]any) {
		if m := it.(map[string]any); m["slug"] == w.slugA && m["role"] != "tenant_admin" {
			t.Fatalf("role was not synced: %v", m)
		}
	}

	// 没有匹配的映射且没有默认角色：拒绝登录。
	expect(t, putSSO(t, c, w.adminA, w.slugB, issuer, nil, ""), http.StatusNotFound, "NOT_FOUND") // adminA 不是租户 B 的成员
	superCfg := putSSO(t, c, w.super, w.slugB, issuer, []map[string]any{{"group": "editors", "role": "member"}}, "")
	expect(t, superCfg, http.StatusOK, "")
	denied := b.login(w.slugB, "/")
	if denied.Header().Get("Location") != ssoPublicURL+"/login?sso_error=no_role" {
		t.Fatalf("no matching role: %v", denied.Header())
	}
	if n := auditCount(t, "oidcLogin", w.tenantB, "failure"); n != 1 {
		t.Fatalf("failed sso audits: %d", n)
	}
}

func TestSSOLoginFailures(t *testing.T) {
	c := ssoClient(t)
	w := setupWorld(t, c)
	issuer := startDex(t, w.slugA)
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")
	b := &browser{t: t, c: c}

	// 未配置 SSO 的租户与不存在的租户：同样的提示，不区分。
	for _, slug := range []string{w.slugB, "no-such-tenant"} {
		r := b.get("/api/v1/auth/oidc/" + slug + "/authorize")
		if r.Code != http.StatusFound || r.Header().Get("Location") != ssoPublicURL+"/login?sso_error=not_configured" {
			t.Fatalf("%s: %d %v", slug, r.Code, r.Header())
		}
	}

	// 开放重定向：外部 return_to 一律改为 /。
	auth := b.get("/api/v1/auth/oidc/" + w.slugA + "/authorize?return_to=" + url.QueryEscape("//evil.example/x"))
	back := b.followIdP(auth.Header().Get("Location"))
	cb := b.get(back.RequestURI())
	if cb.Header().Get("Location") != ssoPublicURL+"/" {
		t.Fatalf("external return_to must be dropped: %v", cb.Header())
	}

	// state 只能使用一次：重放回调被拒绝。
	replay := b.get(back.RequestURI())
	if replay.Header().Get("Location") != ssoPublicURL+"/login?sso_error=invalid_state" {
		t.Fatalf("replayed callback: %v", replay.Header())
	}
	// 伪造的 state。
	forged := b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?code=x&state=forged")
	if forged.Header().Get("Location") != ssoPublicURL+"/login?sso_error=invalid_state" {
		t.Fatalf("forged state: %v", forged.Header())
	}
	// 身份提供方返回错误。
	idpErr := b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?error=access_denied")
	if idpErr.Header().Get("Location") != ssoPublicURL+"/login?sso_error=idp_denied" {
		t.Fatalf("idp error: %v", idpErr.Header())
	}

	// 成员关系被停用后不能经 SSO 重新进入。
	uid := mustUserIDByEmail(t, dexEmail)
	expect(t, c.do(http.MethodDelete, "/tenants/"+w.slugA+"/members/"+uid, nil, bearer(w.adminA)), http.StatusNoContent, "")
	if r := b.login(w.slugA, "/"); r.Header().Get("Location") != ssoPublicURL+"/login?sso_error=membership_disabled" {
		t.Fatalf("disabled membership: %v", r.Header())
	}
}

func TestSSORoleSyncDoesNotResurrectDisabledMembership(t *testing.T) {
	c := ssoClient(t)
	w := setupWorld(t, c)
	issuer := startDex(t, w.slugA)
	b := &browser{t: t, c: c}

	// 首次 SSO 登录创建 tenant_admin 成员，随后把 IdP 映射改为普通成员。
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, []map[string]any{{"group": "authors", "role": "tenant_admin"}}, ""), http.StatusOK, "")
	if r := b.login(w.slugA, "/"); r.Code != http.StatusFound {
		t.Fatalf("initial sso login: %d %s", r.Code, r.Body.String())
	}
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, []map[string]any{{"group": "authors", "role": "member"}}, ""), http.StatusOK, "")
	uid := mustUserIDByEmail(t, dexEmail)
	ctx := context.Background()
	var role, membershipStatus string
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: w.tenantA, UserID: uid})
		if err != nil {
			return err
		}
		role, membershipStatus = m.Role, m.Status
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if role != "tenant_admin" || membershipStatus != "active" {
		t.Fatalf("unexpected initial membership: role=%s status=%s", role, membershipStatus)
	}

	lockTx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback() }()
	if _, err := lockTx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := lockTx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('opengent.tenant_admins:' || $1::text))`, w.tenantA); err != nil {
		t.Fatal(err)
	}
	var lockClassID, lockObjectID int64
	if err := lockTx.QueryRowContext(ctx, `
		SELECT classid, objid FROM pg_locks
		WHERE pid = pg_backend_pid() AND locktype = 'advisory' AND granted`).Scan(&lockClassID, &lockObjectID); err != nil {
		t.Fatal(err)
	}
	waitForLockWaiters := func(want int) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var waiting int
			if err := db.DB().QueryRowContext(ctx, `
				SELECT count(*) FROM pg_locks
				WHERE locktype = 'advisory' AND NOT granted AND classid = $1 AND objid = $2`, lockClassID, lockObjectID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting >= want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected %d waiters on tenant admin lock, got %d", want, waiting)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	// 先让后台成员更新排队，再让 SSO 读取旧成员并排队等待同一把锁。
	disableDone := make(chan error, 1)
	go func() {
		tx, err := db.DB().BeginTx(ctx, nil)
		if err != nil {
			disableDone <- err
			return
		}
		defer func() { _ = tx.Rollback() }()
		if _, err = tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
			disableDone <- err
			return
		}
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('opengent.tenant_admins:' || $1::text))`, w.tenantA); err != nil {
			disableDone <- err
			return
		}
		if _, err = tx.ExecContext(ctx, `UPDATE memberships SET status = 'disabled', updated_at = now() WHERE tenant_id = $1 AND user_id = $2`, w.tenantA, uid); err != nil {
			disableDone <- err
			return
		}
		disableDone <- tx.Commit()
	}()
	waitForLockWaiters(1)

	loginDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { loginDone <- b.login(w.slugA, "/") }()
	waitForLockWaiters(2)
	if err := lockTx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-disableDone; err != nil {
		t.Fatal(err)
	}
	cb := <-loginDone
	if got := cb.Header().Get("Location"); got != ssoPublicURL+"/login?sso_error=membership_disabled" {
		t.Fatalf("SSO must observe the concurrently disabled membership, got %q", got)
	}

	var status string
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: w.tenantA, UserID: uid})
		if err != nil {
			return err
		}
		status = m.Status
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if status != "disabled" {
		t.Fatalf("membership was resurrected: %s", status)
	}
}

func mustUserIDByEmail(t *testing.T, email string) string {
	t.Helper()
	var id string
	if err := db.DB().QueryRow(`SELECT id FROM users WHERE lower(email) = lower($1)`, email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
