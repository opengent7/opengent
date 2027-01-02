package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func assertInstancePoolInvariants(t *testing.T, p *instanceProxy) {
	t.Helper()
	p.poolMu.RLock()
	defer p.poolMu.RUnlock()

	if len(p.pools) != p.globalLRU.Len() {
		t.Fatalf("pools len (%d) != globalLRU len (%d)", len(p.pools), p.globalLRU.Len())
	}

	var prevNano int64
	first := true
	seenGlobal := make(map[*instanceTransportPool]struct{}, len(p.pools))
	for elem := p.globalLRU.Front(); elem != nil; elem = elem.Next() {
		pool := elem.Value.(*instanceTransportPool)
		if pool.globalElem != elem {
			t.Fatalf("globalElem backpointer mismatch for %+v", pool.key)
		}
		if p.pools[pool.key] != pool {
			t.Fatalf("globalLRU contains pool missing from p.pools: %+v", pool.key)
		}
		curNano := pool.lastUsedNano.Load()
		if !first && curNano > prevNano {
			t.Fatalf("globalLRU non-monotonic: cur=%d > prev=%d", curNano, prevNano)
		}
		prevNano = curNano
		first = false
		seenGlobal[pool] = struct{}{}
	}
	if len(seenGlobal) != len(p.pools) {
		t.Fatalf("seenGlobal (%d) != p.pools (%d)", len(seenGlobal), len(p.pools))
	}

	instTotal := 0
	for instID, instPools := range p.poolsByInst {
		if len(instPools) == 0 {
			t.Fatalf("empty instPools left in poolsByInst for %s", instID)
		}
		for key, pool := range instPools {
			if p.pools[key] != pool || pool.key.instanceID != instID {
				t.Fatalf("poolsByInst[%s] contains mismatched pool %+v", instID, pool.key)
			}
		}
		instTotal += len(instPools)
	}
	if instTotal != len(p.pools) {
		t.Fatalf("sum(poolsByInst) (%d) != len(p.pools) (%d)", instTotal, len(p.pools))
	}

	shardTotal := 0
	for idx := range p.shardPools {
		src := p.shardPools[idx]
		pub := p.readShards[idx].Load()
		if len(src) == 0 {
			if pub != nil {
				t.Fatalf("shard %d has empty backing slice but non-nil published snapshot", idx)
			}
			continue
		}
		if pub == nil || len(*pub) != len(src) {
			t.Fatalf("shard %d published len mismatch: src=%d pub=%v", idx, len(src), pub)
		}
		for i, entry := range src {
			if (*pub)[i] != entry {
				t.Fatalf("shard %d published entry %d mismatch", idx, i)
			}
			pool := entry.pool
			if p.pools[pool.key] != pool {
				t.Fatalf("shard %d contains pool missing from p.pools", idx)
			}
			if entry.hash != pool.key.readHash() {
				t.Fatalf("shard %d hash mismatch: got=%d want=%d", idx, entry.hash, pool.key.readHash())
			}
			if pool.key.readShardIndex() != uint64(idx) {
				t.Fatalf("pool placed in wrong shard %d, want %d", idx, pool.key.readShardIndex())
			}
		}
		shardTotal += len(src)
	}
	if shardTotal != len(p.pools) {
		t.Fatalf("sum(shardPools) (%d) != len(p.pools) (%d)", shardTotal, len(p.pools))
	}
}

func newTestInstancePoolProxy(t *testing.T, cert tls.Certificate, streams StreamOpener) *instanceProxy {
	t.Helper()
	return NewInstanceProxy(InstanceOptions{
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain:  ".env.example",
		Streams:    streams,
		ClientCert: cert,
	}).(*instanceProxy)
}

