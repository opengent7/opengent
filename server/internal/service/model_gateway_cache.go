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
	modelGatewayCacheRoutePrefix          = "route:"
	defaultModelGatewayCacheTTL           = 5 * time.Second
	defaultModelGatewayCacheMaxEntries    = 2048
	defaultRouteEpochMinTenants           = 256
	defaultModelGatewayCacheSweepInterval = time.Second
	modelGatewayCacheFetchTimeout         = 15 * time.Second
	modelGatewayCacheNotifyTimeout        = 3 * time.Second
	maxExpiredPrunePerPut                 = 8
)

type modelGatewayCacheInvalidationScope uint8

const (
	modelGatewayCacheScopeAll modelGatewayCacheInvalidationScope = iota
	modelGatewayCacheScopeRoute
)

type routeEpochGen struct {
	gen     uint64
	tenants sync.Map
	count   atomic.Int64
}

type routeEpochSnapshot struct {
	global      uint64
	routeGen    uint64
	tenant      uint64
	routeTenant uint64
}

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

func (b *modelGatewayCacheBus) notifyLocal(tenantID string, self *CredentialService) {
	b.regMu.Lock()
	live := b.registered[:0]
	var targets []*CredentialService
	seenSelf := false
	for _, wp := range b.registered {
		if svc := wp.Value(); svc != nil {
			live = append(live, wp)
			targets = append(targets, svc)
			if svc == self {
				seenSelf = true
			}
		}
	}
	clear(b.registered[len(live):])
	b.registered = live
	if self != nil && !seenSelf {
		targets = append(targets, self)
	}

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

func parseModelGatewayCachePayload(payload []byte) (modelGatewayCacheInvalidationScope, string) {
	msg := strings.TrimSpace(string(payload))
	if msg == "" || msg == "*" {
		return modelGatewayCacheScopeAll, ""
	}
	if rest, ok := strings.CutPrefix(msg, modelGatewayCacheRoutePrefix); ok {
		tid := strings.TrimSpace(rest)
		if tid == "" || tid == "*" {
			return modelGatewayCacheScopeRoute, ""
		}
		return modelGatewayCacheScopeRoute, tid
	}
	return modelGatewayCacheScopeAll, msg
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
	gatewayCacheBus.notifyLocal(tenantID, nil)
}

func (s *CredentialService) invalidateLocalTenant(tenantID string) {
	gatewayCacheBus.notifyLocal(tenantID, s)
}

func notifyModelGatewayConfigChanged(ctx context.Context, st Store, tenantID string) {
	gatewayCacheBus.notifyLocal(tenantID, nil)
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

type modelRouteCacheKey struct {
	tenantID  string
	projectID string
	model     string
}

type routeCacheEntry struct {
	key       modelRouteCacheKey
	route     gateway.ModelRoute
	expiresAt time.Time
	epoch     routeEpochSnapshot

	heapIdx    int
	tenantPrev *routeCacheEntry
	tenantNext *routeCacheEntry
}

type routeHeapNode struct {
	expNS int64
	seq   uint64
	entry *routeCacheEntry
}

type modelCredCacheKey struct {
	tenantID        string
	providerID      string
	accountID       string
	hasExpectedTime bool
	expectedUnixNS  int64
}

type credAccountIndexKey struct {
	tenantID   string
	providerID string
	accountID  string
}

type credCacheEntry struct {
	key              modelCredCacheKey
	secretBytes      []byte
	boundDestination string
	secretID         string
	secretUpdatedAt  time.Time
	providerUpdated  time.Time
	expiresAt        time.Time
	globalEpoch      uint64
	tenantEpoch      uint64

	heapIdx    int
	tenantPrev *credCacheEntry
	tenantNext *credCacheEntry
	provPrev   *credCacheEntry
	provNext   *credCacheEntry
	acctPrev   *credCacheEntry
	acctNext   *credCacheEntry
}

type credHeapNode struct {
	expNS int64
	seq   uint64
	entry *credCacheEntry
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
	key                  providerCredCacheKey
	allowedProjectIDs    []string
	keyAllowedProjectIDs []string
	baseURL              *url.URL
	bearer               bool
	keyBytes             []byte
	expiresAt            time.Time
	globalEpoch          uint64
	tenantEpoch          uint64

	heapIdx    int
	tenantPrev *providerCredCacheEntry
	tenantNext *providerCredCacheEntry
}

type provCredHeapNode struct {
	expNS int64
	seq   uint64
	entry *providerCredCacheEntry
}

func (e *providerCredCacheEntry) zeroize() {
	if e == nil {
		return
	}
	clear(e.keyBytes)
	e.keyBytes = nil
}

func routeHeapBefore(a, b routeHeapNode) bool {
	if a.expNS != b.expNS {
		return a.expNS < b.expNS
	}
	if cmp := a.entry.expiresAt.Compare(b.entry.expiresAt); cmp != 0 {
		return cmp < 0
	}
	return a.seq < b.seq
}

func routeHeapPush(h *[]routeHeapNode, node routeHeapNode) {
	s := *h
	i := len(s)
	s = append(s, node)
	for i > 0 {
		p := (i - 1) >> 1
		if !routeHeapBefore(node, s[p]) {
			break
		}
		s[i] = s[p]
		s[i].entry.heapIdx = i
		i = p
	}
	s[i] = node
	node.entry.heapIdx = i
	*h = s
}

func routeHeapRemove(h *[]routeHeapNode, e *routeCacheEntry) {
	idx := e.heapIdx
	s := *h
	if idx < 0 || idx >= len(s) || s[idx].entry != e {
		return
	}
	last := len(s) - 1
	cur := s[last]
	s[last] = routeHeapNode{}
	s = s[:last]
	*h = s
	e.heapIdx = -1
	n := len(s)
	if idx >= n {
		return
	}
	i := idx
	for {
		left := (i << 1) + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && routeHeapBefore(s[right], s[left]) {
			smallest = right
		}
		if !routeHeapBefore(s[smallest], cur) {
			break
		}
		s[i] = s[smallest]
		s[i].entry.heapIdx = i
		i = smallest
	}
	if i == idx {
		for i > 0 {
			p := (i - 1) >> 1
			if !routeHeapBefore(cur, s[p]) {
				break
			}
			s[i] = s[p]
			s[i].entry.heapIdx = i
			i = p
		}
	}
	s[i] = cur
	cur.entry.heapIdx = i
}

func credHeapBefore(a, b credHeapNode) bool {
	if a.expNS != b.expNS {
		return a.expNS < b.expNS
	}
	if cmp := a.entry.expiresAt.Compare(b.entry.expiresAt); cmp != 0 {
		return cmp < 0
	}
	return a.seq < b.seq
}

func credHeapPush(h *[]credHeapNode, node credHeapNode) {
	s := *h
	i := len(s)
	s = append(s, node)
	for i > 0 {
		p := (i - 1) >> 1
		if !credHeapBefore(node, s[p]) {
			break
		}
		s[i] = s[p]
		s[i].entry.heapIdx = i
		i = p
	}
	s[i] = node
	node.entry.heapIdx = i
	*h = s
}

func credHeapRemove(h *[]credHeapNode, e *credCacheEntry) {
	idx := e.heapIdx
	s := *h
	if idx < 0 || idx >= len(s) || s[idx].entry != e {
		return
	}
	last := len(s) - 1
	cur := s[last]
	s[last] = credHeapNode{}
	s = s[:last]
	*h = s
	e.heapIdx = -1
	n := len(s)
	if idx >= n {
		return
	}
	i := idx
	for {
		left := (i << 1) + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && credHeapBefore(s[right], s[left]) {
			smallest = right
		}
		if !credHeapBefore(s[smallest], cur) {
			break
		}
		s[i] = s[smallest]
		s[i].entry.heapIdx = i
		i = smallest
	}
	if i == idx {
		for i > 0 {
			p := (i - 1) >> 1
			if !credHeapBefore(cur, s[p]) {
				break
			}
			s[i] = s[p]
			s[i].entry.heapIdx = i
			i = p
		}
	}
	s[i] = cur
	cur.entry.heapIdx = i
}

func provCredHeapBefore(a, b provCredHeapNode) bool {
	if a.expNS != b.expNS {
		return a.expNS < b.expNS
	}
	if cmp := a.entry.expiresAt.Compare(b.entry.expiresAt); cmp != 0 {
		return cmp < 0
	}
	return a.seq < b.seq
}

func provCredHeapPush(h *[]provCredHeapNode, node provCredHeapNode) {
	s := *h
	i := len(s)
	s = append(s, node)
	for i > 0 {
		p := (i - 1) >> 1
		if !provCredHeapBefore(node, s[p]) {
			break
		}
		s[i] = s[p]
		s[i].entry.heapIdx = i
		i = p
	}
	s[i] = node
	node.entry.heapIdx = i
	*h = s
}

func provCredHeapRemove(h *[]provCredHeapNode, e *providerCredCacheEntry) {
	idx := e.heapIdx
	s := *h
	if idx < 0 || idx >= len(s) || s[idx].entry != e {
		return
	}
	last := len(s) - 1
	cur := s[last]
	s[last] = provCredHeapNode{}
	s = s[:last]
	*h = s
	e.heapIdx = -1
	n := len(s)
	if idx >= n {
		return
	}
	i := idx
	for {
		left := (i << 1) + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && provCredHeapBefore(s[right], s[left]) {
			smallest = right
		}
		if !provCredHeapBefore(s[smallest], cur) {
			break
		}
		s[i] = s[smallest]
		s[i].entry.heapIdx = i
		i = smallest
	}
	if i == idx {
		for i > 0 {
			p := (i - 1) >> 1
			if !provCredHeapBefore(cur, s[p]) {
				break
			}
			s[i] = s[p]
			s[i].entry.heapIdx = i
			i = p
		}
	}
	s[i] = cur
	cur.entry.heapIdx = i
}

func routeSingleflightKey(tenantID, projectID, model string, ep routeEpochSnapshot) string {
	return tenantID + "\x00" + projectID + "\x00" + model + "\x00" +
		strconv.FormatUint(ep.global, 10) + "\x00" +
		strconv.FormatUint(ep.routeGen, 10) + "\x00" +
		strconv.FormatUint(ep.tenant, 10) + "\x00" +
		strconv.FormatUint(ep.routeTenant, 10)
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

func (s *CredentialService) maxRouteEpochTenants() int {
	if s.routeEpochMaxTenants > 0 {
		return s.routeEpochMaxTenants
	}
	return max(s.effectiveCacheMaxEntries(), defaultRouteEpochMinTenants)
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

func (s *CredentialService) routeEpochs(tenantID string) routeEpochSnapshot {
	var ep routeEpochSnapshot
	if cur := s.routeEpochGen.Load(); cur != nil {
		ep.routeGen = cur.gen
		if tenantID != "" {
			if v, ok := cur.tenants.Load(tenantID); ok {
				ep.routeTenant = v.(*atomic.Uint64).Load()
			}
		}
	}
	if tenantID != "" {
		if v, ok := s.tenantEpochs.Load(tenantID); ok {
			ep.tenant = v.(*atomic.Uint64).Load()
		}
	}
	ep.global = s.globalEpoch.Load()
	return ep
}

func (s *CredentialService) bumpGlobalEpoch() {
	s.routeEpochMu.Lock()
	s.globalEpoch.Add(1)
	if fn := s.testAfterGlobalEpochBump; fn != nil {
		fn()
	}
	if cur := s.routeEpochGen.Load(); cur != nil && cur.count.Load() > 0 {
		s.routeEpochGen.Store(&routeEpochGen{gen: cur.gen + 1})
	}
	s.routeEpochMu.Unlock()
}

func (s *CredentialService) bumpGlobalRouteEpoch() {
	s.routeEpochMu.Lock()
	nextGen := uint64(1)
	if cur := s.routeEpochGen.Load(); cur != nil {
		nextGen = cur.gen + 1
	}
	s.routeEpochGen.Store(&routeEpochGen{gen: nextGen})
	s.routeEpochMu.Unlock()
}

func (s *CredentialService) bumpTenantEpoch(tenantID string) {
	if tenantID == "" {
		s.bumpGlobalEpoch()
		return
	}
	s.tenantCounter(tenantID).Add(1)
}

func (s *CredentialService) bumpRouteTenantEpoch(tenantID string) bool {
	if tenantID == "" {
		s.bumpGlobalRouteEpoch()
		return true
	}
	limit := s.maxRouteEpochTenants()
	s.routeEpochMu.Lock()
	defer s.routeEpochMu.Unlock()

	cur := s.routeEpochGen.Load()
	if cur != nil {
		if v, ok := cur.tenants.Load(tenantID); ok {
			v.(*atomic.Uint64).Add(1)
			return false
		}
		if int(cur.count.Load()) < limit {
			c := &atomic.Uint64{}
			c.Store(1)
			cur.tenants.Store(tenantID, c)
			cur.count.Add(1)
			return false
		}
		next := &routeEpochGen{gen: cur.gen + 1}
		c := &atomic.Uint64{}
		c.Store(1)
		next.tenants.Store(tenantID, c)
		next.count.Store(1)
		s.routeEpochGen.Store(next)
		return true
	}
	next := &routeEpochGen{}
	c := &atomic.Uint64{}
	c.Store(1)
	next.tenants.Store(tenantID, c)
	next.count.Store(1)
	s.routeEpochGen.Store(next)
	return false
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
	scope, tenantID := parseModelGatewayCachePayload(payload)
	if scope == modelGatewayCacheScopeRoute {
		s.InvalidateTenantRoutes(tenantID)
		return
	}
	if tenantID == "" {
		s.InvalidateAll()
		return
	}
	s.InvalidateTenant(tenantID)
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
	if s.sweeperStarted.Load() || s.closed.Load() {
		return
	}
	s.sweeperMu.Lock()
	if s.sweeperStarted.Load() || s.closed.Load() {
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
	s.sweeperStarted.Store(true)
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
	if !s.sweeperStarted.Load() {
		s.sweeperMu.Unlock()
		return
	}
	stopCh := s.sweeperStop
	doneCh := s.sweeperDone
	s.sweeperStarted.Store(false)
	s.sweeperStop = nil
	s.sweeperDone = nil
	s.sweeperMu.Unlock()

	close(stopCh)
	<-doneCh
}

func (s *CredentialService) insertRouteLocked(e *routeCacheEntry) {
	if s.routeCache == nil {
		s.routeCache = make(map[modelRouteCacheKey]*routeCacheEntry)
	}
	if s.routeByTenant == nil {
		s.routeByTenant = make(map[string]*routeCacheEntry)
	}
	if len(s.routeHeap) == 0 {
		s.routeBaseTime = e.expiresAt
	}
	s.routeSeq++
	e.heapIdx = -1
	s.routeCache[e.key] = e
	if head := s.routeByTenant[e.key.tenantID]; head != nil {
		head.tenantPrev = e
		e.tenantNext = head
	}
	s.routeByTenant[e.key.tenantID] = e
	routeHeapPush(&s.routeHeap, routeHeapNode{
		expNS: int64(e.expiresAt.Sub(s.routeBaseTime)),
		seq:   s.routeSeq,
		entry: e,
	})
}

func (s *CredentialService) removeRouteLocked(e *routeCacheEntry) {
	if e == nil || e.heapIdx < 0 {
		return
	}
	delete(s.routeCache, e.key)
	routeHeapRemove(&s.routeHeap, e)
	if e.tenantPrev != nil {
		e.tenantPrev.tenantNext = e.tenantNext
	} else if s.routeByTenant[e.key.tenantID] == e {
		if e.tenantNext != nil {
			s.routeByTenant[e.key.tenantID] = e.tenantNext
		} else {
			delete(s.routeByTenant, e.key.tenantID)
		}
	}
	if e.tenantNext != nil {
		e.tenantNext.tenantPrev = e.tenantPrev
	}
	e.tenantPrev = nil
	e.tenantNext = nil
}

func (s *CredentialService) insertCredLocked(e *credCacheEntry) {
	if s.credCache == nil {
		s.credCache = make(map[modelCredCacheKey]*credCacheEntry)
	}
	if s.credByTenant == nil {
		s.credByTenant = make(map[string]*credCacheEntry)
	}
	if s.credByProvider == nil {
		s.credByProvider = make(map[providerCredCacheKey]*credCacheEntry)
	}
	if s.credByAccount == nil {
		s.credByAccount = make(map[credAccountIndexKey]*credCacheEntry)
	}
	if len(s.credHeap) == 0 {
		s.credBaseTime = e.expiresAt
	}
	s.credSeq++
	e.heapIdx = -1
	s.credCache[e.key] = e

	if head := s.credByTenant[e.key.tenantID]; head != nil {
		head.tenantPrev = e
		e.tenantNext = head
	}
	s.credByTenant[e.key.tenantID] = e

	pk := providerCredCacheKey{tenantID: e.key.tenantID, providerID: e.key.providerID}
	if head := s.credByProvider[pk]; head != nil {
		head.provPrev = e
		e.provNext = head
	}
	s.credByProvider[pk] = e

	ak := credAccountIndexKey{tenantID: e.key.tenantID, providerID: e.key.providerID, accountID: e.key.accountID}
	if head := s.credByAccount[ak]; head != nil {
		head.acctPrev = e
		e.acctNext = head
	}
	s.credByAccount[ak] = e

	credHeapPush(&s.credHeap, credHeapNode{
		expNS: int64(e.expiresAt.Sub(s.credBaseTime)),
		seq:   s.credSeq,
		entry: e,
	})
}

func (s *CredentialService) removeCredLocked(e *credCacheEntry) {
	if e == nil || e.heapIdx < 0 {
		return
	}
	e.zeroize()
	delete(s.credCache, e.key)
	credHeapRemove(&s.credHeap, e)

	if e.tenantPrev != nil {
		e.tenantPrev.tenantNext = e.tenantNext
	} else if s.credByTenant[e.key.tenantID] == e {
		if e.tenantNext != nil {
			s.credByTenant[e.key.tenantID] = e.tenantNext
		} else {
			delete(s.credByTenant, e.key.tenantID)
		}
	}
	if e.tenantNext != nil {
		e.tenantNext.tenantPrev = e.tenantPrev
	}
	e.tenantPrev = nil
	e.tenantNext = nil

	pk := providerCredCacheKey{tenantID: e.key.tenantID, providerID: e.key.providerID}
	if e.provPrev != nil {
		e.provPrev.provNext = e.provNext
	} else if s.credByProvider[pk] == e {
		if e.provNext != nil {
			s.credByProvider[pk] = e.provNext
		} else {
			delete(s.credByProvider, pk)
		}
	}
	if e.provNext != nil {
		e.provNext.provPrev = e.provPrev
	}
	e.provPrev = nil
	e.provNext = nil

	ak := credAccountIndexKey{tenantID: e.key.tenantID, providerID: e.key.providerID, accountID: e.key.accountID}
	if e.acctPrev != nil {
		e.acctPrev.acctNext = e.acctNext
	} else if s.credByAccount[ak] == e {
		if e.acctNext != nil {
			s.credByAccount[ak] = e.acctNext
		} else {
			delete(s.credByAccount, ak)
		}
	}
	if e.acctNext != nil {
		e.acctNext.acctPrev = e.acctPrev
	}
	e.acctPrev = nil
	e.acctNext = nil
}

func (s *CredentialService) insertProvCredLocked(e *providerCredCacheEntry) {
	if s.provCredCache == nil {
		s.provCredCache = make(map[providerCredCacheKey]*providerCredCacheEntry)
	}
	if s.provCredByTenant == nil {
		s.provCredByTenant = make(map[string]*providerCredCacheEntry)
	}
	if len(s.provCredHeap) == 0 {
		s.provCredBaseTime = e.expiresAt
	}
	s.provCredSeq++
	e.heapIdx = -1
	s.provCredCache[e.key] = e
	if head := s.provCredByTenant[e.key.tenantID]; head != nil {
		head.tenantPrev = e
		e.tenantNext = head
	}
	s.provCredByTenant[e.key.tenantID] = e
	provCredHeapPush(&s.provCredHeap, provCredHeapNode{
		expNS: int64(e.expiresAt.Sub(s.provCredBaseTime)),
		seq:   s.provCredSeq,
		entry: e,
	})
}

func (s *CredentialService) removeProvCredLocked(e *providerCredCacheEntry) {
	if e == nil || e.heapIdx < 0 {
		return
	}
	e.zeroize()
	delete(s.provCredCache, e.key)
	provCredHeapRemove(&s.provCredHeap, e)
	if e.tenantPrev != nil {
		e.tenantPrev.tenantNext = e.tenantNext
	} else if s.provCredByTenant[e.key.tenantID] == e {
		if e.tenantNext != nil {
			s.provCredByTenant[e.key.tenantID] = e.tenantNext
		} else {
			delete(s.provCredByTenant, e.key.tenantID)
		}
	}
	if e.tenantNext != nil {
		e.tenantNext.tenantPrev = e.tenantPrev
	}
	e.tenantPrev = nil
	e.tenantNext = nil
}

func (s *CredentialService) sweepExpired(now time.Time) {
	if s == nil {
		return
	}

	s.routeMu.RLock()
	needRouteSweep := len(s.routeHeap) > 0 && !now.Before(s.routeHeap[0].entry.expiresAt)
	s.routeMu.RUnlock()
	if needRouteSweep {
		s.routeMu.Lock()
		for len(s.routeHeap) > 0 && !now.Before(s.routeHeap[0].entry.expiresAt) {
			s.removeRouteLocked(s.routeHeap[0].entry)
		}
		s.routeMu.Unlock()
	}

	s.credMu.RLock()
	needCredSweep := len(s.credHeap) > 0 && !now.Before(s.credHeap[0].entry.expiresAt)
	s.credMu.RUnlock()
	if needCredSweep {
		s.credMu.Lock()
		for len(s.credHeap) > 0 && !now.Before(s.credHeap[0].entry.expiresAt) {
			s.removeCredLocked(s.credHeap[0].entry)
		}
		s.credMu.Unlock()
	}

	s.provCredMu.RLock()
	needProvSweep := len(s.provCredHeap) > 0 && !now.Before(s.provCredHeap[0].entry.expiresAt)
	s.provCredMu.RUnlock()
	if needProvSweep {
		s.provCredMu.Lock()
		for len(s.provCredHeap) > 0 && !now.Before(s.provCredHeap[0].entry.expiresAt) {
			s.removeProvCredLocked(s.provCredHeap[0].entry)
		}
		s.provCredMu.Unlock()
	}
}

func (s *CredentialService) clearRouteCacheLocked() {
	if len(s.routeCache) > 0 || len(s.routeHeap) > 0 || len(s.routeByTenant) > 0 {
		for _, n := range s.routeHeap {
			n.entry.heapIdx = -1
			n.entry.tenantPrev = nil
			n.entry.tenantNext = nil
		}
		clear(s.routeCache)
		clear(s.routeByTenant)
		clear(s.routeHeap)
		s.routeHeap = s.routeHeap[:0]
		s.routeBaseTime = time.Time{}
	}
}

func (s *CredentialService) InvalidateAll() {
	if s == nil {
		return
	}
	s.bumpGlobalEpoch()

	s.routeMu.Lock()
	s.clearRouteCacheLocked()
	s.routeMu.Unlock()

	s.credMu.Lock()
	if len(s.credCache) > 0 || len(s.credHeap) > 0 || len(s.credByTenant) > 0 {
		for _, n := range s.credHeap {
			e := n.entry
			e.zeroize()
			e.heapIdx = -1
			e.tenantPrev = nil
			e.tenantNext = nil
			e.provPrev = nil
			e.provNext = nil
			e.acctPrev = nil
			e.acctNext = nil
		}
		if len(s.credCache) != len(s.credHeap) {
			for _, e := range s.credCache {
				e.zeroize()
			}
		}
		clear(s.credCache)
		clear(s.credByTenant)
		clear(s.credByProvider)
		clear(s.credByAccount)
		clear(s.credHeap)
		s.credHeap = s.credHeap[:0]
		s.credBaseTime = time.Time{}
	}
	s.credMu.Unlock()

	s.provCredMu.Lock()
	if len(s.provCredCache) > 0 || len(s.provCredHeap) > 0 || len(s.provCredByTenant) > 0 {
		for _, n := range s.provCredHeap {
			e := n.entry
			e.zeroize()
			e.heapIdx = -1
			e.tenantPrev = nil
			e.tenantNext = nil
		}
		if len(s.provCredCache) != len(s.provCredHeap) {
			for _, e := range s.provCredCache {
				e.zeroize()
			}
		}
		clear(s.provCredCache)
		clear(s.provCredByTenant)
		clear(s.provCredHeap)
		s.provCredHeap = s.provCredHeap[:0]
		s.provCredBaseTime = time.Time{}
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
	for e := s.routeByTenant[tenantID]; e != nil; {
		next := e.tenantNext
		s.removeRouteLocked(e)
		e = next
	}
	s.routeMu.Unlock()

	s.credMu.Lock()
	for e := s.credByTenant[tenantID]; e != nil; {
		next := e.tenantNext
		s.removeCredLocked(e)
		e = next
	}
	s.credMu.Unlock()

	s.provCredMu.Lock()
	for e := s.provCredByTenant[tenantID]; e != nil; {
		next := e.tenantNext
		s.removeProvCredLocked(e)
		e = next
	}
	s.provCredMu.Unlock()
}

func (s *CredentialService) InvalidateAllRoutes() {
	if s == nil {
		return
	}
	s.bumpGlobalRouteEpoch()

	s.routeMu.Lock()
	s.clearRouteCacheLocked()
	s.routeMu.Unlock()
}

func (s *CredentialService) InvalidateTenantRoutes(tenantID string) {
	if s == nil {
		return
	}
	if tenantID == "" {
		s.InvalidateAllRoutes()
		return
	}
	rotated := s.bumpRouteTenantEpoch(tenantID)

	s.routeMu.Lock()
	if rotated {
		s.clearRouteCacheLocked()
	} else {
		for e := s.routeByTenant[tenantID]; e != nil; {
			next := e.tenantNext
			s.removeRouteLocked(e)
			e = next
		}
	}
	s.routeMu.Unlock()
}

func (s *CredentialService) InvalidateCredential(tenantID, providerID, accountID string) {
	if s == nil {
		return
	}
	s.bumpTenantEpoch(tenantID)

	s.credMu.Lock()
	if accountID == "" {
		pk := providerCredCacheKey{tenantID: tenantID, providerID: providerID}
		for e := s.credByProvider[pk]; e != nil; {
			next := e.provNext
			s.removeCredLocked(e)
			e = next
		}
	} else {
		ak := credAccountIndexKey{tenantID: tenantID, providerID: providerID, accountID: accountID}
		for e := s.credByAccount[ak]; e != nil; {
			next := e.acctNext
			s.removeCredLocked(e)
			e = next
		}
	}
	s.credMu.Unlock()

	if accountID == "" {
		s.provCredMu.Lock()
		k := providerCredCacheKey{tenantID: tenantID, providerID: providerID}
		if e, ok := s.provCredCache[k]; ok {
			s.removeProvCredLocked(e)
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
	return nil
}

func (s *CredentialService) getCachedRoute(key modelRouteCacheKey, now time.Time) (gateway.ModelRoute, time.Time, bool) {
	if !s.cacheActive() {
		return gateway.ModelRoute{}, time.Time{}, false
	}
	s.routeMu.RLock()
	if !s.cacheActive() {
		s.routeMu.RUnlock()
		return gateway.ModelRoute{}, time.Time{}, false
	}
	e, ok := s.routeCache[key]
	if !ok {
		s.routeMu.RUnlock()
		return gateway.ModelRoute{}, time.Time{}, false
	}
	curEpoch := s.routeEpochs(key.tenantID)
	if !now.Before(e.expiresAt) || e.epoch != curEpoch {
		s.routeMu.RUnlock()
		s.routeMu.Lock()
		if cur, exists := s.routeCache[key]; exists && cur == e {
			nowEpoch := s.routeEpochs(key.tenantID)
			if !now.Before(cur.expiresAt) || cur.epoch != nowEpoch {
				s.removeRouteLocked(cur)
			}
		}
		s.routeMu.Unlock()
		return gateway.ModelRoute{}, time.Time{}, false
	}
	rt := e.route
	exp := e.expiresAt
	s.routeMu.RUnlock()
	return cloneModelRoute(rt), exp, true
}

func (s *CredentialService) putCachedRoute(key modelRouteCacheKey, rt gateway.ModelRoute, expiresAt, now time.Time, ep routeEpochSnapshot) {
	if !s.cacheActive() || !now.Before(expiresAt) {
		return
	}
	if s.routeEpochs(key.tenantID) != ep {
		return
	}
	maxEntries := s.effectiveCacheMaxEntries()
	cloned := cloneModelRoute(rt)

	s.routeMu.Lock()
	if s.closed.Load() || !s.cacheActive() || !now.Before(expiresAt) {
		s.routeMu.Unlock()
		return
	}
	if s.routeEpochs(key.tenantID) != ep {
		s.routeMu.Unlock()
		return
	}
	if old, exists := s.routeCache[key]; exists {
		s.removeRouteLocked(old)
	}
	for pruned := 0; pruned < maxExpiredPrunePerPut && len(s.routeHeap) > 0 && !now.Before(s.routeHeap[0].entry.expiresAt); pruned++ {
		s.removeRouteLocked(s.routeHeap[0].entry)
	}
	for len(s.routeCache) >= maxEntries && len(s.routeHeap) > 0 {
		s.removeRouteLocked(s.routeHeap[0].entry)
	}
	s.insertRouteLocked(&routeCacheEntry{
		key:       key,
		route:     cloned,
		expiresAt: expiresAt,
		epoch:     ep,
	})
	s.routeMu.Unlock()
	s.ensureSweeperStarted()
}

func (s *CredentialService) getCachedCred(key modelCredCacheKey, now time.Time) (string, string, string, time.Time, time.Time, time.Time, bool) {
	if !s.cacheActive() {
		return "", "", "", time.Time{}, time.Time{}, time.Time{}, false
	}
	s.credMu.RLock()
	if !s.cacheActive() {
		s.credMu.RUnlock()
		return "", "", "", time.Time{}, time.Time{}, time.Time{}, false
	}
	e, ok := s.credCache[key]
	if !ok {
		s.credMu.RUnlock()
		return "", "", "", time.Time{}, time.Time{}, time.Time{}, false
	}
	curGlobal, curTenant := s.epochs(key.tenantID)
	if !now.Before(e.expiresAt) || e.globalEpoch != curGlobal || e.tenantEpoch != curTenant {
		s.credMu.RUnlock()
		s.credMu.Lock()
		if cur, exists := s.credCache[key]; exists && cur == e {
			gNow, tNow := s.epochs(key.tenantID)
			if !now.Before(cur.expiresAt) || cur.globalEpoch != gNow || cur.tenantEpoch != tNow {
				s.removeCredLocked(cur)
			}
		}
		s.credMu.Unlock()
		return "", "", "", time.Time{}, time.Time{}, time.Time{}, false
	}
	val := string(e.secretBytes)
	boundDest := e.boundDestination
	secretID := e.secretID
	secretUpdatedAt := e.secretUpdatedAt
	providerUpdated := e.providerUpdated
	expiresAt := e.expiresAt
	s.credMu.RUnlock()
	return val, boundDest, secretID, secretUpdatedAt, providerUpdated, expiresAt, true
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
	if old, exists := s.credCache[key]; exists {
		s.removeCredLocked(old)
	}
	for pruned := 0; pruned < maxExpiredPrunePerPut && len(s.credHeap) > 0 && !now.Before(s.credHeap[0].entry.expiresAt); pruned++ {
		s.removeCredLocked(s.credHeap[0].entry)
	}
	for len(s.credCache) >= maxEntries && len(s.credHeap) > 0 {
		s.removeCredLocked(s.credHeap[0].entry)
	}
	s.insertCredLocked(&credCacheEntry{
		key:              key,
		secretBytes:      copied,
		boundDestination: boundDest,
		secretID:         secretID,
		secretUpdatedAt:  secretUpdatedAt,
		providerUpdated:  providerUpdated,
		expiresAt:        expiresAt,
		globalEpoch:      genGlobal,
		tenantEpoch:      genTenant,
	})
	s.credMu.Unlock()
	s.ensureSweeperStarted()
}

func (s *CredentialService) getCachedProviderCred(key providerCredCacheKey, now time.Time) (allowedProjectIDs, keyAllowedProjectIDs []string, baseURL *url.URL, bearer bool, keyVal string, expiresAt time.Time, ok bool) {
	if !s.cacheActive() {
		return nil, nil, nil, false, "", time.Time{}, false
	}
	s.provCredMu.RLock()
	if !s.cacheActive() {
		s.provCredMu.RUnlock()
		return nil, nil, nil, false, "", time.Time{}, false
	}
	e, found := s.provCredCache[key]
	if !found {
		s.provCredMu.RUnlock()
		return nil, nil, nil, false, "", time.Time{}, false
	}
	curGlobal, curTenant := s.epochs(key.tenantID)
	if !now.Before(e.expiresAt) || e.globalEpoch != curGlobal || e.tenantEpoch != curTenant {
		s.provCredMu.RUnlock()
		s.provCredMu.Lock()
		if cur, exists := s.provCredCache[key]; exists && cur == e {
			gNow, tNow := s.epochs(key.tenantID)
			if !now.Before(cur.expiresAt) || cur.globalEpoch != gNow || cur.tenantEpoch != tNow {
				s.removeProvCredLocked(cur)
			}
		}
		s.provCredMu.Unlock()
		return nil, nil, nil, false, "", time.Time{}, false
	}
	keyVal = string(e.keyBytes)
	allowed := e.allowedProjectIDs
	keyAllowed := e.keyAllowedProjectIDs
	u := e.baseURL
	bearer = e.bearer
	expiresAt = e.expiresAt
	s.provCredMu.RUnlock()
	return slices.Clone(allowed), slices.Clone(keyAllowed), cloneURL(u), bearer, keyVal, expiresAt, true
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
	allowed := slices.Clone(allowedProjectIDs)
	keyAllowed := slices.Clone(keyAllowedProjectIDs)
	clonedURL := cloneURL(baseURL)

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
	if old, exists := s.provCredCache[key]; exists {
		s.removeProvCredLocked(old)
	}
	for pruned := 0; pruned < maxExpiredPrunePerPut && len(s.provCredHeap) > 0 && !now.Before(s.provCredHeap[0].entry.expiresAt); pruned++ {
		s.removeProvCredLocked(s.provCredHeap[0].entry)
	}
	for len(s.provCredCache) >= maxEntries && len(s.provCredHeap) > 0 {
		s.removeProvCredLocked(s.provCredHeap[0].entry)
	}
	s.insertProvCredLocked(&providerCredCacheEntry{
		key:                  key,
		allowedProjectIDs:    allowed,
		keyAllowedProjectIDs: keyAllowed,
		baseURL:              clonedURL,
		bearer:               bearer,
		keyBytes:             copied,
		expiresAt:            expiresAt,
		globalEpoch:          genGlobal,
		tenantEpoch:          genTenant,
	})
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
