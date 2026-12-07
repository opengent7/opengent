-- name: ListAgentArtifactsByAgent :many
SELECT a.* FROM agent_artifacts a JOIN agent_versions v ON v.id = a.agent_version_id
WHERE v.agent_id = $1 ORDER BY a.agent_version_id, a.platform;

-- name: ListAgentArtifacts :many
SELECT * FROM agent_artifacts WHERE agent_version_id = $1 ORDER BY platform;

-- name: RequestAgentArtifactFetch :one
INSERT INTO agent_artifacts (id, agent_version_id, platform, status, source, requested_by)
VALUES (sqlc.arg('id'), sqlc.arg('agent_version_id'), sqlc.arg('platform'), 'pending', 'fetch', sqlc.narg('requested_by'))
ON CONFLICT (agent_version_id, platform) DO UPDATE
SET status = 'pending', source = 'fetch', error = '', attempts = 0, lease_until = NULL,
    requested_by = excluded.requested_by, updated_at = now()
WHERE sqlc.arg('force')::boolean OR agent_artifacts.status IN ('pending', 'failed')
RETURNING *;

-- name: ClaimAgentArtifact :one
UPDATE agent_artifacts SET status = 'fetching', attempts = attempts + 1, lease_until = sqlc.arg('lease')::timestamptz, updated_at = now()
WHERE id = (
    SELECT id FROM agent_artifacts
    WHERE (status = 'pending' AND (lease_until IS NULL OR lease_until <= sqlc.arg('now')::timestamptz))
       OR (status = 'fetching' AND lease_until < sqlc.arg('now')::timestamptz)
    ORDER BY updated_at, id
    LIMIT 1 FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: CompleteAgentArtifact :one
-- 拉取成功：只更新本次领取的记录（租约仍由本任务持有）。
UPDATE agent_artifacts
SET status = 'ready', sha256 = sqlc.arg('sha256'), size_bytes = sqlc.arg('size_bytes'), entry = sqlc.arg('entry'),
    error = '', lease_until = NULL, ready_at = now(), updated_at = now()
WHERE id = sqlc.arg('id') AND status = 'fetching' AND attempts = sqlc.arg('attempts')
RETURNING *;

-- name: FailAgentArtifact :one
UPDATE agent_artifacts
SET status = CASE WHEN sqlc.arg('final')::boolean THEN 'failed' ELSE 'pending' END,
    error = sqlc.arg('error'),
    lease_until = CASE WHEN sqlc.arg('final')::boolean THEN NULL ELSE sqlc.narg('retry_at')::timestamptz END,
    updated_at = now()
WHERE id = sqlc.arg('id') AND status = 'fetching' AND attempts = sqlc.arg('attempts')
RETURNING *;

-- name: UpsertUploadedAgentArtifact :one
INSERT INTO agent_artifacts (id, agent_version_id, platform, status, source, sha256, size_bytes, entry, requested_by, ready_at)
VALUES (sqlc.arg('id'), sqlc.arg('agent_version_id'), sqlc.arg('platform'), 'ready', 'upload', sqlc.arg('sha256'),
        sqlc.arg('size_bytes'), sqlc.arg('entry'), sqlc.narg('requested_by'), now())
ON CONFLICT (agent_version_id, platform) DO UPDATE
SET status = 'ready', source = 'upload', sha256 = excluded.sha256, size_bytes = excluded.size_bytes, entry = excluded.entry,
    error = '', attempts = 0, lease_until = NULL, requested_by = excluded.requested_by, ready_at = now(), updated_at = now()
RETURNING *;

-- name: GetAgentVersionByID :one
SELECT * FROM agent_versions WHERE id = $1;

-- name: ListReadyAgentArtifacts :many
SELECT * FROM agent_artifacts WHERE agent_version_id = ANY(sqlc.arg('version_ids')::text[]) AND status = 'ready'
ORDER BY agent_version_id, platform;

-- name: GetAgentPackageSettings :one
SELECT agent_packages FROM platform_settings WHERE id = 'default';

-- name: LockAgentPackageSettings :one
-- 修改平台设置前加行锁读取：省略的开关保持当前值，并发的修改不能用各自读到的旧值互相覆盖。
SELECT agent_packages FROM platform_settings WHERE id = 'default' FOR UPDATE;

-- name: UpdateAgentPackageSettings :one
UPDATE platform_settings SET agent_packages = $1, updated_at = now() WHERE id = 'default' RETURNING agent_packages;

-- name: GetRuntimeVersionByID :one
SELECT * FROM runtime_versions WHERE id = $1;

-- name: HoldAgentArtifactObject :exec
-- 写入对象存储前登记摘要：保留期内回收跳过；调用方须在同一事务先取咨询锁。
INSERT INTO agent_artifact_holds (sha256, held_until) VALUES (sqlc.arg('sha256'), sqlc.arg('held_until')::timestamptz)
ON CONFLICT (sha256) DO UPDATE
SET held_until = GREATEST(agent_artifact_holds.held_until, excluded.held_until), gc_marked_at = NULL, updated_at = now();

-- name: LockAgentArtifactObject :exec
-- 事务级咨询锁：登记写入与回收同一个摘要时互斥。
SELECT pg_advisory_xact_lock(hashtextextended('agent-artifact-object:' || sqlc.arg('sha256')::text, 0));

-- name: AgentArtifactObjectReferenced :one
SELECT EXISTS (SELECT 1 FROM agent_artifacts a WHERE a.sha256 = sqlc.arg('digest')::text);

-- name: GetAgentArtifactHold :one
SELECT * FROM agent_artifact_holds WHERE sha256 = $1;

-- name: MarkAgentArtifactObjectUnreferenced :exec
INSERT INTO agent_artifact_holds (sha256, held_until, gc_marked_at)
VALUES (sqlc.arg('sha256'), sqlc.arg('now')::timestamptz, sqlc.arg('now')::timestamptz)
ON CONFLICT (sha256) DO UPDATE
SET gc_marked_at = COALESCE(agent_artifact_holds.gc_marked_at, excluded.gc_marked_at), updated_at = now();

-- name: ClearAgentArtifactObjectMark :exec
UPDATE agent_artifact_holds SET gc_marked_at = NULL, updated_at = now() WHERE sha256 = $1 AND gc_marked_at IS NOT NULL;

-- name: DeleteAgentArtifactHold :exec
DELETE FROM agent_artifact_holds WHERE sha256 = $1;

-- name: DeleteExpiredAgentArtifactHolds :execrows
DELETE FROM agent_artifact_holds WHERE held_until <= sqlc.arg('now')::timestamptz AND gc_marked_at IS NULL;
