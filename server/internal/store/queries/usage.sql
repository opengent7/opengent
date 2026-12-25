-- name: InsertStorageSamplesBatch :execrows
-- scope: platform 节点批量上报卷用量采样；逐条关联 agent_instances 与 target_nodes 校验实例归属本节点及租户关系，防跨节点/跨租户伪造。
WITH batch AS (
    SELECT unnest(sqlc.arg('tenant_ids')::text[]) AS tenant_id,
           unnest(sqlc.arg('instance_ids')::text[]) AS instance_id,
           unnest(sqlc.arg('bytes')::float8[]) AS bytes
)
INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class, sandbox_level,
                          kind, started_at, value)
SELECT i.tenant_id, i.project_id, i.owner_id, i.id, coalesce(i.target_id, ''), i.instance_class, i.sandbox_level,
       'storage', sqlc.arg('at'), u.bytes
FROM batch u
JOIN agent_instances i
  ON i.tenant_id = u.tenant_id
 AND i.id = u.instance_id
 AND i.node_id = sqlc.arg('node_id')::text
 AND i.state <> 'purged'
JOIN target_nodes n
  ON n.id = i.node_id
 AND (n.tenant_id = i.tenant_id OR n.tenant_id = app_pool_tenant());

-- name: UsageForPeriod :many
-- scope: platform 小时级用量汇总任务跨租户聚合资源与构建用量。
-- 将 running 拆为未结束（命中 usage_events_running_open）与已结束（命中 usage_events_running_ended）两个互斥分支，避免 30 天全表扫描。
WITH running AS (
    SELECT tenant_id, instance_id, project_id, user_id, target_id, instance_class, sandbox_level, started_at,
           cpu_millis, memory_bytes,
           extract(epoch FROM sqlc.arg('period_end')::timestamptz
                              - greatest(started_at, sqlc.arg('period_start')::timestamptz))::float8 AS secs
    FROM usage_events
    WHERE kind = 'running' AND ended_at IS NULL AND started_at < sqlc.arg('period_end')::timestamptz
    UNION ALL
    SELECT tenant_id, instance_id, project_id, user_id, target_id, instance_class, sandbox_level, started_at,
           cpu_millis, memory_bytes,
           extract(epoch FROM least(ended_at, sqlc.arg('period_end')::timestamptz)
                              - greatest(started_at, sqlc.arg('period_start')::timestamptz))::float8 AS secs
    FROM usage_events
    WHERE kind = 'running' AND ended_at IS NOT NULL
      AND ended_at > sqlc.arg('period_start')::timestamptz
      AND started_at < sqlc.arg('period_end')::timestamptz
), metrics AS (
    SELECT tenant_id, instance_id, project_id, user_id, target_id, instance_class, sandbox_level, started_at,
           'instance_running_seconds' AS metric, secs AS value FROM running
    UNION ALL
    SELECT tenant_id, instance_id, project_id, user_id, target_id, instance_class, sandbox_level, started_at,
           'vcpu_seconds', secs * cpu_millis / 1000.0 FROM running
    UNION ALL
    SELECT tenant_id, instance_id, project_id, user_id, target_id, instance_class, sandbox_level, started_at,
           'memory_gib_seconds', secs * memory_bytes / 1073741824.0 FROM running
    UNION ALL
    SELECT tenant_id, instance_id, project_id, user_id, target_id, instance_class, sandbox_level, started_at,
           'wake_count', 1 FROM usage_events
    WHERE kind = 'wake' AND started_at >= sqlc.arg('period_start')::timestamptz AND started_at < sqlc.arg('period_end')::timestamptz
    UNION ALL
    SELECT tenant_id, instance_id, project_id, user_id, target_id, instance_class, sandbox_level, started_at,
           'image_build_seconds', value FROM usage_events
    WHERE kind = 'image_build' AND started_at >= sqlc.arg('period_start')::timestamptz AND started_at < sqlc.arg('period_end')::timestamptz
    UNION ALL
    SELECT tenant_id, instance_id, project_id, user_id, target_id, instance_class, sandbox_level, started_at,
           'image_build_vcpu_seconds', value * cpu_millis / 1000.0 FROM usage_events
    WHERE kind = 'image_build' AND started_at >= sqlc.arg('period_start')::timestamptz AND started_at < sqlc.arg('period_end')::timestamptz
)
SELECT tenant_id, instance_id,
       (array_agg(project_id ORDER BY started_at DESC))[1]::text AS project_id,
       (array_agg(user_id ORDER BY started_at DESC))[1]::text AS user_id,
       (array_agg(target_id ORDER BY started_at DESC))[1]::text AS target_id,
       (array_agg(instance_class ORDER BY started_at DESC))[1]::text AS instance_class,
       (array_agg(sandbox_level ORDER BY started_at DESC))[1]::text AS sandbox_level,
       metric::text AS metric, sum(value)::float8 AS value
