package cache

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func BenchmarkMemorySet(b *testing.B) {
	ctx := context.Background()
	for _, n := range []int{1000, 10000, 25000} {
		b.Run(fmt.Sprintf("live=%d", n), func(b *testing.B) {
			m := NewMemory()
			keys := make([]string, n)
			for i := range n {
				keys[i] = fmt.Sprintf("opengent:tunnel:owner:nod_%06d", i)
				if err := m.Set(ctx, keys[i], "gw-1", time.Hour); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				if err := m.Set(ctx, keys[i%n], "gw-1", time.Hour); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkMemoryReconnectStorm_BulkSet(b *testing.B) {
	ctx := context.Background()
	const n = 10000
	keys := make([]string, n)
	for i := range n {
		keys[i] = fmt.Sprintf("opengent:tunnel:owner:nod_%06d", i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		m := NewMemory()
		for i := range n {
			if err := m.Set(ctx, keys[i], "gw-1", time.Hour); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkMemoryMixed90Read10Write(b *testing.B) {
	ctx := context.Background()
	for _, n := range []int{10000, 25000} {
		b.Run(fmt.Sprintf("live=%d", n), func(b *testing.B) {
			m := NewMemory()
			keys := make([]string, n)
			for i := range n {
				keys[i] = fmt.Sprintf("opengent:tunnel:owner:nod_%06d", i)
				if err := m.Set(ctx, keys[i], "gw-1", time.Hour); err != nil {
					b.Fatal(err)
				}
			}
			keyCount := uint64(len(keys))
			var seq atomic.Uint64
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					idx := seq.Add(1)
					k := keys[idx%keyCount]
					if idx%10 == 0 {
						if err := m.Set(ctx, k, "gw-1", time.Hour); err != nil {
							b.Error(err)
							return
						}
					} else {
						if _, ok, err := m.Get(ctx, k); err != nil || !ok {
							b.Errorf("get %s: ok=%v err=%v", k, ok, err)
							return
						}
					}
				}
			})
		})
	}
}
