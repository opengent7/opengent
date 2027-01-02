-- name: CreateTarget :one
INSERT INTO execution_targets (id, tenant_id, name, type, min_sandbox_level, labels, created_by, access_mode)
VALUES ($1, $2, $3, $4, $5, $6, $7, coalesce(nullif(sqlc.arg('access_mode')::text, ''), 'agent'))
RETURNING *;

-- name: GetTarget :one
SELECT * FROM execution_targets WHERE tenant_id = $1 AND id = $2;

-- name: TargetNameExists :one
SELECT EXISTS (
    SELECT 1 FROM execution_targets WHERE tenant_id = $1 AND name = $2
) AS exists;

-- name: LockTarget :one
-- 删除目标时锁定目标行，和 target_nodes 的外键检查串行化，避免并发注册后被级联删除。
SELECT * FROM execution_targets WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListTargets :many
SELECT * FROM execution_targets WHERE tenant_id = $1 ORDER BY created_at, id;

-- name: ListVisibleTargets :many
-- 唯一的机器可见范围查询：项目可用机器、成员列表/详情和调度器都复用本查询。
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

-- name: AddTargetAssignmentsBatch :exec
INSERT INTO target_project_assignments (target_id, project_id, tenant_id)
SELECT sqlc.arg('target_id')::text,
       unnest(sqlc.arg('project_ids')::text[]),
       sqlc.arg('tenant_id')::text;

-- name: ListTargetAssignments :many
SELECT project_id FROM target_project_assignments WHERE tenant_id = $1 AND target_id = $2 ORDER BY project_id;

-- name: DeleteTarget :execrows
DELETE FROM execution_targets WHERE tenant_id = $1 AND id = $2;

-- name: CountTargetNodes :one
SELECT count(*) FROM target_nodes WHERE tenant_id = $1 AND target_id = $2;

-- name: CountTenantTargetEvalTrials :one
SELECT count(*) FROM eval_trials WHERE tenant_id = $1 AND target_id = $2;

-- name: ListTargetNodes :many
SELECT * FROM target_nodes WHERE tenant_id = $1 AND target_id = $2 ORDER BY created_at, id;

-- name: GetTargetNode :one
SELECT * FROM target_nodes WHERE tenant_id = $1 AND target_id = $2 AND id = $3 FOR UPDATE;

-- name: IsNodeDraining :one
-- FOR SHARE 与排空事务的 UPDATE 串行化，避免排空提交前读到旧值、而排空又已跳过休眠中的实例。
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
      WHERE i.node_id = n.id AND i.state <> 'purged'
  );

-- name: CreateRegistrationToken :one
INSERT INTO registration_tokens (id, tenant_id, target_id, token_hash, expires_at, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetRegistrationTokenByHash :one
-- scope: credential 以注册令牌的摘要定位。
-- FOR UPDATE 防止同一令牌被并发使用两次。
SELECT * FROM registration_tokens WHERE token_hash = $1 FOR UPDATE;

-- name: MarkRegistrationTokenUsed :exec
-- scope: credential 兑换注册令牌后标为已使用。
UPDATE registration_tokens SET used_at = $2, node_id = $3 WHERE id = $1;

-- name: CreateTargetNode :exec
INSERT INTO target_nodes (id, tenant_id, target_id, hostname, agent_version, arch) VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetNodeByID :one
-- scope: identity 节点隧道按节点证书中的节点 ID 定位。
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

-- name: UpdateNodeHeartbeat :one
-- scope: identity 节点隧道按节点证书中的节点 ID 定位。
UPDATE target_nodes
SET used = $2, running_instances = $3, last_heartbeat_at = $4
WHERE id = $1
RETURNING id, tenant_id, target_id, hostname, firewall_healthy, firewall_incident_id, firewall_sequence, firewall_status;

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

-- name: SetTargetK8sCredentialCheckIfMatches :one
-- 手动重新校验在行锁内按凭据密文条件写回，并返回写入前的 check_result，防止并发验证重复发送同一告警。
UPDATE target_k8s_credentials c
SET check_result = sqlc.arg('check_result'), checked_at = sqlc.arg('checked_at'), healthy = sqlc.arg('healthy'), updated_at = now()
FROM (SELECT o.target_id, o.check_result FROM target_k8s_credentials o
      WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.target_id = sqlc.arg('target_id') FOR UPDATE) old
WHERE c.tenant_id = sqlc.arg('tenant_id') AND c.target_id = old.target_id AND c.credential_enc = sqlc.arg('credential_enc')
RETURNING c.*, old.check_result AS was_check_result;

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
SELECT t.id, t.tenant_id, t.name, c.credential_enc, c.check_result, c.checked_at, c.healthy
FROM execution_targets t
JOIN target_k8s_credentials c ON c.tenant_id = t.tenant_id AND c.target_id = t.id
WHERE t.access_mode = 'api'
ORDER BY t.id;

-- name: InsertTargetSandboxConfig :one
INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, region, data_processor, max_concurrency, created_by,
                                    sandbox_url, egress_policy, platform_entry, options, extra_options)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, coalesce(sqlc.narg('extra_options')::jsonb, '{}'::jsonb))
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
UPDATE target_sandbox_configs SET platform_entry = $3, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: SetTargetSandboxPlatformEntryMigration :one
UPDATE target_sandbox_configs SET platform_entry_migration = $3, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: SetTargetSandboxEgressMode :one
UPDATE target_sandbox_configs SET egress_mode = $3, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: CountTargetPlatformEgressPending :one
SELECT count(*) FROM instance_platform_egress WHERE tenant_id = $1 AND target_id = $2 AND pending_digest <> '';

