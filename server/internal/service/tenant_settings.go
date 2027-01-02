package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type SecurityPolicyOptions struct {
	AllowMCP, InstanceGateway, AllowModelVirtualKeys       *bool
	ModelVirtualKeyMaxTTLDays                              *int
	Switches                                               RuntimeSwitchOptions
	SandboxUpgradeApply                                    *string
	ModelKeyIssuers                                        *string
	ModelKeyMemberLimit                                    *int
	ModelKeyProjectAdminsLoosen                            *bool
	ContinuationModelMismatch                              *string
	ModelGatewayRestartChanges                             *string
	HideTenantEgressRules, TargetsRequireProjectMembership *bool
	RecordBackendCost                                      *bool
	ModelGatewayLoopGuard                                  *bool
	ModelGatewayStreamContinuation                         *bool
	ModelGatewayPIIMasking                                 *bool
	ModelGatewayPIIConfig                                  *domain.PIIMaskingConfig
	ModelGatewayContentRouting                             *bool
	ModelGatewayAutoGroups                                 *bool
	ModelGatewayAutoGroupMinProviders                      *int
	ModelGatewayAutoGroupStrategy                          *string
	ModelGatewayDefaultModels                              *domain.ModelGatewayDefaultModels
	AllowPersonalProviderLogin                             *bool
	PersonalLoginDrivers                                   *[]string
	AllowMemberProviderRequests                            *bool
	ModelGatewayBodyCapture                                *bool
	EvalBodyCapture                                        *bool
	ModelGatewayPIIAuditRecords                            *bool
	ModelGatewayUpstreamErrorEcho                          *bool
	ModelGatewayPolicySystemPrompt                         *bool
	ModelGatewayPolicyRegex                                *bool
	ModelGatewayProviderPlugins                            *bool
	ModelGatewaySubscriptionProviders                      *bool
	SubscriptionPluginApprovals                            *[]domain.SubscriptionPluginApproval
	SkillScanHighAction                                    *string
	MCPStdioScanHighAction                                 *string
}

func (o SecurityPolicyOptions) applyModelGatewayD129Switches(ctx context.Context, q *sqlc.Queries, cur domain.ModelGatewayD129Switches, actorID string, now time.Time, params map[string]any) (domain.ModelGatewayD129Switches, domain.ModelGatewaySettings, error) {
	out := cur
	touched := false
	for _, f := range []struct {
		in  *bool
		dst *bool
	}{
		{o.ModelGatewayBodyCapture, &out.ModelGatewayBodyCapture},
		{o.EvalBodyCapture, &out.EvalBodyCapture},
		{o.ModelGatewayPIIAuditRecords, &out.ModelGatewayPIIAuditRecords},
		{o.ModelGatewayUpstreamErrorEcho, &out.ModelGatewayUpstreamErrorEcho},
		{o.ModelGatewayPolicySystemPrompt, &out.ModelGatewayPolicySystemPrompt},
		{o.ModelGatewayPolicyRegex, &out.ModelGatewayPolicyRegex},
		{o.ModelGatewayProviderPlugins, &out.ModelGatewayProviderPlugins},
		{o.ModelGatewaySubscriptionProviders, &out.ModelGatewaySubscriptionProviders},
	} {
		if f.in != nil {
			*f.dst = *f.in
			touched = true
		}
	}
	plat, err := modelGatewaySettings(ctx, q)
	if err != nil {
		return cur, domain.ModelGatewaySettings{}, err
	}
	if touched {
		if field, err := domain.ValidateTenantModelGatewayD129AgainstPlatform(plat, cur, out); err != nil {
			return cur, plat, errs.New(errs.CodeInvalidState, err.Error()).WithDetails(map[string]any{"field": field})
		}
	}
	if o.SubscriptionPluginApprovals != nil {
		norm, verr := domain.NormalizeSubscriptionPluginApprovals(*o.SubscriptionPluginApprovals, actorID, now)
		if verr != nil {
			return cur, plat, invalidArgument("subscription_plugin_approvals", verr)
		}
		prevKeys := make(map[string]domain.SubscriptionPluginApproval, len(cur.SubscriptionPluginApprovals))
		for _, prev := range cur.SubscriptionPluginApprovals {
			prevKeys[strings.ToLower(prev.Spec)+"\x00"+prev.Integrity] = prev
		}
		addingNew := false
		for i, ap := range norm {
			k := strings.ToLower(ap.Spec) + "\x00" + ap.Integrity
			if prev, existed := prevKeys[k]; existed {
				norm[i].TosAckActor = prev.TosAckActor
				norm[i].ApprovedAt = prev.ApprovedAt
			} else {
				addingNew = true
			}
		}
		if addingNew {
			if !plat.AllowProviderPlugins || !plat.AllowTenantSubscriptionPluginApproval {
				return cur, plat, errs.New(errs.CodeInvalidState, "tenant subscription plugin approval requires platform allow_provider_plugins and allow_tenant_subscription_plugin_approval enabled").
					WithDetails(map[string]any{"field": "subscription_plugin_approvals"})
			}
			if !out.ModelGatewayProviderPlugins {
				return cur, plat, errs.New(errs.CodeInvalidState, "subscription_plugin_approvals requires model_gateway_provider_plugins enabled for this tenant").
					WithDetails(map[string]any{"field": "subscription_plugin_approvals"})
			}
		}
		out.SubscriptionPluginApprovals = norm
	}
	if out.SubscriptionPluginApprovals == nil {
		out.SubscriptionPluginApprovals = []domain.SubscriptionPluginApproval{}
	}
	params["model_gateway_body_capture"] = out.ModelGatewayBodyCapture
	params["eval_body_capture"] = out.EvalBodyCapture
	params["model_gateway_pii_audit_records"] = out.ModelGatewayPIIAuditRecords
	params["model_gateway_upstream_error_echo"] = out.ModelGatewayUpstreamErrorEcho
	params["model_gateway_policy_system_prompt"] = out.ModelGatewayPolicySystemPrompt
	params["model_gateway_policy_regex"] = out.ModelGatewayPolicyRegex
	params["model_gateway_provider_plugins"] = out.ModelGatewayProviderPlugins
	params["model_gateway_subscription_providers"] = out.ModelGatewaySubscriptionProviders
	params["subscription_plugin_approvals_count"] = len(out.SubscriptionPluginApprovals)
	return out, plat, nil
}

