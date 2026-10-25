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

// Authenticator 校验 Access Token 并返回调用者身份。
type Authenticator interface {
	// Authenticate 验证令牌并返回身份；失败时不得返回可用于授权的身份。
	Authenticate(ctx context.Context, accessToken string) (auth.Identity, error)
}

// allowedBeforePasswordChange 是"需要修改初始密码"的用户仍可调用的接口（需求文档 §6.2）。
var allowedBeforePasswordChange = map[string]bool{
	"GetMe": true, "ChangeMyPassword": true, "Logout": true,
}

// sessionOnlyOperations 只能以登录会话调用，个人 API Token 与服务账号 Key 不能调用（M5 A1、A2）：管理 Token、
// 服务账号、密码与登录会话，以及进入实例（成员私有，需求文档 §3.2）。Gateway 票据与端口预览票据绑定登录会话，
// 以 Token 调用返回 403，而不是让已认证的调用者收到 401（客户端会把 401 当作登录失效）。
var sessionOnlyOperations = map[string]bool{
	"CreateMyAPIToken": true, "RevokeMyAPIToken": true, "ChangeMyPassword": true, "Logout": true,
	"RevokeMySession": true, "CreateNativeAuthorization": true, "ConnectInstance": true,
	"CreateServiceAccount": true, "UpdateServiceAccount": true, "CreateServiceAccountKey": true,
	"RevokeServiceAccountKey": true, "CreateBreakGlassGrant": true, "ApproveBreakGlassGrant": true,
	"DenyBreakGlassGrant": true, "RevokeBreakGlassGrant": true, "ConnectBreakGlassGrant": true,
	"DeleteTenant": true, "CreateMcpConnection": true, "OpenInstanceIde": true,
	"CreateGatewayTicket": true, "OpenInstancePreview": true,
}

// RateLimiter 按键限流；拒绝时返回距离窗口重置的时长。
type RateLimiter interface {
	// Allow 返回是否放行及拒绝时的剩余等待时间。
	Allow(key string) (bool, time.Duration)
}

// authenticate 对非公开接口校验 `Authorization: Bearer`，并把身份写入 request context。
// serviceAccounts 为 nil 时不对服务账号限流。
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
				// 服务账号按账号单独限流（需求文档 §6.2）。
				if ok, retry := serviceAccounts.Allow(id.UserID); !ok {
					return nil, errs.New(errs.CodeRateLimited, "too many requests from this service account").
						WithDetails(map[string]any{"retry_after_seconds": int(math.Ceil(retry.Seconds()))})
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
