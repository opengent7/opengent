package handler

import (
	"context"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) IssueRegistryToken(ctx context.Context, req gen.IssueRegistryTokenRequestObject) (gen.IssueRegistryTokenResponseObject, error) {
	tok, err := a.Registry.IssueToken(ctx, service.RegistryTokenRequest{
		Authorization: deref(req.Params.Authorization), Service: deref(req.Params.Service), Scopes: deref(req.Params.Scope),
	})
	if err != nil {
		return nil, err
	}
	return gen.IssueRegistryToken200JSONResponse{
		Token: tok.Token, AccessToken: tok.Token, ExpiresIn: tok.ExpiresIn, IssuedAt: tok.IssuedAt.UTC().Truncate(time.Second),
	}, nil
}
