-- name: CreateRuntimeRollout :one
INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, created_by, metadata_revision)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: GetRuntimeRollout :one
SELECT * FROM runtime_rollouts WHERE id = $1;

-- name: GetPendingRolloutForShare :one
-- 控制器已经持有实例锁，灰度变更会先锁灰度再锁实例。遇到正在变更的灰度留待重试。
SELECT r.* FROM runtime_rollouts r
JOIN runtime_rollout_instances ri ON ri.rollout_id = r.id
WHERE r.id = @rollout_id AND ri.tenant_id = @tenant_id AND ri.instance_id = @instance_id
FOR SHARE OF r, ri SKIP LOCKED;

-- name: RolloutOwnsImageChange :one
SELECT EXISTS (
    SELECT 1 FROM agent_instances i
    WHERE i.tenant_id = @tenant_id AND i.id = @instance_id AND i.last_runtime_rollout_id <> ''
      AND (i.pending_runtime_version_id IS NOT NULL OR EXISTS (
      SELECT 1 FROM runtime_rollout_instances ri
      JOIN runtime_rollouts r ON r.id = ri.rollout_id
      WHERE ri.tenant_id = i.tenant_id AND ri.instance_id = i.id AND ri.rollout_id = i.last_runtime_rollout_id
        AND ri.applied_mutation_seq = i.runtime_version_mutation_seq
        AND ((ri.status = 'waiting_image' AND r.status IN ('active', 'paused') AND r.rollback_status = '')
             OR (r.rollback_status = 'rolling_back' AND ri.rollback_state IN ('pending', 'waiting_active_op', 'rolling_back')))
      ))
);

-- name: IsCancelledRolloutPending :one
SELECT EXISTS (
    SELECT 1 FROM runtime_rollout_instances ri
    JOIN runtime_rollouts r ON r.id = ri.rollout_id
    WHERE ri.tenant_id = @tenant_id AND ri.instance_id = @instance_id AND ri.rollout_id = @rollout_id
      AND ri.applied_mutation_seq = @mutation_seq AND ri.status IN ('pending', 'upgrading', 'failed')
      AND ri.rollback_state = '' AND r.status = 'cancelled' AND r.rollback_status = ''
      AND r.runtime_version_id = @pending_runtime
);

-- name: ListCancelledRolloutPendingInstances :many
-- scope: platform 批量判定候选实例当前待生效版本是否归属于已取消灰度。
WITH req AS (
    SELECT
        unnest(sqlc.arg('tenant_ids')::text[]) AS tenant_id,
        unnest(sqlc.arg('instance_ids')::text[]) AS instance_id,
        unnest(sqlc.arg('rollout_ids')::text[]) AS rollout_id,
        unnest(sqlc.arg('mutation_seqs')::bigint[]) AS mutation_seq,
        unnest(sqlc.arg('pending_runtimes')::text[]) AS pending_runtime
)
SELECT DISTINCT req.instance_id::text AS instance_id
FROM req
JOIN runtime_rollout_instances ri
  ON ri.tenant_id = req.tenant_id
 AND ri.instance_id = req.instance_id
 AND ri.rollout_id = req.rollout_id
 AND ri.applied_mutation_seq = req.mutation_seq
JOIN runtime_rollouts r
  ON r.id = ri.rollout_id
WHERE ri.status IN ('pending', 'upgrading', 'failed')
  AND ri.rollback_state = ''
  AND r.status = 'cancelled'
  AND r.rollback_status = ''
  AND r.runtime_version_id = req.pending_runtime;

