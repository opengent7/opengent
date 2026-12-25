package service

import (
	"maps"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	defaultModelGatewayCacheTTL        = 5 * time.Second
	defaultModelGatewayCacheMaxEntries = 2048
	modelGatewayCacheFetchTimeout      = 15 * time.Second
)

type modelGatewayCacheBus struct {
	globalEpoch  atomic.Uint64
	tenantEpochs sync.Map

	regMu      sync.Mutex
	registered []weak.Pointer[CredentialService]
}

var gatewayCacheBus = &modelGatewayCacheBus{}

func (b *modelGatewayCacheBus) register(s *CredentialService) {
	if s == nil {
		return
	}
	b.regMu.Lock()
	defer b.regMu.Unlock()
	if len(b.registered) >= 32 {
		live := b.registered[:0]
		for _, wp := range b.registered {
			if wp.Value() != nil {
				live = append(live, wp)
			}
		}
		clear(b.registered[len(live):])
		b.registered = live
	}
	b.registered = append(b.registered, weak.Make(s))
}

func (b *modelGatewayCacheBus) tenantCounter(tenantID string) *atomic.Uint64 {
	if v, ok := b.tenantEpochs.Load(tenantID); ok {
		return v.(*atomic.Uint64)
	}
	c := &atomic.Uint64{}
	actual, _ := b.tenantEpochs.LoadOrStore(tenantID, c)
	return actual.(*atomic.Uint64)
}

func (b *modelGatewayCacheBus) epochs(tenantID string) (uint64, uint64) {
	g := b.globalEpoch.Load()
	if tenantID == "" {
		return g, 0
	}
	if v, ok := b.tenantEpochs.Load(tenantID); ok {
		return g, v.(*atomic.Uint64).Load()
	}
	return g, 0
}

func (b *modelGatewayCacheBus) notify(tenantID string) {
	if tenantID == "" {
		b.globalEpoch.Add(1)
	} else {
		b.tenantCounter(tenantID).Add(1)
	}
	b.regMu.Lock()
	live := b.registered[:0]
	var targets []*CredentialService
	for _, wp := range b.registered {
		if svc := wp.Value(); svc != nil {
			live = append(live, wp)
			targets = append(targets, svc)
		}
	}
	clear(b.registered[len(live):])
	b.registered = live
	b.regMu.Unlock()

	for _, svc := range targets {
		if tenantID == "" {
			svc.InvalidateAll()
		} else {
			svc.InvalidateTenant(tenantID)
		}
	}
}

func notifyModelGatewayConfigChanged(tenantID string) {
	gatewayCacheBus.notify(tenantID)
}

func InvalidateModelGatewayCache(tenantID string) {
	gatewayCacheBus.notify(tenantID)
}

type modelRouteCacheKey struct {
	tenantID  string
	projectID string
	model     string
}

type routeCacheEntry struct {
	route       gateway.ModelRoute
	expiresAt   time.Time
	globalEpoch uint64
	tenantEpoch uint64
}

type modelCredCacheKey struct {
	tenantID        string
	providerID      string
	accountID       string
	hasExpectedTime bool
	expectedUnixNS  int64
}

type credCacheEntry struct {
	secretBytes      []byte
	boundDestination string
	secretID         string
	secretUpdatedAt  time.Time
	providerUpdated  time.Time
	expiresAt        time.Time
	globalEpoch      uint64
	tenantEpoch      uint64
}

func (e *credCacheEntry) zeroize() {
	if e == nil {
		return
	}
	clear(e.secretBytes)
	e.secretBytes = nil
}

type providerCredCacheKey struct {
	tenantID   string
	providerID string
}

type providerCredCacheEntry struct {
	allowedProjectIDs    []string
	keyAllowedProjectIDs []string
	baseURL              *url.URL
	bearer               bool
	keyBytes             []byte
	expiresAt            time.Time
	globalEpoch          uint64
	tenantEpoch          uint64
}

func (e *providerCredCacheEntry) zeroize() {
	if e == nil {
		return
	}
	clear(e.keyBytes)
	e.keyBytes = nil
}

func (s *CredentialService) effectiveCacheTTL() time.Duration {
	if s.cacheTTL < 0 {
		return 0
	}
	if s.cacheTTL == 0 {
		return defaultModelGatewayCacheTTL
	}
	return s.cacheTTL
}

func (s *CredentialService) effectiveCacheMaxEntries() int {
	if s.cacheMaxEntries <= 0 {
		return defaultModelGatewayCacheMaxEntries
	}
	return s.cacheMaxEntries
}

func (s *CredentialService) now() time.Time {
	if s.clk != nil {
		return s.clk.Now()
	}
	return time.Now()
}

