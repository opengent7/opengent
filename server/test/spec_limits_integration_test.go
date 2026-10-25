//go:build integration

// OpenAPI 中声明的上限由服务端执行（直接调用 API 也不能绕过）：邀请的项目数、出站规则的端口数与说明长度、
// 出站申请与批准的范围字段、沙箱目标的地域与数据处理方。长度按字符计，多字节字符算一个字符。
package test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/service"
)

// expectInvalidField 断言返回 INVALID_ARGUMENT 且 details.field 为 field。
func expectInvalidField(t *testing.T, r response, field string) {
	t.Helper()
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	details, _ := r.body["error"].(map[string]any)["details"].(map[string]any)
	if details["field"] != field {
		t.Fatalf("details.field = %v, want %s: %v", details["field"], field, r.body)
	}
}

func repeated(id string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = id
	}
	return out
}

func portRange(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = 1000 + i
	}
	return out
}

func TestInviteMemberProjectLimit(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	members := "/tenants/" + w.slugA + "/members"
	emailB := "memberb-" + w.slugA + "@example.com"

	// 超过 50 个条目：拒绝（在项目存在性检查之前）。
	r := c.do(http.MethodPost, members, map[string]any{"email": emailB, "role": "member", "project_ids": repeated(w.p1, 51)}, bearer(w.adminA))
	expectInvalidField(t, r, "project_ids")
	// 恰好 50 个条目：通过（重复的项目去重后加入）。
	r = c.do(http.MethodPost, members, map[string]any{"email": emailB, "role": "member", "project_ids": repeated(w.p1, 50)}, bearer(w.adminA))
	expect(t, r, http.StatusCreated, "")
	if r.str("status") != "joined" {
		t.Fatalf("invite at limit: %v", r.body)
	}
}

func TestEgressSpecLimits(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	rule := func(body map[string]any) response {
		return c.do(http.MethodPost, "/egress-rules", body, bearer(w.adminA), h)
	}

	// 规则说明：500 个汉字（1500 字节）通过，501 个拒绝。
	expect(t, rule(map[string]any{"domain": "a.example.com", "action": "allow", "description": strings.Repeat("规", 500)}), http.StatusCreated, "")
	expectInvalidField(t, rule(map[string]any{"domain": "b.example.com", "action": "allow", "description": strings.Repeat("规", 501)}), "description")
	// 端口：32 个通过，33 个拒绝。
	expect(t, rule(map[string]any{"domain": "c.example.com", "action": "allow", "ports": portRange(32)}), http.StatusCreated, "")
	expectInvalidField(t, rule(map[string]any{"domain": "d.example.com", "action": "allow", "ports": portRange(33)}), "ports")
	expectInvalidField(t, rule(map[string]any{"domain": "*." + strings.Repeat("a.", 126) + "io", "action": "allow"}), "domain")

	// 申请（memberA 是 p2 的项目管理员）：端口上限与规则相同。
	submit := func(body map[string]any) response {
		return c.do(http.MethodPost, "/egress-rule-requests", body, bearer(w.memberA), h)
	}
	expectInvalidField(t, submit(map[string]any{"project_id": w.p2, "domain": "partner.test", "ports": portRange(33), "reason": "x"}), "ports")
	r := submit(map[string]any{"project_id": w.p2, "domain": "*.partner.test", "ports": portRange(32), "reason": strings.Repeat("理", 1000)})
	expect(t, r, http.StatusCreated, "")
	reqID := r.str("id")

	// 批准：范围字段的上限与规则相同；超限时申请保持待处理。
	approve := func(body map[string]any) response {
		return c.do(http.MethodPost, "/egress-rule-requests/"+reqID+":approve", body, bearer(w.adminA), h)
	}
	expectInvalidField(t, approve(map[string]any{"domain": "api.partner.test", "ports": portRange(33)}), "ports")
	expectInvalidField(t, approve(map[string]any{"domain": strings.Repeat("a.", 127) + "partner.test"}), "domain")
	expectInvalidField(t, approve(map[string]any{"cidr": strings.Repeat("1", 65)}), "cidr")
	r = approve(map[string]any{"domain": "api.partner.test", "ports": portRange(32)})
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "approved" {
		t.Fatalf("approve at limit: %v", r.body)
	}
}

func TestSandboxTargetSpecLimits(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	create := func(name, region, processor string) response {
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": map[string]any{
			"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 1,
			"region": region, "data_processor": processor,
		}}, bearer(w.adminA), h)
	}

	expectInvalidField(t, create("region-over", strings.Repeat("华", 101), "p"), "sandbox.region")
	expectInvalidField(t, create("processor-over", "r", strings.Repeat("云", 201)), "sandbox.data_processor")
	r := create("at-limit", strings.Repeat("华", 100), strings.Repeat("云", 200))
	expect(t, r, http.StatusCreated, "")
	sb := r.body["sandbox"].(map[string]any)
	if sb["region"] != strings.Repeat("华", 100) || sb["data_processor"] != strings.Repeat("云", 200) {
		t.Fatalf("labels at limit: %v", sb)
	}
}
