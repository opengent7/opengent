package gateway

import (
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

func newBenchInstanceProxy(tb testing.TB, poolCount int) (*instanceProxy, []Route) {
	tb.Helper()
	cert := benchSelfSignedCert(tb, "instance-bench-client")
	streams := &benchCountingStreams{addr: "127.0.0.1:1"}
	streams.gen.Store("local:1")
	p := NewInstanceProxy(InstanceOptions{
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnvDomain:  ".env.example",
		Streams:    streams,
		ClientCert: cert,
	}).(*instanceProxy)
	if poolCount > p.maxGlobal {
		p.maxGlobal = poolCount
	}

	routes := make([]Route, poolCount)
	for i := range poolCount {
		routes[i] = Route{
			InstanceID: fmt.Sprintf("ins_%026d", i),
			NodeID:     fmt.Sprintf("nod_%d", i),
			Run:        RunGeneration{RuntimeID: "rt_1", PolicyGeneration: 1},
		}
		p.poolForWithGen(routes[i], "local:1", true)
	}
	return p, routes
}

func BenchmarkInstanceProxyMaybeSweepIdlePools(b *testing.B) {
	b.Run("N=10000/ZeroExpired", func(b *testing.B) {
		p, _ := newBenchInstanceProxy(b, 10000)
		nowNano := p.monotonicNowNano()
		sweepReady := nowNano - int64(instancePoolSweepInterval) - int64(time.Second)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			p.lastSweepNano.Store(sweepReady)
			p.maybeSweepIdlePools(nowNano)
		}
	})

	b.Run("N=10000/TenExpired", func(b *testing.B) {
		const totalPools = 10000
		const expiredCount = 10
		p, routes := newBenchInstanceProxy(b, totalPools)
		nowNano := p.monotonicNowNano()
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

	b.Run("N=4096/AllExpired", func(b *testing.B) {
		const totalPools = 4096
		p, routes := newBenchInstanceProxy(b, totalPools)
		nowNano := p.monotonicNowNano()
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

func BenchmarkInstanceProxyPoolForWithGenParallel(b *testing.B) {
	for _, poolCount := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("Pools=%d/HotSteadyState", poolCount), func(b *testing.B) {
			p, routes := newBenchInstanceProxy(b, poolCount)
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

	b.Run("Pools=10000/WithIdleSweep", func(b *testing.B) {
		const poolCount = 10000
		p, routes := newBenchInstanceProxy(b, poolCount)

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