func (s *CredentialService) InvalidateAll() {
	if s == nil {
		return
	}
	s.routeMu.Lock()
	clear(s.routeCache)
	s.routeMu.Unlock()

	s.credMu.Lock()
	for k, e := range s.credCache {
		e.zeroize()
		delete(s.credCache, k)
	}
	s.credMu.Unlock()

	s.provCredMu.Lock()
	for k, e := range s.provCredCache {
		e.zeroize()
		delete(s.provCredCache, k)
	}
	s.provCredMu.Unlock()
}

func (s *CredentialService) InvalidateTenant(tenantID string) {
	if s == nil {
		return
	}
	if tenantID == "" {
		s.InvalidateAll()
		return
	}
	s.routeMu.Lock()
	for k := range s.routeCache {
		if k.tenantID == tenantID {
			delete(s.routeCache, k)
		}
	}
	s.routeMu.Unlock()

	s.credMu.Lock()
	for k, e := range s.credCache {
		if k.tenantID == tenantID {
			e.zeroize()
			delete(s.credCache, k)
		}
	}
	s.credMu.Unlock()

	s.provCredMu.Lock()
	for k, e := range s.provCredCache {
		if k.tenantID == tenantID {
			e.zeroize()
			delete(s.provCredCache, k)
		}
	}
	s.provCredMu.Unlock()
}

func (s *CredentialService) InvalidateCredential(tenantID, providerID, accountID string) {
	if s == nil {
		return
	}
	s.credMu.Lock()
	for k, e := range s.credCache {
		if k.tenantID == tenantID && k.providerID == providerID && (accountID == "" || k.accountID == accountID) {
			e.zeroize()
			delete(s.credCache, k)
		}
	}
	s.credMu.Unlock()

	if accountID == "" {
		s.provCredMu.Lock()
		k := providerCredCacheKey{tenantID: tenantID, providerID: providerID}
		if e, ok := s.provCredCache[k]; ok {
			e.zeroize()
			delete(s.provCredCache, k)
		}
		s.provCredMu.Unlock()
	}
}

func (s *CredentialService) Close() error {
	s.InvalidateAll()
	return nil
}

func (s *CredentialService) getCachedRoute(key modelRouteCacheKey, now time.Time) (gateway.ModelRoute, bool) {
	curGlobal, curTenant := gatewayCacheBus.epochs(key.tenantID)
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	e, ok := s.routeCache[key]
	if !ok {
		return gateway.ModelRoute{}, false
	}
	if !now.Before(e.expiresAt) || e.globalEpoch != curGlobal || e.tenantEpoch != curTenant {
		delete(s.routeCache, key)
		return gateway.ModelRoute{}, false
	}
	return cloneModelRoute(e.route), true
}

func (s *CredentialService) putCachedRoute(key modelRouteCacheKey, rt gateway.ModelRoute, now time.Time, ttl time.Duration, genGlobal, genTenant uint64) {
	curGlobal, curTenant := gatewayCacheBus.epochs(key.tenantID)
	if curGlobal != genGlobal || curTenant != genTenant {
		return
	}
	maxEntries := s.effectiveCacheMaxEntries()
	cloned := cloneModelRoute(rt)

	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if gNow, tNow := gatewayCacheBus.epochs(key.tenantID); gNow != genGlobal || tNow != genTenant {
		return
	}
	if s.routeCache == nil {
		s.routeCache = make(map[modelRouteCacheKey]*routeCacheEntry)
	}
	if len(s.routeCache) >= maxEntries {
		for k, e := range s.routeCache {
			if !now.Before(e.expiresAt) {
				delete(s.routeCache, k)
			}
		}
		if len(s.routeCache) >= maxEntries {
			var oldestKey modelRouteCacheKey
			var oldestExp time.Time
			first := true
			for k, e := range s.routeCache {
				if first || e.expiresAt.Before(oldestExp) {
					oldestKey, oldestExp, first = k, e.expiresAt, false
				}
			}
			if !first {
				delete(s.routeCache, oldestKey)
			}
		}
	}
	s.routeCache[key] = &routeCacheEntry{
		route:       cloned,
		expiresAt:   now.Add(ttl),
		globalEpoch: genGlobal,
		tenantEpoch: genTenant,
	}
}

func (s *CredentialService) getCachedCred(key modelCredCacheKey, now time.Time) (string, string, string, time.Time, time.Time, bool) {
	curGlobal, curTenant := gatewayCacheBus.epochs(key.tenantID)
	s.credMu.Lock()
	defer s.credMu.Unlock()
	e, ok := s.credCache[key]
	if !ok {
		return "", "", "", time.Time{}, time.Time{}, false
	}
	if !now.Before(e.expiresAt) || e.globalEpoch != curGlobal || e.tenantEpoch != curTenant {
		e.zeroize()
		delete(s.credCache, key)
		return "", "", "", time.Time{}, time.Time{}, false
	}
	return string(e.secretBytes), e.boundDestination, e.secretID, e.secretUpdatedAt, e.providerUpdated, true
}

