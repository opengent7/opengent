-- +goose Up
-- M6 A2（D-074）：经审核的 ACP Agent 下发到实例。
-- Runtime 能力 acp:<key>：镜像带有该 ACP Agent 的包装脚本与适配器，控制面才把租户启用的条目下发到实例。
-- 只登记已有适配器的 Agent（Qwen Code）；Gemini CLI 在 M6 A4 加入。
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion', 'acp:qwen-code']::text[]);
-- 实例事件 instance.warning：实例照常启动但有需要注意的情况（启用的 ACP Agent 没有下发或安装失败），由应用经
-- og_emit_event 发出。列级 CHECK 由 PostgreSQL 自动命名为 instance_events_type_check。
ALTER TABLE instance_events DROP CONSTRAINT instance_events_type_check;
ALTER TABLE instance_events ADD CONSTRAINT instance_events_type_check
    CHECK (type IN ('instance.updated', 'operation.updated', 'instance.warning'));

-- +goose Down
-- instance_events 开启了 FORCE RLS，删除需要平台作用域（事务级设置，迁移结束即失效）。
SELECT set_config('app.platform_scope', 'on', true);
DELETE FROM instance_events WHERE type = 'instance.warning';
ALTER TABLE instance_events DROP CONSTRAINT instance_events_type_check;
ALTER TABLE instance_events ADD CONSTRAINT instance_events_type_check
    CHECK (type IN ('instance.updated', 'operation.updated'));
UPDATE runtime_versions SET features = array_remove(features, 'acp:qwen-code');
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion']::text[]);
