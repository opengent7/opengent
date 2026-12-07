-- name: CreateTarget :one
INSERT INTO execution_targets (id, tenant_id, name, type, min_sandbox_level, labels, created_by, access_mode)
VALUES ($1, $2, $3, $4, $5, $6, $7, coalesce(nullif(sqlc.arg('access_mode')::text, ''), 'agent'))
RETURNING *;

-- name: GetTarget :one
SELECT * FROM execution_targets WHERE tenant_id = $1 AND id = $2;

-- name: LockTarget :one
-- 删除目标时锁定目标行，和 target_nodes 的外键检查串行化，避免并发注册后被级联删除。
SELECT * FROM execution_targets WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListTargets :many
SELECT * FROM execution_targets WHERE tenant_id = $1 ORDER BY created_at, id;

-- name: ListVisibleTargets :many
-- 唯一的机器可见范围查询：项目可用机器、成员列表/详情和调度器都复用本查询。
-- 可见 = 租户共享，或分配给指定项目，或分配给调用者所属项目；再加上分配给该租户（或其套餐）的平台资源池机器（M6 R）。
SELECT t.* FROM execution_targets t
WHERE (sqlc.narg('target_id')::text IS NULL OR t.id = sqlc.narg('target_id'))
  AND ((t.tenant_id = app_pool_tenant() AND sqlc.arg('tenant_id')::text <> app_pool_tenant() AND EXISTS (
           SELECT 1 FROM target_pool_grants g
           JOIN tenants tn ON tn.id = sqlc.arg('tenant_id')
           WHERE g.target_id = t.id AND (g.tenant_id = tn.id OR g.plan_id = tn.plan_id)))
       OR (t.tenant_id = sqlc.arg('tenant_id') AND (t.visibility = 'tenant'
       OR EXISTS (
           SELECT 1
           FROM target_project_assignments a
           WHERE a.tenant_id = t.tenant_id
             AND a.target_id = t.id
             AND (a.project_id = ANY(sqlc.arg('project_ids')::text[])
                  OR (sqlc.narg('user_id')::text IS NOT NULL AND EXISTS (
                      SELECT 1 FROM project_members pm
                      WHERE pm.tenant_id = a.tenant_id
                        AND pm.project_id = a.project_id
                        AND pm.user_id = sqlc.narg('user_id')
                  )))
       ))))
ORDER BY t.created_at, t.id;

-- name: UpdateTarget :one
UPDATE execution_targets
SET name = coalesce(sqlc.narg('name'), name),
    min_sandbox_level = coalesce(sqlc.narg('min_sandbox_level'), min_sandbox_level),
    labels = coalesce(sqlc.narg('labels'), labels),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetTargetBuildRole :one
-- 构建机角色（自定义镜像 CI3，只由超级管理员设置）：role = builder 的目标不运行实例；build_enabled 让租户机器兼作构建机。
UPDATE execution_targets
SET role = coalesce(sqlc.narg('role'), role), build_enabled = coalesce(sqlc.narg('build_enabled'), build_enabled), updated_at = now()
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

-- name: IsNodeDraining :one
-- 启动、唤醒、重试已放置实例前读取。FOR SHARE 与排空事务的 UPDATE 串行化，
-- 避免排空提交前读到旧值、而排空又已跳过这个仍在休眠的实例。实例可能放在平台资源池的节点上（M6 R）。
SELECT draining FROM target_nodes WHERE (tenant_id = $1 OR tenant_id = app_pool_tenant()) AND id = $2 FOR SHARE;

-- name: SetNodeScheduling :one
UPDATE target_nodes SET cordoned = $4, draining = $5, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2 AND id = $3
RETURNING *;

-- name: DeleteTargetNode :execrows
-- scope: platform 移除资源池节点时需跨租户检查是否仍有使用者租户的实例。
DELETE FROM target_nodes n
WHERE n.tenant_id = $1 AND n.target_id = $2 AND n.id = $3
  AND NOT EXISTS (
      SELECT 1 FROM agent_instances i
      -- 资源池节点上的实例属于使用者租户，按全局唯一的节点 ID 判断（调用方在平台作用域执行资源池的节点操作）。
      WHERE i.node_id = n.id AND i.state <> 'purged'
  );