-- name: ClearFailedRolloutChanges :many
-- scope: platform 按归属与代次回收失败终态的残留，仍有操作时保留恢复凭据。
WITH stale AS (
    SELECT i.tenant_id, i.id, r.id AS rollout_id, i.pending_runtime_version_id, ri.operation_id, ri.status
    FROM agent_instances i
    JOIN runtime_rollout_instances ri ON ri.tenant_id = i.tenant_id AND ri.instance_id = i.id
      AND ri.rollout_id = i.last_runtime_rollout_id AND ri.applied_mutation_seq = i.runtime_version_mutation_seq
    JOIN runtime_rollouts r ON r.id = ri.rollout_id
    WHERE (i.tenant_id = @tenant_id OR (SELECT app_platform_scope())) AND i.pending_runtime_version_id IS NOT NULL
      AND ((r.rollback_status = '' AND r.status IN ('completed', 'active', 'paused') AND ri.status = 'failed'
            AND i.pending_runtime_version_id = r.runtime_version_id AND i.pending_image IS NULL)
        OR (ri.rollback_state = 'failed' AND r.rollback_status IN ('rolling_back','rolled_back')
            AND (i.pending_runtime_version_id = ri.previous_runtime_version_id
              OR (i.pending_runtime_version_id = r.runtime_version_id AND i.pending_image IS NULL))))
      AND NOT EXISTS (SELECT 1 FROM operations o WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.status IN ('pending','running'))
    ORDER BY i.id LIMIT @max_rows FOR UPDATE OF i, ri SKIP LOCKED FOR SHARE OF r SKIP LOCKED
)
UPDATE agent_instances i SET pending_runtime_version_id = NULL, pending_image = NULL,
    runtime_version_mutation_seq = i.runtime_version_mutation_seq + 1, updated_at = now()
FROM stale s WHERE i.tenant_id = s.tenant_id AND i.id = s.id
RETURNING i.tenant_id, i.id, s.rollout_id, s.pending_runtime_version_id, s.operation_id, s.status, i.runtime_version_mutation_seq;

-- name: LockRuntimeRollout :one
SELECT * FROM runtime_rollouts WHERE id = $1 FOR UPDATE;

-- name: GetOpenRuntimeRollout :one
SELECT * FROM runtime_rollouts WHERE status IN ('active', 'paused');

-- name: ListRuntimeRollouts :many
SELECT * FROM runtime_rollouts WHERE id > sqlc.arg('after_id') ORDER BY id LIMIT sqlc.arg('max_rows');

-- name: ChangeRuntimeRollout :one
UPDATE runtime_rollouts SET status = $2, pause_reason = $3, canary_percent = $4, updated_at = now()
WHERE id = $1 RETURNING *;

-- name: ListRuntimeRolloutCandidates :many
-- scope: platform Runtime 灰度发布任务在平台作用域扫描各租户候选实例。
SELECT i.* FROM agent_instances i
WHERE (i.tenant_id = $1 OR (SELECT app_platform_scope()))
  AND i.runtime_version_id <> $2
  AND (i.state IN ('running', 'hibernated', 'stopped')
       OR (i.pending_runtime_version_id IS NOT NULL AND i.last_runtime_rollout_id <> ''
           AND EXISTS (SELECT 1 FROM operations o WHERE o.tenant_id = i.tenant_id
                AND o.instance_id = i.id AND o.status IN ('pending', 'running'))))
  AND NOT EXISTS (
    SELECT 1 FROM runtime_verifications rv
    WHERE rv.tenant_id = i.tenant_id
      AND rv.instance_id = i.id
  )
  AND i.id > sqlc.arg('after_id') ORDER BY i.id LIMIT sqlc.arg('max_rows');

-- name: ListForwardRolloutChanges :many
-- scope: platform 暂停期间只核对已派发的重启、已兑现或归属变化的登记和已清除的实例，取消前回收仍归原计划的失败登记。
SELECT ri.* FROM runtime_rollout_instances ri
JOIN agent_instances i ON i.tenant_id = ri.tenant_id AND i.id = ri.instance_id
WHERE (ri.tenant_id = @tenant_id OR (SELECT app_platform_scope()))
  AND ri.rollout_id = @rollout_id AND ri.rollback_state = ''
  AND ((ri.status = 'failed' AND @cancelling::boolean
        AND i.last_runtime_rollout_id = ri.rollout_id AND i.runtime_version_mutation_seq = ri.applied_mutation_seq
        AND i.pending_runtime_version_id = @target_runtime AND i.pending_image IS NULL)
       OR ((NOT @cancelling::boolean OR @paused::boolean)
           AND (ri.status = 'upgrading'
                OR (ri.status IN ('pending', 'waiting_image')
                    AND (NOT @paused::boolean OR i.state = 'purged'
                         OR i.last_runtime_rollout_id <> ri.rollout_id
                         OR i.runtime_version_mutation_seq <> ri.applied_mutation_seq
                         OR (ri.status = 'pending' AND i.pending_runtime_version_id IS DISTINCT FROM @target_runtime))))))
ORDER BY ri.instance_id;

