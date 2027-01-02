package service

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/auth/idp"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

const (
	loginStateTTL               = 10 * time.Minute
	ssoCompletionTTL            = 2 * time.Minute
	actionSSO                   = "oidcLogin"
	ssoAuditTTL                 = 5 * time.Second
	oidcProviderCacheMaxEntries = 256
	oidcProviderCacheTTL        = 10 * time.Minute
	oidcDiscoveryTimeout        = 15 * time.Second
)

var errSSOMembershipSlowPath = errors.New("sso membership requires slow path")

type oidcProviderEntry struct {
	issuer    string
	provider  *oidc.Provider
	expiresAt time.Time
}

type oidcProviderCache struct {
	mu               sync.Mutex
	entries          map[string]*list.Element
	order            list.List
	sf               singleflight.Group
	evictSeq         uint64
	maxEntries       int
	ttl              time.Duration
	discoveryTimeout time.Duration
}

func normalizeOIDCIssuerKey(issuer string) string {
	return strings.TrimRight(strings.TrimSpace(issuer), "/")
}

func (c *oidcProviderCache) maxSize() int {
	if c.maxEntries > 0 {
		return c.maxEntries
	}
	return oidcProviderCacheMaxEntries
}

func (c *oidcProviderCache) entryTTL() time.Duration {
	if c.ttl > 0 {
		return c.ttl
	}
	return oidcProviderCacheTTL
}

func (c *oidcProviderCache) fetchTimeout() time.Duration {
	if c.discoveryTimeout > 0 {
		return c.discoveryTimeout
	}
	return oidcDiscoveryTimeout
}

func (c *oidcProviderCache) getLocked(key string, now time.Time) (*oidc.Provider, bool) {
	elem, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	entry := elem.Value.(*oidcProviderEntry)
	if !now.Before(entry.expiresAt) {
		c.order.Remove(elem)
		delete(c.entries, key)
		return nil, false
	}
	c.order.MoveToFront(elem)
	return entry.provider, true
}

func (c *oidcProviderCache) putLocked(key string, provider *oidc.Provider, now time.Time) {
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
		c.order.Init()
	}
	expiresAt := now.Add(c.entryTTL())
	if elem, ok := c.entries[key]; ok {
		entry := elem.Value.(*oidcProviderEntry)
		entry.provider = provider
		entry.expiresAt = expiresAt
		c.order.MoveToFront(elem)
		return
	}
	elem := c.order.PushFront(&oidcProviderEntry{
		issuer:    key,
		provider:  provider,
		expiresAt: expiresAt,
	})
	c.entries[key] = elem
	maxEntries := c.maxSize()
	for len(c.entries) > maxEntries {
		tail := c.order.Back()
		if tail == nil {
			break
		}
		c.order.Remove(tail)
		delete(c.entries, tail.Value.(*oidcProviderEntry).issuer)
	}
}

func (c *oidcProviderCache) getOrFetch(ctx context.Context, issuer string, client *http.Client, nowFn func() time.Time) (*oidc.Provider, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := normalizeOIDCIssuerKey(issuer)
	if key == "" {
		return oidc.NewProvider(oidc.ClientContext(ctx, client), issuer)
	}
	now := nowFn()
	c.mu.Lock()
	if provider, ok := c.getLocked(key, now); ok {
		c.mu.Unlock()
		return provider, nil
	}
	timeout := c.fetchTimeout()
	c.mu.Unlock()

	ch := c.sf.DoChan(key, func() (any, error) {
		c.mu.Lock()
		if provider, ok := c.getLocked(key, nowFn()); ok {
			c.mu.Unlock()
			return provider, nil
		}
		fetchSeq := c.evictSeq
		c.mu.Unlock()

		fetchCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		provider, err := oidc.NewProvider(oidc.ClientContext(fetchCtx, client), key)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		if c.evictSeq == fetchSeq {
			c.putLocked(key, provider, nowFn())
		}
		c.mu.Unlock()
		return provider, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*oidc.Provider), nil
	}
}

func (c *oidcProviderCache) evict(issuer string) {
	key := normalizeOIDCIssuerKey(issuer)
	if key == "" {
		return
	}
	c.mu.Lock()
	if elem, ok := c.entries[key]; ok {
		c.order.Remove(elem)
		delete(c.entries, key)
	}
	c.evictSeq++
	c.sf.Forget(key)
	c.mu.Unlock()
}

type SSOService struct {
	store         Store
	audit         *audit.Recorder
	box           *secret.Box
	auth          *AuthService
	limiter       Limiter
	clock         clock.Clock
	publicURL     string
	client        *http.Client
	logger        *slog.Logger
	notifier      *notify.Notifier
	development   bool
	flowV2        bool
	idpEndpoints  idp.Endpoints
	oidcProviders oidcProviderCache
}

func (s *SSOService) now() time.Time {
	if s.clock != nil {
		return s.clock.Now()
	}
	return time.Now()
}

func (s *SSOService) oidcProvider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	return s.oidcProviders.getOrFetch(ctx, issuer, s.client, s.now)
}

func (s *SSOService) evictOIDCProvider(issuer string) {
	s.oidcProviders.evict(issuer)
}

