-- 模型网关路由组：草稿、有序成员与不可变发布版本（M6 L 阶段 1，plan-model-gateway-plugins.md §5.2）。

-- name: ListModelRouteGroups :many
SELECT * FROM model_route_groups
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id LIMIT sqlc.arg('page_limit');

-- name: GetModelRouteGroup :one
SELECT * FROM model_route_groups WHERE tenant_id = $1 AND id = $2;

-- name: GetModelRouteGroupForUpdate :one
SELECT * FROM model_route_groups WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: CreateModelRouteGroup :one
INSERT INTO model_route_groups (id, tenant_id, name, model_slug, description, strategy, allowed_project_ids, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: UpdateModelRouteGroupDraft :one
-- 修改草稿或状态并递增 draft_version；expected_version 为空时不校验（发布另有严格校验）。
UPDATE model_route_groups
SET name = coalesce(sqlc.narg('name'), name),
    model_slug = coalesce(sqlc.narg('model_slug'), model_slug),
    description = coalesce(sqlc.narg('description'), description),
    strategy = coalesce(sqlc.narg('strategy'), strategy),
    status = coalesce(sqlc.narg('status'), status),
    allowed_project_ids = coalesce(sqlc.narg('allowed_project_ids')::text[], allowed_project_ids),
    draft_version = draft_version + 1,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND (sqlc.narg('expected_version')::bigint IS NULL OR draft_version = sqlc.narg('expected_version')::bigint)
RETURNING *;

-- name: PublishModelRouteGroup :one
-- 切换发布指针（与插入版本在同一事务内）；draft_version 不等于预期版本时不更新任何行（并发发布 409）。
UPDATE model_route_groups
SET published_revision_id = sqlc.arg('revision_id'),
    published_at = sqlc.arg('published_at'),
    status = 'published',
    draft_version = draft_version + 1,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND draft_version = sqlc.arg('expected_version')
RETURNING *;

-- name: DeleteModelRouteGroup :execrows
DELETE FROM model_route_groups WHERE tenant_id = $1 AND id = $2;

-- name: ListModelRouteMembers :many
SELECT * FROM model_route_members WHERE tenant_id = $1 AND route_group_id = $2 ORDER BY priority;

-- name: DeleteModelRouteMembers :exec
DELETE FROM model_route_members WHERE tenant_id = $1 AND route_group_id = $2;

-- name: CreateModelRouteMember :exec
INSERT INTO model_route_members (id, tenant_id, route_group_id, provider_id, backend_model, backend_route_ref, protocol,
                                 priority, weight)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: NextModelRouteRevisionNo :one
SELECT (coalesce(max(revision_no), 0) + 1)::integer FROM model_route_revisions WHERE tenant_id = $1 AND route_group_id = $2;

-- name: CreateModelRouteRevision :one
INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot,
                                   published_by, published_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: ListModelRouteRevisions :many
-- 按版本号从新到旧；游标为上一页最后一个版本号。
SELECT * FROM model_route_revisions
WHERE tenant_id = sqlc.arg('tenant_id') AND route_group_id = sqlc.arg('route_group_id')
  AND (sqlc.narg('before_revision_no')::integer IS NULL OR revision_no < sqlc.narg('before_revision_no')::integer)
ORDER BY revision_no DESC LIMIT sqlc.arg('page_limit');

-- name: GetModelRouteRevision :one
SELECT * FROM model_route_revisions WHERE tenant_id = $1 AND route_group_id = $2 AND id = $3;
