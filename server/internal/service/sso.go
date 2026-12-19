package service

import (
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
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/oauth2"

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
)

const (
	loginStateTTL    = 10 * time.Minute
	ssoCompletionTTL = 2 * time.Minute
	actionSSO        = "oidcLogin"
	ssoAuditTTL      = 5 * time.Second
)

type SSOService struct {
	store        Store
	audit        *audit.Recorder
	box          *secret.Box
	auth         *AuthService
	limiter      Limiter
	clock        clock.Clock
	publicURL    string
	client       *http.Client
	logger       *slog.Logger
	notifier     *notify.Notifier
	development  bool
	flowV2       bool
	idpEndpoints idp.Endpoints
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
	var out *SSOConfig
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		existing, err := q.GetTenantSSOProvider(ctx, sc.TenantID)
		hasExisting := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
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
			s.logger.InfoContext(ctx, "sso credential check failed", "protocol", prov.Protocol, "error", err)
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

func (s *SSOService) oauthConfig(ctx context.Context, slug string, prov sqlc.TenantSsoProvider) (*oidc.Provider, *oauth2.Config, error) {
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, s.client), prov.Issuer)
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
		_, cfg, err = s.oauthConfig(ctx, slug, prov)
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
			StateHash: auth.HashToken(state), TenantID: t.ID, CodeVerifier: verifier, Nonce: nonce,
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
	res, tenantID, email, attributable, err := s.callback(ctx, slug, code, state, idpError, bindingCookie)
	if err != nil {
		reason := "internal"
		var se *SSOError
		if errors.As(err, &se) {
			reason = se.Reason
		}
		if reason != "verification_required" {
			if attributable && tenantID != "" {
				s.recordSSOFailure(ctx, audit.Entry{
					TenantID: tenantID, ActorType: audit.ActorUser, ActorID: "anonymous",
					Action: actionSSO, ResourceType: "tenant", ResourceID: tenantID,
					Params: map[string]any{"reason": reason, "email": email, "slug": slug},
				})
			} else {
				s.logger.WarnContext(ctx, "sso callback rejected before state verification",
					"slug", slug, "reason", reason)
			}
		}
		if reason == "internal" {
			s.logger.ErrorContext(ctx, "sso callback failed", "slug", slug, "error", err)
		}
		return nil, err
	}
	return res, nil
}

func (s *SSOService) recordSSOFailure(ctx context.Context, entry audit.Entry) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ssoAuditTTL)
	defer cancel()
	entry.Result = audit.ResultFailure
	if err := s.store.WithTx(auditCtx, func(q *sqlc.Queries) error {
		return s.audit.Record(auditCtx, q, entry)
	}); err != nil {
		s.logger.ErrorContext(auditCtx, "audit sso failure", "action", entry.Action, "error", err)
	}
}

func bindingMatches(cookie string, storedHash pgtype.Text) bool {
	if cookie == "" || !storedHash.Valid || storedHash.String == "" {
		return false
	}
	got := auth.HashToken(cookie)
	return subtle.ConstantTimeCompare([]byte(got), []byte(storedHash.String)) == 1
}