func (s *CredentialService) putCachedCred(
	key modelCredCacheKey,
	secretBytes []byte,
	boundDest, secretID string,
	secretUpdatedAt, providerUpdated time.Time,
	now time.Time,
	ttl time.Duration,
	genGlobal, genTenant uint64,
) {
	curGlobal, curTenant := gatewayCacheBus.epochs(key.tenantID)
	if curGlobal != genGlobal || curTenant != genTenant {
		return
	}
	maxEntries := s.effectiveCacheMaxEntries()
	copied := make([]byte, len(secretBytes))
	copy(copied, secretBytes)

	s.credMu.Lock()
	defer s.credMu.Unlock()
	if gNow, tNow := gatewayCacheBus.epochs(key.tenantID); gNow != genGlobal || tNow != genTenant {
		clear(copied)
		return
	}
	if s.credCache == nil {
		s.credCache = make(map[modelCredCacheKey]*credCacheEntry)
	}
	if old, exists := s.credCache[key]; exists {
		old.zeroize()
		delete(s.credCache, key)
	}
	if len(s.credCache) >= maxEntries {
		for k, e := range s.credCache {
			if !now.Before(e.expiresAt) {
				e.zeroize()
				delete(s.credCache, k)
			}
		}
		if len(s.credCache) >= maxEntries {
			var oldestKey modelCredCacheKey
			var oldestExp time.Time
			first := true
			for k, e := range s.credCache {
				if first || e.expiresAt.Before(oldestExp) {
					oldestKey, oldestExp, first = k, e.expiresAt, false
				}
			}
			if !first {
				s.credCache[oldestKey].zeroize()
				delete(s.credCache, oldestKey)
			}
		}
	}
	s.credCache[key] = &credCacheEntry{
		secretBytes:      copied,
		boundDestination: boundDest,
		secretID:         secretID,
		secretUpdatedAt:  secretUpdatedAt,
		providerUpdated:  providerUpdated,
		expiresAt:        now.Add(ttl),
		globalEpoch:      genGlobal,
		tenantEpoch:      genTenant,
	}
}

func (s *CredentialService) getCachedProviderCred(key providerCredCacheKey, now time.Time) (allowedProjectIDs, keyAllowedProjectIDs []string, baseURL *url.URL, bearer bool, keyVal string, ok bool) {
	curGlobal, curTenant := gatewayCacheBus.epochs(key.tenantID)
	s.provCredMu.Lock()
	defer s.provCredMu.Unlock()
	e, found := s.provCredCache[key]
	if !found {
		return nil, nil, nil, false, "", false
	}
	if !now.Before(e.expiresAt) || e.globalEpoch != curGlobal || e.tenantEpoch != curTenant {
		e.zeroize()
		delete(s.provCredCache, key)
		return nil, nil, nil, false, "", false
	}
	return e.allowedProjectIDs, e.keyAllowedProjectIDs, cloneURL(e.baseURL), e.bearer, string(e.keyBytes), true
}

func (s *CredentialService) putCachedProviderCred(
	key providerCredCacheKey,
	allowedProjectIDs, keyAllowedProjectIDs []string,
	baseURL *url.URL,
	bearer bool,
	keyBytes []byte,
	now time.Time,
	ttl time.Duration,
	genGlobal, genTenant uint64,
) {
	curGlobal, curTenant := gatewayCacheBus.epochs(key.tenantID)
	if curGlobal != genGlobal || curTenant != genTenant {
		return
	}
	maxEntries := s.effectiveCacheMaxEntries()
	copied := make([]byte, len(keyBytes))
	copy(copied, keyBytes)

	s.provCredMu.Lock()
	defer s.provCredMu.Unlock()
	if gNow, tNow := gatewayCacheBus.epochs(key.tenantID); gNow != genGlobal || tNow != genTenant {
		clear(copied)
		return
	}
	if s.provCredCache == nil {
		s.provCredCache = make(map[providerCredCacheKey]*providerCredCacheEntry)
	}
	if old, exists := s.provCredCache[key]; exists {
		old.zeroize()
		delete(s.provCredCache, key)
	}
	if len(s.provCredCache) >= maxEntries {
		for k, e := range s.provCredCache {
			if !now.Before(e.expiresAt) {
				e.zeroize()
				delete(s.provCredCache, k)
			}
		}
		if len(s.provCredCache) >= maxEntries {
			var oldestKey providerCredCacheKey
			var oldestExp time.Time
			first := true
			for k, e := range s.provCredCache {
				if first || e.expiresAt.Before(oldestExp) {
					oldestKey, oldestExp, first = k, e.expiresAt, false
				}
			}
			if !first {
				s.provCredCache[oldestKey].zeroize()
				delete(s.provCredCache, oldestKey)
			}
		}
	}
	s.provCredCache[key] = &providerCredCacheEntry{
		allowedProjectIDs:    slices.Clone(allowedProjectIDs),
		keyAllowedProjectIDs: slices.Clone(keyAllowedProjectIDs),
		baseURL:              cloneURL(baseURL),
		bearer:               bearer,
		keyBytes:             copied,
		expiresAt:            now.Add(ttl),
		globalEpoch:          genGlobal,
		tenantEpoch:          genTenant,
	}
}

func cloneURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	cp := *u
	if u.User != nil {
		ui := *u.User
		cp.User = &ui
	}
	return &cp
}

func cloneCloudConfig(c domain.UpstreamCloudConfig) domain.UpstreamCloudConfig {
	if c.PluginOptions != nil {
		c.PluginOptions = maps.Clone(c.PluginOptions)
	}
	return c
}

func cloneModelRoute(in gateway.ModelRoute) gateway.ModelRoute {
	out := in
	if in.Members != nil {
		out.Members = make([]route.Member, len(in.Members))
		for i, m := range in.Members {
			if m.Accounts != nil {
				m.Accounts = slices.Clone(m.Accounts)
			}
			if m.AccountLimits != nil {
				m.AccountLimits = maps.Clone(m.AccountLimits)
			}
			if m.AccountQuotas != nil {
				m.AccountQuotas = maps.Clone(m.AccountQuotas)
			}
			out.Members[i] = m
		}
	}
	if in.MemberIndexes != nil {
		out.MemberIndexes = slices.Clone(in.MemberIndexes)
	}
	if in.BaseURLs != nil {
		out.BaseURLs = make(map[string]*url.URL, len(in.BaseURLs))
		for k, v := range in.BaseURLs {
			out.BaseURLs[k] = cloneURL(v)
		}
	}
	if in.ProviderURLs != nil {
		out.ProviderURLs = make(map[string]map[wire.Protocol]gateway.ResolvedUpstreamURL, len(in.ProviderURLs))
		for pid, byProto := range in.ProviderURLs {
			cpProto := make(map[wire.Protocol]gateway.ResolvedUpstreamURL, len(byProto))
			for wp, res := range byProto {
				res.URL = cloneURL(res.URL)
				res.CloudConfig = cloneCloudConfig(res.CloudConfig)
				cpProto[wp] = res
			}
			out.ProviderURLs[pid] = cpProto
		}
	}
	if in.ProviderUpdatedAt != nil {
		out.ProviderUpdatedAt = maps.Clone(in.ProviderUpdatedAt)
	}
	if in.AccountLimits != nil {
		out.AccountLimits = make(map[string]domain.AccountLimits, len(in.AccountLimits))
		for k, l := range in.AccountLimits {
			if l.MaxConcurrency != nil {
				v := *l.MaxConcurrency
				l.MaxConcurrency = &v
			}
			if l.MaxRPM != nil {
				v := *l.MaxRPM
				l.MaxRPM = &v
			}
			out.AccountLimits[k] = l
		}
	}
	if in.AccountMeta != nil {
		out.AccountMeta = make(map[string]gateway.AccountRouteMeta, len(in.AccountMeta))
		for k, m := range in.AccountMeta {
			if m.TokenExpiresAt != nil {
				t := *m.TokenExpiresAt
				m.TokenExpiresAt = &t
			}
			out.AccountMeta[k] = m
		}
	}
	if in.Prices != nil {
		out.Prices = make([]*gateway.ModelPriceSnapshot, len(in.Prices))
		for i, p := range in.Prices {
			if p != nil {
				cp := *p
				out.Prices[i] = &cp
			}
		}
	}
	if in.Skipped != nil {
		out.Skipped = slices.Clone(in.Skipped)
	}
	if in.Policies != nil {
		out.Policies = slices.Clone(in.Policies)
	}
	if in.DecisionTarget != nil {
		dt := *in.DecisionTarget
		dt.BaseURL = cloneURL(dt.BaseURL)
		dt.CloudConfig = cloneCloudConfig(dt.CloudConfig)
		if dt.Accounts != nil {
			dt.Accounts = slices.Clone(dt.Accounts)
		}
		if dt.Hints != nil {
			dt.Hints = slices.Clone(dt.Hints)
		}
		if dt.Price != nil {
			cp := *dt.Price
			dt.Price = &cp
		}
		out.DecisionTarget = &dt
	}
	return out
}
