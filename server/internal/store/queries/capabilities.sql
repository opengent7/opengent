-- name: CreateSkill :one
INSERT INTO skills (id, tenant_id, scope, project_id, name, description, applicable_agents, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: GetSkill :one
SELECT * FROM skills WHERE tenant_id = $1 AND id = $2;

-- name: GetSkillForUpdate :one
SELECT * FROM skills WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListSkills :many
SELECT * FROM skills WHERE tenant_id = $1 ORDER BY scope DESC, project_id, name;

-- name: UpdateSkill :one
UPDATE skills
SET description = coalesce(sqlc.narg('description'), description),
    applicable_agents = coalesce(sqlc.narg('applicable_agents')::text[], applicable_agents),
    status = coalesce(sqlc.narg('status'), status),
    current_version_id = coalesce(sqlc.narg('current_version_id'), current_version_id),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteSkill :execrows
DELETE FROM skills WHERE tenant_id = $1 AND id = $2;

-- name: NextSkillVersion :one
SELECT coalesce(max(version), 0)::integer + 1 FROM skill_versions WHERE tenant_id = $1 AND skill_id = $2;

-- name: CreateSkillVersion :one
INSERT INTO skill_versions (id, tenant_id, skill_id, version, sha256, size_bytes, source, git_commit, content, scan_status, scan_report, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING id, tenant_id, skill_id, version, sha256, size_bytes, source, git_commit, scan_status, scan_report, created_by, created_at;

-- name: ListSkillVersions :many
SELECT id, tenant_id, skill_id, version, sha256, size_bytes, source, git_commit, scan_status, scan_report, created_by, created_at
FROM skill_versions WHERE tenant_id = $1 AND skill_id = $2 ORDER BY version DESC;

-- name: SkillVersionNumbers :many
SELECT s.id, v.version, v.scan_status, v.scan_report
FROM skills s
JOIN skill_versions v ON v.tenant_id = s.tenant_id AND v.id = s.current_version_id
WHERE s.tenant_id = $1;

-- name: CreateMcpServer :one
INSERT INTO mcp_servers (id, tenant_id, scope, project_id, name, description, kind, config, secret_ids, applicable_agents, scan_status, scan_report, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- name: GetMcpServer :one
SELECT * FROM mcp_servers WHERE tenant_id = $1 AND id = $2;

-- name: GetMcpServerForUpdate :one
SELECT * FROM mcp_servers WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListMcpServers :many
SELECT * FROM mcp_servers WHERE tenant_id = $1 ORDER BY scope DESC, project_id, name;

-- name: LockMcpName :exec
-- scope: tenant 同名项目和租户条目可并发创建，按租户和名称串行化覆盖关系。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.mcp_name:' || sqlc.arg('tenant_id')::text || ':' || sqlc.arg('name')::text, 0));

-- name: GetShadowedTenantMcp :one
SELECT id FROM mcp_servers
WHERE tenant_id = $1 AND scope = 'tenant' AND project_id = '' AND name = $2 AND status = 'active';

-- name: UpdateMcpServer :one
UPDATE mcp_servers
SET description = coalesce(sqlc.narg('description'), description),
    applicable_agents = coalesce(sqlc.narg('applicable_agents')::text[], applicable_agents),
    status = coalesce(sqlc.narg('status'), status),
    config = coalesce(sqlc.narg('config'), config),
    secret_ids = coalesce(sqlc.narg('secret_ids')::text[], secret_ids),
    scan_status = coalesce(sqlc.narg('scan_status'), scan_status),
    scan_report = coalesce(sqlc.narg('scan_report'), scan_report),
    config_version = config_version + CASE WHEN sqlc.narg('config')::jsonb IS NULL THEN 0 ELSE 1 END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteMcpServer :execrows
DELETE FROM mcp_servers WHERE tenant_id = $1 AND id = $2;

-- name: CreateAgentPlugin :one
INSERT INTO agent_plugins (id, tenant_id, name, description, agent, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetAgentPlugin :one
SELECT * FROM agent_plugins WHERE tenant_id = $1 AND id = $2;

-- name: GetAgentPluginForUpdate :one
SELECT * FROM agent_plugins WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListAgentPlugins :many
SELECT * FROM agent_plugins WHERE tenant_id = $1 ORDER BY name;

-- name: UpdateAgentPlugin :one
UPDATE agent_plugins
SET description = coalesce(sqlc.narg('description'), description),
    status = coalesce(sqlc.narg('status'), status),
    secret_refs = coalesce(sqlc.narg('secret_refs'), secret_refs),
    secret_ids = coalesce(sqlc.narg('secret_ids')::text[], secret_ids),
    current_version_id = coalesce(sqlc.narg('current_version_id'), current_version_id),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteAgentPlugin :execrows
DELETE FROM agent_plugins WHERE tenant_id = $1 AND id = $2;

-- name: NextAgentPluginVersion :one
SELECT coalesce(max(version), 0)::integer + 1 FROM agent_plugin_versions WHERE tenant_id = $1 AND plugin_id = $2;

-- name: CreateAgentPluginVersion :one
INSERT INTO agent_plugin_versions (id, tenant_id, plugin_id, version, sha256, size_bytes, source, git_commit, manifest, content, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING id, tenant_id, plugin_id, version, sha256, size_bytes, source, git_commit, manifest, approved_by, approved_at, created_by, created_at;

-- name: ListAgentPluginVersions :many
SELECT id, tenant_id, plugin_id, version, sha256, size_bytes, source, git_commit, manifest, approved_by, approved_at, created_by, created_at
FROM agent_plugin_versions WHERE tenant_id = $1 AND plugin_id = $2 ORDER BY version DESC;

-- name: GetAgentPluginVersion :one
SELECT id, tenant_id, plugin_id, version, sha256, size_bytes, source, git_commit, manifest, approved_by, approved_at, created_by, created_at
FROM agent_plugin_versions WHERE tenant_id = $1 AND plugin_id = $2 AND id = $3;

-- name: ApproveAgentPluginVersion :exec
UPDATE agent_plugin_versions SET approved_by = $3, approved_at = now(), updated_at = now()
WHERE tenant_id = $1 AND id = $2;

-- name: PluginVersionNumbers :many
SELECT p.id, v.version FROM agent_plugins p JOIN agent_plugin_versions v ON v.tenant_id = p.tenant_id AND v.id = p.current_version_id WHERE p.tenant_id = $1;

-- name: ListCapabilityAssignments :many
SELECT * FROM capability_assignments WHERE tenant_id = $1 AND (project_id = '' OR project_id = sqlc.arg('project_id'));

-- name: ListCapabilityAssignmentsForProjects :many
SELECT * FROM capability_assignments
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (project_id = '' OR project_id = ANY(sqlc.arg('project_ids')::text[]));

-- name: ListCapabilityAssignmentsForCapability :many
SELECT * FROM capability_assignments
WHERE tenant_id = sqlc.arg('tenant_id')
  AND capability_type = sqlc.arg('capability_type')
  AND capability_id = sqlc.arg('capability_id')
  AND (project_id = '' OR project_id = sqlc.arg('project_id'));

-- name: LockMcpAssignments :exec
SELECT id FROM mcp_servers WHERE tenant_id = $1 AND id = ANY(sqlc.arg('ids')::text[]) ORDER BY id FOR UPDATE;

-- name: LockPluginAssignments :exec
SELECT id FROM agent_plugins WHERE tenant_id = $1 AND id = ANY(sqlc.arg('ids')::text[]) ORDER BY id FOR UPDATE;

-- name: UpsertCapabilityAssignment :exec
INSERT INTO capability_assignments (tenant_id, project_id, capability_type, capability_id, mode)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, project_id, capability_type, capability_id) DO UPDATE SET mode = EXCLUDED.mode, updated_at = now();

-- name: DeleteCapabilityAssignment :exec
DELETE FROM capability_assignments WHERE tenant_id = $1 AND project_id = $2 AND capability_type = $3 AND capability_id = $4;

-- name: DeleteCapabilityReferences :exec
WITH a AS (
    DELETE FROM capability_assignments WHERE capability_assignments.tenant_id = $1 AND capability_assignments.capability_type = $2
        AND capability_assignments.capability_id = $3
)
DELETE FROM instance_capabilities WHERE instance_capabilities.tenant_id = $1 AND instance_capabilities.capability_type = $2
    AND instance_capabilities.capability_id = $3;

-- name: ListInstanceCapabilityOverrides :many
SELECT * FROM instance_capabilities WHERE tenant_id = $1 AND instance_id = $2;

-- name: GetInstanceCapabilityOverride :one
SELECT * FROM instance_capabilities
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = sqlc.arg('instance_id')
  AND capability_type = sqlc.arg('capability_type')
  AND capability_id = sqlc.arg('capability_id');

-- name: UpsertInstanceCapability :exec
INSERT INTO instance_capabilities (tenant_id, instance_id, capability_type, capability_id, enabled)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (instance_id, capability_type, capability_id) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = now();

-- name: DeleteInstanceCapability :exec
DELETE FROM instance_capabilities WHERE tenant_id = $1 AND instance_id = $2 AND capability_type = $3 AND capability_id = $4;

-- name: CountCapabilitiesUsingSecret :one
SELECT (SELECT count(*) FROM mcp_servers m WHERE m.tenant_id = $1 AND sqlc.arg('secret_id')::text = ANY (m.secret_ids))
     + (SELECT count(*) FROM agent_plugins p WHERE p.tenant_id = $1 AND sqlc.arg('secret_id')::text = ANY (p.secret_ids));

-- name: ListSkillPackages :many
SELECT id, version, sha256, content, scan_status FROM skill_versions
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListAgentPluginPackages :many
SELECT id, version, sha256, manifest, content FROM agent_plugin_versions
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListRunningInstancesForSync :many
SELECT * FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND state = 'running' AND (node_id IS NOT NULL OR target_id IS NOT NULL)
  AND (sqlc.narg('id')::text IS NULL OR id = sqlc.narg('id'));

-- name: NextCapabilitySyncRevision :one
SELECT nextval('capability_sync_revisions')::bigint;

-- name: SetInstanceCapabilityDesired :execrows
UPDATE agent_instances
SET capability_desired_revision = sqlc.arg('revision'), capability_desired_digest = sqlc.arg('digest'),
    capability_desired_grants = sqlc.arg('grants')::text[],
    capability_revocation_pending = capability_revocation_pending OR sqlc.arg('revoke')::boolean,
    policy_remote_pending = policy_remote_pending OR sqlc.arg('revoke')::boolean
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state <> 'purged'
  AND capability_desired_revision < sqlc.arg('revision') AND capability_sync_revision < sqlc.arg('revision');

-- name: TrackLegacyMCPGrants :execrows
-- No receipt on old runtimes. Retain every possible grant until a confirmed cold configuration.
UPDATE agent_instances SET capability_desired_grants = sqlc.arg('grants')::text[]
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state <> 'purged'
  AND policy_generation = 0 AND capability_desired_revision = 0;

-- name: RevokeCapabilityGrants :execrows
-- 正在启动的实例即使还没有投递记录，也要写出新行版本。并发 REPEATABLE READ 的
-- 首次投递会重试并读到最新授权。旧端没有应用回执，按可能驻留的 MCP 集合判断。
-- legacy_keys 为 NULL 时不涉及旧端，空数组只命中没有历史授权明细的旧实例。
WITH candidates AS MATERIALIZED (
    SELECT a.id, a.tenant_id, a.state, a.policy_generation,
           CASE WHEN a.policy_generation = 0 THEN
               coalesce(a.capability_desired_grants && sqlc.narg('legacy_keys')::text[], a.capability_sync_revision > 0)
               -- 个人工具可在启动后添加。旧端即使没有平台 MCP，也可能仍允许个人工具。
               OR ('personal' = ANY(sqlc.narg('legacy_keys')::text[])
                   AND a.state IN ('running', 'provisioning', 'starting', 'waking', 'restarting', 'rebuilding')
                   AND NOT coalesce('native_sync' = ANY(a.capability_desired_grants), false))
           ELSE
               coalesce(a.capability_applied_grants && sqlc.arg('keys')::text[], false)
               OR (a.state <> 'running' AND coalesce(a.capability_desired_grants && sqlc.arg('keys')::text[], false))
               OR (a.capability_applied_grants IS NULL AND a.capability_sync_revision > 0)
           END AS withdrawn
    FROM agent_instances a
    WHERE a.tenant_id = sqlc.arg('tenant_id')
      AND a.state NOT IN ('purged', 'archived', 'stopped', 'hibernated')
      AND (a.policy_generation > 0 OR (sqlc.narg('legacy_keys')::text[] IS NOT NULL
           AND NOT (sqlc.arg('allow_native_sync')::boolean AND a.state = 'running'
                    AND coalesce('native_sync' = ANY(a.capability_desired_grants), false))))
      AND (sqlc.arg('project_id')::text = '' OR a.project_id = sqlc.arg('project_id'))
      AND (sqlc.arg('instance_id')::text = '' OR a.id = sqlc.arg('instance_id'))
      AND NOT (a.project_id = ANY(COALESCE(sqlc.arg('retained_projects')::text[], '{}'::text[])))
      AND (a.state <> 'running' OR a.capability_applied_grants IS NULL
           OR a.capability_applied_grants && sqlc.arg('keys')::text[])
      AND (sqlc.arg('optional_id')::text = '' OR (
           NOT EXISTS (
               SELECT 1 FROM instance_capabilities c
               WHERE c.tenant_id = a.tenant_id AND c.instance_id = a.id AND c.enabled
                 AND c.capability_type = sqlc.arg('optional_type') AND c.capability_id = sqlc.arg('optional_id')
           )
           AND NOT EXISTS (
               SELECT 1 FROM capability_assignments p
               WHERE p.tenant_id = a.tenant_id AND p.project_id = a.project_id AND p.mode = 'default'
                 AND p.capability_type = sqlc.arg('optional_type') AND p.capability_id = sqlc.arg('optional_id')
           )
      ))
    ORDER BY a.id FOR UPDATE
)
UPDATE agent_instances AS i
SET policy_generation = i.policy_generation + c.withdrawn::int,
    policy_remote_pending = i.policy_remote_pending OR c.withdrawn,
    capability_revocation_pending = i.capability_revocation_pending OR c.withdrawn,
    updated_at = CASE WHEN c.withdrawn THEN now() ELSE i.updated_at END
FROM candidates c
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.tenant_id = c.tenant_id AND i.id = c.id
  AND (c.withdrawn OR c.policy_generation = 0 OR c.state IN ('provisioning', 'starting', 'waking', 'restarting', 'rebuilding'));

-- name: ListCapabilitySyncInstances :many
-- scope: platform 周期对账在显式平台作用域扫描运行实例（租户变更调用时传入非空 tenant_id），覆盖节点型与无节点沙箱实例。
SELECT tenant_id, id FROM agent_instances
WHERE state = 'running' AND (node_id IS NOT NULL OR target_id IS NOT NULL)
  AND (sqlc.narg('tenant_id')::text IS NULL OR tenant_id = sqlc.narg('tenant_id'))
ORDER BY tenant_id, id;

-- name: MarkInstanceModelRestartRequired :one
WITH marked AS (
    UPDATE agent_instances SET model_restart_required_at = now()
    WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state = 'running' AND model_restart_required_at IS NULL
    RETURNING id
)
SELECT count(*)::int AS marked FROM marked;

-- name: MarkTenantRunningInstancesModelRestartRequired :many
UPDATE agent_instances
SET model_restart_required_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND state = 'running'
  AND model_restart_required_at IS NULL
  AND (
    coalesce(cardinality(sqlc.arg('project_ids')::text[]), 0) = 0
    OR project_id = ANY(sqlc.arg('project_ids')::text[])
  )
RETURNING id, tenant_id, project_id, owner_id, name;

-- name: HasModelRestartLimitWarningSince :one
SELECT EXISTS (
    SELECT 1
    FROM instance_events
    WHERE tenant_id = sqlc.arg('tenant_id')
      AND instance_id = sqlc.arg('instance_id')
      AND type = 'instance.warning'
      AND data->>'code' = 'model_restart_required'
      AND data->>'reason' = 'restart_limit'
      AND created_at >= sqlc.arg('since')
);

-- name: HasDirectFallbackSecretRotatedSince :one
SELECT EXISTS (
    SELECT 1
    FROM model_providers p
    JOIN audit_logs a
      ON a.tenant_id = p.tenant_id
     AND a.result = 'success'
     AND a.created_at > sqlc.arg('since')
     AND (
       (a.action = 'updateSecret' AND a.resource_type = 'secret' AND a.resource_id = p.secret_id AND a.params_digest->>'value_rotated' = 'true')
       OR (a.action = 'updateModelProvider' AND a.resource_type = 'model_provider' AND a.resource_id = p.id AND a.params_digest->>'direct_fallback_changed' = 'true')
     )
    LEFT JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
    WHERE p.tenant_id = sqlc.arg('tenant_id')
      AND p.credential_mode = 'substitute'
      AND (coalesce(cardinality(p.allowed_project_ids), 0) = 0 OR sqlc.arg('project_id')::text = ANY(p.allowed_project_ids))
      AND (s.id IS NULL OR coalesce(cardinality(s.allowed_project_ids), 0) = 0 OR sqlc.arg('project_id')::text = ANY(s.allowed_project_ids))
);

-- name: RecordInstanceModelPlatformRestart :exec
UPDATE agent_instances SET model_platform_restarted_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstanceModelPlatformRestarted :exec
UPDATE agent_instances SET model_platform_restarted_at = NULL
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND model_platform_restarted_at IS NOT NULL;

-- name: ClearInstanceModelRestartRequired :exec
UPDATE agent_instances SET model_restart_required_at = NULL
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND model_restart_required_at IS NOT NULL;

-- name: MarkInstanceCapabilityRestartRequired :one
WITH marked AS (
    UPDATE agent_instances SET capability_restart_required_at = now()
    WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state = 'running' AND capability_restart_required_at IS NULL
    RETURNING id
)
SELECT count(*)::int AS marked FROM marked;

-- name: ClearInstanceCapabilityRestartRequired :exec
UPDATE agent_instances SET capability_restart_required_at = NULL
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND capability_restart_required_at IS NOT NULL;

-- name: RecordInstanceCapabilityPlatformRestart :exec
UPDATE agent_instances SET capability_platform_restarted_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstanceCapabilityPlatformRestarted :exec
-- 自动能力重启因活跃回合或排空未收敛而延期时清空未执行的重启计时，避免消耗 24 小时冷却额度。
UPDATE agent_instances SET capability_platform_restarted_at = NULL
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: AllowMcpGatewayDowngrade :exec
-- 在当前事务内显式放行把 gateway_v1 远程 MCP 配置切回直连模式（配合数据库触发器防御旧版副本静默覆盖，D-126）。
SELECT set_config('app.allow_mcp_gateway_downgrade', 'on', true);

-- name: SetInstanceDeliveredDirectMCPEnvKeys :exec
-- 告警集合与同步版本按 revision > capability_sync_revision 单调前进，低版本不覆盖高版本已写入的告警集合。
UPDATE agent_instances
SET delivered_direct_mcp_run_op_id = sqlc.arg('run_op_id'),
    runtime_run_op_id = COALESCE(NULLIF(sqlc.arg('run_op_id')::text, ''), runtime_run_op_id),
    delivered_direct_mcp_env_keys = sqlc.arg('delivered_direct_mcp_env_keys')::text[],
    capability_desired_grants = CASE
        WHEN policy_generation = 0 AND sqlc.arg('revision')::bigint > capability_sync_revision
        THEN coalesce(sqlc.narg('cold_legacy_mcp_grants')::text[], capability_desired_grants)
        ELSE capability_desired_grants
    END,
    mcp_gateway_unsupported_servers = CASE
        WHEN sqlc.arg('revision')::bigint > capability_sync_revision THEN sqlc.arg('mcp_gateway_unsupported_servers')::text[]
        ELSE mcp_gateway_unsupported_servers
    END,
    capability_sync_revision = CASE
        WHEN sqlc.arg('revision')::bigint > capability_sync_revision THEN sqlc.arg('revision')::bigint
        ELSE capability_sync_revision
    END
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: AdvanceInstanceCapabilitySync :execrows
-- 按同步版本单调推进实例的 capability_sync_revision 与被跳过 Gateway MCP 集合（含空集合），拒绝乱序旧响应回写或操作重启标记（D-126）。
UPDATE agent_instances
SET mcp_gateway_unsupported_servers = sqlc.arg('mcp_gateway_unsupported_servers')::text[],
    capability_sync_revision = sqlc.arg('revision')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND capability_sync_revision < sqlc.arg('revision');

-- name: InsertMcpProxyRequest :exec
INSERT INTO mcp_proxy_requests (
    id, tenant_id, project_id, user_id, instance_id, mcp_server_id, mcp_server_name,
    transport, method, status, error_class, status_code, latency_ms, bytes_in, bytes_out, occurred_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('user_id'),
    sqlc.arg('instance_id'), sqlc.arg('mcp_server_id'), sqlc.arg('mcp_server_name'),
    sqlc.arg('transport'), sqlc.arg('method'), sqlc.arg('status'), sqlc.arg('error_class'),
    sqlc.arg('status_code'), sqlc.arg('latency_ms'), sqlc.arg('bytes_in'), sqlc.arg('bytes_out'),
    sqlc.arg('occurred_at')
);

-- name: ListMcpProxyRequests :many
SELECT id, tenant_id, project_id, user_id, instance_id, mcp_server_id, mcp_server_name,
       transport, method, status, error_class, status_code, latency_ms, bytes_in, bytes_out, occurred_at
FROM mcp_proxy_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('mcp_server_id')::text IS NULL OR mcp_server_id = sqlc.narg('mcp_server_id'))
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
       OR (occurred_at, id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY occurred_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: PruneMcpProxyRequests :execrows
-- scope: platform 定期清理超出保留期的远程 MCP Gateway 代理元数据审计记录（分批删除）。
DELETE FROM mcp_proxy_requests
WHERE ctid IN (SELECT sub.ctid FROM mcp_proxy_requests sub WHERE sub.occurred_at < sqlc.arg('before') LIMIT 5000);

-- name: InsertCapabilityDrainHolder :exec
-- 在向 Runtime 发出条件排空前预写持有者记录，确保进程崩溃、503 或补偿队列短暂不可用时仍可复用原 holder 释放（D-126）。
INSERT INTO capability_drain_holders (holder, tenant_id, instance_id, run_op_id)
VALUES (sqlc.arg('holder'), sqlc.arg('tenant_id'), sqlc.arg('instance_id'), sqlc.arg('run_op_id'));

-- name: HasUnclaimedCapabilityDrainHolder :one
-- 在实例行锁内校验预写排空持有者是否仍归当前同步任务独占（未被释放任务抢占或删除，D-126）。
SELECT EXISTS(
    SELECT 1 FROM capability_drain_holders
    WHERE tenant_id = sqlc.arg('tenant_id')
      AND holder = sqlc.arg('holder')
      AND release_requested_at IS NULL
      AND restart_op_id = ''
);

-- name: GetCapabilityDrainHolderForUpdate :one
-- 锁定单条排空持有者记录供释放任务与重启事务在实例行锁下严格互斥决策（D-126）。
SELECT holder, tenant_id, instance_id, run_op_id, restart_op_id, release_token, unacked_stop_attempt, release_requested_at, created_at
FROM capability_drain_holders
WHERE tenant_id = sqlc.arg('tenant_id') AND holder = sqlc.arg('holder')
FOR UPDATE;

-- name: GetCapabilityDrainHolderByRestartOp :one
SELECT holder, tenant_id, instance_id, run_op_id, restart_op_id, release_token, unacked_stop_attempt, release_requested_at, created_at
FROM capability_drain_holders
WHERE tenant_id = sqlc.arg('tenant_id')
  AND restart_op_id = sqlc.arg('restart_op_id')
  AND release_requested_at IS NULL
LIMIT 1;

-- name: SetCapabilityDrainHolderUnackedStopAttempt :exec
-- 仅当尚无更早的未决 Stop 尝试（unacked_stop_attempt = 0）时记录本次派发序号；
-- 若更早一次尝试仍处于结果不确定状态，绝不覆写为新序号，防止后续重试被拒绝时抹去更早未决尝试的不确定性（D-126）。
UPDATE capability_drain_holders
SET unacked_stop_attempt = sqlc.arg('unacked_stop_attempt')
WHERE tenant_id = sqlc.arg('tenant_id')
  AND restart_op_id = sqlc.arg('restart_op_id')
  AND release_requested_at IS NULL
  AND unacked_stop_attempt = 0;

-- name: ClearCapabilityDrainHolderUnackedStopAttempt :exec
-- 仅当未决记录恰好对应本次明确证明未受理的尝试序号（unacked_stop_attempt = attempt）时清零，
-- 绝不因后续尝试被拒而抹去更早未决尝试的不确定性（D-126）。
UPDATE capability_drain_holders
SET unacked_stop_attempt = 0
WHERE tenant_id = sqlc.arg('tenant_id')
  AND restart_op_id = sqlc.arg('restart_op_id')
  AND unacked_stop_attempt = sqlc.arg('attempt')::integer;

-- name: ClaimCapabilityDrainHolderForRestart :execrows
-- 在实例行锁事务内原子将排空持有者所有权移交给自动能力重启操作，与 ClaimCapabilityDrainHolderForRelease 互斥（D-126）。
UPDATE capability_drain_holders
SET restart_op_id = sqlc.arg('restart_op_id')::text
WHERE tenant_id = sqlc.arg('tenant_id')
  AND holder = sqlc.arg('holder')
  AND release_requested_at IS NULL
  AND restart_op_id = '';

-- name: ClaimCapabilityDrainHolderForRelease :execrows
-- 在实例行锁事务内原子声明释放持有者所有权（标记 release_requested_at、清除非活跃重启绑定并写入唯一 release_token），
-- 既阻止迟到同步提交 OpRestart，也防止早先迟到的 204 误删新一轮补偿记录（D-126）。
UPDATE capability_drain_holders
SET release_requested_at = COALESCE(release_requested_at, now()),
    restart_op_id = '',
    release_token = sqlc.arg('release_token')
WHERE tenant_id = sqlc.arg('tenant_id')
  AND holder = sqlc.arg('holder');

-- name: DeferCapabilityRestartDrainHolder :exec
UPDATE capability_drain_holders
SET restart_op_id = '',
    release_token = '',
    unacked_stop_attempt = 0,
    release_requested_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND holder = sqlc.arg('holder');

-- name: MarkCapabilityDrainHolderReleasing :execrows
-- 标记未被重启操作认领的条件排空持有者待释放并写入本次释放唯一 release_token（若记录已被清扫提前删除则重新写入待释放记录，
-- 防止先清扫后迟到 DrainFor 遗留排空门闸；提交结果未知时附带待核对的 restart_op_id），供补偿任务与后续同步持久重试（D-126）。
INSERT INTO capability_drain_holders (holder, tenant_id, instance_id, run_op_id, restart_op_id, release_token, release_requested_at)
VALUES (
    sqlc.arg('holder'),
    sqlc.arg('tenant_id'),
    sqlc.arg('instance_id'),
    sqlc.arg('run_op_id'),
    sqlc.arg('restart_op_id'),
    sqlc.arg('release_token'),
    now()
)
ON CONFLICT (holder) DO UPDATE
SET release_requested_at = COALESCE(capability_drain_holders.release_requested_at, now()),
    restart_op_id = CASE
        WHEN EXCLUDED.restart_op_id <> '' THEN EXCLUDED.restart_op_id
        ELSE capability_drain_holders.restart_op_id
    END,
    release_token = EXCLUDED.release_token
WHERE capability_drain_holders.tenant_id = EXCLUDED.tenant_id
  AND capability_drain_holders.restart_op_id = '';

-- name: DeleteCapabilityDrainHolder :exec
DELETE FROM capability_drain_holders
WHERE tenant_id = sqlc.arg('tenant_id') AND holder = sqlc.arg('holder');

-- name: DeleteCapabilityDrainHolderIfToken :exec
-- 仅当持有者当前的 release_token 与本次释放前声明的唯一令牌一致时才删除记录，
-- 防止早先清扫迟到的 204 响应误删后续迟到 DrainFor 写入的新一轮补偿记录（D-126）。
DELETE FROM capability_drain_holders
WHERE tenant_id = sqlc.arg('tenant_id')
  AND holder = sqlc.arg('holder')
  AND release_token = sqlc.arg('release_token');

-- name: DeleteCapabilityDrainHoldersByRestartOp :exec
DELETE FROM capability_drain_holders
WHERE tenant_id = sqlc.arg('tenant_id') AND restart_op_id = sqlc.arg('restart_op_id');

-- name: DeleteCapabilityDrainHoldersByInstance :exec
DELETE FROM capability_drain_holders
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id');

-- name: DeferCapabilityRestartDrainHoldersByRestartOp :many
-- 当自动能力重启在确认停止前失败且不存在未决 Stop（unacked_stop_attempt = 0）时，解除 holder 绑定并标记待释放；
-- 若仍存在结果未决的 Stop（unacked_stop_attempt > 0），保持原记录绑定绝不提前重开排空门闸（D-126）。
UPDATE capability_drain_holders
SET restart_op_id = '',
    release_token = '',
    release_requested_at = COALESCE(release_requested_at, now())
WHERE tenant_id = sqlc.arg('tenant_id')
  AND restart_op_id = sqlc.arg('restart_op_id')
  AND unacked_stop_attempt = 0
RETURNING holder, run_op_id;

-- name: ListPendingCapabilityDrainHolders :many
SELECT h.holder, h.tenant_id, h.instance_id, h.run_op_id, h.restart_op_id, h.release_token, h.unacked_stop_attempt, h.release_requested_at, h.created_at
FROM capability_drain_holders h
WHERE h.tenant_id = sqlc.arg('tenant_id')
  AND h.instance_id = sqlc.arg('instance_id')
  AND (
      h.release_requested_at IS NOT NULL
      OR (h.restart_op_id = '' AND h.created_at < sqlc.arg('stale_before')::timestamptz)
      OR (
          h.restart_op_id <> ''
          AND NOT EXISTS (
              SELECT 1 FROM operations o
              WHERE o.tenant_id = h.tenant_id
                AND o.id = h.restart_op_id
                AND o.status IN ('pending', 'running')
          )
      )
  )
ORDER BY h.created_at ASC;

-- name: ListPendingCapabilityDrainHoldersScope :many
-- scope: platform 周期与租户级能力对账时扫出待释放、滞留或对应重启操作已结束的条件排空持有者（含已停止或已重启实例的孤立记录，D-126）。
SELECT h.holder, h.tenant_id, h.instance_id, h.run_op_id, h.restart_op_id, h.release_token, h.unacked_stop_attempt, h.release_requested_at, h.created_at
FROM capability_drain_holders h
WHERE (sqlc.narg('tenant_id')::text IS NULL OR h.tenant_id = sqlc.narg('tenant_id')::text)
  AND (
      h.release_requested_at IS NOT NULL
      OR (h.restart_op_id = '' AND h.created_at < sqlc.arg('stale_before')::timestamptz)
      OR (
          h.restart_op_id <> ''
          AND NOT EXISTS (
              SELECT 1 FROM operations o
              WHERE o.tenant_id = h.tenant_id
                AND o.id = h.restart_op_id
                AND o.status IN ('pending', 'running')
          )
      )
  )
ORDER BY h.created_at ASC;

-- name: ListAllCapabilityDrainHoldersScope :many
-- scope: platform DrainV2Only 回滚排空副本持续扫描未清理的条件排空持有者（含尚未到期的预写记录，用于到期时及时补调度释放，D-126）。
SELECT
    h.holder,
    h.tenant_id,
    h.instance_id,
    h.run_op_id,
    h.restart_op_id,
    h.release_token,
    h.unacked_stop_attempt,
    h.release_requested_at,
    h.created_at,
    (
        h.restart_op_id IS DISTINCT FROM ''
        AND EXISTS (
            SELECT 1 FROM operations o
            WHERE o.tenant_id = h.tenant_id
              AND o.id = h.restart_op_id
              AND o.status IN ('pending', 'running')
        )
    )::boolean AS restart_op_active
FROM capability_drain_holders h
ORDER BY h.created_at ASC;

-- name: EnsureCapabilityProbeBucket :exec
INSERT INTO capability_probe_buckets (tenant_id, bucket, window_start, used_count, updated_at)
VALUES ($1, $2, $3, 0, $3)
ON CONFLICT (tenant_id, bucket) DO NOTHING;

-- name: GetCapabilityProbeBucketForUpdate :one
SELECT tenant_id, bucket, window_start, used_count
FROM capability_probe_buckets
WHERE tenant_id = $1 AND bucket = $2
FOR UPDATE;

-- name: UpsertCapabilityProbeBucket :exec
INSERT INTO capability_probe_buckets (tenant_id, bucket, window_start, used_count, updated_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, bucket) DO UPDATE
SET window_start = EXCLUDED.window_start,
    used_count = EXCLUDED.used_count,
    updated_at = EXCLUDED.updated_at
WHERE capability_probe_buckets.tenant_id = $1 AND capability_probe_buckets.bucket = $2;
