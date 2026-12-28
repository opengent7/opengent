//go:build integration

package store

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

var (
	discard      = slog.New(slog.NewTextHandler(io.Discard, nil))
	sharedPGPool = storetest.NewPostgresPool(func(ctx context.Context, dbURL string) error {
		return Migrate(ctx, dbURL, discard)
	})
	testRoleSeq atomic.Uint64
)

func TestMain(m *testing.M) {
	flag.Parse()
	if f := flag.Lookup("test.list"); f != nil && f.Value.String() != "" {
		os.Exit(m.Run())
	}
	code := m.Run()
	if err := sharedPGPool.Close(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "storetest: close shared postgres pool: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func uniqueTestRole(prefix string) string {
	return fmt.Sprintf("%s_%d_%d", prefix, os.Getpid(), testRoleSeq.Add(1))
}

func cleanupTestRole(t *testing.T, db *sql.DB, role string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ident := pgx.Identifier{role}.Sanitize()
		if _, err := db.ExecContext(ctx, "REASSIGN OWNED BY "+ident+" TO CURRENT_USER"); err != nil {
			t.Errorf("reassign owned by %s: %v", role, err)
		}
		if _, err := db.ExecContext(ctx, "DROP OWNED BY "+ident); err != nil {
			t.Errorf("drop owned by %s: %v", role, err)
		}
		if _, err := db.ExecContext(ctx, "DROP ROLE IF EXISTS "+ident); err != nil {
			t.Errorf("drop role %s: %v", role, err)
		}
	})
}

