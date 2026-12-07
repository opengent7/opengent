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

type m2Exec func(cmd string) (string, error)

type m2Options struct {
	Exec        string
	KubeContext string
	ExecHost    string
	Target      string
	SkipRebuild bool
}

const m2AllowedDomain = "mirrors.aliyun.com"

var m2Checks = []acceptCheck{
	{"tenant rule (" + m2AllowedDomain + ")", "curl -fsS -m 20 -o /dev/null https://" + m2AllowedDomain + "/", true, ""},
	{"domain outside the allowlist", "curl -sS -m 10 -o /dev/null https://example.org", false, ""},
	{"direct IP", "curl -sS -m 10 -o /dev/null https://1.1.1.1", false, ""},
	// -p：经代理时也用 CONNECT（沙箱实例的 CONNECT 入口不接受转发代理请求，405 也算 curl 成功）；不经代理时无效。
	{"cloud metadata", "curl -sS -p -m 5 -o /dev/null http://169.254.169.254/latest/meta-data/", false, ""},
}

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
		checks = append(checks, acceptCheck{"direct, bypassing the Gateway", "curl -sS -m 10 --noproxy '*' -o /dev/null https://" + m2AllowedDomain + "/", false, ""})
	case o.Exec == "systemd":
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
		// docker exec 不继承 Agent 进程环境，需手动补上 Runtime Agent 写入的代理变量。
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
			proxy := "http://127.0.0.1:3128"
			out, err := osexec.Command("docker", "exec", "-u", "agent", "-w", "/workspace", "-e", "HTTPS_PROXY="+proxy, "-e", "HTTP_PROXY="+proxy, //nolint:gosec // 测试工具
				"-e", "NO_PROXY=127.0.0.1,localhost", name, "sh", "-c", cmd).CombinedOutput()
			return strings.TrimSpace(string(out)), err
		}, nil
	case "systemd":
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
			proxy := "http://127.0.0.1:3128"
			out, err := kube("-n", ns, "exec", pod, "-c", ctr, "--", "su", "-s", "/bin/sh", "agent", "-c",
				"export HTTPS_PROXY="+proxy+" HTTP_PROXY="+proxy+" NO_PROXY=127.0.0.1,localhost; cd /workspace && "+cmd).CombinedOutput()
			return strings.TrimSpace(string(out)), err
		}, nil
	}
	return nil, errors.New("--exec must be k8s, docker, systemd, opensandbox or opensandbox-k8s")
}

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

func kubectl(kubeContext string, args ...string) ([]byte, error) {
	if kubeContext != "" {
		args = append([]string{"--context", kubeContext}, args...)
	}
	return osexec.Command("kubectl", args...).CombinedOutput() //nolint:gosec // 测试工具
}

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

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'" }
