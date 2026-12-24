package gateway

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type credentialRecheckResolver struct {
	fakeResolver
	check func(context.Context, credentialIdentity) error
}

func (r *credentialRecheckResolver) ResolveCaller(ctx context.Context, instanceID, serial string) (Upstream, error) {
	return Upstream{}, r.check(ctx, credentialIdentity{instanceID, serial})
}

func TestCredentialRevocationSharesOnlyActiveIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := credentialIdentity{"instance", "old"}
		next := credentialIdentity{"instance", "new"}
		other := credentialIdentity{"other", "old"}
		var mu sync.Mutex
		calls := make(map[credentialIdentity]int)
		resolver := &credentialRecheckResolver{check: func(_ context.Context, id credentialIdentity) error {
			mu.Lock()
			defer mu.Unlock()
			calls[id]++
			if id == old && calls[id] == 2 {
				return ErrCredentialDenied
			}
			return nil
		}}
		p := &CredentialProxy{Resolver: resolver}
		assertCounts := func(round, active int) {
			t.Helper()
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			p.watchMu.Lock()
			defer p.watchMu.Unlock()
			if calls[old] != round || calls[next] != round || calls[other] != round || len(p.watches) != active {
				t.Fatalf("round %d expected %d active watches, got %d, checks %v", round, active, len(p.watches), calls)
			}
		}
		expires := time.Now().Add(time.Hour)
		var requests [64]context.Context
		for i := range requests {
			go func() {
				ctx, release := p.watchCredential(t.Context(), old, expires)
				defer release()
				requests[i] = ctx
				<-ctx.Done()
			}()
		}
		newRequest, releaseNew := p.watchCredential(t.Context(), next, expires)
		peer, releasePeer := p.watchCredential(t.Context(), other, expires)
		for range 500 {
			_, release := p.watchCredential(t.Context(), old, expires)
			release()
		}
		assertCounts(0, 3)
		for i, active := range []int{3, 2} {
			time.Sleep(credentialRecheckInterval)
			round := i + 1
			assertCounts(round, active)
			for _, ctx := range requests {
				if (ctx.Err() != nil) != (round == 2) {
					t.Fatalf("round %d request error %v", round, ctx.Err())
				}
			}
		}
		if newRequest.Err() != nil || peer.Err() != nil {
			t.Fatal("revocation affected a different serial or instance")
		}
		releaseNew()
		releasePeer()
		time.Sleep(time.Minute)
		assertCounts(2, 0)
	})
}

func TestCredentialRevocationRecheckFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(context.Context, credentialIdentity) error
	}{
		{"store error", func(context.Context, credentialIdentity) error { return errors.New("store unavailable") }},
		{"late success", func(ctx context.Context, _ credentialIdentity) error {
			<-ctx.Done()
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &CredentialProxy{Resolver: &credentialRecheckResolver{check: tc.check}}
				id := credentialIdentity{"instance", "serial"}
				ctx, release := p.watchCredential(t.Context(), id, time.Now().Add(time.Hour))
				defer release()
				time.Sleep(3 * credentialRecheckInterval)
				synctest.Wait()
				if ctx.Err() != context.Canceled || len(p.watches) != 0 {
					t.Fatal("failed recheck left the stream active")
				}
			})
		})
	}
}

func TestCredentialRevocationLastRequestCancelsLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		id := credentialIdentity{"instance", "serial"}
		started := make(chan context.Context, 1)
		finish := make(chan struct{})
		p := &CredentialProxy{Resolver: &credentialRecheckResolver{check: func(ctx context.Context, _ credentialIdentity) error {
			started <- ctx
			<-finish
			return ErrCredentialDenied
		}}}
		parent, disconnect := context.WithCancel(t.Context())
		_, release := p.watchCredential(parent, id, time.Now().Add(time.Hour))
		defer release()
		query := <-started
		disconnect()
		synctest.Wait()
		if query.Err() != context.Canceled || len(p.watches) != 0 {
			t.Fatal("disconnected request retained a lookup")
		}
		fresh, stop := p.watchCredential(t.Context(), id, time.Now().Add(credentialRecheckInterval/2))
		defer stop()
		close(finish)
		synctest.Wait()
		if fresh.Err() != nil {
			t.Fatal("stale recheck cancelled a new request")
		}
		time.Sleep(credentialRecheckInterval)
		synctest.Wait()
		if fresh.Err() != context.DeadlineExceeded || len(p.watches) != 0 || len(started) != 0 {
			t.Fatal("expired certificate retained a watch")
		}
	})
}

func TestCredentialRevocationShutdownAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resolver := &fakeResolver{}
		p := &CredentialProxy{Resolver: resolver}
		expiry := time.Now().Add(time.Hour)
		id := credentialIdentity{"instance", "serial"}
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		_, release := p.watchCredential(cancelled, id, expiry)
		defer release()
		if len(p.watches) != 0 {
			t.Fatal("registered a cancelled request")
		}
		active, stop := p.watchCredential(t.Context(), id, expiry)
		defer stop()
		clone := p.Clone()
		if err := p.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		rejected, done := p.watchCredential(t.Context(), id, expiry)
		defer done()
		if active.Err() != context.Canceled || rejected.Err() != context.Canceled {
			t.Fatal("shutdown did not cancel outstanding and racing requests")
		}
		fresh, cleanup := clone.watchCredential(t.Context(), id, expiry)
		defer cleanup()
		time.Sleep(credentialRecheckInterval)
		synctest.Wait()
		resolver.mu.Lock()
		defer resolver.mu.Unlock()
		if fresh.Err() != nil || len(resolver.calls) != 1 {
			t.Fatal("clone shared active checks or shutdown state")
		}
	})
}
