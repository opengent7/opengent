package sandbox

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

func TestAttemptGateBoundsCompletedAfterConcurrentBurst(t *testing.T) {
	var g AttemptGate
	const burst = 32
	started := make(chan struct{}, burst)
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := range burst {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := fmt.Sprintf("burst-%d", idx)
			if err := g.Do(context.Background(), key, func() error {
				started <- struct{}{}
				<-release
				return nil
			}); err != nil {
				t.Errorf("burst key %s failed: %v", key, err)
			}
		}(i)
	}
	for range burst {
		<-started
	}
	// While the burst is still in-flight, fill the completed cache up to maxTrackedAttempts.
	for i := range maxTrackedAttempts {
		key := fmt.Sprintf("fill-%d", i)
		if err := g.Do(context.Background(), key, func() error { return nil }); err != nil {
			t.Fatalf("fill key %s failed: %v", key, err)
		}
	}
	close(release)
	wg.Wait()

	// Insert another full cycle of maxTrackedAttempts distinct keys after the burst ends.
	for i := range maxTrackedAttempts {
		key := fmt.Sprintf("post-%d", i)
		if err := g.Do(context.Background(), key, func() error { return nil }); err != nil {
			t.Fatalf("post key %s failed: %v", key, err)
		}
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.inFlight) != 0 {
		t.Fatalf("inFlight = %d, want 0", len(g.inFlight))
	}
	if len(g.completed) > maxTrackedAttempts {
		t.Fatalf("completed cache permanently grew to %d entries, want <= %d", len(g.completed), maxTrackedAttempts)
	}
	if len(g.completedOrder) != len(g.completed) {
		t.Fatalf("completedOrder=%d != completed=%d", len(g.completedOrder), len(g.completed))
	}
}
