//go:build integration

// 生命周期策略（M1b 任务 G2，需求文档 §5.3.6、§10.2.7）：各层的读写权限、上级封顶、生效策略预览，以及策略对
// 保持唤醒上限、成员钉住与删除宽限期的影响。
package test

import (
	"net/http"
	"testing"
	"time"
)

func TestLifecyclePolicies(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)
	put := func(token, level, id string, body map[string]any) response {
		return c.do(http.MethodPut, "/lifecycle-policies/"+level+"/"+id, body, bearer(token), h)
	}
	effective := func(token, query string) response {
		r := c.do(http.MethodGet, "/lifecycle-policies:effective?"+query, nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		return r
	}

	// 默认值：存活时间 120 分钟，来源平台默认。
	r := effective(w.memberA, "project_id="+w.p1)
	if v := r.body["values"].(map[string]any); v["idle_timeout_minutes"] != float64(120) || v["keep_awake_max_hours"] != float64(49) {
		t.Fatalf("defaults: %v", r.body)
	}

	// 租户层：只有租户管理员；scope_id 必须是当前租户。
	expect(t, put(w.adminA, "tenant", w.tenantA, map[string]any{"idle_timeout_minutes": 240, "keep_awake_max_hours": 12, "member_pin_allowed": true}), http.StatusOK, "")
	expect(t, put(w.memberA, "tenant", w.tenantA, map[string]any{"idle_timeout_minutes": 60}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, put(w.adminA, "tenant", w.tenantB, map[string]any{"idle_timeout_minutes": 60}), http.StatusNotFound, "NOT_FOUND")
	expect(t, put(w.adminA, "tenant", w.tenantA, map[string]any{"idle_timeout_minutes": 5}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/lifecycle-policies", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusForbidden, "PERMISSION_DENIED")

	// 项目层：memberA 是 p2 的项目管理员——不能超过租户值，不能设置租户专属字段；p1 中只是成员不能写。
	expect(t, put(w.memberA, "project", w.p2, map[string]any{"idle_timeout_minutes": 60}), http.StatusOK, "")
	expect(t, put(w.memberA, "project", w.p2, map[string]any{"idle_timeout_minutes": 600}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, put(w.memberA, "project", w.p2, map[string]any{"deletion_grace_hours": 1}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, put(w.memberA, "project", w.p1, map[string]any{"idle_timeout_minutes": 60}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, put(w.memberA, "project", w.p3, map[string]any{"idle_timeout_minutes": 60}), http.StatusNotFound, "NOT_FOUND")
	expect(t, put(w.adminA, "project", w.pB, map[string]any{"idle_timeout_minutes": 60}), http.StatusNotFound, "NOT_FOUND")
	r = c.do(http.MethodGet, "/lifecycle-policies/project/"+w.p2, nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["bounded"] != true || r.body["settings"].(map[string]any)["idle_timeout_minutes"] != float64(60) {
		t.Fatalf("project policy: %v", r.body)
	}
	// 项目管理员不能整体覆盖租户管理员在项目层设置的策略。
	expect(t, put(w.adminA, "project", w.p2, map[string]any{"idle_timeout_minutes": 120, "member_pin_allowed": true}), http.StatusOK, "")
	expect(t, put(w.memberA, "project", w.p2, map[string]any{"idle_timeout_minutes": 60}), http.StatusForbidden, "PERMISSION_DENIED")
	// 租户管理员可以把项目设得比租户更长（压测项目）。
	expect(t, put(w.adminA, "project", w.p1, map[string]any{"idle_timeout_minutes": 1440}), http.StatusOK, "")
	r = effective(w.memberA, "project_id="+w.p1)
	if v, s := r.body["values"].(map[string]any), r.body["sources"].(map[string]any); v["idle_timeout_minutes"] != float64(1440) ||
		s["idle_timeout_minutes"] != "project" || s["keep_awake_max_hours"] != "tenant" {
		t.Fatalf("effective for p1: %v", r.body)
	}
	if m := r.body["member_idle_timeout"].(map[string]any); m["adjustable"] != true || m["max_minutes"] != float64(1440) || m["min_minutes"] != float64(10) {
		t.Fatalf("member range: %v", r.body)
	}

	// 实例层：所有者在上级范围内调整；超过上级 400；不可调整时 403；其他租户 404。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "pol", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	expect(t, put(w.memberA, "instance", id, map[string]any{"idle_timeout_minutes": 30}), http.StatusOK, "")
	expect(t, put(w.memberA, "instance", id, map[string]any{"idle_timeout_minutes": 2000}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, put(w.memberA, "instance", id, map[string]any{"keep_awake_max_hours": 1}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, put(w.memberB, "instance", id, map[string]any{"idle_timeout_minutes": 30}), http.StatusNotFound, "NOT_FOUND")
	r = effective(w.memberA, "instance_id="+id)
	if v, s := r.body["values"].(map[string]any), r.body["sources"].(map[string]any); v["idle_timeout_minutes"] != float64(30) || s["idle_timeout_minutes"] != "instance" {
		t.Fatalf("effective for instance: %v", r.body)
	}
	expect(t, put(w.adminA, "project", w.p1, map[string]any{"idle_timeout_minutes": 1440, "member_adjustable": false}), http.StatusOK, "")
	expect(t, put(w.memberA, "instance", id, map[string]any{"idle_timeout_minutes": 20}), http.StatusForbidden, "PERMISSION_DENIED")
	if v := effective(w.memberA, "instance_id="+id).body["values"].(map[string]any); v["idle_timeout_minutes"] != float64(1440) {
		t.Fatalf("instance value must be ignored when not adjustable: %v", v)
	}

	// 策略生效：保持唤醒上限 12 小时（租户层）；成员可以钉住；删除宽限期按策略。
	expect(t, c.do(http.MethodPost, "/instances/"+id+":keep-awake", map[string]any{"hours": 13}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":keep-awake", map[string]any{"hours": 12}, bearer(w.memberA), h), http.StatusAccepted, "")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":pin", nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, put(w.adminA, "instance_class", classID(t, c, w, "standard-2c4g"), map[string]any{"deletion_grace_hours": 2}), http.StatusOK, "")
	r = c.do(http.MethodDelete, "/instances/"+id, nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	lp.waitState(t, id, "delete_pending")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":pin", nil, bearer(w.memberA), h), http.StatusOK, "")
	after, err := time.Parse(time.RFC3339Nano, lp.instance(w.memberA, id).str("delete_after"))
	if err != nil || after.Before(time.Now().Add(time.Hour)) || after.After(time.Now().Add(3*time.Hour)) {
		t.Fatalf("deletion grace from the class policy: %v %v", after, err)
	}

	// 列表与删除；删除写审计。
	r = c.do(http.MethodGet, "/lifecycle-policies", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if n := len(r.body["items"].([]any)); n != 5 {
		t.Fatalf("policies: %d %v", n, r.body)
	}
	expect(t, c.do(http.MethodDelete, "/lifecycle-policies/project/"+w.p1, nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/lifecycle-policies/project/"+w.p2, nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/lifecycle-policies/project/"+w.p2, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodDelete, "/lifecycle-policies/project/"+w.p2, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	r = c.do(http.MethodGet, "/audit-logs?action=setLifecyclePolicy&result=success", nil, bearer(w.adminA), h)
	if n := len(r.body["items"].([]any)); n != 7 {
		t.Fatalf("setLifecyclePolicy must be audited: %d", n)
	}
	r = c.do(http.MethodGet, "/audit-logs?action=deleteLifecyclePolicy&result=success", nil, bearer(w.adminA), h)
	if n := len(r.body["items"].([]any)); n != 1 {
		t.Fatalf("deleteLifecyclePolicy must be audited: %d", n)
	}
}

// classID 返回租户 A 中某个规格的 ID。
func classID(t *testing.T, c *client, w world, key string) string {
	t.Helper()
	r := c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, r, http.StatusOK, "")
	for _, it := range r.body["items"].([]any) {
		if m := it.(map[string]any); m["key"] == key {
			return m["id"].(string)
		}
	}
	t.Fatalf("class %s not found", key)
	return ""
}
