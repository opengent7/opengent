package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	osexec "os/exec"
	"strings"
	"sync"
	"time"
)

// m1bEnv 是 M1b 检查共用的上下文：e2e 状态、各角色的令牌与运行中的实例（由 verify 创建，检查完成后由 verify 删除）。
type m1bEnv struct {
	c                          *client
	s                          *e2eState
	super, admin, member       string
	other                      string
	instanceID, instanceHost   string
	ownerCookie                opt
	proxy                      string
	memberUserID, otherProject string
}

// verifyM1b 是 make e2e-m1b 在 M1a 流程之上增加的检查（M1b 任务 E1；计划第一节的负向验收）。顺序有依赖：
// 出站检查需要运行中的实例，休眠唤醒放在最后。
func verifyM1b(e *m1bEnv) error {
	r := e.c.call(http.MethodGet, "/me", nil, as(e.member, ""))
	if err := expect("member profile", r, http.StatusOK, ""); err != nil {
		return err
	}
	user, _ := r.body["user"].(map[string]any)
	e.memberUserID, _ = user["id"].(string)
	out, err := osexec.Command("docker", "inspect", "--format", "{{index .HostConfig.DNS 0}}", "og-"+e.instanceID).Output() //nolint:gosec // 测试工具，固定命令与实例 ID
	if err != nil {
		return fmt.Errorf("read the instance's DNS server: %w", err)
	}
	e.proxy = strings.TrimSpace(string(out))

	for _, check := range []func(*m1bEnv) error{
		verifyAdminWeb,
		verifyProjectIsolation,
		verifySecretScopes,
		verifyTenantView,
		verifyEgressRules,
		verifyEgressRequest,
		verifyForgedNames,
		verifyHibernateWake,
	} {
		if err := check(e); err != nil {
			return err
		}
	}
	step("M1b end-to-end checks passed")
	return nil
}

// verifyAdminWeb 检查 Gateway 提供的 Admin Web（计划第二节"Admin Web 入口"）：首页跳转到 /admin/，前端路由回退到
// index.html，带平台 CSP。页面行为由 admin-web/e2e-live 的 Playwright 用例在同一环境中检查。
func verifyAdminWeb(e *m1bEnv) error {
	step("admin web: served by the gateway under /admin/")
	r := e.c.do(http.MethodGet, "/", nil)
	if r.status != http.StatusFound || r.header.Get("Location") != "/admin/" {
		return fmt.Errorf("GET / must redirect to /admin/: HTTP %d %q", r.status, r.header.Get("Location"))
	}
	for _, p := range []string{"/admin/", "/admin/t/" + e.s.Tenant + "/projects"} {
		r := e.c.do(http.MethodGet, p, nil)
		if r.status != http.StatusOK || !strings.Contains(string(r.raw), `<div id="root">`) {
			return fmt.Errorf("GET %s: HTTP %d %s", p, r.status, truncate(string(r.raw), 120))
		}
		if !strings.Contains(r.header.Get("Content-Security-Policy"), "default-src 'self'") {
			return fmt.Errorf("GET %s: missing the platform CSP", p)
		}
	}
	if r := e.c.do(http.MethodGet, "/admin/boot.js", nil); r.status != http.StatusOK {
		return fmt.Errorf("GET /admin/boot.js: HTTP %d", r.status)
	}
	step("  ok: / → /admin/, SPA routes fall back to index.html with the platform CSP")
	return nil
}

