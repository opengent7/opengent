//go:build integration

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type releasePGTracer struct {
	sqlQueries  atomic.Int64
	wireOps     atomic.Int64
	notifyCalls atomic.Int64
}

func (tr *releasePGTracer) reset() {
	tr.sqlQueries.Store(0)
	tr.wireOps.Store(0)
	tr.notifyCalls.Store(0)
}

func (tr *releasePGTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.wireOps.Add(1)
	sqlText := strings.TrimSpace(data.SQL)
	if strings.Contains(sqlText, "pg_notify") {
		if strings.Contains(sqlText, ModelGatewayCacheChannel) ||
			(len(data.Args) > 0 && data.Args[0] == ModelGatewayCacheChannel) {
			tr.notifyCalls.Add(1)
		}
	}
	switch {
	case strings.EqualFold(sqlText, "begin"),
		strings.EqualFold(sqlText, "commit"),
		strings.EqualFold(sqlText, "rollback"),
		strings.HasPrefix(sqlText, "SELECT set_config('app.tenant_id'"):
	default:
		tr.sqlQueries.Add(1)
	}
	return ctx
}

func (tr *releasePGTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type releaseTracedPGStore struct {
	pool   *pgxpool.Pool
	tracer *releasePGTracer
}

func openReleaseTracedPGStore(tb testing.TB, pgURL string) *releaseTracedPGStore {
	tb.Helper()
	ctx := tb.Context()
	cfg, err := pgxpool.ParseConfig(pgURL)
	if err != nil {
		tb.Fatalf("parse pg url: %v", err)
	}
	cfg.MaxConns = 6
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	tracer := &releasePGTracer{}
	cfg.ConnConfig.Tracer = tracer
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name:  "timestamptz",
			OID:   pgtype.TimestamptzOID,
			Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
		})
		_, err := conn.Exec(ctx, "SET ROLE opengent_app")
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		tb.Fatalf("open traced pg pool: %v", err)
	}
	tb.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		tb.Fatalf("ping traced pg pool: %v", err)
	}
	return &releaseTracedPGStore{pool: pool, tracer: tracer}
}

func (s *releaseTracedPGStore) Queries() *sqlc.Queries {
	return sqlc.New(s.pool)
}

func (s *releaseTracedPGStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (s *releaseTracedPGStore) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (s *releaseTracedPGStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) (err error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()
	platform := ""
	if scope.Platform {
		platform = "on"
	}
	if _, err = tx.Exec(ctx,
		"SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', $2, true), set_config('app.platform_scope', $3, true)",
		scope.TenantID, scope.UserID, platform,
	); err != nil {
		return fmt.Errorf("set scope: %w", err)
	}
	if err = fn(sqlc.New(tx), tx); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	committed = true
	return nil
}

type releaseTCPDelayProxy struct {
	ln     net.Listener
	target string
	rtt    time.Duration
}

func startReleaseTCPDelayProxy(tb testing.TB, pgURL string, rtt time.Duration) string {
	tb.Helper()
	cfg, err := pgx.ParseConfig(pgURL)
	if err != nil {
		tb.Fatalf("parse pg url: %v", err)
	}
	target := net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port)))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen proxy: %v", err)
	}
	p := &releaseTCPDelayProxy{ln: ln, target: target, rtt: rtt}
	go func() {
		for {
			cli, err := ln.Accept()
			if err != nil {
				return
			}
			go p.handle(cli)
		}
	}()
	tb.Cleanup(func() { _ = ln.Close() })
	proxiedURL, err := storetest.ReplaceHostPort(pgURL, ln.Addr().String())
	if err != nil {
		tb.Fatalf("rewrite proxy url: %v", err)
	}
	return proxiedURL
}

func (p *releaseTCPDelayProxy) handle(cli net.Conn) {
	defer func() { _ = cli.Close() }()
	srv, err := net.Dial("tcp", p.target)
	if err != nil {
		return
	}
	defer func() { _ = srv.Close() }()
	done := make(chan struct{}, 2)
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := cli.Read(buf)
			if n > 0 {
				if p.rtt > 0 {
					time.Sleep(p.rtt)
				}
				if _, werr := srv.Write(buf[:n]); werr != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(cli, srv)
		done <- struct{}{}
	}()
	<-done
}

type testSequentialEvalProvisioner struct {
	instances *InstanceService
}

func (p testSequentialEvalProvisioner) ProvisionTrialInstance(context.Context, *sqlc.Queries, pgx.Tx, eval.TrialInstanceRequest) (string, error) {
	return "", errors.New("unused")
}

func (p testSequentialEvalProvisioner) ReleaseTrialInstance(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, instanceID, trialID string) (bool, error) {
	return p.instances.ReleaseEphemeralInTx(ctx, q, tx, tenantID, instanceID, domain.EphemeralOwnerAgentEval, trialID)
}

type testBatchedEvalProvisioner struct {
	instances *InstanceService
}