func (s *SSOService) SetFlowV2(enabled bool) { s.flowV2 = enabled }

func NewSSOService(s Store, rec *audit.Recorder, box *secret.Box, a *AuthService, limiter Limiter,
	c clock.Clock, publicURL string, logger *slog.Logger, notifier *notify.Notifier, development bool,
) *SSOService {
	return &SSOService{
		store: s, audit: rec, box: box, auth: a, limiter: limiter, clock: c, publicURL: publicURL,
		client: newOIDCClient(development), logger: logger, notifier: notifier, development: development,
		idpEndpoints: idp.DefaultEndpoints(),
	}
}

type SSOConfig struct {
	Protocol          string
	OrgID             string
	AgentID           string
	Issuer            string
	ClientID          string
	ClientSecretLast4 string
	GroupsClaim       string
	RoleMappings      []domain.RoleMapping
	DefaultRole       string
	Enabled           bool
	CallbackURL       string
	LoginURL          string
}

func (s *SSOService) view(p sqlc.TenantSsoProvider, slug string) (*SSOConfig, error) {
	var ms []domain.RoleMapping
	if err := json.Unmarshal(p.RoleMappings, &ms); err != nil {
		return nil, err
	}
	loginURL := s.publicURL + "/api/v1/auth/oidc/" + slug + "/authorize"
	if s.flowV2 {
		loginURL = s.publicURL + "/admin/login?" + url.Values{"sso_tenant": {slug}}.Encode()
	}
	return &SSOConfig{
		Protocol: p.Protocol, OrgID: p.OrgID, AgentID: p.AgentID, Issuer: p.Issuer, ClientID: p.ClientID, ClientSecretLast4: p.ClientSecretLast4, GroupsClaim: p.GroupsClaim,
		RoleMappings: ms, DefaultRole: p.DefaultRole.String, Enabled: p.Enabled,
		CallbackURL: s.callbackURL(slug), LoginURL: loginURL,
	}, nil
}

func (s *SSOService) callbackURL(slug string) string {
	return s.publicURL + "/api/v1/auth/oidc/" + slug + "/callback"
}

func (s *SSOService) Get(ctx context.Context) (*SSOConfig, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.SSOManage); err != nil {
		return nil, err
	}
	var out *SSOConfig
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		prov, err := q.GetTenantSSOProvider(ctx, sc.TenantID)
		if err != nil {
			return notFoundOr(err, "sso")
		}
		out, err = s.view(prov, sc.Slug)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get sso of %s: %w", sc.TenantID, err)
	}
	return out, nil
}

type SSOConfigInput struct {
	Protocol     string
	OrgID        string
	AgentID      string
	Issuer       string
	ClientID     string
	ClientSecret *string
	GroupsClaim  string
	RoleMappings []domain.RoleMapping
	DefaultRole  string
	Enabled      bool
}

func (s *SSOService) Put(ctx context.Context, in SSOConfigInput) (*SSOConfig, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.SSOManage); err != nil {
		return nil, err
	}
	if in.ClientID = strings.TrimSpace(in.ClientID); in.ClientID == "" || len(in.ClientID) > 256 {
		return nil, invalidArgument("client_id", errors.New("client_id must be 1-256 characters"))
	}
	if err := normalizeSSOProtocol(&in, s.development); err != nil {
		return nil, err
	}
	if in.GroupsClaim = strings.TrimSpace(in.GroupsClaim); in.GroupsClaim == "" {
		in.GroupsClaim = "groups"
	}
	if len(in.GroupsClaim) > 64 {
		return nil, invalidArgument("groups_claim", errors.New("groups_claim is too long"))
	}
	if err := domain.ValidateRoleMappings(in.RoleMappings); err != nil {
		return nil, invalidArgument("role_mappings", err)
	}
	if in.DefaultRole != "" {
		if err := domain.ValidateTenantRole(in.DefaultRole); err != nil {
			return nil, invalidArgument("default_role", err)
		}
	}
	if in.RoleMappings == nil {
		in.RoleMappings = []domain.RoleMapping{}
	}
	mappings, err := json.Marshal(in.RoleMappings)
	if err != nil {
		return nil, err
	}
	purpose := "tenant_sso:" + sc.TenantID
	var (
		out        *SSOConfig
		prevIssuer string
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		existing, err := q.GetTenantSSOProvider(ctx, sc.TenantID)
		hasExisting := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if hasExisting {
			prevIssuer = existing.Issuer
		}
		arg := sqlc.UpsertTenantSSOProviderParams{
			ID: ids.New(ids.SSOProvider), TenantID: sc.TenantID, Issuer: in.Issuer, ClientID: in.ClientID,
			GroupsClaim: in.GroupsClaim, RoleMappings: mappings, Enabled: in.Enabled,
			DefaultRole: pgtype.Text{String: in.DefaultRole, Valid: in.DefaultRole != ""},
			Protocol:    in.Protocol, OrgID: in.OrgID, AgentID: in.AgentID,
		}
		switch {
		case in.ClientSecret != nil && *in.ClientSecret != "":
			if len(*in.ClientSecret) > 1024 {
				return invalidArgument("client_secret", errors.New("client_secret is too long"))
			}
			enc, err := s.box.Seal([]byte(*in.ClientSecret), purpose)
			if errors.Is(err, secret.ErrNotConfigured) {
				return errs.Wrap(errs.CodeUnavailable, "secret storage is not configured", err)
			}
			if err != nil {
				return err
			}
			arg.ClientSecretEnc, arg.ClientSecretLast4 = enc, secret.Last4(*in.ClientSecret)
		case hasExisting:
			if in.Issuer != existing.Issuer || in.Protocol != existing.Protocol {
				return invalidArgument("client_secret", errors.New("client_secret is required when changing issuer or protocol"))
			}
			arg.ClientSecretEnc, arg.ClientSecretLast4 = existing.ClientSecretEnc, existing.ClientSecretLast4
		default:
			return invalidArgument("client_secret", errors.New("client_secret is required"))
		}
		prov, err := q.UpsertTenantSSOProvider(ctx, arg)
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "putTenantSSO", ResourceType: "tenant", ResourceID: sc.TenantID,
			Params: map[string]any{
				"protocol": in.Protocol, "org_id": in.OrgID, "agent_id": in.AgentID, "issuer": in.Issuer, "client_id": in.ClientID, "secret_changed": in.ClientSecret != nil && *in.ClientSecret != "",
				"role_mappings": in.RoleMappings, "default_role": in.DefaultRole, "enabled": in.Enabled,
			},
		}); err != nil {
			return err
		}
		out, err = s.view(prov, sc.Slug)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("put sso of %s: %w", sc.TenantID, err)
	}
	s.evictOIDCProvider(prevIssuer)
	if normalizeOIDCIssuerKey(in.Issuer) != normalizeOIDCIssuerKey(prevIssuer) {
		s.evictOIDCProvider(in.Issuer)
	}
	return out, nil
}

