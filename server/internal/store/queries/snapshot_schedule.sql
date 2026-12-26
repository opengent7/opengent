-- name: ListScheduledSnapshotCandidates :many
-- scope: platform 定时快照任务扫描候选实例。
SELECT * FROM agent_instances
WHERE state IN ('running', 'hibernated', 'stopped') AND data_class = 'durable' AND created_at < sqlc.arg('created_before')
  AND (sqlc.narg('after_id')::text IS NULL OR id > sqlc.narg('after_id'))
ORDER BY id
LIMIT sqlc.arg('max_rows');

-- name: GetLatestSnapshotCompletedAt :one
SELECT max(completed_at)::timestamptz FROM snapshots
WHERE tenant_id = $1 AND instance_id = $2 AND status = 'available';

-- name: ListExcessScheduledSnapshots :many
SELECT * FROM snapshots
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id') AND type = 'scheduled' AND status = 'available'
ORDER BY completed_at DESC, id DESC
OFFSET sqlc.arg('keep');

-- name: ListAvailableScheduledSnapshotIDs :many
SELECT id FROM snapshots
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id') AND type = 'scheduled' AND status = 'available'
ORDER BY completed_at DESC, id DESC;
