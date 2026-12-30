package gateway

import (
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

func newBenchPreviewProxy(tb testing.TB, poolCount int) (*previewProxy, []previewRoute) {
	tb.Helper()
	cert := benchSelfSignedCert(tb, "preview-bench-client")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")
	p := NewPreviewProxy(PreviewOptions{
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		PreviewDomain: ".preview.example",
		Streams:       streams,
		ClientCert:    cert,
	}).(*previewProxy)

	routes := make([]previewRoute, poolCount)
	for i := range poolCount {
		instIdx := i / 16
		port := 3000 + (i % 16)
		routes[i] = previewRoute{
			Route: Route{
				InstanceID: fmt.Sprintf("ins_%026d", instIdx),
				NodeID:     fmt.Sprintf("nod_%d", instIdx),
				Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
			},
			port: port,
		}
		p.poolForWithGen(routes[i], "local:1", true)
	}
	return p, routes
}

func BenchmarkPreviewProxyMaybeSweepIdlePools(b *testing.B) {
	const totalPools = previewPoolMaxGlobal

	b.Run("N=1024/ZeroExpired", func(b *testing.B) {
		p, _ := newBenchPreviewProxy(b, totalPools)
		nowNano := time.Now().UnixNano()
		sweepReady := nowNano - int64(instancePoolSweepInterval) - int64(time.Second)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			p.lastSweepNano.Store(sweepReady)
			p.maybeSweepIdlePools(nowNano)
		}
	})

	b.Run("N=1024/TenExpired", func(b *testing.B) {
		const expiredCount = 10
		p, routes := newBenchPreviewProxy(b, totalPools)
		nowNano := time.Now().UnixNano()
		expiredNano := nowNano - int64(instancePoolIdleEvictAfter) - int64(time.Second)
		sweepReady := nowNano - int64(instancePoolSweepInterval) - int64(time.Second)

		repopulateExpired := func() {
			for i := range expiredCount {
				pool := p.poolForWithGen(routes[i], "local:1", true)
				p.poolMu.Lock()
				pool.lastUsedNano.Store(expiredNano)
				pool.accessedNano.Store(expiredNano)
				if pool.globalElem != nil {
					p.globalLRU.MoveToBack(pool.globalElem)
				}
				p.poolMu.Unlock()
			}
			p.lastSweepNano.Store(sweepReady)
		}
		repopulateExpired()

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			p.maybeSweepIdlePools(nowNano)
			b.StopTimer()
			if len(p.pools) != totalPools-expiredCount {
				b.Fatalf("remaining pools = %d, want %d", len(p.pools), totalPools-expiredCount)
			}
			repopulateExpired()
			b.StartTimer()
		}
	})

	b.Run("N=1024/AllExpired", func(b *testing.B) {
		p, routes := newBenchPreviewProxy(b, totalPools)
		nowNano := time.Now().UnixNano()
		expiredNano := nowNano - int64(instancePoolIdleEvictAfter) - int64(time.Second)
		sweepReady := nowNano - int64(instancePoolSweepInterval) - int64(time.Second)

		expireAll := func() {
			p.poolMu.Lock()
			for _, pool := range p.pools {
				pool.lastUsedNano.Store(expiredNano)
				pool.accessedNano.Store(expiredNano)
			}
			p.poolMu.Unlock()
			p.lastSweepNano.Store(sweepReady)
		}
		expireAll()

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			p.maybeSweepIdlePools(nowNano)
			b.StopTimer()
			if len(p.pools) != 0 {
				b.Fatalf("remaining pools = %d, want 0", len(p.pools))
			}
			for i := range routes {
				p.poolForWithGen(routes[i], "local:1", true)
			}
			expireAll()
			b.StartTimer()
		}
	})
}

func BenchmarkPreviewProxyPoolForWithGenParallel(b *testing.B) {
	for _, poolCount := range []int{1, 16, previewPoolMaxGlobal} {
		b.Run(fmt.Sprintf("Pools=%d/HotSteadyState", poolCount), func(b *testing.B) {
			p, routes := newBenchPreviewProxy(b, poolCount)
			p.lastSweepNano.Store(time.Now().Add(time.Hour).UnixNano())

			var workerSeq atomic.Int64
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				i := int((workerSeq.Add(1) - 1) % int64(poolCount))
				for pb.Next() {
					pool := p.poolForWithGen(routes[i], "local:1", true)
					if pool == nil {
						b.Fatal("nil pool")
					}
					i++
					if i == poolCount {
						i = 0
					}
				}
			})
		})
	}

	b.Run("Pools=16/PeriodicRefresh", func(b *testing.B) {
		const poolCount = 16
		p, routes := newBenchPreviewProxy(b, poolCount)
		p.lastSweepNano.Store(time.Now().Add(time.Hour).UnixNano())
		pools := make([]*previewTransportPool, poolCount)
		for i := range poolCount {
			pools[i] = p.poolForWithGen(routes[i], "local:1", true)
		}

		var workerSeq atomic.Int64
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			i := int((workerSeq.Add(1) - 1) % int64(poolCount))
			var step uint64
			for pb.Next() {
				step++
				if step&0x3f == 0 {
					pools[i].lastUsedNano.Store(time.Now().Add(-2 * instancePoolTouchInterval).UnixNano())
				}
				pool := p.poolForWithGen(routes[i], "local:1", true)
				if pool == nil {
					b.Fatal("nil pool")
				}
				i++
				if i == poolCount {
					i = 0
				}
			}
		})
	})

	b.Run("Pools=1024/WithIdleSweep", func(b *testing.B) {
		const poolCount = previewPoolMaxGlobal
		p, routes := newBenchPreviewProxy(b, poolCount)

		var workerSeq atomic.Int64
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			i := int((workerSeq.Add(1) - 1) % int64(poolCount))
			var step uint64
			for pb.Next() {
				step++
				if step&0xff == 0 {
					p.lastSweepNano.Store(time.Now().Add(-2 * instancePoolSweepInterval).UnixNano())
				}
				pool := p.poolForWithGen(routes[i], "local:1", true)
				if pool == nil {
					b.Fatal("nil pool")
				}
				i++
				if i == poolCount {
					i = 0
				}
			}
		})
	})
}
