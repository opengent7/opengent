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

-- name: ListTunnelEgressInstances :many
-- scope: platform 出站策略同步任务列出经实例主动隧道出站的实例。
SELECT id, tenant_id, project_id FROM agent_instances
WHERE node_id IS NULL AND tunnel_cert_serial <> '' AND state = ANY(sqlc.arg('states')::text[])
ORDER BY id;

-- name: ListEgressNodes :many
-- scope: platform 出站策略同步任务列出在线节点。
SELECT id, tenant_id, egress_policy_hash FROM target_nodes WHERE last_heartbeat_at > sqlc.arg('cutoff');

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

-- name: GetNodeInstanceForBlock :one
-- 拦截记录对应的实例必须在上报的节点上（节点不能伪造其他节点或租户的记录）。
SELECT id, tenant_id, project_id, owner_id FROM agent_instances
WHERE tenant_id = $1 AND id = $2 AND node_id = $3;

-- name: GetNodeImageBuildForBlock :one
SELECT id, tenant_id, coalesce(project_id, '') AS project_id, coalesce(created_by, '') AS owner_id
FROM custom_image_builds
WHERE tenant_id = $1 AND id = $2 AND builder_node_id = $3;

-- name: GetTunnelInstanceForBlock :one
SELECT id, tenant_id, project_id, owner_id FROM agent_instances
WHERE tenant_id = $1 AND id = $2 AND node_id IS NULL;

-- name: InsertEgressBlock :exec
INSERT INTO egress_blocks (id, tenant_id, project_id, instance_id, owner_id, host, addr, port, reason, count, first_seen_at, last_seen_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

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
       c.egress_mode
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.state = 'running'
  AND (c.egress_mode = 'platform' OR EXISTS (SELECT 1 FROM instance_platform_egress e WHERE e.instance_id = i.id))
ORDER BY i.id;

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
