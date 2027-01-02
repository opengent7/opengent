package cache

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type Cache interface {
	Get(ctx context.Context, key string) (value string, ok bool, err error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	CompareAndDelete(ctx context.Context, key, value string) (bool, error)
	Close() error
}

const (
	DriverMemory = "memory"
	DriverRedis  = "redis"
)

var ErrInvalidTTL = errors.New("cache: ttl must be positive")

type Config struct {
	Driver   string
	RedisURL string
}

func New(cfg Config) (Cache, error) {
	switch cfg.Driver {
	case "", DriverMemory:
		return NewMemory(), nil
	case DriverRedis:
		return NewRedis(cfg.RedisURL)
	}
	return nil, fmt.Errorf("cache: unknown driver %q", cfg.Driver)
}
