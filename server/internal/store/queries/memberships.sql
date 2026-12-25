-- name: CreateMembership :one
INSERT INTO memberships (tenant_id, user_id, role)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetMembership :one
SELECT * FROM memberships WHERE tenant_id = $1 AND user_id = $2;

-- name: GetMembershipForShare :one
-- 创建实例分享前对成员行加共享锁，与成员禁用/离职的 UPDATE memberships 串行化，防止并发创建分享逃逸离职吊销。
SELECT * FROM memberships WHERE tenant_id = $1 AND user_id = $2 FOR SHARE;

-- name: ListMembershipsForUser :many
-- scope: user 登录用户列出自己所属的全部租户成员关系（含各租户是否担任项目管理员）。
SELECT m.*, t.name AS tenant_name, t.slug AS tenant_slug, t.status AS tenant_status,
       EXISTS (
           SELECT 1 FROM project_members pm
           WHERE pm.tenant_id = m.tenant_id AND pm.user_id = $1 AND pm.role = 'project_admin'
       )::bool AS manages_projects
FROM memberships m JOIN tenants t ON t.id = m.tenant_id
WHERE m.user_id = $1
ORDER BY t.name;

-- name: ListMembersPage :many
SELECT m.user_id, m.role, m.status, m.created_at, u.email, u.name, u.last_login_at
FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = sqlc.arg('tenant_id') AND u.kind = 'human'
  AND (sqlc.narg('q')::text IS NULL OR u.email ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR u.name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (coalesce(cardinality(sqlc.arg('user_ids')::text[]), 0) = 0 OR m.user_id = ANY(sqlc.arg('user_ids')::text[]))
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (m.created_at, m.user_id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY m.created_at, m.user_id
LIMIT sqlc.arg('page_limit');

-- name: UserManagesProjects :one
SELECT EXISTS (
    SELECT 1 FROM project_members
    WHERE tenant_id = $1 AND user_id = $2 AND role = 'project_admin'
)::bool AS manages;

-- name: GetMember :one
SELECT m.user_id, m.role, m.status, m.created_at, u.email, u.name, u.last_login_at
FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND m.user_id = $2 AND u.kind = 'human';

-- name: UpdateMembership :exec
UPDATE memberships SET role = $3, status = $4, updated_at = now() WHERE tenant_id = $1 AND user_id = $2;

-- name: CountActiveTenantAdmins :one
-- 服务账号不计入（"至少保留一个有效租户管理员"指人类成员）。
SELECT count(*) FROM memberships WHERE tenant_id = $1 AND role = 'tenant_admin' AND status = 'active'
  AND NOT starts_with(user_id, 'sa_');

-- name: LockTenantAdmins :exec
-- 同一租户的成员角色 / 状态变更串行化（事务级咨询锁），保证"至少保留一个有效租户管理员"的检查与更新之间
-- 不会被并发的降级或停用穿插（两人同时互相降级时只有一个成功）。
SELECT pg_advisory_xact_lock(hashtext('opengent.tenant_admins:' || sqlc.arg('tenant_id')::text));
