-- Skill、MCP 与 Agent 插件（M1b S1，需求文档 §9.8）。版本列表不读取包内容（content）。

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
INSERT INTO skill_versions (id, tenant_id, skill_id, version, sha256, size_bytes, source, git_commit, content, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING id, tenant_id, skill_id, version, sha256, size_bytes, source, git_commit, created_by, created_at;

-- name: ListSkillVersions :many
SELECT id, tenant_id, skill_id, version, sha256, size_bytes, source, git_commit, created_by, created_at
FROM skill_versions WHERE tenant_id = $1 AND skill_id = $2 ORDER BY version DESC;

-- name: SkillVersionNumbers :many
-- 各 Skill 当前版本的版本号。
SELECT s.id, v.version FROM skills s JOIN skill_versions v ON v.tenant_id = s.tenant_id AND v.id = s.current_version_id WHERE s.tenant_id = $1;

-- name: CreateMcpServer :one
INSERT INTO mcp_servers (id, tenant_id, scope, project_id, name, description, kind, config, secret_ids, applicable_agents, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: GetMcpServer :one
SELECT * FROM mcp_servers WHERE tenant_id = $1 AND id = $2;

-- name: GetMcpServerForUpdate :one
SELECT * FROM mcp_servers WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListMcpServers :many
SELECT * FROM mcp_servers WHERE tenant_id = $1 ORDER BY scope DESC, project_id, name;

-- name: UpdateMcpServer :one
UPDATE mcp_servers
SET description = coalesce(sqlc.narg('description'), description),
    applicable_agents = coalesce(sqlc.narg('applicable_agents')::text[], applicable_agents),
    status = coalesce(sqlc.narg('status'), status),
    config = coalesce(sqlc.narg('config'), config),
    secret_ids = coalesce(sqlc.narg('secret_ids')::text[], secret_ids),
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
-- 各插件已发布版本的版本号。
SELECT p.id, v.version FROM agent_plugins p JOIN agent_plugin_versions v ON v.tenant_id = p.tenant_id AND v.id = p.current_version_id WHERE p.tenant_id = $1;

-- name: ListCapabilityAssignments :many
-- 租户层（project_id 为空）与指定项目的下发方式。
SELECT * FROM capability_assignments WHERE tenant_id = $1 AND (project_id = '' OR project_id = sqlc.arg('project_id'));

-- name: ListCapabilityAssignmentsForProjects :many
-- 租户层与调用者所属多个项目的下发方式；服务层用一次查询计算无项目筛选的可见性。
SELECT * FROM capability_assignments
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (project_id = '' OR project_id = ANY(sqlc.arg('project_ids')::text[]));

-- name: UpsertCapabilityAssignment :exec
INSERT INTO capability_assignments (tenant_id, project_id, capability_type, capability_id, mode)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, project_id, capability_type, capability_id) DO UPDATE SET mode = EXCLUDED.mode, updated_at = now();

-- name: DeleteCapabilityAssignment :exec
DELETE FROM capability_assignments WHERE tenant_id = $1 AND project_id = $2 AND capability_type = $3 AND capability_id = $4;

-- name: DeleteCapabilityReferences :exec
-- 删除条目时一并删除其下发方式与实例开关。
WITH a AS (
    DELETE FROM capability_assignments WHERE capability_assignments.tenant_id = $1 AND capability_assignments.capability_type = $2
        AND capability_assignments.capability_id = $3
)
DELETE FROM instance_capabilities WHERE instance_capabilities.tenant_id = $1 AND instance_capabilities.capability_type = $2
    AND instance_capabilities.capability_id = $3;

-- name: ListInstanceCapabilityOverrides :many
SELECT * FROM instance_capabilities WHERE tenant_id = $1 AND instance_id = $2;

-- name: UpsertInstanceCapability :exec
INSERT INTO instance_capabilities (tenant_id, instance_id, capability_type, capability_id, enabled)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (instance_id, capability_type, capability_id) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = now();

-- name: DeleteInstanceCapability :exec
DELETE FROM instance_capabilities WHERE tenant_id = $1 AND instance_id = $2 AND capability_type = $3 AND capability_id = $4;

-- name: CountCapabilitiesUsingSecret :one
-- 引用该密钥的 MCP Server 与 Agent 插件数（被引用的密钥不能撤销）。
SELECT (SELECT count(*) FROM mcp_servers m WHERE m.tenant_id = $1 AND sqlc.arg('secret_id')::text = ANY (m.secret_ids))
     + (SELECT count(*) FROM agent_plugins p WHERE p.tenant_id = $1 AND sqlc.arg('secret_id')::text = ANY (p.secret_ids));

-- name: ListSkillPackages :many
-- 一次读取实例启用的全部 Skill 版本包（下发时按版本 ID 取，避免逐条查询）。
SELECT id, version, sha256, content FROM skill_versions
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListAgentPluginPackages :many
-- 一次读取实例启用的全部插件版本包。
SELECT id, version, sha256, manifest, content FROM agent_plugin_versions
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListRunningInstancesForSync :many
-- 需要同步 Skill / MCP / 插件的运行中实例（指定 id 时只取该实例），覆盖节点型实例与无节点的沙箱实例（target_id 非空）。
SELECT * FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND state = 'running' AND (node_id IS NOT NULL OR target_id IS NOT NULL)
  AND (sqlc.narg('id')::text IS NULL OR id = sqlc.narg('id'));

-- name: NextCapabilitySyncRevision :one
SELECT nextval('capability_sync_revisions')::bigint;

-- name: ListCapabilitySyncInstances :many
-- scope: platform 周期对账在显式平台作用域扫描运行实例（租户变更调用时传入非空 tenant_id），覆盖节点型与无节点沙箱实例。
SELECT tenant_id, id FROM agent_instances
WHERE state = 'running' AND (node_id IS NOT NULL OR target_id IS NOT NULL)
  AND (sqlc.narg('tenant_id')::text IS NULL OR tenant_id = sqlc.narg('tenant_id'))
ORDER BY tenant_id, id;

-- name: MarkInstanceModelRestartRequired :one
-- 运行中实例的模型变更需要重启（第 219、220、239 项）：只在还没有标记时写入，返回是否新标记（warn 据此只发一次警告）。
WITH marked AS (
    UPDATE agent_instances SET model_restart_required_at = now()
    WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state = 'running' AND model_restart_required_at IS NULL
    RETURNING id
)
SELECT count(*)::int AS marked FROM marked;

-- name: RecordInstanceModelPlatformRestart :exec
-- 平台为模型变更重启实例（idle_restart）时记下时间，用于重启上限（第 327 项）。
UPDATE agent_instances SET model_platform_restarted_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstanceModelRestartRequired :exec
-- 启动类操作完成或 Runtime Agent 不再报告需要重启时清空标记。
UPDATE agent_instances SET model_restart_required_at = NULL
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND model_restart_required_at IS NOT NULL;

-- name: MarkInstanceCapabilityRestartRequired :one
-- 运行中实例的能力凭据变更需要重启（D-126，例如从直连 MCP 切换为 Gateway 代理以清理旧进程环境密钥）：
-- 只在还没有标记时写入，返回是否新标记（据此只发一次实例警告）。
WITH marked AS (
    UPDATE agent_instances SET capability_restart_required_at = now()
    WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state = 'running' AND capability_restart_required_at IS NULL
    RETURNING id
)
SELECT count(*)::int AS marked FROM marked;

-- name: ClearInstanceCapabilityRestartRequired :exec
-- 启动类操作完成或能力热同步不再报告需要重启时清空能力重启标记。
UPDATE agent_instances SET capability_restart_required_at = NULL
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND capability_restart_required_at IS NOT NULL;

-- name: RecordInstanceCapabilityPlatformRestart :exec
-- 平台为清理旧能力凭据自动重启空闲实例时记下时间，用于 24 小时重启频率上限（D-126）。
UPDATE agent_instances SET capability_platform_restarted_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstanceCapabilityPlatformRestarted :exec
-- 自动能力重启在停机前因活跃回合或排空未收敛而延期时清空未执行的重启计时，避免消耗 24 小时冷却额度（D-126）。
UPDATE agent_instances SET capability_platform_restarted_at = NULL
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: AllowMcpGatewayDowngrade :exec
-- 在当前事务内显式放行把 gateway_v1 远程 MCP 配置切回直连模式（配合数据库触发器防御旧版副本静默覆盖，D-126）。
SELECT set_config('app.allow_mcp_gateway_downgrade', 'on', true);

-- name: SetInstanceDeliveredDirectMCPEnvKeys :exec
-- 实例启动配置完成后将本次进程下发的直连密钥请求头元数据键绑定到本次启动操作 ID；
-- 告警集合与同步版本按同一条件（revision > capability_sync_revision）单调前进，低版本绝不覆盖高版本已写入的告警集合（D-126）。
UPDATE agent_instances
SET delivered_direct_mcp_run_op_id = sqlc.arg('run_op_id'),
    runtime_run_op_id = COALESCE(NULLIF(sqlc.arg('run_op_id')::text, ''), runtime_run_op_id),
    delivered_direct_mcp_env_keys = sqlc.arg('delivered_direct_mcp_env_keys')::text[],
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
-- 远程 MCP Gateway 代理请求元数据记录（D-126）：不含请求/响应正文、工具参数与凭据。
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
-- 按 (occurred_at, id) 倒序游标分页读取租户内的远程 MCP Gateway 代理元数据审计记录（D-126）。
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
-- scope: platform 定期清理超出保留期的远程 MCP Gateway 代理元数据审计记录。
DELETE FROM mcp_proxy_requests WHERE occurred_at < sqlc.arg('before');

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
-- 查询归指定自动能力重启操作所有的排空持有者，供 drainBeforeStop 停机前复核排空门闸与活跃回合（D-126）。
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
-- 自动能力重启在停机前检测到活跃回合、租约失效或排空未收敛而延期时，解除 restart_op_id 绑定并标记持有者待释放（D-126）。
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
-- 在实例退出原启动轮次、收到 409 stale 或确认重启已接管后清除预写的排空持有者记录（D-126）。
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
-- 在自动能力重启完成或确认停止后清理仍绑定到该操作的排空持有者记录，避免残留阻断迁移回滚（D-126）。
DELETE FROM capability_drain_holders
WHERE tenant_id = sqlc.arg('tenant_id') AND restart_op_id = sqlc.arg('restart_op_id');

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
-- 列出实例待释放、疑似因进程异常滞留或对应重启操作已结束的条件排空持有者记录（不会干扰正在执行的其他并发条件排空或排队中的自动重启，D-126）。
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
        h.restart_op_id <> ''
        AND EXISTS (
            SELECT 1 FROM operations o
            WHERE o.tenant_id = h.tenant_id
              AND o.id = h.restart_op_id
              AND o.status IN ('pending', 'running')
        )
    )::boolean AS restart_op_active
FROM capability_drain_holders h
ORDER BY h.created_at ASC;
