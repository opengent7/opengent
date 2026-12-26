-- name: CreateRuntimeVerification :one
INSERT INTO runtime_verifications (id, runtime_version_id, tenant_id, report, created_by, metadata_revision)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: GetLatestRuntimeVerification :one
SELECT v.* FROM runtime_verifications v JOIN runtime_versions r
    ON r.id = v.runtime_version_id AND r.metadata_revision = v.metadata_revision
WHERE v.runtime_version_id = $1 AND v.custom_image_build_id IS NULL
ORDER BY v.created_at DESC, v.id DESC LIMIT 1;

-- name: ListLatestRuntimeVerificationsByIDs :many
SELECT DISTINCT ON (v.runtime_version_id) v.*
FROM runtime_verifications v
JOIN runtime_versions r
    ON r.id = v.runtime_version_id AND r.metadata_revision = v.metadata_revision
WHERE v.runtime_version_id = ANY(sqlc.arg('runtime_version_ids')::text[])
  AND v.custom_image_build_id IS NULL
ORDER BY v.runtime_version_id, v.created_at DESC, v.id DESC;

-- name: ListRuntimeVerifications :many
SELECT * FROM runtime_verifications
WHERE runtime_version_id = sqlc.arg(runtime_version_id) AND custom_image_build_id IS NULL
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR (created_at, id) < (sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::text))
ORDER BY created_at DESC, id DESC LIMIT sqlc.arg(max_rows);

-- name: ListUnfinishedRuntimeVerifications :many
-- scope: platform 在线验证清理任务扫描未完成或实例尚未清除的验证记录。
-- Include completed rows until their instance is purged, so cleanup survives crashes and transitional states.
SELECT v.* FROM runtime_verifications v
WHERE (sqlc.arg(after_id)::text = '' OR v.id > sqlc.arg(after_id))
  AND (v.status IN ('pending', 'running') OR EXISTS (
      SELECT 1 FROM agent_instances i WHERE i.tenant_id = v.tenant_id AND i.id = v.instance_id AND i.state <> 'purged'))
ORDER BY v.id LIMIT sqlc.arg(max_rows);

-- name: LockRuntimeVerification :one
SELECT * FROM runtime_verifications WHERE id = $1 FOR UPDATE SKIP LOCKED;

-- name: UpdateRuntimeVerification :one
UPDATE runtime_verifications
SET status = $2, instance_id = $3, report = $4, error = $5, finished_at = $6, updated_at = now()
WHERE id = $1 RETURNING *;

-- name: CreateImageVerification :one
INSERT INTO runtime_verifications (id, runtime_version_id, tenant_id, report, created_by, custom_image_build_id, metadata_revision)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;