func TestInstanceProxyPoolLRUSubSecondAndStaleAccessSemantics(t *testing.T) {
	cert := benchSelfSignedCert(t, "inst-lru-subsec")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")

	t.Run("subsecond_hits_preserve_exact_recency_both_orders", func(t *testing.T) {
		for _, hitABFirst := range []bool{true, false} {
			p := newTestInstancePoolProxy(t, cert, streams)
			p.maxGlobal = 2
			mk := func(inst string) Route {
				return Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}}
			}
			rA, rB, rC := mk(ids.New(ids.Instance)), mk(ids.New(ids.Instance)), mk(ids.New(ids.Instance))
			poolA := p.poolForWithGen(rA, "local:1", true)
			time.Sleep(time.Millisecond)
			poolB := p.poolForWithGen(rB, "local:1", true)
			time.Sleep(time.Millisecond)

			if hitABFirst {
				if got := p.poolForWithGen(rA, "local:1", true); got != poolA {
					t.Fatal("expected hit on poolA")
				}
				time.Sleep(time.Millisecond)
				if got := p.poolForWithGen(rB, "local:1", true); got != poolB {
					t.Fatal("expected hit on poolB")
				}
			} else {
				if got := p.poolForWithGen(rB, "local:1", true); got != poolB {
					t.Fatal("expected hit on poolB")
				}
				time.Sleep(time.Millisecond)
				if got := p.poolForWithGen(rA, "local:1", true); got != poolA {
					t.Fatal("expected hit on poolA")
				}
			}

			poolC := p.poolForWithGen(rC, "local:1", true)
			assertInstancePoolInvariants(t, p)

			p.poolMu.RLock()
			hasA := p.pools[poolA.key] == poolA
			hasB := p.pools[poolB.key] == poolB
			hasC := p.pools[poolC.key] == poolC
			p.poolMu.RUnlock()

			if hitABFirst {
				if hasA || !hasB || !hasC || !poolA.invalidated.Load() {
					t.Fatalf("hitABFirst=true wrong victim: hasA=%v hasB=%v hasC=%v invA=%v", hasA, hasB, hasC, poolA.invalidated.Load())
				}
			} else {
				if !hasA || hasB || !hasC || !poolB.invalidated.Load() {
					t.Fatalf("hitABFirst=false wrong victim: hasA=%v hasB=%v hasC=%v invB=%v", hasA, hasB, hasC, poolB.invalidated.Load())
				}
			}
		}
	})

	t.Run("stale_accessed_timestamp_does_not_outrank_newer_pool", func(t *testing.T) {
		p := newTestInstancePoolProxy(t, cert, streams)
		p.maxGlobal = 2
		mk := func(inst string) Route {
			return Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}}
		}
		poolA := p.poolForWithGen(mk(ids.New(ids.Instance)), "local:1", true)
		poolB := p.poolForWithGen(mk(ids.New(ids.Instance)), "local:1", true)

		now := p.monotonicNowNano()
		p.poolMu.Lock()
		poolA.lastUsedNano.Store(now - int64(9*time.Minute))
		poolA.accessedNano.Store(now - int64(9*time.Minute) + int64(200*time.Millisecond))
		poolB.lastUsedNano.Store(now - int64(4*time.Minute))
		poolB.accessedNano.Store(now - int64(4*time.Minute))
		p.poolMu.Unlock()

		poolC := p.poolForWithGen(mk(ids.New(ids.Instance)), "local:1", true)
		assertInstancePoolInvariants(t, p)

		p.poolMu.RLock()
		hasA := p.pools[poolA.key] == poolA
		hasB := p.pools[poolB.key] == poolB
		hasC := p.pools[poolC.key] == poolC
		p.poolMu.RUnlock()
		if hasA || !hasB || !hasC || !poolA.invalidated.Load() {
			t.Fatalf("stale accessedNano wrongly spared poolA: hasA=%v hasB=%v hasC=%v invA=%v", hasA, hasB, hasC, poolA.invalidated.Load())
		}
	})

	t.Run("equal_timestamp_second_chance_terminates_and_keeps_invariants", func(t *testing.T) {
		p := newTestInstancePoolProxy(t, cert, streams)
		p.maxGlobal = 2
		mk := func(inst string) Route {
			return Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}}
		}
		poolA := p.poolForWithGen(mk(ids.New(ids.Instance)), "local:1", true)
		poolB := p.poolForWithGen(mk(ids.New(ids.Instance)), "local:1", true)

		now := p.monotonicNowNano()
		p.poolMu.Lock()
		poolA.lastUsedNano.Store(now)
		poolB.lastUsedNano.Store(now)
		poolA.accessedNano.Store(now)
		poolB.accessedNano.Store(now)
		p.lastLRUTouchNano = now
		p.poolMu.Unlock()

		poolC := p.poolForWithGen(mk(ids.New(ids.Instance)), "local:1", true)
		assertInstancePoolInvariants(t, p)

		p.poolMu.RLock()
		gotC := p.pools[poolC.key] == poolC
		count := len(p.pools)
		p.poolMu.RUnlock()
		if !gotC || count != 2 {
			t.Fatalf("unexpected pool state after equal-timestamp eviction: gotC=%v count=%d", gotC, count)
		}
	})

	t.Run("periodic_1s_refresh_promotes_to_front", func(t *testing.T) {
		p := newTestInstancePoolProxy(t, cert, streams)
		p.maxGlobal = 10
		rA := Route{InstanceID: ids.New(ids.Instance), NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}}
		rB := Route{InstanceID: ids.New(ids.Instance), NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}}

		poolA := p.poolForWithGen(rA, "local:1", true)
		poolB := p.poolForWithGen(rB, "local:1", true)

		old := p.monotonicNowNano() - int64(2*instancePoolTouchInterval)
		p.poolMu.Lock()
		poolA.lastUsedNano.Store(old)
		poolA.accessedNano.Store(old + int64(100*time.Millisecond))
		p.globalLRU.MoveToBack(poolA.globalElem)
		p.poolMu.Unlock()

		if got := p.poolForWithGen(rA, "local:1", true); got != poolA {
			t.Fatal("expected periodic refresh to reuse poolA")
		}
		assertInstancePoolInvariants(t, p)

		p.poolMu.RLock()
		front := p.globalLRU.Front().Value.(*instanceTransportPool)
		p.poolMu.RUnlock()
		if front != poolA || front == poolB {
			t.Fatal("expected poolA promoted to front of globalLRU")
		}
	})

	t.Run("zero_value_proxy_monotonic_clamp_prevents_backward_lru_inversion", func(t *testing.T) {
		p := &instanceProxy{
			o:         InstanceOptions{Streams: streams, ClientCert: cert},
			maxGlobal: 10,
		}
		future := time.Now().Add(time.Hour).UnixNano()
		p.poolMu.Lock()
		p.lastLRUTouchNano = future
		got := p.monotonicLRUTouchNanoLocked()
		p.poolMu.Unlock()
		if got < future {
			t.Fatalf("monotonicLRUTouchNanoLocked moved backwards: got=%d < future=%d", got, future)
		}
	})
}

