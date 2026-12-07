package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
)

func (a *API) GetInstanceLogSettings(ctx context.Context, _ gen.GetInstanceLogSettingsRequestObject) (gen.GetInstanceLogSettingsResponseObject, error) {
	s, err := a.Platform.GetInstanceLogSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetInstanceLogSettings200JSONResponse{RedactSecrets: s.RedactSecrets}, nil
}

func (a *API) UpdateInstanceLogSettings(ctx context.Context, req gen.UpdateInstanceLogSettingsRequestObject) (gen.UpdateInstanceLogSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	s, err := a.Platform.UpdateInstanceLogSettings(ctx, domain.InstanceLogSettings{RedactSecrets: req.Body.RedactSecrets})
	if err != nil {
		return nil, err
	}
	return gen.UpdateInstanceLogSettings200JSONResponse{RedactSecrets: s.RedactSecrets}, nil
}
