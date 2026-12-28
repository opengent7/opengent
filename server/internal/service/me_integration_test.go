//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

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

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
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

func legacyMeServiceGet(ctx context.Context, s *store.Store, userID string, rtt time.Duration) (*Me, int64, int64, error) {
	const (
		initialTxRTTs   = 5
		perTenantTxRTTs = 4
	)
	var txs, rtts int64
	me := Me{}
	txs++
	rtts += initialTxRTTs
	if err := sleepCtx(ctx, rtt*initialTxRTTs); err != nil {
		return nil, txs, rtts, err
	}
	err := s.WithScope(ctx, store.Scope{UserID: userID}, func(q *sqlc.Queries) error {
		u, err := q.GetUser(ctx, userID)
		if err != nil {
			return err
		}
		me.User = newMeUser(u)
		rows, err := q.ListMembershipsForUser(ctx, userID)
		if err != nil {
			return err
		}
		me.Tenants = make([]TenantMembership, 0, len(rows))
		for _, r := range rows {
			if r.Status != "active" {
				continue
			}
			me.Tenants = append(me.Tenants, TenantMembership{
				TenantID: r.TenantID, TenantSlug: r.TenantSlug, TenantName: r.TenantName,
				TenantStatus: r.TenantStatus, Role: r.Role,
			})
		}
		return nil
	})
	if err != nil {
		return nil, txs, rtts, err
	}
	for i := range me.Tenants {
		m := &me.Tenants[i]
		txs++
		rtts += perTenantTxRTTs
		if err := sleepCtx(ctx, rtt*perTenantTxRTTs); err != nil {
			return nil, txs, rtts, err
		}
		err := s.WithScope(ctx, store.Scope{TenantID: m.TenantID, UserID: userID}, func(q *sqlc.Queries) error {
			manages, err := q.UserManagesProjects(ctx, sqlc.UserManagesProjectsParams{TenantID: m.TenantID, UserID: userID})
			m.ManagesProjects = manages
			return err
		})
		if err != nil {
			return nil, txs, rtts, err
		}
	}
	return &me, txs, rtts, nil
}

func BenchmarkMeServiceGetPerfComparison(b *testing.B) {
	ctx := context.Background()

	for _, n := range []int{10, 50, 200} {
		b.Run(fmt.Sprintf("tenants_%d", n), func(b *testing.B) {
			db, _ := startServicePG(b)
			userID, _, _ := seedMeUserWithTenants(b, db, n)
			if _, err := db.Pool().Exec(ctx, `ANALYZE tenants, memberships, projects, project_members`); err != nil {
				b.Fatalf("analyze N=%d: %v", n, err)
			}
			svc := NewMeService(db, nil)
			if _, err := svc.Get(ctx, auth.Identity{UserID: userID}); err != nil {
				b.Fatalf("warmup after N=%d: %v", n, err)
			}
			if _, _, _, err := legacyMeServiceGet(ctx, db, userID, 0); err != nil {
				b.Fatalf("warmup before N=%d: %v", n, err)
			}

			var beforeTotal, afterTotal time.Duration
			var beforeTxs, beforeRTTs int64
			b.ResetTimer()
			for range b.N {
				t0 := time.Now()
				bMe, txs, rtts, err := legacyMeServiceGet(ctx, db, userID, 0)
				beforeTotal += time.Since(t0)
				if err != nil {
					b.Fatalf("before N=%d: %v", n, err)
				}
				beforeTxs, beforeRTTs = txs, rtts

				cs := &countingMeStore{Store: db}
				t1 := time.Now()
				aMe, err := NewMeService(cs, nil).Get(ctx, auth.Identity{UserID: userID})
				afterTotal += time.Since(t1)
				if err != nil {
					b.Fatalf("after N=%d: %v", n, err)
				}
				if cs.txCount.Load() != 1 || cs.batchCount.Load() != 1 || len(aMe.Tenants) != len(bMe.Tenants) {
					b.Fatalf("parity mismatch N=%d: tx=%d batch=%d len=%d vs %d", n, cs.txCount.Load(), cs.batchCount.Load(), len(aMe.Tenants), len(bMe.Tenants))
				}
				for i := range aMe.Tenants {
					if aMe.Tenants[i] != bMe.Tenants[i] {
						b.Fatalf("tenant[%d] mismatch: after=%+v before=%+v", i, aMe.Tenants[i], bMe.Tenants[i])
					}
				}
			}
			b.StopTimer()

			iters := max(1, b.N)
			bAvg := beforeTotal / time.Duration(iters)
			aAvg := afterTotal / time.Duration(iters)
			b.Logf("N=%3d local (0ms RTT): BEFORE=%v (%d txs, %d RTTs) | AFTER=%v (1 tx, 1 RTT) | speedup=%.1fx local, %.1fx RTTs",
				n, bAvg, beforeTxs, beforeRTTs, aAvg, float64(bAvg)/float64(aAvg), float64(beforeRTTs)/1.0)

			for _, rtt := range []time.Duration{1 * time.Millisecond, 5 * time.Millisecond} {
				t0 := time.Now()
				_, _, _, err := legacyMeServiceGet(ctx, db, userID, rtt)
				bDur := time.Since(t0)
				if err != nil {
					b.Fatalf("before N=%d rtt=%v: %v", n, rtt, err)
				}
				t1 := time.Now()
				if err := sleepCtx(ctx, rtt); err != nil {
					b.Fatal(err)
				}
				if _, err := svc.Get(ctx, auth.Identity{UserID: userID}); err != nil {
					b.Fatalf("after N=%d rtt=%v: %v", n, rtt, err)
				}
				aDur := time.Since(t1)
				b.Logf("N=%3d sim %4v RTT:   BEFORE=%v | AFTER=%v | speedup=%.1fx",
					n, rtt, bDur, aDur, float64(bDur)/float64(aDur))
			}

			if n == 200 {
				if err := db.WithScopeTx(ctx, store.Scope{UserID: userID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					rows, err := tx.Query(ctx, `EXPLAIN (ANALYZE, BUFFERS)
SELECT m.*, t.name AS tenant_name, t.slug AS tenant_slug, t.status AS tenant_status,
       EXISTS (
           SELECT 1 FROM project_members pm
           WHERE pm.tenant_id = m.tenant_id AND pm.user_id = $1 AND pm.role = 'project_admin'
       )::bool AS manages_projects
FROM memberships m JOIN tenants t ON t.id = m.tenant_id
WHERE m.user_id = $1
ORDER BY t.name`, userID)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var line string
						if err := rows.Scan(&line); err != nil {
							return err
						}
						b.Logf("EXPLAIN: %s", line)
					}
					return rows.Err()
				}); err != nil {
					b.Fatalf("EXPLAIN ANALYZE: %v", err)
				}
			}
		})
	}
}