func (o SecurityPolicyOptions) applyProviderPolicySwitches(ctx context.Context, q *sqlc.Queries, cur domain.ProviderPolicySwitches, params map[string]any) (domain.ProviderPolicySwitches, error) {
	out := cur
	if o.AllowMemberProviderRequests != nil {
		out.AllowMemberProviderRequests = *o.AllowMemberProviderRequests
	}
	personalTouched := false
	if o.AllowPersonalProviderLogin != nil {
		out.AllowPersonalProviderLogin = *o.AllowPersonalProviderLogin
		if out.AllowPersonalProviderLogin && !cur.AllowPersonalProviderLogin {
			personalTouched = true
		}
		if !out.AllowPersonalProviderLogin {
			out.PersonalLoginDrivers = []string{}
		}
	}
	if o.PersonalLoginDrivers != nil {
		validated, err := domain.ValidatePersonalLoginDrivers(*o.PersonalLoginDrivers)
		if err != nil {
			return cur, invalidArgument("personal_login_drivers", err)
		}
		if out.AllowPersonalProviderLogin {
			for _, d := range validated {
				if !slices.Contains(cur.PersonalLoginDrivers, d) {
					personalTouched = true
					break
				}
			}
			out.PersonalLoginDrivers = validated
		} else {
			out.PersonalLoginDrivers = []string{}
		}
	}
	if personalTouched {
		plat, err := loadPlatformProviderPolicy(ctx, q)
		if err != nil {
			return cur, err
		}
		if err := domain.ValidateTenantPersonalLoginAgainstPlatform(plat, out); err != nil {
			if errors.Is(err, domain.ErrPersonalLoginPlatformDisabled) || errors.Is(err, domain.ErrPersonalLoginDriverNotAllowed) {
				return cur, errs.New(errs.CodeInvalidState, err.Error())
			}
			return cur, invalidArgument("personal_login_drivers", err)
		}
	}
	if out.PersonalLoginDrivers == nil {
		out.PersonalLoginDrivers = []string{}
	}
	params["allow_personal_provider_login"] = out.AllowPersonalProviderLogin
	params["personal_login_drivers"] = out.PersonalLoginDrivers
	params["allow_member_provider_requests"] = out.AllowMemberProviderRequests
	return out, nil
}

func (o SecurityPolicyOptions) applyModelGatewayPIIConfig(cur *domain.PIIMaskingConfig, params map[string]any) (*domain.PIIMaskingConfig, error) {
	out := cur
	if o.ModelGatewayPIIConfig != nil {
		normPII, err := o.ModelGatewayPIIConfig.NormalizeAndValidate()
		if err != nil {
			return cur, invalidArgument("model_gateway_pii_config", err)
		}
		out = normPII
	}
	if out != nil {
		params["model_gateway_pii_config_emails"] = out.EmailsEnabled()
		params["model_gateway_pii_config_phones"] = out.PhonesEnabled()
		params["model_gateway_pii_config_ips"] = out.IPsEnabled()
		params["model_gateway_pii_config_secrets"] = out.SecretsEnabled()
		params["model_gateway_pii_config_credit_cards"] = out.CreditCardsEnabled()
		params["model_gateway_pii_config_national_ids"] = out.NationalIDsEnabled()
		params["model_gateway_pii_config_custom_terms_count"] = len(out.CustomTerms)
		params["model_gateway_pii_config_allowlist_terms_count"] = len(out.AllowlistTerms)
	}
	return out, nil
}

