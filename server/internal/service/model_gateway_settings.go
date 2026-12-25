package service

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func modelGatewaySettings(ctx context.Context, q *sqlc.Queries) (domain.ModelGatewaySettings, error) {
	raw, err := q.GetModelGatewaySettings(ctx)
	if err != nil {
		return domain.ModelGatewaySettings{}, err
	}
	s, _ := domain.ParseModelGatewaySettings(raw)
	return s, nil
}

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

type ModelGatewaySettingsUpdate struct {
	NewTenantAllowModelVirtualKeys, PersonalTokensManageModelKeys, AuditVirtualKeyRequests *bool
	EffortRounding                                                                         *string
	AllowBodyCapture                                                                       *bool
	AllowOTLPBodyExport                                                                    *bool
	AllowPIIAuditRecords                                                                   *bool
	AllowUpstreamErrorEcho                                                                 *bool
	AllowPolicySystemPrompt                                                                *bool
	AllowPolicyRegex                                                                       *bool
	AllowProviderPlugins                                                                   *bool
	AllowSubscriptionProviders                                                             *bool
	AllowTenantSubscriptionPluginApproval                                                  *bool
	ProviderPluginAllowedSpecs                                                             *[]string
	BodyCaptureMaxBytes                                                                    *int
	BodyCaptureRetentionDays                                                               *int
}