-- name: ListCancelledRolloutChanges :many
-- scope: platform 复核已取消计划中操作已结束、归属或目标已变、需要检查镜像构建的登记。
SELECT ri.* FROM runtime_rollout_instances ri
JOIN runtime_rollouts r ON r.id = ri.rollout_id
JOIN runtime_versions v ON v.id = r.runtime_version_id
JOIN agent_instances i ON i.tenant_id = ri.tenant_id AND i.id = ri.instance_id
WHERE (ri.tenant_id = @tenant_id OR (SELECT app_platform_scope()))
  AND r.status = 'cancelled' AND r.rollback_status = '' AND ri.rollback_state = ''
  AND (ri.status = 'upgrading'
       OR (ri.status = 'waiting_image' AND (i.state = 'purged' OR i.last_runtime_rollout_id <> r.id
           OR i.runtime_version_mutation_seq <> ri.applied_mutation_seq))
       OR (ri.status = 'failed' AND i.state <> 'purged' AND i.last_runtime_rollout_id = r.id AND i.runtime_version_mutation_seq = ri.applied_mutation_seq
           AND i.pending_runtime_version_id = r.runtime_version_id AND i.runtime_version_id <> r.runtime_version_id
           AND i.pending_image IS NULL
           AND (v.metadata_revision <> r.metadata_revision OR NOT v.is_default OR v.status <> 'published' OR i.custom_image_id IS NOT NULL))
       OR (ri.status = 'pending' AND (i.last_runtime_rollout_id <> r.id OR i.runtime_version_mutation_seq <> ri.applied_mutation_seq
           OR i.pending_runtime_version_id IS DISTINCT FROM r.runtime_version_id OR i.state = 'purged'
           OR v.metadata_revision <> r.metadata_revision OR NOT v.is_default OR v.status <> 'published'
           OR i.custom_image_id IS NOT NULL)))
  AND NOT EXISTS (SELECT 1 FROM operations o WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.status IN ('pending', 'running'))
  AND (ri.rollout_id, ri.instance_id) > (@after_rollout::text, @after_instance::text)
ORDER BY ri.rollout_id, ri.instance_id LIMIT @max_rows;

-- name: GetRuntimeRolloutProgress :one
-- scope: platform Runtime 灰度发布任务汇总全平台或单租户进度计数。
SELECT count(*) FILTER (WHERE status = 'pending')::bigint AS pending,
       count(*) FILTER (WHERE status = 'waiting_image')::bigint AS waiting_image,
       count(*) FILTER (WHERE status = 'upgrading')::bigint AS upgrading,
       count(*) FILTER (WHERE status = 'applied')::bigint AS applied,
       count(*) FILTER (WHERE status = 'failed')::bigint AS failed
FROM runtime_rollout_instances WHERE (tenant_id = $1 OR (SELECT app_platform_scope())) AND rollout_id = $2;

-- name: ListRuntimeRolloutProgressByIDs :many
-- scope: platform Runtime 灰度发布列表按页批量汇总全平台或单租户进度计数。
SELECT rollout_id,
       count(*) FILTER (WHERE status = 'pending')::bigint AS pending,
       count(*) FILTER (WHERE status = 'waiting_image')::bigint AS waiting_image,
       count(*) FILTER (WHERE status = 'upgrading')::bigint AS upgrading,
       count(*) FILTER (WHERE status = 'applied')::bigint AS applied,
       count(*) FILTER (WHERE status = 'failed')::bigint AS failed
FROM runtime_rollout_instances
WHERE (tenant_id = sqlc.arg('tenant_id') OR (SELECT app_platform_scope()))
  AND rollout_id = ANY(sqlc.arg('rollout_ids')::text[])
GROUP BY rollout_id;

-- name: GetRuntimeRolloutInstance :one
SELECT * FROM runtime_rollout_instances WHERE tenant_id = $1 AND rollout_id = $2 AND instance_id = $3;

-- name: TrackRuntimeRolloutInstance :exec
INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id) VALUES ($1, $2, $3)
ON CONFLICT (rollout_id, instance_id) DO NOTHING;

-- name: MarkRuntimeRolloutUpgrading :one
UPDATE runtime_rollout_instances SET status = 'upgrading', operation_id = $4, updated_at = statement_timestamp()
WHERE tenant_id = $1 AND rollout_id = $2 AND instance_id = $3 AND status = 'pending'
RETURNING *;

