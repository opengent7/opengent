//go:build integration

// 环境 ID 采用确认与发布闸门（plan-client-instance-environment §6.2）：pending 时接口一律返回 confirming、写回丢弃；
// 发布命令幂等并写审计；运行标识不一致的迟到写回被丢弃。
package test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type idleEventBus struct{}

func (idleEventBus) Subscribe(ctx context.Context, _ string) (<-chan []byte, error) {
	ch := make(chan []byte)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

type hookedSubscribeBus struct {
	base           pubsub.Bus
	afterSubscribe func(ch <-chan []byte)
}

func (b hookedSubscribeBus) Subscribe(ctx context.Context, channel string) (<-chan []byte, error) {
	ch, err := b.base.Subscribe(ctx, channel)
	if err != nil {
		return nil, err
	}
	if b.afterSubscribe != nil {
		b.afterSubscribe(ch)
	}
	return ch, nil
}

func TestEnvironmentIDRolloutAndWriteback(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey })
	w := setupWorld(t, c)
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	owner := userIDOf(t, c, w.memberA)
	instID := ids.New(ids.Instance)
	const runID = "op_envtest"
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: instID, InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', environment_id_status = 'applied', environment_id_run_op_id = $2 WHERE id = $1`, instID, runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec := audit.NewRecorder(clock.Real{})
	rollout := func(target string) service.EnvironmentRolloutResult {
		t.Helper()
		res, err := service.SetEnvironmentIDRollout(ctx, db, rec, target, "cli:test@host")
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	t.Cleanup(func() { rollout(domain.EnvironmentIDRolloutPending) })
	get := func() map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, "/instances/"+instID, nil, bearer(w.memberA), tenantHeader(w.slugA))
		expect(t, r, http.StatusOK, "")
		return r.body
	}
	row := func() sqlc.AgentInstance {
		t.Helper()
		var inst sqlc.AgentInstance
		if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			var err error
			inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return inst
	}

	// pending：行上是 applied，接口仍返回 confirming / pending；写回丢弃。
	body := get()
	if body["environment_id"] != envid.ForInstance(instID) || body["environment_id_status"] != "confirming" || body["environment_id_pending"] != true {
		t.Fatalf("pending gate: %v", body)
	}
	if _, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, runID, envid.ForInstance(instID)); err != nil || written {
		t.Fatalf("pending writeback: written=%v err=%v", written, err)
	}

	// complete：重置所有实例并更换运行标识；重复执行为 noop。
	first := rollout(domain.EnvironmentIDRolloutComplete)
	if !first.Changed || first.Before != "pending" || first.Affected < 1 {
		t.Fatalf("first complete: %+v", first)
	}
	if again := rollout(domain.EnvironmentIDRolloutComplete); again.Changed || again.Affected != 0 {
		t.Fatalf("second complete: %+v", again)
	}
	cur := row()
	if cur.EnvironmentIDStatus != "confirming" || cur.EnvironmentIDRunOpID.String == runID || cur.EnvironmentIDRunOpID.String == "" {
		t.Fatalf("after complete: status=%s run=%s", cur.EnvironmentIDStatus, cur.EnvironmentIDRunOpID.String)
	}
	newRun := cur.EnvironmentIDRunOpID.String

	// 旧运行标识的迟到写回丢弃。
	if _, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, runID, envid.ForInstance(instID)); err != nil || written {
		t.Fatalf("stale writeback: written=%v err=%v", written, err)
	}
	// 本次运行：不同的 ID 为 outdated。
	if status, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, newRun, "00000000-0000-5000-8000-000000000000"); err != nil || !written || status != "outdated" {
		t.Fatalf("outdated writeback: status=%s written=%v err=%v", status, written, err)
	}
	if body := get(); body["environment_id_status"] != "outdated" || body["environment_id_pending"] != true {
		t.Fatalf("outdated: %v", body)
	}
	// 新一次运行匹配后为 applied。
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		return q.StartInstanceEnvironmentRun(ctx, sqlc.StartInstanceEnvironmentRunParams{TenantID: w.tenantA, ID: instID, RunID: pgtype.Text{String: "op_envtest2", Valid: true}})
	}); err != nil {
		t.Fatal(err)
	}
	if status, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, "op_envtest2", envid.ForInstance(instID)); err != nil || !written || status != "applied" {
		t.Fatalf("applied writeback: status=%s written=%v err=%v", status, written, err)
	}
	if body := get(); body["environment_id_status"] != "applied" || body["environment_id_pending"] != false {
		t.Fatalf("applied: %v", body)
	}

	// 写回与发布命令串行：发布命令持有 platform_settings 行锁期间写回等待，切到 pending 提交后写回读到新值并丢弃。
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		return q.StartInstanceEnvironmentRun(ctx, sqlc.StartInstanceEnvironmentRunParams{TenantID: w.tenantA, ID: instID, RunID: pgtype.Text{String: "op_envtest3", Valid: true}})
	}); err != nil {
		t.Fatal(err)
	}
	locked, release := make(chan struct{}), make(chan struct{})
	lockDone := make(chan error, 1)
	go func() {
		lockDone <- db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if err := q.LockPlatformSettings(ctx); err != nil {
				return err
			}
			close(locked)
			<-release
			return q.SetEnvironmentIDRollout(ctx, domain.EnvironmentIDRolloutPending)
		})
	}()
	<-locked
	type result struct {
		written bool
		err     error
	}
	writeback := make(chan result, 1)
	go func() {
		_, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, "op_envtest3", envid.ForInstance(instID))
		writeback <- result{written, err}
	}()
	select {
	case r := <-writeback:
		t.Fatalf("writeback did not wait for the rollout lock: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if err := <-lockDone; err != nil {
		t.Fatal(err)
	}
	if r := <-writeback; r.err != nil || r.written {
		t.Fatalf("writeback after pending: %+v", r)
	}
	if cur := row(); cur.EnvironmentIDStatus != "confirming" {
		t.Fatalf("status after serialized pending: %s", cur.EnvironmentIDStatus)
	}
	rollout(domain.EnvironmentIDRolloutComplete)
	runAfterComplete := row().EnvironmentIDRunOpID.String
	if status, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, runAfterComplete, envid.ForInstance(instID)); err != nil || !written || status != "applied" {
		t.Fatalf("re-apply after complete: status=%s written=%v err=%v", status, written, err)
	}

	// complete 期间：幂等写请求重放保守返回 confirming/true，而随后同 revision 的新鲜 GET 立即返回 applied/false。
	idemHdr := func(r *http.Request) { r.Header.Set("Idempotency-Key", "env-rollout-pin-replay") }
	pinFirst := c.do(http.MethodPost, "/instances/"+instID+":pin", nil, bearer(w.adminA), tenantHeader(w.slugA), idemHdr)
	expect(t, pinFirst, http.StatusOK, "")
	if pinFirst.body["environment_id_status"] != "applied" || pinFirst.body["environment_id_pending"] != false {
		t.Fatalf("first idempotent pin should be applied: %v", pinFirst.body)
	}
	pinReplay := c.do(http.MethodPost, "/instances/"+instID+":pin", nil, bearer(w.adminA), tenantHeader(w.slugA), idemHdr)
	expect(t, pinReplay, http.StatusOK, "")
	if pinReplay.header.Get("Idempotent-Replayed") != "true" || pinReplay.body["environment_id_status"] != "confirming" || pinReplay.body["environment_id_pending"] != true || pinReplay.body["revision"] != pinFirst.body["revision"] {
		t.Fatalf("replayed idempotent pin should conservatively return confirming at same revision: headers=%v body=%v", pinReplay.header, pinReplay.body)
	}
	if fresh := get(); fresh["environment_id_status"] != "applied" || fresh["environment_id_pending"] != false || fresh["revision"] != pinFirst.body["revision"] {
		t.Fatalf("fresh GET after replay should return applied at same revision: %v", fresh)
	}

	// 即使 TouchInstanceActivity 刚递增过 revision 且不改 updated_at，回到 pending 也会推进实例的 revision 与 updated_at（同时保持 Affected == 0 且不修改行上的 environment_id_status），
	// 使回滚前的在途响应或省略 revision 的旧副本响应都无法覆盖回滚后的 confirming/true。
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		return q.TouchInstanceActivity(ctx, sqlc.TouchInstanceActivityParams{
			TenantID: w.tenantA, ID: instID, At: pgtype.Timestamptz{Time: time.Now().UTC().Add(time.Minute), Valid: true},
		})
	}); err != nil {
		t.Fatal(err)
	}
	beforePending := row()

	// 回到 pending：接口重新一律 pending；重复执行为 noop。审计记下 changed 与 noop。
	if res := rollout(domain.EnvironmentIDRolloutPending); !res.Changed || res.Affected != 0 {
		t.Fatalf("pending: %+v", res)
	}
	afterPending := row()
	if afterPending.Revision <= beforePending.Revision {
		t.Fatalf("pending rollback did not advance revision: before=%d after=%d", beforePending.Revision, afterPending.Revision)
	}
	if !afterPending.UpdatedAt.Time.After(beforePending.UpdatedAt.Time) {
		t.Fatalf("pending rollback did not advance updated_at: before=%v after=%v", beforePending.UpdatedAt.Time, afterPending.UpdatedAt.Time)
	}
	if afterPending.EnvironmentIDStatus != beforePending.EnvironmentIDStatus {
		t.Fatalf("pending rollback should not alter row environment_id_status: before=%s after=%s", beforePending.EnvironmentIDStatus, afterPending.EnvironmentIDStatus)
	}
	if res := rollout(domain.EnvironmentIDRolloutPending); res.Changed {
		t.Fatalf("pending again: %+v", res)
	}
	if body := get(); body["environment_id_status"] != "confirming" || body["environment_id_pending"] != true || body["revision"] != float64(afterPending.Revision) {
		t.Fatalf("pending again gate: %v", body)
	}
	var changed, noop int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE params_digest->>'outcome' = 'changed'), count(*) FILTER (WHERE params_digest->>'outcome' = 'noop')
		FROM audit_logs WHERE action = 'setEnvironmentIdRollout' AND actor_id = 'cli:test@host'`).Scan(&changed, &noop)
	}); err != nil {
		t.Fatal(err)
	}
	if changed < 2 || noop < 2 {
		t.Fatalf("audit: changed=%d noop=%d", changed, noop)
	}
}

func TestEnvironmentIDEventsAndEpochResync(t *testing.T) {
	ctx := context.Background()
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	owner := userIDOf(t, c, w.memberA)
	instID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: instID, InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE id = $1`, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := audit.NewRecorder(clock.Real{})
	rollout := func(target string) {
		t.Helper()
		if _, err := service.SetEnvironmentIDRollout(ctx, db, rec, target, "cli:test@host"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { rollout(domain.EnvironmentIDRolloutPending) })

	srv := httptest.NewServer(c.h)
	t.Cleanup(srv.Close)
	stream, code := openStream(t, srv, w.memberA, w.slugA, "?scope=mine", "")
	if code != http.StatusOK {
		t.Fatalf("open stream status = %d", code)
	}

	// pending -> complete：在线流收到 resync。
	rollout(domain.EnvironmentIDRolloutComplete)
	nextEvent(t, stream, 3*time.Second, func(e sseEvent) bool { return e.typ == "resync" })

	var beforeUpdated time.Time
	var runID string
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
		if err != nil {
			return err
		}
		beforeUpdated = inst.UpdatedAt.Time
		runID = inst.EnvironmentIDRunOpID.String
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)

	// 确认写回推进 updated_at 并推送携带 applied / pending=false 的 instance.updated。
	if status, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, runID, envid.ForInstance(instID)); err != nil || !written || status != "applied" {
		t.Fatalf("writeback: status=%s written=%v err=%v", status, written, err)
	}
	appliedEvt := nextEvent(t, stream, 3*time.Second, func(e sseEvent) bool {
		return e.typ == "instance.updated" && e.data["id"] == instID && e.data["environment_id_status"] == "applied" && e.data["environment_id_pending"] == false
	})
	var afterUpdated time.Time
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
		if err != nil {
			return err
		}
		afterUpdated = inst.UpdatedAt.Time
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !afterUpdated.After(beforeUpdated) {
		t.Fatalf("updated_at did not advance: before=%v after=%v", beforeUpdated, afterUpdated)
	}

	// complete -> pending -> complete：在线流收到 resync；携带切换前 Last-Event-ID 重连收到 resync；
	// 实例历史 API 对切换前的旧 applied 事件收口为 confirming / pending=true。
	rollout(domain.EnvironmentIDRolloutPending)
	nextEvent(t, stream, 3*time.Second, func(e sseEvent) bool { return e.typ == "resync" })
	rollout(domain.EnvironmentIDRolloutComplete)
	nextEvent(t, stream, 3*time.Second, func(e sseEvent) bool { return e.typ == "resync" })

	reconn, reconnCode := openStream(t, srv, w.memberA, w.slugA, "?scope=mine", appliedEvt.id)
	if reconnCode != http.StatusOK {
		t.Fatalf("reconnect stream status = %d", reconnCode)
	}
	nextEvent(t, reconn, 3*time.Second, func(e sseEvent) bool { return e.typ == "resync" })

	// 先 Open（装载携带 applied 的积压）、再将闸门切回 pending、再调用 Next：
	// 第一步 Next 必须立即中断积压回放并发出 resync，绝不把已失效的 applied 积压发给慢客户端。
	var preSeq int64
	if err := platformRow(`SELECT coalesce(max(seq), 0) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&preSeq); err != nil {
		t.Fatal(err)
	}
	var run2 string
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
		if err != nil {
			return err
		}
		run2 = inst.EnvironmentIDRunOpID.String
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, run2, envid.ForInstance(instID)); err != nil || !written {
		t.Fatalf("second writeback: written=%v err=%v", written, err)
	}
	openCtx := auth.WithIdentity(tenant.With(ctx, tenant.Scope{
		TenantID: w.tenantA, Slug: w.slugA, Status: "active", Role: "member",
	}), auth.Identity{UserID: owner})
	streamCtx, cancelStream := context.WithCancel(openCtx)
	defer cancelStream()
	eventSvc := service.NewEventService(db, idleEventBus{}, slog.New(slog.DiscardHandler))
	directStream, err := eventSvc.Open(streamCtx, "mine", strconv.FormatInt(preSeq, 10))
	if err != nil {
		t.Fatalf("Events.Open with backlog: %v", err)
	}
	rollout(domain.EnvironmentIDRolloutPending)
	firstAfterSwitch, ok := directStream.Next(streamCtx, nil, nil)
	if !ok || firstAfterSwitch.Type != service.EventResync {
		t.Fatalf("expected immediate resync interrupting backlog after gate switch, got ok=%v event=%+v", ok, firstAfterSwitch)
	}
	rollout(domain.EnvironmentIDRolloutComplete)

	// 实例历史 API 对切换前的旧 applied 事件收口为 confirming / pending=true。
	eventsResp := c.do(http.MethodGet, "/instances/"+instID+"/events?type=instance.updated", nil, bearer(w.memberA), tenantHeader(w.slugA))
	expect(t, eventsResp, http.StatusOK, "")
	for _, raw := range eventsResp.body["items"].([]any) {
		d := raw.(map[string]any)["data"].(map[string]any)
		if d["environment_id_status"] == "applied" || d["environment_id_pending"] == false {
			t.Fatalf("pre-epoch historical event leaked applied status after complete->pending->complete: %v", raw)
		}
	}

	// 实例转移：先把 adminA 加入同一项目作为新所有者，停止实例后在转移前同时打开原所有者与新所有者两条 scope=mine 流，
	// 转移后新所有者收到 instance.updated，原所有者在线流收到 resync，且携带转移前 Last-Event-ID 重连的原所有者也收到 resync。
	adminID := userIDOf(t, c, w.adminA)
	expect(t, c.do(http.MethodPost, "/projects/"+w.p1+"/members", map[string]any{"user_id": adminID, "role": "project_member"}, bearer(w.adminA), tenantHeader(w.slugA)), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/instances/"+instID+":stop", nil, bearer(w.memberA), tenantHeader(w.slugA)), http.StatusAccepted, "")
	lp.waitState(t, instID, "stopped")

	var preTransferSeq int64
	if err := platformRow(`SELECT coalesce(max(seq), 0) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&preTransferSeq); err != nil {
		t.Fatal(err)
	}
	oldOwnerStream, oldCode := openStream(t, srv, w.memberA, w.slugA, "?scope=mine", "")
	if oldCode != http.StatusOK {
		t.Fatalf("old owner stream status = %d", oldCode)
	}
	newOwnerStream, newCode := openStream(t, srv, w.adminA, w.slugA, "?scope=mine", "")
	if newCode != http.StatusOK {
		t.Fatalf("new owner stream status = %d", newCode)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+instID+":transfer", map[string]any{"owner_id": adminID}, bearer(w.adminA), tenantHeader(w.slugA)), http.StatusOK, "")

	nextEvent(t, newOwnerStream, 3*time.Second, func(e sseEvent) bool {
		return e.typ == "instance.updated" && e.data["id"] == instID && e.data["owner_id"] == adminID
	})
	nextEvent(t, oldOwnerStream, 3*time.Second, func(e sseEvent) bool {
		return e.typ == "resync"
	})
	oldReconn, oldReconnCode := openStream(t, srv, w.memberA, w.slugA, "?scope=mine", strconv.FormatInt(preTransferSeq, 10))
	if oldReconnCode != http.StatusOK {
		t.Fatalf("old owner reconnect status = %d", oldReconnCode)
	}
	nextEvent(t, oldReconn, 3*time.Second, func(e sseEvent) bool {
		return e.typ == "resync"
	})
}

