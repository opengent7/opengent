package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
	loginStateTTL = 10 * time.Minute
	actionSSO     = "oidcLogin"
	ssoAuditTTL   = 5 * time.Second
)

// SSOService 管理租户级 SSO 配置，实现 OIDC 与国内身份提供方的登录和首次账号绑定。
type SSOService struct {
	store       Store
	audit       *audit.Recorder
	box         *secret.Box
	auth        *AuthService
	limiter     Limiter
	clock       clock.Clock
	publicURL   string
	client      *http.Client
	logger      *slog.Logger
	notifier    *notify.Notifier
	development bool
	// idpEndpoints 是国内身份提供方的地址（测试中替换）。
	idpEndpoints idp.Endpoints
}

// NewSSOService 创建 SSOService。publicURL 用于拼接回调地址（Gateway 把 /api/v1 代理到控制面）。
func NewSSOService(s Store, rec *audit.Recorder, box *secret.Box, a *AuthService, limiter Limiter,
	c clock.Clock, publicURL string, logger *slog.Logger, notifier *notify.Notifier, development bool,
) *SSOService {
	return &SSOService{
		store: s, audit: rec, box: box, auth: a, limiter: limiter, clock: c, publicURL: publicURL,
		client: newOIDCClient(development), logger: logger, notifier: notifier, development: development,
		idpEndpoints: idp.DefaultEndpoints(),
	}
}

// SSOConfig 是对外展示的 SSO 配置（不含 Client Secret）。
type SSOConfig struct {
	// Protocol 是 oidc、feishu、dingtalk 或 wecom。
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
	return &SSOConfig{
		Protocol: p.Protocol, OrgID: p.OrgID, AgentID: p.AgentID, Issuer: p.Issuer, ClientID: p.ClientID, ClientSecretLast4: p.ClientSecretLast4, GroupsClaim: p.GroupsClaim,
		RoleMappings: ms, DefaultRole: p.DefaultRole.String, Enabled: p.Enabled,
		CallbackURL: s.callbackURL(slug), LoginURL: s.publicURL + "/api/v1/auth/oidc/" + slug + "/authorize",
	}, nil
}

func (s *SSOService) callbackURL(slug string) string {
	return s.publicURL + "/api/v1/auth/oidc/" + slug + "/callback"
}

// Get 返回当前租户的 SSO 配置（租户管理员）；未配置时返回 NOT_FOUND。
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
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("sso")
		}
		if err != nil {
			return err
		}
		out, err = s.view(prov, sc.Slug)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get sso of %s: %w", sc.TenantID, err)
	}
	return out, nil
}

