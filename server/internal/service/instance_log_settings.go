package service

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// instanceLogSettings 读取平台的实例日志设置（platform_settings 没有租户 RLS，任何作用域都能读取）。
func instanceLogSettings(ctx context.Context, q *sqlc.Queries) (domain.InstanceLogSettings, error) {
	ps, err := q.GetPlatformSettings(ctx)
	if err != nil {
		return domain.InstanceLogSettings{}, err
	}
	return domain.ParseInstanceLogSettings(ps.InstanceLogs)
}

// GetInstanceLogSettings 返回实例日志设置（超级管理员，第 228 项）。
func (s *PlatformService) GetInstanceLogSettings(ctx context.Context) (domain.InstanceLogSettings, error) {
	var out domain.InstanceLogSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		var err error
		out, err = instanceLogSettings(ctx, q)
		return err
	})
	if err != nil {
		return domain.InstanceLogSettings{}, fmt.Errorf("get instance log settings: %w", err)
	}
	return out, nil
}

// UpdateInstanceLogSettings 整体替换实例日志设置（超级管理员），写审计；下一次读取实例日志即生效。
func (s *PlatformService) UpdateInstanceLogSettings(ctx context.Context, in domain.InstanceLogSettings) (domain.InstanceLogSettings, error) {
	var out domain.InstanceLogSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		cur, err := instanceLogSettings(ctx, q)
		if err != nil {
			return err
		}
		row, err := q.SetInstanceLogSettings(ctx, in.JSON())
		if err != nil {
			return err
		}
		if out, err = domain.ParseInstanceLogSettings(row.InstanceLogs); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateInstanceLogSettings", ResourceType: "platform_settings", ResourceID: "instance_logs",
			Params: map[string]any{"redact_secrets": in.RedactSecrets, "previous": cur.RedactSecrets},
		})
	})
	if err != nil {
		return domain.InstanceLogSettings{}, fmt.Errorf("update instance log settings: %w", err)
	}
	return out, nil
}