func (p testBatchedEvalProvisioner) ProvisionTrialInstance(context.Context, *sqlc.Queries, pgx.Tx, eval.TrialInstanceRequest) (string, error) {
	return "", errors.New("unused")
}

func (p testBatchedEvalProvisioner) ReleaseTrialInstance(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, instanceID, trialID string) (bool, error) {
	return p.instances.ReleaseEphemeralInTx(ctx, q, tx, tenantID, instanceID, domain.EphemeralOwnerAgentEval, trialID)
}

func (p testBatchedEvalProvisioner) ReleaseTrialInstances(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID string, items []eval.TrialInstanceRelease) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	reqs := make([]EphemeralReleaseItem, len(items))
	for i, it := range items {
		reqs[i] = EphemeralReleaseItem{
			InstanceID: it.InstanceID,
			OwnerKind:  domain.EphemeralOwnerAgentEval,
			OwnerRefID: it.TrialID,
		}
	}
	return p.instances.ReleaseEphemeralsInTx(ctx, q, tx, tenantID, reqs)
}

func newTestRiverQueue(tb testing.TB, db *store.Store, pool *pgxpool.Pool) *lifecycle.Queue {
	tb.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	q, _, err := lifecycle.NewQueue(pool, lifecycle.NewController(lifecycle.Options{Store: db, Logger: logger}), 0, logger)
	if err != nil {
		tb.Fatalf("new lifecycle queue: %v", err)
	}
	return q
}

