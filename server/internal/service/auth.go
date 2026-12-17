package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type Store interface {
	WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error
	WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error
	WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error
	// 不绑定事务的查询入口；租户查询须用 WithScope 以启用 RLS。
	Queries() *sqlc.Queries
}

type Limiter interface {
	Allow(key string) (bool, time.Duration)
}

// FailureLimiter 用于失败计数型限流与按 (IP, 邮箱) 临时锁定（预检不计数，失败后累加，成功后可按 key 清零）。
type FailureLimiter interface {
	Allow(key string) (bool, time.Duration)
	Blocked(key string) (bool, time.Duration)
	Reset(key string)
}

type AuthConfig struct {
	RefreshTokenTTL     time.Duration
	LockoutThreshold    int
	LockoutDuration     time.Duration
	LoginEmailRateLimit int
	// 此宽限期内重放已轮换的 Refresh Token 视为并发刷新，不吊销会话族。
	RefreshReuseGrace  time.Duration
	NativeRedirectURIs []string
}

type AuthService struct {
	store         Store
	hasher        *auth.Hasher
	signer        *auth.TokenSigner
	limiter       Limiter
	pairFailures  FailureLimiter
	emailFailures FailureLimiter
	audit         *audit.Recorder
	clock         clock.Clock
	cfg           AuthConfig
}

func NewAuthService(s Store, h *auth.Hasher, signer *auth.TokenSigner, limiter Limiter,
	rec *audit.Recorder, c clock.Clock, cfg AuthConfig,
) *AuthService {
	if c == nil {
		c = clock.Real{}
	}
	threshold := cfg.LockoutThreshold
	if threshold <= 0 {
		threshold = 5
	}
	lockDuration := cfg.LockoutDuration
	if lockDuration <= 0 {
		lockDuration = 15 * time.Minute
	}
	emailLimit := cfg.LoginEmailRateLimit
	if emailLimit <= 0 {
		emailLimit = max(threshold*4, 20)
	}
	return &AuthService{
		store:         s,
		hasher:        h,
		signer:        signer,
		limiter:       limiter,
		pairFailures:  ratelimit.NewMemory(threshold, lockDuration, c),
		emailFailures: ratelimit.NewMemory(emailLimit, lockDuration, c),
		audit:         rec,
		clock:         c,
		cfg:           cfg,
	}
}

// SetLoginFailureLimiters 注入共享（如 Redis）的 (IP, 邮箱) 锁定与全局邮箱失败限流器。
func (s *AuthService) SetLoginFailureLimiters(pair, email FailureLimiter) {
	if pair != nil {
		s.pairFailures = pair
	}
	if email != nil {
		s.emailFailures = email
	}
}

type Tokens struct {
	AccessToken        string
	AccessExpiresAt    time.Time
	RefreshToken       string
	RefreshExpiresAt   time.Time
	MustChangePassword bool
}

type LoginInput struct {
	Email    string
	Password string
	Device   string
}

var (
	errInvalidCredentials = errs.New(errs.CodeInvalidCredentials, "invalid email or password")
	errInvalidSession     = errs.New(errs.CodeUnauthenticated, "invalid or expired session")
	errAccountDisabled    = errs.New(errs.CodeAccountDisabled, "account is disabled")
	errSessionChanged     = errs.New(errs.CodeSessionChanged, "browser session has changed")
)

const actionLogin = "login"

