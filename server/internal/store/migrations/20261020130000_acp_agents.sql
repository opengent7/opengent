-- +goose Up
-- 经审核的 ACP Agent（M6 A1，D-074，plan-m6-p2.md 第八节）。
-- agent_definitions.kind 区分内置 Provider（builtin）与经 T3 acpRegistry 驱动以 source=local 启动的 ACP Agent（acp）。
-- acp 记录注册表 id、ACP 启动参数、authMethodId、所需的模型供应商类型、包装脚本名与 npm 包名，只对 kind=acp 有意义。
ALTER TABLE agent_definitions
    ADD COLUMN kind text NOT NULL DEFAULT 'builtin' CHECK (kind IN ('builtin', 'acp')),
    ADD COLUMN acp jsonb,
    ADD CONSTRAINT agent_definitions_acp_check
        CHECK ((kind = 'acp') = (acp IS NOT NULL) AND (kind <> 'acp' OR t3_provider = 'acpRegistry'));

-- 条目只由迁移预置（不开放任意新建），版本与制品由超级管理员登记。Gemini 需要 gemini 供应商类型（A4），
-- 在此之前租户启用后也不会下发。
INSERT INTO agent_definitions (id, key, display_name, t3_provider, kind, acp, source, executable, env_requirements, auth_methods, enabled_by_default) VALUES
    ('agt_qwen_code', 'qwen-code', 'Qwen Code', 'acpRegistry', 'acp',
     '{"registry_id": "qwen-code", "npm_package": "@qwen-code/qwen-code", "args": ["--acp"], "auth_method_id": "openai", "model_provider_type": "openai", "wrapper": "qwen"}',
     '{"npm": "@qwen-code/qwen-code"}', 'qwen', '{OPENAI_API_KEY,OPENAI_BASE_URL,OPENAI_MODEL}', '{api_key}', false),
    ('agt_gemini', 'gemini', 'Gemini CLI', 'acpRegistry', 'acp',
     '{"registry_id": "gemini", "npm_package": "@google/gemini-cli", "args": ["--acp"], "auth_method_id": "gemini-api-key", "model_provider_type": "gemini", "wrapper": "gemini"}',
     '{"npm": "@google/gemini-cli"}', 'gemini', '{GEMINI_API_KEY,GOOGLE_GEMINI_BASE_URL}', '{api_key}', false);

-- 租户对 Agent 的启用与固定版本（§9.5"租户默认"的落脚点）。没有记录时内置 Agent 视为启用、ACP Agent 视为未启用；
-- pinned_version_id 为空表示跟随 stable 通道的最新发布版本。
CREATE TABLE tenant_agents (
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    agent_id          text NOT NULL REFERENCES agent_definitions (id) ON DELETE CASCADE,
    enabled           boolean NOT NULL DEFAULT false,
    pinned_version_id text REFERENCES agent_versions (id) ON DELETE SET NULL,
    updated_by        text REFERENCES users (id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, agent_id)
);
CREATE INDEX tenant_agents_agent ON tenant_agents (agent_id);
CREATE INDEX tenant_agents_pinned_version ON tenant_agents (pinned_version_id);
CREATE INDEX tenant_agents_updated_by ON tenant_agents (updated_by);
ALTER TABLE tenant_agents ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_agents FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_agents_scope ON tenant_agents USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE tenant_agents;
DELETE FROM agent_definitions WHERE kind = 'acp';
ALTER TABLE agent_definitions DROP CONSTRAINT agent_definitions_acp_check;
ALTER TABLE agent_definitions DROP COLUMN acp;
ALTER TABLE agent_definitions DROP COLUMN kind;
