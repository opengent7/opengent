// Package handler 实现 OpenAPI 生成的 StrictServerInterface。
//
// handler 只做参数到服务调用的转换与响应映射，业务判断在 service 层（AGENTS.md §3.2）。
package handler

import (
	"context"
	"time"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// Pinger 用于健康检查。
type Pinger interface {
	Ping(ctx context.Context) error
}

// AuthService 是认证相关接口依赖的用例（*service.AuthService 满足该接口）。
type AuthService interface {
	Login(ctx context.Context, in service.LoginInput) (*service.Tokens, error)
	Refresh(ctx context.Context, refreshToken string) (*service.Tokens, error)
	Logout(ctx context.Context, refreshToken string) error
	ChangePassword(ctx context.Context, id auth.Identity, current, next string) error
	ListSessions(ctx context.Context, id auth.Identity) ([]service.Session, error)
	RevokeSession(ctx context.Context, id auth.Identity, sessionID string) error
}

// MeService 是当前用户视图依赖的用例（*service.MeService 满足该接口）。
type MeService interface {
	Get(ctx context.Context, id auth.Identity) (*service.Me, error)
}

// API 是平台 API 的实现。
type API struct {
	DB   Pinger
	Auth AuthService
	Me   MeService
	// Clock 用于计算令牌剩余有效期。
	Clock interface{ Now() time.Time }
}

var _ gen.StrictServerInterface = (*API)(nil)

// GetHealth 返回服务健康状态；数据库不可达时返回 UNAVAILABLE。
func (a *API) GetHealth(ctx context.Context, _ gen.GetHealthRequestObject) (gen.GetHealthResponseObject, error) {
	if err := a.DB.Ping(ctx); err != nil {
		return nil, errs.Wrap(errs.CodeUnavailable, "database unavailable", err)
	}
	return gen.GetHealth200JSONResponse{Status: "ok"}, nil
}

// identity 返回认证中间件写入的调用者身份。
func identity(ctx context.Context) (auth.Identity, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return auth.Identity{}, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	return id, nil
}

var errInvalidBody = errs.New(errs.CodeInvalidArgument, "request body is required")
