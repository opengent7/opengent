//go:build integration

package service

import (
	"context"
	"io"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

func openIntegrationDB(t testing.TB) (*store.Store, string) {
	t.Helper()
	ctx := context.Background()
	pgURL := sharedPGPool.FreshMigratedDB(t)
	db, err := store.Open(ctx, pgURL, 10, "opengent_app")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(db.Close)
	return db, pgURL
}

func TestTenantServiceResolveRLSEquivalence(t *testing.T) {
	ctx := context.Background()
	db, _ := openIntegrationDB(t)

	tenantA := ids.New(ids.Tenant)
	tenantB := ids.New(ids.Tenant)
	tenantSusp := ids.New(ids.Tenant)
	tenantDel := ids.New(ids.Tenant)

	humanA := ids.New(ids.User)
	disabledMember := ids.New(ids.User)
	deletingAdmin := ids.New(ids.User)
	superAdmin := ids.New(ids.User)
	saA := ids.New(ids.ServiceAccount)
	saDisabledMem := ids.New(ids.ServiceAccount)
	saOrphanMem := ids.New(ids.ServiceAccount)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		users := []struct {
			id    string
			email string
			kind  string
			super bool
		}{
			{humanA, "human-a@example.test", "human", false},
			{disabledMember, "disabled@example.test", "human", false},
			{deletingAdmin, "del-admin@example.test", "human", false},
			{superAdmin, "super@example.test", "human", true},
			{saA, "sa-a@service-accounts.opengent.invalid", "service_account", false},
			{saDisabledMem, "sa-dis@service-accounts.opengent.invalid", "service_account", false},
			{saOrphanMem, "sa-orphan@service-accounts.opengent.invalid", "service_account", false},
		}
		for _, u := range users {
			if _, err := tx.Exec(ctx,
				`INSERT INTO users (id, email, name, kind, status, is_super_admin) VALUES ($1, $2, $3, $4, 'active', $5)`,
				u.id, u.email, u.id, u.kind, u.super,
			); err != nil {
				return err
			}
		}

		tenants := []struct {
			id     string
			slug   string
			status string
		}{
			{tenantA, "resolve-alpha", domain.TenantActive},
			{tenantB, "resolve-beta", domain.TenantActive},
			{tenantSusp, "resolve-susp", domain.TenantSuspended},
			{tenantDel, "resolve-del", domain.TenantDeleting},
		}
		for _, tn := range tenants {
			if _, err := tx.Exec(ctx,
				`INSERT INTO tenants (id, name, slug, status, plan_id, default_locale, default_timezone)
				 VALUES ($1, $2, $2, $3, 'pln_default', 'zh-CN', 'Asia/Shanghai')`,
				tn.id, tn.slug, tn.status,
			); err != nil {
				return err
			}
		}

		memberships := []struct {
			tid    string
			uid    string
			role   string
			status string
		}{
			{tenantA, humanA, authz.Member, "active"},
			{tenantSusp, humanA, authz.Member, "active"},
			{tenantDel, humanA, authz.Member, "active"},
			{tenantDel, deletingAdmin, authz.TenantAdmin, "active"},
			{tenantA, disabledMember, authz.Member, "disabled"},
			{tenantA, saA, authz.Member, "active"},
			{tenantA, saDisabledMem, authz.Member, "disabled"},
			{tenantA, saOrphanMem, authz.Member, "active"},
		}
		for _, m := range memberships {
			if _, err := tx.Exec(ctx,
				`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, $3, $4)`,
				m.tid, m.uid, m.role, m.status,
			); err != nil {
				return err
			}
		}

		for _, sa := range []struct {
			id   string
			name string
		}{
			{saA, "sa-alpha"},
			{saDisabledMem, "sa-disabled-mem"},
		} {
			if _, err := tx.Exec(ctx,
				`INSERT INTO service_accounts (id, tenant_id, name, role, scopes, status)
				 VALUES ($1, $2, $3, 'project_member', ARRAY['read'], 'active')`,
				sa.id, tenantA, sa.name,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed resolve test: %v", err)
	}

	svc := NewTenantService(db, audit.NewRecorder(clock.Real{}), nil, nil)

	humanID := auth.Identity{UserID: humanA}
	for _, ref := range []string{tenantA, "resolve-alpha"} {
		sc, err := svc.Resolve(ctx, humanID, ref)
		if err != nil {
			t.Fatalf("human resolve %q: %v", ref, err)
		}
		if sc.TenantID != tenantA || sc.Slug != "resolve-alpha" || sc.Role != authz.Member || sc.SuperAdmin {
			t.Fatalf("unexpected human scope for %q: %+v", ref, sc)
		}
	}

	for _, ref := range []string{tenantB, "resolve-beta", ids.PoolTenant} {
		if _, err := svc.Resolve(ctx, humanID, ref); errs.From(err).Code != errs.CodeNotFound {
			t.Fatalf("non-member resolve %q: got err=%v, want NOT_FOUND", ref, err)
		}
	}

	if _, err := svc.Resolve(ctx, auth.Identity{UserID: disabledMember}, tenantA); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("disabled member resolve: got err=%v, want NOT_FOUND", err)
	}

	if _, err := svc.Resolve(ctx, humanID, tenantSusp); errs.From(err).Code != errs.CodeTenantSuspended {
		t.Fatalf("suspended tenant resolve: got err=%v, want TENANT_SUSPENDED", err)
	}
	if _, err := svc.Resolve(ctx, humanID, tenantDel); errs.From(err).Code != errs.CodeTenantSuspended {
		t.Fatalf("regular member deleting tenant resolve: got err=%v, want TENANT_SUSPENDED", err)
	}
	scDel, err := svc.Resolve(ctx, auth.Identity{UserID: deletingAdmin}, tenantDel)
	if err != nil || scDel.Status != domain.TenantDeleting || scDel.Role != authz.TenantAdmin {
		t.Fatalf("tenant admin deleting tenant resolve: sc=%+v err=%v", scDel, err)
	}

	superID := auth.Identity{UserID: superAdmin, IsSuperAdmin: true}
	for _, ref := range []string{tenantA, tenantB, "resolve-beta", tenantSusp, tenantDel, ids.PoolTenant} {
		sc, err := svc.Resolve(ctx, superID, ref)
		if err != nil {
			t.Fatalf("superadmin resolve %q: %v", ref, err)
		}
		if !sc.SuperAdmin {
			t.Fatalf("superadmin scope missing SuperAdmin flag: %+v", sc)
		}
	}

	saID := auth.Identity{UserID: saA, TokenID: "sak_01j9z3k6x8q2w5e7r9t1y3u5i7"}
	for _, ref := range []string{tenantA, "resolve-alpha"} {
		sc, err := svc.Resolve(ctx, saID, ref)
		if err != nil {
			t.Fatalf("SA resolve own tenant %q: %v", ref, err)
		}
		if sc.TenantID != tenantA || sc.Role != authz.Member {
			t.Fatalf("unexpected SA scope for %q: %+v", ref, sc)
		}
	}

	for _, ref := range []string{tenantB, "resolve-beta", tenantSusp, "resolve-susp", tenantDel, ids.PoolTenant} {
		if _, err := svc.Resolve(ctx, saID, ref); errs.From(err).Code != errs.CodeNotFound {
			t.Fatalf("SA cross-tenant resolve %q: got err=%v, want NOT_FOUND", ref, err)
		}
	}

	if _, err := svc.Resolve(ctx, auth.Identity{UserID: saDisabledMem}, tenantA); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("SA disabled membership resolve: got err=%v, want NOT_FOUND", err)
	}
	if _, err := svc.Resolve(ctx, auth.Identity{UserID: saOrphanMem}, tenantA); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("SA orphan membership resolve (by ID): got err=%v, want NOT_FOUND", err)
	}
	if _, err := svc.Resolve(ctx, auth.Identity{UserID: saOrphanMem}, "resolve-alpha"); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("SA orphan membership resolve (by slug): got err=%v, want NOT_FOUND", err)
	}
}