type SSOTestResult struct {
	OK                    bool
	AuthorizationEndpoint string
	Error                 string
}

func (s *SSOService) Test(ctx context.Context) (*SSOTestResult, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.SSOManage); err != nil {
		return nil, err
	}
	var prov sqlc.TenantSsoProvider
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		prov, err = q.GetTenantSSOProvider(ctx, sc.TenantID)
		if err != nil {
			return notFoundOr(err, "sso")
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "testTenantSSO", ResourceType: "tenant", ResourceID: sc.TenantID})
	})
	if err != nil {
		return nil, fmt.Errorf("test sso of %s: %w", sc.TenantID, err)
	}
	if prov.Protocol != ssoProtocolOIDC {
		p, err := s.domesticProvider(prov, sc.Slug)
		if err != nil {
			return nil, err
		}
		if err := p.CheckCredentials(ctx); err != nil {
			s.logger.InfoContext(ctx, "sso credential check failed", "protocol", prov.Protocol)
			return &SSOTestResult{Error: "the identity provider rejected the app credentials"}, nil
		}
		return &SSOTestResult{OK: true, AuthorizationEndpoint: p.AuthEndpoint()}, nil
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, s.client), prov.Issuer)
	if err != nil {
		return &SSOTestResult{Error: "OIDC discovery failed"}, nil
	}
	return &SSOTestResult{OK: true, AuthorizationEndpoint: provider.Endpoint().AuthURL}, nil
}

type SSOTestDraftInput struct {
	Protocol     string
	Issuer       string
	ClientID     string
	OrgID        string
	AgentID      string
	ClientSecret *string
}

func (s *SSOService) TestDraft(ctx context.Context, in SSOTestDraftInput) (*SSOTestResult, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.SSOManage); err != nil {
		return nil, err
	}
	cfg := SSOConfigInput{
		Protocol: strings.TrimSpace(in.Protocol),
		Issuer:   in.Issuer,
		ClientID: strings.TrimSpace(in.ClientID),
		OrgID:    in.OrgID,
		AgentID:  in.AgentID,
	}
	if err := normalizeSSOProtocolInput(&cfg, false, s.development); err != nil {
		return nil, err
	}
	if cfg.Protocol != ssoProtocolOIDC && (cfg.ClientID == "" || len(cfg.ClientID) > 256) {
		return nil, invalidArgument("client_id", errors.New("client_id must be 1-256 characters"))
	}
	if in.ClientSecret != nil && len(*in.ClientSecret) > 1024 {
		return nil, invalidArgument("client_secret", errors.New("client_secret is too long"))
	}
	var resolvedSecret string
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if cfg.Protocol != ssoProtocolOIDC {
			if in.ClientSecret != nil && *in.ClientSecret != "" {
				resolvedSecret = *in.ClientSecret
			} else {
				existing, err := q.GetTenantSSOProvider(ctx, sc.TenantID)
				if errors.Is(err, pgx.ErrNoRows) {
					return invalidArgument("client_secret", errors.New("client_secret is required"))
				}
				if err != nil {
					return err
				}
				if existing.Protocol != cfg.Protocol || existing.ClientID != cfg.ClientID {
					return invalidArgument("client_secret", errors.New("client_secret is required when changing protocol or client_id"))
				}
				rawSecret, err := s.box.Open(existing.ClientSecretEnc, "tenant_sso:"+sc.TenantID)
				if err != nil {
					return fmt.Errorf("decrypt client secret for %s: %w", sc.TenantID, err)
				}
				resolvedSecret = string(rawSecret)
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "testTenantSSODraft", ResourceType: "tenant", ResourceID: sc.TenantID,
			Params: map[string]any{"protocol": cfg.Protocol},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("test sso draft of %s: %w", sc.TenantID, err)
	}
	if cfg.Protocol != ssoProtocolOIDC {
		prov, err := s.domesticProviderWithSecret(cfg.Protocol, cfg.ClientID, resolvedSecret, cfg.AgentID, sc.Slug)
		if err != nil {
			return nil, err
		}
		if err := prov.CheckCredentials(ctx); err != nil {
			s.logger.InfoContext(ctx, "sso draft credential check failed", "protocol", cfg.Protocol)
			return &SSOTestResult{Error: "the identity provider rejected the app credentials"}, nil
		}
		return &SSOTestResult{OK: true, AuthorizationEndpoint: prov.AuthEndpoint()}, nil
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, s.client), cfg.Issuer)
	if err != nil {
		return &SSOTestResult{Error: "OIDC discovery failed"}, nil
	}
	return &SSOTestResult{OK: true, AuthorizationEndpoint: provider.Endpoint().AuthURL}, nil
}

