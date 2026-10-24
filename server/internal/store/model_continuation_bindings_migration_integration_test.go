//go:build integration

package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// continuation 绑定的迁移（20261025050000，plan-model-gateway-plugins.md §5.2）：已有尝试的 continuation 为 false；绑定表 FORCE RLS——
// 租户作用域只看到自己的行、写不进其他租户、没有作用域时什么也看不到；只能存 64 位十六进制的哈希（响应 ID 原文写不进去）；同一响应哈希
// 只登记一次；按调用方（项目、成员、实例 / 虚拟 Key）与有效期读取；应用角色不能修改；被绑定引用的发布版本不能单独删除，删除路由组时级联
// 删除绑定；清理只删过期的行；回退删除表与列，并能再次前进。
func TestModelContinuationBindingsMigration(t *testing.T) {
	const previousVersion, version = int64(20261025040000), int64(20261025050000)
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
	if _, err := migrator.UpTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, url, 2, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tenantA, tenantB, user := seed(t, s)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	group, rev := ids.New(ids.ModelRouteGroup), ids.New(ids.ModelRouteRevision)
	project, attempt := "", ids.New(ids.LLMAttempt)
	must(s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM projects WHERE tenant_id = $1`, tenantA).Scan(&project); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_route_groups (id, tenant_id, name, model_slug) VALUES ($1, $2, 'g', 'g')`, group, tenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot,
			members_snapshot, published_at) VALUES ($1, $2, $3, 1, '{}', '[]', now())`, rev, tenantA, group); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO llm_attempts (attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id,
			caller_kind, target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, status, started_at)
			VALUES ($1, $2, 'lrq_1', 1, $3, $4, 'ins_1', 'instance', 'tenant', $5, $6, 'mgw_1', '', 'g', 'dispatching', now())`,
			attempt, tenantA, project, user, group, rev)
		return err
	}))
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	var cont bool
	must(s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT continuation FROM llm_attempts WHERE attempt_id = $1`, attempt).Scan(&cont)
	}))
	if cont {
		t.Fatal("an existing attempt is not a continuation")
	}

	now := time.Now().UTC()
	hash := strings.Repeat("ab", 32)
	ts := func(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
	text := func(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }
	create := func(scope Scope, tenant, h, kind, instance, key string, expires time.Time) (int64, error) {
		var n int64
		err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			n, err = q.CreateModelContinuationBinding(ctx, sqlc.CreateModelContinuationBindingParams{
				ID: ids.New(ids.ModelContinuation), TenantID: tenant, ProjectID: project, UserID: user, CallerKind: kind,
				InstanceID: text(instance), VirtualKeyID: text(key), ResponseHash: h, RouteGroupID: group, RevisionID: rev,
				ProviderID: "mgw_1", AccountID: "mga_1", ExpiresAt: ts(expires), CreatedAt: ts(now.Add(-2 * time.Hour)),
			})
			return err
		})
		return n, err
	}
	if n, err := create(Scope{TenantID: tenantA}, tenantA, hash, "instance", "ins_1", "", now.Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("create: %d %v", n, err)
	}
	if n, err := create(Scope{TenantID: tenantA}, tenantA, hash, "instance", "ins_2", "", now.Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("the same response hash is bound once: %d %v", n, err)
	}
	isDBError := func(err error) bool {
		var pg *pgconn.PgError
		return errors.As(err, &pg)
	}
	for name, err := range map[string]error{
		"raw response id": func() error {
			_, err := create(Scope{TenantID: tenantA}, tenantA, "resp_68af0a1b2c3d", "instance", "ins_1", "", now.Add(time.Hour))
			return err
		}(),
		"instance caller without instance": func() error {
			_, err := create(Scope{TenantID: tenantA}, tenantA, strings.Repeat("cd", 32), "instance", "", "mvk_1", now.Add(time.Hour))
			return err
		}(),
		"virtual key caller without key": func() error {
			_, err := create(Scope{TenantID: tenantA}, tenantA, strings.Repeat("cd", 32), "virtual_key", "ins_1", "", now.Add(time.Hour))
			return err
		}(),
		"other tenant": func() error {
			_, err := create(Scope{TenantID: tenantB}, tenantA, strings.Repeat("ef", 32), "instance", "ins_1", "", now.Add(time.Hour))
			return err
		}(),
	} {
		if !isDBError(err) {
			t.Fatalf("%s: %v, want a database error", name, err)
		}
	}
	// a virtual key binding (the key bound to an instance is still scoped by the key)
	keyHash := strings.Repeat("12", 32)
	if n, err := create(Scope{TenantID: tenantA}, tenantA, keyHash, "virtual_key", "ins_1", "mvk_1", now.Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("create virtual key binding: %d %v", n, err)
	}
	expiredHash := strings.Repeat("34", 32)
	if n, err := create(Scope{TenantID: tenantA}, tenantA, expiredHash, "instance", "ins_1", "", now.Add(-time.Minute)); err != nil || n != 1 {
		t.Fatalf("create expired binding: %d %v", n, err)
	}

	get := func(scope Scope, p sqlc.GetModelContinuationBindingParams) error {
		return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			_, err := q.GetModelContinuationBinding(ctx, p)
			return err
		})
	}
	mine := sqlc.GetModelContinuationBindingParams{
		TenantID: tenantA, ResponseHash: hash, ProjectID: project, UserID: user, CallerKind: "instance", CallerID: "ins_1", Now: ts(now),
	}
	must(get(Scope{TenantID: tenantA}, mine))
	mk := mine
	mk.ResponseHash, mk.CallerKind, mk.CallerID = keyHash, "virtual_key", "mvk_1"
	must(get(Scope{TenantID: tenantA}, mk))
	for name, p := range map[string]func(*sqlc.GetModelContinuationBindingParams){
		"other instance":          func(p *sqlc.GetModelContinuationBindingParams) { p.CallerID = "ins_2" },
		"other member":            func(p *sqlc.GetModelContinuationBindingParams) { p.UserID = ids.New(ids.User) },
		"other project":           func(p *sqlc.GetModelContinuationBindingParams) { p.ProjectID = ids.New(ids.Project) },
		"instance id as key":      func(p *sqlc.GetModelContinuationBindingParams) { p.CallerKind = "virtual_key" },
		"key binding by instance": func(p *sqlc.GetModelContinuationBindingParams) { p.ResponseHash = keyHash },
		"expired":                 func(p *sqlc.GetModelContinuationBindingParams) { p.ResponseHash = expiredHash },
		"after expiry":            func(p *sqlc.GetModelContinuationBindingParams) { p.Now = ts(now.Add(2 * time.Hour)) },
	} {
		q := mine
		p(&q)
		if err := get(Scope{TenantID: tenantA}, q); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s: %v, want no rows", name, err)
		}
	}
	// RLS: tenant B and no scope see nothing; the application role cannot change a binding
	if err := get(Scope{TenantID: tenantB}, mine); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("tenant B reads tenant A's binding: %v", err)
	}
	count := func(scope Scope) (n int) {
		t.Helper()
		must(s.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM model_continuation_bindings`).Scan(&n)
		}))
		return n
	}
	if count(Scope{TenantID: tenantB}) != 0 || count(Scope{}) != 0 || count(Scope{TenantID: tenantA}) != 3 {
		t.Fatalf("visible bindings: B %d, none %d, A %d", count(Scope{TenantID: tenantB}), count(Scope{}), count(Scope{TenantID: tenantA}))
	}
	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_continuation_bindings SET revision_id = revision_id`)
		return err
	}); !isDBError(err) {
		t.Fatalf("update: %v, want permission denied", err)
	}
	// a revision referenced by a binding cannot be deleted on its own
	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM model_route_revisions WHERE id = $1`, rev)
		return err
	}); !isDBError(err) {
		t.Fatalf("deleting a bound revision: %v, want a foreign key error", err)
	}
	// prune: only the expired binding goes
	must(s.WithScope(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		n, err := q.PruneModelContinuationBindings(ctx, sqlc.PruneModelContinuationBindingsParams{TenantID: tenantA, Before: ts(now)})
		if err == nil && n != 1 {
			t.Errorf("pruned %d, want the expired one", n)
		}
		return err
	}))
	// deleting the route group (with its revisions) removes its bindings
	must(s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM model_route_groups WHERE id = $1`, group)
		return err
	}))
	if n := count(Scope{TenantID: tenantA}); n != 0 {
		t.Fatalf("bindings after deleting the group: %d", n)
	}
	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
}