// 密码校验在事务外执行，避免 Argon2 计算期间占用连接与行锁。
// 未知邮箱、错误密码与锁定期间均执行 Argon2 等时长路径并返回统一 401 INVALID_CREDENTIALS，防账号枚举与单 IP 锁定 DoS。
func (s *AuthService) Login(ctx context.Context, in LoginInput) (*Tokens, error) {
	ip := clientinfo.From(ctx).IP
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow("login:ip:" + ip); !ok {
			return nil, rateLimited(retry)
		}
	}
	email := domain.NormalizeEmail(in.Email)
	emailHash := auth.HashToken(email)
	pairKey := "login:pair:" + ip + ":" + emailHash
	emailKey := "login:email:" + emailHash
	// 全局邮箱维度失败上限对存在与不存在邮箱一致，防分布式爆破且不暴露账号是否存在。
	if blocked, retry := s.emailFailures.Blocked(emailKey); blocked {
		return nil, rateLimited(retry)
	}
	now := s.clock.Now()
	user, err := s.store.Queries().GetUserByEmail(ctx, email)
	unknownUser := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !unknownUser {
		return nil, fmt.Errorf("load user: %w", err)
	}
	// 先于锁定检查返回 SSO_REQUIRED，保证强制 SSO 域名下已锁定账号与未知邮箱响应一致。
	if unknownUser || !user.IsSuperAdmin {
		route, routeErr := lookupSSORoute(ctx, s.store, email, true)
		if routeErr != nil && !errors.Is(routeErr, pgx.ErrNoRows) {
			return nil, routeErr
		}
		if routeErr == nil && route.RequireSso {
			return nil, s.loginFailed(ctx, user.ID, email, "sso_required",
				errs.New(errs.CodeSSORequired, "tenant SSO is required").WithDetails(map[string]any{"tenant_slug": route.TenantSlug}))
		}
	}
	// (IP, 邮箱) 锁定或既有 DB 锁定期间不校验真实密码（走等时长 VerifyDummy）并统一返回 401 INVALID_CREDENTIALS，
	// 既阻断凭据猜测，也避免暴露锁定状态或由单 IP 耗尽全局邮箱失败额度。
	pairBlocked, _ := s.pairFailures.Blocked(pairKey)
	dbLocked := !unknownUser && domain.LockedFor(timePtr(user.LockedUntil), now) > 0
	if pairBlocked || dbLocked {
		s.hasher.VerifyDummy(in.Password)
		if unknownUser {
			return nil, s.loginFailed(ctx, "", email, "unknown_user", errInvalidCredentials)
		}
		return nil, s.loginFailed(ctx, user.ID, email, "locked", errInvalidCredentials)
	}
	if unknownUser {
		s.hasher.VerifyDummy(in.Password)
		s.recordLoginThrottleFailure(pairKey, emailKey)
		return nil, s.loginFailed(ctx, "", email, "unknown_user", errInvalidCredentials)
	}
	if !user.PasswordHash.Valid {
		s.hasher.VerifyDummy(in.Password)
		s.recordLoginThrottleFailure(pairKey, emailKey)
		return nil, s.loginFailed(ctx, user.ID, email, "no_local_password", errInvalidCredentials)
	}
	ok, err := s.hasher.Verify(in.Password, user.PasswordHash.String)
	if err != nil {
		return nil, fmt.Errorf("verify password for %s: %w", user.ID, err)
	}
	if !ok {
		pairLocked := s.recordLoginThrottleFailure(pairKey, emailKey)
		return nil, s.recordLoginBadPassword(ctx, user.ID, email, pairLocked)
	}
	s.pairFailures.Reset(pairKey)
	if user.Status != "active" {
		return nil, s.loginFailed(ctx, user.ID, email, "disabled", errAccountDisabled)
	}

	return s.StartSession(ctx, user, in.Device, actionLogin, nil)
}

func (s *AuthService) recordLoginThrottleFailure(pairKey, emailKey string) bool {
	s.pairFailures.Allow(pairKey)
	s.emailFailures.Allow(emailKey)
	blocked, _ := s.pairFailures.Blocked(pairKey)
	return blocked
}

func (s *AuthService) recordLoginBadPassword(ctx context.Context, userID, email string, pairLocked bool) error {
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorUser, ActorID: userID,
			Action: actionLogin, ResourceType: "user", ResourceID: userID, Result: audit.ResultFailure,
			Params: map[string]any{"email": email, "reason": "bad_password", "locked": pairLocked},
		})
	})
	if err != nil {
		return fmt.Errorf("record login failure for %s: %w", userID, err)
	}
	return errInvalidCredentials
}

