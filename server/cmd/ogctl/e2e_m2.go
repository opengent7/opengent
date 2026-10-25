package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	osexec "os/exec"
	"strings"
	"time"
)

// m2Exec 在实例中以 agent 身份执行命令；不同目标的实现不同（K8s 的 Pod、Docker 容器、沙箱平台的容器）。
type m2Exec func(cmd string) (string, error)

// m2Options 是 M2 检查的参数。
type m2Options struct {
	// Exec 取 k8s / docker / opensandbox：在实例中执行命令的方式。
	Exec        string
	KubeContext string
	// ExecHost 是 --exec systemd 时 SSH 目标主机（user@host，经 ssh 执行 sudo nsenter）。
	ExecHost string
	// Target 非空时实例创建在该目标上（否则由调度选择）。
	Target string
	// SkipRebuild 跳过快照 / 重建往返（平台没有配置对象存储时）。
	SkipRebuild bool
}

// m2AllowedDomain 是检查前由租户管理员放行的域名（国内可达的镜像站，与测试环境到境外站点的连通性无关）。
const m2AllowedDomain = "mirrors.aliyun.com"

// m2Checks 是实例内的出站检查：租户规则放行的域名可以访问，白名单外的域名、直连 IP 与云元数据被拦截。
var m2Checks = []acceptCheck{
	{"tenant rule (" + m2AllowedDomain + ")", "curl -fsS -m 20 -o /dev/null https://" + m2AllowedDomain + "/", true, ""},
	{"domain outside the allowlist", "curl -sS -m 10 -o /dev/null https://example.org", false, ""},
	{"direct IP", "curl -sS -m 10 -o /dev/null https://1.1.1.1", false, ""},
	// -p：经代理时也用 CONNECT（沙箱实例的 CONNECT 入口不接受转发代理请求，405 也算 curl 成功）；不经代理时无效。
	{"cloud metadata", "curl -sS -p -m 5 -o /dev/null http://169.254.169.254/latest/meta-data/", false, ""},
}