-- name: CountTargetInstancesOnOtherEntry :one
SELECT count(*) FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = sqlc.arg('target_id') AND platform_entry IS NOT NULL
  AND platform_entry <> sqlc.arg('platform_entry')::text AND state NOT IN ('archived', 'purged');

-- name: SetTargetSandboxCheck :one
UPDATE target_sandbox_configs SET check_result = $3, checked_at = $4, healthy = $5, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: SetTargetSandboxCheckIfCredentialMatches :one
-- 手动重新校验仅在凭据密文与影响探测/健康判定的配置均未变更时写回，避免旧探测覆盖并发轮换或配置变更结果。
UPDATE target_sandbox_configs
SET check_result = $3, checked_at = $4, healthy = $5, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
  AND credential_enc = $6
  AND driver = $7
  AND hosting = $8
  AND endpoint = $9
  AND sandbox_url = $10
  AND platform_entry = $11
  AND options = $12
  AND settings = $13 AND configuration_revision = $14
RETURNING *;

-- name: EnsureTargetProbeBucket :exec
INSERT INTO target_probe_buckets (tenant_id, window_start, used_count, updated_at)
VALUES ($1, $2, 0, now())
ON CONFLICT (tenant_id) DO NOTHING;

-- name: GetTargetProbeBucketForUpdate :one
SELECT tenant_id, window_start, used_count, updated_at
FROM target_probe_buckets
WHERE tenant_id = $1
FOR UPDATE;

-- name: GetDatabaseClockTimestamp :one
SELECT clock_timestamp()::timestamptz AS db_now;

-- name: UpsertTargetProbeBucket :exec
INSERT INTO target_probe_buckets (tenant_id, window_start, used_count, updated_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id) DO UPDATE
SET window_start = EXCLUDED.window_start,
    used_count = EXCLUDED.used_count,
    updated_at = EXCLUDED.updated_at
WHERE target_probe_buckets.tenant_id = $1;

-- name: DeleteExpiredTargetProbeLeases :exec
DELETE FROM target_probe_leases
WHERE tenant_id = $1 AND expires_at <= $2;

-- name: CountActiveTargetProbeLeases :one
SELECT count(*) FROM target_probe_leases
WHERE tenant_id = $1 AND expires_at > $2;

-- name: InsertTargetProbeLease :exec
INSERT INTO target_probe_leases (id, tenant_id, expires_at)
VALUES ($1, $2, $3);

-- name: DeleteTargetProbeLease :exec
DELETE FROM target_probe_leases
WHERE tenant_id = $1 AND id = $2;

