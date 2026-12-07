//go:build integration

package lifecycle

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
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
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, durable_stop_ack, firewall_healthy, firewall_status) VALUES ($1, $2, $3, 'nod-1', true, true, 'healthy')`, nodID, tntID, tgtID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_instances (
				id, tenant_id, project_id, owner_id, name, state, desired_state,
				target_id, node_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image,
				environment_id_run_op_id, runtime_run_op_id, last_ensure_op_id
			) VALUES (
				$1, $2, $3, $4, 'inst-race-test', 'running', 'running',
				$5, $6, $7, 'standard-2c4g', 2000, 4294967296, 10737418240,
				'img@sha256:0000000000000000000000000000000000000000000000000000000000000001',
				$8, $8, $8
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
		mu                sync.Mutex
		activeRuns        int
		t3Draining        bool
		drainFail502      bool
		undrainFail503    bool
		stopErr           error
		lastStopAttemptID string
		drainCalls        []string
		undrainCalls      []string
		onActivity        func(call int)
		onBeforeDrain     func(holder string)
		onAfterUndrain    func(holder string)
		runtimePaused     atomic.Bool
		inspectKnown      atomic.Bool
		inspectStopped    atomic.Bool
		activityCount     atomic.Int32
		stopCalls         atomic.Int32
		drainingAtStop    atomic.Bool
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
		fail502 := drainFail502
		hook := onBeforeDrain
		mu.Unlock()
		if fail502 {
			http.Error(w, "drain failed", http.StatusBadGateway)
			return
		}
		if hook != nil {
			hook(h)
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
		hook := onAfterUndrain
		if !fail {
			t3Draining = false
		}
		undrainCalls = append(undrainCalls, h)
		mu.Unlock()
		if fail {
			http.Error(w, "temporary undrain 503", http.StatusServiceUnavailable)
			return
		}
		if hook != nil {
			hook(h)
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
			if runtimePaused.Load() {
				return nil, errors.New("sandbox paused: runtime unreachable")
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", tlsLis.Addr().String())
		},
		onStop: func(attemptID string) error {
			stopCalls.Add(1)
			mu.Lock()
			lastStopAttemptID = attemptID
			drainingAtStop.Store(t3Draining)
			err := stopErr
			mu.Unlock()
			return err
		},
		inspectStopped: func() (bool, bool, error) {
			return inspectStopped.Load(), inspectKnown.Load(), nil
		},
	}
	prov.stopGenerationFenced.Store(true)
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
	if t3Draining {
		mu.Unlock()
		t.Fatal("delayed sync must leave T3 drain gate open")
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

	// 1c) P2-3（v23 回归）：清扫早于首次 DrainFor —— holder 落库后、首次 POST /v1/drain 到达前同步任务暂停，
	// 超时清扫释放并删除了数据库记录；随后同步任务恢复才关闭 T3 门闸并发现失去所有权。
	// 必须按原 holder 幂等释放门闸；且当首次释放返回 503 时通过 UPSERT 重新落库待释放记录，绝不留下关闭门闸 + 0 记录。
	for _, inject503 := range []bool{false, true} {
		rev := int64(110)
		if inject503 {
			rev = 111
		}
		beforeDrainHit := make(chan string, 1)
		resumeBeforeDrain := make(chan struct{})
		mu.Lock()
		t3Draining = false
		undrainFail503 = false
		onBeforeDrain = func(h string) {
			select {
			case beforeDrainHit <- h:
			default:
			}
			<-resumeBeforeDrain
		}
		mu.Unlock()
		doneEarlySweep := make(chan syncOutcome, 1)
		go func() {
			r, a, serr := ctrl.applyCapabilitySyncResult(ctx, loadInst(), rev, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
			doneEarlySweep <- syncOutcome{restarted: r, applied: a, err: serr}
		}()
		var sweptHolder string
		select {
		case sweptHolder = <-beforeDrainHit:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for pre-drain pause")
		}
		// 在同步任务尚未真正关闭 T3 门闸前，由清扫任务提前释放并删除数据库记录。
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE capability_drain_holders SET created_at = now() - interval '10 minutes' WHERE tenant_id = $1 AND holder = $2`, tntID, sweptHolder)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := ctrl.reconcileCapabilityDrainRelease(ctx, CapabilityDrainReleaseArgs{
			TenantID: tntID, InstanceID: instID, RunOpID: runOpID, Holder: sweptHolder,
		}); err != nil {
			t.Fatalf("early sweep release failed: %v", err)
		}
		var rowsAfterEarlySweep int
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, sweptHolder).Scan(&rowsAfterEarlySweep)
		}); err != nil {
			t.Fatal(err)
		}
		if rowsAfterEarlySweep != 0 {
			t.Fatalf("expected early sweep to delete holder row, got %d", rowsAfterEarlySweep)
		}
		mu.Lock()
		undrainFail503 = inject503
		onBeforeDrain = nil
		mu.Unlock()
		close(resumeBeforeDrain)
		outEarly := <-doneEarlySweep
		if outEarly.err != nil || outEarly.restarted || !outEarly.applied || countRestarts() != 0 {
			t.Fatalf("late DrainFor after early sweep (inject503=%v) must not restart: out=%+v restarts=%d", inject503, outEarly, countRestarts())
		}
		var rowsAfterLateDrain int
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2 AND release_requested_at IS NOT NULL`, tntID, sweptHolder).Scan(&rowsAfterLateDrain)
		}); err != nil {
			t.Fatal(err)
		}
		if !inject503 {
			mu.Lock()
			stillDraining := t3Draining
			mu.Unlock()
			if stillDraining || rowsAfterLateDrain != 0 {
				t.Fatalf("late DrainFor after early sweep must release gate cleanly: draining=%v rows=%d", stillDraining, rowsAfterLateDrain)
			}
		} else {
			if rowsAfterLateDrain != 1 {
				t.Fatalf("late DrainFor release 503 after early sweep must re-persist releasing holder row via UPSERT, got %d", rowsAfterLateDrain)
			}
			mu.Lock()
			undrainFail503 = false
			mu.Unlock()
			if err := ctrl.reconcileCapabilityDrainRelease(ctx, CapabilityDrainReleaseArgs{
				TenantID: tntID, InstanceID: instID, RunOpID: runOpID, Holder: sweptHolder,
			}); err != nil {
				t.Fatalf("retry release of re-persisted holder failed: %v", err)
			}
			mu.Lock()
			stillDraining := t3Draining
			mu.Unlock()
			if stillDraining {
				t.Fatal("retry release of re-persisted holder must open T3 gate")
			}
		}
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
	restarted3, applied3, err3 := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 120, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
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
	// 验证 P2-2（队列隔离）：自动能力重启必须投入专用队列 QueueCapabilityAutoRestart，而非旧版消费的 default / instance_operation_v2。
	var capQueueJobs, v2QueueJobs int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE queue = $1 AND kind = $2 AND args->>'operation_id' = $3`,
		QueueCapabilityAutoRestart, CapabilityAutoRestartOpArgs{}.Kind(), autoOpID).Scan(&capQueueJobs); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE queue IN ($1, $2) AND args->>'operation_id' = $3`,
		river.QueueDefault, QueueOperationV2, autoOpID).Scan(&v2QueueJobs); err != nil {
		t.Fatal(err)
	}
	if capQueueJobs != 1 || v2QueueJobs != 0 {
		t.Fatalf("auto capability restart must enqueue ONLY on %s: capQueue=%d oldQueues=%d", QueueCapabilityAutoRestart, capQueueJobs, v2QueueJobs)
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

	// 2b) P2-1（v23 回归）：控制器在 phaseDrainBeforeStop 写入 phaseStop 之后、调用 Provider.Stop 之前中断；
	// 期间 T3 排空租约失效且开始新回合（activeRuns=1）。恢复推进 phaseStop 时，holder 仍在库中，
	// sendStopCommand 必须重新关闸并复检活跃度，发现活跃回合后延期且绝不下发 Stop。
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainCalls = nil
	undrainCalls = nil
	mu.Unlock()
	restartedCrash, appliedCrash, errCrash := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 121, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errCrash != nil || !restartedCrash || !appliedCrash {
		t.Fatalf("phaseStop crash recovery auto-restart submission failed: restarted=%v applied=%v err=%v", restartedCrash, appliedCrash, errCrash)
	}
	var crashOpID, crashHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&crashOpID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, crashOpID).Scan(&crashHolder)
	}); err != nil {
		t.Fatal(err)
	}
	// 仅推进 2 步（begin -> phaseDrainBeforeStop -> phaseStop），在 sendStopCommand 调用 Provider.Stop 前模拟控制器中断。
	for i := range 2 {
		if _, err := ctrl.step(ctx, tntID, crashOpID); err != nil {
			t.Fatalf("step %d before crash: %v", i, err)
		}
	}
	var crashPhase string
	var crashHolderStillAlive int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, crashOpID).Scan(&crashPhase); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, crashHolder).Scan(&crashHolderStillAlive)
	}); err != nil {
		t.Fatal(err)
	}
	if crashPhase != phaseStop || crashHolderStillAlive != 1 {
		t.Fatalf("expected op at %s with holder still alive before Stop dispatch, got phase=%q holderCount=%d", phaseStop, crashPhase, crashHolderStillAlive)
	}
	// 模拟中断期间 T3 租约失效并进入活跃回合，随后新控制器从 phaseStop 恢复执行。
	mu.Lock()
	t3Draining = false
	activeRuns = 1
	drainCalls = nil
	undrainCalls = nil
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, crashOpID); err != nil {
		t.Fatalf("Advance phaseStop crash recovery: %v", err)
	}
	if stopCalls.Load() != 0 {
		t.Fatalf("phaseStop recovery must NEVER call provider Stop when active turn started after crash, got %d", stopCalls.Load())
	}
	if st := loadInst().State; st != "running" {
		t.Fatalf("phaseStop recovery defer must return instance to running, got %s", st)
	}
	var crashErrCode string
	var crashHolderLeft int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT error_code FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, crashOpID).Scan(&crashErrCode); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, crashHolder).Scan(&crashHolderLeft)
	}); err != nil {
		t.Fatal(err)
	}
	if crashErrCode != ReasonCapabilityRestartDeferred || crashHolderLeft != 0 {
		t.Fatalf("phaseStop recovery defer: code=%q holderLeft=%d, want %q and 0", crashErrCode, crashHolderLeft, ReasonCapabilityRestartDeferred)
	}
	mu.Lock()
	if t3Draining || len(drainCalls) != 1 || drainCalls[0] != crashHolder || len(undrainCalls) != 1 || undrainCalls[0] != crashHolder {
		mu.Unlock()
		t.Fatalf("phaseStop recovery must re-drain and release crashHolder=%q: draining=%v drains=%v undrains=%v",
			crashHolder, t3Draining, drainCalls, undrainCalls)
	}
	mu.Unlock()

	// 2c) 滚动升级队列隔离（v23 P2-2 回归）：启动仅消费 default + instance_operation_v2 的模拟旧版（f9d5b303）River worker，
	// 确认其绝不领取自动能力重启任务；随后启动新版 worker，确认其从 QueueCapabilityAutoRestart 领取并在发现活跃回合时安全延期。
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainCalls = nil
	undrainCalls = nil
	mu.Unlock()
	restartedRoll, appliedRoll, errRoll := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 122, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errRoll != nil || !restartedRoll || !appliedRoll {
		t.Fatalf("rolling-upgrade auto-restart submission failed: restarted=%v applied=%v err=%v", restartedRoll, appliedRoll, errRoll)
	}
	var rollOpID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&rollOpID)
	}); err != nil {
		t.Fatal(err)
	}
	// 模拟排队期间 T3 租约失效并进入活跃回合。
	mu.Lock()
	t3Draining = false
	activeRuns = 1
	mu.Unlock()
	var oldWorkerClaimed atomic.Int32
	oldWorkers := river.NewWorkers()
	river.AddWorker(oldWorkers, &legacyOpProbeWorker{claimed: &oldWorkerClaimed})
	oldClient, err := river.NewClient(riverpgxv5.New(db.Pool()), &river.Config{
		Logger:  logger,
		Workers: oldWorkers,
		Queues: map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: 2},
			QueueOperationV2:   {MaxWorkers: 2},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := oldClient.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if err := oldClient.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if oldWorkerClaimed.Load() != 0 || stopCalls.Load() != 0 {
		t.Fatalf("legacy (f9d5b303) worker MUST NOT claim auto capability restart: claimed=%d stops=%d", oldWorkerClaimed.Load(), stopCalls.Load())
	}
	// 启动新版 River worker：自动从 QueueCapabilityAutoRestart 领取并在活跃回合下安全延期、不调 Stop。
	_, newRunner, err := NewQueue(db.Pool(), ctrl, 4, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := newRunner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = newRunner.Stop(context.Background()) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var st, code string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT status, error_code FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, rollOpID).Scan(&st, &code)
		}); err != nil {
			t.Fatal(err)
		}
		if st == OpStatusFailed && code == ReasonCapabilityRestartDeferred {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for v24 worker to defer %s: status=%q code=%q", rollOpID, st, code)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := newRunner.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if stopCalls.Load() != 0 || loadInst().State != "running" {
		t.Fatalf("v24 worker must defer without calling Stop: stops=%d state=%s", stopCalls.Load(), loadInst().State)
	}

	// 2d) P2-2 空闲路径：回合结束后因冷却计时已清空可立即再次提交自动重启；
	// 即使排队期间 T3 租约失效（t3Draining=false），只要仍空闲，drainBeforeStop 与 sendStopCommand 重新关闸并核对空闲后推进到 Stop，
	// 且 holder 一直保留至节点回报 Stop 确认（stopped()）进入 phaseEnsure 时原子删除。
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainCalls = nil
	undrainCalls = nil
	mu.Unlock()
	restarted4, applied4, err4 := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 130, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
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
	var holderDuringAwaitStop int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, ownedHolder2).Scan(&holderDuringAwaitStop)
	}); err != nil {
		t.Fatal(err)
	}
	if holderDuringAwaitStop != 1 {
		t.Fatalf("holder row must remain alive during phaseAwaitStop so retries can re-verify, got %d", holderDuringAwaitStop)
	}
	// 模拟节点确认旧容器已停止（node_result = 'ok'），驱动 stopped() 推进到 phaseEnsure 并原子清理 holder。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET node_result = 'ok' WHERE tenant_id = $1 AND id = $2`, tntID, autoOpID2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, autoOpID2); err != nil {
		t.Fatalf("step stopped() after node ok: %v", err)
	}
	var holderAfterStopped int
	var phaseAfterStopped string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, autoOpID2).Scan(&phaseAfterStopped); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, ownedHolder2).Scan(&holderAfterStopped)
	}); err != nil {
		t.Fatal(err)
	}
	if phaseAfterStopped != phaseEnsure || holderAfterStopped != 0 {
		t.Fatalf("stopped() must delete holder atomically on entering %s: phase=%q holderLeft=%d", phaseEnsure, phaseAfterStopped, holderAfterStopped)
	}
	mu.Lock()
	if len(drainCalls) < 1 || drainCalls[0] != ownedHolder2 {
		mu.Unlock()
		t.Fatalf("expected drainBeforeStop/sendStopCommand to re-drain with %q, got %v", ownedHolder2, drainCalls)
	}
	mu.Unlock()

	// 2e) v24 P1 回归：数据库残留过期 actual_state='stopped'，但活体 T3 已恢复并正在执行活跃回合（activeRuns=1）：
	// verifyAutoCapabilityRestartBeforeStop 绝不可因 actual_state='stopped' 跳过活体复核，必须探测到活跃回合后延期且 0 次下发 Stop。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, autoOpID2); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', actual_state = 'stopped', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainCalls = nil
	undrainCalls = nil
	mu.Unlock()
	restartedStaleAct, appliedStaleAct, errStaleAct := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 140, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errStaleAct != nil || !restartedStaleAct || !appliedStaleAct {
		t.Fatalf("stale actual_state auto-restart submit failed: restarted=%v applied=%v err=%v", restartedStaleAct, appliedStaleAct, errStaleAct)
	}
	var staleActOpID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&staleActOpID)
	}); err != nil {
		t.Fatal(err)
	}
	stopsBeforeStaleAct := stopCalls.Load()
	mu.Lock()
	t3Draining = false
	activeRuns = 1
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, staleActOpID); err != nil {
		t.Fatalf("Advance stale actual_state auto-restart: %v", err)
	}
	if stopCalls.Load() != stopsBeforeStaleAct {
		t.Fatalf("stale actual_state='stopped' must NEVER bypass pre-stop live check and call Stop: stops=%d->%d", stopsBeforeStaleAct, stopCalls.Load())
	}
	if st := loadInst().State; st != "running" {
		t.Fatalf("stale actual_state defer must return running, got %s", st)
	}
	mu.Lock()
	stillDrainingStaleAct := t3Draining
	mu.Unlock()
	if stillDrainingStaleAct {
		t.Fatal("stale actual_state defer must release drain gate")
	}

	// 2f) v24 P2 回归（丢失 Stop 异步确认）：首次 Provider.Stop 已下发（op.Attempts=1）并暂停沙箱（Runtime 不可达），
	// 但异步确认丢失，等待超时后回到 phaseStop 重试：绝不可误将已暂停沙箱写回 running，必须继续重发幂等 Stop 并收敛到 stopped() -> phaseEnsure。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	mu.Unlock()
	restartedLostAck, appliedLostAck, errLostAck := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 141, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errLostAck != nil || !restartedLostAck || !appliedLostAck {
		t.Fatalf("lost-ack auto-restart submit failed: restarted=%v applied=%v err=%v", restartedLostAck, appliedLostAck, errLostAck)
	}
	var lostAckOpID, lostAckHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&lostAckOpID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, lostAckOpID).Scan(&lostAckHolder)
	}); err != nil {
		t.Fatal(err)
	}
	stopsBeforeLostAck := stopCalls.Load()
	if err := ctrl.Advance(ctx, tntID, lostAckOpID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("first Advance to Stop: %v", err)
	}
	if stopCalls.Load() != stopsBeforeLostAck+1 {
		t.Fatalf("expected 1 Stop call on first attempt, got %d", stopCalls.Load()-stopsBeforeLostAck)
	}
	// 沙箱已被第一次 Stop 暂停（Runtime 不可达），且当前 Provider 经只读接口明确确认沙箱已暂停，
	// 异步结果丢失导致回退到 phaseStop（attempts=1, phase_attempts=1）：
	// v32 直接通过只读确认收敛到 stopped() -> phaseEnsure 并释放排空持有者，不再叠加第二次多余的 Stop（D-126）。
	runtimePaused.Store(true)
	inspectKnown.Store(true)
	inspectStopped.Store(true)
	t.Cleanup(func() {
		runtimePaused.Store(false)
		inspectKnown.Store(false)
		inspectStopped.Store(false)
	})
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase = $3, phase_attempts = 1, node_result = '' WHERE tenant_id = $1 AND id = $2`, tntID, lostAckOpID, phaseStop)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, lostAckOpID); err != nil {
		t.Fatalf("step on paused sandbox in phaseStop: %v", err)
	}
	if stopCalls.Load() != stopsBeforeLostAck+1 {
		t.Fatalf("lost-ack recovery on paused sandbox must converge directly to stopped() without stacking Stop #2, stops=%d", stopCalls.Load()-stopsBeforeLostAck)
	}
	if st := loadInst().State; st != "restarting" {
		t.Fatalf("lost-ack recovery on paused sandbox must stay restarting (not running), got %s", st)
	}
	var lostAckPhase string
	var lostAckHolderLeft int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, lostAckOpID).Scan(&lostAckPhase); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, lostAckHolder).Scan(&lostAckHolderLeft)
	}); err != nil {
		t.Fatal(err)
	}
	if lostAckPhase != phaseEnsure || lostAckHolderLeft != 0 {
		t.Fatalf("after lost-ack retry confirmed stopped: phase=%q holderLeft=%d, want %q and 0", lostAckPhase, lostAckHolderLeft, phaseEnsure)
	}
	runtimePaused.Store(false)
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, lostAckOpID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 2g) v24 P2 回归（迟到 204 ABA 删除保护）：旧清扫任务的 DELETE 已生效但 204 响应延迟在途；
	// 期间迟到同步写入新 release_token 且其 DELETE 返回 503；旧 204 到达后按 release_token 删除不得删掉新补偿记录，
	// 随后重放释放必须找到该记录并打开 T3 门闸。
	abaHolder := "cap:" + runOpID + ":aba_late_204"
	if err := ctrl.persistCapabilityDrainHolder(ctx, loadInst(), runOpID, abaHolder); err != nil {
		t.Fatal(err)
	}
	delayed204Hit := make(chan struct{})
	release204 := make(chan struct{})
	mu.Lock()
	t3Draining = false
	undrainFail503 = false
	onAfterUndrain = func(h string) {
		if h == abaHolder {
			close(delayed204Hit)
			<-release204
		}
	}
	mu.Unlock()
	sweepDone := make(chan error, 1)
	go func() {
		sweepDone <- ctrl.reconcileCapabilityDrainRelease(ctx, CapabilityDrainReleaseArgs{
			TenantID: tntID, InstanceID: instID, RunOpID: runOpID, Holder: abaHolder,
		})
	}()
	select {
	case <-delayed204Hit:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for delayed 204 barrier")
	}
	// 旧 204 在途期间：迟到同步再次关闸（t3Draining=true），且其补偿释放遇到 503 并写入新 release_token。
	mu.Lock()
	onAfterUndrain = nil
	t3Draining = true
	undrainFail503 = true
	mu.Unlock()
	if err := ctrl.releaseOrScheduleDrainHolder(ctx, loadInst(), runOpID, abaHolder, ""); err != nil {
		t.Fatalf("releaseOrScheduleDrainHolder on 503: %v", err)
	}
	// 放行旧清扫的 204 响应：旧 release_token 与新行不匹配，不得删除新补偿记录。
	close(release204)
	if err := <-sweepDone; err != nil {
		t.Fatalf("delayed sweep returned error: %v", err)
	}
	var abaRowsAfterLate204 int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2 AND release_requested_at IS NOT NULL`, tntID, abaHolder).Scan(&abaRowsAfterLate204)
	}); err != nil {
		t.Fatal(err)
	}
	if abaRowsAfterLate204 != 1 {
		t.Fatalf("late 204 MUST NOT delete newer releasing holder record: durable_rows=%d, want 1", abaRowsAfterLate204)
	}

	// 2h) v24 P2 回归（DrainV2Only 回滚排空消费释放补偿）：验证上述 503 入队的 capability_drain_release 位于
	// QueueCapabilityAutoRestart（而非 default），且开启 DrainV2Only=true 的回滚排空副本能消费它、打开门闸并清零 capability_drain_holders。
	var relInCapQueue, relInDefault int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND queue = $2 AND args->>'holder' = $3 AND state IN ('available', 'retryable', 'scheduled')`,
		CapabilityDrainReleaseArgs{}.Kind(), QueueCapabilityAutoRestart, abaHolder).Scan(&relInCapQueue); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND queue = $2 AND args->>'holder' = $3`,
		CapabilityDrainReleaseArgs{}.Kind(), river.QueueDefault, abaHolder).Scan(&relInDefault); err != nil {
		t.Fatal(err)
	}
	if relInCapQueue != 1 || relInDefault != 0 {
		t.Fatalf("capability_drain_release must enqueue on %s (not default): capQueue=%d default=%d", QueueCapabilityAutoRestart, relInCapQueue, relInDefault)
	}
	mu.Lock()
	undrainFail503 = false
	mu.Unlock()
	drainOnlyCtrl := NewController(Options{
		Logger:       logger,
		Store:        db,
		PlatformCert: clientCert,
		DrainV2Only:  true,
		ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
	})
	_, drainOnlyRunner, err := NewQueue(db.Pool(), drainOnlyCtrl, 2, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := drainOnlyRunner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drainOnlyRunner.Stop(context.Background()) }()
	drainDeadline := time.Now().Add(10 * time.Second)
	for {
		var left int
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, abaHolder).Scan(&left)
		}); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		dr := t3Draining
		mu.Unlock()
		if left == 0 && !dr {
			break
		}
		if time.Now().After(drainDeadline) {
			t.Fatalf("DrainV2Only runner did not drain capability_drain_release: left=%d draining=%v", left, dr)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := drainOnlyRunner.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	// 2i) v25 P1a 回归：首次 Provider.Stop 失败（op.Attempts=1），活体 Runtime 报告 active_runs=1 且 POST /v1/drain 返回 HTTP 502：
	// 控制器绝不可仅凭 op.Attempts>0 再次调用 Provider.Stop 中断活跃回合，必须安全延期回 running 并释放门闸。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', actual_state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	undrainFail503 = false
	stopErr = fmt.Errorf("%w: node offline before stop", provider.ErrStopNotDispatched)
	mu.Unlock()
	restarted502, applied502, err502 := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 150, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if err502 != nil || !restarted502 || !applied502 {
		t.Fatalf("502-retry auto-restart submit failed: restarted=%v applied=%v err=%v", restarted502, applied502, err502)
	}
	var op502ID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&op502ID)
	}); err != nil {
		t.Fatal(err)
	}
	stopsBefore502 := stopCalls.Load()
	if err := ctrl.Advance(ctx, tntID, op502ID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("first failed Stop attempt: %v", err)
	}
	if stopCalls.Load() != stopsBefore502+1 {
		t.Fatalf("expected 1 failed Stop attempt, got %d", stopCalls.Load()-stopsBefore502)
	}
	// 首次 Stop 失败后：新回合正在执行（activeRuns=1），且 POST /v1/drain 返回 HTTP 502。
	mu.Lock()
	stopErr = nil
	activeRuns = 1
	drainFail502 = true
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, op502ID); err != nil {
		t.Fatalf("retry Advance with HTTP 502 drain + active_runs=1: %v", err)
	}
	mu.Lock()
	drainFail502 = false
	stillDraining502 := t3Draining
	mu.Unlock()
	if stopCalls.Load() != stopsBefore502+1 {
		t.Fatalf("HTTP 502 drain with active_runs=1 MUST NOT dispatch a second Stop: stops=%d->%d", stopsBefore502+1, stopCalls.Load())
	}
	if st := loadInst().State; st != "running" || stillDraining502 {
		t.Fatalf("HTTP 502 drain retry must defer cleanly to running and release gate: state=%s draining=%v", st, stillDraining502)
	}

	// 2j) v25 P1b 回归：首次 Stop 派发后 Runtime 遭遇传输层不可达且 Provider 状态未知（known=false）：
	// 控制器既不可下发 Stop 也不可误写 running，必须保持 restarting 并退避重试探测；待隧道恢复并发现活跃回合时安全延期。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	stopErr = fmt.Errorf("%w: node offline before stop", provider.ErrStopNotDispatched)
	mu.Unlock()
	restartedUnk, appliedUnk, errUnk := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 151, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errUnk != nil || !restartedUnk || !appliedUnk {
		t.Fatalf("unknown-state auto-restart submit failed: restarted=%v applied=%v err=%v", restartedUnk, appliedUnk, errUnk)
	}
	var opUnkID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opUnkID)
	}); err != nil {
		t.Fatal(err)
	}
	stopsBeforeUnk := stopCalls.Load()
	if err := ctrl.Advance(ctx, tntID, opUnkID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("first Stop attempt for unknown-state test: %v", err)
	}
	if stopCalls.Load() != stopsBeforeUnk+1 {
		t.Fatalf("expected 1 Stop attempt before probe retry, got %d", stopCalls.Load()-stopsBeforeUnk)
	}
	mu.Lock()
	stopErr = nil
	mu.Unlock()
	runtimePaused.Store(true)
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	errProbe := ctrl.Advance(ctx, tntID, opUnkID)
	if !errors.As(errProbe, &snoozeErr) {
		t.Fatalf("unknown provider state with unreachable runtime must snooze/retry probing, got err=%v", errProbe)
	}
	if stopCalls.Load() != stopsBeforeUnk+1 {
		t.Fatalf("unknown provider state MUST NOT call Stop: stops=%d->%d", stopsBeforeUnk+1, stopCalls.Load())
	}
	if st := loadInst().State; st != "restarting" {
		t.Fatalf("unknown provider state must keep state=restarting (not running), got %s", st)
	}
	// 隧道恢复且 T3 已有活跃回合 -> 下一次探测必须安全延期而非调用 Stop。
	runtimePaused.Store(false)
	mu.Lock()
	activeRuns = 1
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, opUnkID); err != nil {
		t.Fatalf("Advance after tunnel recovery with active_runs=1: %v", err)
	}
	if stopCalls.Load() != stopsBeforeUnk+1 || loadInst().State != "running" {
		t.Fatalf("after tunnel recovery must defer without Stop: stops=%d state=%s", stopCalls.Load()-stopsBeforeUnk, loadInst().State)
	}

	// 2k) v25 P2-1 回归：Provider 持续报告 Stop 失败直至重试耗尽（failWith -> StateFailed），同时 T3 仍在运行且处于排空状态：
	// failWith 绝不可删除仍在生效的 holder，必须转为待释放并同事务入队补偿任务；reconcileCapabilityDrainRelease 在 StateFailed
	// 下按原 run_op_id 解除 T3 排空门闸并清理 holder 记录。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	undrainFail503 = true
	stopErr = fmt.Errorf("%w: persistent pre-dispatch stop failure", provider.ErrStopNotDispatched)
	mu.Unlock()
	restartedFail, appliedFail, errFail := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 152, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errFail != nil || !restartedFail || !appliedFail {
		t.Fatalf("exhaust-stop auto-restart submit failed: restarted=%v applied=%v err=%v", restartedFail, appliedFail, errFail)
	}
	var opFailID, failHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opFailID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, opFailID).Scan(&failHolder)
	}); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 5; attempt++ {
		err := ctrl.Advance(ctx, tntID, opFailID)
		if err == nil {
			break
		}
		if !errors.As(err, &snoozeErr) {
			t.Fatalf("Advance exhausting stop retries (attempt %d): %v", attempt, err)
		}
	}
	if st := loadInst().State; st != string(domain.StateFailed) {
		t.Fatalf("expected instance in failed after stop retries exhausted, got %s", st)
	}
	var failHolderCount int
	var failHolderRestartOp string
	var failRelJobCount int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2 AND release_requested_at IS NOT NULL`, tntID, failHolder).Scan(&failHolderCount); err != nil {
			return err
		}
		if failHolderCount == 1 {
			if err := tx.QueryRow(ctx, `SELECT restart_op_id FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, failHolder).Scan(&failHolderRestartOp); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND queue = $2 AND args->>'holder' = $3 AND state IN ('available', 'retryable', 'scheduled')`,
		CapabilityDrainReleaseArgs{}.Kind(), QueueCapabilityAutoRestart, failHolder).Scan(&failRelJobCount); err != nil {
		t.Fatal(err)
	}
	if failHolderCount != 1 || failHolderRestartOp != "" || failRelJobCount != 1 {
		t.Fatalf("failWith before stop confirmed must preserve holder as releasing and enqueue release job: count=%d restartOp=%q jobs=%d",
			failHolderCount, failHolderRestartOp, failRelJobCount)
	}
	mu.Lock()
	stopErr = nil
	undrainFail503 = false
	mu.Unlock()
	if err := ctrl.reconcileCapabilityDrainRelease(ctx, CapabilityDrainReleaseArgs{
		TenantID: tntID, InstanceID: instID, RunOpID: runOpID, Holder: failHolder,
	}); err != nil {
		t.Fatalf("reconcileCapabilityDrainRelease on failed instance: %v", err)
	}
	var failHolderAfter int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, failHolder).Scan(&failHolderAfter)
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	stillDrainingAfterFail := t3Draining
	mu.Unlock()
	if failHolderAfter != 0 || stillDrainingAfterFail {
		t.Fatalf("reconcileCapabilityDrainRelease on failed instance must open T3 gate and delete holder: left=%d draining=%v",
			failHolderAfter, stillDrainingAfterFail)
	}

	// 2l) v25 P2-2 回归：DrainV2Only 回滚副本启动时存在尚未到期的预写 holder（无释放任务），
	// 该记录在回滚副本启动后到期：回滚副本必须持续扫描并在到期后自动补调度释放、打开门闸并清零 capability_drain_holders。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	origDrainInterval := drainV2HolderSweepInterval
	drainV2HolderSweepInterval = 100 * time.Millisecond
	t.Cleanup(func() { drainV2HolderSweepInterval = origDrainInterval })

	postStartHolder := "cap:" + runOpID + ":drain_v2_post_start_expiry"
	if err := ctrl.persistCapabilityDrainHolder(ctx, loadInst(), runOpID, postStartHolder); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	t3Draining = true
	undrainFail503 = false
	mu.Unlock()
	drainOnlyCtrl2 := NewController(Options{
		Logger:       logger,
		Store:        db,
		PlatformCert: clientCert,
		DrainV2Only:  true,
		ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
	})
	_, drainOnlyRunner2, err := NewQueue(db.Pool(), drainOnlyCtrl2, 2, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := drainOnlyRunner2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drainOnlyRunner2.Stop(context.Background()) }()
	// 启动瞬间尚未到期，不应提前误删或误释放。
	time.Sleep(250 * time.Millisecond)
	var unexpiredLeft int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, postStartHolder).Scan(&unexpiredLeft)
	}); err != nil {
		t.Fatal(err)
	}
	if unexpiredLeft != 1 {
		t.Fatalf("unexpired pre-written holder must not be prematurely swept before stale age, left=%d", unexpiredLeft)
	}
	// 推进记录创建时间使其在 DrainV2Only 启动后到期：回滚副本必须在无重启的情况下自动调度并清零。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE capability_drain_holders SET created_at = now() - interval '200 seconds' WHERE tenant_id = $1 AND holder = $2`, tntID, postStartHolder)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	postStartDeadline := time.Now().Add(10 * time.Second)
	for {
		var left int
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, postStartHolder).Scan(&left)
		}); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		dr := t3Draining
		mu.Unlock()
		if left == 0 && !dr {
			break
		}
		if time.Now().After(postStartDeadline) {
			t.Fatalf("DrainV2Only runner did not sweep holder expiring after startup: left=%d draining=%v", left, dr)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := drainOnlyRunner2.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	// 2m) v26 P1-1 回归（已受理异步 Stop 超时后绝不提前重开门闸或丢弃迟到回报）：
	// 模拟无节点沙箱目标（node_id IS NULL），首次 Stop 返回 nil（异步执行中），等待超时且排空接口返回 HTTP 502 时：
	// 控制器必须保持操作处于 await_stop 与实例处于 restarting、绝不回写 running 或打开排空门闸；
	// 随后迟到的 RecordProviderResult(nil) 必须被写入 node_result='ok' 并顺利推进 stopped() -> phaseEnsure。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', node_id = NULL, capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.WithScopeTx(context.Background(), store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE agent_instances SET node_id = $3 WHERE tenant_id = $1 AND id = $2`, tntID, instID, nodID)
			return err
		})
	})
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	undrainFail503 = false
	stopErr = nil
	lastStopAttemptID = ""
	mu.Unlock()
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	restartedLate, appliedLate, errLate := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 160, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errLate != nil || !restartedLate || !appliedLate {
		t.Fatalf("late-stop auto-restart submit failed: restarted=%v applied=%v err=%v", restartedLate, appliedLate, errLate)
	}
	var opLateID, lateHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opLateID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, opLateID).Scan(&lateHolder)
	}); err != nil {
		t.Fatal(err)
	}
	stopsBeforeLate := stopCalls.Load()
	if err := ctrl.Advance(ctx, tntID, opLateID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch async Stop for late-ack test: %v", err)
	}
	if stopCalls.Load() != stopsBeforeLate+1 {
		t.Fatalf("expected 1 async Stop dispatched, got %d", stopCalls.Load()-stopsBeforeLate)
	}
	mu.Lock()
	lateAttemptID := lastStopAttemptID
	mu.Unlock()
	if lateAttemptID == "" {
		t.Fatal("expected recorded Stop attempt ID")
	}
	// 让 await_stop 超过 StopTimeout，同时 Runtime /v1/drain 返回 HTTP 502。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase_started_at = now() - interval '10 minutes' WHERE tenant_id = $1 AND id = $2`, tntID, opLateID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	drainFail502 = true
	activeRuns = 1
	mu.Unlock()
	errLateTimeout := ctrl.Advance(ctx, tntID, opLateID)
	if !errors.As(errLateTimeout, &snoozeErr) {
		t.Fatalf("timed-out unacked Stop must stay pending (snooze), got err=%v", errLateTimeout)
	}
	var lateStatus, latePhase, lateNodeResult string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT status, phase, node_result FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opLateID).Scan(&lateStatus, &latePhase, &lateNodeResult)
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	drainingDuringUnacked := t3Draining
	mu.Unlock()
	if lateStatus != OpStatusRunning || latePhase != phaseAwaitStop || loadInst().State != string(domain.StateRestarting) || !drainingDuringUnacked || stopCalls.Load() != stopsBeforeLate+1 {
		t.Fatalf("unacked Stop timeout must NOT defer, reopen gate, leave await_stop, or re-send Stop: status=%s phase=%s state=%s draining=%v stops=%d",
			lateStatus, latePhase, loadInst().State, drainingDuringUnacked, stopCalls.Load()-stopsBeforeLate)
	}
	// 迟到的异步 Stop 成功回报抵达：因仍处于 running + await_stop，RecordProviderResult 必须被接受且推进到 phaseEnsure。
	if err := ctrl.RecordProviderResult(ctx, lateAttemptID, nil); err != nil {
		t.Fatalf("RecordProviderResult late ok: %v", err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT node_result FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opLateID).Scan(&lateNodeResult)
	}); err != nil {
		t.Fatal(err)
	}
	if lateNodeResult != "ok" {
		t.Fatalf("late Stop ack must not be discarded: node_result=%q, want ok", lateNodeResult)
	}
	if _, err := ctrl.step(ctx, tntID, opLateID); err != nil {
		t.Fatalf("step stopped() after late ok: %v", err)
	}
	var latePhaseAfter string
	var lateHolderLeft int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opLateID).Scan(&latePhaseAfter); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, lateHolder).Scan(&lateHolderLeft)
	}); err != nil {
		t.Fatal(err)
	}
	if latePhaseAfter != phaseEnsure || lateHolderLeft != 0 {
		t.Fatalf("late Stop ok must transition cleanly to %s and delete holder: phase=%q holderLeft=%d", phaseEnsure, latePhaseAfter, lateHolderLeft)
	}

	// 2n) 迟到异步 Stop 回报 error 路径：收到 error 后清除 unacked_stop_attempt，随后在排空返回 HTTP 502 + active_runs=1 时安全延期并重开门闸。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, opLateID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	lastStopAttemptID = ""
	mu.Unlock()
	restartedLateErr, appliedLateErr, errLateErr := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 161, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errLateErr != nil || !restartedLateErr || !appliedLateErr {
		t.Fatalf("late-stop-error auto-restart submit failed: restarted=%v applied=%v err=%v", restartedLateErr, appliedLateErr, errLateErr)
	}
	var opLateErrID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opLateErrID)
	}); err != nil {
		t.Fatal(err)
	}
	stopsBeforeLateErr := stopCalls.Load()
	if err := ctrl.Advance(ctx, tntID, opLateErrID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch async Stop for late-error test: %v", err)
	}
	mu.Lock()
	lateErrAttemptID := lastStopAttemptID
	mu.Unlock()
	// 迟到的异步 Stop 明确回报未受理（CodeStopNotDispatched）-> 先进入 phaseStop，再由下一次探测在 HTTP 502 + active_runs=1 下安全延期并打开门闸。
	if err := ctrl.RecordProviderResult(ctx, lateErrAttemptID, fmt.Errorf("%w: sandbox rejected before pause", provider.ErrStopNotDispatched)); err != nil {
		t.Fatalf("RecordProviderResult late error: %v", err)
	}
	if err := ctrl.Advance(ctx, tntID, opLateErrID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("Advance after late Stop error: %v", err)
	}
	mu.Lock()
	drainFail502 = true
	activeRuns = 1
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, opLateErrID); err != nil {
		t.Fatalf("Advance defer after reconciled Stop error: %v", err)
	}
	mu.Lock()
	drainFail502 = false
	drainingAfterLateErr := t3Draining
	mu.Unlock()
	if stopCalls.Load() != stopsBeforeLateErr+1 || loadInst().State != string(domain.StateRunning) || drainingAfterLateErr {
		t.Fatalf("after reconciled Stop error must defer without extra Stop and release gate: stops=%d state=%s draining=%v",
			stopCalls.Load()-stopsBeforeLateErr, loadInst().State, drainingAfterLateErr)
	}

	// 2o) v27 P1-1a 回归（不确定同步错误如 RPC 回执超时绝不清 unacked_stop_attempt）：
	// Provider.Stop 返回不携带 ErrStopNotDispatched 的超时错误（模拟 Gateway 已投递 Stop 但 RPC 回执超时）：
	// 控制器必须留在 await_stop、保持 restarting 与排空门闸关闭；即使下一次排空返回 HTTP 502 也不得提前重开门闸，
	// 随后迟到的 RecordProviderResult(nil) 必须写入 node_result='ok' 并收敛到 phaseEnsure。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	stopErr = context.DeadlineExceeded
	lastStopAttemptID = ""
	mu.Unlock()
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	restartedAmbSync, appliedAmbSync, errAmbSync := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 162, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errAmbSync != nil || !restartedAmbSync || !appliedAmbSync {
		t.Fatalf("ambiguous-sync auto-restart submit failed: restarted=%v applied=%v err=%v", restartedAmbSync, appliedAmbSync, errAmbSync)
	}
	var opAmbSyncID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opAmbSyncID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opAmbSyncID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("ambiguous sync timeout Stop: %v", err)
	}
	mu.Lock()
	ambSyncAttemptID := lastStopAttemptID
	stopErr = nil
	drainFail502 = true
	activeRuns = 1
	mu.Unlock()
	// 模拟超时后排空返回 HTTP 502：不得提前重开门闸或离开 await_stop。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase_started_at = now() - interval '10 minutes' WHERE tenant_id = $1 AND id = $2`, tntID, opAmbSyncID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opAmbSyncID); !errors.As(err, &snoozeErr) {
		t.Fatalf("ambiguous sync timeout must stay pending on HTTP 502, got err=%v", err)
	}
	mu.Lock()
	drainingAmbSync := t3Draining
	drainFail502 = false
	mu.Unlock()
	if loadInst().State != string(domain.StateRestarting) || !drainingAmbSync {
		t.Fatalf("ambiguous sync timeout MUST NOT reopen gate or mark running: state=%s draining=%v", loadInst().State, drainingAmbSync)
	}
	if err := ctrl.RecordProviderResult(ctx, ambSyncAttemptID, nil); err != nil {
		t.Fatalf("late ok after ambiguous sync timeout: %v", err)
	}
	var ambSyncNodeRes string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT node_result FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opAmbSyncID).Scan(&ambSyncNodeRes)
	}); err != nil {
		t.Fatal(err)
	}
	if ambSyncNodeRes != "ok" {
		t.Fatalf("late ok after ambiguous sync timeout must update 1 row (node_result=ok), got %q", ambSyncNodeRes)
	}
	if _, err := ctrl.step(ctx, tntID, opAmbSyncID); err != nil {
		t.Fatalf("step stopped() after late ok on ambiguous sync timeout: %v", err)
	}

	// 2p) v27 P1-1b 回归（不确定异步错误如 E2B /pause 后查状态报错，绝不清 unacked_stop_attempt）：
	// 异步回报不含 CodeStopNotDispatched 的错误后，HTTP 502 绝不得提前重开门闸；下一次只读探测确认原沙箱已暂停即收敛至 phaseEnsure。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, opAmbSyncID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	lastStopAttemptID = ""
	mu.Unlock()
	restartedAmbAsync, appliedAmbAsync, errAmbAsync := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 163, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errAmbAsync != nil || !restartedAmbAsync || !appliedAmbAsync {
		t.Fatalf("ambiguous-async auto-restart submit failed: restarted=%v applied=%v err=%v", restartedAmbAsync, appliedAmbAsync, errAmbAsync)
	}
	var opAmbAsyncID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opAmbAsyncID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opAmbAsyncID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch Stop for ambiguous async error test: %v", err)
	}
	mu.Lock()
	ambAsyncAttemptID := lastStopAttemptID
	mu.Unlock()
	if err := ctrl.RecordProviderResult(ctx, ambAsyncAttemptID, errors.New("e2b: status poll failed after pause")); err != nil {
		t.Fatalf("RecordProviderResult ambiguous async error: %v", err)
	}
	// 推进 awaitNode -> phaseStop（但 unacked_stop_attempt 保持非零）。
	if err := ctrl.Advance(ctx, tntID, opAmbAsyncID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("Advance after ambiguous async error: %v", err)
	}
	mu.Lock()
	drainFail502 = true
	activeRuns = 1
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, opAmbAsyncID); !errors.As(err, &snoozeErr) {
		t.Fatalf("ambiguous async Stop error must stay pending on HTTP 502 instead of deferring, got err=%v", err)
	}
	mu.Lock()
	drainingAmbAsync := t3Draining
	drainFail502 = false
	mu.Unlock()
	if loadInst().State != string(domain.StateRestarting) || !drainingAmbAsync {
		t.Fatalf("ambiguous async Stop error MUST NOT reopen gate or mark running: state=%s draining=%v", loadInst().State, drainingAmbAsync)
	}
	// 下一次只读探测确认原沙箱已暂停 -> 继续幂等 Stop 并推进到 stopped() -> phaseEnsure。
	inspectKnown.Store(true)
	inspectStopped.Store(true)
	if err := ctrl.Advance(ctx, tntID, opAmbAsyncID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("Advance after provider confirms paused: %v", err)
	}
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	mu.Lock()
	ambAsyncRetryAttemptID := lastStopAttemptID
	mu.Unlock()
	if err := ctrl.RecordProviderResult(ctx, ambAsyncRetryAttemptID, nil); err != nil {
		t.Fatalf("RecordProviderResult ok after provider confirmed paused: %v", err)
	}
	if _, err := ctrl.step(ctx, tntID, opAmbAsyncID); err != nil {
		t.Fatalf("step stopped() after ambiguous async error recovery: %v", err)
	}

	// 2q) v27 P1-2 回归（控制面在持久化 BeginOperationCommand + unacked_stop_attempt=1 后、实际派发 Stop 前退出）：
	// 恢复时 Provider 报告实例仍在运行且活体 Runtime 已排空空闲，awaitNode 超时后必须按原 AttemptID 补发 Stop（0 -> 1 次调用），
	// 避免永久卡在 await_stop。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, opAmbAsyncID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	lastStopAttemptID = ""
	mu.Unlock()
	restartedPersistCrash, appliedPersistCrash, errPersistCrash := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 164, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errPersistCrash != nil || !restartedPersistCrash || !appliedPersistCrash {
		t.Fatalf("crash-before-dispatch auto-restart submit failed: restarted=%v applied=%v err=%v", restartedPersistCrash, appliedPersistCrash, errPersistCrash)
	}
	var opCrashID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opCrashID); err != nil {
			return err
		}
		// 精确模拟 BeginOperationCommand + SetCapabilityDrainHolderUnackedStopAttempt(1) 已提交，但在调用 p.Stop 之前进程退出（0 次 Stop 调用）。
		if _, err := tx.Exec(ctx, `
			UPDATE operations
			SET phase = $3, status = 'running', attempts = 1, max_dispatched_attempt = 1, phase_attempts = 1,
			    node_result = '', phase_started_at = now() - interval '10 minutes'
			WHERE tenant_id = $1 AND id = $2
		`, tntID, opCrashID, phaseAwaitStop); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE capability_drain_holders SET unacked_stop_attempt = 1 WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, opCrashID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stopsBeforeCrashRecovery := stopCalls.Load()
	inspectKnown.Store(true)
	inspectStopped.Store(false)
	if err := ctrl.Advance(ctx, tntID, opCrashID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("recovery Advance after crash-before-dispatch: %v", err)
	}
	inspectKnown.Store(false)
	mu.Lock()
	recoveredAttemptID := lastStopAttemptID
	mu.Unlock()
	wantAttemptID := opCrashID + ".2"
	if stopCalls.Load() != stopsBeforeCrashRecovery+1 || recoveredAttemptID != wantAttemptID {
		t.Fatalf("crash-before-dispatch recovery must advance and redispatch new AttemptID %q: stops=%d attempt=%q",
			wantAttemptID, stopCalls.Load()-stopsBeforeCrashRecovery, recoveredAttemptID)
	}
	if err := ctrl.RecordProviderResult(ctx, recoveredAttemptID, nil); err != nil {
		t.Fatalf("RecordProviderResult ok after crash recovery redispatch: %v", err)
	}
	if _, err := ctrl.step(ctx, tntID, opCrashID); err != nil {
		t.Fatalf("step stopped() after crash recovery: %v", err)
	}
	var crashPhaseAfter string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opCrashID).Scan(&crashPhaseAfter)
	}); err != nil {
		t.Fatal(err)
	}
	if crashPhaseAfter != phaseEnsure {
		t.Fatalf("crash-before-dispatch recovery must converge to %s, got %q", phaseEnsure, crashPhaseAfter)
	}

	// 2r) v28 P1-2 回归（未决 Stop 在最后一次重试遇到不确定异步错误且 Provider 状态未知时，绝不可因重试耗尽转入 failed 并重开排空门闸）：
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, opCrashID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	stopErr = nil
	lastStopAttemptID = ""
	mu.Unlock()
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	restartedExhaustAmb, appliedExhaustAmb, errExhaustAmb := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 165, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errExhaustAmb != nil || !restartedExhaustAmb || !appliedExhaustAmb {
		t.Fatalf("exhaust-ambiguous auto-restart submit failed: restarted=%v applied=%v err=%v", restartedExhaustAmb, appliedExhaustAmb, errExhaustAmb)
	}
	var opExhaustAmbID, exhaustAmbHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opExhaustAmbID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, opExhaustAmbID).Scan(&exhaustAmbHolder)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opExhaustAmbID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch Stop for exhaust-ambiguous test: %v", err)
	}
	mu.Lock()
	exhaustAmbAttemptID := lastStopAttemptID
	mu.Unlock()
	// 设为最后一次重试（phase_attempts = MaxAttempts），回报不确定异步错误，Provider 状态未知。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase_attempts = $3 WHERE tenant_id = $1 AND id = $2`, tntID, opExhaustAmbID, ctrl.o.MaxAttempts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.RecordProviderResult(ctx, exhaustAmbAttemptID, errors.New("e2b: poll error after pause")); err != nil {
		t.Fatalf("RecordProviderResult ambiguous error on final attempt: %v", err)
	}
	if err := ctrl.Advance(ctx, tntID, opExhaustAmbID); !errors.As(err, &snoozeErr) {
		t.Fatalf("ambiguous error on final attempt must keep retrying (snooze) instead of failing, got err=%v", err)
	}
	var exhaustHolderRestartOp string
	var exhaustHolderUnacked int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT restart_op_id, unacked_stop_attempt FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, exhaustAmbHolder).Scan(&exhaustHolderRestartOp, &exhaustHolderUnacked)
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	drainingAfterExhaustAmb := t3Draining
	mu.Unlock()
	if loadInst().State != string(domain.StateRestarting) || !drainingAfterExhaustAmb || exhaustHolderRestartOp != opExhaustAmbID || exhaustHolderUnacked <= 0 {
		t.Fatalf("unresolved Stop at MaxAttempts MUST stay restarting with bound holder and closed gate: state=%s draining=%v op=%q unacked=%d",
			loadInst().State, drainingAfterExhaustAmb, exhaustHolderRestartOp, exhaustHolderUnacked)
	}

	// 2s) v28 P1-3 回归（第 1 次 Stop 不确定失败后，第 2 次重试被明确拒绝 ErrStopNotDispatched，绝不可抹去第 1 次的不确定性）：
	// 当前 opExhaustAmbID 已处于 phaseStop 且 unacked_stop_attempt = 1；让第 2 次派发返回 ErrStopNotDispatched，
	// 再在排空接口返回 HTTP 502 时推进：必须保持 restarting 且 gate 关闭（绝不可回写 running 或打开门闸）。
	mu.Lock()
	activeRuns = 0
	stopErr = fmt.Errorf("%w: gateway explicitly offline on retry 2", provider.ErrStopNotDispatched)
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, opExhaustAmbID); !errors.As(err, &snoozeErr) {
		t.Fatalf("rejected retry 2 after unresolved attempt 1 must snooze, got err=%v", err)
	}
	var unackedAfterRejectedRetry int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT unacked_stop_attempt FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, exhaustAmbHolder).Scan(&unackedAfterRejectedRetry)
	}); err != nil {
		t.Fatal(err)
	}
	if unackedAfterRejectedRetry != 1 {
		t.Fatalf("rejected retry 2 MUST NOT erase earlier unresolved attempt 1: unacked_stop_attempt=%d, want 1", unackedAfterRejectedRetry)
	}
	mu.Lock()
	stopErr = nil
	drainFail502 = true
	activeRuns = 1
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, opExhaustAmbID); !errors.As(err, &snoozeErr) {
		t.Fatalf("HTTP 502 after rejected retry 2 (with unresolved attempt 1) must stay pending, got err=%v", err)
	}
	mu.Lock()
	drainingAfterRejectedRetry := t3Draining
	drainFail502 = false
	mu.Unlock()
	if loadInst().State != string(domain.StateRestarting) || !drainingAfterRejectedRetry {
		t.Fatalf("HTTP 502 with earlier unresolved attempt 1 MUST NOT reopen gate or mark running: state=%s draining=%v",
			loadInst().State, drainingAfterRejectedRetry)
	}

	// 2t) v28 P1-4a 回归（超时恢复的活体空闲探测期间并发到达成功回报 ok：TouchOperationPhaseStartedAt 返回 0 行，绝不补发第二次 Stop）：
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, exhaustAmbHolder); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, opExhaustAmbID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	stopErr = nil
	lastStopAttemptID = ""
	mu.Unlock()
	restartedRaceAck, appliedRaceAck, errRaceAck := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 166, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errRaceAck != nil || !restartedRaceAck || !appliedRaceAck {
		t.Fatalf("race-ack auto-restart submit failed: restarted=%v applied=%v err=%v", restartedRaceAck, appliedRaceAck, errRaceAck)
	}
	var opRaceAckID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opRaceAckID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opRaceAckID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch Stop for race-ack test: %v", err)
	}
	mu.Lock()
	raceAckAttemptID := lastStopAttemptID
	mu.Unlock()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase_started_at = now() - interval '10 minutes' WHERE tenant_id = $1 AND id = $2`, tntID, opRaceAckID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stopsBeforeRaceAck := stopCalls.Load()
	var injectedAckOnce sync.Once
	mu.Lock()
	onBeforeDrain = func(string) {
		injectedAckOnce.Do(func() {
			// 在 timeout 空闲探测期间并发写入迟到的 Stop 成功回报。
			_ = ctrl.RecordProviderResult(ctx, raceAckAttemptID, nil)
		})
	}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		onBeforeDrain = nil
		mu.Unlock()
	})
	// Advance 先执行 awaitNode（TouchOperationPhaseStartedAt 返回 0 行 -> proceed，绝不补发 Stop），
	// 随后紧接的下一次 step 读到 node_result='ok' 进入 stopped() -> phaseEnsure。
	if _, err := ctrl.step(ctx, tntID, opRaceAckID); err != nil {
		t.Fatalf("step timeout probe with concurrent ok ack: %v", err)
	}
	mu.Lock()
	onBeforeDrain = nil
	mu.Unlock()
	if stopCalls.Load() != stopsBeforeRaceAck {
		t.Fatalf("concurrent ok ack during timeout probe MUST NOT dispatch a second Stop: stops=%d->%d", stopsBeforeRaceAck, stopCalls.Load())
	}
	if _, err := ctrl.step(ctx, tntID, opRaceAckID); err != nil {
		t.Fatalf("step stopped() after concurrent ok ack: %v", err)
	}
	var raceAckPhase string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opRaceAckID).Scan(&raceAckPhase)
	}); err != nil {
		t.Fatal(err)
	}
	if raceAckPhase != phaseEnsure {
		t.Fatalf("after concurrent ok ack must transition to %s, got %q", phaseEnsure, raceAckPhase)
	}

	// 2u) v29 P1-1 回归（首次 Stop op.1 未获回执，超时恢复递增分配新编号 op.2 补发；
	// 当 op.2 异步回报 STOP_NOT_DISPATCHED 时，unacked_stop_attempt 必须保持为 1，绝不可清零并在随后排空 502 时重开 T3 门闸）：
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, opRaceAckID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	stopErr = nil
	lastStopAttemptID = ""
	mu.Unlock()
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	restartedRedispatchReject, appliedRedispatchReject, errRedispatchReject := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 167, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errRedispatchReject != nil || !restartedRedispatchReject || !appliedRedispatchReject {
		t.Fatalf("redispatch-reject auto-restart submit failed: restarted=%v applied=%v err=%v", restartedRedispatchReject, appliedRedispatchReject, errRedispatchReject)
	}
	var opRedispatchID, redispatchHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opRedispatchID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, opRedispatchID).Scan(&redispatchHolder)
	}); err != nil {
		t.Fatal(err)
	}
	// 首次派发 op.1（无回执）。
	if err := ctrl.Advance(ctx, tntID, opRedispatchID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch initial Stop op.1: %v", err)
	}
	// 验证跨副本 Stop 围栏 IsStopAttemptActive 在活跃 await_stop 期间为 true。
	if active, err := ctrl.IsStopAttemptActive(ctx, tntID, opRedispatchID+".1"); err != nil || !active {
		t.Fatalf("IsStopAttemptActive(op.1) = (%v, %v), want (true, nil)", active, err)
	}
	// 超时恢复补发新尝试 op.2。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase_started_at = now() - interval '10 minutes' WHERE tenant_id = $1 AND id = $2`, tntID, opRedispatchID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opRedispatchID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("timeout recovery redispatch Stop op.2: %v", err)
	}
	mu.Lock()
	redispatchedAttemptID := lastStopAttemptID
	mu.Unlock()
	if redispatchedAttemptID != opRedispatchID+".2" {
		t.Fatalf("timeout recovery must allocate fresh AttemptID %s.2, got %q", opRedispatchID, redispatchedAttemptID)
	}
	// 旧 op.1 在跨副本围栏下立即失效（attempts 已推进至 2）。
	if active, err := ctrl.IsStopAttemptActive(ctx, tntID, opRedispatchID+".1"); err != nil || active {
		t.Fatalf("IsStopAttemptActive(stale op.1) = (%v, %v), want (false, nil)", active, err)
	}
	// 第二次补发 op.2 异步回报 STOP_NOT_DISPATCHED：绝不可清除首次 op.1 的 unacked_stop_attempt=1！
	if err := ctrl.RecordProviderResult(ctx, redispatchedAttemptID, fmt.Errorf("%w: second executor offline", provider.ErrStopNotDispatched)); err != nil {
		t.Fatalf("RecordProviderResult STOP_NOT_DISPATCHED for op.2: %v", err)
	}
	if err := ctrl.Advance(ctx, tntID, opRedispatchID); !errors.As(err, &snoozeErr) {
		t.Fatalf("advance after op.2 STOP_NOT_DISPATCHED must snooze in phaseStop, got err=%v", err)
	}
	var unackedAfterRedispatchReject int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT unacked_stop_attempt FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, redispatchHolder).Scan(&unackedAfterRedispatchReject)
	}); err != nil {
		t.Fatal(err)
	}
	if unackedAfterRedispatchReject != 1 {
		t.Fatalf("rejected redispatch op.2 MUST NOT clear first attempt unacked_stop_attempt: got %d, want 1", unackedAfterRedispatchReject)
	}
	mu.Lock()
	drainFail502 = true
	activeRuns = 1
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, opRedispatchID); !errors.As(err, &snoozeErr) {
		t.Fatalf("drain 502 after rejected redispatch must stay pending, got err=%v", err)
	}
	mu.Lock()
	drainingAfterRedispatch502 := t3Draining
	drainFail502 = false
	mu.Unlock()
	if loadInst().State != string(domain.StateRestarting) || !drainingAfterRedispatch502 {
		t.Fatalf("drain 502 after rejected redispatch MUST NOT reopen gate or mark running: state=%s draining=%v",
			loadInst().State, drainingAfterRedispatch502)
	}

	// 2v) v29 P1-3 回归（节点实际停机但 OperationResult 丢失且 Provider 无 StopStateInspector）：
	// 无标签 actual_state='stopped' 不会盲目跳过确认，而节点对账写入与本次 Stop 绑定的 [stopped_attempt=<op>.1] 后必须立即收敛至 phaseEnsure。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, redispatchHolder); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, opRedispatchID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', actual_state = 'running', actual_detail = '', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	stopErr = nil
	lastStopAttemptID = ""
	mu.Unlock()
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	restartedNodeTag, appliedNodeTag, errNodeTag := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 168, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errNodeTag != nil || !restartedNodeTag || !appliedNodeTag {
		t.Fatalf("node-tag auto-restart submit failed: restarted=%v applied=%v err=%v", restartedNodeTag, appliedNodeTag, errNodeTag)
	}
	var opNodeTagID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opNodeTagID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opNodeTagID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch Stop for node-tag test: %v", err)
	}
	// 容器已停机导致 Runtime 不可达（用 drainFail502 阻止空闲补发），先写入无标签 stopped：仍停在 await_stop。
	mu.Lock()
	drainFail502 = true
	mu.Unlock()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET phase_started_at = now() - interval '10 minutes' WHERE tenant_id = $1 AND id = $2`, tntID, opNodeTagID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state = 'stopped', actual_detail = 'Stopped', actual_state_changed_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opNodeTagID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("advance with untagged stopped: %v", err)
	}
	var nodeTagPhaseUntagged string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opNodeTagID).Scan(&nodeTagPhaseUntagged)
	}); err != nil {
		t.Fatal(err)
	}
	if nodeTagPhaseUntagged != phaseAwaitStop {
		t.Fatalf("untagged actual_state=stopped must remain in %s, got %q", phaseAwaitStop, nodeTagPhaseUntagged)
	}
	// 节点重连对账上报与本次 Stop 绑定的标签 Stopped: [stopped_attempt=<op>.1] -> 立即收敛至 phaseEnsure。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state = 'stopped', actual_detail = $3, actual_state_changed_at = now() WHERE tenant_id = $1 AND id = $2`,
			tntID, instID, provider.FormatStopAttemptDetail(opNodeTagID+".1", ""))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, opNodeTagID); err != nil {
		t.Fatalf("step with attempt-tagged stopped reconcile: %v", err)
	}
	var nodeTagPhaseAfter string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opNodeTagID).Scan(&nodeTagPhaseAfter)
	}); err != nil {
		t.Fatal(err)
	}
	if nodeTagPhaseAfter != phaseEnsure {
		t.Fatalf("attempt-tagged stopped reconcile must converge to %s, got %q", phaseEnsure, nodeTagPhaseAfter)
	}

	// 2w) v30 P1-2 回归（同一 operation 的 Stop .1 → Ensure .2 → Stop .3）：
	// Ensure 已派发过（ensure_dispatched=true）后，数据库里残留的 .1 标签绝不可确认 .3 并将操作置为 succeeded。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE operations
			SET phase = $3, status = 'running', attempts = 3, max_dispatched_attempt = 3,
			    ensure_dispatched = true, node_result = '', phase_started_at = now()
			WHERE tenant_id = $1 AND id = $2
		`, tntID, opNodeTagID, phaseAwaitStop); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET desired_state = 'stopped', actual_state = 'stopped', actual_detail = $3
			WHERE tenant_id = $1 AND id = $2
		`, tntID, instID, provider.FormatStopAttemptDetail(opNodeTagID+".1", ""))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, opNodeTagID); err != nil {
		t.Fatalf("step Stop .3 with stale .1 tag: %v", err)
	}
	var opAfterStaleTagStatus, opAfterStaleTagPhase string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT status, phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opNodeTagID).Scan(&opAfterStaleTagStatus, &opAfterStaleTagPhase)
	}); err != nil {
		t.Fatal(err)
	}
	if opAfterStaleTagStatus != OpStatusRunning || opAfterStaleTagPhase != phaseAwaitStop {
		t.Fatalf("stale .1 tag after Ensure .2 MUST NOT confirm Stop .3: status=%q phase=%q, want running/%s",
			opAfterStaleTagStatus, opAfterStaleTagPhase, phaseAwaitStop)
	}
	// 2x) v30 P1-4 回归（await_stop_with_pending_session_revoke 阶段下 IsStopAttemptActive 必须返回 true）。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase = $3 WHERE tenant_id = $1 AND id = $2`, tntID, opNodeTagID, phaseAwaitStopPendingRevoke)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if active, err := ctrl.IsStopAttemptActive(ctx, tntID, opNodeTagID+".3"); err != nil || !active {
		t.Fatalf("IsStopAttemptActive in %s = (%v, %v), want (true, nil)", phaseAwaitStopPendingRevoke, active, err)
	}

	// 2y) v30 P1-7 回归（首次 Stop 派发前因运行已更换返回 STALE_STOP）：
	// 必须精确清除当前 attempt 对应的 unacked_stop_attempt（1 -> 0），避免永久卡在 phase=stop, unacked_stop_attempt=1。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND id = $2`, tntID, opNodeTagID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', actual_state = 'running', actual_detail = '', capability_platform_restarted_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	stopErr = nil
	lastStopAttemptID = ""
	mu.Unlock()
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	restartedStaleStop, appliedStaleStop, errStaleStop := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 169, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errStaleStop != nil || !restartedStaleStop || !appliedStaleStop {
		t.Fatalf("stale-stop auto-restart submit failed: restarted=%v applied=%v err=%v", restartedStaleStop, appliedStaleStop, errStaleStop)
	}
	var opStaleStopID, staleStopHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opStaleStopID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, opStaleStopID).Scan(&staleStopHolder)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opStaleStopID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch Stop for STALE_STOP test: %v", err)
	}
	if err := ctrl.RecordProviderResult(ctx, opStaleStopID+".1", provider.ErrStaleStop); err != nil {
		t.Fatalf("RecordProviderResult STALE_STOP: %v", err)
	}
	if err := ctrl.Advance(ctx, tntID, opStaleStopID); !errors.As(err, &snoozeErr) {
		t.Fatalf("advance after STALE_STOP must move back to phaseStop, got err=%v", err)
	}
	var unackedAfterStaleStop int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT unacked_stop_attempt FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, staleStopHolder).Scan(&unackedAfterStaleStop)
	}); err != nil {
		t.Fatal(err)
	}
	if unackedAfterStaleStop != 0 {
		t.Fatalf("pre-mutation STALE_STOP on attempt 1 MUST clear unacked_stop_attempt to 0, got %d", unackedAfterStaleStop)
	}

	// 2z) v30 P1-1b 回归（支持 RunInspector 的 Provider 在读取 CurrentRunID 超时时，控制器绝不可派发 ExpectedRunID 为空的 Stop）。
	prov.setRunInspector(func() (string, bool, bool, error) {
		return "", true, false, context.DeadlineExceeded
	})
	t.Cleanup(func() { prov.setRunInspector(nil) })
	stopsBeforeRunErr := stopCalls.Load()
	if err := ctrl.Advance(ctx, tntID, opStaleStopID); !errors.As(err, &snoozeErr) {
		t.Fatalf("Advance while CurrentRunID times out must snooze without dispatching Stop, got err=%v", err)
	}
	if stopCalls.Load() != stopsBeforeRunErr {
		t.Fatalf("CurrentRunID timeout MUST NOT dispatch unfenced Stop: stops=%d->%d", stopsBeforeRunErr, stopCalls.Load())
	}

	// 2aa) v31 P1-2a 回归（Router.CurrentRunID 在查找目标失败返回 supported=false, err!=nil 时，同样必须拒绝无围栏 Stop）。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase_attempts = 0 WHERE tenant_id = $1 AND id = $2`, tntID, opStaleStopID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	prov.setRunInspector(func() (string, bool, bool, error) {
		return "", false, false, errors.New("sandbox target lookup failed")
	})
	stopsBeforeLookupErr := stopCalls.Load()
	if err := ctrl.Advance(ctx, tntID, opStaleStopID); !errors.As(err, &snoozeErr) {
		t.Fatalf("Advance when CurrentRunID returns supported=false+err must snooze, got err=%v", err)
	}
	if stopCalls.Load() != stopsBeforeLookupErr {
		t.Fatalf("CurrentRunID lookup error (supported=false, err!=nil) MUST NOT dispatch unfenced Stop: stops=%d->%d", stopsBeforeLookupErr, stopCalls.Load())
	}
	prov.setRunInspector(nil)

	// 2ab) v31 P2-1 回归（unacked_stop_attempt=0 且 CurrentRunID 连续失败达 MaxAttempts 次时，必须安全延期并释放排空门闸，绝不让健康 T3 永久停在排空态）。
	prov.setRunInspector(func() (string, bool, bool, error) {
		return "", true, false, errors.New("e2b api 503 unavailable")
	})
	stopsBeforeDeferRunErr := stopCalls.Load()
	// opStaleStopID 此时 phase_attempts 经过前两次失败已累加，直接推进至耗尽 MaxAttempts。
	for range ctrl.o.MaxAttempts + 1 {
		n, serr := ctrl.step(ctx, tntID, opStaleStopID)
		if serr != nil {
			t.Fatalf("step during persistent CurrentRunID failure: %v", serr)
		}
		if n.done {
			break
		}
	}
	if stopCalls.Load() != stopsBeforeDeferRunErr {
		t.Fatalf("persistent CurrentRunID failure must send 0 Stop calls, got %d", stopCalls.Load()-stopsBeforeDeferRunErr)
	}
	var runErrOpStatus, runErrOpCode string
	var runErrHolders int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT status, error_code FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opStaleStopID).Scan(&runErrOpStatus, &runErrOpCode); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, staleStopHolder).Scan(&runErrHolders)
	}); err != nil {
		t.Fatal(err)
	}
	if runErrOpStatus != OpStatusFailed || runErrOpCode != ReasonCapabilityRestartDeferred || runErrHolders != 0 {
		t.Fatalf("persistent CurrentRunID failure with unacked=0 must defer cleanly: status=%q code=%q holders=%d", runErrOpStatus, runErrOpCode, runErrHolders)
	}
	if got := loadInst(); got.State != "running" || !got.CapabilityRestartRequiredAt.Valid {
		t.Fatalf("instance after CurrentRunID defer: state=%q restart_required=%v, want running + true", got.State, got.CapabilityRestartRequiredAt.Valid)
	}
	mu.Lock()
	drainingAfterDefer := t3Draining
	mu.Unlock()
	if drainingAfterDefer {
		t.Fatal("persistent CurrentRunID failure defer must undrain healthy T3")
	}
	prov.setRunInspector(nil)

	// 2ac) v31 P1-1 + P3 回归（运行中实例完成快照后 runtime_run_op_id 更新为快照操作，但 last_ensure_op_id 保持上次 Ensure 的操作 ID；
	// 随后普通 OpStop 必须跳过 CurrentRunID 调用，并以 last_ensure_op_id 作为 ExpectedRunOpId 被真实 nodeagent.Agent 接受；
	// 同时验证无节点沙箱实例的普通 OpStop 不传 op_* 作为 ExpectedRunID）。
	opBoot := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opSnap := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opUserStop := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending','running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'starting', desired_state = 'running', node_id = $3, last_ensure_op_id = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID, nodID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'start', 'running', 'ensure', 'user')`, opBoot, tntID, prjID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// 通过真实 controller.sendEnsure 派发 Ensure，验证自动原子持久化 last_ensure_op_id = opBoot。
	if _, err := ctrl.step(ctx, tntID, opBoot); err != nil {
		t.Fatalf("step sendEnsure for opBoot: %v", err)
	}
	if got := loadInst(); !got.LastEnsureOpID.Valid || got.LastEnsureOpID.String != opBoot {
		t.Fatalf("sendEnsure must persist last_ensure_op_id=%q, got %+v", opBoot, got.LastEnsureOpID)
	}
	// 真实 nodeagent.Agent 执行 Ensure(opBoot.1)，记录 LastEnsureOpBase = opBoot。
	nodeFake := &integrationFakeDocker{instances: map[string]string{}}
	realNode := nodeagent.New(nodeFake, "test", logger)
	realNode.SetStateDir(t.TempDir())
	nodeCh := make(chan *tunnelv1.AgentMessage, 16)
	realNode.SetSender(integrationNodeSink{ch: nodeCh})
	realNode.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opBoot + ".1", InstanceId: instID, TenantId: tntID, Image: "img:1",
	}}})
	realNode.Wait()
	for len(nodeCh) > 0 {
		<-nodeCh
	}
	// 模拟运行中快照完成（phaseConfigure 推进 runtime_run_op_id = opSnap，但绝不改写 last_ensure_op_id）。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND id = $2`, tntID, opBoot); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'stopping', desired_state = 'stopped', runtime_run_op_id = $3, environment_id_run_op_id = $3 WHERE tenant_id = $1 AND id = $2`, tntID, instID, opSnap); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'stop', 'running', 'stop', 'user')`, opUserStop, tntID, prjID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := loadInst(); got.RuntimeRunOpID.String != opSnap || got.LastEnsureOpID.String != opBoot {
		t.Fatalf("after running snapshot: runtime_run_op_id=%q last_ensure_op_id=%q, want (%q, %q)",
			got.RuntimeRunOpID.String, got.LastEnsureOpID.String, opSnap, opBoot)
	}
	var runInspectorCalls atomic.Int32
	prov.setRunInspector(func() (string, bool, bool, error) {
		runInspectorCalls.Add(1)
		return "sb_unexpected", true, true, nil
	})
	if _, err := ctrl.step(ctx, tntID, opUserStop); err != nil {
		t.Fatalf("step ordinary OpStop after snapshot: %v", err)
	}
	if runInspectorCalls.Load() != 0 {
		t.Fatalf("ordinary OpStop must NOT call CurrentRunID (P3), got %d calls", runInspectorCalls.Load())
	}
	gotStopReq := prov.getLastStopReq()
	if gotStopReq.ExpectedRunID != opBoot {
		t.Fatalf("ordinary OpStop after snapshot sent ExpectedRunID=%q, want last_ensure_op_id=%q (NOT snapshot op %q)",
			gotStopReq.ExpectedRunID, opBoot, opSnap)
	}
	// 把控制器实际发出的 Stop 请求交付真实 nodeagent.Agent：必须返回 Ok=true 并停掉容器，绝不报 STALE_STOP。
	realNode.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: gotStopReq.AttemptID, InstanceId: instID, GraceSeconds: 5, ExpectedRunOpId: gotStopReq.ExpectedRunID,
	}}})
	realNode.Wait()
	stopNodeMsg := <-nodeCh
	if res := stopNodeMsg.GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("real nodeagent rejected legitimate post-snapshot Stop: %+v", res)
	}
	if nodeFake.stateOf(instID) != docker.StateStopped {
		t.Fatalf("container after post-snapshot Stop = %q, want stopped", nodeFake.stateOf(instID))
	}
	// 同时验证云沙箱实例（node_id IS NULL）普通 OpStop 既不调用 CurrentRunID，也不把 op_* 传给 ExpectedRunID。
	opSandboxStop := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND id = $2`, tntID, opUserStop); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'stopping', desired_state = 'stopped', node_id = NULL, last_ensure_op_id = $3 WHERE tenant_id = $1 AND id = $2`, tntID, instID, opBoot); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'stop', 'running', 'stop', 'user')`, opSandboxStop, tntID, prjID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, opSandboxStop); err != nil {
		t.Fatalf("step ordinary sandbox OpStop: %v", err)
	}
	if runInspectorCalls.Load() != 0 {
		t.Fatalf("ordinary sandbox OpStop must NOT call CurrentRunID (P3), got %d calls", runInspectorCalls.Load())
	}
	if got := prov.getLastStopReq().ExpectedRunID; got != "" {
		t.Fatalf("ordinary sandbox OpStop must NOT pass node op_* as ExpectedRunID, got %q", got)
	}
	prov.setRunInspector(nil)

	// 2ad) v32 P1-3 + v31 P1-4 回归（非代次隔离沙箱 StopGenerationFenced=false 模拟 E2B/Daytona/OpenSandbox）：
	//   - 新入口 applyCapabilitySyncResult 绝不为非代次隔离沙箱排空或自动重启（避免崩溃前派发卡死与延迟 /pause 冲突），只标记 capability_restart_required_at；
	//   - 若存在历史遗留的 unacked_stop_attempt=1（例如旧版本遗留或中途降级）并收到 E2B 独立错误 ErrPauseSupersededRun，
	//     仍保留 unacked_stop_attempt=1、绝不叠加 Stop #2，待只读 IsStopped 确认 paused 后直接收敛至 phaseEnsure。
	prov.stopGenerationFenced.Store(false)
	inspectKnown.Store(true)
	inspectStopped.Store(false)
	runtimePaused.Store(false)
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	stopErr = nil
	mu.Unlock()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending','running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', node_id = NULL, capability_platform_restarted_at = NULL, capability_restart_required_at = NULL, capability_sync_revision = 0, runtime_run_op_id = $3, environment_id_run_op_id = $3 WHERE tenant_id = $1 AND id = $2`, tntID, instID, runOpID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	restartsBeforeUnfenced := countRestarts()
	restartedUnfenced, appliedUnfenced, errUnfenced := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 201, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errUnfenced != nil || restartedUnfenced || !appliedUnfenced {
		t.Fatalf("non-generation-fenced sandbox must NOT auto-restart: restarted=%v applied=%v err=%v", restartedUnfenced, appliedUnfenced, errUnfenced)
	}
	if countRestarts() != restartsBeforeUnfenced {
		t.Fatalf("non-generation-fenced sandbox must create 0 restart operations, got %d", countRestarts()-restartsBeforeUnfenced)
	}
	if got := loadInst(); got.State != "running" || !got.CapabilityRestartRequiredAt.Valid {
		t.Fatalf("non-generation-fenced sandbox must remain running with capability_restart_required_at set: state=%q restart_required=%v",
			got.State, got.CapabilityRestartRequiredAt.Valid)
	}
	mu.Lock()
	drainingUnfenced := t3Draining
	mu.Unlock()
	if drainingUnfenced {
		t.Fatal("non-generation-fenced sandbox must NOT drain T3")
	}
	// 验证在代次隔离沙箱（如 Vercel，StopGenerationFenced=true）上创建后若中途失去代次围栏并遗留 unacked=1，
	// 收到 ErrPauseSupersededRun 仍保持 unacked_stop_attempt=1、拒绝叠加 Stop #2，并在 IsStopped=paused 后直接收敛。
	prov.stopGenerationFenced.Store(true)
	restartedFenced, appliedFenced, errFenced := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 202, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errFenced != nil || !restartedFenced || !appliedFenced {
		t.Fatalf("generation-fenced sandbox auto-restart submit failed: restarted=%v applied=%v err=%v", restartedFenced, appliedFenced, errFenced)
	}
	var opUnfencedID, unfencedHolder string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opUnfencedID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT holder FROM capability_drain_holders WHERE tenant_id = $1 AND restart_op_id = $2`, tntID, opUnfencedID).Scan(&unfencedHolder)
	}); err != nil {
		t.Fatal(err)
	}
	stopsBeforeUnfenced := stopCalls.Load()
	if err := ctrl.Advance(ctx, tntID, opUnfencedID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch Stop #1 on fenced sandbox: %v", err)
	}
	if stopCalls.Load() != stopsBeforeUnfenced+1 {
		t.Fatalf("expected 1 Stop call on fenced sandbox, got %d", stopCalls.Load()-stopsBeforeUnfenced)
	}
	// 切换为非代次隔离状态以验证遗留 unacked=1 下的 ErrPauseSupersededRun 与防叠发保底路径。
	prov.stopGenerationFenced.Store(false)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase_started_at = now() - interval '1 hour' WHERE tenant_id = $1 AND id = $2`, tntID, opUnfencedID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Advance(ctx, tntID, opUnfencedID); !errors.As(err, &snoozeErr) {
		t.Fatalf("timed-out await_stop with lost generation fence must keep waiting, got err=%v", err)
	}
	if stopCalls.Load() != stopsBeforeUnfenced+1 {
		t.Fatalf("non-generation-fenced sandbox MUST NOT stack Stop #2 on timeout: stops=%d", stopCalls.Load()-stopsBeforeUnfenced)
	}
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	if err := ctrl.RecordProviderResult(ctx, opUnfencedID+".1", fmt.Errorf("%w (%s: sb2@new)", e2b.ErrPauseSupersededRun, instID)); err != nil {
		t.Fatalf("RecordProviderResult ErrPauseSupersededRun: %v", err)
	}
	if err := ctrl.Advance(ctx, tntID, opUnfencedID); !errors.As(err, &snoozeErr) {
		t.Fatalf("Advance after ErrPauseSupersededRun must snooze in phaseStop, got err=%v", err)
	}
	var unackedAfterSuperseded int
	var phaseAfterSuperseded string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opUnfencedID).Scan(&phaseAfterSuperseded); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT unacked_stop_attempt FROM capability_drain_holders WHERE tenant_id = $1 AND holder = $2`, tntID, unfencedHolder).Scan(&unackedAfterSuperseded)
	}); err != nil {
		t.Fatal(err)
	}
	if unackedAfterSuperseded != 1 || phaseAfterSuperseded != phaseStop {
		t.Fatalf("ErrPauseSupersededRun must keep unacked_stop_attempt=1 and phase=%q, got (%d, %q)", phaseStop, unackedAfterSuperseded, phaseAfterSuperseded)
	}
	inspectKnown.Store(true)
	inspectStopped.Store(true)
	if _, err := ctrl.step(ctx, tntID, opUnfencedID); err != nil {
		t.Fatalf("step sandbox after IsStopped=paused: %v", err)
	}
	var convergedPhase string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT phase FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opUnfencedID).Scan(&convergedPhase)
	}); err != nil {
		t.Fatal(err)
	}
	if convergedPhase != phaseEnsure || stopCalls.Load() != stopsBeforeUnfenced+1 {
		t.Fatalf("sandbox after paused must converge to %q with 1 total Stop, got phase=%q stops=%d",
			phaseEnsure, convergedPhase, stopCalls.Load()-stopsBeforeUnfenced)
	}
	inspectKnown.Store(false)
	inspectStopped.Store(false)
	prov.stopGenerationFenced.Store(true)

	// 2ae) v31 P1-6 回归（滚动升级混跑旧版 Node Agent：target_nodes.durable_stop_ack = false 时，
	// 绝不向旧节点调度自动能力重启，而是保留 capability_restart_required_at 提示）。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending','running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE target_nodes SET durable_stop_ack = false WHERE id = $1`, nodID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', node_id = $3, capability_platform_restarted_at = NULL, capability_restart_required_at = NULL, capability_sync_revision = 0, runtime_run_op_id = $4, environment_id_run_op_id = $4 WHERE tenant_id = $1 AND id = $2`, tntID, instID, nodID, runOpID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.WithScopeTx(context.Background(), store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE target_nodes SET durable_stop_ack = true WHERE id = $1`, nodID)
			return err
		})
	})
	restartsBeforeLegacyNode := countRestarts()
	restartedLegacyNode, appliedLegacyNode, errLegacyNode := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 203, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errLegacyNode != nil || restartedLegacyNode || !appliedLegacyNode {
		t.Fatalf("legacy node (durable_stop_ack=false) must NOT auto-restart: restarted=%v applied=%v err=%v",
			restartedLegacyNode, appliedLegacyNode, errLegacyNode)
	}
	if countRestarts() != restartsBeforeLegacyNode {
		t.Fatalf("legacy node must create 0 auto-restart operations, got %d", countRestarts()-restartsBeforeLegacyNode)
	}
	if got := loadInst(); !got.CapabilityRestartRequiredAt.Valid || got.State != "running" {
		t.Fatalf("legacy node instance must stay running with capability_restart_required_at set: state=%q restart_required=%v",
			got.State, got.CapabilityRestartRequiredAt.Valid)
	}

	// 2af) v32 P1-1 回归（滚动升级混跑 N-1 worker 仅执行旧版 BeginOperationCommand 启动代次 B，未调用 SetInstanceLastEnsureOpID）：
	// PostgreSQL 触发器 og_operations_sync_last_ensure_op_trg 必须在同事务内自动将 agent_instances.last_ensure_op_id 推进到 B，
	// 随后新版用户 OpStop 携带 ExpectedRunID=B，被真实 nodeagent.Agent 正常接受（绝不因残留旧代次 A 报 STALE_STOP）。
	opGenA := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opGenB := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opStopAfterNMinus1 := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE target_nodes SET durable_stop_ack = true WHERE id = $1`, nodID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending','running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', node_id = $3, last_ensure_op_id = $4 WHERE tenant_id = $1 AND id = $2`, tntID, instID, nodID, opGenA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'start', 'running', 'ensure', 'user')`, opGenB, tntID, prjID, instID); err != nil {
			return err
		}
		// 精确执行 N-1（f9d5b303）原版 BeginOperationCommand SQL（不触碰 agent_instances 表）：
		_, err := tx.Exec(ctx, `
			UPDATE operations
			SET phase = 'await_ensure', status = 'running', worker_version = 2,
			    attempts = attempts + 1, phase_attempts = phase_attempts + 1,
			    max_dispatched_attempt = GREATEST(max_dispatched_attempt, attempts + 1),
			    ensure_dispatched = true, node_result = '', node_error = '',
			    phase_started_at = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = $2
		`, tntID, opGenB)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := loadInst(); !got.LastEnsureOpID.Valid || got.LastEnsureOpID.String != opGenB {
		t.Fatalf("N-1 BeginOperationCommand trigger must advance last_ensure_op_id to %q, got %+v", opGenB, got.LastEnsureOpID)
	}
	nodeFakeB := &integrationFakeDocker{instances: map[string]string{}}
	realNodeB := nodeagent.New(nodeFakeB, "test", logger)
	realNodeB.SetStateDir(t.TempDir())
	nodeChB := make(chan *tunnelv1.AgentMessage, 16)
	realNodeB.SetSender(integrationNodeSink{ch: nodeChB})
	realNodeB.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opGenA + ".1", InstanceId: instID, TenantId: tntID, Image: "img:1",
	}}})
	realNodeB.Wait()
	realNodeB.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opGenB + ".1", InstanceId: instID, TenantId: tntID, Image: "img:1",
	}}})
	realNodeB.Wait()
	for len(nodeChB) > 0 {
		<-nodeChB
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND id = $2`, tntID, opGenB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'stopping', desired_state = 'stopped' WHERE tenant_id = $1 AND id = $2`, tntID, instID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'stop', 'running', 'stop', 'user')`, opStopAfterNMinus1, tntID, prjID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, opStopAfterNMinus1); err != nil {
		t.Fatalf("step user OpStop after N-1 Ensure B: %v", err)
	}
	gotStopB := prov.getLastStopReq()
	if gotStopB.ExpectedRunID != opGenB {
		t.Fatalf("user OpStop after N-1 Ensure B sent ExpectedRunID=%q, want %q", gotStopB.ExpectedRunID, opGenB)
	}
	realNodeB.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: gotStopB.AttemptID, InstanceId: instID, GraceSeconds: 5, ExpectedRunOpId: gotStopB.ExpectedRunID,
	}}})
	realNodeB.Wait()
	if res := (<-nodeChB).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("real nodeagent rejected user Stop after N-1 Ensure B: %+v", res)
	}
	if nodeFakeB.stateOf(instID) != docker.StateStopped {
		t.Fatalf("container state after post-N-1 Stop = %q, want stopped", nodeFakeB.stateOf(instID))
	}

	// 2ag) v32 P1-2 回归（自动重启排队后、首次派发前节点降级 durable_stop_ack=false；以及 Gateway 在线会话实时拒收）：
	//   a) 节点在排入自动重启后、首次派发前把 target_nodes.durable_stop_ack 降为 false -> verifyAutoCapabilityRestartBeforeStop 立即延期并解除排空，0 次 Stop；
	//   b) 即使 PG 短暂仍为 true，但 Gateway 在线会话返回 ErrStopNotDispatched + ErrDurableStopAckRequired -> c.send 立即清空 unacked_stop_attempt、延期并解除排空。
	mu.Lock()
	activeRuns = 0
	t3Draining = false
	drainFail502 = false
	stopErr = nil
	mu.Unlock()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE target_nodes SET durable_stop_ack = true WHERE id = $1`, nodID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending','running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', node_id = $3, capability_platform_restarted_at = NULL, capability_restart_required_at = NULL, capability_sync_revision = 0, runtime_run_op_id = $4, environment_id_run_op_id = $4 WHERE tenant_id = $1 AND id = $2`, tntID, instID, nodID, runOpID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	restartedDowngrade, appliedDowngrade, errDowngrade := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 204, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errDowngrade != nil || !restartedDowngrade || !appliedDowngrade {
		t.Fatalf("schedule auto-restart before node downgrade failed: restarted=%v applied=%v err=%v", restartedDowngrade, appliedDowngrade, errDowngrade)
	}
	var opDowngradeID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opDowngradeID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE target_nodes SET durable_stop_ack = false WHERE id = $1`, nodID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stopsBeforeDowngrade := stopCalls.Load()
	if err := ctrl.Advance(ctx, tntID, opDowngradeID); err != nil {
		t.Fatalf("Advance after node downgraded before first dispatch: %v", err)
	}
	if stopCalls.Load() != stopsBeforeDowngrade {
		t.Fatalf("downgraded node before first dispatch MUST receive 0 Stop calls, got %d", stopCalls.Load()-stopsBeforeDowngrade)
	}
	if got := loadInst(); got.State != "running" || !got.CapabilityRestartRequiredAt.Valid {
		t.Fatalf("instance after pre-dispatch downgrade defer: state=%q restart_required=%v", got.State, got.CapabilityRestartRequiredAt.Valid)
	}
	mu.Lock()
	drainingAfterPreDowngrade := t3Draining
	mu.Unlock()
	if drainingAfterPreDowngrade {
		t.Fatal("pre-dispatch downgrade defer must undrain T3")
	}

	// b) PG 仍为 true 但 Gateway 在线会话已降级返回 ErrStopNotDispatched + ErrDurableStopAckRequired：
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE target_nodes SET durable_stop_ack = true WHERE id = $1`, nodID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', capability_platform_restarted_at = NULL, capability_restart_required_at = NULL, capability_sync_revision = 0 WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	restartedSessionRej, appliedSessionRej, errSessionRej := ctrl.applyCapabilitySyncResult(ctx, loadInst(), 205, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errSessionRej != nil || !restartedSessionRej || !appliedSessionRej {
		t.Fatalf("schedule auto-restart for live session rejection test failed: restarted=%v applied=%v err=%v", restartedSessionRej, appliedSessionRej, errSessionRej)
	}
	var opSessionRejID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND type = 'restart' ORDER BY created_at DESC LIMIT 1`, tntID, instID).Scan(&opSessionRejID)
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	stopErr = fmt.Errorf("%w: %w: %w", provider.ErrStopNotDispatched, tunnel.ErrExplicitRejection, tunnel.ErrDurableStopAckRequired)
	mu.Unlock()
	if err := ctrl.Advance(ctx, tntID, opSessionRejID); err != nil {
		t.Fatalf("Advance under live Gateway ErrDurableStopAckRequired rejection: %v", err)
	}
	mu.Lock()
	stopErr = nil
	drainingAfterSessionRej := t3Draining
	mu.Unlock()
	if !prov.getLastStopReq().RequireDurableStopAck {
		t.Fatal("automatic capability restart StopRequest MUST set RequireDurableStopAck=true")
	}
	if drainingAfterSessionRej {
		t.Fatal("live Gateway ErrDurableStopAckRequired rejection must immediately undrain T3")
	}
	if got := loadInst(); got.State != "running" || !got.CapabilityRestartRequiredAt.Valid {
		t.Fatalf("instance after live session rejection defer: state=%q restart_required=%v", got.State, got.CapabilityRestartRequiredAt.Valid)
	}

	// 2ah) v33 P1-1 (PG18) + P1-3 (PG18) 回归：
	//   a) N-1 旧版控制面执行 f9d5b303 UpdateNodeOnConnect 重连旧节点（更新 connected_at 但不写 durable_stop_ack_connected_at）：
	//      PG 触发器 og_target_nodes_sync_durable_stop_ack_trg 必须自动把 target_nodes.durable_stop_ack 复位为 false；
	//   b) 普通平台空闲重启（RestartIfIdle：无 capability_drain_holders 记录）在 durable_stop_ack=false 的旧节点上执行 Stop 时，
	//      StopRequest.RequireDurableStopAck 必须为 false（不触发能力清理重启的强制拒收，绝不把健康实例标为 failed）。
	t1 := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	t2 := time.Now().UTC().Truncate(time.Microsecond)
	var durableAfterV34, durableAfterNMinus1 bool
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.UpdateNodeOnConnect(ctx, sqlc.UpdateNodeOnConnectParams{
			ID: nodID, Hostname: "nod-1", AgentVersion: "0.2.0", Os: "linux", Arch: "amd64",
			Kernel: "6.8", FormFactor: "vm", Kvm: false, SandboxRuntimes: []string{"runc"},
			CgroupVersion: "2", Capacity: []byte(`{}`), ConnectedAt: pgtype.Timestamptz{Time: t1, Valid: true},
			Cluster: []byte(`{}`), External: []byte(`{}`), DurableStopAck: true,
		}); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT durable_stop_ack FROM target_nodes WHERE id = $1`, nodID).Scan(&durableAfterV34); err != nil {
			return err
		}
		// 精确执行 f9d5b303 原版 UpdateNodeOnConnect SQL（不含 durable_stop_ack 与 durable_stop_ack_connected_at）：
		if _, err := tx.Exec(ctx, `
			UPDATE target_nodes
			SET hostname = $2, agent_version = $3, os = $4, arch = $5, kernel = $6, form_factor = $7, kvm = $8,
			    sandbox_runtimes = $9, cgroup_version = $10, capacity = $11, connected_at = $12, last_heartbeat_at = $12,
			    cluster = $13, external = $14,
			    egress_policy_hash = '', node_settings_hash = '', firewall_healthy = false, firewall_status = 'unknown', firewall_sequence = 0,
			    updated_at = now()
			WHERE id = $1
		`, nodID, "nod-1", "0.1.0-nminus1", "linux", "amd64", "6.8", "vm", false, []string{"runc"}, "2", []byte(`{}`), t2, []byte(`{}`), []byte(`{}`)); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT durable_stop_ack FROM target_nodes WHERE id = $1`, nodID).Scan(&durableAfterNMinus1)
	}); err != nil {
		t.Fatal(err)
	}
	if !durableAfterV34 || durableAfterNMinus1 {
		t.Fatalf("N-1 UpdateNodeOnConnect trigger must reset durable_stop_ack from true to false: before=%v after=%v",
			durableAfterV34, durableAfterNMinus1)
	}

	// b) 普通平台空闲重启（RestartIfIdle，无 capability_drain_holders）在旧节点上必须设 RequireDurableStopAck=false。
	var idleRestartOpID string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending','running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE target_nodes SET firewall_healthy = true, firewall_status = 'healthy', durable_stop_ack = false WHERE id = $1`, nodID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', pinned = false, node_id = $3, last_active_at = now() - interval '2 hours' WHERE tenant_id = $1 AND id = $2`, tntID, instID, nodID); err != nil {
			return err
		}
		instRow, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tntID, ID: instID})
		if err != nil {
			return err
		}
		op, err := RestartIfIdle(ctx, q, tx, queue, instRow, time.Now().UTC())
		if err != nil {
			return err
		}
		if op == nil {
			return errors.New("expected RestartIfIdle to create restart operation")
		}
		idleRestartOpID = op.ID
		_, err = tx.Exec(ctx, `UPDATE operations SET status = 'running', phase = 'stop' WHERE tenant_id = $1 AND id = $2`, tntID, idleRestartOpID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, idleRestartOpID); err != nil {
		t.Fatalf("step ordinary RestartIfIdle on legacy node: %v", err)
	}
	if prov.getLastStopReq().RequireDurableStopAck {
		t.Fatal("ordinary platform RestartIfIdle (0 drain holders) MUST set RequireDurableStopAck=false so legacy nodes are not failed")
	}
	if got := loadInst(); got.State == "failed" {
		t.Fatalf("ordinary platform RestartIfIdle on legacy node must NOT mark instance failed, got state=%q", got.State)
	}

	// 2ai) v34 P1-3 (PG18) + P2-7 (PG18) + P2-9 (PG18) 回归：
	//   a) 升级前已运行的存量实例（last_ensure_op_id IS NULL，但 runtime_run_op_id 非空且节点已声明 durable_stop_ack=true）：
	//      providerStopGenerationFenced 必须返回 false，applyCapabilitySyncResult 保留手动重启提示且绝不派发 ExpectedRunID="" 的自动 Stop；
	//      即使已存在排队中的自动能力重启，进入 phaseStop 也必须安全延期且 0 次 Stop 派发；
	//   b) 旧连接 t1 迟到的 UpdateNodeInfo(session_connected_at=t1, durable_stop_ack=true) 以及无会话上下文的 UpdateNodeInfo
	//      均不可把新连接 t2 已清除的 durable_stop_ack 覆写回 true；
	//   c) PostgreSQL 触发器按实例单调递增 node_fence_seq，Ensure -> Stop -> Delete 派发的 FenceSeq 严格递增。
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending','running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE target_nodes SET durable_stop_ack = true, durable_stop_ack_connected_at = connected_at, firewall_healthy = true, firewall_status = 'healthy' WHERE id = $1`, nodID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET state = 'running', desired_state = 'running', node_id = $3,
			    last_ensure_op_id = NULL, runtime_run_op_id = $4,
			    capability_restart_required_at = NULL, capability_sync_revision = 900
			WHERE tenant_id = $1 AND id = $2
		`, tntID, instID, nodID, runOpID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	preUpgradeInst := loadInst()
	if preUpgradeInst.LastEnsureOpID.Valid {
		t.Fatalf("expected NULL last_ensure_op_id for pre-upgrade running instance, got %+v", preUpgradeInst.LastEnsureOpID)
	}
	if ctrl.providerStopGenerationFenced(ctx, preUpgradeInst) {
		t.Fatal("pre-upgrade running instance with NULL last_ensure_op_id must NOT be considered stop-generation-fenced")
	}
	stopsBeforePreUpgrade := stopCalls.Load()
	mu.Lock()
	t3Draining = false
	drainFail502 = false
	stopErr = nil
	mu.Unlock()
	restartedPre, appliedPre, errPre := ctrl.applyCapabilitySyncResult(ctx, preUpgradeInst, 901, []string{}, []string{}, ConfigOptions{MCPGateway: true, Undrain: true}, true)
	if errPre != nil || restartedPre || !appliedPre {
		t.Fatalf("applyCapabilitySyncResult on pre-upgrade instance: restarted=%v applied=%v err=%v", restartedPre, appliedPre, errPre)
	}
	if got := loadInst(); got.State != "running" || !got.CapabilityRestartRequiredAt.Valid {
		t.Fatalf("pre-upgrade running instance must defer to manual restart notice: state=%q restart_required=%v",
			got.State, got.CapabilityRestartRequiredAt.Valid)
	}
	if stopCalls.Load() != stopsBeforePreUpgrade {
		t.Fatalf("pre-upgrade running instance must NOT dispatch unfenced protected Stop: stop_calls=%d want %d",
			stopCalls.Load(), stopsBeforePreUpgrade)
	}
	// 同时直接验证若已有排队中的自动能力重启（holder 存在），在 last_ensure_op_id IS NULL 时进入 phaseStop 也必须安全延期、0 次 Stop 派发。
	opQueuedPre := ids.New(ids.Operation)
	holderQueuedPre := "cap-pre-" + ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
			VALUES ($1, $2, $3, $4, 'restart', 'running', 'stop', 'system')
		`, opQueuedPre, tntID, prjID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO capability_drain_holders (holder, tenant_id, instance_id, run_op_id, restart_op_id)
			VALUES ($1, $2, $3, $4, $5)
		`, holderQueuedPre, tntID, instID, runOpID, opQueuedPre); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'restarting', desired_state = 'running', capability_restart_required_at = NULL WHERE tenant_id = $1 AND id = $2`, tntID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, opQueuedPre); err != nil {
		t.Fatalf("step queued auto-restart on pre-upgrade instance: %v", err)
	}
	if stopCalls.Load() != stopsBeforePreUpgrade {
		t.Fatalf("queued auto-restart on pre-upgrade instance MUST NOT dispatch unfenced Stop: stop_calls=%d want %d",
			stopCalls.Load(), stopsBeforePreUpgrade)
	}
	if got := loadInst(); got.State != "running" || !got.CapabilityRestartRequiredAt.Valid {
		t.Fatalf("queued auto-restart on pre-upgrade instance must defer to running + manual notice: state=%q restart_required=%v",
			got.State, got.CapabilityRestartRequiredAt.Valid)
	}

	// b) PG18 UpdateNodeInfo 连接代次围栏（旧会话 t1 迟到的 NodeInfo 绝不恢复新会话 t2 的 durable_stop_ack=true）。
	var durableAfterStaleNodeInfo, durableAfterContextlessNodeInfo bool
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.UpdateNodeOnConnect(ctx, sqlc.UpdateNodeOnConnectParams{
			ID: nodID, Hostname: "nod-1", AgentVersion: "0.2.0", Os: "linux", Arch: "amd64",
			Kernel: "6.8", FormFactor: "vm", Kvm: false, SandboxRuntimes: []string{"runc"},
			CgroupVersion: "2", Capacity: []byte(`{}`), ConnectedAt: pgtype.Timestamptz{Time: t1, Valid: true},
			Cluster: []byte(`{}`), External: []byte(`{}`), DurableStopAck: true,
		}); err != nil {
			return err
		}
		// 模拟 N-1 旧节点于 t2 重连（触发器将 durable_stop_ack 置为 false）。
		if _, err := tx.Exec(ctx, `UPDATE target_nodes SET connected_at = $2, updated_at = now() WHERE id = $1`, nodID, t2); err != nil {
			return err
		}
		// 旧会话 t1 迟到的 NodeInfo：必须更新 0 行，durable_stop_ack 保持 false。
		rows, err := q.UpdateNodeInfo(ctx, sqlc.UpdateNodeInfoParams{
			ID: nodID, Hostname: "nod-1", AgentVersion: "0.2.0", Os: "linux", Arch: "amd64",
			Kernel: "6.8", FormFactor: "vm", Kvm: false, SandboxRuntimes: []string{"runc"},
			CgroupVersion: "2", Capacity: []byte(`{}`), Cluster: []byte(`{}`), External: []byte(`{}`),
			DurableStopAck:     true,
			SessionConnectedAt: pgtype.Timestamptz{Time: t1, Valid: true},
		})
		if err != nil {
			return err
		}
		if rows != 0 {
			return fmt.Errorf("stale session UpdateNodeInfo updated %d rows, want 0", rows)
		}
		if err := tx.QueryRow(ctx, `SELECT durable_stop_ack FROM target_nodes WHERE id = $1`, nodID).Scan(&durableAfterStaleNodeInfo); err != nil {
			return err
		}
		// 无会话上下文的 UpdateNodeInfo：可以更新非能力字段，但绝不把 durable_stop_ack 翻回 true。
		if _, err := q.UpdateNodeInfo(ctx, sqlc.UpdateNodeInfoParams{
			ID: nodID, Hostname: "nod-1", AgentVersion: "0.1.0", Os: "linux", Arch: "amd64",
			Kernel: "6.8", FormFactor: "vm", Kvm: false, SandboxRuntimes: []string{"runc"},
			CgroupVersion: "2", Capacity: []byte(`{}`), Cluster: []byte(`{}`), External: []byte(`{}`),
			DurableStopAck: true,
		}); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT durable_stop_ack FROM target_nodes WHERE id = $1`, nodID).Scan(&durableAfterContextlessNodeInfo)
	}); err != nil {
		t.Fatal(err)
	}
	if durableAfterStaleNodeInfo || durableAfterContextlessNodeInfo {
		t.Fatalf("stale/contextless UpdateNodeInfo restored durable_stop_ack=true: stale=%v contextless=%v",
			durableAfterStaleNodeInfo, durableAfterContextlessNodeInfo)
	}
	// 同时确认控制器读取到的 providerStopGenerationFenced 仍为 false（即使 last_ensure_op_id 非空）。
	instWithEnsure := loadInst()
	instWithEnsure.LastEnsureOpID = pgtype.Text{String: runOpID, Valid: true}
	if ctrl.providerStopGenerationFenced(ctx, instWithEnsure) {
		t.Fatal("controller providerStopGenerationFenced must remain false after stale NodeInfo on N-1 reconnected node")
	}

	// c) PG18 per-instance node_fence_seq 触发器：Ensure -> Stop -> Delete 派发序号严格递增。
	opSeqEnsure := ids.New(ids.Operation)
	opSeqStop := ids.New(ids.Operation)
	opSeqDel := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending','running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
			VALUES ($1, $2, $3, $4, 'start', 'running', 'ensure', 'user')
		`, opSeqEnsure, tntID, prjID, instID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, opSeqEnsure); err != nil {
		t.Fatalf("step Ensure for fence_seq: %v", err)
	}
	seqEnsure := prov.getLastEnsureReq().FenceSeq
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND id = $2`, tntID, opSeqEnsure); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
			VALUES ($1, $2, $3, $4, 'stop', 'running', 'stop', 'user')
		`, opSeqStop, tntID, prjID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, opSeqStop); err != nil {
		t.Fatalf("step Stop for fence_seq: %v", err)
	}
	seqStop := prov.getLastStopReq().FenceSeq
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND id = $2`, tntID, opSeqStop); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
			VALUES ($1, $2, $3, $4, 'delete', 'running', 'delete', 'user')
		`, opSeqDel, tntID, prjID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, opSeqDel); err != nil {
		t.Fatalf("step Delete for fence_seq: %v", err)
	}
	seqDel := prov.getLastDeleteReq().FenceSeq
	if seqEnsure == 0 || seqStop <= seqEnsure || seqDel <= seqStop {
		t.Fatalf("PG node_fence_seq must strictly increase across Ensure -> Stop -> Delete: ensure=%d stop=%d delete=%d",
			seqEnsure, seqStop, seqDel)
	}

	// d) v35 P1-3 (PG18): 当受保护自动重启 Stop 收到 STALE_STOP（如 K8s 409 冲突重读发现新一代 CR 后）时，
	// 控制器精确清除当前 attempts 对应的 unacked_stop_attempt 标记（设为 0），绝不卡死在无休止等待中。
	opStaleClear := ids.New(ids.Operation)
	holderStaleClear := "cap-stale-clear-" + ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded' WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending','running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'restarting', desired_state = 'running', node_id = $3, last_ensure_op_id = $4 WHERE tenant_id = $1 AND id = $2`, tntID, instID, nodID, opSeqEnsure); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, phase_attempts, node_result, node_error, actor_type)
			VALUES ($1, $2, $3, $4, 'restart', 'running', 'await_stop', 1, 1, 'error', 'STALE_STOP: instance moved to newer generation', 'system')
		`, opStaleClear, tntID, prjID, instID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO capability_drain_holders (holder, tenant_id, instance_id, run_op_id, restart_op_id, unacked_stop_attempt)
			VALUES ($1, $2, $3, $4, $5, 1)
		`, holderStaleClear, tntID, instID, runOpID, opStaleClear)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// v37 P1-2 SQL 守卫：同一 attempt 已写入明确拒收（node_result='error', STALE_STOP）时，
	// 后续重放或竞态抵达的 ok 回执绝不可通过 RecordOperationNodeResult 覆盖已有结果（影响行数必须为 0）。
	var overwriteRows int64
	if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		overwriteRows, err = q.RecordOperationNodeResult(ctx, sqlc.RecordOperationNodeResultParams{
			ID: opStaleClear, Attempts: 1, NodeID: pgtype.Text{String: nodID, Valid: true}, NodeResult: "ok", NodeError: "",
		})
		return err
	}); err != nil {
		t.Fatalf("RecordOperationNodeResult overwrite probe: %v", err)
	}
	if overwriteRows != 0 {
		t.Fatalf("RecordOperationNodeResult must NOT overwrite already-recorded STALE_STOP rejection, affected=%d want 0", overwriteRows)
	}
	var preservedRes, preservedErr string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT node_result, node_error FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opStaleClear).Scan(&preservedRes, &preservedErr)
	}); err != nil {
		t.Fatal(err)
	}
	if preservedRes != "error" || !strings.HasPrefix(preservedErr, "STALE_STOP:") {
		t.Fatalf("recorded STALE_STOP was overwritten: node_result=%q node_error=%q", preservedRes, preservedErr)
	}
	// v38 P2-6 滚动升级数据库触发器守卫：模拟 Phase 2（N-1）副本执行不含 WHERE o.node_result = '' 的旧版 RecordOperationNodeResult SQL，
	// og_operations_guard_node_result_overwrite_trg 必须静默拦截覆写（0 行受影响）并保持已记录的 STALE_STOP。
	var legacyOverwriteRows int64
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE operations o
			SET node_result = $1, node_error = $2, updated_at = now()
			FROM agent_instances i
			WHERE o.id = $3
			  AND o.attempts = $4
			  AND o.status = 'running' AND starts_with(o.phase, 'await_')
			  AND i.id = o.instance_id AND i.tenant_id = o.tenant_id AND i.node_id = $5
		`, "ok", "", opStaleClear, 1, nodID)
		if err != nil {
			return err
		}
		legacyOverwriteRows = tag.RowsAffected()
		return nil
	}); err != nil {
		t.Fatalf("legacy N-1 RecordOperationNodeResult probe: %v", err)
	}
	if legacyOverwriteRows != 0 {
		t.Fatalf("N-1 RecordOperationNodeResult SQL must be blocked by DB trigger, affected=%d want 0", legacyOverwriteRows)
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT node_result, node_error FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opStaleClear).Scan(&preservedRes, &preservedErr)
	}); err != nil {
		t.Fatal(err)
	}
	if preservedRes != "error" || !strings.HasPrefix(preservedErr, "STALE_STOP:") {
		t.Fatalf("N-1 SQL overwrote STALE_STOP: node_result=%q node_error=%q", preservedRes, preservedErr)
	}
	if _, err := ctrl.step(ctx, tntID, opStaleClear); err != nil {
		t.Fatalf("step STALE_STOP in await_stop: %v", err)
	}
	var unackedAfterStale int32
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT unacked_stop_attempt FROM capability_drain_holders WHERE holder = $1`, holderStaleClear).Scan(&unackedAfterStale)
	}); err != nil {
		t.Fatal(err)
	}
	if unackedAfterStale != 0 {
		t.Fatalf("unacked_stop_attempt after pre-patch STALE_STOP = %d, want 0", unackedAfterStale)
	}

	// v38 P2-7：用户手动 Stop 在最后一次重试（phase_attempts=MaxAttempts=3）回报含糊 TIMEOUT，
	// 但节点已通过 actual_state=stopped + [stopped_attempt=<op>.3] 确认该精确尝试停机：
	// 控制器必须收敛为 operation=succeeded、instance=stopped，绝不能误判为 failed / NODE_OPERATION_FAILED。
	opUserStopConfirmed := ids.New(ids.Operation)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id = $1 AND instance_id = $2`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE operations SET status = 'succeeded', finished_at = now() WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending', 'running')`, tntID, instID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET state = 'stopping', desired_state = 'stopped',
			    actual_state = 'stopped', actual_detail = $3
			WHERE tenant_id = $1 AND id = $2
		`, tntID, instID, provider.FormatStopAttemptDetail(opUserStopConfirmed+".3", "exited")); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, attempts, phase_attempts, node_result, node_error, actor_type)
			VALUES ($1, $2, $3, $4, 'stop', 'running', 'await_stop', 3, 3, 'error', 'TIMEOUT: deadline exceeded', 'user')
		`, opUserStopConfirmed, tntID, prjID, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.step(ctx, tntID, opUserStopConfirmed); err != nil {
		t.Fatalf("step user Stop with TIMEOUT + confirmed attempt tag: %v", err)
	}
	var userOpStatus, userOpErrCode, userInstState string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT status, error_code FROM operations WHERE tenant_id = $1 AND id = $2`, tntID, opUserStopConfirmed).Scan(&userOpStatus, &userOpErrCode); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE tenant_id = $1 AND id = $2`, tntID, instID).Scan(&userInstState)
	}); err != nil {
		t.Fatal(err)
	}
	if userOpStatus != OpStatusSucceeded || userOpErrCode != "" || userInstState != string(domain.StateStopped) {
		t.Fatalf("user Stop after TIMEOUT + exact confirmed tag = (op_status=%q err=%q inst_state=%q), want succeeded / '' / stopped",
			userOpStatus, userOpErrCode, userInstState)
	}
}