type SSOError struct {
	Reason string
	cause  error
}

func (e *SSOError) Error() string { return "sso login failed: " + e.Reason }

func (e *SSOError) Unwrap() error { return e.cause }

func ssoErr(reason string, cause error) error { return &SSOError{Reason: reason, cause: cause} }

func (s *SSOService) loadEnabled(ctx context.Context, slug string) (sqlc.Tenant, sqlc.TenantSsoProvider, error) {
	var (
		t    sqlc.Tenant
		prov sqlc.TenantSsoProvider
	)
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if t, err = q.GetTenantBySlug(ctx, slug); err != nil {
			return err
		}
		prov, err = q.GetTenantSSOProvider(ctx, t.ID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!prov.Enabled || t.Status != domain.TenantActive)) {
		return t, prov, ssoErr("not_configured", err)
	}
	if err != nil {
		return t, prov, fmt.Errorf("load sso for %q: %w", slug, err)
	}
	return t, prov, nil
}

func (s *SSOService) oidcAuthorizeConfig(ctx context.Context, slug string, prov sqlc.TenantSsoProvider) (*oauth2.Config, error) {
	provider, err := s.oidcProvider(ctx, prov.Issuer)
	if err != nil {
		return nil, ssoErr("idp_unavailable", err)
	}
	return &oauth2.Config{
		ClientID: prov.ClientID, Endpoint: provider.Endpoint(),
		RedirectURL: s.callbackURL(slug), Scopes: []string{oidc.ScopeOpenID, "email", "profile", prov.GroupsClaim},
	}, nil
}

func (s *SSOService) oauthConfig(ctx context.Context, slug string, prov sqlc.TenantSsoProvider) (*oidc.Provider, *oauth2.Config, error) {
	provider, err := s.oidcProvider(ctx, prov.Issuer)
	if err != nil {
		return nil, nil, ssoErr("idp_unavailable", err)
	}
	clientSecret, err := s.box.Open(prov.ClientSecretEnc, "tenant_sso:"+prov.TenantID)
	if err != nil {
		return nil, nil, fmt.Errorf("decrypt client secret for %s: %w", prov.TenantID, err)
	}
	defer clear(clientSecret)
	return provider, &oauth2.Config{
		ClientID: prov.ClientID, ClientSecret: string(clientSecret), Endpoint: provider.Endpoint(),
		RedirectURL: s.callbackURL(slug), Scopes: []string{oidc.ScopeOpenID, "email", "profile", prov.GroupsClaim},
	}, nil
}

type AuthorizeResult struct {
	Location      string
	BindingCookie string
	BindingMaxAge int
}

