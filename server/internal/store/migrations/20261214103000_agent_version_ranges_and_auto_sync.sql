-- +goose Up
-- D-146：Agent 版本范围解析、实例版本保留与上游自动同步。
-- 纯新增列与元数据补齐，与上一版本控制面完全向前兼容。
--
-- 1. agent_definitions.version_policy：按 Agent 配置的平台版本范围与上游自动发现/发布策略（默认关闭，cooldown 48h）。
--    同时补齐预装 CLI（pi、antigravity）条目并将 opencode npm 源与 Runtime Dockerfile / 通道 C 对齐为 @opencode/cli。
-- 2. agent_versions.upstream_published_at：上游 npm registry 的版本发布时间，用于计算自动发布冷却期（手工登记为空，回退 created_at）。
-- 3. tenant_agents.version_range / upgrade_policy：租户级 semver 版本范围与实例升级策略（keep / follow_latest）。
-- 4. agent_instances.resolved_agent_versions：实例首次解析后保留的 Agent 版本（{"claude-code": "2.1.300"}）。

ALTER TABLE agent_definitions
    ADD COLUMN version_policy jsonb NOT NULL DEFAULT '{}'::jsonb;

INSERT INTO agent_definitions (id, key, display_name, t3_provider, kind, source, executable, env_requirements, auth_methods, enabled_by_default) VALUES
    ('agt_pi', 'pi', 'Pi', 'pi', 'builtin', '{"npm": "@earendil-works/pi-coding-agent"}', 'pi', '{}', '{api_key}', false),
    ('agt_antigravity', 'antigravity', 'Antigravity', 'antigravity', 'builtin', '{}', 'agy', '{}', '{api_key}', false)
ON CONFLICT (key) DO NOTHING;

UPDATE agent_definitions
SET source = jsonb_set(source, '{npm}', '"@opencode/cli"'::jsonb, true),
    updated_at = now()
WHERE key = 'opencode' AND kind = 'builtin' AND source->>'npm' = 'opencode-ai';

ALTER TABLE agent_versions
    ADD COLUMN upstream_published_at timestamptz;

ALTER TABLE tenant_agents
    ADD COLUMN version_range text NOT NULL DEFAULT '',
    ADD COLUMN upgrade_policy text NOT NULL DEFAULT 'keep'
        CHECK (upgrade_policy IN ('keep', 'follow_latest'));

ALTER TABLE agent_instances
    ADD COLUMN resolved_agent_versions jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE agent_instances
    DROP COLUMN resolved_agent_versions;

ALTER TABLE tenant_agents
    DROP COLUMN upgrade_policy,
    DROP COLUMN version_range;

ALTER TABLE agent_versions
    DROP COLUMN upstream_published_at;

UPDATE agent_definitions
SET source = jsonb_set(source, '{npm}', '"opencode-ai"'::jsonb, true),
    updated_at = now()
WHERE key = 'opencode' AND kind = 'builtin' AND source->>'npm' = '@opencode/cli';

DELETE FROM agent_definitions WHERE id IN ('agt_pi', 'agt_antigravity');

ALTER TABLE agent_definitions
    DROP COLUMN version_policy;