func (s *PlatformService) UpdateModelGatewaySettings(ctx context.Context, in ModelGatewaySettingsUpdate) (domain.ModelGatewaySettings, error) {
	var out domain.ModelGatewaySettings
	mayDisableRetention := (in.AllowBodyCapture != nil && !*in.AllowBodyCapture) ||
		(in.AllowPIIAuditRecords != nil && !*in.AllowPIIAuditRecords) ||
		(in.AllowUpstreamErrorEcho != nil && !*in.AllowUpstreamErrorEcho)
	err := s.platformSessionTx(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, tx pgx.Tx, _ string) error {
		if mayDisableRetention {
			if err := q.LockPlatformD129Retention(ctx); err != nil {
				return err
			}
		}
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
			{in.AllowBodyCapture, &next.AllowBodyCapture},
			{in.AllowOTLPBodyExport, &next.AllowOTLPBodyExport},
			{in.AllowPIIAuditRecords, &next.AllowPIIAuditRecords},
			{in.AllowUpstreamErrorEcho, &next.AllowUpstreamErrorEcho},
			{in.AllowPolicySystemPrompt, &next.AllowPolicySystemPrompt},
			{in.AllowPolicyRegex, &next.AllowPolicyRegex},
			{in.AllowProviderPlugins, &next.AllowProviderPlugins},
			{in.AllowSubscriptionProviders, &next.AllowSubscriptionProviders},
			{in.AllowTenantSubscriptionPluginApproval, &next.AllowTenantSubscriptionPluginApproval},
		} {
			if f.in != nil {
				*f.dst = *f.in
			}
		}
		if in.EffortRounding != nil {
			next.EffortRounding = *in.EffortRounding
		}
		if in.ProviderPluginAllowedSpecs != nil {
			norm, verr := domain.NormalizeProviderPluginAllowedSpecs(*in.ProviderPluginAllowedSpecs)
			if verr != nil {
				return errs.Wrap(errs.CodeInvalidArgument, verr.Error(), verr).WithDetails(map[string]any{"field": "provider_plugin_allowed_specs"})
			}
			next.ProviderPluginAllowedSpecs = norm
		}
		if in.BodyCaptureMaxBytes != nil {
			if *in.BodyCaptureMaxBytes < domain.MinBodyCaptureMaxBytes || *in.BodyCaptureMaxBytes > domain.MaxBodyCaptureMaxBytes {
				return errs.New(errs.CodeInvalidArgument, fmt.Sprintf("body_capture_max_bytes must be between %d and %d", domain.MinBodyCaptureMaxBytes, domain.MaxBodyCaptureMaxBytes)).
					WithDetails(map[string]any{"field": "body_capture_max_bytes"})
			}
			next.BodyCaptureMaxBytes = *in.BodyCaptureMaxBytes
		}
		if in.BodyCaptureRetentionDays != nil {
			if *in.BodyCaptureRetentionDays < domain.MinBodyCaptureRetentionDays || *in.BodyCaptureRetentionDays > domain.MaxBodyCaptureRetentionDays {
				return errs.New(errs.CodeInvalidArgument, fmt.Sprintf("body_capture_retention_days must be between %d and %d", domain.MinBodyCaptureRetentionDays, domain.MaxBodyCaptureRetentionDays)).
					WithDetails(map[string]any{"field": "body_capture_retention_days"})
			}
			next.BodyCaptureRetentionDays = *in.BodyCaptureRetentionDays
		}
		if err := next.Validate(); err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "effort_rounding"})
		}
		clearBody := cur.AllowBodyCapture && !next.AllowBodyCapture
		clearPII := cur.AllowPIIAuditRecords && !next.AllowPIIAuditRecords
		clearErr := cur.AllowUpstreamErrorEcho && !next.AllowUpstreamErrorEcho
		if clearBody {
			next.BodyCaptureEpoch++
		}
		if clearPII {
			next.PIIAuditEpoch++
		}
		if clearErr {
			next.UpstreamErrorEchoEpoch++
		}
		raw, err := q.SetModelGatewaySettings(ctx, next.JSON())
		if err != nil {
			return err
		}
		if out, err = domain.ParseModelGatewaySettings(raw); err != nil {
			return err
		}
		auditParams := map[string]any{"settings": next, "previous": cur}
		if clearBody || clearPII || clearErr {
			cleared, err := q.ClearAllLLMRequestPayloadFields(ctx, sqlc.ClearAllLLMRequestPayloadFieldsParams{
				ClearBody:  clearBody,
				ClearPii:   clearPII,
				ClearError: clearErr,
			})
			if err != nil {
				return err
			}
			purged, err := q.DeleteAllEmptyLLMRequestPayloads(ctx)
			if err != nil {
				return err
			}
			auditParams["cleared_payload_rows"] = cleared
			auditParams["purged_payload_rows"] = purged
			if clearBody {
				purgedEval, err := q.DeleteAllEvalTrialPayloads(ctx)
				if err != nil {
					return err
				}
				auditParams["purged_eval_payload_rows"] = purgedEval
			}
		}
		pluginGateTightened := (cur.AllowProviderPlugins && !next.AllowProviderPlugins) ||
			(cur.AllowTenantSubscriptionPluginApproval && !next.AllowTenantSubscriptionPluginApproval) ||
			in.ProviderPluginAllowedSpecs != nil
		if pluginGateTightened {
			revoked, err := revokeDisallowedSubscriptionPluginsPlatformTx(ctx, q, next)
			if err != nil {
				return err
			}
			if revoked.any() {
				auditParams["disabled_subscription_plugins"] = revoked.DisabledPlugins
				auditParams["disabled_subscription_providers"] = revoked.DisabledProviders
				auditParams["purged_subscription_oauth_accounts"] = revoked.PurgedOAuthAccounts
				auditParams["purged_subscription_oauth_secrets"] = revoked.PurgedOAuthSecrets
			}
		}
		if cur.AllowSubscriptionProviders && !next.AllowSubscriptionProviders {
			revoked, err := revokeNativeSubscriptionsPlatformTx(ctx, q)
			if err != nil {
				return err
			}
			if revoked.any() {
				auditParams["disabled_native_subscription_providers"] = revoked.DisabledProviders
				auditParams["purged_native_subscription_accounts"] = revoked.PurgedAccounts
				auditParams["purged_native_subscription_secrets"] = revoked.PurgedOAuthSecrets
				auditParams["cancelled_native_subscription_sign_ins"] = revoked.CancelledSignins
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewaySettings", ResourceType: "platform_settings", ResourceID: "model_gateway",
			Params: auditParams,
		}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, "")
	})
	if err != nil {
		return domain.ModelGatewaySettings{}, fmt.Errorf("update model gateway settings: %w", err)
	}
	invalidateModelGatewayCache("")
	return out, nil
}
