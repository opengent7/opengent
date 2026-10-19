//go:build integration

// Agent 目录与 Runtime 版本的端到端集成测试（M1a 任务 B7）。
package test

import (
	"net/http"
	"strings"
	"testing"
)

func TestAgentCatalog(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)

	// 所有已登录用户可读，内置 4 个 P0 预设。
	list := c.do(http.MethodGet, "/agents", nil, bearer(w.memberA))
	expect(t, list, http.StatusOK, "")
	keys := map[string]map[string]any{}
	for _, it := range list.body["items"].([]any) {
		a := it.(map[string]any)
		keys[a["key"].(string)] = a
	}
	for _, k := range []string{"claude-code", "codex", "opencode", "cursor"} {
		if keys[k] == nil {
			t.Fatalf("missing preset %s: %v", k, keys)
		}
	}
	if keys["claude-code"]["t3_provider"] != "claude" || keys["claude-code"]["enabled_by_default"] != true {
		t.Fatalf("claude-code preset: %v", keys["claude-code"])
	}
	expect(t, c.do(http.MethodGet, "/agents/agt_codex", nil, bearer(w.memberA)), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/agents/no-such-agent", nil, bearer(w.memberA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/agents", nil), http.StatusUnauthorized, "UNAUTHENTICATED")

	// 写操作只允许超级管理员（租户管理员也不行）。
	expect(t, c.do(http.MethodPatch, "/agents/opencode", map[string]any{"enabled_by_default": true}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r := c.do(http.MethodPatch, "/agents/opencode", map[string]any{"display_name": "OpenCode CLI"}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("display_name") != "OpenCode CLI" {
		t.Fatalf("update agent: %v", r.body)
	}

	// 版本生命周期：discovered → verified → published(stable → beta) → deprecated → blocked。
	ver := strings.ReplaceAll(uniqueSlug("2.1"), "-", ".")
	base := "/agents/claude-code/versions"
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, base, map[string]any{"version": ver, "compatible_runtime": ">=rt-1.0.0"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	if r.str("status") != "discovered" || r.str("agent_key") != "claude-code" {
		t.Fatalf("create version: %v", r.body)
	}
	versionID := r.str("id")
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver}, bearer(w.super)), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": "bad version"}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/agents/nope/versions", map[string]any{"version": "1.0.0"}, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")

	act := func(op string, body map[string]any) response {
		return c.do(http.MethodPost, base+"/"+ver+":"+op, body, bearer(w.super))
	}
	expect(t, act("publish", map[string]any{"channel": "stable"}), http.StatusConflict, "INVALID_STATE") // 未验证不能发布
	expect(t, act("verify", nil), http.StatusOK, "")
	expect(t, act("publish", map[string]any{"channel": "nightly"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = act("publish", map[string]any{"channel": "stable"})
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "published" || r.str("channel") != "stable" || r.str("released_at") == "" {
		t.Fatalf("publish: %v", r.body)
	}
	if r = act("publish", map[string]any{"channel": "beta"}); r.str("channel") != "beta" {
		t.Fatalf("switch channel: %v", r.body)
	}
	expect(t, act("deprecate", nil), http.StatusOK, "")
	expect(t, act("block", map[string]any{"reason": "  "}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = act("block", map[string]any{"reason": "CVE-2026-0001"})
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "blocked" || r.str("blocked_reason") != "CVE-2026-0001" {
		t.Fatalf("block: %v", r.body)
	}
	expect(t, act("verify", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, base+"/9.9.9:verify", nil, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, base+"/"+ver+":deprecate", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")

	versions := c.do(http.MethodGet, base, nil, bearer(w.memberA))
	found := false
	for _, it := range versions.body["items"].([]any) {
		found = found || it.(map[string]any)["id"] == versionID
	}
	if !found {
		t.Fatalf("version list misses %s", versionID)
	}
	for _, action := range []string{"createAgentVersion", "verifyAgentVersion", "deprecateAgentVersion", "blockAgentVersion"} {
		if n := auditCount(t, action, versionID, "success"); n != 1 {
			t.Errorf("%s audits: %d", action, n)
		}
	}
	if n := auditCount(t, "publishAgentVersion", versionID, "success"); n != 2 {
		t.Errorf("publishAgentVersion audits: %d", n)
	}
}

func TestRuntimeVersions(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	digest := strings.Repeat("ab", 32)
	image := "ghcr.io/opengent7/runtime@sha256:" + digest
	create := func(token, version string, extra map[string]any) response {
		body := map[string]any{"version": version, "image": image, "t3_version": "0.0.46-nightly.20261010.2922"}
		for k, v := range extra {
			body[k] = v
		}
		return c.do(http.MethodPost, "/runtimes", body, bearer(token))
	}
	act := func(token, version, op string, body map[string]any) response {
		return c.do(http.MethodPost, "/runtimes/"+version+":"+op, body, bearer(token))
	}
	v1, v2 := uniqueSlug("rt"), uniqueSlug("rt")

	expect(t, create(w.adminA, v1, nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(w.super, v1, map[string]any{"image": "ghcr.io/opengent7/runtime:latest"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.super, v1, map[string]any{"agent_constraints": map[string]any{"unknown-agent": ">=1"}}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r := create(w.super, v1, map[string]any{"runtime_agent_version": "0.1.0", "agent_constraints": map[string]any{"claude-code": ">=2.0.0"}})
	expect(t, r, http.StatusCreated, "")
	if r.str("status") != "testing" || r.body["is_default"] != false || r.str("image") != image {
		t.Fatalf("create runtime: %v", r.body)
	}
	if r.body["agent_constraints"].(map[string]any)["claude-code"] != ">=2.0.0" {
		t.Fatalf("constraints: %v", r.body)
	}
	rt1 := r.str("id")
	expect(t, create(w.super, v1, nil), http.StatusConflict, "CONFLICT")

	// 只有已发布的版本可以设为默认；默认版本唯一。
	expect(t, act(w.super, v1, "set-default", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.adminA, v1, "publish", nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, act(w.super, v1, "publish", nil), http.StatusOK, "")
	if r = act(w.super, v1, "set-default", runtimeTestOverride()); r.body["is_default"] != true {
		t.Fatalf("set default: %v", r.body)
	}
	create(w.super, v2, nil)
	expect(t, act(w.super, v2, "publish", nil), http.StatusOK, "")
	expect(t, act(w.super, v2, "set-default", runtimeTestOverride()), http.StatusOK, "")
	defaults := 0
	for _, it := range c.do(http.MethodGet, "/runtimes", nil, bearer(w.memberA)).body["items"].([]any) {
		rt := it.(map[string]any)
		if rt["is_default"] == true {
			defaults++
			if rt["version"] != v2 {
				t.Fatalf("default should be %s, got %v", v2, rt["version"])
			}
		}
	}
	if defaults != 1 {
		t.Fatalf("expected exactly one default runtime, got %d", defaults)
	}

	// 默认版本不能弃用或拉黑；非默认版本可以。
	expect(t, act(w.super, v2, "block", map[string]any{"reason": "bad"}), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.super, v2, "deprecate", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.super, v1, "deprecate", nil), http.StatusOK, "")
	r = act(w.super, v1, "block", map[string]any{"reason": "CVE-2026-0002"})
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "blocked" || r.str("blocked_reason") != "CVE-2026-0002" {
		t.Fatalf("block runtime: %v", r.body)
	}
	expect(t, act(w.super, v1, "publish", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.super, "rt-missing", "publish", nil), http.StatusNotFound, "NOT_FOUND")

	for _, action := range []string{"createRuntime", "publishRuntime", "setDefaultRuntime", "deprecateRuntime", "blockRuntime"} {
		if n := auditCount(t, action, rt1, "success"); n != 1 {
			t.Errorf("%s audits for %s: %d", action, v1, n)
		}
	}
}
