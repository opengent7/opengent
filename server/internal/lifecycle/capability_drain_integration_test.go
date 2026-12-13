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
	persistedAfter, knownAfter := c.checkRestartOperationPersisted(ctx, tntID, instID, opTimeout)
	if !persistedAfter || !knownAfter {
		t.Fatalf("after tx1 committed: got persisted=%v known=%v, want true/true", persistedAfter, knownAfter)
	}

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

func (*testDirectOGInitAgent) InstallCLI(context.Context, []oginit.ACPInstall, bool, map[string]string) []oginit.ACPInstallResult {
	return nil
}

func (*testDirectOGInitAgent) ListCLIOverrides(context.Context) ([]string, error) {
	return nil, nil
}

func (*testDirectOGInitAgent) ScrubSubscriptions(context.Context, bool, []string) ([]string, error) {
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
	mu.Lock()
	undrainFail503 = false
	onActivity = nil
	mu.Unlock()
	if err := ctrl.reconcileCapabilityDrainRelease(ctx, CapabilityDrainReleaseArgs{
		TenantID: tntID, InstanceID: instID, RunOpID: runOpID, Holder: liveHolder2,
	}); err != nil {
		t.Fatalf("retry release after 503 failed: %v", err)
	}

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
	mu.Lock()
	onAfterUndrain = nil
	t3Draining = true
	undrainFail503 = true
	mu.Unlock()
	if err := ctrl.releaseOrScheduleDrainHolder(ctx, loadInst(), runOpID, abaHolder, ""); err != nil {
		t.Fatalf("releaseOrScheduleDrainHolder on 503: %v", err)
	}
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
			_ = ctrl.RecordProviderResult(ctx, raceAckAttemptID, nil)
		})
	}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		onBeforeDrain = nil
		mu.Unlock()
	})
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
	if err := ctrl.Advance(ctx, tntID, opRedispatchID); err != nil && !errors.As(err, &snoozeErr) {
		t.Fatalf("dispatch initial Stop op.1: %v", err)
	}
	if active, err := ctrl.IsStopAttemptActive(ctx, tntID, opRedispatchID+".1"); err != nil || !active {
		t.Fatalf("IsStopAttemptActive(op.1) = (%v, %v), want (true, nil)", active, err)
	}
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
	if active, err := ctrl.IsStopAttemptActive(ctx, tntID, opRedispatchID+".1"); err != nil || active {
		t.Fatalf("IsStopAttemptActive(stale op.1) = (%v, %v), want (false, nil)", active, err)
	}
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
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tntID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase = $3 WHERE tenant_id = $1 AND id = $2`, tntID, opNodeTagID, phaseAwaitStopPendingRevoke)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if active, err := ctrl.IsStopAttemptActive(ctx, tntID, opNodeTagID+".3"); err != nil || !active {
		t.Fatalf("IsStopAttemptActive in %s = (%v, %v), want (true, nil)", phaseAwaitStopPendingRevoke, active, err)
	}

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

	prov.setRunInspector(func() (string, bool, bool, error) {
		return "", true, false, errors.New("e2b api 503 unavailable")
	})
	stopsBeforeDeferRunErr := stopCalls.Load()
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
	if _, err := ctrl.step(ctx, tntID, opBoot); err != nil {
		t.Fatalf("step sendEnsure for opBoot: %v", err)
	}
	if got := loadInst(); !got.LastEnsureOpID.Valid || got.LastEnsureOpID.String != opBoot {
		t.Fatalf("sendEnsure must persist last_ensure_op_id=%q, got %+v", opBoot, got.LastEnsureOpID)
	}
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
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', pinned = false, node_id = $3, last_active_at = now() - interval '2 hours', state_changed_at = now() - interval '2 hours' WHERE tenant_id = $1 AND id = $2`, tntID, instID, nodID); err != nil {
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
		if _, err := tx.Exec(ctx, `UPDATE target_nodes SET connected_at = $2, updated_at = now() WHERE id = $1`, nodID, t2); err != nil {
			return err
		}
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
	instWithEnsure := loadInst()
	instWithEnsure.LastEnsureOpID = pgtype.Text{String: runOpID, Valid: true}
	if ctrl.providerStopGenerationFenced(ctx, instWithEnsure) {
		t.Fatal("controller providerStopGenerationFenced must remain false after stale NodeInfo on N-1 reconnected node")
	}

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
