package cache

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	windowAllowScript = redis.NewScript(`
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local period_ms = tonumber(ARGV[2])
local cost = tonumber(ARGV[3])
if cost > limit then
	local ttl = redis.call("PTTL", key)
	if ttl < 0 then ttl = period_ms end
	return {0, ttl}
end
local cur = tonumber(redis.call("GET", key) or "0")
if cur + cost > limit then
	local ttl = redis.call("PTTL", key)
	if ttl < 0 then ttl = period_ms end
	return {0, ttl}
end
local next = redis.call("INCRBY", key, cost)
if next == cost or redis.call("PTTL", key) < 0 then
	redis.call("PEXPIRE", key, period_ms)
end
return {1, 0}
`)

	windowBlockedScript = redis.NewScript(`
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local cur = tonumber(redis.call("GET", key) or "0")
if cur < limit then
	return {0, 0}
end
local ttl = redis.call("PTTL", key)
if ttl <= 0 then
	return {0, 0}
end
return {1, ttl}
`)
)

func (r *Redis) WindowAllow(ctx context.Context, key string, limit int, period time.Duration, cost int) (bool, time.Duration, error) {
	if cost <= 0 {
		cost = 1
	}
	if limit <= 0 {
		return false, period, nil
	}
	periodMs := max(period.Milliseconds(), 1)
	res, err := windowAllowScript.Run(ctx, r.cli, []string{key}, limit, periodMs, cost).Int64Slice()
	if err != nil {
		return false, 0, fmt.Errorf("cache window allow: %w", err)
	}
	if len(res) < 2 {
		return false, 0, fmt.Errorf("cache window allow: unexpected script result length %d", len(res))
	}
	if res[0] == 1 {
		return true, 0, nil
	}
	return false, time.Duration(max(res[1], int64(1))) * time.Millisecond, nil
}

func (r *Redis) WindowBlocked(ctx context.Context, key string, limit int) (bool, time.Duration, error) {
	if limit <= 0 {
		return true, 0, nil
	}
	res, err := windowBlockedScript.Run(ctx, r.cli, []string{key}, limit).Int64Slice()
	if err != nil {
		return false, 0, fmt.Errorf("cache window blocked: %w", err)
	}
	if len(res) < 2 {
		return false, 0, fmt.Errorf("cache window blocked: unexpected script result length %d", len(res))
	}
	if res[0] == 1 {
		return true, time.Duration(max(res[1], int64(1))) * time.Millisecond, nil
	}
	return false, 0, nil
}

func (r *Redis) WindowReset(ctx context.Context, key string) error {
	if err := r.cli.Del(ctx, key).Err(); err != nil {
		return fmt.Errorf("cache window reset: %w", err)
	}
	return nil
}
