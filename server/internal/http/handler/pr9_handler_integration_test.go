//go:build integration

package handler_test

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type hookedSnapshotTx struct {
	pgx.Tx
	onQuery func(sql string)
}

func (h *hookedSnapshotTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if h.onQuery != nil {
		h.onQuery(sql)
	}
	return h.Tx.Query(ctx, sql, args...)
}

func (h *hookedSnapshotTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if h.onQuery != nil {
		h.onQuery(sql)
	}
	return h.Tx.QueryRow(ctx, sql, args...)
}

type hookedSnapshotStore struct {
	*store.Store
	onQuery func(sql string)
}

func (h *hookedSnapshotStore) WithScope(ctx context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	return h.WithScopeTx(ctx, sc, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return fn(sqlc.New(&hookedSnapshotTx{Tx: tx, onQuery: h.onQuery}))
	})
}

var (
	integrationDiscard = slog.New(slog.NewTextHandler(io.Discard, nil))
	sharedPGPool       = storetest.NewPostgresPool(func(ctx context.Context, dbURL string) error {
		return store.Migrate(ctx, dbURL, integrationDiscard)
	})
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

func TestPR9HandlerSnapshotRolloutRollbackAndABAIntegration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, url, 5, "opengent_app")
	require.NoError(t, err)
	t.Cleanup(db.Close)

	planID := ids.New(ids.Plan)
	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	ownerID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	instID := ids.New(ids.Instance)

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T1', $3)`, []any{tenantID, "t1-" + tenantID[4:10], planID}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner')`, []any{ownerID, "o-" + ownerID[4:10] + "@example.com"}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantID, ownerID}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'P1')`, []any{projectID, tenantID, "prj-" + projectID[4:10]}},
			{`INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, []any{tenantID, projectID, ownerID}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, $2, 'ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '1.0.0', 'published')`, []any{rtID, "v-" + rtID[4:10]}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return err
			}
		}
		return nil
	}))
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID, Name: "b1-gate",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE id = $1`, instID)
		return err
	}))

	rec := audit.NewRecorder(clock.Real{})
	rollout := func(target string) {
		t.Helper()
		_, err := service.SetEnvironmentIDRollout(ctx, db, rec, target, "test:b1")
		require.NoError(t, err)
	}
	markApplied := func() {
		t.Helper()
		rollout(domain.EnvironmentIDRolloutComplete)
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instID})
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE agent_instances SET environment_id_status = 'applied' WHERE tenant_id = $1 AND id = $2 AND environment_id_run_op_id = $3`,
				tenantID, instID, inst.EnvironmentIDRunOpID.String)
			return err
		}))
	}

	memberCtx := auth.WithIdentity(tenant.With(ctx, tenant.Scope{
		TenantID: tenantID, Slug: "t1", Status: "active", Role: "member",
	}), auth.Identity{UserID: ownerID})

	cases := []struct {
		name        string
		transition  func()
		wantStatus  gen.InstanceEnvironmentIdStatus
		wantPending bool
	}{
		{
			name:        "steady_complete",
			wantStatus:  gen.InstanceEnvironmentIdStatusApplied,
			wantPending: false,
		},
		{
			name:        "concurrent_rollback_complete_to_pending",
			transition:  func() { rollout(domain.EnvironmentIDRolloutPending) },
			wantStatus:  gen.InstanceEnvironmentIdStatusConfirming,
			wantPending: true,
		},
		{
			name: "concurrent_aba_complete_pending_complete",
			transition: func() {
				rollout(domain.EnvironmentIDRolloutPending)
				rollout(domain.EnvironmentIDRolloutComplete)
			},
			wantStatus:  gen.InstanceEnvironmentIdStatusConfirming,
			wantPending: true,
		},
	}

	for _, tc := range cases {
		t.Run("GetInstance_"+tc.name, func(t *testing.T) {
			markApplied()
			var once sync.Once
			hs := &hookedSnapshotStore{
				Store: db,
				onQuery: func(sql string) {
					if tc.transition != nil && strings.Contains(sql, "-- name: GetEnvironmentIDRolloutState ") {
						once.Do(tc.transition)
					}
				},
			}
			api := &handler.API{Instances: service.NewInstanceService(hs, rec, clock.Real{}, nil, service.ConnectOptions{})}
			resp, err := api.GetInstance(memberCtx, gen.GetInstanceRequestObject{Instance: instID})
			require.NoError(t, err)
			got := resp.(gen.GetInstance200JSONResponse)
			require.NotNil(t, got.EnvironmentIdStatus)
			require.NotNil(t, got.EnvironmentIdPending)
			require.Equal(t, tc.wantStatus, *got.EnvironmentIdStatus)
			require.Equal(t, tc.wantPending, *got.EnvironmentIdPending)
		})

		t.Run("ListInstances_"+tc.name, func(t *testing.T) {
			markApplied()
			var once sync.Once
			hs := &hookedSnapshotStore{
				Store: db,
				onQuery: func(sql string) {
					if tc.transition != nil && strings.Contains(sql, "-- name: GetEnvironmentIDRolloutState ") {
						once.Do(tc.transition)
					}
				},
			}
			api := &handler.API{Instances: service.NewInstanceService(hs, rec, clock.Real{}, nil, service.ConnectOptions{})}
			resp, err := api.ListInstances(memberCtx, gen.ListInstancesRequestObject{})
			require.NoError(t, err)
			listed := resp.(gen.ListInstances200JSONResponse)
			require.Len(t, listed.Items, 1)
			item := listed.Items[0]
			require.NotNil(t, item.EnvironmentIdStatus)
			require.NotNil(t, item.EnvironmentIdPending)
			require.Equal(t, tc.wantStatus, *item.EnvironmentIdStatus)
			require.Equal(t, tc.wantPending, *item.EnvironmentIdPending)
		})
	}
}
