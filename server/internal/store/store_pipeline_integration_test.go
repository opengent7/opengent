//go:build integration

package store

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

func TestWithScopeAndReadBatchConnectionHygiene(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rawURL := sharedPGPool.FreshMigratedDB(t)
	s, err := Open(ctx, rawURL, 1, "opengent_app")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(s.Close)

	tenantA, tenantB, user := seed(t, s)

	assertCleanConn := func(label string) {
		t.Helper()
		var tid, uid, plat string
		if err := s.pool.QueryRow(ctx,
			"SELECT coalesce(current_setting('app.tenant_id', true), ''), coalesce(current_setting('app.user_id', true), ''), coalesce(current_setting('app.platform_scope', true), '')",
		).Scan(&tid, &uid, &plat); err != nil {
			t.Fatalf("%s: probe clean conn failed: %v", label, err)
		}
		if tid != "" || uid != "" || plat != "" {
			t.Fatalf("%s: leaked scope GUCs on recycled conn: tenant_id=%q user_id=%q platform=%q", label, tid, uid, plat)
		}
		conn, err := s.pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("%s: acquire probe conn: %v", label, err)
		}
		txStatus := conn.Conn().PgConn().TxStatus()
		conn.Release()
		if txStatus != 'I' {
			t.Fatalf("%s: recycled conn has open tx status %q, want 'I'", label, txStatus)
		}
	}

	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: user}, func(q *sqlc.Queries, tx pgx.Tx) error {
		ps, err := q.ListProjects(ctx, tenantA)
		if err != nil {
			return err
		}
		if len(ps) != 1 {
			t.Fatalf("expected 1 project in tenantA, got %d", len(ps))
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := sp.Exec(ctx, "SELECT 1/0"); err == nil {
			t.Fatal("expected division by zero in savepoint")
		}
		if err := sp.Rollback(ctx); err != nil {
			return err
		}
		var one int
		return tx.QueryRow(ctx, "SELECT 1").Scan(&one)
	}); err != nil {
		t.Fatalf("WithScopeTx with savepoint: %v", err)
	}
	assertCleanConn("after WithScopeTx savepoint")

	var (
		projsA []sqlc.Project
		projsB []sqlc.Project
	)
	if err := s.WithScopeReadBatch(ctx, Scope{TenantID: tenantA, UserID: user},
		func(q *sqlc.Queries) error {
			var err error
			projsA, err = q.ListProjects(ctx, tenantA)
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			projsB, err = q.ListProjects(ctx, tenantB)
			return err
		},
	); err != nil {
		t.Fatalf("WithScopeReadBatch multi-step: %v", err)
	}
	if len(projsA) != 1 || len(projsB) != 0 {
		t.Fatalf("WithScopeReadBatch RLS mismatch: tenantA=%d tenantB=%d", len(projsA), len(projsB))
	}
	assertCleanConn("after WithScopeReadBatch happy path")

	err = s.WithScopeReadBatch(ctx, Scope{TenantID: tenantA},
		func(q *sqlc.Queries) error {
			_, err := q.GetTenant(ctx, tenantB)
			return err
		},
		func(q *sqlc.Queries) error {
			_, err := q.ListProjects(ctx, tenantA)
			return err
		},
	)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("expected pgx.ErrNoRows from cross-tenant GetTenant, got %v", err)
	}
	assertCleanConn("after WithScopeReadBatch ErrNoRows")

	err = s.WithScopeReadBatch(ctx, Scope{Platform: true},
		func(q *sqlc.Queries) error {
			return q.UpsertSchemaInfo(ctx, sqlc.UpsertSchemaInfoParams{Key: "ro-viol", Value: "x"})
		},
	)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "25006" {
		t.Fatalf("expected SQLSTATE 25006 read_only_sql_transaction, got %v", err)
	}
	assertCleanConn("after WithScopeReadBatch read-only violation")

	err = s.WithScopeReadBatch(ctx, Scope{TenantID: tenantA, UserID: user},
		func(q *sqlc.Queries) error {
			_, err := q.GetTenant(ctx, tenantA)
			return err
		},
		func(q *sqlc.Queries) error {
			return q.UpsertSchemaInfo(ctx, sqlc.UpsertSchemaInfoParams{Key: "abort", Value: "y"})
		},
	)
	if err == nil {
		t.Fatal("expected error mid-batch")
	}
	assertCleanConn("after WithScopeReadBatch mid-batch error")

	for _, mode := range []string{"WithScope", "WithScopeReadBatch"} {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		var runErr error
		if mode == "WithScope" {
			runErr = s.WithScope(cctx, Scope{TenantID: tenantA, UserID: user, Platform: true}, func(q *sqlc.Queries) error {
				_, err := q.GetTenant(cctx, tenantA)
				return err
			})
		} else {
			runErr = s.WithScopeReadBatch(cctx, Scope{TenantID: tenantA, UserID: user, Platform: true}, func(q *sqlc.Queries) error {
				_, err := q.GetTenant(cctx, tenantA)
				return err
			})
		}
		if runErr == nil {
			t.Fatalf("%s with canceled ctx must fail", mode)
		}
		assertCleanConn("after canceled " + mode)
	}

	dctx, dcancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer dcancel()
	err = s.WithScopeTx(dctx, Scope{TenantID: tenantA, UserID: user, Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(dctx, "SELECT pg_sleep(1)")
		return err
	})
	if err == nil {
		t.Fatal("expected deadline error from pg_sleep")
	}
	assertCleanConn("after deadline exceeded in WithScopeTx")

	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA, UserID: user}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		los := tx.LargeObjects()
		oid, err := los.Create(ctx, 0)
		if err != nil {
			return err
		}
		return los.Unlink(ctx, oid)
	}); err != nil {
		t.Fatalf("WithScopeTx LargeObjects failed: %v", err)
	}
	assertCleanConn("after WithScopeTx LargeObjects")

	if err := s.WithScopeReadBatch(ctx, Scope{TenantID: tenantA, UserID: user}, nil); err == nil || !strings.Contains(err.Error(), "nil") {
		t.Fatalf("expected nil step error, got %v", err)
	}
	assertCleanConn("after WithScopeReadBatch nil step")

	skipCall := 0
	err = s.WithScopeReadBatch(ctx, Scope{TenantID: tenantA, UserID: user},
		func(q *sqlc.Queries) error {
			skipCall++
			if skipCall == 1 {
				_, err := q.GetTenant(ctx, tenantA)
				return err
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			_, err := q.ListProjects(ctx, tenantA)
			return err
		},
	)
	if err == nil || !strings.Contains(err.Error(), "consumed 0 queries on replay, want 1") {
		t.Fatalf("expected replay skip mismatch error, got %v", err)
	}
	assertCleanConn("after WithScopeReadBatch replay skip mismatch")

	extraCall := 0
	err = s.WithScopeReadBatch(ctx, Scope{TenantID: tenantA, UserID: user},
		func(q *sqlc.Queries) error {
			extraCall++
			if extraCall == 1 {
				return nil
			}
			_, err := q.GetTenant(ctx, tenantA)
			return err
		},
		func(q *sqlc.Queries) error {
			_, err := q.ListProjects(ctx, tenantA)
			return err
		},
	)
	if err == nil || !strings.Contains(err.Error(), "issued more queries on replay than captured (0)") {
		t.Fatalf("expected replay extra query mismatch error, got %v", err)
	}
	assertCleanConn("after WithScopeReadBatch replay extra query mismatch")
}

