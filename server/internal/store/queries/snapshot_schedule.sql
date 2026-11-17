-- name: ListScheduledSnapshotCandidates :many
-- scope: platform 定时快照任务扫描候选实例。
-- 定时快照的候选（平台作用域的系统任务，跨租户）：运行中、休眠或停止，创建已超过最短间隔。是否到期由调用方按生效策略判定。
SELECT * FROM agent_instances
WHERE state IN ('running', 'hibernated', 'stopped') AND created_at < sqlc.arg('created_before')
  AND (sqlc.narg('after_id')::text IS NULL OR id > sqlc.narg('after_id'))
ORDER BY id
LIMIT sqlc.arg('max_rows');

-- name: GetLatestSnapshotCompletedAt :one
-- 实例最近一份可用快照（任何类型）的完成时间；没有时为 NULL。
SELECT max(completed_at)::timestamptz FROM snapshots
WHERE tenant_id = $1 AND instance_id = $2 AND status = 'available';

-- name: ListExcessScheduledSnapshots :many
-- 超出保留份数的可用定时快照（最新的 keep 份之外），从最旧的开始删除。
SELECT * FROM snapshots
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id') AND type = 'scheduled' AND status = 'available'
ORDER BY completed_at DESC, id DESC
OFFSET sqlc.arg('keep');
