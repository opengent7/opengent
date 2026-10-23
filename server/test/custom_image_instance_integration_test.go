//go:build integration

// 自定义镜像的实例接入与 Runtime 升级（CI5，plan-custom-images.md 3.2、3.3）：创建实例的解析顺序（成员选择 → 项目默认 →
// 租户默认 → 标准镜像）与回退、成员选择开关、跨租户 404；:upgrade 换镜像与 IMAGE_NOT_READY；修订发布后下次启动换构建；
// 发布计划在构建未就绪时 waiting_image、就绪后继续；Runtime 拉黑时重建失败回退到标准镜像并发出警告。构建产物用 SQL 写入
// 成功的构建记录模拟（构建流水线见 CI3 / CI4 的测试），节点为模拟节点。
package test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// imageFixture 维护租户 A 中的镜像与构建记录。
type imageFixture struct {
	t  *testing.T
	lp *lifecyclePlatform
	// discarded 记录 discard 删除的实例（非空时），waitDiscarded 等它们清除完成。
	discarded *[]string
}

func (f imageFixture) exec(sql string, args ...any) {
	f.t.Helper()
	require.NoError(f.t, db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), sql, args...)
		return err
	}))
}

// createImage 新建租户公用镜像（修订 1）。
func (f imageFixture) createImage(key string) string {
	f.t.Helper()
	r := f.lp.c.do(http.MethodPost, "/custom-images", map[string]any{"key": key, "name": key, "spec": map[string]any{"version": 1, "apt": []string{"jq"}}},
		bearer(f.lp.w.adminA), tenantHeader(f.lp.w.slugA))
	expect(f.t, r, http.StatusCreated, "")
	return r.str("id")
}

