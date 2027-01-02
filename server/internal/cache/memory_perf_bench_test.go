package cache

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func perfCacheParallelism(targetGoroutines int) int {
	procs := runtime.GOMAXPROCS(0)
	if procs <= 1 {
		return targetGoroutines
	}
	p := (targetGoroutines + procs - 1) / procs
	if p < 1 {
		return 1
	}
	return p
}

func collectSingleShardKeys(m *Memory, count int) []string {
	target := &m.shards[0]
	keys := make([]string, 0, count)
	for i := 0; len(keys) < count; i++ {
		k := "opengent:cache:shard0:" + strconv.Itoa(i)
		if m.shard(k) == target {
			keys = append(keys, k)
		}
	}
	return keys
}

func BenchmarkPerf10WH_CacheMemorySet_LargeShardSweep(b *testing.B) {
	ctx := context.Background()
	for _, shardKeysCount := range []int{16384, 64000} {
		b.Run(fmt.Sprintf("shardKeys=%d", shardKeysCount), func(b *testing.B) {
			var nowUnix atomic.Int64
			nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())
			m := NewMemory()
			m.now = func() time.Time { return time.Unix(0, nowUnix.Load()) }

			keys := collectSingleShardKeys(m, shardKeysCount)
			for _, k := range keys {
				if err := m.Set(ctx, k, "gw-1", 24*time.Hour); err != nil {
					b.Fatal(err)
				}
			}

			const sampleCap = 4096
			samples := make([]int64, 0, sampleCap)
			var idx int

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				nowUnix.Add(int64(10 * time.Millisecond))
				t0 := time.Now()
				if err := m.Set(ctx, keys[idx%shardKeysCount], "gw-1", 24*time.Hour); err != nil {
					b.Fatal(err)
				}
				d := time.Since(t0).Nanoseconds()
				if len(samples) < sampleCap {
					samples = append(samples, d)
				} else {
					samples[idx%sampleCap] = d
				}
				idx++
			}
			b.StopTimer()

			if len(samples) > 0 {
				slices.Sort(samples)
				p50 := samples[len(samples)*50/100]
				p99 := samples[len(samples)*99/100]
				maxLat := samples[len(samples)-1]
				b.ReportMetric(float64(p50), "p50_ns")
				b.ReportMetric(float64(p99), "p99_ns")
				b.ReportMetric(float64(maxLat), "max_ns")
			}
		})
	}
}

func BenchmarkPerf10WH_CacheMemoryParallel_GetSet_P32(b *testing.B) {
	ctx := context.Background()
	const keyCount = 65536
	m := NewMemory()
	keys := make([]string, keyCount)
	for i := range keyCount {
		keys[i] = "opengent:tunnel:owner:" + strconv.Itoa(i)
		if err := m.Set(ctx, keys[i], "gw-1", time.Hour); err != nil {
			b.Fatal(err)
		}
	}

	var workerID atomic.Uint64
	b.SetParallelism(perfCacheParallelism(32))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		id := workerID.Add(1)
		cursor := int((id * 2053) % keyCount)
		step := uint64(0)
		for pb.Next() {
			step++
			k := keys[cursor]
			if step%5 == 0 {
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
			cursor++
			if cursor == keyCount {
				cursor = 0
			}
		}
	})
}

func BenchmarkPerf10WH_CacheMemoryParallel_DisjointShards(b *testing.B) {
	ctx := context.Background()
	m := NewMemory()
	shardKeys := make([]string, memoryShardCount)
	found := 0
	for i := 0; found < memoryShardCount; i++ {
		k := "opengent:disjoint:" + strconv.Itoa(i)
		s := m.shard(k)
		idx := -1
		for j := range memoryShardCount {
			if &m.shards[j] == s {
				idx = j
				break
			}
		}
		if idx >= 0 && shardKeys[idx] == "" {
			shardKeys[idx] = k
			found++
			if err := m.Set(ctx, k, "gw-1", time.Hour); err != nil {
				b.Fatal(err)
			}
		}
	}

	var workerID atomic.Uint64
	b.SetParallelism(1)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		slot := int((workerID.Add(1) - 1) % memoryShardCount)
		k := shardKeys[slot]
		step := uint64(0)
		for pb.Next() {
			step++
			if step&1 == 0 {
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
}