FROM metrics
GROUP BY tenant_id, instance_id, metric
UNION ALL
SELECT tenant_id, instance_id,
       (array_agg(project_id ORDER BY started_at DESC))[1]::text,
       (array_agg(user_id ORDER BY started_at DESC))[1]::text,
       (array_agg(target_id ORDER BY started_at DESC))[1]::text,
       (array_agg(instance_class ORDER BY started_at DESC))[1]::text,
       (array_agg(sandbox_level ORDER BY started_at DESC))[1]::text,
       'storage_gib_hours'::text,
       (avg(value) / 1073741824.0
        * extract(epoch FROM sqlc.arg('period_end')::timestamptz - sqlc.arg('period_start')::timestamptz) / 3600.0)::float8
FROM usage_events
WHERE kind = 'storage' AND started_at >= sqlc.arg('period_start')::timestamptz AND started_at < sqlc.arg('period_end')::timestamptz
GROUP BY tenant_id, instance_id
UNION ALL
SELECT tenant_id, instance_id,
       (array_agg(project_id ORDER BY started_at DESC))[1]::text,
       (array_agg(user_id ORDER BY started_at DESC))[1]::text,
       (array_agg(target_id ORDER BY started_at DESC))[1]::text,
       (array_agg(instance_class ORDER BY started_at DESC))[1]::text,
       (array_agg(sandbox_level ORDER BY started_at DESC))[1]::text,
       'snapshot_storage_gib_hours'::text,
       (avg(value) / 1073741824.0
        * extract(epoch FROM sqlc.arg('period_end')::timestamptz - sqlc.arg('period_start')::timestamptz) / 3600.0)::float8
FROM usage_events
WHERE kind = 'snapshot_storage' AND started_at >= sqlc.arg('period_start')::timestamptz AND started_at < sqlc.arg('period_end')::timestamptz
GROUP BY tenant_id, instance_id
UNION ALL
SELECT tenant_id, instance_id,
       (array_agg(project_id ORDER BY started_at DESC))[1]::text,
       (array_agg(user_id ORDER BY started_at DESC))[1]::text,
       (array_agg(target_id ORDER BY started_at DESC))[1]::text,
       (array_agg(instance_class ORDER BY started_at DESC))[1]::text,
       (array_agg(sandbox_level ORDER BY started_at DESC))[1]::text,
       'image_storage_gib_hours'::text,
       (avg(value) / 1073741824.0
        * extract(epoch FROM sqlc.arg('period_end')::timestamptz - sqlc.arg('period_start')::timestamptz) / 3600.0)::float8
FROM usage_events
WHERE kind = 'image_storage' AND started_at >= sqlc.arg('period_start')::timestamptz AND started_at < sqlc.arg('period_end')::timestamptz
GROUP BY tenant_id, instance_id;

-- name: InsertSnapshotStorageSamples :execrows
-- scope: platform 用量汇总任务跨租户采样实例快照存储占用。
INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class, sandbox_level,
                          kind, started_at, value)
SELECT i.tenant_id, i.project_id, i.owner_id, i.id, coalesce(i.target_id, ''), i.instance_class, i.sandbox_level,
       'snapshot_storage', sqlc.arg('at'), b.bytes