func (s *AuthService) StartSession(ctx context.Context, user sqlc.User, device, action string, params map[string]any) (*Tokens, error) {
	var tokens *Tokens
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		var err error
		tokens, err = s.startSessionWithQueries(ctx, q, user, device, action, "", params)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("start session for %s: %w", user.ID, err)
	}
	return tokens, nil
}

func (s *AuthService) startSessionWithQueries(
	ctx context.Context,
	q *sqlc.Queries,
	user sqlc.User,
	device, action, tenantID string,
	params map[string]any,
) (*Tokens, error) {
	if err := q.RecordLoginSuccess(ctx, sqlc.RecordLoginSuccessParams{ID: user.ID, Now: ts(s.clock.Now())}); err != nil {
		return nil, err
	}
	id := ids.New(ids.Session)
	tokens, err := s.createSession(ctx, q, user, id, id, "", device, s.clock.Now().Add(s.cfg.RefreshTokenTTL))
	if err != nil {
		return nil, err
	}
	p := map[string]any{"session_id": id}
	for k, v := range params {
		p[k] = v
	}
	return tokens, s.audit.Record(ctx, q, audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorUser, ActorID: user.ID,
		Action: action, ResourceType: "user", ResourceID: user.ID, Params: p,
	})
}

func (s *AuthService) changePasswordBlocked(id auth.Identity) (bool, time.Duration) {
	if s.pairFailures != nil {
		key := "change-password-fail:user:" + id.UserID
		if id.SessionID != "" {
			key = "change-password-fail:session:" + id.SessionID
		}
		if blocked, retry := s.pairFailures.Blocked(key); blocked {
			return true, retry
		}
	}
	if s.emailFailures != nil {
		if blocked, retry := s.emailFailures.Blocked("change-password-fail:user:" + id.UserID); blocked {
			return true, retry
		}
	}
	return false, 0
}

func (s *AuthService) resetChangePasswordFailures(id auth.Identity) {
	if s.pairFailures != nil {
		if id.SessionID != "" {
			s.pairFailures.Reset("change-password-fail:session:" + id.SessionID)
		} else {
			s.pairFailures.Reset("change-password-fail:user:" + id.UserID)
		}
	}
	if s.emailFailures != nil {
		s.emailFailures.Reset("change-password-fail:user:" + id.UserID)
	}
}

// AUTH-03: 改密输错旧密码仅触发改密接口独立节流（按当前会话低阈值 + 按用户高上限），
// 不写入全局 users.locked_until，防止被盗会话借改密锁死用户登录或阻断其他正常会话改密。
func (s *AuthService) recordBadCurrentPassword(ctx context.Context, id auth.Identity, email string) error {
	var throttled bool
	if s.pairFailures != nil {
		key := "change-password-fail:user:" + id.UserID
		if id.SessionID != "" {
			key = "change-password-fail:session:" + id.SessionID
		}
		_, _ = s.pairFailures.Allow(key)
	}
	if s.emailFailures != nil {
		_, _ = s.emailFailures.Allow("change-password-fail:user:" + id.UserID)
	}
	throttled, _ = s.changePasswordBlocked(id)
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorUser, ActorID: id.UserID,
			Action: "changeMyPassword", ResourceType: "user", ResourceID: id.UserID, Result: audit.ResultFailure,
			Params: map[string]any{"email": email, "reason": "bad_password", "throttled": throttled},
		})
	})
	if err != nil {
		return fmt.Errorf("record password change failure for %s: %w", id.UserID, err)
	}
	return errs.New(errs.CodeInvalidCurrentPassword, "current password is incorrect")
}

// 审计写入失败时直接返回错误，避免静默丢失登录失败审计。
func (s *AuthService) loginFailed(ctx context.Context, userID, email, reason string, result error) error {
	actorID := userID
	if actorID == "" {
		actorID = "anonymous"
	}
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorUser, ActorID: actorID,
			Action: actionLogin, ResourceType: "user", ResourceID: userID, Result: audit.ResultFailure,
			Params: map[string]any{"email": email, "reason": reason},
		})
	})
	if err != nil {
		return fmt.Errorf("audit login failure: %w", err)
	}
	return result
}

