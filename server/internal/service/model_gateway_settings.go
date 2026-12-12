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

// JSON 损坏时回退默认值，避免阻塞推理请求。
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
	ProviderPluginAllowedSpecs                                                             *[]string
	BodyCaptureMaxBytes                                                                    *int
	BodyCaptureRetentionDays                                                               *int
}

func (s *PlatformService) UpdateModelGatewaySettings(ctx context.Context, in ModelGatewaySettingsUpdate) (domain.ModelGatewaySettings, error) {
	var out domain.ModelGatewaySettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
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
		raw, err := q.SetModelGatewaySettings(ctx, next.JSON())
		if err != nil {
			return err
		}
		if out, err = domain.ParseModelGatewaySettings(raw); err != nil {
			return err
		}
		auditParams := map[string]any{"settings": next, "previous": cur}
		// 平台关闭 D-129 留存总闸门时同步跨租户物理清除对应历史字段，防止 TTL 内重开开关复活历史明文（D-142）。
		clearBody := cur.AllowBodyCapture && !next.AllowBodyCapture
		clearPII := cur.AllowPIIAuditRecords && !next.AllowPIIAuditRecords
		clearErr := cur.AllowUpstreamErrorEcho && !next.AllowUpstreamErrorEcho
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
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewaySettings", ResourceType: "platform_settings", ResourceID: "model_gateway",
			Params: auditParams,
		})
	})
	if err != nil {
		return domain.ModelGatewaySettings{}, fmt.Errorf("update model gateway settings: %w", err)
	}
	return out, nil
}
