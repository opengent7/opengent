package gateway

import (
	"context"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

const (
	defaultBudgetCacheTTL = 15 * time.Second
	maxBudgetCacheEntries = 20_000
	budgetFetchTimeout    = 10 * time.Second
)

type BudgetLimit struct {
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
	MaxConcurrency    *int32
}

func (l BudgetLimit) hasSpendLimit() bool {
	return (l.BudgetUSDDaily != nil && *l.BudgetUSDDaily > 0) ||
		(l.BudgetUSDMonthly != nil && *l.BudgetUSDMonthly > 0) ||
		(l.BudgetTokensDaily != nil && *l.BudgetTokensDaily > 0)
}

type BudgetWindowUsage struct {
	USDDaily    float64
	USDMonthly  float64
	TokensDaily int64
}

type BudgetStore interface {
	GetProjectBudgetAndUsage(ctx context.Context, tenantID, projectID string, dayStart, monthStart time.Time) (BudgetLimit, BudgetWindowUsage, error)
	GetVirtualKeyUsageWindow(ctx context.Context, tenantID, virtualKeyID string, dayStart, monthStart time.Time) (BudgetWindowUsage, error)
}

type BudgetDecision struct {
	Allowed          bool
	Reason           string
	HTTPStatus       int
	ErrCode          errs.Code
	Message          string
	ThresholdWarning bool
	ThresholdScope   string
	Release          func()
}

type BudgetChecker interface {
	CheckAndAcquire(ctx context.Context, mc ModelCaller) (BudgetDecision, error)
	RecordSpend(tenantID, projectID, virtualKeyID string, usd float64, tokens int64)
}

type budgetCacheEntry struct {
	fetchedAt        time.Time
	dayKey           string
	monthKey         string
	limit            BudgetLimit
	base             BudgetWindowUsage
	deltaUSDDaily    float64
	deltaUSDMonthly  float64
	deltaTokensDaily int64
}

func (e *budgetCacheEntry) effectiveUsage() BudgetWindowUsage {
	return BudgetWindowUsage{
		USDDaily:    e.base.USDDaily + e.deltaUSDDaily,
		USDMonthly:  e.base.USDMonthly + e.deltaUSDMonthly,
		TokensDaily: e.base.TokensDaily + e.deltaTokensDaily,
	}
}

// BudgetGuard enforces per-virtual-key concurrency, per-virtual-key budgets, and per-project budgets
// with short-lived (~15s) UTC-day-aware caching plus optimistic in-memory spend accumulation.
// Note: Concurrency slots and optimistic spend deltas are tracked per Gateway replica in process memory
// (matching route.Registry account concurrency/RPM semantics); under N Gateway replicas, in-flight
// concurrency is enforced per replica and spend caches sync with PostgreSQL every cacheTTL.
type BudgetGuard struct {
	store    BudgetStore
	clock    clock.Clock
	cacheTTL time.Duration

	mu         sync.Mutex
	inflight   map[string]int32
	projCache  map[string]*budgetCacheEntry
	vkCache    map[string]*budgetCacheEntry
	projFlight singleflight.Group
	vkFlight   singleflight.Group
}

func NewBudgetGuard(store BudgetStore, clk clock.Clock) *BudgetGuard {
	return &BudgetGuard{
		store:     store,
		clock:     clk,
		cacheTTL:  defaultBudgetCacheTTL,
		inflight:  map[string]int32{},
		projCache: map[string]*budgetCacheEntry{},
		vkCache:   map[string]*budgetCacheEntry{},
	}
}

func (g *BudgetGuard) WithCacheTTL(ttl time.Duration) *BudgetGuard {
	if ttl > 0 {
		g.cacheTTL = ttl
	}
	return g
}

func (g *BudgetGuard) now() time.Time {
	if g.clock != nil {
		return g.clock.Now().UTC()
	}
	return time.Now().UTC()
}

func utcBudgetWindows(now time.Time) (dayStart, monthStart time.Time, dayKey, monthKey string) {
	u := now.UTC()
	dayStart = time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	monthStart = time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
	return dayStart, monthStart, dayStart.Format("2006-01-02"), monthStart.Format("2006-01")
}

const budgetWarnThresholdRatio = 0.80

func budgetNearThreshold(limit BudgetLimit, usage BudgetWindowUsage) bool {
	if limit.BudgetUSDDaily != nil && *limit.BudgetUSDDaily > 0 && usage.USDDaily >= *limit.BudgetUSDDaily*budgetWarnThresholdRatio {
		return true
	}
	if limit.BudgetUSDMonthly != nil && *limit.BudgetUSDMonthly > 0 && usage.USDMonthly >= *limit.BudgetUSDMonthly*budgetWarnThresholdRatio {
		return true
	}
	if limit.BudgetTokensDaily != nil && *limit.BudgetTokensDaily > 0 && float64(usage.TokensDaily) >= float64(*limit.BudgetTokensDaily)*budgetWarnThresholdRatio {
		return true
	}
	return false
}

func budgetExceeded(limit BudgetLimit, usage BudgetWindowUsage) bool {
	if limit.BudgetUSDDaily != nil && *limit.BudgetUSDDaily > 0 && usage.USDDaily >= *limit.BudgetUSDDaily {
		return true
	}
	if limit.BudgetUSDMonthly != nil && *limit.BudgetUSDMonthly > 0 && usage.USDMonthly >= *limit.BudgetUSDMonthly {
		return true
	}
	if limit.BudgetTokensDaily != nil && *limit.BudgetTokensDaily > 0 && usage.TokensDaily >= *limit.BudgetTokensDaily {
		return true
	}
	return false
}

func (g *BudgetGuard) CheckAndAcquire(ctx context.Context, mc ModelCaller) (BudgetDecision, error) {
	if g == nil {
		return BudgetDecision{Allowed: true, Release: func() {}}, nil
	}
	now := g.now()
	dayStart, monthStart, dayKey, monthKey := utcBudgetWindows(now)

	// 1. Check virtual key spend budget (only when the virtual key carries a budget limit).
	var thresholdWarning bool
	var thresholdScope string
	vkLimit := BudgetLimit{
		BudgetUSDDaily:    mc.BudgetUSDDaily,
		BudgetUSDMonthly:  mc.BudgetUSDMonthly,
		BudgetTokensDaily: mc.BudgetTokensDaily,
	}
	if mc.VirtualKeyID != "" && vkLimit.hasSpendLimit() && g.store != nil {
		usage, err := g.getVirtualKeyUsage(ctx, mc.TenantID, mc.VirtualKeyID, now, dayStart, monthStart, dayKey, monthKey)
		if err != nil {
			return BudgetDecision{}, err
		}
		if budgetExceeded(vkLimit, usage) {
			return BudgetDecision{
				Allowed:    false,
				Reason:     "virtual_key_budget_exceeded",
				HTTPStatus: 429,
				ErrCode:    errs.CodeQuotaExceeded,
				Message:    "model API key budget exceeded",
				Release:    func() {},
			}, nil
		}
		if budgetNearThreshold(vkLimit, usage) {
			thresholdWarning = true
			thresholdScope = "virtual_key"
		}
	}

	// 2. Check project spend budget (applies to both virtual keys and instance callers).
	if mc.TenantID != "" && mc.ProjectID != "" && g.store != nil {
		projLimit, projUsage, err := g.getProjectBudgetAndUsage(ctx, mc.TenantID, mc.ProjectID, now, dayStart, monthStart, dayKey, monthKey)
		if err != nil {
			return BudgetDecision{}, err
		}
		if projLimit.hasSpendLimit() && budgetExceeded(projLimit, projUsage) {
			return BudgetDecision{
				Allowed:    false,
				Reason:     "project_budget_exceeded",
				HTTPStatus: 429,
				ErrCode:    errs.CodeQuotaExceeded,
				Message:    "project LLM budget exceeded",
				Release:    func() {},
			}, nil
		}
		if !thresholdWarning && projLimit.hasSpendLimit() && budgetNearThreshold(projLimit, projUsage) {
			thresholdWarning = true
			thresholdScope = "project"
		}
	}

	// 3. Acquire per-virtual-key concurrency slot last so budget denials never hold slots.
	release := func() {}
	if mc.VirtualKeyID != "" && mc.MaxConcurrency != nil && *mc.MaxConcurrency > 0 {
		limit := *mc.MaxConcurrency
		g.mu.Lock()
		cur := g.inflight[mc.VirtualKeyID]
		if cur >= limit {
			g.mu.Unlock()
			return BudgetDecision{
				Allowed:    false,
				Reason:     "concurrency_exceeded",
				HTTPStatus: 429,
				ErrCode:    errs.CodeRateLimited,
				Message:    "model API key max concurrency exceeded",
				Release:    func() {},
			}, nil
		}
		g.inflight[mc.VirtualKeyID] = cur + 1
		g.mu.Unlock()
		var once sync.Once
		vkID := mc.VirtualKeyID
		release = func() {
			once.Do(func() {
				g.mu.Lock()
				if n := g.inflight[vkID]; n <= 1 {
					delete(g.inflight, vkID)
				} else {
					g.inflight[vkID] = n - 1
				}
				g.mu.Unlock()
			})
		}
	}

	return BudgetDecision{
		Allowed:          true,
		ThresholdWarning: thresholdWarning,
		ThresholdScope:   thresholdScope,
		Release:          release,
	}, nil
}

func (g *BudgetGuard) RecordSpend(tenantID, projectID, virtualKeyID string, usd float64, tokens int64) {
	if g == nil || (usd <= 0 && tokens <= 0) {
		return
	}
	_, _, dayKey, monthKey := utcBudgetWindows(g.now())
	g.mu.Lock()
	defer g.mu.Unlock()
	if tenantID != "" && projectID != "" {
		if e := g.projCache[tenantID+"|"+projectID]; e != nil {
			if e.dayKey == dayKey {
				e.deltaUSDDaily += usd
				e.deltaTokensDaily += tokens
			}
			if e.monthKey == monthKey {
				e.deltaUSDMonthly += usd
			}
		}
	}
	if tenantID != "" && virtualKeyID != "" {
		if e := g.vkCache[tenantID+"|"+virtualKeyID]; e != nil {
			if e.dayKey == dayKey {
				e.deltaUSDDaily += usd
				e.deltaTokensDaily += tokens
			}
			if e.monthKey == monthKey {
				e.deltaUSDMonthly += usd
			}
		}
	}
}

type projectBudgetResult struct {
	limit BudgetLimit
	usage BudgetWindowUsage
}

func (g *BudgetGuard) getProjectBudgetAndUsage(ctx context.Context, tenantID, projectID string, now, dayStart, monthStart time.Time, dayKey, monthKey string) (BudgetLimit, BudgetWindowUsage, error) {
	key := tenantID + "|" + projectID
	g.mu.Lock()
	if e, ok := g.projCache[key]; ok && e.dayKey == dayKey && e.monthKey == monthKey && now.Sub(e.fetchedAt) < g.cacheTTL {
		lim, usage := e.limit, e.effectiveUsage()
		g.mu.Unlock()
		return lim, usage, nil
	}
	g.mu.Unlock()

	flightKey := key + "|" + dayKey + "|" + monthKey
	ch := g.projFlight.DoChan(flightKey, func() (any, error) {
		// Re-check cache in case a sibling populated it just before we entered singleflight.
		g.mu.Lock()
		if e, ok := g.projCache[key]; ok && e.dayKey == dayKey && e.monthKey == monthKey && g.clock.Now().UTC().Sub(e.fetchedAt) < g.cacheTTL {
			res := projectBudgetResult{limit: e.limit, usage: e.effectiveUsage()}
			g.mu.Unlock()
			return res, nil
		}
		g.mu.Unlock()

		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budgetFetchTimeout)
		defer cancel()
		lim, usage, err := g.store.GetProjectBudgetAndUsage(fetchCtx, tenantID, projectID, dayStart, monthStart)
		if err != nil {
			return nil, err
		}
		fetchedAt := g.clock.Now().UTC()
		g.mu.Lock()
		if len(g.projCache) >= maxBudgetCacheEntries {
			g.projCache = map[string]*budgetCacheEntry{}
		}
		g.projCache[key] = &budgetCacheEntry{
			fetchedAt: fetchedAt,
			dayKey:    dayKey,
			monthKey:  monthKey,
			limit:     lim,
			base:      usage,
		}
		g.mu.Unlock()
		return projectBudgetResult{limit: lim, usage: usage}, nil
	})
	select {
	case <-ctx.Done():
		return BudgetLimit{}, BudgetWindowUsage{}, ctx.Err()
	case r := <-ch:
		if r.Err != nil {
			return BudgetLimit{}, BudgetWindowUsage{}, r.Err
		}
		res := r.Val.(projectBudgetResult)
		return res.limit, res.usage, nil
	}
}

