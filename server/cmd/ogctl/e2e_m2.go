package main

import (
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
	// Exec 取 k8s / docker：在实例中执行命令的方式。
	Exec        string
	KubeContext string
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
	{"cloud metadata", "curl -sS -m 5 -o /dev/null http://169.254.169.254/latest/meta-data/", false, ""},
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
		return wait("instance "+want, timeout, func() (bool, string) {
			st := state()
			return st == want, st
		})
	}
	if err := waitState("running", 10*time.Minute); err != nil {
		return err
	}
	defer func() {
		step("cleanup: delete the instance")
		_ = c.call(http.MethodDelete, "/instances/"+id, nil, as(member, s.Tenant))
		_ = wait("immediate delete accepted", 3*time.Minute, func() (bool, string) {
			r := c.call(http.MethodDelete, "/instances/"+id+"?force=true", nil, as(admin, s.Tenant))
			return r.status == http.StatusAccepted, fmt.Sprintf("HTTP %d %s", r.status, r.code())
		})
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

	step("egress from the instance (negative cases)")
	_ = wait("allowlist applied", 90*time.Second, func() (bool, string) {
		out, err := run(m2Checks[0].cmd)
		return err == nil, truncate(out, 80)
	})
	var failed []string
	for _, ck := range m2Checks {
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
	}
	return nil, errors.New("--exec must be k8s or docker")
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
		return fmt.Errorf("credential check failed: %s", truncate(string(r.raw), 400))
	}
	return wait("API target ready (tunnel component deployed and registered)", 5*time.Minute, func() (bool, string) {
		st := c.call(http.MethodGet, "/targets/"+target, nil, as(admin, s.Tenant)).str("status")
		return st == "ready", st
	})
}
