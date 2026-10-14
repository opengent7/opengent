-- name: CreateTarget :one
INSERT INTO execution_targets (id, tenant_id, name, type, min_sandbox_level, labels, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetTarget :one
SELECT * FROM execution_targets WHERE tenant_id = $1 AND id = $2;

-- name: LockTarget :one
-- 删除目标时锁定目标行，和 target_nodes 的外键检查串行化，避免并发注册后被级联删除。
SELECT * FROM execution_targets WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListTargets :many
SELECT * FROM execution_targets WHERE tenant_id = $1 ORDER BY created_at, id;

-- name: ListTargetsForProjects :many
-- 项目可用的机器 = 本租户 visibility=tenant 的机器 + 通过 target_project_assignments 指定给这些项目的机器
-- （需求文档 §6.8.7）。机器列表与调度器（M1a 任务 B5）都使用本查询。
SELECT t.* FROM execution_targets t
WHERE t.tenant_id = sqlc.arg('tenant_id')
  AND (t.visibility = 'tenant'
       OR EXISTS (SELECT 1 FROM target_project_assignments a
                  WHERE a.target_id = t.id AND a.tenant_id = t.tenant_id AND a.project_id = ANY(sqlc.arg('project_ids')::text[])))
ORDER BY t.created_at, t.id;

-- name: ListTargetsForMember :many
-- 普通成员可见的机器：租户共享机器，或分配给成员所属项目的机器。
SELECT t.* FROM execution_targets t
WHERE t.tenant_id = sqlc.arg('tenant_id')
  AND (t.visibility = 'tenant'
       OR EXISTS (
           SELECT 1
           FROM target_project_assignments a
           JOIN project_members pm ON pm.tenant_id = a.tenant_id AND pm.project_id = a.project_id
           WHERE a.tenant_id = t.tenant_id
             AND a.target_id = t.id
             AND pm.user_id = sqlc.arg('user_id')
       ))
ORDER BY t.created_at, t.id;

-- name: GetTargetForMember :one
-- 普通成员读取单个机器时在数据库内完成可见性判断，避免先全量列举目标。
SELECT t.* FROM execution_targets t
WHERE t.tenant_id = sqlc.arg('tenant_id')
  AND t.id = sqlc.arg('id')
  AND (t.visibility = 'tenant'
       OR EXISTS (
           SELECT 1
           FROM target_project_assignments a
           JOIN project_members pm ON pm.tenant_id = a.tenant_id AND pm.project_id = a.project_id
           WHERE a.tenant_id = t.tenant_id
             AND a.target_id = t.id
             AND pm.user_id = sqlc.arg('user_id')
       ));

-- name: UpdateTarget :one
UPDATE execution_targets
SET name = coalesce(sqlc.narg('name'), name),
    min_sandbox_level = coalesce(sqlc.narg('min_sandbox_level'), min_sandbox_level),
    labels = coalesce(sqlc.narg('labels'), labels),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetTargetVisibility :exec
UPDATE execution_targets SET visibility = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: DeleteTargetAssignments :exec
DELETE FROM target_project_assignments WHERE tenant_id = $1 AND target_id = $2;

-- name: AddTargetAssignment :exec
INSERT INTO target_project_assignments (target_id, project_id, tenant_id) VALUES ($1, $2, $3);

-- name: ListTargetAssignments :many
SELECT project_id FROM target_project_assignments WHERE tenant_id = $1 AND target_id = $2 ORDER BY project_id;

-- name: DeleteTarget :execrows
DELETE FROM execution_targets WHERE tenant_id = $1 AND id = $2;

-- name: CountTargetNodes :one
SELECT count(*) FROM target_nodes WHERE tenant_id = $1 AND target_id = $2;

-- name: ListTargetNodes :many
SELECT * FROM target_nodes WHERE tenant_id = $1 AND target_id = $2 ORDER BY created_at, id;

-- name: ListNodesForTargets :many
SELECT * FROM target_nodes WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = ANY(sqlc.arg('target_ids')::text[]);

-- name: GetTargetNode :one
SELECT * FROM target_nodes WHERE tenant_id = $1 AND target_id = $2 AND id = $3 FOR UPDATE;

-- name: SetNodeScheduling :one
UPDATE target_nodes SET cordoned = $4, draining = $5, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2 AND id = $3
RETURNING *;

-- name: DeleteTargetNode :execrows
DELETE FROM target_nodes n
WHERE n.tenant_id = $1 AND n.target_id = $2 AND n.id = $3
  AND NOT EXISTS (
      SELECT 1 FROM agent_instances i
      WHERE i.tenant_id = n.tenant_id AND i.node_id = n.id AND i.state <> 'purged'
  );

-- name: CreateRegistrationToken :one
INSERT INTO registration_tokens (id, tenant_id, target_id, token_hash, expires_at, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetRegistrationTokenByHash :one
-- 平台作用域内调用（注册时节点尚无身份）；FOR UPDATE 防止同一令牌被并发使用两次。
SELECT * FROM registration_tokens WHERE token_hash = $1 FOR UPDATE;

-- name: MarkRegistrationTokenUsed :exec
UPDATE registration_tokens SET used_at = $2, node_id = $3 WHERE id = $1;

-- name: CreateTargetNode :exec
INSERT INTO target_nodes (id, tenant_id, target_id, hostname, agent_version, arch) VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetNodeByID :one
-- 平台作用域内调用（隧道连接只知道节点 ID）。
SELECT * FROM target_nodes WHERE id = $1;

-- name: UpdateNodeOnConnect :execrows
UPDATE target_nodes
SET hostname = $2, agent_version = $3, os = $4, arch = $5, kernel = $6, form_factor = $7, kvm = $8,
    sandbox_runtimes = $9, cgroup_version = $10, capacity = $11, connected_at = $12, last_heartbeat_at = $12,
    egress_policy_hash = '', updated_at = now()
WHERE id = $1;

-- name: UpdateNodeHeartbeat :execrows
UPDATE target_nodes SET used = $2, running_instances = $3, last_heartbeat_at = $4 WHERE id = $1;

-- name: MarkNodeDisconnected :exec
UPDATE target_nodes SET connected_at = NULL, updated_at = now() WHERE id = $1;