func (o SecurityPolicyOptions) applyModelGatewayRoutingDefaults(cur domain.ModelGatewayRoutingDefaults, params map[string]any) (domain.ModelGatewayRoutingDefaults, error) {
	out := cur
	if o.ModelGatewayAutoGroups != nil {
		out.ModelGatewayAutoGroups = *o.ModelGatewayAutoGroups
	}
	if o.ModelGatewayAutoGroupMinProviders != nil {
		if *o.ModelGatewayAutoGroupMinProviders < 1 || *o.ModelGatewayAutoGroupMinProviders > domain.MaxAutoGroupMinProviders {
			return cur, invalidArgument("model_gateway_auto_group_min_providers", domain.ErrInvalidAutoGroupMinProvs)
		}
		out.ModelGatewayAutoGroupMinProviders = *o.ModelGatewayAutoGroupMinProviders
	}
	if o.ModelGatewayAutoGroupStrategy != nil {
		if *o.ModelGatewayAutoGroupStrategy == "" {
			return cur, invalidArgument("model_gateway_auto_group_strategy", domain.ErrInvalidAutoGroupStrategy)
		}
		out.ModelGatewayAutoGroupStrategy = *o.ModelGatewayAutoGroupStrategy
	}
	if o.ModelGatewayDefaultModels != nil {
		norm, err := o.ModelGatewayDefaultModels.NormalizeAndValidate()
		if err != nil {
			return cur, invalidArgument("model_gateway_default_models", err)
		}
		out.ModelGatewayDefaultModels = norm
	}
	if err := out.Validate(); err != nil {
		field := "model_gateway_auto_group_strategy"
		if errors.Is(err, domain.ErrInvalidAutoGroupMinProvs) {
			field = "model_gateway_auto_group_min_providers"
		}
		return cur, invalidArgument(field, err)
	}
	params["model_gateway_auto_groups"] = out.ModelGatewayAutoGroups
	params["model_gateway_auto_group_min_providers"] = out.ModelGatewayAutoGroupMinProviders
	params["model_gateway_auto_group_strategy"] = out.ModelGatewayAutoGroupStrategy
	params["model_gateway_default_models"] = out.ModelGatewayDefaultModels
	return out, nil
}

func (o SecurityPolicyOptions) applyVisibilitySwitches(cur domain.VisibilitySwitches, params map[string]any) domain.VisibilitySwitches {
	out := cur
	if o.HideTenantEgressRules != nil {
		out.HideTenantEgressRules = *o.HideTenantEgressRules
	}
	if o.TargetsRequireProjectMembership != nil {
		out.TargetsRequireProjectMembership = *o.TargetsRequireProjectMembership
	}
	params["hide_tenant_egress_rules"] = out.HideTenantEgressRules
	params["targets_require_project_membership"] = out.TargetsRequireProjectMembership
	return out
}

func (o SecurityPolicyOptions) applyModelKeySwitches(cur domain.ModelKeySwitches, params map[string]any) (domain.ModelKeySwitches, error) {
	out := cur
	if o.ModelKeyIssuers != nil {
		out.ModelVirtualKeyIssuers = *o.ModelKeyIssuers
	}
	if o.ModelKeyMemberLimit != nil {
		if *o.ModelKeyMemberLimit < 1 {
			return cur, invalidArgument("model_virtual_key_member_limit", fmt.Errorf("%w: model_virtual_key_member_limit must be between 1 and %d",
				domain.ErrInvalidModelKeySwitch, domain.MaxVirtualKeyMemberLimit))
		}
		out.ModelVirtualKeyMemberLimit = *o.ModelKeyMemberLimit
	}
	if o.ModelKeyProjectAdminsLoosen != nil {
		out.ModelVirtualKeyProjectAdminsLoosen = *o.ModelKeyProjectAdminsLoosen
	}
	if err := out.Validate(); err != nil {
		return cur, invalidArgument(domain.ModelKeySwitchField(err), err)
	}
	params["model_virtual_key_issuers"], params["model_virtual_key_member_limit"] = out.ModelVirtualKeyIssuers, out.ModelVirtualKeyMemberLimit
	params["model_virtual_key_project_admins_loosen"] = out.ModelVirtualKeyProjectAdminsLoosen
	return out, nil
}

func (o SecurityPolicyOptions) applyContinuationSwitches(cur domain.ModelContinuationSwitches, params map[string]any) (domain.ModelContinuationSwitches, error) {
	out := cur
	if o.ContinuationModelMismatch != nil {
		out.ContinuationModelMismatch = *o.ContinuationModelMismatch
		if err := out.Validate(); err != nil || out.ContinuationModelMismatch == "" {
			return cur, invalidArgument("continuation_model_mismatch", fmt.Errorf("%w: continuation_model_mismatch must be reject or ignore",
				domain.ErrInvalidContinuationSwitch))
		}
	}
	params["continuation_model_mismatch"] = out.ContinuationModelMismatch
	return out, nil
}

func (o SecurityPolicyOptions) applyRestartSwitches(cur domain.ModelRestartSwitches, params map[string]any) (domain.ModelRestartSwitches, error) {
	out := cur
	if o.ModelGatewayRestartChanges != nil {
		out.ModelGatewayRestartChanges = *o.ModelGatewayRestartChanges
		if err := out.Validate(); err != nil || out.ModelGatewayRestartChanges == "" {
			return cur, invalidArgument("model_gateway_restart_changes", fmt.Errorf("%w: model_gateway_restart_changes must be on_next_start, warn or idle_restart",
				domain.ErrInvalidModelRestartSwitch))
		}
	}
	params["model_gateway_restart_changes"] = out.ModelGatewayRestartChanges
	return out, nil
}

type RuntimeSwitchOptions struct {
	IDETerminalEnv, IDEExtensionMarketplace, IDEExtensionGalleryURL *string
	RebuildSnapshotFallback, ModelGatewayUnroutedKeys               *string
}

