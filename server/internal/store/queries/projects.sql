-- name: CreateProject :one
INSERT INTO projects (id, tenant_id, name, slug, description, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetProject :one
SELECT * FROM projects WHERE tenant_id = $1 AND id = $2;

-- name: ListProjects :many
SELECT * FROM projects WHERE tenant_id = $1 ORDER BY created_at, id;

-- name: ListProjectsPage :many
-- 租户内全部项目（租户管理员视图），按 (created_at, id) 游标分页。
SELECT * FROM projects
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id
LIMIT sqlc.arg('page_limit');

-- name: ListProjectsForMemberPage :many
-- 用户所属的项目（成员视图）。
SELECT p.* FROM projects p
JOIN project_members pm ON pm.project_id = p.id AND pm.tenant_id = p.tenant_id
WHERE p.tenant_id = sqlc.arg('tenant_id') AND pm.user_id = sqlc.arg('user_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (p.created_at, p.id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY p.created_at, p.id
LIMIT sqlc.arg('page_limit');

-- name: UpdateProject :one
UPDATE projects
SET name = coalesce(sqlc.narg('name'), name),
    description = coalesce(sqlc.narg('description'), description),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: AddProjectMember :one
INSERT INTO project_members (project_id, tenant_id, user_id, role, added_by)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetProjectMemberRole :one
SELECT role FROM project_members WHERE tenant_id = $1 AND project_id = $2 AND user_id = $3;