FROM (
    SELECT tenant_id, instance_id, sum(bytes)::float8 AS bytes
    FROM (
        SELECT tenant_id, instance_id, CASE WHEN format_version = 1 THEN size_bytes ELSE index_bytes END AS bytes
        FROM snapshots WHERE status IN ('uploading', 'available', 'failed')
        UNION ALL
        SELECT tenant_id, instance_id, size_bytes FROM snapshot_packs WHERE NOT deleting
    ) s
    GROUP BY tenant_id, instance_id
) b
JOIN agent_instances i ON i.tenant_id = b.tenant_id AND i.id = b.instance_id
WHERE b.bytes > 0;

-- name: ListPoolTargetIDs :many
SELECT id FROM execution_targets WHERE tenant_id = app_pool_tenant();

-- name: UpsertUsageRecord :exec
-- 同一实例、指标、小时重新汇总时覆盖（汇总可以重复执行）。
INSERT INTO usage_records (id, tenant_id, project_id, user_id, instance_id, target_id, target_scope, instance_class,
                           sandbox_level, metric, value, period_start, period_end)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('user_id'), sqlc.arg('instance_id'),
        sqlc.arg('target_id'), sqlc.arg('target_scope'), sqlc.arg('instance_class'), sqlc.arg('sandbox_level'),
        sqlc.arg('metric'), sqlc.arg('value'), sqlc.arg('period_start'), sqlc.arg('period_end'))
ON CONFLICT (tenant_id, instance_id, metric, period_start) DO UPDATE SET
    project_id = EXCLUDED.project_id, user_id = EXCLUDED.user_id, target_id = EXCLUDED.target_id,
    target_scope = EXCLUDED.target_scope, instance_class = EXCLUDED.instance_class,
    sandbox_level = EXCLUDED.sandbox_level, value = EXCLUDED.value, period_end = EXCLUDED.period_end, updated_at = now();

-- name: UpsertUsageRecords :exec
-- 小时级用量汇总任务批量幂等覆盖用量记录（跨租户调用方已在平台作用域中）。
INSERT INTO usage_records (id, tenant_id, project_id, user_id, instance_id, target_id, target_scope, instance_class,
                           sandbox_level, metric, value, period_start, period_end)
SELECT unnest(sqlc.arg('ids')::text[]),
       unnest(sqlc.arg('tenant_ids')::text[]),
       unnest(sqlc.arg('project_ids')::text[]),
       unnest(sqlc.arg('user_ids')::text[]),
       unnest(sqlc.arg('instance_ids')::text[]),
       unnest(sqlc.arg('target_ids')::text[]),
       unnest(sqlc.arg('target_scopes')::text[]),
       unnest(sqlc.arg('instance_classes')::text[]),
       unnest(sqlc.arg('sandbox_levels')::text[]),
       unnest(sqlc.arg('metrics')::text[]),
       unnest(sqlc.arg('values')::float8[]),
       sqlc.arg('period_start')::timestamptz,
       sqlc.arg('period_end')::timestamptz
ON CONFLICT (tenant_id, instance_id, metric, period_start) DO UPDATE SET
    project_id = EXCLUDED.project_id, user_id = EXCLUDED.user_id, target_id = EXCLUDED.target_id,
    target_scope = EXCLUDED.target_scope, instance_class = EXCLUDED.instance_class,
    sandbox_level = EXCLUDED.sandbox_level, value = EXCLUDED.value, period_end = EXCLUDED.period_end, updated_at = now();

-- name: GetUsageRollupState :one
SELECT last_period FROM usage_rollup_state WHERE id = 1;

-- name: SetUsageRollupState :exec
INSERT INTO usage_rollup_state (id, last_period) VALUES (1, $1)
ON CONFLICT (id) DO UPDATE SET last_period = EXCLUDED.last_period, updated_at = now();

-- name: EarliestUsageEvent :one
-- scope: platform 用量汇总任务确定起点。
SELECT coalesce(min(started_at), sqlc.arg('fallback')::timestamptz)::timestamptz FROM usage_events;

-- name: ListInstanceUsage :many
SELECT * FROM usage_records
WHERE tenant_id = $1 AND instance_id = $2 AND period_start >= sqlc.arg('since')
ORDER BY period_start, metric;

-- name: DailyUsage :many
SELECT (period_start AT TIME ZONE sqlc.arg('tz')::text)::date AS day, metric, sum(value)::float8 AS total
FROM usage_records
WHERE tenant_id = sqlc.arg('tenant_id') AND period_start >= sqlc.arg('since')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
GROUP BY 1, 2
ORDER BY 1, 2;

