package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	egresspolicy "github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	mcpOAuthStateTTL     = 10 * time.Minute
	mcpOAuthHTTPTimeout  = 10 * time.Second
	mcpOAuthMaxBodyBytes = 256 << 10
	mcpOAuthRefreshSkew  = 60 * time.Second
)

type MCPOAuthDiscoveryResult struct {
	IssuerURL             string
	AuthorizationEndpoint string
	TokenEndpoint         string
	RegistrationEndpoint  string
	ScopesSupported       []string
}

type MCPOAuthAuthorizeResult struct {
	AuthorizationURL string
	ExpiresAt        time.Time
	BrowserNonce     string
}

// mcpOAuthStateEnvelope is AEAD-sealed in mcp_oauth_states.code_verifier_enc so the
// browser binding cookie hash and OAuth config fingerprint are tamper-proof.
type mcpOAuthStateEnvelope struct {
	CodeVerifier      string `json:"v"`
	BrowserNonceHash  string `json:"b"`
	ConfigFingerprint string `json:"f"`
	InitiatorUserID   string `json:"u,omitempty"`
}

// mcpOAuthAccessEnvelope is AEAD-sealed in mcp_oauth_tokens.access_token_enc to bind
// each token row cryptographically to the MCP server origin & OAuth client configuration.
type mcpOAuthAccessEnvelope struct {
	AccessToken       string `json:"t"`
	ConfigFingerprint string `json:"f"`
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func sealMCPOAuthAccessToken(box interface {
	Seal([]byte, string) ([]byte, error)
}, tenantID, mcpID, userID, accessToken, fingerprint string,
) ([]byte, error) {
	raw, err := json.Marshal(mcpOAuthAccessEnvelope{ //nolint:gosec // G117: marshaled solely for immediate AEAD envelope encryption via secret.Box and zeroed afterwards
		AccessToken:       accessToken,
		ConfigFingerprint: fingerprint,
	})
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	return box.Seal(raw, mcpOAuthTokenPurpose(tenantID, mcpID, userID, "access"))
}

func openMCPOAuthAccessToken(box interface {
	Open([]byte, string) ([]byte, error)
}, tenantID, mcpID, userID string, cipher []byte, expectedFingerprint string,
) (string, error) {
	plain, err := box.Open(cipher, mcpOAuthTokenPurpose(tenantID, mcpID, userID, "access"))
	if err != nil {
		return "", err
	}
	defer clear(plain)
	var env mcpOAuthAccessEnvelope
	if len(plain) > 0 && plain[0] == '{' && json.Unmarshal(plain, &env) == nil && env.AccessToken != "" {
		if expectedFingerprint != "" && env.ConfigFingerprint != "" && env.ConfigFingerprint != expectedFingerprint {
			return "", errors.New("mcp oauth token config fingerprint mismatch")
		}
		return env.AccessToken, nil
	}
	// Legacy un-enveloped token (only if created prior to fingerprint binding).
	return string(plain), nil
}

// PruneExpiredMCPOAuthStates removes expired one-time PKCE state rows.
func PruneExpiredMCPOAuthStates(ctx context.Context, s Store) error {
	return s.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.PruneExpiredMCPOAuthStates(ctx)
	})
}

type MCPOAuthTokenStatusView struct {
	Connected       bool
	TokenScope      string
	Scope           string
	HasRefreshToken bool
	ExpiresAt       *time.Time
	UpdatedAt       *time.Time
}

func mcpOAuthStatePurpose(tenantID, mcpID string) string {
	return fmt.Sprintf("mcp_oauth_state:%s:%s", tenantID, mcpID)
}

func mcpOAuthTokenPurpose(tenantID, mcpID, userID, kind string) string {
	return fmt.Sprintf("mcp_oauth_token:%s:%s:%s:%s", tenantID, mcpID, userID, kind)
}

