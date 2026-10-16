//go:build integration

// 实例规格（M1b 任务 G1）：租户自定义规格、默认规格、按项目限定、沙箱等级校验与权限。
package test

import (
	"net/http"
	"testing"
)

func classKeys(r response) map[string]map[string]any {
	out := map[string]map[string]any{}
	items, _ := r.body["items"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		out[m["key"].(string)] = m
	}
	return out
}

func TestInstanceClasses(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)

	// 已有租户第一次读取时补齐默认规格：standard-2c4g 为默认。
	r := c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	got := classKeys(r)
	if len(got) != 3 || got["standard-2c4g"]["default"] != true || got["small-1c2g"]["default"] != false {
		t.Fatalf("seeded classes: %v", r.body)
	}
	// 成员必须指定能看到的项目；跨租户 404。
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/instance-classes?project_id="+w.p1, nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes?project_id="+w.p3, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")

	build := map[string]any{
		"key": "build-8c16g", "name": "Build", "cpu_millis": 8000, "memory_bytes": 16 << 30, "disk_bytes": 100 << 30,
		"allowed_project_ids": []string{w.p2},
	}
	expect(t, c.do(http.MethodPost, "/instance-classes", build, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/instance-classes", build, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	r = c.do(http.MethodPost, "/instance-classes", build, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	buildID := r.str("id")
	if r.str("sandbox_level") != "standard" || r.body["default"] != false {
		t.Fatalf("created class: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/instance-classes", build, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	bad := map[string]any{"key": "secure", "name": "Secure", "cpu_millis": 2000, "memory_bytes": 4 << 30, "disk_bytes": 20 << 30, "sandbox_level": "gvisor"}
	expect(t, c.do(http.MethodPost, "/instance-classes", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = map[string]any{"key": "tiny", "name": "Tiny", "cpu_millis": 100, "memory_bytes": 4 << 30, "disk_bytes": 20 << 30}
	expect(t, c.do(http.MethodPost, "/instance-classes", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = map[string]any{"key": "elsewhere", "name": "X", "cpu_millis": 1000, "memory_bytes": 2 << 30, "disk_bytes": 10 << 30, "allowed_project_ids": []string{w.pB}}
	expect(t, c.do(http.MethodPost, "/instance-classes", bad, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	bad = map[string]any{"key": "limited-default", "name": "Limited", "cpu_millis": 1000, "memory_bytes": 2 << 30, "disk_bytes": 10 << 30, "allowed_project_ids": []string{w.p1}, "default": true}
	expect(t, c.do(http.MethodPost, "/instance-classes", bad, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 按项目限定：p1 看不到 build-8c16g，p2 可以。
	if _, ok := classKeys(c.do(http.MethodGet, "/instance-classes?project_id="+w.p1, nil, bearer(w.memberA), h))["build-8c16g"]; ok {
		t.Fatal("a class limited to p2 must not be listed for p1")
	}
	if _, ok := classKeys(c.do(http.MethodGet, "/instance-classes?project_id="+w.p2, nil, bearer(w.memberA), h))["build-8c16g"]; !ok {
		t.Fatal("p2 must see its class")
	}

	// 默认规格必须对全部项目可用；切换默认规格；默认规格不能删除。
	build["default"] = true
	expect(t, c.do(http.MethodPut, "/instance-classes/"+buildID, build, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	small := got["small-1c2g"]
	r = c.do(http.MethodPut, "/instance-classes/"+small["id"].(string), map[string]any{
		"key": "ignored", "name": "Small", "cpu_millis": 1000, "memory_bytes": 2 << 30, "disk_bytes": 10 << 30, "default": true,
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("key") != "small-1c2g" || r.body["default"] != true {
		t.Fatalf("update: %v", r.body)
	}
	after := classKeys(c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h))
	if after["standard-2c4g"]["default"] != false || after["small-1c2g"]["default"] != true {
		t.Fatalf("exactly one default: %v", after)
	}
	expect(t, c.do(http.MethodDelete, "/instance-classes/"+small["id"].(string), nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodDelete, "/instance-classes/"+buildID, nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/instance-classes/"+buildID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	for _, a := range []string{"createInstanceClass", "updateInstanceClass", "deleteInstanceClass"} {
		if auditCount(t, a, map[string]string{"createInstanceClass": buildID, "deleteInstanceClass": buildID, "updateInstanceClass": small["id"].(string)}[a], "success") != 1 {
			t.Fatalf("%s must be audited", a)
		}
	}
}

func TestInstanceUsesTenantClasses(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	r := c.do(http.MethodPost, "/instance-classes", map[string]any{
		"key": "p2-only", "name": "P2", "cpu_millis": 1500, "memory_bytes": 3 << 30, "disk_bytes": 15 << 30,
		"allowed_project_ids": []string{w.p2},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")

	// 未指定规格时使用租户默认规格。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "default", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if inst := instOf(r); inst["instance_class"] != "standard-2c4g" {
		t.Fatalf("default class: %v", inst)
	}
	// 只对 p2 开放的规格不能在 p1 使用。
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "x", "project_id": w.p1, "instance_class": "p2-only"}, bearer(w.memberA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "custom", "project_id": w.p2, "instance_class": "p2-only"}, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	res, _ := instOf(r)["resources"].(map[string]any)
	if res["cpu_millis"] != float64(1500) || res["memory_bytes"] != float64(3<<30) {
		t.Fatalf("instance must take the class resources: %v", res)
	}
}
