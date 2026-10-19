-- name: GetInstanceRecovery :one
SELECT * FROM instance_recoveries WHERE tenant_id = $1 AND instance_id = $2;

-- name: PinInstanceRecovery :execrows
-- 调用方持有实例锁。只接受本实例的可用快照；已有来源不可被重试覆盖。
INSERT INTO instance_recoveries (tenant_id, instance_id, project_id, snapshot_id, backup_snapshot_id)
SELECT s.tenant_id, s.instance_id, s.project_id, s.id, sqlc.narg('backup_snapshot_id')::text
FROM snapshots s
WHERE s.tenant_id = sqlc.arg('tenant_id') AND s.instance_id = sqlc.arg('instance_id')
  AND s.id = sqlc.arg('snapshot_id') AND s.status = 'available'
ON CONFLICT (instance_id) DO NOTHING;

-- name: CompleteInstanceRecovery :execrows
-- 只有完成当前受保护来源的恢复后才能解除保护。
DELETE FROM instance_recoveries WHERE tenant_id = $1 AND instance_id = $2 AND snapshot_id = $3;

-- name: SnapshotRecoveryReferenced :one
SELECT EXISTS (
    SELECT 1 FROM instance_recoveries
    WHERE tenant_id = $1 AND instance_id = $2 AND (snapshot_id IS NULL OR snapshot_id = $3 OR backup_snapshot_id = $3)
)::boolean;
