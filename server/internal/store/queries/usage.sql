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
       (CASE kind
           WHEN 'storage' THEN 'storage_gib_hours'
           WHEN 'snapshot_storage' THEN 'snapshot_storage_gib_hours'
           WHEN 'image_storage' THEN 'image_storage_gib_hours'
       END)::text,
       (avg(value) / 1073741824.0
        * extract(epoch FROM sqlc.arg('period_end')::timestamptz - sqlc.arg('period_start')::timestamptz) / 3600.0)::float8
FROM usage_events
WHERE kind IN ('storage', 'snapshot_storage', 'image_storage')
  AND started_at >= sqlc.arg('period_start')::timestamptz AND started_at < sqlc.arg('period_end')::timestamptz
GROUP BY tenant_id, instance_id, kind;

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

-- name: UsageReportPage :many
WITH grouped AS MATERIALIZED (
    SELECT
        (CASE sqlc.arg('group_by')::text
            WHEN 'project' THEN r.project_id
            WHEN 'member' THEN r.user_id
            WHEN 'instance' THEN r.instance_id
            WHEN 'target' THEN r.target_id
            WHEN 'target_scope' THEN r.target_scope
            WHEN 'custom_image' THEN (CASE WHEN r.metric = 'image_storage_gib_hours' THEN r.instance_id
                ELSE coalesce((SELECT b.custom_image_id FROM custom_image_builds b
                               WHERE b.tenant_id = r.tenant_id AND b.id = r.instance_id), r.instance_id) END)
            ELSE r.instance_class END)::text AS key,
        coalesce(sum(r.value) FILTER (WHERE r.metric = 'instance_running_seconds'), 0)::float8 AS instance_running_seconds,
        coalesce(sum(r.value) FILTER (WHERE r.metric = 'vcpu_seconds'), 0)::float8 AS vcpu_seconds,
        coalesce(sum(r.value) FILTER (WHERE r.metric = 'memory_gib_seconds'), 0)::float8 AS memory_gib_seconds,
        coalesce(sum(r.value) FILTER (WHERE r.metric = 'storage_gib_hours'), 0)::float8 AS storage_gib_hours,
        coalesce(sum(r.value) FILTER (WHERE r.metric = 'wake_count'), 0)::float8 AS wake_count,
        coalesce(sum(r.value) FILTER (WHERE r.metric = 'snapshot_storage_gib_hours'), 0)::float8 AS snapshot_storage_gib_hours,
        coalesce(sum(r.value) FILTER (WHERE r.metric = 'image_build_seconds'), 0)::float8 AS image_build_seconds,
        coalesce(sum(r.value) FILTER (WHERE r.metric = 'image_storage_gib_hours'), 0)::float8 AS image_storage_gib_hours
    FROM usage_records r
    WHERE r.tenant_id = sqlc.arg('tenant_id')
      AND r.period_start >= sqlc.arg('since')
      AND r.period_start < sqlc.arg('until')
      AND (sqlc.narg('project_id')::text IS NULL OR r.project_id = sqlc.narg('project_id'))
      AND (sqlc.narg('project_ids')::text[] IS NULL OR r.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.arg('group_by')::text <> 'custom_image' OR r.metric IN ('image_build_seconds', 'image_storage_gib_hours'))
    GROUP BY 1
),
totals AS (
    SELECT
        coalesce(sum(instance_running_seconds), 0)::float8 AS total_instance_running_seconds,
        coalesce(sum(vcpu_seconds), 0)::float8 AS total_vcpu_seconds,
        coalesce(sum(memory_gib_seconds), 0)::float8 AS total_memory_gib_seconds,
        coalesce(sum(storage_gib_hours), 0)::float8 AS total_storage_gib_hours,
        coalesce(sum(wake_count), 0)::float8 AS total_wake_count,
        coalesce(sum(snapshot_storage_gib_hours), 0)::float8 AS total_snapshot_storage_gib_hours,
        coalesce(sum(image_build_seconds), 0)::float8 AS total_image_build_seconds,
        coalesce(sum(image_storage_gib_hours), 0)::float8 AS total_image_storage_gib_hours,
        count(*)::bigint AS total_groups
    FROM grouped
),
page AS (
    SELECT g.*
    FROM grouped g
    WHERE sqlc.arg('skip_page')::boolean = false
      AND (sqlc.narg('after_key')::text IS NULL
           OR g.instance_running_seconds < sqlc.narg('after_running_seconds')::float8
           OR (g.instance_running_seconds = sqlc.narg('after_running_seconds')::float8
               AND g.key COLLATE "C" > sqlc.narg('after_key')::text COLLATE "C"))
    ORDER BY g.instance_running_seconds DESC, g.key COLLATE "C" ASC
    LIMIT sqlc.narg('page_limit')::bigint
)
SELECT
    (p.key IS NOT NULL)::boolean AS has_item,
    coalesce(p.key, '')::text AS key,
    coalesce(p.instance_running_seconds, 0)::float8 AS instance_running_seconds,
    coalesce(p.vcpu_seconds, 0)::float8 AS vcpu_seconds,
    coalesce(p.memory_gib_seconds, 0)::float8 AS memory_gib_seconds,
    coalesce(p.storage_gib_hours, 0)::float8 AS storage_gib_hours,
    coalesce(p.wake_count, 0)::float8 AS wake_count,
    coalesce(p.snapshot_storage_gib_hours, 0)::float8 AS snapshot_storage_gib_hours,
    coalesce(p.image_build_seconds, 0)::float8 AS image_build_seconds,
    coalesce(p.image_storage_gib_hours, 0)::float8 AS image_storage_gib_hours,
    t.total_instance_running_seconds,
    t.total_vcpu_seconds,
    t.total_memory_gib_seconds,
    t.total_storage_gib_hours,
    t.total_wake_count,
    t.total_snapshot_storage_gib_hours,
    t.total_image_build_seconds,
    t.total_image_storage_gib_hours,
    t.total_groups
