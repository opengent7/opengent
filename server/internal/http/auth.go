package http

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
)

type Authenticator interface {
	Authenticate(ctx context.Context, accessToken string) (auth.Identity, error)
}

var allowedBeforePasswordChange = map[string]bool{
	"GetMe": true, "ChangeMyPassword": true, "Logout": true,
}

// 仅限登录会话：Token/服务账号调用返回 403 而非 401，避免客户端误判登录失效。
var sessionOnlyOperations = map[string]bool{
	"ListMySessions": true, "ListMyAPITokens": true,
	"CreateMyAPIToken": true, "RevokeMyAPIToken": true, "ChangeMyPassword": true, "Logout": true,
	"RevokeMySession": true, "CreateNativeAuthorization": true, "ConnectInstance": true,
	"RevokeInstanceSessions": true,
	"CreateServiceAccount":   true, "UpdateServiceAccount": true, "CreateServiceAccountKey": true,
	"RevokeServiceAccountKey": true, "CreateBreakGlassGrant": true, "ApproveBreakGlassGrant": true,
	"DenyBreakGlassGrant": true, "RevokeBreakGlassGrant": true, "ConnectBreakGlassGrant": true,
	"CreateTenant": true, "DeleteTenant": true, "UpdatePlan": true,
	"UpdateSystemSettings": true, "UpdateSecretEnvSettings": true, "UpdateInstanceLogSettings": true,
	"UpdateTenantMember": true, "PutTenantSSO": true, "TestTenantSSO": true, "SetTenantSecurityPolicy": true,
	"CreateMcpConnection": true, "OpenInstanceIde": true,
	"CreateGatewayTicket": true, "OpenInstancePreview": true, "CreateInstanceShare": true,
}

type RateLimiter interface {
	Allow(key string) (bool, time.Duration)
}

func authenticate(authn Authenticator, serviceAccounts RateLimiter, ops map[string]operation) gen.StrictMiddlewareFunc {
	return func(next gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
		if ops[operationID].public {
			return next
		}
		return func(c *gin.Context, req any) (any, error) {
			token, ok := bearerToken(c.GetHeader("Authorization"))
			if !ok || authn == nil {
				return nil, errs.New(errs.CodeUnauthenticated, "authentication required")
			}
			id, err := authn.Authenticate(c.Request.Context(), token)
			if err != nil {
				return nil, err
			}
			if id.MustChangePassword && !allowedBeforePasswordChange[operationID] {
				return nil, errs.New(errs.CodePasswordChangeRequired, "password change required")
			}
			if id.IsServiceAccount() && serviceAccounts != nil {
				if ok, retry := serviceAccounts.Allow(id.UserID); !ok {
					return nil, errs.New(errs.CodeRateLimited, "too many requests from this service account").
						WithDetails(map[string]any{"retry_after_seconds": max(int(math.Ceil(retry.Seconds())), 1)})
				}
			}
			if id.TokenID != "" {
				if sessionOnlyOperations[operationID] {
					return nil, errs.New(errs.CodePermissionDenied, "this operation requires a signed-in session, not an API token")
				}
				if ops[operationID].write && !id.HasScope("write") {
					return nil, errs.New(errs.CodePermissionDenied, "the API token lacks the write scope").
						WithDetails(map[string]any{"scope": "write"})
				}
				if !ops[operationID].write && !id.HasScope("read") {
					return nil, errs.New(errs.CodePermissionDenied, "the API token lacks the read scope").
						WithDetails(map[string]any{"scope": "read"})
				}
			}
			ctx := auth.WithIdentity(c.Request.Context(), id)
			c.Request = c.Request.WithContext(logx.With(ctx, slog.String("user_id", id.UserID)))
			return next(c, req)
		}
	}
}

func bearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}
