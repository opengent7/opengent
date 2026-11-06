package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	osexec "os/exec"
	"strings"
	"time"
)

// e2eState 在 prepare 与 verify 两个阶段之间传递（文件权限 0600，含测试账号的密码）。
type e2eState struct {
	// Pool 表示机器接入在平台资源池中（M6 R）：节点列表只有超级管理员在资源池租户中可见。
	Pool          bool   `json:"pool,omitempty"`
	SuperEmail    string `json:"super_email"`
	SuperPassword string `json:"super_password"`
	Tenant        string `json:"tenant"`
	AdminEmail    string `json:"admin_email"`
	AdminPassword string `json:"admin_password"`
	MemberEmail   string `json:"member_email"`
	MemberPass    string `json:"member_password"`
	Project       string `json:"project"`
	Target        string `json:"target"`
	// Builder 是资源池中的构建机（E2E_IMAGE_BUILDS=pool，超级管理员在资源池租户中接入并设为 role=builder）。
	Builder       string `json:"builder,omitempty"`
	OtherTenant   string `json:"other_tenant"`
	OtherEmail    string `json:"other_email"`
	OtherPassword string `json:"other_password"`
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newPassword() string { return "E2e-" + randHex(12) }

func step(format string, args ...any) { fmt.Fprintf(os.Stderr, "==> "+format+"\n", args...) }

// expect 检查响应状态（与可选的错误码），失败时返回描述性错误。
func expect(what string, r response, status int, code string) error {
	if r.err != nil {
		return fmt.Errorf("%s: %w", what, r.err)
	}
	if r.status != status || (code != "" && r.code() != code) {
		// 认证、接入等响应可能包含一次性凭据；诊断只保留状态与约定的错误码。
		return fmt.Errorf("%s: got HTTP %d %q, want %d %q", what, r.status, r.code(), status, code)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func e2e(c *client, args []string) error {
	if len(args) < 1 {
		usage()
	}
	fs := flag.NewFlagSet("e2e-m1a", flag.ExitOnError)
	stateFile := fs.String("state", "", "state file shared by prepare and verify")
	image := fs.String("runtime-image", "", "digest-pinned Runtime image (prepare)")
	expectAssertion := fs.Bool("expect-assertion", false, "the Runtime declares trusted_issuer, so connect must return assertions (m5)")
	features := fs.String("runtime-features", "", "comma-separated Runtime features to declare, e.g. trusted_issuer (prepare)")
	mailpit := fs.String("mailpit", "http://localhost:8025", "Mailpit API base URL (prepare)")
	superEmail := fs.String("super-email", "admin@opengent.local", "super admin email (prepare)")
	pool := fs.Bool("pool", false, "connect the machine in the platform resource pool (super admin, tenant platform-pool) and grant it to the e2e tenant; docker or kubernetes only, instances run in gVisor (prepare; M6 R)")
	tenantBuilder := fs.Bool("tenant-builder", false, "super admin marks the machine build_enabled so it also builds the tenant's custom images; the deployment needs image_build.allow_tenant_builders (prepare; not with --pool)")
	sandboxLevel := fs.String("sandbox-level", "standard", "sandbox level of the instance classes, e.g. gvisor (prepare; Docker needs runsc on the host)")
	targetType := fs.String("target-type", "docker", "machine type to connect: docker (prints opengent-node register arguments), kubernetes (prints helm --set-string arguments for the Operator chart; M2 K3) or sandbox (connects OPENGENT_E2E_SANDBOX_ENDPOINT as an OpenSandbox target; prints nothing) (prepare)")
	checkEgress := fs.Bool("check-egress", false, "verify the egress proxy inside the instance with docker exec (verify)")
	m1b := fs.Bool("m1b", false, "also run the M1b checks: admin web, scopes, egress rules and requests, forged names, hibernate and wake (verify; implies --check-egress)")
	samples := fs.Int("samples", 20, "samples per wake trigger (bench)")
	trigger := fs.String("trigger", "both", "wake trigger: access, api or both (bench)")
	path := fs.String("path", "/api/ping", "path requested through the gateway (bench)")
	out := fs.String("json", "", "write the bench samples and summary to this file (bench)")
	execMode := fs.String("exec", "k8s", "how to run commands in instances: k8s (kubectl exec), docker, systemd (SSH targets; with --exec-host), opensandbox or opensandbox-k8s (m2)")
	execHost := fs.String("exec-host", "", "user@host of the SSH target for --exec systemd (m2)")
	name := fs.String("name", "", "name of the machine to create (ssh-target)")
	kubeContext := fs.String("kube-context", "", "kubectl context of the cluster with the instances (m2)")
	onTarget := fs.String("target", "", "create the instance on this target instead of letting the scheduler choose (m2)")
	skipRebuild := fs.Bool("skip-rebuild", false, "skip the snapshot and rebuild round trip, e.g. without object storage (m2)")
	rbacOut := fs.String("rbac-out", "", "write the RBAC manifest of the new API target here (k8s-api-target)")
	apiServer := fs.String("api-server", "", "https:// address of the cluster API server as the platform reaches it (k8s-api-credential)")
	tokenFile := fs.String("token-file", "", "file with the ServiceAccount token (k8s-api-credential)")
	caFile := fs.String("ca-file", "", "file with the cluster CA (k8s-api-credential)")
	within := fs.Duration("within", 2*time.Minute, "limit for the target to become ready (target-ready)")
	deployment := fs.String("deployment", "opengent-operator", "tunnel deployment in opengent-system to stop (k8s-tunnel-outage)")
	outage := fs.Duration("outage", 3*time.Minute, "how long the tunnel stays down (k8s-tunnel-outage)")
	_ = fs.Parse(args[1:])
	if *stateFile == "" {
		return errors.New("--state is required")
	}
	switch args[0] {
	case "prepare":
		if *image == "" {
			return errors.New("--runtime-image is required")
		}
		initial, err := readSecret()
		if err != nil {
			return err
		}
		return prepare(c, *stateFile, *image, splitList(*features), *mailpit, *superEmail, *targetType, *sandboxLevel, *pool, *tenantBuilder, initial)
	case "verify", "bench", "accept", "m2", "m5", "k8s-api-target", "k8s-api-credential", "target-ready", "k8s-api-revoke", "k8s-tunnel-outage", "ssh-target", "pool-builder", "builder-ready":
		var s e2eState
		b, err := os.ReadFile(*stateFile)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if args[0] == "accept" {
			return accept(c, &s)
		}
		if args[0] == "m5" {
			return m5(c, &s, *expectAssertion)
		}
		if args[0] == "k8s-api-target" {
			id, err := createK8sAPITarget(c, &s, *rbacOut)
			if err == nil {
				fmt.Println(id)
			}
			return err
		}
		if args[0] == "ssh-target" {
			return createSSHTarget(c, &s, *stateFile, *name)
		}
		if args[0] == "pool-builder" {
			return createPoolBuilder(c, &s, *stateFile)
		}
		if args[0] == "builder-ready" {
			return poolBuilderReady(c, &s, *within)
		}
		if args[0] == "k8s-api-credential" {
			return setK8sAPICredential(c, &s, *onTarget, *apiServer, *tokenFile, *caFile)
		}
		if args[0] == "target-ready" {
			if *onTarget == "" {
				*onTarget = s.Target
			}
			return targetReady(c, &s, *onTarget, *within)
		}
		if args[0] == "k8s-tunnel-outage" {
			return tunnelOutage(c, &s, m2Options{Exec: "k8s", KubeContext: *kubeContext, Target: *onTarget}, *deployment, *outage)
		}
		if args[0] == "k8s-api-revoke" {
			return revokeK8sAPIToken(c, &s, m2Options{Exec: "k8s", KubeContext: *kubeContext, Target: *onTarget}, *rbacOut, *apiServer)
		}
		if args[0] == "m2" {
			return verifyM2(c, &s, m2Options{Exec: *execMode, KubeContext: *kubeContext, Target: *onTarget, SkipRebuild: *skipRebuild, ExecHost: *execHost})
		}
		if args[0] == "bench" {
			return benchE2E(c, &s, *samples, *trigger, *path, *out)
		}
		return verify(c, &s, *checkEgress || *m1b, *m1b)
	}
	usage()
	return nil
}

// firstLogin 用初始密码登录并修改密码（首次登录必须改密），返回新密码。
func firstLogin(c *client, email, initial string) (string, error) {
	tok, err := c.login(email, initial)
	if err != nil {
		return "", err
	}
	pw := newPassword()
	r := c.call(http.MethodPut, "/me/password", map[string]any{"current_password": initial, "new_password": pw}, as(tok, ""))
	if err := expect("change initial password of "+email, r, http.StatusNoContent, ""); err != nil {
		return "", err
	}
	return pw, nil
}

// createTenant 由超级管理员创建租户与首个租户管理员，并完成管理员的首次登录。
func createTenant(c *client, super, slug string) (adminEmail, adminPassword string, err error) {
	adminEmail = "admin-" + slug + "@e2e.test"
	r := c.call(http.MethodPost, "/tenants", map[string]any{
		"name": "E2E " + slug, "slug": slug, "admin": map[string]any{"email": adminEmail, "name": "Admin " + slug},
	}, as(super, ""))
	if err := expect("create tenant "+slug, r, http.StatusCreated, ""); err != nil {
		return "", "", err
	}
	admin, _ := r.body["admin"].(map[string]any)
	initial, _ := admin["initial_password"].(string)
	if initial == "" {
		return "", "", errors.New("create tenant: no initial password for the new admin (is the server in production mode with mail?)")
	}
	adminPassword, err = firstLogin(c, adminEmail, initial)
	return adminEmail, adminPassword, err
}

func prepare(c *client, stateFile, image string, features []string, mailpit, superEmail, targetType, sandboxLevel string, pool, tenantBuilder bool, initial string) error {
	s := e2eState{SuperEmail: superEmail}
	suffix := randHex(3)

	step("super admin first login")
	var err error
	if s.SuperPassword, err = firstLogin(c, superEmail, initial); err != nil {
		return err
	}
	super, err := c.login(superEmail, s.SuperPassword)
	if err != nil {
		return err
	}

	step("super admin creates tenants and their first admins")
	s.Tenant = "e2e-" + suffix
	if s.AdminEmail, s.AdminPassword, err = createTenant(c, super, s.Tenant); err != nil {
		return err
	}
	s.OtherTenant = "other-" + suffix
	if s.OtherEmail, s.OtherPassword, err = createTenant(c, super, s.OtherTenant); err != nil {
		return err
	}
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}

	step("tenant admin creates a project")
	r := c.call(http.MethodPost, "/projects", map[string]any{"name": "Payments", "slug": "payments"}, as(admin, s.Tenant))
	if err := expect("create project", r, http.StatusCreated, ""); err != nil {
		return err
	}
	s.Project = r.str("id")

	step("tenant admin invites a member into the project; the member accepts from the email")
	s.MemberEmail = "member-" + suffix + "@e2e.test"
	r = c.call(http.MethodPost, "/tenants/"+s.Tenant+"/members",
		map[string]any{"email": s.MemberEmail, "role": "member", "project_ids": []string{s.Project}}, as(admin, ""))
	if err := expect("invite member", r, http.StatusCreated, ""); err != nil {
		return err
	}
	token, err := invitationToken(mailpit, s.MemberEmail)
	if err != nil {
		return err
	}
	s.MemberPass = newPassword()
	r = c.call(http.MethodPost, "/invitations:accept", map[string]any{"token": token, "name": "Member", "password": s.MemberPass})
	if err := expect("accept invitation", r, http.StatusCreated, ""); err != nil {
		return err
	}

	step("super admin registers the Runtime version")
	r = c.call(http.MethodPost, "/runtimes", map[string]any{
		"version": "e2e-" + suffix, "image": image, "t3_version": "e2e", "features": features,
	}, as(super, ""))
	if err := expect("create runtime", r, http.StatusCreated, ""); err != nil {
		return err
	}
	rv := r.str("id")
	if err := expect("runtime :publish", c.call(http.MethodPost, "/runtimes/"+rv+":publish", nil, as(super, "")), http.StatusOK, ""); err != nil {
		return err
	}
	// 验证门禁（M5 V3）：这次运行本身就在验证该 Runtime，以带原因的强制方式设为默认。
	if err := expect("runtime :set-default", c.call(http.MethodPost, "/runtimes/"+rv+":set-default",
		map[string]any{"force": true, "reason": "e2e run verifies this Runtime end to end"}, as(super, "")), http.StatusOK, ""); err != nil {
		return err
	}

	step("tenant admin configures a model provider")
	r = c.call(http.MethodPost, "/model-providers", map[string]any{
		"type": "anthropic", "name": "E2E", "base_url": "https://llm.e2e.invalid", "api_key": "e2e-" + randHex(8),
		"models": []map[string]any{{"slug": "e2e-model"}},
	}, as(admin, s.Tenant))
	if err := expect("create model provider", r, http.StatusCreated, ""); err != nil {
		return err
	}

	// Docker 目标的默认规格已允许 Docker，只有要求更高的沙箱等级（gVisor，M5 G）时才需要改。
	if targetType == "kubernetes" || targetType == "sandbox" || targetType == "ssh" || sandboxLevel != "standard" {
		step("tenant admin allows only " + targetType + " in every instance class (sandbox " + sandboxLevel + ")")
		if err := allowTargetType(c, as(admin, s.Tenant), targetType, sandboxLevel); err != nil {
			return err
		}
	}
	if targetType == "sandbox" {
		return prepareSandbox(c, admin, &s, stateFile)
	}
	owner := as(admin, s.Tenant)
	if pool {
		// 平台资源池（M6 R）：超级管理员在系统租户中接入机器，再分配给 e2e 租户；实例至少运行在 gVisor 中。
		if targetType != "docker" && targetType != "kubernetes" {
			return errors.New("--pool needs a docker or kubernetes target")
		}
		owner = as(super, poolTenant)
		step("super admin connects a " + targetType + " machine in the platform pool")
	} else {
		step("tenant admin connects a " + targetType + " machine")
	}
	r = c.call(http.MethodPost, "/targets", map[string]any{"name": "local-" + targetType, "type": targetType}, owner)
	if err := expect("create target", r, http.StatusCreated, ""); err != nil {
		return err
	}
	s.Target = r.str("id")
	if pool {
		s.Pool = true
		if r.str("min_sandbox_level") != "gvisor" {
			return fmt.Errorf("pool target must require gvisor, got %q", r.str("min_sandbox_level"))
		}
		step("super admin grants the pool machine to the tenant")
		tenantID := c.call(http.MethodGet, "/tenants/"+s.Tenant, nil, as(admin, "")).str("id")
		if err := expect("grant pool machine", c.call(http.MethodPost, "/pool-grants",
			map[string]any{"target_id": s.Target, "tenant_id": tenantID}, as(super, "")), http.StatusCreated, ""); err != nil {
			return err
		}
		if err := expectPoolVisibility(c, as(admin, s.Tenant), as(super, s.OtherTenant), s.Target); err != nil {
			return err
		}
	}
	if tenantBuilder {
		if pool || targetType != "docker" {
			return errors.New("--tenant-builder needs a docker target outside the pool")
		}
		step("super admin lets the machine build the tenant's custom images (build_enabled)")
		if err := enableTenantBuilder(c, as(super, s.Tenant), s.Target); err != nil {
			return err
		}
	}
	r = c.call(http.MethodPost, "/targets/"+s.Target+"/registration-tokens", nil, owner)
	if err := expect("registration token", r, http.StatusCreated, ""); err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	if err := os.WriteFile(stateFile, b, 0o600); err != nil {
		return err
	}
	parse := registerArgs
	if targetType == "kubernetes" {
		parse = helmArgs
	}
	args, err := parse(r.str("install_command"))
	if err != nil {
		return err
	}
	// E2E 注册通过 stdin 把一次性令牌交给 Node Agent，避免令牌进入 docker/opengent-node 的进程参数。
	tokenFile := stateFile + ".node-token"
	if err := writeNodeToken(tokenFile, r.str("token")); err != nil {
		return err
	}
	// 标准输出只有 opengent-node register（或 helm）的参数，供脚本执行注册。
	fmt.Println(args)
	return nil
}

// enableTenantBuilder 让租户机器兼作本租户的构建机（只有超级管理员可以设置，部署需要 image_build.allow_tenant_builders；
// 同一主机只能运行一套 Node Agent，e2e 用它在接入的 Docker 机器上构建自定义镜像）。
func enableTenantBuilder(c *client, super opt, target string) error {
	return expect("enable tenant builder", c.call(http.MethodPatch, "/targets/"+target, map[string]any{"build_enabled": true}, super), http.StatusOK, "")
}

// createPoolBuilder 由超级管理员在资源池租户中接入一台 Docker 机器作为独立构建机（E2E_IMAGE_BUILDS=pool）：令牌写到
// <state>.builder-token（0600），标准输出只有 opengent-node register 的参数；接入后由 builder-ready 设为 role=builder。
func createPoolBuilder(c *client, s *e2eState, stateFile string) error {
	super, err := c.login(s.SuperEmail, s.SuperPassword)
	if err != nil {
		return err
	}
	step("super admin connects a docker machine in the platform pool as the image builder")
	owner := as(super, poolTenant)
	r := c.call(http.MethodPost, "/targets", map[string]any{"name": "pool-builder", "type": "docker"}, owner)
	if err := expect("create builder target", r, http.StatusCreated, ""); err != nil {
		return err
	}
	s.Builder = r.str("id")
	r = c.call(http.MethodPost, "/targets/"+s.Builder+"/registration-tokens", nil, owner)
	if err := expect("builder registration token", r, http.StatusCreated, ""); err != nil {
		return err
	}
	args, err := registerArgs(r.str("install_command"))
	if err != nil {
		return err
	}
	if err := writeNodeToken(stateFile+".builder-token", r.str("token")); err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	if err := os.WriteFile(stateFile, b, 0o600); err != nil {
		return err
	}
	fmt.Println(args)
	return nil
}

// poolBuilderReady 等资源池构建机就绪后设为 role=builder（之后不参与实例调度）。
func poolBuilderReady(c *client, s *e2eState, within time.Duration) error {
	super, err := c.login(s.SuperEmail, s.SuperPassword)
	if err != nil {
		return err
	}
	owner := as(super, poolTenant)
	if err := wait("builder "+s.Builder+" ready", within, func() (bool, string) {
		st := c.call(http.MethodGet, "/targets/"+s.Builder, nil, owner).str("status")
		return st == "ready", st
	}); err != nil {
		return err
	}
	step("super admin marks the pool machine as the image builder (role=builder)")
	r := c.call(http.MethodPatch, "/targets/"+s.Builder, map[string]any{"role": "builder"}, owner)
	if err := expect("set builder role", r, http.StatusOK, ""); err != nil {
		return err
	}
	if r.str("role") != "builder" {
		return fmt.Errorf("builder role not set: %v", r.body)
	}
	return nil
}

// poolTenant 是平台资源池的系统租户（M6 R）。
const poolTenant = "platform-pool"

// expectPoolVisibility 校验分配后的资源池机器：本租户只读可见（带资源池标记、不显示节点），其他租户看不到。
func expectPoolVisibility(c *client, tenant, other opt, target string) error {
	r := c.call(http.MethodGet, "/targets/"+target, nil, tenant)
	if err := expect("tenant reads the pool machine", r, http.StatusOK, ""); err != nil {
		return err
	}
	if r.body["pool"] != true {
		return fmt.Errorf("pool machine must carry the pool marker: %v", r.body)
	}
	if err := expect("tenant cannot modify the pool machine", c.call(http.MethodPatch, "/targets/"+target,
		map[string]any{"name": "mine"}, tenant), http.StatusNotFound, "NOT_FOUND"); err != nil {
		return err
	}
	return expect("other tenant cannot see the pool machine", c.call(http.MethodGet, "/targets/"+target, nil, other), http.StatusNotFound, "NOT_FOUND")
}

func writeNodeToken(path, token string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // 固定为仅所有者可读写
	if err != nil {
		return err
	}
	if _, err = f.WriteString(token); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	if err = f.Close(); err != nil {
		_ = os.Remove(path)
	}
	return err
}

// registerArgs 从安装命令中取出 opengent-node register 接受的参数。
func registerArgs(install string) (string, error) {
	keep := map[string]bool{"--enroll": true, "--hub": true, "--server-name": true, "--ca-fingerprint": true}
	_, rest, _ := strings.Cut(install, "bash -s -- ")
	f := strings.Fields(rest)
	var out []string
	for i := 0; i+1 < len(f); i++ {
		if keep[f[i]] {
			value := strings.TrimSuffix(strings.TrimPrefix(f[i+1], "'"), "'")
			value = strings.ReplaceAll(value, `'"'"'`, `'`)
			out = append(out, f[i], value)
			delete(keep, f[i])
			i++
		}
	}
	if len(keep) != 0 {
		return "", fmt.Errorf("install command is missing node registration arguments: %v", keep)
	}
	return strings.Join(append(out, "--token-stdin"), " "), nil
}

// helmArgs 从 K8s 安装命令中取出 Operator Chart 的平台参数（注册令牌由脚本经 --set-file 从令牌文件传入）。
func helmArgs(install string) (string, error) {
	keys := []string{"platform.enrollAddr", "platform.hubAddr", "platform.serverName", "platform.caFingerprint"}
	f := strings.Fields(install)
	var out []string
	for _, k := range keys {
		found := false
		for i := 0; i+1 < len(f); i++ {
			if f[i] == "--set-string" && strings.HasPrefix(f[i+1], k+"=") {
				value := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(f[i+1], k+"="), "'"), "'")
				out = append(out, "--set-string", k+"="+value)
				found = true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("install command is missing %s", k)
		}
	}
	return strings.Join(out, " "), nil
}

// prepareSandbox 接入本机的 OpenSandbox 作为沙箱平台目标（M2 完成标准第 5 项）：Endpoint 与 API Key 取自环境变量
// OPENGENT_E2E_SANDBOX_ENDPOINT / OPENGENT_E2E_SANDBOX_KEY（Key 不进入进程参数），保存后立即校验。
// OPENGENT_E2E_SANDBOX_EGRESS_POLICY=cluster 时出站的网络层限制由集群执行（OpenSandbox 的 gVisor 运行时）。
func prepareSandbox(c *client, admin string, s *e2eState, stateFile string) error {
	endpoint, key := os.Getenv("OPENGENT_E2E_SANDBOX_ENDPOINT"), os.Getenv("OPENGENT_E2E_SANDBOX_KEY")
	if endpoint == "" || key == "" {
		return errors.New("set OPENGENT_E2E_SANDBOX_ENDPOINT and OPENGENT_E2E_SANDBOX_KEY for --target-type sandbox")
	}
	step("tenant admin connects an OpenSandbox platform")
	r := c.call(http.MethodPost, "/targets", map[string]any{"name": "local-opensandbox", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": endpoint, "max_concurrency": 5,
		"egress_policy": cmp.Or(os.Getenv("OPENGENT_E2E_SANDBOX_EGRESS_POLICY"), "sandbox"),
	}}, as(admin, s.Tenant))
	if err := expect("create sandbox target", r, http.StatusCreated, ""); err != nil {
		return err
	}
	s.Target = r.str("id")
	r = c.call(http.MethodPut, "/targets/"+s.Target+"/sandbox-credential", map[string]any{"api_key": key}, as(admin, s.Tenant))
	if err := expect("sandbox credential", r, http.StatusOK, ""); err != nil {
		return err
	}
	if chk, _ := r.body["check"].(map[string]any); chk["ok"] != true {
		return errors.New("sandbox credential check failed")
	}
	b, _ := json.Marshal(s)
	return os.WriteFile(stateFile, b, 0o600)
}