-- name: CreateRegistrationToken :one
INSERT INTO registration_tokens (id, tenant_id, target_id, token_hash, expires_at, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetRegistrationTokenByHash :one
-- scope: credential 以注册令牌的摘要定位。
-- 平台作用域内调用（注册时节点尚无身份）；FOR UPDATE 防止同一令牌被并发使用两次。
SELECT * FROM registration_tokens WHERE token_hash = $1 FOR UPDATE;

-- name: MarkRegistrationTokenUsed :exec
-- scope: credential 兑换注册令牌后标为已使用。
UPDATE registration_tokens SET used_at = $2, node_id = $3 WHERE id = $1;

-- name: CreateTargetNode :exec
INSERT INTO target_nodes (id, tenant_id, target_id, hostname, agent_version, arch) VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetNodeByID :one
-- scope: identity 节点隧道按节点证书中的节点 ID 定位。
-- 平台作用域内调用（隧道连接只知道节点 ID）。
SELECT * FROM target_nodes WHERE id = $1;

-- name: UpdateNodeOnConnect :execrows
-- scope: identity 节点隧道按节点证书中的节点 ID 定位。
UPDATE target_nodes
SET hostname = $2, agent_version = $3, os = $4, arch = $5, kernel = $6, form_factor = $7, kvm = $8,
    sandbox_runtimes = $9, cgroup_version = $10, capacity = $11, connected_at = $12, last_heartbeat_at = $12,
    cluster = sqlc.arg('cluster'), external = sqlc.arg('external'),
    durable_stop_ack = sqlc.arg('durable_stop_ack'),
    durable_stop_ack_connected_at = $12,
    egress_policy_hash = '', node_settings_hash = '', firewall_healthy = false, firewall_status = 'unknown', firewall_sequence = 0,
    updated_at = now()
WHERE id = $1;

-- name: UpdateNodeInfo :execrows
-- scope: identity 节点隧道按节点证书中的节点 ID 定位。
-- 节点在连接期间重新上报的能力（与 UpdateNodeOnConnect 相同的列，不改连接时间与防火墙状态）。
-- 仅当携带的 session_connected_at 匹配当前在线连接的 connected_at 时才更新 durable_stop_ack，
-- 防止旧连接迟到的 NodeInfo 覆写新连接（例如 N-1 旧节点重连）已清除的能力位（D-126）。
UPDATE target_nodes
SET hostname = $2, agent_version = $3, os = $4, arch = $5, kernel = $6, form_factor = $7, kvm = $8,
    sandbox_runtimes = $9, cgroup_version = $10, capacity = $11, cluster = sqlc.arg('cluster'),
    external = sqlc.arg('external'),
    durable_stop_ack = CASE
        WHEN sqlc.narg('session_connected_at')::timestamptz IS NOT NULL AND connected_at = sqlc.narg('session_connected_at')::timestamptz
            THEN sqlc.arg('durable_stop_ack')
        ELSE durable_stop_ack
    END,
    durable_stop_ack_connected_at = CASE
        WHEN sqlc.narg('session_connected_at')::timestamptz IS NOT NULL AND connected_at = sqlc.narg('session_connected_at')::timestamptz
            THEN connected_at
        ELSE durable_stop_ack_connected_at
    END,
    updated_at = now()
WHERE id = $1
  AND (sqlc.narg('session_connected_at')::timestamptz IS NULL OR connected_at = sqlc.narg('session_connected_at')::timestamptz);

-- name: UpdateNodeHeartbeat :execrows
-- scope: identity 节点隧道按节点证书中的节点 ID 定位。
UPDATE target_nodes SET used = $2, running_instances = $3, last_heartbeat_at = $4 WHERE id = $1;

-- name: MarkNodeDisconnected :exec
-- scope: identity 节点隧道按节点证书中的节点 ID 定位。
-- 只清除本会话写入的连接时间：同一节点的新会话（本副本或其他副本）已重新记录连接时保持在线。
UPDATE target_nodes SET connected_at = NULL, updated_at = now() WHERE id = $1 AND connected_at = sqlc.arg('connected_at');

-- name: UpsertTargetK8sCredential :one
INSERT INTO target_k8s_credentials (target_id, tenant_id, kind, api_server, token_last4, insecure, credential_enc, check_result, checked_at, created_by, healthy)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (target_id) DO UPDATE
SET kind = excluded.kind, api_server = excluded.api_server, token_last4 = excluded.token_last4, insecure = excluded.insecure,
    credential_enc = excluded.credential_enc, check_result = excluded.check_result, checked_at = excluded.checked_at,
    healthy = excluded.healthy, updated_at = now()
RETURNING *;

-- name: GetTargetK8sCredential :one
SELECT * FROM target_k8s_credentials WHERE tenant_id = $1 AND target_id = $2;

-- name: SetTargetK8sCredentialCheck :one
UPDATE target_k8s_credentials SET check_result = $3, checked_at = $4, healthy = $5, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: GetTargetK8sCredentialForUpdate :one
-- 更换凭据时锁定当前凭据，先校验新凭据再决定是否替换。
SELECT * FROM target_k8s_credentials WHERE tenant_id = $1 AND target_id = $2 FOR UPDATE;

-- name: RecordTargetK8sCredentialCheck :one
-- 定期校验的结果写入（平台作用域）。返回写入前的 healthy 与校验结果：与新结果不同说明由这一次翻转（健康状态或告警），由它负责
-- 通知；行锁让多个控制面副本串行，后到的看到已翻转的值。凭据在校验期间被更换时不写入（没有返回行）。
UPDATE target_k8s_credentials c
SET check_result = sqlc.arg('check_result'), checked_at = sqlc.arg('checked_at'), healthy = sqlc.arg('healthy'), updated_at = now()
FROM (SELECT o.target_id, o.healthy, o.check_result FROM target_k8s_credentials o
      WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.target_id = sqlc.arg('target_id') FOR UPDATE) old
WHERE c.tenant_id = sqlc.arg('tenant_id') AND c.target_id = old.target_id AND c.credential_enc = sqlc.arg('credential_enc')
RETURNING old.healthy AS was_healthy, old.check_result AS was_check_result;

-- name: ListK8sAPITargets :many
-- scope: platform 控制面定期校验模式 B 集群凭据并运行调和。
-- 模式 B 的集群（平台作用域）：控制面定期重新校验凭据，为凭据健康的集群运行调和与组件部署。
SELECT t.id, t.tenant_id, t.name, c.credential_enc, c.check_result, c.checked_at, c.healthy
FROM execution_targets t
JOIN target_k8s_credentials c ON c.tenant_id = t.tenant_id AND c.target_id = t.id
WHERE t.access_mode = 'api'
ORDER BY t.id;

-- name: InsertTargetSandboxConfig :one
INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, region, data_processor, max_concurrency, created_by,
                                    sandbox_url, egress_policy, platform_entry, options)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- name: GetTargetSandboxConfig :one
