package tunnel

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type nodeClaimBenchOwners struct {
	rtt time.Duration
	sem chan struct{}

	setCalls    atomic.Int64
	singleCalls atomic.Int64
	batchCalls  atomic.Int64
	deleteCalls atomic.Int64

	cycleMu      sync.Mutex
	cycleActive  bool
	cycleTarget  int
	cycleSeen    map[string]struct{}
	cycleStart   time.Time
	cycleElapsed time.Duration
	cycleRPCs    int64
	cycleDone    chan struct{}
}

func newNodeClaimBenchOwners(rtt time.Duration, maxConns int) *nodeClaimBenchOwners {
	var sem chan struct{}
	if maxConns > 0 {
		sem = make(chan struct{}, maxConns)
	}
	return &nodeClaimBenchOwners{rtt: rtt, sem: sem}
}

func (o *nodeClaimBenchOwners) startCycle(target int) <-chan struct{} {
	o.cycleMu.Lock()
	defer o.cycleMu.Unlock()
	ch := make(chan struct{})
	o.cycleActive = true
	o.cycleTarget = target
	o.cycleSeen = make(map[string]struct{}, target)
	o.cycleStart = time.Time{}
	o.cycleElapsed = 0
	o.cycleRPCs = 0
	o.cycleDone = ch
	return ch
}

func (o *nodeClaimBenchOwners) recordStart() {
	o.cycleMu.Lock()
	if o.cycleActive && o.cycleStart.IsZero() {
		o.cycleStart = time.Now()
	}
	o.cycleMu.Unlock()
}

func (o *nodeClaimBenchOwners) recordRenewal(keys []string) {
	o.cycleMu.Lock()
	defer o.cycleMu.Unlock()
	if !o.cycleActive {
		return
	}
	if o.cycleStart.IsZero() {
		o.cycleStart = time.Now()
	}
	o.cycleRPCs++
	for _, k := range keys {
		o.cycleSeen[k] = struct{}{}
	}
	if len(o.cycleSeen) >= o.cycleTarget {
		o.cycleElapsed = time.Since(o.cycleStart)
		o.cycleActive = false
		close(o.cycleDone)
	}
}

func (o *nodeClaimBenchOwners) simulateRTT(ctx context.Context) error {
	if o.sem != nil {
		select {
		case o.sem <- struct{}{}:
			defer func() { <-o.sem }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if o.rtt > 0 {
		timer := time.NewTimer(o.rtt)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	return nil
}

func (o *nodeClaimBenchOwners) Get(context.Context, string) (string, bool, error) {
	return "hub-bench", true, nil
}

func (o *nodeClaimBenchOwners) Set(context.Context, string, string, time.Duration) error {
	o.setCalls.Add(1)
	return nil
}

func (o *nodeClaimBenchOwners) SetNX(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}

func (o *nodeClaimBenchOwners) CompareAndDelete(context.Context, string, string) (bool, error) {
	o.deleteCalls.Add(1)
	return true, nil
}

func (o *nodeClaimBenchOwners) CompareAndExpire(ctx context.Context, key, _ string, _ time.Duration) (bool, error) {
	o.singleCalls.Add(1)
	o.recordStart()
	if err := o.simulateRTT(ctx); err != nil {
		return false, err
	}
	o.recordRenewal([]string{key})
	return true, nil
}

func (o *nodeClaimBenchOwners) CompareAndExpireBatch(ctx context.Context, keys []string, _ string, _ time.Duration) ([]bool, error) {
	o.batchCalls.Add(1)
	o.recordStart()
	if err := o.simulateRTT(ctx); err != nil {
		return nil, err
	}
	res := make([]bool, len(keys))
	for i := range res {
		res[i] = true
	}
	o.recordRenewal(keys)
	return res, nil
}

func BenchmarkHubNodeClaimRenewalCycle(b *testing.B) {
	for _, n := range []int{500, 2000} {
		for _, pool := range []struct {
			name     string
			maxConns int
		}{
			{name: "Unbounded_2msRTT", maxConns: 0},
			{name: "Pool32_2msRTT", maxConns: 32},
		} {
			name := fmt.Sprintf("Nodes%d/%s", n, pool.name)
			b.Run(name, func(b *testing.B) {
				owners := newNodeClaimBenchOwners(2*time.Millisecond, pool.maxConns)
				h := NewHub(HubConfig{
					Logger:   quiet,
					Owners:   owners,
					Self:     "hub-bench",
					OwnerTTL: 600 * time.Millisecond,
				})

				runtime.GC()
				baseGoroutines := runtime.NumGoroutine()

				cancels := make([]context.CancelFunc, n)
				dones := make([]<-chan struct{}, n)
				for i := range n {
					nodeID := fmt.Sprintf("nod_bench_%05d", i)
					ctx, cancel := context.WithCancel(context.Background())
					s := &session{
						nodeID: nodeID,
						done:   make(chan struct{}),
						cancel: cancel,
					}
					dones[i], _ = h.activateNode(ctx, s, quiet)
					cancels[i] = cancel
				}
				warmupDone := owners.startCycle(n)
				select {
				case <-warmupDone:
				case <-time.After(15 * time.Second):
					b.Fatalf("warmup renewal cycle timed out for %s", name)
				}
				steadyGoroutines := runtime.NumGoroutine() - baseGoroutines
				b.Cleanup(func() {
					h.mu.Lock()
					for i := range n {
						delete(h.sessions, fmt.Sprintf("nod_bench_%05d", i))
					}
					h.mu.Unlock()
					for _, c := range cancels {
						c()
					}
					for _, d := range dones {
						<-d
					}
				})

				var (
					totalCycleNS int64
					totalRPCs    int64
				)
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					done := owners.startCycle(n)
					select {
					case <-done:
					case <-time.After(15 * time.Second):
						b.Fatalf("renewal cycle timed out for %s", name)
					}
					owners.cycleMu.Lock()
					totalCycleNS += owners.cycleElapsed.Nanoseconds()
					totalRPCs += owners.cycleRPCs
					owners.cycleMu.Unlock()
				}
				b.StopTimer()

				b.ReportMetric(float64(totalRPCs)/float64(b.N), "redis_rpcs/op")
				b.ReportMetric(float64(totalCycleNS)/float64(b.N)/1e6, "cycle_wall_ms/op")
				b.ReportMetric(float64(steadyGoroutines), "goroutines_delta")
			})
		}
	}
}
