-- name: GetModelGatewaySettings :one
SELECT model_gateway FROM platform_settings WHERE id = 'default';

-- name: SetModelGatewaySettings :one
UPDATE platform_settings SET model_gateway = $1, updated_at = now() WHERE id = 'default' RETURNING model_gateway;

-- name: SetProjectModelKeyIssuers :one
UPDATE projects SET model_key_issuers = sqlc.arg('model_key_issuers'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderEffortRounding :one
UPDATE model_gateway_providers SET effort_rounding = sqlc.arg('effort_rounding'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderManagementOptions :one
UPDATE model_gateway_providers SET reconcile_quota_per_unit = sqlc.arg('reconcile_quota_per_unit'),
    reconcile_scope = sqlc.arg('reconcile_scope'), rotation_delete_original_key = sqlc.arg('rotation_delete_original_key'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderSingleUpstreamAccount :one
UPDATE model_gateway_providers SET single_upstream_account = sqlc.arg('single_upstream_account'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;
