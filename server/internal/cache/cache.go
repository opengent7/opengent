// Package cache 是带过期时间的键值缓存（AGENTS.md §3.4）：单副本部署用进程内实现，多副本用 Redis。业务代码只依赖
// Cache 接口，不直接引用 Redis 客户端。比较后修改的操作是原子的，供 Gateway 隧道归属表等需要"只改自己写入的值"的
// 场景使用。
package cache

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Cache 是带过期时间的字符串键值缓存。ttl 必须大于 0。
type Cache interface {
	// Get 返回键的值；键不存在或已过期时 ok 为 false。
	Get(ctx context.Context, key string) (value string, ok bool, err error)
	// Set 写入键（覆盖已有值）。
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	// CompareAndExpire 在键的当前值等于 value 时把过期时间重置为 ttl，返回是否重置。
	CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	// CompareAndDelete 在键的当前值等于 value 时删除键，返回是否删除。
	CompareAndDelete(ctx context.Context, key, value string) (bool, error)
	// Close 释放缓存连接；进程内实现无需清理。
	Close() error
}

const (
	// DriverMemory 使用仅在当前进程内共享的缓存。
	DriverMemory = "memory"
	// DriverRedis 使用多个副本共享的 Redis 缓存。
	DriverRedis = "redis"
)

// ErrInvalidTTL 表示 ttl 不大于 0。
var ErrInvalidTTL = errors.New("cache: ttl must be positive")

// Config 是缓存的配置。
type Config struct {
	Driver string
	// RedisURL 是 redis:// 或 rediss:// 地址（Driver 为 redis 时必填）。
	RedisURL string
}

// New 按配置创建缓存；Driver 为空时使用进程内实现。
func New(cfg Config) (Cache, error) {
	switch cfg.Driver {
	case "", DriverMemory:
		return NewMemory(), nil
	case DriverRedis:
		return NewRedis(cfg.RedisURL)
	}
	return nil, fmt.Errorf("cache: unknown driver %q", cfg.Driver)
}
