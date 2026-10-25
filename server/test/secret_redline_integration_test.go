//go:build integration

// 密钥红线的端到端检查（AGENTS.md §3.6、§3.7 日志）：把带标记的明文凭据、提示词写入每一条接受凭据的写路径，走一遍主要流程
// （包括上游在错误应答中回显 Key 的失败调用），然后收集控制面与 Gateway 的全部日志（Debug 级）、API 响应，并逐表扫描整个数据库
// （超级用户连接，绕过 RLS；审计、River 任务参数、操作记录、事件、账本都在其中），断言任何标记都没有出现。
//
// 一次性签发的凭据（API Token、服务账号 Key、虚拟 Key、注册令牌、配对凭据、票据、初始密码、邮件中的令牌）也作为标记：
// 它们只能出现在签发它们的那一个响应里（与邮件正文），不能进入日志与数据库。
package test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// redline 收集标记与各个出口的内容。
type redline struct {
	t       *testing.T
	c       *client
	markers map[string]string // 标记 → 来源说明
	// responses 是除签发响应之外的全部 API 响应（状态码 + 头 + 正文）。
	responses []string
}

func (rl *redline) mark(what string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	v := "RLMK" + strings.ReplaceAll(what, "_", "") + hex.EncodeToString(b)
	rl.markers[v] = what
	return v
}

// issued 登记服务端签发的一次性凭据。
func (rl *redline) issued(what, v string) {
	rl.t.Helper()
	if v == "" {
		rl.t.Fatalf("%s: nothing was issued", what)
	}
	rl.markers[v] = what
}

// do 调用接口并记录响应；issuance 为 true 时响应中本来就有一次性凭据，不记录。
func (rl *redline) do(issuance bool, method, path string, body any, opts ...opt) response {
	rl.t.Helper()
	r := rl.c.do(method, path, body, opts...)
	if !issuance {
		rl.record(fmt.Sprintf("%s %s → %d", method, path, r.status), r.header, r.raw())
	}
	return r
}

func (rl *redline) record(what string, header http.Header, body string) {
	var hb strings.Builder
	_ = header.Write(&hb)
	rl.responses = append(rl.responses, what+"\n"+hb.String()+body)
}

// raw 调用平台的非 API 路径（SSO 跳转与回调），记录响应。
func (rl *redline) raw(path string) *httptest.ResponseRecorder {
	rl.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	rl.c.h.ServeHTTP(rec, req)
	// 只记录路径：查询串是测试自己发出的（授权码等）。
	route, _, _ := strings.Cut(path, "?")
	rl.record("GET "+route, rec.Header(), rec.Body.String())
	return rec
}

