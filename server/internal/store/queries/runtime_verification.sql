-- name: CreateRuntimeVerification :one
INSERT INTO runtime_verifications (id, runtime_version_id, tenant_id, report, created_by)
VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: GetLatestRuntimeVerification :one
-- Runtime 验证（不含按构建产物运行的镜像验证）。
SELECT * FROM runtime_verifications WHERE runtime_version_id = $1 AND custom_image_build_id IS NULL
ORDER BY created_at DESC, id DESC LIMIT 1;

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
-- 镜像验证（自定义镜像 CI4，D-070 泛化）：用构建产物建验证实例；租户与验证设置快照在 report.settings 中。
INSERT INTO runtime_verifications (id, runtime_version_id, tenant_id, report, created_by, custom_image_build_id)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;