func (s *AuthService) createSession(ctx context.Context, q *sqlc.Queries, user sqlc.User,
	id, familyID, rotatedFrom, device string, refreshExp time.Time,
) (*Tokens, error) {
	refresh, hash, err := auth.NewRefreshToken()
	if err != nil {
		return nil, err
	}
	ci := clientinfo.From(ctx)
	if _, err := q.CreateAuthSession(ctx, sqlc.CreateAuthSessionParams{
		ID: id, FamilyID: familyID, UserID: user.ID, RefreshTokenHash: hash,
		RotatedFrom: pgtype.Text{String: rotatedFrom, Valid: rotatedFrom != ""},
		Device:      device, Ip: ci.IP, UserAgent: ci.UserAgent, ExpiresAt: ts(refreshExp),
	}); err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	access, accessExp, err := s.signer.Issue(user.ID, familyID)
	if err != nil {
		return nil, err
	}
	return &Tokens{
		AccessToken: access, AccessExpiresAt: accessExp,
		RefreshToken: refresh, RefreshExpiresAt: refreshExp,
		MustChangePassword: user.MustChangePassword,
	}, nil
}

func (s *AuthService) Refresh(ctx context.Context, refreshToken, expectedSID string) (*Tokens, error) {
	if refreshToken == "" {
		if err := s.allowAnonymousRefreshFailure(ctx); err != nil {
			return nil, err
		}
		return nil, errInvalidSession
	}
	if !auth.LooksLikeRefreshToken(refreshToken) {
		if err := s.allowAnonymousRefreshFailure(ctx); err != nil {
			return nil, err
		}
		if err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
			return s.recordRefreshFailure(ctx, q, "", "", "malformed")
		}); err != nil {
			return nil, fmt.Errorf("audit rejected refresh: %w", err)
		}
		return nil, errInvalidSession
	}
	now := s.clock.Now()
	var (
		tokens *Tokens
		// 拒绝刷新时须提交吊销与审计，故暂存业务错误、不让事务回滚。
		result error
	)
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		hash := auth.HashRefreshToken(refreshToken)
		familyID, err := q.GetAuthSessionFamilyByTokenHash(ctx, hash)
		if errors.Is(err, pgx.ErrNoRows) {
			if result = s.allowAnonymousRefreshFailure(ctx); result != nil {
				return nil
			}
			result = errInvalidSession
			return s.recordRefreshFailure(ctx, q, "", "", "unknown")
		}
		if err != nil {
			return err
		}
		if err := q.LockAuthSessionFamily(ctx, familyID); err != nil {
			return err
		}
		sess, err := q.GetAuthSessionByTokenHash(ctx, hash)
		if errors.Is(err, pgx.ErrNoRows) {
			if result = s.allowAnonymousRefreshFailure(ctx); result != nil {
				return nil
			}
			result = errInvalidSession
			return s.recordRefreshFailure(ctx, q, "", "", "unknown")
		}
		if err != nil {
			return err
		}
		if sess.RevokedAt.Valid {
			if !domain.RefreshReuseIsTheft(sess.RevokedAt.Time, now, s.cfg.RefreshReuseGrace) {
				if result = s.allowAnonymousRefreshFailure(ctx); result != nil {
					return nil
				}
				result = errInvalidSession
				return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "rotated")
			}
			n, err := q.RevokeAuthSessionFamily(ctx, sqlc.RevokeAuthSessionFamilyParams{
				FamilyID: sess.FamilyID, UserID: sess.UserID, Now: ts(now),
			})
			if err != nil {
				return err
			}
			if n == 0 {
				// 会话族已吊销时按 IP 限流重复重放，防止持旧令牌无限刷写 audit_logs。
				if result = s.allowAnonymousRefreshFailure(ctx); result != nil {
					return nil
				}
				result = errInvalidSession
				return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "revoked")
			}
			result = errInvalidSession
			return s.audit.Record(ctx, q, audit.Entry{
				ActorType: audit.ActorUser, ActorID: sess.UserID,
				Action: "refreshTokenReuse", ResourceType: "session", ResourceID: sess.FamilyID,
				Result: audit.ResultFailure,
			})
		}
		// 期望会话族与当前活跃 Cookie 不符时不吊销、不轮换，直接返回 409 SESSION_CHANGED。
		if expectedSID != "" && sess.FamilyID != expectedSID {
			result = errSessionChanged
			return nil
		}
		if !sess.ExpiresAt.Time.After(now) {
			if result = s.allowAnonymousRefreshFailure(ctx); result != nil {
				return nil
			}
			result = errInvalidSession
			return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "expired")
		}
		user, err := q.GetUser(ctx, sess.UserID)
		if err != nil {
			return err
		}
		if user.Status != "active" {
			n, err := q.RevokeAuthSessionFamily(ctx, sqlc.RevokeAuthSessionFamilyParams{
				FamilyID: sess.FamilyID, UserID: sess.UserID, Now: ts(now),
			})
			if err != nil {
				return err
			}
			if n == 0 {
				if result = s.allowAnonymousRefreshFailure(ctx); result != nil {
					return nil
				}
			}
			result = errAccountDisabled
			return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "account_disabled")
		}
		// 账号锁定期间禁止刷新延续会话，防止被盗会话触发全局锁定后继续刷新存活（AUTH-03）。
		if d := domain.LockedFor(timePtr(user.LockedUntil), now); d > 0 {
			result = accountLocked(d)
			return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "account_locked")
		}
		if err := q.RevokeAuthSession(ctx, sqlc.RevokeAuthSessionParams{ID: sess.ID, RevokedAt: ts(now)}); err != nil {
			return err
		}
		// 保持会话族的绝对到期时间不因刷新无限顺延，且不超过当前配置的 RefreshTokenTTL。
		familyExp := sess.ExpiresAt.Time
		if maxExp := now.Add(s.cfg.RefreshTokenTTL); familyExp.After(maxExp) {
			familyExp = maxExp
		}
		tokens, err = s.createSession(ctx, q, user, ids.New(ids.Session), sess.FamilyID, sess.ID, sess.Device, familyExp)
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorUser, ActorID: sess.UserID,
			Action: "refreshToken", ResourceType: "session", ResourceID: sess.FamilyID,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("refresh session: %w", err)
	}
	if result != nil {
		return nil, result
	}
	return tokens, nil
}