var sharedMCPOAuthHTTPClient = sync.OnceValue(func() *http.Client {
	return &http.Client{
		Transport: egress.GuardPublicTransport(nil, nil),
		Timeout:   mcpOAuthHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
})

func defaultMCPOAuthHTTPClient() *http.Client {
	return sharedMCPOAuthHTTPClient()
}

func (s *CapabilityService) oauthClient() *http.Client {
	if s.oauthHTTPClient != nil {
		return s.oauthHTTPClient
	}
	return defaultMCPOAuthHTTPClient()
}

func (s *CredentialService) oauthClient() *http.Client {
	if s.oauthHTTPClient != nil {
		return s.oauthHTTPClient
	}
	return defaultMCPOAuthHTTPClient()
}

func randomURLSafe(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func validPublicHTTPS(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return false
	}
	return !egresspolicy.IsPrivateHost(u.Hostname()) && egresspolicy.CheckURL(u) == nil
}

func fetchOAuthJSON(ctx context.Context, client *http.Client, targetURL string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req) //nolint:gosec // Outbound transport uses egress.GuardPublicTransport with no redirects
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, mcpOAuthMaxBodyBytes))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("status %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return resp.StatusCode, err
	}
	return resp.StatusCode, nil
}

// DiscoverMCPOAuth runs RFC 9728 Protected Resource Metadata + RFC 8414 Authorization Server Metadata discovery.
func (s *CapabilityService) DiscoverMCPOAuth(ctx context.Context, mcpID string) (MCPOAuthDiscoveryResult, error) {
	var (
		tenantID  string
		projectID string
		access    capAccess
		remoteURL string
	)
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := loadMcp(ctx, q, a, mcpID, true)
		if err != nil {
			return err
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return fmt.Errorf("decode mcp %s: %w", r.ID, err)
		}
		if r.Kind != "remote" || cfg.Remote == nil || !cfg.Remote.IsGatewayProxied() {
			return invalidArgument("delivery_mode", errors.New("OAuth discovery requires a gateway-proxied remote MCP server"))
		}
		tenantID = a.tenantID
		projectID = r.ProjectID
		access = a
		remoteURL = cfg.Remote.URL
		return nil
	}); err != nil {
		return MCPOAuthDiscoveryResult{}, fmt.Errorf("discover mcp oauth: %w", err)
	}

	if err := s.allowMCPTest(ctx, tenantID); err != nil {
		return MCPOAuthDiscoveryResult{}, err
	}

	u, err := url.Parse(remoteURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return MCPOAuthDiscoveryResult{}, invalidArgument("remote.url", errors.New("must be a valid https URL"))
	}
	origin := u.Scheme + "://" + u.Host
	client := s.oauthClient()

	// RFC 9728 §3: insert /.well-known/oauth-protected-resource between origin and resource path first, then fall back to root.
	prmURLs := wellKnownCandidates(u, "oauth-protected-resource")
	issuer := origin
	var protectedScopes []string
	var prm struct {
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	for _, prmURL := range prmURLs {
		if _, err := fetchOAuthJSON(ctx, client, prmURL, &prm); err == nil {
			for i, as := range prm.AuthorizationServers {
				if i >= 4 {
					break
				}
				if validPublicHTTPS(as) {
					issuer = strings.TrimRight(as, "/")
					break
				}
			}
			protectedScopes = prm.ScopesSupported
			break
		}
	}

	// If Protected Resource Metadata delegates to a cross-origin authorization server,
	// enforce the caller's gateway MCP egress policy before probing the third-party issuer.
	if !sameRemoteOrigin(origin, issuer) {
		if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			return checkGatewayMCPEgress(ctx, q, access, projectID, issuer)
		}); err != nil {
			return MCPOAuthDiscoveryResult{}, fmt.Errorf("discover mcp oauth: %w", err)
		}
	}

	var asm struct {
		Issuer                string   `json:"issuer"`
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		TokenEndpoint         string   `json:"token_endpoint"`
		RegistrationEndpoint  string   `json:"registration_endpoint"`
		ScopesSupported       []string `json:"scopes_supported"`
	}
	issuerURL, _ := url.Parse(issuer)
	asmCandidates := append(wellKnownCandidates(issuerURL, "oauth-authorization-server"), wellKnownCandidates(issuerURL, "openid-configuration")...)
	discovered := false
	for _, cand := range asmCandidates {
		if _, err := fetchOAuthJSON(ctx, client, cand, &asm); err == nil {
			discovered = true
			break
		}
	}
	if !discovered {
		return MCPOAuthDiscoveryResult{}, errs.New(errs.CodeUnavailable, "could not discover OAuth metadata from MCP server")
	}

	// RFC 8414 §3.3 mix-up defense: returned issuer must match the queried issuer.
	if asm.Issuer != "" && strings.TrimRight(asm.Issuer, "/") != strings.TrimRight(issuer, "/") {
		return MCPOAuthDiscoveryResult{}, errs.New(errs.CodeUnavailable, "discovered OAuth metadata issuer did not match authorization server")
	}
	if asm.AuthorizationEndpoint == "" || asm.TokenEndpoint == "" || !validPublicHTTPS(asm.AuthorizationEndpoint) || !validPublicHTTPS(asm.TokenEndpoint) {
		return MCPOAuthDiscoveryResult{}, errs.New(errs.CodeUnavailable, "discovered OAuth metadata did not provide valid HTTPS authorization and token endpoints")
	}
	res := MCPOAuthDiscoveryResult{
		IssuerURL:             issuer,
		AuthorizationEndpoint: asm.AuthorizationEndpoint,
		TokenEndpoint:         asm.TokenEndpoint,
		ScopesSupported:       asm.ScopesSupported,
	}
	if validPublicHTTPS(asm.Issuer) {
		res.IssuerURL = asm.Issuer
	}
	if validPublicHTTPS(asm.RegistrationEndpoint) {
		res.RegistrationEndpoint = asm.RegistrationEndpoint
	}
	if len(res.ScopesSupported) == 0 && len(protectedScopes) > 0 {
		res.ScopesSupported = protectedScopes
	}
	if res.ScopesSupported == nil {
		res.ScopesSupported = []string{}
	}
	if s.audit != nil {
		if err := s.withAccess(ctx, func(q *sqlc.Queries, _ capAccess) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "discoverMcpServerOAuth",
				ResourceType: "mcp_server",
				ResourceID:   mcpID,
				Params:       map[string]any{"issuer_url": res.IssuerURL},
			})
		}); err != nil {
			return MCPOAuthDiscoveryResult{}, err
		}
	}
	return res, nil
}

