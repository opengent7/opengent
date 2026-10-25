-- 模型网关已确认默认做法的管理员开关（D-084；待确认第 148、150、151、152、155 项）。插件目录的租户默认值（第 91 项）在
-- model_gateway_plugin.sql。

-- name: GetModelGatewaySettings :one
-- 模型网关的平台设置。platform_settings 不属于租户、没有 RLS，Gateway 与签发接口在租户作用域内也能读取。
SELECT model_gateway FROM platform_settings WHERE id = 'default';

-- name: SetModelGatewaySettings :one
UPDATE platform_settings SET model_gateway = $1, updated_at = now() WHERE id = 'default' RETURNING model_gateway;

-- name: SetProjectModelKeyIssuers :one
-- 项目对"谁能签发模型 API Key"的覆盖（inherit / all_members / project_admins）。
UPDATE projects SET model_key_issuers = sqlc.arg('model_key_issuers'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderEffortRounding :one
-- 连接对推理强度取舍方向的覆盖（inherit / up / down）。
UPDATE model_gateway_providers SET effort_rounding = sqlc.arg('effort_rounding'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderManagementOptions :one
-- 外部连接管理通道的连接选项（第 179、180、182 项）。
UPDATE model_gateway_providers SET reconcile_quota_per_unit = sqlc.arg('reconcile_quota_per_unit'),
    reconcile_scope = sqlc.arg('reconcile_scope'), rotation_delete_original_key = sqlc.arg('rotation_delete_original_key'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderSingleUpstreamAccount :one
-- 外部连接的“模型在后端只有一个上游账户”确认（第 195 项）：开启后为这个连接登记 Responses 的 continuation 绑定。
UPDATE model_gateway_providers SET single_upstream_account = sqlc.arg('single_upstream_account'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;
