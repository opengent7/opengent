//go:build integration

package ratelimit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const redisImage = "docker.io/valkey/valkey:8.1-alpine@sha256:081c2f5cb575efc901aa80ff9cdbd1ec6a301682fd35e1ebb4b0990a4a4a8507"

func TestRedisSharedAcrossReplicas(t *testing.T) {
	ctx := context.Background()
	ctr, err := tcredis.Run(ctx, redisImage)
	if err != nil {
		t.Fatalf("start valkey: %v", err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })
	url, err := ctr.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	f1, err := NewFactory(Config{Driver: DriverRedis, RedisURL: url, KeyPrefix: "og:rl:test"}, clock.Real{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f1.Close() })
	f2, err := NewFactory(Config{Driver: DriverRedis, RedisURL: url, KeyPrefix: "og:rl:test"}, clock.Real{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f2.Close() })

	l1 := f1.New("login", 3, 600*time.Millisecond)
	l2 := f2.New("login", 3, 600*time.Millisecond)

	if ok, _ := l1.Allow("ip:1"); !ok {
		t.Fatal("replica 1 req 1 must pass")
	}
	if ok, _ := l2.Allow("ip:1"); !ok {
		t.Fatal("replica 2 req 2 must pass")
	}
	if blocked, _ := l1.Blocked("ip:1"); blocked {
		t.Fatal("must not be blocked before reaching limit")
	}
	if ok, _ := l1.Allow("ip:1"); !ok {
		t.Fatal("replica 1 req 3 must pass")
	}
	if blocked, retry := l2.Blocked("ip:1"); !blocked || retry <= 0 {
		t.Fatalf("replica 2 must observe blocked state: blocked=%v retry=%v", blocked, retry)
	}
	if ok, retry := l2.Allow("ip:1"); ok || retry <= 0 {
		t.Fatalf("replica 2 req 4 must be denied with positive retry: ok=%v retry=%v", ok, retry)
	}
	// Reset from replica 1 must clear window observed by replica 2.
	l1.Reset("ip:1")
	if blocked, _ := l2.Blocked("ip:1"); blocked {
		t.Fatal("replica 2 must observe reset")
	}
	if ok, _ := l2.AllowN("ip:1", 3); !ok {
		t.Fatal("replica 2 AllowN after reset must pass")
	}
	if ok, _ := l1.Allow("ip:1"); ok {
		t.Fatal("replica 1 must be denied once replica 2 consumed full window")
	}
	time.Sleep(700 * time.Millisecond)
	if ok, _ := l1.Allow("ip:1"); !ok {
		t.Fatal("window must reset after TTL expiration")
	}
}
