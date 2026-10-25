package service

import (
	"context"
	"errors"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 租户的 Agent 制品策略（待确认第 243、249、250 项，plan-execution-runtime.md 6.1）：租户管理员在平台允许时覆盖 Agent CLI
// 来源、允许成员为自己的实例选择版本、覆盖"不兼容时回退到通道中兼容的版本"。默认值保持已确认的行为。

// TenantAgentPackagePolicyView 是租户策略与平台设置、实际生效的值。
type TenantAgentPackagePolicyView struct {
	domain.TenantAgentPackagePolicy
	PlatformCLISource           string
	TenantOverrideAllowed       bool
	EffectiveCLISource          string
	EffectiveCompatibleFallback bool
	// Effective 为 false 表示实际来源为 package 却不起作用（部署没有配置对象存储）。
	Effective bool
}

func (s *CatalogService) tenantPolicyView(platform domain.AgentPackageSettings, p domain.TenantAgentPackagePolicy) TenantAgentPackagePolicyView {
	src := domain.EffectiveAgentCLISource(platform, p)
	return TenantAgentPackagePolicyView{
		TenantAgentPackagePolicy: p, PlatformCLISource: platform.CLISource, TenantOverrideAllowed: platform.AllowTenantOverride,
		EffectiveCLISource: src, EffectiveCompatibleFallback: domain.EffectiveCompatibleFallback(platform, p),
		Effective: src != domain.AgentCLISourcePackage || s.artifactObjects != nil,
	}
}

// loadAgentPackagePolicies 读取平台设置与租户策略。
func loadAgentPackagePolicies(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.AgentPackageSettings, domain.TenantAgentPackagePolicy, error) {
	return readAgentPackagePolicies(ctx, q, tenantID, q.GetTenantAgentPackagePolicy)
}

// readAgentPackagePolicies 读取平台设置，再用 tenantPolicy 读取租户策略（修改时为加行锁的读取）。
func readAgentPackagePolicies(ctx context.Context, q *sqlc.Queries, tenantID string,
	tenantPolicy func(context.Context, string) ([]byte, error),
) (domain.AgentPackageSettings, domain.TenantAgentPackagePolicy, error) {
	raw, err := q.GetAgentPackageSettings(ctx)
	if err != nil {
		return domain.AgentPackageSettings{}, domain.TenantAgentPackagePolicy{}, err
	}
	platform, err := domain.ParseAgentPackageSettings(raw)
	if err != nil {
		return platform, domain.TenantAgentPackagePolicy{}, err
	}
	raw, err = tenantPolicy(ctx, tenantID)
	if err != nil {
		return platform, domain.TenantAgentPackagePolicy{}, err
	}
	tenant, err := domain.ParseTenantAgentPackagePolicy(raw)
	return platform, tenant, err
}

// GetTenantAgentPackagePolicy 返回当前租户的 Agent 制品策略（租户管理员）。
func (s *CatalogService) GetTenantAgentPackagePolicy(ctx context.Context) (TenantAgentPackagePolicyView, error) {
	var out TenantAgentPackagePolicyView
	err := s.tenantAgents(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		platform, tenant, err := loadAgentPackagePolicies(ctx, q, tenantID)
		if err != nil {
			return err
		}
		out = s.tenantPolicyView(platform, tenant)
		return nil
	})
	return out, err
}

// UpdateTenantAgentPackagePolicy 修改当前租户的 Agent 制品策略（租户管理员，省略的字段不修改，写审计）。平台不允许覆盖时不能
// 把 Agent CLI 来源改为 image / package（INVALID_STATE，details.reason=tenant_override_not_allowed）。
func (s *CatalogService) UpdateTenantAgentPackagePolicy(ctx context.Context, in domain.TenantAgentPackagePolicyUpdate) (TenantAgentPackagePolicyView, error) {
	var out TenantAgentPackagePolicyView
	err := s.tenantAgents(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		platform, prev, err := readAgentPackagePolicies(ctx, q, tenantID, q.LockTenantAgentPackagePolicy)
		if err != nil {
			return err
		}
		next := in.Apply(prev)
		if err := next.Validate(); err != nil {
			field := "cli_source"
			if errors.Is(err, domain.ErrInvalidTenantCompatibleFallback) {
				field = "compatible_fallback"
			}
			return invalidArgument(field, err)
		}
		switch err := next.CheckChange(prev, platform, s.artifactObjects != nil); {
		case errors.Is(err, domain.ErrTenantAgentCLISourceNotOverridable):
			return errs.Wrap(errs.CodeInvalidState, err.Error(), err).
				WithDetails(map[string]any{"field": "cli_source", "reason": "tenant_override_not_allowed"})
		case errors.Is(err, domain.ErrAgentPackagesNeedObjectStorage):
			return errs.Wrap(errs.CodeObjectStorageNotConfigured, "object storage is not configured; agent packages need it", err).
				WithDetails(map[string]any{"field": "cli_source"})
		case err != nil:
			return err
		}
		if err := q.SetTenantAgentPackagePolicy(ctx, sqlc.SetTenantAgentPackagePolicyParams{ID: tenantID, AgentPackagePolicy: next.JSON()}); err != nil {
			return err
		}
		out = s.tenantPolicyView(platform, next)
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateTenantAgentPackagePolicy", ResourceType: "tenant", ResourceID: tenantID,
			Params: map[string]any{
				"cli_source": next.CLISource, "member_version_choice": next.MemberVersionChoice, "compatible_fallback": next.CompatibleFallback,
				"previous": map[string]any{
					"cli_source": prev.CLISource, "member_version_choice": prev.MemberVersionChoice, "compatible_fallback": prev.CompatibleFallback,
				},
			},
		})
	})
	return out, err
}