type svcTCPDelayProxy struct {
	ln     net.Listener
	target string
	rtt    time.Duration
	turns  atomic.Int64
}

func startServiceTCPDelayProxy(t testing.TB, pgURL string, rtt time.Duration) (string, *svcTCPDelayProxy) {
	t.Helper()
	cfg, err := pgx.ParseConfig(pgURL)
	if err != nil {
		t.Fatalf("parse pg url: %v", err)
	}
	target := net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port)))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	p := &svcTCPDelayProxy{ln: ln, target: target, rtt: rtt}
	go func() {
		for {
			cli, err := ln.Accept()
			if err != nil {
				return
			}
			go p.handle(cli)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	proxiedURL, err := storetest.ReplaceHostPort(pgURL, ln.Addr().String())
	if err != nil {
		t.Fatalf("rewrite proxy host/port: %v", err)
	}
	return proxiedURL, p
}

func (p *svcTCPDelayProxy) handle(cli net.Conn) {
	defer func() { _ = cli.Close() }()
	srv, err := net.Dial("tcp", p.target)
	if err != nil {
		return
	}
	defer func() { _ = srv.Close() }()
	done := make(chan struct{}, 2)
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := cli.Read(buf)
			if n > 0 {
				p.turns.Add(1)
				if p.rtt > 0 {
					time.Sleep(p.rtt)
				}
				if _, werr := srv.Write(buf[:n]); werr != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(cli, srv)
		done <- struct{}{}
	}()
	<-done
}

func seedTenantResolveWireFixture(tb testing.TB, simRTT time.Duration) (*store.Store, *svcTCPDelayProxy, *TenantService, string, string, string) {
	tb.Helper()
	ctx := context.Background()
	_, rawURL := openIntegrationDB(tb)
	proxiedURL, proxy := startServiceTCPDelayProxy(tb, rawURL, simRTT)

	db, err := store.Open(ctx, proxiedURL, 1, "opengent_app")
	if err != nil {
		tb.Fatalf("open via delay proxy: %v", err)
	}
	tb.Cleanup(db.Close)

	tenantA := ids.New(ids.Tenant)
	humanA := ids.New(ids.User)
	saA := ids.New(ids.ServiceAccount)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status) VALUES ($1, 'h@t.test', 'H', 'human', 'active'), ($2, 's@t.test', 'S', 'service_account', 'active')`, humanA, saA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id, default_locale, default_timezone) VALUES ($1, 'bench', 'bench', 'active', 'pln_default', 'zh-CN', 'Asia/Shanghai')`, tenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active'), ($1, $3, 'member', 'active')`, tenantA, humanA, saA); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO service_accounts (id, tenant_id, name, role, scopes, status) VALUES ($1, $2, 'sa-bench', 'project_member', ARRAY['read'], 'active')`, saA, tenantA)
		return err
	}); err != nil {
		tb.Fatalf("seed bench: %v", err)
	}

	svc := NewTenantService(db, audit.NewRecorder(clock.Real{}), nil, nil)
	if _, err := svc.Resolve(ctx, auth.Identity{UserID: humanA}, tenantA); err != nil {
		tb.Fatal(err)
	}
	if _, err := svc.Resolve(ctx, auth.Identity{UserID: saA}, tenantA); err != nil {
		tb.Fatal(err)
	}
	return db, proxy, svc, tenantA, humanA, saA
}

