//go:build integration

package lifecycle

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestCheckRestartOperationPersistedRequiresInstanceRowLock 直接驱动同步对账路径 checkRestartOperationPersisted，
// 验证必须先获取与原重启事务相同的实例行锁（LockInstance），再查询 operation ID（D-126）：
//  1. 原事务持续持锁且同步对账上下文超时时，必须返回 persisted=false, known=false（绝不把在途 COMMIT 误判为已回滚）；
//  2. 原事务持锁并在对账等待期间 COMMIT 后，必须返回 persisted=true, known=true；
//  3. 原事务持锁并在对账等待期间 ROLLBACK 后，必须返回 persisted=false, known=true。
func TestCheckRestartOperationPersistedRequiresInstanceRowLock(t *testing.T) {
	ctx := context.Background()
	db, logger := startQueueDB(t)
	c := NewController(Options{Logger: logger, Store: db})

	planID := ids.New(ids.Plan)
	tntID := ids.New(ids.Tenant)
	prjID := ids.New(ids.Project)
	usrID := ids.New(ids.User)
	rtvID := ids.New(ids.RuntimeVersion)
	instID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Test Plan')`, planID, "p-"+planID[4:10]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Test Tenant', $3)`, tntID, "t-"+tntID[4:10], planID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'User')`, usrID, "u-"+usrID[4:10]+"@example.com"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, 'proj', 'proj', $3)`, prjID, tntID, usrID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, '1.0.0', 'img@sha256:0000000000000000000000000000000000000000000000000000000000000001', '1.0.0', 'published')`, rtvID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image)
			VALUES ($1, $2, $3, $4, 'inst-lock-test', 'running', 'running', $5, 'standard-2c4g', 2000, 4294967296, 10737418240, 'img@sha256:0000000000000000000000000000000000000000000000000000000000000001')
		`, instID, tntID, prjID, usrID, rtvID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	holdAndFinish := func(opID string, commit bool, hold time.Duration) (lockHeld <-chan struct{}, done <-chan error) {
		held := make(chan struct{})
		fin := make(chan error, 1)
		go func() {
			fin <- db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries, tx pgx.Tx) error {
				if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tntID, ID: instID}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, created_at, finished_at)
					VALUES ($1, $2, $3, $4, 'restart', 'succeeded', 'done', 'system', now(), now())
				`, opID, tntID, prjID, instID); err != nil {
					return err
				}
				close(held)
				time.Sleep(hold)
				if !commit {
					return errors.New("intentional rollback")
				}
				return nil
			})
		}()
		return held, fin
	}

	// 1) 行锁等待超时：原事务仍在执行 COMMIT（持有 LockInstance），同步对账必须超时返回 persisted=false, known=false。
	opTimeout := ids.New(ids.Operation)
	held1, done1 := holdAndFinish(opTimeout, true, 700*time.Millisecond)
	select {
	case <-held1:
	case err := <-done1:
		t.Fatalf("tx1 exited before holding lock: %v", err)
	}
	shortCtx, cancel1 := context.WithTimeout(ctx, 200*time.Millisecond)
	persisted1, known1 := c.checkRestartOperationPersisted(shortCtx, tntID, instID, opTimeout)
	cancel1()
	if persisted1 || known1 {
		t.Fatalf("while original tx holds LockInstance and check times out: got persisted=%v known=%v, want false/false (LockInstance missing?)", persisted1, known1)
	}
	if err := <-done1; err != nil {
		t.Fatalf("tx1 commit failed: %v", err)
	}
	// 原事务提交后再次对账，必须看到 persisted=true, known=true。
	persistedAfter, knownAfter := c.checkRestartOperationPersisted(ctx, tntID, instID, opTimeout)
	if !persistedAfter || !knownAfter {
		t.Fatalf("after tx1 committed: got persisted=%v known=%v, want true/true", persistedAfter, knownAfter)
	}

	// 2) 原事务在同步对账等待期间提交：必须阻塞等待直到锁释放并看到新操作（persisted=true, known=true）。
	opCommit := ids.New(ids.Operation)
	held2, done2 := holdAndFinish(opCommit, true, 350*time.Millisecond)
	select {
	case <-held2:
	case err := <-done2:
		t.Fatalf("tx2 exited before holding lock: %v", err)
	}
	start2 := time.Now()
	persisted2, known2 := c.checkRestartOperationPersisted(ctx, tntID, instID, opCommit)
	elapsed2 := time.Since(start2)
	if err := <-done2; err != nil {
		t.Fatalf("tx2 commit failed: %v", err)
	}
	if !persisted2 || !known2 || elapsed2 < 250*time.Millisecond {
		t.Fatalf("wait-for-commit: persisted=%v known=%v elapsed=%v, want true/true and waited for lock", persisted2, known2, elapsed2)
	}

	// 3) 原事务在同步对账等待期间回滚：必须等待锁释放并确认操作不存在（persisted=false, known=true）。
	opRollback := ids.New(ids.Operation)
	held3, done3 := holdAndFinish(opRollback, false, 350*time.Millisecond)
	select {
	case <-held3:
	case err := <-done3:
		t.Fatalf("tx3 exited before holding lock: %v", err)
	}
	start3 := time.Now()
	persisted3, known3 := c.checkRestartOperationPersisted(ctx, tntID, instID, opRollback)
	elapsed3 := time.Since(start3)
	<-done3
	if persisted3 || !known3 || elapsed3 < 250*time.Millisecond {
		t.Fatalf("wait-for-rollback: persisted=%v known=%v elapsed=%v, want false/true and waited for lock", persisted3, known3, elapsed3)
	}

	// 4) 未跟踪实例经旧控制面重启（新 op_*）后，旧 erun_* 快照的同步结果必须被丢弃：
	// 绝不得清空 capability_restart_required_at 或推进 capability_sync_revision（P2 回归）。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET environment_id_run_op_id = 'op_old_cp_reboot_99',
			    delivered_direct_mcp_run_op_id = NULL,
			    capability_restart_required_at = now(),
			    capability_sync_revision = 5
			WHERE tenant_id = $1 AND id = $2
		`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	staleErunSnap := sqlc.AgentInstance{
		ID:                   instID,
		TenantID:             tntID,
		ProjectID:            prjID,
		OwnerID:              usrID,
		State:                "running",
		EnvironmentIDRunOpID: pgtype.Text{String: "erun_01j9z3k6x8q2w5e7r9t1y3u5i7", Valid: true},
	}
	restarted, applied, err := c.applyCapabilitySyncResult(ctx, staleErunSnap, 100, []string{}, []string{}, ConfigOptions{MCPGateway: true}, false)
	if err != nil || restarted || applied {
		t.Fatalf("stale untracked erun_* sync must be ignored: restarted=%v applied=%v err=%v", restarted, applied, err)
	}
	var curInst sqlc.AgentInstance
	if err := db.WithScope(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries) error {
		var qerr error
		curInst, qerr = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tntID, ID: instID})
		return qerr
	}); err != nil {
		t.Fatal(err)
	}
	if !curInst.CapabilityRestartRequiredAt.Valid || curInst.CapabilitySyncRevision != 5 || curInst.RuntimeRunOpID.String != "op_old_cp_reboot_99" {
		t.Fatalf("stale erun_* sync mutated post-restart row: marker=%v rev=%d runtime_run_op_id=%q",
			curInst.CapabilityRestartRequiredAt.Valid, curInst.CapabilitySyncRevision, curInst.RuntimeRunOpID.String)
	}

	// 5) 条件排空收到 RuntimeRunning=false, Settled=true（T3 未运行、未关闭排空门闸）时必须拒绝判定为已排空，
	// 立即清理预写记录并推迟自动重启，绝不让随后被 og-init 拉起的新 T3 在无门闸状态下接收回合（P2 回归）。
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := ca.IssuePlatformClient("runtime", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	clientCert, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var drainPosts, undrainDeletes atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/activity", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, ActiveRuns: 0})
	})
	mux.HandleFunc("POST /v1/drain", func(w http.ResponseWriter, _ *http.Request) {
		drainPosts.Add(1)
		_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: false})
	})
	mux.HandleFunc("DELETE /v1/drain", func(w http.ResponseWriter, _ *http.Request) {
		undrainDeletes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	tlsLis, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(tlsLis) }()
	t.Cleanup(func() { _ = srv.Close() })

	ctrlWithRT := NewController(Options{
		Logger:       logger,
		Store:        db,
		PlatformCert: clientCert,
		Nodes: &reliabilityNodeControl{
			dial: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", tlsLis.Addr().String())
			},
		},
	})
	curInst.NodeID = pgtype.Text{String: ids.New(ids.Node), Valid: true}
	notRunningHolder := "cap:op_old_cp_reboot_99:not_running"
	inUse, drained, relErr := ctrlWithRT.conditionalDrainForCapabilityRestart(ctx, curInst, curInst.RuntimeRunOpID.String, notRunningHolder)
	if !inUse || drained || relErr != nil {
		t.Fatalf("drain with RuntimeRunning=false must defer restart: inUse=%v drained=%v err=%v", inUse, drained, relErr)
	}
	if drainPosts.Load() != 1 || undrainDeletes.Load() != 1 {
		t.Fatalf("expected stopped-runtime guard to actually exercise POST/DELETE /v1/drain once each, got posts=%d deletes=%d",
			drainPosts.Load(), undrainDeletes.Load())
	}
	var leftover int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, notRunningHolder).Scan(&leftover)
	}); err != nil {
		t.Fatal(err)
	}
	if leftover != 0 {
		t.Fatalf("not-running conditional drain must clean up pre-written holder, leftover=%d", leftover)
	}

	// 6) 早于 environment_id 迁移的存量运行实例（runtime_run_op_id 与 environment_id_run_op_id 均为 NULL）：
	// 未发生重启时必须允许写入 capability_restart_required_at 与同步版本，保留手动恢复信号；
	// 一旦 state_changed_at 推进（重启），旧快照必须被丢弃（P2 回归）。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET environment_id_run_op_id = NULL,
			    runtime_run_op_id = NULL,
			    delivered_direct_mcp_run_op_id = NULL,
			    capability_restart_required_at = NULL,
			    capability_sync_revision = 0
			WHERE tenant_id = $1 AND id = $2
		`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var nullBothInst sqlc.AgentInstance
	if err := db.WithScope(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries) error {
		var qerr error
		nullBothInst, qerr = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tntID, ID: instID})
		return qerr
	}); err != nil {
		t.Fatal(err)
	}
	restarted6, applied6, err6 := c.applyCapabilitySyncResult(ctx, nullBothInst, 7, []string{}, []string{}, ConfigOptions{MCPGateway: true}, true)
	if err6 != nil || restarted6 || !applied6 {
		t.Fatalf("legacy instance with NULL run IDs must still record restart warning: restarted=%v applied=%v err=%v", restarted6, applied6, err6)
	}
	var afterNullBoth sqlc.AgentInstance
	if err := db.WithScope(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries) error {
		var qerr error
		afterNullBoth, qerr = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tntID, ID: instID})
		return qerr
	}); err != nil {
		t.Fatal(err)
	}
	if !afterNullBoth.CapabilityRestartRequiredAt.Valid || afterNullBoth.CapabilitySyncRevision != 7 {
		t.Fatalf("legacy NULL-IDs row missing restart marker or revision: marker=%v rev=%d", afterNullBoth.CapabilityRestartRequiredAt.Valid, afterNullBoth.CapabilitySyncRevision)
	}
	// 推进 state_changed_at 后，旧快照不得再清空标记或推进版本。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state_changed_at = state_changed_at + interval '5 seconds' WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, appliedStaleNull, errStaleNull := c.applyCapabilitySyncResult(ctx, nullBothInst, 9, []string{}, []string{}, ConfigOptions{MCPGateway: true}, false)
	if errStaleNull != nil || appliedStaleNull {
		t.Fatalf("stale snapshot after state_changed_at advance must be rejected: applied=%v err=%v", appliedStaleNull, errStaleNull)
	}

	// 7) 混部回归（P1）：旧版控制面（省略 run_op_id）启动真实 v20 Runtime + og-init，数据库记录 op_old_cp_boot_1；
	// 新版控制面从 GET /v1/status 拿到 boot:* 围栏，条件排空与释放均成功（绝不返回 409 卡死清理重启）。
	var liveT3Draining atomic.Bool
	liveT3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/orchestration/shell":
			_, _ = io.WriteString(w, `{"threads":[]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/opengent/drain":
			liveT3Draining.Store(true)
			_, _ = io.WriteString(w, `{"draining":true,"settled":true}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/opengent/drain":
			liveT3Draining.Store(false)
			_, _ = io.WriteString(w, `{"draining":false}`)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer liveT3.Close()
	rtStub := &testDirectOGInitRuntime{}
	ogSrv := &oginit.Server{Runtime: rtStub, Agent: &testDirectOGInitAgent{}, Logger: logger}
	ra, err := runtimeagent.New(runtimeagent.Config{
		ForwardAddr: "127.0.0.1:0",
		ControlAddr: "127.0.0.1:0",
		RuntimeAddr: strings.TrimPrefix(liveT3.URL, "http://"),
		CA:          ca.Certificate(),
		Init:        testDirectOGInitClient{srv: ogSrv},
		ProcRoot:    t.TempDir(),
		Logger:      logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ra.Listen(); err != nil {
		t.Fatal(err)
	}
	raCtx, raCancel := context.WithCancel(context.Background())
	raDone := make(chan struct{})
	go func() {
		defer close(raDone)
		_ = ra.Serve(raCtx)
	}()
	t.Cleanup(func() { raCancel(); <-raDone })
	_, raCtl := ra.Addrs()
	raClient := &runtimeagent.Client{
		Cert: clientCert,
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", raCtl)
		},
	}
	// 模拟 f9d5b303 旧控制面启动（RunOpID 为空）。
	if err := raClient.PutConfig(ctx, runtimeagent.ConfigRequest{}); err != nil {
		t.Fatalf("legacy PutConfig on real runtimeagent: %v", err)
	}
	ctrlRealRT := NewController(Options{
		Logger:       logger,
		Store:        db,
		PlatformCert: clientCert,
		Nodes: &reliabilityNodeControl{
			dial: func(ctx context.Context) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", raCtl)
			},
		},
	})
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET environment_id_run_op_id = 'op_old_cp_boot_1', delivered_direct_mcp_run_op_id = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var oldCPInst sqlc.AgentInstance
	if err := db.WithScope(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries) error {
		var qerr error
		oldCPInst, qerr = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tntID, ID: instID})
		return qerr
	}); err != nil {
		t.Fatal(err)
	}
	oldCPInst.NodeID = pgtype.Text{String: ids.New(ids.Node), Valid: true}
	opts, ready, err := ctrlRealRT.configOptions(ctx, oldCPInst)
	if err != nil || !ready || !opts.Undrain || !strings.HasPrefix(opts.DrainRunID, oginit.BootRunPrefix) {
		t.Fatalf("configOptions on old-CP-booted runtime = (%+v, ready=%v, err=%v), want boot:* DrainRunID", opts, ready, err)
	}
	bootDrainID := effectiveDrainRunID(oldCPInst, opts)
	bootHolder := "cap:" + bootDrainID + ":cleanup"
	inUseBoot, drainedBoot, relErrBoot := ctrlRealRT.conditionalDrainForCapabilityRestart(ctx, oldCPInst, bootDrainID, bootHolder)
	if inUseBoot || !drainedBoot || relErrBoot != nil || !liveT3Draining.Load() {
		t.Fatalf("old-CP-booted runtime conditional drain must succeed with boot:* fence: inUse=%v drained=%v err=%v t3Draining=%v",
			inUseBoot, drainedBoot, relErrBoot, liveT3Draining.Load())
	}
	if err := ctrlRealRT.releaseOrScheduleDrainHolder(ctx, oldCPInst, bootDrainID, bootHolder, ""); err != nil || liveT3Draining.Load() {
		t.Fatalf("releasing boot:* holder must open T3 gate cleanly: err=%v t3Draining=%v", err, liveT3Draining.Load())
	}
}

