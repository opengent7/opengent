//go:build integration

// 长期未用回收（M4 R1、R2，需求文档 §5.3.4）：提醒时间点、钉住豁免、回收前快照与归档、不快照时清除、快照失败时回到
// 原状态。模拟节点与模拟 Runtime Agent；回收检查以指定的"现在"直接调用。
package test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
)

func TestInstanceReclaim(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{
			Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk",
			Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: 10 * time.Minute,
		}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	sweep := func(at time.Time) {
		t.Helper()
		if err := lp.built.Reclaim.SweepReclaim(context.Background(), at); err != nil {
			t.Fatal(err)
		}
	}
	create := func(name string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		id := instOf(r)["id"].(string)
		lp.waitState(t, id, "running")
		expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
		lp.waitState(t, id, "stopped")
		return id
	}
	notices := func(name string) int {
		t.Helper()
		r := c.do(http.MethodGet, "/me/notifications?page_size=100", nil, bearer(w.memberA), h)
		expect(t, r, http.StatusOK, "")
		n := 0
		for _, it := range r.body["items"].([]any) {
			m := it.(map[string]any)
			if m["type"] == "instance.reclaim.notice" && strings.Contains(m["title"].(string), name) {
				n++
			}
		}
		return n
	}
	state := func(id string) response { return c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.adminA), h) }

	id := create("reclaim-me")
	pinned := create("reclaim-pinned")
	expect(t, c.do(http.MethodPost, "/instances/"+pinned+":pin", nil, bearer(w.adminA), h), http.StatusOK, "")
	now := time.Now().UTC()

	// 平台默认：30 天回收，提前 7 天、1 天提醒。
	sweep(now.Add(20 * 24 * time.Hour))
	if notices("reclaim-me") != 0 {
		t.Fatal("no notice before seven days ahead")
	}
	sweep(now.Add(24 * 24 * time.Hour))
	sweep(now.Add(24*24*time.Hour + time.Hour))
	if notices("reclaim-me") != 1 {
		t.Fatalf("exactly one seven-day notice, got %d", notices("reclaim-me"))
	}
	sweep(now.Add(29*24*time.Hour + time.Hour))
	if notices("reclaim-me") != 2 || state(id).str("state") != "stopped" {
		t.Fatal("one-day notice, not reclaimed yet")
	}
	if notices("reclaim-pinned") != 0 {
		t.Fatal("pinned instances are exempt")
	}

	// 到期：回收前快照，删除计算资源与卷后归档。
	deletes := f.count(f.deletes, id)
	sweep(now.Add(31 * 24 * time.Hour))
	lp.waitState(t, id, "archived")
	if f.count(f.deletes, id) != deletes+1 {
		t.Fatal("reclaim must delete the instance resources")
	}
	snaps := c.do(http.MethodGet, "/instances/"+id+"/snapshots", nil, bearer(w.memberA), h)
	expect(t, snaps, http.StatusOK, "")
	var reclaimSnap map[string]any
	for _, it := range snaps.body["items"].([]any) {
		if m := it.(map[string]any); m["type"] == "reclaim" {
			reclaimSnap = m
		}
	}
	if reclaimSnap == nil || reclaimSnap["status"] != "available" {
		t.Fatalf("reclaim snapshot: %v", snaps.body)
	}
	if state(pinned).str("state") != "stopped" || state(pinned).body["reclaim_at"] != nil {
		t.Fatal("the pinned instance must stay stopped, without a reclaim time")
	}
	if r := state(id); r.body["archive_expires_at"] == nil {
		t.Fatalf("archived instance must show its retention: %v", r.body)
	}
	if auditCount(t, "reclaimInstance", id, "success") != 1 {
		t.Fatal("reclaimInstance must be audited")
	}

	// 快照失败：回到 stopped，不删除任何数据。
	failing := create("reclaim-fail")
	f.rt.snapshotFails.Store(true)
	deletes = f.count(f.deletes, failing)
	sweep(now.Add(31 * 24 * time.Hour)) // 提醒：只发最近的 1 天提醒
	sweep(now.Add(33 * 24 * time.Hour))
	eventually(t, "reclaim with a failed snapshot finished", func() bool {
		return state(failing).str("state") == "stopped" && auditCount(t, "reclaimInstance", failing, "success") == 1
	})
	if f.count(f.deletes, failing) != deletes {
		t.Fatal("a failed reclaim snapshot must not delete the instance")
	}
	f.rt.snapshotFails.Store(false)

	// 不快照：回收后直接清除（其余实例钉住，避免一起被回收）。
	expect(t, c.do(http.MethodPost, "/instances/"+failing+":pin", nil, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/lifecycle-policies/tenant/"+w.tenantA, map[string]any{"snapshot_on_reclaim": false},
		bearer(w.adminA), h), http.StatusOK, "")
	gone := create("reclaim-purge")
	if state(gone).body["reclaim_at"] == nil {
		t.Fatal("a stopped instance shows its reclaim time")
	}
	sweep(now.Add(31 * 24 * time.Hour))
	sweep(now.Add(33 * 24 * time.Hour))
	eventually(t, "reclaimed without a snapshot is purged", func() bool {
		r := state(gone)
		return r.status == http.StatusNotFound || r.str("state") == "purged"
	})

	expect(t, c.do(http.MethodPut, "/lifecycle-policies/tenant/"+w.tenantA, map[string]any{"snapshot_on_reclaim": true},
		bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/instances/"+failing+":unpin", nil, bearer(w.adminA), h), http.StatusOK, "")

	// 恢复：其他租户 404；所有者恢复后重新创建并从回收快照恢复，回到 running。
	act := func(token, inst, action string, hdr opt) response {
		return c.do(http.MethodPost, "/instances/"+inst+":"+action, nil, bearer(token), hdr)
	}
	expect(t, act(w.memberB, id, "restore", tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, act(w.memberA, pinned, "restore", h), http.StatusConflict, "INVALID_STATE")
	r := act(w.memberA, id, "restore", h)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "provisioning" || opOf(r)["type"] != "restore" {
		t.Fatalf("restore response: %v", r.body)
	}
	lp.waitState(t, id, "running")
	f.rt.mu.Lock()
	restored := f.rt.jobs["restore"]
	f.rt.mu.Unlock()
	if restored != reclaimSnap["id"] {
		t.Fatalf("restored snapshot = %q, want the reclaim snapshot %v", restored, reclaimSnap["id"])
	}

	// 再次回收后保留期到期：实例清除，回收快照进入删除（测试中的对象存储不可达，记录保留为 deleting，下次检查重试）。
	expect(t, act(w.memberA, id, "stop", h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	sweep(now.Add(40 * 24 * time.Hour))
	sweep(now.Add(42 * 24 * time.Hour))
	lp.waitState(t, id, "archived")
	// 删除归档的实例：直接清除。
	lp.waitState(t, failing, "archived")
	expect(t, c.do(http.MethodDelete, "/instances/"+failing, nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if r := state(failing); r.status != http.StatusNotFound && r.str("state") != "purged" {
		t.Fatalf("deleting an archived instance purges it: %v", r.body)
	}
	archived := state(id)
	expires, _ := time.Parse(time.RFC3339, archived.str("archive_expires_at"))
	sweep(expires.Add(-time.Hour))
	if state(id).str("state") != "archived" {
		t.Fatal("not purged before the retention ends")
	}
	sweep(expires.Add(time.Hour))
	if r := state(id); r.status != http.StatusNotFound && r.str("state") != "purged" {
		t.Fatalf("expired archive must be purged: %v", r.body)
	}
	if auditCount(t, "purgeInstance", id, "success") != 1 {
		t.Fatal("purging an expired archive must be audited")
	}
}
