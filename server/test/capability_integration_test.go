//go:build integration

package test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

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
	auditorID := mustUserID(t, c, w.auditorA)
	expect(t, post(w.adminA, "/projects/"+w.p1+"/members", map[string]any{"user_id": auditorID, "role": "project_member"}), http.StatusCreated, "")
	expect(t, post(w.adminA, "/projects/"+w.p3+"/members", map[string]any{"user_id": auditorID, "role": "project_member"}), http.StatusCreated, "")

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
	expect(t, post(w.memberA, "/agent-plugins/"+plugin+"/versions/"+version+":approve", nil), http.StatusNotFound, "NOT_FOUND")
	r = post(w.adminA, "/agent-plugins/"+plugin+"/versions/"+version+":approve", nil)
	expect(t, r, http.StatusOK, "")
	if r.body["current_version"] != float64(1) {
		t.Fatalf("approved plugin: %v", r.body)
	}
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
	for _, item := range []struct {
		typ, id string
	}{
		{"skill", tenantSkill},
		{"mcp", tenantMcp},
		{"plugin", plugin},
	} {
		expect(t, assign(w.adminA, w.p1, item.typ, item.id, "inherit"), http.StatusOK, "")
	}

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
	expect(t, c.do(http.MethodPatch, "/instances/"+inst+"/capabilities", map[string]any{"items": []map[string]any{
		{"capability_type": "skill", "capability_id": tenantSkill},
	}}, bearer(w.memberA), h), http.StatusOK, "")
	if got = list(); got[tenantSkill]["enabled"] != true || got[tenantSkill]["member_set"] != false {
		t.Fatalf("reset to default: %v", got[tenantSkill])
	}

	expect(t, c.do(http.MethodPatch, "/skills/"+p2Skill, map[string]any{"status": "blocked"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/skills/"+tenantSkill, map[string]any{"status": "blocked"}, bearer(w.adminA), h), http.StatusOK, "")
	if _, ok := list()[tenantSkill]; ok {
		t.Fatal("a blocked skill must not appear on instances")
	}
	expect(t, c.do(http.MethodGet, "/skills/"+tenantSkill, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodDelete, "/secrets/"+scanner, nil, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodDelete, "/agent-plugins/"+plugin, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	if _, ok := list()[plugin]; ok {
		t.Fatal("a deleted plugin must not appear on instances")
	}
	expect(t, c.do(http.MethodDelete, "/secrets/"+scanner, nil, bearer(w.adminA), h), http.StatusNoContent, "")
}

func TestCapabilityDelivery(t *testing.T) {
	t.Run("projected", func(t *testing.T) { testCapabilityDelivery(t, true) })
	t.Run("legacy", func(t *testing.T) { testCapabilityDelivery(t, false) })
}

func (lp *lifecyclePlatform) setupDeliveryProviders(t *testing.T, rt *fakeRuntime) {
	t.Helper()
	c, w := lp.c, lp.w
	rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	for _, provider := range []string{"anthropic", "openai"} {
		r := c.do(http.MethodPost, "/model-providers", map[string]any{
			"type": provider, "name": provider, "api_key": "test-" + provider,
			"models": []map[string]any{{"slug": provider + "-test"}}, "allowed_project_ids": []string{w.p1},
		}, bearer(w.adminA), tenantHeader(w.slugA))
		if r.status != http.StatusCreated {
			t.Fatalf("create delivery provider returned %d", r.status)
		}
	}
}

func testCapabilityDelivery(t *testing.T, projected bool) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.managedPolicy.Store(true)
	f.rt.projection.Store(projected)
	post := func(path string, body any) response {
		t.Helper()
		r := c.do(http.MethodPost, path, body, bearer(w.adminA), h)
		if r.status >= 300 {
			t.Fatalf("POST %s returned %d", path, r.status)
		}
		return r
	}
	agents := []string{}
	if projected {
		agents = []string{"claude-code"}
		lp.setupDeliveryProviders(t, f.rt)
	}
	skill := post("/skills", map[string]any{"scope": "tenant", "name": "review"}).str("id")
	expect(t, c.upload("/skills/"+skill+"/versions", zipOf(t, map[string]string{"SKILL.md": "# v1"}), bearer(w.adminA), h), http.StatusCreated, "")
	token := post("/secrets", map[string]any{"scope": "tenant", "name": "jira", "type": "env", "env_name": "JIRA_TOKEN", "value": "jira-secret"}).str("id")
	jira := post("/mcp-servers", map[string]any{
		"scope": "tenant", "name": "jira", "kind": "remote", "applicable_agents": agents,
		"remote": map[string]any{
			"url": "https://mcp.example.com", "transport": "streamable_http",
			"headers": []map[string]any{{"name": "Authorization", "secret_id": token, "prefix": "Bearer "}},
		},
	}).str("id")
	scanner := post("/secrets", map[string]any{"scope": "tenant", "name": "scanner", "type": "env", "env_name": "SCANNER_TOKEN", "value": "scan-secret"}).str("id")
	plugin := post("/agent-plugins", map[string]any{"name": "sec", "agent": "claude-code"}).str("id")
	r := c.upload("/agent-plugins/"+plugin+"/versions", zipOf(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"sec","version":"0.3.0"}`,
		"hooks/hooks.json":           `{"hooks":{"PostToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"check $SCANNER_TOKEN"}]}]}}`,
	}), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"secret_refs": []map[string]any{{"env_name": "SCANNER_TOKEN", "secret_id": scanner}}}, bearer(w.adminA), h), http.StatusOK, "")
	post("/agent-plugins/"+plugin+"/versions/"+r.str("id")+":approve", nil)

	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "deliver", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	confirmed := func(previous int64) runtimeagent.Capabilities {
		t.Helper()
		view := lp.waitState(t, inst, "running")
		cfg := f.rt.lastConfig()
		caps := cfg.Capabilities
		if caps == nil || caps.Revision <= previous {
			t.Fatal("missing fresh capability configuration")
		}
		if projected {
			expanded, err := expandProjectedConfig(cfg)
			p := expanded.ManagedProjection
			if err != nil || p == nil || len(p.MCP.Rules) != 1 || len(p.MCPLimitations) != 0 {
				t.Fatal("expected a usable MCP projection")
			}
			rule := p.MCP.Rules[0]
			if rule.Name != "jira" || rule.Source != "native" || len(rule.Targets) != 1 ||
				rule.Targets[0].Driver != domain.ProviderDriverClaudeAgent || len(p.Providers) < 2 {
				t.Fatal("Jira must be bound exclusively to the Claude provider")
			}
			application, _ := view.body["policy_application"].(map[string]any)
			if application["state"] != "loaded" || application["projection_version"] != float64(domain.ManagedProjectionVersion) ||
				application["normalized_digest"] != p.NormalizedDigest || application["config_seq"] != float64(cfg.ConfigSeq) ||
				application["capability_revision"] != float64(caps.Revision) {
				t.Fatalf("instance did not confirm projection loaded %t digest %t sequence %t revision %t",
					application["state"] == "loaded", application["normalized_digest"] == p.NormalizedDigest,
					application["config_seq"] == float64(cfg.ConfigSeq), application["capability_revision"] == float64(caps.Revision))
			}
		}
		return *caps
	}
	checkJira := func(caps runtimeagent.Capabilities) {
		t.Helper()
		if len(caps.MCP) != 1 || len(caps.PolicyMCPs) != 1 || !caps.PolicyMCPs[0].Enabled || caps.PolicyMCPs[0].Name != "jira" {
			t.Fatal("expected a single enabled Jira server")
		}
		m := caps.MCP[0]
		if m.ID != jira || m.Name != "jira" || m.Kind != "remote" || m.URL != "https://mcp.example.com" ||
			m.Transport != "streamable_http" || !slices.Equal(m.Agents, agents) || len(m.Headers) != 1 ||
			m.Headers[0].Name != "Authorization" || m.Headers[0].Value != "Bearer jira-secret" || !m.Headers[0].Secret {
			t.Fatal("incorrect Jira transport, agent scope or credential delivery")
		}
	}
	caps := confirmed(0)
	checkJira(caps)
	if !projected {
		lp.checkLegacyDelivery(t, inst, "startup", caps.Revision)
	}
	if len(caps.Skills) != 1 || caps.Skills[0].Name != "review" || len(caps.Skills[0].Zip) == 0 || len(caps.Plugins) != 0 {
		t.Fatal("startup must include the review skill archive and no plugins")
	}
	if auditCount(t, "useCapabilitySecrets", inst, "success") != 1 {
		t.Fatal("decrypting capability secrets must be audited")
	}
	if projected {
		before := f.rt.pushes.Load()
		expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"description": "reviewed"}, bearer(w.adminA), h), http.StatusOK, "")
		eventually(t, "same-revision managed capability push", func() bool {
			return f.rt.pushes.Load() > before
		})
		pushed := f.rt.lastCapabilities()
		checkJira(pushed)
		if pushed.Revision != caps.Revision || len(pushed.Plugins) != 0 || len(pushed.Skills) != 1 {
			t.Fatal("metadata update changed the managed capability payload")
		}
	}

	firstRevision := caps.Revision
	firstConfig := f.rt.configs.Load()
	pushes := f.rt.pushes.Load()
	awaitDelivery := func(change string, matches func(runtimeagent.Capabilities) bool) {
		t.Helper()
		if projected {
			if caps.Revision == firstRevision {
				eventually(t, "automatic restart for first capability change", func() bool {
					return f.rt.configs.Load() > firstConfig
				})
			} else {
				eventually(t, "managed capability restart requested", func() bool {
					return lp.instance(w.memberA, inst).str("capability_restart_required_at") != ""
				})
				expect(t, c.do(http.MethodPost, "/instances/"+inst+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
			}
			caps = confirmed(caps.Revision)
		} else {
			lp.checkLegacyDelivery(t, inst, change, caps.Revision)
			eventually(t, "legacy push after "+change, func() bool {
				view := lp.instance(w.memberA, inst)
				if view.str("state") != "running" || view.str("capability_restart_required_at") != "" {
					t.Fatal("unrestricted legacy capability change unexpectedly required a restart")
				}
				next := f.rt.lastCapabilities()
				return f.rt.pushes.Load() > pushes && next.Revision > caps.Revision && matches(next)
			})
			caps = f.rt.lastCapabilities()
			lp.checkLegacyDelivery(t, inst, change, caps.Revision)
			pushes = f.rt.pushes.Load()
		}
		checkJira(caps)
		if !matches(caps) {
			t.Fatalf("incorrect capability delivery after %s", change)
		}
	}
	expect(t, c.do(http.MethodPatch, "/instances/"+inst+"/capabilities", map[string]any{"items": []map[string]any{
		{"capability_type": "plugin", "capability_id": plugin, "enabled": true},
	}}, bearer(w.memberA), h), http.StatusOK, "")
	awaitDelivery("plugin enablement", func(next runtimeagent.Capabilities) bool {
		return len(next.Plugins) == 1 && next.Plugins[0].Tag == "0.3.0-og.1" &&
			next.Plugins[0].Env["SCANNER_TOKEN"] == "scan-secret" && len(next.Plugins[0].Zip) > 0
	})

	ctx := context.Background()
	if err := db.WithTenant(ctx, w.tenantA, "", func(q *sqlc.Queries) error {
		_, err := q.UpdateAgentPlugin(ctx, sqlc.UpdateAgentPluginParams{TenantID: w.tenantA, ID: plugin, SecretRefs: []byte("[]"), SecretIds: []string{}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"description": "trigger reconciliation"}, bearer(w.adminA), h), http.StatusOK, "")
	awaitDelivery("plugin invalidation", func(next runtimeagent.Capabilities) bool {
		return len(next.Plugins) == 0
	})
	if projected && !slices.Contains(f.rt.eventSnapshot(), "revoke_capabilities") {
		t.Fatal("missing revocation of the invalid plugin's previous grant")
	}
	r = c.do(http.MethodGet, "/audit-logs?action=useCapabilitySecrets&resource_id="+inst, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	params := r.body["items"].([]any)[0].(map[string]any)["params"].(map[string]any)
	if skipped, ok := params["skipped_plugin_ids"].([]any); !ok || len(skipped) != 1 || skipped[0] != plugin {
		t.Fatal("missing skipped plugin audit")
	}
	expect(t, c.do(http.MethodPatch, "/agent-plugins/"+plugin, map[string]any{"secret_refs": []map[string]any{{"env_name": "SCANNER_TOKEN", "secret_id": scanner}}}, bearer(w.adminA), h), http.StatusOK, "")
	awaitDelivery("plugin repair", func(next runtimeagent.Capabilities) bool {
		return len(next.Plugins) == 1 && next.Plugins[0].Env["SCANNER_TOKEN"] == "scan-secret"
	})

	expect(t, c.do(http.MethodPatch, "/skills/"+skill, map[string]any{"status": "blocked"}, bearer(w.adminA), h), http.StatusOK, "")
	awaitDelivery("skill block", func(next runtimeagent.Capabilities) bool {
		return len(next.Skills) == 0
	})

	r = c.upload("/agent-plugins/"+plugin+"/versions", zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"sec","version":"0.4.0"}`}), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	post("/agent-plugins/"+plugin+"/versions/"+r.str("id")+":approve", nil)
	awaitDelivery("version approval", func(next runtimeagent.Capabilities) bool {
		return len(next.Plugins) == 1 && next.Plugins[0].Tag == "0.4.0-og.2" && len(next.Plugins[0].Zip) > 0
	})
}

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
	initial := f.rt.lastConfig().Capabilities
	if initial == nil || initial.ManagedOnly {
		t.Fatal("default policy must allow personal capabilities")
	}
	lp.checkLegacyDelivery(t, instanceID, "personal startup", initial.Revision)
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
	lp.checkLegacyDelivery(t, instanceID, "disable personal", initial.Revision)
	eventually(t, "managed-only policy delivered", func() bool {
		next := f.rt.lastCapabilities()
		return f.rt.pushes.Load() > pushes && next.ManagedOnly && next.Revision > initial.Revision
	})
	managed := f.rt.lastCapabilities()
	lp.checkLegacyDelivery(t, instanceID, "managed only", managed.Revision)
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

	pushes = f.rt.pushes.Load()
	expect(t, updatePolicy(true), http.StatusOK, "")
	eventually(t, "personal capabilities allowed again", func() bool {
		next := f.rt.lastCapabilities()
		return f.rt.pushes.Load() > pushes && !next.ManagedOnly && next.Revision > managed.Revision
	})
	lp.checkLegacyDelivery(t, instanceID, "enable personal", f.rt.lastCapabilities().Revision)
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
	caps := f.rt.lastConfig().Capabilities
	if caps == nil || !caps.ManagedOnly {
		t.Fatal("startup must enforce tenant managed-only policy")
	}
	lp.checkLegacyDelivery(t, instanceID, "managed startup", caps.Revision)
	r = c.do(http.MethodGet, "/instances/"+instanceID+"/capabilities", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["managed_only"] != true {
		t.Fatalf("instance capability list must match the startup plan: managed_only = %v", r.body["managed_only"])
	}
	eventually(t, "startup capability removal audited", func() bool {
		return auditCount(t, "removeUnmanagedCapabilities", instanceID, "success") == 1
	})
}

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
	before := len(rules.body["items"].([]any))
	expect(t, c.do(http.MethodPost, "/mcp-servers/"+jira+"/egress:allow", map[string]any{}, bearer(w.adminA), h), http.StatusOK, "")
	if after := len(c.do(http.MethodGet, "/egress-rules", nil, bearer(w.adminA), h).body["items"].([]any)); after != before {
		t.Fatalf("rules duplicated: %d → %d", before, after)
	}

	r = c.do(http.MethodPost, "/mcp-servers", remote("tenant", "", "gh", "https://github.com/mcp"), bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	if d := r.body["uncovered_domains"].([]any); len(d) != 0 {
		t.Fatalf("preset domains are already allowed: %v", d)
	}

	expect(t, c.do(http.MethodPost, "/egress-rules", map[string]any{"domain": "blocked.example.org", "action": "deny"}, bearer(w.adminA), h), http.StatusCreated, "")
	blocked := c.do(http.MethodPost, "/mcp-servers", remote("tenant", "", "blocked", "https://blocked.example.org"), bearer(w.adminA), h).str("id")
	r = c.do(http.MethodPost, "/mcp-servers/"+blocked+"/egress:allow", map[string]any{}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if st := r.body["items"].([]any)[0].(map[string]any); st["status"] != "denied" {
		t.Fatalf("deny rule wins: %v", st)
	}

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
