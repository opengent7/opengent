//go:build integration

// 定时快照（M5 P1，需求文档 §5.3.7）：按生命周期策略的间隔创建 scheduled 快照；没有新的访问不重复；运行中的实例空闲才快照；
// 超出保留份数时删除最旧的定时快照，手动快照不受影响；项目管理员不能设置这两个字段。
package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
)

func TestScheduledSnapshots(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{
			Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk",
			Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: 10 * time.Minute,
		}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "sched", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	ctx := context.Background()
	start := time.Now()
	sweep := func(at time.Time) {
		t.Helper()
		if err := lp.built.SnapshotSchedule.SweepSnapshots(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	snapshots := func() []map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, "/instances/"+id+"/snapshots", nil, bearer(w.memberA), h)
		var out []map[string]any
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any))
		}
		return out
	}
	count := func(typ, status string) int {
		n := 0
		for _, s := range snapshots() {
			if s["type"] == typ && (status == "" || s["status"] == status) {
				n++
			}
		}
		return n
	}
	waitIdle := func() {
		t.Helper()
		eventually(t, "snapshot finished", func() bool {
			for _, s := range snapshots() {
				if s["status"] == "pending" || s["status"] == "uploading" {
					return false
				}
			}
			return true
		})
		lp.waitState(t, id, "running")
	}
	setActive := func(at time.Time) {
		t.Helper()
		// agent_instances 受 RLS 约束，平台作用域必须与更新处于同一事务。
		tx, err := db.DB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
			t.Fatal(err)
		}
		if res, err := tx.ExecContext(ctx, `UPDATE agent_instances SET last_active_at = $1 WHERE id = $2`, at, id); err != nil {
			t.Fatal(err)
		} else if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("set last_active_at: %d rows", n)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	// 关闭时不快照；项目管理员不能设置定时快照字段，租户管理员可以。
	sweep(start.Add(48 * time.Hour))
	if n := count("scheduled", ""); n != 0 {
		t.Fatalf("scheduled snapshots are off by default: %d", n)
	}
	expect(t, c.do(http.MethodPut, "/lifecycle-policies/project/"+w.p2, map[string]any{"snapshot_retain": 3}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/lifecycle-policies/tenant/"+w.tenantA, map[string]any{"snapshot_interval_hours": 3}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/lifecycle-policies/tenant/"+w.tenantA,
		map[string]any{"snapshot_interval_hours": 24, "snapshot_retain": 2}, bearer(w.adminA), h), http.StatusOK, "")
	if e := c.do(http.MethodGet, "/lifecycle-policies:effective?instance_id="+id, nil, bearer(w.memberA), h); e.body["values"].(map[string]any)["snapshot_interval_hours"].(float64) != 24 {
		t.Fatalf("effective policy: %v", e.body)
	}

	// 手动快照不计入保留份数，也不会被删除。
	expect(t, c.do(http.MethodPost, "/instances/"+id+":snapshot", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	waitIdle()

	// 运行中、刚被访问的实例不快照；空闲 30 分钟后快照。
	t1 := start.Add(25 * time.Hour)
	setActive(t1.Add(-10 * time.Minute))
	sweep(t1)
	if n := count("scheduled", ""); n != 0 {
		t.Fatalf("a running instance in use must not be snapshotted: %d", n)
	}
	setActive(t1.Add(-40 * time.Minute))
	sweep(t1)
	waitIdle()
	if n := count("scheduled", "available"); n != 1 {
		t.Fatalf("first scheduled snapshot: %v", snapshots())
	}
	if auditCountAction(t, "scheduledSnapshot") != 1 {
		t.Fatal("scheduled snapshots must be audited")
	}

	// 没有新的访问（最近访问早于快照）：不重复快照。
	setActive(start)
	sweep(t1.Add(48 * time.Hour))
	if n := count("scheduled", ""); n != 1 {
		t.Fatalf("an unchanged instance must not be snapshotted again: %v", snapshots())
	}

	// 再快照两次（每次之前都有访问），第三份完成后按保留 2 份删除最旧的定时快照。
	for i, at := range []time.Time{start.Add(30 * 24 * time.Hour), start.Add(40 * 24 * time.Hour)} {
		setActive(time.Now().Add(time.Hour))
		sweep(at)
		waitIdle()
		if n := count("scheduled", "available"); n != i+2 {
			t.Fatalf("scheduled snapshot %d: %v", i+2, snapshots())
		}
	}
	sweep(start.Add(40 * 24 * time.Hour))
	eventually(t, "the oldest scheduled snapshot is deleted", func() bool { return count("scheduled", "available") == 2 })
	if n := count("manual", "available"); n != 1 {
		t.Fatalf("manual snapshots must be kept: %v", snapshots())
	}
}
