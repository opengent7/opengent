-- +goose Up
-- 模型变更 idle_restart 的平台重启上限（`用户待确认下.md` 第 327 项）：平台为模型变更重启实例时写入当前时间；距上一次不满
-- domain.ModelPlatformRestartInterval（24 小时）时不再重启，改为按 warn 发一次实例警告并写审计（原因 restart_limit），避免
-- Runtime Agent 重启后仍报告需要重启时每次周期对账都重启一次。旧版本不读这一列。
ALTER TABLE agent_instances ADD COLUMN model_platform_restarted_at timestamptz;

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN model_platform_restarted_at;
