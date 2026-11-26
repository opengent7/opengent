// Package service 编排用例并负责事务边界（AGENTS.md §3.2），按领域分文件。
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
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// Store 是 service 层需要的事务能力（*store.Store 满足该接口）。
type Store interface {
	// WithTx 在事务中执行 fn，返回错误时回滚。
	WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error
	// WithScope 在事务中设置租户或平台 RLS 作用域后执行 fn。
	WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error
	// WithScopeTx 同 WithScope，同时提供事务本身，用于在同一事务中写入任务队列。
	WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error
	// Queries 返回不绑定事务的查询入口，租户查询须改用 WithScope。
	Queries() *sqlc.Queries
}

// Limiter 是按键限流器（ratelimit.Memory 满足该接口）。
type Limiter interface {
	// Allow 消耗 key 对应的配额；拒绝时返回建议等待时间。
	Allow(key string) (bool, time.Duration)
}

// AuthConfig 是认证策略参数（需求文档 §6.2）。
type AuthConfig struct {
	RefreshTokenTTL time.Duration
	// LockoutThreshold 次连续密码错误后锁定账号 LockoutDuration。
	LockoutThreshold int
	LockoutDuration  time.Duration
	// RefreshReuseGrace 内重放已轮换的 Refresh Token 视为并发刷新，不吊销整次登录。
	RefreshReuseGrace time.Duration
	// NativeRedirectURIs 是桌面端登录允许跳回的地址（auth.native_redirect_uris）。
	NativeRedirectURIs []string
}

// AuthService 实现登录、刷新、登出、Access Token 校验与密码修改。
type AuthService struct {
	store   Store
	hasher  *auth.Hasher
	signer  *auth.TokenSigner
	limiter Limiter
	audit   *audit.Recorder
	clock   clock.Clock
	cfg     AuthConfig
}

// NewAuthService 创建 AuthService。limiter 用于按来源 IP 限制登录请求速率。
func NewAuthService(s Store, h *auth.Hasher, signer *auth.TokenSigner, limiter Limiter,
	rec *audit.Recorder, c clock.Clock, cfg AuthConfig,
) *AuthService {
	return &AuthService{store: s, hasher: h, signer: signer, limiter: limiter, audit: rec, clock: c, cfg: cfg}
}

// Tokens 是登录或刷新的结果。
type Tokens struct {
	AccessToken        string
	AccessExpiresAt    time.Time
	RefreshToken       string
	RefreshExpiresAt   time.Time
	MustChangePassword bool
}

// LoginInput 是登录参数。
type LoginInput struct {
	Email    string
	Password string
	Device   string
}

var (
	errInvalidCredentials = errs.New(errs.CodeInvalidCredentials, "invalid email or password")
	errInvalidSession     = errs.New(errs.CodeUnauthenticated, "invalid or expired session")
	errAccountDisabled    = errs.New(errs.CodeAccountDisabled, "account is disabled")
)

const actionLogin = "login"

// Login 以邮箱与密码登录。密码校验在事务之外执行，避免 Argon2 计算期间占用连接与行锁。
func (s *AuthService) Login(ctx context.Context, in LoginInput) (*Tokens, error) {
	if ok, retry := s.limiter.Allow("login:ip:" + clientinfo.From(ctx).IP); !ok {
		return nil, rateLimited(retry)
	}
	email := domain.NormalizeEmail(in.Email)
	now := s.clock.Now()
	user, err := s.store.Queries().GetUserByEmail(ctx, email)
	unknownUser := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !unknownUser {
		return nil, fmt.Errorf("load user: %w", err)
	}
	// 锁定期间不校验密码，否则锁定起不到阻止猜测的作用。
	if d := domain.LockedFor(timePtr(user.LockedUntil), now); d > 0 {
		return nil, s.loginFailed(ctx, user.ID, email, "locked", accountLocked(d))
	}
	// Domain routing is already public. Return the same SSO requirement for an
	// unknown email so this pre-password check does not disclose account existence.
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
	if unknownUser {
		s.hasher.VerifyDummy(in.Password)
		return nil, s.loginFailed(ctx, "", email, "unknown_user", errInvalidCredentials)
	}
	if !user.PasswordHash.Valid {
		// 只通过 SSO 登录的账号没有本地密码。
		s.hasher.VerifyDummy(in.Password)
		return nil, s.loginFailed(ctx, user.ID, email, "no_local_password", errInvalidCredentials)
	}
	ok, err := s.hasher.Verify(in.Password, user.PasswordHash.String)
	if err != nil {
		return nil, fmt.Errorf("verify password for %s: %w", user.ID, err)
	}
	if !ok {
		return nil, s.recordBadPassword(ctx, user.ID, email, actionLogin)
	}
	if user.Status != "active" {
		return nil, s.loginFailed(ctx, user.ID, email, "disabled", errAccountDisabled)
	}

	return s.StartSession(ctx, user, in.Device, actionLogin, nil)
}