type hookedGateInstanceService struct {
	handler.InstanceService
	beforeRead func()
	afterRead  func()
	gateCalls  int
	failSecond bool
}

func (h *hookedGateInstanceService) EnvironmentGate(ctx context.Context) (service.EnvironmentGate, error) {
	h.gateCalls++
	if h.failSecond && h.gateCalls == 2 {
		return service.EnvironmentGate{}, errors.New("simulated recheck db timeout")
	}
	return h.InstanceService.EnvironmentGate(ctx)
}

func (h *hookedGateInstanceService) Get(ctx context.Context, instanceID string) (service.InstanceView, error) {
	if h.beforeRead != nil {
		h.beforeRead()
	}
	v, err := h.InstanceService.Get(ctx, instanceID)
	if h.afterRead != nil {
		h.afterRead()
	}
	return v, err
}

func (h *hookedGateInstanceService) List(ctx context.Context, f service.InstanceFilter, pageSize int, pageToken string) (*service.InstancePage, error) {
	if h.beforeRead != nil {
		h.beforeRead()
	}
	p, err := h.InstanceService.List(ctx, f, pageSize, pageToken)
	if h.afterRead != nil {
		h.afterRead()
	}
	return p, err
}

func (h *hookedGateInstanceService) SetPinned(ctx context.Context, instanceID string, pinned bool) (service.InstanceView, error) {
	if h.beforeRead != nil {
		h.beforeRead()
	}
	v, err := h.InstanceService.SetPinned(ctx, instanceID, pinned)
	if h.afterRead != nil {
		h.afterRead()
	}
	return v, err
}

