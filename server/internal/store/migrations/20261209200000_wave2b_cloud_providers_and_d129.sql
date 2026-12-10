-- +goose Up
-- Wave 2B (D-129 / D-133):
-- 1. model_gateway_providers 扩展支持 AWS Bedrock / GCP Vertex / Azure OpenAI 企业云供应商、api-key 认证头与非敏感云路由配置（upstream_config）。
-- 2. 新增 llm_request_payloads（仅在 D-129 平台主开关 + 租户显式开关同时开启时写入，严格按租户 FORCE RLS 隔离，含脱敏/截断后的正文预览、PII 对照与上游错误摘要，严禁含密钥明文）。
ALTER TABLE model_gateway_providers
    DROP CONSTRAINT model_gateway_providers_upstream_provider_check,
    ADD CONSTRAINT model_gateway_providers_upstream_provider_check
        CHECK (upstream_provider IN ('', 'anthropic', 'openai', 'gemini', 'openai_compatible', 'bedrock', 'vertex', 'azure')),
    DROP CONSTRAINT model_gateway_providers_auth_header_check,
    ADD CONSTRAINT model_gateway_providers_auth_header_check
        CHECK (auth_header IN ('', 'x-api-key', 'bearer', 'api-key', 'both')),
    ADD COLUMN upstream_config jsonb NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE llm_request_payloads (
    request_id            text PRIMARY KEY,
    tenant_id             text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id            text NOT NULL,
    user_id               text NOT NULL,
    occurred_at           timestamptz NOT NULL,
    request_body          text,
    response_body         text,
    truncated             boolean NOT NULL DEFAULT false,
    pii_records           jsonb NOT NULL DEFAULT '[]'::jsonb,
    upstream_error_detail text,
    expires_at            timestamptz NOT NULL,
    created_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX llm_request_payloads_tenant_occurred ON llm_request_payloads (tenant_id, occurred_at DESC);
CREATE INDEX llm_request_payloads_expires ON llm_request_payloads (expires_at);
ALTER TABLE llm_request_payloads ENABLE ROW LEVEL SECURITY;
ALTER TABLE llm_request_payloads FORCE ROW LEVEL SECURITY;
CREATE POLICY llm_request_payloads_scope ON llm_request_payloads
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON llm_request_payloads TO opengent_app;

-- +goose Down
DROP TABLE llm_request_payloads;

SELECT set_config('app.platform_scope', 'on', true);
UPDATE model_gateway_providers SET auth_header = '' WHERE auth_header = 'api-key';
UPDATE model_gateway_providers SET upstream_provider = 'openai_compatible', status = 'disabled' WHERE upstream_provider IN ('bedrock', 'vertex', 'azure');
SELECT set_config('app.platform_scope', '', true);

ALTER TABLE model_gateway_providers
    DROP COLUMN upstream_config,
    DROP CONSTRAINT model_gateway_providers_auth_header_check,
    ADD CONSTRAINT model_gateway_providers_auth_header_check
        CHECK (auth_header IN ('', 'x-api-key', 'bearer', 'both')),
    DROP CONSTRAINT model_gateway_providers_upstream_provider_check,
    ADD CONSTRAINT model_gateway_providers_upstream_provider_check
        CHECK (upstream_provider IN ('', 'anthropic', 'openai', 'gemini', 'openai_compatible'));