// StartSession 为已通过认证的用户开始一次登录：清除失败计数、写入登录会话并签发令牌，审计动作为 action。
// 密码登录与 SSO 登录共用。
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
	tokens, err := s.createSession(ctx, q, user, id, id, "", device)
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

// recordBadPassword 记录一次密码错误，达到阈值时锁定账号；刚好触发锁定时返回 ACCOUNT_LOCKED。
func (s *AuthService) recordBadPassword(ctx context.Context, userID, email, action string) error {
	now := s.clock.Now()
	var lockedFor time.Duration
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		until, err := q.RecordLoginFailure(ctx, sqlc.RecordLoginFailureParams{
			ID: userID, Threshold: int32(min(s.cfg.LockoutThreshold, math.MaxInt32)), //nolint:gosec // 已限制在 int32 范围内
			LockedUntil: ts(now.Add(s.cfg.LockoutDuration)),
		})
		if err != nil {
			return err
		}
		lockedFor = domain.LockedFor(timePtr(until), now)
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorUser, ActorID: userID,
			Action: action, ResourceType: "user", ResourceID: userID, Result: audit.ResultFailure,
			Params: map[string]any{"email": email, "reason": "bad_password", "locked": lockedFor > 0},
		})
	})
	if err != nil {
		return fmt.Errorf("record login failure for %s: %w", userID, err)
	}
	if action != actionLogin {
		return errs.New(errs.CodeInvalidCurrentPassword, "current password is incorrect")
	}
	if lockedFor > 0 {
		return accountLocked(lockedFor)
	}
	return errInvalidCredentials
}

// loginFailed 写入登录失败审计并返回 result。审计写入失败时返回该错误，避免静默丢失审计。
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

// createSession 写入一行登录会话并签发令牌。familyID 为该次登录的会话 ID（首行 id）。
func (s *AuthService) createSession(ctx context.Context, q *sqlc.Queries, user sqlc.User,
	id, familyID, rotatedFrom, device string,
) (*Tokens, error) {
	refresh, hash, err := auth.NewRefreshToken()
	if err != nil {
		return nil, err
	}
	refreshExp := s.clock.Now().Add(s.cfg.RefreshTokenTTL)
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

// Refresh 用 Refresh Token 换取新令牌并轮换 Refresh Token。
func (s *AuthService) Refresh(ctx context.Context, refreshToken string) (*Tokens, error) {
	if refreshToken == "" {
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
		// result 是要返回给调用方的业务错误。拒绝刷新时仍需提交吊销与审计，因此不能让事务回滚。
		result error
	)
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		sess, err := q.GetAuthSessionByTokenHash(ctx, auth.HashRefreshToken(refreshToken))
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
			result = errInvalidSession
			if !domain.RefreshReuseIsTheft(sess.RevokedAt.Time, now, s.cfg.RefreshReuseGrace) {
				return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "rotated")
			}
			n, err := q.RevokeAuthSessionFamily(ctx, sqlc.RevokeAuthSessionFamilyParams{
				FamilyID: sess.FamilyID, UserID: sess.UserID, Now: ts(now),
			})
			if err != nil {
				return err
			}
			if n == 0 {
				// 整个会话族已经被吊销（例如登出或此前已处理过重放），本次请求只记一次普通拒绝，
				// 不重复生成 refreshTokenReuse 事件。
				return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "revoked")
			}
			return s.audit.Record(ctx, q, audit.Entry{
				ActorType: audit.ActorUser, ActorID: sess.UserID,
				Action: "refreshTokenReuse", ResourceType: "session", ResourceID: sess.FamilyID,
				Result: audit.ResultFailure,
			})
		}
		if !sess.ExpiresAt.Time.After(now) {
			result = errInvalidSession
			return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "expired")
		}
		user, err := q.GetUser(ctx, sess.UserID)
		if err != nil {
			return err
		}
		if user.Status != "active" {
			result = errAccountDisabled
			if _, err := q.RevokeAuthSessionFamily(ctx, sqlc.RevokeAuthSessionFamilyParams{
				FamilyID: sess.FamilyID, UserID: sess.UserID, Now: ts(now),
			}); err != nil {
				return err
			}
			return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "account_disabled")
		}
		if err := q.RevokeAuthSession(ctx, sqlc.RevokeAuthSessionParams{ID: sess.ID, RevokedAt: ts(now)}); err != nil {
			return err
		}
		tokens, err = s.createSession(ctx, q, user, ids.New(ids.Session), sess.FamilyID, sess.ID, sess.Device)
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