func TestInstanceProxyPoolBoundedCapChurnAndMidLRUSweep(t *testing.T) {
	cert1 := benchSelfSignedCert(t, "inst-cap-1")
	cert2 := benchSelfSignedCert(t, "inst-cap-2")
	var activeCert atomic.Pointer[tls.Certificate]
	activeCert.Store(&cert1)

	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")
	p := NewInstanceProxy(InstanceOptions{
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain: ".env.example",
		Streams:   streams,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			c := *activeCert.Load()
			return &c, nil
		},
	}).(*instanceProxy)
	p.maxGlobal = 128

	for i := range 500 {
		r := Route{
			InstanceID: fmt.Sprintf("ins_churn_%020d", i),
			NodeID:     fmt.Sprintf("nod_%d", i),
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		}
		_ = p.poolForWithGen(r, "local:1", true)
	}
	assertInstancePoolInvariants(t, p)
	p.poolMu.RLock()
	count := len(p.pools)
	p.poolMu.RUnlock()
	if count != 128 {
		t.Fatalf("pool count under churn = %d, want 128", count)
	}

	targetRoute := Route{
		InstanceID: fmt.Sprintf("ins_churn_%020d", 450),
		NodeID:     "nod_450",
		Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
	}
	midPool := p.poolForWithGen(targetRoute, "local:1", true)
	activeCert.Store(&cert2)
	if p.verifyPoolGeneration(midPool, targetRoute) {
		t.Fatal("verifyPoolGeneration accepted rotated cert")
	}
	if !p.hasPendingInvalidated.Load() {
		t.Fatal("verifyPoolGeneration did not mark hasPendingInvalidated")
	}
	nowNano := p.monotonicNowNano()
	p.lastSweepNano.Store(nowNano - int64(instancePoolSweepInterval) - int64(time.Second))
	p.maybeSweepIdlePools(nowNano)
	assertInstancePoolInvariants(t, p)
	p.poolMu.RLock()
	_, stillPresent := p.pools[midPool.key]
	p.poolMu.RUnlock()
	if stillPresent {
		t.Fatal("mid-LRU invalidated pool survived idle sweep")
	}
}

