package service

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// T3CODE_ 前缀默认保留，仅超级管理员可从候选集放行，租户不可放宽。

func secretEnvSettings(ctx context.Context, q *sqlc.Queries) (domain.SecretEnvSettings, error) {
	ps, err := q.GetPlatformSettings(ctx)
	if err != nil {
		return domain.SecretEnvSettings{}, err
	}
	return domain.ParseSecretEnvSettings(ps.SecretEnv)
}

func (s *PlatformService) GetSecretEnvSettings(ctx context.Context) (domain.SecretEnvSettings, error) {
	var out domain.SecretEnvSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		var err error
		out, err = secretEnvSettings(ctx, q)
		return err
	})
	if err != nil {
		return domain.SecretEnvSettings{}, fmt.Errorf("get secret env settings: %w", err)
	}
	return out, nil
}

func (s *PlatformService) UpdateSecretEnvSettings(ctx context.Context, in domain.SecretEnvSettings) (domain.SecretEnvSettings, error) {
	in, err := in.Normalize()
	if err != nil {
		return domain.SecretEnvSettings{}, errs.New(errs.CodeInvalidArgument, err.Error()).
			WithDetails(map[string]any{"field": "bindable_t3code_env_names", "candidates": domain.BindableT3EnvCandidates})
	}
	var out domain.SecretEnvSettings
	err = s.platformSession(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		cur, err := secretEnvSettings(ctx, q)
		if err != nil {
			return err
		}
		row, err := q.SetSecretEnvSettings(ctx, in.JSON())
		if err != nil {
			return err
		}
		if out, err = domain.ParseSecretEnvSettings(row.SecretEnv); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateSecretEnvSettings", ResourceType: "platform_settings", ResourceID: "secret_env",
			Params: map[string]any{
				"bindable_t3code_env_names": in.BindableT3CodeEnvNames, "previous": cur.BindableT3CodeEnvNames,
			},
		})
	})
	if err != nil {
		return domain.SecretEnvSettings{}, fmt.Errorf("update secret env settings: %w", err)
	}
	return out, nil
}
