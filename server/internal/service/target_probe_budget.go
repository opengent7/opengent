package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	targetProbeRateLimitPerMinute = 20
	targetProbeMaxConcurrent      = 4
	targetProbeLeaseTTL           = 45 * time.Second
)

// TargetProbeBudget 统一约束租户级的沙箱/K8s 连接探测频率与并发槽位。
type TargetProbeBudget interface {
	Acquire(ctx context.Context, tenantID string) (release func(), err error)
}

type memoryTargetProbeBudget struct {
	limiter       ProbeLimiter
	maxConcurrent int
	mu            sync.Mutex
	inFlight      map[string]int
}

func newMemoryTargetProbeBudget(limiter ProbeLimiter, maxConcurrent int) *memoryTargetProbeBudget {
	if maxConcurrent <= 0 {
		maxConcurrent = targetProbeMaxConcurrent
	}
	return &memoryTargetProbeBudget{
		limiter:       limiter,
		maxConcurrent: maxConcurrent,
		inFlight:      map[string]int{},
	}
}

func (b *memoryTargetProbeBudget) Acquire(ctx context.Context, tenantID string) (func(), error) {
	b.mu.Lock()
	if b.inFlight[tenantID] >= b.maxConcurrent {
		b.mu.Unlock()
		return nil, errs.New(errs.CodeRateLimited, "too many concurrent connection checks; please wait for active checks to finish").
			WithDetails(map[string]any{"retry_after_seconds": 5})
	}
	b.inFlight[tenantID]++
	b.mu.Unlock()

	dec := func() {
		b.mu.Lock()
		if n := b.inFlight[tenantID] - 1; n <= 0 {
			delete(b.inFlight, tenantID)
		} else {
			b.inFlight[tenantID] = n
		}
		b.mu.Unlock()
	}

	ok, retry, err := b.limiter.AllowN(ctx, tenantID, 1)
	if err != nil {
		dec()
		return nil, fmt.Errorf("target connection probe rate limit: %w", err)
	}
	if !ok {
		dec()
		return nil, errs.New(errs.CodeRateLimited, "too many connection checks; please retry shortly").
			WithDetails(map[string]any{"retry_after_seconds": int(retry.Seconds()) + 1})
	}
	var once sync.Once
	return func() { once.Do(dec) }, nil
}

// PGTargetProbeBudget 基于 PostgreSQL 行锁与短租约实现多副本共享的租户探测频率与并发上限。
type PGTargetProbeBudget struct {
	store         Store
	clock         clock.Clock
	useDBTime     bool
	limit         int
	period        time.Duration
	maxConcurrent int
	leaseTTL      time.Duration
}

func NewPGTargetProbeBudget(s Store, clk clock.Clock) *PGTargetProbeBudget {
	return newPGTargetProbeBudget(s, clk, targetProbeRateLimitPerMinute, time.Minute, targetProbeMaxConcurrent, targetProbeLeaseTTL)
}

func newPGTargetProbeBudget(s Store, clk clock.Clock, limit int, period time.Duration, maxConcurrent int, leaseTTL time.Duration) *PGTargetProbeBudget {
	useDBTime := false
	if clk == nil {
		clk = clock.Real{}
		useDBTime = true
	} else if _, isReal := clk.(clock.Real); isReal {
		useDBTime = true
	}
	if limit <= 0 {
		limit = targetProbeRateLimitPerMinute
	}
	if period <= 0 {
		period = time.Minute
	}
	if maxConcurrent <= 0 {
		maxConcurrent = targetProbeMaxConcurrent
	}
	if leaseTTL <= 0 {
		leaseTTL = targetProbeLeaseTTL
	}
	return &PGTargetProbeBudget{
		store: s, clock: clk, useDBTime: useDBTime, limit: limit, period: period, maxConcurrent: maxConcurrent, leaseTTL: leaseTTL,
	}
}

func newProbeLeaseID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "tpl_" + hex.EncodeToString(b[:]), nil
}

