package tunnel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenLimiterBoundaryMatrix(t *testing.T) {
	t.Run("zero_global_limit_rejects_global", func(t *testing.T) {
		l := newOpenLimiter(0, 4)
		if rel, reason := l.tryAcquire("ins_1"); rel != nil || reason != openRejectedGlobalLimit {
			t.Fatalf("got (relNil=%v, reason=%v), want (true, global)", rel == nil, reason)
		}
	})

	t.Run("per_instance_clamp_to_global", func(t *testing.T) {
		for _, perInst := range []int{-1, 0, 10} {
			l := newOpenLimiter(4, perInst)
			rels := make([]func(), 0, 4)
			for i := range 4 {
				rel, reason := l.tryAcquire("ins_1")
				if reason != openAdmitted || rel == nil {
					t.Fatalf("perInst=%d acquire #%d: got (relNil=%v, reason=%v)", perInst, i, rel == nil, reason)
				}
				rels = append(rels, rel)
			}
			if _, reason := l.tryAcquire("ins_1"); reason != openRejectedInstanceLimit {
				t.Fatalf("perInst=%d 5th acquire: got reason=%v, want instance limit", perInst, reason)
			}
			for _, rel := range rels {
				rel()
				rel()
			}
			if l.total != 0 || len(l.perInstance) != 0 {
				t.Fatalf("perInst=%d leaked state: total=%d mapLen=%d", perInst, l.total, len(l.perInstance))
			}
		}
	})

	t.Run("per_instance_fairness_and_global_cap", func(t *testing.T) {
		l := newOpenLimiter(6, 2)
		var releases []func()
		for _, id := range []string{"ins_a", "ins_b", "ins_c"} {
			for range 2 {
				rel, reason := l.tryAcquire(id)
				if reason != openAdmitted {
					t.Fatalf("%s acquire failed: %v", id, reason)
				}
				releases = append(releases, rel)
			}
			if _, reason := l.tryAcquire(id); reason != openRejectedInstanceLimit {
				t.Fatalf("%s over per-instance cap: got %v, want instance limit", id, reason)
			}
		}
		if _, reason := l.tryAcquire("ins_d"); reason != openRejectedGlobalLimit {
			t.Fatalf("ins_d over global cap: got %v, want global limit", reason)
		}
		releases[0]()
		relD, reason := l.tryAcquire("ins_d")
		if reason != openAdmitted {
			t.Fatalf("ins_d after release failed: %v", reason)
		}
		relD()
		for _, rel := range releases {
			rel()
		}
		if l.total != 0 || len(l.perInstance) != 0 {
			t.Fatalf("leaked state: total=%d mapLen=%d", l.total, len(l.perInstance))
		}
	})

	t.Run("empty_instance_id_and_ephemeral_cleanup", func(t *testing.T) {
		l := newOpenLimiter(8, 2)
		r1, reason := l.tryAcquire("")
		if reason != openAdmitted {
			t.Fatalf("empty id #1: %v", reason)
		}
		r2, reason := l.tryAcquire("")
		if reason != openAdmitted {
			t.Fatalf("empty id #2: %v", reason)
		}
		if _, reason := l.tryAcquire(""); reason != openRejectedInstanceLimit {
			t.Fatalf("empty id #3: got %v, want instance limit", reason)
		}
		r1()
		r2()
		for i := range 2000 {
			rel, reason := l.tryAcquire(fmt.Sprintf("ephemeral_%d", i))
			if reason != openAdmitted {
				t.Fatalf("ephemeral_%d: %v", i, reason)
			}
			rel()
		}
		if l.total != 0 || len(l.perInstance) != 0 {
			t.Fatalf("ephemeral map leak: total=%d mapLen=%d", l.total, len(l.perInstance))
		}
	})

	t.Run("concurrent_stress_invariants", func(t *testing.T) {
		const (
			globalCap  = 32
			perInstCap = 8
		)
		l := newOpenLimiter(globalCap, perInstCap)
		var (
			inFlightTotal atomic.Int64
			peakTotal     atomic.Int64
			instCounters  [12]atomic.Int64
			peakPerInst   [12]atomic.Int64
			wg            sync.WaitGroup
		)
		for inst := range 12 {
			id := fmt.Sprintf("ins_%d", inst)
			for range 16 {
				wg.Add(1)
				go func(instIdx int, instID string) {
					defer wg.Done()
					for range 200 {
						rel, reason := l.tryAcquire(instID)
						if reason != openAdmitted {
							continue
						}
						tot := inFlightTotal.Add(1)
						for {
							prev := peakTotal.Load()
							if tot <= prev || peakTotal.CompareAndSwap(prev, tot) {
								break
							}
						}
						cur := instCounters[instIdx].Add(1)
						for {
							prev := peakPerInst[instIdx].Load()
							if cur <= prev || peakPerInst[instIdx].CompareAndSwap(prev, cur) {
								break
							}
						}
						instCounters[instIdx].Add(-1)
						inFlightTotal.Add(-1)
						rel()
						rel()
					}
				}(inst, id)
			}
		}
		wg.Wait()
		if peak := peakTotal.Load(); peak > globalCap {
			t.Fatalf("peak global concurrency %d exceeded cap %d", peak, globalCap)
		}
		for i := range 12 {
			if peak := peakPerInst[i].Load(); peak > perInstCap {
				t.Fatalf("instance %d peak concurrency %d exceeded cap %d", i, peak, perInstCap)
			}
		}
		if l.total != 0 || len(l.perInstance) != 0 {
			t.Fatalf("post-stress leak: total=%d mapLen=%d", l.total, len(l.perInstance))
		}
	})
}