func TestReleaseEphemeralsInTxPG18ParityAndBoundaryMatrix(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, pgURL, 6, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	traced := openReleaseTracedPGStore(t, pgURL)
	q := newTestRiverQueue(t, db, traced.pool)
	now := time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC)
	clk := fixedClock(now)
	rec := audit.NewRecorder(clk)
	instSvc := NewInstanceService(traced, rec, clk, q, ConnectOptions{})

	type caseSpec struct {
		label       string
		state       domain.InstanceState
		hasActiveOp bool
		hasRecovery bool
	}
	specs := []caseSpec{
		{label: "running", state: domain.StateRunning},
		{label: "hibernated", state: domain.StateHibernated},
		{label: "stopped", state: domain.StateStopped},
		{label: "failed", state: domain.StateFailed},
		{label: "unavailable", state: domain.StateUnavailable},
		{label: "delete_pending", state: domain.StateDeletePending},
		{label: "already_deleting", state: domain.StateDeleting},
		{label: "already_purged", state: domain.StatePurged},
		{label: "starting_trans", state: domain.StateStarting},
		{label: "running_conflict", state: domain.StateRunning, hasActiveOp: true},
		{label: "archived_fallback", state: domain.StateArchived},
		{label: "running_recovery", state: domain.StateRunning, hasRecovery: true},
		{label: "stopped_recovery", state: domain.StateStopped, hasRecovery: true},
	}

	seedTenant := func(tag string) (string, map[string]string, []EphemeralReleaseItem) {
		planID := ids.New(ids.Plan)
		tenantID := ids.New(ids.Tenant)
		projectID := ids.New(ids.Project)
		ownerID := ids.New(ids.User)
		rtID := ids.New(ids.RuntimeVersion)
		byLabel := make(map[string]string, len(specs))
		items := make([]EphemeralReleaseItem, 0, len(specs))
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			base := []struct {
				q    string
				args []any
			}{
				{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + tag + "-" + planID}},
				{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T', $3)`, []any{tenantID, "t-" + tag + "-" + tenantID[len(tenantID)-8:], planID}},
				{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner')`, []any{ownerID, "o-" + tag + "-" + ownerID + "@example.com"}},
				{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantID, ownerID}},
				{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'Proj')`, []any{projectID, tenantID, "prj-" + tag + "-" + projectID[len(projectID)-8:]}},
				{`INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, []any{tenantID, projectID, ownerID}},
				{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, $2, 'ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '1.0.0', 'published')`, []any{rtID, "v-" + tag + "-" + rtID[len(rtID)-8:]}},
			}
			for _, s := range base {
				if _, err := tx.Exec(ctx, s.q, s.args...); err != nil {
					return err
				}
			}
			for i, sp := range specs {
				instID := ids.New(ids.Instance)
				trialID := fmt.Sprintf("evt_%s_%02d", tag, i)
				byLabel[sp.label] = instID
				items = append(items, EphemeralReleaseItem{
					InstanceID: instID,
					OwnerKind:  domain.EphemeralOwnerAgentEval,
					OwnerRefID: trialID,
				})
				if _, err := tx.Exec(ctx, `
					INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, status_reason, status_message, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
					VALUES ($1, $2, $3, $4, $5, $6, 'running', 'keep_reason', 'keep_msg', 'standard-2c4g', 2000, 4294967296, 10737418240, $7, 'ghcr.io/opengent/runtime:test', 'standard', 'ephemeral')`,
					instID, tenantID, projectID, ownerID, fmt.Sprintf("%s-%02d-%s", tag, i, sp.label), string(sp.state), rtID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
					VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
					ids.New(ids.EphemeralLease), tenantID, instID, trialID, now.Add(time.Hour)); err != nil {
					return err
				}
				if sp.hasActiveOp {
					if _, err := tx.Exec(ctx, `
						INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
						VALUES ($1, $2, $3, $4, 'stop', 'pending', '', 'system')`,
						ids.New(ids.Operation), tenantID, projectID, instID); err != nil {
						return err
					}
				}
				if sp.hasRecovery {
					if _, err := tx.Exec(ctx, `
						INSERT INTO instance_recoveries (instance_id, tenant_id, project_id)
						VALUES ($1, $2, $3)`,
						instID, tenantID, projectID); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("seed %s: %v", tag, err)
		}
		return tenantID, byLabel, items
	}

	seqTenant, seqIDs, seqItems := seedTenant("seq")
	batTenant, batIDs, batItems := seedTenant("bat")

	var seqReleased int
	if err := traced.WithScopeTx(ctx, store.Scope{TenantID: seqTenant}, func(qs *sqlc.Queries, tx pgx.Tx) error {
		for _, it := range seqItems {
			ok, rerr := instSvc.ReleaseEphemeralInTx(ctx, qs, tx, seqTenant, it.InstanceID, it.OwnerKind, it.OwnerRefID)
			if rerr != nil {
				return rerr
			}
			if ok {
				seqReleased++
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("sequential ReleaseEphemeralInTx: %v", err)
	}

	var batReleased int
	if err := traced.WithScopeTx(ctx, store.Scope{TenantID: batTenant}, func(qs *sqlc.Queries, tx pgx.Tx) error {
		var rerr error
		batReleased, rerr = instSvc.ReleaseEphemeralsInTx(ctx, qs, tx, batTenant, batItems)
		return rerr
	}); err != nil {
		t.Fatalf("batched ReleaseEphemeralsInTx: %v", err)
	}

	if seqReleased != 9 || batReleased != seqReleased {
		t.Fatalf("released count mismatch: bat=%d seq=%d, want 9", batReleased, seqReleased)
	}

	type instSnapshot struct {
		state         string
		desiredState  string
		revokeVersion int32
		deleteAfter   pgtype.Timestamptz
		statusReason  string
		statusMessage string
		opTypes       []string
		opStatuses    []string
		opActors      []string
		opWorkerVers  []int32
		opStartedSet  []bool
		opFinishedSet []bool
		riverOpJobs   int
		riverPurgeJob int
	}

	loadSnap := func(tenantID, instID string) instSnapshot {
		t.Helper()
		var sn instSnapshot
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `
				SELECT state, desired_state, session_revoke_version, delete_after, status_reason, status_message
				FROM agent_instances WHERE tenant_id = $1 AND id = $2`,
				tenantID, instID,
			).Scan(&sn.state, &sn.desiredState, &sn.revokeVersion, &sn.deleteAfter, &sn.statusReason, &sn.statusMessage); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `
				SELECT id, type, status, actor_type, worker_version, started_at IS NOT NULL, finished_at IS NOT NULL
				FROM operations WHERE tenant_id = $1 AND instance_id = $2
				ORDER BY type, status`,
				tenantID, instID)
			if err != nil {
				return err
			}
			var opIDs []string
			for rows.Next() {
				var opID, typ, st, actor string
				var wv int32
				var started, finished bool
				if err := rows.Scan(&opID, &typ, &st, &actor, &wv, &started, &finished); err != nil {
					rows.Close()
					return err
				}
				opIDs = append(opIDs, opID)
				sn.opTypes = append(sn.opTypes, typ)
				sn.opStatuses = append(sn.opStatuses, st)
				sn.opActors = append(sn.opActors, actor)
				sn.opWorkerVers = append(sn.opWorkerVers, wv)
				sn.opStartedSet = append(sn.opStartedSet, started)
				sn.opFinishedSet = append(sn.opFinishedSet, finished)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, opID := range opIDs {
				var cnt int
				if err := tx.QueryRow(ctx, `
					SELECT count(*) FROM river_job
					WHERE kind = $1 AND queue = $2 AND args @> jsonb_build_object('tenant_id', $3::text, 'operation_id', $4::text)`,
					(lifecycle.OperationArgs{}).Kind(), lifecycle.QueueOperationV2, tenantID, opID,
				).Scan(&cnt); err != nil {
					return err
				}
				sn.riverOpJobs += cnt
			}
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FROM river_job
				WHERE kind = $1 AND args @> jsonb_build_object('tenant_id', $2::text, 'instance_id', $3::text)`,
				(lifecycle.PurgeArgs{}).Kind(), tenantID, instID,
			).Scan(&sn.riverPurgeJob); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("load snapshot %s/%s: %v", tenantID, instID, err)
		}
		return sn
	}

	for _, sp := range specs {
		got := loadSnap(batTenant, batIDs[sp.label])
		want := loadSnap(seqTenant, seqIDs[sp.label])
		if got.state != want.state || got.desiredState != want.desiredState ||
			got.revokeVersion != want.revokeVersion ||
			got.deleteAfter.Valid != want.deleteAfter.Valid ||
			(got.deleteAfter.Valid && !got.deleteAfter.Time.Equal(want.deleteAfter.Time)) ||
			got.statusReason != want.statusReason || got.statusMessage != want.statusMessage ||
			strings.Join(got.opTypes, ",") != strings.Join(want.opTypes, ",") ||
			strings.Join(got.opStatuses, ",") != strings.Join(want.opStatuses, ",") ||
			strings.Join(got.opActors, ",") != strings.Join(want.opActors, ",") ||
			got.riverOpJobs != want.riverOpJobs || got.riverPurgeJob != want.riverPurgeJob {
			t.Fatalf("parity mismatch for %s:\nbatch =%+v\nseq   =%+v", sp.label, got, want)
		}
	}
	conflictSnap := loadSnap(batTenant, batIDs["running_conflict"])
	if conflictSnap.state != string(domain.StateRunning) || conflictSnap.desiredState != "stopped" ||
		conflictSnap.revokeVersion != 1 || !conflictSnap.deleteAfter.Valid ||
		conflictSnap.statusReason != "keep_reason" || conflictSnap.statusMessage != "keep_msg" ||
		conflictSnap.riverOpJobs != 0 {
		t.Fatalf("unexpected conflict instance snapshot: %+v", conflictSnap)
	}
}

func TestReleaseEphemeralsInTxPG18SingleNotifyAndSQLScaling(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, pgURL, 6, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	traced := openReleaseTracedPGStore(t, pgURL)
	q := newTestRiverQueue(t, db, traced.pool)
	now := time.Date(2027, 1, 2, 14, 30, 0, 0, time.UTC)
	clk := fixedClock(now)
	instSvc := NewInstanceService(traced, audit.NewRecorder(clk), clk, q, ConnectOptions{})

	listenConn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		t.Fatalf("connect listen: %v", err)
	}
	t.Cleanup(func() { _ = listenConn.Close(context.Background()) })
	if _, err := listenConn.Exec(ctx, "LISTEN "+ModelGatewayCacheChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}

	const count = 25
	tenantID, _, projectID, ownerID, _, rtID := seedServiceFixture(t, db)
	items := make([]EphemeralReleaseItem, 0, count)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for i := range count {
			instID := ids.New(ids.Instance)
			trialID := fmt.Sprintf("evt_notify_%03d", i)
			items = append(items, EphemeralReleaseItem{
				InstanceID: instID,
				OwnerKind:  domain.EphemeralOwnerAgentEval,
				OwnerRefID: trialID,
			})
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
				VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $6, 'ghcr.io/opengent/runtime:test', 'standard', 'ephemeral')`,
				instID, tenantID, projectID, ownerID, fmt.Sprintf("eph-n-%03d", i), rtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
				VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
				ids.New(ids.EphemeralLease), tenantID, instID, trialID, now.Add(time.Hour)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	traced.tracer.reset()
	var released int
	if err := traced.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(qs *sqlc.Queries, tx pgx.Tx) error {
		var rerr error
		released, rerr = instSvc.ReleaseEphemeralsInTx(ctx, qs, tx, tenantID, items)
		return rerr
	}); err != nil {
		t.Fatalf("ReleaseEphemeralsInTx: %v", err)
	}
	if released != count {
		t.Fatalf("released = %d, want %d", released, count)
	}
	if got := traced.tracer.notifyCalls.Load(); got != 1 {
		t.Fatalf("pg_notify SQL calls = %d, want 1", got)
	}
	if got := traced.tracer.sqlQueries.Load(); got > 10 {
		t.Fatalf("total SQL queries for N=%d = %d, want <= 10 constant O(1)", count, got)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	notif, err := listenConn.WaitForNotification(waitCtx)
	if err != nil {
		t.Fatalf("expected 1 LISTEN notification, err=%v", err)
	}
	if notif.Payload != tenantID {
		t.Fatalf("notification payload = %q, want %q", notif.Payload, tenantID)
	}
	extraCtx, extraCancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer extraCancel()
	if extra, err := listenConn.WaitForNotification(extraCtx); err == nil {
		t.Fatalf("expected only 1 notification, got extra payload=%q", extra.Payload)
	}
}

func TestReleaseEphemeralsInTxPG18ErrorsRollbackAndRLSIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, pgURL, 6, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	traced := openReleaseTracedPGStore(t, pgURL)
	q := newTestRiverQueue(t, db, traced.pool)
	now := time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)
	clk := fixedClock(now)
	instSvc := NewInstanceService(traced, audit.NewRecorder(clk), clk, q, ConnectOptions{})

	tenantID, otherTenantID, projectID, ownerID, _, rtID := seedServiceFixture(t, db)
	goodID := ids.New(ids.Instance)
	durableID := ids.New(ids.Instance)
	dpRecID := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, row := range []struct {
			id, name, state, dataClass, ref string
		}{
			{goodID, "good-eph", string(domain.StateRunning), domain.DataClassEphemeral, "evt_good"},
			{durableID, "bad-dur", string(domain.StateRunning), domain.DataClassDurable, "evt_dur"},
			{dpRecID, "dp-rec", string(domain.StateDeletePending), domain.DataClassEphemeral, "evt_dprec"},
		} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
				VALUES ($1, $2, $3, $4, $5, $6, 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $7, 'ghcr.io/opengent/runtime:test', 'standard', $8)`,
				row.id, tenantID, projectID, ownerID, row.name, row.state, rtID, row.dataClass); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
				VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
				ids.New(ids.EphemeralLease), tenantID, row.id, row.ref, now.Add(time.Hour)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO instance_recoveries (instance_id, tenant_id, project_id) VALUES ($1, $2, $3)`, dpRecID, tenantID, projectID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	assertGoodUnchanged := func(label string) {
		t.Helper()
		var st string
		var ops int
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, goodID).Scan(&st); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE instance_id = $1`, goodID).Scan(&ops)
		}); err != nil {
			t.Fatal(err)
		}
		if st != string(domain.StateRunning) || ops != 0 {
			t.Fatalf("%s: good instance mutated despite rollback: state=%q ops=%d", label, st, ops)
		}
	}

	err = traced.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(qs *sqlc.Queries, tx pgx.Tx) error {
		_, rerr := instSvc.ReleaseEphemeralsInTx(ctx, qs, tx, tenantID, []EphemeralReleaseItem{
			{InstanceID: goodID, OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_good"},
			{InstanceID: durableID, OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_dur"},
		})
		return rerr
	})
	if errs.From(err).Code != errs.CodePermissionDenied {
		t.Fatalf("durable batch err = %v, want PERMISSION_DENIED", err)
	}
	assertGoodUnchanged("durable_reject")

	err = traced.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(qs *sqlc.Queries, tx pgx.Tx) error {
		_, rerr := instSvc.ReleaseEphemeralsInTx(ctx, qs, tx, tenantID, []EphemeralReleaseItem{
			{InstanceID: goodID, OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_good"},
			{InstanceID: dpRecID, OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_dprec"},
		})
		return rerr
	})
	if !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("delete_pending+recovery batch err = %v, want ErrInvalidState", err)
	}
	assertGoodUnchanged("delete_pending_recovery_reject")

	err = traced.WithScopeTx(ctx, store.Scope{TenantID: otherTenantID}, func(qs *sqlc.Queries, tx pgx.Tx) error {
		_, rerr := instSvc.ReleaseEphemeralsInTx(ctx, qs, tx, tenantID, []EphemeralReleaseItem{
			{InstanceID: goodID, OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_good"},
		})
		return rerr
	})
	if errs.From(err).Code != errs.CodePermissionDenied {
		t.Fatalf("cross-tenant RLS err = %v, want PERMISSION_DENIED", err)
	}
	assertGoodUnchanged("cross_tenant_rls")
}

func TestReleaseEphemeralsInTxPG18ConcurrentUnsortedNoDeadlock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, pgURL, 8, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	traced := openReleaseTracedPGStore(t, pgURL)
	q := newTestRiverQueue(t, db, traced.pool)
	now := time.Date(2027, 1, 2, 16, 0, 0, 0, time.UTC)
	clk := fixedClock(now)
	instSvc := NewInstanceService(traced, audit.NewRecorder(clk), clk, q, ConnectOptions{})

	tenantID, _, projectID, ownerID, _, rtID := seedServiceFixture(t, db)
	const count = 20
	ascItems := make([]EphemeralReleaseItem, 0, count)
	instIDs := make([]string, 0, count)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for i := range count {
			instID := fmt.Sprintf("ins_dl_%03d_%s", i, ids.New(ids.Instance)[4:10])
			trialID := fmt.Sprintf("evt_dl_%03d", i)
			instIDs = append(instIDs, instID)
			ascItems = append(ascItems, EphemeralReleaseItem{
				InstanceID: instID,
				OwnerKind:  domain.EphemeralOwnerAgentEval,
				OwnerRefID: trialID,
			})
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
				VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $6, 'ghcr.io/opengent/runtime:test', 'standard', 'ephemeral')`,
				instID, tenantID, projectID, ownerID, fmt.Sprintf("dl-%03d", i), rtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
				VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
				ids.New(ids.EphemeralLease), tenantID, instID, trialID, now.Add(time.Hour)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	descItems := make([]EphemeralReleaseItem, count)
	for i := range count {
		descItems[i] = ascItems[count-1-i]
	}

	for round := range 15 {
		start := make(chan struct{})
		var (
			wg         sync.WaitGroup
			relA, relB int
			errA, errB error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			errA = traced.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(qs *sqlc.Queries, tx pgx.Tx) error {
				var rerr error
				relA, rerr = instSvc.ReleaseEphemeralsInTx(ctx, qs, tx, tenantID, ascItems)
				return rerr
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			errB = traced.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(qs *sqlc.Queries, tx pgx.Tx) error {
				var rerr error
				relB, rerr = instSvc.ReleaseEphemeralsInTx(ctx, qs, tx, tenantID, descItems)
				return rerr
			})
		}()
		close(start)
		wg.Wait()
		if errA != nil || errB != nil {
			t.Fatalf("round %d concurrent opposite-order release failed (deadlock?): errA=%v errB=%v", round, errA, errB)
		}
		if relA+relB != count {
			t.Fatalf("round %d total released = %d + %d, want %d", round, relA, relB, count)
		}
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', session_revoke_version = 0, delete_after = NULL WHERE tenant_id = $1 AND id = ANY($2::text[])`, tenantID, instIDs); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM operations WHERE tenant_id = $1`, tenantID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `DELETE FROM river_job WHERE kind = $1`, (lifecycle.OperationArgs{}).Kind())
			return err
		}); err != nil {
			t.Fatalf("round %d reset: %v", round, err)
		}
	}
}

