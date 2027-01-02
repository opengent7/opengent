package service

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type CredentialService struct {
	store           Store
	box             *secret.Box
	audit           *audit.Recorder
	clk             clock.Clock
	failedPlugins   []string
	oauthHTTPClient *http.Client
	oauthRefreshSF  singleflight.Group
	credLocks       [64]sync.Mutex

	cacheTTL        atomic.Int64
	cacheMaxEntries int

	closed                   atomic.Bool
	singleProcessCache       atomic.Bool
	pubsubAttached           atomic.Bool
	pubsubLive               atomic.Bool
	globalEpoch              atomic.Uint64
	tenantEpochs             sync.Map
	routeEpochMu             sync.Mutex
	routeEpochGen            atomic.Pointer[routeEpochGen]
	routeEpochMaxTenants     int
	testAfterGlobalEpochBump func()

	pubsubMu          sync.Mutex
	pubsubCancel      context.CancelFunc
	pubsubDone        chan struct{}
	pubsubReadyCh     chan struct{}
	pubsubReadyClosed bool

	sweeperMu      sync.Mutex
	sweeperStarted atomic.Bool
	sweeperStop    chan struct{}
	sweeperDone    chan struct{}
	sweepInterval  time.Duration

	routeMu       sync.RWMutex
	routeCache    map[modelRouteCacheKey]*routeCacheEntry
	routeByTenant map[string]*routeCacheEntry
	routeHeap     []routeHeapNode
	routeBaseTime time.Time
	routeSeq      uint64
	routeSF       singleflight.Group

	credMu         sync.RWMutex
	credCache      map[modelCredCacheKey]*credCacheEntry
	credByTenant   map[string]*credCacheEntry
	credByProvider map[providerCredCacheKey]*credCacheEntry
	credByAccount  map[credAccountIndexKey]*credCacheEntry
	credHeap       []credHeapNode
	credBaseTime   time.Time
	credSeq        uint64
	credSF         singleflight.Group

	provCredMu       sync.RWMutex
	provCredCache    map[providerCredCacheKey]*providerCredCacheEntry
	provCredByTenant map[string]*providerCredCacheEntry
	provCredHeap     []provCredHeapNode
	provCredBaseTime time.Time
	provCredSeq      uint64
	provCredSF       singleflight.Group
}

func (s *CredentialService) lockAccountCred(key string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	mu := &s.credLocks[h.Sum32()%uint32(len(s.credLocks))]
	mu.Lock()
	return mu.Unlock
}

func (s *CredentialService) SetPluginIntegrityFailures(keys []string) {
	s.failedPlugins = slices.Clone(keys)
	s.InvalidateAll()
}

func (s *CredentialService) SetAuditRecorder(rec *audit.Recorder) {
	s.audit = rec
}

func (s *CredentialService) SetClock(clk clock.Clock) {
	s.clk = clk
}

func (s *CredentialService) SetCacheTTL(ttl time.Duration) {
	s.cacheTTL.Store(int64(ttl))
	s.InvalidateAll()
}

func NewCredentialService(st Store, box *secret.Box) *CredentialService {
	s := &CredentialService{
		store:            st,
		box:              box,
		cacheMaxEntries:  defaultModelGatewayCacheMaxEntries,
		routeCache:       make(map[modelRouteCacheKey]*routeCacheEntry),
		routeByTenant:    make(map[string]*routeCacheEntry),
		credCache:        make(map[modelCredCacheKey]*credCacheEntry),
		credByTenant:     make(map[string]*credCacheEntry),
		credByProvider:   make(map[providerCredCacheKey]*credCacheEntry),
		credByAccount:    make(map[credAccountIndexKey]*credCacheEntry),
		provCredCache:    make(map[providerCredCacheKey]*providerCredCacheEntry),
		provCredByTenant: make(map[string]*providerCredCacheEntry),
	}
	s.cacheTTL.Store(int64(defaultModelGatewayCacheTTL))
	gatewayCacheBus.register(s)
	return s
}

var (
	_ gateway.CredentialResolver            = (*CredentialService)(nil)
	_ gateway.BatchCredentialCallerResolver = (*CredentialService)(nil)
)