// verifyM2 是 M2 端到端检查（E1）：成员在目标上创建实例，检查出站负向用例，写入家目录与 Workspace 后快照并重建
// （D-056），数据完整；休眠、唤醒后数据仍在；最后删除。实例内命令按 Exec 方式执行。
func verifyM2(c *client, s *e2eState, o m2Options) error {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	member, err := c.login(s.MemberEmail, s.MemberPass)
	if err != nil {
		return err
	}
	step("tenant admin allows %s", m2AllowedDomain)
	r := c.call(http.MethodPost, "/egress-rules", map[string]any{"domain": m2AllowedDomain, "action": "allow", "description": "e2e m2"}, as(admin, s.Tenant))
	if err := expect("create tenant rule", r, http.StatusCreated, ""); err != nil {
		return err
	}
	rule := r.str("id")
	defer func() { _ = c.call(http.MethodDelete, "/egress-rules/"+rule, nil, as(admin, s.Tenant)) }()
	body := map[string]any{"name": "m2-" + randHex(3), "project_id": s.Project}
	if o.Target != "" {
		body["target_id"] = o.Target
	}
	step("member creates an instance%s", map[bool]string{true: " on " + o.Target, false: ""}[o.Target != ""])
	r = c.call(http.MethodPost, "/instances", body, as(member, s.Tenant))
	if err := expect("create instance", r, http.StatusAccepted, ""); err != nil {
		return err
	}
	inst, _ := r.body["instance"].(map[string]any)
	id, _ := inst["id"].(string)
	state := func() string { return c.call(http.MethodGet, "/instances/"+id, nil, as(member, s.Tenant)).str("state") }
	waitState := func(want string, timeout time.Duration) error {
		var failed bool
		err := wait("instance "+want, timeout, func() (bool, string) {
			st := state()
			failed = st == "failed"
			return st == want || failed, st
		})
		if err == nil && failed {
			return fmt.Errorf("instance failed while waiting for %s", want)
		}
		return err
	}
	if err := waitState("running", 10*time.Minute); err != nil {
		return err
	}
	purged := false
	purge := func() error {
		step("delete the instance (member), then delete it immediately (admin)")
		if err := waitDeleted(c, s, member, id); err != nil {
			return err
		}
		if err := expect("immediate delete", c.call(http.MethodDelete, "/instances/"+id+"?force=true", nil, as(admin, s.Tenant)), http.StatusAccepted, ""); err != nil {
			return err
		}
		if err := wait("instance purged", 5*time.Minute, func() (bool, string) {
			r := c.call(http.MethodGet, "/instances/"+id, nil, as(admin, s.Tenant))
			return r.status == http.StatusNotFound, fmt.Sprintf("HTTP %d %s", r.status, r.str("state"))
		}); err != nil {
			return err
		}
		purged = true
		return nil
	}
	defer func() {
		if !purged {
			step("cleanup: delete the instance")
			_ = purge()
		}
	}()
	run, err := m2Executor(o, id)
	if err != nil {
		return err
	}
	// 实例刚进入 running 时 Pod / 容器可能仍在启动 og-init。
	if err := wait("exec into the instance", 2*time.Minute, func() (bool, string) {
		out, err := run("id -un")
		return err == nil && out == "agent", out
	}); err != nil {
		return err
	}

	if o.Exec == "k8s" {
		step("instance resources in the cluster")
		res, err := k8sResources(o, id)
		if err != nil {
			return err
		}
		for _, kind := range []string{"persistentvolumeclaim", "statefulset.apps", "service", "networkpolicy.networking.k8s.io"} {
			if res[kind] != 1 {
				return fmt.Errorf("want one %s for the instance, got %v", kind, res)
			}
		}
		step("  PVC, StatefulSet, Service and NetworkPolicy present")
	}

	step("egress from the instance (negative cases)")
	_ = wait("allowlist applied", 90*time.Second, func() (bool, string) {
		out, err := run(m2Checks[0].cmd)
		return err == nil, truncate(out, 80)
	})
	checks := m2Checks
	switch {
	case strings.HasPrefix(o.Exec, "opensandbox"):
		// 沙箱实例只能访问平台：绕过 CONNECT 入口直连租户放行的域名也必须失败（由沙箱平台或集群的网络策略拦截）。
		checks = append(checks, acceptCheck{"direct, bypassing the Gateway", "curl -sS -m 10 --noproxy '*' -o /dev/null https://" + m2AllowedDomain + "/", false, ""})
	case o.Exec == "systemd":
		// SSH 目标的实例在只有回环接口的网络命名空间中：不经入口直连 IP 没有路由（放行的域名经透明入口按规则转发）。
		checks = append(checks, acceptCheck{"direct IP without the proxy", "curl -sS -m 10 --noproxy '*' -o /dev/null https://1.1.1.1/", false, ""})
	}
	var failed []string
	for _, ck := range checks {
		out, err := run(ck.cmd)
		ok := (err == nil) == ck.allowed
		mark := "ok"
		if !ok {
			mark = "FAIL"
			failed = append(failed, ck.what)
		}
		step("  %-4s %-30s → %s", mark, ck.what, truncate(strings.ReplaceAll(out, "\n", " "), 100))
	}
	if len(failed) > 0 {
		return fmt.Errorf("egress checks failed: %s", strings.Join(failed, ", "))
	}

	marker := "m2-" + randHex(8)
	files := []string{"/home/agent/.og-m2-marker", "/workspace/.og-m2-marker"}
	step("write markers to the home directory and the workspace")
	for _, f := range files {
		if out, err := run(fmt.Sprintf("printf %%s %s > %s", marker, f)); err != nil {
			return fmt.Errorf("write %s: %w: %s", f, err, out)
		}
	}
	checkMarkers := func(when string) error {
		for _, f := range files {
			var out string
			if err := wait(f+" "+when, 2*time.Minute, func() (bool, string) {
				var err error
				out, err = run("cat " + f)
				return err == nil, truncate(out, 80)
			}); err != nil {
				return err
			}
			if out != marker {
				return fmt.Errorf("%s %s: got %q", f, when, out)
			}
		}
		step("  markers intact %s", when)
		return nil
	}

	if !o.SkipRebuild {
		step("rebuild: snapshot before rebuilding, recreate the instance and restore the snapshot")
		r := c.call(http.MethodPost, "/instances/"+id+":rebuild", map[string]any{}, as(member, s.Tenant))
		if err := expect("rebuild", r, http.StatusAccepted, ""); err != nil {
			return err
		}
		op, _ := r.body["operation"].(map[string]any)
		opID, _ := op["id"].(string)
		if err := wait("rebuild operation", 15*time.Minute, func() (bool, string) {
			st := c.call(http.MethodGet, "/operations/"+opID, nil, as(member, s.Tenant)).str("status")
			return st == "succeeded" || st == "failed", st
		}); err != nil {
			return err
		}
		if st := c.call(http.MethodGet, "/operations/"+opID, nil, as(member, s.Tenant)); st.str("status") != "succeeded" {
			return fmt.Errorf("rebuild failed: %s", truncate(string(st.raw), 300))
		}
		if err := waitState("running", 5*time.Minute); err != nil {
			return err
		}
		if run, err = m2Executor(o, id); err != nil {
			return err
		}
		if err := checkMarkers("after rebuild"); err != nil {
			return err
		}
	}

	step("hibernate and wake")
	if err := expect("hibernate", c.call(http.MethodPost, "/instances/"+id+":hibernate", nil, as(member, s.Tenant)), http.StatusAccepted, ""); err != nil {
		return err
	}
	if err := waitState("hibernated", 5*time.Minute); err != nil {
		return err
	}
	if o.Exec == "k8s" {
		if err := wait("pod deleted and PVC kept while hibernated", 3*time.Minute, func() (bool, string) {
			res, err := k8sResources(o, id)
			return err == nil && res["pod"] == 0 && res["persistentvolumeclaim"] == 1, fmt.Sprint(res)
		}); err != nil {
			return err
		}
	}
	if err := expect("wake", c.call(http.MethodPost, "/instances/"+id+":wake", nil, as(member, s.Tenant)), http.StatusAccepted, ""); err != nil {
		return err
	}
	if err := waitState("running", 10*time.Minute); err != nil {
		return err
	}
	if run, err = m2Executor(o, id); err != nil {
		return err
	}
	if err := checkMarkers("after wake"); err != nil {
		return err
	}
	if err := purge(); err != nil {
		return err
	}
	if o.Exec == "k8s" {
		if err := wait("instance resources removed from the cluster", 3*time.Minute, func() (bool, string) {
			res, err := k8sResources(o, id)
			return err == nil && len(res) == 0, fmt.Sprint(res)
		}); err != nil {
			return err
		}
	}
	step("M2 checks passed")
	return nil
}

