-- name: InsertModelRequest :exec
-- 模型请求终态事件（M6 L 阶段 0）：代换路径只有元数据，Token / 费用为空、usage_status = unknown。
-- 同一请求的终态只记一次（(tenant_id, request_id) 唯一）。
INSERT INTO llm_usage_events (
    event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind, target_scope,
    provider_id, usage_status, status, error_class, method, protocol_path, status_code, latency_ms,
    bytes_in, bytes_out, client_aborted, occurred_at
) VALUES (
    sqlc.arg('request_id'), 'request_terminal', sqlc.arg('request_id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'),
    sqlc.arg('user_id'), sqlc.arg('instance_id'), 'instance', sqlc.arg('target_scope'), sqlc.narg('provider_id'),
    'unknown', sqlc.arg('status'), sqlc.arg('error_class'), sqlc.arg('method'), sqlc.arg('protocol_path'),
    sqlc.arg('status_code'), sqlc.arg('latency_ms'), sqlc.arg('bytes_in'), sqlc.arg('bytes_out'),
    sqlc.arg('client_aborted'), sqlc.arg('occurred_at')
) ON CONFLICT (tenant_id, request_id) DO NOTHING;

-- name: LatestModelUsageHour :one
-- 租户最近一个已汇总的小时；汇总从它的前一小时开始重算（覆盖整点附近晚到的事件）。
SELECT max(period_start)::timestamptz AS period_start FROM llm_usage_hourly WHERE tenant_id = $1;

-- name: ListModelUsagePeriods :many
-- 有事件、需要（重新）汇总的完整小时。
SELECT DISTINCT date_trunc('hour', occurred_at)::timestamptz AS period_start FROM llm_usage_events
WHERE tenant_id = $1 AND occurred_at >= sqlc.arg('since') AND occurred_at < sqlc.arg('until')
ORDER BY period_start;

-- name: ModelUsageForPeriod :many
-- 一小时内的请求按维度合计。target_scope 不是维度：同一实例取最近一条事件的值。
SELECT user_id, project_id, instance_id, provider_id, requested_model AS model,
       (array_agg(target_scope ORDER BY occurred_at DESC, event_id DESC))[1]::text AS target_scope,
       count(*)::bigint AS request_count,
       count(*) FILTER (WHERE status = 'failed')::bigint AS failed_count,
       count(*) FILTER (WHERE status = 'denied')::bigint AS denied_count,
       count(*) FILTER (WHERE status = 'aborted')::bigint AS aborted_count,
       sum(latency_ms)::bigint AS latency_ms, sum(bytes_in)::bigint AS bytes_in, sum(bytes_out)::bigint AS bytes_out
FROM llm_usage_events
WHERE tenant_id = $1 AND occurred_at >= sqlc.arg('period_start') AND occurred_at < sqlc.arg('period_end')
GROUP BY user_id, project_id, instance_id, provider_id, requested_model;

-- name: UpsertModelUsageHourly :exec
-- 汇总幂等：同一小时重算时覆盖为新的合计，不累加。
INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model, target_scope,
    period_start, request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('user_id'), sqlc.arg('project_id'), sqlc.arg('instance_id'),
    sqlc.narg('provider_id'), sqlc.narg('model'), sqlc.arg('target_scope'), sqlc.arg('period_start'),
    sqlc.arg('request_count'), sqlc.arg('failed_count'), sqlc.arg('denied_count'), sqlc.arg('aborted_count'),
    sqlc.arg('latency_ms'), sqlc.arg('bytes_in'), sqlc.arg('bytes_out'))
ON CONFLICT (tenant_id, user_id, project_id, instance_id, provider_id, model, period_start) DO UPDATE SET
    target_scope = EXCLUDED.target_scope, request_count = EXCLUDED.request_count, failed_count = EXCLUDED.failed_count,
    denied_count = EXCLUDED.denied_count, aborted_count = EXCLUDED.aborted_count,
    latency_ms = EXCLUDED.latency_ms, bytes_in = EXCLUDED.bytes_in, bytes_out = EXCLUDED.bytes_out, updated_at = now()
WHERE llm_usage_hourly.tenant_id = sqlc.arg('tenant_id');

-- name: PruneModelUsageEvents :execrows
DELETE FROM llm_usage_events WHERE tenant_id = $1 AND occurred_at < sqlc.arg('before');

-- name: PruneModelUsageHourly :execrows
DELETE FROM llm_usage_hourly WHERE tenant_id = $1 AND period_start < sqlc.arg('before');

-- name: ListModelUsageTenants :many
-- 汇总与清理任务逐租户执行（平台作用域只用于列出租户；账本查询都在租户作用域内）。
SELECT id FROM tenants ORDER BY id;
