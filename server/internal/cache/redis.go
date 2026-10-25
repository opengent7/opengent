package cache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis 是 Redis 实现（多副本）。比较后修改用 Lua 脚本保证原子性。
type Redis struct {
	cli *redis.Client
}

var (
	compareAndExpire = redis.NewScript(`if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("PEXPIRE", KEYS[1], ARGV[2]) else return 0 end`)
	compareAndDelete = redis.NewScript(`if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`)
)

// NewRedis 连接 Redis（连接按需建立）。url 形如 redis://[:password@]host:6379/0 或 rediss://…。
func NewRedis(url string) (*Redis, error) {
	if url == "" {
		return nil, errors.New("cache: redis url is required")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		// URL 解析错误可能包含密码；配置边界不能直接传播原始错误。
		return nil, errors.New("cache: invalid redis url")
	}
	return &Redis{cli: redis.NewClient(opts)}, nil
}

// Get 实现 Cache。
func (r *Redis) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := r.cli.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("cache get: %w", err)
	}
	return v, true, nil
}

// Set 实现 Cache。
func (r *Redis) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	if err := r.cli.Set(ctx, key, value, ttl).Err(); err != nil {
		return fmt.Errorf("cache set: %w", err)
	}
	return nil
}

// CompareAndExpire 实现 Cache。
func (r *Redis) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	// Redis 的最小过期精度为毫秒；与 Set 保持一致，避免正数 TTL 被截成 0 而删除键。
	n, err := compareAndExpire.Run(ctx, r.cli, []string{key}, value, max(ttl.Milliseconds(), 1)).Int()
	if err != nil {
		return false, fmt.Errorf("cache compare-and-expire: %w", err)
	}
	return n == 1, nil
}

// CompareAndDelete 实现 Cache。
func (r *Redis) CompareAndDelete(ctx context.Context, key, value string) (bool, error) {
	n, err := compareAndDelete.Run(ctx, r.cli, []string{key}, value).Int()
	if err != nil {
		return false, fmt.Errorf("cache compare-and-delete: %w", err)
	}
	return n == 1, nil
}

// Close 实现 Cache。
func (r *Redis) Close() error { return r.cli.Close() }