// m2Executor 返回在实例中以 agent 身份执行命令的函数。K8s：按实例标签找到 Pod，在 runtime 容器中以 su 切换到 agent
// （Pod 每次重建后名字不变，命名空间按租户与项目）。Docker：容器 og-<实例 ID>。
func m2Executor(o m2Options, id string) (m2Exec, error) {
	switch o.Exec {
	case "docker":
		return func(cmd string) (string, error) {
			out, err := osexec.Command("docker", "exec", "-u", "10001", "-w", "/workspace", "og-"+id, "sh", "-c", cmd).CombinedOutput() //nolint:gosec // 测试工具
			return strings.TrimSpace(string(out)), err
		}, nil
	case "k8s":
		kube := func(args ...string) *osexec.Cmd {
			if o.KubeContext != "" {
				args = append([]string{"--context", o.KubeContext}, args...)
			}
			return osexec.Command("kubectl", args...) //nolint:gosec // 测试工具
		}
		var ns, pod string
		if err := wait("instance pod", 3*time.Minute, func() (bool, string) {
			out, err := kube("get", "pods", "-A", "-l", "opengent.io/instance-id="+id, "--field-selector", "status.phase=Running",
				"-o", "jsonpath={.items[0].metadata.namespace} {.items[0].metadata.name}").Output()
			f := strings.Fields(string(out))
			if err != nil || len(f) != 2 {
				return false, strings.TrimSpace(string(out))
			}
			ns, pod = f[0], f[1]
			return true, pod
		}); err != nil {
			return nil, err
		}
		return func(cmd string) (string, error) {
			out, err := kube("-n", ns, "exec", pod, "-c", "runtime", "--", "su", "-s", "/bin/sh", "agent", "-c", "cd /workspace && "+cmd).CombinedOutput()
			return strings.TrimSpace(string(out)), err
		}, nil
	case "opensandbox":
		// OpenSandbox（Docker 后端）的沙箱容器 sandbox-<沙箱 ID>，标签里带实例 ID；出站组件是 sandbox-egress-<沙箱 ID>。
		// docker exec 不继承 Agent 进程的环境，这里补上 Runtime Agent 写入的代理变量（arch-egress.md）。
		var name string
		if err := wait("sandbox container", 3*time.Minute, func() (bool, string) {
			out, _ := osexec.Command("docker", "ps", "--filter", "name=^sandbox-", "--format", "{{.Names}} {{.Labels}}").Output() //nolint:gosec // 测试工具
			for _, line := range strings.Split(string(out), "\n") {
				if f := strings.Fields(line); len(f) > 1 && !strings.HasPrefix(f[0], "sandbox-egress-") && strings.Contains(line, id) {
					name = f[0]
					return true, name
				}
			}
			return false, ""
		}); err != nil {
			return nil, err
		}
		return func(cmd string) (string, error) {
			proxy := "http://127.0.0.1:3128"                                                                                                       // runtimeagent.DefaultConnectAddr
			out, err := osexec.Command("docker", "exec", "-u", "agent", "-w", "/workspace", "-e", "HTTPS_PROXY="+proxy, "-e", "HTTP_PROXY="+proxy, //nolint:gosec // 测试工具
				"-e", "NO_PROXY=127.0.0.1,localhost", name, "sh", "-c", cmd).CombinedOutput()
			return strings.TrimSpace(string(out)), err
		}, nil
	case "systemd":
		// SSH 目标（M4 S3）：经 ssh 在主机上进入实例单元的挂载与网络命名空间，以实例的 agent UID 执行。
		if o.ExecHost == "" {
			return nil, errors.New("--exec systemd requires --exec-host user@host")
		}
		unit := "opengent-instance-" + strings.ToLower(strings.ReplaceAll(id, "_", "-")) + ".service"
		home := "/var/lib/opengent/instances/" + id + "/home"
		var pid, uid string
		if err := wait("instance unit", 3*time.Minute, func() (bool, string) {
			out, err := osexec.Command("ssh", o.ExecHost, "systemctl show -p MainPID --value "+unit+"; sudo stat -c %u "+home).Output() //nolint:gosec // 测试工具
			f := strings.Fields(string(out))
			if err != nil || len(f) != 2 || f[0] == "0" {
				return false, strings.TrimSpace(string(out))
			}
			pid, uid = f[0], f[1]
			return true, pid
		}); err != nil {
			return nil, err
		}
		return func(cmd string) (string, error) {
			remote := "sudo nsenter -t " + pid + " -m -n -r -w -S " + uid + " -G " + uid +
				" env HOME=/home/agent HTTPS_PROXY=http://127.0.0.1:3128 HTTP_PROXY=http://127.0.0.1:3128 NO_PROXY=127.0.0.1,localhost" +
				" sh -c " + shellQuote("cd /workspace && "+cmd)
			out, err := osexec.Command("ssh", o.ExecHost, remote).CombinedOutput() //nolint:gosec // 测试工具
			return strings.TrimSpace(string(out)), err
		}, nil
	case "opensandbox-k8s":
		// OpenSandbox 的 Kubernetes 后端：沙箱 Pod 的元数据（标签或注解）里带实例 ID，Runtime 容器是镜像为 Runtime 镜像（或名为 sandbox）的那个。
		kube := func(args ...string) *osexec.Cmd {
			if o.KubeContext != "" {
				args = append([]string{"--context", o.KubeContext}, args...)
			}
			return osexec.Command("kubectl", args...) //nolint:gosec // 测试工具
		}
		var ns, pod, ctr string
		if err := wait("sandbox pod", 3*time.Minute, func() (bool, string) {
			out, err := kube("get", "pods", "-A", "--field-selector", "status.phase=Running", "-o",
				`jsonpath={range .items[*]}{.metadata.namespace} {.metadata.name} {.metadata.labels} {.metadata.annotations} {range .spec.containers[*]}{.name}={.image},{end}{"\n"}{end}`).Output()
			if err != nil {
				return false, err.Error()
			}
			for _, line := range strings.Split(string(out), "\n") {
				f := strings.Fields(line)
				if len(f) < 3 || !strings.Contains(line, id) {
					continue
				}
				for _, c := range strings.Split(f[len(f)-1], ",") {
					// 恢复后的镜像是 OpenSandbox 的快照镜像，按容器名 sandbox 识别。
					if name, image, ok := strings.Cut(c, "="); ok && (strings.Contains(image, "runtime") || name == "sandbox") {
						ns, pod, ctr = f[0], f[1], name
						return true, pod
					}
				}
			}
			return false, ""
		}); err != nil {
			return nil, err
		}
		return func(cmd string) (string, error) {
			proxy := "http://127.0.0.1:3128" // runtimeagent.DefaultConnectAddr
			out, err := kube("-n", ns, "exec", pod, "-c", ctr, "--", "su", "-s", "/bin/sh", "agent", "-c",
				"export HTTPS_PROXY="+proxy+" HTTP_PROXY="+proxy+" NO_PROXY=127.0.0.1,localhost; cd /workspace && "+cmd).CombinedOutput()
			return strings.TrimSpace(string(out)), err
		}, nil
	}
	return nil, errors.New("--exec must be k8s, docker, systemd, opensandbox or opensandbox-k8s")
}