type finishRunReleasePGFixture struct {
	adminDB      *store.Store
	tenantID     string
	projectID    string
	userID       string
	runID        string
	openTrialIDs []string
	openInstIDs  []string
}

func seedFinishRunReleasePGFixture(tb testing.TB, adminDB *store.Store, openCount int) finishRunReleasePGFixture {
	tb.Helper()
	ctx := tb.Context()
	now := time.Now().UTC()

	planID := ids.New(ids.Plan)
	tntID := ids.New(ids.Tenant)
	prjID := ids.New(ids.Project)
	usrID := ids.New(ids.User)
	tgtID := ids.New(ids.Target)
	rtvID := ids.New(ids.RuntimeVersion)
	suiteID := ids.New(ids.EvalSuite)
	runID := ids.New(ids.EvalRun)

	arms := []eval.ArmSpec{
		{ArmKey: "arm-a", RouteGroupID: "mrg_a", AgentVersion: "1.0"},
		{ArmKey: "arm-b", RouteGroupID: "mrg_b", AgentVersion: "2.0"},
	}
	armsJSON, _ := json.Marshal(arms)
	const img = "ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	trialIDs := make([]string, 0, openCount)
	instIDs := make([]string, 0, openCount)
	if err := adminDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		base := []struct {
			q    string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T1', $3)`, []any{tntID, "t1-" + tntID[len(tntID)-10:], planID}},
			{`INSERT INTO users (id, email, name, status) VALUES ($1, $2, 'Admin', 'active')`, []any{usrID, "eval-" + usrID + "@t1.test"}},
			{`INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, 'proj-1', 'proj-1', $3)`, []any{prjID, tntID, usrID}},
			{`INSERT INTO execution_targets (id, tenant_id, name, type, created_by) VALUES ($1, $2, 'docker-1', 'docker', $3)`, []any{tgtID, tntID, usrID}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status, is_default) VALUES ($1, $2, $3, '0.1.0', '0.9.0', 'published', false)`, []any{rtvID, "0.9." + rtvID[len(rtvID)-8:], img}},
			{`INSERT INTO eval_suites (id, tenant_id, project_id, name, seed_kind, seed_ref, verify_recipe, created_by) VALUES ($1, $2, $3, 'bench-suite', 'git_ref', 'refs/heads/main@abc', '{}'::jsonb, $4)`, []any{suiteID, tntID, prjID, usrID}},
			{`INSERT INTO eval_runs (id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, summary, created_by, started_at) VALUES ($1, $2, $3, 'agent_eval', 'advisory', 'running', $4, '{}'::jsonb, $5, $6)`, []any{runID, tntID, suiteID, armsJSON, usrID, now}},
		}
		for _, s := range base {
			if _, err := tx.Exec(ctx, s.q, s.args...); err != nil {
				return err
			}
		}
		for i := range openCount {
			instID := ids.New(ids.Instance)
			trialID := ids.New(ids.EvalTrial)
			instIDs = append(instIDs, instID)
			trialIDs = append(trialIDs, trialID)
			arm := arms[i%len(arms)]
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
				VALUES ($1, $2, $3, $4, $5, 'running', 'running', $6, 'standard', 1000, 1073741824, 10737418240, $7, $8, 'standard', 'ephemeral')`,
				instID, tntID, prjID, usrID, fmt.Sprintf("eval-rel-%04d", i), tgtID, rtvID, img); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO eval_trials (id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version, instance_id, status, drive_state, started_at, created_at)
				VALUES ($1, $2, $3, $4, 'agent_eval', $5, $6, $7, $8, $9, 'running', 'running', $10, $11)`,
				trialID, tntID, runID, suiteID, arm.ArmKey, tgtID, arm.RouteGroupID, arm.AgentVersion, instID, now, now.Add(time.Duration(i)*time.Millisecond)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
				VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
				ids.New(ids.EphemeralLease), tntID, instID, trialID, now.Add(time.Hour)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatalf("seed FinishRun release fixture: %v", err)
	}
	return finishRunReleasePGFixture{
		adminDB:      adminDB,
		tenantID:     tntID,
		projectID:    prjID,
		userID:       usrID,
		runID:        runID,
		openTrialIDs: trialIDs,
		openInstIDs:  instIDs,
	}
}

func (f finishRunReleasePGFixture) reset(tb testing.TB) {
	tb.Helper()
	ctx := tb.Context()
	if err := f.adminDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE eval_runs SET status = 'running', summary = '{}'::jsonb, finished_at = NULL WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.runID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE eval_trials
			SET status = 'running', block_reason = '', grader_results = '{}'::jsonb, ledger_summary = '{}'::jsonb, drive_state = 'running', drive_last_error = '', finished_at = NULL
			WHERE tenant_id = $1 AND id = ANY($2::text[])`,
			f.tenantID, f.openTrialIDs); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET state = 'running', desired_state = 'running', session_revoke_version = 0, delete_after = NULL, status_reason = '', status_message = ''
			WHERE tenant_id = $1 AND id = ANY($2::text[])`,
			f.tenantID, f.openInstIDs); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM operations WHERE tenant_id = $1`, f.tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM instance_events WHERE tenant_id = $1`, f.tenantID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM river_job WHERE kind = $1`, (lifecycle.OperationArgs{}).Kind())
		return err
	}); err != nil {
		tb.Fatalf("reset FinishRun release fixture: %v", err)
	}
}