// 按来源 IP 限流无主刷新失败，防止伪造令牌无限刷写 audit_logs。
func (s *AuthService) allowAnonymousRefreshFailure(ctx context.Context) error {
	if s.limiter == nil {
		return nil
	}
	if ok, retry := s.limiter.Allow("refresh:invalid:ip:" + clientinfo.From(ctx).IP); !ok {
		return rateLimited(retry)
	}
	return nil
}

func (s *AuthService) recordRefreshFailure(
	ctx context.Context,
	q *sqlc.Queries,
	userID, familyID, reason string,
) error {
	actorID := userID
	if actorID == "" {
		actorID = "anonymous"
	}
	return s.audit.Record(ctx, q, audit.Entry{
		ActorType: audit.ActorUser, ActorID: actorID,
		Action: "refreshToken", ResourceType: "session", ResourceID: familyID,
		Result: audit.ResultFailure, Params: map[string]any{"reason": reason},
	})
}

func (s *AuthService) Logout(ctx context.Context, refreshToken, expectedSID string) error {
	if s.limiter != nil {
		if ok, retry := s.limiter.Allow("logout:ip:" + clientinfo.From(ctx).IP); !ok {
			return rateLimited(retry)
		}
	}
	if !auth.LooksLikeRefreshToken(refreshToken) {
		id, ok := auth.FromContext(ctx)
		if !ok || id.TokenID != "" || id.SessionID == "" {
			return errs.New(errs.CodeUnauthenticated, "no active session or refresh token to revoke")
		}
		if expectedSID != "" && id.SessionID != expectedSID {
			return errSessionChanged
		}
		var revoked int64
		err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
			if err := q.LockAuthSessionFamily(ctx, id.SessionID); err != nil {
				return err
			}
			n, err := q.RevokeAuthSessionFamily(ctx, sqlc.RevokeAuthSessionFamilyParams{
				FamilyID: id.SessionID, UserID: id.UserID, Now: ts(s.clock.Now()),
			})
			if err != nil {
				return err
			}
			revoked = n
			if n == 0 {
				return nil
			}
			return s.audit.Record(ctx, q, audit.Entry{
				ActorType: audit.ActorUser, ActorID: id.UserID,
				Action: "logout", ResourceType: "session", ResourceID: id.SessionID,
			})
		})
		if err != nil {
			return fmt.Errorf("logout: %w", err)
		}
		if revoked == 0 {
			return errs.New(errs.CodeUnauthenticated, "session already revoked or expired")
		}
		return nil
	}
	var (
		sessionChanged bool
		notFound       bool
	)
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		hash := auth.HashRefreshToken(refreshToken)
		familyID, err := q.GetAuthSessionFamilyByTokenHash(ctx, hash)
		if errors.Is(err, pgx.ErrNoRows) {
			notFound = true
			return nil
		}
		if err != nil {
			return err
		}
		if err := q.LockAuthSessionFamily(ctx, familyID); err != nil {
			return err
		}
		sess, err := q.GetAuthSessionByTokenHash(ctx, hash)
		if errors.Is(err, pgx.ErrNoRows) {
			notFound = true
			return nil
		}
		if err != nil {
			return err
		}
		if expectedSID != "" && sess.FamilyID != expectedSID {
			sessionChanged = true
			return nil
		}
		// 若同时携带有效的登录会话 Bearer 与其他会话族的 Refresh Cookie，拒绝误吊销非目标会话族。
		if id, ok := auth.FromContext(ctx); ok && id.TokenID == "" && id.SessionID != "" && sess.FamilyID != id.SessionID {
			sessionChanged = true
			return nil
		}
		n, err := q.RevokeAuthSessionFamily(ctx, sqlc.RevokeAuthSessionFamilyParams{
			FamilyID: sess.FamilyID, UserID: sess.UserID, Now: ts(s.clock.Now()),
		})
		if err != nil || n == 0 {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorUser, ActorID: sess.UserID,
			Action: "logout", ResourceType: "session", ResourceID: sess.FamilyID,
		})
	})
	if err != nil {
		return fmt.Errorf("logout: %w", err)
	}
	if notFound {
		return errs.New(errs.CodeUnauthenticated, "refresh token is invalid")
	}
	if sessionChanged {
		return errSessionChanged
	}
	return nil
}