// wellKnownCandidates constructs RFC 8414 / RFC 9728 path-aware well-known metadata URLs.
func wellKnownCandidates(u *url.URL, suffix string) []string {
	if u == nil || u.Scheme == "" || u.Host == "" {
		return nil
	}
	origin := u.Scheme + "://" + u.Host
	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath != "" {
		return []string{
			origin + "/.well-known/" + suffix + cleanPath,
			origin + "/.well-known/" + suffix,
		}
	}
	return []string{origin + "/.well-known/" + suffix}
}

// AuthorizeMCPOAuth creates a PKCE + state record bound to a browser nonce cookie and returns the authorization URL.
func (s *CapabilityService) AuthorizeMCPOAuth(ctx context.Context, mcpID, callbackURL string) (MCPOAuthAuthorizeResult, error) {
	cb, cbErr := url.Parse(strings.TrimSpace(callbackURL))
	if cbErr != nil || (cb.Scheme != "https" && cb.Scheme != "http") || cb.Host == "" {
		return MCPOAuthAuthorizeResult{}, errs.New(errs.CodeUnavailable, "public URL is not configured for OAuth callback")
	}
	var (
		out      MCPOAuthAuthorizeResult
		tenantID string
	)
	if err := s.withAccess(ctx, func(_ *sqlc.Queries, a capAccess) error {
		tenantID = a.tenantID
		return nil
	}); err != nil {
		return MCPOAuthAuthorizeResult{}, fmt.Errorf("authorize mcp oauth: %w", err)
	}
	if err := s.allowMCPTest(ctx, tenantID); err != nil {
		return MCPOAuthAuthorizeResult{}, err
	}
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := loadMcp(ctx, q, a, mcpID, false)
		if err != nil {
			return err
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return fmt.Errorf("decode mcp %s: %w", r.ID, err)
		}
		if r.Kind != "remote" || cfg.Remote == nil || !cfg.Remote.IsGatewayProxied() || cfg.Remote.OAuth == nil {
			return invalidArgument("remote.oauth", errors.New("OAuth is not configured on this gateway-proxied MCP server"))
		}
		oa := cfg.Remote.OAuth
		tokenScope := oa.EffectiveTokenScope()
		tokenUserID := ""
		if tokenScope == domain.MCPOAuthTokenScopeShared {
			if err := a.canManage(r.Scope, r.ProjectID); err != nil {
				return err
			}
		} else {
			if strings.TrimSpace(a.p.UserID) == "" {
				return errs.New(errs.CodeUnauthenticated, "per_user OAuth requires an authenticated user identity")
			}
			tokenUserID = a.p.UserID
		}

		state, err := randomURLSafe(32)
		if err != nil {
			return err
		}
		verifier, err := randomURLSafe(32)
		if err != nil {
			return err
		}
		browserNonce, err := randomURLSafe(32)
		if err != nil {
			return err
		}
		envRaw, err := json.Marshal(mcpOAuthStateEnvelope{
			CodeVerifier:      verifier,
			BrowserNonceHash:  sha256HexString(browserNonce),
			ConfigFingerprint: domain.MCPOAuthConfigFingerprint(cfg.Remote.URL, oa),
			InitiatorUserID:   a.p.UserID,
		})
		if err != nil {
			return err
		}
		verifierEnc, err := s.box.Seal(envRaw, mcpOAuthStatePurpose(a.tenantID, r.ID))
		clear(envRaw)
		if err != nil {
			return fmt.Errorf("seal pkce verifier: %w", err)
		}
		expiresAt := time.Now().UTC().Add(mcpOAuthStateTTL)
		if err := q.CreateMCPOAuthState(ctx, sqlc.CreateMCPOAuthStateParams{
			State:           state,
			TenantID:        a.tenantID,
			McpServerID:     r.ID,
			UserID:          tokenUserID,
			TokenScope:      tokenScope,
			CodeVerifierEnc: verifierEnc,
			RedirectUri:     callbackURL,
			ExpiresAt:       ts(expiresAt),
		}); err != nil {
			return err
		}

		authURL, err := url.Parse(oa.AuthorizationURL)
		if err != nil {
			return invalidArgument("remote.oauth.authorization_url", errors.New("invalid authorization URL"))
		}
		qvals := authURL.Query()
		qvals.Set("response_type", "code")
		qvals.Set("client_id", oa.ClientID)
		qvals.Set("redirect_uri", callbackURL)
		qvals.Set("state", state)
		qvals.Set("code_challenge", pkceS256Challenge(verifier))
		qvals.Set("code_challenge_method", "S256")
		if len(oa.Scopes) > 0 {
			qvals.Set("scope", strings.Join(oa.Scopes, " "))
		}
		authURL.RawQuery = qvals.Encode()

		out = MCPOAuthAuthorizeResult{
			AuthorizationURL: authURL.String(),
			ExpiresAt:        expiresAt,
			BrowserNonce:     browserNonce,
		}
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "authorizeMcpServerOAuth",
			ResourceType: "mcp_server",
			ResourceID:   r.ID,
			Params:       map[string]any{"token_scope": tokenScope},
		})
	})
	if err != nil {
		return MCPOAuthAuthorizeResult{}, fmt.Errorf("authorize mcp oauth: %w", err)
	}
	return out, nil
}

