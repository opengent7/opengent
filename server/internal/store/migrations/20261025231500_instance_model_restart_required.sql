-- +goose Up
-- 网关专用模式下运行中实例的模型变更需要重启才能生效（第 219、220、239 项，租户策略 model_gateway_restart_changes，D-083 / D-084 规则：
-- 默认 on_next_start 不写这一列）。warn 与 idle_restart 时，能力同步任务第一次收到 Runtime Agent 的 restart_required 时写入当前时间：
-- warn 只在从空变为非空时给所有者发一次实例警告，idle_restart 据此在实例空闲时重启。实例进入 running（启动类操作完成）或 Runtime Agent
-- 不再报告需要重启时清空。旧版本不读这一列。
ALTER TABLE agent_instances ADD COLUMN model_restart_required_at timestamptz;

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN model_restart_required_at;
