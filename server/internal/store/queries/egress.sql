-- name: CreateEgressRule :one
INSERT INTO egress_rules (id, tenant_id, project_id, domain, cidr, ports, action, expires_at, description, source, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: GetEgressRule :one
SELECT * FROM egress_rules WHERE tenant_id = $1 AND id = $2;

-- name: DeleteEgressRule :execrows
DELETE FROM egress_rules WHERE tenant_id = $1 AND id = $2;

-- name: ListEgressRules :many
SELECT * FROM egress_rules
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (project_id IS NULL
       OR (sqlc.narg('project_id')::text IS NOT NULL AND project_id = sqlc.narg('project_id'))
       OR sqlc.arg('include_projects')::boolean)
ORDER BY project_id NULLS FIRST, created_at, id;

-- name: ListEgressRulesForProjects :many
SELECT * FROM egress_rules
WHERE tenant_id = sqlc.arg('tenant_id') AND (project_id IS NULL OR project_id = ANY(sqlc.arg('project_ids')::text[]));

-- name: ListEgressPresetSettings :many
SELECT * FROM egress_preset_settings WHERE tenant_id = $1;

-- name: SetEgressPresetSetting :exec
INSERT INTO egress_preset_settings (tenant_id, preset, enabled, updated_by) VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, preset) DO UPDATE SET enabled = EXCLUDED.enabled, updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: ListNodeEgressInstances :many
-- scope: platform 出站策略同步任务按节点列出承载的实例。
SELECT id, tenant_id, project_id FROM agent_instances
WHERE node_id = sqlc.arg('node_id') AND state = ANY(sqlc.arg('states')::text[]);

-- name: ListNodesEgressInstances :many
-- scope: platform 出站策略同步任务按节点批次列出承载的实例。
SELECT node_id::text AS node_id, id, tenant_id, project_id FROM agent_instances
WHERE node_id = ANY(sqlc.arg('node_ids')::text[]) AND state = ANY(sqlc.arg('states')::text[])
ORDER BY node_id, id;

-- name: ListTunnelEgressInstances :many
-- scope: platform 出站策略同步任务列出经实例主动隧道出站的实例。
SELECT id, tenant_id, project_id FROM agent_instances
WHERE node_id IS NULL AND tunnel_cert_serial <> '' AND state = ANY(sqlc.arg('states')::text[])
ORDER BY id;

-- name: ListEgressNodes :many
-- scope: platform 出站策略同步任务列出在线节点。
SELECT id, tenant_id, egress_policy_hash FROM target_nodes
WHERE connected_at IS NOT NULL AND last_heartbeat_at > sqlc.arg('cutoff');

-- name: SetNodeEgressPolicyHash :exec
UPDATE target_nodes SET egress_policy_hash = $3 WHERE tenant_id = $1 AND id = $2;

-- name: ListModelProviderEndpoints :many
SELECT type, base_url, credential_mode FROM model_providers WHERE tenant_id = $1;

-- name: CreateEgressRequest :one
INSERT INTO egress_rule_requests (id, tenant_id, project_id, requested_by, domain, cidr, ports, expires_at, reason)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: LockEgressRequest :one
SELECT * FROM egress_rule_requests WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListEgressRequests :many
SELECT * FROM egress_rule_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: CountEgressRequests :one
SELECT count(*) FROM egress_rule_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'));

-- name: ListProjectPendingEgressRequests :many
SELECT id, domain, ports FROM egress_rule_requests
WHERE tenant_id = $1 AND project_id = $2 AND status = 'pending';

-- name: ListEgressRuleRequesters :many
SELECT DISTINCT requested_by FROM egress_rule_requests
WHERE tenant_id = $1 AND rule_id = $2 AND status = 'approved';

-- name: DecideEgressRequest :one
UPDATE egress_rule_requests
SET status = $3, decided_by = $4, decided_at = $5, decision_reason = $6, rule_id = $7, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 'pending'
RETURNING *;

