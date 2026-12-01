//go:build integration

// 环境 ID 采用确认与发布闸门（plan-client-instance-environment §6.2）：pending 时接口一律返回 confirming、写回丢弃；
// 发布命令幂等并写审计；运行标识不一致的迟到写回被丢弃。
package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestEnvironmentIDRolloutAndWriteback(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, nil)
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

	// 回到 pending：接口重新一律 pending；重复执行为 noop。审计记下 changed 与 noop。
	if res := rollout(domain.EnvironmentIDRolloutPending); !res.Changed {
		t.Fatalf("pending: %+v", res)
	}
	if res := rollout(domain.EnvironmentIDRolloutPending); res.Changed {
		t.Fatalf("pending again: %+v", res)
	}
	if body := get(); body["environment_id_status"] != "confirming" || body["environment_id_pending"] != true {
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