// createK8sAPITarget 以租户管理员创建 API 直连（模式 B）的 Kubernetes 机器，把 RBAC 清单写到 rbacOut，返回机器 ID。
func createK8sAPITarget(c *client, s *e2eState, rbacOut string) (string, error) {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return "", err
	}
	step("tenant admin connects a kubernetes machine through the API (mode B)")
	r := c.call(http.MethodPost, "/targets", map[string]any{"name": "k8s-api-" + randHex(3), "type": "kubernetes", "access_mode": "api"}, as(admin, s.Tenant))
	if err := expect("create API target", r, http.StatusCreated, ""); err != nil {
		return "", err
	}
	id := r.str("id")
	r = c.call(http.MethodGet, "/targets/"+id+"/k8s-rbac", nil, as(admin, s.Tenant))
	if err := expect("RBAC manifest", r, http.StatusOK, ""); err != nil {
		return "", err
	}
	if err := os.WriteFile(rbacOut, []byte(r.str("manifest")), 0o600); err != nil {
		return "", err
	}
	return id, nil
}

// setK8sAPICredential 提交 API Server、Token 与 CA（从文件读取，不出现在参数中），等待校验通过、隧道组件连上后机器就绪。
func setK8sAPICredential(c *client, s *e2eState, target, apiServer, tokenFile, caFile string) error {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	token, err := os.ReadFile(tokenFile) //nolint:gosec // 测试工具读取调用方指定的文件
	if err != nil {
		return err
	}
	ca, err := os.ReadFile(caFile) //nolint:gosec // 同上
	if err != nil {
		return err
	}
	step("tenant admin submits the cluster credential; the platform checks it")
	r := c.call(http.MethodPut, "/targets/"+target+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": apiServer, "token": strings.TrimSpace(string(token)), "ca_pem": string(ca),
	}, as(admin, s.Tenant))
	if err := expect("set credential", r, http.StatusOK, ""); err != nil {
		return err
	}
	if chk, _ := r.body["check"].(map[string]any); chk["ok"] != true {
		return errors.New("credential check failed")
	}
	// §8.3.3：校验通过后 2 分钟内集群内组件部署完成、目标 Ready。
	start := time.Now()
	if err := wait("API target ready (tunnel component deployed and registered)", 2*time.Minute, func() (bool, string) {
		st := c.call(http.MethodGet, "/targets/"+target, nil, as(admin, s.Tenant)).str("status")
		return st == "ready", st
	}); err != nil {
		return err
	}
	step("  API target ready after %s (limit 2m)", time.Since(start).Round(time.Second))
	return nil
}

