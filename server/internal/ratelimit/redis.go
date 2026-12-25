package ratelimit

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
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
	maxPendingResets          = 4096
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

type pendingResetEntry struct {
	seq       uint64
	expiresAt time.Time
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
	gen         uint64
	consecutive int
	openUntil   time.Time
	probing     bool

	resetSeq          atomic.Uint64
	pendingResetCount atomic.Int32
	resetMu           sync.Mutex
	pendingResets     map[string]pendingResetEntry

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

func (s *Shared) beginRedisCall() (gen uint64, useRedis, isProbe bool) {
	now := s.clock.Now()
	s.cbMu.Lock()
	if s.openUntil.IsZero() {
		gen = s.gen
		s.cbMu.Unlock()
		return gen, true, false
	}
	if now.Before(s.openUntil) || s.probing {
		s.cbMu.Unlock()
		return 0, false, false
	}
	s.gen++
	s.probing = true
	gen = s.gen
	s.cbMu.Unlock()
	return gen, true, true
}

func (s *Shared) endRedisCall(callGen uint64, ok, isProbe bool) {
	s.cbMu.Lock()
	if callGen != s.gen {
		s.cbMu.Unlock()
		return
	}
	if ok {
		if isProbe {
			s.gen++
			s.openUntil = time.Time{}
			s.probing = false
		}
		s.consecutive = 0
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
		s.gen++
		s.openUntil = s.clock.Now().Add(cooldown)
		s.probing = false
	}
	s.cbMu.Unlock()
}

func (s *Shared) markPendingReset(key string, seq uint64, now time.Time) {
	s.resetMu.Lock()
	if s.pendingResets == nil {
		s.pendingResets = make(map[string]pendingResetEntry)
	}
	if cur, ok := s.pendingResets[key]; ok && cur.seq > seq {
		s.resetMu.Unlock()
		return
	}
	if _, exists := s.pendingResets[key]; !exists && len(s.pendingResets) >= maxPendingResets {
		for k, e := range s.pendingResets {
			if !now.Before(e.expiresAt) {
				delete(s.pendingResets, k)
			}
		}
		if len(s.pendingResets) >= maxPendingResets {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, e := range s.pendingResets {
				if first || e.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = e.expiresAt
					first = false
				}
			}
			if !first {
				delete(s.pendingResets, oldestKey)
			}
		}
	}
	s.pendingResets[key] = pendingResetEntry{
		seq:       seq,
		expiresAt: now.Add(s.period),
	}
	s.pendingResetCount.Store(int32(len(s.pendingResets))) //nolint:gosec // bounded by maxPendingResets
	s.resetMu.Unlock()
}

func (s *Shared) lookupPendingReset(key string, now time.Time) (uint64, bool) {
	if s.pendingResetCount.Load() == 0 {
		return 0, false
	}
	s.resetMu.Lock()
	entry, ok := s.pendingResets[key]
	if !ok {
		s.resetMu.Unlock()
		return 0, false
	}
	if !now.Before(entry.expiresAt) {
		delete(s.pendingResets, key)
		s.pendingResetCount.Store(int32(len(s.pendingResets))) //nolint:gosec // bounded by maxPendingResets
		s.resetMu.Unlock()
		return 0, false
	}
	s.resetMu.Unlock()
	return entry.seq, true
}

func (s *Shared) clearPendingReset(key string, seq uint64) {
	if s.pendingResetCount.Load() == 0 {
		return
	}
	s.resetMu.Lock()
	if cur, ok := s.pendingResets[key]; ok && cur.seq <= seq {
		delete(s.pendingResets, key)
		s.pendingResetCount.Store(int32(len(s.pendingResets))) //nolint:gosec // bounded by maxPendingResets
	}
	s.resetMu.Unlock()
}

func (s *Shared) flushPendingReset(ctx context.Context, key, fullKey string) error {
	seq, pending := s.lookupPendingReset(key, s.clock.Now())
	if !pending {
		return nil
	}
	if err := s.store.WindowReset(ctx, fullKey); err != nil {
		return err
	}
	s.clearPendingReset(key, seq)
	return nil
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
	gen, useRedis, isProbe := s.beginRedisCall()
	if !useRedis {
		return s.fallback.AllowN(key, cost)
	}
	completed := false
	defer func() {
		if !completed && isProbe {
			s.endRedisCall(gen, false, true)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s.effectiveOpTimeout())
	defer cancel()
	fk := s.fullKey(key)
	if err := s.flushPendingReset(ctx, key, fk); err != nil {
		completed = true
		s.endRedisCall(gen, false, isProbe)
		s.warnFallback("reset", err)
		return s.fallback.AllowN(key, cost)
	}
	allowed, retry, err := s.store.WindowAllow(ctx, fk, s.limit, s.period, cost)
	completed = true
	if err != nil {
		s.endRedisCall(gen, false, isProbe)
		s.warnFallback("allow", err)
		return s.fallback.AllowN(key, cost)
	}
	s.endRedisCall(gen, true, isProbe)
	return allowed, retry
}

func (s *Shared) Blocked(key string) (bool, time.Duration) {
	if s.limit <= 0 {
		return true, s.period
	}
	gen, useRedis, isProbe := s.beginRedisCall()
	if !useRedis {
		return s.fallback.Blocked(key)
	}
	completed := false
	defer func() {
		if !completed && isProbe {
			s.endRedisCall(gen, false, true)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s.effectiveOpTimeout())
	defer cancel()
	fk := s.fullKey(key)
	if err := s.flushPendingReset(ctx, key, fk); err != nil {
		completed = true
		s.endRedisCall(gen, false, isProbe)
		s.warnFallback("reset", err)
		return s.fallback.Blocked(key)
	}
	blocked, retry, err := s.store.WindowBlocked(ctx, fk, s.limit)
	completed = true
	if err != nil {
		s.endRedisCall(gen, false, isProbe)
		s.warnFallback("blocked", err)
		return s.fallback.Blocked(key)
	}
	s.endRedisCall(gen, true, isProbe)
	return blocked, retry
}

func (s *Shared) Reset(key string) {
	s.fallback.Reset(key)
	seq := s.resetSeq.Add(1)
	gen, useRedis, isProbe := s.beginRedisCall()
	if !useRedis {
		s.markPendingReset(key, seq, s.clock.Now())
		return
	}
	completed := false
	defer func() {
		if !completed && isProbe {
			s.endRedisCall(gen, false, true)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s.effectiveOpTimeout())
	defer cancel()
	err := s.store.WindowReset(ctx, s.fullKey(key))
	completed = true
	if err != nil {
		s.markPendingReset(key, seq, s.clock.Now())
		s.endRedisCall(gen, false, isProbe)
		s.warnFallback("reset", err)
		return
	}
	s.clearPendingReset(key, seq)
	s.endRedisCall(gen, true, isProbe)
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