func (s *SSOService) callback(ctx context.Context, slug, code, state, idpError, bindingCookie string) (*CallbackResult, string, string, bool, error) {
	if idpError != "" {
		return nil, "", "", false, ssoErr("idp_denied", errors.New(idpError))
	}
	t, prov, err := s.loadEnabled(ctx, slug)
	if err != nil {
		return nil, "", "", false, err
	}
	stateHash := auth.HashToken(state)
	now := s.clock.Now()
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
		if row.TenantID != t.ID || !row.ExpiresAt.Time.After(now) {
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
		return nil, t.ID, "", false, err
	}
	if stateReason != "" {
		return nil, t.ID, "", false, ssoErr(stateReason, nil)
	}
	var who ssoIdentity
	if prov.Protocol == ssoProtocolOIDC {
		who, err = s.oidcIdentity(ctx, slug, prov, st, code)
	} else {
		who, err = s.domesticIdentity(ctx, slug, prov, st, code)
	}
	if err != nil {
		return nil, t.ID, who.email, true, err
	}
	email, name := who.email, who.name
	var mappings []domain.RoleMapping
	if err := json.Unmarshal(prov.RoleMappings, &mappings); err != nil {
		return nil, t.ID, email, true, err
	}
	role, err := domain.MapRole(who.groups, mappings, prov.DefaultRole.String)
	if err != nil {
		return nil, t.ID, email, true, ssoErr("no_role", err)
	}
	if st.FlowVersion == 2 {
		res, tid, em, cerr := s.callbackV2(ctx, t, prov, st, who, slug)
		return res, tid, em, true, cerr
	}
	user, err := s.identityUser(ctx, t.ID, prov.Issuer, who.subject)
	if errors.Is(err, pgx.ErrNoRows) {
		tokens, joinErr := s.autoJoinDomain(ctx, t, prov.Issuer, who.subject, email, name, role)
		if joinErr != nil {
			return nil, t.ID, email, true, joinErr
		}
		if tokens != nil {
			return &CallbackResult{Tokens: tokens, ReturnTo: st.ReturnTo, FlowVersion: 1}, t.ID, email, true, nil
		}
		err = s.requestEmailVerification(ctx, t, prov.Issuer, who.subject, email, name, who.groups, st.ReturnTo, 1, "", "")
		if err == nil {
			err = ssoErr("verification_required", nil)
		}
		return nil, t.ID, email, true, err
	}
	if err == nil {
		err = s.syncMembership(ctx, t, user, role)
	}
	if err != nil {
		return nil, t.ID, email, true, err
	}
	tokens, err := s.auth.StartSession(ctx, user, "sso", actionSSO, map[string]any{"tenant_id": t.ID, "role": role})
	if err != nil {
		return nil, t.ID, email, true, err
	}
	return &CallbackResult{Tokens: tokens, ReturnTo: st.ReturnTo, FlowVersion: 1}, t.ID, email, true, nil
}