type tcpDelayProxy struct {
	ln     net.Listener
	target string
	rtt    time.Duration
	turns  atomic.Int64
}

func startTCPDelayProxy(t *testing.T, pgURL string, rtt time.Duration) (string, *tcpDelayProxy) {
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
	p := &tcpDelayProxy{ln: ln, target: target, rtt: rtt}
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

func (p *tcpDelayProxy) handle(cli net.Conn) {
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

func TestWithScopePipelineWireRTTMeasurement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rawURL := sharedPGPool.FreshMigratedDB(t)
	const simRTT = 1 * time.Millisecond
	proxiedURL, proxy := startTCPDelayProxy(t, rawURL, simRTT)

	s, err := Open(ctx, proxiedURL, 1, "opengent_app")
	if err != nil {
		t.Fatalf("open via delay proxy: %v", err)
	}
	t.Cleanup(s.Close)

	tenantA, _, user := seed(t, s)

	if err := s.WithScope(ctx, Scope{TenantID: tenantA, UserID: user, ReadOnly: true}, func(q *sqlc.Queries) error {
		_, err := q.GetTenant(ctx, tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithScopeReadBatch(ctx, Scope{TenantID: tenantA, UserID: user}, func(q *sqlc.Queries) error {
		_, err := q.GetTenant(ctx, tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	const iters = 25

	proxy.turns.Store(0)
	t0 := time.Now()
	for range iters {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, setScopeSQL, tenantA, user, ""); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if _, err := sqlc.New(tx).GetTenant(ctx, tenantA); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	legacyDur := time.Since(t0) / iters
	legacyRTTs := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	t1 := time.Now()
	for range iters {
		if err := s.WithScope(ctx, Scope{TenantID: tenantA, UserID: user, ReadOnly: true}, func(q *sqlc.Queries) error {
			_, err := q.GetTenant(ctx, tenantA)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	scopedDur := time.Since(t1) / iters
	scopedRTTs := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	t2 := time.Now()
	for range iters {
		if err := s.WithScopeReadBatch(ctx, Scope{TenantID: tenantA, UserID: user}, func(q *sqlc.Queries) error {
			_, err := q.GetTenant(ctx, tenantA)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	batchDur := time.Since(t2) / iters
	batchRTTs := float64(proxy.turns.Load()) / float64(iters)

	t.Logf("1ms-RTT single-read wire benchmark (avg over %d iters): legacy=%.2fms (%.1f RTTs) | WithScope=%.2fms (%.1f RTTs) | WithScopeReadBatch=%.2fms (%.1f RTTs) | speedup=%.2fx",
		iters,
		float64(legacyDur.Microseconds())/1000.0, legacyRTTs,
		float64(scopedDur.Microseconds())/1000.0, scopedRTTs,
		float64(batchDur.Microseconds())/1000.0, batchRTTs,
		float64(legacyDur)/float64(batchDur),
	)

	if scopedRTTs > 3.1 {
		t.Fatalf("expected pipelined WithScope <= 3 RTTs, got %.2f", scopedRTTs)
	}
	if batchRTTs > 1.1 {
		t.Fatalf("expected WithScopeReadBatch <= 1 RTT, got %.2f", batchRTTs)
	}
	if !strings.Contains(scopeBeginSQL(Scope{ReadOnly: true}), "read only") {
		t.Fatal("expected read only begin SQL")
	}
}
