-- 自定义镜像（PRD §9.6，D-081，plan-custom-images.md CI1）：镜像定义、不可变修订与构建记录。

-- name: CreateCustomImage :one
INSERT INTO custom_images (id, tenant_id, project_id, key, name, description, auto_rebuild, allowed_project_ids, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, sqlc.arg('allowed_project_ids')::text[], $8)
RETURNING *;

-- name: GetCustomImage :one
SELECT * FROM custom_images WHERE tenant_id = $1 AND id = $2;

-- name: GetCustomImageForUpdate :one
SELECT * FROM custom_images WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListCustomImages :many
-- 租户公用镜像在前，然后按项目与 key。
SELECT * FROM custom_images WHERE tenant_id = $1 ORDER BY project_id NULLS FIRST, key;

-- name: CountCustomImages :one
SELECT count(*) FROM custom_images WHERE tenant_id = $1;

-- name: UpdateCustomImage :one
UPDATE custom_images
SET name = coalesce(sqlc.narg('name'), name),
    description = coalesce(sqlc.narg('description'), description),
    auto_rebuild = coalesce(sqlc.narg('auto_rebuild'), auto_rebuild),
    allowed_project_ids = coalesce(sqlc.narg('allowed_project_ids')::text[], allowed_project_ids),
    verification = coalesce(sqlc.narg('verification'), verification),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteCustomImage :execrows
DELETE FROM custom_images WHERE tenant_id = $1 AND id = $2;

-- name: CountCustomImageInstances :one
-- 当前使用或待切换到该镜像的实例数（删除镜像前检查）。
SELECT count(*) FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (custom_image_id = sqlc.arg('custom_image_id')::text OR pending_image ->> 'custom_image_id' = sqlc.arg('custom_image_id')::text);

-- name: CountTenantProjects :one
-- 校验项目 ID 都属于本租户。
SELECT count(*) FROM projects WHERE tenant_id = $1 AND id = ANY(sqlc.arg('project_ids')::text[]);

-- name: NextCustomImageRevision :one
SELECT coalesce(max(revision), 0)::integer + 1 FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2;

-- name: CreateCustomImageRevision :one
INSERT INTO custom_image_revisions (
    tenant_id, project_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status, reviewed_by, reviewed_at, created_by
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: GetCustomImageRevision :one
SELECT * FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2 AND revision = $3;

-- name: GetCustomImageRevisionForUpdate :one
SELECT * FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2 AND revision = $3 FOR UPDATE;

-- name: GetLatestCustomImageRevision :one
SELECT * FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2 ORDER BY revision DESC LIMIT 1;

-- name: ListCustomImageRevisions :many
SELECT * FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2 ORDER BY revision DESC;

-- name: CustomImageRevisionSummaries :many
-- 各镜像的最新修订号与待审批修订数（列表视图）。
SELECT custom_image_id,
       max(revision)::integer AS latest_revision,
       count(*) FILTER (WHERE approval_status = 'pending')::integer AS pending_revisions
FROM custom_image_revisions WHERE tenant_id = $1 GROUP BY custom_image_id;

-- name: ReviewCustomImageRevision :one
-- 审批只作用于待审批的修订；并发审批时后到者得到 no rows。
UPDATE custom_image_revisions
SET approval_status = sqlc.arg('approval_status'), reviewed_by = sqlc.arg('reviewed_by'), reviewed_at = now(),
    reject_reason = sqlc.arg('reject_reason'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id') AND revision = sqlc.arg('revision')
  AND approval_status = 'pending'
RETURNING *;

-- name: CreateCustomImageBuild :one
INSERT INTO custom_image_builds (
    id, tenant_id, project_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, created_by
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: GetCustomImageBuild :one
SELECT * FROM custom_image_builds WHERE tenant_id = $1 AND id = $2;

-- name: ListCustomImageBuildsPage :many
-- 镜像的构建，最新的在前，按 (created_at, id) 倒序游标分页。
SELECT * FROM custom_image_builds
WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id')
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: GetPublishedRuntimeVersion :one
-- 构建可以选择的 Runtime 版本：已发布（不加锁，只读）。
SELECT * FROM runtime_versions WHERE (id = $1 OR version = $1) AND status = 'published';