func (s *SSOService) callbackV2(
	ctx context.Context,
	t sqlc.Tenant,
	prov sqlc.TenantSsoProvider,
	st sqlc.OidcLoginState,
	who ssoIdentity,
	slug string,
) (*CallbackResult, string, string, error) {
	groupsJSON, err := json.Marshal(who.groups)
	if err != nil {
		return nil, t.ID, who.email, err
	}
	completionCode := slug + "." + randomToken()
	completionHash := auth.HashToken(completionCode)
	completionExpires := s.clock.Now().Add(ssoCompletionTTL)

	user, err := s.identityUser(ctx, t.ID, prov.Issuer, who.subject)
	if err == nil {
		if user.Status != "active" || user.IsSuperAdmin {
			_ = s.deleteLoginState(ctx, t.ID, st.StateHash)
			return nil, t.ID, who.email, ssoErr("account_disabled", nil)
		}
		if err := s.transitionCompletion(ctx, sqlc.TransitionOIDCLoginStateToCompletionParams{
			TenantID: t.ID, StateHash: st.StateHash, CompletionCodeHash: pgtype.Text{String: completionHash, Valid: true},
			CompletionUserID: pgtype.Text{String: user.ID, Valid: true}, CompletionKind: pgtype.Text{String: "bound", Valid: true},
			CompletionIssuer: pgtype.Text{String: prov.Issuer, Valid: true}, CompletionSubject: pgtype.Text{String: who.subject, Valid: true},
			CompletionEmail: pgtype.Text{String: who.email, Valid: true}, CompletionName: pgtype.Text{String: who.name, Valid: true},
			CompletionGroups: groupsJSON, ExpiresAt: ts(completionExpires),
		}); err != nil {
			return nil, t.ID, who.email, err
		}
		return &CallbackResult{
			FlowVersion: 2, CompletionCode: completionCode, InitiatorNonce: st.InitiatorNonce.String,
		}, t.ID, who.email, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, t.ID, who.email, err
	}
	if who.subject == "" || len(who.subject) > 512 {
		_ = s.deleteLoginState(ctx, t.ID, st.StateHash)
		return nil, t.ID, who.email, ssoErr("invalid_id_token", nil)
	}
	autoJoinDomain, canAutoJoin, err := s.checkAutoJoinCandidate(ctx, t.ID, who.email)
	if err != nil {
		return nil, t.ID, who.email, err
	}
	if canAutoJoin {
		if err := s.transitionCompletion(ctx, sqlc.TransitionOIDCLoginStateToCompletionParams{
			TenantID: t.ID, StateHash: st.StateHash, CompletionCodeHash: pgtype.Text{String: completionHash, Valid: true},
			CompletionKind:   pgtype.Text{String: "auto_join", Valid: true},
			CompletionIssuer: pgtype.Text{String: prov.Issuer, Valid: true}, CompletionSubject: pgtype.Text{String: who.subject, Valid: true},
			CompletionEmail: pgtype.Text{String: who.email, Valid: true}, CompletionName: pgtype.Text{String: who.name, Valid: true},
			CompletionDomain: pgtype.Text{String: autoJoinDomain, Valid: true},
			CompletionGroups: groupsJSON, ExpiresAt: ts(completionExpires),
		}); err != nil {
			return nil, t.ID, who.email, err
		}
		return &CallbackResult{
			FlowVersion: 2, CompletionCode: completionCode, InitiatorNonce: st.InitiatorNonce.String,
		}, t.ID, who.email, nil
	}
	_ = s.deleteLoginState(ctx, t.ID, st.StateHash)
	err = s.requestEmailVerification(
		ctx, t, prov.Issuer, who.subject, who.email, who.name, who.groups, st.ReturnTo,
		2, st.BrowserBindingHash.String, st.InitiatorNonce.String,
	)
	if err == nil {
		err = ssoErr("verification_required", nil)
	}
	return nil, t.ID, who.email, err
}

func (s *SSOService) deleteLoginState(ctx context.Context, tenantID, stateHash string) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
			TenantID: tenantID, StateHash: stateHash,
		})
	})
}

