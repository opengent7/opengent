-- +goose Up
-- Agent 制品的管理员开关（待确认第 243、248–252、262 项，2026-10-25 确认；plan-execution-runtime.md 6.1）。默认值保持已确认的行为。
--
-- 1. platform_settings.agent_packages 增加的键（jsonb，缺省键取默认值，不需要迁移数据）：allow_tenant_override（243，默认 false）、
--    start_wait / start_wait_seconds（248，默认 bounded / 180）、compatible_fallback（250，默认 false）、gc_unreferenced_objects
--    （251，默认 false）、fetch_verified_only（252，默认 false）、fail_on_noncompliant_image（262，默认 false）。
-- 2. tenants.agent_package_policy：租户的 Agent 制品策略（cli_source inherit / image / package，平台允许覆盖时生效；
--    member_version_choice；compatible_fallback inherit / enabled / disabled）。tenants 已启用 RLS。
-- 3. agent_instances.agent_versions：成员为自己的实例选择的版本（{"claude-code": "2.1.300"}），只在租户策略
--    member_version_choice 打开且实例使用制品时生效（第 249 项）。agent_instances 已启用 RLS。
-- 4. agent_artifact_holds：制品对象的回收状态（平台级，没有租户列与 RLS，与 agent_artifacts 相同；第 251 项）。
--    held_until：写入对象存储前登记，保留期内回收跳过该摘要，避免删除正在上传或拉取、尚未登记制品记录的对象。
--    gc_marked_at：回收任务第一次发现对象不再被任何制品记录引用的时间；再过宽限期（覆盖预签名地址的有效期与节点下载）仍未被
--    引用才删除。重新写入或重新被引用时清除。登记、标记与删除在同一个事务级咨询锁下进行。
ALTER TABLE tenants ADD COLUMN agent_package_policy jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE agent_instances ADD COLUMN agent_versions jsonb NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE agent_artifact_holds (
    sha256     text PRIMARY KEY CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    held_until timestamptz NOT NULL,
    gc_marked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX agent_artifact_holds_held_until ON agent_artifact_holds (held_until);
CREATE INDEX agent_artifacts_sha256 ON agent_artifacts (sha256) WHERE sha256 <> '';

-- +goose Down
DROP INDEX agent_artifacts_sha256;
DROP TABLE agent_artifact_holds;
ALTER TABLE agent_instances DROP COLUMN agent_versions;
ALTER TABLE tenants DROP COLUMN agent_package_policy;