type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

type oauthTokenError struct {
	StatusCode int
	ErrorCode  string
}

func (e *oauthTokenError) Error() string {
	if e.ErrorCode != "" {
		return fmt.Sprintf("token endpoint error %s (status %d)", e.ErrorCode, e.StatusCode)
	}
	return fmt.Sprintf("token endpoint returned status %d", e.StatusCode)
}

func (e *oauthTokenError) IsInvalidGrant() bool {
	return e != nil && strings.EqualFold(strings.TrimSpace(e.ErrorCode), "invalid_grant")
}

func exchangeOAuthToken(ctx context.Context, client *http.Client, tokenURL string, form url.Values) (oauthTokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthTokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req) //nolint:gosec // Outbound transport uses egress.GuardPublicTransport with no redirects
	if err != nil {
		return oauthTokenResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, mcpOAuthMaxBodyBytes))
	if err != nil {
		return oauthTokenResponse{}, err
	}
	defer clear(body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &errBody)
		return oauthTokenResponse{}, &oauthTokenError{
			StatusCode: resp.StatusCode,
			ErrorCode:  strings.TrimSpace(errBody.Error),
		}
	}
	var out oauthTokenResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return oauthTokenResponse{}, fmt.Errorf("decode token response: %w", err)
	}
	if strings.TrimSpace(out.AccessToken) == "" {
		return oauthTokenResponse{}, errors.New("token response missing access_token")
	}
	if strings.TrimSpace(out.TokenType) == "" {
		out.TokenType = "Bearer"
	}
	return out, nil
}

