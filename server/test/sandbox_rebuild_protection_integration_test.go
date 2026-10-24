//go:build integration

package test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// keepingSandboxPlatform 是声明保留卷（sandbox.DataKeeper）的假沙箱平台，例如 OpenSandbox：记录删除与启动请求；legacy
// 中的实例模拟卷随沙箱删除的旧版沙箱，带 KeepData 的删除被拒绝且不做任何改动。
type keepingSandboxPlatform struct {
	*fakeSandboxPlatform
	mu      sync.Mutex
	deletes map[string][]provider.DeleteRequest
	ensures map[string][]provider.EnsureRequest
	legacy  map[string]bool
}

func (k *keepingSandboxPlatform) KeepsData() bool { return true }

func (k *keepingSandboxPlatform) Ensure(ctx context.Context, tgt sandbox.Target, r provider.EnsureRequest) error {
	k.mu.Lock()
	k.ensures[r.Instance.ID] = append(k.ensures[r.Instance.ID], r)
	k.mu.Unlock()
	return k.fakeSandboxPlatform.Ensure(ctx, tgt, r)
}

func (k *keepingSandboxPlatform) Delete(ctx context.Context, tgt sandbox.Target, r provider.DeleteRequest) error {
	k.mu.Lock()
	k.deletes[r.Instance.ID] = append(k.deletes[r.Instance.ID], r)
	legacy := k.legacy[r.Instance.ID]
	k.mu.Unlock()
	if r.KeepData && legacy {
		return provider.ErrDataNotProtected
	}
	return k.fakeSandboxPlatform.Delete(ctx, tgt, r)
}

func (k *keepingSandboxPlatform) deleteCalls(id string) []provider.DeleteRequest {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]provider.DeleteRequest(nil), k.deletes[id]...)
}

func (k *keepingSandboxPlatform) lastEnsure(id string) provider.EnsureRequest {
	k.mu.Lock()
	defer k.mu.Unlock()
	e := k.ensures[id]
	if len(e) == 0 {
		return provider.EnsureRequest{}
	}
	return e[len(e)-1]
}