FROM totals t
LEFT JOIN page p ON true
WHERE t.total_groups > 0
ORDER BY p.instance_running_seconds DESC, p.key COLLATE "C" ASC;

-- name: LLMUsageReportExportPage :many
WITH raw_groups AS MATERIALIZED (
    SELECT
        (CASE sqlc.arg('group_by')::text
            WHEN 'project' THEN project_id
            WHEN 'member' THEN user_id
            WHEN 'provider' THEN coalesce(provider_id, '')
            WHEN 'model' THEN coalesce(model, '')
            WHEN 'route_group' THEN coalesce(route_group_id, '')
            WHEN 'day' THEN to_char(period_start AT TIME ZONE sqlc.arg('tz')::text, 'YYYY-MM-DD')
            ELSE '' END)::text AS key,
        (CASE WHEN sqlc.arg('group_by')::text = 'model' THEN coalesce(served_model, '') ELSE '' END)::text AS served_model,
        coalesce(cost_currency, '')::text AS cost_currency,
        (cost_status IS NOT DISTINCT FROM 'estimated')::boolean AS estimated,
        (cost_status IS NOT DISTINCT FROM 'subscription')::boolean AS subscription,
        sum(request_count)::bigint AS request_count,
        sum(failed_count)::bigint AS failed_count,
        sum(denied_count)::bigint AS denied_count,
        sum(aborted_count)::bigint AS aborted_count,
        sum(latency_ms)::bigint AS latency_ms,
        sum(usage_reported_count)::bigint AS usage_reported_count,
        sum(input_tokens)::bigint AS input_tokens,
        sum(output_tokens)::bigint AS output_tokens,
        sum(cache_read_tokens)::bigint AS cache_read_tokens,
        sum(cache_write_tokens)::bigint AS cache_write_tokens,
        sum(cache_write_1h_tokens)::bigint AS cache_write_1h_tokens,
        sum(reasoning_tokens)::bigint AS reasoning_tokens,
        sum(web_search_requests)::bigint AS web_search_requests,
        sum(cost_amount)::numeric AS cost_amount,
        sum(attempt_count)::bigint AS attempt_count
    FROM llm_usage_hourly
    WHERE tenant_id = sqlc.arg('tenant_id')
      AND period_start >= sqlc.arg('since')
      AND period_start < sqlc.arg('until')
      AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
      AND (sqlc.narg('project_ids')::text[] IS NULL OR project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.narg('user_id')::text IS NULL OR user_id = sqlc.narg('user_id'))
    GROUP BY 1, 2, 3, 4, 5
),
per_key_currency AS (
    SELECT
        key,
        cost_currency,
        sum(cost_amount)::numeric AS amount
    FROM raw_groups
    WHERE NOT subscription AND estimated AND cost_currency <> ''
    GROUP BY 1, 2
),
per_key_costs AS (
    SELECT
        key,
        jsonb_object_agg(cost_currency, amount::text)::jsonb AS estimated_costs
    FROM per_key_currency
    GROUP BY 1
),
grouped AS MATERIALIZED (
    SELECT
        r.key,
        (CASE WHEN sqlc.arg('group_by')::text = 'model' THEN r.key ELSE '' END)::text AS requested_model,
        (CASE
            WHEN sqlc.arg('group_by')::text = 'model' AND count(DISTINCT r.served_model) = 1
            THEN min(r.served_model)
            ELSE ''
        END)::text AS served_model,
        sum(r.request_count)::bigint AS request_count,
        sum(r.failed_count)::bigint AS failed_count,
        sum(r.denied_count)::bigint AS denied_count,
        sum(r.aborted_count)::bigint AS aborted_count,
        sum(r.latency_ms)::bigint AS latency_ms,
        sum(r.usage_reported_count)::bigint AS usage_reported_count,
        sum(r.input_tokens)::bigint AS input_tokens,
        sum(r.output_tokens)::bigint AS output_tokens,
        sum(r.cache_read_tokens)::bigint AS cache_read_tokens,
        sum(r.cache_write_tokens)::bigint AS cache_write_tokens,
        sum(r.cache_write_1h_tokens)::bigint AS cache_write_1h_tokens,
        sum(r.reasoning_tokens)::bigint AS reasoning_tokens,
        sum(r.web_search_requests)::bigint AS web_search_requests,
        sum(r.attempt_count)::bigint AS attempt_count,
        coalesce(sum(r.request_count) FILTER (WHERE r.subscription), 0)::bigint AS subscription_request_count,
        coalesce(sum(r.request_count) FILTER (WHERE NOT r.subscription AND (NOT r.estimated OR r.cost_currency = '')), 0)::bigint AS unpriced_request_count,
        coalesce(c.estimated_costs, '{}'::jsonb) AS estimated_costs
    FROM raw_groups r
    LEFT JOIN per_key_costs c ON c.key = r.key
    GROUP BY r.key, c.estimated_costs
),
meta AS (
    SELECT
        (SELECT count(*)::bigint FROM grouped) AS total_groups,
        coalesce((SELECT array_agg(c.cost_currency ORDER BY c.cost_currency COLLATE "C") FROM (SELECT DISTINCT cost_currency FROM per_key_currency) c), ARRAY[]::text[])::text[] AS currencies
),
page AS (
    SELECT g.*
    FROM grouped g
    WHERE sqlc.narg('after_key')::text IS NULL
       OR (sqlc.arg('group_by')::text = 'day' AND g.key COLLATE "C" > sqlc.narg('after_key')::text COLLATE "C")
       OR (sqlc.arg('group_by')::text <> 'day'
           AND (g.request_count < sqlc.narg('after_request_count')::bigint
                OR (g.request_count = sqlc.narg('after_request_count')::bigint
                    AND g.key COLLATE "C" > sqlc.narg('after_key')::text COLLATE "C")))
    ORDER BY
        (CASE WHEN sqlc.arg('group_by')::text = 'day' THEN 0::bigint ELSE g.request_count END) DESC,
        g.key COLLATE "C" ASC
    LIMIT sqlc.arg('page_limit')::bigint
)
SELECT
    (p.key IS NOT NULL)::boolean AS has_item,
    coalesce(p.key, '')::text AS key,
    coalesce(p.requested_model, '')::text AS requested_model,
    coalesce(p.served_model, '')::text AS served_model,
    coalesce(p.request_count, 0)::bigint AS request_count,
    coalesce(p.failed_count, 0)::bigint AS failed_count,
    coalesce(p.denied_count, 0)::bigint AS denied_count,
    coalesce(p.aborted_count, 0)::bigint AS aborted_count,
    coalesce(p.latency_ms, 0)::bigint AS latency_ms,
    coalesce(p.usage_reported_count, 0)::bigint AS usage_reported_count,
    coalesce(p.input_tokens, 0)::bigint AS input_tokens,
    coalesce(p.output_tokens, 0)::bigint AS output_tokens,
    coalesce(p.cache_read_tokens, 0)::bigint AS cache_read_tokens,
    coalesce(p.cache_write_tokens, 0)::bigint AS cache_write_tokens,
    coalesce(p.cache_write_1h_tokens, 0)::bigint AS cache_write_1h_tokens,
    coalesce(p.reasoning_tokens, 0)::bigint AS reasoning_tokens,
    coalesce(p.web_search_requests, 0)::bigint AS web_search_requests,
    coalesce(p.attempt_count, 0)::bigint AS attempt_count,
    coalesce(p.subscription_request_count, 0)::bigint AS subscription_request_count,
    coalesce(p.unpriced_request_count, 0)::bigint AS unpriced_request_count,
    coalesce(p.estimated_costs, '{}'::jsonb)::jsonb AS estimated_costs,
    m.total_groups,
    m.currencies
