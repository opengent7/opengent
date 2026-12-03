//go:build integration

package store

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func testPostgresImage() string {
	if v := strings.TrimSpace(os.Getenv("OPENGENT_TEST_PG_IMAGE")); v != "" {
		return v
	}
	return "postgres:18-alpine"
}

// startPostgres 启动临时 PostgreSQL，执行迁移，并以应用角色打开 Store。
// 容器默认用户是超级用户（会绕过 RLS），因此必须切换到 opengent_app 才能验证 RLS。
func startPostgres(t *testing.T) (*Store, string) {
	t.Helper()
	ctx := context.Background()
	ctr, err := postgres.Run(ctx, testPostgresImage(),
		postgres.WithDatabase("opengent"), postgres.WithUsername("opengent"), postgres.WithPassword("opengent"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	url, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, url, discard); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	s, err := Open(ctx, url, 5, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, url
}

func TestMigrateIsIdempotent(t *testing.T) {
	_, url := startPostgres(t)
	if err := Migrate(context.Background(), url, discard); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

func TestQueriesRunAsAppRole(t *testing.T) {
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

// seed 在平台作用域内创建两个租户、一个跨两个租户的用户，以及每个租户一个项目。租户与项目用只列出必需列的 SQL 插入
// （不用 sqlc 的 RETURNING *），迁移测试在较早的版本上调用时不受之后新增列的影响。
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
	// 即使查询参数指向租户 B，租户 A 作用域下也读不到（RLS 兜底）。
	if n := count(Scope{TenantID: tenantA}, tenantB); n != 0 {
		t.Fatalf("tenant A scope reading tenant B: expected 0, got %d", n)
	}
	if n := count(Scope{Platform: true}, tenantB); n != 1 {
		t.Fatalf("platform scope: expected 1 project, got %d", n)
	}
	// 租户 A 作用域下不能向租户 B 写入。
	err := s.WithTenant(ctx, tenantA, "", func(q *sqlc.Queries) error {
		_, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: ids.New(ids.Project), TenantID: tenantB, Name: "x", Slug: "x"})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
	}
}

func TestRLSUserScopeSeesOwnMemberships(t *testing.T) {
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
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)

	// /me needs a user-only scope to read all of the caller's memberships, but that
	// broad read scope must not allow the caller to promote themselves or rename a tenant.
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

	// Legitimate tenant-scoped writes remain available.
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

	// Platform scope can still create tenants.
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
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, _, _ := seed(t, s)
	id := ids.New(ids.AuditLog)
	if err := s.WithTx(ctx, func(*sqlc.Queries) error {
		_, err := s.pool.Exec(ctx, `INSERT INTO audit_logs (id, tenant_id, actor_type, actor_id, action, resource_type, result)
			VALUES ($1, $2, 'system', 'system', 'test', 'tenant', 'success')`, id, tenantA)
		return err
	}); err != nil {
		t.Fatalf("insert audit log without scope must succeed: %v", err)
	}
	for _, stmt := range []string{"UPDATE audit_logs SET action = 'x'", "DELETE FROM audit_logs"} {
		err := s.WithPlatformScope(ctx, func(*sqlc.Queries) error { _, err := s.pool.Exec(ctx, stmt); return err })
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("%q must be denied, got %v", stmt, err)
		}
	}
}

// 品牌素材公开读取，但写入受作用域限制：租户作用域不能为其他租户或平台写入素材。
func TestRLSBrandAssets(t *testing.T) {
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
	// 读取不受作用域限制（素材公开）。
	if err := s.WithScope(ctx, Scope{TenantID: tenantB}, func(q *sqlc.Queries) error {
		_, err := q.GetBrandAsset(ctx, own)
		return err
	}); err != nil {
		t.Fatalf("public read: %v", err)
	}
}

// 实例事件：租户作用域只能读写本租户的事件，删除（过期清理）只允许平台作用域。
func TestRLSInstanceEvents(t *testing.T) {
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

// startEmptyPostgres 启动一个未迁移的数据库，返回连接串。
func startEmptyPostgres(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	ctr, err := postgres.Run(ctx, testPostgresImage(),
		postgres.WithDatabase("opengent"), postgres.WithUsername("opengent"), postgres.WithPassword("opengent"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	url, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	return url
}

// 多个控制面副本同时启动（Helm 部署）时迁移由 advisory lock 串行化：全部成功，库只迁移一次。
func TestConcurrentMigrationsFromSeveralReplicas(t *testing.T) {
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

// 模型请求账本（M6 L 阶段 0）：llm_usage_events 与 llm_usage_hourly 开启 FORCE RLS，跨租户读写被拒绝；事件只追加。
func TestRLSLLMUsage(t *testing.T) {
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
	// 只追加：应用角色不能改写事件。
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