SELECT * FROM target_sandbox_configs WHERE tenant_id = $1 AND target_id = $2;

-- name: GetTargetSandboxConfigForUpdate :one
-- 更换 API Key 时锁定当前配置，先校验新 Key 再决定是否替换。
SELECT * FROM target_sandbox_configs WHERE tenant_id = $1 AND target_id = $2 FOR UPDATE;

-- name: SetTargetSandboxCredential :one
UPDATE target_sandbox_configs
SET credential_enc = $3, key_last4 = $4, check_result = $5, checked_at = $6, healthy = $7, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: SetTargetSandboxPlatformEntry :one
-- 修改沙箱目标的平台入口（D-080）：只影响之后新建的沙箱。
UPDATE target_sandbox_configs SET platform_entry = $3, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: SetTargetSandboxPlatformEntryMigration :one
-- 修改平台入口后已有实例的处理（确认事项 54）：keep_until_rebuild / rebuild_on_next_wake。
UPDATE target_sandbox_configs SET platform_entry_migration = $3, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: SetTargetSandboxEgressMode :one
-- 修改沙箱目标的出站方式（M7-6）：运行中实例的原生策略由同步任务在 60 秒内下发或收回。
UPDATE target_sandbox_configs SET egress_mode = $3, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: CountTargetPlatformEgressPending :one
-- 目标上原生出站策略未能下发的实例数（M7-6，机器详情展示）。
SELECT count(*) FROM instance_platform_egress WHERE tenant_id = $1 AND target_id = $2 AND pending_digest <> '';

