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

// 平台放行的 T3CODE_ 密钥变量名（待确认第 46 项，产品负责人 2026-10-24）：T3CODE_ 前缀默认保留，超级管理员只能从
// domain.BindableT3EnvCandidates 中放行。设置只在平台一级（它改变的是 T3 自身的行为），租户不能再放宽。

// secretEnvSettings 读取平台的密钥环境变量设置（platform_settings 没有租户 RLS，任何作用域都能读取）。
func secretEnvSettings(ctx context.Context, q *sqlc.Queries) (domain.SecretEnvSettings, error) {
	ps, err := q.GetPlatformSettings(ctx)
	if err != nil {
		return domain.SecretEnvSettings{}, err
	}
	return domain.ParseSecretEnvSettings(ps.SecretEnv)
}

// GetSecretEnvSettings 返回平台放行的 T3CODE_ 变量名（超级管理员）。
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

// UpdateSecretEnvSettings 整体替换平台放行的 T3CODE_ 变量名（超级管理员），写审计。撤销放行后已有的密钥不能再绑定，
// 已绑定的在实例启动时跳过（instanceSecrets）。
func (s *PlatformService) UpdateSecretEnvSettings(ctx context.Context, in domain.SecretEnvSettings) (domain.SecretEnvSettings, error) {
	in, err := in.Normalize()
	if err != nil {
		return domain.SecretEnvSettings{}, errs.New(errs.CodeInvalidArgument, err.Error()).
			WithDetails(map[string]any{"field": "bindable_t3code_env_names", "candidates": domain.BindableT3EnvCandidates})
	}
	var out domain.SecretEnvSettings
	err = s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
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
