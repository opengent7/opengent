//go:build integration

package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type sqlCountingTracer struct {
	queries atomic.Int64
}

func (t *sqlCountingTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	t.queries.Add(1)
	return ctx
}

func (*sqlCountingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type countingPgxTx struct {
	pgx.Tx
	stmts *atomic.Int64
}

func (c *countingPgxTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.stmts.Add(1)
	return c.Tx.Exec(ctx, sql, args...)
}

func (c *countingPgxTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.stmts.Add(1)
	return c.Tx.Query(ctx, sql, args...)
}

func (c *countingPgxTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.stmts.Add(1)
	return c.Tx.QueryRow(ctx, sql, args...)
}

func (c *countingPgxTx) CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error) {
	c.stmts.Add(1)
	return c.Tx.CopyFrom(ctx, tableName, columnNames, rowSrc)
}

func (c *countingPgxTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	c.stmts.Add(1)
	return c.Tx.SendBatch(ctx, b)
}

type countingStoreWrapper struct {
	inner     *store.Store
	scopeTxN  atomic.Int64
	scopeRead atomic.Int64
}

func (w *countingStoreWrapper) WithScope(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	w.scopeRead.Add(1)
	return w.inner.WithScope(ctx, sc, fn)
}

func (w *countingStoreWrapper) WithScopeTx(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	w.scopeTxN.Add(1)
	return w.inner.WithScopeTx(ctx, sc, fn)
}

func openBenchQueueDB(tb testing.TB) (*store.Store, *pgxpool.Pool, *sqlCountingTracer, *slog.Logger) {
	tb.Helper()
	ctx := context.Background()
	url := sharedPGPool.FreshMigratedDB(tb)
	db, err := store.Open(ctx, url, 8, "opengent_app")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(db.Close)

	tracer := &sqlCountingTracer{}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		tb.Fatal(err)
	}
	cfg.MaxConns = 8
	cfg.ConnConfig.Tracer = tracer
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE opengent_app")
		return err
	}
	tracedPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(tracedPool.Close)
	return db, tracedPool, tracer, integrationDiscard
}

