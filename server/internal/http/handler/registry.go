package handler

import (
	"context"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

type RegistryService interface {
	IssueToken(ctx context.Context, in service.RegistryTokenRequest) (*service.RegistryToken, error)
}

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