func (b *PGTargetProbeBudget) Acquire(ctx context.Context, tenantID string) (func(), error) {
	leaseID, err := newProbeLeaseID()
	if err != nil {
		return nil, fmt.Errorf("generate target probe lease id: %w", err)
	}
	var (
		concurrencyLimited bool
		rateLimited        bool
		retry              time.Duration
	)
	err = b.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if err := q.EnsureTargetProbeBucket(ctx, sqlc.EnsureTargetProbeBucketParams{
			TenantID:    tenantID,
			WindowStart: ts(time.Unix(0, 0).UTC()),
		}); err != nil {
			return err
		}
		// 对该租户的配额桶行加锁，将跨副本的并发租约计数与频率窗口更新串行化；
		// 须在持锁后再单独查询 clock_timestamp()（PostgreSQL 的 now() 返回事务开始时间，会扣除等锁耗时），
		// 避免锁等待缩短新租约有效期或受副本时钟偏差影响。
		row, err := q.GetTargetProbeBucketForUpdate(ctx, tenantID)
		if err != nil {
			return err
		}
		now := b.clock.Now().UTC()
		if b.useDBTime {
			dbNow, err := q.GetDatabaseClockTimestamp(ctx)
			if err != nil {
				return err
			}
			if dbNow.Valid {
				now = dbNow.Time.UTC()
			}
		}
		if err := q.DeleteExpiredTargetProbeLeases(ctx, sqlc.DeleteExpiredTargetProbeLeasesParams{
			TenantID:  tenantID,
			ExpiresAt: ts(now),
		}); err != nil {
			return err
		}
		active, err := q.CountActiveTargetProbeLeases(ctx, sqlc.CountActiveTargetProbeLeasesParams{
			TenantID:  tenantID,
			ExpiresAt: ts(now),
		})
		if err != nil {
			return err
		}
		if int(active) >= b.maxConcurrent {
			concurrencyLimited = true
			return nil
		}
		if !row.WindowStart.Valid || now.Sub(row.WindowStart.Time) >= b.period {
			if err := q.UpsertTargetProbeBucket(ctx, sqlc.UpsertTargetProbeBucketParams{
				TenantID: tenantID, WindowStart: ts(now), UsedCount: 1, UpdatedAt: ts(now),
			}); err != nil {
				return err
			}
		} else if int(row.UsedCount)+1 > b.limit {
			retry = row.WindowStart.Time.Add(b.period).Sub(now)
			if retry < 0 {
				retry = 0
			}
			rateLimited = true
			return nil
		} else {
			if err := q.UpsertTargetProbeBucket(ctx, sqlc.UpsertTargetProbeBucketParams{
				TenantID: tenantID, WindowStart: row.WindowStart, UsedCount: row.UsedCount + 1, UpdatedAt: ts(now),
			}); err != nil {
				return err
			}
		}
		return q.InsertTargetProbeLease(ctx, sqlc.InsertTargetProbeLeaseParams{
			ID:        leaseID,
			TenantID:  tenantID,
			ExpiresAt: ts(now.Add(b.leaseTTL)),
		})
	})
	if err != nil {
		return nil, fmt.Errorf("target connection probe budget: %w", err)
	}
	if concurrencyLimited {
		return nil, errs.New(errs.CodeRateLimited, "too many concurrent connection checks; please wait for active checks to finish").
			WithDetails(map[string]any{"retry_after_seconds": 5})
	}
	if rateLimited {
		return nil, errs.New(errs.CodeRateLimited, "too many connection checks; please retry shortly").
			WithDetails(map[string]any{"retry_after_seconds": int(retry.Seconds()) + 1})
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = b.store.WithScope(rctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
				return q.DeleteTargetProbeLease(rctx, sqlc.DeleteTargetProbeLeaseParams{
					TenantID: tenantID,
					ID:       leaseID,
				})
			})
		})
	}, nil
}

func defaultTargetProbeBudget(clk clock.Clock) TargetProbeBudget {
	if clk == nil {
		clk = clock.Real{}
	}
	return newMemoryTargetProbeBudget(
		memoryProbeLimiter{mem: ratelimit.NewMemory(targetProbeRateLimitPerMinute, time.Minute, clk)},
		targetProbeMaxConcurrent,
	)
}