// 每次请求实时查库校验会话与账号状态，确保登出与停用立即生效。
func (s *AuthService) Authenticate(ctx context.Context, accessToken string) (auth.Identity, error) {
	if strings.HasPrefix(accessToken, APITokenPrefix) || strings.HasPrefix(accessToken, ServiceAccountKeyPrefix) {
		return s.authenticateAPIToken(ctx, accessToken)
	}
	claims, err := s.signer.Verify(accessToken)
	if err != nil {
		return auth.Identity{}, errs.Wrap(errs.CodeUnauthenticated, "invalid access token", err)
	}
	user, err := s.store.Queries().GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{
		FamilyID: claims.SessionID, UserID: claims.Subject, Now: ts(s.clock.Now()),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Identity{}, errInvalidSession
	}
	if err != nil {
		return auth.Identity{}, fmt.Errorf("load session %s: %w", claims.SessionID, err)
	}
	if user.Status != "active" {
		return auth.Identity{}, errAccountDisabled
	}
	if d := domain.LockedFor(timePtr(user.LockedUntil), s.clock.Now()); d > 0 {
		return auth.Identity{}, accountLocked(d)
	}
	return auth.Identity{
		UserID: user.ID, SessionID: claims.SessionID, Email: user.Email,
		IsSuperAdmin: user.IsSuperAdmin, MustChangePassword: user.MustChangePassword,
	}, nil
}

