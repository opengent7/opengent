package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// nativeCodeTTL 是桌面端一次性授权码的有效期：浏览器跳回客户端后立即兑换，不需要更长。
const nativeCodeTTL = 2 * time.Minute

// NativeAuthorizationInput 是桌面端登录第二步的参数（RFC 8252 / 7636）。
type NativeAuthorizationInput struct {
	CodeChallenge       string
	CodeChallengeMethod string
	RedirectURI         string
	State               string
}

// NativeAuthorization 是签发的一次性授权码：跳回客户端的完整地址与过期时间。
type NativeAuthorization struct {
	RedirectURL string
	ExpiresAt   time.Time
}

// CreateNativeAuthorization 以浏览器中的登录身份为桌面端签发一次性授权码（需求文档 §11.2 C3）。授权码只保存哈希，
// 绑定 code_challenge 与 redirect_uri；redirect_uri 必须在 auth.native_redirect_uris 中。
func (s *AuthService) CreateNativeAuthorization(ctx context.Context, id auth.Identity, in NativeAuthorizationInput) (*NativeAuthorization, error) {
	if in.CodeChallengeMethod != "S256" {
		return nil, invalidArgument("code_challenge_method", errors.New("only S256 is supported"))
	}
	if !auth.ValidPKCEValue(in.CodeChallenge) {
		return nil, invalidArgument("code_challenge", errors.New("must be 43-128 characters of [A-Za-z0-9-._~]"))
	}
	if !slices.Contains(s.cfg.NativeRedirectURIs, in.RedirectURI) {
		return nil, invalidArgument("redirect_uri", errors.New("is not an allowed desktop redirect URI"))
	}
	if len(in.State) > 128 {
		return nil, invalidArgument("state", errors.New("must be at most 128 characters"))
	}
	code, hash, err := auth.NewNativeCode()
	if err != nil {
		return nil, err
	}
	now := s.clock.Now()
	expires := now.Add(nativeCodeTTL)
	err = s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		if err := q.DeleteStaleNativeAuthCodes(ctx, ts(now.Add(-24*time.Hour))); err != nil {
			return err
		}
		if err := q.CreateNativeAuthCode(ctx, sqlc.CreateNativeAuthCodeParams{
			CodeHash: hash, UserID: id.UserID, CodeChallenge: in.CodeChallenge, RedirectUri: in.RedirectURI, ExpiresAt: ts(expires),
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorUser, ActorID: id.UserID, Action: "createNativeAuthorization",
			ResourceType: "user", ResourceID: id.UserID, Params: map[string]any{"redirect_uri": in.RedirectURI},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("create native authorization for %s: %w", id.UserID, err)
	}
	q := url.Values{"code": {code}}
	if in.State != "" {
		q.Set("state", in.State)
	}
	return &NativeAuthorization{RedirectURL: in.RedirectURI + "?" + q.Encode(), ExpiresAt: expires}, nil
}

// NativeTokenInput 是桌面端登录第三步的参数。
type NativeTokenInput struct {
	Code         string
	CodeVerifier string
	RedirectURI  string
	Device       string
}

// ExchangeNativeAuthorization 用一次性授权码与 code_verifier 开始一次新的登录会话（RFC 7636 第 4.6 节）。
// 任何不匹配都返回 UNAUTHENTICATED，并作废该授权码，避免穷举 code_verifier；已兑换的授权码被重放时，
// 吊销它开始的登录会话（RFC 6749 第 4.1.2 节）。
func (s *AuthService) ExchangeNativeAuthorization(ctx context.Context, in NativeTokenInput) (*Tokens, error) {
	if ok, retry := s.limiter.Allow("native:ip:" + clientinfo.From(ctx).IP); !ok {
		return nil, rateLimited(retry)
	}
	if !strings.HasPrefix(in.Code, "ogn_") || len(in.Code) > 128 {
		return nil, errInvalidSession
	}
	now := s.clock.Now()
	var tokens *Tokens
	var failure error
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		c, err := q.GetNativeAuthCodeForUpdate(ctx, auth.HashToken(in.Code))
		if errors.Is(err, pgx.ErrNoRows) {
			failure = errInvalidSession
			return nil
		}
		if err != nil {
			return err
		}
		if c.UsedAt.Valid {
			failure = errInvalidSession
			return s.nativeCodeReplayed(ctx, q, c, now)
		}
		user, err := q.GetUser(ctx, c.UserID)
		if err != nil {
			return err
		}
		reason := ""
		switch {
		case !now.Before(c.ExpiresAt.Time):
			reason = "expired"
		case c.RedirectUri != in.RedirectURI:
			reason = "redirect_uri_mismatch"
		case !auth.VerifyPKCE(c.CodeChallenge, in.CodeVerifier):
			reason = "pkce_mismatch"
		case user.Status != "active":
			reason = "disabled"
		}
		if reason != "" {
			// 作废授权码并提交，再返回错误。
			failure = errInvalidSession
			if reason == "disabled" {
				failure = errAccountDisabled
			}
			if err := q.MarkNativeAuthCodeUsed(ctx, sqlc.MarkNativeAuthCodeUsedParams{Now: ts(now), CodeHash: c.CodeHash}); err != nil {
				return err
			}
			return s.audit.Record(ctx, q, audit.Entry{
				ActorType: audit.ActorUser, ActorID: c.UserID, Action: "nativeLogin", ResourceType: "user", ResourceID: c.UserID,
				Result: audit.ResultFailure, Params: map[string]any{"reason": reason},
			})
		}
		if err := q.RecordLoginSuccess(ctx, sqlc.RecordLoginSuccessParams{ID: user.ID, Now: ts(now)}); err != nil {
			return err
		}
		family := ids.New(ids.Session)
		if tokens, err = s.createSession(ctx, q, user, family, family, "", in.Device); err != nil {
			return err
		}
		if err := q.MarkNativeAuthCodeUsed(ctx, sqlc.MarkNativeAuthCodeUsedParams{
			Now: ts(now), SessionFamilyID: pgtype.Text{String: family, Valid: true}, CodeHash: c.CodeHash,
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorUser, ActorID: user.ID, Action: "nativeLogin", ResourceType: "user", ResourceID: user.ID,
			Params: map[string]any{"session_id": family, "device": in.Device},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("exchange native authorization: %w", err)
	}
	if failure != nil {
		return nil, failure
	}
	return tokens, nil
}

// nativeCodeReplayed 处理已兑换授权码的再次出现：说明授权码可能已泄露，吊销它开始的登录会话。
func (s *AuthService) nativeCodeReplayed(ctx context.Context, q *sqlc.Queries, c sqlc.NativeAuthCode, now time.Time) error {
	revoked := int64(0)
	if c.SessionFamilyID.Valid {
		n, err := q.RevokeAuthSessionFamily(ctx, sqlc.RevokeAuthSessionFamilyParams{
			Now: ts(now), FamilyID: c.SessionFamilyID.String, UserID: c.UserID,
		})
		if err != nil {
			return err
		}
		revoked = n
	}
	return s.audit.Record(ctx, q, audit.Entry{
		ActorType: audit.ActorUser, ActorID: c.UserID, Action: "nativeLogin", ResourceType: "user", ResourceID: c.UserID,
		Result: audit.ResultFailure, Params: map[string]any{"reason": "code_replayed", "sessions_revoked": revoked},
	})
}