func seedBenchTenantPG(tb testing.TB, db *store.Store) pgBatchSeed {
	tb.Helper()
	ctx := context.Background()
	s := pgBatchSeed{
		planID: ids.New(ids.Plan),
		tntID:  ids.New(ids.Tenant),
		prjID:  ids.New(ids.Project),
		usrID:  ids.New(ids.User),
		rtvID:  ids.New(ids.RuntimeVersion),
		tgtID:  ids.New(ids.Target),
		nodID:  ids.New(ids.Node),
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Bench Plan')`, s.planID, "p-"+s.planID[len(s.planID)-12:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'Bench Tenant', $3)`, s.tntID, "t-"+s.tntID[len(s.tntID)-12:], s.planID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'Bench Owner')`, s.usrID, "u-"+s.usrID[len(s.usrID)-12:]+"@example.com"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, created_by) VALUES ($1, $2, $3, 'proj', $4)`, s.prjID, s.tntID, "pr-"+s.prjID[len(s.prjID)-12:], s.usrID); err != nil {
			return err
		}
		digest := sha256.Sum256([]byte(s.rtvID))
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, $2, $3, '1.0.0', 'published')`,
			s.rtvID, "1.0."+s.rtvID[len(s.rtvID)-12:], "img@sha256:"+hex.EncodeToString(digest[:])); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'docker-tgt', 'docker', 'tenant')`, s.tgtID, s.tntID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, durable_stop_ack, firewall_healthy, firewall_status) VALUES ($1, $2, $3, 'nod-bench', true, true, 'healthy')`, s.nodID, s.tntID, s.tgtID)
		return err
	}); err != nil {
		tb.Fatal(err)
	}
	return s
}

func BenchmarkRequestStopPG(b *testing.B) {
	for _, n := range []int{100, 500} {
		b.Run(fmt.Sprintf("N%d_mixed_with_conflicts", n), func(b *testing.B) {
			ctx := context.Background()
			db, tracedPool, _, logger := openBenchQueueDB(b)
			s := seedBenchTenantPG(b, db)
			q, _, err := NewQueue(tracedPool, NewController(Options{Store: db, Logger: logger}), 0, logger)
			if err != nil {
				b.Fatal(err)
			}

			instIDs := make([]string, n)
			states := make([]string, n)
			conflictIDs := make([]string, 0, n/10)
			for i := range n {
				instIDs[i] = ids.New(ids.Instance)
				switch {
				case i%10 == 0:
					states[i] = string(domain.StateStarting)
				case i%10 == 1:
					states[i] = string(domain.StateRunning)
					conflictIDs = append(conflictIDs, instIDs[i])
				case i%3 == 0:
					states[i] = string(domain.StateHibernated)
				default:
					states[i] = string(domain.StateRunning)
				}
			}

			if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				names := make([]string, n)
				for i := range n {
					names[i] = fmt.Sprintf("bench-stop-%04d", i)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
					(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image, data_class)
					SELECT u.id, $1, $2, $3, u.name, u.state, 'running', $4, $5, $6, 'standard-2c4g', 2000, 4294967296, 10737418240, 'image', 'durable'
					FROM unnest($7::text[], $8::text[], $9::text[]) AS u(id, name, state)`,
					s.tntID, s.prjID, s.usrID, s.tgtID, s.nodID, s.rtvID, instIDs, names, states); err != nil {
					return err
				}
				opIDs := make([]string, len(conflictIDs))
				for i := range conflictIDs {
					opIDs[i] = ids.New(ids.Operation)
				}
				_, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
					SELECT u.op_id, $1, $2, u.inst_id, 'restart', 'running', 'wait', 'system'
					FROM unnest($3::text[], $4::text[]) AS u(op_id, inst_id)`,
					s.tntID, s.prjID, opIDs, conflictIDs)
				return err
			}); err != nil {
				b.Fatal(err)
			}

			var totalStmts int64
			var lastStarted int
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				var stmts atomic.Int64
				tx, err := db.Pool().Begin(ctx)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', '', true), set_config('app.platform_scope', '', true)", s.tntID); err != nil {
					_ = tx.Rollback(ctx)
					b.Fatal(err)
				}
				ctxTx := &countingPgxTx{Tx: tx, stmts: &stmts}
				started, err := RequestStop(ctx, sqlc.New(ctxTx), ctxTx, q, StopFilter{TenantID: s.tntID}, Actor{UserID: s.usrID})
				if err != nil {
					_ = tx.Rollback(ctx)
					b.Fatal(err)
				}
				lastStarted = started
				totalStmts += stmts.Load()
				if err := tx.Rollback(ctx); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			wantStarted := n - (n / 10) - len(conflictIDs)
			if lastStarted != wantStarted {
				b.Fatalf("started = %d, want %d", lastStarted, wantStarted)
			}
			b.ReportMetric(float64(totalStmts)/float64(b.N), "sql-stmts/op")
		})
	}
}

func BenchmarkSweepOpenTargetMigrationsPG(b *testing.B) {
	ctx := context.Background()
	db, tracedPool, tracer, logger := openBenchQueueDB(b)
	s := seedBenchTenantPG(b, db)
	dstTgtID := ids.New(ids.Target)
	const count = 100

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'dst-tgt', 'docker', 'tenant')`, dstTgtID, s.tntID); err != nil {
			return err
		}
		for i := range count {
			instID := ids.New(ids.Instance)
			opID := ids.New(ids.Operation)
			migID := ids.New(ids.TargetMigration)
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image, data_generation, last_allocated_data_generation, active_migration_id)
				VALUES ($1,$2,$3,$4,$5,'rebuilding','running',$6,$7,'standard-2c4g',2000,4294967296,10737418240,'image',1,1,$8)`,
				instID, s.tntID, s.prjID, s.usrID, fmt.Sprintf("mig-inst-%03d", i), s.tgtID, s.rtvID, migID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, migration_id)
				VALUES ($1,$2,$3,$4,'rebuild','running','migration','system',$5)`, opID, s.tntID, s.prjID, instID, migID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO instance_target_migrations
				(id, tenant_id, original_project_id, project_id, instance_id, operation_id, source_target_id, source_generation, source_prior_state, destination_target_id, destination_generation, activation_mode, rpo_mode, phase)
				VALUES ($1,$2,$3,$3,$4,$5,$6,1,'stopped',$7,2,$8,$9,$10)`,
				migID, s.tntID, s.prjID, instID, opID, s.tgtID, dstTgtID,
				string(domain.MigrationActivationOfflinePark), string(domain.MigrationRPOFreshCapture), string(domain.MigrationPhaseFreezeAndCapture)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}

	ctrl := NewController(Options{Store: db, Logger: logger})
	q, _, err := NewQueue(tracedPool, ctrl, 0, logger)
	if err != nil {
		b.Fatal(err)
	}
	ctrl.queue = q

	var totalRiverSQL int64
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		if _, err := db.Pool().Exec(ctx, `DELETE FROM river_job`); err != nil {
			b.Fatal(err)
		}
		tracer.queries.Store(0)
		b.StartTimer()
		if err := ctrl.SweepOpenTargetMigrations(ctx); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		totalRiverSQL += tracer.queries.Load()
		b.StartTimer()
	}
	b.StopTimer()
	var jobs int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1`, (TargetMigrationArgs{}).Kind()).Scan(&jobs); err != nil {
		b.Fatal(err)
	}
	if jobs != count {
		b.Fatalf("jobs = %d, want %d", jobs, count)
	}
	b.ReportMetric(float64(totalRiverSQL)/float64(b.N), "river-sql/op")
}