func (s *SSOService) transitionCompletion(ctx context.Context, arg sqlc.TransitionOIDCLoginStateToCompletionParams) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: arg.TenantID}, func(q *sqlc.Queries) error {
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
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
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
	var auditTenantID string
	defer func() {
		if retErr == nil || auditTenantID == "" {
			return
		}
		s.recordSSOFailure(ctx, audit.Entry{
			TenantID: auditTenantID, ActorType: audit.ActorUser, ActorID: "anonymous",
			Action: actionSSO, ResourceType: "tenant", ResourceID: auditTenantID,
			Params: map[string]any{"stage": "complete", "code": errs.From(retErr).Code},
		})
	}()
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow("sso:complete:" + clientinfo.From(ctx).IP); !ok {
			return nil, rateLimited(retry)
		}
	}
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
	if t.Status != domain.TenantActive {
		return nil, invalidSSOCompletion()
	}

	now := s.clock.Now()
	codeHash := auth.HashToken(code)
	var (
		tokens      *Tokens
		returnTo    string
		completeErr error
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries) error {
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
		auditTenantID = t.ID
		if !row.ExpiresAt.Time.After(now) {
			completeErr = invalidSSOCompletion()
			return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
				TenantID: t.ID, StateHash: row.StateHash,
			})
		}
		if !bindingMatches(bindingCookie, row.BrowserBindingHash) {
			completeErr = invalidSSOCompletion()
			return nil
		}
		prov, err := q.GetTenantSSOProvider(ctx, t.ID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!prov.Enabled || prov.Issuer != row.CompletionIssuer.String)) {
			completeErr = invalidSSOCompletion()
			return nil
		}
		if err != nil {
			return err
		}
		var (
			groups   []string
			mappings []domain.RoleMapping
		)
		if err := json.Unmarshal(row.CompletionGroups, &groups); err != nil {
			return err
		}
		if err := json.Unmarshal(prov.RoleMappings, &mappings); err != nil {
			return err
		}
		role, err := domain.MapRole(groups, mappings, prov.DefaultRole.String)
		if err != nil {
			completeErr = invalidSSOCompletion()
			return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
				TenantID: t.ID, StateHash: row.StateHash,
			})
		}
		switch row.CompletionKind.String {
		case "bound":
			if !row.CompletionUserID.Valid || row.CompletionUserID.String == "" {
				completeErr = invalidSSOCompletion()
				return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
					TenantID: t.ID, StateHash: row.StateHash,
				})
			}
			userID := row.CompletionUserID.String
			if err := q.LockTenantAdmins(ctx, t.ID); err != nil {
				return err
			}
			m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: t.ID, UserID: userID})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && m.Status != "active") {
				completeErr = invalidSSOCompletion()
				return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
					TenantID: t.ID, StateHash: row.StateHash,
				})
			}
			if err != nil {
				return err
			}
			identity, err := q.GetOIDCIdentity(ctx, sqlc.GetOIDCIdentityParams{
				TenantID: t.ID, Issuer: row.CompletionIssuer.String, Subject: row.CompletionSubject.String,
			})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && identity.UserID != userID) {
				completeErr = invalidSSOCompletion()
				return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
					TenantID: t.ID, StateHash: row.StateHash,
				})
			}
			if err != nil {
				return err
			}
			user, err := q.GetUser(ctx, userID)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && (user.Status != "active" || user.IsSuperAdmin)) {
				completeErr = invalidSSOCompletion()
				return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
					TenantID: t.ID, StateHash: row.StateHash,
				})
			}
			if err != nil {
				return err
			}
			if m.Role != role {
				admins, err := q.CountActiveTenantAdmins(ctx, t.ID)
				if err != nil {
					return err
				}
				if domain.CheckTenantAdminChange(admins, m.Role, m.Status, role, m.Status) != nil {
					s.logger.WarnContext(ctx, "sso completion role sync skipped to keep the last tenant admin", "tenant_id", t.ID, "user_id", user.ID)
				} else {
					if err := q.UpdateMembership(ctx, sqlc.UpdateMembershipParams{
						TenantID: t.ID, UserID: user.ID, Role: role, Status: m.Status,
					}); err != nil {
						return err
					}
					if m.Role == authz.TenantAdmin && role != authz.TenantAdmin {
						if err := revokeBreakGlassOnTenantAdminDemotion(ctx, q, t.ID, user.ID, s.clock.Now(), ""); err != nil {
							return err
						}
					}
				}
			}
			tokens, err = s.auth.startSessionWithQueries(ctx, q, user, "sso", actionSSO, t.ID, map[string]any{
				"tenant_id": t.ID, "role": role,
			})
			if err != nil {
				return err
			}
		case "auto_join":
			if err := q.LockOIDCSubject(ctx, sqlc.LockOIDCSubjectParams{
				TenantID: t.ID, Issuer: row.CompletionIssuer.String, Subject: row.CompletionSubject.String,
			}); err != nil {
				return err
			}
			if err := q.LockOIDCEmail(ctx, row.CompletionEmail.String); err != nil {
				return err
			}
			if _, err := q.GetOIDCIdentity(ctx, sqlc.GetOIDCIdentityParams{
				TenantID: t.ID, Issuer: row.CompletionIssuer.String, Subject: row.CompletionSubject.String,
			}); err == nil {
				completeErr = invalidSSOCompletion()
				return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
					TenantID: t.ID, StateHash: row.StateHash,
				})
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			dom := row.CompletionDomain.String
			if dom == "" {
				dom = emailDomain(row.CompletionEmail.String)
			}
			d, err := q.GetAutoJoinTenantDomain(ctx, sqlc.GetAutoJoinTenantDomainParams{TenantID: t.ID, Domain: dom})
			if errors.Is(err, pgx.ErrNoRows) {
				completeErr = invalidSSOCompletion()
				return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
					TenantID: t.ID, StateHash: row.StateHash,
				})
			}
			if err != nil {
				return err
			}
			user, err := s.bindOIDCEmailWithQueries(
				ctx, q, t.ID, row.CompletionIssuer.String, row.CompletionSubject.String,
				row.CompletionEmail.String, row.CompletionName.String, false,
			)
			if errors.Is(err, errExistingOIDCEmail) {
				completeErr = invalidSSOCompletion()
				return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
					TenantID: t.ID, StateHash: row.StateHash,
				})
			}
			if err != nil {
				return err
			}
			if err := s.syncMembershipWithQueries(ctx, q, t, user, role); err != nil {
				var ssoFailure *SSOError
				if errors.As(err, &ssoFailure) &&
					(ssoFailure.Reason == "account_disabled" || ssoFailure.Reason == "membership_disabled") {
					completeErr = invalidSSOCompletion()
					return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
						TenantID: t.ID, StateHash: row.StateHash,
					})
				}
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: t.ID, ActorType: audit.ActorUser, ActorID: user.ID,
				Action: "autoJoinTenantDomain", ResourceType: "tenant_domain", ResourceID: d.ID,
			}); err != nil {
				return err
			}
			tokens, err = s.auth.startSessionWithQueries(ctx, q, user, "sso", actionSSO, t.ID, map[string]any{
				"tenant_id": t.ID, "role": role,
			})
			if err != nil {
				return err
			}
		default:
			completeErr = invalidSSOCompletion()
			return q.DeleteOIDCLoginStateByHash(ctx, sqlc.DeleteOIDCLoginStateByHashParams{
				TenantID: t.ID, StateHash: row.StateHash,
			})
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

