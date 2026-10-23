//go:build integration

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestInstancePlatformEgressRLS 覆盖 M7-6 的迁移：沙箱目标的 egress_mode 默认 tunnel、只接受 tunnel / platform；
// instance_platform_egress 强制 RLS，其他租户读不到、改不了、删不掉，失败记录保持第一次失败的时间。
func TestInstancePlatformEgressRLS(t *testing.T) {
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)
	instance, target, project := ids.New(ids.Instance), ids.New(ids.Target), ""
	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var enabled, forced bool
		if err := tx.QueryRow(ctx, `SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = 'instance_platform_egress'`).Scan(&enabled, &forced); err != nil {
			return err
		}
		if !enabled || !forced {
			t.Errorf("instance_platform_egress rls enabled=%v forced=%v", enabled, forced)
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM projects WHERE tenant_id = $1`, tenantA).Scan(&project); err != nil {
			return err
		}
		runtime := ids.New(ids.RuntimeVersion)
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version) VALUES ($1, $1, 'r.test/rt@sha256:'||repeat('a', 64), 't')`, runtime); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'sbx', 'sandbox')`, target, tenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, max_concurrency)
			VALUES ($1, $2, 'e2b', 'self-hosted', 'http://10.0.0.5:3000', 2)`, target, tenantA); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, instance_class,
			cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, target_id)
			VALUES ($1, $2, $3, $4, 'egress', 'running', 'standard-2c4g', 1000, 1073741824, 4294967296, $5, 'img', 'standard', $6)`,
			instance, tenantA, project, user, runtime, target)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// egress_mode：默认 tunnel，CHECK 拒绝其他取值。
	if err := s.WithScope(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantA, TargetID: target})
		if err != nil {
			return err
		}
		if cfg.EgressMode != "tunnel" {
			t.Errorf("default egress mode %q", cfg.EgressMode)
		}
		if _, err := q.SetTargetSandboxEgressMode(ctx, sqlc.SetTargetSandboxEgressModeParams{TenantID: tenantA, TargetID: target, EgressMode: "platform"}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithScope(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		_, err := q.SetTargetSandboxEgressMode(ctx, sqlc.SetTargetSandboxEgressModeParams{TenantID: tenantA, TargetID: target, EgressMode: "direct"})
		return err
	}); err == nil {
		t.Fatal("egress_mode must reject unknown values")
	}

	base := time.Date(2026, time.October, 24, 0, 0, 0, 0, time.UTC)
	at := func(sec int) pgtype.Timestamptz {
		return pgtype.Timestamptz{Time: base.Add(time.Duration(sec) * time.Second), Valid: true}
	}
	fail := func(scope Scope, digest string, sec int) error {
		return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return q.RecordInstancePlatformEgressFailure(ctx, sqlc.RecordInstancePlatformEgressFailureParams{
				InstanceID: instance, TenantID: tenantA, ProjectID: project, TargetID: target, PendingDigest: digest, FailedAt: at(sec), LastError: "boom",
			})
		})
	}
	get := func(scope Scope) (sqlc.InstancePlatformEgress, error) {
		var row sqlc.InstancePlatformEgress
		err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			row, err = q.GetInstancePlatformEgress(ctx, sqlc.GetInstancePlatformEgressParams{TenantID: tenantA, InstanceID: instance})
			return err
		})
		return row, err
	}
	scopeA, scopeB := Scope{TenantID: tenantA}, Scope{TenantID: tenantB}
	if err := s.WithScope(ctx, scopeA, func(q *sqlc.Queries) error {
		return q.RecordInstancePlatformEgressApplied(ctx, sqlc.RecordInstancePlatformEgressAppliedParams{
			InstanceID: instance, TenantID: tenantA, ProjectID: project, TargetID: target, AppliedPolicy: []byte(`{"platform":["gw:1"]}`),
			AppliedDigest: "d1", AppliedAt: at(0),
		})
	}); err != nil {
		t.Fatal(err)
	}
	// 同一目标策略的失败累计、保持第一次失败的时间；换了目标策略重新计时。
	for _, f := range []struct {
		digest string
		sec    int
	}{{"d2", 10}, {"d2", 20}} {
		if err := fail(scopeA, f.digest, f.sec); err != nil {
			t.Fatal(err)
		}
	}
	row, err := get(scopeA)
	if err != nil {
		t.Fatal(err)
	}
	if row.AppliedDigest != "d1" || row.PendingDigest != "d2" || row.Attempts != 2 || !row.PendingSince.Time.Equal(at(10).Time) {
		t.Fatalf("pending after two failures: %+v", row)
	}
	if err := fail(scopeA, "d3", 30); err != nil {
		t.Fatal(err)
	}
	if row, _ = get(scopeA); row.Attempts != 1 || !row.PendingSince.Time.Equal(at(30).Time) {
		t.Fatalf("a new target policy restarts the clock: %+v", row)
	}
	if err := s.WithScope(ctx, scopeA, func(q *sqlc.Queries) error {
		return q.RecordInstancePlatformEgressApplied(ctx, sqlc.RecordInstancePlatformEgressAppliedParams{
			InstanceID: instance, TenantID: tenantA, ProjectID: project, TargetID: target, AppliedPolicy: []byte(`{}`), AppliedDigest: "d3", AppliedAt: at(40),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if row, _ = get(scopeA); row.PendingDigest != "" || row.PendingSince.Valid || row.Attempts != 0 || row.AppliedDigest != "d3" {
		t.Fatalf("applied clears the pending update: %+v", row)
	}

	// 跨租户：读不到、写不进、删不掉。
	if _, err := get(scopeB); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("tenant B read: %v", err)
	}
	if err := fail(scopeB, "evil", 50); err == nil {
		t.Fatal("tenant B must not write tenant A's state")
	}
	if err := s.WithScope(ctx, scopeB, func(q *sqlc.Queries) error {
		return q.DeleteInstancePlatformEgress(ctx, sqlc.DeleteInstancePlatformEgressParams{TenantID: tenantA, InstanceID: instance})
	}); err != nil {
		t.Fatal(err)
	}
	if row, err = get(scopeA); err != nil || row.AppliedDigest != "d3" {
		t.Fatalf("tenant B deleted tenant A's state: %+v %v", row, err)
	}
	if _, err := get(Scope{}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("no scope must read nothing: %v", err)
	}
	// 同步任务的列表（平台作用域）只含 platform 目标上运行中的实例。
	if err := s.WithScope(ctx, Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListPlatformEgressInstances(ctx)
		if err != nil {
			return err
		}
		if len(rows) != 1 || rows[0].ID != instance || rows[0].EgressMode != "platform" {
			t.Errorf("platform egress instances: %+v", rows)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestSandboxEgressModeMigrationDownUp：20261024040000 可以回退并重新执行（回退删除列与表）。
func TestSandboxEgressModeMigrationDownUp(t *testing.T) {
	const version = int64(20261024040000)
	ctx := context.Background()
	url := startEmptyPostgres(t)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cfg)
	defer func() { _ = db.Close() }()
	migrator, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(ctx, version-1); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'target_sandbox_configs' AND column_name = 'egress_mode'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("egress_mode after down: %d %v", n, err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_class WHERE relname = 'instance_platform_egress'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("table after up: %d %v", n, err)
	}
}