// createSSHTarget 创建一个 SSH 主机目标（M4 S4 安装验收）：实例规格同时允许 Docker 与 SSH，签发注册令牌写到
// <state>.<目标>.node-token，标准输出为 "目标 ID<TAB>opengent-node register 参数"。
func createSSHTarget(c *client, s *e2eState, stateFile, name string) error {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	o := as(admin, s.Tenant)
	if name == "" {
		name = "ssh-" + randHex(3)
	}
	r := c.call(http.MethodPost, "/targets", map[string]any{"name": name, "type": "ssh"}, o)
	if err := expect("create ssh target", r, http.StatusCreated, ""); err != nil {
		return err
	}
	id := r.str("id")
	classes := c.call(http.MethodGet, "/instance-classes", nil, o)
	if err := expect("list instance classes", classes, http.StatusOK, ""); err != nil {
		return err
	}
	items, _ := classes.body["items"].([]any)
	for _, it := range items {
		cls, ok := it.(map[string]any)
		if !ok || cls == nil {
			return errors.New("instance class list contains an invalid item")
		}
		types := map[string]bool{"ssh": true}
		if list, ok := cls["allowed_target_types"].([]any); ok {
			for _, t := range list {
				if ts, ok := t.(string); ok {
					types[ts] = true
				}
			}
		}
		allowed := make([]string, 0, len(types))
		for t := range types {
			allowed = append(allowed, t)
		}
		cls["allowed_target_types"] = allowed
		cls["sandbox_level"] = "standard"
		cid, _ := cls["id"].(string)
		if err := expect("update instance class "+cid, c.call(http.MethodPut, "/instance-classes/"+cid, cls, o), http.StatusOK, ""); err != nil {
			return err
		}
	}
	rt := c.call(http.MethodPost, "/targets/"+id+"/registration-tokens", nil, o)
	if err := expect("registration token", rt, http.StatusCreated, ""); err != nil {
		return err
	}
	args, err := registerArgs(rt.str("install_command"))
	if err != nil {
		return err
	}
	if err := writeNodeToken(stateFile+"."+id+".node-token", rt.str("token")); err != nil {
		return err
	}
	fmt.Printf("%s\t%s\n", id, args)
	return nil
}

