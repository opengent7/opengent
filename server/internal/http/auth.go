package http

import (
	"context"
	"log/slog"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
)

// Authenticator 校验 Access Token 并返回调用者身份。
type Authenticator interface {
	Authenticate(ctx context.Context, accessToken string) (auth.Identity, error)
}

// allowedBeforePasswordChange 是"需要修改初始密码"的用户仍可调用的接口（需求文档 §6.2）。
var allowedBeforePasswordChange = map[string]bool{
	"GetMe": true, "ChangeMyPassword": true, "Logout": true,
}

// authenticate 对非公开接口校验 `Authorization: Bearer`，并把身份写入 request context。
func authenticate(authn Authenticator, ops map[string]operation) gen.StrictMiddlewareFunc {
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
