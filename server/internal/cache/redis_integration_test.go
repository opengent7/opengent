//go:build integration

package cache

import (
	"context"
	"slices"
	"testing"
	"time"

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
	if err := r.Set(ctx, "batch:b", "hub-2", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := r.cli.ScriptFlush(ctx).Err(); err != nil {
		t.Fatalf("script flush: %v", err)
	}
	got, err := r.CompareAndExpireBatch(ctx, []string{"batch:a", "batch:b", "batch:missing"}, "hub-1", 2*time.Second)
	if err != nil {
		t.Fatalf("CompareAndExpireBatch after SCRIPT FLUSH: %v", err)
	}
	if !slices.Equal(got, []bool{true, false, false}) {
		t.Fatalf("CompareAndExpireBatch = %v, want [true false false]", got)
	}
}
