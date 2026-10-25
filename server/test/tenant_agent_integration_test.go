//go:build integration

// 经审核的 ACP Agent 目录与租户启用（M6 A1，D-074）：预置条目、版本制品校验、租户启用与固定版本、
// 成员 403、跨租户 404、tenant_agents 的 RLS。
package test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestACPAgentCatalogAndTenantEnable(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()

	// 预置条目：qwen-code 与 gemini 为 acp，t3_provider 固定为 acpRegistry；内置条目为 builtin。
	list := c.do(http.MethodGet, "/agents", nil, bearer(w.memberA))
	expect(t, list, http.StatusOK, "")
	agents := map[string]map[string]any{}
	for _, it := range list.body["items"].([]any) {
		a := it.(map[string]any)
		agents[a["key"].(string)] = a
	}
	require.Equal(t, "builtin", agents["claude-code"]["kind"])
	require.Nil(t, agents["claude-code"]["acp"])
	for key, provider := range map[string]string{"qwen-code": "openai", "gemini": "gemini"} {
		a := agents[key]
		require.NotNil(t, a, key)
		require.Equal(t, "acp", a["kind"])
		require.Equal(t, "acpRegistry", a["t3_provider"])
		require.Equal(t, false, a["enabled_by_default"])
		spec := a["acp"].(map[string]any)
		require.Equal(t, provider, spec["model_provider_type"])
		require.Equal(t, []any{"--acp"}, spec["args"])
	}
	// ACP 条目不能设为默认启用（按租户启用）。
	expect(t, c.do(http.MethodPatch, "/agents/qwen-code", map[string]any{"enabled_by_default": true}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 版本制品：ACP 必须固定，内置 Agent 不接受；只有超级管理员可以登记。
	ver := strings.ReplaceAll(uniqueSlug("0.5"), "-", ".")
	integrity := "sha512-" + strings.Repeat("Q", 86) + "=="
	npm := map[string]any{"npm": "@qwen-code/qwen-code@" + ver, "integrity": integrity}
	base := "/agents/qwen-code/versions"
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver, "packages": npm}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver, "packages": map[string]any{"npm": "@qwen-code/qwen-code@latest", "integrity": integrity}}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver, "packages": map[string]any{"npm": "@qwen-code/qwen-code@" + ver}}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver, "packages": map[string]any{"binary": map[string]any{
		"linux-x64": map[string]any{"url": "https://example.com/qwen.tgz", "sha256": "", "command": "qwen"},
	}}}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions", map[string]any{"version": ver, "packages": npm}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	r := c.do(http.MethodPost, base, map[string]any{"version": ver, "packages": npm}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	versionID := r.str("id")
	require.Equal(t, "@qwen-code/qwen-code@"+ver, r.body["packages"].(map[string]any)["npm"])
	require.Equal(t, integrity, r.body["packages"].(map[string]any)["integrity"])
	require.Equal(t, 1, auditCount(t, "createAgentVersion", versionID, "success"))
	expect(t, c.do(http.MethodPost, base+"/"+ver+":verify", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, base+"/"+ver+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
	// binary 制品也可登记（只验证通过），之后只停在 verified，不能被固定。
	binVer := ver + ".1"
	r = c.do(http.MethodPost, base, map[string]any{"version": binVer, "packages": map[string]any{"binary": map[string]any{
		"linux-x64":   map[string]any{"url": "https://example.com/qwen-x64.tgz", "sha256": strings.Repeat("a", 64), "command": "bin/qwen"},
		"linux-arm64": map[string]any{"url": "https://example.com/qwen-arm64.tgz", "sha256": strings.Repeat("b", 64), "command": "bin/qwen"},
	}}}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	require.Len(t, r.body["packages"].(map[string]any)["binary"], 2)
	expect(t, c.do(http.MethodPost, base+"/"+binVer+":verify", nil, bearer(w.super)), http.StatusOK, "")

	tenantAgents := func(token, tenantRef string) (response, map[string]map[string]any) {
		r := c.do(http.MethodGet, "/tenant-agents", nil, bearer(token), tenantHeader(tenantRef))
		out := map[string]map[string]any{}
		if items, ok := r.body["items"].([]any); ok {
			for _, it := range items {
				a := it.(map[string]any)
				out[a["agent_key"].(string)] = a
			}
		}
		return r, out
	}

	// 默认：内置 Agent 启用，ACP Agent 未启用；生效版本是 stable 最新版本；租户没有 openai 供应商。
	r, ta := tenantAgents(w.adminA, w.tenantA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, true, ta["claude-code"]["enabled"])
	require.Equal(t, "builtin", ta["claude-code"]["kind"])
	require.Equal(t, true, ta["claude-code"]["provider_available"])
	require.Equal(t, false, ta["qwen-code"]["enabled"])
	require.Equal(t, "openai", ta["qwen-code"]["required_provider_type"])
	require.Equal(t, false, ta["qwen-code"]["provider_available"])
	require.Equal(t, ver, ta["qwen-code"]["effective_version"])
	require.Equal(t, false, ta["gemini"]["enabled"])

	// 成员与审计员 403；其他租户的管理员 / 成员 404。
	expect(t, c.do(http.MethodGet, "/tenant-agents", nil, bearer(w.memberA), tenantHeader(w.tenantA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/tenant-agents", nil, bearer(w.auditorA), tenantHeader(w.tenantA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": true}, bearer(w.memberA), tenantHeader(w.tenantA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/tenant-agents", nil, bearer(w.adminA), tenantHeader(w.tenantB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": true}, bearer(w.adminA), tenantHeader(w.tenantB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/tenant-agents/qwen-code", map[string]any{"enabled": true}, bearer(w.memberB), tenantHeader(w.tenantA)), http.StatusNotFound, "NOT_FOUND")

	// 启用并固定版本；内置 Agent、未发布版本与不存在的版本被拒绝。
	patch := func(agent string, body map[string]any) response {
		return c.do(http.MethodPatch, "/tenant-agents/"+agent, body, bearer(w.adminA), tenantHeader(w.tenantA))
	}
	expect(t, patch("claude-code", map[string]any{"enabled": false}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, patch("no-such-agent", map[string]any{"enabled": true}), http.StatusNotFound, "NOT_FOUND")
	expect(t, patch("qwen-code", map[string]any{"pinned_version": "9.9.9-missing"}), http.StatusNotFound, "NOT_FOUND")
	expect(t, patch("qwen-code", map[string]any{"pinned_version": binVer}), http.StatusBadRequest, "INVALID_ARGUMENT")
	before := auditCount(t, "updateTenantAgent", "agt_qwen_code", "success")
	r = patch("qwen-code", map[string]any{"enabled": true, "pinned_version": ver})
	expect(t, r, http.StatusOK, "")
	require.Equal(t, true, r.body["enabled"])
	require.Equal(t, ver, r.body["pinned_version"])
	require.Equal(t, ver, r.body["effective_version"])
	require.NotEmpty(t, r.str("updated_at"))
	// 只改启用状态时保留固定版本。
	r = patch("qwen-code", map[string]any{"enabled": false})
	expect(t, r, http.StatusOK, "")
	require.Equal(t, false, r.body["enabled"])
	require.Equal(t, ver, r.body["pinned_version"])
	r = patch("qwen-code", map[string]any{"enabled": true})
	expect(t, r, http.StatusOK, "")
	require.Equal(t, 3, auditCount(t, "updateTenantAgent", "agt_qwen_code", "success")-before)

	// 租户 B 不受影响（超级管理员可以查看任何租户）。
	r, tb := tenantAgents(w.super, w.tenantB)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, false, tb["qwen-code"]["enabled"])
	require.Nil(t, tb["qwen-code"]["pinned_version"])

	// 固定的版本被拉黑后对租户强制失效。
	expect(t, c.do(http.MethodPost, base+"/"+ver+":block", map[string]any{"reason": "CVE-2026-0002"}, bearer(w.super)), http.StatusOK, "")
	_, ta = tenantAgents(w.adminA, w.tenantA)
	require.Equal(t, ver, ta["qwen-code"]["pinned_version"])
	require.Nil(t, ta["qwen-code"]["effective_version"])
	// 取消固定。
	r = patch("qwen-code", map[string]any{"pinned_version": ""})
	expect(t, r, http.StatusOK, "")
	require.Nil(t, r.body["pinned_version"])

	// RLS：其他租户作用域读不到、也不能写入租户 A 的记录；不设作用域时读不到任何记录。
	require.NoError(t, db.WithTenant(ctx, w.tenantB, "", func(q *sqlc.Queries) error {
		rows, err := q.ListTenantAgents(ctx, w.tenantA)
		require.NoError(t, err)
		require.Empty(t, rows)
		return nil
	}))
	err := db.WithTenant(ctx, w.tenantB, "", func(q *sqlc.Queries) error {
		_, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{TenantID: w.tenantA, AgentID: "agt_gemini", Enabled: true, PinnedVersionID: pgtype.Text{}, Channel: "stable"})
		return err
	})
	require.Error(t, err, "cross-tenant insert must be rejected by RLS")
	rows, err := db.Queries().ListTenantAgents(ctx, w.tenantA)
	require.NoError(t, err)
	require.Empty(t, rows)
	require.NoError(t, db.WithTenant(ctx, w.tenantA, "", func(q *sqlc.Queries) error {
		rows, err := q.ListTenantAgents(ctx, w.tenantA)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		return nil
	}))
}
