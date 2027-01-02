//go:build integration

package cache

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"
)

const redisImage = "docker.io/valkey/valkey:8.1-alpine@sha256:081c2f5cb575efc901aa80ff9cdbd1ec6a301682fd35e1ebb4b0990a4a4a8507"

func TestRedis(t *testing.T) {
	ctx := context.Background()
	ctr, err := tcredis.Run(ctx, redisImage)
	if err != nil {
		t.Fatalf("start redis: %v", err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })
	url, err := ctr.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{Driver: DriverRedis, RedisURL: url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	exercise(t, c, 400*time.Millisecond, time.Sleep)
	r, ok := c.(*Redis)
	if !ok {
		t.Fatalf("expected *Redis, got %T", c)
	}
	if err := r.Set(ctx, "batch:a", "hub-1", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := r.Set(ctx, "batch:b", "hub-2", 600*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := r.cli.ScriptFlush(ctx).Err(); err != nil {
		t.Fatalf("script flush: %v", err)
	}
	got, err := r.CompareAndExpireBatch(ctx, []string{"batch:a", "batch:b", "batch:missing"}, "hub-1", 3*time.Second)
	if err != nil {
		t.Fatalf("CompareAndExpireBatch after SCRIPT FLUSH: %v", err)
	}
	if !slices.Equal(got, []bool{true, false, false}) {
		t.Fatalf("CompareAndExpireBatch cold = %v, want [true false false]", got)
	}
	got, err = r.CompareAndExpireBatch(ctx, []string{"batch:a", "batch:b", "batch:missing"}, "hub-1", 3*time.Second)
	if err != nil {
		t.Fatalf("CompareAndExpireBatch warm: %v", err)
	}
	if !slices.Equal(got, []bool{true, false, false}) {
		t.Fatalf("CompareAndExpireBatch warm = %v, want [true false false]", got)
	}
	ttlB, err := r.cli.PTTL(ctx, "batch:b").Result()
	if err != nil {
		t.Fatalf("pttl batch:b: %v", err)
	}
	if ttlB > time.Second {
		t.Fatalf("mismatched key batch:b TTL was extended to %v", ttlB)
	}
}

func BenchmarkRedisCompareAndExpireBatchLiveValkey(b *testing.B) {
	const (
		totalKeys     = 4000
		singleWorkers = 32
		batchWorkers  = 8
		chunkSize     = redisBatchChunkSize
		seedTTL       = 5 * time.Minute
		renewTTL      = 5 * time.Minute
		ownerSelf     = "hub-1"
		ownerOther    = "hub-2"
	)

	ctx := context.Background()
	ctr, err := tcredis.Run(ctx, redisImage)
	if err != nil {
		b.Fatalf("start valkey: %v", err)
	}
	b.Cleanup(func() { _ = ctr.Terminate(context.Background()) })
	url, err := ctr.ConnectionString(ctx)
	if err != nil {
		b.Fatal(err)
	}
	r, err := NewRedis(url)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = r.Close() })

	seedScenario := func(b *testing.B, prefix string, mixed bool) ([]string, int64) {
		b.Helper()
		keys := make([]string, totalKeys)
		var wantMatched int64
		for start := 0; start < totalKeys; start += chunkSize {
			end := min(start+chunkSize, totalKeys)
			if _, perr := r.cli.Pipelined(ctx, func(pipe redis.Pipeliner) error {
				for i := start; i < end; i++ {
					k := fmt.Sprintf("opengent:bench:%s:%05d", prefix, i)
					keys[i] = k
					if !mixed {
						pipe.Set(ctx, k, ownerSelf, seedTTL)
						wantMatched++
						continue
					}
					switch i % 4 {
					case 0, 1:
						pipe.Set(ctx, k, ownerSelf, seedTTL)
						wantMatched++
					case 2:
						pipe.Set(ctx, k, ownerOther, seedTTL)
					}
				}
				return nil
			}); perr != nil {
				b.Fatalf("seed keys: %v", perr)
			}
		}
		return keys, wantMatched
	}

	runSingle := func(keys []string) (int64, error) {
		var next atomic.Int64
		var matched atomic.Int64
		var errMu sync.Mutex
		var firstErr error
		var wg sync.WaitGroup
		for range singleWorkers {
			wg.Go(func() {
				for {
					idx := int(next.Add(1) - 1)
					if idx >= len(keys) {
						return
					}
					ok, cerr := r.CompareAndExpire(ctx, keys[idx], ownerSelf, renewTTL)
					if cerr != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = cerr
						}
						errMu.Unlock()
						return
					}
					if ok {
						matched.Add(1)
					}
				}
			})
		}
		wg.Wait()
		return matched.Load(), firstErr
	}

	runBatch := func(keys []string) (int64, int64, error) {
		chunkCount := (len(keys) + chunkSize - 1) / chunkSize
		var nextChunk atomic.Int64
		var matched atomic.Int64
		var errMu sync.Mutex
		var firstErr error
		var wg sync.WaitGroup
		for range min(chunkCount, batchWorkers) {
			wg.Go(func() {
				for {
					cidx := int(nextChunk.Add(1) - 1)
					if cidx >= chunkCount {
						return
					}
					start := cidx * chunkSize
					end := min(start+chunkSize, len(keys))
					res, cerr := r.CompareAndExpireBatch(ctx, keys[start:end], ownerSelf, renewTTL)
					if cerr != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = cerr
						}
						errMu.Unlock()
						return
					}
					var local int64
					for _, ok := range res {
						if ok {
							local++
						}
					}
					matched.Add(local)
				}
			})
		}
		wg.Wait()
		return matched.Load(), int64(chunkCount), firstErr
	}

	for _, sc := range []struct {
		name  string
		mixed bool
		cold  bool
	}{
		{name: "WarmScriptCache", mixed: false, cold: false},
		{name: "ColdScriptCache", mixed: false, cold: true},
		{name: "MixedOwners", mixed: true, cold: false},
	} {
		keys, wantMatched := seedScenario(b, sc.name, sc.mixed)
		for _, batched := range []bool{false, true} {
			mode := "SingleKey_32Workers"
			if batched {
				mode = "PipelinedBatch_256x8Workers"
			}
			b.Run(sc.name+"/"+mode, func(b *testing.B) {
				if !sc.cold {
					if _, werr := r.CompareAndExpire(ctx, keys[0], ownerSelf, renewTTL); werr != nil {
						b.Fatalf("warm script: %v", werr)
					}
				}
				var rpcs int64
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					if sc.cold {
						b.StopTimer()
						if ferr := r.cli.ScriptFlush(ctx).Err(); ferr != nil {
							b.Fatalf("script flush: %v", ferr)
						}
						b.StartTimer()
					}
					var (
						got int64
						err error
					)
					if batched {
						var chunks int64
						got, chunks, err = runBatch(keys)
						rpcs += chunks
					} else {
						got, err = runSingle(keys)
						rpcs += int64(len(keys))
					}
					if err != nil {
						b.Fatalf("%s/%s: %v", sc.name, mode, err)
					}
					if got != wantMatched {
						b.Fatalf("%s/%s: matched=%d, want %d", sc.name, mode, got, wantMatched)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(rpcs)/float64(b.N), "rpcs/op")
			})
		}
	}
}
