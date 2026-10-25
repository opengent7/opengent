package main

import (
	"fmt"
	"net/http"
	osexec "os/exec"
	"strings"
	"time"
)

// acceptCheck 是实例内的一条出站验收命令（以 agent 身份执行）。allowed 为 true 时期望成功，否则期望失败。
type acceptCheck struct {
	what    string
	cmd     string
	allowed bool
	// want 非空时，输出必须包含它（例如模型供应商未鉴权时的 401）。
	want string
}

// acceptChecks 覆盖 E2 要求的出站（npm、git、模型供应商、包管理器、系统软件源）与几项拦截。
var acceptChecks = []acceptCheck{
	{"git hosting (github.com)", "git ls-remote https://github.com/git/git HEAD", true, ""},
	{"npm registry", "npm view left-pad version", true, ""},
	{"PyPI", "curl -fsS -o /dev/null https://pypi.org/simple/six/", true, ""},
	{"Go module proxy", "curl -fsS -o /dev/null https://proxy.golang.org/github.com/google/uuid/@v/list", true, ""},
	{"Debian sources", "curl -fsS -o /dev/null http://deb.debian.org/debian/dists/trixie/Release", true, ""},
	{"model provider (Anthropic)", "curl -sS -o /dev/null -w '%{http_code}' https://api.anthropic.com/v1/models", true, "401"},
	{"model provider (OpenAI)", "curl -sS -o /dev/null -w '%{http_code}' https://api.openai.com/v1/models", true, "401"},
	{"Claude Code CLI", "claude --version", true, ""},
	{"Codex CLI", "codex --version", true, ""},
	{"domain outside the allowlist", "curl -sS -m 10 -o /dev/null https://example.org", false, ""},
	{"direct IP", "curl -sS -m 10 -o /dev/null https://1.1.1.1", false, ""},
	{"cloud metadata", "curl -sS -m 5 -o /dev/null http://169.254.169.254/latest/meta-data/", false, ""},
}

// accept 是测试主机验收（M1b E2）：在真实 Runtime 镜像的实例中检查出站白名单的效果。模型供应商改为真实地址
// （Key 为占位值，只验证可达：未鉴权返回 401）。
func accept(c *client, s *e2eState) error {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	member, err := c.login(s.MemberEmail, s.MemberPass)
	if err != nil {
		return err
	}

	step("model providers point at the real endpoints")
	r := c.call(http.MethodGet, "/model-providers", nil, as(admin, s.Tenant))
	if err := expect("list model providers", r, http.StatusOK, ""); err != nil {
		return err
	}
	items, _ := r.body["items"].([]any)
	for _, it := range items {
		p, _ := it.(map[string]any)
		if p["type"] == "anthropic" {
			id, _ := p["id"].(string)
			if err := expect("update anthropic provider", c.call(http.MethodPatch, "/model-providers/"+id,
				map[string]any{"base_url": "https://api.anthropic.com"}, as(admin, s.Tenant)), http.StatusOK, ""); err != nil {
				return err
			}
		}
	}
	if err := expect("create openai provider", c.call(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "OpenAI", "base_url": "https://api.openai.com/v1", "api_key": "e2e-" + randHex(8),
		"models": []map[string]any{{"slug": "e2e-model"}},
	}, as(admin, s.Tenant)), http.StatusCreated, ""); err != nil {
		return err
	}

	step("node ready; member creates an instance on the real Runtime image")
	if err := wait("node", 3*time.Minute, func() (bool, string) {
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
	r = c.call(http.MethodPost, "/instances", map[string]any{"name": "accept", "project_id": s.Project}, as(member, s.Tenant))
	if err := expect("create instance", r, http.StatusAccepted, ""); err != nil {
		return err
	}
	inst, _ := r.body["instance"].(map[string]any)
	id, _ := inst["id"].(string)
	if err := wait("instance", 8*time.Minute, func() (bool, string) {
		st := c.call(http.MethodGet, "/instances/"+id, nil, as(member, s.Tenant)).str("state")
		return st == "running", st
	}); err != nil {
		return err
	}

	step("egress from the instance (policy refresh every 30 s; waiting for the provider domains)")
	run := func(cmd string) (string, error) {
		out, err := osexec.Command("docker", "exec", "-u", "10001", "-w", "/workspace", "og-"+id, "sh", "-c", cmd).CombinedOutput() //nolint:gosec // 测试工具，固定命令
		return strings.TrimSpace(string(out)), err
	}
	// 新的模型供应商域名随下一次下发生效。
	_ = wait("provider domains applied", 90*time.Second, func() (bool, string) {
		out, _ := run("curl -sS -o /dev/null -w '%{http_code}' https://api.openai.com/v1/models")
		return out == "401", out
	})
	var failed []string
	for _, ck := range acceptChecks {
		out, err := run(ck.cmd)
		ok := (err == nil) == ck.allowed && (ck.want == "" || strings.Contains(out, ck.want))
		mark := "ok"
		if !ok {
			mark = "FAIL"
			failed = append(failed, ck.what)
		}
		expectWord := "allowed"
		if !ck.allowed {
			expectWord = "blocked"
		}
		step("  %-4s %-30s expect %-7s → %s", mark, ck.what, expectWord, truncate(strings.ReplaceAll(out, "\n", " "), 100))
	}

	step("cleanup: delete the acceptance instance")
	if err := expect("delete instance", c.call(http.MethodDelete, "/instances/"+id, nil, as(member, s.Tenant)), http.StatusAccepted, ""); err != nil {
		return err
	}
	if err := wait("immediate delete accepted", 3*time.Minute, func() (bool, string) {
		r := c.call(http.MethodDelete, "/instances/"+id+"?force=true", nil, as(admin, s.Tenant))
		return r.status == http.StatusAccepted, fmt.Sprintf("HTTP %d %s", r.status, r.code())
	}); err != nil {
		return err
	}
	if len(failed) > 0 {
		return fmt.Errorf("acceptance checks failed: %s", strings.Join(failed, ", "))
	}
	step("M1b acceptance checks passed")
	return nil
}