FROM meta m
LEFT JOIN page p ON true
WHERE m.total_groups > 0
ORDER BY
    (CASE WHEN sqlc.arg('group_by')::text = 'day' THEN 0::bigint ELSE p.request_count END) DESC,
    p.key COLLATE "C" ASC;

-- name: GetProjectLLMBudgetAndUsage :one
SELECT
    b.budget_usd_daily,
    b.budget_usd_monthly,
    b.budget_tokens_daily,
    u.usd_daily,
    u.usd_monthly,
    u.tokens_daily
FROM project_llm_budgets b
CROSS JOIN LATERAL (
    SELECT
        coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= sqlc.arg('day_start') AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::double precision AS usd_daily,
        coalesce(sum(e.cost_amount) FILTER (WHERE e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::double precision AS usd_monthly,
        coalesce(sum(coalesce(e.input_tokens, 0) + coalesce(e.output_tokens, 0) + coalesce(e.cache_read_tokens, 0) + coalesce(e.cache_write_tokens, 0)) FILTER (WHERE e.occurred_at >= sqlc.arg('day_start')), 0)::bigint AS tokens_daily
    FROM llm_usage_events e
    WHERE (b.budget_usd_daily IS NOT NULL OR b.budget_usd_monthly IS NOT NULL OR b.budget_tokens_daily IS NOT NULL)
      AND e.tenant_id = sqlc.arg('tenant_id')
      AND e.project_id = sqlc.arg('project_id')
      AND e.occurred_at >= (CASE
          WHEN b.budget_usd_monthly IS NULL AND sqlc.arg('day_start')::timestamptz > sqlc.arg('month_start')::timestamptz
          THEN sqlc.arg('day_start')::timestamptz
          ELSE sqlc.arg('month_start')::timestamptz
      END)
      AND e.occurred_at < coalesce(sqlc.narg('before')::timestamptz, 'infinity'::timestamptz)
) u
WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.project_id = sqlc.arg('project_id');
