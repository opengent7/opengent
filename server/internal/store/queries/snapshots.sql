-- name: CreateSnapshot :one
INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, object_key, runtime_version_id, operation_id, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: GetSnapshot :one
SELECT * FROM snapshots WHERE tenant_id = $1 AND instance_id = $2 AND id = $3;

-- name: LockSnapshot :one
SELECT * FROM snapshots WHERE tenant_id = $1 AND instance_id = $2 AND id = $3 FOR UPDATE;

-- name: ListInstanceSnapshotsPage :many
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

-- name: FailSnapshotCAS :execrows
UPDATE snapshots
SET status = 'failed', error = $3, object_cleanup_pending = true, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status IN ('pending', 'uploading');

-- name: LatestAvailableSnapshot :one
SELECT * FROM snapshots
WHERE tenant_id = $1 AND instance_id = $2 AND status = 'available'
ORDER BY completed_at DESC, id DESC
LIMIT 1;

-- name: DeleteSnapshot :execrows
DELETE FROM snapshots WHERE tenant_id = $1 AND id = $2 AND object_cleanup_pending = false;

-- name: SnapshotUsage :one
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
SELECT snapshots.* FROM snapshots
WHERE snapshots.tenant_id = $1 AND snapshots.instance_id = $2 AND snapshots.status = 'available' AND snapshots.format_version = 2
  AND NOT EXISTS (
      SELECT 1 FROM snapshot_pack_refs r JOIN snapshot_packs p ON p.tenant_id = r.tenant_id AND p.id = r.pack_id
      WHERE r.tenant_id = snapshots.tenant_id AND r.snapshot_id = snapshots.id AND p.deleting
  )
ORDER BY snapshots.completed_at DESC, snapshots.id DESC
LIMIT 1;

-- name: CreateSnapshotPack :exec
INSERT INTO snapshot_packs (id, tenant_id, project_id, instance_id, owner_id, object_key, size_bytes)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: CreateSnapshotPacksBatch :exec
INSERT INTO snapshot_packs (id, tenant_id, project_id, instance_id, owner_id, object_key, size_bytes)
SELECT
    unnest(sqlc.arg('ids')::text[]),
    sqlc.arg('tenant_id'),
    sqlc.arg('project_id'),
    sqlc.arg('instance_id'),
    sqlc.arg('owner_id'),
    unnest(sqlc.arg('object_keys')::text[]),
    unnest(sqlc.arg('size_bytes')::bigint[]);

-- name: ListInstanceSnapshotPacks :many
SELECT * FROM snapshot_packs WHERE tenant_id = $1 AND instance_id = $2 ORDER BY id;

-- name: CreateSnapshotPackRef :execrows
-- 调用方先锁实例（LockSnapshotInstance），与 GC 认领串行化；零行表示 pack 不可引用。
INSERT INTO snapshot_pack_refs (tenant_id, snapshot_id, pack_id)
SELECT p.tenant_id, sqlc.arg('snapshot_id'), p.id
FROM snapshot_packs p
JOIN snapshots s ON s.tenant_id = p.tenant_id AND s.instance_id = p.instance_id AND s.id = sqlc.arg('snapshot_id')
WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('pack_id') AND NOT p.deleting
ON CONFLICT (snapshot_id, pack_id) DO UPDATE SET tenant_id = excluded.tenant_id;

-- name: CreateSnapshotPackRefsBatch :execrows
-- 调用方先锁实例（LockSnapshotInstance），与 GC 认领串行化；返回行数少于去重后 pack_ids 长度表示存在不可引用 pack。
INSERT INTO snapshot_pack_refs (tenant_id, snapshot_id, pack_id)
SELECT p.tenant_id, sqlc.arg('snapshot_id'), p.id
FROM snapshot_packs p
JOIN snapshots s ON s.tenant_id = p.tenant_id AND s.instance_id = p.instance_id AND s.id = sqlc.arg('snapshot_id')
WHERE p.tenant_id = sqlc.arg('tenant_id')
  AND p.id = ANY(sqlc.arg('pack_ids')::text[])
  AND NOT p.deleting
ORDER BY p.id ASC
ON CONFLICT (snapshot_id, pack_id) DO UPDATE SET tenant_id = excluded.tenant_id;

