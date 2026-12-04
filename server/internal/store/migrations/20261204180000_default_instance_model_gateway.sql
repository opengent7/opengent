-- +goose Up
-- 租户安全策略 instance_model_gateway 默认值改为开启（统一到平台内置 Magpie 模型网关，D-123）。
-- 升级保护：已有存量租户若尚未显式设置 instance_model_gateway、已经配置了单连接模型供应商
-- （model_providers）且尚未发布任何模型路由组，则显式写入 instance_model_gateway = false，
-- 避免升级后原有单连接供应商在实例下次启动/唤醒时失效。新租户与已发布路由组的租户自动继承默认值 true。
SELECT set_config('app.platform_scope', 'on', true);

UPDATE tenants t
SET security_policy = COALESCE(t.security_policy, '{}'::jsonb) || '{"instance_model_gateway": false}'::jsonb
WHERE NOT (COALESCE(t.security_policy, '{}'::jsonb) ? 'instance_model_gateway')
  AND EXISTS (SELECT 1 FROM model_providers mp WHERE mp.tenant_id = t.id)
  AND NOT EXISTS (
    SELECT 1 FROM model_route_groups mrg
    WHERE mrg.tenant_id = t.id AND mrg.status = 'published'
  );

-- +goose Down
-- 保留已写入的显式策略值，不覆盖管理员在升级后可能调整过的配置。
SELECT 1;
