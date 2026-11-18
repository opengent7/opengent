package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 个人 API Token（需求文档 §6.2，P1；M5 A1）。
const (
	// APITokenPrefix 区分个人 API Token 与登录令牌。
	APITokenPrefix      = "ogt_"
	maxAPITokensPerUser = 50
	maxAPITokenDays     = 365
	// apiTokenTouchEvery 限制 last_used_at 的写入频率。
	apiTokenTouchEvery = time.Minute
)

// API Token 的权限范围。
const (
	// ScopeRead 允许 API Token 访问只读接口。
	ScopeRead = "read"
	// ScopeWrite 允许 API Token 访问写入接口，仍受用户自身权限限制。
	ScopeWrite = "write"
)

var errTokenNotAllowed = errs.New(errs.CodePermissionDenied, "API tokens cannot manage API tokens, passwords or sessions")

func (s *AuthService) authenticateAPIToken(ctx context.Context, token string) (auth.Identity, error) {
	now := s.clock.Now()
	row, err := s.store.Queries().GetActiveApiTokenUser(ctx, sqlc.GetActiveApiTokenUserParams{TokenHash: auth.HashToken(token), Now: ts(now)})
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Identity{}, errs.New(errs.CodeUnauthenticated, "invalid API token")
	}
	if err != nil {
		return auth.Identity{}, fmt.Errorf("load API token: %w", err)
	}
	if row.Status != "active" {
		return auth.Identity{}, errAccountDisabled
	}
	if !row.LastUsedAt.Valid || now.Sub(row.LastUsedAt.Time) > apiTokenTouchEvery {
		_ = s.store.Queries().TouchApiToken(ctx, sqlc.TouchApiTokenParams{ID: row.TokenID, At: ts(now)})
	}
	return auth.Identity{
		UserID: row.ID, Email: row.Email, IsSuperAdmin: row.IsSuperAdmin, MustChangePassword: row.MustChangePassword,
		TokenID: row.TokenID, Scopes: row.Scopes,
	}, nil
}

// CreateAPITokenInput 是 CreateAPIToken 的参数。
type CreateAPITokenInput struct {
	Name          string
	Scopes        []string
	ExpiresInDays int
}

// CreateAPIToken 为当前用户创建个人 API Token，返回记录与令牌（只在这里出现一次）。以 API Token 调用时拒绝。
func (s *AuthService) CreateAPIToken(ctx context.Context, id auth.Identity, in CreateAPITokenInput) (APITokenView, string, error) {
	if id.TokenID != "" {
		return APITokenView{}, "", errTokenNotAllowed
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 {
		return APITokenView{}, "", invalidArgument("name", errors.New("name must be 1-100 characters"))
	}
	if in.ExpiresInDays < 1 || in.ExpiresInDays > maxAPITokenDays {
		return APITokenView{}, "", invalidArgument("expires_in_days", fmt.Errorf("expires_in_days must be between 1 and %d", maxAPITokenDays))
	}
	scopes := []string{}
	for _, sc := range in.Scopes {
		if sc != ScopeRead && sc != ScopeWrite {
			return APITokenView{}, "", invalidArgument("scopes", errors.New("scopes must be read or write"))
		}
		if !slices.Contains(scopes, sc) {
			scopes = append(scopes, sc)
		}
	}
	if len(scopes) == 0 {
		return APITokenView{}, "", invalidArgument("scopes", errors.New("at least one scope is required"))
	}
	token, hash, err := auth.NewOpaqueToken(APITokenPrefix)
	if err != nil {
		return APITokenView{}, "", err
	}
	now := s.clock.Now()
	var rec sqlc.ApiToken
	err = s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		n, err := q.CountUserApiTokens(ctx, sqlc.CountUserApiTokensParams{UserID: id.UserID, Now: ts(now)})
		if err != nil {
			return err
		}
		if n >= maxAPITokensPerUser {
			return errs.New(errs.CodeQuotaExceeded, "too many API tokens").
				WithDetails(map[string]any{"limit": maxAPITokensPerUser, "quota": "api_tokens", "scope": "user"})
		}
		if rec, err = q.CreateApiToken(ctx, sqlc.CreateApiTokenParams{
			ID: ids.New(ids.APIToken), UserID: id.UserID, Name: in.Name, TokenHash: hash,
			Prefix: token[:min(len(token), len(APITokenPrefix)+4)], Last4: token[len(token)-4:], Scopes: scopes,
			ExpiresAt: ts(now.Add(time.Duration(in.ExpiresInDays) * 24 * time.Hour)),
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createMyAPIToken", ResourceType: "api_token", ResourceID: rec.ID,
			Params: map[string]any{"name": in.Name, "scopes": scopes, "expires_at": rec.ExpiresAt.Time},
		})
	})
	if err != nil {
		return APITokenView{}, "", fmt.Errorf("create API token: %w", err)
	}
	return newAPITokenView(rec), token, nil
}

// ListAPITokens 返回当前用户有效的 API Token。
func (s *AuthService) ListAPITokens(ctx context.Context, id auth.Identity) ([]APITokenView, error) {
	rows, err := s.store.Queries().ListUserApiTokens(ctx, sqlc.ListUserApiTokensParams{UserID: id.UserID, Now: ts(s.clock.Now())})
	if err != nil {
		return nil, err
	}
	return newAPITokenViews(rows), nil
}

// RevokeAPIToken 吊销当前用户的一个 API Token；不属于该用户时 NOT_FOUND。以 API Token 调用时拒绝。
func (s *AuthService) RevokeAPIToken(ctx context.Context, id auth.Identity, tokenID string) error {
	if id.TokenID != "" {
		return errTokenNotAllowed
	}
	var found bool
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		n, err := q.RevokeApiToken(ctx, sqlc.RevokeApiTokenParams{UserID: id.UserID, ID: tokenID})
		if err != nil || n == 0 {
			return err
		}
		found = true
		return s.audit.Record(ctx, q, audit.Entry{Action: "revokeMyAPIToken", ResourceType: "api_token", ResourceID: tokenID})
	})
	if err != nil {
		return fmt.Errorf("revoke API token %s: %w", tokenID, err)
	}
	if !found {
		return errs.NotFound("api token")
	}
	return nil
}