// verifyProjectIsolation：成员成为项目 A 的项目管理员后，仍然不能管理项目 B（界面隐藏，接口 403 / 404）。
func verifyProjectIsolation(e *m1bEnv) error {
	step("projects: a project admin cannot manage other projects")
	r := e.c.call(http.MethodPatch, "/projects/"+e.s.Project+"/members/"+e.memberUserID, map[string]any{"role": "project_admin"}, as(e.admin, e.s.Tenant))
	if err := expect("promote member to project admin", r, http.StatusNoContent, ""); err != nil {
		return err
	}
	r = e.c.call(http.MethodPost, "/projects", map[string]any{"name": "Ledger", "slug": "ledger-" + randHex(2)}, as(e.admin, e.s.Tenant))
	if err := expect("create a second project", r, http.StatusCreated, ""); err != nil {
		return err
	}
	e.otherProject = r.str("id")
	for _, ck := range []struct {
		what string
		r    response
	}{
		{"read another project", e.c.call(http.MethodGet, "/projects/"+e.otherProject, nil, as(e.member, e.s.Tenant))},
		{"update another project", e.c.call(http.MethodPatch, "/projects/"+e.otherProject, map[string]any{"name": "x"}, as(e.member, e.s.Tenant))},
		{"list another project's members", e.c.call(http.MethodGet, "/projects/"+e.otherProject+"/members", nil, as(e.member, e.s.Tenant))},
	} {
		if ck.r.status != http.StatusForbidden && ck.r.status != http.StatusNotFound {
			return fmt.Errorf("project admin could %s: HTTP %d", ck.what, ck.r.status)
		}
		step("  ok: cannot %s (HTTP %d)", ck.what, ck.r.status)
	}
	// 租户级模块（机器）对项目管理员不可用。
	if err := expect("project admin creates a machine", e.c.call(http.MethodPost, "/targets", map[string]any{"name": "x", "type": "docker"}, as(e.member, e.s.Tenant)),
		http.StatusForbidden, "PERMISSION_DENIED"); err != nil {
		return err
	}
	step("  ok: tenant-level modules are denied (machines)")
	return nil
}

// verifySecretScopes：其他项目的项目级密钥不能绑定到本项目的实例；成员级密钥对管理员不可见，任何接口都不返回明文。
func verifySecretScopes(e *m1bEnv) error {
	step("secrets: project and member scopes")
	value := "e2e-project-" + randHex(8)
	r := e.c.call(http.MethodPost, "/secrets", map[string]any{
		"scope": "project", "project_id": e.otherProject, "name": "ledger-db", "type": "env", "env_name": "LEDGER_DB", "value": value,
	}, as(e.admin, e.s.Tenant))
	if err := expect("create a project secret in the other project", r, http.StatusCreated, ""); err != nil {
		return err
	}
	projectSecret := r.str("id")
	if strings.Contains(string(r.raw), value) {
		return errors.New("the secret value was returned by the API")
	}
	if err := expect("bind another project's secret", e.c.call(http.MethodPut, "/instances/"+e.instanceID+"/secret-bindings",
		map[string]any{"secret_ids": []string{projectSecret}}, as(e.member, e.s.Tenant)), http.StatusBadRequest, "INVALID_ARGUMENT"); err != nil {
		return err
	}
	r = e.c.call(http.MethodGet, "/secrets", nil, as(e.member, e.s.Tenant))
	if err := expect("member lists secrets", r, http.StatusOK, ""); err != nil {
		return err
	}
	if strings.Contains(string(r.raw), projectSecret) {
		return errors.New("a member sees another project's secret")
	}
	step("  ok: another project's secret is neither visible nor bindable")

	memberValue := "e2e-member-" + randHex(8)
	r = e.c.call(http.MethodPost, "/secrets", map[string]any{"scope": "user", "name": "own-token", "type": "env", "env_name": "OWN_TOKEN", "value": memberValue}, as(e.member, e.s.Tenant))
	if err := expect("create a member secret", r, http.StatusCreated, ""); err != nil {
		return err
	}
	memberSecret := r.str("id")
	if r := e.c.call(http.MethodGet, "/secrets/"+memberSecret, nil, as(e.admin, e.s.Tenant)); r.status != http.StatusNotFound {
		return fmt.Errorf("the tenant admin can read a member secret: HTTP %d", r.status)
	}
	r = e.c.call(http.MethodGet, "/secrets", nil, as(e.admin, e.s.Tenant))
	if strings.Contains(string(r.raw), memberSecret) || strings.Contains(string(r.raw), memberValue) {
		return errors.New("the tenant admin's secret list includes a member secret")
	}
	r = e.c.call(http.MethodGet, "/secrets/"+memberSecret, nil, as(e.member, e.s.Tenant))
	if err := expect("owner reads the member secret", r, http.StatusOK, ""); err != nil {
		return err
	}
	if strings.Contains(string(r.raw), memberValue) {
		return errors.New("the API returned a secret value to its owner")
	}
	step("  ok: member secrets are hidden from admins and never returned in plaintext")
	for _, ck := range []struct{ token, id string }{{e.admin, projectSecret}, {e.member, memberSecret}} {
		if err := expect("delete secret", e.c.call(http.MethodDelete, "/secrets/"+ck.id, nil, as(ck.token, e.s.Tenant)), http.StatusNoContent, ""); err != nil {
			return err
		}
	}
	return nil
}

