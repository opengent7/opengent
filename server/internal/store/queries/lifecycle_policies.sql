-- name: UpsertLifecyclePolicy :one
INSERT INTO lifecycle_policies (id, tenant_id, level, scope_id, settings, bounded, updated_by)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (tenant_id, level, scope_id) DO UPDATE
SET settings = EXCLUDED.settings, bounded = EXCLUDED.bounded, updated_by = EXCLUDED.updated_by, updated_at = now()
RETURNING *;

-- name: GetLifecyclePolicy :one
SELECT * FROM lifecycle_policies WHERE tenant_id = $1 AND level = $2 AND scope_id = $3;

-- name: DeleteLifecyclePolicy :execrows
DELETE FROM lifecycle_policies WHERE tenant_id = $1 AND level = $2 AND scope_id = $3;

-- name: ListLifecyclePolicies :many
SELECT * FROM lifecycle_policies
WHERE tenant_id = sqlc.arg('tenant_id') AND (sqlc.narg('level')::text IS NULL OR level = sqlc.narg('level'))
ORDER BY level, scope_id;

-- name: ListLifecyclePolicyLayers :many
SELECT * FROM lifecycle_policies
WHERE tenant_id = sqlc.arg('tenant_id')
  AND ((level = 'tenant' AND scope_id = sqlc.arg('tenant_id'))
    OR (level = 'project' AND scope_id = sqlc.arg('project_id'))
    OR (level = 'target' AND scope_id = sqlc.arg('target_id'))
    OR (level = 'instance_class' AND scope_id = sqlc.arg('class_id'))
    OR (level = 'instance' AND scope_id = sqlc.arg('instance_id')));

-- name: ListInstanceLifecyclePolicyLayersByInstanceID :many
SELECT p.*
FROM agent_instances i
LEFT JOIN instance_classes ic
  ON ic.tenant_id = i.tenant_id AND ic.key = i.instance_class
JOIN lifecycle_policies p
  ON p.tenant_id = i.tenant_id
 AND ((p.level = 'tenant' AND p.scope_id = i.tenant_id)
   OR (p.level = 'project' AND p.scope_id = i.project_id)
   OR (p.level = 'target' AND p.scope_id = i.target_id)
   OR (p.level = 'instance_class' AND p.scope_id = ic.id)
   OR (p.level = 'instance' AND p.scope_id = i.id))
WHERE i.tenant_id = sqlc.arg('tenant_id')
  AND i.id = sqlc.arg('instance_id');