func TestSecretRedLines(t *testing.T) {
	ctx := context.Background()
	testLogLevel.Set(slog.LevelDebug)
	controlLogs := &syncBuffer{}
	testLogTee = controlLogs
	t.Cleanup(func() { testLogTee = nil; testLogLevel.Set(slog.LevelInfo) })
	gatewayLogs := &syncBuffer{}
	gatewayLogger := slog.New(slog.NewJSONHandler(gatewayLogs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	rl := &redline{t: t, markers: map[string]string{}}
	mp := startMailpit(t)

	// 关闭的端口：国内身份提供方的地址指向它，连接失败的错误中带着请求地址。
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	credLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := credLis.Addr().String()
	_ = credLis.Close()
	regEnv := newRegistryEnv(t, "rl-registry.test", "")

	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Mode = config.ModeDevelopment
		cfg.Mail = config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second}
		cfg.Signup.Mode = config.SignupOpen
		cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL = true, vkPublicURL
		cfg.Tunnel.CredentialAddr = credAddr
		cfg.IDP = config.IDP{WeComAPIURL: closedURL, WeComLoginURL: closedURL, WeComOpenURL: closedURL}
		cfg.Registry = regEnv.cfg
	})
	c, w := lp.c, lp.w
	rl.c = c
	h, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)
	for name, tok := range map[string]string{"super": w.super, "adminA": w.adminA, "memberA": w.memberA, "auditorA": w.auditorA, "memberB": w.memberB} {
		rl.issued("access token of "+name, tok)
	}

	// echo 是回显请求凭据的上游：任何请求都以 401 应答，正文带上收到的认证头与请求体的开头（模拟把 Key 写进错误信息的上游）。
	echoed := map[string]*atomic.Int32{}
	for _, k := range []string{"model", "kube", "sandbox", "oidc"} {
		echoed[k] = new(atomic.Int32)
	}
	echo := func(r *http.Request) string {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		got := strings.TrimSpace(r.Header.Get("X-Api-Key") + " " + r.Header.Get("Authorization") + " " + r.Header.Get("Open-Sandbox-Api-Key"))
		return fmt.Sprintf("invalid credential %q for request %q", got, raw)
	}
	modelUpstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		echoed["model"].Add(1)
		msg, _ := json.Marshal(echo(r))
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(rw, `{"type":"error","error":{"type":"authentication_error","message":%s}}`, msg)
	}))
	t.Cleanup(modelUpstream.Close)

	// ---- 1. 密钥：租户 / 项目 / 成员三个作用域，创建与轮换 ----
	for _, s := range []struct {
		token string
		body  map[string]any
	}{
		{w.adminA, map[string]any{"scope": "tenant", "name": "rl-tenant", "type": "env", "env_name": "RL_TENANT", "value": rl.mark("tenant_secret")}},
		{w.memberA, map[string]any{"scope": "project", "project_id": w.p2, "name": "rl-project", "type": "file", "value": rl.mark("project_secret")}},
		{w.memberA, map[string]any{"scope": "user", "name": "rl-user", "type": "env", "env_name": "RL_USER", "value": rl.mark("user_secret")}},
	} {
		r := rl.do(false, http.MethodPost, "/secrets", s.body, bearer(s.token), h)
		expect(t, r, http.StatusCreated, "")
		expect(t, rl.do(false, http.MethodPatch, "/secrets/"+r.str("id"), map[string]any{"value": rl.mark("rotated_secret")}, bearer(s.token), h), http.StatusOK, "")
	}
	r := rl.do(false, http.MethodPost, "/secrets", map[string]any{"scope": "tenant", "name": "rl-bound", "type": "env", "env_name": "RL_BOUND", "value": rl.mark("bound_secret")}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	boundSecret := r.str("id")
	// 校验失败的请求（环境变量名非法）也带着值。
	rl.do(false, http.MethodPost, "/secrets", map[string]any{"scope": "tenant", "name": "rl-bad", "type": "env", "env_name": "PATH", "value": rl.mark("rejected_secret")}, bearer(w.adminA), h)
	rl.do(false, http.MethodGet, "/secrets", nil, bearer(w.memberA), h)

	// ---- 2. 模型供应商（代换方式）：创建、轮换；实例经 /p/ 调用回显 Key 的上游 ----
	r = rl.do(false, http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "rl-provider", "base_url": modelUpstream.URL + "/v1", "api_key": rl.mark("model_provider_key"),
		"models": []map[string]any{{"slug": "gpt-rl"}}, "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	legacyProvider := r.str("id")
	expect(t, rl.do(false, http.MethodPatch, "/model-providers/"+legacyProvider, map[string]any{"api_key": rl.mark("model_provider_key_rotated")}, bearer(w.adminA), h), http.StatusOK, "")

	// ---- 3. 机器与实例：注册令牌、带密钥的实例、:connect 配对凭据、Gateway 票据、预览票据 ----
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r = rl.do(false, http.MethodPost, "/targets", map[string]any{"name": "rl-docker", "type": "docker"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	r = rl.do(true, http.MethodPost, "/targets/"+r.str("id")+"/registration-tokens", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	rl.issued("registration token", r.str("token"))
	r = rl.do(false, http.MethodPost, "/instances", map[string]any{"name": "rl-inst", "project_id": w.p1, "secret_ids": []string{boundSecret}}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	lp.waitState(t, inst, "running")
	if cfg := f.rt.lastConfig(); len(cfg.Secrets) != 1 {
		t.Fatalf("the instance must receive the bound secret: %+v", cfg.Secrets)
	}
	r = rl.do(true, http.MethodPost, "/instances/"+inst+":connect", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	rl.issued("pairing credential", r.str("pairing_credential"))
	r = rl.do(true, http.MethodPost, "/instances/"+inst+"/gateway-tickets", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	rl.issued("gateway ticket", r.str("ticket"))
	r = rl.do(true, http.MethodPost, "/instances/"+inst+"/previews", map[string]any{"port": 5173}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	pu, _ := url.Parse(r.str("url"))
	rl.issued("preview ticket", pu.Query().Get("og_ticket"))
	rl.do(false, http.MethodGet, "/instances/"+inst, nil, bearer(w.memberA), h)

	// ---- 4. 个人 API Token 与服务账号 Key：签发、使用、吊销后再用 ----
	r = rl.do(true, http.MethodPost, "/me/api-tokens", map[string]any{"name": "rl", "scopes": []string{"read", "write"}, "expires_in_days": 1}, bearer(w.memberA))
	expect(t, r, http.StatusCreated, "")
	apiToken, apiTokenID := r.str("token"), r.str("id")
	rl.issued("api token", apiToken)
	expect(t, rl.do(false, http.MethodGet, "/me", nil, bearer(apiToken)), http.StatusOK, "")
	rl.do(false, http.MethodGet, "/instances", nil, bearer(apiToken), hB)
	expect(t, rl.do(false, http.MethodDelete, "/me/api-tokens/"+apiTokenID, nil, bearer(w.memberA)), http.StatusNoContent, "")
	expect(t, rl.do(false, http.MethodGet, "/me", nil, bearer(apiToken)), http.StatusUnauthorized, "UNAUTHENTICATED")
	r = rl.do(false, http.MethodPost, "/service-accounts", map[string]any{"name": "rl-bot", "role": "project_member", "project_ids": []string{w.p1}, "scopes": []string{"read", "write"}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	r = rl.do(true, http.MethodPost, "/service-accounts/"+r.str("id")+"/keys", map[string]any{"name": "k", "expires_in_days": 1}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	saKey := r.str("token")
	rl.issued("service account key", saKey)
	expect(t, rl.do(false, http.MethodGet, "/projects/"+w.p1, nil, bearer(saKey), h), http.StatusOK, "")
	rl.do(false, http.MethodGet, "/audit-logs", nil, bearer(saKey), h)

	// ---- 5. 密码：修改（当前密码错误、成功）、错误密码登录、新密码登录 ----
	pwUser := "rl-pw-" + w.slugA + "@example.com"
	oldPassword := rl.mark("old_password")
	createUser(t, pwUser, oldPassword)
	r = rl.do(false, http.MethodPost, "/auth/login", map[string]any{"email": pwUser, "password": rl.mark("wrong_password")})
	expect(t, r, http.StatusUnauthorized, "INVALID_CREDENTIALS")
	r = rl.do(true, http.MethodPost, "/auth/login", map[string]any{"email": pwUser, "password": oldPassword})
	expect(t, r, http.StatusOK, "")
	pwAccess := r.str("access_token")
	rl.issued("password user access token", pwAccess)
	rl.issued("refresh token", r.refreshCookie())
	expect(t, rl.do(false, http.MethodPut, "/me/password", map[string]any{"current_password": rl.mark("wrong_current_password"), "new_password": rl.mark("unused_new_password")}, bearer(pwAccess)),
		http.StatusBadRequest, "INVALID_CURRENT_PASSWORD")
	newPassword := rl.mark("new_password")
	expect(t, rl.do(false, http.MethodPut, "/me/password", map[string]any{"current_password": oldPassword, "new_password": newPassword}, bearer(pwAccess)), http.StatusNoContent, "")
	r = rl.do(true, http.MethodPost, "/auth/login", map[string]any{"email": pwUser, "password": newPassword, "refresh_token_delivery": "body"})
	expect(t, r, http.StatusOK, "")
	rl.issued("refresh token (body)", r.str("refresh_token"))
	rl.issued("password user access token 2", r.str("access_token"))
	r = rl.do(true, http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": r.str("refresh_token")})
	expect(t, r, http.StatusOK, "")
	rl.issued("rotated refresh token", r.str("refresh_token"))
	rl.issued("refreshed access token", r.str("access_token"))

	// ---- 6. 新租户的初始密码、邀请（邮件令牌 + 接受时的密码）、自助注册 ----
	r = rl.do(true, http.MethodPost, "/tenants", map[string]any{
		"name": "RL", "slug": uniqueSlug("rl-tenant"), "admin": map[string]any{"email": "rl-owner-" + w.slugA + "@example.com", "name": "Owner"},
	}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	rl.issued("initial password", r.body["admin"].(map[string]any)["initial_password"].(string))
	invitee := "rl-invitee-" + w.slugA + "@example.com"
	expect(t, rl.do(false, http.MethodPost, "/tenants/"+w.slugA+"/members", map[string]any{"email": invitee, "role": "member", "project_ids": []string{w.p1}}, bearer(w.adminA)), http.StatusCreated, "")
	invToken := mp.invitationToken(t, invitee)
	rl.issued("invitation token", invToken)
	expect(t, rl.do(false, http.MethodPost, "/invitations:preview", map[string]any{"token": invToken}), http.StatusOK, "")
	rl.do(false, http.MethodPost, "/invitations:accept", map[string]any{"token": invToken, "name": "Invitee", "password": "short"})
	expect(t, rl.do(true, http.MethodPost, "/invitations:accept", map[string]any{"token": invToken, "name": "Invitee", "password": rl.mark("invitee_password")}), http.StatusCreated, "")
	rl.do(false, http.MethodPost, "/invitations:accept", map[string]any{"token": invToken, "name": "Invitee", "password": rl.mark("replayed_invitee_password")})
	signupSlug := nextSignupSlug()
	signupEmail := signupSlug + "@example.com"
	signup := signupBody(signupSlug, signupEmail)
	signup["password"] = rl.mark("signup_password")
	expect(t, rl.do(false, http.MethodPost, "/auth/signup", signup), http.StatusAccepted, "")
	signupToken := mp.token(t, signupEmail, "/admin/signup/verify")
	rl.issued("signup token", signupToken)
	r = rl.do(true, http.MethodPost, "/auth/signup:verify", map[string]any{"token": signupToken})
	expect(t, r, http.StatusOK, "")
	rl.issued("signup access token", r.str("access_token"))

	// ---- 7. SSO：OIDC client secret（令牌端点在错误中回显），企业微信 corp secret（连接测试时 IdP 不可达）----
	var issuer string
	idpSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"issuer": issuer, "authorization_endpoint": issuer + "/auth", "token_endpoint": issuer + "/token",
				"jwks_uri": issuer + "/keys", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
				"id_token_signing_alg_values_supported": []string{"RS256"},
			})
		case "/token":
			echoed["oidc"].Add(1)
			_ = r.ParseForm()
			user, pass, _ := r.BasicAuth()
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(rw).Encode(map[string]any{"error": "invalid_client", "error_description": "bad secret " + user + ":" + pass + " " + r.PostForm.Encode()})
		default:
			http.NotFound(rw, r)
		}
	}))
	t.Cleanup(idpSrv.Close)
	issuer = idpSrv.URL
	ssoPath := "/tenants/" + w.slugB + "/sso"
	expect(t, rl.do(false, http.MethodPut, ssoPath, map[string]any{
		"issuer": issuer, "client_id": "rl-client", "client_secret": rl.mark("oidc_client_secret"), "role_mappings": []any{}, "default_role": "member", "enabled": true,
	}, bearer(w.super)), http.StatusOK, "")
	expect(t, rl.do(false, http.MethodPost, ssoPath+":test", nil, bearer(w.super)), http.StatusOK, "")
	auth := rl.raw("/api/v1/auth/oidc/" + w.slugB + "/authorize?return_to=%2F")
	loc, _ := url.Parse(auth.Header().Get("Location"))
	if auth.Code != http.StatusFound || loc.Query().Get("state") == "" {
		t.Fatalf("sso authorize: %d %v", auth.Code, auth.Header())
	}
	cb := rl.raw("/api/v1/auth/oidc/" + w.slugB + "/callback?code=" + rl.mark("oidc_code") + "&state=" + url.QueryEscape(loc.Query().Get("state")))
	if !strings.Contains(cb.Header().Get("Location"), "sso_error=") {
		t.Fatalf("sso callback must fail: %v", cb.Header())
	}
	expect(t, rl.do(false, http.MethodPut, ssoPath, map[string]any{
		"protocol": "wecom", "client_id": "ww_rl", "agent_id": "1000002", "client_secret": rl.mark("wecom_corp_secret"),
		"role_mappings": []any{}, "default_role": "member", "enabled": true,
	}, bearer(w.super)), http.StatusOK, "")
	if r := rl.do(false, http.MethodPost, ssoPath+":test", nil, bearer(w.super)); r.body["ok"] != false {
		t.Fatalf("wecom check against a closed port: %v", r.body)
	}

	// ---- 8. K8s 凭据：API Server 在 401 正文中回显 Token；kubeconfig 方式 ----
	kubeAPI := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		echoed["kube"].Add(1)
		rw.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(rw, echo(r))
	}))
	t.Cleanup(kubeAPI.Close)
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: kubeAPI.Certificate().Raw}))
	r = rl.do(false, http.MethodPost, "/targets", map[string]any{"name": "rl-k8s", "type": "kubernetes", "access_mode": "api"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	k8sTarget := r.str("id")
	expect(t, rl.do(false, http.MethodPut, "/targets/"+k8sTarget+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": kubeAPI.URL, "ca_pem": caPEM, "token": rl.mark("k8s_token"),
	}, bearer(w.adminA), h), http.StatusOK, "")
	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: %s
    certificate-authority-data: %s
users:
- name: u
  user:
    token: %s
contexts:
- name: x
  context: {cluster: c, user: u}
current-context: x
`, kubeAPI.URL, base64.StdEncoding.EncodeToString([]byte(caPEM)), rl.mark("kubeconfig_token"))
	rl.do(false, http.MethodPut, "/targets/"+k8sTarget+"/k8s-credential", map[string]any{"kind": "kubeconfig", "kubeconfig": kubeconfig}, bearer(w.adminA), h)
	rl.do(false, http.MethodPost, "/targets/"+k8sTarget+"/k8s-credential:verify", nil, bearer(w.adminA), h)
	rl.do(false, http.MethodGet, "/targets/"+k8sTarget+"/k8s-credential", nil, bearer(w.adminA), h)

	// ---- 9. SSH 安装：密码正确（安装成功）与错误（认证失败）----
	sshPassword := rl.mark("ssh_password")
	sshSrv := startFakeSSHWithPassword(t, sshPassword)
	sshHost, sshPortText, _ := net.SplitHostPort(sshSrv.addr)
	var sshPort int
	_, _ = fmt.Sscan(sshPortText, &sshPort)
	r = rl.do(false, http.MethodPost, "/targets", map[string]any{"name": "rl-vps", "type": "ssh"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	sshTarget := r.str("id")
	for _, pw := range []string{sshPassword, rl.mark("ssh_wrong_password")} {
		r = rl.do(false, http.MethodPost, "/targets/"+sshTarget+"/ssh-installs", map[string]any{"host": sshHost, "port": sshPort, "username": "ubuntu", "password": pw}, bearer(w.adminA), h)
		expect(t, r, http.StatusAccepted, "")
		installID := r.str("id")
		eventually(t, "ssh install finished", func() bool {
			r := rl.do(false, http.MethodGet, "/targets/"+sshTarget+"/ssh-installs/"+installID, nil, bearer(w.adminA), h)
			return r.str("status") == "succeeded" || r.str("status") == "failed"
		})
	}
	rl.do(false, http.MethodPost, "/targets/"+sshTarget+"/ssh-installs", map[string]any{"host": sshHost, "port": sshPort, "username": "ubuntu", "private_key": rl.mark("ssh_private_key")}, bearer(w.adminA), h)

	// ---- 10. 沙箱机器：平台 API 在错误正文中回显 API Key ----
	sandboxAPI := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		echoed["sandbox"].Add(1)
		msg, _ := json.Marshal(echo(r))
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(rw, `{"code":"INTERNAL","message":%s}`, msg)
	}))
	t.Cleanup(sandboxAPI.Close)
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": &opensandbox.Driver{HTTP: sandboxAPI.Client()}})
	r = rl.do(false, http.MethodPost, "/targets", map[string]any{"name": "rl-sandbox", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 1,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	sandboxTarget := r.str("id")
	execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE target_sandbox_configs SET endpoint = $3 WHERE tenant_id = $1 AND target_id = $2`,
		w.tenantA, sandboxTarget, sandboxAPI.URL)
	r = rl.do(false, http.MethodPut, "/targets/"+sandboxTarget+"/sandbox-credential", map[string]any{"api_key": rl.mark("sandbox_api_key")}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if chk, _ := r.body["check"].(map[string]any); chk["ok"] != false {
		t.Fatalf("sandbox check against an echoing API must fail: %v", r.body)
	}
	rl.do(false, http.MethodPost, "/targets/"+sandboxTarget+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	rl.do(false, http.MethodGet, "/targets/"+sandboxTarget, nil, bearer(w.adminA), h)

	// ---- 11. 平台仓库的机器人凭据：正确与错误的密码换取令牌 ----
	regTarget := createTargetOfType(t, w.tenantA, "kubernetes")
	robotUser, robotPass, err := regEnv.svc.RobotCredential(ctx, w.tenantA, regTarget)
	if err != nil {
		t.Fatal(err)
	}
	rl.issued("registry robot password", robotPass)
	r = rl.do(true, http.MethodGet, tokenPath("opengent-registry", "repository:opengent/platform/runtime:pull"), nil, basicAuth(robotUser, robotPass))
	expect(t, r, http.StatusOK, "")
	rl.issued("registry token", r.str("token"))
	rl.do(false, http.MethodGet, tokenPath("opengent-registry", "repository:opengent/platform/runtime:pull"), nil, basicAuth(robotUser, rl.mark("registry_wrong_password")))

	// ---- 12. 模型网关：自有供应商账户（上游回显 Key）、New API 推理与管理 Key、连接测试、额度读取、虚拟 Key 调用 /m/ ----
	for _, k := range []string{"new-api"} {
		enableGatewayPlugin(t, c, w.adminA, h, k)
	}
	r = rl.do(false, http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "rl-native", "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	nativeID := r.str("id")
	r = rl.do(false, http.MethodPost, "/model-gateway/providers/"+nativeID+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": rl.mark("gateway_account_key")}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, rl.do(false, http.MethodPatch, "/model-gateway/providers/"+nativeID+"/accounts/"+r.str("id"),
		map[string]any{"api_key": rl.mark("gateway_account_key_rotated")}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, rl.do(false, http.MethodPost, "/model-gateway/providers/"+nativeID+"/models", map[string]any{
		"backend_model": "claude-rl", "model_slug": "claude-rl", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = rl.do(false, http.MethodPost, "/model-route-groups", map[string]any{
		"name": "rl", "model_slug": "claude-rl", "allowed_project_ids": []string{w.p1},
		"members": []any{map[string]any{"provider_id": nativeID, "backend_model": "claude-rl", "protocol": "anthropic"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, rl.do(false, http.MethodPost, "/model-route-groups/"+r.str("id")+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")
	napiInference := "sk-" + rl.mark("newapi_inference_key")
	napiManagement := "nap_" + rl.mark("newapi_management_key")
	napi := newapitest.New(t, newapitest.Options{Tokens: []string{napiInference}, ManagementKey: napiManagement})
	r = rl.do(false, http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "new-api", "name": "rl-napi", "backend_version": "v1.0.0-rc.44",
		"inference_base_url": "https://napi.example.com", "inference_api_key": napiInference,
		"management_base_url": "https://napi-admin.example.com", "management_api_key": napiManagement,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	napiID := r.str("id")
	expect(t, rl.do(false, http.MethodPatch, "/model-gateway/providers/"+napiID, map[string]any{"management_api_key": rl.mark("newapi_management_key_rotated")}, bearer(w.adminA), h), http.StatusOK, "")
	execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_gateway_providers SET upstream_base_url = $3 WHERE tenant_id = $1 AND id = $2`, w.tenantA, nativeID, modelUpstream.URL)
	execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_gateway_providers SET inference_base_url = $3 WHERE tenant_id = $1 AND id = $2`, w.tenantA, napiID, napi.URL+"/v1")

	gcfg := &config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: vkMasterKey},
		ModelGateway: config.ModelGateway{
			Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour, PublicURL: vkPublicURL,
		},
	}
	stop, _, err := app.ServeCredentials(gcfg, db, lp.built.CA, clock.Real{}, gatewayLogger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", credAddr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})
	for _, id := range []string{nativeID, napiID} {
		expect(t, rl.do(false, http.MethodPost, "/model-gateway/providers/"+id+":test", nil, bearer(w.adminA), h), http.StatusOK, "")
		rl.do(false, http.MethodGet, "/model-gateway/providers/"+id+"/external-quota", nil, bearer(w.adminA), h)
		rl.do(false, http.MethodGet, "/model-gateway/providers/"+id, nil, bearer(w.adminA), h)
	}

	// 虚拟 Key：租户开启后签发，经实例外入口以虚拟 Key 调用（上游回显 Key），并用错误的 Key 调用一次。
	expect(t, rl.do(false, http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_model_virtual_keys": true,
	}, bearer(w.adminA)), http.StatusOK, "")
	r = rl.do(true, http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1, "name": "rl"}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	vk, vkID := r.str("token"), r.str("id")
	rl.issued("virtual key", vk)
	r = rl.do(true, http.MethodPost, "/me/model-keys/"+vkID+":rotate", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	vk = r.str("token")
	rl.issued("rotated virtual key", vk)
	proxy, err := app.NewCredentialProxy(gcfg, db, lp.built.CA, clock.Real{}, gatewayLogger)
	if err != nil {
		t.Fatal(err)
	}
	entryHandler, err := app.NewModelKeyEntry(gcfg.ModelGateway, proxy, db, clock.Real{}, gatewayLogger)
	if err != nil {
		t.Fatal(err)
	}
	entry := httptest.NewServer(entryHandler)
	t.Cleanup(entry.Close)
	prompt := rl.mark("prompt")
	modelBody := `{"model":"claude-rl","stream":true,"max_tokens":16,"system":"` + rl.mark("system_prompt") + `","messages":[{"role":"user","content":"` + prompt + `"}]}`
	for _, key := range []string{vk, "ogvk." + vkID + "." + rl.mark("forged_virtual_key")} {
		req, _ := http.NewRequest(http.MethodPost, entry.URL+"/m/anthropic/v1/messages", strings.NewReader(modelBody))
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		rl.record(fmt.Sprintf("virtual key /m/ → %d", resp.StatusCode), resp.Header, string(raw))
	}

	// 实例经代换端点调用 /p/（回显 Key 的上游）与 /m/（提示词）。
	memberID := mustUserID(t, c, w.memberA)
	instID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "rl-" + instID[len(instID)-6:], InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate())}
	env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	rl.issued("instance bootstrap token", env[service.EnvTunnelToken])
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: instID, EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: install.CAFingerprint,
		Token: env[service.EnvTunnelToken], Dir: filepath.Join(t.TempDir(), "identity"), Version: "test", Logger: discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	credClient, err := identity.CredentialClient("localhost", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/p/" + legacyProvider + "/chat/completions", "/m/anthropic/v1/messages"} {
		req, _ := http.NewRequest(http.MethodPost, "https://"+credAddr+p, strings.NewReader(modelBody))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := credClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		// `/p/` 只流式转发上游应答（正文不解析），回显到实例的是上游自己的内容，不计入检查；`/m/` 的错误由 Gateway 生成。
		if strings.HasPrefix(p, "/m/") {
			rl.record(fmt.Sprintf("instance %s → %d", p, resp.StatusCode), resp.Header, string(raw))
		}
	}
	// 账本等异步写入落库。
	time.Sleep(500 * time.Millisecond)

	// ---- 检查 ----
	if len(rl.markers) < 60 {
		t.Fatalf("only %d markers were seeded", len(rl.markers))
	}
	// 回显凭据的上游都确实被调用过（模型上游：连接测试、虚拟 Key 与实例的 /m/、/p/ 至少 4 次）。
	for k, min := range map[string]int32{"model": 4, "kube": 1, "sandbox": 1, "oidc": 1} {
		if n := echoed[k].Load(); n < min {
			t.Errorf("the echoing %s upstream was called %d times, want at least %d", k, n, min)
		}
	}
	if len(napi.Requests()) == 0 || len(napi.ManagementRequests()) == 0 {
		t.Errorf("New API saw %d inference and %d management requests", len(napi.Requests()), len(napi.ManagementRequests()))
	}
	if !strings.Contains(controlLogs.String(), "sso credential check failed") {
		t.Error("the WeCom credential check did not fail with a transport error")
	}
	dump, tables, rows := dumpDatabase(t)
	sinks := map[string]string{
		"control-plane logs": controlLogs.String(),
		"gateway logs":       gatewayLogs.String(),
		"api responses":      strings.Join(rl.responses, "\n\n"),
		"database":           dump,
	}
	for m, what := range rl.markers {
		for sink, text := range sinks {
			if i := strings.Index(text, m); i >= 0 {
				t.Errorf("%s (%s) leaked into %s: …%s…", what, m, sink, excerpt(text, i, len(m)))
			}
		}
	}
	for _, need := range []string{"audit_logs", "river_job", "operations", "llm_usage_events", "instance_events"} {
		if !tables[need] {
			t.Errorf("table %s was not scanned", need)
		}
	}
	t.Logf("checked %d markers against %d bytes of control-plane logs, %d bytes of gateway logs, %d API responses and %d rows in %d tables (%d bytes)",
		len(rl.markers), len(controlLogs.String()), len(gatewayLogs.String()), len(rl.responses), rows, len(tables), len(dump))
}

// dumpDatabase 以超级用户（绕过 RLS）逐表读出全部行的文本；bytea 列按 escape 编码（可打印的明文原样保留，密文不会与标记重合）。
func dumpDatabase(t *testing.T) (string, map[string]bool, int) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `SELECT c.table_schema, c.table_name, c.column_name, c.data_type
		FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE t.table_type = 'BASE TABLE' AND c.table_schema NOT IN ('pg_catalog', 'information_schema')
		ORDER BY c.table_schema, c.table_name, c.ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	type table struct {
		schema, name string
		exprs        []string
	}
	var order []string
	byName := map[string]*table{}
	for rows.Next() {
		var schema, name, column, typ string
		if err := rows.Scan(&schema, &name, &column, &typ); err != nil {
			t.Fatal(err)
		}
		key := schema + "." + name
		tb := byName[key]
		if tb == nil {
			tb = &table{schema: schema, name: name}
			byName[key] = tb
			order = append(order, key)
		}
		col := pgx.Identifier{column}.Sanitize()
		if typ == "bytea" {
			tb.exprs = append(tb.exprs, "encode("+col+", 'escape')")
		} else {
			tb.exprs = append(tb.exprs, col+"::text")
		}
	}
	rows.Close()
	var out bytes.Buffer
	names := map[string]bool{}
	total := 0
	for _, key := range order {
		tb := byName[key]
		names[tb.name] = true
		// 表名与列名来自 information_schema，不是输入
		q := "SELECT concat_ws(E'\\t', " + strings.Join(tb.exprs, ", ") + ") FROM " + pgx.Identifier{tb.schema, tb.name}.Sanitize()
		rs, err := conn.Query(ctx, q)
		if err != nil {
			t.Fatalf("dump %s: %v", key, err)
		}
		for rs.Next() {
			var line string
			if err := rs.Scan(&line); err != nil {
				t.Fatalf("dump %s: %v", key, err)
			}
			out.WriteString(key + "\t" + line + "\n")
			total++
		}
		rs.Close()
		if err := rs.Err(); err != nil {
			t.Fatalf("dump %s: %v", key, err)
		}
	}
	return out.String(), names, total
}

func excerpt(s string, i, n int) string {
	from, to := max(0, i-160), min(len(s), i+n+80)
	return s[from:to]
}