-- name: PruneUsageEvents :execrows
-- scope: platform 定期清理已汇总的用量事件（分批删除并前置 started_at < $1 以命中 usage_events_started 索引）。
-- 保留仍在运行的区间（ended_at IS NULL），避免截断进行中的计时。
DELETE FROM usage_events
WHERE ctid IN (
    SELECT sub.ctid FROM usage_events sub
    WHERE sub.started_at < $1 AND coalesce(sub.ended_at, sub.started_at) < $1 AND NOT (sub.kind = 'running' AND sub.ended_at IS NULL)
    LIMIT 5000
);

-- name: PruneUsageRecords :execrows
-- scope: platform 定期清理过期的用量记录（分批删除）。
DELETE FROM usage_records
WHERE ctid IN (
    SELECT sub.ctid FROM usage_records sub WHERE sub.period_start < $1 LIMIT 5000
);

-- name: DailyWakeDuration :many
SELECT (finished_at AT TIME ZONE sqlc.arg('tz')::text)::date AS day,
       coalesce(sum(greatest(0, extract(epoch FROM (finished_at - created_at))) * 1000) FILTER (WHERE status = 'succeeded'), 0)::float8 AS duration_ms,
       count(*) FILTER (WHERE status = 'succeeded')::bigint AS sample_count,
       count(*) FILTER (WHERE status = 'failed' AND error_code <> 'CANCELLED')::bigint AS failed_count
FROM operations
WHERE tenant_id = sqlc.arg('tenant_id') AND type = 'wake' AND status IN ('succeeded', 'failed')
  AND finished_at >= sqlc.arg('since')::timestamptz
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
GROUP BY day ORDER BY day;

-- name: UsageReport :many
SELECT (CASE sqlc.arg('group_by')::text
            WHEN 'project' THEN r.project_id
            WHEN 'member' THEN r.user_id
            WHEN 'instance' THEN r.instance_id
            WHEN 'target' THEN r.target_id
            WHEN 'target_scope' THEN r.target_scope
            WHEN 'custom_image' THEN (CASE WHEN r.metric = 'image_storage_gib_hours' THEN r.instance_id
                ELSE coalesce((SELECT b.custom_image_id FROM custom_image_builds b
                               WHERE b.tenant_id = r.tenant_id AND b.id = r.instance_id), r.instance_id) END)
            ELSE r.instance_class END)::text AS key,
       r.metric, sum(r.value)::float8 AS total
FROM usage_records r
WHERE r.tenant_id = sqlc.arg('tenant_id') AND r.period_start >= sqlc.arg('since') AND r.period_start < sqlc.arg('until')
  AND (sqlc.narg('project_id')::text IS NULL OR r.project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('project_ids')::text[] IS NULL OR r.project_id = ANY(sqlc.narg('project_ids')::text[]))
  AND (sqlc.arg('group_by')::text <> 'custom_image' OR r.metric IN ('image_build_seconds', 'image_storage_gib_hours'))
GROUP BY 1, 2;

-- name: UsageInstanceLabels :many
SELECT i.id, i.name FROM agent_instances i WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = ANY(sqlc.arg('ids')::text[])
UNION ALL
SELECT ci.id, ci.name FROM custom_images ci WHERE ci.tenant_id = sqlc.arg('tenant_id') AND ci.id = ANY(sqlc.arg('ids')::text[])
UNION ALL
SELECT b.id, bi.name FROM custom_image_builds b JOIN custom_images bi ON bi.tenant_id = b.tenant_id AND bi.id = b.custom_image_id
WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.id = ANY(sqlc.arg('ids')::text[]);

-- name: UsageTargetLabels :many
SELECT id, name FROM execution_targets WHERE (tenant_id = $1 OR tenant_id = app_pool_tenant()) AND id = ANY(sqlc.arg('ids')::text[]);

-- name: UsageProjectLabels :many
SELECT id, name FROM projects WHERE tenant_id = $1 AND id = ANY(sqlc.arg('ids')::text[]);

-- name: UsageMemberLabels :many
SELECT u.id, u.name, u.email FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND u.id = ANY(sqlc.arg('ids')::text[]);