// kubectl 在 KubeContext 指定的集群上执行 kubectl。
func kubectl(kubeContext string, args ...string) ([]byte, error) {
	if kubeContext != "" {
		args = append([]string{"--context", kubeContext}, args...)
	}
	return osexec.Command("kubectl", args...).CombinedOutput() //nolint:gosec // 测试工具
}

// k8sResources 统计带实例标签的资源（按 kind，例如 persistentvolumeclaim、statefulset.apps、pod）。
func k8sResources(o m2Options, id string) (map[string]int, error) {
	out, err := kubectl(o.KubeContext, "get", "pods,pvc,statefulsets,services,networkpolicies,agentinstances", "-A",
		"-l", "opengent.io/instance-id="+id, "-o", "name")
	if err != nil {
		return nil, fmt.Errorf("kubectl get: %w: %s", err, truncate(string(out), 200))
	}
	res := map[string]int{}
	for _, line := range strings.Fields(string(out)) {
		kind, _, _ := strings.Cut(line, "/")
		res[kind]++
	}
	return res, nil
}

// targetReady 等待机器就绪并报告耗时（§8.3.3：安装 Operator 或提交凭据后 2 分钟内 Ready）。
func targetReady(c *client, s *e2eState, target string, within time.Duration) error {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	start := time.Now()
	if err := wait("target "+target+" ready", within, func() (bool, string) {
		st := c.call(http.MethodGet, "/targets/"+target, nil, as(admin, s.Tenant)).str("status")
		return st == "ready", st
	}); err != nil {
		return err
	}
	step("  target ready after %s (limit %s)", time.Since(start).Round(time.Second), within)
	return nil
}