// SSOConfigInput 是 SSO 配置。ClientSecret 为 nil 表示沿用已保存的值（首次配置时必填）。
type SSOConfigInput struct {
	// Protocol 为空时是 oidc。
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

// Put 保存当前租户的 SSO 配置（租户管理员）。Client Secret 信封加密存储，审计中不出现。
func (s *SSOService) Put(ctx context.Context, in SSOConfigInput) (*SSOConfig, error) {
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

// SSOTestResult 是连接测试的结果。
type SSOTestResult struct {
	OK                    bool
	AuthorizationEndpoint string
	Error                 string
}

// Test 检查 OIDC 发现或国内身份提供方的应用凭据（租户管理员）。连接失败通过结果返回概括说明，不暴露上游响应。
func (s *SSOService) Test(ctx context.Context) (*SSOTestResult, error) {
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
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("sso")
		}
		if err != nil {
			return err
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

// SSOError 是 SSO 登录失败的原因，回调页面据此展示提示（不暴露内部细节）。
type SSOError struct {
	Reason string
	cause  error
}

// Error 返回可记录的失败原因；上游错误可能包含令牌、授权码或响应正文，不能拼入错误文本。
func (e *SSOError) Error() string { return "sso login failed: " + e.Reason }

// Unwrap 保留底层错误供 errors.Is / As 判断，调用方不能直接记录其文本。
func (e *SSOError) Unwrap() error { return e.cause }

func ssoErr(reason string, cause error) error { return &SSOError{Reason: reason, cause: cause} }

// loadEnabled 在平台作用域按 slug 读取启用中的租户 SSO 配置（登录时调用方尚未认证）。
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
	return provider, &oauth2.Config{
		ClientID: prov.ClientID, ClientSecret: string(clientSecret), Endpoint: provider.Endpoint(),
		RedirectURL: s.callbackURL(slug), Scopes: []string{oidc.ScopeOpenID, "email", "profile", prov.GroupsClaim},
	}, nil
}

// Authorize 开始 SSO 登录，返回跳转到身份提供方的地址。state、nonce 与 PKCE verifier 一次性保存 10 分钟。
// userAgent 是浏览器的 User-Agent：在身份提供方的客户端内打开时（企业微信），改用客户端内的网页授权（D-075）。
func (s *SSOService) Authorize(ctx context.Context, slug, returnTo, userAgent string) (string, error) {
	if ok, _ := s.limiter.Allow("sso:ip:" + clientinfo.From(ctx).IP); !ok {
		return "", ssoErr("rate_limited", nil)
	}
	t, prov, err := s.loadEnabled(ctx, slug)
	if err != nil {
		return "", err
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
		return "", err
	}
	state, nonce, verifier := randomToken(), randomToken(), oauth2.GenerateVerifier()
	var target string
	inApp := false
	if domestic != nil {
		target, inApp = domesticAuthURL(domestic, userAgent, state, oauth2.S256ChallengeFromVerifier(verifier))
	} else {
		target = cfg.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	}
	now := s.clock.Now()
	err = s.store.WithScope(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries) error {
		if err := q.DeleteExpiredOIDCLoginStates(ctx, sqlc.DeleteExpiredOIDCLoginStatesParams{TenantID: t.ID, Now: ts(now)}); err != nil {
			return err
		}
		return q.CreateOIDCLoginState(ctx, sqlc.CreateOIDCLoginStateParams{
			StateHash: auth.HashToken(state), TenantID: t.ID, CodeVerifier: verifier, Nonce: nonce,
			ReturnTo: domain.SafeReturnTo(returnTo), ExpiresAt: ts(now.Add(loginStateTTL)), InApp: inApp,
		})
	})
	if err != nil {
		return "", fmt.Errorf("save login state: %w", err)
	}
	return target, nil
}

// CallbackResult 是 SSO 登录成功的结果。
type CallbackResult struct {
	Tokens   *Tokens
	ReturnTo string
}

// Callback 完成 SSO 登录：校验 state、用 PKCE verifier 兑换授权码、校验 ID Token 与 nonce，
// 按组声明映射租户角色，关联或创建用户与成员关系，然后开始登录会话。
func (s *SSOService) Callback(ctx context.Context, slug, code, state, idpError string) (*CallbackResult, error) {
	res, tenantID, email, err := s.callback(ctx, slug, code, state, idpError)
	if err != nil {
		reason := "internal"
		var se *SSOError
		if errors.As(err, &se) {
			reason = se.Reason
		}
		// verification_required is the successful first half of a first-time SSO login.
		// The actual login is audited when the mailbox proof creates the session.
		if reason != "verification_required" {
			s.recordSSOFailure(ctx, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorUser, ActorID: "anonymous",
				Action: actionSSO, ResourceType: "tenant", ResourceID: tenantID,
				Params: map[string]any{"reason": reason, "email": email, "slug": slug},
			})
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

func (s *SSOService) callback(ctx context.Context, slug, code, state, idpError string) (*CallbackResult, string, string, error) {
	if idpError != "" {
		return nil, "", "", ssoErr("idp_denied", errors.New(idpError))
	}
	t, prov, err := s.loadEnabled(ctx, slug)
	if err != nil {
		return nil, "", "", err
	}
	var st sqlc.OidcLoginState
	err = s.store.WithScope(ctx, store.Scope{TenantID: t.ID}, func(q *sqlc.Queries) error {
		var err error
		st, err = q.ConsumeOIDCLoginState(ctx, sqlc.ConsumeOIDCLoginStateParams{TenantID: t.ID, StateHash: auth.HashToken(state)})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (st.TenantID != t.ID || !st.ExpiresAt.Time.After(s.clock.Now()))) {
		return nil, t.ID, "", ssoErr("invalid_state", err)
	}
	if err != nil {
		return nil, t.ID, "", err
	}
	var who ssoIdentity
	if prov.Protocol == ssoProtocolOIDC {
		who, err = s.oidcIdentity(ctx, slug, prov, st, code)
	} else {
		who, err = s.domesticIdentity(ctx, slug, prov, st, code)
	}
	if err != nil {
		return nil, t.ID, who.email, err
	}
	email, name := who.email, who.name
	var mappings []domain.RoleMapping
	if err := json.Unmarshal(prov.RoleMappings, &mappings); err != nil {
		return nil, t.ID, email, err
	}
	role, err := domain.MapRole(who.groups, mappings, prov.DefaultRole.String)
	if err != nil {
		return nil, t.ID, email, ssoErr("no_role", err)
	}
	user, err := s.identityUser(ctx, t.ID, prov.Issuer, who.subject)
	if errors.Is(err, pgx.ErrNoRows) {
		tokens, joinErr := s.autoJoinDomain(ctx, t, prov.Issuer, who.subject, email, name, role)
		if joinErr != nil {
			return nil, t.ID, email, joinErr
		}
		if tokens != nil {
			return &CallbackResult{Tokens: tokens, ReturnTo: st.ReturnTo}, t.ID, email, nil
		}
		err = s.requestEmailVerification(ctx, t, prov.Issuer, who.subject, email, name, who.groups, st.ReturnTo)
		if err == nil {
			err = ssoErr("verification_required", nil)
		}
		return nil, t.ID, email, err
	}
	if err == nil {
		err = s.syncMembership(ctx, t, user, role)
	}
	if err != nil {
		return nil, t.ID, email, err
	}
	tokens, err := s.auth.StartSession(ctx, user, "sso", actionSSO, map[string]any{"tenant_id": t.ID, "role": role})
	if err != nil {
		return nil, t.ID, email, err
	}
	return &CallbackResult{Tokens: tokens, ReturnTo: st.ReturnTo}, t.ID, email, nil
}

// syncMembership 只同步已经绑定且仍有效的身份；租户 IdP 不能提升到平台身份。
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
	// 与后台成员更新使用同一租户级锁；必须在读取成员前加锁，
	// 否则等待锁期间成员可能已被并发更新，后续检查会基于旧角色放行。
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
	return q.UpdateMembership(ctx, sqlc.UpdateMembershipParams{TenantID: t.ID, UserID: user.ID, Role: role, Status: m.Status})
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
