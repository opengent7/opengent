//go:build integration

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

	if r = c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA)); r.body["security_policy"].(map[string]any)["hide_tenant_egress_rules"] != false {
		t.Fatalf("default policy: %v", r.body["security_policy"])
	}
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+tenantRule, nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+ids.New(ids.EgressRule), nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	if got := listP2(w.memberA); !got[tenantRule] || !got[projectRule] {
		t.Fatalf("default p2 list: %v", got)
	}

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
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+tenantRule, nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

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

	if l, d, n := sees(lonerTok); !l || d != http.StatusOK || n != http.StatusOK {
		t.Fatalf("default loner: %v %d %d", l, d, n)
	}

	expect(t, setVisibilityPolicy(c, w, lonerTok, false, true), http.StatusForbidden, "PERMISSION_DENIED")
	r = setVisibilityPolicy(c, w, w.adminA, false, true)
	expect(t, r, http.StatusOK, "")
	if r.body["security_policy"].(map[string]any)["targets_require_project_membership"] != true {
		t.Fatalf("policy: %v", r.body["security_policy"])
	}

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
	expect(t, c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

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

func errorSignature(r response) string {
	raw, _ := json.Marshal(errDetails(r.body))
	return r.code() + " " + string(raw)
}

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