// verifyTenantView：超级管理员进入租户视图写审计；进入后仍不能连接成员的实例（M1a 安全矩阵已检查 :connect）。
func verifyTenantView(e *m1bEnv) error {
	step("super admin: entering a tenant view is audited")
	if err := expect("enter tenant view", e.c.call(http.MethodPost, "/tenants/"+e.s.Tenant+":enter-view", nil, as(e.super, "")), http.StatusNoContent, ""); err != nil {
		return err
	}
	if err := wait("enterTenantView audit", 30*time.Second, func() (bool, string) {
		r := e.c.call(http.MethodGet, "/audit-logs?action=enterTenantView", nil, as(e.admin, e.s.Tenant))
		items, _ := r.body["items"].([]any)
		return len(items) > 0, fmt.Sprintf("HTTP %d, %d records", r.status, len(items))
	}); err != nil {
		return err
	}
	step("  ok: the tenant admin sees enterTenantView in the audit log")
	return nil
}

// resolvesToProxy 报告域名在实例内是否解析到出站代理（说明策略已放行）。
func (e *m1bEnv) resolvesToProxy(domain string) bool {
	out, err := osexec.Command("docker", "exec", "og-"+e.instanceID, "nslookup", domain).CombinedOutput() //nolint:gosec // 测试工具
	return err == nil && strings.Contains(string(out), e.proxy)
}

// verifyEgressRules：租户管理员添加的规则 60 秒内生效，删除后同样撤回；元数据地址的规则不被接受（计划第一节；N3）。
func verifyEgressRules(e *m1bEnv) error {
	step("egress: a tenant rule takes effect within 60 seconds and is withdrawn on delete")
	domain := "rule-" + randHex(3) + ".e2e.example.net"
	if e.resolvesToProxy(domain) {
		return fmt.Errorf("%s resolves before any rule allows it", domain)
	}
	r := e.c.call(http.MethodPost, "/egress-rules", map[string]any{"domain": domain, "action": "allow", "description": "e2e"}, as(e.admin, e.s.Tenant))
	if err := expect("create tenant rule", r, http.StatusCreated, ""); err != nil {
		return err
	}
	rule := r.str("id")
	start := time.Now()
	if err := wait("tenant rule applied", 60*time.Second, func() (bool, string) { return e.resolvesToProxy(domain), "not resolvable yet" }); err != nil {
		return err
	}
	step("  ok: %s resolves to the proxy after %s", domain, time.Since(start).Round(time.Second))
	if err := expect("delete tenant rule", e.c.call(http.MethodDelete, "/egress-rules/"+rule, nil, as(e.admin, e.s.Tenant)), http.StatusNoContent, ""); err != nil {
		return err
	}
	if err := wait("tenant rule withdrawn", 60*time.Second, func() (bool, string) { return !e.resolvesToProxy(domain), "still resolvable" }); err != nil {
		return err
	}
	step("  ok: the deleted rule is withdrawn")
	for _, cidr := range []string{"169.254.169.254", "169.254.0.0/16"} {
		r := e.c.call(http.MethodPost, "/egress-rules", map[string]any{"cidr": cidr, "action": "allow"}, as(e.admin, e.s.Tenant))
		if r.status == http.StatusCreated {
			return fmt.Errorf("a rule allowing the metadata address %s was accepted", cidr)
		}
	}
	step("  ok: rules allowing the cloud metadata address are rejected")
	return nil
}

