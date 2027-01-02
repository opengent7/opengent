//go:build integration

package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type evalPGWireTracer struct {
	sqlQueries atomic.Int64
	wireOps    atomic.Int64
	onQuery    atomic.Pointer[func(sql string)]
}

func (tr *evalPGWireTracer) reset() {
	tr.sqlQueries.Store(0)
	tr.wireOps.Store(0)
}

func (tr *evalPGWireTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.wireOps.Add(1)
	sqlText := strings.TrimSpace(data.SQL)
	switch {
	case strings.EqualFold(sqlText, "begin"),
		strings.EqualFold(sqlText, "commit"),
		strings.EqualFold(sqlText, "rollback"),
		strings.HasPrefix(sqlText, "SELECT set_config('app.tenant_id'"):
	default:
		tr.sqlQueries.Add(1)
	}
	if fn := tr.onQuery.Load(); fn != nil {
		(*fn)(sqlText)
	}
	return ctx
}

func (tr *evalPGWireTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type evalTracedPGStore struct {
	pool   *pgxpool.Pool
	tracer *evalPGWireTracer
}

func openEvalTracedPGStore(tb testing.TB, pgURL string) *evalTracedPGStore {
	tb.Helper()
	ctx := tb.Context()
	cfg, err := pgxpool.ParseConfig(pgURL)
	if err != nil {
		tb.Fatalf("parse pg url: %v", err)
	}
	cfg.MaxConns = 4
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	tracer := &evalPGWireTracer{}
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
	return &evalTracedPGStore{pool: pool, tracer: tracer}
}

func (s *evalTracedPGStore) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (s *evalTracedPGStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) (err error) {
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

type evalTCPDelayProxy struct {
	ln     net.Listener
	target string
	rtt    time.Duration
	turns  atomic.Int64
}

func startEvalTCPDelayProxy(tb testing.TB, pgURL string, rtt time.Duration) (string, *evalTCPDelayProxy) {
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
	p := &evalTCPDelayProxy{ln: ln, target: target, rtt: rtt}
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
		tb.Fatalf("rewrite proxy host/port: %v", err)
	}
	return proxiedURL, p
}

func (p *evalTCPDelayProxy) handle(cli net.Conn) {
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
				p.turns.Add(1)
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

type evalBenchNoSQLProvisioner struct{}

func (evalBenchNoSQLProvisioner) ProvisionTrialInstance(context.Context, *sqlc.Queries, pgx.Tx, TrialInstanceRequest) (string, error) {
	return "ins_stub", nil
}

func (evalBenchNoSQLProvisioner) ReleaseTrialInstance(context.Context, *sqlc.Queries, pgx.Tx, string, string, string) (bool, error) {
	return true, nil
}

type evalBenchLockOnlyProvisioner struct{}

func (evalBenchLockOnlyProvisioner) ProvisionTrialInstance(context.Context, *sqlc.Queries, pgx.Tx, TrialInstanceRequest) (string, error) {
	return "ins_stub", nil
}

func (evalBenchLockOnlyProvisioner) ReleaseTrialInstance(ctx context.Context, q *sqlc.Queries, _ pgx.Tx, tenantID, instanceID, _ string) (bool, error) {
	if _, err := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: tenantID, InstanceID: instanceID}); err != nil {
		return false, err
	}
	if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID}); err != nil {
		return false, err
	}
	return true, nil
}

type finishRunPGFixture struct {
	adminDB      *store.Store
	tenantID     string
	otherTenant  string
	projectID    string
	userID       string
	targetID     string
	suiteID      string
	runID        string
	openTrialIDs []string
}