func startPostgres(t *testing.T) (*Store, string) {
	t.Helper()
	ctx := context.Background()
	url := sharedPGPool.FreshMigratedDB(t)
	s, err := Open(ctx, url, 5, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, url
}

func TestMigrateIsIdempotent(t *testing.T) {
	t.Parallel()
	_, url := startPostgres(t)
	if err := Migrate(context.Background(), url, discard); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

func TestQueriesRunAsAppRole(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	var role string
	if err := s.pool.QueryRow(context.Background(), "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if role != "opengent_app" {
		t.Fatalf("queries must run as opengent_app, got %q", role)
	}
}

func TestWithTxCommitAndRollback(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	if err := s.WithTx(ctx, func(q *sqlc.Queries) error {
		return q.UpsertSchemaInfo(ctx, sqlc.UpsertSchemaInfoParams{Key: "committed", Value: "v"})
	}); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Queries().GetSchemaInfo(ctx, "committed"); err != nil || v != "v" {
		t.Fatalf("committed row: %q, %v", v, err)
	}
	sentinel := errors.New("fail")
	err := s.WithTx(ctx, func(q *sqlc.Queries) error {
		if err := q.UpsertSchemaInfo(ctx, sqlc.UpsertSchemaInfoParams{Key: "rolled-back", Value: "v"}); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
	if _, err := s.Queries().GetSchemaInfo(ctx, "rolled-back"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("rolled-back row must not exist, got err=%v", err)
	}
}

func TestScopeRollbackOnGoexit(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	done := make(chan struct{})
	var tx pgx.Tx
	go func() {
		defer close(done)
		err := s.WithScopeTx(t.Context(), Scope{}, func(_ *sqlc.Queries, current pgx.Tx) error {
			tx = current
			runtime.Goexit()
			return nil
		})
		t.Errorf("scope unexpectedly returned: %v", err)
	}()
	<-done
	if tx != nil && !errors.Is(tx.Rollback(t.Context()), pgx.ErrTxClosed) {
		t.Fatal("scope leaked an open transaction after Goexit")
	}
}

func seed(t *testing.T, s *Store) (tenantA, tenantB, user string) {
	t.Helper()
	ctx := context.Background()
	tenantA, tenantB, user = ids.New(ids.Tenant), ids.New(ids.Tenant), ids.New(ids.User)
	err := s.WithScopeTx(ctx, Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: user, Email: "u@example.com", Name: "U"}); err != nil {
			return err
		}
		for i, tid := range []string{tenantA, tenantB} {
			slug := []string{"tenant-a", "tenant-b"}[i]
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
				VALUES ($1, $2, $2, 'pln_default', 'zh-CN', 'Asia/Shanghai')`, tid, slug); err != nil {
				return err
			}
			if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tid, UserID: user, Role: "member"}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'default', 'default')`,
				ids.New(ids.Project), tid); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return tenantA, tenantB, user
}

func TestRLSTenantIsolation(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, _ := seed(t, s)

	count := func(scope Scope, tenantID string) int {
		var n int
		if err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			ps, err := q.ListProjects(ctx, tenantID)
			n = len(ps)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(Scope{}, tenantA); n != 0 {
		t.Fatalf("no scope: expected 0 projects, got %d", n)
	}
	if n := count(Scope{TenantID: tenantA}, tenantA); n != 1 {
		t.Fatalf("tenant A scope: expected 1 project, got %d", n)
	}
	if n := count(Scope{TenantID: tenantA}, tenantB); n != 0 {
		t.Fatalf("tenant A scope reading tenant B: expected 0, got %d", n)
	}
	if n := count(Scope{Platform: true}, tenantB); n != 1 {
		t.Fatalf("platform scope: expected 1 project, got %d", n)
	}
	err := s.WithTenant(ctx, tenantA, "", func(q *sqlc.Queries) error {
		_, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: ids.New(ids.Project), TenantID: tenantB, Name: "x", Slug: "x"})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
	}
}

func TestRLSUserScopeSeesOwnMemberships(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)
	var n int
	if err := s.WithScope(ctx, Scope{UserID: user}, func(q *sqlc.Queries) error {
		ms, err := q.ListMembershipsForUser(ctx, user)
		n = len(ms)
		if err != nil {
			return err
		}
		if _, err := q.GetTenant(ctx, tenantA); err != nil {
			return err
		}
		_, err = q.GetTenant(ctx, tenantB)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("user scope: expected memberships in 2 tenants, got %d", n)
	}
	if err := s.WithScope(ctx, Scope{UserID: ids.New(ids.User)}, func(q *sqlc.Queries) error {
		ms, err := q.ListMembershipsForUser(ctx, user)
		n = len(ms)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("another user's scope must not see memberships, got %d", n)
	}
}

func TestRLSUserScopeCannotWriteTenantsOrMemberships(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)

	err := s.WithScope(ctx, Scope{UserID: user}, func(q *sqlc.Queries) error {
		if err := q.UpdateMembership(ctx, sqlc.UpdateMembershipParams{
			TenantID: tenantA, UserID: user, Role: "tenant_admin", Status: "active",
		}); err != nil && !errors.Is(err, pgx.ErrNoRows) && !strings.Contains(err.Error(), "row-level security") {
			return err
		}
		_, err := q.UpdateTenant(ctx, sqlc.UpdateTenantParams{ID: tenantB, Name: pgtype.Text{String: "renamed-by-member", Valid: true}})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) && !strings.Contains(err.Error(), "row-level security") {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("attempt user-scoped updates: %v", err)
	}

	insertedTenant := ids.New(ids.Tenant)
	err = s.WithScope(ctx, Scope{UserID: user}, func(q *sqlc.Queries) error {
		_, err := q.CreateTenant(ctx, sqlc.CreateTenantParams{
			ID: insertedTenant, Name: "user-created", Slug: "user-created", PlanID: "pln_default",
			DefaultLocale: "zh-CN", DefaultTimezone: "Asia/Shanghai",
		})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("user-only scope must not insert a tenant, got %v", err)
	}

	if err := s.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		membership, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantA, UserID: user})
		if err != nil {
			return err
		}
		if membership.Role != "member" {
			t.Fatalf("user-only scope changed membership role to %q", membership.Role)
		}
		tenant, err := q.GetTenant(ctx, tenantB)
		if err != nil {
			return err
		}
		if tenant.Name != "tenant-b" {
			t.Fatalf("user-only scope changed tenant name to %q", tenant.Name)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify rejected user writes: %v", err)
	}

	if err := s.WithScope(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		if _, err := q.UpdateTenant(ctx, sqlc.UpdateTenantParams{
			ID: tenantA, Name: pgtype.Text{String: "tenant-a-updated", Valid: true},
		}); err != nil {
			return err
		}
		return q.UpdateMembership(ctx, sqlc.UpdateMembershipParams{
			TenantID: tenantA, UserID: user, Role: "tenant_admin", Status: "active",
		})
	}); err != nil {
		t.Fatalf("tenant-scoped writes: %v", err)
	}
	if err := s.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		tenant, err := q.GetTenant(ctx, tenantA)
		if err != nil {
			return err
		}
		if tenant.Name != "tenant-a-updated" {
			t.Fatalf("tenant-scoped update did not change tenant name, got %q", tenant.Name)
		}
		membership, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantA, UserID: user})
		if err != nil {
			return err
		}
		if membership.Role != "tenant_admin" {
			t.Fatalf("tenant-scoped update did not change membership role, got %q", membership.Role)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify tenant-scoped writes: %v", err)
	}

	if err := s.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateTenant(ctx, sqlc.CreateTenantParams{
			ID: insertedTenant, Name: "platform-created", Slug: "platform-created", PlanID: "pln_default",
			DefaultLocale: "zh-CN", DefaultTimezone: "Asia/Shanghai",
		})
		return err
	}); err != nil {
		t.Fatalf("platform-scoped tenant insert: %v", err)
	}
}

