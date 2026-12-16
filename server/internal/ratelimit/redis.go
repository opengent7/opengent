package ratelimit

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const (
	DriverMemory = cache.DriverMemory
	DriverRedis  = cache.DriverRedis

	defaultKeyPrefix     = "og:rl"
	redisOpTimeout       = 500 * time.Millisecond
	redisWarnMinInterval = 30 * time.Second
)

// WindowStore 是共享固定窗口限流后端抽象（由 internal/cache.Redis 实现，遵循 depguard 仅由 internal/cache 封装 Redis 客户端）。
type WindowStore interface {
	WindowAllow(ctx context.Context, key string, limit int, period time.Duration, cost int) (allowed bool, retry time.Duration, err error)
	WindowBlocked(ctx context.Context, key string, limit int) (blocked bool, retry time.Duration, err error)
	WindowReset(ctx context.Context, key string) error
}

// Config 控制限流器工厂的存储后端。Driver 为空或 memory 时使用进程内窗口；
// 为 redis 时所有限流器共享同一 Redis/Valkey 连接池，并在瞬断时自动降级到本地内存窗口。
type Config struct {
	Driver    string
	RedisURL  string
	KeyPrefix string
}

// Factory 复用单一共享缓存连接创建按命名空间隔离的固定窗口限流器。
type Factory struct {
	store  WindowStore
	closer func() error
	prefix string
	clock  clock.Clock
	logger *slog.Logger
}

func NewFactory(cfg Config, clk clock.Clock, logger *slog.Logger) (*Factory, error) {
	if clk == nil {
		clk = clock.Real{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	prefix := strings.TrimSpace(cfg.KeyPrefix)
	if prefix == "" {
		prefix = defaultKeyPrefix
	}
	switch cfg.Driver {
	case "", DriverMemory:
		return &Factory{prefix: prefix, clock: clk, logger: logger}, nil
	case DriverRedis:
		c, err := cache.New(cache.Config{Driver: cache.DriverRedis, RedisURL: cfg.RedisURL})
		if err != nil {
			return nil, err
		}
		ws, ok := c.(WindowStore)
		if !ok {
			_ = c.Close()
			return nil, fmt.Errorf("ratelimit: cache driver %q does not support shared rate-limit windows", cfg.Driver)
		}
		return &Factory{
			store:  ws,
			closer: c.Close,
			prefix: prefix,
			clock:  clk,
			logger: logger,
		}, nil
	default:
		return nil, fmt.Errorf("ratelimit: unknown driver %q", cfg.Driver)
	}
}

// NewFactoryFromCache 复用调用方已建立并负责关闭的 cache.Cache（例如 Gateway 的隧道归属 Redis 连接）。
// 当 c 不支持 WindowStore（例如内存缓存或 nil）时自动使用进程内限流器。
func NewFactoryFromCache(c cache.Cache, keyPrefix string, clk clock.Clock, logger *slog.Logger) *Factory {
	if clk == nil {
		clk = clock.Real{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	prefix := strings.TrimSpace(keyPrefix)
	if prefix == "" {
		prefix = defaultKeyPrefix
	}
	ws, _ := c.(WindowStore)
	return &Factory{store: ws, prefix: prefix, clock: clk, logger: logger}
}

func (f *Factory) New(namespace string, limit int, period time.Duration) Limiter {
	if f == nil || f.store == nil {
		var clk clock.Clock
		if f != nil {
			clk = f.clock
		}
		return NewMemory(limit, period, clk)
	}
	ns := strings.Trim(namespace, ":")
	prefix := f.prefix
	if ns != "" {
		prefix = prefix + ":" + ns
	}
	return NewShared(f.store, prefix, limit, period, f.clock, f.logger)
}

func (f *Factory) Close() error {
	if f == nil || f.closer == nil {
		return nil
	}
	return f.closer()
}

// Shared 是基于 WindowStore（如 Redis/Valkey Lua 脚本）的跨副本固定窗口限流器，后端异常时退化到本地内存窗口保可用。
type Shared struct {
	store    WindowStore
	prefix   string
	limit    int
	period   time.Duration
	clock    clock.Clock
	logger   *slog.Logger
	fallback *Memory

	warnMu   sync.Mutex
	lastWarn time.Time
}

func NewShared(
	store WindowStore,
	prefix string,
	limit int,
	period time.Duration,
	clk clock.Clock,
	logger *slog.Logger,
) *Shared {
	if clk == nil {
		clk = clock.Real{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(prefix) == "" {
		prefix = defaultKeyPrefix
	}
	return &Shared{
		store:    store,
		prefix:   prefix,
		limit:    limit,
		period:   period,
		clock:    clk,
		logger:   logger,
		fallback: NewMemory(limit, period, clk),
	}
}

func (s *Shared) fullKey(key string) string {
	return s.prefix + ":" + key
}

func (s *Shared) Allow(key string) (bool, time.Duration) {
	return s.AllowN(key, 1)
}

func (s *Shared) AllowN(key string, cost int) (bool, time.Duration) {
	if cost <= 0 {
		cost = 1
	}
	if s.limit <= 0 {
		return false, s.period
	}
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	allowed, retry, err := s.store.WindowAllow(ctx, s.fullKey(key), s.limit, s.period, cost)
	if err != nil {
		s.warnFallback("allow", err)
		return s.fallback.AllowN(key, cost)
	}
	return allowed, retry
}

func (s *Shared) Blocked(key string) (bool, time.Duration) {
	if s.limit <= 0 {
		return true, s.period
	}
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	blocked, retry, err := s.store.WindowBlocked(ctx, s.fullKey(key), s.limit)
	if err != nil {
		s.warnFallback("blocked", err)
		return s.fallback.Blocked(key)
	}
	return blocked, retry
}

func (s *Shared) Reset(key string) {
	s.fallback.Reset(key)
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	if err := s.store.WindowReset(ctx, s.fullKey(key)); err != nil {
		s.warnFallback("reset", err)
	}
}

func (s *Shared) warnFallback(op string, err error) {
	now := s.clock.Now()
	s.warnMu.Lock()
	shouldLog := s.lastWarn.IsZero() || now.Sub(s.lastWarn) >= redisWarnMinInterval
	if shouldLog {
		s.lastWarn = now
	}
	s.warnMu.Unlock()
	if shouldLog {
		s.logger.Warn("shared rate limiter unavailable; falling back to in-memory window",
			"prefix", s.prefix, "op", op, "error", err)
	}
}
