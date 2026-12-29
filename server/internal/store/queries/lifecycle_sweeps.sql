-- name: ListInstancesSnapshotPackIDs :many
-- 按租户批量读取多实例已登记的快照 pack ID，用于失败 V2 快照对象清扫保护。
SELECT instance_id, id
FROM snapshot_packs
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = ANY(sqlc.arg('instance_ids')::text[])
ORDER BY instance_id ASC, id ASC;

-- name: MarkSnapshotObjectCleanupQuiescedBatch :execrows
WITH locked AS (
    SELECT id
    FROM snapshots
    WHERE tenant_id = sqlc.arg('tenant_id')
      AND id = ANY(sqlc.arg('ids')::text[])
      AND status = 'failed'
      AND object_cleanup_pending = true
    ORDER BY id ASC
    FOR UPDATE
)
UPDATE snapshots s
SET object_cleanup_pending = false,
    upload_quiesced_at = now(),
    updated_at = now()
FROM locked
WHERE s.tenant_id = sqlc.arg('tenant_id')
  AND s.id = locked.id;

-- name: ListUnpinnedDeferredDeleteSnapshots :many
-- scope: platform 常驻延迟删除巡检器按键集游标扫描已静默清扫且当前无活跃 copy-proof 钉选的待删快照，避免对仍钉选行开启无谓写事务与实例排他锁。
SELECT s.*
FROM snapshots s
WHERE s.delete_after_cleanup = true
  AND s.object_cleanup_pending = false
  AND s.upload_quiesced_at IS NOT NULL
  AND s.status IN ('failed', 'deleting')
  AND s.id > sqlc.arg('after_id')
  AND NOT EXISTS (
      SELECT 1 FROM sandbox_creation_intents i
      WHERE i.tenant_id = s.tenant_id AND i.finished_at IS NULL
        AND (i.copy_proof_pin_snapshot_id = s.id OR i.p6_copy_proof_snapshot_id = s.id)
  )
  AND NOT EXISTS (
      SELECT 1 FROM sandbox_instance_placements p
      WHERE p.tenant_id = s.tenant_id AND p.finished_at IS NULL
        AND (p.copy_proof_pin_snapshot_id = s.id OR p.p6_copy_proof_snapshot_id = s.id)
  )
  AND NOT EXISTS (
      SELECT 1 FROM sandbox_orphan_cleanups o
      WHERE o.tenant_id = s.tenant_id AND o.finished_at IS NULL
        AND (o.copy_proof_pin_snapshot_id = s.id OR o.p6_copy_proof_snapshot_id = s.id)
  )
  AND NOT EXISTS (
      SELECT 1 FROM instance_target_migrations m
      WHERE m.tenant_id = s.tenant_id AND m.completed_at IS NULL
        AND (m.recovery_snapshot_id = s.id OR m.captured_final_snapshot_id = s.id OR m.source_clean_snapshot_id = s.id)
  )
ORDER BY s.id ASC
LIMIT sqlc.arg('page_limit');

-- name: LockOperationsReferencingSnapshots :many
-- ③a 批量外键预锁：同实例多快照延迟删除前按 id ASC 一次性锁定所有引用这些快照的操作行。
SELECT *
FROM operations
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (snapshot_id = ANY(sqlc.arg('snapshot_ids')::text[])
       OR restore_snapshot_id = ANY(sqlc.arg('snapshot_ids')::text[]))
ORDER BY id ASC
FOR UPDATE;