func TestEnvironmentIDGateRecheckAcrossABARollout(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, nil)
	w := setupWorld(t, c)
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	owner := userIDOf(t, c, w.memberA)
	adminID := userIDOf(t, c, w.adminA)
	instID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: instID, InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE id = $1`, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := audit.NewRecorder(clock.Real{})
	rollout := func(target string) {
		t.Helper()
		if _, err := service.SetEnvironmentIDRollout(ctx, db, rec, target, "cli:test@aba"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { rollout(domain.EnvironmentIDRolloutPending) })

	markApplied := func() {
		t.Helper()
		rollout(domain.EnvironmentIDRolloutComplete)
		var runID string
		if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
			if err != nil {
				return err
			}
			runID = inst.EnvironmentIDRunOpID.String
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if status, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, runID, envid.ForInstance(instID)); err != nil || !written || status != "applied" {
			t.Fatalf("markApplied: status=%s written=%v err=%v", status, written, err)
		}
	}

	memberCtx := auth.WithIdentity(tenant.With(ctx, tenant.Scope{
		TenantID: w.tenantA, Slug: w.slugA, Status: "active", Role: "member",
	}), auth.Identity{UserID: owner})
	adminCtx := auth.WithIdentity(tenant.With(ctx, tenant.Scope{
		TenantID: w.tenantA, Slug: w.slugA, Status: "active", Role: "tenant_admin",
	}), auth.Identity{UserID: adminID})
	baseSvc := service.NewInstanceService(db, rec, clock.Real{}, nil, service.ConnectOptions{})

	// 1) ABA 窗口：GetInstance 先读到 complete，期间切回 pending 后读取实例行，再于第二次 complete 提交后复核。
	// 两次闸门取值同为 complete 但 environment_id_resync_seq 不同，必须收口为 confirming/true。
	markApplied()
	hooked := &hookedGateInstanceService{
		InstanceService: baseSvc,
		beforeRead:      func() { rollout(domain.EnvironmentIDRolloutPending) },
		afterRead:       func() { rollout(domain.EnvironmentIDRolloutComplete) },
	}
	api := &handler.API{Instances: hooked}
	gotResp, err := api.GetInstance(memberCtx, gen.GetInstanceRequestObject{Instance: instID})
	if err != nil {
		t.Fatal(err)
	}
	got := gotResp.(gen.GetInstance200JSONResponse)
	if got.EnvironmentIdStatus == nil || *got.EnvironmentIdStatus != gen.InstanceEnvironmentIdStatusConfirming || got.EnvironmentIdPending == nil || !*got.EnvironmentIdPending {
		t.Fatalf("ABA GetInstance leaked applied: status=%v pending=%v rev=%v", got.EnvironmentIdStatus, got.EnvironmentIdPending, got.Revision)
	}

	// 2) ListInstances 跨 complete → pending 切换时同样收口为 confirming/true。
	markApplied()
	hooked = &hookedGateInstanceService{
		InstanceService: baseSvc,
		beforeRead:      func() { rollout(domain.EnvironmentIDRolloutPending) },
	}
	api = &handler.API{Instances: hooked}
	listResp, err := api.ListInstances(memberCtx, gen.ListInstancesRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	listed := listResp.(gen.ListInstances200JSONResponse)
	var found *gen.Instance
	for i := range listed.Items {
		if listed.Items[i].Id == instID {
			found = &listed.Items[i]
			break
		}
	}
	if found == nil || found.EnvironmentIdStatus == nil || *found.EnvironmentIdStatus != gen.InstanceEnvironmentIdStatusConfirming || found.EnvironmentIdPending == nil || !*found.EnvironmentIdPending {
		t.Fatalf("rollback ListInstances leaked applied: %+v", found)
	}

	// 3) PinInstance 复核遇数据库错误时按 pending 收口（fail-closed）；无切换且复核正常时返回 applied/false。
	markApplied()
	hooked = &hookedGateInstanceService{InstanceService: baseSvc, failSecond: true}
	api = &handler.API{Instances: hooked}
	pinErrResp, err := api.PinInstance(adminCtx, gen.PinInstanceRequestObject{Instance: instID})
	if err != nil {
		t.Fatal(err)
	}
	pinErr := pinErrResp.(gen.PinInstance200JSONResponse)
	if pinErr.EnvironmentIdStatus == nil || *pinErr.EnvironmentIdStatus != gen.InstanceEnvironmentIdStatusConfirming || pinErr.EnvironmentIdPending == nil || !*pinErr.EnvironmentIdPending {
		t.Fatalf("recheck-error PinInstance did not fail closed: status=%v pending=%v", pinErr.EnvironmentIdStatus, pinErr.EnvironmentIdPending)
	}

	hooked = &hookedGateInstanceService{InstanceService: baseSvc}
	api = &handler.API{Instances: hooked}
	steadyResp, err := api.GetInstance(memberCtx, gen.GetInstanceRequestObject{Instance: instID})
	if err != nil {
		t.Fatal(err)
	}
	steady := steadyResp.(gen.GetInstance200JSONResponse)
	if steady.EnvironmentIdStatus == nil || *steady.EnvironmentIdStatus != gen.InstanceEnvironmentIdStatusApplied || steady.EnvironmentIdPending == nil || *steady.EnvironmentIdPending {
		t.Fatalf("steady GetInstance should return applied/false: status=%v pending=%v", steady.EnvironmentIdStatus, steady.EnvironmentIdPending)
	}
}

type hookedHistoryDBTX struct {
	pgx.Tx
	beforeEventsPage func()
}

func (h *hookedHistoryDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if h.beforeEventsPage != nil && strings.Contains(sql, "FROM instance_events") {
		fn := h.beforeEventsPage
		h.beforeEventsPage = nil
		fn()
	}
	return h.Tx.Query(ctx, sql, args...)
}

type hookedHistoryStore struct {
	*store.Store
	beforeEventsPage func()
}

func (h *hookedHistoryStore) WithScope(ctx context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	return h.WithScopeTx(ctx, sc, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return fn(sqlc.New(&hookedHistoryDBTX{Tx: tx, beforeEventsPage: h.beforeEventsPage}))
	})
}

// hookedOpenDBTX 在 EventService.Open 执行 MaxTenantEventSeq 前瞬间执行回调，验证 REPEATABLE READ 快照一致性。
type hookedOpenDBTX struct {
	pgx.Tx
	beforeMaxSeq func()
	fired        bool
}

func (h *hookedOpenDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if !h.fired && h.beforeMaxSeq != nil && strings.Contains(sql, "MaxTenantEventSeq") {
		h.fired = true
		h.beforeMaxSeq()
	}
	return h.Tx.QueryRow(ctx, sql, args...)
}

type hookedOpenStore struct {
	*store.Store
	beforeMaxSeq func()
}

func (h *hookedOpenStore) WithScope(ctx context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	return h.WithScopeTx(ctx, sc, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return fn(sqlc.New(&hookedOpenDBTX{Tx: tx, beforeMaxSeq: h.beforeMaxSeq}))
	})
}

func TestInstanceHistorySanitizesAcrossRolloutSwitch(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, nil)
	w := setupWorld(t, c)
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	owner := userIDOf(t, c, w.memberA)
	instID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: instID, InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE id = $1`, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rec := audit.NewRecorder(clock.Real{})
	rollout := func(target string) {
		t.Helper()
		if _, err := service.SetEnvironmentIDRollout(ctx, db, rec, target, "cli:test@history-aba"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { rollout(domain.EnvironmentIDRolloutPending) })

	markApplied := func() {
		t.Helper()
		rollout(domain.EnvironmentIDRolloutComplete)
		var runID string
		if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instID})
			if err != nil {
				return err
			}
			runID = inst.EnvironmentIDRunOpID.String
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if status, written, err := lifecycle.RecordEnvironmentObservation(ctx, db, w.tenantA, instID, runID, envid.ForInstance(instID)); err != nil || !written || status != "applied" {
			t.Fatalf("markApplied: status=%s written=%v err=%v", status, written, err)
		}
	}

	appliedSeqs := func(page *service.InstanceEventPage) []int64 {
		var out []int64
		for _, item := range page.Items {
			if item.Data["environment_id_status"] == "applied" || item.Data["environment_id_pending"] == false {
				out = append(out, item.Seq)
			}
		}
		return out
	}

	memberCtx := auth.WithIdentity(tenant.With(ctx, tenant.Scope{
		TenantID: w.tenantA, Slug: w.slugA, Status: "active", Role: "member",
	}), auth.Identity{UserID: owner})

	// 1) 第一轮 complete 并写入 applied 事件。
	markApplied()
	baseSvc := service.NewInstanceService(db, rec, clock.Real{}, nil, service.ConnectOptions{})
	beforePage, err := baseSvc.ListEvents(memberCtx, instID, []string{"instance.updated"}, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	beforeApplied := appliedSeqs(beforePage)
	if len(beforeApplied) != 1 {
		t.Fatalf("before applied seqs = %v, want 1", beforeApplied)
	}

	// 2) 在 ListInstanceEventsPage 执行前瞬间完成 complete → pending → complete 并写入新一轮 applied：
	//    本次横跨切换的历史查询只能保留新一轮 seq，旧一轮 seq 必须收口为 confirming/true。
	hs := &hookedHistoryStore{
		Store: db,
		beforeEventsPage: func() {
			rollout(domain.EnvironmentIDRolloutPending)
			markApplied()
		},
	}
	hookedSvc := service.NewInstanceService(hs, rec, clock.Real{}, nil, service.ConnectOptions{})
	crossingPage, err := hookedSvc.ListEvents(memberCtx, instID, []string{"instance.updated"}, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	crossingApplied := appliedSeqs(crossingPage)

	steadyPage, err := baseSvc.ListEvents(memberCtx, instID, []string{"instance.updated"}, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	steadyApplied := appliedSeqs(steadyPage)
	if len(steadyApplied) != 1 || steadyApplied[0] <= beforeApplied[0] {
		t.Fatalf("steadyAfter applied seqs = %v, before = %v", steadyApplied, beforeApplied)
	}
	if len(crossingApplied) != 1 || crossingApplied[0] != steadyApplied[0] {
		t.Fatalf("crossing ListEvents leaked pre-rollout applied event: before=%v crossing=%v steadyAfter=%v", beforeApplied, crossingApplied, steadyApplied)
	}
}

func TestSSEResyncPreservesSameProjectWarningsAndPostRolloutWarnings(t *testing.T) {
	ctx := context.Background()
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	owner := userIDOf(t, c, w.memberA)
	adminID := userIDOf(t, c, w.adminA)
	expect(t, c.do(http.MethodPost, "/projects/"+w.p1+"/members", map[string]any{"user_id": adminID, "role": "project_member"}, bearer(w.adminA), tenantHeader(w.slugA)), http.StatusCreated, "")

	instA := ids.New(ids.Instance)
	instB := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		for _, id := range []string{instA, instB} {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: id, InstanceClass: "standard-2c4g",
				CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
				RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'stopped' WHERE id = $1`, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	emitWarning := func(instID, code string) int64 {
		t.Helper()
		var seq int64
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT og_emit_instance_event($1::text, $2::text, $3::text, $4::text, NULL, 'instance.warning', jsonb_build_object('instance_id', $3::text, 'code', $5::text))`,
				w.tenantA, w.p1, instID, owner, code); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT max(seq) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&seq)
		}); err != nil {
			t.Fatal(err)
		}
		return seq
	}

	rec := audit.NewRecorder(clock.Real{})
	rollout := func(target string) {
		t.Helper()
		if _, err := service.SetEnvironmentIDRollout(ctx, db, rec, target, "cli:test@r35"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { rollout(domain.EnvironmentIDRolloutPending) })

	srv := httptest.NewServer(c.h)
	t.Cleanup(srv.Close)

	// 1) 转移同项目实例 A 后，旧所有者续传重连必须先收到 resync，并保留同项目自有实例 B 的未读 warning（不能因按 project_id 剪裁而丢弃）。
	var beforeTransferSeq int64
	if err := platformRow(`SELECT coalesce(max(seq), 0) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&beforeTransferSeq); err != nil {
		t.Fatal(err)
	}
	warnB1 := emitWarning(instB, "warn_b_before_transfer")
	expect(t, c.do(http.MethodPost, "/instances/"+instA+":transfer", map[string]any{"owner_id": adminID}, bearer(w.adminA), tenantHeader(w.slugA)), http.StatusOK, "")

	reconnTransfer, code := openStream(t, srv, w.memberA, w.slugA, "?scope=mine", strconv.FormatInt(beforeTransferSeq, 10))
	if code != http.StatusOK {
		t.Fatalf("reconnect after transfer status = %d", code)
	}
	ev1 := nextEvent(t, reconnTransfer, 3*time.Second, func(sseEvent) bool { return true })
	if ev1.typ != "resync" {
		t.Fatalf("first event after transfer reconnect = %+v, want resync", ev1)
	}
	ev2 := nextEvent(t, reconnTransfer, 3*time.Second, func(sseEvent) bool { return true })
	if ev2.typ != "instance.warning" || ev2.id != strconv.FormatInt(warnB1, 10) || ev2.data["code"] != "warn_b_before_transfer" {
		t.Fatalf("second event after transfer reconnect = %+v, want sibling warning seq=%d", ev2, warnB1)
	}

	// 2) 断线期间跨越 environment_id_rollout 切换并提交新 warning：续传重连必须先收到 resync，随后仍补发切换后提交的 warning。
	beforeRolloutSeq := warnB1
	rollout(domain.EnvironmentIDRolloutComplete)
	warnAfterRollout := emitWarning(instB, "warn_b_after_rollout")

	reconnRollout, code := openStream(t, srv, w.memberA, w.slugA, "?scope=mine", strconv.FormatInt(beforeRolloutSeq, 10))
	if code != http.StatusOK {
		t.Fatalf("reconnect after rollout status = %d", code)
	}
	r1 := nextEvent(t, reconnRollout, 3*time.Second, func(sseEvent) bool { return true })
	if r1.typ != "resync" {
		t.Fatalf("first event after rollout reconnect = %+v, want resync", r1)
	}
	r2 := nextEvent(t, reconnRollout, 3*time.Second, func(sseEvent) bool { return true })
	if r2.typ != "instance.warning" || r2.id != strconv.FormatInt(warnAfterRollout, 10) || r2.data["code"] != "warn_b_after_rollout" {
		t.Fatalf("second event after rollout reconnect = %+v, want post-rollout warning seq=%d", r2, warnAfterRollout)
	}
	warnLive := emitWarning(instB, "warn_b_live")
	r3 := nextEvent(t, reconnRollout, 3*time.Second, func(sseEvent) bool { return true })
	if r3.typ != "instance.warning" || r3.id != strconv.FormatInt(warnLive, 10) || r3.data["code"] != "warn_b_live" {
		t.Fatalf("third event after rollout reconnect = %+v, want live warning seq=%d", r3, warnLive)
	}

	// 3) 其他所有者在闸门切换后写入超过 maxBacklog (1000) 条事件时，不应挤占当前成员唯一可见的持久化 warning。
	beforeFloodSeq := warnLive
	rollout(domain.EnvironmentIDRolloutPending)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO instance_events (tenant_id, project_id, instance_id, owner_id, type, data)
		      SELECT $1::text, $2::text, $3::text, $4::text, 'instance.updated', jsonb_build_object('id', $3::text, 'state', 'stopped')
		      FROM generate_series(1, 1005)`, w.tenantA, w.p1, instA, adminID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	warnAfterFlood := emitWarning(instB, "warn_b_after_other_owner_flood")
	reconnFlood, code := openStream(t, srv, w.memberA, w.slugA, "?scope=mine", strconv.FormatInt(beforeFloodSeq, 10))
	if code != http.StatusOK {
		t.Fatalf("reconnect after other-owner flood status = %d", code)
	}
	f1 := nextEvent(t, reconnFlood, 3*time.Second, func(sseEvent) bool { return true })
	if f1.typ != "resync" {
		t.Fatalf("first event after flood reconnect = %+v, want resync", f1)
	}
	f2 := nextEvent(t, reconnFlood, 3*time.Second, func(sseEvent) bool { return true })
	if f2.typ != "instance.warning" || f2.id != strconv.FormatInt(warnAfterFlood, 10) || f2.data["code"] != "warn_b_after_other_owner_flood" {
		t.Fatalf("second event after flood reconnect = %+v, want visible warning seq=%d", f2, warnAfterFlood)
	}

	// 4) 切换前的 model_restart_required 在实例经历 restarting → running 并切换闸门后重连，服务端不得只回放孤立的旧告警；
	//    先发 resync（客户端据此重载完整历史恢复运行边界），随后只推送切换后的新事件。
	beforeRestartSeq := warnAfterFlood
	_ = emitWarning(instB, "model_restart_required")
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT og_emit_instance_event($1::text, $2::text, $3::text, $4::text, NULL, 'instance.updated', jsonb_build_object('id', $3::text, 'state', 'restarting'))`,
			w.tenantA, w.p1, instB, owner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `SELECT og_emit_instance_event($1::text, $2::text, $3::text, $4::text, NULL, 'instance.updated', jsonb_build_object('id', $3::text, 'state', 'running'))`,
			w.tenantA, w.p1, instB, owner)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rollout(domain.EnvironmentIDRolloutComplete)
	reconnRestart, code := openStream(t, srv, w.memberA, w.slugA, "?scope=mine", strconv.FormatInt(beforeRestartSeq, 10))
	if code != http.StatusOK {
		t.Fatalf("reconnect after restart + rollout status = %d", code)
	}
	rs1 := nextEvent(t, reconnRestart, 3*time.Second, func(sseEvent) bool { return true })
	if rs1.typ != "resync" {
		t.Fatalf("first event after restart+rollout reconnect = %+v, want resync", rs1)
	}
	warnPostRestart := emitWarning(instB, "warn_b_after_restart_rollout")
	rs2 := nextEvent(t, reconnRestart, 3*time.Second, func(sseEvent) bool { return true })
	if rs2.typ != "instance.warning" || rs2.id != strconv.FormatInt(warnPostRestart, 10) || rs2.data["code"] != "warn_b_after_restart_rollout" {
		t.Fatalf("second event after restart+rollout reconnect = %+v, want post-rollout warning seq=%d (must not replay stale pre-switch model_restart_required)", rs2, warnPostRestart)
	}

	// 5) 先 Open（装入 model_restart_required → restarting → running 积压）、再在首次 Next 前切换发布闸门：
	//    首次 Next 返回 resync 且清空切换前的旧告警，绝不孤立回放已被重启清掉的 model_restart_required。
	beforeMidOpenSeq := warnPostRestart
	_ = emitWarning(instB, "model_restart_required")
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT og_emit_instance_event($1::text, $2::text, $3::text, $4::text, NULL, 'instance.updated', jsonb_build_object('id', $3::text, 'state', 'restarting'))`,
			w.tenantA, w.p1, instB, owner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `SELECT og_emit_instance_event($1::text, $2::text, $3::text, $4::text, NULL, 'instance.updated', jsonb_build_object('id', $3::text, 'state', 'running'))`,
			w.tenantA, w.p1, instB, owner)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	openCtx := auth.WithIdentity(tenant.With(ctx, tenant.Scope{
		TenantID: w.tenantA, Slug: w.slugA, Status: "active", Role: "member",
	}), auth.Identity{UserID: owner})
	streamCtx, cancelStream := context.WithCancel(openCtx)
	defer cancelStream()
	eventSvc := service.NewEventService(db, idleEventBus{}, slog.New(slog.DiscardHandler))
	midStream, err := eventSvc.Open(streamCtx, "mine", strconv.FormatInt(beforeMidOpenSeq, 10))
	if err != nil {
		t.Fatalf("Events.Open before mid-rollout switch: %v", err)
	}
	rollout(domain.EnvironmentIDRolloutPending)
	m1, ok := midStream.Next(streamCtx, nil, nil)
	if !ok || m1.Type != service.EventResync {
		t.Fatalf("mid-rollout first Next = ok:%v ev:%+v, want resync", ok, m1)
	}
	// 第二次 Next 若还有残留积压会立即返回旧告警；传入短超时 ctx 确认队列已空且不输出孤立告警。
	pollCtx, cancelPoll := context.WithTimeout(streamCtx, 80*time.Millisecond)
	defer cancelPoll()
	if m2, ok := midStream.Next(pollCtx, nil, nil); ok {
		t.Fatalf("mid-rollout second Next unexpectedly leaked stale queued event: %+v", m2)
	}

	// 6) Open 订阅 LISTEN 之后、查库回放之前，若发生发布闸门切换并紧接着提交一条切换后的 warning，
	//    随后消费缓冲在 st.live 中的 environment.resync 时不得把已入队的切换后 warning 清空，客户端必须仍能收到该 warning。
	var beforeOpenWindowSeq int64
	if err := platformRow(`SELECT coalesce(max(seq), 0) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&beforeOpenWindowSeq); err != nil {
		t.Fatal(err)
	}
	pgBus := pubsub.NewPostgres(db.Pool(), slog.New(slog.DiscardHandler))
	t.Cleanup(pgBus.Close)

	var warnDuringOpen int64
	openWindowBus := hookedSubscribeBus{
		base: pgBus,
		afterSubscribe: func(ch <-chan []byte) {
			rollout(domain.EnvironmentIDRolloutComplete)
			warnDuringOpen = emitWarning(instB, "warn_b_committed_during_open")
			deadline := time.Now().Add(3 * time.Second)
			for len(ch) < 2 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if len(ch) < 2 {
				t.Errorf("expected both environment.resync and warning notifications in live channel before Open DB query, got %d", len(ch))
			}
		},
	}
	openWindowCtx, cancelOpenWindow := context.WithCancel(openCtx)
	defer cancelOpenWindow()
	openWindowStream, err := service.NewEventService(db, openWindowBus, slog.New(slog.DiscardHandler)).Open(
		openWindowCtx, "mine", strconv.FormatInt(beforeOpenWindowSeq, 10),
	)
	if err != nil {
		t.Fatalf("Events.Open across subscribe-to-query rollout window: %v", err)
	}
	readCtx, cancelRead := context.WithTimeout(openWindowCtx, 3*time.Second)
	defer cancelRead()
	resyncCount := 0
	for {
		ev, ok := openWindowStream.Next(readCtx, nil, nil)
		if !ok {
			t.Fatalf("stream ended/timed out before delivering post-rollout warning seq=%d committed during Open (resyncCount=%d)", warnDuringOpen, resyncCount)
		}
		if ev.Type == service.EventResync {
			resyncCount++
			continue
		}
		if resyncCount != 1 {
			t.Fatalf("expected exactly 1 resync before post-rollout warning seq=%d, got %d", warnDuringOpen, resyncCount)
		}
		var payload map[string]any
		if err := json.Unmarshal(ev.Data, &payload); err != nil {
			t.Fatalf("unmarshal post-rollout warning data: %v", err)
		}
		if ev.Type != "instance.warning" || ev.Seq != warnDuringOpen || payload["code"] != "warn_b_committed_during_open" {
			t.Fatalf("post-rollout event = %+v payload=%v, want instance.warning seq=%d code=warn_b_committed_during_open", ev, payload, warnDuringOpen)
		}
		break
	}

	// 7) 事务与发布闸门切换并发时的全链路保障：
	//    7a) 警告事务（EmitInstanceWarning）因 og_emit_event 持 FOR NO KEY UPDATE 与 SetEnvironmentIDRollout 互斥，
	//        发布切换等待警告事务提交后再推进水位，因此警告严格排在水位之前并在切换后立即对历史接口可见；
	//    7b) 实例创建与操作阶段更新事务可在切换前分配较小 seq 并在切换后提交，EventStream 不把 st.last 抬升到 resyncSeq，
	//        因此这两类晚提交事件的实时通知照常送达而不被吞掉。
	waitBlockedBy := func(ctx context.Context, holderPID int32) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			var waiting bool
			if err := db.Pool().QueryRow(ctx,
				`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted AND $1::int = ANY(pg_blocking_pids(pid)))`, holderPID).Scan(&waiting); err == nil && waiting {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("expected another backend to be blocked by holder pid=%d in pg_locks", holderPID)
	}

	{
		warnCtx, cancelWarn := context.WithTimeout(ctx, 10*time.Second)
		defer cancelWarn()
		type warnHold struct {
			seq int64
			pid int32
		}
		warnReady := make(chan warnHold, 1)
		releaseWarn := make(chan struct{})
		var warnReleased bool
		doReleaseWarn := func() {
			if !warnReleased {
				warnReleased = true
				close(releaseWarn)
			}
		}
		defer doReleaseWarn()
		warnErrCh := make(chan error, 1)
		go func() {
			warnErrCh <- db.WithScopeTx(warnCtx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
				instRow, err := q.GetInstance(warnCtx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instB})
				if err != nil {
					return err
				}
				if err := lifecycle.EmitInstanceWarning(warnCtx, q, instRow, map[string]any{"code": "warn_b_serialized_with_rollout"}); err != nil {
					return err
				}
				var h warnHold
				if err := tx.QueryRow(warnCtx, `SELECT max(seq), pg_backend_pid() FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&h.seq, &h.pid); err != nil {
					return err
				}
				warnReady <- h
				select {
				case <-releaseWarn:
					return nil
				case <-warnCtx.Done():
					return warnCtx.Err()
				}
			})
		}()

		var held warnHold
		select {
		case held = <-warnReady:
		case err := <-warnErrCh:
			t.Fatalf("warning-before-rollout: prepare failed: %v", err)
		case <-warnCtx.Done():
			t.Fatalf("warning-before-rollout: timed out waiting for warning tx")
		}
		warnFenceSeq := held.seq

		rolloutErrCh := make(chan error, 1)
		go func() {
			_, err := service.SetEnvironmentIDRollout(warnCtx, db, rec, domain.EnvironmentIDRolloutPending, "cli:test@r41-warn-fence")
			rolloutErrCh <- err
		}()
		// 观测 SetEnvironmentIDRollout 在 pg_locks 中被警告事务（FOR NO KEY UPDATE）阻塞。
		waitBlockedBy(warnCtx, held.pid)
		doReleaseWarn()
		for i, ch := range []chan error{warnErrCh, rolloutErrCh} {
			select {
			case err := <-ch:
				if err != nil {
					t.Fatalf("warning-before-rollout tx %d failed: %v", i+1, err)
				}
			case <-warnCtx.Done():
				t.Fatalf("warning-before-rollout timed out waiting for tx %d", i+1)
			}
		}
		var fenceWatermark int64
		if err := platformRow(`SELECT environment_id_resync_seq FROM platform_settings WHERE id = 'default'`).Scan(&fenceWatermark); err != nil {
			t.Fatal(err)
		}
		if warnFenceSeq >= fenceWatermark {
			t.Fatalf("warning seq=%d committed first must be < rollout watermark=%d", warnFenceSeq, fenceWatermark)
		}
		var visibleCount int
		if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
			rows, err := q.ListInstanceEventsPage(ctx, sqlc.ListInstanceEventsPageParams{
				TenantID: w.tenantA, InstanceID: instB, Types: []string{"instance.warning"}, PageLimit: 20,
			})
			if err != nil {
				return err
			}
			for _, r := range rows {
				if r.Seq == warnFenceSeq {
					visibleCount++
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if visibleCount != 1 {
			t.Fatalf("warning seq=%d must be visible in history immediately after rollout watermark=%d", warnFenceSeq, fenceWatermark)
		}
	}

	runCommitAfterRolloutCase := func(name string, targetRollout string, wantType string, prepare func(ctx context.Context, q *sqlc.Queries, tx pgx.Tx) (int64, error)) {
		t.Helper()
		liveCtx, cancelLive := context.WithCancel(openCtx)
		defer cancelLive()
		liveStream, err := service.NewEventService(db, pgBus, slog.New(slog.DiscardHandler)).Open(liveCtx, "mine", "")
		if err != nil {
			t.Fatalf("%s: open live stream: %v", name, err)
		}

		ready := make(chan int64, 1)
		release := make(chan struct{})
		errCh := make(chan error, 1)
		var releaseOnce bool
		releaseTx := func() {
			if !releaseOnce {
				releaseOnce = true
				close(release)
			}
		}
		defer releaseTx()

		go func() {
			errCh <- db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
				seq, err := prepare(ctx, q, tx)
				if err != nil {
					return err
				}
				ready <- seq
				select {
				case <-release:
					return nil
				case <-time.After(10 * time.Second):
					return errors.New("timed out waiting to commit prepared transaction")
				}
			})
		}()

		var reservedSeq int64
		select {
		case reservedSeq = <-ready:
		case err := <-errCh:
			t.Fatalf("%s: prepare tx failed early: %v", name, err)
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: timed out waiting for prepared tx", name)
		}

		rollout(targetRollout)
		var watermark int64
		if err := platformRow(`SELECT environment_id_resync_seq FROM platform_settings WHERE id = 'default'`).Scan(&watermark); err != nil {
			t.Fatal(err)
		}
		if reservedSeq >= watermark {
			t.Fatalf("%s: reservedSeq=%d must be < watermark=%d", name, reservedSeq, watermark)
		}

		resyncReadCtx, cancelResyncRead := context.WithTimeout(liveCtx, 3*time.Second)
		evResync, ok := liveStream.Next(resyncReadCtx, nil, nil)
		cancelResyncRead()
		if !ok || evResync.Type != service.EventResync {
			t.Fatalf("%s: expected resync after rollout, got ok=%v ev=%+v", name, ok, evResync)
		}

		releaseTx()
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("%s: prepared tx commit failed: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: timed out waiting for prepared tx commit", name)
		}

		evReadCtx, cancelEvRead := context.WithTimeout(liveCtx, 3*time.Second)
		evGot, ok := liveStream.Next(evReadCtx, nil, nil)
		cancelEvRead()
		if !ok || evGot.Type != wantType || evGot.Seq != reservedSeq {
			t.Fatalf("%s: post-rollout commit event = ok:%v ev:%+v, want type=%s seq=%d (watermark=%d)",
				name, ok, evGot, wantType, reservedSeq, watermark)
		}
	}

	runCommitAfterRolloutCase("create-instance-after-rollout", domain.EnvironmentIDRolloutComplete, "instance.updated", func(ctx context.Context, q *sqlc.Queries, tx pgx.Tx) (int64, error) {
		newID := ids.New(ids.Instance)
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: newID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: newID, InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return 0, err
		}
		var seq int64
		return seq, tx.QueryRow(ctx, `SELECT max(seq) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&seq)
	})

	var opID string
	var opCreateSeq int64
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		opID = ids.New(ids.Operation)
		if _, err := q.CreateOperation(ctx, sqlc.CreateOperationParams{
			ID: opID, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: instB,
			Type: "start", Status: "running", Phase: "schedule", ActorType: "system",
		}); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT max(seq) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&opCreateSeq)
	}); err != nil {
		t.Fatal(err)
	}
	// 用 opCreateSeq 打开流（经 lastEventID 跳过刚提交的 CreateOperation 通知），消除异步 pgBus 竞争。
	{
		liveCtx, cancelLive := context.WithCancel(openCtx)
		defer cancelLive()
		liveStream, err := service.NewEventService(db, pgBus, slog.New(slog.DiscardHandler)).Open(liveCtx, "mine", strconv.FormatInt(opCreateSeq, 10))
		if err != nil {
			t.Fatalf("operation-phase-after-rollout: open live stream: %v", err)
		}

		ready := make(chan int64, 1)
		release := make(chan struct{})
		errCh := make(chan error, 1)
		var releaseOnce bool
		releaseTx := func() {
			if !releaseOnce {
				releaseOnce = true
				close(release)
			}
		}
		defer releaseTx()

		go func() {
			errCh <- db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE operations SET phase = 'ensure' WHERE tenant_id = $1 AND id = $2`, w.tenantA, opID); err != nil {
					return err
				}
				var seq int64
				if err := tx.QueryRow(ctx, `SELECT max(seq) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&seq); err != nil {
					return err
				}
				ready <- seq
				select {
				case <-release:
					return nil
				case <-time.After(10 * time.Second):
					return errors.New("timed out waiting to commit prepared transaction")
				}
			})
		}()

		var reservedSeq int64
		select {
		case reservedSeq = <-ready:
		case err := <-errCh:
			t.Fatalf("operation-phase-after-rollout: prepare tx failed early: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatalf("operation-phase-after-rollout: timed out waiting for prepared tx")
		}

		rollout(domain.EnvironmentIDRolloutPending)
		var watermark int64
		if err := platformRow(`SELECT environment_id_resync_seq FROM platform_settings WHERE id = 'default'`).Scan(&watermark); err != nil {
			t.Fatal(err)
		}
		if reservedSeq >= watermark {
			t.Fatalf("operation-phase-after-rollout: reservedSeq=%d must be < watermark=%d", reservedSeq, watermark)
		}

		resyncReadCtx, cancelResyncRead := context.WithTimeout(liveCtx, 3*time.Second)
		evResync, ok := liveStream.Next(resyncReadCtx, nil, nil)
		cancelResyncRead()
		if !ok || evResync.Type != service.EventResync {
			t.Fatalf("operation-phase-after-rollout: expected resync after rollout, got ok=%v ev=%+v", ok, evResync)
		}

		releaseTx()
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("operation-phase-after-rollout: prepared tx commit failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("operation-phase-after-rollout: timed out waiting for prepared tx commit")
		}

		evReadCtx, cancelEvRead := context.WithTimeout(liveCtx, 3*time.Second)
		evGot, ok := liveStream.Next(evReadCtx, nil, nil)
		cancelEvRead()
		if !ok || evGot.Type != "operation.updated" || evGot.Seq != reservedSeq {
			t.Fatalf("operation-phase-after-rollout: post-rollout commit event = ok:%v ev:%+v, want type=operation.updated seq=%d (watermark=%d)",
				ok, evGot, reservedSeq, watermark)
		}
	}

	// 8) 并发锁序测试（带显式屏障与有界超时，并观测 pg_locks + pg_blocking_pids 确认真实竞争）：
	//    8a) 模拟 N-1 副本先调用 EmitInstanceWarning 再调用 SetInstanceEgressWarning，与并发实例重命名竞争，不得死锁（SQLSTATE 40P01）；
	//    8b) 并发 warnEgress 与另一个 EmitInstanceWarning 竞争同一实例，不得死锁。

	runConcurrentNoDeadlock := func(name string, first func(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, ready func()) error, second func(ctx context.Context, q *sqlc.Queries, tx pgx.Tx) error) {
		t.Helper()
		lockCtx, cancelLock := context.WithTimeout(ctx, 10*time.Second)
		defer cancelLock()

		firstReady := make(chan int32, 1)
		releaseFirst := make(chan struct{})
		var released bool
		doRelease := func() {
			if !released {
				released = true
				close(releaseFirst)
			}
		}
		defer doRelease()

		firstErrCh := make(chan error, 1)
		secondErrCh := make(chan error, 1)

		go func() {
			firstErrCh <- db.WithScopeTx(lockCtx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
				var pid int32
				if err := tx.QueryRow(lockCtx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					return err
				}
				return first(lockCtx, q, tx, func() {
					firstReady <- pid
					select {
					case <-releaseFirst:
					case <-lockCtx.Done():
					}
				})
			})
		}()

		var holderPID int32
		select {
		case holderPID = <-firstReady:
		case err := <-firstErrCh:
			t.Fatalf("%s: first tx failed before barrier: %v", name, err)
		case <-lockCtx.Done():
			t.Fatalf("%s: timed out waiting for first tx barrier", name)
		}

		go func() {
			secondErrCh <- db.WithScopeTx(lockCtx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
				return second(lockCtx, q, tx)
			})
		}()

		waitBlockedBy(lockCtx, holderPID)
		doRelease()

		for i, ch := range []chan error{firstErrCh, secondErrCh} {
			select {
			case err := <-ch:
				if err != nil {
					t.Fatalf("%s: tx %d must not deadlock or fail: %v", name, i+1, err)
				}
			case <-lockCtx.Done():
				t.Fatalf("%s: timed out waiting for tx %d", name, i+1)
			}
		}
	}

	runConcurrentNoDeadlock("n-minus-1-egress-vs-rename",
		func(ctx context.Context, q *sqlc.Queries, _ pgx.Tx, waitBarrier func()) error {
			instRow, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instB})
			if err != nil {
				return err
			}
			// N-1 副本顺序：先 EmitInstanceWarning，阻塞等待并发 RenameInstance 进入锁等待后再 SetInstanceEgressWarning。
			if err := lifecycle.EmitInstanceWarning(ctx, q, instRow, map[string]any{"code": "egress_policy_fallback"}); err != nil {
				return err
			}
			waitBarrier()
			return q.SetInstanceEgressWarning(ctx, sqlc.SetInstanceEgressWarningParams{
				TenantID: w.tenantA, ID: instB, EgressWarning: []byte(`{"code":"egress_policy_fallback"}`),
			})
		},
		func(ctx context.Context, _ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET name = name || '-r' WHERE tenant_id = $1 AND id = $2`, w.tenantA, instB)
			return err
		},
	)

	runConcurrentNoDeadlock("warn-egress-vs-agent-package-warning",
		func(ctx context.Context, q *sqlc.Queries, _ pgx.Tx, waitBarrier func()) error {
			instRow, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: w.tenantA, ID: instB})
			if err != nil {
				return err
			}
			if err := q.SetInstanceEgressWarning(ctx, sqlc.SetInstanceEgressWarningParams{
				TenantID: w.tenantA, ID: instB, EgressWarning: []byte(`{"code":"egress_policy_fallback"}`),
			}); err != nil {
				return err
			}
			waitBarrier()
			return lifecycle.EmitInstanceWarning(ctx, q, instRow, map[string]any{"code": "egress_policy_fallback"})
		},
		func(ctx context.Context, q *sqlc.Queries, _ pgx.Tx) error {
			instRow, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instB})
			if err != nil {
				return err
			}
			return lifecycle.EmitInstanceWarning(ctx, q, instRow, map[string]any{"code": "agent_package_unavailable"})
		},
	)

	// 8c) EventService.Open 在 ListVisibleInstanceEventsAfter 与 MaxTenantEventSeq 之间新提交一条可见 warning：
	//     REPEATABLE READ 快照保证 MaxTenantEventSeq 不会把回放查询之后才提交的 warning 吞进 st.last，客户端必须仍通过实时流收到该 warning。
	var beforeSnapSeq int64
	if err := platformRow(`SELECT coalesce(max(seq), 0) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&beforeSnapSeq); err != nil {
		t.Fatal(err)
	}
	rollout(domain.EnvironmentIDRolloutComplete)
	var warnBetweenQueries int64
	snapStore := &hookedOpenStore{
		Store: db,
		beforeMaxSeq: func() {
			warnBetweenQueries = emitWarning(instB, "warn_b_between_replay_and_maxseq")
		},
	}
	snapCtx, cancelSnap := context.WithCancel(openCtx)
	defer cancelSnap()
	snapStream, err := service.NewEventService(snapStore, pgBus, slog.New(slog.DiscardHandler)).Open(
		snapCtx, "mine", strconv.FormatInt(beforeSnapSeq, 10),
	)
	if err != nil {
		t.Fatalf("Events.Open across replay-to-maxseq boundary: %v", err)
	}
	if warnBetweenQueries == 0 {
		t.Fatal("expected beforeMaxSeq hook to emit warning between ListVisibleInstanceEventsAfter and MaxTenantEventSeq")
	}
	snapReadCtx, cancelSnapRead := context.WithTimeout(snapCtx, 3*time.Second)
	defer cancelSnapRead()
	s1, ok := snapStream.Next(snapReadCtx, nil, nil)
	if !ok || s1.Type != service.EventResync {
		t.Fatalf("snapshot boundary first event = ok:%v ev:%+v, want resync", ok, s1)
	}
	s2, ok := snapStream.Next(snapReadCtx, nil, nil)
	if !ok || s2.Type != "instance.warning" || s2.Seq != warnBetweenQueries {
		t.Fatalf("snapshot boundary second event = ok:%v ev:%+v, want instance.warning seq=%d", ok, s2, warnBetweenQueries)
	}

	// 9) Open 已针对本轮发布切换发出过 resync，随后在消费缓冲的 environment.resync 前又授予新的项目成员权限：
	//    drainLive 去重本轮发布切换时不得吞掉 recheck 发现的权限变化（filterChanged），必须再发出 resync。
	var beforeGrantWindowSeq int64
	if err := platformRow(`SELECT coalesce(max(seq), 0) FROM instance_events WHERE tenant_id = $1`, w.tenantA).Scan(&beforeGrantWindowSeq); err != nil {
		t.Fatal(err)
	}
	p2Resp := c.do(http.MethodPost, "/projects", map[string]any{"name": "p2-r40", "slug": "p2-r40"}, bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, p2Resp, http.StatusCreated, "")
	p2ID, _ := p2Resp.body["id"].(string)
	grantBus := hookedSubscribeBus{
		base: pgBus,
		afterSubscribe: func(ch <-chan []byte) {
			rollout(domain.EnvironmentIDRolloutPending)
			deadline := time.Now().Add(3 * time.Second)
			for len(ch) < 1 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
		},
	}
	grantCtx, cancelGrant := context.WithCancel(openCtx)
	defer cancelGrant()
	grantStream, err := service.NewEventService(db, grantBus, slog.New(slog.DiscardHandler)).Open(
		grantCtx, "mine", strconv.FormatInt(beforeGrantWindowSeq, 10),
	)
	if err != nil {
		t.Fatalf("Events.Open for grant-during-dedup test: %v", err)
	}
	g1Ctx, cancelG1 := context.WithTimeout(grantCtx, 3*time.Second)
	g1, ok := grantStream.Next(g1Ctx, nil, nil)
	cancelG1()
	if !ok || g1.Type != service.EventResync {
		t.Fatalf("grant test first event = ok:%v ev:%+v, want initial resync", ok, g1)
	}
	// 在消费 st.live 中的 environment.resync 之前向成员授予 p2 成员身份。
	expect(t, c.do(http.MethodPost, "/projects/"+p2ID+"/members", map[string]any{"user_id": owner, "role": "project_member"}, bearer(w.adminA), tenantHeader(w.slugA)), http.StatusCreated, "")
	grantReadCtx, cancelGrantRead := context.WithTimeout(grantCtx, 3*time.Second)
	g2, ok := grantStream.Next(grantReadCtx, nil, nil)
	cancelGrantRead()
	if !ok || g2.Type != service.EventResync {
		t.Fatalf("grant test second event = ok:%v ev:%+v, want resync for new project membership (must not be suppressed by rollout dedup)", ok, g2)
	}

	// 10) 使用转移前的旧快照 owner 调用 EmitInstanceWarning 时，og_emit_event 必须按当前实例所有者路由，不得发给旧所有者。
	var staleInstA sqlc.AgentInstance
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		var err error
		staleInstA, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: instA})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// instA 当前所有者已是 adminID；故意传入旧所有者 owner，验证落库 owner_id 为最新所有者 adminID。
	staleInstA.OwnerID = owner
	var routedOwner string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := lifecycle.EmitInstanceWarning(ctx, q, staleInstA, map[string]any{"code": "warn_routed_to_current_owner"}); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT owner_id FROM instance_events WHERE tenant_id = $1 AND instance_id = $2 ORDER BY seq DESC LIMIT 1`,
			w.tenantA, instA).Scan(&routedOwner)
	}); err != nil {
		t.Fatal(err)
	}
	if routedOwner != adminID {
		t.Fatalf("warning routed owner_id = %q, want current owner %q (not stale %q)", routedOwner, adminID, owner)
	}

	// 11) 传入超前于当前数据库序列的 Last-Event-ID（例如恢复旧备份后）：
	//     Open 发出 resync 并把内部续传位置重置为库内最大 seq，随后新提交的 warning 必须能被正常推送而不会被误判为重复丢弃。
	restoreCtx, cancelRestore := context.WithCancel(openCtx)
	defer cancelRestore()
	restoreStream, err := service.NewEventService(db, pgBus, slog.New(slog.DiscardHandler)).Open(restoreCtx, "mine", "1000000")
	if err != nil {
		t.Fatalf("Events.Open with future cursor: %v", err)
	}
	rFirst, ok := restoreStream.Next(restoreCtx, nil, nil)
	if !ok || rFirst.Type != service.EventResync {
		t.Fatalf("future cursor first event = ok:%v ev:%+v, want resync", ok, rFirst)
	}
	warnAfterRestore := emitWarning(instB, "warn_b_after_restore_cursor")
	restoreReadCtx, cancelRestoreRead := context.WithTimeout(restoreCtx, 3*time.Second)
	defer cancelRestoreRead()
	rSecond, ok := restoreStream.Next(restoreReadCtx, nil, nil)
	if !ok || rSecond.Type != "instance.warning" || rSecond.Seq != warnAfterRestore {
		t.Fatalf("future cursor second event = ok:%v ev:%+v, want instance.warning seq=%d", ok, rSecond, warnAfterRestore)
	}
}
