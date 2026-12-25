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

	defaultKeyPrefix          = "og:rl"
	redisOpTimeout            = 100 * time.Millisecond
	redisCircuitFailThreshold = 3
	redisCircuitCooldown      = 5 * time.Second
	redisWarnMinInterval      = 30 * time.Second
)

type WindowStore interface {
	WindowAllow(ctx context.Context, key string, limit int, period time.Duration, cost int) (allowed bool, retry time.Duration, err error)
	WindowBlocked(ctx context.Context, key string, limit int) (blocked bool, retry time.Duration, err error)
	WindowReset(ctx context.Context, key string) error
}

type Config struct {
	Driver    string
	RedisURL  string
	KeyPrefix string
}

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

type Shared struct {
	store    WindowStore
	prefix   string
	limit    int
	period   time.Duration
	clock    clock.Clock
	logger   *slog.Logger
	fallback *Memory

	opTimeout     time.Duration
	failThreshold int
	cooldown      time.Duration

	cbMu        sync.Mutex
	consecutive int
	openUntil   time.Time
	probing     bool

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
		store:         store,
		prefix:        prefix,
		limit:         limit,
		period:        period,
		clock:         clk,
		logger:        logger,
		fallback:      NewMemory(limit, period, clk),
		opTimeout:     redisOpTimeout,
		failThreshold: redisCircuitFailThreshold,
		cooldown:      redisCircuitCooldown,
	}
}

func (s *Shared) effectiveOpTimeout() time.Duration {
	if s.opTimeout > 0 {
		return s.opTimeout
	}
	return redisOpTimeout
}

func (s *Shared) beginRedisCall() (useRedis, isProbe bool) {
	now := s.clock.Now()
	s.cbMu.Lock()
	if s.openUntil.IsZero() {
		s.cbMu.Unlock()
		return true, false
	}
	if now.Before(s.openUntil) {
		s.cbMu.Unlock()
		return false, false
	}
	if s.probing {
		s.cbMu.Unlock()
		return false, false
	}
	s.probing = true
	s.cbMu.Unlock()
	return true, true
}

func (s *Shared) endRedisCall(ok, isProbe bool) {
	s.cbMu.Lock()
	if ok {
		s.consecutive = 0
		s.openUntil = time.Time{}
		s.probing = false
		s.cbMu.Unlock()
		return
	}
	s.consecutive++
	threshold := s.failThreshold
	if threshold <= 0 {
		threshold = redisCircuitFailThreshold
	}
	cooldown := s.cooldown
	if cooldown <= 0 {
		cooldown = redisCircuitCooldown
	}
	if isProbe || s.consecutive >= threshold {
		s.openUntil = s.clock.Now().Add(cooldown)
	}
	if isProbe {
		s.probing = false
	}
	s.cbMu.Unlock()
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
	useRedis, isProbe := s.beginRedisCall()
	if !useRedis {
		return s.fallback.AllowN(key, cost)
	}
	completed := false
	defer func() {
		if !completed && isProbe {
			s.endRedisCall(false, true)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s.effectiveOpTimeout())
	defer cancel()
	allowed, retry, err := s.store.WindowAllow(ctx, s.fullKey(key), s.limit, s.period, cost)
	completed = true
	if err != nil {
		s.endRedisCall(false, isProbe)
		s.warnFallback("allow", err)
		return s.fallback.AllowN(key, cost)
	}
	s.endRedisCall(true, isProbe)
	return allowed, retry
}

func (s *Shared) Blocked(key string) (bool, time.Duration) {
	if s.limit <= 0 {
		return true, s.period
	}
	useRedis, isProbe := s.beginRedisCall()
	if !useRedis {
		return s.fallback.Blocked(key)
	}
	completed := false
	defer func() {
		if !completed && isProbe {
			s.endRedisCall(false, true)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s.effectiveOpTimeout())
	defer cancel()
	blocked, retry, err := s.store.WindowBlocked(ctx, s.fullKey(key), s.limit)
	completed = true
	if err != nil {
		s.endRedisCall(false, isProbe)
		s.warnFallback("blocked", err)
		return s.fallback.Blocked(key)
	}
	s.endRedisCall(true, isProbe)
	return blocked, retry
}

func (s *Shared) Reset(key string) {
	s.fallback.Reset(key)
	useRedis, isProbe := s.beginRedisCall()
	if !useRedis {
		return
	}
	completed := false
	defer func() {
		if !completed && isProbe {
			s.endRedisCall(false, true)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s.effectiveOpTimeout())
	defer cancel()
	err := s.store.WindowReset(ctx, s.fullKey(key))
	completed = true
	if err != nil {
		s.endRedisCall(false, isProbe)
		s.warnFallback("reset", err)
		return
	}
	s.endRedisCall(true, isProbe)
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