func seedFinishRunPGFixture(tb testing.TB, adminDB *store.Store, openCount, terminalCount int) finishRunPGFixture {
	tb.Helper()
	ctx := tb.Context()
	now := time.Now().UTC()

	planID := ids.New(ids.Plan)
	tnt1 := ids.New(ids.Tenant)
	tnt2 := ids.New(ids.Tenant)
	prj1 := ids.New(ids.Project)
	usr1 := ids.New(ids.User)
	tgt1 := ids.New(ids.Target)
	rtv1 := ids.New(ids.RuntimeVersion)
	suiteID := ids.New(ids.EvalSuite)
	runID := ids.New(ids.EvalRun)

	arms := []ArmSpec{
		{ArmKey: "arm-a", RouteGroupID: "mrg_a", AgentVersion: "1.0"},
		{ArmKey: "arm-b", RouteGroupID: "mrg_b", AgentVersion: "2.0"},
	}
	armsJSON, _ := json.Marshal(arms)
	passedGrader, _ := json.Marshal(GraderResults{Passed: true})
	passedLedger, _ := json.Marshal(LedgerSummary{
		RequestCount:    1,
		AttemptCount:    1,
		InputTokens:     100,
		OutputTokens:    50,
		TotalLatencyMS:  200,
		TotalCostAmount: "0.01",
	})

	openIDs := make([]string, 0, openCount)
	if err := adminDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		const img = "ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		baseStmts := []struct {
			q    string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T1', $3)`, []any{tnt1, "t1-" + tnt1[4:10], planID}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T2', $3)`, []any{tnt2, "t2-" + tnt2[4:10], planID}},
			{`INSERT INTO users (id, email, name, status) VALUES ($1, $2, 'Admin', 'active')`, []any{usr1, "eval-" + usr1[4:10] + "@t1.test"}},
			{`INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, 'proj-1', 'proj-1', $3)`, []any{prj1, tnt1, usr1}},
			{`INSERT INTO execution_targets (id, tenant_id, name, type, created_by) VALUES ($1, $2, 'docker-1', 'docker', $3)`, []any{tgt1, tnt1, usr1}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status, is_default) VALUES ($1, $2, $3, '0.1.0', '0.9.0', 'published', true)`, []any{rtv1, "0.9." + rtv1[4:8], img}},
			{`INSERT INTO eval_suites (id, tenant_id, project_id, name, seed_kind, seed_ref, verify_recipe, created_by) VALUES ($1, $2, $3, 'bench-suite', 'git_ref', 'refs/heads/main@abc', '{}'::jsonb, $4)`, []any{suiteID, tnt1, prj1, usr1}},
			{`INSERT INTO eval_runs (id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, summary, created_by, started_at) VALUES ($1, $2, $3, 'agent_eval', 'advisory', 'running', $4, '{}'::jsonb, $5, $6)`, []any{runID, tnt1, suiteID, armsJSON, usr1, now}},
		}
		for _, s := range baseStmts {
			if _, err := tx.Exec(ctx, s.q, s.args...); err != nil {
				return err
			}
		}

		for i := range openCount {
			instID := ids.New(ids.Instance)
			trialID := ids.New(ids.EvalTrial)
			openIDs = append(openIDs, trialID)
			arm := arms[i%len(arms)]
			status := TrialStatusRunning
			if i%3 == 0 {
				status = TrialStatusQueued
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
				VALUES ($1, $2, $3, $4, $5, 'running', $6, 'standard', 1000, 1073741824, 10737418240, $7, $8, 'standard', 'ephemeral')`,
				instID, tnt1, prj1, usr1, fmt.Sprintf("eval-open-%04d", i), tgt1, rtv1, img); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO eval_trials (id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version, instance_id, status, drive_state, started_at, created_at)
				VALUES ($1, $2, $3, $4, 'agent_eval', $5, $6, $7, $8, $9, $10, 'running', $11, $12)`,
				trialID, tnt1, runID, suiteID, arm.ArmKey, tgt1, arm.RouteGroupID, arm.AgentVersion, instID, status, now, now.Add(time.Duration(i)*time.Millisecond)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
				VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
				ids.New(ids.EphemeralLease), tnt1, instID, trialID, now.Add(time.Hour)); err != nil {
				return err
			}
			reqID := ids.New(ids.ModelRequest)
			if _, err := tx.Exec(ctx, `
				INSERT INTO llm_usage_events (
					event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
					target_scope, input_tokens, output_tokens, usage_status, status, error_class, method, protocol_path,
					status_code, latency_ms, bytes_in, bytes_out, client_aborted, cost_amount, cost_currency, cost_status, cost_source, occurred_at
				) VALUES ($1, 'request_terminal', $1, $2, $3, $4, $5, 'instance', 'tenant', $6, 40, 'complete', 'succeeded', 'none', 'POST', 'model_gateway', 200, 350, 100, 200, false, 0.02, 'USD', 'priced', 'catalog', $7)`,
				reqID, tnt1, prj1, usr1, instID, int64(120+i), now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO llm_attempts (
					attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind, target_scope,
					route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, status_code, wrote, latency_ms, first_byte_ms, started_at, finished_at
				) VALUES
				($1, $2, $3, 1, $4, $5, $6, 'instance', 'tenant', $7, 'mrr_1', 'mgw_1', 'mga_1', 'm1', 'failed', 'upstream_http', 502, false, 100, 0, $8, $8),
				($9, $2, $3, 2, $4, $5, $6, 'instance', 'tenant', $7, 'mrr_1', 'mgw_1', 'mga_2', 'm1', 'succeeded', 'none', 200, true, 250, 50, $8, $8)`,
				ids.New(ids.LLMAttempt), tnt1, reqID, prj1, usr1, instID, arm.RouteGroupID, now, ids.New(ids.LLMAttempt)); err != nil {
				return err
			}
		}

		for i := range terminalCount {
			trialID := ids.New(ids.EvalTrial)
			arm := arms[i%len(arms)]
			if _, err := tx.Exec(ctx, `
				INSERT INTO eval_trials (id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version, status, grader_results, ledger_summary, drive_state, started_at, finished_at, created_at)
				VALUES ($1, $2, $3, $4, 'agent_eval', $5, $6, $7, $8, 'passed', $9, $10, 'completed', $11, $11, $12)`,
				trialID, tnt1, runID, suiteID, arm.ArmKey, tgt1, arm.RouteGroupID, arm.AgentVersion, passedGrader, passedLedger, now, now.Add(time.Duration(openCount+i)*time.Millisecond)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatalf("seed FinishRun fixture: %v", err)
	}

	return finishRunPGFixture{
		adminDB:      adminDB,
		tenantID:     tnt1,
		otherTenant:  tnt2,
		projectID:    prj1,
		userID:       usr1,
		targetID:     tgt1,
		suiteID:      suiteID,
		runID:        runID,
		openTrialIDs: openIDs,
	}
}

func (f finishRunPGFixture) resetToRunning(tb testing.TB) {
	tb.Helper()
	ctx := tb.Context()
	if err := f.adminDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE eval_runs SET status = 'running', summary = '{}'::jsonb, finished_at = NULL WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.runID); err != nil {
			return err
		}
		if len(f.openTrialIDs) > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE eval_trials
				SET status = 'running', block_reason = '', grader_results = '{}'::jsonb, ledger_summary = '{}'::jsonb, drive_state = 'running', drive_last_error = '', finished_at = NULL
				WHERE tenant_id = $1 AND id = ANY($2::text[])`,
				f.tenantID, f.openTrialIDs); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatalf("reset FinishRun fixture: %v", err)
	}
}

