package ratelimit

import (
	"context"
	"errors"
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
	pendingResetPruneLimit    = 64
)

var errResetOverflow = errors.New("ratelimit: pending reset table overflow")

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
	inFlight  bool
	done      chan struct{}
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

	pendingResetCount atomic.Int32
	overflowUntilNano atomic.Int64
	resetMu           sync.Mutex
	resetSeq          uint64
	pendingResets     map[string]*pendingResetEntry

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

func (s *Shared) releaseProbe(callGen uint64) {
	s.cbMu.Lock()
	if callGen == s.gen && s.probing {
		s.gen++
		s.probing = false
	}
	s.cbMu.Unlock()
}

func (s *Shared) inResetOverflow() bool {
	until := s.overflowUntilNano.Load()
	return until > 0 && s.clock.Now().UnixNano() < until
}

func (s *Shared) recordPendingReset(key string, now time.Time) (overflowed bool) {
	expiresAt := now.Add(s.period)
	expiresNano := expiresAt.UnixNano()

	s.resetMu.Lock()
	if until := s.overflowUntilNano.Load(); until > 0 && now.UnixNano() < until {
		if expiresNano > until {
			s.overflowUntilNano.Store(expiresNano)
		}
		s.resetMu.Unlock()
		return true
	}
	if s.pendingResets == nil {
		s.pendingResets = make(map[string]*pendingResetEntry)
	}
	if entry, exists := s.pendingResets[key]; exists {
		s.resetSeq++
		entry.seq = s.resetSeq
		if expiresAt.After(entry.expiresAt) {
			entry.expiresAt = expiresAt
		}
		s.resetMu.Unlock()
		return false
	}
	if len(s.pendingResets) >= maxPendingResets {
		inspected := 0
		for k, e := range s.pendingResets {
			inspected++
			if !e.inFlight && !now.Before(e.expiresAt) {
				delete(s.pendingResets, k)
			}
			if inspected >= pendingResetPruneLimit {
				break
			}
		}
		if len(s.pendingResets) >= maxPendingResets {
			if cur := s.overflowUntilNano.Load(); expiresNano > cur {
				s.overflowUntilNano.Store(expiresNano)
			}
			s.pendingResets = nil
			s.pendingResetCount.Store(0)
			s.resetMu.Unlock()
			return true
		}
	}
	s.resetSeq++
	s.pendingResets[key] = &pendingResetEntry{
		seq:       s.resetSeq,
		expiresAt: expiresAt,
	}
	s.pendingResetCount.Store(int32(len(s.pendingResets))) //nolint:gosec // bounded by maxPendingResets
	s.resetMu.Unlock()
	return false
}

func (s *Shared) flushPendingReset(ctx context.Context, key, fullKey string) (didRemoteReset bool, err error) {
	if s.pendingResetCount.Load() == 0 {
		if s.inResetOverflow() {
			return false, errResetOverflow
		}
		return false, nil
	}
	for {
		if s.inResetOverflow() {
			return didRemoteReset, errResetOverflow
		}
		now := s.clock.Now()
		s.resetMu.Lock()
		if s.inResetOverflow() {
			s.resetMu.Unlock()
			return didRemoteReset, errResetOverflow
		}
		entry, ok := s.pendingResets[key]
		if !ok {
			s.resetMu.Unlock()
			return didRemoteReset, nil
		}
		if entry.inFlight {
			waitCh := entry.done
			s.resetMu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return didRemoteReset, ctx.Err()
			}
		}
		if !now.Before(entry.expiresAt) {
			delete(s.pendingResets, key)
			s.pendingResetCount.Store(int32(len(s.pendingResets))) //nolint:gosec // bounded by maxPendingResets
			s.resetMu.Unlock()
			return didRemoteReset, nil
		}
		flushSeq := entry.seq
		doneCh := make(chan struct{})
		entry.inFlight = true
		entry.done = doneCh
		s.resetMu.Unlock()

		var (
			resetErr  error
			succeeded bool
		)
		func() {
			defer func() {
				s.resetMu.Lock()
				if cur, exists := s.pendingResets[key]; exists && cur == entry {
					entry.inFlight = false
					entry.done = nil
					if succeeded && entry.seq == flushSeq {
						delete(s.pendingResets, key)
						s.pendingResetCount.Store(int32(len(s.pendingResets))) //nolint:gosec // bounded by maxPendingResets
					}
				}
				s.resetMu.Unlock()
				close(doneCh)
			}()
			resetErr = s.store.WindowReset(ctx, fullKey)
			succeeded = resetErr == nil
		}()
		didRemoteReset = true
		if resetErr != nil {
			return didRemoteReset, resetErr
		}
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
	if s.inResetOverflow() {
		return s.fallback.AllowN(key, cost)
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
	if _, err := s.flushPendingReset(ctx, key, fk); err != nil {
		completed = true
		if errors.Is(err, errResetOverflow) {
			if isProbe {
				s.releaseProbe(gen)
			}
			return s.fallback.AllowN(key, cost)
		}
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
	if s.inResetOverflow() {
		return s.fallback.Blocked(key)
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
	if _, err := s.flushPendingReset(ctx, key, fk); err != nil {
		completed = true
		if errors.Is(err, errResetOverflow) {
			if isProbe {
				s.releaseProbe(gen)
			}
			return s.fallback.Blocked(key)
		}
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
	if s.recordPendingReset(key, s.clock.Now()) {
		return
	}
	gen, useRedis, isProbe := s.beginRedisCall()
	if !useRedis {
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
	flushed, err := s.flushPendingReset(ctx, key, s.fullKey(key))
	completed = true
	if err != nil {
		if errors.Is(err, errResetOverflow) {
			if isProbe {
				s.releaseProbe(gen)
			}
			return
		}
		s.endRedisCall(gen, false, isProbe)
		s.warnFallback("reset", err)
		return
	}
	if flushed {
		s.endRedisCall(gen, true, isProbe)
		return
	}
	if isProbe {
		s.releaseProbe(gen)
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
