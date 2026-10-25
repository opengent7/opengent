-- Agent 制品（PRD §9.3，plan-execution-runtime.md 6.1）。平台级资源，没有租户列与 RLS。

-- name: ListAgentArtifactsByAgent :many
SELECT a.* FROM agent_artifacts a JOIN agent_versions v ON v.id = a.agent_version_id
WHERE v.agent_id = $1 ORDER BY a.agent_version_id, a.platform;

-- name: ListAgentArtifacts :many
SELECT * FROM agent_artifacts WHERE agent_version_id = $1 ORDER BY platform;

-- name: GetAgentArtifactByID :one
SELECT * FROM agent_artifacts WHERE id = $1;

-- name: RequestAgentArtifactFetch :one
-- 把平台置为等待拉取（force 为 false 时已就绪或正在拉取的平台不变）。
INSERT INTO agent_artifacts (id, agent_version_id, platform, status, source, requested_by)
VALUES (sqlc.arg('id'), sqlc.arg('agent_version_id'), sqlc.arg('platform'), 'pending', 'fetch', sqlc.narg('requested_by'))
ON CONFLICT (agent_version_id, platform) DO UPDATE
SET status = 'pending', source = 'fetch', error = '', attempts = 0, lease_until = NULL,
    requested_by = excluded.requested_by, updated_at = now()
WHERE sqlc.arg('force')::boolean OR agent_artifacts.status IN ('pending', 'failed')
RETURNING *;

-- name: ClaimAgentArtifact :one
-- 领取一个等待拉取（或租约已过期）的制品，加租约并计数。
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
-- 拉取失败：次数用完时置为 failed，否则回到 pending，lease_until 记为最早的重试时间。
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
-- 版本已就绪的制品（实例启动时解析下发）。
SELECT * FROM agent_artifacts WHERE agent_version_id = ANY(sqlc.arg('version_ids')::text[]) AND status = 'ready'
ORDER BY agent_version_id, platform;

-- name: GetAgentPackageSettings :one
-- Agent 制品的平台设置（platform_settings 不启用 RLS，任何作用域都能读取）。
SELECT agent_packages FROM platform_settings WHERE id = 'default';

-- name: UpdateAgentPackageSettings :one
UPDATE platform_settings SET agent_packages = $1, updated_at = now() WHERE id = 'default' RETURNING agent_packages;

-- name: GetRuntimeVersionByID :one
-- 实例启动时读取 Runtime 版本（不加锁）。
SELECT * FROM runtime_versions WHERE id = $1;
