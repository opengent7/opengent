//go:build integration

// Skill、MCP 与 Agent 插件（M1b 任务 S1，需求文档 §9.8）：两级条目的维护权限与可见范围、版本包（zip / 校验）、
// 插件审查与发布确认、下发方式（租户层、项目层覆盖与停用）与成员的实例开关、拉黑。
package test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// upload 以 application/zip 上传包。
func (c *client) upload(path string, data []byte, opts ...opt) response {
	c.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1"+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/zip")
	for _, o := range opts {
		o(req)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	out := response{status: rec.Code, header: rec.Header()}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.body); err != nil {
			c.t.Fatalf("POST %s: decode body %q: %v", path, rec.Body.String(), err)
		}
	}
	return out
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(data))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCapabilities(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)
	post := func(token, path string, body any) response {
		t.Helper()
		return c.do(http.MethodPost, path, body, bearer(token), h)
	}
	// auditorA 以普通项目成员身份加入 p1、p3，用于验证无项目筛选时按多个项目合并可见性。
	auditorID := mustUserID(t, c, w.auditorA)
	expect(t, post(w.adminA, "/projects/"+w.p1+"/members", map[string]any{"user_id": auditorID, "role": "project_member"}), http.StatusCreated, "")
	expect(t, post(w.adminA, "/projects/"+w.p3+"/members", map[string]any{"user_id": auditorID, "role": "project_member"}), http.StatusCreated, "")

	// --- Skill：租户公用由租户管理员维护，项目自用由项目管理员维护（memberA 是 p2 的项目管理员、p1 的成员）。
	skillBody := map[string]any{"scope": "tenant", "name": "code-review", "applicable_agents": []string{"claude-code"}}
	expect(t, post(w.memberA, "/skills", skillBody), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/skills", skillBody, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	r := post(w.adminA, "/skills", skillBody)
	expect(t, r, http.StatusCreated, "")
	tenantSkill := r.str("id")
	if r.str("mode") != "default" || r.body["current_version"] != float64(0) {
		t.Fatalf("new skill: %v", r.body)
	}
	expect(t, post(w.adminA, "/skills", skillBody), http.StatusConflict, "CONFLICT")
	expect(t, post(w.adminA, "/skills", map[string]any{"scope": "tenant", "name": "Bad Name"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	projSkill := func(project string) map[string]any {
		return map[string]any{"scope": "project", "project_id": project, "name": "deploy", "mode": "optional"}
	}
	r = post(w.memberA, "/skills", projSkill(w.p2))
	expect(t, r, http.StatusCreated, "")
	p2Skill := r.str("id")
	expect(t, post(w.memberA, "/skills", projSkill(w.p1)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, post(w.memberA, "/skills", projSkill(w.p3)), http.StatusNotFound, "NOT_FOUND")

	// 版本包：去掉包装目录、根目录需要 SKILL.md、拒绝路径穿越、超过路由上限返回 413。
	r = c.upload("/skills/"+tenantSkill+"/versions", zipOf(t, map[string]string{"code-review/SKILL.md": "# review", "code-review/check.sh": "echo"}), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	if r.body["version"] != float64(1) || len(r.str("sha256")) != 64 || r.body["source"].(map[string]any)["type"] != "upload" {
		t.Fatalf("skill version: %v", r.body)
	}
	expect(t, c.upload("/skills/"+tenantSkill+"/versions", zipOf(t, map[string]string{"README.md": "x"}), bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.upload("/skills/"+tenantSkill+"/versions", zipOf(t, map[string]string{"../SKILL.md": "x"}), bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.upload("/skills/"+tenantSkill+"/versions", bytes.Repeat([]byte{1}, 12<<20), bearer(w.adminA), h), http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE")
	expect(t, c.upload("/skills/"+tenantSkill+"/versions", zipOf(t, map[string]string{"SKILL.md": "x"}), bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, post(w.adminA, "/skills/"+tenantSkill+"/versions", map[string]any{"url": "http://example.com/r.git"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(w.adminA, "/skills/"+tenantSkill+"/versions", map[string]any{"url": "https://169.254.169.254/r.git"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.upload("/skills/"+p2Skill+"/versions", zipOf(t, map[string]string{"SKILL.md": "# deploy"}), bearer(w.memberA), h), http.StatusCreated, "")
	r = c.do(http.MethodGet, "/skills/"+tenantSkill+"/versions", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if items := r.body["items"].([]any); len(items) != 1 {
		t.Fatalf("versions: %v", items)
	}
	expect(t, c.do(http.MethodGet, "/skills/"+tenantSkill, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// --- MCP：引用密钥只能是对该层级可用的 env / file 密钥；被引用的密钥不能撤销。
	sec := func(token string, body map[string]any) string {
		t.Helper()
		r := post(token, "/secrets", body)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	jiraToken := sec(w.adminA, map[string]any{"scope": "tenant", "name": "jira", "type": "env", "env_name": "JIRA_TOKEN", "value": "jira-secret"})
	p2Token := sec(w.memberA, map[string]any{"scope": "project", "project_id": w.p2, "name": "p2", "type": "file", "value": "x"})
	own := sec(w.memberA, map[string]any{"scope": "user", "name": "own", "type": "file", "value": "x"})
	remote := func(scope, project, secretID string) map[string]any {
		return map[string]any{
			"scope": scope, "project_id": project, "name": "jira", "kind": "remote",
			"remote": map[string]any{
				"url": "https://mcp.example.com/jira", "transport": "streamable_http",
				"headers": []map[string]any{{"name": "Authorization", "secret_id": secretID, "prefix": "Bearer "}},
			},
		}
	}
	r = post(w.adminA, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "jira", "kind": "remote",
		"remote": map[string]any{
			"url": "https://mcp.example.com/jira", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": jiraToken, "prefix": "Bearer "}},
		},
	})
	expect(t, r, http.StatusCreated, "")
	tenantMcp := r.str("id")
	if r.body["config_version"] != float64(1) || strings.Contains(r.raw(), "jira-secret") {
		t.Fatalf("mcp: %v", r.body)
	}
	expect(t, post(w.memberA, "/mcp-servers", remote("project", w.p2, own)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(w.adminA, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "x", "kind": "remote",
		"remote": map[string]any{
			"url": "https://mcp.example.com", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "A", "secret_id": p2Token}},
		},
	}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = post(w.memberA, "/mcp-servers", remote("project", w.p2, p2Token))
	expect(t, r, http.StatusCreated, "")
	expect(t, post(w.adminA, "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "bad", "kind": "stdio",
		"stdio": map[string]any{"command": "npx", "install": map[string]any{"type": "npm", "package": "@acme/mcp", "version": "^1"}},
	}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodDelete, "/secrets/"+jiraToken, nil, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	r = c.do(http.MethodPatch, "/mcp-servers/"+tenantMcp, map[string]any{"remote": map[string]any{"url": "https://mcp.example.com/v2", "transport": "sse"}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["config_version"] != float64(2) {
		t.Fatalf("config version must increase: %v", r.body)
	}

	// --- Agent 插件：只有租户管理员；上传后解析审查摘要；未发布前成员看不到；缺少密钥选择不能发布。
	expect(t, post(w.memberA, "/agent-plugins", map[string]any{"name": "sec", "agent": "claude-code"}), http.StatusForbidden, "PERMISSION_DENIED")
	r = post(w.adminA, "/agent-plugins", map[string]any{"name": "sec", "agent": "claude-code"})
	expect(t, r, http.StatusCreated, "")
	plugin := r.str("id")
	if r.str("mode") != "optional" {
		t.Fatalf("plugins default to optional: %v", r.body)
	}
	pluginZip := zipOf(t, map[string]string{
		"sec/.claude-plugin/plugin.json": `{"name":"sec","version":"0.3.0"}`,
		"sec/commands/review.md":         "x",
		"sec/hooks/hooks.json":           `{"hooks":{"PostToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"sh ${CLAUDE_PLUGIN_ROOT}/h.sh $SCANNER_TOKEN"}]}]}}`,
		"sec/.mcp.json":                  `{"mcpServers":{"scanner":{"type":"http","url":"https://scanner.example.com/mcp"}}}`,
	})
	expect(t, c.upload("/agent-plugins/"+plugin+"/versions", zipOf(t, map[string]string{".codex-plugin/plugin.json": `{"name":"x"}`}), bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.upload("/agent-plugins/"+plugin+"/versions", pluginZip, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	version := r.str("id")
	m := r.body["manifest"].(map[string]any)
	if r.body["approved"] != false || m["version"] != "0.3.0" || len(m["hooks"].([]any)) != 1 || m["env"].([]any)[0] != "SCANNER_TOKEN" ||
		m["domains"].([]any)[0] != "scanner.example.com" {
		t.Fatalf("plugin version: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/agent-plugins/"+plugin, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, post(w.adminA, "/agent-plugins/"+plugin+"/versions/"+version+":approve", nil), http.StatusConflict, "INVALID_STATE")
	scanner := sec(w.adminA, map[string]any{"scope": "tenant", "name": "scanner", "type": "env", "env_name": "SCANNER_TOKEN", "value": "s"})
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"secret_refs": []map[string]any{{"env_name": "SCANNER_TOKEN", "secret_id": own}}},
		bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"secret_refs": []map[string]any{{"env_name": "SCANNER_TOKEN", "secret_id": scanner}}},
		bearer(w.adminA), h), http.StatusOK, "")
	// 未发布的插件对成员不可见（不泄露是否存在）。
	expect(t, post(w.memberA, "/agent-plugins/"+plugin+"/versions/"+version+":approve", nil), http.StatusNotFound, "NOT_FOUND")
	r = post(w.adminA, "/agent-plugins/"+plugin+"/versions/"+version+":approve", nil)
	expect(t, r, http.StatusOK, "")
	if r.body["current_version"] != float64(1) {
		t.Fatalf("approved plugin: %v", r.body)
	}
	// 已发布版本的必需密钥不能通过修改引用绕过审批；失败不能改变原有引用。
	for _, refs := range [][]map[string]any{
		{},
		{{"env_name": "WRONG_TOKEN", "secret_id": scanner}},
	} {
		r := c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"secret_refs": refs}, bearer(w.adminA), h)
		expect(t, r, http.StatusConflict, "INVALID_STATE")
		missing := r.body["error"].(map[string]any)["details"].(map[string]any)["missing_env"].([]any)
		if len(missing) != 1 || missing[0] != "SCANNER_TOKEN" {
			t.Fatalf("missing plugin env: %v", r.body)
		}
	}
	r = c.do(http.MethodGet, "/agent-plugins/"+plugin, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	refs := r.body["secret_refs"].([]any)
	if len(refs) != 1 || refs[0].(map[string]any)["secret_id"] != scanner || refs[0].(map[string]any)["env_name"] != "SCANNER_TOKEN" {
		t.Fatalf("rejected update changed plugin refs: %v", refs)
	}
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"secret_refs": []map[string]any{{"env_name": "SCANNER_TOKEN", "secret_id": scanner}}},
		bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/agent-plugins/"+plugin, nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, post(w.memberA, "/agent-plugins/"+plugin+"/versions/"+version+":approve", nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/agent-plugins/"+plugin+"/versions", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")

	// --- 下发方式：项目管理员可以在本项目停用租户公用条目；成员不能设置；租户层只有租户管理员。
	assign := func(token, project, typ, id, mode string) response {
		t.Helper()
		return c.do(http.MethodPut, "/capability-assignments", map[string]any{"project_id": project, "capability_type": typ, "capability_id": id, "mode": mode}, bearer(token), h)
	}
	expect(t, assign(w.memberA, w.p1, "skill", tenantSkill, "disabled"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, assign(w.memberA, "", "skill", tenantSkill, "optional"), http.StatusForbidden, "PERMISSION_DENIED")
	r = assign(w.memberA, w.p2, "skill", tenantSkill, "disabled")
	expect(t, r, http.StatusOK, "")
	if r.str("mode") != "disabled" || r.str("tenant_mode") != "default" {
		t.Fatalf("assignment: %v", r.body)
	}
	expect(t, assign(w.adminA, "", "skill", tenantSkill, "disabled"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, assign(w.adminA, w.p1, "skill", p2Skill, "default"), http.StatusNotFound, "NOT_FOUND")
	expect(t, assign(w.adminA, "", "mcp", tenantMcp, "optional"), http.StatusOK, "")

	// 项目停用：普通成员的项目筛选、跨项目汇总、详情与 Skill 版本入口都隐藏；项目管理员仍能在管理视图
	// 中看到并恢复条目。memberA 是 p2 管理员，auditorA 在 p1、p3 都只是普通成员。
	for _, item := range []struct {
		typ, id string
	}{
		{"mcp", tenantMcp},
		{"plugin", plugin},
	} {
		expect(t, assign(w.memberA, w.p2, item.typ, item.id, "disabled"), http.StatusOK, "")
	}
	for _, item := range []struct {
		typ, id string
	}{
		{"skill", tenantSkill},
		{"mcp", tenantMcp},
		{"plugin", plugin},
	} {
		expect(t, assign(w.adminA, w.p1, item.typ, item.id, "disabled"), http.StatusOK, "")
	}
	listHas := func(token, path, id string) bool {
		t.Helper()
		r := c.do(http.MethodGet, path, nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		for _, raw := range r.body["items"].([]any) {
			if raw.(map[string]any)["id"] == id || raw.(map[string]any)["capability_id"] == id {
				return true
			}
		}
		return false
	}
	for _, item := range []struct {
		path, id string
	}{
		{"/skills", tenantSkill},
		{"/mcp-servers", tenantMcp},
		{"/agent-plugins", plugin},
	} {
		if listHas(w.auditorA, item.path+"?project_id="+w.p1, item.id) {
			t.Fatalf("disabled capability %s leaked to ordinary member from %s", item.id, item.path)
		}
		if !listHas(w.auditorA, item.path+"?project_id="+w.p3, item.id) || !listHas(w.auditorA, item.path, item.id) {
			t.Fatalf("capability %s enabled in another member project disappeared from %s", item.id, item.path)
		}
		if !listHas(w.memberA, item.path+"?project_id="+w.p2, item.id) {
			t.Fatalf("disabled capability %s missing from project administrator view %s", item.id, item.path)
		}
		if !listHas(w.adminA, item.path+"?project_id="+w.p1, item.id) {
			t.Fatalf("disabled capability %s missing from tenant administrator view %s", item.id, item.path)
		}
	}
	for _, item := range []struct {
		typ, id string
	}{
		{"skill", tenantSkill},
		{"mcp", tenantMcp},
		{"plugin", plugin},
	} {
		expect(t, assign(w.adminA, w.p3, item.typ, item.id, "disabled"), http.StatusOK, "")
	}
	for _, item := range []struct {
		path, id string
	}{
		{"/skills", tenantSkill},
		{"/mcp-servers", tenantMcp},
		{"/agent-plugins", plugin},
	} {
		if listHas(w.auditorA, item.path, item.id) {
			t.Fatalf("capability %s disabled in every member project leaked from %s", item.id, item.path)
		}
	}
	for _, path := range []string{"/skills/" + tenantSkill, "/mcp-servers/" + tenantMcp, "/agent-plugins/" + plugin} {
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.auditorA), h), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberA), h), http.StatusOK, "")
	}
	expect(t, c.do(http.MethodGet, "/skills/"+tenantSkill+"/versions", nil, bearer(w.auditorA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/skills/"+tenantSkill+"/versions", nil, bearer(w.memberA), h), http.StatusOK, "")
	for _, id := range []string{tenantSkill, tenantMcp, plugin} {
		if !listHas(w.memberA, "/capability-assignments?project_id="+w.p2, id) {
			t.Fatalf("disabled capability %s missing from assignment management view", id)
		}
		r := c.do(http.MethodGet, "/audit-logs?action=setCapabilityAssignment&resource_type=capability_assignment&resource_id="+id, nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		if len(r.body["items"].([]any)) == 0 {
			t.Fatalf("assignment audit for %s did not use capability_assignment resource type", id)
		}
	}
	// p1 后续实例开关断言依赖条目恢复为租户层方式；p2 保持停用以覆盖多项目汇总与管理视图。
	for _, item := range []struct {
		typ, id string
	}{
		{"skill", tenantSkill},
		{"mcp", tenantMcp},
		{"plugin", plugin},
	} {
		expect(t, assign(w.adminA, w.p1, item.typ, item.id, "inherit"), http.StatusOK, "")
	}

	// --- 实例开关：p1 的实例看到租户公用条目（不含 p2 的项目条目）；成员可以打开可选、关闭默认；管理员 403。
	r = post(w.memberA, "/instances", map[string]any{"name": "caps", "project_id": w.p1})
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	list := func() map[string]map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, "/instances/"+inst+"/capabilities", nil, bearer(w.memberA), h)
		expect(t, r, http.StatusOK, "")
		out := map[string]map[string]any{}
		for _, it := range r.body["items"].([]any) {
			m := it.(map[string]any)
			out[m["capability_id"].(string)] = m
		}
		return out
	}
	got := list()
	if r := c.do(http.MethodGet, "/instances/"+inst+"/capabilities", nil, bearer(w.memberA), h); r.body["managed_only"] != false {
		t.Fatalf("default policy: managed_only = %v", r.body["managed_only"])
	}
	if len(got) != 3 || got[tenantSkill]["enabled"] != true || got[plugin]["enabled"] != false || got[tenantMcp]["enabled"] != false ||
		got[tenantSkill]["version"] != float64(1) {
		t.Fatalf("instance capabilities: %v", got)
	}
	r = c.do(http.MethodPatch, "/instances/"+inst+"/capabilities", map[string]any{"items": []map[string]any{
		{"capability_type": "plugin", "capability_id": plugin, "enabled": true},
		{"capability_type": "skill", "capability_id": tenantSkill, "enabled": false},
	}}, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["managed_only"] != false {
		t.Fatalf("set response must carry managed_only: %v", r.body)
	}
	got = list()
	if got[plugin]["enabled"] != true || got[plugin]["member_set"] != true || got[tenantSkill]["enabled"] != false {
		t.Fatalf("after toggles: %v", got)
	}
	expect(t, c.do(http.MethodPatch, "/instances/"+inst+"/capabilities", map[string]any{"items": []map[string]any{
		{"capability_type": "skill", "capability_id": p2Skill, "enabled": true},
	}}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/instances/"+inst+"/capabilities", nil, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/instances/"+inst+"/capabilities", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	// 恢复默认：enabled 缺省。
	expect(t, c.do(http.MethodPatch, "/instances/"+inst+"/capabilities", map[string]any{"items": []map[string]any{
		{"capability_type": "skill", "capability_id": tenantSkill},
	}}, bearer(w.memberA), h), http.StatusOK, "")
	if got = list(); got[tenantSkill]["enabled"] != true || got[tenantSkill]["member_set"] != false {
		t.Fatalf("reset to default: %v", got[tenantSkill])
	}

	// --- 拉黑：只有租户管理员；拉黑后实例上不再出现。
	expect(t, c.do(http.MethodPatch, "/skills/"+p2Skill, map[string]any{"status": "blocked"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/skills/"+tenantSkill, map[string]any{"status": "blocked"}, bearer(w.adminA), h), http.StatusOK, "")
	if _, ok := list()[tenantSkill]; ok {
		t.Fatal("a blocked skill must not appear on instances")
	}
	expect(t, c.do(http.MethodGet, "/skills/"+tenantSkill, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")

	// 删除插件后实例开关一并删除；被插件引用的密钥在删除插件后可以撤销。
	expect(t, c.do(http.MethodDelete, "/secrets/"+scanner, nil, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodDelete, "/agent-plugins/"+plugin, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	if _, ok := list()[plugin]; ok {
		t.Fatal("a deleted plugin must not appear on instances")
	}
	expect(t, c.do(http.MethodDelete, "/secrets/"+scanner, nil, bearer(w.adminA), h), http.StatusNoContent, "")
}

// TestCapabilityDelivery（M1b 任务 S2）：实例启动时随配置下发启用的 Skill、MCP 与插件（含密钥的值，只在内存中经过）；
// 成员开关、拉黑与新版本推送到运行中的实例。
func TestCapabilityDelivery(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	post := func(path string, body any) response {
		t.Helper()
		r := c.do(http.MethodPost, path, body, bearer(w.adminA), h)
		if r.status >= 300 {
			t.Fatalf("POST %s: %d %v", path, r.status, r.body)
		}
		return r
	}
	skill := post("/skills", map[string]any{"scope": "tenant", "name": "review"}).str("id")
	expect(t, c.upload("/skills/"+skill+"/versions", zipOf(t, map[string]string{"SKILL.md": "# v1"}), bearer(w.adminA), h), http.StatusCreated, "")
	token := post("/secrets", map[string]any{"scope": "tenant", "name": "jira", "type": "env", "env_name": "JIRA_TOKEN", "value": "jira-secret"}).str("id")
	post("/mcp-servers", map[string]any{
		"scope": "tenant", "name": "jira", "kind": "remote", "applicable_agents": []string{"claude-code"},
		"remote": map[string]any{
			"url": "https://mcp.example.com", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": token, "prefix": "Bearer "}},
		},
	})
	scanner := post("/secrets", map[string]any{"scope": "tenant", "name": "scanner", "type": "env", "env_name": "SCANNER_TOKEN", "value": "scan-secret"}).str("id")
	plugin := post("/agent-plugins", map[string]any{"name": "sec", "agent": "claude-code"}).str("id")
	r := c.upload("/agent-plugins/"+plugin+"/versions", zipOf(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"sec","version":"0.3.0"}`,
		"hooks/hooks.json":           `{"hooks":{"PostToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"check $SCANNER_TOKEN"}]}]}}`,
	}), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"secret_refs": []map[string]any{{"env_name": "SCANNER_TOKEN", "secret_id": scanner}}}, bearer(w.adminA), h), http.StatusOK, "")
	post("/agent-plugins/"+plugin+"/versions/"+r.str("id")+":approve", nil)

	// 启动时随配置下发：Skill（默认启用）与 MCP（密钥的值拼上前缀）；可选的插件不下发。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "deliver", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	lp.waitState(t, inst, "running")
	caps := f.rt.lastConfig().Capabilities
	if caps == nil || len(caps.Skills) != 1 || caps.Skills[0].Name != "review" || len(caps.Skills[0].Zip) == 0 || len(caps.Plugins) != 0 {
		t.Fatalf("start capabilities: %+v", caps)
	}
	if len(caps.MCP) != 1 || caps.MCP[0].Headers[0].Value != "Bearer jira-secret" || !caps.MCP[0].Headers[0].Secret ||
		caps.MCP[0].Agents[0] != "claude-code" {
		t.Fatalf("mcp payload: %+v", caps.MCP)
	}
	if auditCount(t, "useCapabilitySecrets", inst, "success") != 1 {
		t.Fatal("decrypting capability secrets must be audited")
	}

	// 成员打开插件：推送到运行中的实例（含插件需要的密钥）。
	pushes := f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/instances/"+inst+"/capabilities", map[string]any{"items": []map[string]any{
		{"capability_type": "plugin", "capability_id": plugin, "enabled": true},
	}}, bearer(w.memberA), h), http.StatusOK, "")
	eventually(t, "capabilities pushed", func() bool { return f.rt.pushes.Load() > pushes })
	got := f.rt.lastCapabilities()
	if len(got.Plugins) != 1 || got.Plugins[0].Tag != "0.3.0-og.1" || got.Plugins[0].Env["SCANNER_TOKEN"] != "scan-secret" || len(got.Plugins[0].Zip) == 0 {
		t.Fatalf("plugin push: %+v", got.Plugins)
	}

	// 模拟旧服务留下的无效已发布配置；下次同步移除插件并审计，不下发缺密钥的包。
	ctx := context.Background()
	if err := db.WithTenant(ctx, w.tenantA, "", func(q *sqlc.Queries) error {
		_, err := q.UpdateAgentPlugin(ctx, sqlc.UpdateAgentPluginParams{TenantID: w.tenantA, ID: plugin, SecretRefs: []byte("[]"), SecretIds: []string{}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pushes = f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"description": "trigger reconciliation"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "invalid plugin removed", func() bool {
		return f.rt.pushes.Load() > pushes && len(f.rt.lastCapabilities().Plugins) == 0
	})
	r = c.do(http.MethodGet, "/audit-logs?action=useCapabilitySecrets&resource_id="+inst, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	params := r.body["items"].([]any)[0].(map[string]any)["params"].(map[string]any)
	if skipped, ok := params["skipped_plugin_ids"].([]any); !ok || len(skipped) != 1 || skipped[0] != plugin {
		t.Fatalf("missing skipped plugin audit: %v", params)
	}
	pushes = f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"secret_refs": []map[string]any{{"env_name": "SCANNER_TOKEN", "secret_id": scanner}}}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "repaired plugin delivered", func() bool {
		ps := f.rt.lastCapabilities().Plugins
		return f.rt.pushes.Load() > pushes && len(ps) == 1 && ps[0].Env["SCANNER_TOKEN"] == "scan-secret"
	})

	// 拉黑 Skill：推送后不再包含。
	pushes = f.rt.pushes.Load()
	expect(t, c.do(http.MethodPatch, "/skills/"+skill, map[string]any{"status": "blocked"}, bearer(w.adminA), h), http.StatusOK, "")
	eventually(t, "push after block", func() bool { return f.rt.pushes.Load() > pushes && len(f.rt.lastCapabilities().Skills) == 0 })

	// 新的插件版本确认后推送新版本号。
	pushes = f.rt.pushes.Load()
	r = c.upload("/agent-plugins/"+plugin+"/versions", zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"sec","version":"0.4.0"}`}), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	post("/agent-plugins/"+plugin+"/versions/"+r.str("id")+":approve", nil)
	eventually(t, "push after approve", func() bool {
		ps := f.rt.lastCapabilities().Plugins
		return f.rt.pushes.Load() > pushes && len(ps) == 1 && ps[0].Tag == "0.4.0-og.2"
	})
}

// TestManagedOnlyCapabilities covers the tenant policy update through River delivery
// and the system audit of names returned by the runtime agent.
func TestManagedOnlyCapabilities(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "managed-only", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	instanceID := instOf(r)["id"].(string)
	lp.waitState(t, instanceID, "running")
	if caps := f.rt.lastConfig().Capabilities; caps == nil || caps.ManagedOnly {
		t.Fatalf("default policy must allow personal capabilities: %+v", caps)
	}
	// 实例条目列表的 managed_only 与同步计划同一规则（t3code#52）：所有者可见；跨租户 404。
	listManagedOnly := func(want bool) {
		t.Helper()
		r := c.do(http.MethodGet, "/instances/"+instanceID+"/capabilities", nil, bearer(w.memberA), h)
		expect(t, r, http.StatusOK, "")
		if got, ok := r.body["managed_only"].(bool); !ok || got != want {
			t.Fatalf("instance capability list managed_only = %v, want %v", r.body["managed_only"], want)
		}
	}
	listManagedOnly(false)
	expect(t, c.do(http.MethodGet, "/instances/"+instanceID+"/capabilities", nil, bearer(w.memberB), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")

	removed := []string{"claude-code skill personal-review", "codex mcp personal-search", "claude-code plugin personal@community"}
	f.rt.setUnmanagedCapabilities(removed)
	updatePolicy := func(allow bool) response {
		t.Helper()
		return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
			"min_sandbox_level": "standard", "allow_member_capabilities": allow,
		}, bearer(w.adminA))
	}
	pushes := f.rt.pushes.Load()
	expect(t, updatePolicy(false), http.StatusOK, "")
	eventually(t, "managed-only policy delivered", func() bool {
		return f.rt.pushes.Load() > pushes && f.rt.lastCapabilities().ManagedOnly
	})
	listManagedOnly(true)
	expect(t, c.do(http.MethodGet, "/instances/"+instanceID+"/capabilities", nil, bearer(w.memberB), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	eventually(t, "unmanaged capability removal audited", func() bool {
		return auditCount(t, "removeUnmanagedCapabilities", instanceID, "success") == 1
	})
	r = c.do(http.MethodGet, "/audit-logs?action=removeUnmanagedCapabilities&resource_id="+instanceID, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	items := r.body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected one removal audit, got %d", len(items))
	}
	entry := items[0].(map[string]any)
	if entry["actor_type"] != "system" || entry["resource_type"] != "instance" || entry["resource_id"] != instanceID || entry["tenant_id"] != w.tenantA {
		t.Fatalf("removal audit scope: %v", entry)
	}
	params := entry["params"].(map[string]any)
	names, ok := params["removed"].([]any)
	if !ok || len(names) != len(removed) || params["count"] != float64(len(removed)) || len(params) != 2 {
		t.Fatalf("removal audit must contain only names and count: %v", params)
	}
	for i, name := range removed {
		if names[i] != name {
			t.Fatalf("removal audit names: %v", names)
		}
	}

	// Relaxing the policy also resynchronizes the running instance without a removal audit.
	pushes = f.rt.pushes.Load()
	expect(t, updatePolicy(true), http.StatusOK, "")
	eventually(t, "personal capabilities allowed again", func() bool {
		return f.rt.pushes.Load() > pushes && !f.rt.lastCapabilities().ManagedOnly
	})
	listManagedOnly(false)
	if count := auditCount(t, "removeUnmanagedCapabilities", instanceID, "success"); count != 1 {
		t.Fatalf("empty removal results must not emit audits, got %d", count)
	}
}

func TestManagedOnlyCapabilitiesAtStartup(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	f.rt.setUnmanagedCapabilities([]string{"codex skill personal-startup"})
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "managed-startup", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	instanceID := instOf(r)["id"].(string)
	lp.waitState(t, instanceID, "running")
	if caps := f.rt.lastConfig().Capabilities; caps == nil || !caps.ManagedOnly {
		t.Fatalf("startup must enforce tenant managed-only policy: %+v", caps)
	}
	r = c.do(http.MethodGet, "/instances/"+instanceID+"/capabilities", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["managed_only"] != true {
		t.Fatalf("instance capability list must match the startup plan: managed_only = %v", r.body["managed_only"])
	}
	eventually(t, "startup capability removal audited", func() bool {
		return auditCount(t, "removeUnmanagedCapabilities", instanceID, "success") == 1
	})
}

// TestCapabilityEgress（M1b 任务 S3）：启用远程 MCP 或发布需要远程域名的插件时，平台列出未放行的域名；管理员确认后才加入
// 出站白名单（租户公用 → 租户级规则；项目管理员确认项目自用 MCP → 放行申请，租户管理员审批后生效）。
func TestCapabilityEgress(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	remote := func(scope, project, name, url string) map[string]any {
		return map[string]any{
			"scope": scope, "project_id": project, "name": name, "kind": "remote",
			"remote": map[string]any{"url": url, "transport": "streamable_http"},
		}
	}
	egress := func(token, path string) map[string]map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, path, nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		out := map[string]map[string]any{}
		for _, it := range r.body["items"].([]any) {
			m := it.(map[string]any)
			out[m["domain"].(string)] = m
		}
		return out
	}

	// 租户公用的远程 MCP：新建时提示未放行的域名；成员不能查看或确认。
	r := c.do(http.MethodPost, "/mcp-servers", remote("tenant", "", "jira", "https://mcp.acme.example/jira"), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	jira := r.str("id")
	if d := r.body["uncovered_domains"].([]any); len(d) != 1 || d[0] != "mcp.acme.example" {
		t.Fatalf("uncovered domains: %v", r.body)
	}
	if st := egress(w.adminA, "/mcp-servers/"+jira+"/egress")["mcp.acme.example"]; st["status"] != "missing" || st["port"] != float64(443) {
		t.Fatalf("egress: %v", st)
	}
	expect(t, c.do(http.MethodGet, "/mcp-servers/"+jira+"/egress", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/mcp-servers/"+jira+"/egress:allow", map[string]any{}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/mcp-servers/"+jira+"/egress:allow", map[string]any{"domains": []string{"other.example"}}, bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/mcp-servers/"+jira+"/egress", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 确认后加入租户级规则（来源 capability）；规则下发到节点由出站测试覆盖。
	r = c.do(http.MethodPost, "/mcp-servers/"+jira+"/egress:allow", map[string]any{}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if st := r.body["items"].([]any)[0].(map[string]any); st["status"] != "allowed" {
		t.Fatalf("after allow: %v", st)
	}
	rules := c.do(http.MethodGet, "/egress-rules", nil, bearer(w.adminA), h)
	found := false
	for _, it := range rules.body["items"].([]any) {
		m := it.(map[string]any)
		if m["domain"] == "mcp.acme.example" && m["source"] == "capability" && m["project_id"] == nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("tenant rule from the capability: %v", rules.body)
	}
	if r = c.do(http.MethodGet, "/mcp-servers/"+jira, nil, bearer(w.adminA), h); len(r.body["uncovered_domains"].([]any)) != 0 {
		t.Fatalf("no uncovered domains after allow: %v", r.body)
	}
	// 再次确认不会重复添加规则。
	before := len(rules.body["items"].([]any))
	expect(t, c.do(http.MethodPost, "/mcp-servers/"+jira+"/egress:allow", map[string]any{}, bearer(w.adminA), h), http.StatusOK, "")
	if after := len(c.do(http.MethodGet, "/egress-rules", nil, bearer(w.adminA), h).body["items"].([]any)); after != before {
		t.Fatalf("rules duplicated: %d → %d", before, after)
	}

	// 预设已覆盖的域名不需要确认。
	r = c.do(http.MethodPost, "/mcp-servers", remote("tenant", "", "gh", "https://github.com/mcp"), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	if d := r.body["uncovered_domains"].([]any); len(d) != 0 {
		t.Fatalf("preset domains are already allowed: %v", d)
	}

	// 拒绝规则优先：确认后仍为 denied，不添加规则。
	expect(t, c.do(http.MethodPost, "/egress-rules", map[string]any{"domain": "blocked.example.org", "action": "deny"}, bearer(w.adminA), h), http.StatusCreated, "")
	blocked := c.do(http.MethodPost, "/mcp-servers", remote("tenant", "", "blocked", "https://blocked.example.org"), bearer(w.adminA), h).str("id")
	r = c.do(http.MethodPost, "/mcp-servers/"+blocked+"/egress:allow", map[string]any{}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if st := r.body["items"].([]any)[0].(map[string]any); st["status"] != "denied" {
		t.Fatalf("deny rule wins: %v", st)
	}

	// 项目自用 MCP：项目管理员确认 → 放行申请（pending）；租户管理员批准后 allowed。
	r = c.do(http.MethodPost, "/mcp-servers", remote("project", w.p2, "wiki", "https://wiki.p2.example:8443/mcp"), bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	wiki := r.str("id")
	r = c.do(http.MethodPost, "/mcp-servers/"+wiki+"/egress:allow", map[string]any{}, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	st := r.body["items"].([]any)[0].(map[string]any)
	if st["status"] != "pending" || st["request_id"] == "" || st["port"] != float64(8443) {
		t.Fatalf("project admin confirmation becomes a request: %v", st)
	}
	expect(t, c.do(http.MethodPost, "/egress-rule-requests/"+st["request_id"].(string)+":approve", nil, bearer(w.adminA), h), http.StatusOK, "")
	if st := egress(w.memberA, "/mcp-servers/"+wiki+"/egress")["wiki.p2.example"]; st["status"] != "allowed" {
		t.Fatalf("after approval: %v", st)
	}

	// 插件：上传后提示未放行的域名；发布时一并确认（只能是插件需要的域名）。
	plugin := c.do(http.MethodPost, "/agent-plugins", map[string]any{"name": "sec", "agent": "claude-code"}, bearer(w.adminA), h).str("id")
	r = c.upload("/agent-plugins/"+plugin+"/versions", zipOf(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"sec","version":"1.0.0"}`,
		".mcp.json":                  `{"mcpServers":{"scanner":{"type":"http","url":"https://scanner.example.com/mcp"}}}`,
	}), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	version := r.str("id")
	if d := r.body["uncovered_domains"].([]any); len(d) != 1 || d[0] != "scanner.example.com" {
		t.Fatalf("plugin uncovered domains: %v", r.body)
	}
	if st := egress(w.adminA, "/agent-plugins/"+plugin+"/egress?version_id="+version)["scanner.example.com"]; st["status"] != "missing" {
		t.Fatalf("plugin egress: %v", st)
	}
	expect(t, c.do(http.MethodPost, "/agent-plugins/"+plugin+"/versions/"+version+":approve", map[string]any{"allow_domains": []string{"evil.example"}}, bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	if r = c.do(http.MethodGet, "/agent-plugins/"+plugin, nil, bearer(w.adminA), h); r.body["current_version"] != float64(0) {
		t.Fatalf("a rejected confirmation must not publish the version: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/agent-plugins/"+plugin+"/versions/"+version+":approve", map[string]any{"allow_domains": []string{"scanner.example.com"}}, bearer(w.adminA), h),
		http.StatusOK, "")
	if st := egress(w.adminA, "/agent-plugins/"+plugin+"/egress")["scanner.example.com"]; st["status"] != "allowed" {
		t.Fatalf("plugin domain allowed on approval: %v", st)
	}
	// 自动放行失败必须回滚版本发布；元数据主机名永远不能加入白名单。
	r = c.upload("/agent-plugins/"+plugin+"/versions", zipOf(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"sec","version":"2.0.0"}`,
		".mcp.json":                  `{"mcpServers":{"metadata":{"type":"http","url":"http://metadata.google.internal/"}}}`,
	}), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	badVersion := r.str("id")
	expect(t, c.do(http.MethodPost, "/agent-plugins/"+plugin+"/versions/"+badVersion+":approve", map[string]any{
		"allow_domains": []string{"metadata.google.internal"},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	if r = c.do(http.MethodGet, "/agent-plugins/"+plugin, nil, bearer(w.adminA), h); r.body["current_version"] != float64(1) {
		t.Fatalf("failed egress allow must roll back plugin publication: %v", r.body)
	}
	for _, a := range []string{"allowMcpServerEgress"} {
		if auditCount(t, a, jira, "success") < 1 {
			t.Fatalf("%s must be audited", a)
		}
	}
	if auditCount(t, "allowAgentPluginEgress", plugin, "success") != 1 {
		t.Fatal("allowAgentPluginEgress must be audited")
	}
}
