//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type countingMeStore struct {
	*store.Store
	txCount    atomic.Int64
	batchCount atomic.Int64
}

func (c *countingMeStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	c.txCount.Add(1)
	return c.Store.WithScope(ctx, scope, fn)
}

func (c *countingMeStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	c.txCount.Add(1)
	c.batchCount.Add(1)
	return c.Store.WithScopeReadBatch(ctx, scope, steps...)
}

func seedMeUserWithTenants(t testing.TB, db *store.Store, tenantCount int) (userID string, adminTenants map[string]bool, disabledTenantID string) {
	t.Helper()
	ctx := context.Background()
	userID = ids.New(ids.User)
	otherUserID := ids.New(ids.User)
	adminTenants = make(map[string]bool)

	err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, 'Alice'), ($3, $4, 'Bob')`,
			userID, fmt.Sprintf("alice-%s@example.com", userID),
			otherUserID, fmt.Sprintf("bob-%s@example.com", otherUserID)); err != nil {
			return err
		}
		for i := range tenantCount {
			tid := ids.New(ids.Tenant)
			slug := fmt.Sprintf("me-t-%03d-%s", i, tid[len(tid)-6:])
			name := fmt.Sprintf("Tenant %03d", i)
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id) VALUES ($1, $2, $3, 'pln_default')`,
				tid, name, slug); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active'), ($1, $3, 'member', 'active')`,
				tid, userID, otherUserID); err != nil {
				return err
			}
			p1 := ids.New(ids.Project)
			p2 := ids.New(ids.Project)
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $3, 'P1', 'p1'), ($2, $3, 'P2', 'p2')`,
				p1, p2, tid); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, 'project_admin')`,
				p2, tid, otherUserID); err != nil {
				return err
			}
			switch i % 4 {
			case 0:
				if _, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, 'project_admin')`,
					p1, tid, userID); err != nil {
					return err
				}
				adminTenants[tid] = true
			case 1:
				if _, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $3, $4, 'project_member'), ($2, $3, $4, 'project_admin')`,
					p1, p2, tid, userID); err != nil {
					return err
				}
				adminTenants[tid] = true
			case 2:
				if _, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $3, $4, 'project_member'), ($2, $3, $4, 'project_member')`,
					p1, p2, tid, userID); err != nil {
					return err
				}
			case 3:
			}
		}

		disabledTenantID = ids.New(ids.Tenant)
		disabledSlug := fmt.Sprintf("me-dis-%s", disabledTenantID[len(disabledTenantID)-6:])
		disabledProj := ids.New(ids.Project)
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id) VALUES ($1, 'Disabled Tenant', $2, 'pln_default')`,
			disabledTenantID, disabledSlug); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'disabled')`,
			disabledTenantID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'DP', 'dp')`,
			disabledProj, disabledTenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, 'project_admin')`,
			disabledProj, disabledTenantID, userID); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seedMeUserWithTenants(%d): %v", tenantCount, err)
	}
	return userID, adminTenants, disabledTenantID
}

func TestMeServiceGetSingleTxIntegration(t *testing.T) {
	db, _ := startServicePG(t)
	ctx := context.Background()

	userID, adminTenants, disabledTenantID := seedMeUserWithTenants(t, db, 20)
	cs := &countingMeStore{Store: db}
	svc := NewMeService(cs, nil).SetPortPreviewsEnabled(true)

	me, err := svc.Get(ctx, auth.Identity{UserID: userID})
	if err != nil {
		t.Fatalf("MeService.Get: %v", err)
	}
	if got := cs.txCount.Load(); got != 1 {
		t.Fatalf("MeService.Get opened %d transactions for 20 tenants, want 1", got)
	}
	if got := cs.batchCount.Load(); got != 1 {
		t.Fatalf("MeService.Get executed %d read batches for 20 tenants, want 1", got)
	}
	if len(me.Tenants) != 20 {
		t.Fatalf("expected 20 active tenants, got %d", len(me.Tenants))
	}
	for _, tm := range me.Tenants {
		if tm.TenantID == disabledTenantID {
			t.Fatal("disabled membership leaked into Me.Tenants")
		}
		want := adminTenants[tm.TenantID]
		if tm.ManagesProjects != want {
			t.Fatalf("tenant %s ManagesProjects=%v, want %v", tm.TenantID, tm.ManagesProjects, want)
		}
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.Get(cctx, auth.Identity{UserID: userID}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: expected context.Canceled, got %v", err)
	}
}