// seedBuild 写入一个成功的构建（修订 × Runtime × linux/amd64），返回构建 ID 与产物引用。
func (f imageFixture) seedBuild(imageID string, revision int, runtimeID string) (string, string) {
	f.t.Helper()
	id := ids.New(ids.CustomImageBuild)
	ref := fmt.Sprintf("registry.test/opengent/t-%s/img@sha256:%064x", f.lp.w.tenantA[4:], time.Now().UnixNano())
	f.exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger,
	        status, image_ref, scan_status, verification_status, started_at, finished_at)
	        SELECT $1, $2, $3, $4, rv.id, rv.image_ref, 'linux/amd64', 'manual', 'succeeded', $5, 'passed', 'skipped', now(), now()
	        FROM runtime_versions rv WHERE rv.id = $6`, id, f.lp.w.tenantA, imageID, revision, ref, runtimeID)
	return id, ref
}

func (f imageFixture) publish(imageID string, revision int) {
	f.t.Helper()
	expect(f.t, f.lp.c.do(http.MethodPost, "/custom-images/"+imageID+":publish", map[string]any{"revision": revision},
		bearer(f.lp.w.adminA), tenantHeader(f.lp.w.slugA)), http.StatusOK, "")
}

// create 以 token 在项目中创建实例，返回响应。
func (f imageFixture) create(token, project string, body map[string]any) response {
	f.t.Helper()
	b := map[string]any{"name": "img-" + ids.New(ids.Instance)[4:14], "project_id": project}
	for k, v := range body {
		b[k] = v
	}
	return f.lp.c.do(http.MethodPost, "/instances", b, bearer(token), tenantHeader(f.lp.w.slugA))
}

// discard 等实例运行后立即删除，释放模拟节点的容量（只检查解析结果的实例）。立即删除是异步的：计算资源释放后实例为
// delete_pending，清除任务随后转为 deleting → purged，此前实例仍出现在列表中（spec-instance-state-machine.md"删除"）；
// 依赖列表结果的断言之前用 waitDiscarded 等清除完成。
func (f imageFixture) discard(r response) {
	f.t.Helper()
	id := instOf(r)["id"].(string)
	f.lp.waitState(f.t, id, "running")
	expect(f.t, f.lp.c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(f.lp.w.adminA), tenantHeader(f.lp.w.slugA)), http.StatusAccepted, "")
	if f.discarded != nil {
		*f.discarded = append(*f.discarded, id)
	}
}

// waitDiscarded 等 discard 删除的实例全部清除（详情返回 404）。清除任务在释放计算资源的操作结束前会推迟（River snooze
// 10 秒），所以立即删除通常要十几秒才完成。
func (f imageFixture) waitDiscarded() {
	f.t.Helper()
	for _, id := range *f.discarded {
		var last response
		deadline := time.Now().Add(90 * time.Second)
		for {
			last = f.lp.instance(f.lp.w.adminA, id)
			if last.status == http.StatusNotFound {
				break
			}
			if time.Now().After(deadline) {
				f.t.Fatalf("discarded instance %s was not purged: %d %v", id, last.status, last.body)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	*f.discarded = nil
}

func (f imageFixture) lastEnsureImage(node *fakeNode) string {
	node.mu.Lock()
	defer node.mu.Unlock()
	return node.lastEnsure.GetImage()
}

// lastEnsureArch 是最近一次 Ensure 的镜像架构（K8s 目标据此设置 kubernetes.io/arch 选择器）。
func (f imageFixture) lastEnsureArch(node *fakeNode) string {
	node.mu.Lock()
	defer node.mu.Unlock()
	return node.lastEnsure.GetArch()
}

func (f imageFixture) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	require.NoError(f.t, db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), sql, args...).Scan(&n)
	}))
	return n
}

func raiseQuota(t *testing.T, lp *lifecyclePlatform) {
	t.Helper()
	expect(t, lp.c.do(http.MethodPut, "/tenants/"+lp.w.slugA+"/plan", map[string]any{"plan_id": "pln_default", "quota_overrides": map[string]any{
		"instances": 100, "running_instances": 100, "member_instances": 100, "member_running_instances": 100, "storage_gib": 10000,
	}}, bearer(lp.w.super)), http.StatusOK, "")
}

func TestCustomImageInstanceResolution(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	hA := tenantHeader(w.slugA)
	f := imageFixture{t: t, lp: lp, discarded: new([]string)}
	rtA := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	node, target, _ := lp.setupFakeNode(t)
	raiseQuota(t, lp)

	img1, img2, unpublished := f.createImage("img-one"), f.createImage("img-two"), f.createImage("img-draft")
	build1, ref1 := f.seedBuild(img1, 1, rtA)
	build2, ref2 := f.seedBuild(img2, 1, rtA)
	f.publish(img1, 1)
	f.publish(img2, 1)

	// 没有任何默认镜像：平台标准镜像。
	r := f.create(w.memberA, w.p1, map[string]any{"target_id": target})
	expect(t, r, http.StatusAccepted, "")
	std := instOf(r)
	require.Nil(t, std["custom_image_id"])
	f.discard(r)

	// 成员显式选择：使用已发布修订在默认 Runtime 上的构建；节点收到构建产物。
	r = f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img1, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)
	require.Equal(t, img1, inst["custom_image_id"])
	require.Equal(t, build1, inst["custom_image_build_id"])
	require.Equal(t, rtA, inst["runtime_version_id"])
	lp.waitState(t, inst["id"].(string), "running")
	require.Equal(t, ref1, f.lastEnsureImage(node))
	require.Equal(t, "amd64", f.lastEnsureArch(node), "custom image builds are single-arch")
	require.Equal(t, 1, f.count(`SELECT count(*) FROM audit_logs WHERE action = 'createInstance' AND resource_id = $1 AND params_digest->>'image_source' = 'member'`, inst["id"]))

	// 未发布的镜像：成员看不到（404；memberA 是 p2 的项目管理员，镜像只对 p1 可用），管理员得到 INVALID_ARGUMENT；跨租户 404。
	expect(t, c.do(http.MethodPatch, "/custom-images/"+unpublished, map[string]any{"allowed_project_ids": []string{w.p1}}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, f.create(w.memberA, w.p1, map[string]any{"custom_image_id": unpublished}), http.StatusNotFound, "NOT_FOUND")
	r = f.create(w.adminA, w.p1, map[string]any{"custom_image_id": unpublished})
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	require.Equal(t, domain.ImageNotPublished, r.body["error"].(map[string]any)["details"].(map[string]any)["reason"])
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "x", "project_id": w.pB, "custom_image_id": img1}, bearer(w.memberB), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")

	// 租户默认镜像：只有租户管理员能设置；项目没有默认时使用。
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"default_custom_image_id": img2}, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"default_custom_image_id": unpublished}, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"default_custom_image_id": img2}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, img2, r.str("default_custom_image_id"))
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, img2, instOf(r)["custom_image_id"])
	require.Equal(t, build2, instOf(r)["custom_image_build_id"])
	f.discard(r)

	// 项目默认镜像优先；项目关闭成员选择后成员不能显式选择（项目成员 403），租户管理员仍可以。
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": img1}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": img1, "member_image_choice": false}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	require.Equal(t, img1, r.str("default_custom_image_id"))
	require.Equal(t, false, r.body["member_image_choice"])
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": ids.New(ids.CustomImage)}, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, img1, instOf(r)["custom_image_id"])
	f.discard(r)
	r = f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img2})
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	require.Equal(t, domain.ImageChoiceBlocked, r.body["error"].(map[string]any)["details"].(map[string]any)["reason"])
	r = f.create(w.adminA, w.p1, map[string]any{"custom_image_id": img2})
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, img2, instOf(r)["custom_image_id"])
	f.discard(r)

	// 成员可见的项目镜像列表。
	r = c.do(http.MethodGet, "/projects/"+w.p1+"/images", nil, bearer(w.memberA), hA)
	expect(t, r, http.StatusOK, "")
	require.Len(t, r.body["items"], 2)
	require.Equal(t, map[string]any{"custom_image_id": img1, "source": "project_default"}, r.body["effective_default"])
	require.Equal(t, false, r.body["can_choose"])
	expect(t, c.do(http.MethodGet, "/projects/"+w.p3+"/images", nil, bearer(w.memberA), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/projects/"+w.p1+"/images", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")

	// 项目默认镜像被弃用：跳过并回退到租户默认镜像（审计记录跳过原因）。
	expect(t, c.do(http.MethodPost, "/custom-images/"+img1+":deprecate", nil, bearer(w.adminA), hA), http.StatusOK, "")
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	fallback := instOf(r)
	require.Equal(t, img2, fallback["custom_image_id"])
	require.Equal(t, 1, f.count(`SELECT count(*) FROM audit_logs WHERE action = 'createInstance' AND resource_id = $1
	    AND params_digest->>'image_source' = 'tenant_default' AND params_digest->'skipped_default_images'->0->>'reason' = 'deprecated'`, fallback["id"]))
	f.discard(r)
	r = c.do(http.MethodGet, "/projects/"+w.p1+"/images", nil, bearer(w.memberA), hA)
	require.Equal(t, map[string]any{"custom_image_id": img2, "source": "tenant_default"}, r.body["effective_default"])
	require.Len(t, r.body["items"], 1)

	// 新的默认 Runtime 上还没有构建：取最新一个仍为 published、且有构建的版本；该版本也弃用后 IMAGE_NOT_READY。
	rtB := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, rtA, instOf(r)["runtime_version_id"])
	f.discard(r)
	expect(t, c.do(http.MethodPost, "/runtimes/"+rtA+":deprecate", nil, bearer(w.super)), http.StatusOK, "")
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusConflict, "IMAGE_NOT_READY")
	require.Equal(t, rtB, r.body["error"].(map[string]any)["details"].(map[string]any)["runtime_version_id"])
	// 清除两个默认镜像后回到标准镜像（新的默认 Runtime）。
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p1, map[string]any{"default_custom_image_id": nil, "member_image_choice": true}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"default_custom_image_id": nil}, bearer(w.adminA)), http.StatusOK, "")
	r = f.create(w.memberA, w.p1, nil)
	expect(t, r, http.StatusAccepted, "")
	require.Nil(t, instOf(r)["custom_image_id"])
	require.Equal(t, rtB, instOf(r)["runtime_version_id"])
	f.discard(r)

	// --- :upgrade 换镜像。inst 运行在 img1（已弃用，已有实例继续使用）/ rtA 上。
	id := inst["id"].(string)
	expect(t, c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"runtime_version_id": rtB}, bearer(w.memberA), hA), http.StatusConflict, "IMAGE_NOT_READY")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": unpublished}, bearer(w.memberA), hA), http.StatusNotFound, "NOT_FOUND")
	build2b, ref2b := f.seedBuild(img2, 1, rtB)
	r = c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": img2}, bearer(w.memberA), hA)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, map[string]any{"custom_image_id": img2}, instOf(r)["pending_image"])
	require.Equal(t, rtB, instOf(r)["pending_runtime_version_id"])
	eventually(t, "image switched", func() bool {
		got := lp.instance(w.memberA, id)
		return got.str("state") == "running" && got.str("custom_image_build_id") == build2b && got.body["pending_image"] == nil
	})
	require.Equal(t, rtB, lp.instance(w.memberA, id).str("runtime_version_id"))
	require.Equal(t, ref2b, f.lastEnsureImage(node))
	expect(t, c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": img2}, bearer(w.memberA), hA), http.StatusConflict, "INVALID_STATE")
	// 换回标准镜像。
	r = c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": nil}, bearer(w.memberA), hA)
	expect(t, r, http.StatusAccepted, "")
	require.Equal(t, map[string]any{"custom_image_id": nil}, instOf(r)["pending_image"])
	eventually(t, "back to the standard image", func() bool {
		got := lp.instance(w.memberA, id)
		return got.str("state") == "running" && got.body["custom_image_id"] == nil && got.body["pending_image"] == nil
	})
	var rv sqlc.RuntimeVersion
	require.NoError(t, db.WithTx(context.Background(), func(q *sqlc.Queries) error {
		var err error
		rv, err = q.GetRuntimeVersion(context.Background(), rtB)
		return err
	}))
	require.Equal(t, rv.ImageRef, f.lastEnsureImage(node))
	require.Empty(t, f.lastEnsureArch(node), "standard images are multi-arch")
	_ = ref2

	// --- 修订发布：使用该镜像的实例在下次启动时换到新修订的构建。
	r = f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img2, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	rev := instOf(r)["id"].(string)
	lp.waitState(t, rev, "running")
	expect(t, c.do(http.MethodPost, "/custom-images/"+img2+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"jq", "git"}}}, bearer(w.adminA), hA), http.StatusCreated, "")
	build3, ref3 := f.seedBuild(img2, 2, rtB)
	f.publish(img2, 2)
	require.Equal(t, map[string]any{"custom_image_id": img2}, lp.instance(w.memberA, rev).body["pending_image"])
	expect(t, c.do(http.MethodPost, "/instances/"+rev+":restart", nil, bearer(w.memberA), hA), http.StatusAccepted, "")
	eventually(t, "new revision applied", func() bool {
		got := lp.instance(w.memberA, rev)
		return got.str("state") == "running" && got.str("custom_image_build_id") == build3
	})
	require.Equal(t, ref3, f.lastEnsureImage(node))

	// --- 实例列表按镜像筛选（第 81 项）：当前使用该镜像或有换到该镜像的待生效变更；范围与实例列表相同；其他租户的镜像 404。
	// 立即删除的实例在清除完成前仍在列表中（delete_pending / deleting），先等它们清除。
	f.waitDiscarded()
	f.exec(`UPDATE agent_instances SET pending_image = jsonb_build_object('custom_image_id', $2::text) WHERE id = $1`, id, img2)
	byImage := func(token, image, scope string, h opt) response {
		t.Helper()
		return c.do(http.MethodGet, "/instances?scope="+scope+"&page_size=1&custom_image_id="+image, nil, bearer(token), h)
	}
	idsOf := func(token, image, scope string) []string {
		t.Helper()
		var out []string
		token0 := ""
		for range 10 {
			path := "/instances?scope=" + scope + "&page_size=1&custom_image_id=" + image
			if token0 != "" {
				path += "&page_token=" + token0
			}
			r := c.do(http.MethodGet, path, nil, bearer(token), hA)
			expect(t, r, http.StatusOK, "")
			for _, it := range r.body["items"].([]any) {
				out = append(out, it.(map[string]any)["id"].(string))
			}
			next, _ := r.body["next_page_token"].(string)
			if next == "" {
				return out
			}
			token0 = next
		}
		t.Fatal("too many pages")
		return nil
	}
	require.ElementsMatch(t, []string{rev, id}, idsOf(w.adminA, img2, "tenant"), "current and pending users of the image, paginated")
	require.ElementsMatch(t, []string{rev, id}, idsOf(w.memberA, img2, "mine"))
	require.Empty(t, idsOf(w.auditorA, img2, "mine"), "other members' instances are not visible")
	require.Empty(t, idsOf(w.adminA, img1, "tenant"), "no instance uses img1 any more")
	require.NotContains(t, idsOf(w.adminA, unpublished, "tenant"), rev)
	expect(t, byImage(w.adminA, "cim_does_not_exist", "tenant", hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, byImage(w.memberB, img2, "mine", tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, byImage(w.super, img2, "tenant", tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
}

// TestCustomImageRegistrySecretForbidden：K8s 集群内组件不能写入 og-registry 拉取 Secret（模式 B 的 RBAC 清单未更新）时，
// 实例以 REGISTRY_SECRET_FORBIDDEN 直接失败（权限问题，不重试），错误消息带有修复方法；节点为模拟节点（回报与隧道组件相同的错误码）。
func TestCustomImageRegistrySecretForbidden(t *testing.T) {
	lp := startLifecyclePlatform(t)
	w := lp.w
	f := imageFixture{t: t, lp: lp}
	rt := useDefaultRuntime(t, lp.c, w.super, fakeDigestImage())
	node, target, _ := lp.setupFakeNode(t)
	img := f.createImage("img-forbidden")
	f.seedBuild(img, 1, rt)
	f.publish(img, 1)

	node.mu.Lock()
	node.ensureErrorCode = "REGISTRY_SECRET_FORBIDDEN"
	node.mu.Unlock()
	node.failEnsure.Store(true)
	r := f.create(w.memberA, w.p1, map[string]any{"custom_image_id": img, "target_id": target})
	expect(t, r, http.StatusAccepted, "")
	id, opID := instOf(r)["id"].(string), opOf(r)["id"].(string)
	lp.waitState(t, id, "failed")
	require.Equal(t, 1, node.count(node.ensures, id), "a permission failure must not be retried")
	var code, msg string
	require.NoError(t, db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT error_code, error_message FROM operations WHERE tenant_id = $1 AND id = $2`, w.tenantA, opID).
			Scan(&code, &msg)
	}))
	require.Equal(t, "REGISTRY_SECRET_FORBIDDEN", code)
	require.Contains(t, msg, "REGISTRY_SECRET_FORBIDDEN")
}