type testDirectOGInitRuntime struct{ running bool }

func (r *testDirectOGInitRuntime) Start(map[string]string, []oginit.File) error {
	r.running = true
	return nil
}
func (r *testDirectOGInitRuntime) Stop() { r.running = false }
func (r *testDirectOGInitRuntime) Status() oginit.Status {
	return oginit.Status{RuntimeRunning: r.running}
}

type testDirectOGInitAgent struct{}

func (*testDirectOGInitAgent) SelfCheck(context.Context) ([]oginit.Check, error) { return nil, nil }

func (*testDirectOGInitAgent) WriteFiles(context.Context, []oginit.File) error { return nil }

func (*testDirectOGInitAgent) WriteSecrets(context.Context, []oginit.SecretFile) error { return nil }

func (*testDirectOGInitAgent) SyncCapabilities(context.Context, json.RawMessage) (oginit.CapabilityReport, error) {
	return oginit.CapabilityReport{}, nil
}

func (*testDirectOGInitAgent) IssuePairing(context.Context, []string, string) (*oginit.Pairing, error) {
	return nil, nil
}
func (*testDirectOGInitAgent) RevokeSessions(context.Context, string) (int, error) { return 0, nil }
func (*testDirectOGInitAgent) IssueSession(context.Context, []string, string, string) (string, error) {
	return "tok-drain", nil
}
func (*testDirectOGInitAgent) SignalProviderReload(context.Context, int64) error    { return nil }
func (*testDirectOGInitAgent) PackVolumes(context.Context, io.Writer, int) error    { return nil }
func (*testDirectOGInitAgent) UnpackVolumes(context.Context, io.Reader, int) error  { return nil }
func (*testDirectOGInitAgent) NextScheduledRun(context.Context) (*time.Time, error) { return nil, nil }