func BenchmarkScheduleCapabilityDrainHoldersForDrainPG(b *testing.B) {
	ctx := context.Background()
	db, tracedPool, tracer, logger := openBenchQueueDB(b)
	s := seedBenchTenantPG(b, db)
	const count = 200
	instID := ids.New(ids.Instance)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image, data_class)
			VALUES ($1,$2,$3,$4,'drain-bench','running','running',$5,$6,$7,'standard-2c4g',2000,4294967296,10737418240,'image','durable')`,
			instID, s.tntID, s.prjID, s.usrID, s.tgtID, s.nodID, s.rtvID); err != nil {
			return err
		}
		holders := make([]string, count)
		runOps := make([]string, count)
		for i := range count {
			holders[i] = fmt.Sprintf("cap:run_%04d", i)
			runOps[i] = fmt.Sprintf("op_run_%04d", i)
		}
		_, err := tx.Exec(ctx, `INSERT INTO capability_drain_holders (holder, tenant_id, instance_id, run_op_id, restart_op_id, release_requested_at)
			SELECT unnest($1::text[]), $2, $3, unnest($4::text[]), '', now()`,
			holders, s.tntID, instID, runOps)
		return err
	}); err != nil {
		b.Fatal(err)
	}

	ctrl := NewController(Options{Store: db, Logger: logger})
	q, _, err := NewQueue(tracedPool, ctrl, 0, logger)
	if err != nil {
		b.Fatal(err)
	}
	ctrl.queue = q

	b.Run("scheduleCapabilityDrainHoldersForDrain_N200", func(b *testing.B) {
		var totalRiverSQL int64
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			if _, err := db.Pool().Exec(ctx, `DELETE FROM river_job`); err != nil {
				b.Fatal(err)
			}
			tracer.queries.Store(0)
			b.StartTimer()
			ctrl.scheduleCapabilityDrainHoldersForDrain(ctx)
			b.StopTimer()
			totalRiverSQL += tracer.queries.Load()
			b.StartTimer()
		}
		b.StopTimer()
		var jobs int
		if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1`, (CapabilityDrainReleaseArgs{}).Kind()).Scan(&jobs); err != nil {
			b.Fatal(err)
		}
		if jobs != count {
			b.Fatalf("jobs = %d, want %d", jobs, count)
		}
		b.ReportMetric(float64(totalRiverSQL)/float64(b.N), "river-sql/op")
	})

	b.Run("reconcilePendingCapabilityDrainHolders_N200", func(b *testing.B) {
		var totalRiverSQL int64
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			if _, err := db.Pool().Exec(ctx, `DELETE FROM river_job`); err != nil {
				b.Fatal(err)
			}
			tracer.queries.Store(0)
			b.StartTimer()
			if err := ctrl.reconcilePendingCapabilityDrainHolders(ctx, s.tntID, instID); err != nil {
				b.Fatal(err)
			}
			b.StopTimer()
			totalRiverSQL += tracer.queries.Load()
			b.StartTimer()
		}
		b.StopTimer()
		var jobs int
		if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1`, (CapabilityDrainReleaseArgs{}).Kind()).Scan(&jobs); err != nil {
			b.Fatal(err)
		}
		if jobs != count {
			b.Fatalf("jobs = %d, want %d", jobs, count)
		}
		b.ReportMetric(float64(totalRiverSQL)/float64(b.N), "river-sql/op")
	})
}

func BenchmarkNotifyScrubbedSubscriptionsPG(b *testing.B) {
	ctx := context.Background()
	db, _, _, logger := openBenchQueueDB(b)
	s := seedBenchTenantPG(b, db)
	const adminCount = 100

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for i := range adminCount {
			uid := ids.New(ids.User)
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, locale) VALUES ($1, $2, 'Admin', 'en-US')`,
				uid, fmt.Sprintf("admin-%03d-%s@example.com", i, uid[len(uid)-6:])); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, s.tntID, uid); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}

	tr, err := i18n.New()
	if err != nil {
		b.Fatal(err)
	}
	wrapped := &countingStoreWrapper{inner: db}
	ctrl := NewController(Options{Store: wrapped, Logger: logger})
	ctrl.SetNotifier(notify.New(nil, tr, "https://opengent.example.com"))
	inst := sqlc.AgentInstance{ID: ids.New(ids.Instance), TenantID: s.tntID, OwnerID: s.usrID, Name: "scrub-box"}

	var totalTX int64
	var beforeNotifs int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM notifications WHERE tenant_id = $1`, s.tntID).Scan(&beforeNotifs); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		wrapped.scopeRead.Store(0)
		b.StartTimer()
		ctrl.notifyScrubbedSubscriptions(ctx, inst, []string{".codex/auth.json"})
		b.StopTimer()
		totalTX += wrapped.scopeRead.Load()
		b.StartTimer()
	}
	b.StopTimer()
	var afterNotifs int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE tenant_id = $1`, s.tntID).Scan(&afterNotifs)
	}); err != nil {
		b.Fatal(err)
	}
	if got := afterNotifs - beforeNotifs; got != b.N*(adminCount+1) {
		b.Fatalf("created notifications = %d, want %d", got, b.N*(adminCount+1))
	}
	b.ReportMetric(float64(totalTX)/float64(b.N), "withscope-tx/op")
}

