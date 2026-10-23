package handler

import (
	"context"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// RegistryService 是 handler 使用的平台仓库能力。
type RegistryService interface {
	IssueToken(ctx context.Context, in service.RegistryTokenRequest) (*service.RegistryToken, error)
}

// IssueRegistryToken 实现 Docker Registry v2 token 协议（自定义镜像 CI2）。机器人认证与权限计算在 service。
func (a *API) IssueRegistryToken(ctx context.Context, req gen.IssueRegistryTokenRequestObject) (gen.IssueRegistryTokenResponseObject, error) {
	in := service.RegistryTokenRequest{Authorization: deref(req.Params.Authorization), Service: deref(req.Params.Service)}
	if req.Params.Scope != nil {
		in.Scopes = *req.Params.Scope
	}
	tok, err := a.Registry.IssueToken(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.IssueRegistryToken200JSONResponse{
		Token: tok.Token, AccessToken: tok.Token, ExpiresIn: tok.ExpiresIn, IssuedAt: tok.IssuedAt.UTC().Truncate(time.Second),
	}, nil
}