func (s *CredentialService) ResolveCredential(ctx context.Context, instanceID, certSerial, providerID string) (gateway.Upstream, error) {
	meta, inst, err := s.resolveCaller(ctx, instanceID, certSerial)
	if err != nil {
		return meta, err
	}
	if err := ctx.Err(); err != nil {
		return meta, err
	}
	key := providerCredCacheKey{tenantID: inst.TenantID, providerID: providerID}
	if s.cacheActive() {
		if allowed, keyAllowed, baseURL, bearer, keyVal, _, ok := s.getCachedProviderCred(key, s.now()); ok {
			meta.ProviderID = providerID
			if !domain.ProjectAllowed(allowed, inst.ProjectID) || !domain.ProjectAllowed(keyAllowed, inst.ProjectID) {
				return meta, gateway.ErrCredentialDenied
			}
			meta.BaseURL, meta.Bearer, meta.Key = baseURL, bearer, keyVal
			return meta, nil
		}
	}
	type providerCredLoaded struct {
		providerID           string
		allowedProjectIDs    []string
		keyAllowedProjectIDs []string
		baseURL              *url.URL
		bearer               bool
		keyVal               string
		expiresAt            time.Time
		deniedForLeader      bool
		upstreamErr          error
	}
	load := func(loadCtx context.Context, projectID string, writeCache bool, genGlobal, genTenant uint64) (providerCredLoaded, error) {
		startedAt := s.now()
		ttl := s.effectiveCacheTTL()
		expiresAt := startedAt.Add(ttl)
		var p sqlc.GetModelProviderWithKeyRow
		err := s.store.WithScope(loadCtx, store.Scope{TenantID: inst.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			p, err = q.GetModelProviderWithKey(loadCtx, sqlc.GetModelProviderWithKeyParams{TenantID: inst.TenantID, ID: providerID})
			return err
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return providerCredLoaded{}, gateway.ErrCredentialDenied
		}
		if err != nil {
			return providerCredLoaded{}, fmt.Errorf("load model provider %s: %w", providerID, err)
		}
		allowed := slices.Clone(p.AllowedProjectIds)
		keyAllowed := slices.Clone(p.KeyAllowedProjectIds)
		if !domain.ProjectAllowed(allowed, projectID) || !domain.ProjectAllowed(keyAllowed, projectID) {
			return providerCredLoaded{
				providerID:           p.ID,
				allowedProjectIDs:    allowed,
				keyAllowedProjectIDs: keyAllowed,
				expiresAt:            expiresAt,
				deniedForLeader:      true,
			}, nil
		}
		up, keyBytes, err := s.providerUpstreamBytes(p)
		if err != nil {
			return providerCredLoaded{
				providerID:           p.ID,
				allowedProjectIDs:    allowed,
				keyAllowedProjectIDs: keyAllowed,
				expiresAt:            expiresAt,
				upstreamErr:          err,
			}, nil
		}
		defer clear(keyBytes)
		if writeCache && ttl > 0 {
			s.putCachedProviderCred(key, allowed, keyAllowed, up.BaseURL, up.Bearer, keyBytes, expiresAt, s.now(), genGlobal, genTenant)
		}
		return providerCredLoaded{
			providerID:           p.ID,
			allowedProjectIDs:    allowed,
			keyAllowedProjectIDs: keyAllowed,
			baseURL:              up.BaseURL,
			bearer:               up.Bearer,
			keyVal:               string(keyBytes),
			expiresAt:            expiresAt,
		}, nil
	}
	finalize := func(res providerCredLoaded) (gateway.Upstream, error) {
		meta.ProviderID = res.providerID
		if !domain.ProjectAllowed(res.allowedProjectIDs, inst.ProjectID) || !domain.ProjectAllowed(res.keyAllowedProjectIDs, inst.ProjectID) {
			return meta, gateway.ErrCredentialDenied
		}
		if res.upstreamErr != nil {
			return meta, res.upstreamErr
		}
		meta.BaseURL, meta.Bearer, meta.Key = cloneURL(res.baseURL), res.bearer, res.keyVal
		return meta, nil
	}
	directResolve := func(writeCache bool, genG, genT uint64) (gateway.Upstream, error) {
		res, lerr := load(ctx, inst.ProjectID, writeCache, genG, genT)
		if lerr != nil {
			return meta, lerr
		}
		return finalize(res)
	}
	if !s.cacheActive() {
		return directResolve(false, 0, 0)
	}
	genGlobal, genTenant := s.epochs(inst.TenantID)
	sfKey := providerCredSingleflightKey(inst.TenantID, providerID, genGlobal, genTenant)
	ch := s.provCredSF.DoChan(sfKey, func() (any, error) {
		if !s.cacheActive() {
			return nil, errCacheBypassed
		}
		if curG, curT := s.epochs(inst.TenantID); curG != genGlobal || curT != genTenant {
			return nil, errCacheEpochChanged
		}
		if allowed, keyAllowed, baseURL, bearer, keyVal, exp, ok := s.getCachedProviderCred(key, s.now()); ok {
			return providerCredLoaded{
				providerID:           key.providerID,
				allowedProjectIDs:    allowed,
				keyAllowedProjectIDs: keyAllowed,
				baseURL:              baseURL,
				bearer:               bearer,
				keyVal:               keyVal,
				expiresAt:            exp,
			}, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), modelGatewayCacheFetchTimeout)
		defer cancel()
		return load(fetchCtx, inst.ProjectID, true, genGlobal, genTenant)
	})
	select {
	case <-ctx.Done():
		return meta, ctx.Err()
	case r := <-ch:
		curG, curT := s.epochs(inst.TenantID)
		stale := !s.cacheActive() || curG != genGlobal || curT != genTenant
		if r.Err != nil {
			if errors.Is(r.Err, errCacheBypassed) || errors.Is(r.Err, errCacheEpochChanged) || stale {
				return directResolve(false, 0, 0)
			}
			return meta, r.Err
		}
		res := r.Val.(providerCredLoaded)
		if stale || !s.now().Before(res.expiresAt) {
			return directResolve(false, 0, 0)
		}
		if !domain.ProjectAllowed(res.allowedProjectIDs, inst.ProjectID) || !domain.ProjectAllowed(res.keyAllowedProjectIDs, inst.ProjectID) {
			meta.ProviderID = res.providerID
			return meta, gateway.ErrCredentialDenied
		}
		if res.deniedForLeader {
			freshG, freshT := s.epochs(inst.TenantID)
			return directResolve(s.cacheActive(), freshG, freshT)
		}
		return finalize(res)
	}
}