type legacyOpProbeWorker struct {
	river.WorkerDefaults[OperationArgs]
	claimed *atomic.Int32
}

func (w *legacyOpProbeWorker) Work(_ context.Context, _ *river.Job[OperationArgs]) error {
	w.claimed.Add(1)
	return nil
}

type drainStopRecordingProvider struct {
	dial                 func(context.Context) (net.Conn, error)
	onStop               func(attemptID string) error
	inspectStopped       func() (bool, bool, error)
	stopGenerationFenced atomic.Bool
	mu                   sync.Mutex
	runInspector         func() (string, bool, bool, error)
	lastEnsureReq        provider.EnsureRequest
	lastStopReq          provider.StopRequest
	lastDeleteReq        provider.DeleteRequest
}

func (p *drainStopRecordingProvider) setRunInspector(fn func() (string, bool, bool, error)) {
	p.mu.Lock()
	p.runInspector = fn
	p.mu.Unlock()
}

func (p *drainStopRecordingProvider) getLastEnsureReq() provider.EnsureRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastEnsureReq
}

func (p *drainStopRecordingProvider) getLastStopReq() provider.StopRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastStopReq
}

func (p *drainStopRecordingProvider) getLastDeleteReq() provider.DeleteRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastDeleteReq
}

func (p *drainStopRecordingProvider) CurrentRunID(context.Context, provider.Instance) (string, bool, bool, error) {
	p.mu.Lock()
	fn := p.runInspector
	p.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return "", false, false, nil
}

