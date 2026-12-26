package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pubsub"
)

const (
	ModelGatewayCacheChannel              = "og_model_gateway_cache"
	defaultModelGatewayCacheTTL           = 5 * time.Second
	defaultModelGatewayCacheMaxEntries    = 2048
	defaultModelGatewayCacheSweepInterval = time.Second
	modelGatewayCacheFetchTimeout         = 15 * time.Second
	modelGatewayCacheNotifyTimeout        = 3 * time.Second
)

var (
	errCacheBypassed     = errors.New("model gateway cache bypassed")
	errCacheEpochChanged = errors.New("model gateway cache epoch changed")
)

type storeNotifier interface {
	Notify(ctx context.Context, channel, payload string) error
}

type modelGatewayCacheBus struct {
	regMu        sync.Mutex
	registered   []weak.Pointer[CredentialService]
	vkRegistered []weak.Pointer[ModelVirtualKeyAuthService]

	pubMu     sync.RWMutex
	publisher pubsub.Publisher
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

func (b *modelGatewayCacheBus) registerVirtualKeyAuth(s *ModelVirtualKeyAuthService) {
	if s == nil {
		return
	}
	b.regMu.Lock()
	defer b.regMu.Unlock()
	if len(b.vkRegistered) >= 32 {
		live := b.vkRegistered[:0]
		for _, wp := range b.vkRegistered {
			if wp.Value() != nil {
				live = append(live, wp)
			}
		}
		clear(b.vkRegistered[len(live):])
		b.vkRegistered = live
	}
	b.vkRegistered = append(b.vkRegistered, weak.Make(s))
}

func (b *modelGatewayCacheBus) setPublisher(pub pubsub.Publisher) {
	b.pubMu.Lock()
	b.publisher = pub
	b.pubMu.Unlock()
}

func (b *modelGatewayCacheBus) getPublisher() pubsub.Publisher {
	b.pubMu.RLock()
	pub := b.publisher
	b.pubMu.RUnlock()
	return pub
}

func (b *modelGatewayCacheBus) notifyLocal(tenantID string) {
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

	vkLive := b.vkRegistered[:0]
	var vkTargets []*ModelVirtualKeyAuthService
	for _, wp := range b.vkRegistered {
		if svc := wp.Value(); svc != nil {
			vkLive = append(vkLive, wp)
			vkTargets = append(vkTargets, svc)
		}
	}
	clear(b.vkRegistered[len(vkLive):])
	b.vkRegistered = vkLive
	b.regMu.Unlock()

	for _, svc := range targets {
		if tenantID == "" {
			svc.InvalidateAll()
		} else {
			svc.InvalidateTenant(tenantID)
		}
	}
	for _, svc := range vkTargets {
		if svc.ignoreLocalBus.Load() {
			continue
		}
		if tenantID == "" {
			svc.InvalidateAll()
		} else {
			svc.InvalidateTenant(tenantID)
		}
	}
}

func SetModelGatewayCachePublisher(pub pubsub.Publisher) {
	gatewayCacheBus.setPublisher(pub)
}

func modelGatewayCachePayload(tenantID string) string {
	if tenantID == "" {
		return "*"
	}
	return tenantID
}

func notifyModelGatewayConfigChangedTx(ctx context.Context, tx pgx.Tx, tenantID string) error {
	payload := modelGatewayCachePayload(tenantID)
	if tx != nil {
		if _, err := tx.Exec(ctx, "SELECT pg_notify($1, $2)", ModelGatewayCacheChannel, payload); err != nil {
			return fmt.Errorf("notify model gateway cache (%s): %w", ModelGatewayCacheChannel, err)
		}
		return nil
	}
	if pub := gatewayCacheBus.getPublisher(); pub != nil {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		pubCtx, cancel := context.WithTimeout(baseCtx, modelGatewayCacheNotifyTimeout)
		defer cancel()
		if err := pub.Publish(pubCtx, ModelGatewayCacheChannel, payload); err != nil {
			return fmt.Errorf("publish model gateway cache (%s): %w", ModelGatewayCacheChannel, err)
		}
	}
	return nil
}

func invalidateModelGatewayCache(tenantID string) {
	gatewayCacheBus.notifyLocal(tenantID)
}

func notifyModelGatewayConfigChanged(ctx context.Context, st Store, tenantID string) {
	gatewayCacheBus.notifyLocal(tenantID)
	payload := modelGatewayCachePayload(tenantID)
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	pubCtx, cancel := context.WithTimeout(baseCtx, modelGatewayCacheNotifyTimeout)
	defer cancel()

	if n, ok := st.(storeNotifier); ok && n != nil {
		if err := n.Notify(pubCtx, ModelGatewayCacheChannel, payload); err != nil {
			slog.Default().WarnContext(pubCtx, "publish model gateway cache invalidation via store",
				"channel", ModelGatewayCacheChannel, "tenant_id", tenantID, "error", err)
		}
		return
	}
	if pub := gatewayCacheBus.getPublisher(); pub != nil {
		if err := pub.Publish(pubCtx, ModelGatewayCacheChannel, payload); err != nil {
			slog.Default().WarnContext(pubCtx, "publish model gateway cache invalidation via pubsub",
				"channel", ModelGatewayCacheChannel, "tenant_id", tenantID, "error", err)
		}
	}
}

func InvalidateModelGatewayCache(tenantID string) {
	notifyModelGatewayConfigChanged(context.Background(), nil, tenantID)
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

func routeSingleflightKey(tenantID, projectID, model string, genGlobal, genTenant uint64) string {
	return tenantID + "\x00" + projectID + "\x00" + model + "\x00" +
		strconv.FormatUint(genGlobal, 10) + "\x00" + strconv.FormatUint(genTenant, 10)
}

func credSingleflightKey(k modelCredCacheKey, genGlobal, genTenant uint64) string {
	return k.tenantID + "\x00" + k.providerID + "\x00" + k.accountID + "\x00" +
		strconv.FormatBool(k.hasExpectedTime) + "\x00" + strconv.FormatInt(k.expectedUnixNS, 10) + "\x00" +
		strconv.FormatUint(genGlobal, 10) + "\x00" + strconv.FormatUint(genTenant, 10)
}

func providerCredSingleflightKey(tenantID, providerID string, genGlobal, genTenant uint64) string {
	return tenantID + "\x00" + providerID + "\x00" +
		strconv.FormatUint(genGlobal, 10) + "\x00" + strconv.FormatUint(genTenant, 10)
}

func (s *CredentialService) tenantCounter(tenantID string) *atomic.Uint64 {
	if v, ok := s.tenantEpochs.Load(tenantID); ok {
		return v.(*atomic.Uint64)
	}
	c := &atomic.Uint64{}
	actual, _ := s.tenantEpochs.LoadOrStore(tenantID, c)
	return actual.(*atomic.Uint64)
}

func (s *CredentialService) epochs(tenantID string) (uint64, uint64) {
	g := s.globalEpoch.Load()
	if tenantID == "" {
		return g, 0
	}
	if v, ok := s.tenantEpochs.Load(tenantID); ok {
		return g, v.(*atomic.Uint64).Load()
	}
	return g, 0
}

func (s *CredentialService) bumpGlobalEpoch() {
	s.globalEpoch.Add(1)
}

func (s *CredentialService) bumpTenantEpoch(tenantID string) {
	if tenantID == "" {
		s.bumpGlobalEpoch()
		return
	}
	s.tenantCounter(tenantID).Add(1)
}

func (s *CredentialService) effectiveCacheTTL() time.Duration {
	ttl := time.Duration(s.cacheTTL.Load())
	if ttl < 0 {
		return 0
	}
	if ttl == 0 {
		return defaultModelGatewayCacheTTL
	}
	return ttl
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

func (s *CredentialService) EnableSingleProcessCache() {
	if s == nil {
		return
	}
	s.singleProcessCache.Store(true)
}

func (s *CredentialService) SetCacheSweepInterval(d time.Duration) {
	if s == nil {
		return
	}
	s.sweeperMu.Lock()
	s.sweepInterval = d
	s.sweeperMu.Unlock()
}

func (s *CredentialService) PubSubLive() bool {
	return s != nil && s.pubsubLive.Load()
}

func (s *CredentialService) cacheActive() bool {
	if s == nil || s.closed.Load() || s.effectiveCacheTTL() <= 0 {
		return false
	}
	if s.pubsubAttached.Load() {
		return s.pubsubLive.Load()
	}
	return s.singleProcessCache.Load()
}

func (s *CredentialService) AttachPubSub(bus pubsub.Bus, logger *slog.Logger) {
	if s == nil {
		return
	}
	s.stopPubSub()

	s.pubsubMu.Lock()
	if s.closed.Load() {
		s.pubsubMu.Unlock()
		return
	}
	s.pubsubAttached.Store(true)
	s.singleProcessCache.Store(false)
	s.pubsubLive.Store(false)
	s.pubsubReadyCh = make(chan struct{})
	s.pubsubReadyClosed = false
	if bus == nil {
		s.pubsubMu.Unlock()
		s.InvalidateAll()
		return
	}
	subCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.pubsubCancel = cancel
	s.pubsubDone = done
	s.pubsubMu.Unlock()

	s.InvalidateAll()
	go s.runPubSubLoop(subCtx, bus, logger, done)
}

func (s *CredentialService) SetOwnedPubSubCloser(fn func()) {
	if s == nil {
		return
	}
	s.pubsubMu.Lock()
	s.ownedPubSubClose = fn
	s.pubsubMu.Unlock()
}

func (s *CredentialService) WaitPubSubReady(ctx context.Context) error {
	if s == nil {
		return errors.New("credential service is nil")
	}
	s.pubsubMu.Lock()
	if s.pubsubLive.Load() {
		s.pubsubMu.Unlock()
		return nil
	}
	ch := s.pubsubReadyCh
	s.pubsubMu.Unlock()
	if ch == nil {
		return errors.New("pubsub is not attached")
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *CredentialService) stopPubSub() {
	s.pubsubMu.Lock()
	cancel := s.pubsubCancel
	done := s.pubsubDone
	s.pubsubCancel = nil
	s.pubsubDone = nil
	s.pubsubMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *CredentialService) closeOwnedPubSub() {
	s.pubsubMu.Lock()
	fn := s.ownedPubSubClose
	s.ownedPubSubClose = nil
	s.pubsubMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (s *CredentialService) markPubSubUp() {
	s.InvalidateAll()
	s.pubsubMu.Lock()
	if s.closed.Load() {
		s.pubsubMu.Unlock()
		return
	}
	s.pubsubLive.Store(true)
	if s.pubsubReadyCh != nil && !s.pubsubReadyClosed {
		close(s.pubsubReadyCh)
		s.pubsubReadyClosed = true
	}
	s.pubsubMu.Unlock()
}

func (s *CredentialService) markPubSubDown() {
	s.pubsubLive.Store(false)
	s.InvalidateAll()
	s.pubsubMu.Lock()
	if s.pubsubReadyClosed {
		s.pubsubReadyCh = make(chan struct{})
		s.pubsubReadyClosed = false
	}
	s.pubsubMu.Unlock()
}

func (s *CredentialService) handlePubSubNotification(payload []byte) {
	msg := strings.TrimSpace(string(payload))
	if msg == "" || msg == "*" {
		s.InvalidateAll()
		return
	}
	s.InvalidateTenant(msg)
}

func (s *CredentialService) runPubSubLoop(ctx context.Context, bus pubsub.Bus, logger *slog.Logger, done chan struct{}) {
	defer close(done)
	backoff := 200 * time.Millisecond
	for ctx.Err() == nil && !s.closed.Load() {
		established := s.runPubSubSession(ctx, bus, logger, backoff)
		if ctx.Err() != nil || s.closed.Load() {
			return
		}
		if established {
			backoff = 200 * time.Millisecond
			select {
			case <-time.After(50 * time.Millisecond):
			case <-ctx.Done():
				return
			}
			continue
		}
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (s *CredentialService) runPubSubSession(ctx context.Context, bus pubsub.Bus, logger *slog.Logger, retryIn time.Duration) bool {
	subCtx, cancelSub := context.WithCancel(ctx)
	defer cancelSub()

	ch, err := bus.Subscribe(subCtx, ModelGatewayCacheChannel)
	if err != nil {
		s.markPubSubDown()
		if logger != nil && ctx.Err() == nil && !s.closed.Load() {
			logger.Warn("model gateway cache pubsub subscribe failed; bypassing cache",
				"channel", ModelGatewayCacheChannel, "error", err, "retry_in", retryIn)
		}
		return false
	}
	s.markPubSubUp()
	defer s.markPubSubDown()

	for {
		select {
		case <-ctx.Done():
			return true
		case payload, ok := <-ch:
			if !ok {
				if logger != nil && ctx.Err() == nil && !s.closed.Load() {
					logger.Warn("model gateway cache pubsub disconnected; purged cache and bypassing until reconnect",
						"channel", ModelGatewayCacheChannel)
				}
				return true
			}
			s.handlePubSubNotification(payload)
		}
	}
}

func (s *CredentialService) ensureSweeperStarted() {
	s.sweeperMu.Lock()
	if s.sweeperStarted || s.closed.Load() {
		s.sweeperMu.Unlock()
		return
	}
	interval := s.sweepInterval
	if interval <= 0 {
		interval = defaultModelGatewayCacheSweepInterval
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	s.sweeperStop = stopCh
	s.sweeperDone = doneCh
	s.sweeperStarted = true
	s.sweeperMu.Unlock()

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				s.sweepExpired(s.now())
			}
		}
	}()
}

func (s *CredentialService) stopSweeper() {
	s.sweeperMu.Lock()
	if !s.sweeperStarted {
		s.sweeperMu.Unlock()
		return
	}
	stopCh := s.sweeperStop
	doneCh := s.sweeperDone
	s.sweeperStarted = false
	s.sweeperStop = nil
	s.sweeperDone = nil
	s.sweeperMu.Unlock()

	close(stopCh)
	<-doneCh
}

func (s *CredentialService) sweepExpired(now time.Time) {
	if s == nil {
		return
	}
	s.routeMu.Lock()
	for k, e := range s.routeCache {
		if !now.Before(e.expiresAt) {
			delete(s.routeCache, k)
		}
	}
	s.routeMu.Unlock()

	s.credMu.Lock()
	for k, e := range s.credCache {
		if !now.Before(e.expiresAt) {
			e.zeroize()
			delete(s.credCache, k)
		}
	}
	s.credMu.Unlock()

	s.provCredMu.Lock()
	for k, e := range s.provCredCache {
		if !now.Before(e.expiresAt) {
			e.zeroize()
			delete(s.provCredCache, k)
		}
	}
	s.provCredMu.Unlock()
}

func (s *CredentialService) InvalidateAll() {
	if s == nil {
		return
	}
	s.bumpGlobalEpoch()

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
	s.bumpTenantEpoch(tenantID)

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
	s.bumpTenantEpoch(tenantID)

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
	if s == nil {
		return nil
	}
	s.closed.Store(true)
	s.pubsubLive.Store(false)
	s.bumpGlobalEpoch()
	s.stopPubSub()
	s.stopSweeper()
	s.InvalidateAll()
	s.closeOwnedPubSub()
	return nil
}

func (s *CredentialService) getCachedRoute(key modelRouteCacheKey, now time.Time) (gateway.ModelRoute, time.Time, bool) {
	if !s.cacheActive() {
		return gateway.ModelRoute{}, time.Time{}, false
	}
	curGlobal, curTenant := s.epochs(key.tenantID)
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if !s.cacheActive() {
		return gateway.ModelRoute{}, time.Time{}, false
	}
	e, ok := s.routeCache[key]
	if !ok {
		return gateway.ModelRoute{}, time.Time{}, false
	}
	if !now.Before(e.expiresAt) || e.globalEpoch != curGlobal || e.tenantEpoch != curTenant {
		delete(s.routeCache, key)
		return gateway.ModelRoute{}, time.Time{}, false
	}
	return cloneModelRoute(e.route), e.expiresAt, true
}

func (s *CredentialService) putCachedRoute(key modelRouteCacheKey, rt gateway.ModelRoute, expiresAt, now time.Time, genGlobal, genTenant uint64) {
	if !s.cacheActive() || !now.Before(expiresAt) {
		return
	}
	curGlobal, curTenant := s.epochs(key.tenantID)
	if curGlobal != genGlobal || curTenant != genTenant {
		return
	}
	maxEntries := s.effectiveCacheMaxEntries()
	cloned := cloneModelRoute(rt)

	s.routeMu.Lock()
	if s.closed.Load() || !s.cacheActive() || !now.Before(expiresAt) {
		s.routeMu.Unlock()
		return
	}
	if gNow, tNow := s.epochs(key.tenantID); gNow != genGlobal || tNow != genTenant {
		s.routeMu.Unlock()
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
		expiresAt:   expiresAt,
		globalEpoch: genGlobal,
		tenantEpoch: genTenant,
	}
	s.routeMu.Unlock()
	s.ensureSweeperStarted()
}

func (s *CredentialService) getCachedCred(key modelCredCacheKey, now time.Time) (string, string, string, time.Time, time.Time, time.Time, bool) {
	if !s.cacheActive() {
		return "", "", "", time.Time{}, time.Time{}, time.Time{}, false
	}
	curGlobal, curTenant := s.epochs(key.tenantID)
	s.credMu.Lock()
	defer s.credMu.Unlock()
	if !s.cacheActive() {
		return "", "", "", time.Time{}, time.Time{}, time.Time{}, false
	}
	e, ok := s.credCache[key]
	if !ok {
		return "", "", "", time.Time{}, time.Time{}, time.Time{}, false
	}
	if !now.Before(e.expiresAt) || e.globalEpoch != curGlobal || e.tenantEpoch != curTenant {
		e.zeroize()
		delete(s.credCache, key)
		return "", "", "", time.Time{}, time.Time{}, time.Time{}, false
	}
	return string(e.secretBytes), e.boundDestination, e.secretID, e.secretUpdatedAt, e.providerUpdated, e.expiresAt, true
}

func (s *CredentialService) putCachedCred(
	key modelCredCacheKey,
	secretBytes []byte,
	boundDest, secretID string,
	secretUpdatedAt, providerUpdated time.Time,
	expiresAt, now time.Time,
	genGlobal, genTenant uint64,
) {
	if !s.cacheActive() || !now.Before(expiresAt) {
		return
	}
	curGlobal, curTenant := s.epochs(key.tenantID)
	if curGlobal != genGlobal || curTenant != genTenant {
		return
	}
	maxEntries := s.effectiveCacheMaxEntries()
	copied := make([]byte, len(secretBytes))
	copy(copied, secretBytes)

	s.credMu.Lock()
	if s.closed.Load() || !s.cacheActive() || !now.Before(expiresAt) {
		clear(copied)
		s.credMu.Unlock()
		return
	}
	if gNow, tNow := s.epochs(key.tenantID); gNow != genGlobal || tNow != genTenant {
		clear(copied)
		s.credMu.Unlock()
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
		expiresAt:        expiresAt,
		globalEpoch:      genGlobal,
		tenantEpoch:      genTenant,
	}
	s.credMu.Unlock()
	s.ensureSweeperStarted()
}

func (s *CredentialService) getCachedProviderCred(key providerCredCacheKey, now time.Time) (allowedProjectIDs, keyAllowedProjectIDs []string, baseURL *url.URL, bearer bool, keyVal string, expiresAt time.Time, ok bool) {
	if !s.cacheActive() {
		return nil, nil, nil, false, "", time.Time{}, false
	}
	curGlobal, curTenant := s.epochs(key.tenantID)
	s.provCredMu.Lock()
	defer s.provCredMu.Unlock()
	if !s.cacheActive() {
		return nil, nil, nil, false, "", time.Time{}, false
	}
	e, found := s.provCredCache[key]
	if !found {
		return nil, nil, nil, false, "", time.Time{}, false
	}
	if !now.Before(e.expiresAt) || e.globalEpoch != curGlobal || e.tenantEpoch != curTenant {
		e.zeroize()
		delete(s.provCredCache, key)
		return nil, nil, nil, false, "", time.Time{}, false
	}
	return slices.Clone(e.allowedProjectIDs), slices.Clone(e.keyAllowedProjectIDs), cloneURL(e.baseURL), e.bearer, string(e.keyBytes), e.expiresAt, true
}

func (s *CredentialService) putCachedProviderCred(
	key providerCredCacheKey,
	allowedProjectIDs, keyAllowedProjectIDs []string,
	baseURL *url.URL,
	bearer bool,
	keyBytes []byte,
	expiresAt, now time.Time,
	genGlobal, genTenant uint64,
) {
	if !s.cacheActive() || !now.Before(expiresAt) {
		return
	}
	curGlobal, curTenant := s.epochs(key.tenantID)
	if curGlobal != genGlobal || curTenant != genTenant {
		return
	}
	maxEntries := s.effectiveCacheMaxEntries()
	copied := make([]byte, len(keyBytes))
	copy(copied, keyBytes)

	s.provCredMu.Lock()
	if s.closed.Load() || !s.cacheActive() || !now.Before(expiresAt) {
		clear(copied)
		s.provCredMu.Unlock()
		return
	}
	if gNow, tNow := s.epochs(key.tenantID); gNow != genGlobal || tNow != genTenant {
		clear(copied)
		s.provCredMu.Unlock()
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
		expiresAt:            expiresAt,
		globalEpoch:          genGlobal,
		tenantEpoch:          genTenant,
	}
	s.provCredMu.Unlock()
	s.ensureSweeperStarted()
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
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

func clonePIIConfig(in *domain.PIIMaskingConfig) *domain.PIIMaskingConfig {
	if in == nil {
		return nil
	}
	return &domain.PIIMaskingConfig{
		Emails:         clonePtr(in.Emails),
		Phones:         clonePtr(in.Phones),
		IPs:            clonePtr(in.IPs),
		Secrets:        clonePtr(in.Secrets),
		CreditCards:    clonePtr(in.CreditCards),
		NationalIDs:    clonePtr(in.NationalIDs),
		CustomTerms:    slices.Clone(in.CustomTerms),
		AllowlistTerms: slices.Clone(in.AllowlistTerms),
	}
}

func cloneContentRouting(in *domain.ContentRoutingPolicy) *domain.ContentRoutingPolicy {
	if in == nil {
		return nil
	}
	out := &domain.ContentRoutingPolicy{}
	if in.Rules != nil {
		out.Rules = make([]domain.ContentRoutingRule, len(in.Rules))
		for i, r := range in.Rules {
			r.HasTools = clonePtr(r.HasTools)
			r.HasImages = clonePtr(r.HasImages)
			r.MinMessageChars = clonePtr(r.MinMessageChars)
			r.MaxMessageChars = clonePtr(r.MaxMessageChars)
			r.Keywords = slices.Clone(r.Keywords)
			out.Rules[i] = r
		}
	}
	if in.DecisionModel != nil {
		dm := *in.DecisionModel
		dm.Hints = slices.Clone(dm.Hints)
		out.DecisionModel = &dm
	}
	return out
}

func cloneModelGatewayPolicy(p domain.ModelGatewayPolicy) domain.ModelGatewayPolicy {
	c := p.Conditions
	c.CallerKinds = slices.Clone(c.CallerKinds)
	c.ProjectIDs = slices.Clone(c.ProjectIDs)
	c.RouteGroupIDs = slices.Clone(c.RouteGroupIDs)
	c.ModelSlugs = slices.Clone(c.ModelSlugs)
	c.Protocols = slices.Clone(c.Protocols)
	c.Stream = clonePtr(c.Stream)
	c.RequestBytesGT = clonePtr(c.RequestBytesGT)
	c.TimeWindowUTC = clonePtr(c.TimeWindowUTC)
	c.HasTools = clonePtr(c.HasTools)
	c.HasImages = clonePtr(c.HasImages)
	c.MinMessageChars = clonePtr(c.MinMessageChars)
	c.MaxMessageChars = clonePtr(c.MaxMessageChars)
	c.PromptRegexes = slices.Clone(c.PromptRegexes)
	p.Conditions = c

	a := p.Actions
	a.CapMaxTokens = clonePtr(a.CapMaxTokens)
	a.PreferProviderIDs = slices.Clone(a.PreferProviderIDs)
	a.InjectSystemPrompt = clonePtr(a.InjectSystemPrompt)
	p.Actions = a
	return p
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
			l.MaxConcurrency = clonePtr(l.MaxConcurrency)
			l.MaxRPM = clonePtr(l.MaxRPM)
			out.AccountLimits[k] = l
		}
	}
	if in.AccountMeta != nil {
		out.AccountMeta = make(map[string]gateway.AccountRouteMeta, len(in.AccountMeta))
		for k, m := range in.AccountMeta {
			m.TokenExpiresAt = clonePtr(m.TokenExpiresAt)
			out.AccountMeta[k] = m
		}
	}
	if in.Prices != nil {
		out.Prices = make([]*gateway.ModelPriceSnapshot, len(in.Prices))
		for i, p := range in.Prices {
			out.Prices[i] = clonePtr(p)
		}
	}
	if in.Skipped != nil {
		out.Skipped = slices.Clone(in.Skipped)
	}
	out.PIIConfig = clonePIIConfig(in.PIIConfig)
	out.ContentRouting = cloneContentRouting(in.ContentRouting)
	if in.Policies != nil {
		out.Policies = make([]domain.ModelGatewayPolicy, len(in.Policies))
		for i, p := range in.Policies {
			out.Policies[i] = cloneModelGatewayPolicy(p)
		}
	}
	if in.DecisionTarget != nil {
		dt := *in.DecisionTarget
		dt.BaseURL = cloneURL(dt.BaseURL)
		dt.CloudConfig = cloneCloudConfig(dt.CloudConfig)
		dt.Accounts = slices.Clone(dt.Accounts)
		dt.Hints = slices.Clone(dt.Hints)
		dt.Price = clonePtr(dt.Price)
		out.DecisionTarget = &dt
	}
	return out
}
