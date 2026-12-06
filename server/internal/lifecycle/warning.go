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

// EventInstanceWarning 是"实例照常启动但有需要注意的情况"的实例事件类型（GET /events/stream）。
const EventInstanceWarning = "instance.warning"

// 实例警告的代码（instance.warning 的 data.code）。
const (
	// WarningACPAgentUnavailable：租户启用的 ACP Agent 没有下发到实例（data.reason 见 domain.ACPSkip*）。
	WarningACPAgentUnavailable = "acp_agent_unavailable"
	// WarningACPInstallFailed：ACP Agent 在实例内安装失败，本次没有出现在 T3 中（data.message 为简短原因）。
	WarningACPInstallFailed = "acp_install_failed"
	// WarningNoModelRoute：实例经模型网关时，Agent 没有可用的已发布路由组。
	WarningNoModelRoute = "no_model_route"
	// WarningAgentPackageUnavailable：平台开启了 Agent 制品，但这个内置 Agent 没有改用制品，使用镜像中的 CLI
	// （data.reason 见 domain.AgentPackage*，data.version 为解析出的版本，可能为空）。
	WarningAgentPackageUnavailable = "agent_package_unavailable"
	// WarningModelRestartRequired：组织的模型变更需要重启实例才能生效（租户策略 model_gateway_restart_changes=warn，第 219、220 项）；
	// 在下一次启动类操作之前只发一次。
	WarningModelRestartRequired = "model_restart_required"
	// WarningCapabilityRestartRequired：组织的 MCP / Skill / 插件凭据或代理模式变更需要重启实例才能生效并清理旧进程环境中的明文凭据（D-126）；
	// 在下一次启动类操作之前只发一次。
	WarningCapabilityRestartRequired = "capability_restart_required"
	// WarningMCPGatewayUnsupported：实例运行在不支持 mcp_gateway 的旧版 Runtime 上，Gateway 代理型远程 MCP 已被安全跳过，
	// 需要升级实例 Runtime 后启用（D-126）。
	WarningMCPGatewayUnsupported = "mcp_gateway_unsupported"
)

// ModelRestartRequiredMessage 是 model_restart_required 事件中提示成员重启实例的稳定文案。
const ModelRestartRequiredMessage = "Your organization changed the available models; restart the instance to apply the change."

// CapabilityRestartRequiredMessage 是 capability_restart_required 事件中提示成员重启实例的稳定文案（不含任何密钥或配置细节）。
const CapabilityRestartRequiredMessage = "Your organization updated MCP, Skill, or plugin environment configuration; restart the instance to apply the updated process environment and clear any stale credentials."

// MCPGatewayUnsupportedMessage 是 mcp_gateway_unsupported 事件中提示升级实例 Runtime 的稳定文案。
const MCPGatewayUnsupportedMessage = "This instance is running an older Runtime that does not support Gateway-proxied MCP servers; upgrade the instance Runtime to enable them."

// NoModelRouteMessage 是 no_model_route 事件中提示管理员发布路由组的稳定文案。
const NoModelRouteMessage = "No published model route group is available for this Agent; ask a tenant administrator to publish a route group."

// EmitInstanceWarning 在 q 的事务中发出实例警告事件（实例所有者与可见该实例的管理员收到）。data 不得含密钥。
// data.instance_id 总是设为该实例（客户端据此定位警告所属的实例；其余字段保持不变，向后兼容）。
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

// reportACPAgents 记录 Runtime Agent 报告的 ACP Agent 安装失败：日志 + 实例警告事件。只记录失败，不影响启动。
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

// reportAgentPackages 记录没有改用制品的内置 Agent：控制面解析时的原因（没有版本、不兼容、未拉取）与 Runtime Agent 报告的
// 缺失（节点没有挂载或核对失败）。日志 + 实例警告事件，不影响启动（plan-execution-runtime.md 6.1"失败行为"）。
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
			c.o.Logger.WarnContext(ctx, "agent package not used; the instance uses the CLI in the image", "instance_id", inst.ID,
				"agent", w.agent, "version", w.version, "reason", w.reason, "error", w.message)
			data := map[string]any{"code": WarningAgentPackageUnavailable, "agent": w.agent, "version": w.version, "reason": w.reason}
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