// MCPOAuthCallbackRedirect identifies the Admin Web route to redirect to after an OAuth callback.
type MCPOAuthCallbackRedirect struct {
	TenantSlug string
	ProjectID  string
}

// CompleteMCPOAuthCallback validates the single-use PKCE state AND browser-bound cookie nonce,
// checks active tenant/membership & unchanged OAuth config, exchanges the authorization code,
// and persists envelope-encrypted access/refresh tokens in mcp_oauth_tokens.
func (s *CapabilityService) CompleteMCPOAuthCallback(ctx context.Context, code, state, oauthErr, browserNonce string) (MCPOAuthCallbackRedirect, error) {
	if s.oauthCallbackLimiter != nil {
		if ok, retry := s.oauthCallbackLimiter.Allow("mcp-oauth:callback:ip:" + clientinfo.From(ctx).IP); !ok {
			return MCPOAuthCallbackRedirect{}, rateLimited(retry)
		}
	}
	if strings.TrimSpace(state) == "" {
		return MCPOAuthCallbackRedirect{}, errors.New("missing_state")
	}

	var (
		st                sqlc.McpOauthState
		redir             MCPOAuthCallbackRedirect
		oa                *domain.MCPRemoteOAuth
		codeVerifier      string
		configFingerprint string
		clientSecret      string
		initiatorUserID   string
	)
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		st, err = q.ConsumeMCPOAuthState(ctx, state)
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("invalid_state")
		}
		if err != nil {
			return err
		}
		t, err := q.GetTenant(ctx, st.TenantID)
		if err != nil {
			return errors.New("tenant_not_found")
		}
		redir.TenantSlug = t.Slug
		if t.Status != "active" {
			return errors.New("tenant_inactive")
		}
		r, mcpErr := q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: st.TenantID, ID: st.McpServerID})
		if mcpErr == nil && r.Scope == "project" {
			redir.ProjectID = r.ProjectID
		}
		if strings.TrimSpace(oauthErr) != "" || strings.TrimSpace(code) == "" {
			return errors.New("authorization_denied")
		}
		if st.TokenScope == domain.MCPOAuthTokenScopePerUser {
			if strings.TrimSpace(st.UserID) == "" {
				return errors.New("invalid_user_scope")
			}
			u, uerr := q.GetUser(ctx, st.UserID)
			if uerr != nil || u.Status != "active" {
				return errors.New("member_inactive")
			}
			m, merr := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: st.TenantID, UserID: st.UserID})
			if merr != nil || m.Status != "active" {
				return errors.New("member_inactive")
			}
		}
		if mcpErr != nil {
			return errors.New("mcp_server_not_found")
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil || cfg.Remote == nil || cfg.Remote.OAuth == nil {
			return errors.New("oauth_not_configured")
		}
		oa = cfg.Remote.OAuth
		if oa.EffectiveTokenScope() != st.TokenScope {
			return errors.New("token_scope_changed")
		}
		v, err := s.box.Open(st.CodeVerifierEnc, mcpOAuthStatePurpose(st.TenantID, st.McpServerID))
		if err != nil {
			return errors.New("state_decrypt_failed")
		}
		defer clear(v)
		var env mcpOAuthStateEnvelope
		if json.Unmarshal(v, &env) != nil || env.CodeVerifier == "" || env.BrowserNonceHash == "" {
			return errors.New("invalid_state_envelope")
		}
		gotNonceHash := sha256HexString(strings.TrimSpace(browserNonce))
		if len(gotNonceHash) != len(env.BrowserNonceHash) || subtle.ConstantTimeCompare([]byte(gotNonceHash), []byte(env.BrowserNonceHash)) != 1 {
			return errors.New("browser_session_mismatch")
		}
		curFP := domain.MCPOAuthConfigFingerprint(cfg.Remote.URL, oa)
		if env.ConfigFingerprint != "" && env.ConfigFingerprint != curFP {
			return errors.New("oauth_config_changed")
		}
		initiatorUserID = strings.TrimSpace(env.InitiatorUserID)
		if st.TokenScope == domain.MCPOAuthTokenScopeShared {
			if err := verifySharedMCPOAuthInitiator(ctx, q, st.TenantID, r.Scope, r.ProjectID, initiatorUserID); err != nil {
				return err
			}
		} else if r.Scope == "project" {
			if err := verifyPerUserProjectMCPAccess(ctx, q, st.TenantID, r.ProjectID, st.UserID); err != nil {
				return err
			}
		}
		codeVerifier = env.CodeVerifier
		configFingerprint = curFP
		if oa.ClientSecretID != "" {
			sec, err := referencedSecret(ctx, q, st.TenantID, r.Scope, r.ProjectID, oa.ClientSecretID)
			if err != nil {
				return errors.New("client_secret_unavailable")
			}
			plain, err := openSecretValue(s.box, sec.TenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
			if err != nil {
				return errors.New("client_secret_decrypt_failed")
			}
			clientSecret = string(plain)
			clear(plain)
		}
		return nil
	})
	if err != nil {
		return redir, err
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {st.RedirectUri},
		"client_id":     {oa.ClientID},
		"code_verifier": {codeVerifier},
	}
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	tok, err := exchangeOAuthToken(ctx, s.oauthClient(), oa.TokenURL, form)
	if err != nil {
		return redir, errors.New("token_exchange_failed")
	}

	accessEnc, err := sealMCPOAuthAccessToken(s.box, st.TenantID, st.McpServerID, st.UserID, tok.AccessToken, configFingerprint)
	if err != nil {
		return redir, errors.New("token_seal_failed")
	}
	var refreshEnc []byte
	if tok.RefreshToken != "" {
		refreshEnc, err = s.box.Seal([]byte(tok.RefreshToken), mcpOAuthTokenPurpose(st.TenantID, st.McpServerID, st.UserID, "refresh"))
		if err != nil {
			return redir, errors.New("token_seal_failed")
		}
	}
	var expiresAt pgtype.Timestamptz
	if tok.ExpiresIn > 0 {
		expiresAt = ts(time.Now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second))
	}

	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: st.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		// Interactive re-authorization replaces refresh_token_enc directly (if the user dropped offline_access, do not retain a stale refresh token).
		if _, err := q.ReplaceMCPOAuthToken(ctx, sqlc.ReplaceMCPOAuthTokenParams{
			TenantID:        st.TenantID,
			McpServerID:     st.McpServerID,
			UserID:          st.UserID,
			AccessTokenEnc:  accessEnc,
			RefreshTokenEnc: refreshEnc,
			TokenType:       tok.TokenType,
			Scope:           tok.Scope,
			ExpiresAt:       expiresAt,
		}); err != nil {
			return err
		}
		if s.audit == nil {
			return nil
		}
		actorType, actorID := audit.ActorSystem, "mcp-oauth"
		if st.UserID != "" {
			actorType, actorID = audit.ActorUser, st.UserID
		} else if initiatorUserID != "" {
			actorType, actorID = audit.ActorUser, initiatorUserID
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID:     st.TenantID,
			ActorType:    actorType,
			ActorID:      actorID,
			Action:       "completeMcpOAuthCallback",
			ResourceType: "mcp_server",
			ResourceID:   st.McpServerID,
			Params: map[string]any{
				"token_scope":       st.TokenScope,
				"has_refresh_token": len(refreshEnc) > 0,
			},
		})
	})
	if err != nil {
		return redir, errors.New("token_store_failed")
	}
	return redir, nil
}

