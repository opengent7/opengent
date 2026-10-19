-- +goose Up
-- 实例升级（需求文档 §5.2.1 `:upgrade`、§9.6，M5 V1）：待生效的 Runtime 版本，控制器在下次下发 Ensure 前写入实例。
ALTER TABLE agent_instances ADD COLUMN pending_runtime_version_id text REFERENCES runtime_versions (id) ON DELETE SET NULL;
CREATE INDEX agent_instances_pending_runtime ON agent_instances (pending_runtime_version_id) WHERE pending_runtime_version_id IS NOT NULL;

-- +goose Down
DROP INDEX agent_instances_pending_runtime;
ALTER TABLE agent_instances DROP COLUMN pending_runtime_version_id;
