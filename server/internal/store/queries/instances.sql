-- name: LockTenantInstances :exec
-- 同一租户内创建 / 启动实例时串行化配额检查（事务级 advisory lock，事务结束自动释放）。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.instances:' || sqlc.arg('tenant_id')::text, 0));

-- name: LockPoolTargets :exec
-- 跨租户调度到平台资源池时按目标串行化容量计算；按目标 ID 排序加锁避免死锁。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.pool:' || t, 0))
FROM unnest(sqlc.arg('target_ids')::text[]) AS t ORDER BY t;

-- name: InstanceUsage :one
-- 排除平台/自定义镜像验证临时实例（runtime_verifications），避免跳过配额创建的验证实例挤占指定所有者/项目/租户的业务配额；
-- 基础设施节点/目标容量核算由 TargetAllocation / NodeAllocation 独立统计，不受此处影响。
SELECT
    count(*) FILTER (WHERE i.state = ANY(sqlc.arg('counted_states')::text[]))::bigint AS tenant_instances,
    count(*) FILTER (WHERE i.state = ANY(sqlc.arg('running_states')::text[]))::bigint AS tenant_running,
    coalesce(sum(i.cpu_millis) FILTER (WHERE i.state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS tenant_cpu_millis,
    coalesce(sum(i.memory_bytes) FILTER (WHERE i.state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS tenant_memory_bytes,
    coalesce(sum(i.disk_bytes) FILTER (WHERE i.state = ANY(sqlc.arg('counted_states')::text[])), 0)::bigint AS tenant_disk_bytes,
    count(*) FILTER (WHERE i.project_id = sqlc.arg('project_id') AND i.state = ANY(sqlc.arg('counted_states')::text[]))::bigint AS project_instances,
    count(*) FILTER (WHERE i.project_id = sqlc.arg('project_id') AND i.state = ANY(sqlc.arg('running_states')::text[]))::bigint AS project_running,
    coalesce(sum(i.cpu_millis) FILTER (WHERE i.project_id = sqlc.arg('project_id') AND i.state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS project_cpu_millis,
    coalesce(sum(i.memory_bytes) FILTER (WHERE i.project_id = sqlc.arg('project_id') AND i.state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS project_memory_bytes,
    coalesce(sum(i.disk_bytes) FILTER (WHERE i.project_id = sqlc.arg('project_id') AND i.state = ANY(sqlc.arg('counted_states')::text[])), 0)::bigint AS project_disk_bytes,
    count(*) FILTER (WHERE i.owner_id = sqlc.arg('owner_id') AND i.state = ANY(sqlc.arg('counted_states')::text[]))::bigint AS member_instances,
    count(*) FILTER (WHERE i.owner_id = sqlc.arg('owner_id') AND i.state = ANY(sqlc.arg('running_states')::text[]))::bigint AS member_running,
    coalesce(sum(i.cpu_millis) FILTER (WHERE i.owner_id = sqlc.arg('owner_id') AND i.state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS member_cpu_millis,
    coalesce(sum(i.memory_bytes) FILTER (WHERE i.owner_id = sqlc.arg('owner_id') AND i.state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS member_memory_bytes,
    coalesce(sum(i.disk_bytes) FILTER (WHERE i.owner_id = sqlc.arg('owner_id') AND i.state = ANY(sqlc.arg('counted_states')::text[])), 0)::bigint AS member_disk_bytes
FROM agent_instances i
WHERE i.tenant_id = sqlc.arg('tenant_id')
  AND i.state <> 'purged'
  AND NOT EXISTS (
      SELECT 1 FROM runtime_verifications rv
      WHERE rv.tenant_id = i.tenant_id
        AND rv.instance_id = i.id
  );

-- name: CreateInstance :one
INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, target_id, instance_class,
                             cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level,
                             custom_image_id, custom_image_build_id)
VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7, $8, $9, $10, $11, $12, $13, sqlc.narg('custom_image_id'), sqlc.narg('custom_image_build_id'))
RETURNING *;

-- name: GetInstance :one
SELECT * FROM agent_instances WHERE tenant_id = $1 AND id = $2 AND state <> 'purged';

-- name: GetInstanceByOperation :one
SELECT i.*
FROM operations o
JOIN agent_instances i
  ON i.tenant_id = o.tenant_id AND i.id = o.instance_id
WHERE o.tenant_id = sqlc.arg('tenant_id')
  AND o.id = sqlc.arg('operation_id')
  AND i.state <> 'purged';

-- name: ListInstancesByIDs :many
SELECT * FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]) AND state <> 'purged';

-- name: ListInstanceRecoveriesByIDs :many
SELECT instance_id FROM instance_recoveries
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = ANY(sqlc.arg('instance_ids')::text[]);

-- name: ListActiveOperationsByIDs :many
SELECT DISTINCT instance_id FROM operations
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = ANY(sqlc.arg('instance_ids')::text[])
  AND status IN ('pending', 'running');

-- name: GetInstanceForShare :one
-- 创建实例分享时对实例行加共享锁，与实例所有权变更及停机清理串行化。
SELECT * FROM agent_instances WHERE tenant_id = $1 AND id = $2 AND state <> 'purged' FOR SHARE;

-- name: ListInstanceNamesByIDs :many
SELECT id, name FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]) AND state <> 'purged';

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
SELECT i.* FROM agent_instances i
WHERE i.tenant_id = sqlc.arg('tenant_id')
  AND i.state <> 'purged'
  AND i.data_class = 'durable'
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
WHERE (tenant_id = sqlc.arg('tenant_id') OR sqlc.arg('tenant_id')::text = app_pool_tenant()) AND node_id = sqlc.arg('node_id')
  AND desired_state = 'running'
  AND state NOT IN ('hibernated', 'stopped', 'failed', 'archived', 'purged', 'delete_pending', 'deleting')
ORDER BY created_at, id
FOR UPDATE;

-- name: CountProjectInstances :one
SELECT count(*) FROM agent_instances WHERE tenant_id = $1 AND project_id = $2 AND state <> 'purged';

-- name: ListSchedulableNodes :many
-- 调度候选：指定目标下的节点及其已取得容量的实例之和（按 (node_id, instance_id) 去重合并
-- agent_instances 与 node_migration_leases WHERE finished_at IS NULL AND NOT compute_released）。
WITH candidate_nodes AS MATERIALIZED (
    SELECT n.*
    FROM target_nodes n
    WHERE n.tenant_id = sqlc.arg('tenant_id')
      AND n.target_id = ANY(sqlc.arg('target_ids')::text[])
      AND n.firewall_healthy
      AND EXISTS (SELECT 1 FROM execution_targets bt WHERE bt.tenant_id = n.tenant_id AND bt.id = n.target_id AND bt.role = 'instances')
      -- 模式 B 集群凭据不健康时不调度新实例。
      AND NOT EXISTS (
          SELECT 1 FROM execution_targets t
          WHERE t.tenant_id = n.tenant_id AND t.id = n.target_id AND t.access_mode = 'api'
            AND NOT EXISTS (SELECT 1 FROM target_k8s_credentials c WHERE c.tenant_id = t.tenant_id AND c.target_id = t.id AND c.healthy))
),
scheduling_ops AS (
    SELECT o.instance_id
    FROM operations o
    WHERE o.tenant_id = sqlc.arg('tenant_id')
      AND o.status IN ('pending', 'running')
      AND o.type IN ('create', 'retry', 'start', 'wake')
      AND o.phase IN ('', 'schedule')
),
claimed AS (
    SELECT i.node_id, i.cpu_millis, i.memory_bytes
    FROM candidate_nodes cn
    JOIN agent_instances i
      ON i.tenant_id = sqlc.arg('tenant_id')
     AND i.node_id = cn.id
     AND i.state = ANY(sqlc.arg('running_states')::text[])
    WHERE NOT (i.id = ANY (SELECT so.instance_id FROM scheduling_ops so))
    UNION ALL
    SELECT lc.node_id, lc.cpu_millis, lc.memory_bytes
    FROM (
        SELECT DISTINCT ON (l.node_id, l.instance_id)
               l.node_id, i.cpu_millis, i.memory_bytes
        FROM candidate_nodes cn
        JOIN node_migration_leases l
          ON l.tenant_id = sqlc.arg('tenant_id')
         AND l.node_id = cn.id
         AND l.finished_at IS NULL
         AND NOT l.compute_released
        JOIN agent_instances i
          ON i.tenant_id = sqlc.arg('tenant_id')
         AND i.id = l.instance_id
        WHERE NOT (
            i.node_id IS NOT NULL
            AND i.node_id = l.node_id
            AND coalesce(i.state = ANY(sqlc.arg('running_states')::text[]), false)
            AND NOT (i.id = ANY (SELECT so.instance_id FROM scheduling_ops so))
        )
        ORDER BY l.node_id, l.instance_id, l.id
    ) lc
),
alloc AS (
    SELECT c.node_id,
           sum(c.cpu_millis)::bigint AS cpu_millis,
           sum(c.memory_bytes)::bigint AS memory_bytes
    FROM claimed c
    GROUP BY c.node_id
)
SELECT n.*,
       coalesce(alloc.cpu_millis, 0)::bigint AS allocated_cpu_millis,
       coalesce(alloc.memory_bytes, 0)::bigint AS allocated_memory_bytes
FROM candidate_nodes n
LEFT JOIN alloc ON alloc.node_id = n.id
ORDER BY n.created_at, n.id;

-- name: ListSchedulablePoolNodes :many
-- 跨租户汇总资源池节点已占容量（app_pool_node_claimed）；调用方须先对 target_ids 加咨询锁。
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
WITH placed_node AS MATERIALIZED (
    SELECT n.*
    FROM agent_instances me
    JOIN target_nodes n
      ON (n.tenant_id = me.tenant_id OR n.tenant_id = app_pool_tenant())
     AND n.id = me.node_id
     AND n.target_id = me.target_id
    WHERE me.tenant_id = sqlc.arg('tenant_id')
      AND me.id = sqlc.arg('instance_id')
),
pool_alloc AS (
    SELECT p.id AS node_id, a.cpu_millis, a.memory_bytes
    FROM (SELECT pn.id FROM placed_node pn WHERE pn.tenant_id = app_pool_tenant()) p
    CROSS JOIN LATERAL app_pool_node_claimed(p.id, sqlc.arg('running_states')::text[]) a
),
tenant_node AS (
    SELECT pn.id
    FROM placed_node pn
    WHERE pn.tenant_id <> app_pool_tenant()
),
scheduling_ops AS (
    SELECT o.instance_id
    FROM operations o
    WHERE o.tenant_id = sqlc.arg('tenant_id')
      AND o.status IN ('pending', 'running')
      AND o.type IN ('create', 'retry', 'start', 'wake')
      AND o.phase IN ('', 'schedule')
),
tenant_claimed AS (
    SELECT i.node_id, i.cpu_millis, i.memory_bytes
    FROM tenant_node tn
    JOIN agent_instances i
      ON i.tenant_id = sqlc.arg('tenant_id')
     AND i.node_id = tn.id
     AND i.state = ANY(sqlc.arg('running_states')::text[])
    WHERE NOT (i.id = ANY (SELECT so.instance_id FROM scheduling_ops so))
    UNION ALL
    SELECT lc.node_id, lc.cpu_millis, lc.memory_bytes
    FROM (
        SELECT DISTINCT ON (l.node_id, l.instance_id)
               l.node_id, i.cpu_millis, i.memory_bytes
        FROM tenant_node tn
        JOIN node_migration_leases l
          ON l.tenant_id = sqlc.arg('tenant_id')
         AND l.node_id = tn.id
         AND l.finished_at IS NULL
         AND NOT l.compute_released
        JOIN agent_instances i
          ON i.tenant_id = sqlc.arg('tenant_id')
         AND i.id = l.instance_id
        WHERE NOT (
            i.node_id IS NOT NULL
            AND i.node_id = l.node_id
            AND coalesce(i.state = ANY(sqlc.arg('running_states')::text[]), false)
            AND NOT (i.id = ANY (SELECT so.instance_id FROM scheduling_ops so))
        )
        ORDER BY l.node_id, l.instance_id, l.id
    ) lc
),
tenant_alloc AS (
    SELECT c.node_id,
           sum(c.cpu_millis)::bigint AS cpu_millis,
           sum(c.memory_bytes)::bigint AS memory_bytes
    FROM tenant_claimed c
    GROUP BY c.node_id
)
SELECT n.*,
       coalesce(CASE WHEN n.tenant_id = app_pool_tenant() THEN pool_alloc.cpu_millis ELSE tenant_alloc.cpu_millis END, 0)::bigint AS allocated_cpu_millis,
       coalesce(CASE WHEN n.tenant_id = app_pool_tenant() THEN pool_alloc.memory_bytes ELSE tenant_alloc.memory_bytes END, 0)::bigint AS allocated_memory_bytes
FROM placed_node n
LEFT JOIN pool_alloc ON n.tenant_id = app_pool_tenant() AND pool_alloc.node_id = n.id
LEFT JOIN tenant_alloc ON n.tenant_id <> app_pool_tenant() AND tenant_alloc.node_id = n.id;

-- name: RecordInstanceActualState :execrows
-- 节点只能更新放置在自身上的实例，防止跨节点改写。
-- 统一异常恢复谓词 needs_recovery(s, d) := (s = 'stopped' OR (s = 'running' AND d = 'identity_missing'))。
UPDATE agent_instances
SET actual_state = sqlc.arg('actual_state'),
    actual_detail = sqlc.arg('actual_detail'),
    actual_state_changed_at = CASE
        WHEN actual_state IS DISTINCT FROM sqlc.arg('actual_state')
          OR ((actual_detail = 'identity_missing') IS DISTINCT FROM (sqlc.arg('actual_detail') = 'identity_missing'))
        THEN sqlc.arg('observed_at')
        ELSE actual_state_changed_at
    END,
    node_recovery_attempts = CASE
        WHEN actual_state = 'running'
         AND actual_detail <> 'identity_missing'
         AND sqlc.arg('actual_state') = 'running'
         AND sqlc.arg('actual_detail') <> 'identity_missing'
         AND node_recovery_attempts > 0
         AND actual_state_changed_at <= sqlc.arg('stable_before')
        THEN 0
        ELSE node_recovery_attempts
    END,
    node_recovery_not_before = CASE
        WHEN NOT (actual_state = 'stopped' OR (actual_state = 'running' AND actual_detail = 'identity_missing'))
         AND (sqlc.arg('actual_state') = 'stopped' OR (sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') = 'identity_missing'))
        THEN sqlc.arg('observed_at') + make_interval(secs => LEAST(
            sqlc.arg('recovery_max_seconds')::double precision,
            sqlc.arg('recovery_base_seconds')::double precision *
                power(2::double precision, LEAST(node_recovery_attempts, 30))
        ))
        WHEN (sqlc.arg('actual_state') = 'stopped' OR (sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') = 'identity_missing'))
        THEN COALESCE(
            node_recovery_not_before,
            sqlc.arg('observed_at') + make_interval(secs => LEAST(
                sqlc.arg('recovery_max_seconds')::double precision,
                sqlc.arg('recovery_base_seconds')::double precision *
                    power(2::double precision, LEAST(node_recovery_attempts, 30))
            ))
        )
        WHEN sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') <> 'identity_missing' THEN NULL
        WHEN actual_state IS DISTINCT FROM sqlc.arg('actual_state') THEN NULL
        ELSE node_recovery_not_before
    END,
    updated_at = sqlc.arg('observed_at')
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND node_id = sqlc.arg('node_id')
  AND (
      actual_state IS DISTINCT FROM sqlc.arg('actual_state')
      OR actual_detail IS DISTINCT FROM sqlc.arg('actual_detail')
      OR ((sqlc.arg('actual_state') = 'stopped'
           OR (sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') = 'identity_missing'))
          AND node_recovery_not_before IS NULL)
      OR (actual_state = 'running'
          AND actual_detail <> 'identity_missing'
          AND sqlc.arg('actual_state') = 'running'
          AND sqlc.arg('actual_detail') <> 'identity_missing'
          AND node_recovery_attempts > 0
          AND actual_state_changed_at <= sqlc.arg('stable_before'))
  );

-- name: RecordPoolNodeInstanceActualState :execrows
-- scope: platform 共享池节点上报单个实例状态时按节点归属一次性更新，避免遍历池节点上的全部租户。
-- 节点只能更新放置在自身上的实例，且校验目标节点属于平台资源池，防止跨节点或跨租户改写。
UPDATE agent_instances i
SET actual_state = sqlc.arg('actual_state'),
    actual_detail = sqlc.arg('actual_detail'),
    actual_state_changed_at = CASE
        WHEN i.actual_state IS DISTINCT FROM sqlc.arg('actual_state')
          OR ((i.actual_detail = 'identity_missing') IS DISTINCT FROM (sqlc.arg('actual_detail') = 'identity_missing'))
        THEN sqlc.arg('observed_at')
        ELSE i.actual_state_changed_at
    END,
    node_recovery_attempts = CASE
        WHEN i.actual_state = 'running'
         AND i.actual_detail <> 'identity_missing'
         AND sqlc.arg('actual_state') = 'running'
         AND sqlc.arg('actual_detail') <> 'identity_missing'
         AND i.node_recovery_attempts > 0
         AND i.actual_state_changed_at <= sqlc.arg('stable_before')
        THEN 0
        ELSE i.node_recovery_attempts
    END,
    node_recovery_not_before = CASE
        WHEN NOT (i.actual_state = 'stopped' OR (i.actual_state = 'running' AND i.actual_detail = 'identity_missing'))
         AND (sqlc.arg('actual_state') = 'stopped' OR (sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') = 'identity_missing'))
        THEN sqlc.arg('observed_at') + make_interval(secs => LEAST(
            sqlc.arg('recovery_max_seconds')::double precision,
            sqlc.arg('recovery_base_seconds')::double precision *
                power(2::double precision, LEAST(i.node_recovery_attempts, 30))
        ))
        WHEN (sqlc.arg('actual_state') = 'stopped' OR (sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') = 'identity_missing'))
        THEN COALESCE(
            i.node_recovery_not_before,
            sqlc.arg('observed_at') + make_interval(secs => LEAST(
                sqlc.arg('recovery_max_seconds')::double precision,
                sqlc.arg('recovery_base_seconds')::double precision *
                    power(2::double precision, LEAST(i.node_recovery_attempts, 30))
            ))
        )
        WHEN sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') <> 'identity_missing' THEN NULL
        WHEN i.actual_state IS DISTINCT FROM sqlc.arg('actual_state') THEN NULL
        ELSE i.node_recovery_not_before
    END,
    updated_at = sqlc.arg('observed_at')
WHERE i.id = sqlc.arg('id')
  AND i.node_id = sqlc.arg('node_id')::text
  AND EXISTS (
      SELECT 1 FROM target_nodes n
      WHERE n.id = sqlc.arg('node_id')::text AND n.tenant_id = app_pool_tenant()
  )
  AND (
      i.actual_state IS DISTINCT FROM sqlc.arg('actual_state')
      OR i.actual_detail IS DISTINCT FROM sqlc.arg('actual_detail')
      OR ((sqlc.arg('actual_state') = 'stopped'
           OR (sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') = 'identity_missing'))
          AND i.node_recovery_not_before IS NULL)
      OR (i.actual_state = 'running'
          AND i.actual_detail <> 'identity_missing'
          AND sqlc.arg('actual_state') = 'running'
          AND sqlc.arg('actual_detail') <> 'identity_missing'
          AND i.node_recovery_attempts > 0
          AND i.actual_state_changed_at <= sqlc.arg('stable_before'))
  );

-- name: RecordTenantNodeInstancesActualStateBatch :execrows
-- 租户专属节点对账时批量更新本节点上该租户实例的实际状态，保留租户与节点双重归属校验。
WITH batch AS (
    SELECT unnest(sqlc.arg('ids')::text[]) AS instance_id,
           unnest(sqlc.arg('actual_states')::text[]) AS actual_state,
           unnest(sqlc.arg('actual_details')::text[]) AS actual_detail
)
UPDATE agent_instances i
SET actual_state = u.actual_state,
    actual_detail = u.actual_detail,
    actual_state_changed_at = CASE
        WHEN i.actual_state IS DISTINCT FROM u.actual_state
          OR ((i.actual_detail = 'identity_missing') IS DISTINCT FROM (u.actual_detail = 'identity_missing'))
        THEN sqlc.arg('observed_at')
        ELSE i.actual_state_changed_at
    END,
    node_recovery_attempts = CASE
        WHEN i.actual_state = 'running'
         AND i.actual_detail <> 'identity_missing'
         AND u.actual_state = 'running'
         AND u.actual_detail <> 'identity_missing'
         AND i.node_recovery_attempts > 0
         AND i.actual_state_changed_at <= sqlc.arg('stable_before')
        THEN 0
        ELSE i.node_recovery_attempts
    END,
    node_recovery_not_before = CASE
        WHEN NOT (i.actual_state = 'stopped' OR (i.actual_state = 'running' AND i.actual_detail = 'identity_missing'))
         AND (u.actual_state = 'stopped' OR (u.actual_state = 'running' AND u.actual_detail = 'identity_missing'))
        THEN sqlc.arg('observed_at') + make_interval(secs => LEAST(
            sqlc.arg('recovery_max_seconds')::double precision,
            sqlc.arg('recovery_base_seconds')::double precision *
                power(2::double precision, LEAST(i.node_recovery_attempts, 30))
        ))
        WHEN (u.actual_state = 'stopped' OR (u.actual_state = 'running' AND u.actual_detail = 'identity_missing'))
        THEN COALESCE(
            i.node_recovery_not_before,
            sqlc.arg('observed_at') + make_interval(secs => LEAST(
                sqlc.arg('recovery_max_seconds')::double precision,
                sqlc.arg('recovery_base_seconds')::double precision *
                    power(2::double precision, LEAST(i.node_recovery_attempts, 30))
            ))
        )
        WHEN u.actual_state = 'running' AND u.actual_detail <> 'identity_missing' THEN NULL
        WHEN i.actual_state IS DISTINCT FROM u.actual_state THEN NULL
        ELSE i.node_recovery_not_before
    END,
    updated_at = sqlc.arg('observed_at')
FROM batch u
WHERE i.tenant_id = sqlc.arg('tenant_id')
  AND i.id = u.instance_id
  AND i.node_id = sqlc.arg('node_id')::text
  AND (
      i.actual_state IS DISTINCT FROM u.actual_state
      OR i.actual_detail IS DISTINCT FROM u.actual_detail
      OR ((u.actual_state = 'stopped'
           OR (u.actual_state = 'running' AND u.actual_detail = 'identity_missing'))
          AND i.node_recovery_not_before IS NULL)
      OR (i.actual_state = 'running'
          AND i.actual_detail <> 'identity_missing'
          AND u.actual_state = 'running'
          AND u.actual_detail <> 'identity_missing'
          AND i.node_recovery_attempts > 0
          AND i.actual_state_changed_at <= sqlc.arg('stable_before'))
  );

-- name: RecordPoolNodeInstancesActualStateBatch :execrows
-- scope: platform 共享池节点对账时通过 UNNEST 一次性批量更新本节点全部租户实例的实际状态，消除 O(T*I) 查询风暴。
WITH batch AS (
    SELECT unnest(sqlc.arg('ids')::text[]) AS instance_id,
           unnest(sqlc.arg('actual_states')::text[]) AS actual_state,
           unnest(sqlc.arg('actual_details')::text[]) AS actual_detail
)
UPDATE agent_instances i
SET actual_state = u.actual_state,
    actual_detail = u.actual_detail,
    actual_state_changed_at = CASE
        WHEN i.actual_state IS DISTINCT FROM u.actual_state
          OR ((i.actual_detail = 'identity_missing') IS DISTINCT FROM (u.actual_detail = 'identity_missing'))
        THEN sqlc.arg('observed_at')
        ELSE i.actual_state_changed_at
    END,
    node_recovery_attempts = CASE
        WHEN i.actual_state = 'running'
         AND i.actual_detail <> 'identity_missing'
         AND u.actual_state = 'running'
         AND u.actual_detail <> 'identity_missing'
         AND i.node_recovery_attempts > 0
         AND i.actual_state_changed_at <= sqlc.arg('stable_before')
        THEN 0
        ELSE i.node_recovery_attempts
    END,
    node_recovery_not_before = CASE
        WHEN NOT (i.actual_state = 'stopped' OR (i.actual_state = 'running' AND i.actual_detail = 'identity_missing'))
         AND (u.actual_state = 'stopped' OR (u.actual_state = 'running' AND u.actual_detail = 'identity_missing'))
        THEN sqlc.arg('observed_at') + make_interval(secs => LEAST(
            sqlc.arg('recovery_max_seconds')::double precision,
            sqlc.arg('recovery_base_seconds')::double precision *
                power(2::double precision, LEAST(i.node_recovery_attempts, 30))
        ))
        WHEN (u.actual_state = 'stopped' OR (u.actual_state = 'running' AND u.actual_detail = 'identity_missing'))
        THEN COALESCE(
            i.node_recovery_not_before,
            sqlc.arg('observed_at') + make_interval(secs => LEAST(
                sqlc.arg('recovery_max_seconds')::double precision,
                sqlc.arg('recovery_base_seconds')::double precision *
                    power(2::double precision, LEAST(i.node_recovery_attempts, 30))
            ))
        )
        WHEN u.actual_state = 'running' AND u.actual_detail <> 'identity_missing' THEN NULL
        WHEN i.actual_state IS DISTINCT FROM u.actual_state THEN NULL
        ELSE i.node_recovery_not_before
    END,
    updated_at = sqlc.arg('observed_at')
FROM batch u
WHERE i.id = u.instance_id
  AND i.node_id = sqlc.arg('node_id')::text
  AND EXISTS (
      SELECT 1 FROM target_nodes n
      WHERE n.id = sqlc.arg('node_id')::text AND n.tenant_id = app_pool_tenant()
  )
  AND (
      i.actual_state IS DISTINCT FROM u.actual_state
      OR i.actual_detail IS DISTINCT FROM u.actual_detail
      OR ((u.actual_state = 'stopped'
           OR (u.actual_state = 'running' AND u.actual_detail = 'identity_missing'))
          AND i.node_recovery_not_before IS NULL)
      OR (i.actual_state = 'running'
          AND i.actual_detail <> 'identity_missing'
          AND u.actual_state = 'running'
          AND u.actual_detail <> 'identity_missing'
          AND i.node_recovery_attempts > 0
          AND i.actual_state_changed_at <= sqlc.arg('stable_before'))
  );

-- name: MarkUnreportedInstancesMissing :exec
UPDATE agent_instances
SET actual_state = 'missing', actual_detail = '', actual_state_changed_at = sqlc.arg('observed_at'),
    node_recovery_not_before = NULL, updated_at = sqlc.arg('observed_at')
WHERE tenant_id = sqlc.arg('tenant_id')
  AND node_id = sqlc.arg('node_id')
  AND NOT (id = ANY(sqlc.arg('reported_ids')::text[]))
  AND actual_state <> 'missing';

-- name: MarkPoolNodeUnreportedInstancesMissing :exec
-- scope: platform 共享池节点对账时一次性将本节点未上报实例标记为 missing，避免按租户循环。
UPDATE agent_instances i
SET actual_state = 'missing', actual_detail = '', actual_state_changed_at = sqlc.arg('observed_at'),
    node_recovery_not_before = NULL, updated_at = sqlc.arg('observed_at')
WHERE i.node_id = sqlc.arg('node_id')::text
  AND EXISTS (
      SELECT 1 FROM target_nodes n
      WHERE n.id = sqlc.arg('node_id')::text AND n.tenant_id = app_pool_tenant()
  )
  AND NOT (i.id = ANY(sqlc.arg('reported_ids')::text[]))
  AND i.actual_state <> 'missing';

-- name: RecordNodeInstanceActualState :one
-- scope: platform 节点上报单个实例状态时合并节点存在性校验与归属更新为单条原子 SQL（支持资源池与租户专属节点）。
WITH node AS (
    SELECT id, tenant_id FROM target_nodes WHERE id = sqlc.arg('node_id')::text
),
updated AS (
    UPDATE agent_instances i
    SET actual_state = sqlc.arg('actual_state'),
        actual_detail = sqlc.arg('actual_detail'),
        actual_state_changed_at = CASE
            WHEN i.actual_state IS DISTINCT FROM sqlc.arg('actual_state')
              OR ((i.actual_detail = 'identity_missing') IS DISTINCT FROM (sqlc.arg('actual_detail') = 'identity_missing'))
            THEN sqlc.arg('observed_at')
            ELSE i.actual_state_changed_at
        END,
        node_recovery_attempts = CASE
            WHEN i.actual_state = 'running'
             AND i.actual_detail <> 'identity_missing'
             AND sqlc.arg('actual_state') = 'running'
             AND sqlc.arg('actual_detail') <> 'identity_missing'
             AND i.node_recovery_attempts > 0
             AND i.actual_state_changed_at <= sqlc.arg('stable_before')
            THEN 0
            ELSE i.node_recovery_attempts
        END,
        node_recovery_not_before = CASE
            WHEN NOT (i.actual_state = 'stopped' OR (i.actual_state = 'running' AND i.actual_detail = 'identity_missing'))
             AND (sqlc.arg('actual_state') = 'stopped' OR (sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') = 'identity_missing'))
            THEN sqlc.arg('observed_at') + make_interval(secs => LEAST(
                sqlc.arg('recovery_max_seconds')::double precision,
                sqlc.arg('recovery_base_seconds')::double precision *
                    power(2::double precision, LEAST(i.node_recovery_attempts, 30))
            ))
            WHEN (sqlc.arg('actual_state') = 'stopped' OR (sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') = 'identity_missing'))
            THEN COALESCE(
                i.node_recovery_not_before,
                sqlc.arg('observed_at') + make_interval(secs => LEAST(
                    sqlc.arg('recovery_max_seconds')::double precision,
                    sqlc.arg('recovery_base_seconds')::double precision *
                        power(2::double precision, LEAST(i.node_recovery_attempts, 30))
                ))
            )
            WHEN sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') <> 'identity_missing' THEN NULL
            WHEN i.actual_state IS DISTINCT FROM sqlc.arg('actual_state') THEN NULL
            ELSE i.node_recovery_not_before
        END,
        updated_at = sqlc.arg('observed_at')
    FROM node n
    WHERE sqlc.arg('id')::text <> ''
      AND i.id = sqlc.arg('id')::text
      AND i.node_id = n.id
      AND (n.tenant_id = app_pool_tenant() OR i.tenant_id = n.tenant_id)
      AND (
          i.actual_state IS DISTINCT FROM sqlc.arg('actual_state')
          OR i.actual_detail IS DISTINCT FROM sqlc.arg('actual_detail')
          OR ((sqlc.arg('actual_state') = 'stopped'
               OR (sqlc.arg('actual_state') = 'running' AND sqlc.arg('actual_detail') = 'identity_missing'))
              AND i.node_recovery_not_before IS NULL)
          OR (i.actual_state = 'running'
              AND i.actual_detail <> 'identity_missing'
              AND sqlc.arg('actual_state') = 'running'
              AND sqlc.arg('actual_detail') <> 'identity_missing'
              AND i.node_recovery_attempts > 0
              AND i.actual_state_changed_at <= sqlc.arg('stable_before'))
      )
    RETURNING 1
)
SELECT EXISTS(SELECT 1 FROM node)::boolean AS node_exists;

-- name: ReconcileNodeInstances :one
-- scope: platform 节点对账时合并节点校验、批量状态更新与未上报实例 missing 标记为单条原子 SQL（支持资源池与租户专属节点）。
WITH node AS (
    SELECT id, tenant_id, firewall_healthy
    FROM target_nodes
    WHERE id = sqlc.arg('node_id')::text
),
batch AS (
    SELECT unnest(sqlc.arg('ids')::text[]) AS instance_id,
           unnest(sqlc.arg('actual_states')::text[]) AS actual_state,
           unnest(sqlc.arg('actual_details')::text[]) AS actual_detail
),
updated AS (
    UPDATE agent_instances i
    SET actual_state = u.actual_state,
        actual_detail = u.actual_detail,
        actual_state_changed_at = CASE
            WHEN i.actual_state IS DISTINCT FROM u.actual_state
              OR ((i.actual_detail = 'identity_missing') IS DISTINCT FROM (u.actual_detail = 'identity_missing'))
            THEN sqlc.arg('observed_at')
            ELSE i.actual_state_changed_at
        END,
        node_recovery_attempts = CASE
            WHEN i.actual_state = 'running'
             AND i.actual_detail <> 'identity_missing'
             AND u.actual_state = 'running'
             AND u.actual_detail <> 'identity_missing'
             AND i.node_recovery_attempts > 0
             AND i.actual_state_changed_at <= sqlc.arg('stable_before')
            THEN 0
            ELSE i.node_recovery_attempts
        END,
        node_recovery_not_before = CASE
            WHEN NOT (i.actual_state = 'stopped' OR (i.actual_state = 'running' AND i.actual_detail = 'identity_missing'))
             AND (u.actual_state = 'stopped' OR (u.actual_state = 'running' AND u.actual_detail = 'identity_missing'))
            THEN sqlc.arg('observed_at') + make_interval(secs => LEAST(
                sqlc.arg('recovery_max_seconds')::double precision,
                sqlc.arg('recovery_base_seconds')::double precision *
                    power(2::double precision, LEAST(i.node_recovery_attempts, 30))
            ))
            WHEN (u.actual_state = 'stopped' OR (u.actual_state = 'running' AND u.actual_detail = 'identity_missing'))
            THEN COALESCE(
                i.node_recovery_not_before,
                sqlc.arg('observed_at') + make_interval(secs => LEAST(
                    sqlc.arg('recovery_max_seconds')::double precision,
                    sqlc.arg('recovery_base_seconds')::double precision *
                        power(2::double precision, LEAST(i.node_recovery_attempts, 30))
                ))
            )
            WHEN u.actual_state = 'running' AND u.actual_detail <> 'identity_missing' THEN NULL
            WHEN i.actual_state IS DISTINCT FROM u.actual_state THEN NULL
            ELSE i.node_recovery_not_before
        END,
        updated_at = sqlc.arg('observed_at')
    FROM node n, batch u
    WHERE i.id = u.instance_id
      AND i.node_id = n.id
      AND (n.tenant_id = app_pool_tenant() OR i.tenant_id = n.tenant_id)
      AND (
          i.actual_state IS DISTINCT FROM u.actual_state
          OR i.actual_detail IS DISTINCT FROM u.actual_detail
          OR ((u.actual_state = 'stopped'
               OR (u.actual_state = 'running' AND u.actual_detail = 'identity_missing'))
              AND i.node_recovery_not_before IS NULL)
          OR (i.actual_state = 'running'
              AND i.actual_detail <> 'identity_missing'
              AND u.actual_state = 'running'
              AND u.actual_detail <> 'identity_missing'
              AND i.node_recovery_attempts > 0
              AND i.actual_state_changed_at <= sqlc.arg('stable_before'))
      )
    RETURNING 1
),
missing AS (
    UPDATE agent_instances i
    SET actual_state = 'missing', actual_detail = '', actual_state_changed_at = sqlc.arg('observed_at'),
        node_recovery_not_before = NULL, updated_at = sqlc.arg('observed_at')
    FROM node n
    WHERE i.node_id = n.id
      AND (n.tenant_id = app_pool_tenant() OR i.tenant_id = n.tenant_id)
      AND NOT (i.id = ANY(sqlc.arg('ids')::text[]))
      AND i.actual_state <> 'missing'
    RETURNING 1
)
SELECT
    EXISTS(SELECT 1 FROM node)::boolean AS node_exists,
    COALESCE((SELECT firewall_healthy FROM node), false)::boolean AS firewall_healthy;

-- name: CreateOperation :one
-- 同一实例已有进行中的操作时不插入、不返回行（调用方得到 ErrNoRows）：用 ON CONFLICT 而不是让唯一约束报错，
-- 否则 PostgreSQL 会中止整个事务，调用方即使跳过这个实例，事务也无法提交。
INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by, idempotency_key,
                        started_at, finished_at, target_id, worker_version, created_at, phase_started_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, 2,
        coalesce($11, statement_timestamp()), coalesce($11, statement_timestamp()), statement_timestamp())
ON CONFLICT (instance_id) WHERE status IN ('pending', 'running') DO NOTHING
RETURNING *;

-- name: SetOperationSnapshotParams :one
UPDATE operations
SET snapshot_id = sqlc.narg('snapshot_id'), restore_snapshot_id = sqlc.narg('restore_snapshot_id'),
    resume_state = sqlc.arg('resume_state'), rebuild_target_id = sqlc.narg('rebuild_target_id'), updated_at = statement_timestamp()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetOperationRebuildFallbackAllowed :exec
UPDATE operations SET rebuild_fallback_allowed = sqlc.arg('allowed'), updated_at = statement_timestamp()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: SetInstanceRebuildWarning :exec
UPDATE agent_instances SET rebuild_warning = sqlc.arg('rebuild_warning'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstanceRebuildWarning :exec
UPDATE agent_instances SET rebuild_warning = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND rebuild_warning IS NOT NULL;

-- name: GetOperation :one
SELECT * FROM operations WHERE tenant_id = $1 AND id = $2;

-- name: ListOperationStatusesByIDs :many
SELECT id, status FROM operations
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: LockOperation :one
SELECT * FROM operations WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: GetOperationByIdempotencyKey :one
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
UPDATE operations SET idempotency_fingerprint = sqlc.arg('fingerprint'), updated_at = statement_timestamp()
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
  AND status IN ('pending', 'running')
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
    node_result = '', node_error = '', node_storage_absent_verified = false,
    node_data_generation = 0, node_data_owner_op_id = '', node_data_verified = false,
    waiting_reason = '', waiting_message = '', waiting_since = NULL,
    phase_started_at = now(), started_at = coalesce(started_at, now()), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND status IN ('pending', 'running')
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
  AND status IN ('pending', 'running')
RETURNING *;

-- name: SetOperationWaiting :exec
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
UPDATE operations
SET cancel_requested_at = coalesce(cancel_requested_at, now()), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: FinishOperation :one
UPDATE operations
SET status = sqlc.arg('status'), error_code = sqlc.arg('error_code'), error_message = sqlc.arg('error_message'),
    waiting_reason = '', waiting_message = '', waiting_since = NULL,
    started_at = coalesce(started_at, now()), finished_at = now(), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('pending', 'running')
RETURNING *;

-- name: RecordOperationNodeResult :execrows
-- scope: identity 节点凭隧道身份按操作 ID 与命令序号写回放置在自身上的操作结果。
-- 按 o.attempts 严格匹配当前等待阶段，且仅在 node_result = '' 时一次性落库，防止重放覆写已确认回执。
UPDATE operations o
SET node_result = sqlc.arg('node_result'), node_error = sqlc.arg('node_error'), updated_at = now()
FROM agent_instances i
WHERE o.id = sqlc.arg('id')
  AND o.attempts = sqlc.arg('attempts')
  AND o.status = 'running' AND starts_with(o.phase, 'await_')
  AND o.node_result = ''
  AND i.id = o.instance_id AND i.tenant_id = o.tenant_id AND i.node_id = sqlc.arg('node_id');

-- name: RecordOperationNodeResultWithProof :one
-- scope: identity 节点或 Operator 凭隧道身份写回操作结果及存储缺席证明，并返回实例与目标关联信息以供单事务租约核验。
UPDATE operations o
SET node_result = sqlc.arg('node_result'),
    node_error = sqlc.arg('node_error'),
    node_storage_absent_verified = sqlc.arg('storage_absent_verified'),
    node_data_generation = sqlc.arg('node_data_generation'),
    node_data_owner_op_id = sqlc.arg('node_data_owner_op_id'),
    node_data_verified = sqlc.arg('node_data_verified'),
    updated_at = now()
FROM agent_instances i
WHERE o.id = sqlc.arg('id')
  AND o.attempts = sqlc.arg('attempts')
  AND o.status = 'running' AND starts_with(o.phase, 'await_')
  AND o.node_result = ''
  AND i.id = o.instance_id AND i.tenant_id = o.tenant_id AND i.node_id = sqlc.arg('node_id')
RETURNING o.id, o.tenant_id, o.instance_id, o.type, o.attempts, o.node_storage_absent_verified,
          o.node_data_generation, o.node_data_owner_op_id, o.node_data_verified, o.phase,
          i.data_class, i.data_generation, i.data_owner_op_id, i.target_id;

-- name: ReleaseUndeliveredInstanceData :execrows
-- An explicit transport rejection proves that this attempt never reached the protected node.
-- Do not release data ownership after an ambiguous delivery or a later result.
UPDATE agent_instances i
SET data_dispatched = false, data_owner_op_id = '', updated_at = now()
FROM operations o
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('instance_id')
  AND i.data_generation = sqlc.arg('data_generation')
  AND i.data_dispatched AND NOT i.data_verified
  AND i.data_owner_op_id = sqlc.arg('data_owner_op_id')
  AND o.tenant_id = i.tenant_id AND o.id = sqlc.arg('operation_id') AND o.instance_id = i.id
  AND o.status = 'running' AND o.phase = 'await_ensure' AND o.attempts = sqlc.arg('attempts')
  AND o.node_result = '' AND o.ensure_dispatched;

-- name: RecordOperationProviderResult :execrows
-- scope: platform 控制面在沙箱平台调用返回后按操作 ID 与命令序号写回结果。
UPDATE operations o
SET node_result = sqlc.arg('node_result'), node_error = sqlc.arg('node_error'), updated_at = now()
FROM agent_instances i
WHERE o.id = sqlc.arg('id')
  AND o.attempts = sqlc.arg('attempts')
  AND o.status = 'running' AND starts_with(o.phase, 'await_')
  AND o.node_result = ''
  AND i.id = o.instance_id AND i.tenant_id = o.tenant_id AND i.node_id IS NULL;

-- name: GetInstanceAnyState :one
SELECT * FROM agent_instances WHERE tenant_id = $1 AND id = $2;

-- name: GetInstanceRoute :one
-- scope: platform Gateway 按实例域名中的全局唯一实例 ID 查找路由与访问条件。
SELECT i.id, i.tenant_id, i.project_id, i.owner_id, i.state, i.node_id,
       i.runtime_version_id, i.sandbox_runtime_version_id, i.runtime_run_op_id, i.policy_remote_pending,
       i.policy_generation, i.runtime_version_mutation_seq, t.status AS tenant_status,
       p.status AS project_status,
       coalesce(m.status, '')::text AS membership_status,
       (pm.user_id IS NOT NULL)::boolean AS owner_in_project
FROM agent_instances i
JOIN tenants t ON t.id = i.tenant_id
JOIN projects p ON p.tenant_id = i.tenant_id AND p.id = i.project_id
LEFT JOIN memberships m ON m.tenant_id = i.tenant_id AND m.user_id = i.owner_id
LEFT JOIN project_members pm ON pm.tenant_id = i.tenant_id AND pm.project_id = i.project_id AND pm.user_id = i.owner_id
WHERE i.id = $1 AND i.state <> 'purged';

-- name: GetInstanceAccessRow :one
SELECT i.id, i.tenant_id, i.project_id, i.owner_id, i.state, i.node_id, i.environment_id_status,
       i.runtime_version_id, i.sandbox_runtime_version_id, i.runtime_run_op_id, i.policy_remote_pending,
       i.policy_generation, i.runtime_version_mutation_seq, t.status AS tenant_status,
       p.status AS project_status,
       coalesce(m.status, '')::text AS membership_status,
       (pm.user_id IS NOT NULL)::boolean AS owner_in_project
FROM agent_instances i
JOIN tenants t ON t.id = i.tenant_id
JOIN projects p ON p.tenant_id = i.tenant_id AND p.id = i.project_id
LEFT JOIN memberships m ON m.tenant_id = i.tenant_id AND m.user_id = i.owner_id
LEFT JOIN project_members pm ON pm.tenant_id = i.tenant_id AND pm.project_id = i.project_id AND pm.user_id = i.owner_id
WHERE i.tenant_id = $1 AND i.id = $2 AND i.state <> 'purged';

-- name: SetInstanceKeepAwake :one
UPDATE agent_instances SET keep_awake_until = sqlc.narg('keep_awake_until'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstancePinned :one
UPDATE agent_instances SET pinned = sqlc.arg('pinned'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: TouchInstanceActivity :exec
UPDATE agent_instances SET last_active_at = sqlc.arg('at')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND (last_active_at IS NULL OR last_active_at < sqlc.arg('at'));

-- name: ListIdleCandidates :many
-- scope: platform 空闲休眠任务扫描候选持久实例（排除短生命周期 ephemeral 实例）。
SELECT * FROM agent_instances
WHERE state = 'running'
  AND data_class = 'durable'
  AND state_changed_at < sqlc.arg('cutoff')
  AND GREATEST(coalesce(last_active_at, '-infinity'), state_changed_at, coalesce(keep_awake_until, '-infinity')) < sqlc.arg('cutoff')
  AND (sqlc.narg('after_state_changed_at')::timestamptz IS NULL
       OR (state_changed_at, id) > (sqlc.narg('after_state_changed_at'), sqlc.arg('after_id')::text))
ORDER BY state_changed_at, id
LIMIT sqlc.arg('max_rows');

-- name: ResetIdleClock :exec
UPDATE agent_instances SET last_active_at = sqlc.arg('at')
WHERE tenant_id = sqlc.arg('tenant_id') AND state = 'running'
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('target_id')::text IS NULL OR target_id = sqlc.narg('target_id'))
  AND (sqlc.narg('instance_class')::text IS NULL OR instance_class = sqlc.narg('instance_class'))
  AND (sqlc.narg('id')::text IS NULL OR id = sqlc.narg('id'))
  AND (last_active_at IS NULL OR last_active_at < sqlc.arg('at'));

-- name: GetLatestOperation :one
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
UPDATE agent_instances SET snapshot_key = coalesce(snapshot_key, sqlc.arg('snapshot_key')), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING snapshot_key;

-- name: ListReclaimCandidates :many
-- scope: platform 长期未用回收任务扫描候选实例。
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
UPDATE agent_instances SET archive_snapshot_id = NULL, archive_expires_at = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListExpiredArchives :many
-- scope: platform 回收任务扫描到期的归档实例。
SELECT * FROM agent_instances
WHERE (state = 'archived' AND archive_expires_at < sqlc.arg('now'))
   OR (state = 'purged' AND archive_snapshot_id IS NOT NULL)
ORDER BY id
LIMIT 500;

-- name: TransferInstance :one
UPDATE agent_instances
SET owner_id = sqlc.arg('owner_id'), session_revoke_version = session_revoke_version + 1, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceRecoveryRuntime :one
-- 显式选定的恢复版本优先于此前排队的升级，避免 Ensure 把恢复镜像换回旧版本。
UPDATE agent_instances SET runtime_version_id = sqlc.arg('runtime_version_id'),
    image = sqlc.arg('image'), pending_runtime_version_id = NULL,
    runtime_version_mutation_seq = runtime_version_mutation_seq + 1,
    last_runtime_rollout_id = '',
    updated_at = now()
WHERE agent_instances.tenant_id = sqlc.arg('tenant_id') AND agent_instances.id = sqlc.arg('id')
  AND EXISTS (SELECT 1 FROM instance_recoveries r
              WHERE r.tenant_id = agent_instances.tenant_id AND r.instance_id = agent_instances.id
                AND r.snapshot_id IS NOT NULL)
RETURNING agent_instances.*;

-- name: SetPendingRuntime :one
UPDATE agent_instances SET pending_runtime_version_id = sqlc.narg('runtime_version_id'),
    runtime_version_mutation_seq = runtime_version_mutation_seq + 1,
    last_runtime_rollout_id = '',
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ListUnpurgedTenantInstances :many
SELECT * FROM agent_instances WHERE tenant_id = $1 AND state <> 'purged' ORDER BY id;

-- name: ListTenantSnapshotIDs :many
SELECT id FROM snapshots WHERE tenant_id = $1 ORDER BY id;

-- name: SetInstanceNextScheduledRun :exec
UPDATE agent_instances SET next_scheduled_run_at = sqlc.narg('at')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListScheduledWakes :many
-- scope: platform 定时唤醒任务跨租户扫描即将到期的休眠实例。
SELECT tenant_id, id FROM agent_instances
WHERE state = 'hibernated' AND next_scheduled_run_at IS NOT NULL AND next_scheduled_run_at <= sqlc.arg('before')
ORDER BY next_scheduled_run_at, id
LIMIT 100;

-- name: AdvanceInstanceDataGeneration :one
-- 重建无法备份当前数据时换用下一组持久卷（D-079）；与操作进入调度阶段在同一事务中提交，重试不会重复递增。
UPDATE agent_instances SET data_generation = data_generation + 1,
    data_owner_op_id = '', data_dispatched = false, data_verified = false, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceImage :one
UPDATE agent_instances
SET runtime_version_id = sqlc.arg('runtime_version_id'), image = sqlc.arg('image'),
    custom_image_id = sqlc.narg('custom_image_id'), custom_image_build_id = sqlc.narg('custom_image_build_id'),
    pending_runtime_version_id = NULL, pending_image = NULL,
    image_warning = CASE WHEN sqlc.narg('custom_image_id')::text IS NULL THEN image_warning END,
    runtime_version_mutation_seq = runtime_version_mutation_seq + 1,
    last_runtime_rollout_id = '',
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: BindRolloutOperation :execrows
UPDATE operations
SET applied_rollout_id = sqlc.arg('rollout_id')::text,
    applied_rollout_seq = sqlc.arg('mutation_seq')::bigint,
    updated_at = statement_timestamp()
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND id = sqlc.arg('operation_id') AND status IN ('pending', 'running')
  AND applied_rollout_id IS NULL;

-- name: GetAppliedRolloutOperation :one
-- 节点围栏会随后续启动或快照前移，按实际切换的计划和代次查找执行操作。
SELECT * FROM operations
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND applied_rollout_id = sqlc.arg('rollout_id')::text
  AND applied_rollout_seq = sqlc.arg('mutation_seq')::bigint
  AND created_at >= sqlc.arg('registered_at')
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: GetRolloutRecoveryOperation :one
-- 版本已切换但启动失败时，取之后首次成功派发并完成的启动，避免后续普通重启再次改写归属。
SELECT * FROM operations
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND created_at >= sqlc.arg('failed_at') AND applied_rollout_id IS NULL
  AND status = 'succeeded' AND ensure_dispatched
  AND type IN ('start', 'wake', 'restart', 'retry', 'rebuild', 'restore')
ORDER BY created_at, id LIMIT 1;

-- name: GetLegacyRolloutOperationBeforeSnapshot :one
-- 旧副本没有切换记录，仅在快照改写围栏后回看此前派发的最近一次启动。
SELECT o.* FROM operations o
JOIN operations snap ON snap.tenant_id = o.tenant_id AND snap.instance_id = o.instance_id
WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.instance_id = sqlc.arg('instance_id')
  AND snap.id = sqlc.arg('last_ensure_id') AND snap.type = 'snapshot' AND snap.ensure_dispatched
  AND o.created_at >= sqlc.arg('registered_at') AND o.finished_at <= snap.created_at
  AND o.status IN ('succeeded', 'failed') AND o.ensure_dispatched AND o.applied_rollout_id IS NULL
  AND o.type IN ('start', 'wake', 'restart', 'retry', 'rebuild', 'restore')
ORDER BY o.created_at DESC, o.id DESC LIMIT 1;

-- name: ApplyRolloutInstanceRuntimeImage :one
-- 灰度待生效版本在启动前兑现时保留 last_runtime_rollout_id 与 runtime_version_mutation_seq，供灰度进度核对实际生效版本及归因。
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
UPDATE agent_instances SET pending_image = sqlc.narg('pending_image'),
    image_warning = CASE WHEN sqlc.narg('pending_image')::jsonb ->> 'custom_image_id' IS NULL THEN image_warning END,
    runtime_version_mutation_seq = runtime_version_mutation_seq + 1,
    last_runtime_rollout_id = '',
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceImageWarning :one
UPDATE agent_instances SET image_warning = sqlc.arg('image_warning'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: GetNodeArchAndCluster :one
SELECT arch, cluster FROM target_nodes WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant()) AND id = sqlc.arg('id');

-- name: ListTargetNodesArchAndCluster :many
SELECT arch, cluster FROM target_nodes WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant()) AND target_id = sqlc.arg('target_id');

-- name: GetImageBuildPlatform :one
SELECT platform FROM custom_image_builds WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListInstanceOperationsPage :many
SELECT * FROM operations
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: ListTenantOperationsPage :many
SELECT o.*, i.name AS instance_name, i.state AS instance_state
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
UPDATE agent_instances SET agent_versions = sqlc.arg('agent_versions'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetInstanceResolvedAgentVersions :one
UPDATE agent_instances SET resolved_agent_versions = sqlc.arg('resolved_agent_versions'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ClearInstanceResolvedAgentVersions :one
UPDATE agent_instances
SET resolved_agent_versions = CASE
        WHEN coalesce(cardinality(sqlc.arg('keys')::text[]), 0) = 0 THEN '{}'::jsonb
        ELSE resolved_agent_versions - sqlc.arg('keys')::text[]
    END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state <> 'purged'
RETURNING *;

-- name: ClearTenantResolvedAgentVersion :execrows
UPDATE agent_instances
SET resolved_agent_versions = resolved_agent_versions - sqlc.arg('agent_key')::text,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND data_class = 'durable'
  AND state NOT IN ('deleting', 'reclaiming', 'archived', 'purged')
  AND (resolved_agent_versions ->> sqlc.arg('agent_key')::text) IS NOT NULL;

-- name: RecordWakeSample :exec
-- 仅记录创建时已写入同 target_id 的唤醒样本：旧版本操作未记录容量等待，不纳入样本。
UPDATE operations
SET wake_kind = sqlc.arg('wake_kind')::text, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND type = 'wake'
  AND target_id IS NOT NULL AND target_id = sqlc.arg('target_id')::text;

-- name: ListWakeSamples :many
-- 每组 (target_id, wake_kind) 沿部分索引取最近 5 条未等容量（capacity_waited 由触发器锁存）的成功唤醒样本（微秒）。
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

-- name: ListStuckDeletingInstances :many
-- scope: platform 按 (state_changed_at, id) 游标分页扫描卡在 deleting 的实例（含无活跃操作或活跃 purge 作业可能已被 River 丢弃的实例），
-- 避免队首 100+ 退避中实例饿死后续可执行候选。
SELECT i.*
FROM agent_instances i
WHERE i.state = 'deleting'
  AND (
      NOT EXISTS (
          SELECT 1 FROM operations o
          WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.status IN ('pending', 'running')
      )
      OR EXISTS (
          SELECT 1 FROM operations o
          WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.status IN ('pending', 'running') AND o.type = 'purge'
      )
  )
  AND (sqlc.narg('after_state_changed_at')::timestamptz IS NULL
       OR (i.state_changed_at, i.id) > (sqlc.narg('after_state_changed_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY i.state_changed_at ASC, i.id ASC
LIMIT sqlc.arg('max_rows');

-- name: GetInstancePurgeFailureState :one
SELECT count(*)::bigint AS failed_count,
       max(finished_at)::timestamptz AS last_finished_at
FROM operations
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = sqlc.arg('instance_id')
  AND type = 'purge'
  AND status = 'failed';

-- name: GetActivePurgeOperation :one
SELECT * FROM operations
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = sqlc.arg('instance_id')
  AND type = 'purge'
  AND status IN ('pending', 'running')
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: SetInstanceManagedPolicyState :one
UPDATE agent_instances
SET desired_managed_policy_digest = sqlc.arg('desired_digest'),
    applied_managed_policy_digest = sqlc.arg('applied_digest'),
    policy_restart_required_at = CASE
        WHEN sqlc.arg('clear_restart_required')::boolean THEN NULL
        WHEN sqlc.arg('mark_restart_required')::boolean THEN coalesce(policy_restart_required_at, now())
        ELSE policy_restart_required_at
    END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: MarkInstancePolicyRestartRequired :one
UPDATE agent_instances
SET desired_managed_policy_digest = CASE
        WHEN sqlc.arg('desired_digest')::text <> '' THEN sqlc.arg('desired_digest')::text
        ELSE desired_managed_policy_digest
    END,
    policy_restart_required_at = coalesce(policy_restart_required_at, now()),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ClearInstancePolicyRestartRequired :exec
UPDATE agent_instances
SET policy_restart_required_at = NULL,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: AllocateInstanceT3MigrationConfigSeq :one
UPDATE agent_instances
SET t3_migration_config_seq = t3_migration_config_seq + 1,
    policy_generation = CASE WHEN sqlc.arg('enable_projection')::boolean AND policy_generation = 0
                             THEN 1 ELSE policy_generation END,
    t3_migration_boot_epoch = '',
    t3_migration_max_seen_boot_id = 0,
    t3_migration_unverified_runtime_id = sqlc.arg('unverified_runtime_id'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: BindInstanceT3MigrationConfigHandshake :execrows
UPDATE agent_instances
SET t3_migration_boot_epoch = sqlc.arg('boot_epoch'),
    t3_migration_max_seen_boot_id = sqlc.arg('current_boot_id'),
    t3_migration_observed_run_op_id = sqlc.arg('observed_run_op_id'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND t3_migration_config_seq = sqlc.arg('expected_config_seq');

-- name: AdvanceInstanceT3MigrationMaxSeenBootID :execrows
UPDATE agent_instances
SET t3_migration_max_seen_boot_id = sqlc.arg('max_seen_boot_id'),
    t3_migration_unverified_runtime_id = CASE
        WHEN sqlc.arg('unverified_runtime_id')::text <> '' THEN sqlc.arg('unverified_runtime_id')::text
        ELSE t3_migration_unverified_runtime_id
    END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND t3_migration_config_seq = sqlc.arg('expected_config_seq')
  AND t3_migration_boot_epoch = sqlc.arg('expected_boot_epoch')
  AND t3_migration_max_seen_boot_id < sqlc.arg('max_seen_boot_id');

-- name: CommitInstanceT3RecordedMigrations :execrows
UPDATE agent_instances
SET t3_recorded_migrations = sqlc.arg('recorded_migrations'),
    t3_migration_unverified_runtime_id = '',
    t3_migration_max_seen_boot_id = GREATEST(t3_migration_max_seen_boot_id, sqlc.arg('observed_boot_id')),
    t3_migration_observed_run_op_id = sqlc.arg('observed_run_op_id'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND data_generation = sqlc.arg('expected_data_generation')
  AND t3_migration_config_seq = sqlc.arg('expected_config_seq')
  AND t3_migration_boot_epoch = sqlc.arg('expected_boot_epoch')
  AND sqlc.arg('observed_boot_id') >= t3_migration_max_seen_boot_id;

-- name: MarkInstanceDataDispatched :one
-- 仅允许本代的首个操作认领数据，重复派发不再次赋予建卷资格。
UPDATE agent_instances
SET data_owner_op_id = sqlc.arg('data_owner_op_id'), data_dispatched = true, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND data_generation = sqlc.arg('data_generation') AND NOT data_dispatched AND NOT data_verified
  AND data_owner_op_id = '' AND sqlc.arg('data_owner_op_id')::text <> '' AND state <> 'purged'
RETURNING *;

-- name: MarkInstanceDataVerified :execrows
UPDATE agent_instances
SET data_verified = true, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND data_generation = sqlc.arg('data_generation') AND data_dispatched AND state <> 'purged'
  AND data_owner_op_id = sqlc.arg('data_owner_op_id') AND data_owner_op_id <> '';

-- name: AdvanceTenantPolicyGeneration :execrows
-- 收紧时先关闭入口。后续放宽仍需同代运行端确认。
UPDATE agent_instances
SET policy_generation = policy_generation + 1,
    policy_remote_pending = policy_remote_pending OR sqlc.arg('block_remote')::boolean,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND state <> 'purged';

-- name: ConfirmInstancePolicyReceipt :execrows
-- 仅提交经运行端和控制面共同验证的回执。同序只接受相同回执。
UPDATE agent_instances
SET policy_receipt = sqlc.arg('receipt')::jsonb,
    policy_receipt_seq = sqlc.arg('config_seq'),
    capability_applied_grants = CASE WHEN sqlc.arg('clear_pending')::boolean THEN capability_desired_grants ELSE capability_applied_grants END,
    capability_revocation_pending = capability_revocation_pending AND NOT sqlc.arg('clear_pending')::boolean,
    policy_remote_pending = CASE WHEN sqlc.arg('clear_pending')::boolean THEN false ELSE policy_remote_pending END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state <> 'purged'
  AND policy_generation = sqlc.arg('policy_generation')
  AND (capability_desired_revision = 0 OR capability_desired_revision = capability_sync_revision)
  AND (NOT capability_revocation_pending OR
       (sqlc.arg('clear_pending')::boolean AND policy_receipt_seq < sqlc.arg('config_seq')))
  AND t3_migration_config_seq = sqlc.arg('config_seq') AND t3_migration_config_seq > 0
  AND t3_migration_boot_epoch = sqlc.arg('boot_epoch') AND t3_migration_boot_epoch <> ''
  AND t3_migration_observed_run_op_id = sqlc.arg('run_op_id') AND t3_migration_observed_run_op_id <> ''
  AND (policy_receipt_seq < sqlc.arg('config_seq') OR
       (policy_receipt_seq = sqlc.arg('config_seq') AND policy_receipt = sqlc.arg('receipt')::jsonb));
