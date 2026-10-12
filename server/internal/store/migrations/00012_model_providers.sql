-- +goose Up
-- 模型供应商（M1a 任务 B6，需求文档 §6.5、§10.2.9）：租户级，每种类型最多一条；API Key 信封加密（D-018），只写不读。
-- M1a 的供应商对租户内全部项目可用，按项目限定（allowed_project_ids）与三作用域密钥在 M1b。

CREATE TABLE model_providers (
    id           text PRIMARY KEY,
    tenant_id    text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    -- anthropic：Anthropic 兼容接口，供 Claude Code 使用；openai：OpenAI 兼容接口（Responses API），供 Codex 使用。
    type         text NOT NULL CHECK (type IN ('anthropic', 'openai')),
    name         text NOT NULL,
    base_url     text NOT NULL DEFAULT '',
    api_key_enc  bytea NOT NULL,
    api_key_last4 text NOT NULL,
    -- 可用模型：[{"slug": "...", "name": "..."}]，第一个为默认模型。
    models       jsonb NOT NULL DEFAULT '[]',
    created_by   text REFERENCES users (id) ON DELETE SET NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, type)
);
CREATE INDEX model_providers_created_by ON model_providers (created_by);

ALTER TABLE model_providers ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_providers FORCE ROW LEVEL SECURITY;
CREATE POLICY model_providers_scope ON model_providers USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE model_providers;
