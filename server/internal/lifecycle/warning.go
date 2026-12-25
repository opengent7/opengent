package lifecycle

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const EventInstanceWarning = "instance.warning"

const (
	WarningACPAgentUnavailable       = "acp_agent_unavailable"
	WarningACPInstallFailed          = "acp_install_failed"
	WarningNoModelRoute              = "no_model_route"
	WarningAgentPackageUnavailable   = "agent_package_unavailable"
	WarningImageCLIUnverified        = "image_cli_unverified"
	WarningAgentVersionChanged       = "agent_version_changed"
	WarningModelRestartRequired      = "model_restart_required"
	WarningCapabilityRestartRequired = "capability_restart_required"
	WarningMCPGatewayUnsupported     = "mcp_gateway_unsupported"
)

const ModelRestartRequiredMessage = "Your organization changed the available models; restart the instance to apply the change."

const CapabilityRestartRequiredMessage = "Your organization updated MCP, Skill, or plugin environment configuration; restart the instance to apply the updated process environment and clear any stale credentials."

const MCPGatewayUnsupportedMessage = "This instance is running an older Runtime that does not support Gateway-proxied MCP servers; upgrade the instance Runtime to enable them."

const NoModelRouteMessage = "No published model route group is available for this Agent; ask a tenant administrator to publish a route group."

func EmitInstanceWarning(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, data map[string]any) error {
	payload := make(map[string]any, len(data)+1)
	for k, v := range data {
		payload[k] = v
	}
	payload["instance_id"] = inst.ID
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode instance warning: %w", err)
	}
	if err := q.EmitInstanceEvent(ctx, sqlc.EmitInstanceEventParams{
		TenantID: inst.TenantID, ProjectID: inst.ProjectID, InstanceID: inst.ID, OwnerID: inst.OwnerID,
		Type: EventInstanceWarning, Data: b,
	}); err != nil {
		return fmt.Errorf("emit instance warning: %w", err)
	}
	return nil
}

func (c *Controller) reportACPAgents(ctx context.Context, inst sqlc.AgentInstance, statuses []runtimeagent.ACPAgentStatus) {
	var failed []runtimeagent.ACPAgentStatus
	for _, s := range statuses {
		if s.State == runtimeagent.ACPInstallFailed || s.State == runtimeagent.ACPSkipped {
			c.o.Logger.WarnContext(ctx, "acp agent not available in the instance", "instance_id", inst.ID, "agent", s.Key,
				"version", s.Version, "state", s.State, "error", s.Error)
			failed = append(failed, s)
		}
	}
	if len(failed) == 0 {
		return
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		for _, s := range failed {
			code, data := WarningACPInstallFailed, map[string]any{"agent": s.Key, "version": s.Version, "message": s.Error}
			if s.State == runtimeagent.ACPSkipped {
				code, data = WarningACPAgentUnavailable, map[string]any{"agent": s.Key, "version": s.Version, "reason": "not_configured"}
			}
			data["code"] = code
			if err := EmitInstanceWarning(ctx, q, inst, data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		c.o.Logger.WarnContext(ctx, "record acp agent warnings", "instance_id", inst.ID, "error", err)
	}
}

func (c *Controller) reportAgentPackages(ctx context.Context, inst sqlc.AgentInstance, skips []runtimeagent.AgentPackageSkip, statuses []runtimeagent.AgentPackageStatus) {
	type warning struct{ agent, version, reason, message string }
	var ws []warning
	for _, s := range skips {
		ws = append(ws, warning{agent: s.Key, version: s.Version, reason: s.Reason})
	}
	for _, s := range statuses {
		if s.State != runtimeagent.AgentPackageReady {
			ws = append(ws, warning{agent: s.Key, version: s.Version, reason: domain.AgentPackageNotInstalled, message: s.Error})
		}
	}
	if len(ws) == 0 {
		return
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		for _, w := range ws {
			c.o.Logger.WarnContext(ctx, "agent CLI delivery warning", "instance_id", inst.ID,
				"agent", w.agent, "version", w.version, "reason", w.reason, "error", w.message)
			code := WarningAgentPackageUnavailable
			if w.reason == WarningImageCLIUnverified {
				code = WarningImageCLIUnverified
			}
			data := map[string]any{"code": code, "agent": w.agent, "version": w.version, "reason": w.reason}
			if w.message != "" {
				data["message"] = w.message
			}
			if err := EmitInstanceWarning(ctx, q, inst, data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		c.o.Logger.WarnContext(ctx, "record agent package warnings", "instance_id", inst.ID, "error", err)
	}
}