-- name: ListActiveTenantAdmins :many
SELECT u.id, u.email, u.name, coalesce(u.locale, '')::text AS locale
FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND m.role = 'tenant_admin' AND m.status = 'active' AND u.status = 'active' AND u.kind = 'human';

-- name: InsertNodeInstanceEgressBlocksBatch :execrows
-- scope: platform 节点批量上报实例出站拦截记录；关联 agent_instances 与 target_nodes 校验实例归属本节点及租户关系。
WITH batch AS (
    SELECT unnest(sqlc.arg('ids')::text[]) AS id,
           unnest(sqlc.arg('tenant_ids')::text[]) AS tenant_id,
           unnest(sqlc.arg('instance_ids')::text[]) AS instance_id,
           unnest(sqlc.arg('hosts')::text[]) AS host,
           unnest(sqlc.arg('addrs')::text[]) AS addr,
           unnest(sqlc.arg('ports')::int4[]) AS port,
           unnest(sqlc.arg('reasons')::text[]) AS reason,
           unnest(sqlc.arg('counts')::int4[]) AS count,
           unnest(sqlc.arg('first_seen_ats')::timestamptz[]) AS first_seen_at,
           unnest(sqlc.arg('last_seen_ats')::timestamptz[]) AS last_seen_at
)
INSERT INTO egress_blocks (id, tenant_id, project_id, instance_id, owner_id, host, addr, port, reason, count, first_seen_at, last_seen_at)
SELECT u.id, i.tenant_id, i.project_id, i.id, i.owner_id, u.host, u.addr, u.port, u.reason, u.count, u.first_seen_at, u.last_seen_at
FROM batch u
JOIN agent_instances i
  ON i.tenant_id = u.tenant_id
 AND i.id = u.instance_id
 AND i.node_id = sqlc.arg('node_id')::text
JOIN target_nodes n
  ON n.id = i.node_id
 AND (n.tenant_id = i.tenant_id OR n.tenant_id = app_pool_tenant());

-- name: InsertNodeImageBuildEgressBlocksBatch :execrows
-- scope: platform 节点批量上报镜像构建出站拦截记录；关联 custom_image_builds 与 target_nodes 校验构建归属本节点及租户关系。
WITH batch AS (
    SELECT unnest(sqlc.arg('ids')::text[]) AS id,
           unnest(sqlc.arg('tenant_ids')::text[]) AS tenant_id,
           unnest(sqlc.arg('build_ids')::text[]) AS build_id,
           unnest(sqlc.arg('hosts')::text[]) AS host,
           unnest(sqlc.arg('addrs')::text[]) AS addr,
           unnest(sqlc.arg('ports')::int4[]) AS port,
           unnest(sqlc.arg('reasons')::text[]) AS reason,
           unnest(sqlc.arg('counts')::int4[]) AS count,
           unnest(sqlc.arg('first_seen_ats')::timestamptz[]) AS first_seen_at,
           unnest(sqlc.arg('last_seen_ats')::timestamptz[]) AS last_seen_at
)
INSERT INTO egress_blocks (id, tenant_id, project_id, instance_id, owner_id, host, addr, port, reason, count, first_seen_at, last_seen_at)
SELECT u.id, b.tenant_id, coalesce(b.project_id, ''), b.id, coalesce(b.created_by, ''), u.host, u.addr, u.port, u.reason, u.count, u.first_seen_at, u.last_seen_at
FROM batch u
JOIN custom_image_builds b
  ON b.tenant_id = u.tenant_id
 AND b.id = u.build_id
 AND b.builder_node_id = sqlc.arg('builder_node_id')::text
JOIN target_nodes n
  ON n.id = b.builder_node_id
 AND (n.tenant_id = b.tenant_id OR n.tenant_id = app_pool_tenant());