func (o RuntimeSwitchOptions) apply(cur domain.RuntimeSwitches, params map[string]any) (domain.RuntimeSwitches, error) {
	out := cur
	for _, f := range []struct {
		in  *string
		dst *string
	}{
		{o.IDETerminalEnv, &out.IDETerminalEnv},
		{o.IDEExtensionMarketplace, &out.IDEExtensionMarketplace},
		{o.IDEExtensionGalleryURL, &out.IDEExtensionGalleryURL},
		{o.RebuildSnapshotFallback, &out.RebuildSnapshotFallback},
		{o.ModelGatewayUnroutedKeys, &out.ModelGatewayUnroutedKeys},
	} {
		if f.in != nil {
			*f.dst = *f.in
		}
	}
	if err := out.Validate(); err != nil {
		return cur, invalidArgument(domain.RuntimeSwitchField(err), err)
	}
	if out.IDEExtensionGalleryURL != "" {
		out.IDEExtensionGalleryURL, _ = domain.NormalizeGalleryURL(out.IDEExtensionGalleryURL)
	}
	params["ide_terminal_env"], params["ide_extension_marketplace"] = out.IDETerminalEnv, out.IDEExtensionMarketplace
	params["ide_extension_gallery_url"], params["rebuild_snapshot_fallback"] = out.IDEExtensionGalleryURL, out.RebuildSnapshotFallback
	params["model_gateway_unrouted_keys"] = out.ModelGatewayUnroutedKeys
	return out, nil
}

func (s *TenantService) SetBranding(ctx context.Context, b domain.Branding) (*TenantView, error) {
	b, err := b.Normalize()
	if err != nil {
		return nil, invalidArgument("branding", err)
	}
	return s.updateSettings(ctx, "setTenantBranding", brandingParams(b), func(q *sqlc.Queries, _ pgx.Tx, tenantID string) error {
		for _, id := range b.AssetIDs() {
			_, err := q.GetTenantBrandAssetMeta(ctx, sqlc.GetTenantBrandAssetMetaParams{TenantID: text(tenantID), ID: id})
			if errors.Is(err, pgx.ErrNoRows) {
				return invalidArgument("logo_asset_id", fmt.Errorf("unknown brand asset %s", id))
			}
			if err != nil {
				return err
			}
		}
		return q.SetTenantBranding(ctx, sqlc.SetTenantBrandingParams{ID: tenantID, Branding: b.JSON()})
	})
}