-- name: CountTargetInstancesOnOtherEntry :one
-- 目标上仍使用另一个平台入口创建的沙箱的实例数（修改入口后，重建之前沿用原入口；已归档与清除的实例没有沙箱）。
SELECT count(*) FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = sqlc.arg('target_id') AND platform_entry IS NOT NULL
  AND platform_entry <> sqlc.arg('platform_entry')::text AND state NOT IN ('archived', 'purged');

-- name: SetTargetSandboxCheck :one
UPDATE target_sandbox_configs SET check_result = $3, checked_at = $4, healthy = $5, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: UpdateTargetSandboxConfig :one
-- 修改沙箱目标配置（驱动、托管方式、API 地址、流量地址、出站网络限制、地域、数据处理方、并发限额、选项、设置与出站方式）。
UPDATE target_sandbox_configs
SET driver = $3, hosting = $4, endpoint = $5, sandbox_url = $6, egress_policy = $7,
    region = $8, data_processor = $9, max_concurrency = $10, options = $11,
    settings = $12, egress_mode = $13, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: CountTargetLiveInstances :one
-- 目标上尚未清除的实例数（修改沙箱驱动、托管方式或寻址选项前检查）。
SELECT count(*) FROM agent_instances
WHERE tenant_id = $1 AND target_id = $2 AND state <> 'purged';

-- name: DeleteTargetSandboxTemplates :exec
-- 沙箱目标切换驱动或平台地址后清理旧的模板记录。
DELETE FROM sandbox_templates WHERE tenant_id = $1 AND target_id = $2;

-- name: CountTargetInstances :one
-- 沙箱目标上占用计算资源的实例数（并发限额，M2 U5）。
SELECT count(*) FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = sqlc.arg('target_id') AND state = ANY(sqlc.arg('states')::text[]);

-- name: TenantAllowsSaaSSandbox :one
-- 租户的套餐是否开放 SaaS 托管的沙箱平台（§8.8.4）。
SELECT p.allow_saas_sandbox FROM tenants t JOIN plans p ON p.id = t.plan_id WHERE t.id = $1;

-- name: ListSchedulableSandboxTargets :many
-- 调度候选中的沙箱目标：并发限额与当前已取得容量的实例数（排除自身及仍在启动前 schedule 阶段等待容量的操作，避免并发等待互相占位），
-- 凭据健康的才可调度（M2 U5）；驱动、托管方式、选项与最近一次校验结果用于计算单实例资源上限（M7-1）；设置用于自定义镜像与资源配比过滤（D-083）。
SELECT c.target_id, c.max_concurrency, c.healthy, c.driver, c.hosting, c.options, c.settings, c.check_result,
       (SELECT count(*) FROM agent_instances i
        WHERE i.tenant_id = c.tenant_id AND i.target_id = c.target_id
          AND i.id <> sqlc.arg('exclude_instance_id')
          AND i.state = ANY(sqlc.arg('running_states')::text[])
          AND NOT EXISTS (
              SELECT 1 FROM operations o
              WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id
                AND o.status IN ('pending', 'running')
                AND (
                    (o.type IN ('create', 'retry', 'start', 'wake') AND o.phase IN ('', 'schedule'))
                    OR (o.type IN ('restore', 'rebuild') AND o.phase = 'schedule')
                )
          ))::bigint AS running
FROM target_sandbox_configs c
WHERE c.tenant_id = sqlc.arg('tenant_id') AND c.target_id = ANY(sqlc.arg('target_ids')::text[])
ORDER BY c.target_id;

-- name: GetTargetType :one
-- 实例所在目标的类型；目标可能属于平台资源池（M6 R）。
SELECT type FROM execution_targets WHERE (tenant_id = $1 OR tenant_id = app_pool_tenant()) AND id = $2;