func (s *SSOService) Authorize(ctx context.Context, slug, returnTo, initiatorNonce, userAgent string) (*AuthorizeResult, error) {
	if ok, _ := s.limiter.Allow("sso:ip:" + clientinfo.From(ctx).IP); !ok {
		return nil, ssoErr("rate_limited", nil)
	}
	initiatorNonce = strings.TrimSpace(initiatorNonce)
	if len(initiatorNonce) > 128 {
		return nil, ssoErr("invalid_state", nil)
	}
	safeReturn := domain.SafeReturnTo(returnTo)
	if s.flowV2 && initiatorNonce == "" {
		q := url.Values{"sso_tenant": {slug}}
		if safeReturn != "/" {
			q.Set("return_to", safeReturn)
		}
		return &AuthorizeResult{Location: s.publicURL + "/admin/login?" + q.Encode()}, nil
	}
	t, prov, err := s.loadEnabled(ctx, slug)
	if err != nil {
		return nil, err
	}
	var (
		cfg      *oauth2.Config
		domestic idp.Provider
	)
	if prov.Protocol == ssoProtocolOIDC {
		cfg, err = s.oidcAuthorizeConfig(ctx, slug, prov)
	} else {
		domestic, err = s.domesticProvider(prov, slug)
	}
	if err != nil {
		return nil, err
	}
	state, nonce, verifier := randomToken(), randomToken(), oauth2.GenerateVerifier()
	var target string
	inApp := false
	if domestic != nil {
		target, inApp = domesticAuthURL(domestic, userAgent, state, oauth2.S256ChallengeFromVerifier(verifier))
	} else {
		target = cfg.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	}
	flowVersion := int16(1)
	var bindingSecret, bindingHash string
	var bindingMaxAge int
	if s.flowV2 {
		flowVersion = 2
		bindingSecret = randomToken()
		bindingHash = auth.HashToken(bindingSecret)
		bindingMaxAge = int((2 * loginStateTTL).Seconds())
	}
	now := s.clock.Now()
	err = s.store.WithScope(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries) error {
		if err := q.DeleteExpiredOIDCLoginStates(ctx, sqlc.DeleteExpiredOIDCLoginStatesParams{TenantID: t.ID, Now: ts(now)}); err != nil {
			return err
		}
		return q.CreateOIDCLoginState(ctx, sqlc.CreateOIDCLoginStateParams{
			IdentityRevision: prov.IdentityRevision, StateHash: auth.HashToken(state), TenantID: t.ID, CodeVerifier: verifier, Nonce: nonce,
			ReturnTo: safeReturn, ExpiresAt: ts(now.Add(loginStateTTL)), InApp: inApp,
			FlowVersion:        flowVersion,
			BrowserBindingHash: pgtype.Text{String: bindingHash, Valid: bindingHash != ""},
			InitiatorNonce:     pgtype.Text{String: initiatorNonce, Valid: initiatorNonce != ""},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("save login state: %w", err)
	}
	return &AuthorizeResult{Location: target, BindingCookie: bindingSecret, BindingMaxAge: bindingMaxAge}, nil
}

type CallbackResult struct {
	Tokens         *Tokens
	ReturnTo       string
	FlowVersion    int16
	CompletionCode string
	InitiatorNonce string
}

func (s *SSOService) Callback(ctx context.Context, slug, code, state, idpError, bindingCookie string) (*CallbackResult, error) {
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow("sso:callback:ip:" + clientinfo.From(ctx).IP); !ok {
			return nil, rateLimited(retry)
		}
	}
	res, tenantID, err := s.callback(ctx, slug, code, state, idpError, bindingCookie)
	if err != nil {
		s.recordSSOFailure(ctx, tenantID, actionSSO, "callback", err)
		return nil, err
	}
	return res, nil
}

func (s *SSOService) recordSSOFailure(ctx context.Context, tenantID, action, stage string, err error) {
	if err == nil {
		return
	}
	reason := string(errs.From(err).Code)
	var se *SSOError
	if errors.As(err, &se) {
		if se.Reason == "verification_required" {
			return
		}
		reason = se.Reason
	}
	if tenantID == "" {
		s.logger.WarnContext(ctx, "anonymous sso failure", "action", action, "stage", stage, "reason", reason)
		return
	}
	entry := audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorUser, ActorID: "anonymous",
		Action: action, ResourceType: "tenant", ResourceID: tenantID, Result: audit.ResultFailure,
		Params: map[string]any{"stage": stage, "reason": reason},
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ssoAuditTTL)
	defer cancel()
	auditCtx = tenant.With(auditCtx, tenant.Scope{TenantID: tenantID})
	if err := s.store.WithTx(auditCtx, func(q *sqlc.Queries) error {
		return s.audit.Record(auditCtx, q, entry)
	}); err != nil {
		s.logger.ErrorContext(auditCtx, "audit sso failure", "action", action, "stage", stage)
	}
}

func bindingMatches(cookie string, storedHash pgtype.Text) bool {
	if cookie == "" || !storedHash.Valid || storedHash.String == "" {
		return false
	}
	got := auth.HashToken(cookie)
	return subtle.ConstantTimeCompare([]byte(got), []byte(storedHash.String)) == 1
}