-- name: UpdateTargetSandboxConfig :one
UPDATE target_sandbox_configs
SET driver = $3, hosting = $4, endpoint = $5, sandbox_url = $6, egress_policy = $7,
    region = $8, data_processor = $9, max_concurrency = $10, options = $11,
    settings = $12, egress_mode = $13,
    extra_options = coalesce(sqlc.narg('extra_options')::jsonb, extra_options), updated_at = now()
WHERE tenant_id = $1 AND target_id = $2
RETURNING *;

-- name: CountTargetLiveInstances :one
SELECT count(*) FROM agent_instances
WHERE tenant_id = $1 AND target_id = $2 AND state <> 'purged';

-- name: DeleteTargetSandboxTemplates :exec
DELETE FROM sandbox_templates WHERE tenant_id = $1 AND target_id = $2;

-- name: CountTargetInstances :one
SELECT count(*) FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = sqlc.arg('target_id') AND state = ANY(sqlc.arg('states')::text[]);

-- name: TenantAllowsSaaSSandbox :one
SELECT p.allow_saas_sandbox FROM tenants t JOIN plans p ON p.id = t.plan_id WHERE t.id = $1;

-- name: ListSchedulableSandboxTargets :many
-- 统计已占并发时排除自身及仍在 schedule 阶段等待容量的操作，避免并发等待互相占位。
SELECT c.target_id, c.max_concurrency, c.healthy, c.driver, c.hosting, c.options, c.extra_options,
       c.settings, c.check_result, c.egress_policy, c.egress_mode, c.configuration_revision,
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
SELECT type FROM execution_targets WHERE (tenant_id = $1 OR tenant_id = app_pool_tenant()) AND id = $2;

-- name: LockSandboxTemplate :one
SELECT t.*, t.xmin::text AS template_version,
       coalesce(t.build_id <> '' AND t.status = 'building' AND
                ((t.resource_id = '' AND t.updated_at > clock_timestamp() - interval '1 second' * @publication_seconds::int)
                 OR (@vercel::boolean AND t.build_start_until > clock_timestamp())), false)::boolean AS publishing
FROM sandbox_templates t
WHERE t.tenant_id = @tenant_id AND t.target_id = @target_id AND t.name = @name
FOR UPDATE;

-- name: ClaimSandboxTemplateBuild :execrows
UPDATE sandbox_templates SET build_start_until = now() + interval '2 minutes'
WHERE tenant_id = @tenant_id AND target_id = @target_id AND name = @name
  AND resource_id = @resource_id AND build_id = @build_id AND status = 'building'
  AND (build_start_until IS NULL OR build_start_until <= now());

-- name: UpsertSandboxTemplate :exec
INSERT INTO sandbox_templates (target_id, tenant_id, name, image, cpu_count, memory_mb, status, error,
                               resource_id, resource_scope, registered_revision, build_id, resource_account)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (target_id, name) DO UPDATE
SET image = EXCLUDED.image, cpu_count = EXCLUDED.cpu_count, memory_mb = EXCLUDED.memory_mb, status = EXCLUDED.status,
    error = EXCLUDED.error, updated_at = now(), resource_id = EXCLUDED.resource_id,
    resource_scope = EXCLUDED.resource_scope, registered_revision = EXCLUDED.registered_revision, build_id = EXCLUDED.build_id,
    resource_account = EXCLUDED.resource_account,
    build_start_until = CASE
        WHEN @republish_seconds::int > 0 THEN clock_timestamp() + interval '1 second' * @republish_seconds::int
        WHEN @vercel::boolean THEN NULL
        WHEN sandbox_templates.resource_id = EXCLUDED.resource_id
        AND sandbox_templates.build_id = EXCLUDED.build_id AND EXCLUDED.status <> 'ready'
        THEN sandbox_templates.build_start_until END
WHERE sandbox_templates.tenant_id = EXCLUDED.tenant_id
  AND (sandbox_templates.resource_id = '' OR EXCLUDED.resource_id <> '');

-- name: ListSandboxTemplates :many
SELECT * FROM sandbox_templates WHERE tenant_id = $1 AND target_id = $2 ORDER BY updated_at DESC LIMIT 50;

-- name: ListRenewableSandboxInstances :many
-- scope: platform 沙箱租约续期任务跨租户扫描运行中的沙箱实例。
SELECT i.id, i.tenant_id, i.target_id::text AS target_id
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.state = ANY(sqlc.arg('states')::text[]) AND c.driver = ANY(sqlc.arg('drivers')::text[])
ORDER BY i.id;

