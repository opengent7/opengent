//go:build integration

package eval_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type evalBenchTracer struct {
	queries atomic.Int64
}

func (t *evalBenchTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	t.queries.Add(1)
	return ctx
}

func (*evalBenchTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func BenchmarkSweepPendingAsyncDrivesPG(b *testing.B) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := storetest.NewPostgresPool(func(ctx context.Context, dbURL string) error {
		return store.Migrate(ctx, dbURL, logger)
	})
	b.Cleanup(func() { _ = pool.Close() })

	ctx := context.Background()
	url := pool.FreshMigratedDB(b)
	db, err := store.Open(ctx, url, 8, "opengent_app")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(db.Close)

	tracer := &evalBenchTracer{}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		b.Fatal(err)
	}
	cfg.MaxConns = 8
	cfg.ConnConfig.Tracer = tracer
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE opengent_app")
		return err
	}
	tracedPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(tracedPool.Close)

	q, _, err := lifecycle.NewQueue(tracedPool, lifecycle.NewController(lifecycle.Options{Store: db, Logger: logger}), 0, logger)
	if err != nil {
		b.Fatal(err)
	}

	const count = 200
	tntID := ids.New(ids.Tenant)
	prjID := ids.New(ids.Project)
	usrID := ids.New(ids.User)
	tgtID := ids.New(ids.Target)
	suiteID := ids.New(ids.EvalSuite)
	runID := ids.New(ids.EvalRun)
	armsJSON, _ := json.Marshal([]eval.ArmSpec{{ArmKey: "arm-a", RouteGroupID: "mrg_a", AgentVersion: "1.0"}})

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Eval Bench', 'pln_default')`, tntID, "ev-"+tntID[len(tntID)-10:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'Eval User')`, usrID, "ev-"+usrID[len(usrID)-10:]+"@example.com"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, $3, 'proj', $4)`, prjID, tntID, "ep-"+prjID[len(prjID)-10:], usrID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'tgt', 'docker', 'tenant')`, tgtID, tntID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO eval_suites (id, tenant_id, project_id, name, seed_kind, seed_ref, verify_recipe, created_by)
			VALUES ($1, $2, $3, 'suite-bench', 'git_ref', 'main', '{}'::jsonb, $4)`, suiteID, tntID, prjID, usrID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO eval_runs (id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, created_by)
			VALUES ($1, $2, $3, 'agent_eval', 'advisory', 'running', $4::jsonb, $5)`, runID, tntID, suiteID, armsJSON, usrID); err != nil {
			return err
		}
		trialIDs := make([]string, count)
		for i := range count {
			trialIDs[i] = ids.New(ids.EvalTrial)
		}
		_, err := tx.Exec(ctx, `INSERT INTO eval_trials (id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, status, drive_state)
			SELECT unnest($1::text[]), $2, $3, $4, 'agent_eval', 'arm-a', $5, 'queued', 'queued'`,
			trialIDs, tntID, runID, suiteID, tgtID)
		return err
	}); err != nil {
		b.Fatal(err)
	}

	svc := eval.NewService(eval.Options{Store: db, DriveQueue: q})
	now := time.Now().UTC()

	var totalRiverSQL int64
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		if _, err := db.Pool().Exec(ctx, `DELETE FROM river_job`); err != nil {
			b.Fatal(err)
		}
		tracer.queries.Store(0)
		b.StartTimer()
		if err := svc.SweepPendingAsyncDrives(ctx, now); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		totalRiverSQL += tracer.queries.Load()
		b.StartTimer()
	}
	b.StopTimer()
	var jobs int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1`, (lifecycle.EvalTrialDriveArgs{}).Kind()).Scan(&jobs); err != nil {
		b.Fatal(err)
	}
	if jobs != count {
		b.Fatalf("jobs = %d, want %d", jobs, count)
	}
	b.ReportMetric(float64(totalRiverSQL)/float64(b.N), "river-sql/op")
}

func TestSweepPendingAsyncDrivesBatchPG(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := storetest.NewPostgresPool(func(ctx context.Context, dbURL string) error {
		return store.Migrate(ctx, dbURL, logger)
	})
	t.Cleanup(func() { _ = pool.Close() })

	ctx := context.Background()
	url := pool.FreshMigratedDB(t)
	db, err := store.Open(ctx, url, 8, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	tracer := &evalBenchTracer{}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 8
	cfg.ConnConfig.Tracer = tracer
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE opengent_app")
		return err
	}
	tracedPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tracedPool.Close)

	q, _, err := lifecycle.NewQueue(tracedPool, lifecycle.NewController(lifecycle.Options{Store: db, Logger: logger}), 0, logger)
	if err != nil {
		t.Fatal(err)
	}

	const count = 200
	tntID := ids.New(ids.Tenant)
	prjID := ids.New(ids.Project)
	usrID := ids.New(ids.User)
	tgtID := ids.New(ids.Target)
	suiteID := ids.New(ids.EvalSuite)
	runID := ids.New(ids.EvalRun)
	armsJSON, _ := json.Marshal([]eval.ArmSpec{{ArmKey: "arm-a", RouteGroupID: "mrg_a", AgentVersion: "1.0"}})

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Eval Test', 'pln_default')`, tntID, "et-"+tntID[len(tntID)-10:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'Eval User')`, usrID, "et-"+usrID[len(usrID)-10:]+"@example.com"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, $3, 'proj', $4)`, prjID, tntID, "ep-"+prjID[len(prjID)-10:], usrID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'tgt', 'docker', 'tenant')`, tgtID, tntID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO eval_suites (id, tenant_id, project_id, name, seed_kind, seed_ref, verify_recipe, created_by)
			VALUES ($1, $2, $3, 'suite-test', 'git_ref', 'main', '{}'::jsonb, $4)`, suiteID, tntID, prjID, usrID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO eval_runs (id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, created_by)
			VALUES ($1, $2, $3, 'agent_eval', 'advisory', 'running', $4::jsonb, $5)`, runID, tntID, suiteID, armsJSON, usrID); err != nil {
			return err
		}
		trialIDs := make([]string, count)
		for i := range count {
			trialIDs[i] = ids.New(ids.EvalTrial)
		}
		_, err := tx.Exec(ctx, `INSERT INTO eval_trials (id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, status, drive_state)
			SELECT unnest($1::text[]), $2, $3, $4, 'agent_eval', 'arm-a', $5, 'queued', 'queued'`,
			trialIDs, tntID, runID, suiteID, tgtID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := eval.NewService(eval.Options{Store: db, DriveQueue: q})
	now := time.Now().UTC()

	tracer.queries.Store(0)
	if err := svc.SweepPendingAsyncDrives(ctx, now); err != nil {
		t.Fatalf("first SweepPendingAsyncDrives: %v", err)
	}
	if got := tracer.queries.Load(); got > 10 {
		t.Fatalf("expected batched InsertMany SQL <= 10 for 200 eval trials, got %d", got)
	}
	if err := svc.SweepPendingAsyncDrives(ctx, now); err != nil {
		t.Fatalf("second SweepPendingAsyncDrives: %v", err)
	}
	var totalJobs, keyedJobs int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE unique_key IS NOT NULL) FROM river_job WHERE kind = $1 AND queue = $2`,
		(lifecycle.EvalTrialDriveArgs{}).Kind(), lifecycle.QueueEvalTrial).Scan(&totalJobs, &keyedJobs); err != nil {
		t.Fatal(err)
	}
	if totalJobs != count || keyedJobs != count {
		t.Fatalf("eval_trial_drive jobs=%d keyed=%d, want %d/%d", totalJobs, keyedJobs, count, count)
	}
}
