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
-- 某个实例（或项目 / 目标 / 规格组合）适用的各层策略；空字符串的参数不匹配任何行。
SELECT * FROM lifecycle_policies
WHERE tenant_id = sqlc.arg('tenant_id')
  AND ((level = 'tenant' AND scope_id = sqlc.arg('tenant_id'))
    OR (level = 'project' AND scope_id = sqlc.arg('project_id'))
    OR (level = 'target' AND scope_id = sqlc.arg('target_id'))
    OR (level = 'instance_class' AND scope_id = sqlc.arg('class_id'))
    OR (level = 'instance' AND scope_id = sqlc.arg('instance_id')));
