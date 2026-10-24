-- +goose Up
-- 沙箱实例的管理开关（D-084，确认事项 106、117、137、145）。都是 agent_instances 与 platform_settings 的新列，沿用两表已有的
-- RLS / 权限，没有新表。
--
-- 1. 沙箱实际运行的镜像（第 145 项）：沙箱只在创建时确定镜像，之后的启动只恢复它；:upgrade 换的 Runtime 版本或镜像要等沙箱
--    重新创建才运行。sandbox_image / sandbox_runtime_version_id 记录当前沙箱创建时的镜像与 Runtime 版本（在沙箱目标上 Ensure
--    成功后记录、已有记录时不变；重建与回收清除放置时清空）。与实例的 image / runtime_version_id 不同即"待重建后生效"。
--    已有实例按当前记录回填（升级前已经换过版本、但沙箱仍是旧镜像的实例无法区分，按已生效处理）。
ALTER TABLE agent_instances ADD COLUMN sandbox_image text;
ALTER TABLE agent_instances ADD COLUMN sandbox_runtime_version_id text;
-- 两表都开启了 FORCE RLS，回填需要平台作用域（事务级设置，迁移结束即失效）。
SELECT set_config('app.platform_scope', 'on', true);
UPDATE agent_instances i SET sandbox_image = i.image, sandbox_runtime_version_id = i.runtime_version_id
FROM target_sandbox_configs c
WHERE c.tenant_id = i.tenant_id AND c.target_id = i.target_id
  AND i.state NOT IN ('pending', 'provisioning', 'rebuilding', 'archived', 'purged');

-- 2. 最近一次出站策略警告（第 117 项，与 image_warning 相同的做法）：egress_policy_fallback / egress_policy_unenforced 除了经
--    事件流推送，也保存在实例上；{"code", "reason", "target_id", "occurred_at"}。策略重新下发成功时清除。
ALTER TABLE agent_instances ADD COLUMN egress_warning jsonb;

-- 3. 计划内强制重启的提前提醒（第 137 项）：本次会话已经提醒过所有者的时间；早于 state_changed_at 的属于上一次运行。
ALTER TABLE agent_instances ADD COLUMN session_warned_at timestamptz;

-- 4. 平台的沙箱实例设置（超级管理员，domain.SandboxInstanceSettings）：强制重启的通知范围与提前提醒、启动时重新下发 tunnel
--    方式的出站规则。默认 {}（全部取默认值，与开关出现之前的行为相同）。
ALTER TABLE platform_settings ADD COLUMN sandbox_instance jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE platform_settings DROP COLUMN sandbox_instance;
ALTER TABLE agent_instances DROP COLUMN session_warned_at;
ALTER TABLE agent_instances DROP COLUMN egress_warning;
ALTER TABLE agent_instances DROP COLUMN sandbox_runtime_version_id;
ALTER TABLE agent_instances DROP COLUMN sandbox_image;