-- name: UpsertSandboxTemplate :exec
-- 记录目标上模板的构建状态（M2 U7）。
INSERT INTO sandbox_templates (target_id, tenant_id, name, image, cpu_count, memory_mb, status, error)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (target_id, name) DO UPDATE
SET image = EXCLUDED.image, cpu_count = EXCLUDED.cpu_count, memory_mb = EXCLUDED.memory_mb, status = EXCLUDED.status,
    error = EXCLUDED.error, updated_at = now()
WHERE sandbox_templates.tenant_id = EXCLUDED.tenant_id;

-- name: ListSandboxTemplates :many
SELECT * FROM sandbox_templates WHERE tenant_id = $1 AND target_id = $2 ORDER BY updated_at DESC LIMIT 50;

-- name: ListRenewableSandboxInstances :many
-- scope: platform 沙箱租约续期任务跨租户扫描运行中的沙箱实例。
-- 需要续期的实例（M2 U7）：运行中、位于指定驱动的沙箱目标上。跨租户，只在平台作用域中调用。
SELECT i.id, i.tenant_id, i.target_id::text AS target_id
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.state = ANY(sqlc.arg('states')::text[]) AND c.driver = ANY(sqlc.arg('drivers')::text[])
ORDER BY i.id;

-- name: GetInstanceNode :one
-- 实例所在的节点（节点可能属于平台资源池，M6 R）。
SELECT n.* FROM target_nodes n
JOIN agent_instances i ON (n.tenant_id = i.tenant_id OR n.tenant_id = app_pool_tenant()) AND i.node_id = n.id AND i.target_id = n.target_id
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('instance_id');

-- name: ListGrantedPoolTargets :many
-- 分配给租户（直接或经套餐）的平台资源池目标，租户管理员在机器列表中只读查看（M6 R）。
SELECT t.* FROM execution_targets t
WHERE t.tenant_id = app_pool_tenant() AND sqlc.arg('tenant_id')::text <> app_pool_tenant()
  AND EXISTS (SELECT 1 FROM target_pool_grants g JOIN tenants tn ON tn.id = sqlc.arg('tenant_id')
              WHERE g.target_id = t.id AND (g.tenant_id = tn.id OR g.plan_id = tn.plan_id))
ORDER BY t.created_at, t.id;

-- name: CreatePoolGrant :one
INSERT INTO target_pool_grants (id, target_id, tenant_id, plan_id, created_by)
VALUES ($1, $2, sqlc.narg('tenant_id'), sqlc.narg('plan_id'), $3)
RETURNING *;

-- name: ListPoolGrants :many
-- scope: platform 超级管理员管理平台资源池目标的租户与套餐分配。
-- 平台作用域：资源池分配，可按目标筛选。
SELECT g.*, t.name AS target_name, coalesce(tn.name, '')::text AS tenant_name, coalesce(p.name, '')::text AS plan_name
FROM target_pool_grants g
JOIN execution_targets t ON t.id = g.target_id
LEFT JOIN tenants tn ON tn.id = g.tenant_id
LEFT JOIN plans p ON p.id = g.plan_id
WHERE (sqlc.narg('target_id')::text IS NULL OR g.target_id = sqlc.narg('target_id'))
ORDER BY g.created_at, g.id;

-- name: DeletePoolGrant :one
-- scope: platform 超级管理员管理资源池授权。
DELETE FROM target_pool_grants WHERE id = $1 RETURNING *;

-- name: InstanceOnPool :one
-- 实例是否放置在平台资源池的机器上（M6 R）：资源池实例的模型凭据只允许代换。
SELECT EXISTS (
    SELECT 1 FROM agent_instances i JOIN execution_targets t ON t.id = i.target_id
    WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('instance_id') AND t.tenant_id = app_pool_tenant()
)::boolean;

-- name: InstancePoolGrantRevoked :one
-- 已放置在平台资源池机器上的实例，当前租户（直接或经套餐）是否已失去该机器的分配（M6 R：撤销分配后休眠的实例不能再唤醒到原机器）。
SELECT EXISTS (
    SELECT 1 FROM agent_instances i
    JOIN execution_targets t ON t.id = i.target_id
    WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('instance_id')
      AND t.tenant_id = app_pool_tenant()
      AND sqlc.arg('tenant_id')::text <> app_pool_tenant()
      AND NOT EXISTS (
          SELECT 1 FROM target_pool_grants g
          JOIN tenants tn ON tn.id = sqlc.arg('tenant_id')
          WHERE g.target_id = t.id AND (g.tenant_id = tn.id OR g.plan_id = tn.plan_id)
      )
)::boolean;

