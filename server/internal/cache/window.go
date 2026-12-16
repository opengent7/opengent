package cache

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	// 原子固定窗口：拒绝时不扣减/不累加配额，返回 {allowed(0|1), retry_ms}。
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

	// 只读预检当前窗口是否耗尽，返回 {blocked(0|1), retry_ms}。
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

// WindowAllow 在 Redis 上原子执行固定窗口配额扣减；超限时返回距离窗口重置的等待时长且不递增计数。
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

// WindowBlocked 只读检查指定键当前窗口是否已达到上限（不递增计数）。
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

// WindowReset 清除指定键的当前固定窗口计数。
func (r *Redis) WindowReset(ctx context.Context, key string) error {
	if err := r.cli.Del(ctx, key).Err(); err != nil {
		return fmt.Errorf("cache window reset: %w", err)
	}
	return nil
}