func TestAuditLogsAreAppendOnly(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, _, _ := seed(t, s)
	id := ids.New(ids.AuditLog)
	if err := s.WithScopeTx(ctx, Scope{}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO audit_logs (id, tenant_id, actor_type, actor_id, action, resource_type, result)
			VALUES ($1, $2, 'system', 'system', 'test', 'tenant', 'success')`, id, tenantA)
		return err
	}); err != nil {
		t.Fatalf("insert audit log without scope must succeed: %v", err)
	}
	for _, stmt := range []string{"UPDATE audit_logs SET action = 'x'", "DELETE FROM audit_logs"} {
		err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			var scope string
			if err := tx.QueryRow(ctx, `SELECT current_setting('app.platform_scope', true)`).Scan(&scope); err != nil {
				return err
			}
			if scope != "on" {
				t.Fatalf("expected app.platform_scope=on inside platform tx, got %q", scope)
			}
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("%q must be denied, got %v", stmt, err)
		}
	}
}

func TestRLSBrandAssets(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)
	insert := func(scope Scope, tenantID string) (string, error) {
		id := ids.New(ids.BrandAsset)
		err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			_, err := q.CreateBrandAsset(ctx, sqlc.CreateBrandAssetParams{
				ID: id, TenantID: pgtype.Text{String: tenantID, Valid: tenantID != ""}, ContentType: "image/png",
				Data: []byte{1}, SizeBytes: 1, Sha256: "x", CreatedBy: user,
			})
			return err
		})
		return id, err
	}
	own, err := insert(Scope{TenantID: tenantA}, tenantA)
	if err != nil {
		t.Fatalf("own tenant insert: %v", err)
	}
	for name, tc := range map[string]struct {
		scope  Scope
		tenant string
	}{
		"other tenant": {Scope{TenantID: tenantA}, tenantB},
		"platform":     {Scope{TenantID: tenantA}, ""},
		"no scope":     {Scope{}, tenantA},
	} {
		if _, err := insert(tc.scope, tc.tenant); err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Errorf("%s: insert must be rejected by RLS, got %v", name, err)
		}
	}
	if _, err := insert(Scope{Platform: true}, ""); err != nil {
		t.Fatalf("platform insert: %v", err)
	}
	if err := s.WithScope(ctx, Scope{TenantID: tenantB}, func(q *sqlc.Queries) error {
		_, err := q.GetBrandAsset(ctx, own)
		return err
	}); err != nil {
		t.Fatalf("public read: %v", err)
	}
}

func TestRLSInstanceEvents(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)
	insert := func(scope Scope, tenantID string) error {
		return s.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO instance_events (tenant_id, project_id, instance_id, owner_id, type, data)
				VALUES ($1, 'prj_x', 'ins_x', $2, 'instance.updated', '{}')`, tenantID, user)
			return err
		})
	}
	if err := insert(Scope{TenantID: tenantB}, tenantB); err != nil {
		t.Fatalf("own tenant insert: %v", err)
	}
	if err := insert(Scope{TenantID: tenantA}, tenantB); err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
	}
	count := func(scope Scope, tenantID string) int {
		var n int
		if err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			rows, err := q.ListInstanceEventsAfter(ctx, sqlc.ListInstanceEventsAfterParams{TenantID: tenantID, Seq: 0, Limit: 100})
			n = len(rows)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count(Scope{TenantID: tenantA}, tenantB) != 0 || count(Scope{TenantID: tenantB}, tenantB) != 1 {
		t.Fatal("tenant scope must only read its own events")
	}
	pruned := func(scope Scope) int64 {
		var n int64
		if err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			n, err = q.PruneInstanceEvents(ctx, pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if pruned(Scope{TenantID: tenantB}) != 0 || pruned(Scope{Platform: true}) != 1 {
		t.Fatal("only the platform scope may prune events")
	}
}

func startEmptyPostgres(t *testing.T) string {
	t.Helper()
	return sharedPGPool.FreshEmptyDB(t)
}

func startMigratedPostgresAt(t *testing.T, version int64) (*Store, *sql.DB, *goose.Provider) {
	t.Helper()
	ctx := context.Background()
	url := startEmptyPostgres(t)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })
	migrator, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatalf("up to %d: %v", version, err)
	}
	s, err := Open(ctx, url, 2, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, db, migrator
}

