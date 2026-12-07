-- +goose Up
-- 阶段 4（D-127）：受控扩展能力——扩展内置摘要校验外部连接器目录（LiteLLM Proxy）与租户级声明式模型网关策略规则。

-- 1. 扩展模型网关插件目录与供应商连接的 plugin_key 约束以容纳 litellm（固定 ID mgp_00000000000000000000000005，默认停用）。
ALTER TABLE model_gateway_providers DROP CONSTRAINT model_gateway_providers_plugin_key_check;
ALTER TABLE model_gateway_providers ADD CONSTRAINT model_gateway_providers_plugin_key_check
    CHECK (plugin_key IN ('opengent', 'cliproxyapi', 'new-api', 'sub2api', 'litellm'));

ALTER TABLE model_gateway_plugins DROP CONSTRAINT model_gateway_plugins_plugin_key_check;
ALTER TABLE model_gateway_plugins ADD CONSTRAINT model_gateway_plugins_plugin_key_check
    CHECK (plugin_key IN ('opengent', 'cliproxyapi', 'new-api', 'sub2api', 'litellm'));

INSERT INTO model_gateway_plugins (id, plugin_key, tenant_default_status)
VALUES ('mgp_00000000000000000000000005', 'litellm', 'disabled')
ON CONFLICT (id) DO NOTHING;

-- 2. 租户级声明式模型网关策略规则（纯声明式条件与有界动作，零任意代码执行，强制行级安全隔离）。
CREATE TABLE model_gateway_policies (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name        text NOT NULL,
    description text NOT NULL DEFAULT '',
    enabled     boolean NOT NULL DEFAULT true,
    priority    integer NOT NULL DEFAULT 100 CHECK (priority >= 0 AND priority <= 10000),
    mode        text NOT NULL DEFAULT 'enforce' CHECK (mode IN ('enforce', 'audit_only')),
    conditions  jsonb NOT NULL DEFAULT '{}'::jsonb,
    actions     jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_by  text REFERENCES users (id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);
CREATE INDEX model_gateway_policies_tenant_eval ON model_gateway_policies (tenant_id, enabled, priority, id);
CREATE INDEX model_gateway_policies_tenant_created ON model_gateway_policies (tenant_id, created_at, id);
CREATE INDEX model_gateway_policies_created_by ON model_gateway_policies (created_by);
ALTER TABLE model_gateway_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_gateway_policies FORCE ROW LEVEL SECURITY;
CREATE POLICY model_gateway_policies_scope ON model_gateway_policies
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
-- 按与 buildModelRoute / Up 一致的锁序（model_gateway_providers → model_gateway_plugins → model_gateway_policies）加锁，杜绝滚动降级期间 AB/BA 死锁。
-- +goose StatementBegin
DO $$
DECLARE
    litellm_count bigint;
BEGIN
    LOCK TABLE model_gateway_providers IN ACCESS EXCLUSIVE MODE;
    PERFORM set_config('app.platform_scope', 'on', true);
    SELECT count(*) INTO litellm_count FROM model_gateway_providers WHERE plugin_key = 'litellm';
    PERFORM set_config('app.platform_scope', '', true);
    IF litellm_count > 0 THEN
        RAISE EXCEPTION 'cannot downgrade phase4 migration while % litellm model_gateway_providers rows exist', litellm_count;
    END IF;
END $$;
-- +goose StatementEnd

LOCK TABLE model_gateway_plugins IN ACCESS EXCLUSIVE MODE;

SELECT set_config('app.platform_scope', 'on', true);
DELETE FROM tenant_model_gateway_plugins WHERE plugin_id = 'mgp_00000000000000000000000005';
SELECT set_config('app.platform_scope', '', true);

DELETE FROM model_gateway_plugins WHERE id = 'mgp_00000000000000000000000005';

ALTER TABLE model_gateway_plugins DROP CONSTRAINT model_gateway_plugins_plugin_key_check;
ALTER TABLE model_gateway_plugins ADD CONSTRAINT model_gateway_plugins_plugin_key_check
    CHECK (plugin_key IN ('opengent', 'cliproxyapi', 'new-api', 'sub2api'));

ALTER TABLE model_gateway_providers DROP CONSTRAINT model_gateway_providers_plugin_key_check;
ALTER TABLE model_gateway_providers ADD CONSTRAINT model_gateway_providers_plugin_key_check
    CHECK (plugin_key IN ('opengent', 'cliproxyapi', 'new-api', 'sub2api'));

DROP TABLE model_gateway_policies;
