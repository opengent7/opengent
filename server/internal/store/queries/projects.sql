-- name: CreateProject :one
INSERT INTO projects (id, tenant_id, name, slug, description, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetProject :one
SELECT * FROM projects WHERE tenant_id = $1 AND id = $2;

-- name: ListProjects :many
SELECT * FROM projects WHERE tenant_id = $1 ORDER BY created_at, id;

-- name: AddProjectMember :one
INSERT INTO project_members (project_id, tenant_id, user_id, role, added_by)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;