-- name: GetInstanceNode :one
SELECT n.* FROM target_nodes n
JOIN agent_instances i ON (n.tenant_id = i.tenant_id OR n.tenant_id = app_pool_tenant()) AND i.node_id = n.id AND i.target_id = n.target_id
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('instance_id');

-- name: ListGrantedPoolTargets :many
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
SELECT EXISTS (
    SELECT 1 FROM agent_instances i JOIN execution_targets t ON t.id = i.target_id
    WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('instance_id') AND t.tenant_id = app_pool_tenant()
)::boolean;

-- name: InstancePoolGrantRevoked :one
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
SELECT count(*) FROM agent_instances WHERE target_id = sqlc.arg('target_id') AND state <> 'purged';

-- name: ListSessionCappedInstances :many
-- scope: platform 会话上限巡检任务跨租户扫描运行中的限时沙箱实例。
SELECT i.*
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.state = 'running' AND c.driver = ANY(sqlc.arg('drivers')::text[])
ORDER BY i.session_deadline NULLS LAST, i.id;

-- name: RecordInstanceSessionDeadline :exec
-- 仅当仍处于读取时的同一次运行（state_changed_at 未变）才写入，避免覆盖重启后的新会话。
UPDATE agent_instances
SET session_deadline = sqlc.narg('deadline'), session_checked_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state = 'running'
  AND state_changed_at = sqlc.arg('state_changed_at');

-- name: CountRestartingInstancesByTarget :many
-- scope: platform 计划内重启按目标限制并发，跨租户。
SELECT target_id::text AS target_id, count(*)::int AS restarting
FROM agent_instances
WHERE state = 'restarting' AND target_id = ANY(sqlc.arg('target_ids')::text[])
GROUP BY target_id;

-- name: ListPrunedSandboxTemplates :many
-- scope: platform 模板清扫任务扫描已回收构建遗留的沙箱模板。
SELECT t.target_id, t.tenant_id, t.name, t.image, t.cpu_count, t.memory_mb,
       t.resource_id, t.build_id, t.resource_scope, t.registered_revision, t.resource_account,
       c.driver, c.configuration_revision, t.xmin::text AS template_version
FROM sandbox_templates t
JOIN target_sandbox_configs c ON c.tenant_id = t.tenant_id AND c.target_id = t.target_id
WHERE t.image <> ''
  AND EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.image_ref <> '' AND b.status = 'pruned')
  AND NOT EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.image_ref <> '' AND b.status <> 'pruned')
  AND (t.error NOT LIKE 'cleanup:%' OR t.updated_at < @retry_before::timestamptz)
ORDER BY t.updated_at, t.target_id, t.name
LIMIT @max_rows;

-- name: LockPrunedSandboxTemplate :one
-- The tuple version ties the candidate to a single registration, including same-name and same-image replacements.
SELECT t.name
FROM sandbox_templates t
WHERE t.tenant_id = @tenant_id AND t.target_id = @target_id AND t.name = @name
  AND t.xmin::text = @template_version::text
  AND t.image <> ''
  AND EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.image_ref <> '' AND b.status = 'pruned')
  AND NOT EXISTS (SELECT 1 FROM custom_image_builds b WHERE b.tenant_id = t.tenant_id AND b.image_ref = t.image AND b.image_ref <> '' AND b.status <> 'pruned')
FOR UPDATE;

-- name: DeleteSandboxTemplate :execrows
DELETE FROM sandbox_templates WHERE tenant_id = $1 AND target_id = $2 AND name = $3;

-- name: MarkSandboxTemplateCleanupFailed :exec
UPDATE sandbox_templates SET status = 'failed', error = @error::text, updated_at = now()
WHERE tenant_id = @tenant_id AND target_id = @target_id AND name = @name;

-- name: ListNodeSettingsNodes :many
-- scope: platform 节点设置同步任务扫描在线节点。
SELECT id, tenant_id, node_settings_hash FROM target_nodes WHERE last_heartbeat_at > sqlc.arg('cutoff');

