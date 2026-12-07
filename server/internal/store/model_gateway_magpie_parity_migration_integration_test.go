//go:build integration

package store

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelGatewayMagpieParityMigration(t *testing.T) {
	const previousVersion, version = int64(20261204180000), int64(20261205120000)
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
	tenantA, _, _ := seed(t, s)
	tenantB := ids.New(ids.Tenant)

	exec := func(query string, args ...any) error {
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
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(exec(`INSERT INTO tenants (id, slug, name, plan_id)
		SELECT $1, 'tenant-b-mig', 'Tenant B', plan_id FROM tenants WHERE id = $2`, tenantB, tenantA))

	provider := ids.New(ids.ModelGatewayProvider)
	cleanGroup := ids.New(ids.ModelRouteGroup)
	dirtyGroup := ids.New(ids.ModelRouteGroup)
	draftGroup := ids.New(ids.ModelRouteGroup)
	cleanRev := ids.New(ids.ModelRouteRevision)
	dirtyRev := ids.New(ids.ModelRouteRevision)
	cleanMember := ids.New(ids.ModelRouteMember)
	dirtyMember := ids.New(ids.ModelRouteMember)

	must(exec(`INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, upstream_provider)
		VALUES ($1, $2, 'opengent', 'native', 'p-mig', 'openai')`, provider, tenantA))

	must(exec(`INSERT INTO model_route_groups (id, tenant_id, name, model_slug, status, strategy, draft_version)
		VALUES ($1, $2, 'clean', 'clean-slug', 'draft', 'order', 3)`, cleanGroup, tenantA))
	must(exec(`INSERT INTO model_route_members (id, tenant_id, route_group_id, provider_id, backend_model, backend_route_ref, protocol, priority, weight)
		VALUES ($1, $2, $3, $4, 'gpt-5', '', 'responses', 0, 1)`, cleanMember, tenantA, cleanGroup, provider))
	must(exec(`INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot, published_at)
		VALUES ($1, $2, $3, 1, '{"strategy":"order"}'::jsonb, $4::jsonb, now())`,
		cleanRev, tenantA, cleanGroup,
		`[{"provider_id":"`+provider+`","backend_model":"gpt-5","backend_route_ref":"","protocol":"responses","priority":0,"weight":1}]`))
	must(exec(`UPDATE model_route_groups SET status = 'published', published_revision_id = $1, published_at = now() WHERE id = $2`, cleanRev, cleanGroup))

	must(exec(`INSERT INTO model_route_groups (id, tenant_id, name, model_slug, status, strategy, draft_version)
		VALUES ($1, $2, 'dirty', 'dirty-slug', 'draft', 'weighted', 5)`, dirtyGroup, tenantA))
	must(exec(`INSERT INTO model_route_members (id, tenant_id, route_group_id, provider_id, backend_model, backend_route_ref, protocol, priority, weight)
		VALUES ($1, $2, $3, $4, 'gpt-5', '', 'responses', 0, 20)`, dirtyMember, tenantA, dirtyGroup, provider))
	must(exec(`INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot, published_at)
		VALUES ($1, $2, $3, 1, '{"strategy":"weighted"}'::jsonb, $4::jsonb, now())`,
		dirtyRev, tenantA, dirtyGroup,
		`[{"provider_id":"`+provider+`","backend_model":"gpt-5","backend_route_ref":"","protocol":"responses","priority":0,"weight":10}]`))
	must(exec(`UPDATE model_route_groups SET status = 'published', published_revision_id = $1, published_at = now() WHERE id = $2`, dirtyRev, dirtyGroup))

	must(exec(`INSERT INTO model_route_groups (id, tenant_id, name, model_slug, status, strategy, draft_version)
		VALUES ($1, $2, 'draft', 'draft-slug', 'draft', 'order', 1)`, draftGroup, tenantA))

	// 降权为 NOSUPERUSER NOBYPASSRLS 以使 PG 真正对表所有者强制执行 FORCE RLS。
	must(exec(`CREATE ROLE opengent_migrator LOGIN PASSWORD 'migpass' NOSUPERUSER NOBYPASSRLS`))
	must(exec(`GRANT USAGE, CREATE ON SCHEMA public TO opengent_migrator`))
	for _, tbl := range []string{
		"goose_db_version",
		"tenants",
		"model_gateway_providers",
		"model_route_groups",
		"model_route_members",
		"model_route_revisions",
	} {
		must(exec(`ALTER TABLE ` + tbl + ` OWNER TO opengent_migrator`))
	}
	must(exec(`GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA public TO opengent_migrator`))
	migCfg := cfg.Copy()
	migCfg.User = "opengent_migrator"
	migCfg.Password = "migpass"
	migDB := stdlib.OpenDB(*migCfg)
	defer func() { _ = migDB.Close() }()
	nonSuperMigrator, err := goose.NewProvider(goose.DialectPostgres, migDB, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := nonSuperMigrator.UpTo(ctx, version); err != nil {
		t.Fatalf("UpTo parity migration failed under non-superuser forced RLS: %v", err)
	}

	readPubDraftVersion := func(groupID string) sql.NullInt64 {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		must(err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`)
		must(err)
		var v sql.NullInt64
		must(tx.QueryRowContext(ctx, `SELECT published_draft_version FROM model_route_groups WHERE id = $1`, groupID).Scan(&v))
		return v
	}
	if v := readPubDraftVersion(cleanGroup); !v.Valid || v.Int64 != 3 {
		t.Fatalf("clean published group published_draft_version = %+v, want 3", v)
	}
	if v := readPubDraftVersion(dirtyGroup); v.Valid {
		t.Fatalf("dirty published group must keep published_draft_version NULL, got %+v", v)
	}
	if v := readPubDraftVersion(draftGroup); v.Valid {
		t.Fatalf("unpublished draft group must keep published_draft_version NULL, got %+v", v)
	}

	must(exec(`UPDATE model_gateway_providers
		SET base_api = 'anthropic', chat_base_url = 'https://a.example/v1',
		    responses_base_url = 'https://a.example/v1', anthropic_base_url = 'https://a.example',
		    models_url = 'https://a.example/v1/models', auth_header = 'both', fetch_models = false
		WHERE id = $1`, provider))
	must(exec(`UPDATE model_route_groups
		SET strategy = 'rotate', affinity_mode = 'strict', sink_mode = 'keep',
		    first_token_timeout_sec = 600, patience_sec = 240, manual_member_ref = $2
		WHERE id = $1`, cleanGroup, cleanMember))
	must(exec(`UPDATE model_route_members SET enabled = false, reasoning_effort = 'xhigh' WHERE id = $1`, cleanMember))

	for _, bad := range []string{
		`UPDATE model_route_groups SET strategy = 'unknown_mode' WHERE id = $1`,
		`UPDATE model_route_groups SET first_token_timeout_sec = 601 WHERE id = $1`,
		`UPDATE model_route_groups SET patience_sec = 241 WHERE id = $1`,
		`UPDATE model_route_groups SET affinity_mode = 'invalid' WHERE id = $1`,
		`UPDATE model_route_groups SET sink_mode = 'drop' WHERE id = $1`,
	} {
		if exec(bad, cleanGroup) == nil {
			t.Fatalf("expected CHECK violation for: %s", bad)
		}
	}
	if exec(`UPDATE model_gateway_providers SET auth_header = 'custom' WHERE id = $1`, provider) == nil {
		t.Fatal("expected CHECK violation for invalid auth_header")
	}
	if exec(`UPDATE model_route_members SET reasoning_effort = 'ultra' WHERE id = $1`, cleanMember) == nil {
		t.Fatal("expected CHECK violation for invalid reasoning_effort")
	}

	now := time.Now().UTC().Truncate(time.Second)
	must(s.WithTenant(ctx, tenantA, "", func(q *sqlc.Queries) error {
		return q.UpsertModelGatewayProbeBucket(ctx, sqlc.UpsertModelGatewayProbeBucketParams{
			TenantID:    tenantA,
			WindowStart: pgtype.Timestamptz{Time: now, Valid: true},
			UsedCount:   4,
			UpdatedAt:   pgtype.Timestamptz{Time: now, Valid: true},
		})
	}))
	var gotCount int32
	must(s.WithTenant(ctx, tenantA, "", func(q *sqlc.Queries) error {
		b, err := q.GetModelGatewayProbeBucketForUpdate(ctx, tenantA)
		if err != nil {
			return err
		}
		gotCount = b.UsedCount
		return nil
	}))
	if gotCount != 4 {
		t.Fatalf("tenantA bucket count = %d, want 4", gotCount)
	}
	errCross := s.WithTenant(ctx, tenantB, "", func(q *sqlc.Queries) error {
		_, err := q.GetModelGatewayProbeBucketForUpdate(ctx, tenantA)
		return err
	})
	if errCross != pgx.ErrNoRows {
		t.Fatalf("cross-tenant probe bucket read err = %v, want pgx.ErrNoRows", errCross)
	}

	const workers, capLimit = 16, 10
	var allowedCount atomic.Int32
	var wg sync.WaitGroup
	startGate := make(chan struct{})
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			err := s.WithTenant(ctx, tenantB, "", func(q *sqlc.Queries) error {
				if err := q.EnsureModelGatewayProbeBucket(ctx, sqlc.EnsureModelGatewayProbeBucketParams{
					TenantID:    tenantB,
					WindowStart: pgtype.Timestamptz{Time: time.Unix(0, 0).UTC(), Valid: true},
				}); err != nil {
					return err
				}
				row, err := q.GetModelGatewayProbeBucketForUpdate(ctx, tenantB)
				if err != nil {
					return err
				}
				if !row.WindowStart.Valid || now.Sub(row.WindowStart.Time) >= time.Minute {
					if err := q.UpsertModelGatewayProbeBucket(ctx, sqlc.UpsertModelGatewayProbeBucketParams{
						TenantID:    tenantB,
						WindowStart: pgtype.Timestamptz{Time: now, Valid: true},
						UsedCount:   1,
						UpdatedAt:   pgtype.Timestamptz{Time: now, Valid: true},
					}); err != nil {
						return err
					}
					allowedCount.Add(1)
					return nil
				}
				if row.UsedCount+1 > capLimit {
					return nil
				}
				if err := q.UpsertModelGatewayProbeBucket(ctx, sqlc.UpsertModelGatewayProbeBucketParams{
					TenantID:    tenantB,
					WindowStart: row.WindowStart,
					UsedCount:   row.UsedCount + 1,
					UpdatedAt:   pgtype.Timestamptz{Time: now, Valid: true},
				}); err != nil {
					return err
				}
				allowedCount.Add(1)
				return nil
			})
			if err != nil {
				t.Errorf("concurrent probe bucket tx failed: %v", err)
			}
		}()
	}
	close(startGate)
	wg.Wait()
	if got := allowedCount.Load(); got != capLimit {
		t.Fatalf("concurrent probe bucket allowed %d requests, want exactly %d", got, capLimit)
	}

	if _, err := nonSuperMigrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatalf("DownTo failed on populated forced-RLS DB as non-superuser: %v", err)
	}
	var downgraded string
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	must(err)
	_, err = tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`)
	must(err)
	must(tx.QueryRowContext(ctx, `SELECT strategy FROM model_route_groups WHERE id = $1`, cleanGroup).Scan(&downgraded))
	_ = tx.Rollback()
	if downgraded != "order" {
		t.Fatalf("down must turn rotate back to order, got %s", downgraded)
	}

	if _, err := nonSuperMigrator.UpTo(ctx, version); err != nil {
		t.Fatalf("re-UpTo(%d) failed as non-superuser: %v", version, err)
	}
}