-- name: InsertTunnelEgressBlocksBatch :execrows
-- scope: platform 实例隧道出站代理批量上报拦截记录；仅允许匹配 node_id IS NULL 的隧道实例，防止伪造节点实例或跨租户记录。
WITH batch AS (
    SELECT unnest(sqlc.arg('ids')::text[]) AS id,
           unnest(sqlc.arg('tenant_ids')::text[]) AS tenant_id,
           unnest(sqlc.arg('instance_ids')::text[]) AS instance_id,
           unnest(sqlc.arg('hosts')::text[]) AS host,
           unnest(sqlc.arg('addrs')::text[]) AS addr,
           unnest(sqlc.arg('ports')::int4[]) AS port,
           unnest(sqlc.arg('reasons')::text[]) AS reason,
           unnest(sqlc.arg('counts')::int4[]) AS count,
           unnest(sqlc.arg('first_seen_ats')::timestamptz[]) AS first_seen_at,
           unnest(sqlc.arg('last_seen_ats')::timestamptz[]) AS last_seen_at
)
INSERT INTO egress_blocks (id, tenant_id, project_id, instance_id, owner_id, host, addr, port, reason, count, first_seen_at, last_seen_at)
SELECT u.id, i.tenant_id, i.project_id, i.id, i.owner_id, u.host, u.addr, u.port, u.reason, u.count, u.first_seen_at, u.last_seen_at
FROM batch u
JOIN agent_instances i
  ON i.tenant_id = u.tenant_id
 AND i.id = u.instance_id
 AND i.node_id IS NULL;

-- name: ListEgressBlocks :many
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
-- scope: platform 定期清理过期的出站拦截记录（分批删除）。
DELETE FROM egress_blocks
WHERE ctid IN (SELECT sub.ctid FROM egress_blocks sub WHERE sub.created_at < $1 LIMIT 5000);

-- name: ListPlatformEgressInstances :many
-- scope: platform 原生出站策略同步任务列出运行中的沙箱实例。
-- 包含曾下发过原生策略的实例，以便目标切回 tunnel 后收回策略。
SELECT i.id, i.tenant_id, i.project_id, i.target_id::text AS target_id, coalesce(i.platform_entry, '')::text AS platform_entry,
       c.egress_mode, c.driver,
       coalesce(e.applied_digest, '')::text AS applied_digest,
       coalesce(e.pending_digest, '')::text AS pending_digest,
       (e.instance_id IS NOT NULL)::boolean AS has_state
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
LEFT JOIN instance_platform_egress e ON e.tenant_id = i.tenant_id AND e.instance_id = i.id
WHERE i.state = 'running'
  AND (c.egress_mode = 'platform' OR e.instance_id IS NOT NULL)
ORDER BY i.id;

-- name: GetPlatformEgressInstance :one
SELECT i.id, i.tenant_id, i.project_id, i.target_id::text AS target_id, coalesce(i.platform_entry, '')::text AS platform_entry,
       c.egress_mode
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.tenant_id = $1 AND i.id = $2 AND i.state = 'running'
  AND (c.egress_mode = 'platform' OR EXISTS (SELECT 1 FROM instance_platform_egress e WHERE e.tenant_id = i.tenant_id AND e.instance_id = i.id));

-- name: GetPlatformEgressInstanceForce :one
-- 重试路径（上一次提交或失效 UPSERT 失败）绕过状态行存在性过滤，确保切回 tunnel 并删行后的迟到写入仍能被强制收敛回最小策略。
SELECT i.id, i.tenant_id, i.project_id, i.target_id::text AS target_id, coalesce(i.platform_entry, '')::text AS platform_entry,
       c.egress_mode
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.tenant_id = $1 AND i.id = $2 AND i.state = 'running';

-- name: GetInstancePlatformEgress :one
SELECT * FROM instance_platform_egress WHERE tenant_id = $1 AND instance_id = $2;