func execPlatformScopedArgs(ctx context.Context, db *sql.DB, query string, args ...any) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return err
	}
	return tx.Commit()
}

func TestConcurrentMigrationsFromSeveralReplicas(t *testing.T) {
	t.Parallel()
	url := startEmptyPostgres(t)
	errs := make(chan error, 3)
	for range 3 {
		go func() { errs <- Migrate(context.Background(), url, discard) }()
	}
	for range 3 {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent migrate: %v", err)
		}
	}
	s, err := Open(context.Background(), url, 2, "opengent_app")
	if err != nil {
		t.Fatalf("open after concurrent migrations: %v", err)
	}
	s.Close()
}

func TestRLSLLMUsage(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)
	at := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	tsz := func(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
	insertEvent := func(scope Scope, tenantID string) error {
		return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			_, err := q.InsertModelRequest(ctx, sqlc.InsertModelRequestParams{
				CallerKind: "instance",
				RequestID:  ids.New(ids.ModelRequest), TenantID: tenantID, ProjectID: "prj_x", UserID: user, InstanceID: "ins_x",
				TargetScope: "tenant", UsageStatus: "unknown", Status: "succeeded", ErrorClass: "none", Method: "POST", ProtocolPath: "messages",
				StatusCode: 200, OccurredAt: tsz(at.Add(time.Minute)),
			})
			return err
		})
	}
	upsertHourly := func(scope Scope, tenantID string) error {
		return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return q.InsertModelUsageHourly(ctx, sqlc.InsertModelUsageHourlyParams{
				ID: ids.New(ids.LLMUsageHourly), TenantID: tenantID, UserID: user, ProjectID: "prj_x", InstanceID: "ins_x",
				TargetScope: "tenant", PeriodStart: tsz(at), RequestCount: 1,
			})
		})
	}
	for name, write := range map[string]func(Scope, string) error{"llm_usage_events": insertEvent, "llm_usage_hourly": upsertHourly} {
		if err := write(Scope{TenantID: tenantB}, tenantB); err != nil {
			t.Fatalf("%s: own tenant write: %v", name, err)
		}
		if err := write(Scope{TenantID: tenantA}, tenantB); err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Fatalf("%s: cross-tenant write must be rejected by RLS, got %v", name, err)
		}
		if err := write(Scope{}, tenantB); err == nil {
			t.Fatalf("%s: a write without scope must be rejected", name)
		}
	}
	read := func(scope Scope, tenantID string) (events int, hourly bool) {
		if err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			rows, err := q.ModelUsageForPeriod(ctx, sqlc.ModelUsageForPeriodParams{TenantID: tenantID, PeriodStart: tsz(at), PeriodEnd: tsz(at.Add(time.Hour))})
			if err != nil {
				return err
			}
			for _, r := range rows {
				events += int(r.RequestCount)
			}
			latest, err := q.LatestModelUsageHour(ctx, tenantID)
			hourly = latest.Valid
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return events, hourly
	}
	if n, h := read(Scope{TenantID: tenantA}, tenantB); n != 0 || h {
		t.Fatalf("tenant A reads tenant B's model usage: events=%d hourly=%v", n, h)
	}
	if n, h := read(Scope{TenantID: tenantB}, tenantB); n != 1 || !h {
		t.Fatalf("tenant B must read its own model usage: events=%d hourly=%v", n, h)
	}
	prune := func(scope Scope, tenantID string) int64 {
		var n int64
		if err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			a, err := q.PruneModelUsageEvents(ctx, sqlc.PruneModelUsageEventsParams{TenantID: tenantID, Before: tsz(time.Now().Add(time.Hour))})
			if err != nil {
				return err
			}
			b, err := q.PruneModelUsageHourly(ctx, sqlc.PruneModelUsageHourlyParams{TenantID: tenantID, Before: tsz(time.Now().Add(time.Hour))})
			n = a + b
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	err := s.WithScopeTx(ctx, Scope{TenantID: tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE llm_usage_events SET status = 'failed' WHERE tenant_id = $1`, tenantB)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("model request events must be append-only, got %v", err)
	}
	if prune(Scope{TenantID: tenantA}, tenantB) != 0 || prune(Scope{TenantID: tenantB}, tenantB) != 2 {
		t.Fatal("only the owning tenant scope may prune its model usage")
	}
}
