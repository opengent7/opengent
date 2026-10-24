package ratelimit

import (
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func TestMemoryFixedWindow(t *testing.T) {
	c := clocktest.New(time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC))
	m := NewMemory(2, time.Minute, c)
	for i := range 2 {
		if ok, _ := m.Allow("a"); !ok {
			t.Fatalf("request %d must be allowed", i)
		}
	}
	c.Advance(20 * time.Second)
	ok, retry := m.Allow("a")
	if ok || retry != 40*time.Second {
		t.Fatalf("third request: ok=%v retry=%v", ok, retry)
	}
	if ok, _ := m.Allow("b"); !ok {
		t.Fatal("keys must be counted independently")
	}
	c.Advance(40 * time.Second)
	if ok, _ := m.Allow("a"); !ok {
		t.Fatal("window must reset after the period")
	}
}

func TestMemorySweepsExpiredWindows(t *testing.T) {
	c := clocktest.New(time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC))
	m := NewMemory(1, time.Minute, c)
	for i := range sweepThreshold {
		m.Allow(string(rune(i)))
	}
	c.Advance(time.Minute)
	m.Allow("new")
	if len(m.windows) != 1 {
		t.Fatalf("expired windows must be swept, %d left", len(m.windows))
	}
}

func TestBlockedDoesNotCount(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	m := NewMemory(2, time.Minute, clk)
	for range 5 {
		if blocked, _ := m.Blocked("k"); blocked {
			t.Fatal("checking must not use up the window")
		}
	}
	m.Allow("k")
	m.Allow("k")
	if blocked, retry := m.Blocked("k"); !blocked || retry != time.Minute {
		t.Fatalf("blocked=%v retry=%v", blocked, retry)
	}
	clk.Advance(time.Minute)
	if blocked, _ := m.Blocked("k"); blocked {
		t.Fatal("a new window is open")
	}
}
