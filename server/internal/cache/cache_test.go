package cache

import (
	"context"
	"errors"
	"testing"
	"time"
)

// exercise 是两种实现共用的行为用例。advance 让时间前进（进程内实现推进假时钟，Redis 实际等待）。
func exercise(t *testing.T, c Cache, ttl time.Duration, advance func(time.Duration)) {
	t.Helper()
	ctx := context.Background()
	if _, ok, err := c.Get(ctx, "k"); ok || err != nil {
		t.Fatalf("missing key: ok=%v err=%v", ok, err)
	}
	if err := c.Set(ctx, "k", "a", ttl); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := c.Get(ctx, "k"); !ok || v != "a" {
		t.Fatalf("get: %q %v", v, ok)
	}
	// 只有当前值匹配时才续期 / 删除。
	if ok, err := c.CompareAndExpire(ctx, "k", "b", ttl); ok || err != nil {
		t.Fatalf("expire with the wrong value: %v %v", ok, err)
	}
	if ok, err := c.CompareAndDelete(ctx, "k", "b"); ok || err != nil {
		t.Fatalf("delete with the wrong value: %v %v", ok, err)
	}
	advance(ttl / 2)
	if ok, err := c.CompareAndExpire(ctx, "k", "a", ttl); !ok || err != nil {
		t.Fatalf("expire: %v %v", ok, err)
	}
	advance(ttl * 3 / 4) // 续期后仍有效（未续期时已超过 ttl）
	if v, ok, _ := c.Get(ctx, "k"); !ok || v != "a" {
		t.Fatalf("after renewal: %q %v", v, ok)
	}
	// 覆盖写入后，旧持有者不能删除新值。
	if err := c.Set(ctx, "k", "b", ttl); err != nil {
		t.Fatal(err)
	}
	if ok, _ := c.CompareAndDelete(ctx, "k", "a"); ok {
		t.Fatal("stale owner deleted the new value")
	}
	if ok, err := c.CompareAndDelete(ctx, "k", "b"); !ok || err != nil {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if _, ok, _ := c.Get(ctx, "k"); ok {
		t.Fatal("deleted key is still present")
	}
	// 过期。
	if err := c.Set(ctx, "e", "x", ttl); err != nil {
		t.Fatal(err)
	}
	advance(ttl + ttl/2)
	if _, ok, _ := c.Get(ctx, "e"); ok {
		t.Fatal("expired key is still present")
	}
	if ok, _ := c.CompareAndExpire(ctx, "e", "x", ttl); ok {
		t.Fatal("an expired key must not be renewed")
	}
	if err := c.Set(ctx, "z", "x", 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("zero ttl: %v", err)
	}
}

func TestMemory(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	m := NewMemory()
	m.now = func() time.Time { return now }
	exercise(t, m, time.Minute, func(d time.Duration) { now = now.Add(d) })
}

func TestNewRejectsUnknownDriver(t *testing.T) {
	if _, err := New(Config{Driver: "memcached"}); err == nil {
		t.Fatal("unknown driver accepted")
	}
	if _, err := New(Config{Driver: DriverRedis}); err == nil {
		t.Fatal("redis without a url accepted")
	}
	if c, err := New(Config{}); err != nil || c == nil {
		t.Fatalf("default driver: %v", err)
	}
}
