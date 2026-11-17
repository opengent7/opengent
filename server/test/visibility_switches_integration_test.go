//go:build integration

// 可见范围的管理员开关（产品负责人 2026-10-25，第 197、198 项）：默认值保持原行为；租户安全策略 hide_tenant_egress_rules
// 让不能管理租户级出站规则的调用者删除租户级规则得到 404、按项目列出时看不到租户级规则；targets_require_project_membership
// 让不属于任何项目的成员看不到机器与节点。只有租户管理员能修改，修改写审计，其他租户 404。
package test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// setVisibilityPolicy 以 token 修改租户 A 的两个可见范围开关（其他项保持默认）。
func setVisibilityPolicy(c *client, w world, token string, hideEgress, targetsNeedProject bool) response {
	return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true,
		"hide_tenant_egress_rules": hideEgress, "targets_require_project_membership": targetsNeedProject,
	}, bearer(token))
}

func TestHideTenantEgressRulesSwitch(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	r := c.do(http.MethodPost, "/egress-rules", map[string]any{"domain": "tenant.example.com", "action": "allow"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	tenantRule := r.str("id")
	// memberA 是 p2 的项目管理员。
	r = c.do(http.MethodPost, "/egress-rules", map[string]any{"project_id": w.p2, "domain": "evil.example.com", "action": "deny"}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	projectRule := r.str("id")
	listP2 := func(token string) map[string]bool {
		t.Helper()
		r := c.do(http.MethodGet, "/egress-rules?project_id="+w.p2, nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		out := map[string]bool{}
		for _, it := range r.body["items"].([]any) {
			out[it.(map[string]any)["id"].(string)] = true
		}
		return out
	}

	// 默认：租户级规则对成员 403（存在）与 404（不存在）可以区分；按项目列出包含租户级规则。
	if r = c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA)); r.body["security_policy"].(map[string]any)["hide_tenant_egress_rules"] != false {
		t.Fatalf("default policy: %v", r.body["security_policy"])
	}
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+tenantRule, nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+ids.New(ids.EgressRule), nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	if got := listP2(w.memberA); !got[tenantRule] || !got[projectRule] {
		t.Fatalf("default p2 list: %v", got)
	}

	// 只有租户管理员能修改；其他租户 404。
	expect(t, setVisibilityPolicy(c, w, w.memberA, true, false), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "hide_tenant_egress_rules": true,
	}, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")
	r = setVisibilityPolicy(c, w, w.adminA, true, false)
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["hide_tenant_egress_rules"] != true {
		t.Fatalf("policy: %v", r.body["security_policy"])
	}
	if n := auditCountAction(t, "setTenantSecurityPolicy"); n < 1 || auditParamsContaining(t, `"hide_tenant_egress_rules": true`)+
		auditParamsContaining(t, `"hide_tenant_egress_rules":true`) < 1 {
		t.Fatalf("the change must be audited with the new value (%d entries)", n)
	}

	// 开启后：租户级规则与不存在的规则对成员响应一致；本项目规则照常；列表不含租户级规则；租户管理员不受影响。
	missing := c.do(http.MethodDelete, "/egress-rules/"+ids.New(ids.EgressRule), nil, bearer(w.memberA), h)
	hidden := c.do(http.MethodDelete, "/egress-rules/"+tenantRule, nil, bearer(w.memberA), h)
	expect(t, hidden, http.StatusNotFound, "NOT_FOUND")
	if hidden.status != missing.status || errorSignature(hidden) != errorSignature(missing) {
		t.Fatalf("a hidden tenant rule must look missing: %s vs %s", hidden.raw(), missing.raw())
	}
	if got := listP2(w.memberA); got[tenantRule] || !got[projectRule] {
		t.Fatalf("hidden p2 list: %v", got)
	}
	if got := listP2(w.adminA); !got[tenantRule] || !got[projectRule] {
		t.Fatalf("tenant admin p2 list: %v", got)
	}
	// 其他租户仍然 404。
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+tenantRule, nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 第 332 项：申请已被租户白名单覆盖的域名时，成员得到与新申请相同的响应（201 pending），而不是 409 covered；租户管理员照常 409。
	submit := func(token, domain string) response {
		return c.do(http.MethodPost, "/egress-rule-requests", map[string]any{"project_id": w.p2, "domain": domain, "reason": "probe"}, bearer(token), h)
	}
	covered, fresh := submit(w.memberA, "tenant.example.com"), submit(w.memberA, "fresh.example.org")
	expect(t, covered, http.StatusCreated, "")
	expect(t, fresh, http.StatusCreated, "")
	if covered.str("status") != fresh.str("status") {
		t.Fatalf("a covered request must look like a fresh one: %v vs %v", covered.body, fresh.body)
	}
	expect(t, submit(w.adminA, "tenant.example.com"), http.StatusConflict, "CONFLICT")
	// 批准为租户级规则后，成员在申请列表中看不到规则 ID；批准为项目级规则的照常返回；租户管理员看到全部。
	r = c.do(http.MethodPost, "/egress-rule-requests/"+fresh.str("id")+":approve", map[string]any{"to_tenant": true}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	tenantRuleFromRequest := r.str("rule_id")
	r = c.do(http.MethodPost, "/egress-rule-requests/"+covered.str("id")+":approve", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	projectRuleFromRequest := r.str("rule_id")
	ruleIDs := func(token string) map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, "/egress-rule-requests?project_id="+w.p2, nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		out := map[string]any{}
		for _, it := range r.body["items"].([]any) {
			m := it.(map[string]any)
			out[m["id"].(string)] = m["rule_id"]
		}
		return out
	}
	if got := ruleIDs(w.memberA); got[fresh.str("id")] != nil || got[covered.str("id")] != projectRuleFromRequest {
		t.Fatalf("member request list: %v", got)
	}
	if got := ruleIDs(w.adminA); got[fresh.str("id")] != tenantRuleFromRequest || got[covered.str("id")] != projectRuleFromRequest {
		t.Fatalf("tenant admin request list: %v", got)
	}

	expect(t, c.do(http.MethodDelete, "/egress-rules/"+projectRule, nil, bearer(w.memberA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+tenantRule, nil, bearer(w.adminA), h), http.StatusNoContent, "")
}

func TestTargetsRequireProjectMembershipSwitch(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	// loner 是租户 A 的普通成员，不属于任何项目。
	const pw = "authz-password-1"
	email := "loner-" + w.slugA + "@example.com"
	loner := createUser(t, email, pw)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: loner, Role: "member"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := c.login(email, pw)
	expect(t, r, http.StatusOK, "")
	lonerTok := r.str("access_token")

	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "shared-" + w.slugA, "type": "docker"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	sees := func(token string) (listed bool, detail, nodes int) {
		t.Helper()
		r := c.do(http.MethodGet, "/targets", nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["items"].([]any) {
			listed = listed || it.(map[string]any)["id"] == target
		}
		return listed, c.do(http.MethodGet, "/targets/"+target, nil, bearer(token), h).status,
			c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(token), h).status
	}

	// 默认：全租户可见的机器对不属于任何项目的成员也可见。
	if l, d, n := sees(lonerTok); !l || d != http.StatusOK || n != http.StatusOK {
		t.Fatalf("default loner: %v %d %d", l, d, n)
	}

	expect(t, setVisibilityPolicy(c, w, lonerTok, false, true), http.StatusForbidden, "PERMISSION_DENIED")
	r = setVisibilityPolicy(c, w, w.adminA, false, true)
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["targets_require_project_membership"] != true {
		t.Fatalf("policy: %v", r.body["security_policy"])
	}

	// 开启后：loner 列表为空、详情与节点 404（与不存在的机器相同）；项目成员与租户管理员照常。
	if l, d, n := sees(lonerTok); l || d != http.StatusNotFound || n != http.StatusNotFound {
		t.Fatalf("switched loner: %v %d %d", l, d, n)
	}
	missing := c.do(http.MethodGet, "/targets/"+ids.New(ids.Target), nil, bearer(lonerTok), h)
	hidden := c.do(http.MethodGet, "/targets/"+target, nil, bearer(lonerTok), h)
	if hidden.status != missing.status || errorSignature(hidden) != errorSignature(missing) {
		t.Fatalf("a hidden target must look missing: %s vs %s", hidden.raw(), missing.raw())
	}
	for _, tok := range []string{w.memberA, w.adminA} {
		if l, d, n := sees(tok); !l || d != http.StatusOK || n != http.StatusOK {
			t.Fatalf("project member / admin: %v %d %d", l, d, n)
		}
	}
	// 其他租户仍然 404。
	expect(t, c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 加入项目后又能看到；关闭开关恢复默认。
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{ProjectID: w.p3, TenantID: w.tenantA, UserID: loner, Role: "project_member"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if l, d, _ := sees(lonerTok); !l || d != http.StatusOK {
		t.Fatalf("loner in a project: %v %d", l, d)
	}
}

// errorSignature 返回错误响应的错误码与 details（用于比较"隐藏"与"不存在"的响应是否一致）。
func errorSignature(r response) string {
	raw, _ := json.Marshal(errDetails(r.body))
	return r.code() + " " + string(raw)
}

// TestSecurityPolicyConcurrentUpdates（第 330 项）：两位租户管理员同时修改安全策略中不同的可选开关（省略的开关保持当前值），两处修改
// 都保留——策略在行锁下读取、合并、写回，后提交的一方不会用它读到的旧值覆盖先提交的一方。
func TestSecurityPolicyConcurrentUpdates(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	base := map[string]any{"min_sandbox_level": "standard", "allow_member_capabilities": true}
	put := func(extra map[string]any) response {
		body := map[string]any{}
		for k, v := range base {
			body[k] = v
		}
		for k, v := range extra {
			body[k] = v
		}
		return c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", body, bearer(w.adminA))
	}
	t.Cleanup(func() {
		put(map[string]any{"hide_tenant_egress_rules": false, "targets_require_project_membership": false})
	})
	for round := range 15 {
		expect(t, put(map[string]any{"hide_tenant_egress_rules": false, "targets_require_project_membership": false}), http.StatusOK, "")
		var wg sync.WaitGroup
		res := make([]response, 2)
		for i, extra := range []map[string]any{{"hide_tenant_egress_rules": true}, {"targets_require_project_membership": true}} {
			wg.Add(1)
			go func() { defer wg.Done(); res[i] = put(extra) }()
		}
		wg.Wait()
		for _, r := range res {
			expect(t, r, http.StatusOK, "")
		}
		pol := c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA)).body["security_policy"].(map[string]any)
		if pol["hide_tenant_egress_rules"] != true || pol["targets_require_project_membership"] != true {
			t.Fatalf("round %d: a concurrent security policy update was lost: %v", round, pol)
		}
	}

	// 模型网关的平台设置（超级管理员）同样是部分更新。
	settings := "/platform/model-gateway-settings"
	reset := map[string]any{"personal_tokens_manage_model_keys": false, "audit_virtual_key_requests": false}
	t.Cleanup(func() { c.do(http.MethodPatch, settings, reset, bearer(w.super)) })
	for round := range 15 {
		expect(t, c.do(http.MethodPatch, settings, reset, bearer(w.super)), http.StatusOK, "")
		var wg sync.WaitGroup
		res := make([]response, 2)
		for i, body := range []map[string]any{{"personal_tokens_manage_model_keys": true}, {"audit_virtual_key_requests": true}} {
			wg.Add(1)
			go func() { defer wg.Done(); res[i] = c.do(http.MethodPatch, settings, body, bearer(w.super)) }()
		}
		wg.Wait()
		for _, r := range res {
			expect(t, r, http.StatusOK, "")
		}
		got := c.do(http.MethodGet, settings, nil, bearer(w.super)).body
		if got["personal_tokens_manage_model_keys"] != true || got["audit_virtual_key_requests"] != true {
			t.Fatalf("round %d: a concurrent model gateway settings update was lost: %v", round, got)
		}
	}
}