func TestTenantServiceResolveWireRTTCap(t *testing.T) {
	ctx := context.Background()
	_, proxy, svc, tenantA, humanA, saA := seedTenantResolveWireFixture(t, 0)
	const iters = 3

	proxy.turns.Store(0)
	for range iters {
		if _, err := svc.Resolve(ctx, auth.Identity{UserID: humanA}, tenantA); err != nil {
			t.Fatal(err)
		}
	}
	if got := float64(proxy.turns.Load()) / float64(iters); got > 1.1 {
		t.Fatalf("expected human Resolve <= 1 RTT, got %.2f", got)
	}

	proxy.turns.Store(0)
	for range iters {
		if _, err := svc.Resolve(ctx, auth.Identity{UserID: saA}, tenantA); err != nil {
			t.Fatal(err)
		}
	}
	if got := float64(proxy.turns.Load()) / float64(iters); got > 1.1 {
		t.Fatalf("expected SA-by-ID Resolve <= 1 RTT, got %.2f", got)
	}
}

func BenchmarkTenantServiceResolve1msRTTWire(b *testing.B) {
	ctx := context.Background()
	db, proxy, svc, tenantA, humanA, saA := seedTenantResolveWireFixture(b, time.Millisecond)
	humanID := auth.Identity{UserID: humanA}
	saID := auth.Identity{UserID: saA}

	iters := max(1, b.N)

	proxy.turns.Store(0)
	t0 := time.Now()
	for range iters {
		tx, err := db.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', $2, true), set_config('app.platform_scope', $3, true)", "", humanA, ""); err != nil {
			_ = tx.Rollback(ctx)
			b.Fatal(err)
		}
		q := sqlc.New(tx)
		tn, err := q.GetTenant(ctx, tenantA)
		if err != nil {
			_ = tx.Rollback(ctx)
			b.Fatal(err)
		}
		if _, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tn.ID, UserID: humanA}); err != nil {
			_ = tx.Rollback(ctx)
			b.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			b.Fatal(err)
		}
	}
	legacyHumanDur := time.Since(t0) / time.Duration(iters)
	legacyHumanRTTs := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	b.ResetTimer()
	t1 := time.Now()
	for range iters {
		if _, err := svc.Resolve(ctx, humanID, tenantA); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	newHumanDur := time.Since(t1) / time.Duration(iters)
	newHumanRTTs := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	t2 := time.Now()
	for range iters {
		if _, err := svc.Resolve(ctx, saID, tenantA); err != nil {
			b.Fatal(err)
		}
	}
	newSADur := time.Since(t2) / time.Duration(iters)
	newSARTTs := float64(proxy.turns.Load()) / float64(iters)

	b.Logf("1ms-RTT TenantService.Resolve (avg over %d iters): legacy-human=%.2fms (%.1f RTTs) | new-human=%.2fms (%.1f RTTs, %.2fx) | new-SA-by-ID=%.2fms (%.1f RTTs)",
		iters,
		float64(legacyHumanDur.Microseconds())/1000.0, legacyHumanRTTs,
		float64(newHumanDur.Microseconds())/1000.0, newHumanRTTs, float64(legacyHumanDur)/float64(newHumanDur),
		float64(newSADur.Microseconds())/1000.0, newSARTTs,
	)

	if newHumanRTTs > 1.1 {
		b.Fatalf("expected human Resolve <= 1 RTT, got %.2f", newHumanRTTs)
	}
	if newSARTTs > 1.1 {
		b.Fatalf("expected SA-by-ID Resolve <= 1 RTT, got %.2f", newSARTTs)
	}
}