-- name: ListBlockedRuntimeInstances :many
-- scope: platform Runtime 拉黑处理任务在平台作用域扫描受影响实例。
SELECT i.* FROM agent_instances i JOIN runtime_versions v ON v.id = i.runtime_version_id
WHERE (i.tenant_id = $1 OR (SELECT app_platform_scope())) AND v.status = 'blocked'
  AND i.state IN ('running', 'hibernated', 'stopped')
  AND i.id > sqlc.arg('after_id') ORDER BY i.id LIMIT sqlc.arg('max_rows');

-- name: RecordBlockedRuntimeNotice :execrows
INSERT INTO runtime_blocked_notices (tenant_id, instance_id, runtime_version_id) VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING;

-- name: SetTenantMaintenanceWindow :exec
UPDATE tenants SET maintenance_window = $2, updated_at = now() WHERE id = $1;

-- name: GetBlockedRuntimeNoticeTime :one
SELECT created_at FROM runtime_blocked_notices WHERE tenant_id = $1 AND instance_id = $2 AND runtime_version_id = $3;

-- name: SetRolloutPendingRuntime :one
UPDATE agent_instances
SET pending_runtime_version_id = sqlc.narg('runtime_version_id'),
    last_runtime_rollout_id = sqlc.arg('rollout_id'),
    runtime_version_mutation_seq = runtime_version_mutation_seq + 1,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetRolloutWaitingAttribution :one
UPDATE agent_instances
SET last_runtime_rollout_id = sqlc.arg('rollout_id'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: TrackRuntimeRolloutInstanceWithSnapshot :exec
INSERT INTO runtime_rollout_instances (
    tenant_id, rollout_id, instance_id, status,
    previous_runtime_version_id, previous_image, previous_custom_image_id, previous_custom_image_build_id,
    applied_mutation_seq, created_at, updated_at
) VALUES (
    sqlc.arg('tenant_id'), sqlc.arg('rollout_id'), sqlc.arg('instance_id'), sqlc.arg('status'),
    sqlc.narg('previous_runtime_version_id'), sqlc.arg('previous_image'),
    sqlc.narg('previous_custom_image_id'), sqlc.narg('previous_custom_image_build_id'),
    sqlc.arg('applied_mutation_seq'), statement_timestamp(), statement_timestamp()
)
ON CONFLICT (rollout_id, instance_id) DO NOTHING;

-- name: UpdateRuntimeRolloutInstanceStateAndSeq :exec
UPDATE runtime_rollout_instances
SET status = sqlc.arg('status'),
    operation_id = sqlc.narg('operation_id'),
    applied_mutation_seq = sqlc.arg('applied_mutation_seq'),
    updated_at = statement_timestamp()
WHERE tenant_id = sqlc.arg('tenant_id') AND rollout_id = sqlc.arg('rollout_id') AND instance_id = sqlc.arg('instance_id');

-- name: MarkRuntimeRolloutInstanceSuperseded :execrows
UPDATE runtime_rollout_instances
SET status = 'superseded',
    operation_id = NULL,
    updated_at = statement_timestamp()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND rollout_id = sqlc.arg('rollout_id')
  AND instance_id = sqlc.arg('instance_id')
  AND status IN ('pending', 'waiting_image', 'upgrading');

-- name: ListRuntimeRolloutInstancesForRollout :many
-- scope: platform 按灰度计划扫描追踪行以推进升级或回滚。
SELECT * FROM runtime_rollout_instances
WHERE (tenant_id = sqlc.arg('tenant_id') OR (SELECT app_platform_scope()))
  AND rollout_id = sqlc.arg('rollout_id')
ORDER BY instance_id;

-- name: StartRuntimeRolloutRollback :one
UPDATE runtime_rollouts
SET status = CASE WHEN status IN ('active', 'paused') THEN 'cancelled' ELSE status END,
    pause_reason = CASE WHEN sqlc.arg('pause_reason')::text <> '' THEN sqlc.arg('pause_reason')::text ELSE pause_reason END,
    rollback_status = 'rolling_back',
    rolled_back_at = coalesce(rolled_back_at, now()),
    rolled_back_by = sqlc.arg('rolled_back_by'),
    rollback_summary = sqlc.arg('rollback_summary'),
    updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: UpdateRuntimeRolloutRollbackProgress :one
UPDATE runtime_rollouts
SET rollback_status = sqlc.arg('rollback_status'),
    rollback_summary = sqlc.arg('rollback_summary'),
    updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ListRollingBackRuntimeRollouts :many
SELECT * FROM runtime_rollouts WHERE rollback_status = 'rolling_back' ORDER BY updated_at ASC, id ASC;

-- name: GetRuntimeRolloutSweepDiscovery :one
-- scope: platform Runtime 灰度周期任务以单行 EXISTS 探针判定各清扫阶段是否存在待处理数据。
SELECT
    EXISTS (
        SELECT 1
        FROM agent_instances i
        JOIN runtime_versions v ON v.id = i.runtime_version_id
        WHERE (SELECT app_platform_scope())
          AND v.status = 'blocked'
          AND i.state IN ('running', 'hibernated', 'stopped')
          AND i.id > ''
    )::boolean AS has_blocked,
    EXISTS (
        SELECT 1
        FROM runtime_rollout_instances ri
        JOIN runtime_rollouts r ON r.id = ri.rollout_id
        JOIN runtime_versions v ON v.id = r.runtime_version_id
        JOIN agent_instances i ON i.tenant_id = ri.tenant_id AND i.id = ri.instance_id
        WHERE (SELECT app_platform_scope())
          AND r.status = 'cancelled' AND r.rollback_status = '' AND ri.rollback_state = ''
          AND (ri.status = 'upgrading'
               OR (ri.status = 'waiting_image' AND (i.state = 'purged' OR i.last_runtime_rollout_id <> r.id
                   OR i.runtime_version_mutation_seq <> ri.applied_mutation_seq))
               OR (ri.status = 'failed' AND i.state <> 'purged' AND i.last_runtime_rollout_id = r.id AND i.runtime_version_mutation_seq = ri.applied_mutation_seq
                   AND i.pending_runtime_version_id = r.runtime_version_id AND i.runtime_version_id <> r.runtime_version_id
                   AND i.pending_image IS NULL
                   AND (v.metadata_revision <> r.metadata_revision OR NOT v.is_default OR v.status <> 'published' OR i.custom_image_id IS NOT NULL))
               OR (ri.status = 'pending' AND (i.last_runtime_rollout_id <> r.id OR i.runtime_version_mutation_seq <> ri.applied_mutation_seq
                   OR i.pending_runtime_version_id IS DISTINCT FROM r.runtime_version_id OR i.state = 'purged'
                   OR v.metadata_revision <> r.metadata_revision OR NOT v.is_default OR v.status <> 'published'
                   OR i.custom_image_id IS NOT NULL)))
          AND NOT EXISTS (SELECT 1 FROM operations o WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.status IN ('pending', 'running'))
          AND (ri.rollout_id, ri.instance_id) > ('', '')
    )::boolean AS has_cancelled,
    EXISTS (
        SELECT 1
        FROM custom_image_builds b
        JOIN custom_images i ON i.id = b.custom_image_id
        JOIN runtime_versions rv ON rv.id = b.runtime_version_id
        WHERE (SELECT app_platform_scope())
          AND b.failure_notified_at IS NULL
          AND b.trigger IN ('runtime_published', 'runtime_blocked')
          AND b.status IN ('failed', 'rejected')
    )::boolean AS has_failed_auto_builds,
    EXISTS (
        SELECT 1
        FROM agent_instances i
        WHERE (SELECT app_platform_scope())
          AND i.state = 'running'
          AND i.pending_image IS NOT NULL
          AND (i.pending_image ->> 'when_idle')::boolean IS TRUE
          AND i.id > ''
    )::boolean AS has_when_idle_images,
    EXISTS (
        SELECT 1
        FROM runtime_rollouts r
        WHERE (SELECT app_platform_scope())
          AND r.rollback_status = 'rolling_back'
    )::boolean AS has_rolling_back,
    EXISTS (
        SELECT 1
        FROM runtime_rollouts r
        WHERE (SELECT app_platform_scope())
          AND r.status IN ('active', 'paused')
    )::boolean AS has_open_rollout;

-- name: UpdateRuntimeRolloutInstanceRollback :exec
UPDATE runtime_rollout_instances
SET rollback_state = sqlc.arg('rollback_state'),
    rollback_operation_id = sqlc.narg('rollback_operation_id'),
    rollback_reason = sqlc.arg('rollback_reason'),
    updated_at = statement_timestamp()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND rollout_id = sqlc.arg('rollout_id')
  AND instance_id = sqlc.arg('instance_id');
