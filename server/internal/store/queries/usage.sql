-- 用量计量（M1b G7，需求文档 §6.9）。

-- name: InsertStorageSample :execrows
-- 卷用量采样：实例必须在上报的节点上（节点不能伪造其他节点或租户的用量）。
INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class, sandbox_level,
                          kind, started_at, value)
SELECT i.tenant_id, i.project_id, i.owner_id, i.id, coalesce(i.target_id, ''), i.instance_class, i.sandbox_level,
       'storage', sqlc.arg('at'), sqlc.arg('bytes')::float8
FROM agent_instances i
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('instance_id') AND i.node_id = sqlc.arg('node_id')
  AND i.state <> 'purged';

-- name: UsageForPeriod :many
-- scope: platform 小时级用量汇总任务跨租户聚合资源与构建用量。
-- 某个时间段（一小时）内每个实例的各项用量（平台作用域的系统汇总，跨租户）。运行区间按与时间段的重叠部分计算，
-- 仍在运行的区间计到时间段结束；维度取时间段内最近一条事件的值（规格可能在时间段内变化）。
WITH running AS (
    SELECT tenant_id, instance_id, project_id, user_id, target_id, instance_class, sandbox_level, started_at,
           cpu_millis, memory_bytes,
           extract(epoch FROM least(coalesce(ended_at, 'infinity'::timestamptz), sqlc.arg('period_end')::timestamptz)
                              - greatest(started_at, sqlc.arg('period_start')::timestamptz))::float8 AS secs
    FROM usage_events
    WHERE kind = 'running' AND started_at < sqlc.arg('period_end')::timestamptz
      AND (ended_at IS NULL OR ended_at > sqlc.arg('period_start')::timestamptz)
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
    -- 自定义镜像构建（CI3）：instance_id 是构建 ID，value 是秒。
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
-- 卷用量：时间段内采样的平均字节数 × 时长（小时）。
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
-- 快照存储：同样按采样平均（控制面在每次汇总时采样）。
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
-- 自定义镜像存储（CI4）：instance_id 是镜像 ID，按采样平均（汇总任务每次采样）。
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
-- 快照存储采样（平台作用域的系统任务）：每个实例在对象存储中的快照字节数。v1 快照按整体包计；v2 快照按索引计，
-- pack 按实例去重计一次（多个快照共用同一个 pack）。待上传与正在删除的不计。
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
-- 平台资源池的机器（平台作用域）：汇总时把它们上的用量记为 target_scope = platform（M6 R）。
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

-- name: GetUsageRollupState :one
SELECT last_period FROM usage_rollup_state WHERE id = 1;

-- name: SetUsageRollupState :exec
INSERT INTO usage_rollup_state (id, last_period) VALUES (1, $1)
ON CONFLICT (id) DO UPDATE SET last_period = EXCLUDED.last_period, updated_at = now();

-- name: EarliestUsageEvent :one
-- scope: platform 用量汇总任务确定起点。
-- 第一次汇总从最早的原始事件开始。
SELECT coalesce(min(started_at), sqlc.arg('fallback')::timestamptz)::timestamptz FROM usage_events;

-- name: ListInstanceUsage :many
-- 实例的小时汇总（报表接口为 P1；目前供对账与测试使用）。
SELECT * FROM usage_records
WHERE tenant_id = $1 AND instance_id = $2 AND period_start >= sqlc.arg('since')
ORDER BY period_start, metric;

-- name: DailyUsage :many
-- 租户每日用量（概览趋势图）：按时区划分日期，可按项目筛选。
SELECT (period_start AT TIME ZONE sqlc.arg('tz')::text)::date AS day, metric, sum(value)::float8 AS total
FROM usage_records
WHERE tenant_id = sqlc.arg('tenant_id') AND period_start >= sqlc.arg('since')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
GROUP BY 1, 2
ORDER BY 1, 2;

-- name: PruneUsageEvents :execrows
-- scope: platform 定期清理已汇总的用量事件。
-- 删除超过保留期（30 天）的原始事件；仍在运行的区间保留（平台作用域的系统维护）。
DELETE FROM usage_events WHERE coalesce(ended_at, started_at) < $1 AND NOT (kind = 'running' AND ended_at IS NULL);

-- name: PruneUsageRecords :execrows
-- scope: platform 定期清理过期的用量记录。
-- 删除超过保留期（13 个月）的小时汇总。
DELETE FROM usage_records WHERE period_start < $1;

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
-- 用量报表：按分组维度与指标汇总 [since, until) 内的小时记录；project_ids 非空时只统计这些项目（项目管理员）。
-- custom_image（第 90 项）只统计两项镜像指标，键是自定义镜像 ID：镜像存储记录的 instance_id 就是镜像 ID，镜像构建记录的
-- instance_id 是构建 ID，换成构建所属的镜像（构建已删除时保留构建 ID）。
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
-- 按实例分组时，镜像构建（键为构建 ID）与镜像存储（键为镜像 ID）的行以镜像名称为标签。
SELECT i.id, i.name FROM agent_instances i WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = ANY(sqlc.arg('ids')::text[])
UNION ALL
SELECT ci.id, ci.name FROM custom_images ci WHERE ci.tenant_id = sqlc.arg('tenant_id') AND ci.id = ANY(sqlc.arg('ids')::text[])
UNION ALL
SELECT b.id, bi.name FROM custom_image_builds b JOIN custom_images bi ON bi.tenant_id = b.tenant_id AND bi.id = b.custom_image_id
WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.id = ANY(sqlc.arg('ids')::text[]);

-- name: UsageTargetLabels :many
-- 包括本租户实例使用过的平台资源池机器（M6 R）。
SELECT id, name FROM execution_targets WHERE (tenant_id = $1 OR tenant_id = app_pool_tenant()) AND id = ANY(sqlc.arg('ids')::text[]);

-- name: UsageProjectLabels :many
SELECT id, name FROM projects WHERE tenant_id = $1 AND id = ANY(sqlc.arg('ids')::text[]);

-- name: UsageMemberLabels :many
-- 成员的显示名（只限本租户的成员）。
SELECT u.id, u.name, u.email FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND u.id = ANY(sqlc.arg('ids')::text[]);