// TestSandboxRebuildNeverLosesData 覆盖 D-079：沙箱 Failed 后的重建必须先保全数据。可读取时先做重建前快照再重建、恢复；
// 不可读取但有可用快照时，从快照恢复到新的一组卷，原卷只删计算资源、保持不动；没有快照或卷会随沙箱删除时拒绝，
// 不删除任何东西，并发出实例警告。
func TestSandboxRebuildNeverLosesData(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk", Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: time.Hour}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, rt := startFakeRuntimeAgent(t, lp.nodePlatform)
	platform := &keepingSandboxPlatform{
		fakeSandboxPlatform: &fakeSandboxPlatform{t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{}},
		deletes:             map[string][]provider.DeleteRequest{}, ensures: map[string][]provider.EnsureRequest{}, legacy: map[string]bool{},
	}
	lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = platform
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": platform})
	t.Cleanup(func() {
		platform.fakeSandboxPlatform.mu.Lock()
		defer platform.fakeSandboxPlatform.mu.Unlock()
		for _, cancel := range platform.running {
			cancel()
		}
	})
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://opensandbox.test:8090", "max_concurrency": 10,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	expect(t, c.do(http.MethodPut, "/targets/"+r.str("id")+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	sql := func(query string, args ...any) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, query, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 读取规格列表会创建租户的默认规格；之后只允许沙箱目标。
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	sql(`UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)

	waitOp := func(opID, want string) response {
		t.Helper()
		var op response
		eventually(t, "operation "+opID+" is "+want, func() bool {
			op = c.do(http.MethodGet, "/operations/"+opID, nil, bearer(w.memberA), h)
			return op.str("status") == want
		})
		return op
	}
	generation := func(id string) int32 {
		t.Helper()
		var gen int32
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT data_generation FROM agent_instances WHERE tenant_id = $1 AND id = $2`, w.tenantA, id).Scan(&gen)
		}); err != nil {
			t.Fatal(err)
		}
		return gen
	}
	hasRecovery := func(id string) bool {
		t.Helper()
		var exists bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM instance_recoveries WHERE tenant_id = $1 AND instance_id = $2)`, w.tenantA, id).Scan(&exists)
		}); err != nil {
			t.Fatal(err)
		}
		return exists
	}
	warnings := func(id string) []map[string]any {
		t.Helper()
		var out []map[string]any
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT data FROM instance_events WHERE tenant_id = $1 AND instance_id = $2 AND type = 'instance.warning' ORDER BY seq`, w.tenantA, id)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var raw []byte
				if err := rows.Scan(&raw); err != nil {
					return err
				}
				var m map[string]any
				if err := json.Unmarshal(raw, &m); err != nil {
					return err
				}
				out = append(out, m)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	hasWarning := func(id, code string) map[string]any {
		t.Helper()
		for _, wn := range warnings(id) {
			if wn["code"] == code {
				return wn
			}
		}
		return nil
	}
	// newFailed 创建一个运行中的实例，可选先做一份手动快照，再把它标记为 Failed（沙箱进入 Failed）。
	newFailed := func(name string, withSnapshot bool) (id, snapshotID string) {
		t.Helper()
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		id = instOf(r)["id"].(string)
		lp.waitState(t, id, "running")
		if withSnapshot {
			r = c.do(http.MethodPost, "/instances/"+id+":snapshot", nil, bearer(w.memberA), h)
			expect(t, r, http.StatusAccepted, "")
			snapshotID = opOf(r)["snapshot_id"].(string)
			waitOp(opOf(r)["id"].(string), "succeeded")
			lp.waitState(t, id, "running")
		}
		sql(`UPDATE agent_instances SET state = 'failed', status_reason = 'NODE_OPERATION_FAILED' WHERE tenant_id = $1 AND id = $2`, w.tenantA, id)
		return id, snapshotID
	}
	rebuild := func(id string, body any) response {
		t.Helper()
		r := c.do(http.MethodPost, "/instances/"+id+":rebuild", body, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		return r
	}
	// park 让实例不再占用成员的实例配额，留给后面的用例。
	park := func(id string) {
		sql(`UPDATE agent_instances SET state = 'purged' WHERE tenant_id = $1 AND id = $2`, w.tenantA, id)
	}
	// rebuildWarning 返回实例响应上保存的重建保护结果（t3code#57），没有时为 nil。
	rebuildWarning := func(token, id string) map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, "/instances/"+id, nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		wn, _ := r.body["rebuild_warning"].(map[string]any)
		return wn
	}

	t.Run("reachable failed sandbox: snapshot, rebuild, restore", func(t *testing.T) {
		rt.snapshotFails.Store(false)
		id, _ := newFailed("reachable", false)
		r := rebuild(id, nil)
		pre := opOf(r)["snapshot_id"].(string)
		waitOp(opOf(r)["id"].(string), "succeeded")
		lp.waitState(t, id, "running")
		dels := platform.deleteCalls(id)
		if len(dels) != 1 || !dels[0].Rebuild || dels[0].KeepData {
			t.Fatalf("delete after a captured snapshot: %+v", dels)
		}
		rt.mu.Lock()
		restored := rt.jobs["restore"]
		rt.mu.Unlock()
		if restored != pre || generation(id) != 0 || platform.lastEnsure(id).DataGeneration != 0 || hasRecovery(id) {
			t.Fatalf("restore %s (pre %s), generation %d, ensure %+v", restored, pre, generation(id), platform.lastEnsure(id))
		}
		park(id)
	})

	t.Run("unreachable with a snapshot: rebuild into fresh volumes and restore", func(t *testing.T) {
		id, snap := newFailed("fallback", true)
		rt.snapshotFails.Store(true)
		defer rt.snapshotFails.Store(false)
		r := rebuild(id, nil)
		pre := opOf(r)["snapshot_id"].(string)
		op := waitOp(opOf(r)["id"].(string), "succeeded")
		lp.waitState(t, id, "running")
		if op.str("restore_snapshot_id") != snap {
			t.Fatalf("restored from %v, want %s", op.body, snap)
		}
		dels := platform.deleteCalls(id)
		if len(dels) != 1 || !dels[0].KeepData {
			t.Fatalf("an uncaptured sandbox must only lose its compute: %+v", dels)
		}
		rt.mu.Lock()
		restored := rt.jobs["restore"]
		rt.mu.Unlock()
		if restored != snap || generation(id) != 1 || platform.lastEnsure(id).DataGeneration != 1 || hasRecovery(id) {
			t.Fatalf("restore %s, generation %d, ensure %+v, recovery %v", restored, generation(id), platform.lastEnsure(id), hasRecovery(id))
		}
		if got := c.do(http.MethodGet, "/instances/"+id+"/snapshots/"+pre, nil, bearer(w.memberA), h); got.str("status") != "failed" {
			t.Fatalf("pre-rebuild snapshot: %v", got.body)
		}
		wn := hasWarning(id, "rebuild_from_earlier_snapshot")
		if wn == nil || wn["snapshot_id"] != snap || wn["previous_data_generation"] != float64(0) || wn["data_generation"] != float64(1) {
			t.Fatalf("warning: %v", warnings(id))
		}
		park(id)
	})

	// 租户要求确认（rebuild_snapshot_fallback=require_confirmation，待确认第 30 项）：不自动回退，操作以
	// SNAPSHOT_FALLBACK_NOT_CONFIRMED 失败、不删除任何东西；再次发起并带 confirm_snapshot_fallback 后才从快照恢复到新卷。
	t.Run("require confirmation before restoring an earlier snapshot", func(t *testing.T) {
		setFallback := func(v string) {
			t.Helper()
			r := c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
				"min_sandbox_level": "standard", "allow_member_capabilities": true, "rebuild_snapshot_fallback": v,
			}, bearer(w.adminA))
			expect(t, r, http.StatusOK, "")
			if r.body["security_policy"].(map[string]any)["rebuild_snapshot_fallback"] != v {
				t.Fatalf("policy: %v", r.body)
			}
		}
		setFallback("require_confirmation")
		defer setFallback("auto_restore_latest")
		id, snap := newFailed("confirm", true)
		rt.snapshotFails.Store(true)
		defer rt.snapshotFails.Store(false)
		r := rebuild(id, nil)
		op := waitOp(opOf(r)["id"].(string), "failed")
		if op.str("error_code") != "SNAPSHOT_FALLBACK_NOT_CONFIRMED" {
			t.Fatalf("operation: %v", op.body)
		}
		inst := lp.waitState(t, id, "failed")
		if inst.str("status_reason") != "SNAPSHOT_FALLBACK_NOT_CONFIRMED" {
			t.Fatalf("instance: %v", inst.body)
		}
		if dels := platform.deleteCalls(id); len(dels) != 0 || generation(id) != 0 || hasRecovery(id) {
			t.Fatalf("an unconfirmed rebuild changed data: deletes %+v generation %d", dels, generation(id))
		}
		wn := hasWarning(id, "rebuild_data_not_protected")
		if wn == nil || wn["reason"] != "confirmation_required" || wn["snapshot_id"] != snap || wn["snapshot_completed_at"] == nil {
			t.Fatalf("warning: %v", warnings(id))
		}
		// t3code#57：同样的信息保存在实例上，离线的客户端（所有者）与管理员都能读到，用来提供"从某时刻的快照恢复"。
		snapRec := c.do(http.MethodGet, "/instances/"+id+"/snapshots/"+snap, nil, bearer(w.memberA), h)
		expect(t, snapRec, http.StatusOK, "")
		for _, token := range []string{w.memberA, w.adminA} {
			saved := rebuildWarning(token, id)
			if saved == nil || saved["code"] != "rebuild_data_not_protected" || saved["reason"] != "confirmation_required" ||
				saved["snapshot_id"] != snap || saved["snapshot_completed_at"] != snapRec.str("completed_at") ||
				saved["operation_id"] != op.str("id") || saved["occurred_at"] == nil {
				t.Fatalf("saved rebuild warning: %v (snapshot %v)", saved, snapRec.body)
			}
		}
		// 其他租户的成员看不到这个实例（跨租户 404，不泄露是否存在）。
		expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
		// 确认后：与默认策略相同，从快照恢复到新的一组卷，原卷只删计算资源。发起新的重建即清除保存的结果。
		r = rebuild(id, map[string]any{"confirm_snapshot_fallback": true})
		if _, ok := instOf(r)["rebuild_warning"]; ok {
			t.Fatalf("a new rebuild must clear the saved warning: %v", instOf(r))
		}
		op = waitOp(opOf(r)["id"].(string), "succeeded")
		lp.waitState(t, id, "running")
		if saved := rebuildWarning(w.memberA, id); saved != nil {
			t.Fatalf("the warning must stay cleared after a successful rebuild: %v", saved)
		}
		dels := platform.deleteCalls(id)
		if op.str("restore_snapshot_id") != snap || len(dels) != 1 || !dels[0].KeepData || generation(id) != 1 {
			t.Fatalf("confirmed rebuild: op %v deletes %+v generation %d", op.body, dels, generation(id))
		}
		if auditParamsContaining(t, `"confirm_snapshot_fallback": true`) == 0 && auditParamsContaining(t, `"confirm_snapshot_fallback":true`) == 0 {
			t.Fatal("the confirmation must be audited")
		}
		park(id)
	})

	t.Run("unreachable without a snapshot: refused, nothing deleted", func(t *testing.T) {
		id, _ := newFailed("nosnapshot", false)
		rt.snapshotFails.Store(true)
		defer rt.snapshotFails.Store(false)
		// 显式跳过重建前快照同样被拒绝（同步）。
		r := c.do(http.MethodPost, "/instances/"+id+":rebuild", map[string]any{"skip_snapshot": true}, bearer(w.memberA), h)
		expect(t, r, http.StatusConflict, "INVALID_STATE")
		if d, _ := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "data_not_protected" {
			t.Fatalf("details: %v", r.body)
		}
		r = rebuild(id, nil)
		op := waitOp(opOf(r)["id"].(string), "failed")
		if op.str("error_code") != "DATA_NOT_PROTECTED" {
			t.Fatalf("operation: %v", op.body)
		}
		inst := lp.waitState(t, id, "failed")
		if inst.str("status_reason") != "DATA_NOT_PROTECTED" {
			t.Fatalf("instance: %v", inst.body)
		}
		if dels := platform.deleteCalls(id); len(dels) != 0 || generation(id) != 0 || hasRecovery(id) {
			t.Fatalf("refused rebuild changed data: deletes %+v generation %d", dels, generation(id))
		}
		if wn := hasWarning(id, "rebuild_data_not_protected"); wn == nil || wn["reason"] != "no_snapshot" {
			t.Fatalf("warning: %v", warnings(id))
		}
		if saved := rebuildWarning(w.memberA, id); saved == nil || saved["reason"] != "no_snapshot" || saved["snapshot_id"] != nil ||
			saved["snapshot_completed_at"] != nil || saved["operation_id"] != op.str("id") {
			t.Fatalf("saved rebuild warning: %v", saved)
		}
		park(id)
	})

	t.Run("legacy sandbox whose volumes die with it: refused, nothing deleted", func(t *testing.T) {
		id, snap := newFailed("legacy", true)
		platform.mu.Lock()
		platform.legacy[id] = true
		platform.mu.Unlock()
		rt.snapshotFails.Store(true)
		defer rt.snapshotFails.Store(false)
		r := rebuild(id, nil)
		op := waitOp(opOf(r)["id"].(string), "failed")
		if op.str("error_code") != "DATA_NOT_PROTECTED" {
			t.Fatalf("operation: %v", op.body)
		}
		lp.waitState(t, id, "failed")
		dels := platform.deleteCalls(id)
		if len(dels) != 1 || !dels[0].KeepData || generation(id) != 0 || hasRecovery(id) {
			t.Fatalf("legacy sandbox: deletes %+v generation %d recovery %v", dels, generation(id), hasRecovery(id))
		}
		if wn := hasWarning(id, "rebuild_data_not_protected"); wn == nil || wn["reason"] != "volumes_not_retained" {
			t.Fatalf("warning: %v", warnings(id))
		}
		if saved := rebuildWarning(w.memberA, id); saved == nil || saved["reason"] != "volumes_not_retained" || saved["operation_id"] != op.str("id") {
			t.Fatalf("saved rebuild warning: %v", saved)
		}
		// 拒绝没有留下恢复保护：快照仍可以删除，下一次重建也不被未完成恢复阻塞。
		expect(t, c.do(http.MethodGet, "/instances/"+id+"/snapshots/"+snap, nil, bearer(w.memberA), h), http.StatusOK, "")
		r = rebuild(id, nil)
		waitOp(opOf(r)["id"].(string), "failed")
	})
}
