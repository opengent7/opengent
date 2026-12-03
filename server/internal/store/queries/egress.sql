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
-- scope: platform 出站策略同步任务按节点列出承载的实例。
-- 节点上需要出站策略的实例（占用或即将占用计算资源的状态），生成该节点的策略文件（平台作用域的系统任务）。
SELECT id, tenant_id, project_id FROM agent_instances
WHERE node_id = sqlc.arg('node_id') AND state = ANY(sqlc.arg('states')::text[]);

-- name: ListTunnelEgressInstances :many
-- scope: platform 出站策略同步任务列出经实例主动隧道出站的实例。
-- 经实例主动隧道出站的实例（没有节点、持有实例证书，D-061）：每个实例单独生成策略，发给持有其隧道会话的 Gateway。
SELECT id, tenant_id, project_id FROM agent_instances
WHERE node_id IS NULL AND tunnel_cert_serial <> '' AND state = ANY(sqlc.arg('states')::text[])
ORDER BY id;

-- name: ListEgressNodes :many
-- scope: platform 出站策略同步任务列出在线节点。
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
-- 申请列表（最新的在前，按 (created_at, id) 倒序游标分页）：project_id / status 为空表示不过滤。
SELECT * FROM egress_rule_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: CountEgressRequests :one
-- 与 ListEgressRequests 相同筛选条件的总数（include_total）。
SELECT count(*) FROM egress_rule_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'));

-- name: ListProjectPendingEgressRequests :many
-- 项目的全部待审批申请（计算能力出站目标的 pending 状态）。
SELECT id, domain, ports FROM egress_rule_requests
WHERE tenant_id = $1 AND project_id = $2 AND status = 'pending';

-- name: ListEgressRuleRequesters :many
-- 经批准申请创建该规则的申请人（规则到期提醒）。
SELECT DISTINCT requested_by FROM egress_rule_requests
WHERE tenant_id = $1 AND rule_id = $2 AND status = 'approved';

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

-- name: GetNodeImageBuildForBlock :one
-- 构建 Pod 的拦截记录对应于该节点当前或历史派发的构建；构建没有实例所有者时用空字符串。
SELECT id, tenant_id, coalesce(project_id, '') AS project_id, coalesce(created_by, '') AS owner_id
FROM custom_image_builds
WHERE tenant_id = $1 AND id = $2 AND builder_node_id = $3;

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
-- scope: platform 定期清理过期的出站拦截记录。
-- 删除超过保留期（7 天）的拦截记录（平台作用域的系统维护）。
DELETE FROM egress_blocks WHERE created_at < $1;

-- name: ListPlatformEgressInstances :many
-- scope: platform 原生出站策略同步任务列出运行中的沙箱实例。
-- 需要同步原生出站策略的实例（M7-6，平台作用域的系统任务）：运行中、在沙箱目标上，且目标为 platform 或实例此前下发过
-- 原生策略（目标改回 tunnel 后要收回为只放行平台地址）。
SELECT i.id, i.tenant_id, i.project_id, i.target_id::text AS target_id, coalesce(i.platform_entry, '')::text AS platform_entry,
       c.egress_mode
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.state = 'running'
  AND (c.egress_mode = 'platform' OR EXISTS (SELECT 1 FROM instance_platform_egress e WHERE e.instance_id = i.id))
ORDER BY i.id;

-- name: GetInstancePlatformEgress :one
SELECT * FROM instance_platform_egress WHERE tenant_id = $1 AND instance_id = $2;

-- name: RecordInstancePlatformEgressApplied :exec
-- 记录成功下发的原生出站策略，清除未完成的更新。
INSERT INTO instance_platform_egress (instance_id, tenant_id, project_id, target_id, applied_policy, applied_digest, applied_at)
VALUES (sqlc.arg('instance_id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('target_id'), sqlc.arg('applied_policy'),
        sqlc.arg('applied_digest'), sqlc.arg('applied_at'))
ON CONFLICT (instance_id) DO UPDATE SET target_id = EXCLUDED.target_id, applied_policy = EXCLUDED.applied_policy,
    applied_digest = EXCLUDED.applied_digest, applied_at = EXCLUDED.applied_at, pending_digest = '', pending_since = NULL,
    attempts = 0, last_error = '', updated_at = now()
WHERE instance_platform_egress.tenant_id = EXCLUDED.tenant_id;

-- name: RecordInstancePlatformEgressFailure :exec
-- 记录一次失败的下发：同一个目标策略的失败累计次数，pending_since 保持第一次失败的时间。
INSERT INTO instance_platform_egress (instance_id, tenant_id, project_id, target_id, pending_digest, pending_since, attempts, last_error)
VALUES (sqlc.arg('instance_id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('target_id'), sqlc.arg('pending_digest'),
        sqlc.arg('failed_at'), 1, sqlc.arg('last_error'))
ON CONFLICT (instance_id) DO UPDATE SET
    pending_since = CASE WHEN instance_platform_egress.pending_digest = EXCLUDED.pending_digest
                         THEN coalesce(instance_platform_egress.pending_since, EXCLUDED.pending_since) ELSE EXCLUDED.pending_since END,
    attempts = CASE WHEN instance_platform_egress.pending_digest = EXCLUDED.pending_digest THEN instance_platform_egress.attempts + 1 ELSE 1 END,
    pending_digest = EXCLUDED.pending_digest, last_error = EXCLUDED.last_error, updated_at = now()
WHERE instance_platform_egress.tenant_id = EXCLUDED.tenant_id;

-- name: DeleteInstancePlatformEgress :exec
DELETE FROM instance_platform_egress WHERE tenant_id = $1 AND instance_id = $2;
