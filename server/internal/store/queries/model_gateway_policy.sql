-- name: ListModelGatewayPolicies :many
SELECT * FROM model_gateway_policies
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('after_priority')::integer IS NULL
       OR (priority, id) > (sqlc.narg('after_priority')::integer, sqlc.narg('after_id')::text))
ORDER BY priority ASC, id ASC
LIMIT sqlc.arg('page_limit');

-- name: ListEnabledModelGatewayPolicies :many
SELECT * FROM model_gateway_policies
WHERE tenant_id = $1 AND enabled = true
ORDER BY priority ASC, id ASC
LIMIT 100;

-- name: ListAllModelGatewayPolicies :many
SELECT * FROM model_gateway_policies
WHERE tenant_id = $1
ORDER BY priority ASC, id ASC;

-- name: ListAllModelGatewayPoliciesForUpdate :many
SELECT * FROM model_gateway_policies
WHERE tenant_id = $1
ORDER BY id ASC
FOR UPDATE;

-- name: LockTenantModelGatewayPolicies :exec
-- 同一租户内创建策略时串行化数量上限（100）检查；事务结束自动释放。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.model_gateway_policies:' || sqlc.arg('tenant_id')::text, 0));

-- name: CountModelGatewayPolicies :one
SELECT count(*)::bigint FROM model_gateway_policies
WHERE tenant_id = $1;

-- name: GetModelGatewayPolicy :one
SELECT * FROM model_gateway_policies
WHERE tenant_id = $1 AND id = $2;

-- name: GetModelGatewayPolicyForUpdate :one
SELECT * FROM model_gateway_policies
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: CreateModelGatewayPolicy :one
INSERT INTO model_gateway_policies (
    id, tenant_id, name, description, enabled, priority, mode, conditions, actions, created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
RETURNING *;

-- name: UpdateModelGatewayPolicy :one
UPDATE model_gateway_policies
SET name        = $3,
    description = $4,
    enabled     = $5,
    priority    = $6,
    mode        = $7,
    conditions  = $8,
    actions     = $9,
    updated_at  = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: UpdateModelGatewayPoliciesBatch :exec
WITH req AS (
    SELECT
        unnest(sqlc.arg('ids')::text[]) AS id,
        unnest(sqlc.arg('enableds')::boolean[]) AS enabled,
        unnest(sqlc.arg('conditions_list')::text[]) AS conditions,
        unnest(sqlc.arg('actions_list')::text[]) AS actions
)
UPDATE model_gateway_policies p
SET enabled    = req.enabled,
    conditions = req.conditions::jsonb,
    actions    = req.actions::jsonb,
    updated_at = now()
FROM req
WHERE p.tenant_id = sqlc.arg('tenant_id')
  AND p.id = req.id;

-- name: DeleteModelGatewayPolicy :execrows
DELETE FROM model_gateway_policies
WHERE tenant_id = $1 AND id = $2;

-- name: ListExistingProjectIDs :many
SELECT id FROM projects
WHERE tenant_id = $1 AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListExistingModelRouteGroupIDs :many
SELECT id FROM model_route_groups
WHERE tenant_id = $1 AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListExistingModelGatewayProviderIDs :many
SELECT id FROM model_gateway_providers
WHERE tenant_id = $1 AND id = ANY(sqlc.arg('ids')::text[]);