func (s *CredentialService) providerUpstream(p sqlc.GetModelProviderWithKeyRow) (gateway.Upstream, error) {
	up, keyBytes, err := s.providerUpstreamBytes(p)
	if err != nil {
		return gateway.Upstream{}, err
	}
	defer clear(keyBytes)
	up.Key = string(keyBytes)
	return up, nil
}

func (s *CredentialService) providerUpstreamBytes(p sqlc.GetModelProviderWithKeyRow) (gateway.Upstream, []byte, error) {
	raw := domain.LegacyModelProviderEffectiveURL(p.Type, p.BaseUrl)
	base, err := url.Parse(raw)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return gateway.Upstream{}, nil, fmt.Errorf("model provider %s has an invalid base URL", p.ID)
	}
	var key []byte
	if p.SecretID.Valid {
		if !domain.BoundDestinationAllowsURL(p.KeyBoundDestination, raw, false) {
			return gateway.Upstream{}, nil, gateway.ErrCredentialDenied
		}
		key, err = openSecretValue(s.box, p.TenantID, p.SecretID.String, p.KeyEnc, p.KeyBoundDestination, p.KeyAadVersion)
	} else {
		key, err = s.box.Open(p.ApiKeyEnc, legacyKeyPurpose(p.TenantID, p.ID))
	}
	if err != nil {
		return gateway.Upstream{}, nil, fmt.Errorf("decrypt api key of %s: %w", p.ID, err)
	}
	return gateway.Upstream{
		TenantID: p.TenantID, ProviderID: p.ID, BaseURL: base,
		Bearer: p.Type != domain.ModelProviderAnthropic || p.BaseUrl != "",
	}, key, nil
}

