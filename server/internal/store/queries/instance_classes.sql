-- 实例规格（M1b 任务 G1）。

-- name: ListInstanceClasses :many
SELECT * FROM instance_classes WHERE tenant_id = $1 ORDER BY cpu_millis, memory_bytes, key;

-- name: ListInstanceClassesForProject :many
-- 项目可用的规格：未限定项目的规格与指定给该项目的规格。
SELECT * FROM instance_classes
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (cardinality(allowed_project_ids) = 0 OR sqlc.arg('project_id')::text = ANY(allowed_project_ids))
ORDER BY cpu_millis, memory_bytes, key;

-- name: GetInstanceClass :one
SELECT * FROM instance_classes WHERE tenant_id = $1 AND id = $2;

-- name: GetInstanceClassByKey :one
SELECT * FROM instance_classes WHERE tenant_id = $1 AND key = $2;

-- name: GetDefaultInstanceClass :one
SELECT * FROM instance_classes WHERE tenant_id = $1 AND is_default;

-- name: CreateInstanceClass :one
INSERT INTO instance_classes (id, tenant_id, key, name, cpu_millis, memory_bytes, disk_bytes, sandbox_level,
                              allowed_target_types, allowed_project_ids, is_default, allow_member_ssh_targets)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING *;

-- name: UpdateInstanceClass :one
UPDATE instance_classes
SET name = sqlc.arg('name'), cpu_millis = sqlc.arg('cpu_millis'), memory_bytes = sqlc.arg('memory_bytes'),
    disk_bytes = sqlc.arg('disk_bytes'), sandbox_level = sqlc.arg('sandbox_level'),
    allowed_target_types = sqlc.arg('allowed_target_types'), allowed_project_ids = sqlc.arg('allowed_project_ids'),
    allow_member_ssh_targets = sqlc.arg('allow_member_ssh_targets'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ClearDefaultInstanceClass :exec
UPDATE instance_classes SET is_default = false, updated_at = now() WHERE tenant_id = $1 AND is_default;

-- name: SetDefaultInstanceClass :execrows
UPDATE instance_classes SET is_default = true, updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: DeleteInstanceClass :execrows
DELETE FROM instance_classes WHERE tenant_id = $1 AND id = $2 AND NOT is_default;

-- name: SeedInstanceClass :exec
-- 补齐默认规格：已存在同名规格时跳过（幂等，可并发调用）。
INSERT INTO instance_classes (id, tenant_id, key, name, cpu_millis, memory_bytes, disk_bytes, is_default)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT DO NOTHING;

-- name: CountInstanceClasses :one
SELECT count(*) FROM instance_classes WHERE tenant_id = $1;
