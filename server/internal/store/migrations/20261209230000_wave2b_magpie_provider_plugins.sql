-- +goose Up
-- Wave 2B 补充（D-129 / Magpie 插件供应商兼容）：
-- 1. model_gateway_providers.upstream_provider 新增 'magpie_plugin'，通过 OpenCode v1 / Magpie 插件接入上游供应商，
--    账户凭据仍经 secrets 信封加密存库、仅在 Gateway 内存解密传给隔离的插件宿主进程，严禁明文落盘。
-- 2. 新增 model_gateway_provider_plugins（租户级已安装的 Magpie/OpenCode v1 供应商插件清单，严格 FORCE RLS 隔离，
--    默认受 D-129 平台+租户双层开关 allow_provider_plugins && model_gateway_provider_plugins 门控）。
ALTER TABLE model_gateway_providers
    DROP CONSTRAINT model_gateway_providers_upstream_provider_check,
    ADD CONSTRAINT model_gateway_providers_upstream_provider_check
        CHECK (upstream_provider IN ('', 'anthropic', 'openai', 'gemini', 'openai_compatible', 'bedrock', 'vertex', 'azure', 'magpie_plugin'));

CREATE TABLE model_gateway_provider_plugins (
    id                    text PRIMARY KEY,
    tenant_id             text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    spec                  text NOT NULL,
    package_name          text NOT NULL DEFAULT '',
    resolved_version      text NOT NULL DEFAULT '',
    package_digest        text NOT NULL DEFAULT '',
    provider_id           text NOT NULL DEFAULT '',
    display_name          text NOT NULL DEFAULT '',
    website               text NOT NULL DEFAULT '',
    default_npm           text NOT NULL DEFAULT '',
    default_api_url       text NOT NULL DEFAULT '',
    status                text NOT NULL DEFAULT 'installed'
                              CHECK (status IN ('installed', 'ready', 'disabled', 'error')),
    last_error            text NOT NULL DEFAULT '',
    auth_methods          jsonb NOT NULL DEFAULT '[]'::jsonb,
    plugin_options_schema jsonb NOT NULL DEFAULT '[]'::jsonb,
    plugin_options        jsonb NOT NULL DEFAULT '{}'::jsonb,
    discovered_models     jsonb NOT NULL DEFAULT '[]'::jsonb,
    capabilities          jsonb NOT NULL DEFAULT '{}'::jsonb,
    installed_at          timestamptz NOT NULL DEFAULT now(),
    synced_at             timestamptz,
    updated_at            timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, spec)
);
CREATE INDEX model_gateway_provider_plugins_tenant_installed
    ON model_gateway_provider_plugins (tenant_id, installed_at DESC);
CREATE INDEX model_gateway_provider_plugins_tenant_provider
    ON model_gateway_provider_plugins (tenant_id, provider_id);

ALTER TABLE model_gateway_provider_plugins ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_gateway_provider_plugins FORCE ROW LEVEL SECURITY;
CREATE POLICY model_gateway_provider_plugins_scope ON model_gateway_provider_plugins
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON model_gateway_provider_plugins TO opengent_app;

-- +goose Down
DROP TABLE model_gateway_provider_plugins;

SELECT set_config('app.platform_scope', 'on', true);
UPDATE model_gateway_providers SET upstream_provider = 'openai_compatible', status = 'disabled' WHERE upstream_provider = 'magpie_plugin';
SELECT set_config('app.platform_scope', '', true);

ALTER TABLE model_gateway_providers
    DROP CONSTRAINT model_gateway_providers_upstream_provider_check,
    ADD CONSTRAINT model_gateway_providers_upstream_provider_check
        CHECK (upstream_provider IN ('', 'anthropic', 'openai', 'gemini', 'openai_compatible', 'bedrock', 'vertex', 'azure'));