func (s *TenantService) SetSecurityPolicy(ctx context.Context, p domain.SecurityPolicy, opt SecurityPolicyOptions) (*TenantView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	allowMCP, instanceGateway := opt.AllowMCP, opt.InstanceGateway
	if opt.ModelVirtualKeyMaxTTLDays != nil {
		p.ModelVirtualKeyMaxTTLDays = *opt.ModelVirtualKeyMaxTTLDays
		if p.ModelVirtualKeyMaxTTLDays < 1 || p.ModelVirtualKeyMaxTTLDays > domain.VirtualKeyTTLLimitDays {
			return nil, invalidArgument("model_virtual_key_max_ttl_days", domain.ErrVirtualKeyMaxTTL)
		}
	}
	if p.BreakGlassApproval != "" {
		if err := p.Validate(); err != nil {
			field := "min_sandbox_level"
			if errors.Is(err, domain.ErrInvalidBreakGlassApproval) {
				field = "break_glass_approval"
			}
			return nil, invalidArgument(field, err)
		}
	} else if err := domain.ValidateSandboxLevel(p.MinSandboxLevel); err != nil {
		return nil, invalidArgument("min_sandbox_level", err)
	}
	params := map[string]any{
		"min_sandbox_level": p.MinSandboxLevel, "allow_member_capabilities": p.AllowMemberCapabilities,
		"allow_direct_model_keys": p.AllowDirectModelKeys, "break_glass_approval": p.BreakGlassApproval,
	}
	if allowMCP != nil {
		p.AllowMCPEndpoint = *allowMCP
	}
	params["allow_mcp_endpoint"] = p.AllowMCPEndpoint
	if instanceGateway != nil {
		p.InstanceModelGateway = *instanceGateway
	}
	params["instance_model_gateway"] = p.InstanceModelGateway
	if opt.AllowModelVirtualKeys != nil {
		p.AllowModelVirtualKeys = *opt.AllowModelVirtualKeys
	}
	var mails []pendingNotice
	mayDisableRetention := (opt.ModelGatewayBodyCapture != nil && !*opt.ModelGatewayBodyCapture) ||
		(opt.EvalBodyCapture != nil && !*opt.EvalBodyCapture) ||
		(opt.ModelGatewayPIIAuditRecords != nil && !*opt.ModelGatewayPIIAuditRecords) ||
		(opt.ModelGatewayUpstreamErrorEcho != nil && !*opt.ModelGatewayUpstreamErrorEcho)
	v, err := s.updateSettings(ctx, "setTenantSecurityPolicy", params, func(q *sqlc.Queries, tx pgx.Tx, tenantID string) error {
		if mayDisableRetention {
			if err := q.LockPlatformD129RetentionShared(ctx); err != nil {
				return err
			}
			if err := q.LockTenantD129Retention(ctx, tenantID); err != nil {
				return err
			}
		}
		if err := q.LockTenantSettings(ctx, tenantID); err != nil {
			return err
		}
		raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
		if err != nil {
			return err
		}
		cur, err := domain.ParseSecurityPolicy(raw)
		if err != nil {
			return err
		}
		if p.BreakGlassApproval == "" {
			p.BreakGlassApproval = cur.BreakGlassApproval
			params["break_glass_approval"] = p.BreakGlassApproval
		}
		if allowMCP == nil {
			p.AllowMCPEndpoint = cur.AllowMCPEndpoint
			params["allow_mcp_endpoint"] = p.AllowMCPEndpoint
		}
		if instanceGateway == nil {
			p.InstanceModelGateway = cur.InstanceModelGateway
			params["instance_model_gateway"] = p.InstanceModelGateway
		}
		if opt.AllowModelVirtualKeys == nil {
			p.AllowModelVirtualKeys = cur.AllowModelVirtualKeys
		}
		if opt.ModelVirtualKeyMaxTTLDays == nil {
			p.ModelVirtualKeyMaxTTLDays = cur.ModelVirtualKeyMaxTTLDays
		}
		params["allow_model_virtual_keys"] = p.AllowModelVirtualKeys
		params["model_virtual_key_max_ttl_days"] = p.ModelVirtualKeyMaxTTLDays
		if p.RuntimeSwitches, err = opt.Switches.apply(cur.RuntimeSwitches, params); err != nil {
			return err
		}
		if p.SandboxSwitches, err = applySandboxSwitches(opt.SandboxUpgradeApply, cur.SandboxSwitches, params); err != nil {
			return err
		}
		if p.ModelKeySwitches, err = opt.applyModelKeySwitches(cur.ModelKeySwitches, params); err != nil {
			return err
		}
		if p.ModelContinuationSwitches, err = opt.applyContinuationSwitches(cur.ModelContinuationSwitches, params); err != nil {
			return err
		}
		if p.ModelRestartSwitches, err = opt.applyRestartSwitches(cur.ModelRestartSwitches, params); err != nil {
			return err
		}
		p.VisibilitySwitches = opt.applyVisibilitySwitches(cur.VisibilitySwitches, params)
		p.BackendCostSwitches = cur.BackendCostSwitches
		if opt.RecordBackendCost != nil {
			p.RecordBackendCost = *opt.RecordBackendCost
		}
		params["record_backend_cost"] = p.RecordBackendCost
		p.ModelGatewayLoopGuard = cur.ModelGatewayLoopGuard
		if opt.ModelGatewayLoopGuard != nil {
			p.ModelGatewayLoopGuard = *opt.ModelGatewayLoopGuard
		}
		params["model_gateway_loop_guard"] = p.ModelGatewayLoopGuard
		p.ModelGatewayStreamContinuation = cur.ModelGatewayStreamContinuation
		if opt.ModelGatewayStreamContinuation != nil {
			p.ModelGatewayStreamContinuation = *opt.ModelGatewayStreamContinuation
		}
		params["model_gateway_stream_continuation"] = p.ModelGatewayStreamContinuation
		p.ModelGatewayPIIMasking = cur.ModelGatewayPIIMasking
		if opt.ModelGatewayPIIMasking != nil {
			p.ModelGatewayPIIMasking = *opt.ModelGatewayPIIMasking
		}
		params["model_gateway_pii_masking"] = p.ModelGatewayPIIMasking
		if p.ModelGatewayPIIConfig, err = opt.applyModelGatewayPIIConfig(cur.ModelGatewayPIIConfig, params); err != nil {
			return err
		}
		p.ModelGatewayContentRouting = cur.ModelGatewayContentRouting
		if opt.ModelGatewayContentRouting != nil {
			p.ModelGatewayContentRouting = *opt.ModelGatewayContentRouting
		}
		params["model_gateway_content_routing"] = p.ModelGatewayContentRouting
		if p.ModelGatewayRoutingDefaults, err = opt.applyModelGatewayRoutingDefaults(cur.ModelGatewayRoutingDefaults, params); err != nil {
			return err
		}
		if p.ProviderPolicySwitches, err = opt.applyProviderPolicySwitches(ctx, q, cur.ProviderPolicySwitches, params); err != nil {
			return err
		}
		var platMG domain.ModelGatewaySettings
		actorID := ""
		if _, pAct, actErr := scopeAndPrincipal(ctx); actErr == nil {
			actorID = pAct.UserID
		}
		if p.ModelGatewayD129Switches, platMG, err = opt.applyModelGatewayD129Switches(ctx, q, cur.ModelGatewayD129Switches, actorID, time.Now().UTC(), params); err != nil {
			return err
		}
		p.SkillScanHighAction = cur.EffectiveSkillScanHighAction()
		if opt.SkillScanHighAction != nil {
			v := *opt.SkillScanHighAction
			if v != domain.SkillScanHighWarn && v != domain.SkillScanHighBlock {
				return invalidArgument("skill_scan_high_action", domain.ErrInvalidSkillScanHighAction)
			}
			p.SkillScanHighAction = v
		}
		params["skill_scan_high_action"] = p.SkillScanHighAction
		p.MCPStdioScanHighAction = cur.EffectiveMCPStdioScanHighAction()
		if opt.MCPStdioScanHighAction != nil {
			v := *opt.MCPStdioScanHighAction
			if v != domain.SkillScanHighWarn && v != domain.SkillScanHighBlock {
				return invalidArgument("mcp_stdio_scan_high_action", domain.ErrInvalidMCPStdioScanHighAction)
			}
			p.MCPStdioScanHighAction = v
		}
		params["mcp_stdio_scan_high_action"] = p.MCPStdioScanHighAction
		if p.BreakGlassApproval != cur.BreakGlassApproval {
			if mails, err = s.notifyPolicy(ctx, q, tenantID, "break_glass_policy_changed", "break_glass.policy_changed",
				map[string]any{"OwnerApproval": p.BreakGlassApproval == domain.BreakGlassOwnerApproval}); err != nil {
				return err
			}
		}
		if p.AllowMCPEndpoint != cur.AllowMCPEndpoint {
			more, err := s.notifyPolicy(ctx, q, tenantID, "mcp_endpoint_policy_changed", "mcp_endpoint.policy_changed",
				map[string]any{"Enabled": p.AllowMCPEndpoint})
			if err != nil {
				return err
			}
			mails = append(mails, more...)
		}
		if !p.AllowDirectModelKeys {
			direct, err := q.ListDirectModelProviderIDs(ctx, tenantID)
			if err != nil {
				return err
			}
			if len(direct) > 0 {
				return errs.New(errs.CodeInvalidState, "model providers that inject keys into instances exist").
					WithDetails(map[string]any{"model_provider_ids": direct})
			}
		}
		if err := seedInstanceClasses(ctx, q, tenantID); err != nil {
			return err
		}
		classes, err := q.ListInstanceClasses(ctx, tenantID)
		if err != nil {
			return err
		}
		var weaker []string
		for _, c := range classes {
			if domain.SandboxRank(c.SandboxLevel) < domain.SandboxRank(p.MinSandboxLevel) {
				weaker = append(weaker, c.Key)
			}
		}
		if len(weaker) > 0 {
			return errs.New(errs.CodeInvalidState, "instance classes below the minimum sandbox level exist").
				WithDetails(map[string]any{"instance_classes": weaker})
		}
		clearBody := cur.ModelGatewayBodyCapture && !p.ModelGatewayBodyCapture
		clearEvalBody := cur.EvalBodyCapture && !p.EvalBodyCapture
		clearPII := cur.ModelGatewayPIIAuditRecords && !p.ModelGatewayPIIAuditRecords
		clearErr := cur.ModelGatewayUpstreamErrorEcho && !p.ModelGatewayUpstreamErrorEcho
		if clearBody {
			p.ModelGatewayBodyCaptureEpoch++
		}
		if clearEvalBody {
			p.EvalBodyCaptureEpoch++
		}
		if clearPII {
			p.ModelGatewayPIIAuditEpoch++
		}
		if clearErr {
			p.ModelGatewayUpstreamErrorEchoEpoch++
		}
		if err := q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{ID: tenantID, SecurityPolicy: p.JSON()}); err != nil {
			return err
		}
		var withdrawn []string
		if !cur.CapabilitiesManagedOnly() && p.CapabilitiesManagedOnly() {
			withdrawn = append(withdrawn, personalGrant)
		}
		if !cur.BlocksHighRiskStdioMCP() && p.BlocksHighRiskStdioMCP() {
			withdrawn = append(withdrawn, runtimeagent.HighRiskStdioGrant)
		}
		if len(withdrawn) > 0 {
			if _, err := q.RevokeCapabilityGrants(ctx, sqlc.RevokeCapabilityGrantsParams{
				TenantID: tenantID, Keys: withdrawn, LegacyKeys: withdrawn,
			}); err != nil {
				return err
			}
		}
		if clearBody || clearPII || clearErr {
			cleared, err := q.ClearTenantLLMRequestPayloadFields(ctx, sqlc.ClearTenantLLMRequestPayloadFieldsParams{
				TenantID:   tenantID,
				ClearBody:  clearBody,
				ClearPii:   clearPII,
				ClearError: clearErr,
			})
			if err != nil {
				return err
			}
			purged, err := q.DeleteEmptyTenantLLMRequestPayloads(ctx, tenantID)
			if err != nil {
				return err
			}
			params["cleared_payload_rows"] = cleared
			params["purged_payload_rows"] = purged
		}
		if clearEvalBody {
			purgedEval, err := q.DeleteEvalTrialPayloadsByTenant(ctx, tenantID)
			if err != nil {
				return err
			}
			params["purged_eval_payload_rows"] = purgedEval
		}
		if (cur.ModelGatewayProviderPlugins && !p.ModelGatewayProviderPlugins) || opt.SubscriptionPluginApprovals != nil {
			revoked, err := revokeDisallowedSubscriptionPluginsForTenantTx(ctx, q, tenantID, platMG, p.ModelGatewayD129Switches)
			if err != nil {
				return err
			}
			if revoked.any() {
				params["disabled_subscription_plugins"] = revoked.DisabledPlugins
				params["disabled_subscription_providers"] = revoked.DisabledProviders
				params["purged_subscription_oauth_accounts"] = revoked.PurgedOAuthAccounts
				params["purged_subscription_oauth_secrets"] = revoked.PurgedOAuthSecrets
			}
		}
		if cur.ModelGatewaySubscriptionProviders && !p.ModelGatewaySubscriptionProviders {
			revoked, err := revokeNativeSubscriptionsTenantTx(ctx, q, tenantID)
			if err != nil {
				return err
			}
			if revoked.any() {
				params["disabled_native_subscription_providers"] = revoked.DisabledProviders
				params["purged_native_subscription_accounts"] = revoked.PurgedAccounts
				params["purged_native_subscription_secrets"] = revoked.PurgedOAuthSecrets
				params["cancelled_native_subscription_sign_ins"] = revoked.CancelledSignins
			}
		}
		if cur.InstanceModelGateway != p.InstanceModelGateway {
			if err := markRunningInstancesModelRestartRequired(ctx, q, tenantID, nil, p.RestartChanges()); err != nil {
				return err
			}
		}
		if s.capSync != nil {
			return s.capSync.EnqueueCapabilitySync(ctx, tx, tenantID, "")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if s.autoGroups != nil && v.SecurityPolicy.ModelGatewayAutoGroups &&
		(opt.ModelGatewayAutoGroups != nil || opt.ModelGatewayAutoGroupMinProviders != nil || opt.ModelGatewayAutoGroupStrategy != nil) {
		reconcileCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if _, rerr := s.autoGroups.ReconcileAutoGroupsIfEnabled(reconcileCtx); rerr != nil && s.logger != nil {
			s.logger.WarnContext(reconcileCtx, "auto-group reconciliation after security policy update failed", "tenant_id", v.ID, "error", rerr)
		}
	}
	s.dispatchPolicyNotifications(ctx, v.ID, mails)
	return v, nil
}

const (
	policyMailAsyncTimeout     = 60 * time.Second
	policyMailAsyncConcurrency = 4
	policyMailMaxPending       = 64
)

type policyMailWaiter struct {
	pending int
	done    chan struct{}
}

type policyMailTracker struct {
	mu           sync.Mutex
	active       map[*TenantService]*policyMailWaiter
	totalPending int
	sem          chan struct{}
}

var policyMailDispatcher = &policyMailTracker{
	active: make(map[*TenantService]*policyMailWaiter),
	sem:    make(chan struct{}, policyMailAsyncConcurrency),
}

func (d *policyMailTracker) start(s *TenantService) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.totalPending >= policyMailMaxPending {
		return false
	}
	d.totalPending++
	w := d.active[s]
	if w == nil {
		w = &policyMailWaiter{done: make(chan struct{})}
		d.active[s] = w
	}
	w.pending++
	return true
}

func (d *policyMailTracker) finish(s *TenantService) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.totalPending > 0 {
		d.totalPending--
	}
	w := d.active[s]
	if w == nil {
		return
	}
	w.pending--
	if w.pending == 0 {
		close(w.done)
		delete(d.active, s)
	}
}

