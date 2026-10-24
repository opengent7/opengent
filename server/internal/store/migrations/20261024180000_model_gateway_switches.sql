-- +goose Up
-- 模型网关已确认默认做法的管理员开关（产品负责人 2026-10-24，D-084；待确认第 91、148、150、151、152、155 项）。默认值保持
-- 原行为。租户策略中的签发人范围与每人 Key 数上限在 tenants.security_policy（JSONB，缺省键取默认值），这里只增加需要独立列的项：
--
-- 1. model_gateway_plugins.tenant_default_status（第 91 项）：租户没有设置过时插件的状态。回填为原来的固定默认值
--    （domain.GatewayPluginDefaultStatus：自有内核 opengent 启用，外部 connector 停用），升级后行为不变；旧版本不读这一列。
-- 2. platform_settings.model_gateway（第 148、150、152、155 项）：新租户的虚拟 Key 默认值、个人 API Token 能否管理模型 Key、
--    虚拟 Key 推理请求审计、推理强度取舍方向。'{}' 即全部默认值。
-- 3. projects.model_key_issuers（第 151 项）：项目对"谁能签发模型 API Key"的覆盖，inherit 取租户策略。
-- 4. model_gateway_providers.effort_rounding（第 155 项）：连接对推理强度取舍方向的覆盖，inherit 取平台设置。
ALTER TABLE model_gateway_plugins
    ADD COLUMN tenant_default_status text NOT NULL DEFAULT 'disabled' CHECK (tenant_default_status IN ('enabled', 'disabled'));
UPDATE model_gateway_plugins SET tenant_default_status = 'enabled' WHERE plugin_key = 'opengent';

ALTER TABLE platform_settings ADD COLUMN model_gateway jsonb NOT NULL DEFAULT '{}'::jsonb;

ALTER TABLE projects
    ADD COLUMN model_key_issuers text NOT NULL DEFAULT 'inherit' CHECK (model_key_issuers IN ('inherit', 'all_members', 'project_admins'));

ALTER TABLE model_gateway_providers
    ADD COLUMN effort_rounding text NOT NULL DEFAULT 'inherit' CHECK (effort_rounding IN ('inherit', 'up', 'down'));

-- +goose Down
ALTER TABLE model_gateway_providers DROP COLUMN effort_rounding;
ALTER TABLE projects DROP COLUMN model_key_issuers;
ALTER TABLE platform_settings DROP COLUMN model_gateway;
ALTER TABLE model_gateway_plugins DROP COLUMN tenant_default_status;
