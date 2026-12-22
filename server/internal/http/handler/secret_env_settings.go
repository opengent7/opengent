package handler

import (
	"context"
	"slices"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
)

func (a *API) GetSecretEnvSettings(ctx context.Context, _ gen.GetSecretEnvSettingsRequestObject) (gen.GetSecretEnvSettingsResponseObject, error) {
	s, err := a.Platform.GetSecretEnvSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetSecretEnvSettings200JSONResponse(secretEnvSettingsDTO(s)), nil
}

func (a *API) UpdateSecretEnvSettings(ctx context.Context, req gen.UpdateSecretEnvSettingsRequestObject) (gen.UpdateSecretEnvSettingsResponseObject, error) {
	s, err := requireBody(req.Body, func(b *gen.UpdateSecretEnvSettingsJSONRequestBody) (domain.SecretEnvSettings, error) { //nolint:staticcheck // deprecated OpenAPI endpoint kept for backward compatibility
		return a.Platform.UpdateSecretEnvSettings(ctx, domain.SecretEnvSettings{BindableT3CodeEnvNames: b.BindableT3codeEnvNames})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSecretEnvSettings200JSONResponse(secretEnvSettingsDTO(s)), nil
}

func secretEnvSettingsDTO(s domain.SecretEnvSettings) gen.SecretEnvSettings {
	return gen.SecretEnvSettings{BindableT3codeEnvNames: nonNil(s.BindableT3CodeEnvNames), Candidates: slices.Clone(domain.BindableT3EnvCandidates)}
}