// verifySharedMCPOAuthInitiator 在 OAuth 回调落地共享 Token 前复核发起管理员当前仍处于激活状态且仍持有对应范围的 canManage 权限。
func verifySharedMCPOAuthInitiator(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID, userID string) error {
	if strings.TrimSpace(userID) == "" {
		return errors.New("initiator_unauthorized")
	}
	u, err := q.GetUser(ctx, userID)
	if err != nil || u.Status != "active" {
		return errors.New("initiator_unauthorized")
	}
	p := authz.Principal{UserID: u.ID, SuperAdmin: u.IsSuperAdmin}
	if !u.IsSuperAdmin {
		m, merr := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantID, UserID: u.ID})
		if merr != nil || m.Status != "active" {
			return errors.New("initiator_unauthorized")
		}
		p.TenantRole = m.Role
	}
	roles := map[string]string{}
	if scope == "project" {
		rows, rerr := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: u.ID})
		if rerr != nil {
			return errors.New("initiator_unauthorized")
		}
		for _, r := range rows {
			roles[r.ProjectID] = r.Role
		}
	}
	a := capAccess{tenantID: tenantID, p: p, roles: roles}
	if a.canManage(scope, projectID) != nil {
		return errors.New("initiator_unauthorized")
	}
	return nil
}

