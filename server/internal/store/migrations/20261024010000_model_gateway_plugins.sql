-- +goose Up
-- 模型网关插件目录（plan-model-gateway-plugins.md §6.1、§8，M6 L 阶段 5）：插件随 Gateway 编译注册（manifest 与摘要在
-- server/internal/modelgateway/catalog），数据库只保存平台允许 / 禁止与租户启用状态。

-- 平台级的插件登记：每个插件一行，ID 固定（各部署相同，与 domain.GatewayPluginIDs 一致）。与 platform_settings 一样
-- 不属于任何租户、不启用 RLS；只有超级管理员能修改 platform_status（service 层授权），不能删除。
CREATE TABLE model_gateway_plugins (
    id              text PRIMARY KEY,
    plugin_key      text NOT NULL UNIQUE CHECK (plugin_key IN ('opengent', 'cliproxyapi', 'new-api', 'sub2api')),
    platform_status text NOT NULL DEFAULT 'allowed' CHECK (platform_status IN ('allowed', 'denied')),
    updated_by      text REFERENCES users (id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX model_gateway_plugins_updated_by ON model_gateway_plugins (updated_by);
INSERT INTO model_gateway_plugins (id, plugin_key) VALUES
    ('mgp_00000000000000000000000001', 'opengent'),
    ('mgp_00000000000000000000000002', 'cliproxyapi'),
    ('mgp_00000000000000000000000003', 'new-api'),
    ('mgp_00000000000000000000000004', 'sub2api');
REVOKE DELETE ON model_gateway_plugins FROM opengent_app;

-- 租户的插件启用状态。没有记录时取默认值（domain.GatewayPluginDefaultStatus）：自有内核 opengent 启用，外部 connector 停用。
-- 停用只拒绝新请求与新建 / 修改连接，连接、账户、目录、路由组与账本都保留。
CREATE TABLE tenant_model_gateway_plugins (
    tenant_id  text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_id  text NOT NULL REFERENCES model_gateway_plugins (id) ON DELETE CASCADE,
    status     text NOT NULL CHECK (status IN ('enabled', 'disabled')),
    updated_by text REFERENCES users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, plugin_id)
);
CREATE INDEX tenant_model_gateway_plugins_plugin ON tenant_model_gateway_plugins (plugin_id);
CREATE INDEX tenant_model_gateway_plugins_updated_by ON tenant_model_gateway_plugins (updated_by);
ALTER TABLE tenant_model_gateway_plugins ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_model_gateway_plugins FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_model_gateway_plugins_scope ON tenant_model_gateway_plugins
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 向后兼容：已经有某插件连接的租户，该插件记为启用（外部连接在升级后照常工作）。表强制 RLS，迁移以平台作用域读取。
SELECT set_config('app.platform_scope', 'on', true);
INSERT INTO tenant_model_gateway_plugins (tenant_id, plugin_id, status)
SELECT DISTINCT p.tenant_id, g.id, 'enabled'
FROM model_gateway_providers p
JOIN model_gateway_plugins g ON g.plugin_key = p.plugin_key;
SELECT set_config('app.platform_scope', '', true);

-- 请求账本的错误分类增加 plugin_disabled：路由组成员都因插件不可用被跳过时请求以 denied 结束。尝试记录不变（被跳过的成员
-- 不调用上游，没有尝试）。向前兼容：上一版本不写这个取值，读取时按字符串返回。
ALTER TABLE llm_usage_events DROP CONSTRAINT llm_usage_events_error_class_check;
ALTER TABLE llm_usage_events ADD CONSTRAINT llm_usage_events_error_class_check CHECK (error_class IN (
    'none', 'denied', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream', 'client_aborted', 'internal',
    'plugin_disabled'));

-- +goose Down
-- 事件表只追加；回退时把新分类并入 denied（同为拒绝），再恢复原约束。
SELECT set_config('app.platform_scope', 'on', true);
UPDATE llm_usage_events SET error_class = 'denied' WHERE error_class = 'plugin_disabled';
SELECT set_config('app.platform_scope', '', true);
ALTER TABLE llm_usage_events DROP CONSTRAINT llm_usage_events_error_class_check;
ALTER TABLE llm_usage_events ADD CONSTRAINT llm_usage_events_error_class_check CHECK (error_class IN (
    'none', 'denied', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream', 'client_aborted', 'internal'));
DROP TABLE tenant_model_gateway_plugins;
DROP TABLE model_gateway_plugins;