func TestRequestStopBatchParityPG(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, tracedPool, _, logger := openBenchQueueDB(t)
	s := seedBenchTenantPG(t, db)
	other := seedBenchTenantPG(t, db)

	q, _, err := NewQueue(tracedPool, NewController(Options{Store: db, Logger: logger}), 0, logger)
	if err != nil {
		t.Fatal(err)
	}

	type instSpec struct {
		name            string
		state           domain.InstanceState
		hasActiveOp     bool
		otherTenant     bool
		wantDesired     string
		wantState       domain.InstanceState
		wantNewOpStatus string
		wantRiverJob    bool
	}
	specs := []instSpec{
		{name: "run-ok-1", state: domain.StateRunning, wantDesired: "stopped", wantState: domain.StateStopping, wantNewOpStatus: OpStatusPending, wantRiverJob: true},
		{name: "run-ok-2", state: domain.StateRunning, wantDesired: "stopped", wantState: domain.StateStopping, wantNewOpStatus: OpStatusPending, wantRiverJob: true},
		{name: "run-conflict", state: domain.StateRunning, hasActiveOp: true, wantDesired: "stopped", wantState: domain.StateRunning},
		{name: "hib-ok", state: domain.StateHibernated, wantDesired: "stopped", wantState: domain.StateStopped, wantNewOpStatus: OpStatusSucceeded},
		{name: "starting-trans", state: domain.StateStarting, wantDesired: "stopped", wantState: domain.StateStarting},
		{name: "waking-trans", state: domain.StateWaking, wantDesired: "stopped", wantState: domain.StateWaking},
		{name: "stopping-trans", state: domain.StateStopping, wantDesired: "stopped", wantState: domain.StateStopping},
		{name: "unavailable", state: domain.StateUnavailable, wantDesired: "stopped", wantState: domain.StateUnavailable},
		{name: "already-stopped", state: domain.StateStopped, wantDesired: "running", wantState: domain.StateStopped},
		{name: "failed-excluded", state: domain.StateFailed, wantDesired: "running", wantState: domain.StateFailed},
		{name: "other-tenant-run", state: domain.StateRunning, otherTenant: true, wantDesired: "running", wantState: domain.StateRunning},
	}

	idsByName := make(map[string]string, len(specs))
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, sp := range specs {
			seed := s
			if sp.otherTenant {
				seed = other
			}
			id := ids.New(ids.Instance)
			idsByName[sp.name] = id
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, status_reason, status_message, target_id, node_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image, data_class)
				VALUES ($1,$2,$3,$4,$5,$6,'running','old_reason','old_msg',$7,$8,$9,'standard-2c4g',2000,4294967296,10737418240,'image','durable')`,
				id, seed.tntID, seed.prjID, seed.usrID, sp.name, string(sp.state), seed.tgtID, seed.nodID, seed.rtvID); err != nil {
				return err
			}
			if sp.hasActiveOp {
				if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type)
					VALUES ($1,$2,$3,$4,'restart','running','wait','system')`,
					ids.New(ids.Operation), seed.tntID, seed.prjID, id); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var emptyStarted int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: s.tntID}, func(qs *sqlc.Queries, tx pgx.Tx) error {
		var rerr error
		emptyStarted, rerr = RequestStop(ctx, qs, tx, q, StopFilter{TenantID: s.tntID, ProjectID: "prj_nonexistent"}, Actor{UserID: s.usrID})
		return rerr
	}); err != nil {
		t.Fatalf("RequestStop empty filter: %v", err)
	}
	if emptyStarted != 0 {
		t.Fatalf("emptyStarted = %d, want 0", emptyStarted)
	}

	var started int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: s.tntID}, func(qs *sqlc.Queries, tx pgx.Tx) error {
		var rerr error
		started, rerr = RequestStop(ctx, qs, tx, q, StopFilter{TenantID: s.tntID}, Actor{UserID: s.usrID})
		return rerr
	}); err != nil {
		t.Fatalf("RequestStop mixed: %v", err)
	}
	if started != 3 {
		t.Fatalf("started = %d, want 3 (2 running + 1 hibernated)", started)
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, sp := range specs {
			id := idsByName[sp.name]
			var gotState, gotDesired, gotReason, gotMsg string
			if err := tx.QueryRow(ctx, `SELECT state, desired_state, status_reason, status_message FROM agent_instances WHERE id = $1`, id).
				Scan(&gotState, &gotDesired, &gotReason, &gotMsg); err != nil {
				return err
			}
			if gotState != string(sp.wantState) || gotDesired != sp.wantDesired {
				t.Errorf("%s: state=%q desired=%q, want %q/%q", sp.name, gotState, gotDesired, sp.wantState, sp.wantDesired)
			}
			if sp.wantNewOpStatus != "" {
				if gotReason != "" || gotMsg != "" {
					t.Errorf("%s: status_reason/message not cleared: %q/%q", sp.name, gotReason, gotMsg)
				}
				var opID, opStatus string
				var hasStarted, hasFinished bool
				if err := tx.QueryRow(ctx, `SELECT id, status, started_at IS NOT NULL, finished_at IS NOT NULL FROM operations WHERE instance_id = $1 AND type = 'stop'`, id).
					Scan(&opID, &opStatus, &hasStarted, &hasFinished); err != nil {
					t.Errorf("%s: missing stop operation: %v", sp.name, err)
					continue
				}
				if opStatus != sp.wantNewOpStatus {
					t.Errorf("%s: op status = %q, want %q", sp.name, opStatus, sp.wantNewOpStatus)
				}
				if sp.wantNewOpStatus == OpStatusSucceeded && (!hasStarted || !hasFinished) {
					t.Errorf("%s: succeeded stop op missing started_at/finished_at", sp.name)
				}
				var jobCount int
				if err := tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND args @> jsonb_build_object('operation_id', $2::text)`,
					(OperationArgs{}).Kind(), opID).Scan(&jobCount); err != nil {
					return err
				}
				wantJobs := 0
				if sp.wantRiverJob {
					wantJobs = 1
				}
				if jobCount != wantJobs {
					t.Errorf("%s: river_job count = %d, want %d", sp.name, jobCount, wantJobs)
				}
			} else {
				var stopOpCount int
				if err := tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE instance_id = $1 AND type = 'stop'`, id).Scan(&stopOpCount); err != nil {
					return err
				}
				if stopOpCount != 0 {
					t.Errorf("%s: unexpected stop op count = %d", sp.name, stopOpCount)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	const largeN = 550
	largeSeed := seedBenchTenantPG(t, db)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		instIDs := make([]string, largeN)
		names := make([]string, largeN)
		for i := range largeN {
			instIDs[i] = ids.New(ids.Instance)
			names[i] = fmt.Sprintf("large-%04d", i)
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image, data_class)
			SELECT u.id, $1, $2, $3, u.name, 'running', 'running', $4, $5, $6, 'standard-2c4g', 2000, 4294967296, 10737418240, 'image', 'durable'
			FROM unnest($7::text[], $8::text[]) AS u(id, name)`,
			largeSeed.tntID, largeSeed.prjID, largeSeed.usrID, largeSeed.tgtID, largeSeed.nodID, largeSeed.rtvID, instIDs, names)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var largeStarted int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: largeSeed.tntID}, func(qs *sqlc.Queries, tx pgx.Tx) error {
		var rerr error
		largeStarted, rerr = RequestStop(ctx, qs, tx, q, StopFilter{TenantID: largeSeed.tntID}, Actor{UserID: largeSeed.usrID})
		return rerr
	}); err != nil {
		t.Fatalf("RequestStop 550 instances: %v", err)
	}
	if largeStarted != largeN {
		t.Fatalf("largeStarted = %d, want %d", largeStarted, largeN)
	}
	var largeJobs int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind = $1 AND args @> jsonb_build_object('tenant_id', $2::text)`,
		(OperationArgs{}).Kind(), largeSeed.tntID).Scan(&largeJobs); err != nil {
		t.Fatal(err)
	}
	if largeJobs != largeN {
		t.Fatalf("largeJobs = %d, want %d", largeJobs, largeN)
	}
}

func TestRiverBatchSweepersChunkingAndUniqueOptsPG(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, tracedPool, tracer, logger := openBenchQueueDB(t)
	s := seedBenchTenantPG(t, db)
	dstTgtID := ids.New(ids.Target)
	const openCount = 550

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'dst-tgt', 'docker', 'tenant')`, dstTgtID, s.tntID); err != nil {
			return err
		}
		for i := range openCount {
			instID := ids.New(ids.Instance)
			opID := ids.New(ids.Operation)
			migID := ids.New(ids.TargetMigration)
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image, data_generation, last_allocated_data_generation, active_migration_id)
				VALUES ($1,$2,$3,$4,$5,'rebuilding','running',$6,$7,'standard-2c4g',2000,4294967296,10737418240,'image',1,1,$8)`,
				instID, s.tntID, s.prjID, s.usrID, fmt.Sprintf("m-%04d", i), s.tgtID, s.rtvID, migID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, migration_id)
				VALUES ($1,$2,$3,$4,'rebuild','running','migration','system',$5)`, opID, s.tntID, s.prjID, instID, migID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO instance_target_migrations
				(id, tenant_id, original_project_id, project_id, instance_id, operation_id, source_target_id, source_generation, source_prior_state, destination_target_id, destination_generation, activation_mode, rpo_mode, phase)
				VALUES ($1,$2,$3,$3,$4,$5,$6,1,'stopped',$7,2,$8,$9,$10)`,
				migID, s.tntID, s.prjID, instID, opID, s.tgtID, dstTgtID,
				string(domain.MigrationActivationOfflinePark), string(domain.MigrationRPOFreshCapture), string(domain.MigrationPhaseFreezeAndCapture)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	ctrl := NewController(Options{Store: db, Logger: logger})
	q, _, err := NewQueue(tracedPool, ctrl, 0, logger)
	if err != nil {
		t.Fatal(err)
	}
	ctrl.queue = q

	tracer.queries.Store(0)
	if err := ctrl.SweepOpenTargetMigrations(ctx); err != nil {
		t.Fatalf("first SweepOpenTargetMigrations: %v", err)
	}
	firstSQL := tracer.queries.Load()
	if firstSQL > 40 {
		t.Fatalf("expected chunked InsertMany SQL <= 40 for 550 migrations across 6 pages, got %d", firstSQL)
	}
	if err := ctrl.SweepOpenTargetMigrations(ctx); err != nil {
		t.Fatalf("second SweepOpenTargetMigrations: %v", err)
	}
	var migJobs, migKeyed int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE unique_key IS NOT NULL) FROM river_job WHERE kind = $1 AND queue = $2`,
		(TargetMigrationArgs{}).Kind(), QueueTargetMigrationV1).Scan(&migJobs, &migKeyed); err != nil {
		t.Fatal(err)
	}
	if migJobs != openCount || migKeyed != openCount {
		t.Fatalf("target_migration jobs=%d keyed=%d, want %d/%d", migJobs, migKeyed, openCount, openCount)
	}

	instHold := ids.New(ids.Instance)
	const holderCount = 550
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, runtime_version_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image, data_class)
			VALUES ($1,$2,$3,$4,'hold-550','running','running',$5,$6,$7,'standard-2c4g',2000,4294967296,10737418240,'image','durable')`,
			instHold, s.tntID, s.prjID, s.usrID, s.tgtID, s.nodID, s.rtvID); err != nil {
			return err
		}
		holders := make([]string, holderCount)
		runOps := make([]string, holderCount)
		for i := range holderCount {
			holders[i] = fmt.Sprintf("cap:chunk_%04d", i)
			runOps[i] = fmt.Sprintf("op_chunk_%04d", i)
		}
		_, err := tx.Exec(ctx, `INSERT INTO capability_drain_holders (holder, tenant_id, instance_id, run_op_id, restart_op_id, release_requested_at)
			SELECT unnest($1::text[]), $2, $3, unnest($4::text[]), '', now()`,
			holders, s.tntID, instHold, runOps)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	tracer.queries.Store(0)
	ctrl.scheduleCapabilityDrainHoldersForDrain(ctx)
	if got := tracer.queries.Load(); got > 20 {
		t.Fatalf("expected chunked InsertMany SQL <= 20 for 550 drain holders, got %d", got)
	}
	if err := ctrl.reconcilePendingCapabilityDrainHolders(ctx, s.tntID, instHold); err != nil {
		t.Fatalf("reconcilePendingCapabilityDrainHolders: %v", err)
	}
	var drainJobs, drainKeyed int
	if err := db.Pool().QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE unique_key IS NOT NULL) FROM river_job WHERE kind = $1 AND queue = $2`,
		(CapabilityDrainReleaseArgs{}).Kind(), QueueCapabilityAutoRestart).Scan(&drainJobs, &drainKeyed); err != nil {
		t.Fatal(err)
	}
	if drainJobs != holderCount || drainKeyed != holderCount {
		t.Fatalf("capability_drain_release jobs=%d keyed=%d, want %d/%d", drainJobs, drainKeyed, holderCount, holderCount)
	}
}
