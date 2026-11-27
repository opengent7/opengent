//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestCapacityWaitAndCancel（D-115）：没有节点放得下时创建保持等待（操作带 waiting_reason=NO_CAPACITY、可取消），取消后实例
// Failed（CANCELLED）；等待期间其他实例休眠释放容量后自动放置；唤醒时原节点已满同样等待，取消后回到 Hibernated；等待超过
// lifecycle.schedule_timeout 后以 NO_CAPACITY 失败。
func TestCapacityWaitAndCancel(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Lifecycle.ScheduleTimeout = 20 * time.Second })
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, _, nodeID := lp.setupFakeNode(t)

	// 模拟节点 8 核 16 GiB：一个 6 核 12 GiB 的实例之后放不下第二个。
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO instance_classes (id, tenant_id, key, name, cpu_millis, memory_bytes, disk_bytes, allowed_target_types)
			VALUES ('icl_capacity_big', $1, 'big-6c12g', 'Big', 6000, 12884901888, 1073741824, '{docker}')`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	create := func(name string) (string, string) {
		t.Helper()
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1, "instance_class": "big-6c12g"}, bearer(w.adminA), h)
		expect(t, r, http.StatusAccepted, "")
		return instOf(r)["id"].(string), opOf(r)["id"].(string)
	}
	operation := func(id string) response {
		return c.do(http.MethodGet, "/operations/"+id, nil, bearer(w.adminA), h)
	}
	waitOp := func(id string, ok func(response) bool) response {
		t.Helper()
		var last response
		eventually(t, "operation "+id, func() bool { last = operation(id); return ok(last) })
		return last
	}
	waiting := func(r response) bool {
		return r.str("waiting_reason") == "NO_CAPACITY" && r.body["cancellable"] == true
	}

	first, _ := create("first")
	if got := lp.waitState(t, first, "running"); got.str("node_id") != nodeID {
		t.Fatalf("first: %v", got.body)
	}

	// 第二个放不下：保持 pending，操作显示等待原因；成员看不到别人的实例，取消也是 404。
	second, secondOp := create("second")
	op := waitOp(secondOp, waiting)
	if op.str("status") != "running" || op.str("waiting_since") == "" || !strings.Contains(op.str("waiting_message"), "free capacity") {
		t.Fatalf("waiting operation: %v", op.body)
	}
	if got := lp.instance(w.adminA, second); got.str("state") != "pending" {
		t.Fatalf("waiting instance: %v", got.body)
	}
	expect(t, c.do(http.MethodPost, "/operations/"+secondOp+":cancel", nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	r := c.do(http.MethodPost, "/operations/"+secondOp+":cancel", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	if r.str("cancel_requested_at") == "" || r.body["cancellable"] == true {
		t.Fatalf("cancel response: %v", r.body)
	}
	// 重复取消返回同一操作。
	expect(t, c.do(http.MethodPost, "/operations/"+secondOp+":cancel", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	failed := lp.waitState(t, second, "failed")
	if failed.str("status_reason") != "CANCELLED" {
		t.Fatalf("cancelled instance: %v", failed.body)
	}
	if op := operation(secondOp); op.str("status") != "failed" || op.str("error_code") != "CANCELLED" || op.str("waiting_reason") != "" {
		t.Fatalf("cancelled operation: %v", op.body)
	}

	// 第三个等待期间第一个休眠：容量释放后自动放置并运行。
	third, thirdOp := create("third")
	waitOp(thirdOp, waiting)
	expect(t, c.do(http.MethodPost, "/instances/"+first+":hibernate", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	lp.waitState(t, first, "hibernated")
	if got := lp.waitState(t, third, "running"); got.str("node_id") != nodeID {
		t.Fatalf("third: %v", got.body)
	}
	if op := operation(thirdOp); op.str("status") != "succeeded" || op.str("waiting_reason") != "" {
		t.Fatalf("third operation: %v", op.body)
	}
	// 已结束的操作不能取消。
	expect(t, c.do(http.MethodPost, "/operations/"+thirdOp+":cancel", nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")

	// 唤醒第一个：原节点已满，等待；取消后回到 Hibernated。
	r = c.do(http.MethodPost, "/instances/"+first+":wake", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	wakeOp := opOf(r)["id"].(string)
	waitOp(wakeOp, waiting)
	if got := lp.instance(w.adminA, first); got.str("state") != "waking" {
		t.Fatalf("waiting wake: %v", got.body)
	}
	expect(t, c.do(http.MethodPost, "/operations/"+wakeOp+":cancel", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, first, "hibernated"); got.str("status_reason") != "" {
		t.Fatalf("cancelled wake: %v", got.body)
	}
	if op := operation(wakeOp); op.str("error_code") != "CANCELLED" {
		t.Fatalf("cancelled wake operation: %v", op.body)
	}

	// 不取消时等待超过 schedule_timeout 后 NO_CAPACITY。
	r = c.do(http.MethodPost, "/instances/"+first+":wake", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	if got := lp.waitState(t, first, "failed"); got.str("status_reason") != "NO_CAPACITY" || !strings.Contains(got.str("status_message"), "waited") {
		t.Fatalf("wake timeout: %v", got.body)
	}
	// 没有在等待容量的操作（停止）不能取消。
	r = c.do(http.MethodPost, "/instances/"+third+":stop", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	expect(t, c.do(http.MethodPost, "/operations/"+opOf(r)["id"].(string)+":cancel", nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
}
