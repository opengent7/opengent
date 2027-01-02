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
	"github.com/opengent7/opengent/server/internal/tenant"
)

type Store interface {
	WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error
	WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error
	WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error
	Queries() *sqlc.Queries
}

type Limiter interface {
	Allow(key string) (bool, time.Duration)
}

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
	RefreshReuseGrace   time.Duration
	NativeRedirectURIs  []string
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
	if blocked, retry := s.emailFailures.Blocked(emailKey); blocked {
		return nil, rateLimited(retry)
	}
	now := s.clock.Now()
	user, err := s.store.Queries().GetUserByEmail(ctx, email)
	unknownUser := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !unknownUser {
		return nil, fmt.Errorf("load user: %w", err)
	}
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
	pairBlocked, _ := s.pairFailures.Blocked(pairKey)
	dbLocked := !unknownUser && domain.LockedFor(timePtr(user.LockedUntil), now) > 0
	if pairBlocked || dbLocked {
		if err := s.hasher.VerifyDummyContext(ctx, in.Password); err != nil {
			return nil, passwordHashError("verify password", err)
		}
		if unknownUser {
			return nil, s.loginFailed(ctx, "", email, "unknown_user", errInvalidCredentials)
		}
		return nil, s.loginFailed(ctx, user.ID, email, "locked", errInvalidCredentials)
	}
	if unknownUser {
		if err := s.hasher.VerifyDummyContext(ctx, in.Password); err != nil {
			return nil, passwordHashError("verify password", err)
		}
		s.recordLoginThrottleFailure(pairKey, emailKey)
		return nil, s.loginFailed(ctx, "", email, "unknown_user", errInvalidCredentials)
	}
	if !user.PasswordHash.Valid {
		if err := s.hasher.VerifyDummyContext(ctx, in.Password); err != nil {
			return nil, passwordHashError("verify password", err)
		}
		s.recordLoginThrottleFailure(pairKey, emailKey)
		return nil, s.loginFailed(ctx, user.ID, email, "no_local_password", errInvalidCredentials)
	}
	ok, err := s.hasher.VerifyContext(ctx, in.Password, user.PasswordHash.String)
	if err != nil {
		return nil, passwordHashError(fmt.Sprintf("verify password for %s", user.ID), err)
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

var issueRefreshAccessToken = func(signer *auth.TokenSigner, userID, familyID string) (string, time.Time, error) {
	return signer.Issue(userID, familyID)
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
		result error
	)
	err := s.store.WithScopeTx(ctx, store.Scope{}, func(q *sqlc.Queries, tx pgx.Tx) error {
		hash := auth.HashToken(refreshToken)
		var (
			lockNotFound bool
			sessNotFound bool
			sessUser     sqlc.GetAuthSessionWithUserByTokenHashRow
		)
		if err := store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				_, err := bq.LockAuthSessionFamilyByTokenHash(ctx, hash)
				if errors.Is(err, pgx.ErrNoRows) {
					lockNotFound = true
					return nil
				}
				return err
			},
			func(bq *sqlc.Queries) error {
				if lockNotFound && tx == nil {
					return nil
				}
				row, err := bq.GetAuthSessionWithUserByTokenHash(ctx, hash)
				if errors.Is(err, pgx.ErrNoRows) {
					sessNotFound = true
					return nil
				}
				if err != nil {
					return err
				}
				if !lockNotFound {
					sessUser = row
				}
				return nil
			},
		); err != nil {
			return err
		}
		if lockNotFound || sessNotFound {
			if result = s.allowAnonymousRefreshFailure(ctx); result != nil {
				return nil
			}
			result = errInvalidSession
			return s.recordRefreshFailure(ctx, q, "", "", "unknown")
		}
		sess := sessUser.AuthSession
		user := sessUser.User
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
		if d := domain.LockedFor(timePtr(user.LockedUntil), now); d > 0 {
			result = accountLocked(d)
			return s.recordRefreshFailure(ctx, q, sess.UserID, sess.FamilyID, "account_locked")
		}
		familyExp := sess.ExpiresAt.Time
		if maxExp := now.Add(s.cfg.RefreshTokenTTL); familyExp.After(maxExp) {
			familyExp = maxExp
		}
		newSessionID := ids.New(ids.Session)
		newRefresh, newRefreshHash, err := auth.NewRefreshToken()
		if err != nil {
			return err
		}
		ci := clientinfo.From(ctx)
		createParams := sqlc.CreateAuthSessionParams{
			ID:               newSessionID,
			FamilyID:         sess.FamilyID,
			UserID:           user.ID,
			RefreshTokenHash: newRefreshHash,
			RotatedFrom:      pgtype.Text{String: sess.ID, Valid: sess.ID != ""},
			Device:           sess.Device,
			Ip:               ci.IP,
			UserAgent:        ci.UserAgent,
			ExpiresAt:        ts(familyExp),
		}
		if err := store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				return bq.RevokeAuthSession(ctx, sqlc.RevokeAuthSessionParams{ID: sess.ID, RevokedAt: ts(now)})
			},
			func(bq *sqlc.Queries) error {
				if _, err := bq.CreateAuthSession(ctx, createParams); err != nil {
					return fmt.Errorf("create session: %w", err)
				}
				return nil
			},
		); err != nil {
			return err
		}
		access, accessExp, err := issueRefreshAccessToken(s.signer, user.ID, sess.FamilyID)
		if err != nil {
			return err
		}
		tokens = &Tokens{
			AccessToken:        access,
			AccessExpiresAt:    accessExp,
			RefreshToken:       newRefresh,
			RefreshExpiresAt:   familyExp,
			MustChangePassword: user.MustChangePassword,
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
		hash := auth.HashToken(refreshToken)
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

func (s *AuthService) AuthenticateWithTenant(ctx context.Context, accessToken, tenantRef string) (auth.Identity, tenant.Resolution, error) {
	if tenantRef == "" {
		id, err := s.Authenticate(ctx, accessToken)
		return id, tenant.Resolution{}, err
	}
	if strings.HasPrefix(accessToken, APITokenPrefix) || strings.HasPrefix(accessToken, ServiceAccountKeyPrefix) {
		return s.authenticateAPITokenWithTenant(ctx, accessToken, tenantRef)
	}
	claims, err := s.signer.Verify(accessToken)
	if err != nil {
		return auth.Identity{}, tenant.Resolution{}, errs.Wrap(errs.CodeUnauthenticated, "invalid access token", err)
	}
	if ids.IsServiceAccount(claims.Subject) {
		id, err := s.Authenticate(ctx, accessToken)
		return id, tenant.Resolution{}, err
	}
	now := s.clock.Now()
	isID := ids.Valid(ids.Tenant, tenantRef)
	var (
		user          sqlc.User
		sessionLoaded bool
		sessionNoRows bool

		tenantID         string
		slug             string
		status           string
		role             string
		membershipStatus string
		tenantLoaded     bool
		tenantNoRows     bool
		tenantErr        error
	)
	batchErr := withScopeReadBatch(ctx, s.store, store.Scope{UserID: claims.Subject, ReadOnly: true},
		func(q *sqlc.Queries) error {
			sessionLoaded, sessionNoRows = false, false
			u, err := q.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{
				FamilyID: claims.SessionID, UserID: claims.Subject, Now: ts(now),
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					sessionNoRows = true
					return errInvalidSession
				}
				return err
			}
			user = u
			sessionLoaded = true
			return nil
		},
		func(q *sqlc.Queries) error {
			tenantLoaded, tenantNoRows, tenantErr = false, false, nil
			if isID {
				row, err := q.ResolveTenantByID(ctx, sqlc.ResolveTenantByIDParams{ID: tenantRef, UserID: claims.Subject})
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						tenantNoRows = true
						return nil
					}
					tenantErr = err
					return err
				}
				tenantID, slug, status, role, membershipStatus = row.ID, row.Slug, row.Status, row.Role, row.MembershipStatus
				tenantLoaded = true
				return nil
			}
			row, err := q.ResolveTenantBySlug(ctx, sqlc.ResolveTenantBySlugParams{Slug: tenantRef, UserID: claims.Subject})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					tenantNoRows = true
					return nil
				}
				tenantErr = err
				return err
			}
			tenantID, slug, status, role, membershipStatus = row.ID, row.Slug, row.Status, row.Role, row.MembershipStatus
			tenantLoaded = true
			return nil
		},
	)
	if sessionNoRows {
		return auth.Identity{}, tenant.Resolution{}, errInvalidSession
	}
	if !sessionLoaded {
		return auth.Identity{}, tenant.Resolution{}, fmt.Errorf("load session %s: %w", claims.SessionID, batchErr)
	}
	if batchErr != nil && (tenantErr == nil || !errors.Is(batchErr, tenantErr)) {
		return auth.Identity{}, tenant.Resolution{}, fmt.Errorf("load session %s: %w", claims.SessionID, batchErr)
	}
	if user.Status != "active" {
		return auth.Identity{}, tenant.Resolution{}, errAccountDisabled
	}
	if d := domain.LockedFor(timePtr(user.LockedUntil), now); d > 0 {
		return auth.Identity{}, tenant.Resolution{}, accountLocked(d)
	}
	id := auth.Identity{
		UserID: user.ID, SessionID: claims.SessionID, Email: user.Email,
		IsSuperAdmin: user.IsSuperAdmin, MustChangePassword: user.MustChangePassword,
	}
	if batchErr != nil || id.IsServiceAccount() {
		return id, tenant.Resolution{}, nil
	}
	if tenantNoRows {
		if id.IsSuperAdmin {
			return id, tenant.Resolution{}, nil
		}
		return id, tenant.Resolution{Err: errs.NotFound("tenant"), Resolved: true}, nil
	}
	if !tenantLoaded {
		return id, tenant.Resolution{}, nil
	}
	sc, rerr := buildResolvedTenantScope(id, tenantID, slug, status, role, membershipStatus, false)
	return id, tenant.Resolution{Scope: sc, Err: rerr, Resolved: true}, nil
}

func (s *AuthService) ChangePassword(ctx context.Context, id auth.Identity, current, next string) error {
	if err := requireHumanIdentity(id); err != nil {
		return err
	}
	if err := domain.ValidateNewPassword(next, current); err != nil {
		return weakPassword(err)
	}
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
		if ok, err = s.hasher.VerifyContext(ctx, current, user.PasswordHash.String); err != nil {
			return passwordHashError(fmt.Sprintf("verify password for %s", user.ID), err)
		}
	} else {
		if err = s.hasher.VerifyDummyContext(ctx, current); err != nil {
			return passwordHashError("verify password", err)
		}
	}
	if !ok {
		return s.recordBadCurrentPassword(ctx, id, user.Email)
	}
	hash, err := s.hasher.HashContext(ctx, next)
	if err != nil {
		return passwordHashError("hash password", err)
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
	Email           string
	Name            string
	Password        string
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
		hash, err := s.hasher.HashContext(ctx, password)
		if err != nil {
			return passwordHashError("", err)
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

func passwordHashError(op string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return errs.Wrap(errs.CodeUnavailable, "password service is busy; retry shortly", err)
	}
	if op == "" {
		return err
	}
	return fmt.Errorf("%s: %w", op, err)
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