// verifyEgressRequest：项目管理员超出租户白名单的规则需要申请；审批前不生效，批准后 60 秒内生效（N4）。
func verifyEgressRequest(e *m1bEnv) error {
	step("egress: a project admin's request is not effective until approved")
	domain := "request-" + randHex(3) + ".e2e.example.net"
	if err := expect("project admin adds a rule outside the tenant allowlist",
		e.c.call(http.MethodPost, "/egress-rules", map[string]any{"project_id": e.s.Project, "domain": domain, "action": "allow"}, as(e.member, e.s.Tenant)),
		http.StatusForbidden, "EGRESS_APPROVAL_REQUIRED"); err != nil {
		return err
	}
	if err := expect("project admin requests the metadata address",
		e.c.call(http.MethodPost, "/egress-rule-requests", map[string]any{"project_id": e.s.Project, "cidr": "169.254.169.254", "reason": "e2e"}, as(e.member, e.s.Tenant)),
		http.StatusBadRequest, "INVALID_ARGUMENT"); err != nil {
		return err
	}
	r := e.c.call(http.MethodPost, "/egress-rule-requests", map[string]any{"project_id": e.s.Project, "domain": domain, "reason": "e2e partner API"}, as(e.member, e.s.Tenant))
	if err := expect("submit request", r, http.StatusCreated, ""); err != nil {
		return err
	}
	request := r.str("id")
	// 策略每 30 秒全量下发一次；等过一个周期仍未放行，说明待审批的申请不进入策略。
	time.Sleep(35 * time.Second)
	if e.resolvesToProxy(domain) {
		return fmt.Errorf("%s is allowed before the request was approved", domain)
	}
	step("  ok: the pending request is not in effect")
	if err := expect("project admin cannot approve", e.c.call(http.MethodPost, "/egress-rule-requests/"+request+":approve", nil, as(e.member, e.s.Tenant)),
		http.StatusForbidden, "PERMISSION_DENIED"); err != nil {
		return err
	}
	if err := expect("tenant admin approves", e.c.call(http.MethodPost, "/egress-rule-requests/"+request+":approve", map[string]any{}, as(e.admin, e.s.Tenant)), http.StatusOK, ""); err != nil {
		return err
	}
	start := time.Now()
	if err := wait("approved rule applied", 60*time.Second, func() (bool, string) { return e.resolvesToProxy(domain), "not resolvable yet" }); err != nil {
		return err
	}
	step("  ok: approved; %s resolves to the proxy after %s", domain, time.Since(start).Round(time.Second))
	return nil
}

// verifyForgedNames：绕过 DNS、直接连到代理并使用白名单外的 TLS SNI 或 HTTP Host 的请求被拦截并记录（N1、N5）。
// 实例的根文件系统只读、镜像中只有 busybox，因此在本机生成原始字节（真实的 TLS ClientHello、手写的 HTTP 请求），
// 经实例内的 nc 发给代理。
func verifyForgedNames(e *m1bEnv) error {
	step("egress: forged SNI and Host headers are blocked")
	sni := "sni-" + randHex(3) + ".e2e.example.org"
	hostName := "host-" + randHex(3) + ".e2e.example.org"
	send := func(port string, payload []byte) string {
		cmd := osexec.Command("docker", "exec", "-i", "-u", "10001", "og-"+e.instanceID, "nc", "-w", "5", e.proxy, port) //nolint:gosec // 测试工具，固定命令与实例 ID
		cmd.Stdin = bytes.NewReader(payload)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	hello, err := clientHello(sni)
	if err != nil {
		return err
	}
	if out := send("443", hello); len(out) > 0 && out[0] == 0x16 {
		return errors.New("the proxy answered a TLS handshake with an SNI outside the allowlist")
	}
	out := send("80", []byte("GET / HTTP/1.1\r\nHost: "+hostName+"\r\nConnection: close\r\n\r\n"))
	if out != "" && !strings.HasPrefix(out, "HTTP/1.1 403") {
		return fmt.Errorf("HTTP with a Host outside the allowlist was forwarded: %s", truncate(out, 200))
	}
	for _, blocked := range []string{sni, hostName} {
		if err := wait("block record for "+blocked, 90*time.Second, func() (bool, string) {
			r := e.c.call(http.MethodGet, "/egress-blocks?instance_id="+e.instanceID+"&host="+blocked, nil, as(e.member, e.s.Tenant))
			items, _ := r.body["items"].([]any)
			return len(items) > 0, fmt.Sprintf("HTTP %d, %d records", r.status, len(items))
		}); err != nil {
			return err
		}
	}
	step("  ok: SNI %s and Host %s sent straight to the proxy are blocked and recorded", sni, hostName)
	return nil
}

// clientHello 返回带指定 SNI 的 TLS ClientHello 记录（由 crypto/tls 生成，经内存管道截取）。
func clientHello(serverName string) ([]byte, error) {
	client, server := net.Pipe()
	defer func() { _ = server.Close() }()
	go func() {
		_ = tls.Client(client, &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}).Handshake()
		_ = client.Close()
	}()
	_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
	header := make([]byte, 5)
	if _, err := io.ReadFull(server, header); err != nil {
		return nil, fmt.Errorf("capture ClientHello: %w", err)
	}
	body := make([]byte, int(header[3])<<8|int(header[4]))
	if _, err := io.ReadFull(server, body); err != nil {
		return nil, fmt.Errorf("capture ClientHello: %w", err)
	}
	return append(header, body...), nil
}