func BenchmarkFinishRunPG18(b *testing.B) {
	ctx := b.Context()
	cases := []struct {
		name     string
		open     int
		terminal int
		rtt      time.Duration
		provKind string
	}{
		{name: "ProvNil_Open1_RTT0ms", open: 1, terminal: 0, rtt: 0},
		{name: "ProvNil_Open10_RTT0ms", open: 10, terminal: 0, rtt: 0},
		{name: "ProvNil_Open50_RTT0ms", open: 50, terminal: 0, rtt: 0},
		{name: "ProvNil_Open200_RTT0ms", open: 200, terminal: 0, rtt: 0},
		{name: "ProvNil_Terminal50_RTT0ms", open: 0, terminal: 50, rtt: 0},

		{name: "ProvNil_Open1_RTT2ms", open: 1, terminal: 0, rtt: 2 * time.Millisecond},
		{name: "ProvNil_Open10_RTT2ms", open: 10, terminal: 0, rtt: 2 * time.Millisecond},
		{name: "ProvNil_Open50_RTT2ms", open: 50, terminal: 0, rtt: 2 * time.Millisecond},
		{name: "ProvNil_Open200_RTT2ms", open: 200, terminal: 0, rtt: 2 * time.Millisecond},
		{name: "ProvNil_Terminal50_RTT2ms", open: 0, terminal: 50, rtt: 2 * time.Millisecond},

		{name: "ProvStub_Open50_RTT0ms", open: 50, terminal: 0, rtt: 0, provKind: "stub"},
		{name: "ProvStub_Open50_RTT2ms", open: 50, terminal: 0, rtt: 2 * time.Millisecond, provKind: "stub"},
		{name: "ProvSQL2_Open50_RTT2ms", open: 50, terminal: 0, rtt: 2 * time.Millisecond, provKind: "sql2"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			pgURL := sharedPGPool.FreshMigratedDB(b)
			adminDB, err := store.Open(ctx, pgURL, 2, "opengent_app")
			if err != nil {
				b.Fatalf("open admin db: %v", err)
			}
			b.Cleanup(adminDB.Close)

			fix := seedFinishRunPGFixture(b, adminDB, tc.open, tc.terminal)

			benchURL := pgURL
			if tc.rtt > 0 {
				benchURL, _ = startEvalTCPDelayProxy(b, pgURL, tc.rtt)
			}
			tracedStore := openEvalTracedPGStore(b, benchURL)
			opts := Options{
				Store: tracedStore,
				Audit: audit.NewRecorder(clock.Real{}),
			}
			switch tc.provKind {
			case "stub":
				opts.Provisioner = evalBenchNoSQLProvisioner{}
			case "sql2":
				opts.Provisioner = evalBenchLockOnlyProvisioner{}
			}
			svc := NewService(opts)

			if _, err := svc.FinishRun(ctx, fix.tenantID, fix.runID, fix.userID); err != nil {
				b.Fatalf("warmup FinishRun: %v", err)
			}
			fix.resetToRunning(b)

			var totalQueries, totalWireOps int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				tracedStore.tracer.reset()
				run, err := svc.FinishRun(ctx, fix.tenantID, fix.runID, fix.userID)
				if err != nil {
					b.Fatalf("FinishRun: %v", err)
				}
				if run.Status != RunStatusCompleted {
					b.Fatalf("status = %q, want completed", run.Status)
				}
				totalQueries += tracedStore.tracer.sqlQueries.Load()
				totalWireOps += tracedStore.tracer.wireOps.Load()
				b.StopTimer()
				fix.resetToRunning(b)
				b.StartTimer()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalQueries)/float64(b.N), "sql_queries/op")
			b.ReportMetric(float64(totalWireOps)/float64(b.N), "wire_ops/op")
		})
	}
}

func legacyFinishRunForParity(ctx context.Context, st Store, prov TrialInstanceProvisioner, tenantID, runID, actorID string) (Run, int, int, error) {
	var (
		out               Run
		reconciledTrials  int
		releasedInstances int
	)
	scope := store.Scope{TenantID: tenantID, UserID: actorID}
	err := st.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		runRow, err := q.GetEvalRun(ctx, sqlc.GetEvalRunParams{TenantID: tenantID, ID: runID})
		if err != nil {
			return err
		}
		runModel := mapRunRow(runRow)
		trialRows, err := q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{
			TenantID: tenantID,
			RunID:    runID,
		})
		if err != nil {
			return err
		}
		trials := make([]Trial, 0, len(trialRows))
		allBlocked := len(trialRows) > 0
		anyBlocked := false
		for _, r := range trialRows {
			tr := mapTrialRow(r)
			if tr.Status == TrialStatusQueued || tr.Status == TrialStatusRunning {
				const reason = "run_finished_before_trial_completed"
				var (
					ledger     LedgerSummary
					leaseBound bool
				)
				if tr.InstanceID != "" {
					leaseBound, err = trialInstanceLeaseBound(ctx, q, tenantID, tr.InstanceID, tr.ID)
					if err != nil {
						return err
					}
					if leaseBound {
						ledger, err = summarizeInstanceLLMLedger(ctx, q, tenantID, tr.InstanceID)
						if err != nil {
							return err
						}
					}
				}
				graderJSON, _ := json.Marshal(GraderResults{Passed: false, FailureReason: reason})
				ledgerJSON, _ := json.Marshal(ledger)
				updated, uerr := q.FinishEvalTrial(ctx, sqlc.FinishEvalTrialParams{
					TenantID:      tenantID,
					ID:            tr.ID,
					Status:        TrialStatusInfraError,
					BlockReason:   reason,
					GraderResults: graderJSON,
					LedgerSummary: ledgerJSON,
				})
				if uerr != nil {
					if errors.Is(uerr, pgx.ErrNoRows) {
						if latest, lerr := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tenantID, ID: tr.ID}); lerr == nil {
							tr = mapTrialRow(latest)
							trials = append(trials, tr)
							if tr.Status == TrialStatusBlocked {
								anyBlocked = true
							} else {
								allBlocked = false
							}
							continue
						}
					}
					return uerr
				}
				tr = mapTrialRow(updated)
				reconciledTrials++
				if leaseBound && prov != nil {
					rel, rerr := prov.ReleaseTrialInstance(ctx, q, tx, tenantID, tr.InstanceID, tr.ID)
					if rerr != nil {
						return rerr
					}
					if rel {
						releasedInstances++
					}
				}
			}
			trials = append(trials, tr)
			if tr.Status == TrialStatusBlocked {
				anyBlocked = true
			} else {
				allBlocked = false
			}
		}
		summary := CompareTrialArms(runModel.VerdictMode, runModel.Arms, trials)
		status := RunStatusCompleted
		if allBlocked && anyBlocked {
			status = RunStatusBlocked
		}
		summaryJSON, _ := json.Marshal(summary)
		row, err := q.FinishEvalRun(ctx, sqlc.FinishEvalRunParams{
			TenantID: tenantID,
			ID:       runID,
			Status:   status,
			Summary:  summaryJSON,
		})
		if err != nil {
			return err
		}
		out = mapRunRow(row)
		return nil
	})
	return out, reconciledTrials, releasedInstances, err
}