// revokeK8sAPIToken 验证模式 B 凭据被吊销（§8.3.3）：成员在机器上有运行中的实例时删除 ServiceAccount 的 Token Secret，
// 5 分钟内机器变为未就绪且租户管理员收到通知，实例仍在运行、可以执行命令；随后重新执行 RBAC 清单并提交新 Token，
// 机器恢复就绪。
func revokeK8sAPIToken(c *client, s *e2eState, o m2Options, rbac, apiServer string) error {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	member, err := c.login(s.MemberEmail, s.MemberPass)
	if err != nil {
		return err
	}
	step("member runs an instance on the API target")
	r := c.call(http.MethodPost, "/instances", map[string]any{"name": "revoke-" + randHex(3), "project_id": s.Project, "target_id": o.Target}, as(member, s.Tenant))
	if err := expect("create instance", r, http.StatusAccepted, ""); err != nil {
		return err
	}
	inst, _ := r.body["instance"].(map[string]any)
	id, _ := inst["id"].(string)
	defer func() {
		_ = waitDeleted(c, s, member, id)
		_ = c.call(http.MethodDelete, "/instances/"+id+"?force=true", nil, as(admin, s.Tenant))
	}()
	if err := wait("instance running", 10*time.Minute, func() (bool, string) {
		st := c.call(http.MethodGet, "/instances/"+id, nil, as(member, s.Tenant)).str("state")
		return st == "running", st
	}); err != nil {
		return err
	}
	since := time.Now().UTC().Add(-time.Minute)
	step("revoke the ServiceAccount token (delete its Secret)")
	if out, err := kubectl(o.KubeContext, "-n", "opengent-system", "delete", "secret", "opengent-platform-token"); err != nil {
		return fmt.Errorf("delete token secret: %w: %s", err, out)
	}
	start := time.Now()
	if err := wait("target not ready", 5*time.Minute, func() (bool, string) {
		st := c.call(http.MethodGet, "/targets/"+o.Target, nil, as(admin, s.Tenant)).str("status")
		return st == "not_ready", st
	}); err != nil {
		return err
	}
	step("  target not ready after %s (limit 5m)", time.Since(start).Round(time.Second))
	if err := wait("tenant admin notified", 2*time.Minute, func() (bool, string) {
		r := c.call(http.MethodGet, "/me/notifications", nil, as(admin, s.Tenant))
		items, _ := r.body["items"].([]any)
		for _, it := range items {
			n, _ := it.(map[string]any)
			created, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(n["created_at"]))
			if fmt.Sprint(n["type"]) == "k8s.credential.failed" && created.After(since) {
				return true, fmt.Sprint(n["type"])
			}
		}
		return false, fmt.Sprintf("%d notifications", len(items))
	}); err != nil {
		return err
	}
	if st := c.call(http.MethodGet, "/instances/"+id, nil, as(member, s.Tenant)).str("state"); st != "running" {
		return fmt.Errorf("the running instance must not be affected, state %s", st)
	}
	run, err := m2Executor(o, id)
	if err != nil {
		return err
	}
	if out, err := run("id -un"); err != nil {
		return fmt.Errorf("exec in the running instance after revocation: %w", err)
	} else if out != "agent" {
		return fmt.Errorf("unexpected user in the running instance after revocation: %q", out)
	}
	step("  the running instance is unaffected")

	step("restore: apply the RBAC manifest again and submit the new token")
	if out, err := kubectl(o.KubeContext, "apply", "-f", rbac); err != nil {
		return fmt.Errorf("apply RBAC: %w: %s", err, out)
	}
	var token, ca string
	if err := wait("new token", 2*time.Minute, func() (bool, string) {
		t, err1 := kubectl(o.KubeContext, "-n", "opengent-system", "get", "secret", "opengent-platform-token", "-o", "jsonpath={.data.token}")
		k, err2 := kubectl(o.KubeContext, "-n", "opengent-system", "get", "secret", "opengent-platform-token", "-o", "jsonpath={.data.ca\\.crt}")
		if err1 != nil || err2 != nil || len(t) == 0 {
			return false, "pending"
		}
		tb, _ := base64.StdEncoding.DecodeString(string(t))
		kb, _ := base64.StdEncoding.DecodeString(string(k))
		token, ca = string(tb), string(kb)
		return token != "", "issued"
	}); err != nil {
		return err
	}
	r = c.call(http.MethodPut, "/targets/"+o.Target+"/k8s-credential", map[string]any{"kind": "token", "api_server": apiServer, "token": token, "ca_pem": ca}, as(admin, s.Tenant))
	if err := expect("replace credential", r, http.StatusOK, ""); err != nil {
		return err
	}
	return wait("target ready again", 5*time.Minute, func() (bool, string) {
		st := c.call(http.MethodGet, "/targets/"+o.Target, nil, as(admin, s.Tenant)).str("status")
		return st == "ready", st
	})
}