// verifyHibernateWake：:hibernate 与 :wake；访问休眠实例时，未鉴权的请求不唤醒，所有者的并发访问只唤醒一次并返回
// INSTANCE_WAKING（L1、L4）。
func verifyHibernateWake(e *m1bEnv) error {
	step("lifecycle: hibernate, wake on access (once), :wake")
	state := func() string {
		return e.c.call(http.MethodGet, "/instances/"+e.instanceID, nil, as(e.member, e.s.Tenant)).str("state")
	}
	until := func(want string) error {
		return wait("state "+want, 3*time.Minute, func() (bool, string) { s := state(); return s == want, s })
	}
	hibernate := func() error {
		if err := expect("hibernate", e.c.call(http.MethodPost, "/instances/"+e.instanceID+":hibernate", nil, as(e.member, e.s.Tenant)), http.StatusAccepted, ""); err != nil {
			return err
		}
		return until("hibernated")
	}
	wakes := func() int {
		r := e.c.call(http.MethodGet, "/audit-logs?action=wakeInstance&resource_id="+e.instanceID, nil, as(e.admin, e.s.Tenant))
		items, _ := r.body["items"].([]any)
		return len(items)
	}
	if err := hibernate(); err != nil {
		return err
	}
	before := wakes()
	if r := e.c.do(http.MethodGet, "/", nil, host(e.instanceHost)); r.status != http.StatusUnauthorized {
		return fmt.Errorf("anonymous access to a hibernated instance: HTTP %d", r.status)
	}
	if r := e.c.do(http.MethodGet, "/", nil, host(e.instanceHost), header("X-OpenGent-Authorization", "Bearer "+e.admin)); r.status != http.StatusNotFound {
		return fmt.Errorf("non-owner access to a hibernated instance: HTTP %d", r.status)
	}
	if s := state(); s != "hibernated" || wakes() != before {
		return fmt.Errorf("unauthorized access must not wake the instance (state %s)", s)
	}
	step("  ok: anonymous and non-owner access do not wake the instance")

	codes := make([]string, 6)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			r := e.c.do(http.MethodGet, "/api/ping", nil, host(e.instanceHost), e.ownerCookie)
			codes[i] = fmt.Sprintf("%d %s", r.status, r.code())
		})
	}
	wg.Wait()
	for _, code := range codes {
		if code != "503 INSTANCE_WAKING" {
			return fmt.Errorf("owner access to a hibernated instance: %v", codes)
		}
	}
	if err := until("running"); err != nil {
		return err
	}
	if n := wakes() - before; n != 1 {
		return fmt.Errorf("concurrent access must wake the instance once, got %d wakes", n)
	}
	if err := wait("runtime reachable after wake", time.Minute, func() (bool, string) {
		r := e.c.do(http.MethodGet, "/api/ping", nil, host(e.instanceHost), e.ownerCookie)
		return r.status == http.StatusOK, fmt.Sprintf("HTTP %d %s", r.status, r.code())
	}); err != nil {
		return err
	}
	step("  ok: concurrent owner access returns INSTANCE_WAKING and wakes the instance once")

	if err := hibernate(); err != nil {
		return err
	}
	if err := expect(":wake", e.c.call(http.MethodPost, "/instances/"+e.instanceID+":wake", nil, as(e.member, e.s.Tenant)), http.StatusAccepted, ""); err != nil {
		return err
	}
	if err := until("running"); err != nil {
		return err
	}
	step("  ok: :wake brings the instance back to running")
	return nil
}
