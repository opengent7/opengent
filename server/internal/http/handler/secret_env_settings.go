package handler

import (
	"context"
	"slices"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
)

// GetSecretEnvSettings 返回平台放行的 T3CODE_ 密钥变量名（待确认第 46 项）。
func (a *API) GetSecretEnvSettings(ctx context.Context, _ gen.GetSecretEnvSettingsRequestObject) (gen.GetSecretEnvSettingsResponseObject, error) {
	s, err := a.Platform.GetSecretEnvSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetSecretEnvSettings200JSONResponse(secretEnvSettingsDTO(s)), nil
}

// UpdateSecretEnvSettings 修改平台放行的 T3CODE_ 密钥变量名。
func (a *API) UpdateSecretEnvSettings(ctx context.Context, req gen.UpdateSecretEnvSettingsRequestObject) (gen.UpdateSecretEnvSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	s, err := a.Platform.UpdateSecretEnvSettings(ctx, domain.SecretEnvSettings{BindableT3CodeEnvNames: req.Body.BindableT3codeEnvNames})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSecretEnvSettings200JSONResponse(secretEnvSettingsDTO(s)), nil
}

func secretEnvSettingsDTO(s domain.SecretEnvSettings) gen.SecretEnvSettings {
	names := s.BindableT3CodeEnvNames
	if names == nil {
		names = []string{}
	}
	return gen.SecretEnvSettings{BindableT3codeEnvNames: names, Candidates: slices.Clone(domain.BindableT3EnvCandidates)}
}