func TestFinishRunBatchPG18ParityWithLegacy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	adminDB, err := store.Open(ctx, pgURL, 4, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adminDB.Close)
	traced := openEvalTracedPGStore(t, pgURL)

	now := time.Now().UTC()
	planID := ids.New(ids.Plan)
	tntID := ids.New(ids.Tenant)
	prjID := ids.New(ids.Project)
	usrID := ids.New(ids.User)
	tgtID := ids.New(ids.Target)
	rtvID := ids.New(ids.RuntimeVersion)
	suiteID := ids.New(ids.EvalSuite)
	arms := []ArmSpec{
		{ArmKey: "arm-a", RouteGroupID: "mrg_a", AgentVersion: "1.0"},
		{ArmKey: "arm-b", RouteGroupID: "mrg_b", AgentVersion: "2.0"},
	}
	armsJSON, _ := json.Marshal(arms)
	const img = "ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	seedIdenticalRun := func(prefix string) (string, []string) {
		runID := ids.New(ids.EvalRun)
		trialIDs := make([]string, 0, 10)
		if err := adminDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				INSERT INTO eval_runs (id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, summary, created_by, started_at)
				VALUES ($1, $2, $3, 'agent_eval', 'advisory', 'running', $4, '{}'::jsonb, $5, $6)`,
				runID, tntID, suiteID, armsJSON, usrID, now); err != nil {
				return err
			}
			newInst := func(label string) (string, error) {
				id := ids.New(ids.Instance)
				_, err := tx.Exec(ctx, `
					INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, data_class)
					VALUES ($1, $2, $3, $4, $5, 'running', $6, 'standard', 1000, 1073741824, 10737418240, $7, $8, 'standard', 'ephemeral')`,
					id, tntID, prjID, usrID, prefix+"-"+label, tgtID, rtvID, img)
				return id, err
			}
			insertTrial := func(idx int, arm ArmSpec, status, instID, driveState string, grader, ledger []byte) (string, error) {
				tid := ids.New(ids.EvalTrial)
				trialIDs = append(trialIDs, tid)
				var instArg any
				if instID != "" {
					instArg = instID
				}
				if len(grader) == 0 {
					grader = []byte(`{}`)
				}
				if len(ledger) == 0 {
					ledger = []byte(`{}`)
				}
				_, err := tx.Exec(ctx, `
					INSERT INTO eval_trials (id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version, instance_id, status, grader_results, ledger_summary, drive_state, started_at, created_at)
					VALUES ($1, $2, $3, $4, 'agent_eval', $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
					tid, tntID, runID, suiteID, arm.ArmKey, tgtID, arm.RouteGroupID, arm.AgentVersion, instArg, status, grader, ledger, driveState, now, now.Add(time.Duration(idx)*time.Millisecond))
				return tid, err
			}

			passedG, _ := json.Marshal(GraderResults{Passed: true})
			passedL, _ := json.Marshal(LedgerSummary{RequestCount: 2, InputTokens: 300, OutputTokens: 100, TotalLatencyMS: 400, TotalCostAmount: "0.03"})
			if _, err := insertTrial(0, arms[0], TrialStatusPassed, "", DriveStateCompleted, passedG, passedL); err != nil {
				return err
			}
			if _, err := insertTrial(1, arms[1], TrialStatusBlocked, "", DriveStateFailed, []byte(`{"passed":false}`), nil); err != nil {
				return err
			}
			if _, err := insertTrial(2, arms[0], TrialStatusQueued, "", DriveStateNone, nil, nil); err != nil {
				return err
			}
			instNoLease, err := newInst("no-lease")
			if err != nil {
				return err
			}
			if _, err := insertTrial(3, arms[0], TrialStatusRunning, instNoLease, DriveStateQueued, nil, nil); err != nil {
				return err
			}
			instRV, err := newInst("rv")
			if err != nil {
				return err
			}
			tidRV, err := insertTrial(4, arms[1], TrialStatusRunning, instRV, DriveStateWaitingSandbox, nil, nil)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at) VALUES ($1, $2, $3, 'runtime_verification', $4, $5)`,
				ids.New(ids.EphemeralLease), tntID, instRV, tidRV, now.Add(time.Hour)); err != nil {
				return err
			}
			instShared, err := newInst("shared")
			if err != nil {
				return err
			}
			if _, err := insertTrial(5, arms[0], TrialStatusRunning, instShared, DriveStateRunning, nil, nil); err != nil {
				return err
			}
			tidOwner, err := insertTrial(6, arms[1], TrialStatusRunning, instShared, DriveStateRunning, nil, nil)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at) VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
				ids.New(ids.EphemeralLease), tntID, instShared, tidOwner, now.Add(time.Hour)); err != nil {
				return err
			}
			reqShared := ids.New(ids.ModelRequest)
			if _, err := tx.Exec(ctx, `
				INSERT INTO llm_usage_events (
					event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
					target_scope, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
					usage_status, status, error_class, method, protocol_path, status_code, latency_ms, bytes_in, bytes_out,
					client_aborted, cost_amount, cost_currency, cost_status, cost_source, occurred_at
				) VALUES
				($1, 'request_terminal', $1, $2, $3, $4, $5, 'instance', 'tenant', 150, 50, 10, 5, 15, 'complete', 'succeeded', 'none', 'POST', 'model_gateway', 200, 420, 100, 200, false, 0.035, 'USD', 'priced', 'catalog', $6),
				($7, 'request_terminal', $7, $2, $3, $4, $5, 'instance', 'tenant', 10, 0, 0, 0, 0, 'complete', 'failed', 'upstream_http', 'POST', 'model_gateway', 502, 80, 50, 0, false, 0, 'USD', 'priced', 'catalog', $6),
				($8, 'request_terminal', $8, $2, $3, $4, $5, 'virtual_key', 'tenant', 99999, 99999, 0, 0, 0, 'complete', 'succeeded', 'none', 'POST', 'model_gateway', 200, 99999, 100, 200, false, 99.99, 'USD', 'priced', 'catalog', $6)`,
				reqShared, tntID, prjID, usrID, instShared, now, ids.New(ids.ModelRequest), ids.New(ids.ModelRequest)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO llm_attempts (
					attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind, target_scope,
					route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, status_code, wrote, latency_ms, first_byte_ms, started_at, finished_at
				) VALUES
				($1, $2, $3, 1, $4, $5, $6, 'instance', 'tenant', 'mrg_b', 'mrr_1', 'mgw_1', 'mga_1', 'm1', 'failed', 'upstream_http', 502, false, 100, 0, $7, $7),
				($8, $2, $3, 2, $4, $5, $6, 'instance', 'tenant', 'mrg_b', 'mrr_1', 'mgw_1', 'mga_2', 'm1', 'succeeded', 'none', 200, true, 320, 50, $7, $7),
				($9, $2, $10, 2, $4, $5, $6, 'virtual_key', 'tenant', 'mrg_b', 'mrr_1', 'mgw_1', 'mga_2', 'm1', 'succeeded', 'none', 200, true, 999, 50, $7, $7)`,
				ids.New(ids.LLMAttempt), tntID, reqShared, prjID, usrID, instShared, now, ids.New(ids.LLMAttempt), ids.New(ids.LLMAttempt), ids.New(ids.ModelRequest)); err != nil {
				return err
			}

			instZero, err := newInst("zero")
			if err != nil {
				return err
			}
			tidZero, err := insertTrial(7, arms[0], TrialStatusRunning, instZero, DriveStateRunning, nil, nil)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at) VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
				ids.New(ids.EphemeralLease), tntID, instZero, tidZero, now.Add(time.Hour)); err != nil {
				return err
			}

			instAttOnly, err := newInst("att-only")
			if err != nil {
				return err
			}
			tidAttOnly, err := insertTrial(8, arms[1], TrialStatusRunning, instAttOnly, DriveStateRunning, nil, nil)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at) VALUES ($1, $2, $3, 'agent_eval', $4, $5)`,
				ids.New(ids.EphemeralLease), tntID, instAttOnly, tidAttOnly, now.Add(time.Hour)); err != nil {
				return err
			}
			reqAttOnly := ids.New(ids.ModelRequest)
			if _, err := tx.Exec(ctx, `
				INSERT INTO llm_attempts (
					attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind, target_scope,
					route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, status_code, wrote, latency_ms, first_byte_ms, started_at, finished_at
				) VALUES
				($1, $2, $3, 1, $4, $5, $6, 'instance', 'tenant', 'mrg_b', 'mrr_1', 'mgw_1', 'mga_1', 'm1', 'failed', 'upstream_http', 502, false, 100, 0, $7, $7),
				($8, $2, $3, 2, $4, $5, $6, 'instance', 'tenant', 'mrg_b', 'mrr_1', 'mgw_1', 'mga_2', 'm1', 'failed', 'upstream_http', 503, false, 120, 0, $7, $7)`,
				ids.New(ids.LLMAttempt), tntID, reqAttOnly, prjID, usrID, instAttOnly, now, ids.New(ids.LLMAttempt)); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("seed parity run %s: %v", prefix, err)
		}
		return runID, trialIDs
	}

	if err := adminDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			q    string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Parity', $3)`, []any{tntID, "par-" + tntID[4:10], planID}},
			{`INSERT INTO users (id, email, name, status) VALUES ($1, $2, 'Admin', 'active')`, []any{usrID, "par-" + usrID[4:10] + "@t.test"}},
			{`INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, 'proj-p', 'proj-p', $3)`, []any{prjID, tntID, usrID}},
			{`INSERT INTO execution_targets (id, tenant_id, name, type, created_by) VALUES ($1, $2, 'docker-p', 'docker', $3)`, []any{tgtID, tntID, usrID}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status, is_default) VALUES ($1, $2, $3, '0.1.0', '0.9.0', 'published', true)`, []any{rtvID, "0.9." + rtvID[4:8], img}},
			{`INSERT INTO eval_suites (id, tenant_id, project_id, name, seed_kind, seed_ref, verify_recipe, created_by) VALUES ($1, $2, $3, 'parity-suite', 'git_ref', 'refs/heads/main@abc', '{}'::jsonb, $4)`, []any{suiteID, tntID, prjID, usrID}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.q, s.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	legacyRunID, legacyTrialIDs := seedIdenticalRun("legacy")
	batchRunID, batchTrialIDs := seedIdenticalRun("batch")

	legacyProv := &recordingProvisioner{defaultOk: true}
	legacyRun, legacyRec, legacyRel, err := legacyFinishRunForParity(ctx, adminDB, legacyProv, tntID, legacyRunID, usrID)
	if err != nil {
		t.Fatalf("legacyFinishRunForParity: %v", err)
	}

	batchProv := &recordingProvisioner{defaultOk: true}
	svc := NewService(Options{
		Store:       traced,
		Provisioner: batchProv,
		Audit:       audit.NewRecorder(clock.Real{}),
	})
	traced.tracer.reset()
	batchRun, err := svc.FinishRun(ctx, tntID, batchRunID, usrID)
	if err != nil {
		t.Fatalf("FinishRun batch: %v", err)
	}
	if got := traced.tracer.sqlQueries.Load(); got != 8 {
		t.Fatalf("batched FinishRun executed %d SQL queries, want 8", got)
	}
	if batchRun.Status != legacyRun.Status || !reflect.DeepEqual(batchRun.Summary, legacyRun.Summary) {
		t.Fatalf("Run mismatch:\nbatch =%+v\nlegacy=%+v", batchRun.Summary, legacyRun.Summary)
	}
	if len(batchProv.calls) != len(legacyProv.calls) || len(batchProv.calls) != legacyRel || legacyRec != 7 {
		t.Fatalf("release/reconcile mismatch: batchReleases=%d legacyReleases=%d legacyRec=%d", len(batchProv.calls), len(legacyProv.calls), legacyRec)
	}

	loadTrials := func(runID string) []Trial {
		var rows []sqlc.EvalTrial
		if err := adminDB.WithScope(ctx, store.Scope{TenantID: tntID}, func(q *sqlc.Queries) error {
			var qerr error
			rows, qerr = q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{TenantID: tntID, RunID: runID})
			return qerr
		}); err != nil {
			t.Fatal(err)
		}
		out := make([]Trial, len(rows))
		for i, r := range rows {
			out[i] = mapTrialRow(r)
		}
		return out
	}
	legacyTrials := loadTrials(legacyRunID)
	batchTrials := loadTrials(batchRunID)
	if len(legacyTrials) != len(batchTrials) || len(legacyTrials) != len(legacyTrialIDs) || len(batchTrials) != len(batchTrialIDs) {
		t.Fatalf("trial count mismatch: legacy=%d batch=%d", len(legacyTrials), len(batchTrials))
	}
	for i := range legacyTrials {
		lt, bt := legacyTrials[i], batchTrials[i]
		if lt.Status != bt.Status || lt.BlockReason != bt.BlockReason || lt.DriveState != bt.DriveState ||
			lt.DriveLastError != bt.DriveLastError || !reflect.DeepEqual(lt.GraderResults, bt.GraderResults) ||
			!reflect.DeepEqual(lt.LedgerSummary, bt.LedgerSummary) {
			t.Fatalf("trial[%d] parity mismatch:\nbatch =status=%q reason=%q drive=%q err=%q grader=%+v ledger=%+v\nlegacy=status=%q reason=%q drive=%q err=%q grader=%+v ledger=%+v",
				i, bt.Status, bt.BlockReason, bt.DriveState, bt.DriveLastError, bt.GraderResults, bt.LedgerSummary,
				lt.Status, lt.BlockReason, lt.DriveState, lt.DriveLastError, lt.GraderResults, lt.LedgerSummary)
		}
	}
	if batchTrials[7].LedgerSummary.TotalCostAmount != "0" || batchTrials[2].LedgerSummary.TotalCostAmount != "" || batchTrials[5].LedgerSummary.TotalCostAmount != "" {
		t.Fatalf("zero-row cost default mismatch: boundZero=%+v noInst=%+v wrongOwner=%+v",
			batchTrials[7].LedgerSummary, batchTrials[2].LedgerSummary, batchTrials[5].LedgerSummary)
	}
	if batchTrials[8].LedgerSummary.AttemptCount != 2 || batchTrials[8].LedgerSummary.FailoverCount != 1 || batchTrials[8].LedgerSummary.TotalCostAmount != "0" {
		t.Fatalf("attempts-only bound trial mismatch: %+v", batchTrials[8].LedgerSummary)
	}
}

func TestFinishRunBatchPG18RLSTenantIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, pgURL, 4, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	fix := seedFinishRunPGFixture(t, db, 4, 0)
	var instIDs []string
	if err := db.WithScope(ctx, store.Scope{TenantID: fix.tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{TenantID: fix.tenantID, RunID: fix.runID})
		if err != nil {
			return err
		}
		for _, r := range rows {
			instIDs = append(instIDs, r.InstanceID.String)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{TenantID: fix.otherTenant}, func(q *sqlc.Queries, _ pgx.Tx) error {
		leases, err := q.ListEphemeralLeasesByInstances(ctx, sqlc.ListEphemeralLeasesByInstancesParams{
			TenantID: fix.tenantID, InstanceIds: instIDs,
		})
		if err != nil || len(leases) != 0 {
			t.Fatalf("RLS violation on ListEphemeralLeasesByInstances: len=%d err=%v", len(leases), err)
		}
		ledgers, err := q.SummarizeInstanceLLMLedgerForEvalBatch(ctx, sqlc.SummarizeInstanceLLMLedgerForEvalBatchParams{
			TenantID: fix.tenantID, InstanceIds: instIDs,
		})
		if err != nil || len(ledgers) != 0 {
			t.Fatalf("RLS violation on SummarizeInstanceLLMLedgerForEvalBatch: len=%d err=%v", len(ledgers), err)
		}
		attempts, err := q.SummarizeInstanceLLMAttemptsForEvalBatch(ctx, sqlc.SummarizeInstanceLLMAttemptsForEvalBatchParams{
			TenantID: fix.tenantID, InstanceIds: instIDs,
		})
		if err != nil || len(attempts) != 0 {
			t.Fatalf("RLS violation on SummarizeInstanceLLMAttemptsForEvalBatch: len=%d err=%v", len(attempts), err)
		}
		fetched, err := q.GetEvalTrialsByIDs(ctx, sqlc.GetEvalTrialsByIDsParams{
			TenantID: fix.tenantID, Ids: fix.openTrialIDs,
		})
		if err != nil || len(fetched) != 0 {
			t.Fatalf("RLS violation on GetEvalTrialsByIDs: len=%d err=%v", len(fetched), err)
		}
		summaries := make([]string, len(fix.openTrialIDs))
		for i := range summaries {
			summaries[i] = `{}`
		}
		updated, err := q.FinishEvalTrialsBatch(ctx, sqlc.FinishEvalTrialsBatchParams{
			TenantID:        fix.tenantID,
			Ids:             fix.openTrialIDs,
			LedgerSummaries: summaries,
			Status:          TrialStatusInfraError,
			BlockReason:     "cross_tenant_attempt",
			GraderResults:   []byte(`{"passed":false}`),
		})
		if err != nil || len(updated) != 0 {
			t.Fatalf("RLS violation on FinishEvalTrialsBatch: len=%d err=%v", len(updated), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.WithScope(ctx, store.Scope{TenantID: fix.tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{TenantID: fix.tenantID, RunID: fix.runID})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.Status != TrialStatusQueued && r.Status != TrialStatusRunning {
				t.Fatalf("tenant 1 trial %s mutated by cross-tenant call: status=%q", r.ID, r.Status)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFinishRunBatchPG18VirtualKeyExclusion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, pgURL, 4, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	fix := seedFinishRunPGFixture(t, db, 3, 0)
	now := time.Now().UTC()
	var trialInsts []string
	if err := db.WithScope(ctx, store.Scope{TenantID: fix.tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{TenantID: fix.tenantID, RunID: fix.runID})
		if err != nil {
			return err
		}
		for _, r := range rows {
			trialInsts = append(trialInsts, r.InstanceID.String)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM llm_usage_events WHERE tenant_id = $1 AND instance_id = $2`, fix.tenantID, trialInsts[2]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM llm_attempts WHERE tenant_id = $1 AND instance_id = $2`, fix.tenantID, trialInsts[2]); err != nil {
			return err
		}
		for _, instID := range trialInsts {
			vkReq := ids.New(ids.ModelRequest)
			if _, err := tx.Exec(ctx, `
				INSERT INTO llm_usage_events (
					event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind,
					target_scope, input_tokens, output_tokens, usage_status, status, error_class, method, protocol_path,
					status_code, latency_ms, bytes_in, bytes_out, client_aborted, cost_amount, cost_currency, cost_status, cost_source, occurred_at
				) VALUES ($1, 'request_terminal', $1, $2, $3, $4, $5, 'virtual_key', 'tenant', 88888, 77777, 'complete', 'failed', 'upstream_http', 'POST', 'model_gateway', 502, 55555, 100, 200, false, 123.45, 'USD', 'priced', 'catalog', $6)`,
				vkReq, fix.tenantID, fix.projectID, fix.userID, instID, now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO llm_attempts (
					attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind, target_scope,
					route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, status_code, wrote, latency_ms, first_byte_ms, started_at, finished_at
				) VALUES ($1, $2, $3, 2, $4, $5, $6, 'virtual_key', 'tenant', 'mrg_a', 'mrr_1', 'mgw_1', 'mga_1', 'm1', 'failed', 'upstream_http', 502, false, 999, 0, $7, $7)`,
				ids.New(ids.LLMAttempt), fix.tenantID, vkReq, fix.projectID, fix.userID, instID, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(Options{Store: db, Audit: audit.NewRecorder(clock.Real{})})
	run, err := svc.FinishRun(ctx, fix.tenantID, fix.runID, fix.userID)
	if err != nil {
		t.Fatalf("FinishRun: %v", err)
	}
	if err := db.WithScope(ctx, store.Scope{TenantID: fix.tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{TenantID: fix.tenantID, RunID: fix.runID})
		if err != nil {
			return err
		}
		t0, t1, t2 := mapTrialRow(rows[0]), mapTrialRow(rows[1]), mapTrialRow(rows[2])
		if t0.LedgerSummary.RequestCount != 1 || t0.LedgerSummary.InputTokens != 120 || t0.LedgerSummary.AttemptCount != 2 || t0.LedgerSummary.FailoverCount != 1 || t0.LedgerSummary.ErrorCount != 0 {
			t.Fatalf("virtual_key leaked into trial 0: %+v", t0.LedgerSummary)
		}
		if t1.LedgerSummary.RequestCount != 1 || t1.LedgerSummary.InputTokens != 121 || t1.LedgerSummary.AttemptCount != 2 || t1.LedgerSummary.FailoverCount != 1 || t1.LedgerSummary.ErrorCount != 0 {
			t.Fatalf("virtual_key leaked into trial 1: %+v", t1.LedgerSummary)
		}
		if t2.LedgerSummary != (LedgerSummary{TotalCostAmount: "0"}) {
			t.Fatalf("virtual_key-only instance leaked into trial 2: %+v", t2.LedgerSummary)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, a := range run.Summary.Arms {
		if a.TotalTokens >= 1000 {
			t.Fatalf("virtual_key tokens leaked into run summary: %+v", run.Summary.Arms)
		}
	}
}

func TestFinishRunBatchPG18ConcurrentTrialCompletionRace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("one_and_two_trials_complete_concurrently_before_batch_update", func(t *testing.T) {
		t.Parallel()
		for _, raceCount := range []int{1, 2} {
			t.Run(fmt.Sprintf("raced_%d", raceCount), func(t *testing.T) {
				t.Parallel()
				pgURL := sharedPGPool.FreshMigratedDB(t)
				adminDB, err := store.Open(ctx, pgURL, 4, "opengent_app")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(adminDB.Close)
				traced := openEvalTracedPGStore(t, pgURL)

				fix := seedFinishRunPGFixture(t, adminDB, 4, 0)
				racedIDs := fix.openTrialIDs[:raceCount]
				var triggered atomic.Bool
				hook := func(sqlText string) {
					if !strings.Contains(sqlText, "-- name: FinishEvalTrialsBatch ") || !triggered.CompareAndSwap(false, true) {
						return
					}
					if err := adminDB.WithScopeTx(ctx, store.Scope{TenantID: fix.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
						for _, id := range racedIDs {
							if _, err := tx.Exec(ctx, `
								UPDATE eval_trials
								SET status = 'passed', grader_results = '{"passed":true}'::jsonb,
								    ledger_summary = '{"request_count":9,"input_tokens":900,"output_tokens":100,"total_latency_ms":500,"total_cost_amount":"0.5"}'::jsonb,
								    drive_state = 'completed', finished_at = now(), updated_at = now()
								WHERE tenant_id = $1 AND id = $2`,
								fix.tenantID, id); err != nil {
								return err
							}
						}
						return nil
					}); err != nil {
						t.Errorf("concurrent trial update failed: %v", err)
					}
				}
				traced.tracer.onQuery.Store(&hook)

				prov := &recordingProvisioner{defaultOk: true}
				svc := NewService(Options{
					Store:       traced,
					Provisioner: prov,
					Audit:       audit.NewRecorder(clock.Real{}),
				})
				traced.tracer.reset()
				run, err := svc.FinishRun(ctx, fix.tenantID, fix.runID, fix.userID)
				if err != nil {
					t.Fatalf("FinishRun: %v", err)
				}
				if !triggered.Load() {
					t.Fatal("expected concurrent race hook to fire before FinishEvalTrialsBatch")
				}
				if got := traced.tracer.sqlQueries.Load(); got != 9 {
					t.Fatalf("sqlQueries = %d, want 9 (8 base + 1 missing-trial fallback)", got)
				}
				if len(prov.calls) != 4-raceCount {
					t.Fatalf("released %d instances, want %d (raced trials must not be released)", len(prov.calls), 4-raceCount)
				}
				var passed, infra int
				for _, a := range run.Summary.Arms {
					passed += a.TrialsPassed
					infra += a.TrialsInfraErr
				}
				if passed != raceCount || infra != 4-raceCount {
					t.Fatalf("verdict counts passed=%d infra=%d, want %d/%d", passed, infra, raceCount, 4-raceCount)
				}
			})
		}
	})

	t.Run("all_open_trials_concurrently_blocked_marks_run_blocked", func(t *testing.T) {
		t.Parallel()
		pgURL := sharedPGPool.FreshMigratedDB(t)
		adminDB, err := store.Open(ctx, pgURL, 4, "opengent_app")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(adminDB.Close)
		traced := openEvalTracedPGStore(t, pgURL)

		fix := seedFinishRunPGFixture(t, adminDB, 3, 0)
		var triggered atomic.Bool
		hook := func(sqlText string) {
			if !strings.Contains(sqlText, "-- name: FinishEvalTrialsBatch ") || !triggered.CompareAndSwap(false, true) {
				return
			}
			if err := adminDB.WithScopeTx(ctx, store.Scope{TenantID: fix.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `
					UPDATE eval_trials
					SET status = 'blocked', block_reason = $3, grader_results = '{"passed":false,"failure_reason":"revoked"}'::jsonb,
					    drive_state = 'failed', finished_at = now(), updated_at = now()
					WHERE tenant_id = $1 AND id = ANY($2::text[])`,
					fix.tenantID, fix.openTrialIDs, domain.EvalBlockReasonApprovalRevoked)
				return err
			}); err != nil {
				t.Errorf("concurrent block update failed: %v", err)
			}
		}
		traced.tracer.onQuery.Store(&hook)

		prov := &recordingProvisioner{defaultOk: true}
		svc := NewService(Options{Store: traced, Provisioner: prov})
		run, err := svc.FinishRun(ctx, fix.tenantID, fix.runID, fix.userID)
		if err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if run.Status != RunStatusBlocked {
			t.Fatalf("status = %q, want blocked", run.Status)
		}
		if len(prov.calls) != 0 {
			t.Fatalf("expected 0 releases when all trials were already blocked, got %d", len(prov.calls))
		}
	})
}

