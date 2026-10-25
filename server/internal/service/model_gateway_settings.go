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

// 模型网关的平台设置（产品负责人 2026-10-24，D-084 第 148、150、152、155 项）：新租户的虚拟 Key 默认值、个人 API Token 能否
// 管理模型 Key、虚拟 Key 推理请求审计与推理强度的取舍方向。默认值保持开关出现之前的行为。

// modelGatewaySettings 读取模型网关的平台设置（platform_settings 没有租户 RLS，任何作用域都能读取）。保存的 JSON 无法解析时
// 返回默认值（与开关出现之前相同），不让一份损坏的设置拒绝推理请求。
func modelGatewaySettings(ctx context.Context, q *sqlc.Queries) (domain.ModelGatewaySettings, error) {
	raw, err := q.GetModelGatewaySettings(ctx)
	if err != nil {
		return domain.ModelGatewaySettings{}, err
	}
	s, _ := domain.ParseModelGatewaySettings(raw) // 解析失败时已是默认值
	return s, nil
}

// GetModelGatewaySettings 返回模型网关的平台设置（超级管理员）。
func (s *PlatformService) GetModelGatewaySettings(ctx context.Context) (domain.ModelGatewaySettings, error) {
	var out domain.ModelGatewaySettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		var err error
		out, err = modelGatewaySettings(ctx, q)
		return err
	})
	if err != nil {
		return domain.ModelGatewaySettings{}, fmt.Errorf("get model gateway settings: %w", err)
	}
	return out, nil
}

// ModelGatewaySettingsUpdate 是模型网关平台设置的修改，nil 的项保持当前值。
type ModelGatewaySettingsUpdate struct {
	NewTenantAllowModelVirtualKeys, PersonalTokensManageModelKeys, AuditVirtualKeyRequests *bool
	EffortRounding                                                                         *string
}

// UpdateModelGatewaySettings 修改模型网关的平台设置（超级管理员），写审计 updateModelGatewaySettings（参数为修改前后的取值）。
func (s *PlatformService) UpdateModelGatewaySettings(ctx context.Context, in ModelGatewaySettingsUpdate) (domain.ModelGatewaySettings, error) {
	var out domain.ModelGatewaySettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		// 省略的字段保持当前值：加行锁后读取（第 330 项）。
		if err := q.LockPlatformSettings(ctx); err != nil {
			return err
		}
		cur, err := modelGatewaySettings(ctx, q)
		if err != nil {
			return err
		}
		next := cur
		for _, f := range []struct {
			in  *bool
			dst *bool
		}{
			{in.NewTenantAllowModelVirtualKeys, &next.NewTenantAllowModelVirtualKeys},
			{in.PersonalTokensManageModelKeys, &next.PersonalTokensManageModelKeys},
			{in.AuditVirtualKeyRequests, &next.AuditVirtualKeyRequests},
		} {
			if f.in != nil {
				*f.dst = *f.in
			}
		}
		if in.EffortRounding != nil {
			next.EffortRounding = *in.EffortRounding
		}
		if err := next.Validate(); err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "effort_rounding"})
		}
		raw, err := q.SetModelGatewaySettings(ctx, next.JSON())
		if err != nil {
			return err
		}
		if out, err = domain.ParseModelGatewaySettings(raw); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewaySettings", ResourceType: "platform_settings", ResourceID: "model_gateway",
			Params: map[string]any{"settings": next, "previous": cur},
		})
	})
	if err != nil {
		return domain.ModelGatewaySettings{}, fmt.Errorf("update model gateway settings: %w", err)
	}
	return out, nil
}
