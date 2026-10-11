-- name: CreateMembership :one
INSERT INTO memberships (tenant_id, user_id, role)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetMembership :one
SELECT * FROM memberships WHERE tenant_id = $1 AND user_id = $2;

-- name: ListMembershipsForUser :many
SELECT m.*, t.name AS tenant_name, t.slug AS tenant_slug, t.status AS tenant_status
FROM memberships m JOIN tenants t ON t.id = m.tenant_id
WHERE m.user_id = $1
ORDER BY t.name;

-- name: ListMembersPage :many
SELECT m.user_id, m.role, m.status, m.created_at, u.email, u.name
FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (m.created_at, m.user_id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY m.created_at, m.user_id
LIMIT sqlc.arg('page_limit');

-- name: GetMember :one
SELECT m.user_id, m.role, m.status, m.created_at, u.email, u.name
FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND m.user_id = $2;

-- name: UpdateMembership :exec
UPDATE memberships SET role = $3, status = $4, updated_at = now() WHERE tenant_id = $1 AND user_id = $2;

-- name: CountActiveTenantAdmins :one
SELECT count(*) FROM memberships WHERE tenant_id = $1 AND role = 'tenant_admin' AND status = 'active';