// allowTargetType 让租户的全部实例规格只允许指定类型的目标（默认规格只允许 Docker），并设置沙箱等级。
func allowTargetType(c *client, o opt, targetType, sandboxLevel string) error {
	r := c.call(http.MethodGet, "/instance-classes", nil, o)
	if err := expect("list instance classes", r, http.StatusOK, ""); err != nil {
		return err
	}
	items, _ := r.body["items"].([]any)
	for _, it := range items {
		cls, ok := it.(map[string]any)
		if !ok || cls == nil {
			return errors.New("instance class list contains an invalid item")
		}
		cls["allowed_target_types"] = []string{targetType}
		cls["sandbox_level"] = sandboxLevel
		id, _ := cls["id"].(string)
		if err := expect("update instance class "+id, c.call(http.MethodPut, "/instance-classes/"+id, cls, o), http.StatusOK, ""); err != nil {
			return err
		}
	}
	return nil
}

// invitationToken 从 Mailpit 中读取发给 email 的邀请邮件，取出链接中的令牌。
func invitationToken(mailpit, email string) (string, error) {
	mc := newClient(mailpit)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		r := mc.do(http.MethodGet, "/api/v1/search?query="+url.QueryEscape("to:"+email), nil)
		if msgs, _ := r.body["messages"].([]any); len(msgs) > 0 {
			message, ok := msgs[0].(map[string]any)
			if !ok {
				return "", errors.New("invitation search returned an invalid message")
			}
			id, _ := message["ID"].(string)
			if id == "" {
				return "", errors.New("invitation search returned a message without an id")
			}
			m := mc.do(http.MethodGet, "/api/v1/message/"+id, nil)
			text, _ := m.body["Text"].(string)
			if _, after, ok := strings.Cut(text, "#token="); ok {
				fields := strings.Fields(after)
				if len(fields) == 0 {
					return "", errors.New("invitation email has an empty token link")
				}
				return url.QueryUnescape(fields[0])
			}
			return "", errors.New("invitation email has no token link")
		}
		time.Sleep(time.Second)
	}
	return "", fmt.Errorf("no invitation email for %s in Mailpit", email)
}