-- name: SetNodeSettingsHash :exec
UPDATE target_nodes SET node_settings_hash = $3 WHERE tenant_id = $1 AND id = $2;

-- name: BatchSetNodeSettingsHash :exec
-- scope: platform 批量回写已成功下发节点配置的节点哈希。
WITH req AS (
    SELECT
        unnest(sqlc.arg('tenant_ids')::text[]) AS tenant_id,
        unnest(sqlc.arg('ids')::text[]) AS id
)
UPDATE target_nodes n
SET node_settings_hash = sqlc.arg('node_settings_hash')
FROM req
WHERE n.tenant_id = req.tenant_id AND n.id = req.id;

-- name: ListTargetNodesByTargets :many
SELECT * FROM target_nodes
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = ANY(sqlc.arg('target_ids')::text[])
ORDER BY target_id, created_at, id;

-- name: ListTargetNodeStatusSummariesByTargets :many
SELECT target_id, last_heartbeat_at, cordoned, firewall_status FROM target_nodes
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = ANY(sqlc.arg('target_ids')::text[])
ORDER BY target_id, created_at, id;

-- name: ListTargetK8sCredentialsByTargets :many
SELECT target_id, healthy FROM target_k8s_credentials
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = ANY(sqlc.arg('target_ids')::text[]);

-- name: ListTargetAssignmentsByTargets :many
SELECT target_id, project_id FROM target_project_assignments
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = ANY(sqlc.arg('target_ids')::text[])
ORDER BY target_id, project_id;

-- name: ListTargetSandboxConfigsByTargets :many
SELECT target_id, tenant_id, driver, hosting, endpoint, region, data_processor, max_concurrency,
       key_last4, check_result, checked_at, healthy, created_by, created_at, updated_at,
       sandbox_url, egress_policy, platform_entry, options, egress_mode, platform_entry_migration,
       settings, extra_options, configuration_revision, credential_revision,
       current_credential_version_id, credential_changed_at,
       coalesce(octet_length(credential_enc) > 0 OR key_last4 <> '', false)::boolean AS has_credential
FROM target_sandbox_configs
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = ANY(sqlc.arg('target_ids')::text[]);

-- name: ListTargetSandboxReadinessByTargets :many
SELECT target_id, driver, healthy,
       coalesce(octet_length(credential_enc) > 0 OR key_last4 <> '', false)::boolean AS has_credential
FROM target_sandbox_configs
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = ANY(sqlc.arg('target_ids')::text[]);

-- name: ListSandboxTemplatesByTargets :many
SELECT target_id, tenant_id, name, image, cpu_count, memory_mb, status, error, created_at, updated_at,
       resource_id, resource_scope, registered_revision, build_id, build_start_until, resource_account
FROM (
    SELECT t.*, row_number() OVER (PARTITION BY t.target_id ORDER BY t.updated_at DESC) AS rn
    FROM sandbox_templates t
    WHERE t.tenant_id = sqlc.arg('tenant_id') AND t.target_id = ANY(sqlc.arg('target_ids')::text[])
) ranked
WHERE rn <= 50
ORDER BY target_id, updated_at DESC;

-- name: CountTargetInstancesByTargets :many
SELECT target_id::text AS target_id, count(*)::bigint AS total
FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id')
  AND target_id = ANY(sqlc.arg('target_ids')::text[])
  AND state = ANY(sqlc.arg('states')::text[])
GROUP BY target_id;

-- name: CountTargetInstancesOnOtherEntryByTargets :many
SELECT i.target_id::text AS target_id, count(*)::bigint AS total
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.tenant_id = sqlc.arg('tenant_id')
  AND i.target_id = ANY(sqlc.arg('target_ids')::text[])
  AND i.platform_entry IS NOT NULL
  AND i.platform_entry <> c.platform_entry
  AND i.state NOT IN ('archived', 'purged')
GROUP BY i.target_id;

-- name: CountTargetPlatformEgressPendingByTargets :many
SELECT target_id, count(*)::bigint AS total
FROM instance_platform_egress
WHERE tenant_id = sqlc.arg('tenant_id')
  AND target_id = ANY(sqlc.arg('target_ids')::text[])
  AND pending_digest <> ''
GROUP BY target_id;
