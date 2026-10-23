package lifecycle

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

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
)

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
		return err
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