func TestAgentOpenStreamNoisyNeighborDoesNotStarveHealthyInstances(t *testing.T) {
	p := startPlatform(t)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}

	releaseNoisy := make(chan struct{})
	var releaseOnce sync.Once
	unblockNoisy := func() { releaseOnce.Do(func() { close(releaseNoisy) }) }
	defer unblockNoisy()

	var (
		noisyStarted  atomic.Int64
		noisyRejected atomic.Int64
		noisyInFlight atomic.Int64
		noisyPeak     atomic.Int64
	)

	_, _, _ = p.startAgent(e, nil, func(c *AgentConfig) {
		c.Dial = func(dctx context.Context, instanceID string, _ uint32) (net.Conn, error) {
			if instanceID == "ins_noisy" {
				noisyStarted.Add(1)
				cur := noisyInFlight.Add(1)
				for {
					prev := noisyPeak.Load()
					if cur <= prev || noisyPeak.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer noisyInFlight.Add(-1)
				select {
				case <-releaseNoisy:
					return nil, errors.New("aborted")
				case <-dctx.Done():
					return nil, dctx.Err()
				}
			}
			a, b := net.Pipe()
			go func() {
				defer func() { _ = b.Close() }()
				buf := make([]byte, 8)
				if n, rerr := b.Read(buf); rerr == nil {
					_, _ = b.Write(buf[:n])
				}
			}()
			return a, nil
		}
	})
	p.waitForNodeSession(e.NodeID)

	const noisyBurst = 160
	noisyCtx, cancelNoisy := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelNoisy()
	var noisyWg sync.WaitGroup
	var noisyBusyErrs atomic.Int64
	for range noisyBurst {
		noisyWg.Add(1)
		go func() {
			defer noisyWg.Done()
			c, oerr := p.hub.OpenStream(noisyCtx, e.NodeID, "ins_noisy", 3774)
			if oerr != nil {
				if bytes.Contains([]byte(oerr.Error()), []byte("busy")) {
					noisyBusyErrs.Add(1)
				}
				noisyRejected.Add(1)
				return
			}
			_ = c.Close()
		}()
	}

	deadline := time.Now().Add(5 * time.Second)
	for noisyStarted.Load()+noisyRejected.Load() < noisyBurst {
		if time.Now().After(deadline) {
			t.Fatalf("noisy burst did not settle: started=%d rejected=%d", noisyStarted.Load(), noisyRejected.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := noisyPeak.Load(); got != maxPerInstanceDataOpens {
		t.Fatalf("noisy instance peak concurrent dials = %d, want %d", got, maxPerInstanceDataOpens)
	}
	wantRejected := int64(noisyBurst - maxPerInstanceDataOpens)
	if got := noisyBusyErrs.Load(); got != wantRejected {
		t.Fatalf("noisy busy rejections = %d, want %d", got, wantRejected)
	}

	const (
		healthyInstances = 4
		opensPerInstance = 16
	)
	healthyCtx, cancelHealthy := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelHealthy()
	var healthyWg sync.WaitGroup
	errCh := make(chan error, healthyInstances*opensPerInstance)
	for inst := range healthyInstances {
		instID := fmt.Sprintf("ins_healthy_%d", inst)
		for seq := range opensPerInstance {
			healthyWg.Add(1)
			go func(id string, n int) {
				defer healthyWg.Done()
				conn, oerr := p.hub.OpenStream(healthyCtx, e.NodeID, id, 3774)
				if oerr != nil {
					errCh <- fmt.Errorf("%s#%d open: %w", id, n, oerr)
					return
				}
				defer func() { _ = conn.Close() }()
				msg := []byte("ping")
				if _, werr := conn.Write(msg); werr != nil {
					errCh <- fmt.Errorf("%s#%d write: %w", id, n, werr)
					return
				}
				got := make([]byte, len(msg))
				if _, rerr := io.ReadFull(conn, got); rerr != nil || !bytes.Equal(got, msg) {
					errCh <- fmt.Errorf("%s#%d read: %q %v", id, n, got, rerr)
				}
			}(instID, seq)
		}
	}
	healthyWg.Wait()
	close(errCh)
	for herr := range errCh {
		t.Fatal(herr)
	}

	unblockNoisy()
	cancelNoisy()
	noisyWg.Wait()
}

func TestAgentControlPortPerInstanceFairness(t *testing.T) {
	p := startPlatform(t)
	e, err := p.enroll("good-token")
	if err != nil {
		t.Fatal(err)
	}

	releaseNoisy := make(chan struct{})
	defer close(releaseNoisy)

	var (
		noisyStarted  atomic.Int64
		noisyRejected atomic.Int64
		noisyBusy     atomic.Int64
	)

	_, _, _ = p.startAgent(e, nil, func(c *AgentConfig) {
		c.Dial = func(dctx context.Context, instanceID string, _ uint32) (net.Conn, error) {
			if instanceID == "ins_noisy_ctrl" {
				noisyStarted.Add(1)
				select {
				case <-releaseNoisy:
					return nil, errors.New("aborted")
				case <-dctx.Done():
					return nil, dctx.Err()
				}
			}
			a, b := net.Pipe()
			go func() {
				defer func() { _ = b.Close() }()
				buf := make([]byte, 4)
				if _, rerr := io.ReadFull(b, buf); rerr == nil {
					_, _ = b.Write(buf)
				}
			}()
			return a, nil
		}
	})
	p.waitForNodeSession(e.NodeID)

	const noisyCtrlBurst = 24
	noisyCtx, cancelNoisy := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelNoisy()
	var noisyWg sync.WaitGroup
	for range noisyCtrlBurst {
		noisyWg.Add(1)
		go func() {
			defer noisyWg.Done()
			c, oerr := p.hub.OpenStream(noisyCtx, e.NodeID, "ins_noisy_ctrl", controlStreamPort)
			if oerr != nil {
				if bytes.Contains([]byte(oerr.Error()), []byte("busy")) {
					noisyBusy.Add(1)
				}
				noisyRejected.Add(1)
				return
			}
			_ = c.Close()
		}()
	}

	deadline := time.Now().Add(5 * time.Second)
	for noisyStarted.Load()+noisyRejected.Load() < noisyCtrlBurst {
		if time.Now().After(deadline) {
			t.Fatalf("noisy control burst did not settle: started=%d rejected=%d", noisyStarted.Load(), noisyRejected.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := noisyStarted.Load(); got != maxPerInstanceControlOpens {
		t.Fatalf("noisy control dials started = %d, want %d", got, maxPerInstanceControlOpens)
	}
	if got := noisyBusy.Load(); got != int64(noisyCtrlBurst-maxPerInstanceControlOpens) {
		t.Fatalf("noisy control busy errors = %d, want %d", got, noisyCtrlBurst-maxPerInstanceControlOpens)
	}

	ctrlCtx, cancelCtrl := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCtrl()
	for i := range 3 {
		instID := fmt.Sprintf("ins_healthy_ctrl_%d", i)
		conn, oerr := p.hub.OpenStream(ctrlCtx, e.NodeID, instID, controlStreamPort)
		if oerr != nil {
			t.Fatalf("healthy control OpenStream for %s failed: %v", instID, oerr)
		}
		if _, err := conn.Write([]byte("ctrl")); err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		got := make([]byte, 4)
		if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ctrl" {
			_ = conn.Close()
			t.Fatalf("healthy control echo for %s = %q (%v)", instID, got, err)
		}
		_ = conn.Close()
	}

	cancelNoisy()
	noisyWg.Wait()
}