func TestInstanceProxyFailedInitialDialEvictsZombiePool(t *testing.T) {
	serverCert := benchSelfSignedCert(t, "inst-zombie-srv")
	clientCert := benchSelfSignedCert(t, "inst-zombie-cli")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAnyClientCert,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	streams := &benchCountingStreams{addr: ln.Addr().String()}
	streams.gen.Store("local:1")
	p := NewInstanceProxy(InstanceOptions{
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain:  ".env.example",
		Streams:    streams,
		ClientCert: clientCert,
	}).(*instanceProxy)

	route := Route{
		InstanceID: ids.New(ids.Instance),
		NodeID:     "nod_1",
		Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
	}

	streams.dialFail.Store(true)
	req := httptest.NewRequest(http.MethodGet, "https://"+route.InstanceID+"/ping", nil)
	req = req.WithContext(context.WithValue(req.Context(), routeKey{}, route))
	if _, rerr := p.roundTrip(req); rerr == nil {
		t.Fatal("expected failed initial dial error")
	}
	assertInstancePoolInvariants(t, p)
	p.poolMu.RLock()
	zombiePools := len(p.pools)
	zombieByInst := len(p.poolsByInst)
	p.poolMu.RUnlock()
	if zombiePools != 0 || zombieByInst != 0 {
		t.Fatalf("failed initial dial left zombie pools=%d byInst=%d, want 0", zombiePools, zombieByInst)
	}

	streams.dialFail.Store(false)
	resp, rerr := p.roundTrip(req)
	if rerr != nil {
		t.Fatalf("healthy dial failed: %v", rerr)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	assertInstancePoolInvariants(t, p)

	pool := p.poolForWithGen(route, "local:1", true)
	if !pool.isEverDialed() {
		t.Fatal("expected isEverDialed=true after successful dial")
	}

	streams.dialFail.Store(true)
	ctx := context.WithValue(context.Background(), routeKey{}, route)
	if _, derr := p.dialWithPool(ctx, pool, "tcp", route.InstanceID); derr == nil {
		t.Fatal("expected subsequent dial error")
	}
	assertInstancePoolInvariants(t, p)
	if got := p.poolForWithGen(route, "local:1", true); got != pool || pool.invalidated.Load() {
		t.Fatal("subsequent transient dial failure evicted an already-dialed pool")
	}

	t.Run("recheck_failure_on_initial_dial_evicts_zombie", func(t *testing.T) {
		route2 := route
		route2.TunnelGeneration = "local:1"
		route2.hasTunnelGen = true
		authz := &benchCountingAuthorizer{
			route:     route2,
			reauthErr: errs.New(errs.CodeUnauthenticated, "revoked"),
		}
		okStreams := &benchCountingStreams{addr: ln.Addr().String()}
		okStreams.gen.Store("local:1")
		p2 := NewInstanceProxy(InstanceOptions{
			Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
			EnvDomain:  ".env.example",
			Authorizer: authz,
			Streams:    okStreams,
			ClientCert: clientCert,
		}).(*instanceProxy)
		req2 := httptest.NewRequest(http.MethodGet, "https://"+route2.InstanceID+"/ping", nil)
		req2 = req2.WithContext(context.WithValue(req2.Context(), routeKey{}, route2))
		_, derr := p2.roundTrip(req2)
		if derr == nil || !errors.Is(derr, authz.reauthErr) {
			t.Fatalf("expected reauth error, got %v", derr)
		}
		assertInstancePoolInvariants(t, p2)
		p2.poolMu.RLock()
		rem := len(p2.pools)
		p2.poolMu.RUnlock()
		if rem != 0 {
			t.Fatalf("recheck-failed initial dial left %d zombie pools, want 0", rem)
		}
	})

	t.Run("concurrent_initial_dial_failure_does_not_evict_healthy_sibling", func(t *testing.T) {
		type dialRoleKey struct{}
		dial2Entered := make(chan struct{})
		releaseDial2 := make(chan struct{})
		scripted := &scriptedDialStreams{
			gen: "local:1",
			openFn: func(ctx context.Context) (net.Conn, error) {
				if ctx.Value(dialRoleKey{}).(int) == 1 {
					<-dial2Entered
					return nil, errors.New("dial 1 transient failure")
				}
				close(dial2Entered)
				<-releaseDial2
				return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
			},
		}
		p3 := NewInstanceProxy(InstanceOptions{
			Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
			EnvDomain:  ".env.example",
			Streams:    scripted,
			ClientCert: clientCert,
		}).(*instanceProxy)

		r3 := Route{
			InstanceID: ids.New(ids.Instance),
			NodeID:     "nod_1",
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		}
		sharedPool := p3.poolForWithGen(r3, "local:1", true)
		baseCtx := context.WithValue(context.Background(), routeKey{}, r3)
		ctx1 := context.WithValue(baseCtx, dialRoleKey{}, 1)
		ctx2 := context.WithValue(baseCtx, dialRoleKey{}, 2)

		dial1Err := make(chan error, 1)
		dial2Err := make(chan error, 1)
		go func() {
			c, derr := p3.dialWithPool(ctx1, sharedPool, "tcp", r3.InstanceID)
			if c != nil {
				_ = c.Close()
			}
			dial1Err <- derr
		}()
		go func() {
			c, derr := p3.dialWithPool(ctx2, sharedPool, "tcp", r3.InstanceID)
			if c != nil {
				_ = c.Close()
			}
			dial2Err <- derr
		}()

		if derr := <-dial1Err; derr == nil {
			t.Fatal("expected dial 1 failure")
		}
		if sharedPool.invalidated.Load() {
			t.Fatal("dial 1 failure invalidated shared pool while dial 2 was still in flight")
		}
		p3.poolMu.RLock()
		stillCached := p3.pools[sharedPool.key] == sharedPool
		p3.poolMu.RUnlock()
		if !stillCached {
			t.Fatal("dial 1 failure evicted shared pool while dial 2 was still in flight")
		}

		close(releaseDial2)
		if derr := <-dial2Err; derr != nil {
			t.Fatalf("dial 2 failed after sibling dial 1 error: %v", derr)
		}
		if !sharedPool.isEverDialed() || sharedPool.invalidated.Load() {
			t.Fatalf("expected healthy cached pool after dial 2 succeeded: everDialed=%v invalidated=%v",
				sharedPool.isEverDialed(), sharedPool.invalidated.Load())
		}
		if got := p3.poolForWithGen(r3, "local:1", true); got != sharedPool {
			t.Fatal("expected sharedPool to remain cached and reusable")
		}
		assertInstancePoolInvariants(t, p3)
	})

	t.Run("concurrent_initial_dials_all_fail_evicts_zombie_after_last", func(t *testing.T) {
		type dialRoleKey struct{}
		dial1Entered := make(chan struct{})
		dial2Entered := make(chan struct{})
		releaseDial1 := make(chan struct{})
		releaseDial2 := make(chan struct{})
		scripted := &scriptedDialStreams{
			gen: "local:1",
			openFn: func(ctx context.Context) (net.Conn, error) {
				if ctx.Value(dialRoleKey{}).(int) == 1 {
					close(dial1Entered)
					<-releaseDial1
					return nil, errors.New("dial 1 failed")
				}
				close(dial2Entered)
				<-releaseDial2
				return nil, errors.New("dial 2 failed")
			},
		}
		p4 := NewInstanceProxy(InstanceOptions{
			Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
			EnvDomain:  ".env.example",
			Streams:    scripted,
			ClientCert: clientCert,
		}).(*instanceProxy)

		r4 := Route{
			InstanceID: ids.New(ids.Instance),
			NodeID:     "nod_1",
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		}
		sharedPool := p4.poolForWithGen(r4, "local:1", true)
		baseCtx := context.WithValue(context.Background(), routeKey{}, r4)
		ctx1 := context.WithValue(baseCtx, dialRoleKey{}, 1)
		ctx2 := context.WithValue(baseCtx, dialRoleKey{}, 2)

		dial1Err := make(chan error, 1)
		dial2Err := make(chan error, 1)
		go func() {
			_, derr := p4.dialWithPool(ctx1, sharedPool, "tcp", r4.InstanceID)
			dial1Err <- derr
		}()
		go func() {
			_, derr := p4.dialWithPool(ctx2, sharedPool, "tcp", r4.InstanceID)
			dial2Err <- derr
		}()

		<-dial1Entered
		<-dial2Entered
		close(releaseDial1)
		if derr := <-dial1Err; derr == nil {
			t.Fatal("expected dial 1 error")
		}
		if sharedPool.invalidated.Load() {
			t.Fatal("pool invalidated prematurely before dial 2 finished")
		}
		close(releaseDial2)
		if derr := <-dial2Err; derr == nil {
			t.Fatal("expected dial 2 error")
		}
		if !sharedPool.invalidated.Load() {
			t.Fatal("expected pool invalidated after last concurrent initial dial failed")
		}
		p4.poolMu.RLock()
		remPools := len(p4.pools)
		remByInst := len(p4.poolsByInst)
		p4.poolMu.RUnlock()
		if remPools != 0 || remByInst != 0 {
			t.Fatalf("expected 0 zombie pools after all concurrent initial dials failed, got pools=%d byInst=%d", remPools, remByInst)
		}
		assertInstancePoolInvariants(t, p4)
	})

	t.Run("concurrent_dial_failure_racing_third_dial_stress", func(t *testing.T) {
		for round := range 20 {
			allFail := round%2 == 0
			var seq atomic.Int32
			scripted := &scriptedDialStreams{
				gen: "local:1",
				openFn: func(ctx context.Context) (net.Conn, error) {
					n := seq.Add(1)
					if allFail || n == 1 {
						return nil, errors.New("flaky dial")
					}
					return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
				},
			}
			pr := NewInstanceProxy(InstanceOptions{
				Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
				EnvDomain:  ".env.example",
				Streams:    scripted,
				ClientCert: clientCert,
			}).(*instanceProxy)

			rr := Route{
				InstanceID: ids.New(ids.Instance),
				NodeID:     "nod_1",
				Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
			}
			ctx := context.WithValue(context.Background(), routeKey{}, rr)
			start := make(chan struct{})
			var wg sync.WaitGroup
			var successes atomic.Int32
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					pool := pr.poolForWithGen(rr, "local:1", true)
					c, derr := pr.dialWithPool(ctx, pool, "tcp", rr.InstanceID)
					if c != nil {
						_ = c.Close()
					}
					if derr == nil {
						successes.Add(1)
					}
				}()
			}
			close(start)
			wg.Wait()
			assertInstancePoolInvariants(t, pr)
			pr.poolMu.RLock()
			rem := len(pr.pools)
			pr.poolMu.RUnlock()
			if allFail {
				if rem != 0 {
					t.Fatalf("round %d (allFail): left %d zombie pools, want 0", round, rem)
				}
			} else if successes.Load() > 0 && rem != 1 {
				t.Fatalf("round %d (mixed): successes=%d but pools=%d, want 1", round, successes.Load(), rem)
			}
		}
	})
}