func (p *drainStopRecordingProvider) StopGenerationFenced(context.Context, provider.Instance) bool {
	return p.stopGenerationFenced.Load()
}

func (p *drainStopRecordingProvider) Ensure(_ context.Context, req provider.EnsureRequest) error {
	p.mu.Lock()
	p.lastEnsureReq = req
	p.mu.Unlock()
	return nil
}

func (p *drainStopRecordingProvider) Stop(_ context.Context, req provider.StopRequest) error {
	p.mu.Lock()
	p.lastStopReq = req
	p.mu.Unlock()
	if p.onStop != nil {
		return p.onStop(req.AttemptID)
	}
	return nil
}

func (p *drainStopRecordingProvider) Delete(_ context.Context, req provider.DeleteRequest) error {
	p.mu.Lock()
	p.lastDeleteReq = req
	p.mu.Unlock()
	return nil
}

func (p *drainStopRecordingProvider) Dial(ctx context.Context, _ provider.Instance, _ uint32) (net.Conn, error) {
	return p.dial(ctx)
}

func (*drainStopRecordingProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{}
}

func (p *drainStopRecordingProvider) IsStopped(context.Context, provider.Instance) (bool, bool, error) {
	if p.inspectStopped != nil {
		return p.inspectStopped()
	}
	return false, false, nil
}

