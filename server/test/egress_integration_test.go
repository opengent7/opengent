//go:build integration

// 出站规则与下发（M1b 任务 N3，需求文档 §8.6.7）：规则的权限、项目管理员的白名单覆盖判断、内置预设，
// 以及规则变化后节点收到新的出站策略。
package test

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/service"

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
	for _, provider := range []map[string]any{
		{"type": "anthropic", "name": "Anthropic", "api_key": "sk-ant", "models": []map[string]any{{"slug": "claude-test"}}},
		{"type": "openai", "name": "OpenAI compatible", "base_url": "https://LLM.Example.net/v1", "api_key": "sk-openai", "models": []map[string]any{{"slug": "gpt-test"}}},
	} {
		expect(t, c.do(http.MethodPost, "/model-providers", provider, bearer(w.adminA), h), http.StatusCreated, "")
	}
	r = c.do(http.MethodGet, "/egress-presets", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	// 6 个预设：模型供应商、Agent 制品（M6 A2，本租户没有启用 ACP Agent 时为空）与 4 个固定预设。
	if n := len(r.body["items"].([]any)); n != 6 {
		t.Fatalf("presets: %v", r.body)
	}
	var providerDomains []string
	for _, item := range r.body["items"].([]any) {
		preset := item.(map[string]any)
		if preset["key"] != "model_providers" {
			continue
		}
		for _, domain := range preset["domains"].([]any) {
			providerDomains = append(providerDomains, domain.(string))
		}
	}
	if !slices.Contains(providerDomains, "api.anthropic.com") || !slices.Contains(providerDomains, "llm.example.net") ||
		slices.Contains(providerDomains, "api.openai.com") {
		t.Fatalf("model provider preset domains: %v", providerDomains)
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
			slices.Contains(policyDomains(p, key), "*.example.com") && slices.Contains(policyDomains(p, key), "registry.npmjs.org") &&
			slices.Contains(policyDomains(p, key), "api.anthropic.com") && slices.Contains(policyDomains(p, key), "llm.example.net")
	})
	version := f.egress.Load().GetVersion()

	// 规则与预设变化后，节点在 60 秒内（这里由变更触发的任务立即）收到新版本。
	expect(t, c.do(http.MethodPut, "/egress-presets/package_managers", map[string]any{"enabled": false}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+privateRule, nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+privateRule, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	deadline := time.Now().Add(65 * time.Second)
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

// notificationTypes 返回用户最近的站内通知类型。
func notificationTypes(t *testing.T, c *client, token string) []string {
	t.Helper()
	r := c.do(http.MethodGet, "/me/notifications", nil, bearer(token))
	expect(t, r, http.StatusOK, "")
	var out []string
	for _, it := range r.body["items"].([]any) {
		out = append(out, it.(map[string]any)["type"].(string))
	}
	return out
}

// 项目申请与审批（M1b 任务 N4）。
func TestEgressRequests(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	expect(t, c.do(http.MethodPost, "/egress-rules", map[string]any{"domain": "*.example.com", "action": "allow"}, bearer(w.adminA), h), http.StatusCreated, "")
	submit := func(token string, body map[string]any) response {
		return c.do(http.MethodPost, "/egress-rule-requests", body, bearer(token), h)
	}

	// 提交：memberA 是 p2 的项目管理员。理由必填；元数据地址不受理；已被租户白名单覆盖的不需要申请。
	r := submit(w.memberA, map[string]any{"project_id": w.p2, "domain": "*.partner.test", "ports": []int{443}, "reason": "partner API"})
	expect(t, r, http.StatusCreated, "")
	reqID := r.str("id")
	if r.body["status"] != "pending" || r.body["private"] != false {
		t.Fatalf("request: %v", r.body)
	}
	expect(t, submit(w.memberA, map[string]any{"project_id": w.p2, "domain": "x.test", "reason": " "}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, submit(w.memberA, map[string]any{"project_id": w.p2, "cidr": "169.254.169.254", "reason": "x"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = submit(w.memberA, map[string]any{"project_id": w.p2, "domain": "api.example.com", "reason": "x"})
	expect(t, r, http.StatusConflict, "CONFLICT")
	expect(t, submit(w.memberA, map[string]any{"project_id": w.p1, "domain": "x.test", "reason": "x"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, submit(w.memberA, map[string]any{"project_id": w.p3, "domain": "x.test", "reason": "x"}), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/egress-rule-requests", map[string]any{"project_id": w.p2, "domain": "x.test", "reason": "x"}, bearer(w.memberB), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	if !slices.Contains(notificationTypes(t, c, w.adminA), "egress.request.created") {
		t.Fatal("tenant admins must be notified of new requests")
	}

	// 列表：租户管理员看全部；项目成员看本项目；不指定项目的非管理员 403。
	r = c.do(http.MethodGet, "/egress-rule-requests?status=pending", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if len(r.body["items"].([]any)) != 1 {
		t.Fatalf("pending requests: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/egress-rule-requests?project_id="+w.p2, nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/egress-rule-requests", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")

	// 游标分页（最新的在前）与 include_total。
	expect(t, submit(w.memberA, map[string]any{"project_id": w.p2, "domain": "second.partner.test", "reason": "x"}), http.StatusCreated, "")
	r = c.do(http.MethodGet, "/egress-rule-requests?status=pending&page_size=1&include_total=true", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	first := r.body["items"].([]any)
	next, _ := r.body["next_page_token"].(string)
	if len(first) != 1 || first[0].(map[string]any)["domain"] != "second.partner.test" || next == "" || r.body["total"] != float64(2) {
		t.Fatalf("first page: %v", r.body)
	}
	r = c.do(http.MethodGet, "/egress-rule-requests?status=pending&page_size=1&page_token="+next, nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if items := r.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != reqID || r.body["next_page_token"] != nil || r.body["total"] != nil {
		t.Fatalf("second page: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/egress-rule-requests?page_token=bogus", nil, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 批准：只有租户管理员；可以收窄范围；生成来源为 request 的项目级规则；通知申请人；不能重复处理。
	expect(t, c.do(http.MethodPost, "/egress-rule-requests/"+reqID+":approve", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/egress-rule-requests/"+reqID+":approve", map[string]any{"domain": "v2.api.partner.test", "ports": []int{443}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	ruleID := r.str("rule_id")
	if r.body["status"] != "approved" || ruleID == "" {
		t.Fatalf("approved: %v", r.body)
	}
	rules := c.do(http.MethodGet, "/egress-rules?project_id="+w.p2, nil, bearer(w.memberA), h).body["items"].([]any)
	var created map[string]any
	for _, it := range rules {
		if m := it.(map[string]any); m["id"] == ruleID {
			created = m
		}
	}
	if created == nil || created["domain"] != "v2.api.partner.test" || created["source"] != "request" || created["project_id"] != w.p2 {
		t.Fatalf("created rule: %v", created)
	}
	expect(t, c.do(http.MethodPost, "/egress-rule-requests/"+reqID+":reject", map[string]any{"reason": "late"}, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
	if !slices.Contains(notificationTypes(t, c, w.memberA), "egress.request.decided") {
		t.Fatal("the requester must be notified")
	}
	// 批准时可以收窄，但不能把精确域名扩大成通配规则。
	r = submit(w.memberA, map[string]any{"project_id": w.p2, "domain": "only.partner.test", "ports": []int{443}, "reason": "one API"})
	expandID := r.str("id")
	expect(t, c.do(http.MethodPost, "/egress-rule-requests/"+expandID+":approve", map[string]any{
		"domain": "*.partner.test", "ports": []int{443},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/egress-rule-requests/"+expandID+":reject", map[string]any{"reason": "scope is too broad"}, bearer(w.adminA), h), http.StatusOK, "")

	// 拒绝必须写原因；升级为租户级规则。
	r = submit(w.memberA, map[string]any{"project_id": w.p2, "cidr": "10.30.0.0/16", "ports": []int{5432}, "reason": "db"})
	expect(t, r, http.StatusCreated, "")
	if r.body["private"] != true {
		t.Fatalf("private request must be flagged: %v", r.body)
	}
	privID := r.str("id")
	expect(t, c.do(http.MethodPost, "/egress-rule-requests/"+privID+":reject", map[string]any{"reason": ""}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPost, "/egress-rule-requests/"+privID+":reject", map[string]any{"reason": "use the read replica"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["status"] != "rejected" || r.body["decision_reason"] != "use the read replica" {
		t.Fatalf("rejected: %v", r.body)
	}
	r = submit(w.memberA, map[string]any{"project_id": w.p2, "domain": "pkg.partner.test", "reason": "deps"})
	r = c.do(http.MethodPost, "/egress-rule-requests/"+r.str("id")+":approve", map[string]any{"to_tenant": true}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	tenantRules := c.do(http.MethodGet, "/egress-rules", nil, bearer(w.adminA), h).body["items"].([]any)
	found := false
	for _, it := range tenantRules {
		if m := it.(map[string]any); m["id"] == r.str("rule_id") {
			_, hasProject := m["project_id"]
			found = !hasProject
		}
	}
	if !found {
		t.Fatal("to_tenant must create a tenant-level rule")
	}
	for _, a := range []string{"createEgressRuleRequest", "approveEgressRuleRequest", "rejectEgressRuleRequest"} {
		r := c.do(http.MethodGet, "/audit-logs?action="+a+"&result=success", nil, bearer(w.adminA), h)
		if len(r.body["items"].([]any)) == 0 {
			t.Fatalf("%s must be audited", a)
		}
	}
}

// 临时规则到期前 1 天提醒（N4）：创建时安排任务；提醒发给规则创建者；到期时间已变时不提醒。
func TestEgressRuleExpiryNotice(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	expires := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	r := c.do(http.MethodPost, "/egress-rules", map[string]any{"domain": "tmp.example.test", "action": "allow", "expires_at": expires.Format(time.RFC3339)}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	ruleID := r.str("id")
	var scheduled time.Time
	if err := db.Pool().QueryRow(context.Background(),
		`SELECT scheduled_at FROM river_job WHERE kind = 'egress_rule_expiry_notice' AND args->>'rule_id' = $1`, ruleID).Scan(&scheduled); err != nil {
		t.Fatalf("expiry notice must be scheduled: %v", err)
	}
	if d := expires.Add(-24 * time.Hour).Sub(scheduled); d < -time.Second || d > time.Second {
		t.Fatalf("scheduled at %v, want one day before %v", scheduled, expires)
	}

	logger := slog.New(slog.DiscardHandler)
	svc := service.NewEgressService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, nil, nil,
		notify.New(nil, i18n.MustNew(), "https://og.test"), logger)
	count := func() int {
		n := 0
		for _, typ := range notificationTypes(t, c, w.adminA) {
			if typ == "egress.rule.expiring" {
				n++
			}
		}
		return n
	}
	if err := svc.NotifyEgressExpiry(context.Background(), w.tenantA, ruleID, expires.Add(time.Hour)); err != nil || count() != 0 {
		t.Fatalf("a changed expiry must not notify: %v", err)
	}
	if err := svc.NotifyEgressExpiry(context.Background(), w.tenantA, ruleID, expires); err != nil || count() != 1 {
		t.Fatalf("expiry notice: %v, count %d", err, count())
	}

	// 经申请批准的规则：同时提醒申请人（按 rule_id 查找，不受租户内已批准申请数量影响）。
	r = c.do(http.MethodPost, "/egress-rule-requests", map[string]any{
		"project_id": w.p2, "domain": "tmp.partner.test", "reason": "x", "expires_at": expires.Format(time.RFC3339),
	}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	r = c.do(http.MethodPost, "/egress-rule-requests/"+r.str("id")+":approve", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	requested := r.str("rule_id")
	if err := svc.NotifyEgressExpiry(context.Background(), w.tenantA, requested, expires); err != nil {
		t.Fatalf("requested rule expiry notice: %v", err)
	}
	if !slices.Contains(notificationTypes(t, c, w.memberA), "egress.rule.expiring") {
		t.Fatal("the requester of an approved rule must be reminded before it expires")
	}
}

// 拦截记录（M1b 任务 N5）：节点上报、只接受本节点实例的记录、按角色可见、保存 7 天。
func TestEgressBlocks(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "blocked", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	now := time.Now().Unix()
	err := f.agent.Send(context.Background(), &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{EgressBlocks: &tunnelv1.EgressBlocks{Blocks: []*tunnelv1.EgressBlock{
		{InstanceId: id, TenantId: w.tenantA, Host: "registry.npmjs.org", Reason: "dns_not_allowed", Count: 3, FirstAtUnix: now - 5, LastAtUnix: now},
		{InstanceId: id, TenantId: w.tenantA, Addr: "10.0.0.5", Port: 5432, Reason: "address_not_allowed", Count: 1, FirstAtUnix: now, LastAtUnix: now},
		// 伪造：不在该节点上的实例、错误的租户，都被忽略。
		{InstanceId: "ins_01m4zzzzzzzzzzzzzzzzzzzzzz", TenantId: w.tenantA, Host: "x.test", Reason: "dns_not_allowed", Count: 1, FirstAtUnix: now, LastAtUnix: now},
		{InstanceId: id, TenantId: w.tenantB, Host: "y.test", Reason: "dns_not_allowed", Count: 1, FirstAtUnix: now, LastAtUnix: now},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	list := func(token, query string, hdr opt) []any {
		t.Helper()
		r := c.do(http.MethodGet, "/egress-blocks"+query, nil, bearer(token), hdr)
		expect(t, r, http.StatusOK, "")
		return r.body["items"].([]any)
	}
	eventually(t, "blocks stored", func() bool { return len(list(w.adminA, "", h)) == 2 })
	mine := list(w.memberA, "?host=registry.npmjs.org", h)
	if len(mine) != 1 || mine[0].(map[string]any)["count"] != float64(3) || mine[0].(map[string]any)["instance_id"] != id {
		t.Fatalf("owner view: %v", mine)
	}
	if n := len(list(w.auditorA, "", h)); n != 0 {
		t.Fatalf("other members must not see the blocks: %d", n)
	}
	if n := len(list(w.memberB, "", tenantHeader(w.slugB))); n != 0 {
		t.Fatalf("other tenants must not see the blocks: %d", n)
	}
	expect(t, c.do(http.MethodGet, "/egress-blocks", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	if n := len(list(w.adminA, "?host=10.0.0.5", h)); n != 1 {
		t.Fatalf("filter by address: %d", n)
	}
	// 分页。
	r = c.do(http.MethodGet, "/egress-blocks?page_size=1", nil, bearer(w.adminA), h)
	if len(r.body["items"].([]any)) != 1 || r.str("next_page_token") == "" {
		t.Fatalf("page: %v", r.body)
	}
	// 保留 7 天。
	if n, err := service.PruneEgressBlocks(context.Background(), db, time.Now().Add(8*24*time.Hour)); err != nil || n < 2 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if n := len(list(w.adminA, "", h)); n != 0 {
		t.Fatalf("pruned blocks still listed: %d", n)
	}
}
