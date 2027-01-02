package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestCredentialRevocation10kWatchesSlowDBNoFalseRevocations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 10000
		resolver := &batchTestResolver{
			delay:   350 * time.Millisecond,
			revoked: map[credentialIdentity]bool{},
		}
		p := &CredentialProxy{Resolver: resolver}
		defer func() { _ = p.Close(context.Background()) }()

		expires := time.Now().Add(time.Hour)
		ids := make([]credentialIdentity, n)
		ctxs := make([]context.Context, n)
		releases := make([]context.CancelFunc, n)
		for i := range n {
			ids[i] = credentialIdentity{
				instanceID: fmt.Sprintf("ins_10k_%022d", i),
				serial:     fmt.Sprintf("ser_%d", i),
			}
			ctxs[i], releases[i] = p.watchCredential(t.Context(), ids[i], expires)
		}
		defer func() {
			for _, rel := range releases {
				rel()
			}
		}()
		synctest.Wait()

		time.Sleep(5 * credentialRecheckInterval)
		synctest.Wait()

		var falseRevoked int
		for i, ctx := range ctxs {
			if ctx.Err() != nil {
				falseRevoked++
				if falseRevoked == 1 {
					t.Errorf("healthy watch #%d falsely revoked under 350ms DB RTT: %v", i, ctx.Err())
				}
			}
		}
		if falseRevoked != 0 {
			t.Fatalf("10k watches @ 350ms DB RTT: falseRevoked=%d, want 0", falseRevoked)
		}
		resolver.mu.Lock()
		peak := resolver.peakConcurrency
		resolver.mu.Unlock()
		if peak > credentialRecheckMaxConcurrency {
			t.Fatalf("peakConcurrency=%d exceeded cap %d", peak, credentialRecheckMaxConcurrency)
		}

		revokedIndices := []int{0, 4242, 9999}
		resolver.mu.Lock()
		for _, idx := range revokedIndices {
			resolver.revoked[ids[idx]] = true
		}
		resolver.mu.Unlock()

		time.Sleep(2 * credentialRecheckInterval)
		synctest.Wait()

		revokedSet := map[int]bool{0: true, 4242: true, 9999: true}
		for i, ctx := range ctxs {
			if revokedSet[i] {
				if ctx.Err() != context.Canceled {
					t.Fatalf("revoked watch #%d not canceled promptly: err=%v", i, ctx.Err())
				}
			} else if ctx.Err() != nil {
				t.Fatalf("unrevoked watch #%d canceled unexpectedly: err=%v", i, ctx.Err())
			}
		}

		resolver.mu.Lock()
		resolver.batchErr = errors.New("db dropped")
		resolver.mu.Unlock()

		time.Sleep(2 * credentialRecheckInterval)
		synctest.Wait()

		for i, ctx := range ctxs {
			if ctx.Err() != context.Canceled {
				t.Fatalf("watch #%d not fail-closed canceled after DB drop: err=%v", i, ctx.Err())
			}
		}
		if rem := p.watchCount(); rem != 0 || p.revocationLoopRunning() {
			t.Fatalf("after fail-closed DB drop: watchCount=%d loopRunning=%v, want 0/false", rem, p.revocationLoopRunning())
		}
	})
}

func TestCredentialRevocation64GoroutineZeroToOneChurnRace(t *testing.T) {
	p := &CredentialProxy{
		Resolver:        &fakeResolver{},
		recheckInterval: 50 * time.Millisecond,
	}
	expires := time.Now().Add(time.Hour)

	const workers = 64
	const iters = 200
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			cid := credentialIdentity{
				instanceID: fmt.Sprintf("ins_churn_race_%015d", id),
				serial:     fmt.Sprintf("ser_%d", id),
			}
			for range iters {
				ctx, release := p.watchCredential(context.Background(), cid, expires)
				if ctx.Err() != nil {
					release()
					return
				}
				release()
			}
		}(w)
	}
	wg.Wait()

	if rem := p.watchCount(); rem != 0 {
		t.Fatalf("watchCount after churn = %d, want 0", rem)
	}
	if p.revocationLoopRunning() {
		t.Fatal("revocation loop still running after all churn requests released")
	}
	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func BenchmarkCredentialWatchZeroToOneChurnParallel(b *testing.B) {
	p := &CredentialProxy{Resolver: &fakeResolver{}}
	defer func() { _ = p.Close(context.Background()) }()
	expires := time.Now().Add(time.Hour)

	var workerSeq atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		wid := workerSeq.Add(1)
		id := credentialIdentity{
			instanceID: fmt.Sprintf("ins_churn_%020d", wid),
			serial:     fmt.Sprintf("ser_%d", wid),
		}
		for pb.Next() {
			_, rel := p.watchCredential(context.Background(), id, expires)
			rel()
		}
	})
}