type integrationNodeSink struct{ ch chan *tunnelv1.AgentMessage }

func (s integrationNodeSink) Send(_ context.Context, m *tunnelv1.AgentMessage) error {
	s.ch <- m
	return nil
}

type integrationFakeDocker struct {
	mu        sync.Mutex
	instances map[string]string
}

func (f *integrationFakeDocker) stateOf(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.instances[id]
}

func (f *integrationFakeDocker) Ensure(_ context.Context, spec docker.Spec) error {
	f.mu.Lock()
	f.instances[spec.InstanceID] = docker.StateRunning
	f.mu.Unlock()
	return nil
}

func (f *integrationFakeDocker) Stop(_ context.Context, id string, _ time.Duration) error {
	f.mu.Lock()
	f.instances[id] = docker.StateStopped
	f.mu.Unlock()
	return nil
}

func (f *integrationFakeDocker) Delete(_ context.Context, id string, _ bool) error {
	f.mu.Lock()
	delete(f.instances, id)
	f.mu.Unlock()
	return nil
}

func (f *integrationFakeDocker) Status(_ context.Context, id string) (docker.Status, error) {
	f.mu.Lock()
	st, ok := f.instances[id]
	f.mu.Unlock()
	if !ok {
		st = docker.StateMissing
	}
	return docker.Status{InstanceID: id, State: st}, nil
}

func (f *integrationFakeDocker) List(context.Context) ([]docker.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]docker.Status, 0, len(f.instances))
	for id, st := range f.instances {
		out = append(out, docker.Status{InstanceID: id, State: st})
	}
	return out, nil
}

func (*integrationFakeDocker) Dial(context.Context, string, uint32) (net.Conn, error) {
	return nil, errors.New("unused")
}

func (*integrationFakeDocker) Info(context.Context) (docker.Capacity, error) {
	return docker.Capacity{}, nil
}

func (*integrationFakeDocker) RunningUsage(context.Context) (int64, int64, int, error) {
	return 0, 0, 0, nil
}

func (*integrationFakeDocker) ExternalUsage(context.Context) (int64, int64, error) {
	return 0, 0, nil
}