func (*testDirectOGInitAgent) InstallACP(context.Context, []oginit.ACPInstall, map[string]string) []oginit.ACPInstallResult {
	return nil
}

func (*testDirectOGInitAgent) ScrubSubscriptions(context.Context, bool) ([]string, error) {
	return nil, nil
}

type testDirectOGInitClient struct{ srv *oginit.Server }

func (c testDirectOGInitClient) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	resp := c.srv.Handle(ctx, req)
	if !resp.OK {
		return &resp, errors.New(resp.Error)
	}
	return &resp, nil
}

// TestCapabilityDrainHolderCompetitionAndPreStopDefer 在真实 PostgreSQL 18 与 River 队列上验证两项 D-126 P2 并发与排空不变量：
//  1. P2-1（holder 原子竞争）：当能力同步在复核空闲后、获取实例行锁前被延迟，超时清扫释放任务先在实例行锁下认领并释放
//     （或标记待释放但 DELETE 暂时返回 503）同一 holder 后，迟到的同步任务必须放弃提交 OpRestart、保持运行态不中断新回合；
//  2. P2-2（停机前复核排空与活跃回合）：自动能力重启排队期间若 T3 排空租约过期或被 og-init 重启并开始了新回合，
//     drainBeforeStop 必须通过原 holder/run_op_id 重新排空并复核 Activity：
//     - 发现活跃回合时绝不下发 Stop，原子将实例回退 running、清空 24h 冷却计时、保留重启标记并发出告警、释放门闸；
//     - 确认无活跃回合时重新关闸、原子删除 holder 记录并进入 phaseStop（Stop 下发时门闸保持关闭）。
func TestCapabilityDrainHolderCompetitionAndPreStopDefer(t *testing.T) {
	ctx := context.Background()
	db, logger := startQueueDB(t)

	planID := ids.New(ids.Plan)
	tntID := ids.New(ids.Tenant)
	prjID := ids.New(ids.Project)
	usrID := ids.New(ids.User)
	rtvID := ids.New(ids.RuntimeVersion)
	tgtID := ids.New(ids.Target)
	nodID := ids.New(ids.Node)
	instID := ids.New(ids.Instance)
	runOpID := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Test Plan')`, planID, "p-"+planID[4:10]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Test Tenant', $3)`, tntID, "t-"+tntID[4:10], planID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'User')`, usrID, "u-"+usrID[4:10]+"@example.com"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, 'proj', 'proj', $3)`, prjID, tntID, usrID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, '1.0.0', 'img@sha256:0000000000000000000000000000000000000000000000000000000000000001', '1.0.0', 'published')`, rtvID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'docker-tgt', 'docker', 'tenant')`, tgtID, tntID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'nod-1')`, nodID, tntID, tgtID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_instances (
				id, tenant_id, project_id, owner_id, name, state, desired_state,
				target_id, node_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image,
				environment_id_run_op_id, runtime_run_op_id
			) VALUES (
				$1, $2, $3, $4, 'inst-race-test', 'running', 'running',
				$5, $6, $7, 'standard-2c4g', 2000, 4294967296, 10737418240,
				'img@sha256:0000000000000000000000000000000000000000000000000000000000000001',
				$8, $8
			)
		`, instID, tntID, prjID, usrID, tgtID, nodID, rtvID, runOpID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := ca.IssuePlatformClient("runtime", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	clientCert, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu             sync.Mutex
		activeRuns     int
		t3Draining     bool
		undrainFail503 bool
		drainCalls     []string
		undrainCalls   []string
		onActivity     func(call int)
		activityCount  atomic.Int32
		stopCalls      atomic.Int32
		drainingAtStop atomic.Bool
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/activity", func(w http.ResponseWriter, _ *http.Request) {
		n := int(activityCount.Add(1))
		mu.Lock()
		hook := onActivity
		mu.Unlock()
		if hook != nil {
			hook(n)
		}
		mu.Lock()
		runs := activeRuns
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, ActiveRuns: runs})
	})
	mux.HandleFunc("POST /v1/drain", func(w http.ResponseWriter, r *http.Request) {
		h := r.URL.Query().Get("holder")
		rOp := r.URL.Query().Get("run_op_id")
		if rOp != "" && rOp != runOpID {
			http.Error(w, "stale run_op_id", http.StatusConflict)
			return
		}
		mu.Lock()
		t3Draining = true
		drainCalls = append(drainCalls, h)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
	})
	mux.HandleFunc("DELETE /v1/drain", func(w http.ResponseWriter, r *http.Request) {
		h := r.URL.Query().Get("holder")
		mu.Lock()
		fail := undrainFail503
		if !fail {
			t3Draining = false
		}
		undrainCalls = append(undrainCalls, h)
		mu.Unlock()
		if fail {
			http.Error(w, "temporary undrain 503", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	tlsLis, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(tlsLis) }()
	t.Cleanup(func() { _ = srv.Close() })

	prov := &drainStopRecordingProvider{
		dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", tlsLis.Addr().String())
		},
		onStop: func() {
			stopCalls.Add(1)
			mu.Lock()
			drainingAtStop.Store(t3Draining)
			mu.Unlock()
		},
	}
	ctrl := NewController(Options{
		Logger:       logger,
		Store:        db,
		PlatformCert: clientCert,
		ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
	})
	queue, _, err := NewQueue(db.Pool(), ctrl, 0, logger)
	if err != nil {
		t.Fatal(err)
	}
	ctrl.queue = queue

	loadInst := func() sqlc.AgentInstance {
		t.Helper()
		var out sqlc.AgentInstance
		if err := db.WithScope(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries) error {
			var qerr error
			out, qerr = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tntID, ID: instID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	countRestarts := func() int {
		t.Helper()
		var n int
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart'`, tntID, instID).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 1a) P2-1：同步任务在复核空闲后停顿；超时清扫释放任务先在实例行锁下认领并释放 holder，
	// 随后新回合开始。原同步任务恢复进入重启事务时必须发现 holder 已被抢占，放弃提交 OpRestart。
	postDrainArrived := make(chan struct{})
	resumeSync := make(chan struct{})
	activityCount.Store(0)
	mu.Lock()
	onActivity = func(call int) {
		if call == 2 {
			close(postDrainArrived)
			<-resumeSync
		}
	}
	mu.Unlock()

	type syncOutcome struct {
		restarted bool
		applied   bool
		err       error
	}
	syncDone := make(chan syncOutcome, 1)
	go func() {
		r, a, serr := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 10, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
		syncDone <- syncOutcome{restarted: r, applied: a, err: serr}
	}()
	select {
	case <-postDrainArrived:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for delayed sync post-drain activity check")
	}

	// 读取正在使用的 holder 并回拨 created_at 超过 staleCapabilityDrainHolderAge，驱动清扫释放路径。
	var liveHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID).Scan(&liveHolder); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE capability_drain_holders SET created_at = now() - interval '10 minutes' WHERE tenant_id = $1 AND holder = $2`, tntID, liveHolder)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.reconcileCapabilityDrainRelease(ctx, CapabilityDrainReleaseArgs{
		TenantID: tntID, InstanceID: instID, RunOpID: runOpID, Holder: liveHolder,
	}); err != nil {
		t.Fatalf("stale release worker failed: %v", err)
	}
	mu.Lock()
	if t3Draining {
		mu.Unlock()
		t.Fatal("stale release worker must open T3 drain gate")
	}
	// 门闸重新开放后新回合立即进入，但原同步任务已停在 2nd activity 返回 idle 之前。
	undrainsAfterRelease := len(undrainCalls)
	mu.Unlock()

	close(resumeSync)
	out1 := <-syncDone
	if out1.err != nil || out1.restarted || !out1.applied {
		t.Fatalf("delayed sync after stale holder release must not start OpRestart: %+v", out1)
	}
	cur1 := loadInst()
	if cur1.State != "running" || !cur1.CapabilityRestartRequiredAt.Valid || countRestarts() != 0 {
		t.Fatalf("delayed sync violated holder competition: state=%s marker=%v restarts=%d",
			cur1.State, cur1.CapabilityRestartRequiredAt.Valid, countRestarts())
	}
	mu.Lock()
	if len(undrainCalls) != undrainsAfterRelease {
		mu.Unlock()
		t.Fatalf("delayed sync must not double-release lost holder: undrains=%d->%d", undrainsAfterRelease, len(undrainCalls))
	}
	mu.Unlock()

	// 1b) P2-1 变体：释放任务已认领 holder（标记 release_requested_at）但首次 DELETE /v1/drain 返回 503，
	// 此时 holder 记录仍在表中；迟到的同步任务同样必须拒绝提交 OpRestart，并保留 releasing 记录供后续重试释放。
	postDrainArrived2 := make(chan struct{})
	resumeSync2 := make(chan struct{})
	activityCount.Store(0)
	mu.Lock()
	onActivity = func(call int) {
		if call == 2 {
			close(postDrainArrived2)
			<-resumeSync2
		}
	}
	mu.Unlock()
	syncDone2 := make(chan syncOutcome, 1)
	go func() {
		r, a, serr := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 11, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
		syncDone2 <- syncOutcome{restarted: r, applied: a, err: serr}
	}()
	select {
	case <-postDrainArrived2:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second delayed sync")
	}
	var liveHolder2 string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID).Scan(&liveHolder2)
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	undrainFail503 = true
	mu.Unlock()
	if err := ctrl.reconcileCapabilityDrainRelease(ctx, CapabilityDrainReleaseArgs{
		TenantID: tntID, InstanceID: instID, RunOpID: runOpID, Holder: liveHolder2,
	}); err == nil {
		t.Fatal("expected 503 error from reconcileCapabilityDrainRelease")
	}
	close(resumeSync2)
	out2 := <-syncDone2
	if out2.err != nil || out2.restarted || !out2.applied || countRestarts() != 0 {
		t.Fatalf("delayed sync must not commit OpRestart once holder is marked releasing: out=%+v restarts=%d", out2, countRestarts())
	}
	// 恢复 503 并重试释放，确认原 holder 正常完成清理。
	mu.Lock()
	undrainFail503 = false
	onActivity = nil
	mu.Unlock()
	if err := ctrl.reconcileCapabilityDrainRelease(ctx, CapabilityDrainReleaseArgs{
		TenantID: tntID, InstanceID: instID, RunOpID: runOpID, Holder: liveHolder2,
	}); err != nil {
		t.Fatalf("retry release after 503 failed: %v", err)
	}

	// 2a) P2-2：自动能力重启合法提交后，排队期间 T3 租约过期或被 og-init 拉起并开始新回合（ActiveRuns=1）：
	// drainBeforeStop 必须以原 holder/run_op_id 重新排空并复核 Activity，发现忙碌时绝不下发 Stop，
	// 原子回退 running、清空 24h 冷却计时、保留重启标记并发出告警、释放门闸。
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainCalls = nil
	undrainCalls = nil
	mu.Unlock()
	restarted3, applied3, err3 := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 12, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if err3 != nil || !restarted3 || !applied3 {
		t.Fatalf("idle auto-restart submission failed: restarted=%v applied=%v err=%v", restarted3, applied3, err3)
	}
	var autoOpID, ownedHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&autoOpID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2 AND release_requested_at IS NULL`, tntID, autoOpID).Scan(&ownedHolder)
	}); err != nil {
		t.Fatalf("expected active restart to own holder row: %v", err)
	}
	// 排队超过 155 秒（甚至 1 小时）时，归属活跃自动重启的 holder 绝不能被超时清扫扫出。
	var pendingOwned []sqlc.CapabilityDrainHolder
	if err := db.WithScope(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries) error {
		var qerr error
		pendingOwned, qerr = q.ListPendingCapabilityDrainHolders(ctx, sqlc.ListPendingCapabilityDrainHoldersParams{
			TenantID: tntID, InstanceID: instID, StaleBefore: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
		})
		return qerr
	}); err != nil {
		t.Fatal(err)
	}
	if len(pendingOwned) != 0 {
		t.Fatalf("queued auto-restart holder must not be swept as stale, got %+v", pendingOwned)
	}

	// 模拟 T3 15 分钟租约失效（或 og-init 重启 T3）导致门闸重置并开始了一个新的活跃回合。
	mu.Lock()
	t3Draining = false
	activeRuns = 1
	drainCalls = nil
	undrainCalls = nil
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, autoOpID); err != nil {
		t.Fatalf("Advance deferred auto-restart: %v", err)
	}
	if stopCalls.Load() != 0 {
		t.Fatalf("auto-restart must NEVER call provider Stop when T3 became active before stop, got %d", stopCalls.Load())
	}
	afterDefer := loadInst()
	if afterDefer.State != "running" {
		t.Fatalf("deferred auto-restart must return instance to running, got %s", afterDefer.State)
	}
	if !afterDefer.CapabilityRestartRequiredAt.Valid {
		t.Fatal("deferred auto-restart must retain capability_restart_required_at")
	}
	if afterDefer.CapabilityPlatformRestartedAt.Valid {
		t.Fatal("deferred auto-restart must clear capability_platform_restarted_at so 24h cooldown is not burned")
	}
	var opStatus, opErrCode string
	var holderLeft, warnCount int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT status, error_code FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, autoOpID).Scan(&opStatus, &opErrCode); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID).Scan(&holderLeft); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM instance_events WHERE tenant_id = $1 AND instance_id = $2 AND type = 'instance.warning' AND data->>'code' = $3`,
			tntID, instID, WarningCapabilityRestartRequired).Scan(&warnCount)
	}); err != nil {
		t.Fatal(err)
	}
	if opStatus != OpStatusFailed || opErrCode != ReasonCapabilityRestartDeferred {
		t.Fatalf("deferred op status/code = %s/%s, want failed/%s", opStatus, opErrCode, ReasonCapabilityRestartDeferred)
	}
	if holderLeft != 0 || warnCount == 0 {
		t.Fatalf("after defer: holderLeft=%d warnCount=%d, want 0 and >=1", holderLeft, warnCount)
	}
	mu.Lock()
	if t3Draining || len(drainCalls) != 1 || drainCalls[0] != ownedHolder || len(undrainCalls) != 1 || undrainCalls[0] != ownedHolder {
		mu.Unlock()
		t.Fatalf("expected drainBeforeStop to re-drain and then release ownedHolder=%q: draining=%v drains=%v undrains=%v",
			ownedHolder, t3Draining, drainCalls, undrainCalls)
	}
	mu.Unlock()

	// 2b) P2-2 空闲路径：回合结束后因冷却计时已清空可立即再次提交自动重启；
	// 即使排队期间 T3 租约失效（t3Draining=false），只要仍空闲，drainBeforeStop 重新关闸并核对空闲后推进到 phaseStop。
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainCalls = nil
	undrainCalls = nil
	mu.Unlock()
	restarted4, applied4, err4 := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 13, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if err4 != nil || !restarted4 || !applied4 {
		t.Fatalf("retry idle auto-restart after defer failed: restarted=%v applied=%v err=%v", restarted4, applied4, err4)
	}
	var autoOpID2, ownedHolder2 string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&autoOpID2); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, autoOpID2).Scan(&ownedHolder2)
	}); err != nil {
		t.Fatal(err)
	}
	// 模拟排队期间 T3 排空租约失效，但无新回合启动。
	mu.Lock()
	t3Draining = false
	drainCalls = nil
	mu.Unlock()
	var snoozeErr *river.JobSnoozeError
	if err := ctrl.Advance(ctx, tntID, autoOpID2); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("Advance idle auto-restart to stop: %v", err)
	}
	if stopCalls.Load() != 1 || !drainingAtStop.Load() {
		t.Fatalf("expected Stop called once with freshly re-established drain gate: stops=%d drainingAtStop=%v", stopCalls.Load(), drainingAtStop.Load())
	}
	var holderLeft2 int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, ownedHolder2).Scan(&holderLeft2)
	}); err != nil {
		t.Fatal(err)
	}
	if holderLeft2 != 0 {
		t.Fatalf("holder row must be atomically deleted when advancing to phaseStop, got %d", holderLeft2)
	}
	mu.Lock()
	if len(drainCalls) != 1 || drainCalls[0] != ownedHolder2 {
		mu.Unlock()
		t.Fatalf("expected drainBeforeStop to re-drain with %q, got %v", ownedHolder2, drainCalls)
	}
	mu.Unlock()
}

type drainStopRecordingProvider struct {
	dial   func(context.Context) (net.Conn, error)
	onStop func()
}

func (*drainStopRecordingProvider) Ensure(context.Context, provider.EnsureRequest) error { return nil }

func (p *drainStopRecordingProvider) Stop(context.Context, provider.StopRequest) error {
	if p.onStop != nil {
		p.onStop()
	}
	return nil
}

func (*drainStopRecordingProvider) Delete(context.Context, provider.DeleteRequest) error { return nil }

func (p *drainStopRecordingProvider) Dial(ctx context.Context, _ provider.Instance, _ uint32) (net.Conn, error) {
	return p.dial(ctx)
}

func (*drainStopRecordingProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{}
}
