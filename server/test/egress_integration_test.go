//go:build integration

// 出站规则与下发（M1b 任务 N3，需求文档 §8.6.7）：规则的权限、项目管理员的白名单覆盖判断、内置预设，
// 以及规则变化后节点收到新的出站策略。
package test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func policyDomains(p *tunnelv1.EgressPolicy, key string) []string {
	var out []string
	if rules := p.GetPolicies()[key]; rules != nil {
		for _, r := range rules.GetRules() {
			if r.GetAction() == "allow" && r.GetDomain() != "" {
				out = append(out, r.GetDomain())
			}
		}
	}
	return out
}

func TestEgressRules(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	create := func(token string, body map[string]any) response {
		return c.do(http.MethodPost, "/egress-rules", body, bearer(token), h)
	}

	// 租户级：只有租户管理员；其他租户 404。
	r := create(w.adminA, map[string]any{"domain": "*.Example.com", "action": "allow", "description": "internal"})
	expect(t, r, http.StatusCreated, "")
	if r.body["domain"] != "*.example.com" || len(r.body["ports"].([]any)) != 0 {
		t.Fatalf("tenant rule: %v", r.body)
	}
	expect(t, create(w.memberA, map[string]any{"domain": "a.test", "action": "allow"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/egress-rules", map[string]any{"domain": "a.test", "action": "allow"}, bearer(w.adminA), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	expect(t, create(w.adminA, map[string]any{"cidr": "169.254.169.254", "action": "allow"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.adminA, map[string]any{"domain": "a.test", "cidr": "10.0.0.0/8", "action": "allow"}), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 项目级：memberA 是 p2 的项目管理员。拒绝规则与被租户白名单覆盖的放行规则可以直接添加；超出的需要审批。
	expect(t, create(w.memberA, map[string]any{"project_id": w.p2, "domain": "evil.example.com", "action": "deny"}), http.StatusCreated, "")
	expect(t, create(w.memberA, map[string]any{"project_id": w.p2, "domain": "api.example.com", "action": "allow"}), http.StatusCreated, "")
	r = create(w.memberA, map[string]any{"project_id": w.p2, "cidr": "10.20.0.0/16", "ports": []int{5432}, "action": "allow"})
	expect(t, r, http.StatusForbidden, "EGRESS_APPROVAL_REQUIRED")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["private"] != true {
		t.Fatalf("private range must be flagged: %v", r.body)
	}
	expect(t, create(w.memberA, map[string]any{"project_id": w.p1, "domain": "x.example.com", "action": "deny"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(w.memberA, map[string]any{"project_id": w.p3, "domain": "x.example.com", "action": "deny"}), http.StatusNotFound, "NOT_FOUND")
	// 租户管理员可以直接为项目放行（含私有地址段，返回风险标记）。
	r = create(w.adminA, map[string]any{"project_id": w.p1, "cidr": "10.20.0.0/16", "ports": []int{5432}, "action": "allow"})
	expect(t, r, http.StatusCreated, "")
	if r.body["private"] != true {
		t.Fatalf("private flag: %v", r.body)
	}
	privateRule := r.str("id")

	// 列表：项目成员看到租户级 + 本项目；租户管理员看到全部；成员不指定项目 403。
	r = c.do(http.MethodGet, "/egress-rules?project_id="+w.p2, nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if n := len(r.body["items"].([]any)); n != 3 {
		t.Fatalf("p2 rules: %d", n)
	}
	r = c.do(http.MethodGet, "/egress-rules", nil, bearer(w.adminA), h)
	if n := len(r.body["items"].([]any)); n != 4 {
		t.Fatalf("all rules: %d", n)
	}
	expect(t, c.do(http.MethodGet, "/egress-rules", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")

	// 预设：默认全部启用；成员可以查看、不能修改。
	r = c.do(http.MethodGet, "/egress-presets", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if n := len(r.body["items"].([]any)); n != 5 {
		t.Fatalf("presets: %v", r.body)
	}
	expect(t, c.do(http.MethodPut, "/egress-presets/package_managers", map[string]any{"enabled": false}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")

	// 下发：p1 中的实例所在节点收到出站策略（租户规则 + 预设 + 项目规则）。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "net", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	key := w.tenantA + "/" + w.p1
	eventually(t, "node receives the egress policy", func() bool {
		p := f.egress.Load()
		return p != nil && len(p.GetInstances()) == 1 && p.GetInstances()[0].GetInstanceId() == id &&
			slices.Contains(policyDomains(p, key), "*.example.com") && slices.Contains(policyDomains(p, key), "registry.npmjs.org")
	})
	version := f.egress.Load().GetVersion()

	// 规则与预设变化后，节点在 60 秒内（这里由变更触发的任务立即）收到新版本。
	expect(t, c.do(http.MethodPut, "/egress-presets/package_managers", map[string]any{"enabled": false}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+privateRule, nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+privateRule, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	deadline := time.Now().Add(20 * time.Second)
	for {
		p := f.egress.Load()
		if p.GetVersion() != version && !slices.Contains(policyDomains(p, key), "registry.npmjs.org") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("node did not receive the updated policy: %v", policyDomains(p, key))
		}
		time.Sleep(200 * time.Millisecond)
	}
	for _, a := range []string{"createEgressRule", "deleteEgressRule", "setEgressPreset"} {
		r := c.do(http.MethodGet, "/audit-logs?action="+a+"&result=success", nil, bearer(w.adminA), h)
		if len(r.body["items"].([]any)) == 0 {
			t.Fatalf("%s must be audited", a)
		}
	}
}