type scriptedDialStreams struct {
	gen    string
	openFn func(context.Context) (net.Conn, error)
}

func (s *scriptedDialStreams) StreamGeneration(string) string {
	return s.gen
}

func (s *scriptedDialStreams) OpenStream(ctx context.Context, _, _ string, _ uint32) (net.Conn, error) {
	return s.openFn(ctx)
}

func TestInstanceProxyConcurrentSweepAndChurnRace(t *testing.T) {
	cert := benchSelfSignedCert(t, "inst-concurrent-race")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")
	p := newTestInstancePoolProxy(t, cert, streams)
	p.maxGlobal = 256

	const routeCount = 400
	routes := make([]Route, routeCount)
	for i := range routeCount {
		routes[i] = Route{
			InstanceID: fmt.Sprintf("ins_race_%021d", i),
			NodeID:     fmt.Sprintf("nod_%d", i),
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		}
	}

	var wg sync.WaitGroup
	for w := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for step := range 200 {
				r := routes[(id*29+step)%routeCount]
				_ = p.poolForWithGen(r, "local:1", true)
				if step%25 == 0 {
					p.InvalidateInstance(r.InstanceID)
				}
				if step%17 == 0 {
					nowNano := p.monotonicNowNano()
					p.lastSweepNano.Store(nowNano - int64(instancePoolSweepInterval) - int64(time.Second))
					p.maybeSweepIdlePools(nowNano)
				}
			}
		}(w)
	}
	wg.Wait()
	assertInstancePoolInvariants(t, p)
}

