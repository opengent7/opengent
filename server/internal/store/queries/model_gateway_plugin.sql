-- name: ListPlatformModelGatewayPlugins :many
-- scope: platform 超级管理员查看平台模型网关插件目录与跨租户连接计数。
SELECT g.id, g.plugin_key, g.platform_status, g.tenant_default_status, g.allow_dedicated_management, g.updated_by, g.created_at, g.updated_at,
       (SELECT count(DISTINCT p.tenant_id) FROM model_gateway_providers p WHERE p.plugin_key = g.plugin_key)::bigint AS tenants_with_connections,
       (SELECT count(*) FROM model_gateway_providers p WHERE p.plugin_key = g.plugin_key AND p.management_scope = 'dedicated')::bigint AS dedicated_connections,
       (SELECT count(*) FROM tenants t WHERE t.status <> 'deleting'
          AND NOT EXISTS (SELECT 1 FROM tenant_model_gateway_plugins s WHERE s.tenant_id = t.id AND s.plugin_id = g.id))::bigint AS tenants_using_default
FROM model_gateway_plugins g
ORDER BY g.plugin_key;

-- name: GetModelGatewayPlugin :one
SELECT * FROM model_gateway_plugins WHERE id = $1;

-- name: SetModelGatewayPluginPlatformStatus :one
UPDATE model_gateway_plugins
SET platform_status = sqlc.arg('platform_status'), updated_by = sqlc.narg('updated_by'), updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayPluginTenantDefault :one
UPDATE model_gateway_plugins
SET tenant_default_status = sqlc.arg('tenant_default_status'), updated_by = sqlc.narg('updated_by'), updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayPluginDedicatedManagement :one
UPDATE model_gateway_plugins
SET allow_dedicated_management = sqlc.arg('allow_dedicated_management'), updated_by = sqlc.narg('updated_by'), updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ListTenantModelGatewayPlugins :many
SELECT g.id, g.plugin_key, g.platform_status, g.tenant_default_status, g.allow_dedicated_management, t.status AS tenant_status,
       t.updated_by AS tenant_updated_by, t.updated_at AS tenant_updated_at,
       (SELECT count(*) FROM model_gateway_providers p
        WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.plugin_key = g.plugin_key)::bigint AS connection_count
FROM model_gateway_plugins g
LEFT JOIN tenant_model_gateway_plugins t ON t.tenant_id = sqlc.arg('tenant_id') AND t.plugin_id = g.id
ORDER BY g.plugin_key;

-- name: ListTenantModelGatewayPluginStates :many
SELECT g.plugin_key, g.platform_status, g.tenant_default_status, g.allow_dedicated_management, t.status AS tenant_status
FROM model_gateway_plugins g
LEFT JOIN tenant_model_gateway_plugins t ON t.tenant_id = sqlc.arg('tenant_id') AND t.plugin_id = g.id;

-- name: GetTenantModelGatewayPluginState :one
SELECT g.id, g.plugin_key, g.platform_status, g.tenant_default_status, g.allow_dedicated_management, t.status AS tenant_status
FROM model_gateway_plugins g
LEFT JOIN tenant_model_gateway_plugins t ON t.tenant_id = sqlc.arg('tenant_id') AND t.plugin_id = g.id
WHERE g.plugin_key = sqlc.arg('plugin_key');

-- name: LockModelGatewayPlugin :one
-- 启停时锁住平台行，与超级管理员的允许 / 禁止串行（禁止之后不会再有租户启用成功）。
SELECT id, plugin_key, platform_status, tenant_default_status FROM model_gateway_plugins WHERE id = $1 FOR SHARE;

-- name: UpsertTenantModelGatewayPlugin :one
INSERT INTO tenant_model_gateway_plugins (tenant_id, plugin_id, status, updated_by)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('plugin_id'), sqlc.arg('status'), sqlc.narg('updated_by'))
ON CONFLICT (tenant_id, plugin_id) DO UPDATE
SET status = EXCLUDED.status, updated_by = EXCLUDED.updated_by, updated_at = now()
RETURNING *;
