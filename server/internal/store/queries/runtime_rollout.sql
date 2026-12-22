-- name: CreateRuntimeRollout :one
INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, created_by)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: GetRuntimeRollout :one
SELECT * FROM runtime_rollouts WHERE id = $1;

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
WHERE (i.tenant_id = $1 OR app_platform_scope())
  AND i.runtime_version_id <> $2 AND i.state IN ('running', 'hibernated', 'stopped')
  AND NOT EXISTS (
    SELECT 1 FROM runtime_verifications rv
    WHERE rv.instance_id = i.id
  )
  AND i.id > sqlc.arg('after_id') ORDER BY i.id LIMIT sqlc.arg('max_rows');

-- name: ListRuntimeRolloutTenants :many
-- scope: platform Runtime 灰度发布任务跨租户发现受影响的租户集合。
SELECT DISTINCT tenant_id FROM runtime_rollout_instances
WHERE (tenant_id = $1 OR app_platform_scope()) AND rollout_id = $2;

-- name: RefreshRuntimeRolloutProgress :exec
UPDATE runtime_rollout_instances r SET
    status = CASE
        WHEN r.status = 'upgrading' AND o.status = 'failed' AND o.error_code = 'IDLE_RESTART_DEFERRED' THEN 'pending'
        WHEN r.status = 'upgrading' AND o.status = 'failed' THEN 'failed'
        WHEN i.runtime_version_id = sqlc.arg('target') AND
             (r.status = 'pending' OR o.status = 'succeeded') THEN 'applied'
        ELSE r.status END,
    operation_id = CASE
        WHEN r.status = 'upgrading' AND o.status = 'failed' AND o.error_code = 'IDLE_RESTART_DEFERRED' THEN NULL
        ELSE r.operation_id END,
    updated_at = now()
FROM agent_instances i, operations o
WHERE r.tenant_id = $1 AND r.rollout_id = $2 AND r.instance_id = i.id AND i.tenant_id = $1
  AND o.tenant_id = r.tenant_id AND o.id = r.operation_id
  AND r.status = 'upgrading';

-- name: RefreshPendingRuntimeRolloutProgress :exec
-- 等待镜像的实例也可能已经升级（例如成员手动 :upgrade）。
UPDATE runtime_rollout_instances r SET status = 'applied', updated_at = now()
FROM agent_instances i WHERE r.tenant_id = $1 AND r.rollout_id = $2
  AND i.tenant_id = $1 AND i.id = r.instance_id AND i.runtime_version_id = $3 AND r.status IN ('pending', 'waiting_image');

-- name: GetRuntimeRolloutProgress :one
-- scope: platform Runtime 灰度发布任务汇总全平台或单租户进度计数。
SELECT count(*) FILTER (WHERE status = 'pending')::bigint AS pending,
       count(*) FILTER (WHERE status = 'waiting_image')::bigint AS waiting_image,
       count(*) FILTER (WHERE status = 'upgrading')::bigint AS upgrading,
       count(*) FILTER (WHERE status = 'applied')::bigint AS applied,
       count(*) FILTER (WHERE status = 'failed')::bigint AS failed
FROM runtime_rollout_instances WHERE (tenant_id = $1 OR app_platform_scope()) AND rollout_id = $2;

-- name: GetRuntimeRolloutInstance :one
SELECT * FROM runtime_rollout_instances WHERE tenant_id = $1 AND rollout_id = $2 AND instance_id = $3;

-- name: TrackRuntimeRolloutInstance :exec
INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id) VALUES ($1, $2, $3)
ON CONFLICT (rollout_id, instance_id) DO NOTHING;

-- name: MarkRuntimeRolloutUpgrading :exec
UPDATE runtime_rollout_instances SET status = 'upgrading', operation_id = $4, updated_at = now()
WHERE tenant_id = $1 AND rollout_id = $2 AND instance_id = $3 AND status = 'pending';

