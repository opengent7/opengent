-- name: CreateEgressRule :one
INSERT INTO egress_rules (id, tenant_id, project_id, domain, cidr, ports, action, expires_at, description, source, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: GetEgressRule :one
SELECT * FROM egress_rules WHERE tenant_id = $1 AND id = $2;

-- name: DeleteEgressRule :execrows
DELETE FROM egress_rules WHERE tenant_id = $1 AND id = $2;

-- name: ListEgressRules :many
-- 租户的出站规则。project_id 为空时只列租户级；include_projects 为真时同时列出全部项目级规则。
SELECT * FROM egress_rules
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (project_id IS NULL
       OR (sqlc.narg('project_id')::text IS NOT NULL AND project_id = sqlc.narg('project_id'))
       OR sqlc.arg('include_projects')::boolean)
ORDER BY project_id NULLS FIRST, created_at, id;

-- name: ListEgressRulesForProjects :many
-- 若干项目适用的规则（租户级 + 这些项目的项目级），生成节点策略时使用。
SELECT * FROM egress_rules
WHERE tenant_id = sqlc.arg('tenant_id') AND (project_id IS NULL OR project_id = ANY(sqlc.arg('project_ids')::text[]));

-- name: ListEgressPresetSettings :many
SELECT * FROM egress_preset_settings WHERE tenant_id = $1;

-- name: SetEgressPresetSetting :exec
INSERT INTO egress_preset_settings (tenant_id, preset, enabled, updated_by) VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, preset) DO UPDATE SET enabled = EXCLUDED.enabled, updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: ListNodeEgressInstances :many
-- 节点上需要出站策略的实例（占用或即将占用计算资源的状态），生成该节点的策略文件（平台作用域的系统任务）。
SELECT id, tenant_id, project_id FROM agent_instances
WHERE node_id = sqlc.arg('node_id') AND state = ANY(sqlc.arg('states')::text[]);

-- name: ListTunnelEgressInstances :many
-- 经实例主动隧道出站的实例（没有节点、持有实例证书，D-061）：每个实例单独生成策略，发给持有其隧道会话的 Gateway。
SELECT id, tenant_id, project_id FROM agent_instances
WHERE node_id IS NULL AND tunnel_cert_serial <> '' AND state = ANY(sqlc.arg('states')::text[])
ORDER BY id;

-- name: ListEgressNodes :many
-- 需要下发出站策略的节点：有心跳（cutoff 之后）的节点（平台作用域的系统任务）。
SELECT id, tenant_id, egress_policy_hash FROM target_nodes WHERE last_heartbeat_at > sqlc.arg('cutoff');

-- name: SetNodeEgressPolicyHash :exec
UPDATE target_nodes SET egress_policy_hash = $3 WHERE tenant_id = $1 AND id = $2;

-- name: ListModelProviderEndpoints :many
SELECT type, base_url, credential_mode FROM model_providers WHERE tenant_id = $1;

-- name: CreateEgressRequest :one
INSERT INTO egress_rule_requests (id, tenant_id, project_id, requested_by, domain, cidr, ports, expires_at, reason)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: GetEgressRequest :one
SELECT * FROM egress_rule_requests WHERE tenant_id = $1 AND id = $2;

-- name: LockEgressRequest :one
SELECT * FROM egress_rule_requests WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListEgressRequests :many
-- 申请列表：project_id / status 为空表示不过滤。
SELECT * FROM egress_rule_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
ORDER BY created_at DESC, id DESC
LIMIT 500;

-- name: DecideEgressRequest :one
UPDATE egress_rule_requests
SET status = $3, decided_by = $4, decided_at = $5, decision_reason = $6, rule_id = $7, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 'pending'
RETURNING *;

-- name: ListActiveTenantAdmins :many
-- 租户内有效的租户管理员（审批通知的接收人）。
SELECT u.id, u.email, u.name, coalesce(u.locale, '')::text AS locale
FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND m.role = 'tenant_admin' AND m.status = 'active' AND u.status = 'active' AND u.kind = 'human';

-- name: GetNodeInstanceForBlock :one
-- 拦截记录对应的实例必须在上报的节点上（节点不能伪造其他节点或租户的记录）。
SELECT id, tenant_id, project_id, owner_id FROM agent_instances
WHERE tenant_id = $1 AND id = $2 AND node_id = $3;

-- name: GetTunnelInstanceForBlock :one
-- 实例主动隧道的拦截记录只属于没有节点的实例（Gateway 按隧道会话的实例 ID 写入）。
SELECT id, tenant_id, project_id, owner_id FROM agent_instances
WHERE tenant_id = $1 AND id = $2 AND node_id IS NULL;

-- name: InsertEgressBlock :exec
INSERT INTO egress_blocks (id, tenant_id, project_id, instance_id, owner_id, host, addr, port, reason, count, first_seen_at, last_seen_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: ListEgressBlocks :many
-- 拦截记录，按最近一次出现倒序游标分页。owner_id / project_ids 用于成员与项目管理员的可见范围；为空表示不限制。
SELECT * FROM egress_blocks
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('instance_id')::text IS NULL OR instance_id = sqlc.narg('instance_id'))
  AND (sqlc.narg('host')::text IS NULL OR host = sqlc.narg('host') OR addr = sqlc.narg('host'))
  AND (sqlc.narg('since')::timestamptz IS NULL OR last_seen_at >= sqlc.narg('since'))
  AND (sqlc.narg('until')::timestamptz IS NULL OR last_seen_at < sqlc.narg('until'))
  AND (sqlc.narg('visible_owner')::text IS NULL OR owner_id = sqlc.narg('visible_owner')
       OR project_id = ANY(sqlc.arg('visible_projects')::text[]))
  AND (sqlc.narg('before_seen_at')::timestamptz IS NULL
       OR (last_seen_at, id) < (sqlc.narg('before_seen_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY last_seen_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: PruneEgressBlocks :execrows
-- 删除超过保留期（7 天）的拦截记录（平台作用域的系统维护）。
DELETE FROM egress_blocks WHERE created_at < $1;
