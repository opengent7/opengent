package gateway

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func assertPreviewPoolInvariants(t *testing.T, p *previewProxy) {
	t.Helper()
	p.poolMu.RLock()
	defer p.poolMu.RUnlock()

	if len(p.pools) != p.globalLRU.Len() {
		t.Fatalf("pools len (%d) != globalLRU len (%d)", len(p.pools), p.globalLRU.Len())
	}
	if len(p.pools) != len(p.poolsByInstPort) {
		t.Fatalf("pools len (%d) != poolsByInstPort len (%d)", len(p.pools), len(p.poolsByInstPort))
	}

	var prevNano int64
	first := true
	seenGlobal := make(map[*previewTransportPool]struct{}, len(p.pools))
	for elem := p.globalLRU.Front(); elem != nil; elem = elem.Next() {
		pool := elem.Value.(*previewTransportPool)
		if pool.globalElem != elem {
			t.Fatalf("globalElem backpointer mismatch for %+v", pool.key)
		}
		if p.pools[pool.key] != pool {
			t.Fatalf("globalLRU contains pool missing from p.pools: %+v", pool.key)
		}
		if p.poolsByInstPort[pool.key.instPortKey()] != pool {
			t.Fatalf("poolsByInstPort mismatch for %+v", pool.key)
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
	for instID, instSet := range p.poolsByInst {
		if len(instSet.pools) == 0 {
			t.Fatalf("empty instSet left in poolsByInst for %s", instID)
		}
		if len(instSet.pools) != instSet.lru.Len() {
			t.Fatalf("instSet %s pools (%d) != lru (%d)", instID, len(instSet.pools), instSet.lru.Len())
		}
		var instPrevNano int64
		instFirst := true
		for elem := instSet.lru.Front(); elem != nil; elem = elem.Next() {
			pool := elem.Value.(*previewTransportPool)
			if pool.instElem != elem {
				t.Fatalf("instElem backpointer mismatch for %+v", pool.key)
			}
			if instSet.pools[pool.key] != pool || p.pools[pool.key] != pool {
				t.Fatalf("instSet %s lru contains mismatched pool %+v", instID, pool.key)
			}
			curNano := pool.lastUsedNano.Load()
			if !instFirst && curNano > instPrevNano {
				t.Fatalf("instSet %s lru non-monotonic: cur=%d > prev=%d", instID, curNano, instPrevNano)
			}
			instPrevNano = curNano
			instFirst = false
		}
		instTotal += len(instSet.pools)
	}
	if instTotal != len(p.pools) {
		t.Fatalf("sum(instSet.pools) (%d) != len(p.pools) (%d)", instTotal, len(p.pools))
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
		for i, pool := range src {
			if (*pub)[i] != pool {
				t.Fatalf("shard %d published entry %d mismatch", idx, i)
			}
			if p.pools[pool.key] != pool {
				t.Fatalf("shard %d contains pool missing from p.pools", idx)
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

func newTestPreviewPoolProxy(t *testing.T, cert tls.Certificate, streams StreamOpener) *previewProxy {
	t.Helper()
	return NewPreviewProxy(PreviewOptions{
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain: ".preview.example",
		Streams:       streams,
		ClientCert:    cert,
	}).(*previewProxy)
}

func TestPreviewProxyLRUSubSecondAndStaleAccessSemantics(t *testing.T) {
	cert := benchSelfSignedCert(t, "preview-lru-subsec")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")

	t.Run("subsecond_hits_preserve_exact_recency_both_orders", func(t *testing.T) {
		for _, hitABFirst := range []bool{true, false} {
			p := newTestPreviewPoolProxy(t, cert, streams)
			p.maxPerInst = 2
			p.maxGlobal = 10
			inst := ids.New(ids.Instance)
			mk := func(port int) previewRoute {
				return previewRoute{
					Route: Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
					port:  port,
				}
			}

			poolA := p.poolForWithGen(mk(3001), "local:1", true)
			time.Sleep(time.Millisecond)
			poolB := p.poolForWithGen(mk(3002), "local:1", true)
			time.Sleep(time.Millisecond)

			if hitABFirst {
				if got := p.poolForWithGen(mk(3001), "local:1", true); got != poolA {
					t.Fatal("expected hit on poolA")
				}
				time.Sleep(time.Millisecond)
				if got := p.poolForWithGen(mk(3002), "local:1", true); got != poolB {
					t.Fatal("expected hit on poolB")
				}
			} else {
				if got := p.poolForWithGen(mk(3002), "local:1", true); got != poolB {
					t.Fatal("expected hit on poolB")
				}
				time.Sleep(time.Millisecond)
				if got := p.poolForWithGen(mk(3001), "local:1", true); got != poolA {
					t.Fatal("expected hit on poolA")
				}
			}

			poolC := p.poolForWithGen(mk(3003), "local:1", true)
			assertPreviewPoolInvariants(t, p)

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
		p := newTestPreviewPoolProxy(t, cert, streams)
		p.maxPerInst = 10
		p.maxGlobal = 2
		mk := func(inst string) previewRoute {
			return previewRoute{
				Route: Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
				port:  5173,
			}
		}

		instA, instB, instC := ids.New(ids.Instance), ids.New(ids.Instance), ids.New(ids.Instance)
		poolA := p.poolForWithGen(mk(instA), "local:1", true)
		poolB := p.poolForWithGen(mk(instB), "local:1", true)

		now := p.monotonicNowNano()
		p.poolMu.Lock()
		poolA.lastUsedNano.Store(now - int64(9*time.Minute))
		poolA.accessedNano.Store(now - int64(9*time.Minute) + int64(200*time.Millisecond))
		poolB.lastUsedNano.Store(now - int64(4*time.Minute))
		poolB.accessedNano.Store(now - int64(4*time.Minute))
		p.poolMu.Unlock()

		poolC := p.poolForWithGen(mk(instC), "local:1", true)
		assertPreviewPoolInvariants(t, p)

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
		p := newTestPreviewPoolProxy(t, cert, streams)
		p.maxPerInst = 2
		p.maxGlobal = 2
		inst := ids.New(ids.Instance)
		mk := func(port int) previewRoute {
			return previewRoute{
				Route: Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
				port:  port,
			}
		}

		poolA := p.poolForWithGen(mk(4001), "local:1", true)
		poolB := p.poolForWithGen(mk(4002), "local:1", true)
		now := p.monotonicNowNano()
		p.poolMu.Lock()
		poolA.lastUsedNano.Store(now)
		poolB.lastUsedNano.Store(now)
		poolA.accessedNano.Store(now)
		poolB.accessedNano.Store(now)
		p.lastLRUTouchNano = now
		p.poolMu.Unlock()

		poolC := p.poolForWithGen(mk(4003), "local:1", true)
		assertPreviewPoolInvariants(t, p)

		p.poolMu.RLock()
		gotC := p.pools[poolC.key] == poolC
		count := len(p.pools)
		p.poolMu.RUnlock()
		if !gotC || count != 2 {
			t.Fatalf("unexpected pool state after equal-timestamp eviction: gotC=%v count=%d", gotC, count)
		}
	})

	t.Run("repeated_subsecond_hits_preserve_latest_access_both_caps", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			perInst  bool
			aLastHit bool
		}{
			{name: "maxPerInst_A_B_A_evicts_B", perInst: true, aLastHit: true},
			{name: "maxPerInst_B_A_B_evicts_A", perInst: true, aLastHit: false},
			{name: "maxGlobal_A_B_A_evicts_B", perInst: false, aLastHit: true},
			{name: "maxGlobal_B_A_B_evicts_A", perInst: false, aLastHit: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p := newTestPreviewPoolProxy(t, cert, streams)
				if tc.perInst {
					p.maxPerInst = 2
					p.maxGlobal = 10
				} else {
					p.maxPerInst = 10
					p.maxGlobal = 2
				}
				inst := ids.New(ids.Instance)
				mk := func(idx int) previewRoute {
					if tc.perInst {
						return previewRoute{
							Route: Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
							port:  3200 + idx,
						}
					}
					return previewRoute{
						Route: Route{InstanceID: fmt.Sprintf("ins_%026d", idx), NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
						port:  5173,
					}
				}
				routeA, routeB, routeC := mk(1), mk(2), mk(3)
				poolA := p.poolForWithGen(routeA, "local:1", true)
				time.Sleep(time.Millisecond)
				poolB := p.poolForWithGen(routeB, "local:1", true)
				time.Sleep(time.Millisecond)

				if tc.aLastHit {
					_ = p.poolForWithGen(routeA, "local:1", true)
					time.Sleep(time.Millisecond)
					_ = p.poolForWithGen(routeB, "local:1", true)
					time.Sleep(time.Millisecond)
					_ = p.poolForWithGen(routeA, "local:1", true)
				} else {
					_ = p.poolForWithGen(routeB, "local:1", true)
					time.Sleep(time.Millisecond)
					_ = p.poolForWithGen(routeA, "local:1", true)
					time.Sleep(time.Millisecond)
					_ = p.poolForWithGen(routeB, "local:1", true)
				}
				time.Sleep(time.Millisecond)
				poolC := p.poolForWithGen(routeC, "local:1", true)
				assertPreviewPoolInvariants(t, p)

				p.poolMu.RLock()
				hasA := p.pools[poolA.key] == poolA
				hasB := p.pools[poolB.key] == poolB
				hasC := p.pools[poolC.key] == poolC
				p.poolMu.RUnlock()

				if tc.aLastHit {
					if !hasA || hasB || !hasC || !poolB.invalidated.Load() {
						t.Fatalf("A->B->A wrong victim: hasA=%v hasB=%v hasC=%v invB=%v", hasA, hasB, hasC, poolB.invalidated.Load())
					}
				} else {
					if hasA || !hasB || !hasC || !poolA.invalidated.Load() {
						t.Fatalf("B->A->B wrong victim: hasA=%v hasB=%v hasC=%v invA=%v", hasA, hasB, hasC, poolA.invalidated.Load())
					}
				}
			})
		}
	})

	t.Run("recordAccessedNano_monotonic_under_concurrent_updates", func(t *testing.T) {
		pool := &previewTransportPool{}
		pool.accessedNano.Store(100)
		const workers = 8
		const perWorker = 500
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for step := range perWorker {
					ts := int64(200 + step*workers + id)
					recordAccessedNano(pool, ts)
					recordAccessedNano(pool, ts-50)
					if got := pool.accessedNano.Load(); got < ts {
						t.Errorf("accessedNano regressed below %d: got %d", ts, got)
						return
					}
				}
			}(w)
		}
		wg.Wait()
		wantMax := int64(200 + (perWorker-1)*workers + (workers - 1))
		if got := pool.accessedNano.Load(); got != wantMax {
			t.Fatalf("final accessedNano = %d, want %d", got, wantMax)
		}
	})

	t.Run("periodic_1s_refresh_promotes_to_front_and_advances_accessed", func(t *testing.T) {
		p := newTestPreviewPoolProxy(t, cert, streams)
		p.maxPerInst = 10
		p.maxGlobal = 10
		inst := ids.New(ids.Instance)
		mk := func(port int) previewRoute {
			return previewRoute{
				Route: Route{InstanceID: inst, NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
				port:  port,
			}
		}

		poolA := p.poolForWithGen(mk(3101), "local:1", true)
		poolB := p.poolForWithGen(mk(3102), "local:1", true)

		old := p.monotonicNowNano() - int64(2*instancePoolTouchInterval)
		p.poolMu.Lock()
		poolA.lastUsedNano.Store(old)
		poolA.accessedNano.Store(old + int64(100*time.Millisecond))
		p.globalLRU.MoveToBack(poolA.globalElem)
		p.poolsByInst[inst].lru.MoveToBack(poolA.instElem)
		p.poolMu.Unlock()

		got := p.poolForWithGen(mk(3101), "local:1", true)
		if got != poolA {
			t.Fatal("expected periodic refresh to reuse poolA")
		}
		assertPreviewPoolInvariants(t, p)

		p.poolMu.RLock()
		frontGlobal := p.globalLRU.Front().Value.(*previewTransportPool)
		frontInst := p.poolsByInst[inst].lru.Front().Value.(*previewTransportPool)
		p.poolMu.RUnlock()
		if frontGlobal != poolA || frontInst != poolA {
			t.Fatalf("expected poolA at front of both LRUs, got global=%v inst=%v (poolB=%v)", frontGlobal == poolA, frontInst == poolA, frontGlobal == poolB)
		}
		if poolA.lastUsedNano.Load() <= old {
			t.Fatalf("expected lastUsedNano advanced after refresh: old=%d new=%d", old, poolA.lastUsedNano.Load())
		}
		if poolA.accessedNano.Load() < poolA.lastUsedNano.Load() {
			t.Fatalf("expected accessedNano monotonic >= lastUsedNano after refresh: acc=%d last=%d", poolA.accessedNano.Load(), poolA.lastUsedNano.Load())
		}
	})
}

func TestPreviewProxyMonotonicClockFallbackAndMidLRUSweep(t *testing.T) {
	cert := benchSelfSignedCert(t, "preview-sweep-test")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")

	t.Run("zero_value_proxy_monotonic_clamp_prevents_backward_lru_inversion", func(t *testing.T) {
		p := &previewProxy{
			o: PreviewOptions{
				Streams:    streams,
				ClientCert: cert,
			},
			maxPerInst: 10,
			maxGlobal:  10,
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

	t.Run("verifyPoolGeneration_mid_lru_invalidation_cleaned_by_sweep", func(t *testing.T) {
		cert1 := benchSelfSignedCert(t, "preview-mid-cert-1")
		cert2 := benchSelfSignedCert(t, "preview-mid-cert-2")
		var activeCert atomic.Pointer[tls.Certificate]
		activeCert.Store(&cert1)

		localStreams := &benchCountingStreams{addr: "127.0.0.1:1"}
		localStreams.gen.Store("local:1")
		p := NewPreviewProxy(PreviewOptions{
			Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
			PreviewDomain: ".preview.example",
			Streams:       localStreams,
			GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				c := *activeCert.Load()
				return &c, nil
			},
		}).(*previewProxy)

		routes := make([]previewRoute, 32)
		pools := make([]*previewTransportPool, 32)
		for i := range routes {
			routes[i] = previewRoute{
				Route: Route{
					InstanceID: fmt.Sprintf("ins_%026d", i),
					NodeID:     "nod_1",
					Run:        RunGeneration{RuntimeID: "rt_1"},
				},
				port: 5173,
			}
			pools[i] = p.poolForWithGen(routes[i], "local:1", true)
		}

		midIdx := 16
		activeCert.Store(&cert2)
		if p.verifyPoolGeneration(pools[midIdx], routes[midIdx]) {
			t.Fatal("expected verifyPoolGeneration to fail after cert rotation")
		}
		if !pools[midIdx].invalidated.Load() || !p.hasPendingInvalidated.Load() {
			t.Fatalf("expected mid pool invalidated and pending flag set: inv=%v pending=%v",
				pools[midIdx].invalidated.Load(), p.hasPendingInvalidated.Load())
		}

		now := p.monotonicNowNano()
		p.lastSweepNano.Store(now - int64(2*instancePoolSweepInterval))
		p.maybeSweepIdlePools(now)
		assertPreviewPoolInvariants(t, p)

		p.poolMu.RLock()
		_, stillPresent := p.pools[pools[midIdx].key]
		remaining := len(p.pools)
		p.poolMu.RUnlock()
		if stillPresent || remaining != 31 {
			t.Fatalf("mid-LRU invalidated pool not swept: stillPresent=%v remaining=%d want 31", stillPresent, remaining)
		}
		if p.hasPendingInvalidated.Load() {
			t.Fatal("expected hasPendingInvalidated cleared after full sweep")
		}

		midIdx2 := 8
		activeCert.Store(&cert1)
		if !p.verifyPoolGeneration(pools[midIdx2], routes[midIdx2]) {
			t.Fatal("expected verifyPoolGeneration to pass after restoring cert1 before tunnel gen bump")
		}
		localStreams.gen.Store("local:2")
		if p.verifyPoolGeneration(pools[midIdx2], routes[midIdx2]) {
			t.Fatal("expected verifyPoolGeneration to fail after tunnel generation bump")
		}
		if !pools[midIdx2].invalidated.Load() || !p.hasPendingInvalidated.Load() {
			t.Fatalf("expected tunnel-gen mid pool invalidated and pending flag set: inv=%v pending=%v",
				pools[midIdx2].invalidated.Load(), p.hasPendingInvalidated.Load())
		}
		now2 := p.monotonicNowNano()
		p.lastSweepNano.Store(now2 - int64(2*instancePoolSweepInterval))
		p.maybeSweepIdlePools(now2)
		assertPreviewPoolInvariants(t, p)

		p.poolMu.RLock()
		_, stillPresent2 := p.pools[pools[midIdx2].key]
		remaining2 := len(p.pools)
		p.poolMu.RUnlock()
		if stillPresent2 || remaining2 != 30 {
			t.Fatalf("tunnel-gen mid-LRU invalidated pool not swept: stillPresent=%v remaining=%d want 30", stillPresent2, remaining2)
		}
	})

	t.Run("tail_sweep_removes_exact_expired_subset_at_1024_pools", func(t *testing.T) {
		p := newTestPreviewPoolProxy(t, cert, streams)
		const total = previewPoolMaxGlobal
		const expiredCount = 10

		pools := make([]*previewTransportPool, total)
		for i := range total {
			r := previewRoute{
				Route: Route{
					InstanceID: fmt.Sprintf("ins_%026d", i/16),
					NodeID:     fmt.Sprintf("nod_%d", i/16),
					Run:        RunGeneration{RuntimeID: "rt_1"},
				},
				port: 3000 + (i % 16),
			}
			pools[i] = p.poolForWithGen(r, "local:1", true)
		}

		now := p.monotonicNowNano()
		expiredNano := now - int64(instancePoolIdleEvictAfter) - int64(time.Second)
		p.poolMu.Lock()
		for i := expiredCount - 1; i >= 0; i-- {
			ts := expiredNano - int64(expiredCount-i)
			pools[i].lastUsedNano.Store(ts)
			pools[i].accessedNano.Store(ts)
			p.globalLRU.MoveToBack(pools[i].globalElem)
			if instSet := p.poolsByInst[pools[i].key.instanceID]; instSet != nil {
				instSet.lru.MoveToBack(pools[i].instElem)
			}
		}
		p.poolMu.Unlock()
		assertPreviewPoolInvariants(t, p)

		p.lastSweepNano.Store(now - int64(2*instancePoolSweepInterval))
		p.maybeSweepIdlePools(now)
		assertPreviewPoolInvariants(t, p)

		p.poolMu.RLock()
		remaining := len(p.pools)
		p.poolMu.RUnlock()
		if remaining != total-expiredCount {
			t.Fatalf("remaining pools = %d, want %d", remaining, total-expiredCount)
		}
		for i := range expiredCount {
			if !pools[i].invalidated.Load() {
				t.Fatalf("expected tail pool %d invalidated", i)
			}
		}
		for i := expiredCount; i < total; i++ {
			if pools[i].invalidated.Load() {
				t.Fatalf("expected fresh pool %d retained", i)
			}
		}
	})
}

type lockCheckConn struct {
	net.Conn
	onClose func()
	once    sync.Once
}

func (c *lockCheckConn) Close() error {
	c.once.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
	})
	return c.Conn.Close()
}

type lockCheckStreams struct {
	addr    string
	gen     atomic.Value
	onClose func()
}

func (s *lockCheckStreams) StreamGeneration(string) string {
	v, _ := s.gen.Load().(string)
	return v
}

func (s *lockCheckStreams) OpenStream(ctx context.Context, _, _ string, _ uint32) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, err
	}
	return &lockCheckConn{Conn: conn, onClose: s.onClose}, nil
}

func TestPreviewProxySweepClosesIdleConnectionsOutsidePoolMu(t *testing.T) {
	serverCert := benchSelfSignedCert(t, "preview-close-server")
	clientCert := benchSelfSignedCert(t, "preview-close-client")

	backend := startPreviewResumptionBackend(t, serverCert)

	for _, mode := range []string{"tail_expiry", "pending_invalidated"} {
		t.Run(mode, func(t *testing.T) {
			var p *previewProxy
			var closedCount atomic.Int32
			var lockedDuringClose atomic.Bool

			streams := &lockCheckStreams{
				addr: backend.addr,
				onClose: func() {
					closedCount.Add(1)
					if !p.poolMu.TryLock() {
						lockedDuringClose.Store(true)
						return
					}
					p.poolMu.Unlock()
				},
			}
			streams.gen.Store("local:1")

			p = NewPreviewProxy(PreviewOptions{
				Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
				PreviewDomain: ".preview.example",
				Streams:       streams,
				ClientCert:    clientCert,
			}).(*previewProxy)

			instID := ids.New(ids.Instance)
			pr := previewRoute{
				Route: Route{
					InstanceID:       instID,
					NodeID:           "nod_1",
					Run:              RunGeneration{RuntimeID: "rt_1"},
					TunnelGeneration: "local:1",
					hasTunnelGen:     true,
				},
				port: 5173,
			}

			req, err := http.NewRequestWithContext(
				context.WithValue(context.Background(), previewRouteKey{}, pr),
				http.MethodGet,
				fmt.Sprintf("https://%s:%d/ping", instID, pr.port),
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := p.roundTrip(req)
			if err != nil {
				t.Fatalf("roundTrip failed: %v", err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()

			pool := p.poolForWithGen(pr, "local:1", true)
			now := p.monotonicNowNano()
			if mode == "tail_expiry" {
				expired := now - int64(instancePoolIdleEvictAfter) - int64(time.Second)
				p.poolMu.Lock()
				pool.lastUsedNano.Store(expired)
				pool.accessedNano.Store(expired)
				p.poolMu.Unlock()
			} else {
				streams.gen.Store("local:2")
				if p.verifyPoolGeneration(pool, pr) {
					t.Fatal("expected verifyPoolGeneration to mark pool invalidated")
				}
			}

			p.lastSweepNano.Store(now - int64(2*instancePoolSweepInterval))
			p.maybeSweepIdlePools(now)
			assertPreviewPoolInvariants(t, p)

			if closedCount.Load() == 0 {
				t.Fatal("expected CloseIdleConnections to close idle transport connection")
			}
			if lockedDuringClose.Load() {
				t.Fatal("CloseIdleConnections closed connection while p.poolMu was held")
			}
		})
	}
}

func TestPreviewProxyConcurrentPoolChurnRefreshSweepAndRotationRace(t *testing.T) {
	cert1 := benchSelfSignedCert(t, "preview-stress-cert-1")
	cert2 := benchSelfSignedCert(t, "preview-stress-cert-2")
	var activeCert atomic.Pointer[tls.Certificate]
	activeCert.Store(&cert1)

	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")

	p := NewPreviewProxy(PreviewOptions{
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain: ".preview.example",
		Streams:       streams,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			c := *activeCert.Load()
			return &c, nil
		},
	}).(*previewProxy)
	p.maxPerInst = 8
	p.maxGlobal = 32

	routes := make([]previewRoute, 64)
	for i := range routes {
		routes[i] = previewRoute{
			Route: Route{
				InstanceID: fmt.Sprintf("ins_%026d", i/16),
				NodeID:     fmt.Sprintf("nod_%d", i/16),
				Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
			},
			port: 3000 + (i % 16),
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			idx := id
			for ctx.Err() == nil {
				r := routes[idx%len(routes)]
				gen, _ := streams.gen.Load().(string)
				pool := p.poolForWithGen(r, gen, true)
				if pool == nil {
					t.Errorf("got nil pool")
					return
				}
				if idx%11 == 0 {
					_ = p.verifyPoolGeneration(pool, r)
				}
				if idx%17 == 0 {
					p.evictPool(pool)
				}
				idx += 3
			}
		}(g)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for step := 0; ctx.Err() == nil; step++ {
			switch step % 5 {
			case 0:
				streams.gen.Store(fmt.Sprintf("local:%d", step+2))
			case 1:
				if step%2 == 0 {
					activeCert.Store(&cert2)
				} else {
					activeCert.Store(&cert1)
				}
			case 2:
				p.InvalidateInstance(routes[step%len(routes)].InstanceID)
			case 3:
				now := p.monotonicNowNano()
				p.lastSweepNano.Store(now - int64(2*instancePoolSweepInterval))
				p.maybeSweepIdlePools(now)
			case 4:
				p.poolMu.Lock()
				if back := p.globalLRU.Back(); back != nil {
					target := back.Value.(*previewTransportPool)
					target.lastUsedNano.Store(p.monotonicNowNano() - int64(2*instancePoolTouchInterval))
					if instSet := p.poolsByInst[target.key.instanceID]; instSet != nil && target.instElem != nil {
						instSet.lru.MoveToBack(target.instElem)
					}
				}
				p.poolMu.Unlock()
			}
			time.Sleep(time.Millisecond)
		}
	}()

	wg.Wait()
	assertPreviewPoolInvariants(t, p)

	if p.globalLRU.Len() > p.maxGlobal {
		t.Fatalf("global cap exceeded: %d > %d", p.globalLRU.Len(), p.maxGlobal)
	}
	for instID, instSet := range p.poolsByInst {
		if len(instSet.pools) > p.maxPerInst {
			t.Fatalf("per-instance cap exceeded for %s: %d > %d", instID, len(instSet.pools), p.maxPerInst)
		}
	}
}

func TestPreviewProxyPoolLifecycleAndBoundaryMatrix(t *testing.T) {
	cert1 := benchSelfSignedCert(t, "preview-matrix-cert-1")
	cert2 := benchSelfSignedCert(t, "preview-matrix-cert-2")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")

	t.Run("shard_index_bounds_for_edge_keys", func(t *testing.T) {
		edgeKeys := []previewTransportGenKey{
			{},
			{instanceID: "", port: -1},
			{instanceID: "", port: 0},
			{instanceID: "ins_a", port: 1},
			{instanceID: "ins_a", port: 65535},
		}
		for _, k := range edgeKeys {
			idx := k.readShardIndex()
			if idx >= previewPoolReadShards {
				t.Fatalf("readShardIndex out of bounds for %+v: got %d", k, idx)
			}
		}
	})

	t.Run("genSig_and_instPort_and_idle_expiry_replace_in_read_shards", func(t *testing.T) {
		var activeCert atomic.Pointer[tls.Certificate]
		activeCert.Store(&cert1)
		p := NewPreviewProxy(PreviewOptions{
			Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
			PreviewDomain: ".preview.example",
			Streams:       streams,
			GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				c := *activeCert.Load()
				return &c, nil
			},
		}).(*previewProxy)

		inst := ids.New(ids.Instance)
		baseRoute := func(port int, policyGen int64, nodeID string) previewRoute {
			return previewRoute{
				Route: Route{
					InstanceID: inst,
					NodeID:     nodeID,
					Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: policyGen},
				},
				port: port,
			}
		}

		p1 := p.poolForWithGen(baseRoute(5173, 1, "nod_1"), "local:1", true)
		p2 := p.poolForWithGen(baseRoute(3000, 1, "nod_1"), "local:1", true)
		assertPreviewPoolInvariants(t, p)

		if hit := p.poolForWithGen(baseRoute(5173, 1, "nod_1"), "local:1", true); hit != p1 {
			t.Fatal("expected lock-free read-shard hit for p1")
		}

		pPeer := p.poolForWithGen(baseRoute(5173, 1, "nod_1"), "", true)
		if pPeer == p1 || !p1.invalidated.Load() || !p2.invalidated.Load() {
			t.Fatalf("genSig change (disableKeepAlives) must evict all old instance pools: same=%v inv1=%v inv2=%v",
				pPeer == p1, p1.invalidated.Load(), p2.invalidated.Load())
		}
		assertPreviewPoolInvariants(t, p)

		pNoProv := p.poolForWithGen(baseRoute(5173, 1, "nod_1"), "", false)
		if pNoProv == pPeer || !pPeer.invalidated.Load() {
			t.Fatalf("switching hasStreamGenProvider must replace old pool: same=%v invPeer=%v", pNoProv == pPeer, pPeer.invalidated.Load())
		}
		assertPreviewPoolInvariants(t, p)

		pRunBump := p.poolForWithGen(baseRoute(5173, 2, "nod_1"), "local:1", true)
		if pRunBump == pNoProv || !pNoProv.invalidated.Load() {
			t.Fatal("RunGeneration bump must replace old pool")
		}
		assertPreviewPoolInvariants(t, p)

		pNodeBump := p.poolForWithGen(baseRoute(5173, 2, "nod_2"), "local:1", true)
		if pNodeBump == pRunBump || !pRunBump.invalidated.Load() {
			t.Fatal("tunnelKey change must replace old pool")
		}
		assertPreviewPoolInvariants(t, p)

		activeCert.Store(&cert2)
		pCertRot := p.poolForWithGen(baseRoute(5173, 2, "nod_2"), "local:1", true)
		if pCertRot == pNodeBump || !pNodeBump.invalidated.Load() {
			t.Fatal("cert rotation must replace old pool")
		}
		assertPreviewPoolInvariants(t, p)

		now := p.monotonicNowNano()
		expired := now - int64(instancePoolIdleEvictAfter) - int64(time.Second)
		p.poolMu.Lock()
		pCertRot.lastUsedNano.Store(expired)
		pCertRot.accessedNano.Store(expired)
		p.poolMu.Unlock()
		pFresh := p.poolForWithGen(baseRoute(5173, 2, "nod_2"), "local:1", true)
		if pFresh == pCertRot || !pCertRot.invalidated.Load() {
			t.Fatal("idle-expired pool must be evicted and replaced on direct lookup")
		}
		assertPreviewPoolInvariants(t, p)

		p.evictPool(pCertRot)
		if hit := p.poolForWithGen(baseRoute(5173, 2, "nod_2"), "local:1", true); hit != pFresh {
			t.Fatal("stale evictPool must not corrupt fresh pool in read shards")
		}
		assertPreviewPoolInvariants(t, p)
	})

	t.Run("maybeSweepIdlePools_guard_boundaries", func(t *testing.T) {
		p := newTestPreviewPoolProxy(t, cert1, streams)
		p.lastSweepNano.Store(0)
		now := p.monotonicNowNano()
		p.maybeSweepIdlePools(now)
		if p.lastSweepNano.Load() != now {
			t.Fatalf("expected lastSweepNano initialized to %d, got %d", now, p.lastSweepNano.Load())
		}

		p.maybeSweepIdlePools(now + int64(instancePoolSweepInterval)/2)
		if p.lastSweepNano.Load() != now {
			t.Fatal("sweep must not advance before instancePoolSweepInterval")
		}

		later := now + int64(2*instancePoolSweepInterval)
		p.maybeSweepIdlePools(later)
		if p.lastSweepNano.Load() != later {
			t.Fatalf("empty-LRU sweep did not advance lastSweepNano: got %d want %d", p.lastSweepNano.Load(), later)
		}
		assertPreviewPoolInvariants(t, p)
	})

	t.Run("idle_expiry_respects_accessedNano_in_direct_lookup_tail_sweep_and_pending_scan", func(t *testing.T) {
		t.Run("direct_lookup_reuses_pool_with_fresh_accessedNano", func(t *testing.T) {
			p := newTestPreviewPoolProxy(t, cert1, streams)
			r := previewRoute{
				Route: Route{InstanceID: ids.New(ids.Instance), NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
				port:  5173,
			}
			pool := p.poolForWithGen(r, "local:1", true)
			now := p.monotonicNowNano()
			p.poolMu.Lock()
			pool.lastUsedNano.Store(now - int64(instancePoolIdleEvictAfter) - int64(500*time.Millisecond))
			pool.accessedNano.Store(now - int64(instancePoolIdleEvictAfter) + int64(400*time.Millisecond))
			p.poolMu.Unlock()

			got := p.poolForWithGen(r, "local:1", true)
			if got != pool || pool.invalidated.Load() {
				t.Fatalf("direct lookup prematurely evicted pool with fresh accessedNano: same=%v inv=%v", got == pool, pool.invalidated.Load())
			}
			assertPreviewPoolInvariants(t, p)
		})

		t.Run("tail_sweep_promotes_fresh_accessed_tail_and_evicts_expired_pool_behind_it", func(t *testing.T) {
			p := newTestPreviewPoolProxy(t, cert1, streams)
			mk := func(idx int) previewRoute {
				return previewRoute{
					Route: Route{InstanceID: fmt.Sprintf("ins_%026d", idx), NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
					port:  5173,
				}
			}
			subSecFresh := p.poolForWithGen(mk(1), "local:1", true)
			genExpired := p.poolForWithGen(mk(2), "local:1", true)
			fresh := p.poolForWithGen(mk(3), "local:1", true)

			now := p.monotonicNowNano()
			base := now - int64(instancePoolIdleEvictAfter) - int64(500*time.Millisecond)
			p.poolMu.Lock()
			subSecFresh.lastUsedNano.Store(base)
			subSecFresh.accessedNano.Store(base + int64(900*time.Millisecond))
			genExpired.lastUsedNano.Store(base + int64(200*time.Millisecond))
			genExpired.accessedNano.Store(base + int64(200*time.Millisecond))
			fresh.lastUsedNano.Store(now - int64(time.Minute))
			fresh.accessedNano.Store(now - int64(time.Minute))
			p.globalLRU.MoveToFront(subSecFresh.globalElem)
			p.globalLRU.MoveToFront(genExpired.globalElem)
			p.globalLRU.MoveToFront(fresh.globalElem)
			p.poolMu.Unlock()
			assertPreviewPoolInvariants(t, p)

			p.lastSweepNano.Store(now - int64(2*instancePoolSweepInterval))
			p.maybeSweepIdlePools(now)
			assertPreviewPoolInvariants(t, p)

			p.poolMu.RLock()
			hasSubSec := p.pools[subSecFresh.key] == subSecFresh
			hasExpired := p.pools[genExpired.key] == genExpired
			hasFresh := p.pools[fresh.key] == fresh
			p.poolMu.RUnlock()
			if !hasSubSec || subSecFresh.invalidated.Load() {
				t.Fatalf("tail sweep wrongly evicted subSecFresh: has=%v inv=%v", hasSubSec, subSecFresh.invalidated.Load())
			}
			if hasExpired || !genExpired.invalidated.Load() {
				t.Fatalf("tail sweep missed genExpired masked behind subSecFresh: has=%v inv=%v", hasExpired, genExpired.invalidated.Load())
			}
			if !hasFresh || fresh.invalidated.Load() {
				t.Fatalf("tail sweep wrongly evicted fresh: has=%v inv=%v", hasFresh, fresh.invalidated.Load())
			}
			if subSecFresh.lastUsedNano.Load() != base+int64(900*time.Millisecond) {
				t.Fatalf("expected subSecFresh promoted to accessedNano %d, got %d", base+int64(900*time.Millisecond), subSecFresh.lastUsedNano.Load())
			}
		})

		t.Run("pending_invalidated_full_scan_respects_accessedNano", func(t *testing.T) {
			localStreams := &benchCountingStreams{addr: "127.0.0.1:1"}
			localStreams.gen.Store("local:1")
			p := newTestPreviewPoolProxy(t, cert1, localStreams)
			mk := func(idx int) previewRoute {
				return previewRoute{
					Route: Route{InstanceID: fmt.Sprintf("ins_%026d", idx), NodeID: "nod_1", Run: RunGeneration{RuntimeID: "rt_1"}},
					port:  5173,
				}
			}
			subSecFresh := p.poolForWithGen(mk(1), "local:1", true)
			genExpired := p.poolForWithGen(mk(2), "local:1", true)
			midInvRoute := mk(3)
			midInv := p.poolForWithGen(midInvRoute, "local:1", true)
			fresh := p.poolForWithGen(mk(4), "local:1", true)

			now := p.monotonicNowNano()
			base := now - int64(instancePoolIdleEvictAfter) - int64(500*time.Millisecond)
			p.poolMu.Lock()
			subSecFresh.lastUsedNano.Store(base)
			subSecFresh.accessedNano.Store(base + int64(900*time.Millisecond))
			genExpired.lastUsedNano.Store(base + int64(100*time.Millisecond))
			genExpired.accessedNano.Store(base + int64(100*time.Millisecond))
			midInv.lastUsedNano.Store(now - int64(2*time.Minute))
			midInv.accessedNano.Store(now - int64(2*time.Minute))
			fresh.lastUsedNano.Store(now - int64(time.Minute))
			fresh.accessedNano.Store(now - int64(time.Minute))
			p.globalLRU.MoveToFront(subSecFresh.globalElem)
			p.globalLRU.MoveToFront(genExpired.globalElem)
			p.globalLRU.MoveToFront(midInv.globalElem)
			p.globalLRU.MoveToFront(fresh.globalElem)
			p.poolMu.Unlock()
			assertPreviewPoolInvariants(t, p)

			localStreams.gen.Store("local:2")
			if p.verifyPoolGeneration(midInv, midInvRoute) {
				t.Fatal("expected midInv invalidated on tunnel gen bump")
			}

			p.lastSweepNano.Store(now - int64(2*instancePoolSweepInterval))
			p.maybeSweepIdlePools(now)
			assertPreviewPoolInvariants(t, p)

			p.poolMu.RLock()
			hasSubSec := p.pools[subSecFresh.key] == subSecFresh
			hasExpired := p.pools[genExpired.key] == genExpired
			hasMidInv := p.pools[midInv.key] == midInv
			hasFresh := p.pools[fresh.key] == fresh
			p.poolMu.RUnlock()
			if !hasSubSec || subSecFresh.invalidated.Load() {
				t.Fatalf("pending full scan wrongly evicted subSecFresh: has=%v inv=%v", hasSubSec, subSecFresh.invalidated.Load())
			}
			if hasExpired || !genExpired.invalidated.Load() {
				t.Fatalf("pending full scan missed genExpired: has=%v inv=%v", hasExpired, genExpired.invalidated.Load())
			}
			if hasMidInv || !midInv.invalidated.Load() {
				t.Fatalf("pending full scan missed midInv: has=%v inv=%v", hasMidInv, midInv.invalidated.Load())
			}
			if !hasFresh || fresh.invalidated.Load() {
				t.Fatalf("pending full scan wrongly evicted fresh: has=%v inv=%v", hasFresh, fresh.invalidated.Load())
			}
		})
	})
}

func TestPreviewProxyBatchPromotionFastPathAndRebuildBounds(t *testing.T) {
	cert := benchSelfSignedCert(t, "preview-batch-rebuild")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")

	build1024 := func(t *testing.T) (*previewProxy, []*previewTransportPool, []previewRoute) {
		t.Helper()
		p := newTestPreviewPoolProxy(t, cert, streams)
		const total = previewPoolMaxGlobal
		routes := make([]previewRoute, total)
		pools := make([]*previewTransportPool, total)
		for i := range total {
			routes[i] = previewRoute{
				Route: Route{
					InstanceID: fmt.Sprintf("ins_%026d", i/16),
					NodeID:     fmt.Sprintf("nod_%d", i/16),
					Run:        RunGeneration{RuntimeID: "rt_1"},
				},
				port: 3000 + (i % 16),
			}
			pools[i] = p.poolForWithGen(routes[i], "local:1", true)
		}
		return p, pools, routes
	}

	t.Run("sequential_1024_subsecond_hits_use_front_fast_path_and_evict_exact_oldest", func(t *testing.T) {
		p, pools, _ := build1024(t)
		now := p.monotonicNowNano()
		base := now - int64(500*time.Millisecond)
		p.poolMu.Lock()
		p.globalLRU.Init()
		for _, instSet := range p.poolsByInst {
			instSet.lru.Init()
		}
		for i := len(pools) - 1; i >= 0; i-- {
			ts := base + int64(i)*1000
			pools[i].lastUsedNano.Store(ts)
			pools[i].accessedNano.Store(base + int64(200*time.Millisecond) + int64(i)*1000)
			pools[i].globalElem = p.globalLRU.PushBack(pools[i])
			pools[i].instElem = p.poolsByInst[pools[i].key.instanceID].lru.PushBack(pools[i])
		}
		p.lastLRUTouchNano = base + int64(len(pools))*1000
		if steps := moveElemByTimestamp(&p.globalLRU, pools[0].globalElem, base+int64(200*time.Millisecond)); steps != 0 {
			p.poolMu.Unlock()
			t.Fatalf("expected Front() fast path to take 0 steps, got %d", steps)
		}
		p.globalLRU.MoveToBack(pools[0].globalElem)
		pools[0].lastUsedNano.Store(base)
		survivorOldElem := pools[len(pools)-1].globalElem
		p.poolMu.Unlock()
		assertPreviewPoolInvariants(t, p)

		incoming := previewRoute{
			Route: Route{InstanceID: ids.New(ids.Instance), NodeID: "nod_new", Run: RunGeneration{RuntimeID: "rt_1"}},
			port:  5173,
		}
		newPool := p.poolForWithGen(incoming, "local:1", true)
		assertPreviewPoolInvariants(t, p)

		p.poolMu.RLock()
		survivorCurElem := pools[len(pools)-1].globalElem
		p.poolMu.RUnlock()
		if survivorCurElem != survivorOldElem {
			t.Fatal("sequential Front() fast path unexpectedly triggered full LRU rebuild")
		}

		if !pools[0].invalidated.Load() {
			t.Fatal("expected pool[0] (oldest sub-second access) to be evicted")
		}
		for i := 1; i < len(pools); i++ {
			if pools[i].invalidated.Load() {
				t.Fatalf("unexpected eviction of newer pool[%d]", i)
			}
		}
		if newPool.invalidated.Load() {
			t.Fatal("incoming pool unexpectedly invalidated")
		}
	})

	t.Run("adversarial_out_of_order_1024_subsecond_hits_trigger_rebuild_and_evict_exact_oldest", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			pattern func(i, n int) int
		}{
			{
				name:    "reversed_access_order",
				pattern: func(i, n int) int { return n - 1 - i },
			},
			{
				name: "interleaved_access_order",
				pattern: func(i, n int) int {
					if i%2 == 0 {
						return (n - 1) - i/2
					}
					return i / 2
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p, pools, _ := build1024(t)
				now := p.monotonicNowNano()
				base := now - int64(500*time.Millisecond)
				oldestIdx := 0
				oldestRank := len(pools) + 1

				p.poolMu.Lock()
				p.globalLRU.Init()
				for _, instSet := range p.poolsByInst {
					instSet.lru.Init()
				}
				for i := len(pools) - 1; i >= 0; i-- {
					ts := base + int64(i)*1000
					rank := tc.pattern(i, len(pools))
					if rank < oldestRank {
						oldestRank = rank
						oldestIdx = i
					}
					pools[i].lastUsedNano.Store(ts)
					pools[i].accessedNano.Store(base + int64(200*time.Millisecond) + int64(rank)*1000)
					pools[i].globalElem = p.globalLRU.PushBack(pools[i])
					pools[i].instElem = p.poolsByInst[pools[i].key.instanceID].lru.PushBack(pools[i])
				}
				p.lastLRUTouchNano = base + int64(len(pools))*1000
				survivorIdx := 0
				if oldestIdx == 0 {
					survivorIdx = 1
				}
				survivorOldElem := pools[survivorIdx].globalElem
				p.poolMu.Unlock()
				assertPreviewPoolInvariants(t, p)

				incoming := previewRoute{
					Route: Route{InstanceID: ids.New(ids.Instance), NodeID: "nod_new", Run: RunGeneration{RuntimeID: "rt_1"}},
					port:  5173,
				}
				_ = p.poolForWithGen(incoming, "local:1", true)
				assertPreviewPoolInvariants(t, p)

				p.poolMu.RLock()
				survivorCurElem := pools[survivorIdx].globalElem
				p.poolMu.RUnlock()
				if survivorCurElem == survivorOldElem {
					t.Fatalf("expected walk-budget rebuild to replace globalElem for surviving pool[%d]", survivorIdx)
				}

				if !pools[oldestIdx].invalidated.Load() {
					t.Fatalf("expected pool[%d] (min rank %d) to be evicted", oldestIdx, oldestRank)
				}
				for i := range pools {
					if i == oldestIdx {
						continue
					}
					if pools[i].invalidated.Load() {
						t.Fatalf("unexpected eviction of pool[%d] (oldest was %d)", i, oldestIdx)
					}
				}
			})
		}
	})

	t.Run("adversarial_out_of_order_per_instance_64_cap_rebuild_preserves_both_lrus", func(t *testing.T) {
		p := newTestPreviewPoolProxy(t, cert, streams)
		instHot := ids.New(ids.Instance)
		instPools := make([]*previewTransportPool, previewPoolMaxPerInstance)
		for portIdx := range previewPoolMaxPerInstance {
			r := previewRoute{
				Route: Route{InstanceID: instHot, NodeID: "nod_hot", Run: RunGeneration{RuntimeID: "rt_1"}},
				port:  3000 + portIdx,
			}
			instPools[portIdx] = p.poolForWithGen(r, "local:1", true)
		}
		for other := range 512 {
			r := previewRoute{
				Route: Route{InstanceID: fmt.Sprintf("ins_%026d", other), NodeID: "nod_bg", Run: RunGeneration{RuntimeID: "rt_1"}},
				port:  5173,
			}
			_ = p.poolForWithGen(r, "local:1", true)
		}

		now := p.monotonicNowNano()
		base := now - int64(500*time.Millisecond)
		bgPools := make([]*previewTransportPool, 0, 512)
		p.poolMu.Lock()
		for _, pool := range p.pools {
			if pool.key.instanceID != instHot {
				bgPools = append(bgPools, pool)
			}
		}
		p.globalLRU.Init()
		for _, instSet := range p.poolsByInst {
			instSet.lru.Init()
		}
		bgTS := base + int64(len(instPools))*1000
		for _, pool := range bgPools {
			pool.lastUsedNano.Store(bgTS)
			pool.accessedNano.Store(bgTS)
			pool.globalElem = p.globalLRU.PushBack(pool)
			pool.instElem = p.poolsByInst[pool.key.instanceID].lru.PushBack(pool)
		}
		for i := len(instPools) - 1; i >= 0; i-- {
			ts := base + int64(i)*1000
			acc := base + int64(200*time.Millisecond) + int64(len(instPools)-1-i)*1000
			instPools[i].lastUsedNano.Store(ts)
			instPools[i].accessedNano.Store(acc)
			instPools[i].globalElem = p.globalLRU.PushBack(instPools[i])
			instPools[i].instElem = p.poolsByInst[instHot].lru.PushBack(instPools[i])
		}
		p.lastLRUTouchNano = bgTS
		p.poolMu.Unlock()
		assertPreviewPoolInvariants(t, p)

		incoming := previewRoute{
			Route: Route{InstanceID: instHot, NodeID: "nod_hot", Run: RunGeneration{RuntimeID: "rt_1"}},
			port:  3000 + previewPoolMaxPerInstance,
		}
		_ = p.poolForWithGen(incoming, "local:1", true)
		assertPreviewPoolInvariants(t, p)

		oldest := instPools[len(instPools)-1]
		if !oldest.invalidated.Load() {
			t.Fatal("expected per-instance oldest reversed pool to be evicted")
		}
		for i := 0; i < len(instPools)-1; i++ {
			if instPools[i].invalidated.Load() {
				t.Fatalf("unexpected per-instance eviction of pool[%d]", i)
			}
		}
	})

	t.Run("adversarial_out_of_order_1024_tail_sweep_zero_and_partial_expired", func(t *testing.T) {
		for _, expiredCount := range []int{0, 10} {
			t.Run(fmt.Sprintf("expired=%d", expiredCount), func(t *testing.T) {
				p, pools, _ := build1024(t)
				now := p.monotonicNowNano()
				expiredBase := now - int64(instancePoolIdleEvictAfter) - int64(500*time.Millisecond)
				freshBase := now - int64(instancePoolIdleEvictAfter) + int64(100*time.Millisecond)

				p.poolMu.Lock()
				p.globalLRU.Init()
				for _, instSet := range p.poolsByInst {
					instSet.lru.Init()
				}
				for i := len(pools) - 1; i >= 0; i-- {
					ts := expiredBase + int64(i)*1000
					pools[i].lastUsedNano.Store(ts)
					if i < expiredCount {
						pools[i].accessedNano.Store(ts)
					} else {
						pools[i].accessedNano.Store(freshBase + int64(len(pools)-1-i)*1000)
					}
					pools[i].globalElem = p.globalLRU.PushBack(pools[i])
					pools[i].instElem = p.poolsByInst[pools[i].key.instanceID].lru.PushBack(pools[i])
				}
				p.lastLRUTouchNano = expiredBase + int64(len(pools))*1000
				p.poolMu.Unlock()
				assertPreviewPoolInvariants(t, p)

				p.lastSweepNano.Store(now - int64(2*instancePoolSweepInterval))
				p.maybeSweepIdlePools(now)
				assertPreviewPoolInvariants(t, p)

				p.poolMu.RLock()
				remaining := len(p.pools)
				p.poolMu.RUnlock()
				if remaining != len(pools)-expiredCount {
					t.Fatalf("remaining = %d, want %d", remaining, len(pools)-expiredCount)
				}
				for i := range expiredCount {
					if !pools[i].invalidated.Load() {
						t.Fatalf("expected expired pool[%d] evicted", i)
					}
				}
				for i := expiredCount; i < len(pools); i++ {
					if pools[i].invalidated.Load() {
						t.Fatalf("expected fresh-accessed pool[%d] retained", i)
					}
				}
			})
		}
	})

	t.Run("adversarial_out_of_order_1024_pending_invalidated_full_scan_rebuilds", func(t *testing.T) {
		localStreams := &benchCountingStreams{addr: "127.0.0.1:1"}
		localStreams.gen.Store("local:1")
		p := newTestPreviewPoolProxy(t, cert, localStreams)
		const total = previewPoolMaxGlobal
		routes := make([]previewRoute, total)
		pools := make([]*previewTransportPool, total)
		for i := range total {
			routes[i] = previewRoute{
				Route: Route{
					InstanceID: fmt.Sprintf("ins_%026d", i/16),
					NodeID:     fmt.Sprintf("nod_%d", i/16),
					Run:        RunGeneration{RuntimeID: "rt_1"},
				},
				port: 3000 + (i % 16),
			}
			pools[i] = p.poolForWithGen(routes[i], "local:1", true)
		}

		now := p.monotonicNowNano()
		expiredBase := now - int64(instancePoolIdleEvictAfter) - int64(500*time.Millisecond)
		freshBase := now - int64(instancePoolIdleEvictAfter) + int64(100*time.Millisecond)
		p.poolMu.Lock()
		p.globalLRU.Init()
		for _, instSet := range p.poolsByInst {
			instSet.lru.Init()
		}
		for i := len(pools) - 1; i >= 0; i-- {
			ts := expiredBase + int64(i)*1000
			pools[i].lastUsedNano.Store(ts)
			pools[i].accessedNano.Store(freshBase + int64(len(pools)-1-i)*1000)
			pools[i].globalElem = p.globalLRU.PushBack(pools[i])
			pools[i].instElem = p.poolsByInst[pools[i].key.instanceID].lru.PushBack(pools[i])
		}
		p.lastLRUTouchNano = expiredBase + int64(len(pools))*1000
		p.poolMu.Unlock()
		assertPreviewPoolInvariants(t, p)

		midIdx := 512
		localStreams.gen.Store("local:2")
		if p.verifyPoolGeneration(pools[midIdx], routes[midIdx]) {
			t.Fatal("expected mid pool invalidated")
		}

		p.lastSweepNano.Store(now - int64(2*instancePoolSweepInterval))
		p.maybeSweepIdlePools(now)
		assertPreviewPoolInvariants(t, p)

		p.poolMu.RLock()
		remaining := len(p.pools)
		p.poolMu.RUnlock()
		if remaining != total-1 || !pools[midIdx].invalidated.Load() {
			t.Fatalf("unexpected pending-scan state: remaining=%d want=%d midInv=%v", remaining, total-1, pools[midIdx].invalidated.Load())
		}
	})
}
