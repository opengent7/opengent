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
-- 快照占用的存储（需求文档 §5.3.7"配额"，D-058）：租户、项目、成员（实例所有者）三级。v1 快照计密文大小，v2 快照计
-- 去重后的 pack 大小（每个 pack 只计一次）与各自的索引大小。
SELECT
    (coalesce(sum(s.size_bytes) FILTER (WHERE s.format_version = 1), 0)
     + coalesce(sum(s.index_bytes) FILTER (WHERE s.format_version = 2), 0)
     + (SELECT coalesce(sum(p.size_bytes), 0) FROM snapshot_packs p WHERE p.tenant_id = sqlc.arg('tenant_id')))::bigint AS tenant_bytes,
    (coalesce(sum(s.size_bytes) FILTER (WHERE s.format_version = 1 AND s.project_id = sqlc.arg('project_id')), 0)
     + coalesce(sum(s.index_bytes) FILTER (WHERE s.format_version = 2 AND s.project_id = sqlc.arg('project_id')), 0)
     + (SELECT coalesce(sum(p.size_bytes), 0) FROM snapshot_packs p
        WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.project_id = sqlc.arg('project_id')))::bigint AS project_bytes,
    (coalesce(sum(s.size_bytes) FILTER (WHERE s.format_version = 1 AND s.owner_id = sqlc.arg('owner_id')), 0)
     + coalesce(sum(s.index_bytes) FILTER (WHERE s.format_version = 2 AND s.owner_id = sqlc.arg('owner_id')), 0)
     + (SELECT coalesce(sum(p.size_bytes), 0) FROM snapshot_packs p
        WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.owner_id = sqlc.arg('owner_id')))::bigint AS member_bytes
FROM snapshots s
WHERE s.tenant_id = sqlc.arg('tenant_id');

-- name: SetSnapshotFormat :exec
UPDATE snapshots SET format_version = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: CompleteSnapshotV2 :one
UPDATE snapshots
SET status = 'available', format_version = 2, size_bytes = sqlc.arg('size_bytes'), index_bytes = sqlc.arg('index_bytes'),
    referenced_bytes = sqlc.arg('referenced_bytes'), segments = sqlc.arg('segments'), error = '', completed_at = now(), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: LatestAvailableSnapshotV2 :one
-- 同一实例最近一份可用的 v2 快照（增量快照以它的索引为基准）。
SELECT * FROM snapshots
WHERE tenant_id = $1 AND instance_id = $2 AND status = 'available' AND format_version = 2
ORDER BY completed_at DESC, id DESC
LIMIT 1;

-- name: CreateSnapshotPack :exec
INSERT INTO snapshot_packs (id, tenant_id, project_id, instance_id, owner_id, object_key, size_bytes)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ListInstanceSnapshotPacks :many
SELECT * FROM snapshot_packs WHERE tenant_id = $1 AND instance_id = $2 ORDER BY id;

-- name: CreateSnapshotPackRef :exec
INSERT INTO snapshot_pack_refs (tenant_id, snapshot_id, pack_id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING;

-- name: ListSnapshotPacks :many
-- 快照引用的 pack（恢复时为它们签发预签名 GET）。
SELECT p.* FROM snapshot_packs p
JOIN snapshot_pack_refs r ON r.tenant_id = p.tenant_id AND r.pack_id = p.id
WHERE r.tenant_id = $1 AND r.snapshot_id = $2
ORDER BY p.id;

-- name: ListOrphanSnapshotPacks :many
-- 实例中不再被任何快照引用的 pack（删除快照后回收）。
SELECT p.* FROM snapshot_packs p
WHERE p.tenant_id = $1 AND p.instance_id = $2
  AND NOT EXISTS (SELECT 1 FROM snapshot_pack_refs r WHERE r.tenant_id = p.tenant_id AND r.pack_id = p.id)
ORDER BY p.id;

-- name: DeleteSnapshotPack :exec
-- 只删除仍未被引用的 pack（与新快照并发时以引用为准）。
DELETE FROM snapshot_packs p
WHERE p.tenant_id = $1 AND p.id = $2
  AND NOT EXISTS (SELECT 1 FROM snapshot_pack_refs r WHERE r.tenant_id = p.tenant_id AND r.pack_id = p.id);

-- name: TransferInstanceSnapshots :exec
-- 快照随实例转给新所有者（存储配额按所有者计算）。
UPDATE snapshots SET owner_id = sqlc.arg('owner_id'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id');
