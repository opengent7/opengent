package service

import (
	"context"
	"errors"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type TenantAgentPackagePolicyView struct {
	domain.TenantAgentPackagePolicy
	PlatformCLISource           string
	TenantOverrideAllowed       bool
	EffectiveCLISource          string
	EffectiveCompatibleFallback bool
	Effective                   bool
}

func (s *CatalogService) tenantPolicyView(platform domain.AgentPackageSettings, p domain.TenantAgentPackagePolicy) TenantAgentPackagePolicyView {
	src := domain.EffectiveAgentCLISource(platform, p)
	return TenantAgentPackagePolicyView{
		TenantAgentPackagePolicy: p, PlatformCLISource: platform.CLISource, TenantOverrideAllowed: platform.AllowTenantOverride,
		EffectiveCLISource: src, EffectiveCompatibleFallback: domain.EffectiveCompatibleFallback(platform, p),
		Effective: src != domain.AgentCLISourcePackage || s.artifactObjects != nil,
	}
}

func loadAgentPackagePolicies(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.AgentPackageSettings, domain.TenantAgentPackagePolicy, error) {
	return readAgentPackagePolicies(ctx, q, tenantID, q.GetTenantAgentPackagePolicy)
}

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
