-- 实例快照（需求文档 §5.3.7；M2 S2）。

-- name: CreateSnapshot :one
INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, object_key, runtime_version_id, operation_id, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: GetSnapshot :one
SELECT * FROM snapshots WHERE tenant_id = $1 AND instance_id = $2 AND id = $3;

-- name: LockSnapshot :one
SELECT * FROM snapshots WHERE tenant_id = $1 AND instance_id = $2 AND id = $3 FOR UPDATE;

-- name: ListInstanceSnapshotsPage :many
-- 实例的快照，最新的在前，按 (created_at, id) 倒序游标分页。
SELECT * FROM snapshots
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: SetSnapshotStatus :one
UPDATE snapshots SET status = $3, error = $4, updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: CompleteSnapshot :one
UPDATE snapshots SET status = 'available', size_bytes = $3, segments = $4, error = '', completed_at = now(), updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: GetSnapshotByID :one
SELECT * FROM snapshots WHERE tenant_id = $1 AND id = $2;

-- name: StartSnapshotUpload :one
-- 进入上传：第一次调用写入被封装的数据密钥，之后的重试沿用已有密钥（同一快照的段必须用同一个密钥加密）。
UPDATE snapshots SET status = 'uploading', wrapped_key = coalesce(wrapped_key, sqlc.arg('wrapped_key')), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('pending', 'uploading')
RETURNING *;

-- name: FailSnapshot :exec
-- 未完成的快照标记为失败（已完成或正在删除的不变）。
UPDATE snapshots SET status = 'failed', error = $3, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status IN ('pending', 'uploading');

-- name: LatestAvailableSnapshot :one
SELECT * FROM snapshots
WHERE tenant_id = $1 AND instance_id = $2 AND status = 'available'
ORDER BY completed_at DESC, id DESC
LIMIT 1;

-- name: DeleteSnapshot :exec
DELETE FROM snapshots WHERE tenant_id = $1 AND id = $2;

-- name: SnapshotUsage :one
-- 快照占用的存储（需求文档 §5.3.7"配额"）：租户、项目、成员（实例所有者）三级的密文大小之和。
SELECT
    coalesce(sum(size_bytes), 0)::bigint AS tenant_bytes,
    coalesce(sum(size_bytes) FILTER (WHERE project_id = sqlc.arg('project_id')), 0)::bigint AS project_bytes,
    coalesce(sum(size_bytes) FILTER (WHERE owner_id = sqlc.arg('owner_id')), 0)::bigint AS member_bytes
FROM snapshots
WHERE tenant_id = sqlc.arg('tenant_id');