func TestCustomImageRolloutWaitsForBuild(t *testing.T) {
	rf := newRolloutFixture(t)
	lp := rf.lp
	f := imageFixture{t: t, lp: lp}
	img := f.createImage("rollout-img")
	f.seedBuild(img, 1, rf.old)
	f.publish(img, 1)
	r := f.create(lp.w.memberA, lp.w.p1, map[string]any{"custom_image_id": img, "target_id": rf.target})
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	std := rf.create()

	// 构建服务开启（仓库与构建机由 CI3 / CI4 的测试覆盖）：Runtime 发布时为自动重建的镜像排队构建。
	lp.built.RuntimeRollouts.SetImageBuilds(true, nil)
	target := rf.begin("on_next_start", 100)
	rf.sweep(rf.now)
	row, err := rf.row(id)
	require.NoError(t, err)
	require.Equal(t, "waiting_image", row.Status)
	got := lp.instance(lp.w.memberA, id)
	require.Nil(t, got.body["pending_runtime_version_id"])
	require.Equal(t, target, lp.instance(lp.w.memberA, std).str("pending_runtime_version_id"))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM custom_image_builds WHERE custom_image_id = $1 AND runtime_version_id = $2
	    AND trigger = 'runtime_published' AND status = 'queued'`, img, target))
	// 再次清扫不重复排队。
	rf.sweep(rf.now)
	require.Equal(t, 1, f.count(`SELECT count(*) FROM custom_image_builds WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, target))
	p := lp.c.do(http.MethodGet, "/runtime-rollouts/"+rf.rollout, nil, bearer(lp.w.super))
	// 发布计划是平台级的：同一数据库中其他测试租户的实例也可能在等待。
	require.GreaterOrEqual(t, p.body["progress"].(map[string]any)["waiting_image"], float64(1))
	require.Equal(t, float64(0), p.body["progress"].(map[string]any)["failed"])

	// 构建成功：继续（pending，设置待生效版本），下次启动时换到新构建。
	f.exec(`UPDATE custom_image_builds SET status = 'succeeded', image_ref = $3, finished_at = now()
	        WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, target, fmt.Sprintf("registry.test/opengent/t-x/img@sha256:%064x", 7))
	rf.sweep(rf.now)
	row, err = rf.row(id)
	require.NoError(t, err)
	require.Equal(t, "pending", row.Status)
	require.Equal(t, target, lp.instance(lp.w.memberA, id).str("pending_runtime_version_id"))
	rf.action(id, "restart")
	rf.waitApplied(id, target)
	require.Equal(t, img, lp.instance(lp.w.memberA, id).str("custom_image_id"))
}

func TestCustomImageBlockedRuntimeFallback(t *testing.T) {
	rf := newRolloutFixture(t)
	lp := rf.lp
	f := imageFixture{t: t, lp: lp}
	img := f.createImage("blocked-img")
	f.seedBuild(img, 1, rf.old)
	f.publish(img, 1)
	r := f.create(lp.w.memberA, lp.w.p1, map[string]any{"custom_image_id": img, "target_id": rf.target})
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	// 构建服务在新版本发布之后才开启：没有发布时的自动重建，由拉黑清扫排队（runtime_blocked）。
	target := useDefaultRuntime(t, lp.c, lp.w.super, fakeDigestImage())
	lp.built.RuntimeRollouts.SetImageBuilds(true, nil)
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+rf.old+":block", map[string]any{"reason": "CVE"}, bearer(lp.w.super)), http.StatusOK, "")
	// 第一次清扫：为推荐版本排队重建（runtime_blocked），实例保持不变。
	rf.sweep(rf.now)
	require.Equal(t, 1, f.count(`SELECT count(*) FROM custom_image_builds WHERE custom_image_id = $1 AND runtime_version_id = $2
	    AND trigger = 'runtime_blocked' AND status = 'queued'`, img, target))
	got := lp.instance(lp.w.memberA, id)
	require.Nil(t, got.body["pending_runtime_version_id"])
	require.Nil(t, got.body["pending_image"])

	// 重建失败：回退到推荐版本的标准镜像，发出实例警告、所有者通知与审计；租户管理员收到构建失败通知。
	f.exec(`UPDATE custom_image_builds SET status = 'failed', error_code = 'BUILD_FAILED', finished_at = now()
	        WHERE custom_image_id = $1 AND runtime_version_id = $2`, img, target)
	rf.sweep(rf.now)
	require.Equal(t, 1, f.count(`SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning'
	    AND data->>'code' = 'custom_image_unavailable' AND data->>'reason' = 'build_failed'`, id))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM notifications WHERE type = 'custom_image.unavailable' AND data->>'instance_id' = $1`, id))
	require.Equal(t, 1, auditCount(t, "fallbackCustomImage", id, "success"))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM notifications WHERE type = 'custom_image.build_failed' AND tenant_id = $1`, lp.w.tenantA))
	// 实例空闲：立即重启生效，换到推荐版本的标准镜像；之后的清扫不再重复警告。
	eventually(t, "fallback applied", func() bool {
		got := lp.instance(lp.w.memberA, id)
		return got.str("state") == "running" && got.str("runtime_version_id") == target && got.body["custom_image_id"] == nil
	})
	rf.sweep(rf.now.Add(time.Hour))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM instance_events WHERE instance_id = $1 AND data->>'code' = 'custom_image_unavailable'`, id))
	require.Equal(t, 1, f.count(`SELECT count(*) FROM notifications WHERE type = 'custom_image.build_failed' AND tenant_id = $1`, lp.w.tenantA))

	// 实例警告带 instance_id（客户端不必从镜像推断实例），并保存在实例上（第 83 项）：所有者（普通成员）离线后也能读到原因。
	require.Equal(t, 1, f.count(`SELECT count(*) FROM instance_events WHERE instance_id = $1 AND type = 'instance.warning'
	    AND data->>'instance_id' = $1 AND data->>'custom_image_id' = $2`, id, img))
	warning := func(token string) map[string]any {
		t.Helper()
		w, _ := lp.instance(token, id).body["image_warning"].(map[string]any)
		return w
	}
	for _, token := range []string{lp.w.memberA, lp.w.adminA} {
		w := warning(token)
		require.NotNil(t, w, "image_warning must be persisted on the instance")
		require.Equal(t, "custom_image_unavailable", w["code"])
		require.Equal(t, img, w["custom_image_id"])
		require.Equal(t, target, w["runtime_version_id"])
		require.Equal(t, "build_failed", w["reason"])
		require.NotEmpty(t, w["occurred_at"])
	}
	list := lp.c.do(http.MethodGet, "/instances?scope=mine", nil, bearer(lp.w.memberA), tenantHeader(lp.w.slugA))
	expect(t, list, http.StatusOK, "")
	found := false
	for _, it := range list.body["items"].([]any) {
		if m := it.(map[string]any); m["id"] == id {
			found = m["image_warning"] != nil
		}
	}
	require.True(t, found, "the instance list carries image_warning too")

	// 再次换到自定义镜像（镜像在推荐版本上已有构建）：记录待生效变更时清除警告。
	f.seedBuild(img, 1, target)
	expect(t, lp.c.do(http.MethodPost, "/instances/"+id+":upgrade", map[string]any{"custom_image_id": img}, bearer(lp.w.memberA),
		tenantHeader(lp.w.slugA)), http.StatusAccepted, "")
	require.Nil(t, warning(lp.w.memberA))
	eventually(t, "custom image applied again", func() bool {
		got := lp.instance(lp.w.memberA, id)
		return got.str("state") == "running" && got.body["custom_image_id"] == img && got.body["image_warning"] == nil
	})
}