func TestFinishRunBatchPG18ProvisionerErrorRollsBackAllTrials(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, pgURL, 4, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	fix := seedFinishRunPGFixture(t, db, 5, 0)
	boom := errors.New("release failed mid-batch")
	prov := &recordingProvisioner{
		defaultOk: true,
		errByID:   map[string]error{fix.openTrialIDs[2]: boom},
	}
	svc := NewService(Options{Store: db, Provisioner: prov, Audit: audit.NewRecorder(clock.Real{})})
	_, err = svc.FinishRun(ctx, fix.tenantID, fix.runID, fix.userID)
	if !errors.Is(err, boom) {
		t.Fatalf("FinishRun err = %v, want %v", err, boom)
	}

	if err := db.WithScope(ctx, store.Scope{TenantID: fix.tenantID}, func(q *sqlc.Queries) error {
		runRow, err := q.GetEvalRun(ctx, sqlc.GetEvalRunParams{TenantID: fix.tenantID, ID: fix.runID})
		if err != nil {
			return err
		}
		if runRow.Status != RunStatusRunning {
			t.Fatalf("run status = %q after rollback, want running", runRow.Status)
		}
		rows, err := q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{TenantID: fix.tenantID, RunID: fix.runID})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.Status != TrialStatusQueued && r.Status != TrialStatusRunning {
				t.Fatalf("trial %s was not rolled back: status=%q", r.ID, r.Status)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFinishRunBatchPG18BatchProvisionerAuditAndRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, pgURL, 4, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	fix := seedFinishRunPGFixture(t, db, 6, 0)
	prov := &batchRecordingProvisioner{useCount: true, batchReturn: 4}
	svc := NewService(Options{Store: db, Provisioner: prov, Audit: audit.NewRecorder(clock.Real{})})
	run, err := svc.FinishRun(ctx, fix.tenantID, fix.runID, fix.userID)
	if err != nil {
		t.Fatalf("FinishRun: %v", err)
	}
	if run.Status != RunStatusCompleted {
		t.Fatalf("status = %q, want completed", run.Status)
	}
	if len(prov.singleCalls) != 0 || len(prov.batchCalls) != 1 || len(prov.batchCalls[0]) != 6 {
		t.Fatalf("unexpected provisioner calls: single=%d batch=%d items=%d", len(prov.singleCalls), len(prov.batchCalls), len(prov.batchCalls[0]))
	}
	var auditParamsRaw []byte
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT params_digest FROM audit_logs WHERE tenant_id = $1 AND action = 'finishEvalRun' AND resource_id = $2`, fix.tenantID, fix.runID).Scan(&auditParamsRaw)
	}); err != nil {
		t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal(auditParamsRaw, &params); err != nil {
		t.Fatalf("unmarshal audit params: %v", err)
	}
	if got := int(params["released_instances"].(float64)); got != 4 {
		t.Fatalf("audit released_instances = %d, want 4", got)
	}
}