// allowAnonymousRefreshFailure 按来源 IP 限制无法归属到会话的刷新失败。它们只能记为匿名审计，
// 不限流时任何人都能用伪造令牌无限写入 audit_logs；正常客户端持有有效令牌，不会消耗该额度。
func (s *AuthService) allowAnonymousRefreshFailure(ctx context.Context) error {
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

// Logout 吊销 Refresh Token 所属的整次登录。令牌无效时视为已登出。
func (s *AuthService) Logout(ctx context.Context, refreshToken string) error {
	if !auth.LooksLikeRefreshToken(refreshToken) {
		return nil
	}
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		sess, err := q.GetAuthSessionByTokenHash(ctx, auth.HashRefreshToken(refreshToken))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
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
	return nil
}

// Authenticate 校验 Access Token，并确认登录会话未被吊销、用户未被停用。
// 每次请求查一次库，使登出、注销设备与停用账号立即生效。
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
	return auth.Identity{
		UserID: user.ID, SessionID: claims.SessionID, Email: user.Email,
		IsSuperAdmin: user.IsSuperAdmin, MustChangePassword: user.MustChangePassword,
	}, nil
}

// ChangePassword 修改当前用户密码，清除"需要修改初始密码"标记，并吊销其他登录会话。
func (s *AuthService) ChangePassword(ctx context.Context, id auth.Identity, current, next string) error {
	if err := domain.ValidateNewPassword(next, current); err != nil {
		return weakPassword(err)
	}
	// 按用户限流并在锁定期间拒绝：每次校验都是一次 Argon2 计算，持有被盗 Access Token 的人不能借此消耗资源或猜测密码。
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
		// 计入失败次数：防止持有被盗 Access Token 的人借此接口猜测密码。
		return s.recordBadPassword(ctx, user.ID, user.Email, "changeMyPassword")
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
		return s.audit.Record(ctx, q, audit.Entry{Action: "changeMyPassword", ResourceType: "user", ResourceID: user.ID})
	})
	if err != nil {
		return fmt.Errorf("change password for %s: %w", user.ID, err)
	}
	return nil
}

// Session 是一次登录（会话族）在设备列表中的展示信息。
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

// ListSessions 返回当前用户的有效登录会话。
func (s *AuthService) ListSessions(ctx context.Context, id auth.Identity) ([]Session, error) {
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

// RevokeSession 注销当前用户的一次登录；不属于该用户的会话返回 NOT_FOUND。
func (s *AuthService) RevokeSession(ctx context.Context, id auth.Identity, sessionID string) error {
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

// BootstrapInput 是首次启动创建超级管理员的参数。Password 为空时生成随机初始密码。
type BootstrapInput struct {
	Email    string
	Name     string
	Password string
	// DeliverPassword 在事务提交前交付生成的初始密码（如写入 0600 文件）；返回错误时回滚，
	// 避免出现无人知道密码的超级管理员。为 nil 时由调用方通过 BootstrapResult 自行处理。
	DeliverPassword func(password string) error
}

// BootstrapResult 是首次启动的结果。GeneratedPassword 只在本次生成了初始密码时非空。
type BootstrapResult struct {
	Created           bool
	UserID            string
	GeneratedPassword string
}

// EnsureSuperAdmin 在没有任何超级管理员时创建一个（需求文档 §14：首次启动创建超级管理员）。
// 生成的初始密码要求首次登录后修改。多副本同时启动时由咨询锁保证只创建一次。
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

// randomPassword 生成 24 位初始密码，字符集去掉了容易混淆的字符。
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
	return int(math.Ceil(d.Seconds()))
}

func ts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}