func (g *BudgetGuard) getVirtualKeyUsage(ctx context.Context, tenantID, virtualKeyID string, now, dayStart, monthStart time.Time, dayKey, monthKey string) (BudgetWindowUsage, error) {
	key := tenantID + "|" + virtualKeyID
	g.mu.Lock()
	if e, ok := g.vkCache[key]; ok && e.dayKey == dayKey && e.monthKey == monthKey && now.Sub(e.fetchedAt) < g.cacheTTL {
		usage := e.effectiveUsage()
		g.mu.Unlock()
		return usage, nil
	}
	g.mu.Unlock()

	flightKey := key + "|" + dayKey + "|" + monthKey
	ch := g.vkFlight.DoChan(flightKey, func() (any, error) {
		g.mu.Lock()
		if e, ok := g.vkCache[key]; ok && e.dayKey == dayKey && e.monthKey == monthKey && g.clock.Now().UTC().Sub(e.fetchedAt) < g.cacheTTL {
			usage := e.effectiveUsage()
			g.mu.Unlock()
			return usage, nil
		}
		g.mu.Unlock()

		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budgetFetchTimeout)
		defer cancel()
		usage, err := g.store.GetVirtualKeyUsageWindow(fetchCtx, tenantID, virtualKeyID, dayStart, monthStart)
		if err != nil {
			return nil, err
		}
		fetchedAt := g.clock.Now().UTC()
		g.mu.Lock()
		if len(g.vkCache) >= maxBudgetCacheEntries {
			g.vkCache = map[string]*budgetCacheEntry{}
		}
		g.vkCache[key] = &budgetCacheEntry{
			fetchedAt: fetchedAt,
			dayKey:    dayKey,
			monthKey:  monthKey,
			base:      usage,
		}
		g.mu.Unlock()
		return usage, nil
	})
	select {
	case <-ctx.Done():
		return BudgetWindowUsage{}, ctx.Err()
	case r := <-ch:
		if r.Err != nil {
			return BudgetWindowUsage{}, r.Err
		}
		return r.Val.(BudgetWindowUsage), nil
	}
}