func TestFinishRunPG18RealProvisionerBatchEndToEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	adminDB, err := store.Open(ctx, pgURL, 4, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adminDB.Close)

	traced := openReleaseTracedPGStore(t, pgURL)
	q := newTestRiverQueue(t, adminDB, traced.pool)
	now := time.Date(2027, 1, 2, 17, 0, 0, 0, time.UTC)
	clk := fixedClock(now)
	rec := audit.NewRecorder(clk)
	instSvc := NewInstanceService(traced, rec, clk, q, ConnectOptions{})

	const n = 20
	fixSeq := seedFinishRunReleasePGFixture(t, adminDB, n)
	fixBat := seedFinishRunReleasePGFixture(t, adminDB, n)

	seqEvalSvc := eval.NewService(eval.Options{
		Store:       traced,
		Audit:       rec,
		Provisioner: testSequentialEvalProvisioner{instances: instSvc},
		Now:         clk.Now,
	})
	traced.tracer.reset()
	if _, err := seqEvalSvc.FinishRun(ctx, fixSeq.tenantID, fixSeq.runID, fixSeq.userID); err != nil {
		t.Fatalf("sequential FinishRun: %v", err)
	}
	beforeQueries := traced.tracer.sqlQueries.Load()
	beforeNotifies := traced.tracer.notifyCalls.Load()

	batEvalSvc := eval.NewService(eval.Options{
		Store:       traced,
		Audit:       rec,
		Provisioner: testBatchedEvalProvisioner{instances: instSvc},
		Now:         clk.Now,
	})
	traced.tracer.reset()
	run, err := batEvalSvc.FinishRun(ctx, fixBat.tenantID, fixBat.runID, fixBat.userID)
	if err != nil {
		t.Fatalf("batched FinishRun: %v", err)
	}
	afterQueries := traced.tracer.sqlQueries.Load()
	afterNotifies := traced.tracer.notifyCalls.Load()

	if run.Status != eval.RunStatusCompleted {
		t.Fatalf("status = %q, want completed", run.Status)
	}
	if beforeQueries < int64(10*n) {
		t.Fatalf("expected sequential baseline >= %d SQL queries, got %d", 10*n, beforeQueries)
	}
	if afterQueries > 20 {
		t.Fatalf("expected batched FinishRun <= 20 SQL queries for N=%d, got %d (before=%d)", n, afterQueries, beforeQueries)
	}
	if beforeNotifies != n || afterNotifies != 1 {
		t.Fatalf("pg_notify counts: before=%d (want %d), after=%d (want 1)", beforeNotifies, n, afterNotifies)
	}

	var deletingCount, purgeOps, riverJobs int
	var auditParamsRaw []byte
	if err := adminDB.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_instances WHERE tenant_id = $1 AND state = 'deleting' AND desired_state = 'stopped' AND session_revoke_version = 1`, fixBat.tenantID).Scan(&deletingCount); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE tenant_id = $1 AND type = 'purge' AND status = 'pending'`, fixBat.tenantID).Scan(&purgeOps); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND args->>'tenant_id' = $2`, (lifecycle.OperationArgs{}).Kind(), fixBat.tenantID).Scan(&riverJobs); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT params_digest FROM audit_logs WHERE tenant_id = $1 AND action = 'finishEvalRun' AND resource_id = $2`, fixBat.tenantID, fixBat.runID).Scan(&auditParamsRaw)
	}); err != nil {
		t.Fatal(err)
	}
	if deletingCount != n || purgeOps != n || riverJobs != n {
		t.Fatalf("state/ops/jobs = (%d, %d, %d), want (%d, %d, %d)", deletingCount, purgeOps, riverJobs, n, n, n)
	}
	var auditParams map[string]any
	if err := json.Unmarshal(auditParamsRaw, &auditParams); err != nil {
		t.Fatalf("unmarshal audit params: %v", err)
	}
	if got := int(auditParams["reconciled_trials"].(float64)); got != n {
		t.Fatalf("audit reconciled_trials = %d, want %d", got, n)
	}
	if got := int(auditParams["released_instances"].(float64)); got != n {
		t.Fatalf("audit released_instances = %d, want %d", got, n)
	}
}