-- name: ListTenantActiveCopyProofPinnedSnapshotIDs :many
-- ⑥ 级批量检查同实例快照集合中仍被未终结 intent / placement / orphan_cleanup / migration 钉选的快照 ID。
SELECT s.id::text AS id
FROM unnest(sqlc.arg('snapshot_ids')::text[]) AS s(id)
WHERE EXISTS (
    SELECT 1 FROM sandbox_creation_intents i
    WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.finished_at IS NULL
      AND (i.copy_proof_pin_snapshot_id = s.id OR i.p6_copy_proof_snapshot_id = s.id)
)
OR EXISTS (
    SELECT 1 FROM sandbox_instance_placements p
    WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.finished_at IS NULL
      AND (p.copy_proof_pin_snapshot_id = s.id OR p.p6_copy_proof_snapshot_id = s.id)
)
OR EXISTS (
    SELECT 1 FROM sandbox_orphan_cleanups o
    WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.finished_at IS NULL
      AND (o.copy_proof_pin_snapshot_id = s.id OR o.p6_copy_proof_snapshot_id = s.id)
)
OR EXISTS (
    SELECT 1 FROM instance_target_migrations m
    WHERE m.tenant_id = sqlc.arg('tenant_id') AND m.completed_at IS NULL
      AND (m.recovery_snapshot_id = s.id OR m.captured_final_snapshot_id = s.id OR m.source_clean_snapshot_id = s.id)
);

-- name: DeleteSnapshotsBatch :execrows
DELETE FROM snapshots
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[])
  AND object_cleanup_pending = false;

-- name: ListStuckDeletingInstanceCandidates :many
-- scope: platform 按 (state_changed_at, id) 游标分页扫描卡在 deleting 的实例，并在单次只读查询中预取活跃 purge 操作、失败历史与 River 作业状态，避免对健康运行中或退避期内的实例开启无谓写事务与行锁。
WITH page AS (
    SELECT i.id, i.tenant_id, i.state_changed_at
    FROM agent_instances i
    WHERE i.state = 'deleting'
      AND (
          NOT EXISTS (
              SELECT 1 FROM operations o
              WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.status IN ('pending', 'running')
          )
          OR EXISTS (
              SELECT 1 FROM operations o
              WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.status IN ('pending', 'running') AND o.type = 'purge'
          )
      )
      AND (sqlc.narg('after_state_changed_at')::timestamptz IS NULL
           OR (i.state_changed_at, i.id) > (sqlc.narg('after_state_changed_at')::timestamptz, sqlc.narg('after_id')::text))
    ORDER BY i.state_changed_at ASC, i.id ASC
    LIMIT sqlc.arg('max_rows')
)
SELECT
    p.id,
    p.tenant_id,
    p.state_changed_at,
    coalesce(ao.id, '')::text AS active_op_id,
    coalesce(ao.type, '')::text AS active_op_type,
    ao.updated_at AS active_op_updated_at,
    coalesce(fs.failed_count, 0)::bigint AS failed_count,
    fs.last_finished_at AS last_finished_at,
    coalesce(rj.live, false)::boolean AS job_live,
    coalesce(rj.dead_count, 0)::bigint AS job_dead_count,
    rj.last_finalized_at AS job_last_finalized_at
FROM page p
LEFT JOIN LATERAL (
    SELECT o.id, o.type, o.updated_at
    FROM operations o
    WHERE o.tenant_id = p.tenant_id
      AND o.instance_id = p.id
      AND o.status IN ('pending', 'running')
    LIMIT 1
) ao ON true
LEFT JOIN LATERAL (
    SELECT count(*)::bigint AS failed_count,
           max(o.finished_at)::timestamptz AS last_finished_at
    FROM operations o
    WHERE o.tenant_id = p.tenant_id
      AND o.instance_id = p.id
      AND o.type = 'purge'
      AND o.status = 'failed'
) fs ON true
LEFT JOIN LATERAL (
    SELECT
        coalesce(bool_or(r.state IN ('available', 'pending', 'retryable', 'running', 'scheduled')), false)::boolean AS live,
        count(*) FILTER (WHERE r.state IN ('discarded', 'cancelled', 'completed'))::bigint AS dead_count,
        max(r.finalized_at) FILTER (WHERE r.state IN ('discarded', 'cancelled', 'completed'))::timestamptz AS last_finalized_at
    FROM river_job r
    WHERE ao.id IS NOT NULL
      AND ao.type = 'purge'
      AND r.kind = sqlc.arg('operation_kind')::text
      AND r.args @> jsonb_build_object('tenant_id', p.tenant_id::text, 'operation_id', ao.id::text)
) rj ON true
ORDER BY p.state_changed_at ASC, p.id ASC;
