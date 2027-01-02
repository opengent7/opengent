package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemorySetNX(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	m := &Memory{now: func() time.Time { return now }}
	ctx := context.Background()

	for _, ttl := range []time.Duration{0, -time.Second} {
		if ok, err := m.SetNX(ctx, "k", "v", ttl); !errors.Is(err, ErrInvalidTTL) || ok {
			t.Fatalf("SetNX(ttl=%v) = (%v, %v), want (false, ErrInvalidTTL)", ttl, ok, err)
		}
	}

	ok, err := m.SetNX(ctx, "owner:1", "hub-a", 10*time.Second)
	if err != nil || !ok {
		t.Fatalf("SetNX absent = (%v, %v), want (true, nil)", ok, err)
	}

	ok, err = m.SetNX(ctx, "owner:1", "hub-b", 10*time.Second)
	if err != nil || ok {
		t.Fatalf("SetNX existing = (%v, %v), want (false, nil)", ok, err)
	}
	got, found, err := m.Get(ctx, "owner:1")
	if err != nil || !found || got != "hub-a" {
		t.Fatalf("Get after failed SetNX = (%q, %v, %v), want (hub-a, true, nil)", got, found, err)
	}

	now = now.Add(10 * time.Second)
	ok, err = m.SetNX(ctx, "owner:1", "hub-b", 10*time.Second)
	if err != nil || !ok {
		t.Fatalf("SetNX expired = (%v, %v), want (true, nil)", ok, err)
	}
	got, found, err = m.Get(ctx, "owner:1")
	if err != nil || !found || got != "hub-b" {
		t.Fatalf("Get after expired SetNX = (%q, %v, %v), want (hub-b, true, nil)", got, found, err)
	}
	if got := m.nonEmptyShards.v.Load(); got != 1 {
		t.Fatalf("nonEmptyShards after expired SetNX = %d, want 1", got)
	}
	deleted, err := m.CompareAndDelete(ctx, "owner:1", "hub-b")
	if err != nil || !deleted {
		t.Fatalf("CompareAndDelete = (%v, %v), want (true, nil)", deleted, err)
	}
	if got := m.nonEmptyShards.v.Load(); got != 0 {
		t.Fatalf("nonEmptyShards after CompareAndDelete = %d, want 0", got)
	}

	concurrent := NewMemory()
	var winners atomic.Int64
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			won, serr := concurrent.SetNX(ctx, "race:key", string(rune('a'+id%26)), time.Minute)
			if serr != nil {
				t.Errorf("SetNX concurrent error: %v", serr)
				return
			}
			if won {
				winners.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("concurrent SetNX winners = %d, want 1", got)
	}
}