func (s *AuthService) ChangePassword(ctx context.Context, id auth.Identity, current, next string) error {
	if err := requireHumanIdentity(id); err != nil {
		return err
	}
	if err := domain.ValidateNewPassword(next, current); err != nil {
		return weakPassword(err)
	}
	// 按用户限流并校验改密独立失败节流与全局锁定，防止被盗 Access Token 借 Argon2 耗尽资源或暴力猜密。
	if blocked, retry := s.changePasswordBlocked(id); blocked {
		return rateLimited(retry)
	}
	if ok, retry := s.limiter.Allow("change-password:user:" + id.UserID); !ok {
		return rateLimited(retry)
	}
	user, err := s.store.Queries().GetUser(ctx, id.UserID)
	if err != nil {
		return fmt.Errorf("load user %s: %w", id.UserID, err)
	}
	if d := domain.LockedFor(timePtr(user.LockedUntil), s.clock.Now()); d > 0 {
		return accountLocked(d)
	}
	ok := false
	if user.PasswordHash.Valid {
		if ok, err = s.hasher.Verify(current, user.PasswordHash.String); err != nil {
			return fmt.Errorf("verify password for %s: %w", user.ID, err)
		}
	} else {
		s.hasher.VerifyDummy(current)
	}
	if !ok {
		// 仅计入改密接口独立失败节流，不触发全局登录锁定（AUTH-03）。
		return s.recordBadCurrentPassword(ctx, id, user.Email)
	}
	hash, err := s.hasher.Hash(next)
	if err != nil {
		return err
	}
	now := s.clock.Now()
	err = s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		if err := q.UpdateUserPassword(ctx, sqlc.UpdateUserPasswordParams{
			ID: user.ID, PasswordHash: pgtype.Text{String: hash, Valid: true}, PasswordChangedAt: ts(now),
		}); err != nil {
			return err
		}
		if err := q.RevokeOtherAuthSessionFamilies(ctx, sqlc.RevokeOtherAuthSessionFamiliesParams{
			UserID: user.ID, KeepFamilyID: id.SessionID, Now: ts(now),
		}); err != nil {
			return err
		}
		revokedTokens, err := q.RevokeAllUserApiTokens(ctx, sqlc.RevokeAllUserApiTokensParams{
			UserID: user.ID, Now: ts(now),
		})
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "changeMyPassword", ResourceType: "user", ResourceID: user.ID,
			Params: map[string]any{"revoked_api_tokens": revokedTokens},
		})
	})
	if err != nil {
		return fmt.Errorf("change password for %s: %w", user.ID, err)
	}
	s.resetChangePasswordFailures(id)
	return nil
}

type Session struct {
	ID         string
	Device     string
	IP         string
	UserAgent  string
	CreatedAt  time.Time
	LastUsedAt time.Time
	ExpiresAt  time.Time
	Current    bool
}

func (s *AuthService) ListSessions(ctx context.Context, id auth.Identity) ([]Session, error) {
	if err := requireHumanIdentity(id); err != nil {
		return nil, err
	}
	rows, err := s.store.Queries().ListActiveAuthSessions(ctx, sqlc.ListActiveAuthSessionsParams{
		UserID: id.UserID, Now: ts(s.clock.Now()),
	})
	if err != nil {
		return nil, fmt.Errorf("list sessions for %s: %w", id.UserID, err)
	}
	out := make([]Session, 0, len(rows))
	for _, r := range rows {
		out = append(out, Session{
			ID: r.FamilyID, Device: r.Device, IP: r.Ip, UserAgent: r.UserAgent,
			CreatedAt: r.LoggedInAt.Time, LastUsedAt: r.LastUsedAt.Time, ExpiresAt: r.ExpiresAt.Time,
			Current: r.FamilyID == id.SessionID,
		})
	}
	return out, nil
}