func (d *policyMailTracker) wait(ctx context.Context, s *TenantService) error {
	for {
		d.mu.Lock()
		w := d.active[s]
		var ch <-chan struct{}
		if w != nil {
			ch = w.done
		}
		d.mu.Unlock()
		if ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *TenantService) WaitPolicyNotifications(ctx context.Context) error {
	return policyMailDispatcher.wait(ctx, s)
}

func (s *TenantService) dispatchPolicyNotifications(ctx context.Context, tenantID string, mails []pendingNotice) {
	if len(mails) == 0 || !s.notifier.MailEnabled() {
		return
	}
	notifier := s.notifier
	logger := s.logger
	if !policyMailDispatcher.start(s) {
		if logger != nil {
			logger.WarnContext(ctx, "tenant policy notification mail queue full", "tenant_id", tenantID, "recipients", len(mails))
		}
		return
	}
	msgs := make([]notify.TemplateMessage, len(mails))
	for i, m := range mails {
		msgs[i] = notify.TemplateMessage{
			To:     m.to,
			Locale: m.locale,
			Key:    m.key,
			Data:   m.data,
		}
	}
	baseCtx := context.WithoutCancel(ctx)
	go func() {
		defer policyMailDispatcher.finish(s)
		sendCtx, cancel := context.WithTimeout(baseCtx, policyMailAsyncTimeout)
		defer cancel()
		select {
		case policyMailDispatcher.sem <- struct{}{}:
			defer func() { <-policyMailDispatcher.sem }()
		case <-sendCtx.Done():
			if logger != nil {
				logger.WarnContext(sendCtx, "tenant policy notification mail not sent", "tenant_id", tenantID, "error", sendCtx.Err())
			}
			return
		}
		if err := notifier.SendTemplateMany(sendCtx, msgs); err != nil && logger != nil {
			logger.WarnContext(sendCtx, "tenant policy notification mail not sent", "tenant_id", tenantID, "error", err)
		}
	}()
}

const notificationBatchSize = 500

type notificationBatchRow struct {
	id     string
	userID string
	title  string
	body   string
	data   []byte
}

func createNotificationsBatch(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID pgtype.Text,
	typ string,
	createdAt pgtype.Timestamptz,
	rows []notificationBatchRow,
) error {
	for start := 0; start < len(rows); start += notificationBatchSize {
		end := min(start+notificationBatchSize, len(rows))
		chunk := rows[start:end]
		n := len(chunk)
		idsList := make([]string, n)
		userIDs := make([]string, n)
		titles := make([]string, n)
		bodies := make([]string, n)
		dataList := make([][]byte, n)
		for i, r := range chunk {
			idsList[i] = r.id
			userIDs[i] = r.userID
			titles[i] = r.title
			bodies[i] = r.body
			dataList[i] = r.data
		}
		if err := q.CreateNotificationsBatch(ctx, sqlc.CreateNotificationsBatchParams{
			Ids:       idsList,
			UserIds:   userIDs,
			TenantID:  tenantID,
			Type:      typ,
			Titles:    titles,
			Bodies:    bodies,
			Data:      dataList,
			CreatedAt: createdAt,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *TenantService) notifyPolicy(ctx context.Context, q *sqlc.Queries, tenantID, key, typ string, extra map[string]any) ([]pendingNotice, error) {
	if s.notifier == nil {
		return nil, nil
	}
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	members, err := q.ListActiveTenantMemberContacts(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if len(members) == 0 {
		return []pendingNotice{}, nil
	}
	now := time.Now().UTC()
	data := map[string]any{"Tenant": t.Name, "URL": s.notifier.Link("/")}
	for k, v := range extra {
		data[k] = v
	}
	type renderedText struct {
		title string
		body  string
	}
	rendered := make(map[string]renderedText, 2)
	emptyJSON := []byte(`{}`)
	rows := make([]notificationBatchRow, 0, len(members))
	out := make([]pendingNotice, 0, len(members))
	for _, m := range members {
		locale := i18n.Resolve(m.Locale.String)
		rt, ok := rendered[locale]
		if !ok {
			title, body, err := s.notifier.Render(key, locale, data)
			if err != nil {
				return nil, err
			}
			rt = renderedText{title: title, body: body}
			rendered[locale] = rt
		}
		rows = append(rows, notificationBatchRow{
			id:     ids.New(ids.Notification),
			userID: m.ID,
			title:  rt.title,
			body:   rt.body,
			data:   emptyJSON,
		})
		out = append(out, pendingNotice{to: m.Email, locale: locale, key: key, data: data})
	}
	if err := createNotificationsBatch(ctx, q, text(tenantID), typ, ts(now), rows); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *TenantService) updateSettings(ctx context.Context, action string, params map[string]any, fn func(q *sqlc.Queries, tx pgx.Tx, tenantID string) error) (*TenantView, error) {
	sc, _, err := tenantAuth(ctx, authz.TenantUpdate)
	if err != nil {
		return nil, err
	}
	var v *TenantView
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := fn(q, tx, sc.TenantID); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "tenant", ResourceID: sc.TenantID, Params: params,
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		if mgSettings, serr := modelGatewaySettings(ctx, q); serr == nil {
			v.PlatformModelGatewayD129 = &mgSettings
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, sc.TenantID)
	})
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", action, sc.TenantID, err)
	}
	invalidateModelGatewayCache(sc.TenantID)
	return v, nil
}

func brandingParams(b domain.Branding) map[string]any {
	return map[string]any{
		"display_name": b.DisplayName, "primary_color": b.PrimaryColor,
		"logo_light_asset_id": b.LogoLightAssetID, "logo_dark_asset_id": b.LogoDarkAssetID,
	}
}

type BrandAsset struct {
	ID          string
	ContentType string
	SizeBytes   int64
	SHA256      string
	CreatedAt   time.Time
}

func (s *TenantService) CreateBrandAsset(ctx context.Context, contentType string, data []byte) (*BrandAsset, error) {
	if err := validateBrandImage(contentType, data); err != nil {
		return nil, invalidArgument("data", err)
	}
	sc, p, err := tenantAuth(ctx, authz.TenantUpdate)
	if err != nil {
		return nil, err
	}
	var out *BrandAsset
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		out, err = insertBrandAsset(ctx, q, s.audit, text(sc.TenantID), p.UserID, contentType, data, "createTenantBrandAsset")
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create brand asset in %s: %w", sc.TenantID, err)
	}
	return out, nil
}

func insertBrandAsset(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, tenantID pgtype.Text, userID, contentType string, data []byte, action string) (*BrandAsset, error) {
	sum := sha256.Sum256(data)
	row, err := q.CreateBrandAsset(ctx, sqlc.CreateBrandAssetParams{
		ID: ids.New(ids.BrandAsset), TenantID: tenantID, ContentType: contentType, Data: data,
		SizeBytes: int64(len(data)), Sha256: hex.EncodeToString(sum[:]), CreatedBy: userID,
	})
	if err != nil {
		return nil, err
	}
	if err := rec.Record(ctx, q, audit.Entry{
		TenantID: tenantID.String, Action: action, ResourceType: "brand_asset", ResourceID: row.ID,
		Params: map[string]any{"content_type": contentType, "size_bytes": row.SizeBytes, "sha256": row.Sha256},
	}); err != nil {
		return nil, err
	}
	return &BrandAsset{ID: row.ID, ContentType: row.ContentType, SizeBytes: row.SizeBytes, SHA256: row.Sha256, CreatedAt: row.CreatedAt.Time.UTC()}, nil
}

type BrandAssetService struct {
	store Store
}

func NewBrandAssetService(s Store) *BrandAssetService { return &BrandAssetService{store: s} }

func (s *BrandAssetService) Get(ctx context.Context, id string) (BrandAssetContent, error) {
	a, err := s.store.Queries().GetBrandAsset(ctx, id)
	if err != nil {
		return BrandAssetContent{}, notFoundOrWrap(err, "brand_asset", fmt.Sprintf("get brand asset %s", id))
	}
	return BrandAssetContent{ContentType: a.ContentType, Data: a.Data}, nil
}