func TestInstanceProxySweepDuringLiveTraffic10kPools(t *testing.T) {
	cert := benchSelfSignedCert(t, "inst-10k-sweep")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")
	p := newTestInstancePoolProxy(t, cert, streams)

	const n = 10000
	routes := make([]Route, n)
	for i := range n {
		routes[i] = Route{
			InstanceID: fmt.Sprintf("ins_live_%021d", i),
			NodeID:     fmt.Sprintf("nod_%d", i),
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		}
		p.poolForWithGen(routes[i], "local:1", true)
	}
	assertInstancePoolInvariants(t, p)

	stop := make(chan struct{})
	var sweepWG sync.WaitGroup
	sweepWG.Add(1)
	go func() {
		defer sweepWG.Done()
		for {
			select {
			case <-stop:
				return
			default:
				nowNano := p.monotonicNowNano()
				p.lastSweepNano.Store(nowNano - int64(instancePoolSweepInterval) - int64(time.Second))
				p.maybeSweepIdlePools(nowNano)
				runtime.Gosched()
			}
		}
	}()

	const workers = 32
	const iters = 500
	samples := make([][]time.Duration, workers)
	var wg sync.WaitGroup
	for w := range workers {
		samples[w] = make([]time.Duration, iters)
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range iters {
				r := routes[(id*131+j)%n]
				t0 := time.Now()
				if p.poolForWithGen(r, "local:1", true) == nil {
					t.Error("nil pool")
					return
				}
				samples[id][j] = time.Since(t0)
			}
		}(w)
	}
	wg.Wait()
	close(stop)
	sweepWG.Wait()

	all := make([]time.Duration, 0, workers*iters)
	for _, s := range samples {
		all = append(all, s...)
	}
	slices.Sort(all)
	p50 := all[len(all)*50/100]
	p99 := all[len(all)*99/100]
	t.Logf("instanceProxy 10k pools during sweep: p50=%v p99=%v max=%v", p50, p99, all[len(all)-1])
	assertInstancePoolInvariants(t, p)
}