// wait 反复执行 cond 直到返回 true 或超时。
func wait(what string, timeout time.Duration, cond func() (bool, string)) error {
	deadline := time.Now().Add(timeout)
	last := ""
	for time.Now().Before(deadline) {
		ok, state := cond()
		if ok {
			return nil
		}
		if state != last {
			step("  %s: %s", what, state)
			last = state
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("timed out waiting for %s (last: %s)", what, last)
}

// benchE2E 在 prepare 准备好的环境中创建一个实例，测量休眠与唤醒耗时（M1b L5），结束后删除实例。
func benchE2E(c *client, s *e2eState, samples int, trigger, path, out string) error {
	member, err := c.login(s.MemberEmail, s.MemberPass)
	if err != nil {
		return err
	}
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	step("bench: member creates an instance")
	r := c.call(http.MethodPost, "/instances", map[string]any{"name": "bench", "project_id": s.Project}, as(member, s.Tenant))
	if err := expect("create instance", r, http.StatusAccepted, ""); err != nil {
		return err
	}
	inst, _ := r.body["instance"].(map[string]any)
	id, _ := inst["id"].(string)
	defer func() {
		_ = c.call(http.MethodDelete, "/instances/"+id+"?force=true", nil, as(admin, s.Tenant))
	}()
	if err := wait("instance", 10*time.Minute, func() (bool, string) {
		r := c.call(http.MethodGet, "/instances/"+id, nil, as(member, s.Tenant))
		return r.str("state") == "running", r.str("state")
	}); err != nil {
		return err
	}
	b := &bencher{c: c, email: s.MemberEmail, password: s.MemberPass, tenant: s.Tenant, id: id, path: path}
	return runBench(b, samples, trigger, out)
}

func verify(c *client, s *e2eState, checkEgress, m1b bool) error {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	member, err := c.login(s.MemberEmail, s.MemberPass)
	if err != nil {
		return err
	}
	super, err := c.login(s.SuperEmail, s.SuperPassword)
	if err != nil {
		return err
	}
	other, err := c.login(s.OtherEmail, s.OtherPassword)
	if err != nil {
		return err
	}

	step("node becomes ready")
	if err := wait("node", 3*time.Minute, func() (bool, string) {
		if s.Pool {
			// 使用资源池的租户只看到机器的状态，看不到节点。
			st := c.call(http.MethodGet, "/targets/"+s.Target, nil, as(admin, s.Tenant)).str("status")
			return st == "ready", st
		}
		r := c.call(http.MethodGet, "/targets/"+s.Target+"/nodes", nil, as(admin, s.Tenant))
		items, _ := r.body["items"].([]any)
		if len(items) == 0 {
			return false, "not registered"
		}
		node, ok := items[0].(map[string]any)
		if !ok {
			return false, "invalid node response"
		}
		st, _ := node["status"].(string)
		return st == "ready", st
	}); err != nil {
		return err
	}

	step("member creates an instance in the project")
	r := c.call(http.MethodPost, "/instances", map[string]any{"name": "e2e", "project_id": s.Project}, as(member, s.Tenant))
	if err := expect("create instance", r, http.StatusAccepted, ""); err != nil {
		return err
	}
	inst, _ := r.body["instance"].(map[string]any)
	id, _ := inst["id"].(string)
	if err := wait("instance", 5*time.Minute, func() (bool, string) {
		r := c.call(http.MethodGet, "/instances/"+id, nil, as(member, s.Tenant))
		st := r.str("state")
		if st == "failed" {
			st += " " + r.str("status_reason") + " " + r.str("status_message")
		}
		return st == "running", st
	}); err != nil {
		return err
	}
	if s.Pool {
		step("the pool instance runs in gVisor")
		out, err := osexec.Command("docker", "inspect", "--format", "{{.HostConfig.Runtime}}", "og-"+id).Output() //nolint:gosec // 测试工具，固定命令与实例 ID
		if err != nil {
			return fmt.Errorf("inspect pool instance: %w", err)
		}
		if rt := strings.TrimSpace(string(out)); rt != "runsc" {
			return fmt.Errorf("pool instance must run with runsc, got %q", rt)
		}
	}

	step("member connects: pairing credential and instance address")
	r = c.call(http.MethodPost, "/instances/"+id+":connect", nil, as(member, s.Tenant))
	if err := expect("connect", r, http.StatusOK, ""); err != nil {
		return err
	}
	envURL, err := url.Parse(r.str("environment_url"))
	if err != nil || !strings.HasPrefix(envURL.Host, id+".") || !strings.Contains(r.str("pairing_url"), "/pair#token=") {
		return errors.New("connect returned an unexpected address")
	}
	ih := envURL.Host

	step("member reaches the runtime through the gateway with a one-time ticket and the og_gw cookie")
	ticket := func() (string, error) {
		r := c.call(http.MethodPost, "/instances/"+id+"/gateway-tickets", nil, as(member, s.Tenant))
		return r.str("ticket"), expect("gateway ticket", r, http.StatusCreated, "")
	}
	t1, err := ticket()
	if err != nil {
		return err
	}
	r = c.do(http.MethodGet, "/_og/session?og_ticket="+url.QueryEscape(t1)+"&return_to=%2F", nil, host(ih))
	if err := expect("establish og_gw", r, http.StatusFound, ""); err != nil {
		return err
	}
	var session string
	for _, ck := range (&http.Response{Header: r.header}).Cookies() {
		if ck.Name == "og_gw" {
			session = ck.Value
		}
	}
	if session == "" {
		return errors.New("og_gw cookie was not set")
	}
	cookie := header("Cookie", "og_gw="+session)
	r = c.do(http.MethodGet, "/api/ping", nil, host(ih), cookie)
	if err := expect("request through the gateway", r, http.StatusOK, ""); err != nil {
		return err
	}
	if r.body["t3"] != true || r.body["platform_auth"] != false {
		return errors.New("runtime response or credential stripping is wrong")
	}
	r = c.do(http.MethodGet, "/api/ping", nil, host(ih), header("X-OpenGent-Authorization", "Bearer "+member))
	if err := expect("request with the platform header", r, http.StatusOK, ""); err != nil {
		return err
	}

	step("security matrix")
	if err := expect("ticket replay", c.do(http.MethodGet, "/_og/session?og_ticket="+url.QueryEscape(t1), nil, host(ih)), http.StatusUnauthorized, "UNAUTHENTICATED"); err != nil {
		return err
	}
	checks := []struct {
		what   string
		r      response
		status int
		code   string
	}{
		{"tenant admin cannot :connect another member's instance", c.call(http.MethodPost, "/instances/"+id+":connect", nil, as(admin, s.Tenant)), 403, "PERMISSION_DENIED"},
		{"super admin cannot :connect another member's instance", c.call(http.MethodPost, "/instances/"+id+":connect", nil, as(super, s.Tenant)), 403, "PERMISSION_DENIED"},
		{"tenant admin cannot enter the instance through the gateway", c.do(http.MethodGet, "/", nil, host(ih), header("X-OpenGent-Authorization", "Bearer "+admin)), 404, "NOT_FOUND"},
		{"other tenant cannot see the instance", c.call(http.MethodGet, "/instances/"+id, nil, as(other, s.OtherTenant)), 404, "NOT_FOUND"},
		{"other tenant cannot use this tenant", c.call(http.MethodGet, "/instances/"+id, nil, as(other, s.Tenant)), 404, "NOT_FOUND"},
		{"other tenant cannot enter the instance", c.do(http.MethodGet, "/", nil, host(ih), header("X-OpenGent-Authorization", "Bearer "+other)), 404, "NOT_FOUND"},
		{"cookie-only state change from a foreign origin is rejected", c.do(http.MethodPost, "/api/rpc", nil, host(ih), cookie, header("Origin", "http://evil.example")), 403, "PERMISSION_DENIED"},
		{"cookie-only state change without origin is rejected", c.do(http.MethodPost, "/api/rpc", nil, host(ih), cookie), 403, "PERMISSION_DENIED"},
		{"anonymous access to the instance", c.do(http.MethodGet, "/", nil, host(ih)), 401, "UNAUTHENTICATED"},
		{"member cannot delete immediately", c.call(http.MethodDelete, "/instances/"+id+"?force=true", nil, as(member, s.Tenant)), 403, "PERMISSION_DENIED"},
	}
	for _, ck := range checks {
		if err := expect(ck.what, ck.r, ck.status, ck.code); err != nil {
			return err
		}
		step("  ok: %s", ck.what)
	}

	if checkEgress {
		if err := verifySecrets(c, member, s.Tenant, id); err != nil {
			return err
		}
		if err := verifyCapabilities(c, admin, s.Tenant, id); err != nil {
			return err
		}
		if err := verifyEgress(c, member, s.Tenant, id); err != nil {
			return err
		}
	}

	if m1b {
		if err := verifyM1b(&m1bEnv{
			c: c, s: s, super: super, admin: admin, member: member, other: other,
			instanceID: id, instanceHost: ih, ownerCookie: cookie,
		}); err != nil {
			return err
		}
	}

	step("delete: grace period, then immediate purge by the tenant admin")
	if err := expect("delete instance", c.call(http.MethodDelete, "/instances/"+id, nil, as(member, s.Tenant)), http.StatusAccepted, ""); err != nil {
		return err
	}
	// 释放计算资源的操作完成前，立即删除返回 OPERATION_IN_PROGRESS，重试直到被接受。
	if err := wait("immediate delete accepted", 2*time.Minute, func() (bool, string) {
		r := c.call(http.MethodDelete, "/instances/"+id+"?force=true", nil, as(admin, s.Tenant))
		return r.status == http.StatusAccepted, fmt.Sprintf("HTTP %d %s", r.status, r.code())
	}); err != nil {
		return err
	}
	if err := wait("purge", 3*time.Minute, func() (bool, string) {
		r := c.call(http.MethodGet, "/instances/"+id, nil, as(admin, s.Tenant))
		return r.status == http.StatusNotFound, r.str("state")
	}); err != nil {
		return err
	}
	step("M1a end-to-end flow passed")
	return nil
}

// verifySecrets 检查成员级密钥的注入（M1b G4）：绑定并重启后，密钥出现在实例内归 agent 所有的 tmpfs 中（0400），
// 不在持久卷上。需要本机的 docker 命令。
func verifySecrets(c *client, member, tenant, instanceID string) error {
	step("secrets: a bound member secret is written to the instance tmpfs")
	value := "e2e-secret-" + randHex(8)
	r := c.call(http.MethodPost, "/secrets", map[string]any{
		"scope": "user", "name": "e2e-token", "type": "env", "env_name": "E2E_TOKEN", "value": value,
	}, as(member, tenant))
	if err := expect("create secret", r, http.StatusCreated, ""); err != nil {
		return err
	}
	if strings.Contains(string(r.raw), value) {
		return errors.New("the secret value was returned by the API")
	}
	secretID := r.str("id")
	if err := expect("bind secret", c.call(http.MethodPut, "/instances/"+instanceID+"/secret-bindings",
		map[string]any{"secret_ids": []string{secretID}}, as(member, tenant)), http.StatusOK, ""); err != nil {
		return err
	}
	if err := expect("restart", c.call(http.MethodPost, "/instances/"+instanceID+":restart", nil, as(member, tenant)), http.StatusAccepted, ""); err != nil {
		return err
	}
	exec := func(user string, args ...string) (string, error) {
		cmd := osexec.Command("docker", append([]string{"exec", "-u", user, "og-" + instanceID}, args...)...) //nolint:gosec // 测试工具，固定命令与实例 ID
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if err := wait("secret file", 2*time.Minute, func() (bool, string) {
		out, err := exec("10001", "cat", "/run/opengent/secrets/e2e-token")
		if err != nil {
			return false, truncate(out, 120)
		}
		return out == value, "content differs"
	}); err != nil {
		return err
	}
	if out, _ := exec("10001", "stat", "-c", "%a %u", "/run/opengent/secrets/e2e-token"); out != "400 10001" {
		return fmt.Errorf("secret file mode/owner: %q", out)
	}
	if out, _ := exec("0", "sh", "-c", "grep ' /run/opengent/secrets ' /proc/mounts"); !strings.Contains(out, "tmpfs") {
		return fmt.Errorf("the secrets directory must be a tmpfs: %q", out)
	}
	// 其他用户（Runtime Agent 的 og-runtime）读不到。
	if _, err := exec("10002", "cat", "/run/opengent/secrets/e2e-token"); err == nil {
		return errors.New("og-runtime must not read the agent's secrets")
	}
	step("  ok: the secret is in /run/opengent/secrets (tmpfs, 0400, agent only)")
	// 撤销密钥，恢复实例原状。
	return expect("delete secret", c.call(http.MethodDelete, "/secrets/"+secretID, nil, as(member, tenant)), http.StatusNoContent, "")
}

// verifyCapabilities 检查 Skill 与 MCP 的下发（M1b S2）：租户管理员新增 Skill（上传 zip）与 MCP Server 后，推送到运行中的实例，
// og-init 以 agent 身份写入 Claude Code 与 Codex 的 Skill 目录与配置中的托管段。e2e 的 Runtime 镜像没有 Agent 命令行，
// 插件安装由 adapter 的 agentcli 测试用真实命令验证。
func verifyCapabilities(c *client, admin, tenant, instanceID string) error {
	step("capabilities: a tenant skill and MCP server are delivered to the running instance")
	r := c.call(http.MethodPost, "/skills", map[string]any{"scope": "tenant", "name": "e2e-review"}, as(admin, tenant))
	if err := expect("create skill", r, http.StatusCreated, ""); err != nil {
		return err
	}
	skill := r.str("id")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, _ := zw.Create("SKILL.md")
	_, _ = fw.Write([]byte("---\nname: e2e-review\ndescription: e2e\n---\nreview carefully\n"))
	if err := zw.Close(); err != nil {
		return err
	}
	if err := expect("upload skill", c.call(http.MethodPost, "/skills/"+skill+"/versions", rawBody{"application/zip", buf.Bytes()}, as(admin, tenant)),
		http.StatusCreated, ""); err != nil {
		return err
	}
	r = c.call(http.MethodPost, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "e2e-fs", "kind": "stdio",
		"stdio": map[string]any{
			"command": "npx", "args": []string{"-y", "@modelcontextprotocol/server-filesystem@2025.8.21", "/workspace"},
			"env": []map[string]any{{"name": "MODE", "value": "ro"}},
		},
	}, as(admin, tenant))
	if err := expect("create mcp server", r, http.StatusCreated, ""); err != nil {
		return err
	}
	mcp := r.str("id")
	cat := func(path string) (string, error) {
		out, err := osexec.Command("docker", "exec", "-u", "10001", "og-"+instanceID, "cat", path).CombinedOutput() //nolint:gosec // 测试工具
		return string(out), err
	}
	// 新增 Skill 与 MCP 各触发一次推送，等到两者都已写入。
	checks := []struct{ path, want string }{
		{"/home/agent/.claude/skills/e2e-review/SKILL.md", "review carefully"},
		{"/home/agent/.codex/skills/e2e-review/SKILL.md", "review carefully"},
		{"/home/agent/.claude.json", `"e2e-fs"`},
		{"/home/agent/.codex/config.toml", "[mcp_servers.e2e-fs]"},
	}
	if err := wait("skill and mcp delivered", 2*time.Minute, func() (bool, string) {
		for _, check := range checks {
			out, err := cat(check.path)
			if err != nil || !strings.Contains(out, check.want) {
				return false, check.path + ": " + truncate(out, 120)
			}
		}
		return true, ""
	}); err != nil {
		return err
	}
	step("  ok: skill in ~/.claude/skills and ~/.codex/skills, MCP in ~/.claude.json and ~/.codex/config.toml")
	// 删除后推送：托管条目移除。
	for _, path := range []string{"/skills/" + skill, "/mcp-servers/" + mcp} {
		if err := expect("delete "+path, c.call(http.MethodDelete, path, nil, as(admin, tenant)), http.StatusNoContent, ""); err != nil {
			return err
		}
	}
	if err := wait("managed entries removed", 2*time.Minute, func() (bool, string) {
		_, skillErr := cat("/home/agent/.claude/skills/e2e-review/SKILL.md")
		cfg, _ := cat("/home/agent/.codex/config.toml")
		return skillErr != nil && !strings.Contains(cfg, "e2e-fs"), "still present"
	}); err != nil {
		return err
	}
	step("  ok: deleted entries are removed from the instance")
	return nil
}

// verifyEgress 在实例容器中检查出站代理（需求文档 §8.6.7；M1b N2）：默认预设中的域名解析到代理地址（说明策略已下发），
// 白名单外的域名解析失败，直连 IP 与云元数据地址无路由。需要本机的 docker 命令（e2e 与 Node Agent 同机）。
func verifyEgress(c *client, member, tenant, instanceID string) error {
	step("egress: DNS through the proxy, direct addresses blocked")
	exec := func(args ...string) (string, error) {
		cmd := osexec.Command("docker", append([]string{"exec", "og-" + instanceID}, args...)...) //nolint:gosec // 测试工具，参数为固定命令与实例 ID
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := osexec.Command("docker", "inspect", "--format", "{{index .HostConfig.DNS 0}}", "og-"+instanceID).Output() //nolint:gosec // 同上
	if err != nil {
		return fmt.Errorf("read the instance's DNS server: %w", err)
	}
	proxy := strings.TrimSpace(string(out))
	var last string
	if err := wait("allowed domain resolves to the proxy", 90*time.Second, func() (bool, string) {
		out, err := exec("nslookup", "github.com")
		last = out
		return err == nil && strings.Contains(out, proxy), truncate(out, 200)
	}); err != nil {
		return fmt.Errorf("egress policy was not applied: %w: %s", err, truncate(last, 300))
	}
	step("  ok: github.com (git hosting preset) resolves to the proxy")
	if out, err := exec("nslookup", "example.org"); err == nil && !strings.Contains(out, "can't find") {
		return fmt.Errorf("a domain outside the allowlist resolved: %s", truncate(out, 300))
	}
	step("  ok: example.org is not resolvable")
	// 拦截记录经代理日志 → Node Agent → 控制面，成员可以查到自己实例的记录（N5）。
	if err := wait("block record", 90*time.Second, func() (bool, string) {
		r := c.call(http.MethodGet, "/egress-blocks?instance_id="+instanceID+"&host=example.org", nil, as(member, tenant))
		items, _ := r.body["items"].([]any)
		return len(items) > 0, fmt.Sprintf("HTTP %d, %d records", r.status, len(items))
	}); err != nil {
		return err
	}
	step("  ok: the blocked lookup is listed in /egress-blocks")
	for _, target := range []string{"http://1.1.1.1", "http://169.254.169.254"} {
		if _, err := exec("wget", "-q", "-T", "5", "-O", "/dev/null", target); err == nil {
			return fmt.Errorf("direct access to %s must be blocked", target)
		}
		step("  ok: %s is unreachable", target)
	}
	// 公网直连必须到达宿主机默认拒绝规则并被记录，不能只依赖容器没有默认路由造成的失败。
	probeAt := time.Now().UTC().Add(-time.Second)
	if _, err := exec("wget", "-q", "-T", "2", "-O", "/dev/null", "https://1.1.1.1"); err == nil {
		return errors.New("direct access to 1.1.1.1:443 must be blocked")
	}
	if err := wait("direct-address block record", 90*time.Second, func() (bool, string) {
		path := "/egress-blocks?instance_id=" + instanceID + "&host=1.1.1.1" +
			"&since=" + url.QueryEscape(probeAt.Format(time.RFC3339))
		r := c.call(http.MethodGet, path, nil, as(member, tenant))
		items, _ := r.body["items"].([]any)
		for _, item := range items {
			m, _ := item.(map[string]any)
			if m["reason"] == "address_not_allowed" && m["addr"] == "1.1.1.1" && m["port"] == float64(443) {
				return true, ""
			}
		}
		return false, fmt.Sprintf("HTTP %d, %d records", r.status, len(items))
	}); err != nil {
		return err
	}
	step("  ok: direct-address block for 1.1.1.1:443 is listed in /egress-blocks")
	return verifyHostUnreachable(exec, proxy)
}

// verifyHostUnreachable 检查宿主机 nftables 默认拒绝（路由模式的主隔离边界）：实例不能经网关地址主动连接宿主机上的端口。
// 在宿主机网络中起一个临时监听，先确认宿主机自身能连上，再确认实例连不上。
func verifyHostUnreachable(exec func(args ...string) (string, error), proxy string) error {
	addr, err := netip.ParseAddr(proxy)
	if err != nil || !addr.Is4() {
		return fmt.Errorf("unexpected proxy address %q", proxy)
	}
	b := addr.As4()
	b[3] = b[3] - 14 + 1 // 实例网络的网关（宿主机）是 .1，代理是 .14
	gateway := netip.AddrFrom4(b).String()
	port := "39" + randDigits(3)
	const probe = "og-e2e-host-probe"
	run := osexec.Command("docker", "run", "-d", "--rm", "--name", probe, "--network", "host", "busybox:1.36", //nolint:gosec // 测试工具，固定参数
		"nc", "-lk", "-p", port, "-e", "echo", "host-probe")
	if out, err := run.CombinedOutput(); err != nil {
		return fmt.Errorf("start the host probe: %w: %s", err, truncate(string(out), 200))
	}
	defer func() { _ = osexec.Command("docker", "rm", "-f", probe).Run() }() //nolint:gosec // 同上
	if err := wait("host probe listening", 30*time.Second, func() (bool, string) {
		out, _ := osexec.Command("docker", "exec", probe, "sh", "-c", "echo | nc -w 2 127.0.0.1 "+port).CombinedOutput() //nolint:gosec // 同上
		return strings.Contains(string(out), "host-probe"), truncate(string(out), 100)
	}); err != nil {
		return err
	}
	if out, _ := exec("sh", "-c", "echo | nc -w 3 "+gateway+" "+port); strings.Contains(out, "host-probe") {
		return fmt.Errorf("the instance reached a host port through its gateway %s (host firewall missing)", gateway)
	}
	step("  ok: host ports are unreachable from the instance (gateway %s)", gateway)
	return nil
}

func randDigits(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = '0' + b[i]%10
	}
	return string(b)
}

// splitList 拆分逗号分隔的参数，忽略空项。
func splitList(v string) []string {
	out := []string{}
	for _, f := range strings.Split(v, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