func BenchmarkFinishRunReleasePG18(b *testing.B) {
	ctx := b.Context()
	cases := []struct {
		name    string
		open    int
		batched bool
		rtt     time.Duration
	}{
		{name: "Before_Sequential_Open10_RTT0ms", open: 10, batched: false, rtt: 0},
		{name: "After_Batched_Open10_RTT0ms", open: 10, batched: true, rtt: 0},
		{name: "Before_Sequential_Open50_RTT0ms", open: 50, batched: false, rtt: 0},
		{name: "After_Batched_Open50_RTT0ms", open: 50, batched: true, rtt: 0},
		{name: "Before_Sequential_Open100_RTT0ms", open: 100, batched: false, rtt: 0},
		{name: "After_Batched_Open100_RTT0ms", open: 100, batched: true, rtt: 0},

		{name: "Before_Sequential_Open10_RTT2ms", open: 10, batched: false, rtt: 2 * time.Millisecond},
		{name: "After_Batched_Open10_RTT2ms", open: 10, batched: true, rtt: 2 * time.Millisecond},
		{name: "Before_Sequential_Open50_RTT2ms", open: 50, batched: false, rtt: 2 * time.Millisecond},
		{name: "After_Batched_Open50_RTT2ms", open: 50, batched: true, rtt: 2 * time.Millisecond},
		{name: "Before_Sequential_Open100_RTT2ms", open: 100, batched: false, rtt: 2 * time.Millisecond},
		{name: "After_Batched_Open100_RTT2ms", open: 100, batched: true, rtt: 2 * time.Millisecond},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			pgURL := sharedPGPool.FreshMigratedDB(b)
			adminDB, err := store.Open(ctx, pgURL, 2, "opengent_app")
			if err != nil {
				b.Fatalf("open admin db: %v", err)
			}
			b.Cleanup(adminDB.Close)

			fix := seedFinishRunReleasePGFixture(b, adminDB, tc.open)

			benchURL := pgURL
			if tc.rtt > 0 {
				benchURL = startReleaseTCPDelayProxy(b, pgURL, tc.rtt)
			}
			traced := openReleaseTracedPGStore(b, benchURL)
			q := newTestRiverQueue(b, adminDB, traced.pool)
			clk := fixedClock(time.Date(2027, 1, 2, 18, 0, 0, 0, time.UTC))
			rec := audit.NewRecorder(clk)
			instSvc := NewInstanceService(traced, rec, clk, q, ConnectOptions{})

			var prov eval.TrialInstanceProvisioner = testSequentialEvalProvisioner{instances: instSvc}
			if tc.batched {
				prov = testBatchedEvalProvisioner{instances: instSvc}
			}
			evalSvc := eval.NewService(eval.Options{
				Store:       traced,
				Audit:       rec,
				Provisioner: prov,
				Now:         clk.Now,
			})

			if _, err := evalSvc.FinishRun(ctx, fix.tenantID, fix.runID, fix.userID); err != nil {
				b.Fatalf("warmup FinishRun: %v", err)
			}
			fix.reset(b)

			var totalQueries, totalWireOps, totalNotifies int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				traced.tracer.reset()
				run, err := evalSvc.FinishRun(ctx, fix.tenantID, fix.runID, fix.userID)
				if err != nil {
					b.Fatalf("FinishRun: %v", err)
				}
				if run.Status != eval.RunStatusCompleted {
					b.Fatalf("status = %q, want completed", run.Status)
				}
				totalQueries += traced.tracer.sqlQueries.Load()
				totalWireOps += traced.tracer.wireOps.Load()
				totalNotifies += traced.tracer.notifyCalls.Load()
				b.StopTimer()
				fix.reset(b)
				b.StartTimer()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalQueries)/float64(b.N), "sql_queries/op")
			b.ReportMetric(float64(totalWireOps)/float64(b.N), "wire_ops/op")
			b.ReportMetric(float64(totalNotifies)/float64(b.N), "pg_notify/op")
		})
	}
}