-- name: ListBlockedRuntimeInstances :many
-- scope: platform Runtime 拉黑处理任务在平台作用域扫描受影响实例。
SELECT i.* FROM agent_instances i JOIN runtime_versions v ON v.id = i.runtime_version_id
WHERE (i.tenant_id = $1 OR app_platform_scope()) AND v.status = 'blocked'
  AND i.state IN ('running', 'hibernated', 'stopped')
  AND i.id > sqlc.arg('after_id') ORDER BY i.id LIMIT sqlc.arg('max_rows');

-- name: RecordBlockedRuntimeNotice :execrows
INSERT INTO runtime_blocked_notices (tenant_id, instance_id, runtime_version_id) VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING;

-- name: SetTenantMaintenanceWindow :exec
UPDATE tenants SET maintenance_window = $2, updated_at = now() WHERE id = $1;

-- name: ListRuntimeRolloutSuperAdmins :many
SELECT id, email, locale FROM users WHERE is_super_admin AND status = 'active';

-- name: TrackWaitingRuntimeRolloutInstance :exec
INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status) VALUES ($1, $2, $3, 'waiting_image')
ON CONFLICT (rollout_id, instance_id) DO NOTHING;

-- name: ResumeWaitingRuntimeRolloutInstance :execrows
UPDATE runtime_rollout_instances SET status = 'pending', updated_at = now()
WHERE tenant_id = $1 AND rollout_id = $2 AND instance_id = $3 AND status = 'waiting_image';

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

-- name: ClearRolloutPendingForWaitingImage :one
UPDATE agent_instances
SET pending_runtime_version_id = NULL,
    last_runtime_rollout_id = sqlc.arg('rollout_id'),
    runtime_version_mutation_seq = runtime_version_mutation_seq + 1,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: TrackRuntimeRolloutInstanceWithSnapshot :exec
INSERT INTO runtime_rollout_instances (
    tenant_id, rollout_id, instance_id, status,
    previous_runtime_version_id, previous_image, previous_custom_image_id, previous_custom_image_build_id,
    applied_mutation_seq
) VALUES (
    sqlc.arg('tenant_id'), sqlc.arg('rollout_id'), sqlc.arg('instance_id'), sqlc.arg('status'),
    sqlc.narg('previous_runtime_version_id'), sqlc.arg('previous_image'),
    sqlc.narg('previous_custom_image_id'), sqlc.narg('previous_custom_image_build_id'),
    sqlc.arg('applied_mutation_seq')
)
ON CONFLICT (rollout_id, instance_id) DO NOTHING;

-- name: UpdateRuntimeRolloutInstanceStateAndSeq :exec
UPDATE runtime_rollout_instances
SET status = sqlc.arg('status'),
    operation_id = sqlc.narg('operation_id'),
    applied_mutation_seq = sqlc.arg('applied_mutation_seq'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND rollout_id = sqlc.arg('rollout_id') AND instance_id = sqlc.arg('instance_id');

-- name: MarkRuntimeRolloutInstanceSuperseded :exec
UPDATE runtime_rollout_instances
SET status = 'superseded',
    operation_id = NULL,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND rollout_id = sqlc.arg('rollout_id')
  AND instance_id = sqlc.arg('instance_id')
  AND status IN ('pending', 'waiting_image', 'upgrading');

-- name: ListRuntimeRolloutInstancesForRollout :many
-- scope: platform 按灰度计划扫描追踪行以推进升级或回滚。
SELECT * FROM runtime_rollout_instances
WHERE (tenant_id = sqlc.arg('tenant_id') OR app_platform_scope())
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

-- name: UpdateRuntimeRolloutInstanceRollback :exec
UPDATE runtime_rollout_instances
SET rollback_state = sqlc.arg('rollback_state'),
    rollback_operation_id = sqlc.narg('rollback_operation_id'),
    rollback_reason = sqlc.arg('rollback_reason'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND rollout_id = sqlc.arg('rollout_id')
  AND instance_id = sqlc.arg('instance_id');