-- name: RecordInstancePlatformEgressApplied :exec
INSERT INTO instance_platform_egress (instance_id, tenant_id, project_id, target_id, applied_policy, applied_digest, applied_at)
VALUES (sqlc.arg('instance_id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('target_id'), sqlc.arg('applied_policy'),
        sqlc.arg('applied_digest'), sqlc.arg('applied_at'))
ON CONFLICT (instance_id) DO UPDATE SET target_id = EXCLUDED.target_id, applied_policy = EXCLUDED.applied_policy,
    applied_digest = EXCLUDED.applied_digest, applied_at = EXCLUDED.applied_at, pending_digest = '', pending_since = NULL,
    attempts = 0, last_error = '', updated_at = now()
WHERE instance_platform_egress.tenant_id = EXCLUDED.tenant_id;

-- name: RecordInstancePlatformEgressFailure :exec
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

-- name: AcquireInstancePlatformEgressLease :one
-- 按实例跨副本租约：仅在无租约、租约已过期或同一持有者续期时获取成功，并递增单调围栏版本号 lease_version。
INSERT INTO instance_platform_egress (instance_id, tenant_id, project_id, target_id, lease_owner, lease_until, lease_version)
VALUES (sqlc.arg('instance_id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('target_id'),
        sqlc.arg('lease_owner'), sqlc.arg('lease_until'), 1)
ON CONFLICT (instance_id) DO UPDATE SET
    target_id = EXCLUDED.target_id,
    lease_owner = EXCLUDED.lease_owner,
    lease_until = EXCLUDED.lease_until,
    lease_version = instance_platform_egress.lease_version + 1,
    updated_at = now()
WHERE instance_platform_egress.tenant_id = EXCLUDED.tenant_id
  AND (instance_platform_egress.lease_until IS NULL
       OR instance_platform_egress.lease_until <= sqlc.arg('now')
       OR instance_platform_egress.lease_owner = EXCLUDED.lease_owner)
RETURNING lease_version;

-- name: MarkInstancePlatformEgressInFlight :one
-- 远端推送前核验租约归属与围栏版本并递增值，同时写入在途 pending_digest 并续租；若租约已失活返回 no rows。
UPDATE instance_platform_egress
SET pending_digest = sqlc.arg('pending_digest'),
    pending_since = CASE WHEN pending_digest = '' THEN sqlc.arg('now') ELSE coalesce(pending_since, sqlc.arg('now')) END,
    lease_until = sqlc.arg('lease_until'),
    lease_version = lease_version + 1,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND lease_owner = sqlc.arg('lease_owner') AND lease_version = sqlc.arg('lease_version')
  AND lease_until > sqlc.arg('now')
RETURNING lease_version;

-- name: RecordInstancePlatformEgressAppliedFenced :execrows
-- 仅在租约持有者与围栏版本均匹配时落库并清空 pending_digest；若期间有迟到写入令版本递增，返回 0 行阻止抹除未决标记。
UPDATE instance_platform_egress
SET target_id = sqlc.arg('target_id'),
    applied_policy = sqlc.arg('applied_policy'),
    applied_digest = sqlc.arg('applied_digest'),
    applied_at = sqlc.arg('applied_at'),
    pending_digest = '',
    pending_since = NULL,
    attempts = 0,
    last_error = '',
    lease_version = lease_version + 1,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND lease_owner = sqlc.arg('lease_owner') AND lease_version = sqlc.arg('lease_version');

-- name: DeleteInstancePlatformEgressFenced :execrows
DELETE FROM instance_platform_egress
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND lease_owner = sqlc.arg('lease_owner') AND lease_version = sqlc.arg('lease_version');

-- name: RecordInstancePlatformEgressFailureFenced :execrows
UPDATE instance_platform_egress
SET pending_since = CASE WHEN pending_digest = sqlc.arg('pending_digest')
                         THEN coalesce(pending_since, sqlc.arg('failed_at')) ELSE sqlc.arg('failed_at') END,
    attempts = CASE WHEN pending_digest = sqlc.arg('pending_digest') THEN attempts + 1 ELSE 1 END,
    pending_digest = sqlc.arg('pending_digest'),
    last_error = sqlc.arg('last_error'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND lease_owner = sqlc.arg('lease_owner') AND lease_version = sqlc.arg('lease_version');

-- name: VerifyInstancePlatformEgressLease :execrows
-- 在回退停机事务内加行锁并复核租约持有者、围栏版本及未过期，防止失活副本误停已被新副本收敛的实例。
UPDATE instance_platform_egress
SET updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND lease_owner = sqlc.arg('lease_owner') AND lease_version = sqlc.arg('lease_version')
  AND lease_until > sqlc.arg('now');

-- name: InvalidateInstancePlatformEgressOnLeaseLoss :exec
-- 迟到副本发现租约失活或提交不确定后以原子 UPSERT 递增 lease_version 并置非空 pending_digest：
-- 即使目标刚切回 tunnel 且新副本已删除状态行，只要实例仍存在也会重建未决行，迫使下一轮重新下发最小策略收敛。
INSERT INTO instance_platform_egress (instance_id, tenant_id, project_id, target_id, pending_digest, pending_since, last_error, lease_version)
SELECT i.id, i.tenant_id, i.project_id, sqlc.arg('target_id'), sqlc.arg('pending_digest'), sqlc.arg('now'), sqlc.arg('last_error'), 1
FROM agent_instances i
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('instance_id')
ON CONFLICT (instance_id) DO UPDATE SET
    pending_digest = EXCLUDED.pending_digest,
    pending_since = coalesce(instance_platform_egress.pending_since, EXCLUDED.pending_since),
    last_error = EXCLUDED.last_error,
    lease_version = instance_platform_egress.lease_version + 1,
    updated_at = now()
WHERE instance_platform_egress.tenant_id = EXCLUDED.tenant_id;

-- name: ReleaseInstancePlatformEgressLease :exec
UPDATE instance_platform_egress
SET lease_owner = NULL, lease_until = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND lease_owner = sqlc.arg('lease_owner');

-- name: ListEgressPackageRuntimes :many
-- 当前和待切换的 Runtime 都可能安装制品。已有实例还可能保留旧 ACP 版本。
WITH tenant_runs AS (
    SELECT unnest(ARRAY[i.runtime_version_id, i.sandbox_runtime_version_id, i.pending_runtime_version_id]) AS runtime_id,
           i.resolved_agent_versions
    FROM agent_instances i
    WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.state <> 'purged'
)
SELECT r.version, r.agent_constraints,
       coalesce(jsonb_agg(DISTINCT t.resolved_agent_versions)
           FILTER (WHERE t.resolved_agent_versions <> '{}'::jsonb), '[]'::jsonb)::jsonb AS recorded
FROM runtime_versions r
LEFT JOIN tenant_runs t ON t.runtime_id = r.id
WHERE r.status <> 'blocked' AND (r.is_default OR t.runtime_id IS NOT NULL)
GROUP BY r.id
ORDER BY r.id;

-- name: ListEgressPackageTargets :many
-- 租户级制品预设覆盖自有机器和获授权的资源池，按调度可用架构合并。
SELECT t.type AS target_type, coalesce(n.arch, '')::text AS arch, coalesce(n.cluster, '{}'::jsonb)::jsonb AS cluster
FROM execution_targets t
LEFT JOIN target_nodes n ON n.tenant_id = t.tenant_id AND n.target_id = t.id
WHERE t.tenant_id = sqlc.arg('tenant_id')
   OR (t.tenant_id = app_pool_tenant() AND EXISTS (
       SELECT 1 FROM target_pool_grants g JOIN tenants tn ON tn.id = sqlc.arg('tenant_id')
       WHERE g.target_id = t.id AND (g.tenant_id = tn.id OR g.plan_id = tn.plan_id)
   ));
