-- name: CreateEphemeralInstance :one
-- 仅限 RuntimeVerification 与 AgentEval 内部构造器调用，公开 Create Instance API 严禁传入 data_class='ephemeral'。
INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, target_id, instance_class,
                             cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level,
                             custom_image_id, custom_image_build_id, data_class)
VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7, $8, $9, $10, $11, $12, $13,
        sqlc.narg('custom_image_id'), sqlc.narg('custom_image_build_id'), 'ephemeral')
RETURNING *;

-- name: CreateEphemeralLease :one
INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetEphemeralLeaseByInstance :one
SELECT * FROM ephemeral_instance_leases
WHERE tenant_id = $1 AND instance_id = $2;

-- name: LockEphemeralLeaseByInstance :one
SELECT * FROM ephemeral_instance_leases
WHERE tenant_id = $1 AND instance_id = $2
FOR UPDATE;

-- name: RecordEphemeralLeaseProviderHandle :one
UPDATE ephemeral_instance_leases
SET provider_handle = $3,
    updated_at = now()
WHERE tenant_id = $1 AND instance_id = $2
RETURNING *;

-- name: MarkEphemeralLeaseDeleting :one
-- 崩溃安全协议（D-144）：必须在调用 Provider Delete 之前先提交 deleting 意图与 provider_handle。
UPDATE ephemeral_instance_leases
SET state = 'deleting',
    provider_handle = CASE WHEN sqlc.arg('provider_handle')::text <> '' THEN sqlc.arg('provider_handle')::text ELSE provider_handle END,
    delete_requested_at = coalesce(delete_requested_at, now()),
    delete_attempts = delete_attempts + 1,
    last_error = sqlc.arg('last_error'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND state IN ('active', 'deleting')
RETURNING *;

-- name: MarkEphemeralLeasePurged :one
-- 仅在巡检取得 Provider 实证缺席（Get==NotFound 且 ephemeral-v1 列表为空）后写入 purge_verified_at。
UPDATE ephemeral_instance_leases
SET state = 'purged',
    purge_verified_at = now(),
    last_error = '',
    updated_at = now()
WHERE tenant_id = $1 AND instance_id = $2
  AND state = 'deleting'
RETURNING *;

-- name: MarkEphemeralLeaseCleanupRequired :one
UPDATE ephemeral_instance_leases
SET state = 'cleanup_required',
    last_error = $3,
    updated_at = now()
WHERE tenant_id = $1 AND instance_id = $2
  AND state IN ('active', 'deleting')
RETURNING *;

-- name: BindEphemeralLeaseDeleteAttempt :one
UPDATE ephemeral_instance_leases
SET state = 'deleting',
    target_id = CASE WHEN sqlc.arg('target_id')::text <> '' THEN sqlc.arg('target_id')::text ELSE target_id END,
    provider_handle = CASE WHEN sqlc.arg('provider_handle')::text <> '' THEN sqlc.arg('provider_handle')::text ELSE provider_handle END,
    data_generation = sqlc.arg('data_generation'),
    current_delete_attempt_id = sqlc.arg('attempt_id'),
    verified_delete_attempt_id = '',
    delete_requested_at = coalesce(delete_requested_at, now()),
    delete_attempts = delete_attempts + 1,
    last_error = '',
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND state IN ('active', 'deleting')
RETURNING *;

-- name: RecordEphemeralLeaseVerifiedAttempt :execrows
UPDATE ephemeral_instance_leases
SET verified_delete_attempt_id = sqlc.arg('attempt_id'),
    last_error = '',
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = sqlc.arg('instance_id')
  AND state = 'deleting'
  AND current_delete_attempt_id = sqlc.arg('attempt_id')
  AND data_generation = sqlc.arg('data_generation');

-- name: MarkEphemeralLeasePurgedVerified :one
-- 双锁 CAS 提交：要求当前删除尝试、已验证删除尝试、目标与数据代次全部精确命中才允许推进为 purged。
UPDATE ephemeral_instance_leases
SET state = 'purged',
    purge_verified_at = now(),
    last_error = '',
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = sqlc.arg('instance_id')
  AND state = 'deleting'
  AND target_id = sqlc.arg('target_id')
  AND provider_handle = sqlc.arg('provider_handle')
  AND data_generation = sqlc.arg('data_generation')
  AND current_delete_attempt_id <> ''
  AND current_delete_attempt_id = sqlc.arg('attempt_id')
  AND verified_delete_attempt_id = sqlc.arg('attempt_id')
RETURNING *;

-- name: MarkEphemeralLeaseCleanupRequiredForAttempt :one
UPDATE ephemeral_instance_leases
SET state = 'cleanup_required',
    last_error = sqlc.arg('last_error'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = sqlc.arg('instance_id')
  AND state IN ('active', 'deleting')
  AND (current_delete_attempt_id = '' OR current_delete_attempt_id = sqlc.arg('expected_attempt_id'))
  AND data_generation = sqlc.arg('data_generation')
RETURNING *;

-- name: ListEphemeralLeasesDueForCleanup :many
-- scope: platform 巡检到期的 active 租约与未确认清除的 deleting 租约。
SELECT * FROM ephemeral_instance_leases
WHERE (state = 'active' AND expires_at <= sqlc.arg('now')::timestamptz)
   OR state = 'deleting'
ORDER BY expires_at ASC, id ASC
LIMIT sqlc.arg('max_rows');

-- name: CreateSnapshotRestoreGrant :one
INSERT INTO snapshot_restore_grants (
    id, tenant_id, owner_id, source_snapshot_id, source_instance_id, dest_instance_id,
    operation_id, scope, read_only, expires_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, 'restore', $8, $9)
RETURNING *;

-- name: GetSnapshotRestoreGrantByOperation :one
SELECT * FROM snapshot_restore_grants
WHERE tenant_id = $1 AND operation_id = $2;

-- name: LockSnapshotRestoreGrantByOperation :one
SELECT * FROM snapshot_restore_grants
WHERE tenant_id = $1 AND operation_id = $2
FOR UPDATE;

-- name: ConsumeSnapshotRestoreGrant :one
UPDATE snapshot_restore_grants
SET consumed_at = now(),
    updated_at = now()
WHERE tenant_id = $1 AND operation_id = $2
  AND consumed_at IS NULL AND cancelled_at IS NULL
RETURNING *;

-- name: CancelSnapshotRestoreGrant :exec
UPDATE snapshot_restore_grants
SET cancelled_at = now(),
    updated_at = now()
WHERE tenant_id = $1 AND operation_id = $2
  AND consumed_at IS NULL AND cancelled_at IS NULL;

-- name: SnapshotRestoreGrantReferenced :one
-- 任意未消费且未取消的跨实例恢复授权均钉死源快照，阻止删除与 pack GC。
SELECT EXISTS (
    SELECT 1 FROM snapshot_restore_grants
    WHERE tenant_id = $1 AND source_snapshot_id = $2
      AND consumed_at IS NULL AND cancelled_at IS NULL
)::boolean;

-- name: InstanceSnapshotRestoreGrantReferenced :one
SELECT EXISTS (
    SELECT 1 FROM snapshot_restore_grants
    WHERE tenant_id = $1 AND source_instance_id = $2
      AND consumed_at IS NULL AND cancelled_at IS NULL
)::boolean;

-- name: GetLatestSnapshotRestoreGrantByDestInstance :one
SELECT * FROM snapshot_restore_grants
WHERE tenant_id = $1 AND dest_instance_id = $2
ORDER BY created_at DESC, id DESC
LIMIT 1;
