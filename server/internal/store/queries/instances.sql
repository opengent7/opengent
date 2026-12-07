-- 实例与异步操作（M1a 任务 B5）。

-- name: LockTenantInstances :exec
-- 同一租户内创建 / 启动实例时串行化配额检查（事务级 advisory lock，事务结束自动释放）。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.instances:' || sqlc.arg('tenant_id')::text, 0));

-- name: LockPoolTargets :exec
-- 跨租户调度到平台资源池时按目标串行化容量计算（M6 R）；目标 ID 排序后加锁，避免死锁。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.pool:' || t, 0))
FROM unnest(sqlc.arg('target_ids')::text[]) AS t ORDER BY t;

-- name: InstanceUsage :one
-- 配额检查用的用量（需求文档 §6.6）：租户、项目、成员三级各自的实例数、占用计算资源的实例数、运行中实例的
-- CPU / 内存之和与全部实例的磁盘之和。counted_states / running_states 由 domain 层给出。
SELECT
    count(*) FILTER (WHERE state = ANY(sqlc.arg('counted_states')::text[]))::bigint AS tenant_instances,
    count(*) FILTER (WHERE state = ANY(sqlc.arg('running_states')::text[]))::bigint AS tenant_running,
    coalesce(sum(cpu_millis) FILTER (WHERE state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS tenant_cpu_millis,
    coalesce(sum(memory_bytes) FILTER (WHERE state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS tenant_memory_bytes,
    coalesce(sum(disk_bytes) FILTER (WHERE state = ANY(sqlc.arg('counted_states')::text[])), 0)::bigint AS tenant_disk_bytes,
    count(*) FILTER (WHERE project_id = sqlc.arg('project_id') AND state = ANY(sqlc.arg('counted_states')::text[]))::bigint AS project_instances,
    count(*) FILTER (WHERE project_id = sqlc.arg('project_id') AND state = ANY(sqlc.arg('running_states')::text[]))::bigint AS project_running,
    coalesce(sum(cpu_millis) FILTER (WHERE project_id = sqlc.arg('project_id') AND state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS project_cpu_millis,
    coalesce(sum(memory_bytes) FILTER (WHERE project_id = sqlc.arg('project_id') AND state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS project_memory_bytes,
    coalesce(sum(disk_bytes) FILTER (WHERE project_id = sqlc.arg('project_id') AND state = ANY(sqlc.arg('counted_states')::text[])), 0)::bigint AS project_disk_bytes,
    count(*) FILTER (WHERE owner_id = sqlc.arg('owner_id') AND state = ANY(sqlc.arg('counted_states')::text[]))::bigint AS member_instances,
    count(*) FILTER (WHERE owner_id = sqlc.arg('owner_id') AND state = ANY(sqlc.arg('running_states')::text[]))::bigint AS member_running,
    coalesce(sum(cpu_millis) FILTER (WHERE owner_id = sqlc.arg('owner_id') AND state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS member_cpu_millis,
    coalesce(sum(memory_bytes) FILTER (WHERE owner_id = sqlc.arg('owner_id') AND state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS member_memory_bytes,
    coalesce(sum(disk_bytes) FILTER (WHERE owner_id = sqlc.arg('owner_id') AND state = ANY(sqlc.arg('counted_states')::text[])), 0)::bigint AS member_disk_bytes
FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id');

-- name: CreateInstance :one
-- custom_image_id / custom_image_build_id 只在实例使用自定义镜像的构建产物时设置（CI4 的验证实例；CI5 的成员实例）。
INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, target_id, instance_class,
                             cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level,
                             custom_image_id, custom_image_build_id)
VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7, $8, $9, $10, $11, $12, $13, sqlc.narg('custom_image_id'), sqlc.narg('custom_image_build_id'))
RETURNING *;

-- name: GetInstance :one
SELECT * FROM agent_instances WHERE tenant_id = $1 AND id = $2 AND state <> 'purged';

-- name: InstanceHasPlacementHistory :one
-- 已完成调度并曾下发过计算资源的操作会离开 schedule / 未发送的 ensure 阶段；用于节点记录缺失时阻止本地卷被误迁移。
SELECT EXISTS (
    SELECT 1 FROM operations
    WHERE tenant_id = $1 AND instance_id = $2 AND type IN ('create', 'retry', 'rebuild')
      AND (ensure_dispatched OR phase NOT IN ('', 'schedule', 'ensure') OR attempts > 0)
) AS placed;

-- name: InstanceHasEnsureHistory :one
-- 实例在此前的操作中是否曾实际下发过 Ensure（或已有快照）：与 max_dispatched_attempt 防复用高水位解耦，
-- 迁移前停在 schedule 的 create 在升级后以 NO_CAPACITY 结束时 ensure_dispatched 仍为 false，首次 :retry 继续允许创建初始数据卷。
SELECT (
    EXISTS (
        SELECT 1 FROM operations o
        WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.instance_id = sqlc.arg('instance_id')
          AND o.id <> sqlc.arg('exclude_operation_id')
          AND o.ensure_dispatched
    )
    OR EXISTS (
        SELECT 1 FROM snapshots s
        WHERE s.tenant_id = sqlc.arg('tenant_id') AND s.instance_id = sqlc.arg('instance_id')
          AND (s.status IN ('uploading', 'available') OR s.wrapped_key IS NOT NULL OR s.format_version = 2)
    )
)::boolean AS ensured;

-- name: LockInstance :one
SELECT * FROM agent_instances WHERE tenant_id = $1 AND id = $2 AND state <> 'purged' FOR UPDATE;

-- name: ListInstancesPage :many
-- 实例列表，按 (created_at, id) 游标分页。owner_id、states、target_id、custom_image_id、q 为空表示不按该条件过滤；
-- custom_image_id 匹配当前使用该镜像或有换到该镜像的待生效变更的实例；admin_user_id 非空时
-- 只返回该用户自己的实例与其担任项目管理员的项目中的实例（项目管理员视图）。
SELECT i.* FROM agent_instances i
WHERE i.tenant_id = sqlc.arg('tenant_id')
  AND i.state <> 'purged'
  AND (sqlc.narg('project_id')::text IS NULL OR i.project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('owner_id')::text IS NULL OR i.owner_id = sqlc.narg('owner_id'))
  AND (sqlc.narg('states')::text[] IS NULL OR i.state = ANY (sqlc.narg('states')::text[]))
  AND (sqlc.narg('target_id')::text IS NULL OR i.target_id = sqlc.narg('target_id'))
  AND (sqlc.narg('custom_image_id')::text IS NULL OR i.custom_image_id = sqlc.narg('custom_image_id')
       OR (i.pending_image IS NOT NULL AND i.pending_image ->> 'custom_image_id' = sqlc.narg('custom_image_id')))
  AND (sqlc.narg('q')::text IS NULL OR i.name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('admin_user_id')::text IS NULL
       OR i.owner_id = sqlc.narg('admin_user_id')
       OR EXISTS (SELECT 1 FROM project_members pm
                  WHERE pm.tenant_id = i.tenant_id AND pm.project_id = i.project_id
                    AND pm.user_id = sqlc.narg('admin_user_id') AND pm.role = 'project_admin'))
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (i.created_at, i.id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY i.created_at, i.id
LIMIT sqlc.arg('page_limit');

-- name: CountInstancesByState :many
-- 租户实例按状态计数（Admin Web 概览），不含已清除。
SELECT state, count(*)::int AS count
FROM agent_instances
WHERE tenant_id = $1 AND state <> 'purged'
GROUP BY state
ORDER BY state;

-- name: UpdateInstanceState :one
UPDATE agent_instances
SET state = sqlc.arg('state'),
    status_reason = sqlc.arg('status_reason'),
    status_message = sqlc.arg('status_message'),
    state_changed_at = now(),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstancePlacement :exec
UPDATE agent_instances
SET target_id = sqlc.arg('target_id'), node_id = sqlc.arg('node_id'), sandbox_runtime = sqlc.arg('sandbox_runtime'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstancePlacement :exec
-- 重建时旧的计算资源与卷已删除：清除节点，换到指定的执行目标（为空时保持原目标），重新调度。新沙箱按目标当前的平台入口
-- 创建（platform_entry 清空，D-080）；新沙箱创建时重新记录它运行的镜像（sandbox_image，第 145 项）。
UPDATE agent_instances
SET target_id = coalesce(sqlc.narg('target_id'), target_id), node_id = NULL, sandbox_runtime = '', platform_entry = NULL,
    sandbox_image = NULL, sandbox_runtime_version_id = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: SetInstanceDeleteAfter :exec
UPDATE agent_instances SET delete_after = sqlc.narg('delete_after'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: SetInstanceDesiredState :exec
UPDATE agent_instances SET desired_state = sqlc.arg('desired_state'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: MarkInstanceSessionRevokePending :exec
UPDATE agent_instances
SET session_revoke_version = session_revoke_version + 1, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state <> 'purged';

-- name: MarkInstanceSessionsForRevocation :exec
-- 授权变化要覆盖当前未占用计算资源但仍保留工作卷的实例；下次启动前必须清理旧 T3 会话。
UPDATE agent_instances
SET session_revoke_version = session_revoke_version + 1, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('owner_id')::text IS NULL OR owner_id = sqlc.narg('owner_id'))
  AND state <> 'purged';

-- name: ClearInstanceSessionRevokePending :execrows
UPDATE agent_instances
SET session_revoke_version = 0, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND session_revoke_version = sqlc.arg('session_revoke_version');

-- name: ListInstancesToStop :many
-- 停用租户、归档项目、移出成员、停用账号时需要停止的实例（需求文档 §5.3.5、§6.8.2）：仍可能占用计算资源的实例。
-- project_id / owner_id 为空表示不按该条件过滤。
SELECT * FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('owner_id')::text IS NULL OR owner_id = sqlc.narg('owner_id'))
  AND state NOT IN ('stopped', 'failed', 'archived', 'purged', 'delete_pending', 'deleting')
ORDER BY created_at, id
FOR UPDATE;

-- name: ListInstancesToDrain :many
-- scope: platform 排空资源池节点时需跨租户锁定该节点上的全部使用者实例。
-- 排空节点时锁定仍可能占用该节点计算资源的实例；过渡中的实例先记录期望状态，当前操作完成后再休眠。
SELECT * FROM agent_instances
-- 资源池节点上的实例属于各使用者租户：资源池租户（平台作用域）按节点列出全部实例（M6 R）。
WHERE (tenant_id = sqlc.arg('tenant_id') OR sqlc.arg('tenant_id')::text = app_pool_tenant()) AND node_id = sqlc.arg('node_id')
  AND desired_state = 'running'
  AND state NOT IN ('hibernated', 'stopped', 'failed', 'archived', 'purged', 'delete_pending', 'deleting')
ORDER BY created_at, id
FOR UPDATE;

-- name: CountProjectInstances :one
-- 删除项目要求项目内没有实例（已清除的除外，需求文档 §6.8.5）。
SELECT count(*) FROM agent_instances WHERE tenant_id = $1 AND project_id = $2 AND state <> 'purged';

-- name: ListSchedulableNodes :many
-- 调度候选：指定目标下的节点及其已取得容量的实例之和（只排除仍在启动前 schedule 阶段争取容量的创建/重试/启动/唤醒操作，
-- 正在运行并提交了 restart / stop / snapshot 等操作的实例仍持有节点容量）。
SELECT n.*,
       coalesce((SELECT sum(i.cpu_millis) FROM agent_instances i
                 WHERE i.tenant_id = n.tenant_id AND i.node_id = n.id AND i.state = ANY(sqlc.arg('running_states')::text[])
                   AND NOT EXISTS (
                       SELECT 1 FROM operations o
                       WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id
                         AND o.status IN ('pending', 'running')
                         AND o.type IN ('create', 'retry', 'start', 'wake')
                         AND o.phase IN ('', 'schedule')
                   )), 0)::bigint AS allocated_cpu_millis,
       coalesce((SELECT sum(i.memory_bytes) FROM agent_instances i
                 WHERE i.tenant_id = n.tenant_id AND i.node_id = n.id AND i.state = ANY(sqlc.arg('running_states')::text[])
                   AND NOT EXISTS (
                       SELECT 1 FROM operations o
                       WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id
                         AND o.status IN ('pending', 'running')
                         AND o.type IN ('create', 'retry', 'start', 'wake')
                         AND o.phase IN ('', 'schedule')
                   )), 0)::bigint AS allocated_memory_bytes
FROM target_nodes n
WHERE n.tenant_id = sqlc.arg('tenant_id') AND n.target_id = ANY(sqlc.arg('target_ids')::text[])
  AND n.firewall_healthy
  -- 构建机（自定义镜像 CI3）不运行实例。
  AND EXISTS (SELECT 1 FROM execution_targets bt WHERE bt.tenant_id = n.tenant_id AND bt.id = n.target_id AND bt.role = 'instances')
  -- 模式 B 的集群凭据不健康时控制面停止调和，不调度新实例（M2 B3）。
  AND NOT EXISTS (
      SELECT 1 FROM execution_targets t
      WHERE t.tenant_id = n.tenant_id AND t.id = n.target_id AND t.access_mode = 'api'
        AND NOT EXISTS (SELECT 1 FROM target_k8s_credentials c WHERE c.tenant_id = t.tenant_id AND c.target_id = t.id AND c.healthy))
ORDER BY n.created_at, n.id;

-- name: ListSchedulablePoolNodes :many
-- 调度候选中的平台资源池节点（M6 R）：已取得容量的资源跨租户汇总（app_pool_node_claimed）。target_ids 已按租户的分配过滤；
-- 资源池只接入 Agent 模式的机器，没有模式 B 的集群凭据。调用方先对这些目标加咨询锁。
SELECT n.*, coalesce(a.cpu_millis, 0)::bigint AS allocated_cpu_millis, coalesce(a.memory_bytes, 0)::bigint AS allocated_memory_bytes
FROM target_nodes n
CROSS JOIN LATERAL app_pool_node_claimed(n.id, sqlc.arg('running_states')::text[]) a
WHERE n.tenant_id = app_pool_tenant() AND sqlc.arg('tenant_id')::text <> app_pool_tenant()
  AND n.target_id = ANY(sqlc.arg('target_ids')::text[])
  AND n.firewall_healthy
  AND EXISTS (SELECT 1 FROM execution_targets bt WHERE bt.tenant_id = n.tenant_id AND bt.id = n.target_id AND bt.role = 'instances')
ORDER BY n.created_at, n.id;

-- name: GetPlacedNodeCapacity :one
-- 已放置实例启动或唤醒时读取原节点及其已取得容量的资源之和（原节点可能属于平台资源池，或目标可见范围/规格允许类型后来变更，D-115）。
SELECT n.*,
       CASE WHEN n.tenant_id = app_pool_tenant()
            THEN coalesce((SELECT a.cpu_millis FROM app_pool_node_claimed(n.id, sqlc.arg('running_states')::text[]) a), 0)
            ELSE coalesce((SELECT sum(i.cpu_millis) FROM agent_instances i
                           WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.node_id = n.id AND i.state = ANY(sqlc.arg('running_states')::text[])
                             AND NOT EXISTS (
                                 SELECT 1 FROM operations o
                                 WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.instance_id = i.id
                                   AND o.status IN ('pending', 'running')
                                   AND o.type IN ('create', 'retry', 'start', 'wake')
                                   AND o.phase IN ('', 'schedule')
                             )), 0)
       END::bigint AS allocated_cpu_millis,
       CASE WHEN n.tenant_id = app_pool_tenant()
            THEN coalesce((SELECT a.memory_bytes FROM app_pool_node_claimed(n.id, sqlc.arg('running_states')::text[]) a), 0)
            ELSE coalesce((SELECT sum(i.memory_bytes) FROM agent_instances i
                           WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.node_id = n.id AND i.state = ANY(sqlc.arg('running_states')::text[])
                             AND NOT EXISTS (
                                 SELECT 1 FROM operations o
                                 WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.instance_id = i.id
                                   AND o.status IN ('pending', 'running')
                                   AND o.type IN ('create', 'retry', 'start', 'wake')
                                   AND o.phase IN ('', 'schedule')
                             )), 0)
       END::bigint AS allocated_memory_bytes
FROM agent_instances me
JOIN target_nodes n ON (n.tenant_id = me.tenant_id OR n.tenant_id = app_pool_tenant()) AND n.id = me.node_id AND n.target_id = me.target_id
WHERE me.tenant_id = sqlc.arg('tenant_id') AND me.id = sqlc.arg('instance_id');

-- name: RecordInstanceActualState :execrows
-- 节点上报实例实际状态。只更新放置在该节点上的实例，节点不能改写其他节点的实例（平台作用域，按节点限定）。
UPDATE agent_instances
SET actual_state = sqlc.arg('actual_state'),
    actual_detail = sqlc.arg('actual_detail'),
    actual_state_changed_at = CASE
        WHEN actual_state IS DISTINCT FROM sqlc.arg('actual_state') THEN sqlc.arg('observed_at')
        ELSE actual_state_changed_at
    END,
    node_recovery_attempts = CASE
        WHEN actual_state = 'running'
         AND sqlc.arg('actual_state') = 'running'
         AND node_recovery_attempts > 0
         AND actual_state_changed_at <= sqlc.arg('stable_before')
        THEN 0
        ELSE node_recovery_attempts
    END,
    node_recovery_not_before = CASE
        WHEN actual_state IS DISTINCT FROM sqlc.arg('actual_state')
         AND sqlc.arg('actual_state') = 'stopped'
        THEN sqlc.arg('observed_at') + make_interval(secs => LEAST(
            sqlc.arg('recovery_max_seconds')::double precision,
            sqlc.arg('recovery_base_seconds')::double precision *
                power(2::double precision, LEAST(node_recovery_attempts, 30))
        ))
        WHEN actual_state IS DISTINCT FROM sqlc.arg('actual_state') THEN NULL
        WHEN actual_state = 'running'
         AND sqlc.arg('actual_state') = 'running'
         AND node_recovery_attempts > 0
         AND actual_state_changed_at <= sqlc.arg('stable_before')
        THEN NULL
        ELSE node_recovery_not_before
    END,
    updated_at = sqlc.arg('observed_at')
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND node_id = sqlc.arg('node_id')
  AND (
      actual_state IS DISTINCT FROM sqlc.arg('actual_state')
      OR actual_detail IS DISTINCT FROM sqlc.arg('actual_detail')
      OR (actual_state = 'running'
          AND sqlc.arg('actual_state') = 'running'
          AND node_recovery_attempts > 0
          AND actual_state_changed_at <= sqlc.arg('stable_before'))
  );

-- name: MarkUnreportedInstancesMissing :exec
-- 全量对账：放置在该节点上、但对账报告中没有的实例标记为 missing。
UPDATE agent_instances
SET actual_state = 'missing', actual_detail = '', actual_state_changed_at = sqlc.arg('observed_at'),
    node_recovery_not_before = NULL, updated_at = sqlc.arg('observed_at')
WHERE tenant_id = sqlc.arg('tenant_id')
  AND node_id = sqlc.arg('node_id')
  AND NOT (id = ANY(sqlc.arg('reported_ids')::text[]))
  AND actual_state <> 'missing';

-- name: CreateOperation :one
-- 同一实例已有进行中的操作时不插入、不返回行（调用方得到 ErrNoRows）：用 ON CONFLICT 而不是让唯一约束报错，
-- 否则 PostgreSQL 会中止整个事务，调用方即使跳过这个实例，事务也无法提交。
INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by, idempotency_key,
                        started_at, finished_at, target_id, worker_version)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, 2)
ON CONFLICT (instance_id) WHERE status IN ('pending', 'running') DO NOTHING
RETURNING *;

-- name: SetOperationSnapshotParams :one
-- 快照与重建的参数，在开始操作的同一事务中写入。
UPDATE operations
SET snapshot_id = sqlc.narg('snapshot_id'), restore_snapshot_id = sqlc.narg('restore_snapshot_id'),
    resume_state = sqlc.arg('resume_state'), rebuild_target_id = sqlc.narg('rebuild_target_id'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetOperationRebuildFallbackAllowed :exec
-- 重建发起时固定能否回退到历史快照（租户策略 rebuild_snapshot_fallback 与请求的 confirm_snapshot_fallback，待确认第 30 项）。
UPDATE operations SET rebuild_fallback_allowed = sqlc.arg('allowed'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: SetInstanceRebuildWarning :exec
-- 保存最近一次重建数据保护的结果（D-079，domain.InstanceRebuildWarning；与 instance.warning 事件同一事务）。
UPDATE agent_instances SET rebuild_warning = sqlc.arg('rebuild_warning'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstanceRebuildWarning :exec
-- 发起新的重建或重建成功时清除（没有时不改动）。
UPDATE agent_instances SET rebuild_warning = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND rebuild_warning IS NOT NULL;

-- name: GetOperation :one
SELECT * FROM operations WHERE tenant_id = $1 AND id = $2;

-- name: LockOperation :one
SELECT * FROM operations WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: GetOperationByIdempotencyKey :one
-- Idempotency-Key 在 24 小时内有效（AGENTS.md §3.3）。
SELECT * FROM operations
WHERE tenant_id = sqlc.arg('tenant_id') AND requested_by = sqlc.arg('requested_by') AND idempotency_key = sqlc.arg('idempotency_key')
  AND created_at > sqlc.arg('since')
ORDER BY created_at DESC
LIMIT 1;

-- name: LockInstanceIdempotencyKey :exec
-- 串行化同一用户同一键的检查与写入，避免并发请求各创建一次操作。
SELECT pg_advisory_xact_lock(hashtextextended(
  'opengent.idempotency:' || sqlc.arg('tenant_id')::text || ':' || sqlc.arg('user_id')::text || ':' || sqlc.arg('idempotency_key')::text,
  0
));

-- name: SetOperationIdempotencyFingerprint :exec
UPDATE operations SET idempotency_fingerprint = sqlc.arg('fingerprint'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetActiveOperation :one
SELECT * FROM operations WHERE tenant_id = $1 AND instance_id = $2 AND status IN ('pending', 'running');

-- name: ClaimOperationV2 :one
-- 新版 worker 接手上一版本创建或推进过的操作时同步本阶段重试计数并写入协议版本 2，交接后转入专用 River 队列只由新版推进。
UPDATE operations
SET worker_version = 2,
    phase_attempts = CASE WHEN worker_version < 2 THEN attempts ELSE phase_attempts END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetOperationPhase :one
-- 进入新阶段：清空上一阶段的节点结果与等待原因；离开停止阶段（例如快照撤回后进入恢复阶段或重建回退）时在同一事务内消费撤回标记。
UPDATE operations
SET phase = sqlc.arg('phase'), status = 'running', worker_version = 2, phase_attempts = sqlc.arg('phase_attempts'),
    withdraw_reason = CASE
        WHEN sqlc.arg('phase')::text IN ('stop', 'revoke_sessions_before_stop', 'stop_with_pending_session_revoke') THEN withdraw_reason
        ELSE '' END,
    withdraw_message = CASE
        WHEN sqlc.arg('phase')::text IN ('stop', 'revoke_sessions_before_stop', 'stop_with_pending_session_revoke') THEN withdraw_message
        ELSE '' END,
    node_result = '', node_error = '', waiting_reason = '', waiting_message = '', waiting_since = NULL,
    phase_started_at = now(), started_at = coalesce(started_at, now()), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: BeginOperationCommand :one
-- 下发节点 / Provider 指令前推进阶段并按 GREATEST(attempts, max_dispatched_attempt) + 1 递增命令序号：
-- 即使上一版本副本在 restart / HOST_FIREWALL_UNHEALTHY 路径把 attempts 重置为 0，也不会复用已下发过的序号。
UPDATE operations
SET phase = sqlc.arg('phase'), status = 'running', worker_version = 2,
    attempts = GREATEST(attempts, max_dispatched_attempt) + 1,
    max_dispatched_attempt = GREATEST(attempts, max_dispatched_attempt) + 1,
    ensure_dispatched = ensure_dispatched OR sqlc.arg('phase')::text IN ('await_ensure', 'await_snapshot_ensure'),
    phase_attempts = phase_attempts + 1,
    node_result = '', node_error = '', waiting_reason = '', waiting_message = '', waiting_since = NULL,
    phase_started_at = now(), started_at = coalesce(started_at, now()), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceLastEnsureOpID :exec
-- 记录最近一次派发 Ensure（容器/CR 创建或启动）的操作 ID，供后续 Stop 跨操作围栏绑定实际容器代次（不随快照内重配 T3 变更，D-126）。
UPDATE agent_instances
SET last_ensure_op_id = sqlc.arg('last_ensure_op_id'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetInstanceNodeFenceSeq :one
-- 读取同事务内由基线触发器 agent_instances_bump_revision 严格单调递增的 revision 作为节点围栏序号：
-- 不依赖墙钟、不受多副本时钟偏差影响，且在迁移回滚与再升级期间持续单调存续（D-126）。
SELECT revision FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: AdvanceOperationAwaitAttempt :one
-- 超时恢复且确认活体 Runtime 仍运行并已排空空闲时，仅当尚未收到回报（node_result = ''）且阶段与序号未变，
-- 原子递增 attempts（同步更新 max_dispatched_attempt）并刷新 phase_started_at，分配全新 AttemptID 补发 Stop，
-- 绝不复用旧 AttemptID（避免后续补发被拒返回 STOP_NOT_DISPATCHED 误清首次未决尝试的 unacked_stop_attempt，D-126）。
UPDATE operations
SET attempts = GREATEST(attempts, max_dispatched_attempt) + 1,
    max_dispatched_attempt = GREATEST(attempts, max_dispatched_attempt) + 1,
    phase_started_at = now(),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND status = 'running'
  AND phase = sqlc.arg('phase')
  AND attempts = sqlc.arg('attempts')
  AND node_result = ''
RETURNING attempts;

-- name: IsOperationAwaitStopActive :one
-- 跨副本沙箱 Stop 围栏查询：仅当该 (op_id, attempt) 仍处于运行中的 await_stop 阶段且未写入 node_result 时返回 true；
-- 若其他副本已完成 Stop 并推进至 phaseEnsure 或终态，返回 false 阻止迟到副本再次暂停已恢复的沙箱（D-126）。
SELECT EXISTS (
    SELECT 1
    FROM operations
    WHERE tenant_id = sqlc.arg('tenant_id')
      AND id = sqlc.arg('id')
      AND status = 'running'
      AND phase IN ('await_stop', 'await_stop_with_pending_session_revoke')
      AND attempts = sqlc.arg('attempts')
      AND node_result = ''
) AS active;

-- name: WithdrawOperation :one
-- 取消等待调度或等待调度超时未确认撤回时转入停止阶段：保留单调递增序号，重置 phase_attempts 并持久记录 withdraw_reason / withdraw_message。
UPDATE operations
SET phase = 'stop', status = 'running', worker_version = 2, phase_attempts = 0,
    withdraw_reason = sqlc.arg('withdraw_reason'), withdraw_message = sqlc.arg('withdraw_message'),
    node_result = '', node_error = '', waiting_reason = '', waiting_message = '', waiting_since = NULL,
    phase_started_at = now(), started_at = coalesce(started_at, now()), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetOperationWaiting :exec
-- 记录操作正在等待容量的原因（NO_CAPACITY：放置；UNSCHEDULABLE：K8s Pod 调度）；原因为空时清除。waiting_since 在原因不变时保持。
UPDATE operations
SET waiting_since = CASE
        WHEN sqlc.arg('waiting_reason')::text = '' THEN NULL
        WHEN waiting_reason = sqlc.arg('waiting_reason')::text THEN coalesce(waiting_since, now())
        ELSE now() END,
    waiting_reason = sqlc.arg('waiting_reason')::text, waiting_message = sqlc.arg('waiting_message')::text,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('pending', 'running')
  AND (waiting_reason <> sqlc.arg('waiting_reason')::text OR waiting_message <> sqlc.arg('waiting_message')::text);

-- name: RequestOperationCancel :one
-- 请求取消进行中的操作；控制器下一步执行取消。重复请求保留第一次的时间。
UPDATE operations
SET cancel_requested_at = coalesce(cancel_requested_at, now()), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: FinishOperation :one
UPDATE operations
SET status = sqlc.arg('status'), error_code = sqlc.arg('error_code'), error_message = sqlc.arg('error_message'),
    waiting_reason = '', waiting_message = '', waiting_since = NULL,
    started_at = coalesce(started_at, now()), finished_at = now(), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: RecordOperationNodeResult :execrows
-- scope: identity 节点凭隧道身份按操作 ID 与命令序号写回放置在自身上的操作结果。
-- 节点回报指令结果。operation_id 中带有单调递增的 attempts，新旧版本副本均按 o.attempts 严格匹配当前等待阶段这一次发送的结果，
-- 仅在尚未写入结果（o.node_result = ''）时一次性落库以防止后续重放覆写已确认的拒收或成功回执，
-- 并且只接受实例放置在该节点上的操作（平台作用域，按节点限定）。
UPDATE operations o
SET node_result = sqlc.arg('node_result'), node_error = sqlc.arg('node_error'), updated_at = now()
FROM agent_instances i
WHERE o.id = sqlc.arg('id')
  AND o.attempts = sqlc.arg('attempts')
  AND o.status = 'running' AND starts_with(o.phase, 'await_')
  AND o.node_result = ''
  AND i.id = o.instance_id AND i.tenant_id = o.tenant_id AND i.node_id = sqlc.arg('node_id');

-- name: RecordOperationProviderResult :execrows
-- scope: platform 控制面在沙箱平台调用返回后按操作 ID 与命令序号写回结果。
-- API 型 Provider（沙箱平台，M2 U5）回报指令结果：控制面自己调用平台 API 后写入，只接受当前等待阶段这一次发送、尚未写入结果且实例没有节点
-- （平台作用域）。
UPDATE operations o
SET node_result = sqlc.arg('node_result'), node_error = sqlc.arg('node_error'), updated_at = now()
FROM agent_instances i
WHERE o.id = sqlc.arg('id')
  AND o.attempts = sqlc.arg('attempts')
  AND o.status = 'running' AND starts_with(o.phase, 'await_')
  AND o.node_result = ''
  AND i.id = o.instance_id AND i.tenant_id = o.tenant_id AND i.node_id IS NULL;

-- name: GetInstanceAnyState :one
-- 包含已清除的实例：查询操作进度时，清除完成后仍能看到结果。
SELECT * FROM agent_instances WHERE tenant_id = $1 AND id = $2;

-- name: GetInstanceRoute :one
-- scope: platform Gateway 按实例域名中的全局唯一实例 ID 查找路由与访问条件。
-- Gateway 按实例域名查找路由与访问条件（平台作用域，按全局唯一的实例 ID 查询）：所有者在租户中的成员状态、
-- 是否仍是项目成员、租户与项目状态。
SELECT i.id, i.tenant_id, i.project_id, i.owner_id, i.state, i.node_id,
       t.status AS tenant_status,
       p.status AS project_status,
       coalesce(m.status, '')::text AS membership_status,
       (pm.user_id IS NOT NULL)::boolean AS owner_in_project
FROM agent_instances i
JOIN tenants t ON t.id = i.tenant_id
JOIN projects p ON p.tenant_id = i.tenant_id AND p.id = i.project_id
LEFT JOIN memberships m ON m.tenant_id = i.tenant_id AND m.user_id = i.owner_id
LEFT JOIN project_members pm ON pm.tenant_id = i.tenant_id AND pm.project_id = i.project_id AND pm.user_id = i.owner_id
WHERE i.id = $1 AND i.state <> 'purged';

-- name: SetInstanceKeepAwake :one
UPDATE agent_instances SET keep_awake_until = sqlc.narg('keep_awake_until'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstancePinned :one
UPDATE agent_instances SET pinned = sqlc.arg('pinned'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: TouchInstanceActivity :exec
-- 记录实例最近一次被访问的时间（Gateway 的请求与 WebSocket 连接，需求文档 §5.3.1 条件 1）。只前移不后退。
UPDATE agent_instances SET last_active_at = sqlc.arg('at')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND (last_active_at IS NULL OR last_active_at < sqlc.arg('at'));

-- name: ListIdleCandidates :many
-- scope: platform 空闲休眠任务扫描候选实例。
-- 空闲休眠的候选（平台作用域的系统任务，跨租户）：运行中、且最近活跃时间（访问、转为运行、保持唤醒截止中最晚者）
-- 早于 cutoff 的实例。是否真正空闲由调用方按生效策略与实例内活跃度判定。
SELECT * FROM agent_instances
WHERE state = 'running'
  AND GREATEST(coalesce(last_active_at, '-infinity'), state_changed_at, coalesce(keep_awake_until, '-infinity')) < sqlc.arg('cutoff')
AND (sqlc.narg('after_state_changed_at')::timestamptz IS NULL
       OR (state_changed_at, id) > (sqlc.narg('after_state_changed_at'), sqlc.arg('after_id')::text))
ORDER BY state_changed_at, id
LIMIT sqlc.arg('max_rows');

-- name: ResetIdleClock :exec
-- 修改生命周期策略后，从修改时刻重新计算受影响的运行中实例的空闲时长（需求文档 §5.3.1）。为空的条件不过滤。
UPDATE agent_instances SET last_active_at = sqlc.arg('at')
WHERE tenant_id = sqlc.arg('tenant_id') AND state = 'running'
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('target_id')::text IS NULL OR target_id = sqlc.narg('target_id'))
  AND (sqlc.narg('instance_class')::text IS NULL OR instance_class = sqlc.narg('instance_class'))
  AND (sqlc.narg('id')::text IS NULL OR id = sqlc.narg('id'))
  AND (last_active_at IS NULL OR last_active_at < sqlc.arg('at'));

-- name: GetLatestOperation :one
-- 实例最近一次的操作（判断失败是否来自唤醒）。
SELECT * FROM operations WHERE tenant_id = $1 AND instance_id = $2 ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: PinOperationStopGrace :one
-- 首次发送停止指令时固定宽限时间，重试与等待共用同一值。
UPDATE operations SET stop_grace_seconds = coalesce(stop_grace_seconds, sqlc.arg('grace_seconds')::integer)
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING stop_grace_seconds;

-- name: RenameInstance :one
UPDATE agent_instances SET name = sqlc.arg('name'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceSnapshotKey :one
-- 首次 v2 快照时保存实例的快照密钥（被封装）；已有密钥时保持不变，返回当前密钥。
UPDATE agent_instances SET snapshot_key = coalesce(snapshot_key, sqlc.arg('snapshot_key')), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING snapshot_key;

-- name: ListReclaimCandidates :many
-- scope: platform 长期未用回收任务扫描候选实例。
-- 长期未用回收的候选（平台作用域的系统任务，跨租户）：休眠或停止、未钉住，最近活跃时间（访问或创建中较晚者）早于
-- cutoff。是否到期、发哪一次提醒由调用方按生效策略判定。
SELECT * FROM agent_instances
WHERE state IN ('hibernated', 'stopped') AND NOT pinned
  AND GREATEST(coalesce(last_active_at, '-infinity'), created_at) < sqlc.arg('cutoff')
  AND (sqlc.narg('after_id')::text IS NULL OR id > sqlc.narg('after_id'))
ORDER BY id
LIMIT sqlc.arg('max_rows');

-- name: SetReclaimNotice :exec
UPDATE agent_instances
SET reclaim_notice_ref = sqlc.arg('ref'), reclaim_notice_day = sqlc.arg('day'), reclaim_notice_at = sqlc.arg('at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ArchiveInstance :one
-- 回收完成：释放放置，记录回收快照；保留期截止时间在开始回收时按策略写入（SetArchiveExpiry）。
UPDATE agent_instances
SET state = 'archived', node_id = NULL, sandbox_runtime = '', sandbox_image = NULL, sandbox_runtime_version_id = NULL,
    archive_snapshot_id = sqlc.narg('snapshot_id'),
    archive_expires_at = coalesce(archive_expires_at, now() + interval '30 days'), state_changed_at = now(), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetArchiveExpiry :exec
UPDATE agent_instances SET archive_expires_at = sqlc.narg('expires_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstanceArchive :exec
-- 开始恢复归档的实例：不再适用保留期（回收快照保留为普通快照）。
UPDATE agent_instances SET archive_snapshot_id = NULL, archive_expires_at = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListExpiredArchives :many
-- scope: platform 回收任务扫描到期的归档实例。
-- 归档保留期已过的实例，以及已清除但回收快照尚未删除干净的实例（平台作用域的系统任务）。
SELECT * FROM agent_instances
WHERE (state = 'archived' AND archive_expires_at < sqlc.arg('now'))
   OR (state = 'purged' AND archive_snapshot_id IS NOT NULL)
ORDER BY id
LIMIT 500;

-- name: TransferInstance :one
-- 转移所有权：原所有者的 T3 会话在下次启动前清除（与移出项目相同的吊销标记）。
UPDATE agent_instances
SET owner_id = sqlc.arg('owner_id'), session_revoke_version = session_revoke_version + 1, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceRecoveryRuntime :one
-- 显式选定的恢复版本优先于此前排队的升级，避免 Ensure 把恢复镜像换回旧版本。
UPDATE agent_instances SET runtime_version_id = sqlc.arg('runtime_version_id'),
    image = sqlc.arg('image'), pending_runtime_version_id = NULL, updated_at = now()
WHERE agent_instances.tenant_id = sqlc.arg('tenant_id') AND agent_instances.id = sqlc.arg('id')
  AND EXISTS (SELECT 1 FROM instance_recoveries r
              WHERE r.tenant_id = agent_instances.tenant_id AND r.instance_id = agent_instances.id
                AND r.snapshot_id IS NOT NULL)
RETURNING agent_instances.*;

-- name: SetPendingRuntime :one
UPDATE agent_instances SET pending_runtime_version_id = sqlc.narg('runtime_version_id'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ListUnpurgedTenantInstances :many
-- 租户清除：尚未清除的实例。
SELECT * FROM agent_instances WHERE tenant_id = $1 AND state <> 'purged' ORDER BY id;

-- name: ListTenantSnapshotIDs :many
SELECT id FROM snapshots WHERE tenant_id = $1 ORDER BY id;

-- name: SetInstanceNextScheduledRun :exec
-- 记下（或清除）实例内 T3 定时任务的最早下次运行时间（M6 J）。
UPDATE agent_instances SET next_scheduled_run_at = sqlc.narg('at')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListScheduledWakes :many
-- scope: platform 定时唤醒任务跨租户扫描即将到期的休眠实例。
-- 平台作用域：定时任务即将到期的休眠实例（M6 J）。
SELECT tenant_id, id FROM agent_instances
WHERE state = 'hibernated' AND next_scheduled_run_at IS NOT NULL AND next_scheduled_run_at <= sqlc.arg('before')
ORDER BY next_scheduled_run_at, id
LIMIT 100;

-- name: AdvanceInstanceDataGeneration :one
-- 重建无法备份当前数据时换用下一组持久卷（D-079）；与操作进入调度阶段在同一事务中提交，重试不会重复递增。
UPDATE agent_instances SET data_generation = data_generation + 1, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceImage :one
-- 应用待生效的 Runtime 版本与镜像（控制器在下发 Ensure 前，自定义镜像 CI5）：写入解析出的版本与镜像，清除待生效标记。
-- 换上自定义镜像时清除镜像警告（image_warning 只描述回退到标准镜像的原因）。
UPDATE agent_instances
SET runtime_version_id = sqlc.arg('runtime_version_id'), image = sqlc.arg('image'),
    custom_image_id = sqlc.narg('custom_image_id'), custom_image_build_id = sqlc.narg('custom_image_build_id'),
    pending_runtime_version_id = NULL, pending_image = NULL,
    image_warning = CASE WHEN sqlc.narg('custom_image_id')::text IS NULL THEN image_warning END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceImageBuild :one
-- 未放置实例切换到目标架构对应的同镜像构建时更新产物引用，保留尚未就绪的待生效版本与镜像标记。
UPDATE agent_instances
SET image = sqlc.arg('image'), custom_image_build_id = sqlc.narg('custom_image_build_id'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetPendingImage :one
-- 记录（或清除）待生效的镜像变更：{"custom_image_id": "cim_…"} 或 {"custom_image_id": null}（换回标准镜像）。
-- 记录换到自定义镜像的变更时清除镜像警告。
UPDATE agent_instances SET pending_image = sqlc.narg('pending_image'),
    image_warning = CASE WHEN sqlc.narg('pending_image')::jsonb ->> 'custom_image_id' IS NULL THEN image_warning END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceImageWarning :one
-- 保存实例最近一次镜像警告（custom_image_unavailable，与 instance.warning 事件同一事务）。
UPDATE agent_instances SET image_warning = sqlc.arg('image_warning'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: GetNodeArch :one
SELECT arch FROM target_nodes WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant()) AND id = sqlc.arg('id');

-- name: GetNodeArchAndCluster :one
SELECT arch, cluster FROM target_nodes WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant()) AND id = sqlc.arg('id');

-- name: ListTargetNodeArches :many
-- 指定机器上节点的架构（含已授权资源池节点，创建使用自定义镜像的实例时选择构建平台）。
SELECT DISTINCT arch FROM target_nodes WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant()) AND target_id = sqlc.arg('target_id') AND arch <> '';

-- name: ListTargetNodesArchAndCluster :many
-- 指定机器上节点的架构与集群成员详情（兼容已授权资源池节点与混合架构 K8s 集群）。
SELECT arch, cluster FROM target_nodes WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant()) AND target_id = sqlc.arg('target_id');

-- name: GetImageBuildPlatform :one
SELECT platform FROM custom_image_builds WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListInstanceOperationsPage :many
-- 实例的操作记录，最新的在前，按 (created_at, id) 倒序游标分页。
SELECT * FROM operations
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: ListTenantOperationsPage :many
-- 租户的操作记录列表（GET /operations），最新的在前，按 (created_at, id) 倒序游标分页；附带实例名称。
-- project_ids 非空时限制在指定项目集合内（项目管理员）。
SELECT o.*, i.name AS instance_name
FROM operations o
JOIN agent_instances i ON i.tenant_id = o.tenant_id AND i.id = o.instance_id
WHERE o.tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('status')::text IS NULL OR o.status = sqlc.narg('status'))
  AND (sqlc.narg('project_id')::text IS NULL OR o.project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('project_ids')::text[] IS NULL OR o.project_id = ANY(sqlc.narg('project_ids')::text[]))
  AND (sqlc.narg('actor_type')::text IS NULL OR o.actor_type = sqlc.narg('actor_type'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (o.created_at, o.id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY o.created_at DESC, o.id DESC
LIMIT sqlc.arg('page_limit');

-- name: SetInstanceAgentVersions :one
-- 成员为自己的实例选择的 Agent 版本（第 249 项，{"claude-code": "2.1.300"}）。
UPDATE agent_instances SET agent_versions = sqlc.arg('agent_versions'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: RecordWakeSample :exec
-- 成功的唤醒操作记录唤醒方式（6.13 W2），与结束操作在同一事务中写入。只有创建时已记录 target_id 的操作（本版本创建，
-- 从一开始就记录容量等待）才记录，且目标须与创建时相同：旧版本创建的唤醒可能等待过容量却没有记录，不作为样本。
UPDATE operations
SET wake_kind = sqlc.arg('wake_kind')::text, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND type = 'wake'
  AND target_id IS NOT NULL AND target_id = sqlc.arg('target_id')::text;

-- name: ListWakeSamples :many
-- 一组目标上最近的唤醒耗时样本：每个目标与唤醒方式最多 5 条，按完成时间倒序（每组沿部分索引取满即停）；只取成功、未等待
-- 容量（capacity_waited 由触发器 og_operation_capacity_waited 锁存）、目标与方式都已记录的唤醒；耗时为
-- finished_at - created_at（微秒，保留 PostgreSQL 精度，转秒时统一向上取整）。
SELECT g.tid::text AS target_id, k.kind::text AS wake_kind, s.duration_us::bigint AS duration_us
FROM unnest(sqlc.arg('target_ids')::text[]) AS g(tid)
CROSS JOIN unnest(ARRAY['warm', 'cold']::text[]) AS k(kind)
CROSS JOIN LATERAL (
    SELECT (extract(epoch FROM o.finished_at - o.created_at) * 1000000)::bigint AS duration_us
    FROM operations o
    WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.target_id = g.tid AND o.wake_kind = k.kind
      AND o.type = 'wake' AND o.status = 'succeeded' AND o.capacity_waited = false
      AND o.finished_at IS NOT NULL AND o.finished_at >= o.created_at
    ORDER BY o.finished_at DESC
    LIMIT 5
) s
ORDER BY g.tid, k.kind;