-- name: CountLiveInstancesOnTarget :one
-- scope: platform 资源池机器上是各使用者租户的实例。
-- 平台作用域（资源池租户的机器上是各使用者租户的实例）：目标上尚未清除的实例数。改为构建机前检查。
SELECT count(*) FROM agent_instances WHERE target_id = sqlc.arg('target_id') AND state <> 'purged';

-- name: ListSessionCappedInstances :many
-- scope: platform 会话上限巡检任务跨租户扫描运行中的限时沙箱实例。
-- 会话有硬上限的驱动（M7-5，E2B / Vercel）的沙箱目标上运行中的实例：周期任务读取会话上限并在上限前计划内重启。跨租户，
-- 只在平台作用域中调用；判定与写入在各租户作用域内。
SELECT i.*
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.state = 'running' AND c.driver = ANY(sqlc.arg('drivers')::text[])
ORDER BY i.session_deadline NULLS LAST, i.id;

-- name: RecordInstanceSessionDeadline :exec
-- 记录运行中实例当前会话的上限（M7-5；没有运行中的会话或驱动不报告时为 NULL）。只写入读取时仍是同一次运行的实例
-- （state_changed_at 未变）：期间重启或休眠过的实例由下一轮重新读取。
UPDATE agent_instances
SET session_deadline = sqlc.narg('deadline'), session_checked_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state = 'running'
  AND state_changed_at = sqlc.arg('state_changed_at');

-- name: CountRestartingInstancesByTarget :many
-- scope: platform 计划内重启按目标限制并发，跨租户。
-- 各目标上正在重启的实例数（M7-5：计划内重启按目标限制并发，避免同时重启大批实例）。跨租户，只在平台作用域中调用。
SELECT target_id::text AS target_id, count(*)::int AS restarting
FROM agent_instances
WHERE state = 'restarting' AND target_id = ANY(sqlc.arg('target_ids')::text[])
GROUP BY target_id;

-- name: ListPrunedSandboxTemplates :many
-- scope: platform 模板清扫任务扫描已回收构建遗留的沙箱模板。
-- 自定义镜像的构建被回收后仍留在沙箱目标上的模板（M7-8，plan-custom-images 5.3）：镜像引用只属于已回收（pruned）的构建。
-- 上一次删除失败（error 以 cleanup: 开头）的记录在 retry_before 之后才再次尝试。跨租户，只在平台作用域中调用。
SELECT t.target_id, t.tenant_id, t.name, t.image, t.cpu_count, t.memory_mb
FROM sandbox_templates t
WHERE EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.status = 'pruned')
  AND NOT EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.status <> 'pruned')
  AND (t.error NOT LIKE 'cleanup:%' OR t.updated_at < @retry_before::timestamptz)
ORDER BY t.updated_at, t.target_id, t.name
LIMIT @max_rows;

-- name: DeleteSandboxTemplate :execrows
DELETE FROM sandbox_templates WHERE tenant_id = $1 AND target_id = $2 AND name = $3;

-- name: MarkSandboxTemplateCleanupFailed :exec
-- 删除平台上的模板失败或模板仍被使用（M7-8）：记录原因（机器详情显示），之后按 retry_before 重试。
UPDATE sandbox_templates SET status = 'failed', error = @error::text, updated_at = now()
WHERE tenant_id = @tenant_id AND target_id = @target_id AND name = @name;

-- name: ListNodeSettingsNodes :many
-- scope: platform 节点设置同步任务扫描在线节点。
-- 需要下发节点设置（镜像回收阈值，第 78 项）的节点：有心跳（cutoff 之后）的节点（平台作用域的系统任务）。
SELECT id, tenant_id, node_settings_hash FROM target_nodes WHERE last_heartbeat_at > sqlc.arg('cutoff');

-- name: SetNodeSettingsHash :exec
UPDATE target_nodes SET node_settings_hash = $3 WHERE tenant_id = $1 AND id = $2;
