//go:build integration

// 快照与重建的状态机、权限与失败路径（M2 S4，需求文档 §5.2.1、§5.3.7）：模拟节点与模拟 Runtime Agent。真实打包、上传与
// 恢复见 TestInstanceSnapshotAndRebuildOnDocker。
package test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
)

func TestInstanceSnapshotRequiresObjectStorage(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "nostore", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":snapshot", nil, bearer(w.memberA), h), http.StatusServiceUnavailable, "UNAVAILABLE")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":rebuild", nil, bearer(w.memberA), h), http.StatusServiceUnavailable, "UNAVAILABLE")
}

func TestInstanceSnapshotAndRebuildStateMachine(t *testing.T) {
	// 预签名在本地计算，不访问对象存储；模拟 Runtime Agent 不使用这些地址。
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

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "snap", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	act := func(token, action string, body any) response {
		t.Helper()
		return c.do(http.MethodPost, "/instances/"+id+":"+action, body, bearer(token), h)
	}
	waitOp := func(opID string) response {
		t.Helper()
		var op response
		eventually(t, "operation "+opID+" finished", func() bool {
			op = c.do(http.MethodGet, "/operations/"+opID, nil, bearer(w.adminA), h)
			return op.str("status") == "succeeded" || op.str("status") == "failed"
		})
		return op
	}
	snapshot := func(snapID string) response {
		return c.do(http.MethodGet, "/instances/"+id+"/snapshots/"+snapID, nil, bearer(w.memberA), h)
	}

	// 对象存储的地址对所有实例隐式放行（路径与虚拟主机风格两个域名）。
	eventually(t, "egress policy allows object storage", func() bool {
		p := f.egress.Load()
		if p == nil {
			return false
		}
		for _, rules := range p.GetPolicies() {
			var domains []string
			for _, r := range rules.GetRules() {
				domains = append(domains, r.GetDomain())
			}
			if slices.Contains(domains, "objects.example.test") && slices.Contains(domains, "snapshots.objects.example.test") {
				return true
			}
		}
		return false
	})

	// 权限：同项目的其他成员与其他租户 404；跳过重建前快照但没有任何快照时 409。
	expect(t, act(w.auditorA, "snapshot", nil), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":snapshot", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, act(w.memberA, "rebuild", map[string]any{"skip_snapshot": true}), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.memberA, "rebuild", map[string]any{"snapshot_id": "snp_01j9z3k6x8q2w5e7r9t1y3u5i7"}), http.StatusNotFound, "NOT_FOUND")
	expect(t, act(w.memberA, "rebuild", map[string]any{"target_id": "tgt_01j9z3k6x8q2w5e7r9t1y3u5i7"}), http.StatusNotFound, "NOT_FOUND")

	// 快照失败：实例回到 running（重新下发配置启动 T3），操作失败，快照记录为 failed。
	f.rt.snapshotFails.Store(true)
	r = act(w.memberA, "snapshot", nil)
	expect(t, r, http.StatusAccepted, "")
	failedSnap := opOf(r)["snapshot_id"].(string)
	op := waitOp(opOf(r)["id"].(string))
	if op.str("status") != "failed" || op.str("error_code") != "SNAPSHOT_FAILED" {
		t.Fatalf("failed snapshot operation: %v", op.body)
	}
	lp.waitState(t, id, "running")
	if s := snapshot(failedSnap); s.str("status") != "failed" || s.str("error") == "" {
		t.Fatalf("failed snapshot record: %v", s.body)
	}
	events := f.rt.eventSnapshot()
	if i := slices.Index(events, "drain"); i < 0 || !slices.Contains(events[i:], "snapshot") || events[len(events)-1] != "config" {
		t.Fatalf("a running instance must drain, snapshot and restart T3: %v", events)
	}

	// 快照成功：段大小与上传地址按磁盘规格签发，快照可用；操作成功，实例回到 running。
	f.rt.snapshotFails.Store(false)
	r = act(w.memberA, "snapshot", nil)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "snapshotting" || opOf(r)["type"] != "snapshot" {
		t.Fatalf("snapshot response: %v", r.body)
	}
	goodSnap := opOf(r)["snapshot_id"].(string)
	if op := waitOp(opOf(r)["id"].(string)); op.str("status") != "succeeded" {
		t.Fatalf("snapshot operation: %v", op.body)
	}
	lp.waitState(t, id, "running")
	if s := snapshot(goodSnap); s.str("status") != "available" || s.body["size_bytes"].(float64) != 100 {
		t.Fatalf("snapshot record: %v", s.body)
	}
	f.rt.mu.Lock()
	req := f.rt.lastSnapshot
	f.rt.mu.Unlock()
	if req.SegmentSize <= 0 || len(req.URLs) < 2 || req.URLs[0] == req.URLs[1] {
		t.Fatalf("snapshot request: segment %d, %d urls", req.SegmentSize, len(req.URLs))
	}

	// 重建前快照失败：不删除任何数据，实例转 failed。
	f.rt.snapshotFails.Store(true)
	deletes := f.count(f.deletes, id)
	r = act(w.memberA, "rebuild", nil)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "rebuilding" {
		t.Fatalf("rebuild response: %v", r.body)
	}
	if op := waitOp(opOf(r)["id"].(string)); op.str("status") != "failed" || op.str("error_code") != "SNAPSHOT_FAILED" {
		t.Fatalf("rebuild with a failed snapshot: %v", op.body)
	}
	lp.waitState(t, id, "failed")
	if f.count(f.deletes, id) != deletes {
		t.Fatal("a failed pre-rebuild snapshot must not delete the instance")
	}

	// Failed 仍可能持有完整原数据，禁止跳过备份；选择历史快照时也必须先保存当前卷。
	expect(t, act(w.memberA, "rebuild", map[string]any{"skip_snapshot": true}), http.StatusConflict, "INVALID_STATE")
	f.rt.snapshotFails.Store(false)
	r = act(w.memberA, "rebuild", map[string]any{"snapshot_id": goodSnap})
	expect(t, r, http.StatusAccepted, "")
	if opOf(r)["restore_snapshot_id"] != goodSnap || opOf(r)["snapshot_id"] == nil {
		t.Fatalf("rebuild must back up current data before restoring the requested snapshot: %v", opOf(r))
	}
	if op := waitOp(opOf(r)["id"].(string)); op.str("status") != "succeeded" {
		t.Fatalf("rebuild: %v", op.body)
	}
	lp.waitState(t, id, "running")
	if f.count(f.deletes, id) != deletes+1 {
		t.Fatal("rebuild must delete the old instance resources")
	}
	f.rt.mu.Lock()
	restored := f.rt.jobs["restore"]
	f.rt.mu.Unlock()
	if restored != goodSnap {
		t.Fatalf("restored snapshot = %q, want %q", restored, goodSnap)
	}

	// 已停止的实例：快照后回到 stopped。
	f.rt.snapshotFails.Store(false)
	expect(t, act(w.memberA, "stop", nil), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	r = act(w.adminA, "snapshot", nil)
	expect(t, r, http.StatusAccepted, "")
	if op := waitOp(opOf(r)["id"].(string)); op.str("status") != "succeeded" {
		t.Fatalf("snapshot of a stopped instance: %v", op.body)
	}
	lp.waitState(t, id, "stopped")

	for _, a := range []string{"snapshotInstance", "rebuildInstance"} {
		if auditCount(t, a, id, "success") < 2 {
			t.Fatalf("%s must be audited", a)
		}
	}
}