var _ gateway.ModelProviderProbeResolver = (*CredentialService)(nil)

func (s *CredentialService) ModelProviderProbe(ctx context.Context, tenantID, providerID string) (gateway.Upstream, string, error) {
	var p sqlc.GetModelProviderWithKeyRow
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		p, err = q.GetModelProviderWithKey(ctx, sqlc.GetModelProviderWithKeyParams{TenantID: tenantID, ID: providerID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, "", gateway.ErrModelProviderNotFound
	}
	if err != nil {
		return gateway.Upstream{}, "", fmt.Errorf("load model provider %s: %w", providerID, err)
	}
	up, err := s.providerUpstream(p)
	return up, p.Type, err
}

func (s *CredentialService) ResolveCaller(ctx context.Context, instanceID, certSerial string) (gateway.Upstream, error) {
	meta, _, err := s.resolveCaller(ctx, instanceID, certSerial)
	return meta, err
}

func (s *CredentialService) ResolveCallers(ctx context.Context, callers []gateway.CredentialCaller) (map[gateway.CredentialCaller]bool, error) {
	if len(callers) == 0 {
		return nil, nil
	}
	uniqueIDs := make([]string, 0, len(callers))
	seen := make(map[string]struct{}, len(callers))
	for _, c := range callers {
		if _, ok := seen[c.InstanceID]; !ok {
			seen[c.InstanceID] = struct{}{}
			uniqueIDs = append(uniqueIDs, c.InstanceID)
		}
	}
	byID := make(map[string]sqlc.GetInstanceCredentialIdentityRow, len(uniqueIDs))
	const maxBatch = 256
	for start := 0; start < len(uniqueIDs); start += maxBatch {
		end := min(start+maxBatch, len(uniqueIDs))
		chunk := uniqueIDs[start:end]
		var chunkRows []sqlc.ListInstanceCredentialIdentitiesByIDsRow
		err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			chunkRows, err = q.ListInstanceCredentialIdentitiesByIDs(ctx, chunk)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("batch load instance credentials: %w", err)
		}
		for _, row := range chunkRows {
			byID[row.ID] = sqlc.GetInstanceCredentialIdentityRow(row)
		}
	}
	valid := make(map[gateway.CredentialCaller]bool, len(callers))
	for _, c := range callers {
		row, ok := byID[c.InstanceID]
		if !ok {
			valid[c] = false
			continue
		}
		valid[c] = credentialCallerValid(row, c.CertSerial)
	}
	return valid, nil
}

func (s *CredentialService) resolveCaller(ctx context.Context, instanceID, certSerial string) (gateway.Upstream, sqlc.GetInstanceCredentialIdentityRow, error) {
	var inst sqlc.GetInstanceCredentialIdentityRow
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstanceCredentialIdentity(ctx, instanceID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, inst, gateway.ErrCredentialDenied
	}
	if err != nil {
		return gateway.Upstream{}, inst, fmt.Errorf("load instance %s: %w", instanceID, err)
	}
	meta := gateway.Upstream{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: inst.OwnerID, TargetScope: domain.LLMTargetTenant}
	if inst.OnPool {
		meta.TargetScope = domain.LLMTargetPlatform
	}
	if !credentialCallerValid(inst, certSerial) {
		return meta, inst, gateway.ErrCredentialDenied
	}
	return meta, inst, nil
}

func credentialCallerValid(inst sqlc.GetInstanceCredentialIdentityRow, certSerial string) bool {
	return !inst.CapabilityRevocationPending && inst.TunnelCertSerial != "" && inst.TunnelCertSerial == certSerial &&
		inst.State != string(domain.StateStopping) && slices.Contains(domain.RunningStates(), inst.State) && callerAccessActive(inst)
}

func callerAccessActive(inst sqlc.GetInstanceCredentialIdentityRow) bool {
	return inst.TenantStatus == "active" && inst.ProjectStatus == "active" && inst.UserStatus == "active" &&
		inst.MembershipStatus == "active" && inst.OwnerInProject
}