-- name: ListSnapshotPacks :many
SELECT p.* FROM snapshot_packs p
JOIN snapshot_pack_refs r ON r.tenant_id = p.tenant_id AND r.pack_id = p.id
WHERE r.tenant_id = $1 AND r.snapshot_id = $2
ORDER BY p.id;

-- name: ListOrphanSnapshotPacks :many
SELECT p.* FROM snapshot_packs p
WHERE p.tenant_id = $1 AND p.instance_id = $2
  AND NOT EXISTS (SELECT 1 FROM snapshot_pack_refs r WHERE r.tenant_id = p.tenant_id AND r.pack_id = p.id)
ORDER BY p.id;

-- name: DeleteSnapshotPack :exec
-- 仅删除已认领且仍未被引用的 pack；对象已删除后调用。
DELETE FROM snapshot_packs p
WHERE p.tenant_id = $1 AND p.id = $2 AND p.deleting
  AND NOT EXISTS (SELECT 1 FROM snapshot_pack_refs r WHERE r.tenant_id = p.tenant_id AND r.pack_id = p.id);

-- name: DeleteSnapshotPacksBatch :exec
-- 批量删除对象存储已删除成功的已认领孤儿 pack。
DELETE FROM snapshot_packs p
WHERE p.tenant_id = sqlc.arg('tenant_id')
  AND p.id = ANY(sqlc.arg('ids')::text[])
  AND p.deleting
  AND NOT EXISTS (SELECT 1 FROM snapshot_pack_refs r WHERE r.tenant_id = p.tenant_id AND r.pack_id = p.id);

-- name: TransferInstanceSnapshots :exec
-- 调用方持有实例锁；索引与共享 pack 一起转移，包含仍计费的 deleting pack。
WITH transferred_packs AS (
    UPDATE snapshot_packs p SET owner_id = sqlc.arg('owner_id'), updated_at = now()
    WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.instance_id = sqlc.arg('instance_id')
)
UPDATE snapshots s SET owner_id = sqlc.arg('owner_id'), updated_at = now()
WHERE s.tenant_id = sqlc.arg('tenant_id') AND s.instance_id = sqlc.arg('instance_id');

-- name: LockSnapshotInstance :one
-- 快照引用与删除的统一锁，包含已清除但仍有快照的实例。锁顺序：实例、快照、pack。
SELECT * FROM agent_instances WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: SnapshotOperationInProgress :one
-- 整个快照操作期间保护增量基线及恢复来源，不只保护最终登记的 pack 引用。
SELECT EXISTS (
    SELECT 1 FROM operations
    WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending', 'running')
      AND type IN ('snapshot', 'rebuild', 'restore', 'reclaim')
)::boolean;

-- name: ClaimOrphanSnapshotPacks :many
-- 调用方先锁实例并确认没有快照操作；保留 deleting 行便于对象删除失败后重试。
UPDATE snapshot_packs p SET deleting = true, updated_at = now()
WHERE p.tenant_id = $1 AND p.instance_id = $2
  AND NOT EXISTS (SELECT 1 FROM snapshot_pack_refs r WHERE r.tenant_id = p.tenant_id AND r.pack_id = p.id)
RETURNING p.*;

-- name: DeleteSnapshotPackRefs :exec
-- 快照已经标记 deleting；先释放引用，保留快照行作为对象/pack 清理失败的重试入口。
DELETE FROM snapshot_pack_refs WHERE tenant_id = $1 AND snapshot_id = $2;

-- name: LockSnapshotPacksForGC :many
-- 等待旧版本已经开始的引用写入；下一条 Claim 查询才能看到这些事务提交的引用。
SELECT id FROM snapshot_packs WHERE tenant_id = $1 AND instance_id = $2 ORDER BY id FOR UPDATE;

-- name: ListProjectSnapshotIDs :many
SELECT id FROM snapshots WHERE tenant_id = $1 AND project_id = $2 ORDER BY id;

-- name: ListProjectSnapshotPackInstanceIDs :many
SELECT DISTINCT instance_id FROM snapshot_packs WHERE tenant_id = $1 AND project_id = $2 ORDER BY instance_id;