func verifyPerUserProjectMCPAccess(ctx context.Context, q *sqlc.Queries, tenantID, projectID, userID string) error {
	u, err := q.GetUser(ctx, userID)
	if err != nil || u.Status != "active" {
		return errors.New("member_inactive")
	}
	if u.IsSuperAdmin {
		return nil
	}
	m, merr := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantID, UserID: userID})
	if merr != nil || m.Status != "active" {
		return errors.New("member_inactive")
	}
	if m.Role == authz.TenantAdmin {
		return nil
	}
	if _, perr := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
		TenantID: tenantID, ProjectID: projectID, UserID: userID,
	}); perr != nil {
		return errors.New("member_inactive")
	}
	return nil
}

func (s *CapabilityService) GetMCPOAuthStatus(ctx context.Context, mcpID string) (MCPOAuthTokenStatusView, error) {
	var out MCPOAuthTokenStatusView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := loadMcp(ctx, q, a, mcpID, false)
		if err != nil {
			return err
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return fmt.Errorf("decode mcp %s: %w", r.ID, err)
		}
		if r.Kind != "remote" || cfg.Remote == nil || cfg.Remote.OAuth == nil {
			return invalidArgument("remote.oauth", errors.New("OAuth is not configured on this MCP server"))
		}
		tokenScope := cfg.Remote.OAuth.EffectiveTokenScope()
		tokenUserID := ""
		if tokenScope == domain.MCPOAuthTokenScopePerUser {
			if strings.TrimSpace(a.p.UserID) == "" {
				return errs.New(errs.CodeUnauthenticated, "per_user OAuth requires an authenticated user identity")
			}
			tokenUserID = a.p.UserID
		}
		out.TokenScope = tokenScope
		tok, err := q.GetMCPOAuthToken(ctx, sqlc.GetMCPOAuthTokenParams{
			TenantID:    a.tenantID,
			McpServerID: r.ID,
			UserID:      tokenUserID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out.Connected = true
		out.Scope = tok.Scope
		out.HasRefreshToken = len(tok.RefreshTokenEnc) > 0
		out.ExpiresAt = utcTimePtr(tok.ExpiresAt)
		out.UpdatedAt = utcTimePtr(tok.UpdatedAt)
		return nil
	})
	if err != nil {
		return MCPOAuthTokenStatusView{}, fmt.Errorf("get mcp oauth status: %w", err)
	}
	return out, nil
}

func (s *CapabilityService) RevokeMCPOAuthToken(ctx context.Context, mcpID string) error {
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := loadMcp(ctx, q, a, mcpID, false)
		if err != nil {
			return err
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return fmt.Errorf("decode mcp %s: %w", r.ID, err)
		}
		if r.Kind != "remote" || cfg.Remote == nil || cfg.Remote.OAuth == nil {
			return invalidArgument("remote.oauth", errors.New("OAuth is not configured on this MCP server"))
		}
		tokenScope := cfg.Remote.OAuth.EffectiveTokenScope()
		tokenUserID := ""
		if tokenScope == domain.MCPOAuthTokenScopeShared {
			if err := a.canManage(r.Scope, r.ProjectID); err != nil {
				return err
			}
		} else {
			if strings.TrimSpace(a.p.UserID) == "" {
				return errs.New(errs.CodeUnauthenticated, "per_user OAuth requires an authenticated user identity")
			}
			tokenUserID = a.p.UserID
		}
		if _, err := q.DeleteMCPOAuthToken(ctx, sqlc.DeleteMCPOAuthTokenParams{
			TenantID:    a.tenantID,
			McpServerID: r.ID,
			UserID:      tokenUserID,
		}); err != nil {
			return err
		}
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "revokeMcpServerOAuthToken",
			ResourceType: "mcp_server",
			ResourceID:   r.ID,
			Params:       map[string]any{"token_scope": tokenScope},
		})
	})
	if err != nil {
		return fmt.Errorf("revoke mcp oauth token: %w", err)
	}
	return nil
}