func (s *SSOService) callback(ctx context.Context, slug, code, state, idpError, bindingCookie string) (*CallbackResult, string, error) {
	if idpError != "" {
		return nil, "", ssoErr("idp_denied", nil)
	}
	t, prov, err := s.loadEnabled(ctx, slug)
	if err != nil {
		return nil, "", err
	}
	stateHash := auth.HashToken(state)
	var (
		st          sqlc.OidcLoginState
		stateReason string
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries) error {
		row, err := q.LockOIDCLoginStateForCallback(ctx, sqlc.LockOIDCLoginStateForCallbackParams{
			TenantID: t.ID, StateHash: stateHash,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			stateReason = "invalid_state"
			return nil
		}
		if err != nil {
			return err
		}
		if row.TenantID != t.ID || row.IdentityRevision != prov.IdentityRevision || !row.ExpiresAt.Time.After(s.clock.Now()) {
			stateReason = "invalid_state"
			return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
				TenantID: t.ID, StateHash: stateHash,
			})
		}
		if row.FlowVersion == 2 {
			if !bindingMatches(bindingCookie, row.BrowserBindingHash) {
				stateReason = "invalid_state"
				return nil
			}
			st = row
			return nil
		}
		st, err = q.ConsumeOIDCLoginState(ctx, sqlc.ConsumeOIDCLoginStateParams{
			TenantID: t.ID, StateHash: stateHash,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			stateReason = "invalid_state"
			return nil
		}
		return err
	})
	if err != nil {
		return nil, "", err
	}
	if stateReason != "" {
		return nil, "", ssoErr(stateReason, nil)
	}
	var who ssoIdentity
	if prov.Protocol == ssoProtocolOIDC {
		who, err = s.oidcIdentity(ctx, slug, prov, st, code)
	} else {
		who, err = s.domesticIdentity(ctx, slug, prov, st, code)
	}
	if err != nil {
		return nil, t.ID, err
	}
	if who.subject == "" || len(who.subject) > 512 {
		return nil, t.ID, ssoErr("invalid_id_token", nil)
	}
	if _, err := ssoRole(prov, who.groups); err != nil {
		return nil, t.ID, err
	}
	if st.FlowVersion == 2 {
		res, err := s.callbackV2(ctx, t, prov, st, who, slug)
		return res, t.ID, err
	}
	candidate, err := s.identityUser(ctx, t.ID, prov.Issuer, who.subject)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, t.ID, err
	}
	var tokens *Tokens
	err = s.withSSOMembershipRetry(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries, useSlowPath bool) error {
		tokens = nil
		current, err := lockSSOProvider(ctx, q, t.ID, prov.Issuer, prov.IdentityRevision)
		if err != nil {
			return err
		}
		role, err := ssoRole(current, who.groups)
		if err != nil {
			return err
		}
		tokens, err = s.loginWithQueries(ctx, q, t.ID, prov.Issuer, who, candidate.ID, role, st.ExpiresAt.Time, useSlowPath)
		return err
	})
	if err != nil {
		return nil, t.ID, err
	}
	if tokens == nil {
		err = s.requestEmailVerification(ctx, t, prov, who.subject, who.email, who.name, who.groups, st.ReturnTo, 1, "", "")
		if err == nil {
			err = ssoErr("verification_required", nil)
		}
		return nil, t.ID, err
	}
	return &CallbackResult{Tokens: tokens, ReturnTo: st.ReturnTo, FlowVersion: 1}, t.ID, nil
}

func lockSSOProvider(ctx context.Context, q *sqlc.Queries, tenantID, issuer, revision string) (sqlc.TenantSsoProvider, error) {
	t, err := q.GetSSOTenantForShare(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && t.Status != domain.TenantActive) {
		return sqlc.TenantSsoProvider{}, ssoErr("not_configured", nil)
	}
	if err != nil {
		return sqlc.TenantSsoProvider{}, err
	}
	prov, err := q.GetSSOProviderForShare(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!prov.Enabled || prov.Issuer != issuer || revision == "" || prov.IdentityRevision != revision)) {
		return sqlc.TenantSsoProvider{}, ssoErr("not_configured", nil)
	}
	return prov, err
}

func ssoRole(prov sqlc.TenantSsoProvider, groups []string) (string, error) {
	var mappings []domain.RoleMapping
	if err := json.Unmarshal(prov.RoleMappings, &mappings); err != nil {
		return "", err
	}
	role, err := domain.MapRole(groups, mappings, prov.DefaultRole.String)
	if err != nil {
		return "", ssoErr("no_role", err)
	}
	return role, nil
}

