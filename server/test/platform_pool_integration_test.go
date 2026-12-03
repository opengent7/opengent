//go:build integration

package test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestPlatformPool 覆盖平台资源池（M6 R）：超级管理员在系统租户中接入机器并分配给租户；分配后的租户只读可见、调度时
// 强制 gVisor、模型凭据只允许代换；其他租户不可见；资源池租户的排空与移除节点看到使用者租户的实例。
func TestPlatformPool(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h, hb, ph := tenantHeader(w.slugA), tenantHeader(w.slugB), tenantHeader("platform-pool")
	useDefaultRuntime(t, c, w.super, fakeDigestImage())

	// 系统租户只允许超级管理员进入，且只开放机器与节点接口；不出现在租户列表中。
	expect(t, c.do(http.MethodGet, "/targets", nil, bearer(w.adminA), ph), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(w.super), ph), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/projects", map[string]any{"name": "x", "slug": "x"}, bearer(w.super), ph), http.StatusNotFound, "NOT_FOUND")
	tenants := c.do(http.MethodGet, "/tenants?page_size=100", nil, bearer(w.super))
	expect(t, tenants, http.StatusOK, "")
	for _, item := range tenants.body["items"].([]any) {
		if item.(map[string]any)["id"] == ids.PoolTenant {
			t.Fatal("the pool tenant must not be listed")
		}
	}

	// 接入：只允许 Docker / K8s（Agent 模式），最低沙箱等级至少 gVisor。
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{"name": "pool-ssh", "type": "ssh"}, bearer(w.super), ph), http.StatusBadRequest, "INVALID_ARGUMENT")
	name := "pool-" + ids.New(ids.Target)[4:12]
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "docker"}, bearer(w.super), ph)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	if r.str("min_sandbox_level") != "gvisor" || r.body["pool"] != true {
		t.Fatalf("pool target must require gvisor: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"min_sandbox_level": "standard"}, bearer(w.super), ph), http.StatusBadRequest, "INVALID_ARGUMENT")
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.super), ph).str("token")
	f := &fakeNode{sandboxRuntimes: []string{"runc", "runsc"}}
	f.runtime, f.rt = startFakeRuntimeAgent(t, lp.nodePlatform)
	nodeID := lp.runFakeNode(token, f)
	eventually(t, "pool node ready", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.super), ph).body["items"].([]any)
		return len(items) == 1 && items[0].(map[string]any)["status"] == "ready"
	})

	// 分配前：租户 A 看不到这台机器，实例因没有可用机器而失败。
	visible := func(token string, hdr opt) []string {
		return targetIDs(c.do(http.MethodGet, "/targets", nil, bearer(token), hdr))
	}
	if slices.Contains(visible(w.adminA, h), target) {
		t.Fatal("an ungranted pool target must not be visible")
	}

	// 分配：只有超级管理员；tenant_id 与 plan_id 二选一；系统租户不能作为被分配方。
	grant := map[string]any{"target_id": target, "tenant_id": w.tenantA}
	expect(t, c.do(http.MethodPost, "/pool-grants", grant, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/pool-grants", map[string]any{"target_id": target}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/pool-grants", map[string]any{"target_id": target, "tenant_id": ids.PoolTenant}, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")
	r = c.do(http.MethodPost, "/pool-grants", grant, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	grantID := r.str("id")
	if r.str("tenant_id") != w.tenantA || r.str("target_name") != name {
		t.Fatalf("unexpected grant: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/pool-grants", grant, bearer(w.super)), http.StatusConflict, "CONFLICT")
	if auditCount(t, "createPoolGrant", grantID, "success") != 1 {
		t.Fatal("createPoolGrant must be audited")
	}

	// 分配后：租户 A 的管理员与项目成员只读可见（不显示节点与标签），不能修改；租户 B 不可见。
	if !slices.Contains(visible(w.adminA, h), target) || !slices.Contains(visible(w.memberA, h), target) {
		t.Fatal("a granted pool target must be visible to the tenant")
	}
	if slices.Contains(visible(w.memberB, hb), target) {
		t.Fatal("a pool target granted to tenant A must not be visible to tenant B")
	}
	got := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
	expect(t, got, http.StatusOK, "")
	if got.body["pool"] != true || got.body["nodes_total"] != float64(0) {
		t.Fatalf("tenants see only the pool marker, name and status: %v", got.body)
	}
	if items := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any); len(items) != 0 {
		t.Fatalf("tenants must not see pool nodes: %v", items)
	}
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"name": "mine"}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/targets/"+target, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.memberB), hb), http.StatusNotFound, "NOT_FOUND")

	// 调度：租户 A 没有自有机器，实例放到资源池节点，运行时强制 runsc。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "pooled", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	running := lp.waitState(t, id, "running")
	if running.str("node_id") != nodeID || running.str("target_id") != target {
		t.Fatalf("instance must be placed on the pool node: %v", running.body)
	}
	f.mu.Lock()
	e := f.lastEnsure
	f.mu.Unlock()
	if e.GetSandboxRuntime() != "runsc" || e.GetTenantId() != w.tenantA {
		t.Fatalf("pool instances must run in gVisor under the user's tenant: %v", e)
	}
	var onPool bool
	if err := db.WithTenant(context.Background(), w.tenantA, "", func(q *sqlc.Queries) error {
		var err error
		onPool, err = q.InstanceOnPool(context.Background(), sqlc.InstanceOnPoolParams{TenantID: w.tenantA, InstanceID: id})
		return err
	}); err != nil || !onPool {
		t.Fatalf("instance must be recognised as a pool instance (credential substitution only): %v %v", onPool, err)
	}

	// 容量跨租户汇总：租户 B 获得分配后，调度看到的已分配资源包括租户 A 的实例（B 的 RLS 看不到 A 的实例本身）。
	gb := c.do(http.MethodPost, "/pool-grants", map[string]any{"target_id": target, "tenant_id": w.tenantB}, bearer(w.super))
	expect(t, gb, http.StatusCreated, "")
	var poolNodes []sqlc.ListSchedulablePoolNodesRow
	if err := db.WithTenant(context.Background(), w.tenantB, "", func(q *sqlc.Queries) error {
		var err error
		poolNodes, err = q.ListSchedulablePoolNodes(context.Background(), sqlc.ListSchedulablePoolNodesParams{
			RunningStates: []string{"running"}, TenantID: w.tenantB, TargetIds: []string{target},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(poolNodes) != 1 || poolNodes[0].AllocatedCpuMillis != 2000 {
		t.Fatalf("pool allocation must include other tenants' instances: %+v", poolNodes)
	}
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), hb), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/pool-grants/"+gb.str("id"), nil, bearer(w.super)), http.StatusNoContent, "")

	// 资源池租户移除节点时看到使用者租户的实例：仍有实例时拒绝；排空让实例休眠。
	expect(t, c.do(http.MethodDelete, "/targets/"+target+"/nodes/"+nodeID, nil, bearer(w.super), ph), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/nodes/"+nodeID+":drain", nil, bearer(w.super), ph), http.StatusOK, "")
	lp.waitState(t, id, "hibernated")
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/nodes/"+nodeID+":uncordon", nil, bearer(w.super), ph), http.StatusOK, "")

	// 撤销分配：租户 A 不再在机器列表中看到它，休眠的实例不能再唤醒到这台机器。
	expect(t, c.do(http.MethodDelete, "/pool-grants/"+grantID, nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/pool-grants/"+grantID, nil, bearer(w.super)), http.StatusNoContent, "")
	if slices.Contains(visible(w.adminA, h), target) {
		t.Fatal("a revoked pool target must not be listed")
	}
	if items := c.do(http.MethodGet, "/pool-grants?target_id="+target, nil, bearer(w.super)).body["items"].([]any); len(items) != 0 {
		t.Fatalf("grant must be removed: %v", items)
	}
	wakeDenied := c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h)
	expect(t, wakeDenied, http.StatusConflict, "INVALID_STATE")
	if got := lp.instance(w.memberA, id).str("state"); got != "hibernated" {
		t.Fatalf("instance state after rejected wake on revoked pool target = %q, want hibernated", got)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":connect", map[string]any{}, bearer(w.memberA), h), http.StatusConflict, "INSTANCE_WAKE_FAILED")

	// 分配给套餐：套餐下的租户（A 与 B 都是默认套餐）都可用，休眠实例恢复可唤醒。
	r = c.do(http.MethodPost, "/pool-grants", map[string]any{"target_id": target, "plan_id": "pln_default"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	if !slices.Contains(visible(w.memberB, hb), target) || !slices.Contains(visible(w.adminA, h), target) {
		t.Fatal("a plan grant must make the pool target visible to tenants on the plan")
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	expect(t, c.do(http.MethodDelete, "/pool-grants/"+r.str("id"), nil, bearer(w.super)), http.StatusNoContent, "")
}