func (s *SSOService) syncMembership(ctx context.Context, t sqlc.Tenant, user sqlc.User, role string) error {
	if user.Status != "active" || user.IsSuperAdmin {
		return ssoErr("account_disabled", nil)
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries) error {
		return s.syncMembershipWithQueries(ctx, q, t, user, role)
	})
}

func (s *SSOService) syncMembershipWithQueries(
	ctx context.Context,
	q *sqlc.Queries,
	t sqlc.Tenant,
	user sqlc.User,
	role string,
) error {
	if user.Status != "active" || user.IsSuperAdmin {
		return ssoErr("account_disabled", nil)
	}
	if err := q.LockTenantAdmins(ctx, t.ID); err != nil {
		return err
	}
	m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: t.ID, UserID: user.ID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		_, err = q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: t.ID, UserID: user.ID, Role: role})
		return err
	case err != nil:
		return err
	case m.Status != "active":
		return ssoErr("membership_disabled", nil)
	case m.Role == role:
		return nil
	}
	admins, err := q.CountActiveTenantAdmins(ctx, t.ID)
	if err != nil {
		return err
	}
	if domain.CheckTenantAdminChange(admins, m.Role, m.Status, role, m.Status) != nil {
		s.logger.WarnContext(ctx, "sso role sync skipped to keep the last tenant admin", "tenant_id", t.ID, "user_id", user.ID)
		return nil
	}
	if err := q.UpdateMembership(ctx, sqlc.UpdateMembershipParams{TenantID: t.ID, UserID: user.ID, Role: role, Status: m.Status}); err != nil {
		return err
	}
	if m.Role == authz.TenantAdmin && role != authz.TenantAdmin {
		return revokeBreakGlassOnTenantAdminDemotion(ctx, q, t.ID, user.ID, s.clock.Now(), "")
	}
	return nil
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