func (s *SSOService) callbackV2(
	ctx context.Context,
	t sqlc.Tenant,
	prov sqlc.TenantSsoProvider,
	st sqlc.OidcLoginState,
	who ssoIdentity,
	slug string,
) (*CallbackResult, error) {
	groupsJSON, err := json.Marshal(who.groups)
	if err != nil {
		return nil, err
	}
	completionCode := slug + "." + randomToken()
	completionHash := auth.HashToken(completionCode)
	completionExpires := s.clock.Now().Add(ssoCompletionTTL)

	user, err := s.identityUser(ctx, t.ID, prov.Issuer, who.subject)
	if err == nil {
		if user.Status != "active" || user.IsSuperAdmin {
			_ = s.deleteLoginState(ctx, t.ID, st.StateHash)
			return nil, ssoErr("account_disabled", nil)
		}
		if err := s.transitionCompletion(ctx, st.IdentityRevision, sqlc.TransitionOIDCLoginStateToCompletionParams{
			TenantID: t.ID, StateHash: st.StateHash, CompletionCodeHash: pgtype.Text{String: completionHash, Valid: true},
			CompletionUserID: pgtype.Text{String: user.ID, Valid: true}, CompletionKind: pgtype.Text{String: "bound", Valid: true},
			CompletionIssuer: pgtype.Text{String: prov.Issuer, Valid: true}, CompletionSubject: pgtype.Text{String: who.subject, Valid: true},
			CompletionEmail: pgtype.Text{String: who.email, Valid: true}, CompletionName: pgtype.Text{String: who.name, Valid: true},
			CompletionGroups: groupsJSON, ExpiresAt: ts(completionExpires),
		}); err != nil {
			return nil, err
		}
		return &CallbackResult{
			FlowVersion: 2, CompletionCode: completionCode, InitiatorNonce: st.InitiatorNonce.String,
		}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	autoJoinDomain, canAutoJoin, err := s.checkAutoJoinCandidate(ctx, t.ID, who.email)
	if err != nil {
		return nil, err
	}
	if canAutoJoin {
		if err := s.transitionCompletion(ctx, st.IdentityRevision, sqlc.TransitionOIDCLoginStateToCompletionParams{
			TenantID: t.ID, StateHash: st.StateHash, CompletionCodeHash: pgtype.Text{String: completionHash, Valid: true},
			CompletionKind:   pgtype.Text{String: "auto_join", Valid: true},
			CompletionIssuer: pgtype.Text{String: prov.Issuer, Valid: true}, CompletionSubject: pgtype.Text{String: who.subject, Valid: true},
			CompletionEmail: pgtype.Text{String: who.email, Valid: true}, CompletionName: pgtype.Text{String: who.name, Valid: true},
			CompletionDomain: pgtype.Text{String: autoJoinDomain, Valid: true},
			CompletionGroups: groupsJSON, ExpiresAt: ts(completionExpires),
		}); err != nil {
			return nil, err
		}
		return &CallbackResult{
			FlowVersion: 2, CompletionCode: completionCode, InitiatorNonce: st.InitiatorNonce.String,
		}, nil
	}
	if err := s.deleteLoginState(ctx, t.ID, st.StateHash); err != nil {
		return nil, err
	}
	err = s.requestEmailVerification(
		ctx, t, prov, who.subject, who.email, who.name, who.groups, st.ReturnTo,
		2, st.BrowserBindingHash.String, st.InitiatorNonce.String,
	)
	if err == nil {
		err = ssoErr("verification_required", nil)
	}
	return nil, err
}

func (s *SSOService) lockPendingCallback(ctx context.Context, q *sqlc.Queries, tenantID, stateHash string) error {
	row, err := q.LockOIDCLoginStateForCallback(ctx, sqlc.LockOIDCLoginStateForCallbackParams{
		TenantID: tenantID, StateHash: stateHash,
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (row.FlowVersion != 2 || !row.ExpiresAt.Time.After(s.clock.Now()))) {
		return ssoErr("invalid_state", nil)
	}
	return err
}

func (s *SSOService) deleteLoginState(ctx context.Context, tenantID, stateHash string) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if err := s.lockPendingCallback(ctx, q, tenantID, stateHash); err != nil {
			return err
		}
		return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
			TenantID: tenantID, StateHash: stateHash,
		})
	})
}

func (s *SSOService) transitionCompletion(ctx context.Context, revision string, arg sqlc.TransitionOIDCLoginStateToCompletionParams) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: arg.TenantID}, func(q *sqlc.Queries) error {
		if err := s.lockPendingCallback(ctx, q, arg.TenantID, arg.StateHash); err != nil {
			return err
		}
		if _, err := lockSSOProvider(ctx, q, arg.TenantID, arg.CompletionIssuer.String, revision); err != nil {
			return err
		}
		_, err := q.TransitionOIDCLoginStateToCompletion(ctx, arg)
		if errors.Is(err, pgx.ErrNoRows) {
			return ssoErr("invalid_state", err)
		}
		return err
	})
}

func (s *SSOService) checkAutoJoinCandidate(ctx context.Context, tenantID, email string) (string, bool, error) {
	dom := emailDomain(email)
	var ok bool
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if _, err := q.GetUserByEmail(ctx, email); err == nil {
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := q.GetAutoJoinTenantDomain(ctx, sqlc.GetAutoJoinTenantDomainParams{
			TenantID: tenantID, Domain: dom,
		}); err == nil {
			ok = true
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	return dom, ok, err
}

func invalidSSOCompletion() error {
	return errs.New(errs.CodeUnauthenticated, "invalid or expired sso login completion")
}

func (s *SSOService) CompleteLogin(ctx context.Context, code, bindingCookie string) (_ *OIDCVerificationResult, retErr error) {
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow("sso:complete:" + clientinfo.From(ctx).IP); !ok {
			return nil, rateLimited(retry)
		}
	}
	var auditTenantID string
	defer func() { s.recordSSOFailure(ctx, auditTenantID, actionSSO, "complete", retErr) }()
	slug, secretPart, ok := strings.Cut(strings.TrimSpace(code), ".")
	if !ok || slug == "" || secretPart == "" || len(code) > 256 {
		return nil, invalidSSOCompletion()
	}
	var t sqlc.Tenant
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		t, err = q.GetTenantBySlug(ctx, slug)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, invalidSSOCompletion()
	}
	if err != nil {
		return nil, fmt.Errorf("load tenant for sso completion: %w", err)
	}
	codeHash := auth.HashToken(code)
	var (
		tokens      *Tokens
		returnTo    string
		completeErr error
	)
	err = s.withSSOMembershipRetry(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries, useSlowPath bool) error {
		tokens, returnTo, completeErr = nil, "", nil
		row, err := q.LockOIDCCompletion(ctx, sqlc.LockOIDCCompletionParams{
			TenantID: t.ID, CompletionCodeHash: pgtype.Text{String: codeHash, Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			completeErr = invalidSSOCompletion()
			return nil
		}
		if err != nil {
			return err
		}
		auditTenantID = row.TenantID
		reject := func() error {
			completeErr = invalidSSOCompletion()
			return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{TenantID: t.ID, StateHash: row.StateHash})
		}
		if !row.ExpiresAt.Time.After(s.clock.Now()) {
			return reject()
		}
		if !bindingMatches(bindingCookie, row.BrowserBindingHash) {
			return invalidSSOCompletion()
		}
		prov, err := lockSSOProvider(ctx, q, t.ID, row.CompletionIssuer.String, row.IdentityRevision)
		var failure *SSOError
		if errors.As(err, &failure) {
			return reject()
		}
		if err != nil {
			return err
		}
		who := ssoIdentity{subject: row.CompletionSubject.String, email: row.CompletionEmail.String, name: row.CompletionName.String}
		if who.subject == "" || len(who.subject) > 512 {
			return reject()
		}
		if err := json.Unmarshal(row.CompletionGroups, &who.groups); err != nil {
			return err
		}
		role, err := ssoRole(prov, who.groups)
		if errors.As(err, &failure) {
			return reject()
		}
		if err != nil {
			return err
		}
		switch row.CompletionKind.String {
		case "bound":
			if !row.CompletionUserID.Valid || row.CompletionUserID.String == "" {
				return reject()
			}
		case "auto_join":
			if row.CompletionUserID.Valid || !validEmail(who.email) ||
				(row.CompletionDomain.String != "" && row.CompletionDomain.String != emailDomain(who.email)) {
				return reject()
			}
		default:
			return reject()
		}
		tokens, err = s.loginWithQueries(ctx, q, t.ID, prov.Issuer, who, row.CompletionUserID.String, role, row.ExpiresAt.Time, useSlowPath)
		if errors.As(err, &failure) || (err == nil && tokens == nil) {
			return reject()
		}
		if err != nil {
			return err
		}
		returnTo = domain.SafeReturnTo(row.ReturnTo)
		return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
			TenantID: t.ID, StateHash: row.StateHash,
		})
	})
	if err != nil {
		return nil, err
	}
	if completeErr != nil {
		return nil, completeErr
	}
	return &OIDCVerificationResult{Tokens: tokens, ReturnTo: returnTo}, nil
}