func (s *AuthService) RevokeSession(ctx context.Context, id auth.Identity, sessionID string) error {
	if err := requireHumanIdentity(id); err != nil {
		return err
	}
	var found bool
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		n, err := q.RevokeAuthSessionFamily(ctx, sqlc.RevokeAuthSessionFamilyParams{
			FamilyID: sessionID, UserID: id.UserID, Now: ts(s.clock.Now()),
		})
		if err != nil || n == 0 {
			return err
		}
		found = true
		return s.audit.Record(ctx, q, audit.Entry{Action: "revokeMySession", ResourceType: "session", ResourceID: sessionID})
	})
	if err != nil {
		return fmt.Errorf("revoke session %s: %w", sessionID, err)
	}
	if !found {
		return errs.NotFound("session")
	}
	return nil
}

type BootstrapInput struct {
	Email    string
	Name     string
	Password string
	// 事务提交前交付初始密码；返回错误时回滚，防止产生无人知晓密码的超管。
	DeliverPassword func(password string) error
}

type BootstrapResult struct {
	Created           bool
	UserID            string
	GeneratedPassword string
}

func (s *AuthService) EnsureSuperAdmin(ctx context.Context, in BootstrapInput) (BootstrapResult, error) {
	var res BootstrapResult
	password, generated := in.Password, false
	if password == "" {
		p, err := randomPassword()
		if err != nil {
			return res, err
		}
		password, generated = p, true
	} else if err := domain.ValidateNewPassword(password, ""); err != nil {
		return res, fmt.Errorf("bootstrap admin password: %w", err)
	}
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		if err := q.AcquireBootstrapLock(ctx); err != nil {
			return err
		}
		n, err := q.CountSuperAdmins(ctx)
		if err != nil || n > 0 {
			return err
		}
		hash, err := s.hasher.Hash(password)
		if err != nil {
			return err
		}
		user, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			ID: ids.New(ids.User), Email: domain.NormalizeEmail(in.Email), Name: in.Name,
			PasswordHash: pgtype.Text{String: hash, Valid: true}, IsSuperAdmin: true, MustChangePassword: generated,
		})
		if err != nil {
			return fmt.Errorf("create super admin: %w", err)
		}
		res = BootstrapResult{Created: true, UserID: user.ID}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "bootstrapSuperAdmin", ResourceType: "user", ResourceID: user.ID,
			Params: map[string]any{"email": user.Email},
		}); err != nil {
			return err
		}
		if !generated {
			return nil
		}
		if in.DeliverPassword != nil {
			if err := in.DeliverPassword(password); err != nil {
				return fmt.Errorf("deliver initial password: %w", err)
			}
			return nil
		}
		res.GeneratedPassword = password
		return nil
	})
	if err != nil {
		return BootstrapResult{}, fmt.Errorf("ensure super admin: %w", err)
	}
	return res, nil
}

func randomPassword() (string, error) {
	return randomPasswordFrom(rand.Reader)
}

func randomPasswordFrom(reader io.Reader) (string, error) {
	const alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 24)
	limit := big.NewInt(int64(len(alphabet)))
	for i := range b {
		n, err := rand.Int(reader, limit)
		if err != nil {
			return "", fmt.Errorf("generate password: %w", err)
		}
		b[i] = alphabet[n.Int64()]
	}
	return string(b), nil
}

func rateLimited(retry time.Duration) error {
	return errs.New(errs.CodeRateLimited, "too many requests").
		WithDetails(map[string]any{"retry_after_seconds": ceilSeconds(retry)})
}

func accountLocked(d time.Duration) error {
	return errs.New(errs.CodeAccountLocked, "account is temporarily locked").
		WithDetails(map[string]any{"retry_after_seconds": ceilSeconds(d)})
}

func weakPassword(err error) error {
	return errs.Wrap(errs.CodeWeakPassword, err.Error(), err).WithDetails(map[string]any{
		"min_length": domain.MinPasswordLength, "max_length": domain.MaxPasswordLength,
	})
}

func ceilSeconds(d time.Duration) int {
	return max(int(math.Ceil(d.Seconds())), 1)
}

func ts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}