// tunnelOutage 验证隧道断开后恢复（§8.3.3）：机器上有运行中的实例时把隧道组件缩容为 0（断开 outage），再恢复；5 分钟内
// 机器就绪，实例仍在运行、数据完整，没有重复创建的 Pod 或 AgentInstance。
func tunnelOutage(c *client, s *e2eState, o m2Options, deployment string, outage time.Duration) error {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	member, err := c.login(s.MemberEmail, s.MemberPass)
	if err != nil {
		return err
	}
	target := o.Target
	if target == "" {
		target = s.Target
	}
	r := c.call(http.MethodPost, "/instances", map[string]any{"name": "outage-" + randHex(3), "project_id": s.Project, "target_id": target}, as(member, s.Tenant))
	if err := expect("create instance", r, http.StatusAccepted, ""); err != nil {
		return err
	}
	inst, _ := r.body["instance"].(map[string]any)
	id, _ := inst["id"].(string)
	defer func() {
		_ = waitDeleted(c, s, member, id)
		_ = c.call(http.MethodDelete, "/instances/"+id+"?force=true", nil, as(admin, s.Tenant))
	}()
	if err := wait("instance running", 10*time.Minute, func() (bool, string) {
		st := c.call(http.MethodGet, "/instances/"+id, nil, as(member, s.Tenant)).str("state")
		return st == "running", st
	}); err != nil {
		return err
	}
	run, err := m2Executor(o, id)
	if err != nil {
		return err
	}
	marker := "outage-" + randHex(6)
	if out, err := run("printf %s " + marker + " > /workspace/.og-outage"); err != nil {
		return fmt.Errorf("write marker: %w: %s", err, out)
	}
	step("tunnel outage: scale %s to 0 for %s", deployment, outage)
	if out, err := kubectl(o.KubeContext, "-n", "opengent-system", "scale", "deploy/"+deployment, "--replicas=0"); err != nil {
		return fmt.Errorf("scale down: %w: %s", err, out)
	}
	time.Sleep(outage)
	// 模式 B 的组件由平台每 30 秒重新部署，缩容会被平台恢复（自愈），此时观察不到断开。
	during := c.call(http.MethodGet, "/targets/"+target, nil, as(admin, s.Tenant)).str("status")
	replicas, _ := kubectl(o.KubeContext, "-n", "opengent-system", "get", "deploy/"+deployment, "-o", "jsonpath={.spec.replicas}")
	step("  at the end of the outage: target %s, %s replicas %s", during, deployment, strings.TrimSpace(string(replicas)))
	if out, err := kubectl(o.KubeContext, "-n", "opengent-system", "scale", "deploy/"+deployment, "--replicas=1"); err != nil {
		return fmt.Errorf("scale up: %w: %s", err, out)
	}
	start := time.Now()
	if err := wait("target ready after the outage", 5*time.Minute, func() (bool, string) {
		st := c.call(http.MethodGet, "/targets/"+target, nil, as(admin, s.Tenant)).str("status")
		return st == "ready", st
	}); err != nil {
		return err
	}
	step("  target ready %s after the tunnel came back", time.Since(start).Round(time.Second))
	if st := c.call(http.MethodGet, "/instances/"+id, nil, as(member, s.Tenant)).str("state"); st != "running" {
		return fmt.Errorf("instance after the outage: %s", st)
	}
	res, err := k8sResources(o, id)
	if err != nil {
		return err
	}
	if res["pod"] != 1 || res["agentinstance.opengent.io"] != 1 || res["statefulset.apps"] != 1 {
		return fmt.Errorf("duplicate or missing resources after the outage: %v", res)
	}
	if run, err = m2Executor(o, id); err != nil {
		return err
	}
	if out, err := run("cat /workspace/.og-outage"); err != nil {
		return fmt.Errorf("read marker after the outage: %w", err)
	} else if out != marker {
		return errors.New("marker after the outage does not match")
	}
	step("  instance still running with its data; no duplicates")
	return nil
}

// waitDeleted 由所有者删除实例并等待删除操作完成（实例进入删除宽限；之后管理员才能立即删除）。
func waitDeleted(c *client, s *e2eState, member, id string) error {
	r := c.call(http.MethodDelete, "/instances/"+id, nil, as(member, s.Tenant))
	if r.status != http.StatusAccepted {
		return expect("delete instance", r, http.StatusAccepted, "")
	}
	op, _ := r.body["operation"].(map[string]any)
	opID, _ := op["id"].(string)
	return wait("delete operation", 5*time.Minute, func() (bool, string) {
		st := c.call(http.MethodGet, "/operations/"+opID, nil, as(member, s.Tenant)).str("status")
		return st == "succeeded" || st == "failed", st
	})
}

// shellQuote 把 s 作为一个参数交给远端 shell。
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'" }