func (s *SSOService) withSSOMembershipRetry(
	ctx context.Context,
	scope store.Scope,
	fn func(q *sqlc.Queries, useSlowPath bool) error,
) error {
	err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, false)
	})
	if !errors.Is(err, errSSOMembershipSlowPath) {
		return err
	}
	return s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, true)
	})
}

func (s *SSOService) syncMembershipWithQueries(ctx context.Context, q *sqlc.Queries, tenantID string, user sqlc.User, role string, allowCreate, useSlowPath bool) (string, error) {
	if user.Status != "active" || user.IsSuperAdmin || user.Kind != "human" {
		return "", ssoErr("account_disabled", nil)
	}
	if !useSlowPath {
		m, err := q.GetSSOMembershipForUpdate(ctx, sqlc.GetSSOMembershipForUpdateParams{TenantID: tenantID, UserID: user.ID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return "", errSSOMembershipSlowPath
		case err != nil:
			return "", err
		case m.Status != "active" || m.Role != role:
			return "", errSSOMembershipSlowPath
		default:
			return role, nil
		}
	}
	if err := q.LockTenantAdmins(ctx, tenantID); err != nil {
		return "", err
	}
	m, err := q.GetSSOMembershipForUpdate(ctx, sqlc.GetSSOMembershipForUpdateParams{TenantID: tenantID, UserID: user.ID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if !allowCreate {
			return "", ssoErr("membership_disabled", nil)
		}
		_, err = q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tenantID, UserID: user.ID, Role: role})
		return role, err
	case err != nil:
		return "", err
	case m.Status != "active":
		return "", ssoErr("membership_disabled", nil)
	case m.Role == role:
		return role, nil
	}
	admins, err := q.CountActiveTenantAdmins(ctx, tenantID)
	if err != nil {
		return "", err
	}
	if domain.CheckTenantAdminChange(admins, m.Role, m.Status, role, m.Status) != nil {
		s.logger.WarnContext(ctx, "sso role sync skipped to keep the last tenant admin", "tenant_id", tenantID, "user_id", user.ID)
		return m.Role, nil
	}
	if err := q.UpdateMembership(ctx, sqlc.UpdateMembershipParams{TenantID: tenantID, UserID: user.ID, Role: role, Status: m.Status}); err != nil {
		return "", err
	}
	if m.Role == authz.TenantAdmin && role != authz.TenantAdmin {
		err = revokeBreakGlassOnTenantAdminDemotion(ctx, q, tenantID, user.ID, s.clock.Now(), "")
	}
	return role, err
}

func revokeBreakGlassOnTenantAdminDemotion(ctx context.Context, q *sqlc.Queries, tenantID, userID string, now time.Time, actorID string) error {
	projRows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: userID})
	if err != nil {
		return err
	}
	keepAdmins := map[string]bool{}
	for _, pr := range projRows {
		if pr.Role == authz.ProjectAdmin {
			keepAdmins[pr.ProjectID] = true
		}
	}
	_, err = revokeBreakGlassGrantsFor(ctx, q, tenantID, "", userID, domain.GrantKindBreakGlass, keepAdmins, false, now, actorID)
	return err
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
