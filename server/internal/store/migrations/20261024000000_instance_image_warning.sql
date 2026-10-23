-- +goose Up
-- 实例最近一次镜像警告（自定义镜像 CI6 后续，待确认第 83 项）：custom_image_unavailable 回退除了经事件流推送，也保存在实例上，
-- 离线的客户端与不能读审计的角色也能看到原因。{"code", "custom_image_id", "runtime_version_id", "reason", "occurred_at"}；
-- 实例再次换到自定义镜像（记录换到自定义镜像的待生效变更，或启动时换上自定义镜像）时清除。
ALTER TABLE agent_instances ADD COLUMN image_warning jsonb;

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN image_warning;
