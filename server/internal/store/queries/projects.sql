-- name: CreateProject :one
INSERT INTO projects (id, tenant_id, name, slug, description, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetProject :one
SELECT * FROM projects WHERE tenant_id = $1 AND id = $2;

-- name: ListProjectNamesByIDs :many
SELECT id, name FROM projects WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListProjects :many
SELECT * FROM projects WHERE tenant_id = $1 ORDER BY created_at, id;

-- name: ListProjectsPage :many
SELECT p.*,
       (SELECT count(*) FROM project_members pm WHERE pm.tenant_id = p.tenant_id AND pm.project_id = p.id AND NOT starts_with(pm.user_id, 'sa_')) AS member_count,
       (SELECT count(*) FROM agent_instances i WHERE i.tenant_id = p.tenant_id AND i.project_id = p.id AND i.state <> 'purged') AS instance_count
FROM projects p
WHERE p.tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (p.created_at, p.id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY p.created_at, p.id
LIMIT sqlc.arg('page_limit');

-- name: ListProjectsForMemberPage :many
SELECT p.*,
       (SELECT count(*) FROM project_members m WHERE m.tenant_id = p.tenant_id AND m.project_id = p.id AND NOT starts_with(m.user_id, 'sa_')) AS member_count,
       (SELECT count(*) FROM agent_instances i WHERE i.tenant_id = p.tenant_id AND i.project_id = p.id AND i.state <> 'purged') AS instance_count
FROM projects p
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

-- name: GetProjectMemberRoleForShare :one
-- 创建实例分享前对项目成员行加共享锁，与移除项目成员的 DELETE project_members 串行化，防止并发创建分享逃逸吊销。
SELECT role FROM project_members WHERE tenant_id = $1 AND project_id = $2 AND user_id = $3 FOR SHARE;

-- name: ListMyProjectRoles :many
SELECT project_id, role FROM project_members WHERE tenant_id = $1 AND user_id = $2;

-- name: CountProjects :one
SELECT count(*) FROM projects WHERE tenant_id = $1;

-- name: LockTenantProjects :exec
-- 同一租户内创建项目时串行化套餐上限检查；事务结束自动释放。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.projects:' || sqlc.arg('tenant_id')::text, 0));

-- name: GetProjectCounts :one
SELECT
  (SELECT count(*) FROM project_members pm WHERE pm.tenant_id = sqlc.arg('member_tenant_id') AND pm.project_id = sqlc.arg('member_project_id') AND NOT starts_with(pm.user_id, 'sa_')) AS member_count,
  (SELECT count(*) FROM agent_instances i WHERE i.tenant_id = sqlc.arg('instance_tenant_id') AND i.project_id = sqlc.arg('instance_project_id') AND i.state <> 'purged') AS instance_count;

-- name: UpdateProjectStatus :one
UPDATE projects SET status = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2 RETURNING *;

-- name: LockProject :exec
-- 删除项目前独占锁定项目行，阻塞并发创建实例（agent_instances 外键 FOR KEY SHARE），消除删项目与建实例的事务内竞态。
SELECT 1 FROM projects WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: DeleteProject :execrows
DELETE FROM projects WHERE tenant_id = $1 AND id = $2;

-- name: CountProjectsByIDs :one
SELECT count(*) FROM projects WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListProjectMembers :many
SELECT pm.user_id, pm.role, pm.created_at, u.email, u.name
FROM project_members pm JOIN users u ON u.id = pm.user_id
WHERE pm.tenant_id = sqlc.arg('tenant_id') AND pm.project_id = sqlc.arg('project_id') AND u.kind = 'human'
  AND (cardinality(sqlc.arg('user_ids')::text[]) = 0 OR pm.user_id = ANY(sqlc.arg('user_ids')::text[]))
  AND (sqlc.narg('q')::text IS NULL OR u.email ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR u.name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (pm.created_at, pm.user_id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY pm.created_at, pm.user_id
LIMIT sqlc.arg('page_limit');

-- name: UpdateProjectMemberRole :execrows
UPDATE project_members SET role = $4, updated_at = now()
WHERE tenant_id = $1 AND project_id = $2 AND user_id = $3 AND NOT starts_with(user_id, 'sa_');

-- name: RemoveProjectMember :execrows
DELETE FROM project_members WHERE tenant_id = $1 AND project_id = $2 AND user_id = $3 AND NOT starts_with(user_id, 'sa_');

-- name: UserInAnyProject :one
SELECT EXISTS (SELECT 1 FROM project_members WHERE tenant_id = $1 AND user_id = $2)::boolean;

-- name: SetProjectModelGatewayDefaults :one
UPDATE projects
SET model_gateway_defaults = $3, updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: GetProjectModelGatewayDefaults :one
SELECT model_gateway_defaults FROM projects WHERE tenant_id = $1 AND id = $2;
