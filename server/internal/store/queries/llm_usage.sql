-- name: InsertModelRequest :execrows
INSERT INTO llm_usage_events (
    event_id, event_kind, request_id, attempt_id, tenant_id, project_id, user_id, instance_id, caller_kind, virtual_key_id, target_scope,
    provider_id, route_group_id, revision_id, account_id, requested_model, served_model, backend_request_id,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens, web_search_requests,
    stop_reason, stream,
    usage_status, status, error_class, method, protocol_path, status_code, latency_ms,
    bytes_in, bytes_out, session_hash, system_bytes, tools_bytes, messages_bytes,
    client_aborted, price_snapshot, cost_amount, cost_currency, cost_status, cost_source, occurred_at,
    first_byte_ms, client_protocol
) VALUES (
    sqlc.arg('request_id'), 'request_terminal', sqlc.arg('request_id'), sqlc.narg('attempt_id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'),
    sqlc.arg('user_id'), sqlc.arg('instance_id'), sqlc.arg('caller_kind'), sqlc.narg('virtual_key_id'), sqlc.arg('target_scope'),
    sqlc.narg('provider_id'),
    sqlc.narg('route_group_id'), sqlc.narg('revision_id'), sqlc.narg('account_id'), sqlc.narg('requested_model'),
    sqlc.narg('served_model'), sqlc.narg('backend_request_id'), sqlc.narg('input_tokens'), sqlc.narg('output_tokens'),
    sqlc.narg('cache_read_tokens'), sqlc.narg('cache_write_tokens'), sqlc.narg('cache_write_1h_tokens'), sqlc.narg('reasoning_tokens'),
    sqlc.narg('web_search_requests'), sqlc.narg('stop_reason'), sqlc.narg('stream'),
    sqlc.arg('usage_status'), sqlc.arg('status'), sqlc.arg('error_class'), sqlc.arg('method'), sqlc.arg('protocol_path'),
    sqlc.arg('status_code'), sqlc.arg('latency_ms'), sqlc.arg('bytes_in'), sqlc.arg('bytes_out'),
    sqlc.narg('session_hash'), sqlc.narg('system_bytes'), sqlc.narg('tools_bytes'), sqlc.narg('messages_bytes'),
    sqlc.arg('client_aborted'), sqlc.narg('price_snapshot'), sqlc.narg('cost_amount'), sqlc.narg('cost_currency'),
    sqlc.narg('cost_status'), sqlc.narg('cost_source'), sqlc.arg('occurred_at'), sqlc.narg('first_byte_ms'),
    sqlc.narg('client_protocol')
) ON CONFLICT (tenant_id, request_id) DO NOTHING;

-- name: InsertModelRequestWithLateMark :execrows
-- 单语句原子写入请求终态事件并在确实插入且落在两小时前时写入跨小时重算标记，避免重复与额外往返。
WITH ins AS (
    INSERT INTO llm_usage_events (
        event_id, event_kind, request_id, attempt_id, tenant_id, project_id, user_id, instance_id, caller_kind, virtual_key_id, target_scope,
        provider_id, route_group_id, revision_id, account_id, requested_model, served_model, backend_request_id,
        input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens, web_search_requests,
        stop_reason, stream,
        usage_status, status, error_class, method, protocol_path, status_code, latency_ms,
        bytes_in, bytes_out, session_hash, system_bytes, tools_bytes, messages_bytes,
        client_aborted, price_snapshot, cost_amount, cost_currency, cost_status, cost_source, occurred_at,
        first_byte_ms, client_protocol
    ) VALUES (
        sqlc.arg('request_id'), 'request_terminal', sqlc.arg('request_id'), sqlc.narg('attempt_id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'),
        sqlc.arg('user_id'), sqlc.arg('instance_id'), sqlc.arg('caller_kind'), sqlc.narg('virtual_key_id'), sqlc.arg('target_scope'),
        sqlc.narg('provider_id'),
        sqlc.narg('route_group_id'), sqlc.narg('revision_id'), sqlc.narg('account_id'), sqlc.narg('requested_model'),
        sqlc.narg('served_model'), sqlc.narg('backend_request_id'), sqlc.narg('input_tokens'), sqlc.narg('output_tokens'),
        sqlc.narg('cache_read_tokens'), sqlc.narg('cache_write_tokens'), sqlc.narg('cache_write_1h_tokens'), sqlc.narg('reasoning_tokens'),
        sqlc.narg('web_search_requests'), sqlc.narg('stop_reason'), sqlc.narg('stream'),
        sqlc.arg('usage_status'), sqlc.arg('status'), sqlc.arg('error_class'), sqlc.arg('method'), sqlc.arg('protocol_path'),
        sqlc.arg('status_code'), sqlc.arg('latency_ms'), sqlc.arg('bytes_in'), sqlc.arg('bytes_out'),
        sqlc.narg('session_hash'), sqlc.narg('system_bytes'), sqlc.narg('tools_bytes'), sqlc.narg('messages_bytes'),
        sqlc.arg('client_aborted'), sqlc.narg('price_snapshot'), sqlc.narg('cost_amount'), sqlc.narg('cost_currency'),
        sqlc.narg('cost_status'), sqlc.narg('cost_source'), sqlc.arg('occurred_at'), sqlc.narg('first_byte_ms'),
        sqlc.narg('client_protocol')
    ) ON CONFLICT (tenant_id, request_id) DO NOTHING
    RETURNING 1
),
mark AS (
    INSERT INTO llm_usage_rollup_marks (tenant_id, period_start)
    SELECT sqlc.arg('tenant_id'), date_trunc('hour', sqlc.arg('occurred_at')::timestamptz, 'UTC')
    WHERE EXISTS (SELECT 1 FROM ins)
      AND date_trunc('hour', sqlc.arg('occurred_at')::timestamptz, 'UTC') < now() - interval '2 hours'
    ON CONFLICT (tenant_id, period_start) DO UPDATE SET updated_at = now()
)
SELECT 1 FROM ins;

-- name: LatestModelUsageHour :one
SELECT max(period_start)::timestamptz AS period_start FROM llm_usage_hourly WHERE tenant_id = $1;

-- name: ListModelUsagePeriods :many
SELECT DISTINCT date_trunc('hour', t.occurred_at)::timestamptz AS period_start FROM (
    SELECT occurred_at FROM llm_usage_events
    WHERE tenant_id = sqlc.arg('tenant_id')::text AND occurred_at >= sqlc.arg('since')::timestamptz
      AND occurred_at < sqlc.arg('until')::timestamptz
    UNION ALL
    SELECT occurred_at FROM llm_attempt_usage_events
    WHERE tenant_id = sqlc.arg('tenant_id')::text AND occurred_at >= sqlc.arg('since')::timestamptz
      AND occurred_at < sqlc.arg('until')::timestamptz
) t
ORDER BY period_start;

-- name: MarkLateModelUsageHour :exec
-- 跨小时更正：账本行落在汇总不会自动重算的小时（早于两小时之前开始）时，在写入的同一事务中标记该小时，汇总任务随后重算。
-- DO UPDATE 持有行锁：汇总删除标记时会等这次写入提交，之后读取事件就能看到它。
INSERT INTO llm_usage_rollup_marks (tenant_id, period_start)
SELECT sqlc.arg('tenant_id'), sqlc.arg('period_start')::timestamptz
WHERE sqlc.arg('period_start')::timestamptz < now() - interval '2 hours'
ON CONFLICT (tenant_id, period_start) DO UPDATE SET updated_at = now();

-- name: ListModelUsageRollupMarks :many
SELECT period_start FROM llm_usage_rollup_marks
WHERE tenant_id = sqlc.arg('tenant_id') AND period_start < sqlc.arg('until')
ORDER BY period_start;

-- name: ListModelUsageRollupWorkPlatform :many
-- scope: platform 跨租户发现需要小时汇总或清理窗口外标记的 (tenant_id, period_start) 工作项，避免对空闲租户逐个开事务。
WITH tenant_since AS MATERIALIZED (
    SELECT t.id AS tenant_id,
           GREATEST(
               sqlc.arg('floor')::timestamptz,
               COALESCE(lh.period_start - interval '1 hour', sqlc.arg('floor')::timestamptz)
           ) AS since
    FROM tenants t
    LEFT JOIN LATERAL (
        SELECT h.period_start
        FROM llm_usage_hourly h
        WHERE h.tenant_id = t.id
        ORDER BY h.period_start DESC
        LIMIT 1
    ) lh ON true
)
SELECT ts.tenant_id, w.period_start
FROM tenant_since ts
CROSS JOIN LATERAL (
    SELECT date_trunc('hour', e.occurred_at)::timestamptz AS period_start
    FROM llm_usage_events e
    WHERE e.tenant_id = ts.tenant_id
      AND e.occurred_at >= ts.since
      AND e.occurred_at < sqlc.arg('until')::timestamptz
    UNION
    SELECT date_trunc('hour', a.occurred_at)::timestamptz AS period_start
    FROM llm_attempt_usage_events a
    WHERE a.tenant_id = ts.tenant_id
      AND a.occurred_at >= ts.since
      AND a.occurred_at < sqlc.arg('until')::timestamptz
    UNION
    SELECT m.period_start::timestamptz AS period_start
    FROM llm_usage_rollup_marks m
    WHERE m.tenant_id = ts.tenant_id
      AND m.period_start < sqlc.arg('until')::timestamptz
) w
ORDER BY ts.tenant_id ASC, w.period_start ASC;

-- name: DeleteModelUsageRollupMark :execrows
-- 重算一个小时之前先删除它的标记（同一事务，在读取事件之前）。
DELETE FROM llm_usage_rollup_marks WHERE tenant_id = sqlc.arg('tenant_id') AND period_start = sqlc.arg('period_start');

-- name: InsertLLMAttemptUsage :execrows
INSERT INTO llm_attempt_usage_events (
    event_id, tenant_id, request_id, attempt_id, attempt_no, project_id, user_id, instance_id, caller_kind, virtual_key_id,
    target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, served_model, status, error_class,
    usage_status, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens,
    web_search_requests, price_snapshot, cost_amount, cost_currency, cost_status, cost_source, occurred_at
)
SELECT a.attempt_id, a.tenant_id, a.request_id, a.attempt_id, a.attempt_no, a.project_id, a.user_id, a.instance_id,
    a.caller_kind, a.virtual_key_id, a.target_scope, a.route_group_id, a.revision_id, a.provider_id, a.account_id,
    a.requested_model, sqlc.narg('served_model'), sqlc.arg('status'), sqlc.arg('error_class'), sqlc.arg('usage_status'),
    sqlc.narg('input_tokens'), sqlc.narg('output_tokens'), sqlc.narg('cache_read_tokens'), sqlc.narg('cache_write_tokens'),
    sqlc.narg('cache_write_1h_tokens'), sqlc.narg('reasoning_tokens'),
    sqlc.narg('web_search_requests'), sqlc.narg('price_snapshot'), sqlc.narg('cost_amount'), sqlc.narg('cost_currency'),
    sqlc.narg('cost_status'), sqlc.narg('cost_source'), sqlc.arg('occurred_at')
FROM llm_attempts a
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.request_id = sqlc.arg('request_id') AND a.attempt_id = sqlc.arg('attempt_id')
ON CONFLICT (tenant_id, request_id, attempt_id) DO NOTHING;

-- name: ModelUsageForPeriod :many
-- 失败切换的尝试用量（terminal=false）仅计入尝试数、Token 与费用，不重复增加请求数。
SELECT user_id, project_id, instance_id, provider_id, requested_model AS model, served_model, route_group_id,
       cost_currency, cost_basis, cost_source, cost_status,
       (array_agg(target_scope ORDER BY occurred_at DESC, event_id DESC))[1]::text AS target_scope,
       count(*) FILTER (WHERE terminal)::bigint AS request_count,
       count(*) FILTER (WHERE terminal AND status = 'failed')::bigint AS failed_count,
       count(*) FILTER (WHERE terminal AND status = 'denied')::bigint AS denied_count,
       count(*) FILTER (WHERE terminal AND status = 'aborted')::bigint AS aborted_count,
       count(*) FILTER (WHERE has_attempt)::bigint AS attempt_count,
       coalesce(sum(latency_ms), 0)::bigint AS latency_ms, coalesce(sum(bytes_in), 0)::bigint AS bytes_in,
       coalesce(sum(bytes_out), 0)::bigint AS bytes_out,
       count(*) FILTER (WHERE terminal AND usage_status <> 'unknown')::bigint AS usage_reported_count,
       coalesce(sum(input_tokens), 0)::bigint AS input_tokens, coalesce(sum(output_tokens), 0)::bigint AS output_tokens,
       coalesce(sum(cache_read_tokens), 0)::bigint AS cache_read_tokens,
       coalesce(sum(cache_write_tokens), 0)::bigint AS cache_write_tokens,
       coalesce(sum(cache_write_1h_tokens), 0)::bigint AS cache_write_1h_tokens,
       coalesce(sum(reasoning_tokens), 0)::bigint AS reasoning_tokens,
       coalesce(sum(web_search_requests), 0)::bigint AS web_search_requests,
       coalesce(sum(cost_amount), 0)::numeric AS cost_amount
FROM (
    SELECT true AS terminal, attempt_id IS NOT NULL AS has_attempt, event_id, user_id, project_id, instance_id, provider_id,
           requested_model, served_model, route_group_id, cost_currency, cost_basis, cost_source, cost_status, target_scope,
           status, usage_status, latency_ms, bytes_in, bytes_out, input_tokens, output_tokens, cache_read_tokens,
           cache_write_tokens, cache_write_1h_tokens, reasoning_tokens, web_search_requests, cost_amount, occurred_at
    FROM llm_usage_events
    WHERE tenant_id = sqlc.arg('tenant_id')::text AND occurred_at >= sqlc.arg('period_start')::timestamptz
      AND occurred_at < sqlc.arg('period_end')::timestamptz
    UNION ALL
    SELECT false, true, event_id, user_id, project_id, instance_id, provider_id, requested_model, served_model,
           route_group_id, cost_currency, cost_basis, cost_source, cost_status, target_scope, status, usage_status,
           0::bigint, 0::bigint, 0::bigint, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
           cache_write_1h_tokens, reasoning_tokens, web_search_requests, cost_amount, occurred_at
    FROM llm_attempt_usage_events
    WHERE tenant_id = sqlc.arg('tenant_id')::text AND occurred_at >= sqlc.arg('period_start')::timestamptz
      AND occurred_at < sqlc.arg('period_end')::timestamptz
) e
GROUP BY user_id, project_id, instance_id, provider_id, requested_model, served_model, route_group_id,
         cost_currency, cost_basis, cost_source, cost_status;

-- name: DeleteModelUsageHour :execrows
-- 按小时整删重算（同一事务），避免维度演进留下旧行或重跑放大。
DELETE FROM llm_usage_hourly WHERE tenant_id = $1 AND period_start = sqlc.arg('period_start');

-- name: InsertModelUsageHourly :exec
INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model, served_model, route_group_id,
    cost_currency, cost_basis, cost_source, cost_status, target_scope, period_start, request_count, failed_count,
    denied_count, aborted_count, latency_ms, bytes_in, bytes_out, usage_reported_count, input_tokens, output_tokens,
    cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens, web_search_requests, cost_amount, attempt_count)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('user_id'), sqlc.arg('project_id'), sqlc.arg('instance_id'),
    sqlc.narg('provider_id'), sqlc.narg('model'), sqlc.narg('served_model'), sqlc.narg('route_group_id'), sqlc.narg('cost_currency'),
    sqlc.narg('cost_basis'), sqlc.narg('cost_source'), sqlc.narg('cost_status'), sqlc.arg('target_scope'),
    sqlc.arg('period_start'), sqlc.arg('request_count'), sqlc.arg('failed_count'), sqlc.arg('denied_count'),
    sqlc.arg('aborted_count'), sqlc.arg('latency_ms'), sqlc.arg('bytes_in'), sqlc.arg('bytes_out'),
    sqlc.arg('usage_reported_count'), sqlc.arg('input_tokens'), sqlc.arg('output_tokens'), sqlc.arg('cache_read_tokens'),
    sqlc.arg('cache_write_tokens'), sqlc.arg('cache_write_1h_tokens'), sqlc.arg('reasoning_tokens'), sqlc.arg('web_search_requests'),
    coalesce(sqlc.narg('cost_amount')::numeric, 0), sqlc.arg('attempt_count'));

-- name: InsertModelUsageHourlyBatch :exec
-- 小时级模型用量汇总批量写入：可空文本列以 '+' 前缀编码非空值、空串经 array_replace 转为 NULL，再经 substr 还原精确 NULL/空串语义。
INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model, served_model, route_group_id,
    cost_currency, cost_basis, cost_source, cost_status, target_scope, period_start, request_count, failed_count,
    denied_count, aborted_count, latency_ms, bytes_in, bytes_out, usage_reported_count, input_tokens, output_tokens,
    cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens, web_search_requests, cost_amount, attempt_count)
SELECT unnest(sqlc.arg('ids')::text[]),
       sqlc.arg('tenant_id')::text,
       unnest(sqlc.arg('user_ids')::text[]),
       unnest(sqlc.arg('project_ids')::text[]),
       unnest(sqlc.arg('instance_ids')::text[]),
       substr(unnest(array_replace(sqlc.arg('provider_ids')::text[], '', NULL)), 2),
       substr(unnest(array_replace(sqlc.arg('models')::text[], '', NULL)), 2),
       substr(unnest(array_replace(sqlc.arg('served_models')::text[], '', NULL)), 2),
       substr(unnest(array_replace(sqlc.arg('route_group_ids')::text[], '', NULL)), 2),
       substr(unnest(array_replace(sqlc.arg('cost_currencies')::text[], '', NULL)), 2),
       substr(unnest(array_replace(sqlc.arg('cost_bases')::text[], '', NULL)), 2),
       substr(unnest(array_replace(sqlc.arg('cost_sources')::text[], '', NULL)), 2),
       substr(unnest(array_replace(sqlc.arg('cost_statuses')::text[], '', NULL)), 2),
       unnest(sqlc.arg('target_scopes')::text[]),
       sqlc.arg('period_start')::timestamptz,
       unnest(sqlc.arg('request_counts')::bigint[]),
       unnest(sqlc.arg('failed_counts')::bigint[]),
       unnest(sqlc.arg('denied_counts')::bigint[]),
       unnest(sqlc.arg('aborted_counts')::bigint[]),
       unnest(sqlc.arg('latency_ms_list')::bigint[]),
       unnest(sqlc.arg('bytes_in_list')::bigint[]),
       unnest(sqlc.arg('bytes_out_list')::bigint[]),
       unnest(sqlc.arg('usage_reported_counts')::bigint[]),
       unnest(sqlc.arg('input_tokens_list')::bigint[]),
       unnest(sqlc.arg('output_tokens_list')::bigint[]),
       unnest(sqlc.arg('cache_read_tokens_list')::bigint[]),
       unnest(sqlc.arg('cache_write_tokens_list')::bigint[]),
       unnest(sqlc.arg('cache_write_1h_tokens_list')::bigint[]),
       unnest(sqlc.arg('reasoning_tokens_list')::bigint[]),
       unnest(sqlc.arg('web_search_requests_list')::bigint[]),
       unnest(sqlc.arg('cost_amounts')::numeric[]),
       unnest(sqlc.arg('attempt_counts')::bigint[]);

-- name: LLMUsageReport :many
SELECT (CASE sqlc.arg('group_by')::text
            WHEN 'project' THEN project_id
            WHEN 'member' THEN user_id
            WHEN 'provider' THEN coalesce(provider_id, '')
            WHEN 'model' THEN coalesce(model, '')
            WHEN 'route_group' THEN coalesce(route_group_id, '')
            WHEN 'day' THEN to_char(period_start AT TIME ZONE sqlc.arg('tz')::text, 'YYYY-MM-DD')
            WHEN 'hour' THEN to_char(period_start AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
            ELSE '' END)::text AS key,
       (CASE WHEN sqlc.arg('group_by')::text = 'model' THEN coalesce(model, '') ELSE '' END)::text AS requested_model,
       (CASE WHEN sqlc.arg('group_by')::text = 'model' THEN coalesce(served_model, '') ELSE '' END)::text AS served_model,
       coalesce(cost_currency, '')::text AS cost_currency,
       (cost_status IS NOT DISTINCT FROM 'estimated')::boolean AS estimated,
       (cost_status IS NOT DISTINCT FROM 'subscription')::boolean AS subscription,
       sum(request_count)::bigint AS request_count, sum(failed_count)::bigint AS failed_count,
       sum(denied_count)::bigint AS denied_count, sum(aborted_count)::bigint AS aborted_count,
       sum(latency_ms)::bigint AS latency_ms, sum(usage_reported_count)::bigint AS usage_reported_count,
       sum(input_tokens)::bigint AS input_tokens, sum(output_tokens)::bigint AS output_tokens,
       sum(cache_read_tokens)::bigint AS cache_read_tokens, sum(cache_write_tokens)::bigint AS cache_write_tokens,
       sum(cache_write_1h_tokens)::bigint AS cache_write_1h_tokens, sum(reasoning_tokens)::bigint AS reasoning_tokens,
       sum(web_search_requests)::bigint AS web_search_requests,
       sum(cost_amount)::text AS cost_amount, sum(attempt_count)::bigint AS attempt_count
FROM llm_usage_hourly
WHERE tenant_id = sqlc.arg('tenant_id') AND period_start >= sqlc.arg('since') AND period_start < sqlc.arg('until')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.arg('project_id'))
  AND (sqlc.narg('project_ids')::text[] IS NULL OR project_id = ANY(sqlc.narg('project_ids')::text[]))
  AND (sqlc.narg('user_id')::text IS NULL OR user_id = sqlc.narg('user_id'))
GROUP BY 1, 2, 3, 4, 5, 6;

-- name: ListLLMUsageRequests :many
-- 先在 page CTE 中按过滤条件与游标分页截断到 page_limit 行，再仅对当前页做 llm_attempts / model_providers / LATERAL 聚合。
-- 四个互斥分支按 One-Time Filter 路由，保证预编译通用计划（Call #6+）仍命中对应局部索引且不重复不漏行：
-- 1. page_retried:        retried_only = true -> llm_attempts(attempt_no = 2)
-- 2. page_error_class:    retried_only = false AND error_class 非空且 <> 'none' -> llm_usage_events_tenant_error_class
-- 3. page_non_ok_status:  retried_only = false AND error_class 为空或 'none' AND status 非空且 <> 'succeeded' -> llm_usage_events_tenant_non_ok_status
-- 4. page_all:            其余组合 -> llm_usage_events_tenant_occurred(_event)
WITH page_all AS (
    SELECT e.event_id, e.request_id, e.attempt_id, e.tenant_id, e.occurred_at, e.project_id, e.user_id,
           e.requested_model, e.served_model, e.input_tokens, e.output_tokens, e.cache_read_tokens,
           e.cache_write_tokens, e.cache_write_1h_tokens, e.reasoning_tokens, e.stop_reason, e.stream,
           e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
           e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
           e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
           e.protocol_path, e.client_protocol, e.latency_ms, e.first_byte_ms,
           e.cost_amount, e.cost_currency, e.cost_status
    FROM llm_usage_events e
    WHERE coalesce(sqlc.narg('retried_only')::boolean, false) = false
      AND e.tenant_id = sqlc.arg('tenant_id') AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
      AND sqlc.narg('project_id')::text IS NULL
      AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND sqlc.narg('user_id')::text IS NULL
      AND (sqlc.narg('model')::text IS NULL
           OR strpos(lower(coalesce(e.requested_model, '')), lower(sqlc.narg('model'))) > 0
           OR strpos(lower(coalesce(e.served_model, '')), lower(sqlc.narg('model'))) > 0)
      AND (sqlc.narg('status')::text IS NULL OR sqlc.narg('status')::text = 'succeeded')
      AND (sqlc.narg('status')::text IS NULL OR e.status = sqlc.narg('status'))
      AND sqlc.narg('provider_id')::text IS NULL
      AND sqlc.narg('route_group_id')::text IS NULL
      AND sqlc.narg('virtual_key_id')::text IS NULL
      AND (sqlc.narg('error_class')::text IS NULL OR sqlc.narg('error_class')::text = 'none')
      AND (sqlc.narg('error_class')::text IS NULL OR e.error_class = sqlc.narg('error_class'))
      AND (sqlc.narg('status_code')::int IS NULL OR e.status_code = sqlc.narg('status_code'))
      AND e.occurred_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
           OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY e.occurred_at DESC, e.event_id DESC
    LIMIT sqlc.arg('page_limit')
),
page_virtual_key AS (
    SELECT e.event_id, e.request_id, e.attempt_id, e.tenant_id, e.occurred_at, e.project_id, e.user_id,
           e.requested_model, e.served_model, e.input_tokens, e.output_tokens, e.cache_read_tokens,
           e.cache_write_tokens, e.cache_write_1h_tokens, e.reasoning_tokens, e.stop_reason, e.stream,
           e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
           e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
           e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
           e.protocol_path, e.client_protocol, e.latency_ms, e.first_byte_ms,
           e.cost_amount, e.cost_currency, e.cost_status
    FROM llm_usage_events e
    WHERE coalesce(sqlc.narg('retried_only')::boolean, false) = false
      AND (sqlc.narg('error_class')::text IS NULL OR sqlc.narg('error_class')::text = 'none')
      AND (sqlc.narg('status')::text IS NULL OR sqlc.narg('status')::text = 'succeeded')
      AND sqlc.narg('virtual_key_id')::text IS NOT NULL
      AND e.tenant_id = sqlc.arg('tenant_id')
      AND e.virtual_key_id = sqlc.narg('virtual_key_id')
      AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
      AND (sqlc.narg('project_id')::text IS NULL OR e.project_id = sqlc.narg('project_id'))
      AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.narg('user_id')::text IS NULL OR e.user_id = sqlc.narg('user_id'))
      AND (sqlc.narg('model')::text IS NULL
           OR strpos(lower(coalesce(e.requested_model, '')), lower(sqlc.narg('model'))) > 0
           OR strpos(lower(coalesce(e.served_model, '')), lower(sqlc.narg('model'))) > 0)
      AND (sqlc.narg('status')::text IS NULL OR e.status = sqlc.narg('status'))
      AND (sqlc.narg('provider_id')::text IS NULL OR e.provider_id = sqlc.narg('provider_id'))
      AND (sqlc.narg('route_group_id')::text IS NULL OR e.route_group_id = sqlc.narg('route_group_id'))
      AND (sqlc.narg('error_class')::text IS NULL OR e.error_class = sqlc.narg('error_class'))
      AND (sqlc.narg('status_code')::int IS NULL OR e.status_code = sqlc.narg('status_code'))
      AND e.occurred_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
           OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY e.occurred_at DESC, e.event_id DESC
    LIMIT sqlc.arg('page_limit')
),
page_user AS (
    SELECT e.event_id, e.request_id, e.attempt_id, e.tenant_id, e.occurred_at, e.project_id, e.user_id,
           e.requested_model, e.served_model, e.input_tokens, e.output_tokens, e.cache_read_tokens,
           e.cache_write_tokens, e.cache_write_1h_tokens, e.reasoning_tokens, e.stop_reason, e.stream,
           e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
           e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
           e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
           e.protocol_path, e.client_protocol, e.latency_ms, e.first_byte_ms,
           e.cost_amount, e.cost_currency, e.cost_status
    FROM llm_usage_events e
    WHERE coalesce(sqlc.narg('retried_only')::boolean, false) = false
      AND (sqlc.narg('error_class')::text IS NULL OR sqlc.narg('error_class')::text = 'none')
      AND (sqlc.narg('status')::text IS NULL OR sqlc.narg('status')::text = 'succeeded')
      AND sqlc.narg('virtual_key_id')::text IS NULL
      AND sqlc.narg('user_id')::text IS NOT NULL
      AND e.tenant_id = sqlc.arg('tenant_id')
      AND e.user_id = sqlc.narg('user_id')
      AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
      AND (sqlc.narg('project_id')::text IS NULL OR e.project_id = sqlc.narg('project_id'))
      AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.narg('model')::text IS NULL
           OR strpos(lower(coalesce(e.requested_model, '')), lower(sqlc.narg('model'))) > 0
           OR strpos(lower(coalesce(e.served_model, '')), lower(sqlc.narg('model'))) > 0)
      AND (sqlc.narg('status')::text IS NULL OR e.status = sqlc.narg('status'))
      AND (sqlc.narg('provider_id')::text IS NULL OR e.provider_id = sqlc.narg('provider_id'))
      AND (sqlc.narg('route_group_id')::text IS NULL OR e.route_group_id = sqlc.narg('route_group_id'))
      AND (sqlc.narg('error_class')::text IS NULL OR e.error_class = sqlc.narg('error_class'))
      AND (sqlc.narg('status_code')::int IS NULL OR e.status_code = sqlc.narg('status_code'))
      AND e.occurred_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
           OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY e.occurred_at DESC, e.event_id DESC
    LIMIT sqlc.arg('page_limit')
),
page_project AS (
    SELECT e.event_id, e.request_id, e.attempt_id, e.tenant_id, e.occurred_at, e.project_id, e.user_id,
           e.requested_model, e.served_model, e.input_tokens, e.output_tokens, e.cache_read_tokens,
           e.cache_write_tokens, e.cache_write_1h_tokens, e.reasoning_tokens, e.stop_reason, e.stream,
           e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
           e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
           e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
           e.protocol_path, e.client_protocol, e.latency_ms, e.first_byte_ms,
           e.cost_amount, e.cost_currency, e.cost_status
    FROM llm_usage_events e
    WHERE coalesce(sqlc.narg('retried_only')::boolean, false) = false
      AND (sqlc.narg('error_class')::text IS NULL OR sqlc.narg('error_class')::text = 'none')
      AND (sqlc.narg('status')::text IS NULL OR sqlc.narg('status')::text = 'succeeded')
      AND sqlc.narg('virtual_key_id')::text IS NULL
      AND sqlc.narg('user_id')::text IS NULL
      AND sqlc.narg('project_id')::text IS NOT NULL
      AND e.tenant_id = sqlc.arg('tenant_id')
      AND e.project_id = sqlc.narg('project_id')
      AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
      AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.narg('model')::text IS NULL
           OR strpos(lower(coalesce(e.requested_model, '')), lower(sqlc.narg('model'))) > 0
           OR strpos(lower(coalesce(e.served_model, '')), lower(sqlc.narg('model'))) > 0)
      AND (sqlc.narg('status')::text IS NULL OR e.status = sqlc.narg('status'))
      AND (sqlc.narg('provider_id')::text IS NULL OR e.provider_id = sqlc.narg('provider_id'))
      AND (sqlc.narg('route_group_id')::text IS NULL OR e.route_group_id = sqlc.narg('route_group_id'))
      AND (sqlc.narg('error_class')::text IS NULL OR e.error_class = sqlc.narg('error_class'))
      AND (sqlc.narg('status_code')::int IS NULL OR e.status_code = sqlc.narg('status_code'))
      AND e.occurred_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
           OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY e.occurred_at DESC, e.event_id DESC
    LIMIT sqlc.arg('page_limit')
),
page_route_group AS (
    SELECT e.event_id, e.request_id, e.attempt_id, e.tenant_id, e.occurred_at, e.project_id, e.user_id,
           e.requested_model, e.served_model, e.input_tokens, e.output_tokens, e.cache_read_tokens,
           e.cache_write_tokens, e.cache_write_1h_tokens, e.reasoning_tokens, e.stop_reason, e.stream,
           e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
           e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
           e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
           e.protocol_path, e.client_protocol, e.latency_ms, e.first_byte_ms,
           e.cost_amount, e.cost_currency, e.cost_status
    FROM llm_usage_events e
    WHERE coalesce(sqlc.narg('retried_only')::boolean, false) = false
      AND (sqlc.narg('error_class')::text IS NULL OR sqlc.narg('error_class')::text = 'none')
      AND (sqlc.narg('status')::text IS NULL OR sqlc.narg('status')::text = 'succeeded')
      AND sqlc.narg('virtual_key_id')::text IS NULL
      AND sqlc.narg('user_id')::text IS NULL
      AND sqlc.narg('project_id')::text IS NULL
      AND sqlc.narg('route_group_id')::text IS NOT NULL
      AND e.tenant_id = sqlc.arg('tenant_id')
      AND e.route_group_id = sqlc.narg('route_group_id')
      AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
      AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.narg('model')::text IS NULL
           OR strpos(lower(coalesce(e.requested_model, '')), lower(sqlc.narg('model'))) > 0
           OR strpos(lower(coalesce(e.served_model, '')), lower(sqlc.narg('model'))) > 0)
      AND (sqlc.narg('status')::text IS NULL OR e.status = sqlc.narg('status'))
      AND (sqlc.narg('provider_id')::text IS NULL OR e.provider_id = sqlc.narg('provider_id'))
      AND (sqlc.narg('error_class')::text IS NULL OR e.error_class = sqlc.narg('error_class'))
      AND (sqlc.narg('status_code')::int IS NULL OR e.status_code = sqlc.narg('status_code'))
      AND e.occurred_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
           OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY e.occurred_at DESC, e.event_id DESC
    LIMIT sqlc.arg('page_limit')
),
page_provider AS (
    SELECT e.event_id, e.request_id, e.attempt_id, e.tenant_id, e.occurred_at, e.project_id, e.user_id,
           e.requested_model, e.served_model, e.input_tokens, e.output_tokens, e.cache_read_tokens,
           e.cache_write_tokens, e.cache_write_1h_tokens, e.reasoning_tokens, e.stop_reason, e.stream,
           e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
           e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
           e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
           e.protocol_path, e.client_protocol, e.latency_ms, e.first_byte_ms,
           e.cost_amount, e.cost_currency, e.cost_status
    FROM llm_usage_events e
    WHERE coalesce(sqlc.narg('retried_only')::boolean, false) = false
      AND (sqlc.narg('error_class')::text IS NULL OR sqlc.narg('error_class')::text = 'none')
      AND (sqlc.narg('status')::text IS NULL OR sqlc.narg('status')::text = 'succeeded')
      AND sqlc.narg('virtual_key_id')::text IS NULL
      AND sqlc.narg('user_id')::text IS NULL
      AND sqlc.narg('project_id')::text IS NULL
      AND sqlc.narg('route_group_id')::text IS NULL
      AND sqlc.narg('provider_id')::text IS NOT NULL
      AND e.tenant_id = sqlc.arg('tenant_id')
      AND e.provider_id = sqlc.narg('provider_id')
      AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
      AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.narg('model')::text IS NULL
           OR strpos(lower(coalesce(e.requested_model, '')), lower(sqlc.narg('model'))) > 0
           OR strpos(lower(coalesce(e.served_model, '')), lower(sqlc.narg('model'))) > 0)
      AND (sqlc.narg('status')::text IS NULL OR e.status = sqlc.narg('status'))
      AND (sqlc.narg('error_class')::text IS NULL OR e.error_class = sqlc.narg('error_class'))
      AND (sqlc.narg('status_code')::int IS NULL OR e.status_code = sqlc.narg('status_code'))
      AND e.occurred_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
           OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY e.occurred_at DESC, e.event_id DESC
    LIMIT sqlc.arg('page_limit')
),
page_non_ok_status AS (
    SELECT e.event_id, e.request_id, e.attempt_id, e.tenant_id, e.occurred_at, e.project_id, e.user_id,
           e.requested_model, e.served_model, e.input_tokens, e.output_tokens, e.cache_read_tokens,
           e.cache_write_tokens, e.cache_write_1h_tokens, e.reasoning_tokens, e.stop_reason, e.stream,
           e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
           e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
           e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
           e.protocol_path, e.client_protocol, e.latency_ms, e.first_byte_ms,
           e.cost_amount, e.cost_currency, e.cost_status
    FROM llm_usage_events e
    WHERE coalesce(sqlc.narg('retried_only')::boolean, false) = false
      AND (sqlc.narg('error_class')::text IS NULL OR sqlc.narg('error_class')::text = 'none')
      AND sqlc.narg('status')::text IS NOT NULL
      AND sqlc.narg('status')::text <> 'succeeded'
      AND e.tenant_id = sqlc.arg('tenant_id')
      AND e.status = sqlc.narg('status')
      AND e.status <> 'succeeded'
      AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
      AND (sqlc.narg('project_id')::text IS NULL OR e.project_id = sqlc.narg('project_id'))
      AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.narg('user_id')::text IS NULL OR e.user_id = sqlc.narg('user_id'))
      AND (sqlc.narg('model')::text IS NULL
           OR strpos(lower(coalesce(e.requested_model, '')), lower(sqlc.narg('model'))) > 0
           OR strpos(lower(coalesce(e.served_model, '')), lower(sqlc.narg('model'))) > 0)
      AND (sqlc.narg('provider_id')::text IS NULL OR e.provider_id = sqlc.narg('provider_id'))
      AND (sqlc.narg('route_group_id')::text IS NULL OR e.route_group_id = sqlc.narg('route_group_id'))
      AND (sqlc.narg('virtual_key_id')::text IS NULL OR e.virtual_key_id = sqlc.narg('virtual_key_id'))
      AND (sqlc.narg('error_class')::text IS NULL OR e.error_class = sqlc.narg('error_class'))
      AND (sqlc.narg('status_code')::int IS NULL OR e.status_code = sqlc.narg('status_code'))
      AND e.occurred_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
           OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY e.occurred_at DESC, e.event_id DESC
    LIMIT sqlc.arg('page_limit')
),
page_error_class AS (
    SELECT e.event_id, e.request_id, e.attempt_id, e.tenant_id, e.occurred_at, e.project_id, e.user_id,
           e.requested_model, e.served_model, e.input_tokens, e.output_tokens, e.cache_read_tokens,
           e.cache_write_tokens, e.cache_write_1h_tokens, e.reasoning_tokens, e.stop_reason, e.stream,
           e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
           e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
           e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
           e.protocol_path, e.client_protocol, e.latency_ms, e.first_byte_ms,
           e.cost_amount, e.cost_currency, e.cost_status
    FROM llm_usage_events e
    WHERE coalesce(sqlc.narg('retried_only')::boolean, false) = false
      AND sqlc.narg('error_class')::text IS NOT NULL
      AND sqlc.narg('error_class')::text <> 'none'
      AND e.tenant_id = sqlc.arg('tenant_id')
      AND e.error_class = sqlc.narg('error_class')
      AND e.error_class <> 'none'
      AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
      AND (sqlc.narg('project_id')::text IS NULL OR e.project_id = sqlc.narg('project_id'))
      AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.narg('user_id')::text IS NULL OR e.user_id = sqlc.narg('user_id'))
      AND (sqlc.narg('model')::text IS NULL
           OR strpos(lower(coalesce(e.requested_model, '')), lower(sqlc.narg('model'))) > 0
           OR strpos(lower(coalesce(e.served_model, '')), lower(sqlc.narg('model'))) > 0)
      AND (sqlc.narg('status')::text IS NULL OR e.status = sqlc.narg('status'))
      AND (sqlc.narg('provider_id')::text IS NULL OR e.provider_id = sqlc.narg('provider_id'))
      AND (sqlc.narg('route_group_id')::text IS NULL OR e.route_group_id = sqlc.narg('route_group_id'))
      AND (sqlc.narg('virtual_key_id')::text IS NULL OR e.virtual_key_id = sqlc.narg('virtual_key_id'))
      AND (sqlc.narg('status_code')::int IS NULL OR e.status_code = sqlc.narg('status_code'))
      AND e.occurred_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
           OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY e.occurred_at DESC, e.event_id DESC
    LIMIT sqlc.arg('page_limit')
),
page_retried AS (
    SELECT e.event_id, e.request_id, e.attempt_id, e.tenant_id, e.occurred_at, e.project_id, e.user_id,
           e.requested_model, e.served_model, e.input_tokens, e.output_tokens, e.cache_read_tokens,
           e.cache_write_tokens, e.cache_write_1h_tokens, e.reasoning_tokens, e.stop_reason, e.stream,
           e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
           e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
           e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
           e.protocol_path, e.client_protocol, e.latency_ms, e.first_byte_ms,
           e.cost_amount, e.cost_currency, e.cost_status
    FROM llm_attempts r
    JOIN llm_usage_events e ON e.tenant_id = r.tenant_id AND e.request_id = r.request_id
    WHERE coalesce(sqlc.narg('retried_only')::boolean, false) = true
      AND r.tenant_id = sqlc.arg('tenant_id') AND r.attempt_no = 2
      AND r.started_at >= sqlc.arg('since')::timestamptz - interval '6 hours'
      AND r.started_at < sqlc.arg('until')::timestamptz
      AND r.started_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND e.tenant_id = sqlc.arg('tenant_id') AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
      AND (sqlc.narg('project_id')::text IS NULL OR e.project_id = sqlc.narg('project_id'))
      AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
      AND (sqlc.narg('user_id')::text IS NULL OR e.user_id = sqlc.narg('user_id'))
      AND (sqlc.narg('model')::text IS NULL
           OR strpos(lower(coalesce(e.requested_model, '')), lower(sqlc.narg('model'))) > 0
           OR strpos(lower(coalesce(e.served_model, '')), lower(sqlc.narg('model'))) > 0)
      AND (sqlc.narg('status')::text IS NULL OR e.status = sqlc.narg('status'))
      AND (sqlc.narg('provider_id')::text IS NULL OR e.provider_id = sqlc.narg('provider_id'))
      AND (sqlc.narg('route_group_id')::text IS NULL OR e.route_group_id = sqlc.narg('route_group_id'))
      AND (sqlc.narg('virtual_key_id')::text IS NULL OR e.virtual_key_id = sqlc.narg('virtual_key_id'))
      AND (sqlc.narg('error_class')::text IS NULL OR e.error_class = sqlc.narg('error_class'))
      AND (sqlc.narg('status_code')::int IS NULL OR e.status_code = sqlc.narg('status_code'))
      AND e.occurred_at <= COALESCE(sqlc.narg('before_occurred_at')::timestamptz, 'infinity'::timestamptz)
      AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
           OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY e.occurred_at DESC, e.event_id DESC
    LIMIT sqlc.arg('page_limit')
),
page AS (
    SELECT * FROM page_all
    UNION ALL
    SELECT * FROM page_virtual_key
    UNION ALL
    SELECT * FROM page_user
    UNION ALL
    SELECT * FROM page_project
    UNION ALL
    SELECT * FROM page_route_group
    UNION ALL
    SELECT * FROM page_provider
    UNION ALL
    SELECT * FROM page_non_ok_status
    UNION ALL
    SELECT * FROM page_error_class
    UNION ALL
    SELECT * FROM page_retried
)
SELECT e.event_id, e.occurred_at, e.project_id, e.user_id, e.requested_model, e.served_model,
       e.input_tokens, e.output_tokens, e.cache_read_tokens, e.cache_write_tokens, e.cache_write_1h_tokens,
       e.reasoning_tokens, e.stop_reason, e.stream,
       e.provider_id, e.route_group_id, e.virtual_key_id, e.bytes_in, e.bytes_out,
       e.session_hash, e.system_bytes, e.tools_bytes, e.messages_bytes,
       e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
       e.protocol_path, e.client_protocol, e.latency_ms, coalesce(e.first_byte_ms, a.first_byte_ms) AS first_byte_ms,
       e.cost_amount, e.cost_currency, e.cost_status, mp.type AS provider_type,
       ac.attempt_count, fu.failover_count, fu.failover_usage_count, fu.failover_input_tokens, fu.failover_output_tokens,
       fu.failover_cache_read_tokens, fu.failover_cache_write_tokens, fu.failover_cache_write_1h_tokens, fu.failover_reasoning_tokens,
       fu.failover_web_search_requests, fu.failover_cost_count, fu.failover_cost_amount
FROM page e
LEFT JOIN llm_attempts a ON a.tenant_id = e.tenant_id AND a.request_id = e.request_id AND a.attempt_id = e.attempt_id
LEFT JOIN model_providers mp ON mp.tenant_id = e.tenant_id AND mp.id = e.provider_id AND e.route_group_id IS NULL
CROSS JOIN LATERAL (
    SELECT count(*)::bigint AS attempt_count FROM llm_attempts x WHERE x.tenant_id = e.tenant_id AND x.request_id = e.request_id
) ac
CROSS JOIN LATERAL (
    SELECT count(*)::bigint AS failover_count,
           count(*) FILTER (WHERE u.usage_status <> 'unknown')::bigint AS failover_usage_count,
           coalesce(sum(u.input_tokens), 0)::bigint AS failover_input_tokens,
           coalesce(sum(u.output_tokens), 0)::bigint AS failover_output_tokens,
           coalesce(sum(u.cache_read_tokens), 0)::bigint AS failover_cache_read_tokens,
           coalesce(sum(u.cache_write_tokens), 0)::bigint AS failover_cache_write_tokens,
           coalesce(sum(u.cache_write_1h_tokens), 0)::bigint AS failover_cache_write_1h_tokens,
           coalesce(sum(u.reasoning_tokens), 0)::bigint AS failover_reasoning_tokens,
           coalesce(sum(u.web_search_requests), 0)::bigint AS failover_web_search_requests,
           count(*) FILTER (WHERE u.cost_status = 'estimated' AND u.cost_currency = 'USD')::bigint AS failover_cost_count,
           coalesce(sum(u.cost_amount) FILTER (WHERE u.cost_status = 'estimated' AND u.cost_currency = 'USD'), 0)::text
               AS failover_cost_amount
    FROM llm_attempt_usage_events u WHERE u.tenant_id = e.tenant_id AND u.request_id = e.request_id
) fu
ORDER BY e.occurred_at DESC, e.event_id DESC;

-- name: LLMUsageProviderLabels :many
SELECT g.id, g.name FROM model_gateway_providers g WHERE g.tenant_id = sqlc.arg('tenant_id') AND g.id = ANY(sqlc.arg('ids')::text[])
UNION ALL
SELECT p.id, p.name FROM model_providers p WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = ANY(sqlc.arg('ids')::text[]);

-- name: LLMUsageRouteGroupLabels :many
SELECT id, name, model_slug FROM model_route_groups WHERE tenant_id = $1 AND id = ANY(sqlc.arg('ids')::text[]);

-- name: PruneModelUsageEvents :execrows
DELETE FROM llm_usage_events t
WHERE t.tenant_id = $1 AND t.ctid IN (SELECT sub.ctid FROM llm_usage_events sub WHERE sub.tenant_id = $1 AND sub.occurred_at < sqlc.arg('before') LIMIT 5000);

-- name: PruneModelUsageEventsPlatform :execrows
-- scope: platform 跨租户分批清理过期模型用量明细。
DELETE FROM llm_usage_events
WHERE ctid IN (SELECT sub.ctid FROM llm_usage_events sub WHERE sub.occurred_at < sqlc.arg('before') LIMIT 5000);

-- name: PruneLLMAttemptUsageEvents :execrows
DELETE FROM llm_attempt_usage_events t
WHERE t.tenant_id = $1 AND t.ctid IN (SELECT sub.ctid FROM llm_attempt_usage_events sub WHERE sub.tenant_id = $1 AND sub.occurred_at < sqlc.arg('before') LIMIT 5000);

-- name: PruneLLMAttemptUsageEventsPlatform :execrows
-- scope: platform 跨租户分批清理过期尝试用量事件。
DELETE FROM llm_attempt_usage_events
WHERE ctid IN (SELECT sub.ctid FROM llm_attempt_usage_events sub WHERE sub.occurred_at < sqlc.arg('before') LIMIT 5000);

-- name: PruneModelUsageHourly :execrows
DELETE FROM llm_usage_hourly t
WHERE t.tenant_id = $1 AND t.ctid IN (SELECT sub.ctid FROM llm_usage_hourly sub WHERE sub.tenant_id = $1 AND sub.period_start < sqlc.arg('before') LIMIT 5000);

-- name: PruneModelUsageHourlyPlatform :execrows
-- scope: platform 跨租户分批清理过期小时级模型用量汇总。
DELETE FROM llm_usage_hourly
WHERE ctid IN (SELECT sub.ctid FROM llm_usage_hourly sub WHERE sub.period_start < sqlc.arg('before') LIMIT 5000);

-- name: StartLLMAttempt :exec
INSERT INTO llm_attempts (
    attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind, virtual_key_id, target_scope,
    route_group_id, revision_id, provider_id, account_id, requested_model, status, started_at, continuation,
    matched_policy_ids, content_route_source, content_route_rule_id, content_route_confidence
) VALUES (
    sqlc.arg('attempt_id'), sqlc.arg('tenant_id'), sqlc.arg('request_id'), sqlc.arg('attempt_no'), sqlc.arg('project_id'),
    sqlc.arg('user_id'), sqlc.arg('instance_id'), sqlc.arg('caller_kind'), sqlc.narg('virtual_key_id'), sqlc.arg('target_scope'),
    sqlc.arg('route_group_id'),
    sqlc.arg('revision_id'), sqlc.arg('provider_id'), sqlc.arg('account_id'), sqlc.arg('requested_model'), 'dispatching',
    sqlc.arg('started_at'), sqlc.arg('continuation'),
    sqlc.arg('matched_policy_ids')::text[], sqlc.arg('content_route_source'),
    sqlc.arg('content_route_rule_id'), sqlc.arg('content_route_confidence')
);

-- name: FinishLLMAttempt :execrows
-- 允许从 dispatching 或已被崩溃扫描标为 unknown 转为终态，已是终态的不再改写。
UPDATE llm_attempts SET status = sqlc.arg('status'), error_class = sqlc.arg('error_class'),
    status_code = sqlc.narg('status_code'), wrote = sqlc.arg('wrote'), first_byte_ms = sqlc.narg('first_byte_ms'),
    latency_ms = sqlc.arg('latency_ms'), finished_at = sqlc.arg('finished_at'), backend_trace_id = sqlc.narg('backend_trace_id'),
    updated_at = now()
WHERE tenant_id = $1 AND request_id = sqlc.arg('request_id') AND attempt_id = sqlc.arg('attempt_id')
    AND status IN ('dispatching', 'unknown');

-- name: ListDispatchingLLMAttemptTenantsBefore :many
-- scope: platform 跨租户发现超时未结束的 dispatching 尝试所属租户，避免对空闲租户逐个开事务。
SELECT DISTINCT tenant_id
FROM llm_attempts
WHERE status = 'dispatching' AND started_at < sqlc.arg('before')
ORDER BY tenant_id;

-- name: MarkLLMAttemptsUnknown :execrows
UPDATE llm_attempts SET status = 'unknown', updated_at = now()
WHERE tenant_id = $1 AND status = 'dispatching' AND started_at < sqlc.arg('before');

-- name: PruneLLMAttempts :execrows
DELETE FROM llm_attempts t
WHERE t.tenant_id = $1 AND t.ctid IN (SELECT sub.ctid FROM llm_attempts sub WHERE sub.tenant_id = $1 AND sub.started_at < sqlc.arg('before') LIMIT 5000);

-- name: PruneLLMAttemptsPlatform :execrows
-- scope: platform 跨租户分批清理过期模型尝试账本。
DELETE FROM llm_attempts
WHERE ctid IN (SELECT sub.ctid FROM llm_attempts sub WHERE sub.started_at < sqlc.arg('before') LIMIT 5000);

-- name: ListModelUsageTenants :many
SELECT id FROM tenants ORDER BY id;

-- name: ListLLMAttemptsForReconciliation :many
-- LEFT JOIN 限定 occurred_at 窗口（允许请求在开始后 6 小时内结束）以走 (tenant_id, occurred_at) 索引。
SELECT a.attempt_id, a.request_id, a.backend_trace_id, a.status, a.started_at, a.requested_model,
       e.input_tokens, e.output_tokens, e.cache_read_tokens, e.cache_write_tokens, e.cost_amount, e.cost_currency, e.cost_status
FROM llm_attempts a
LEFT JOIN llm_usage_events e ON e.tenant_id = a.tenant_id AND e.attempt_id = a.attempt_id
     AND e.occurred_at >= sqlc.arg('since')::timestamptz AND e.occurred_at < sqlc.arg('until')::timestamptz + interval '6 hours'
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.provider_id = sqlc.arg('provider_id')
  AND a.started_at >= sqlc.arg('since')::timestamptz AND a.started_at < sqlc.arg('until')::timestamptz
ORDER BY a.started_at DESC, a.attempt_id DESC
LIMIT sqlc.arg('row_limit');

-- name: ListKnownLLMAttemptTraceIDs :many
SELECT DISTINCT backend_trace_id::text FROM llm_attempts
WHERE tenant_id = sqlc.arg('tenant_id') AND backend_trace_id = ANY(sqlc.arg('trace_ids')::text[]);

-- name: ResolveLLMUsageRequestID :one
SELECT request_id FROM llm_usage_events
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (event_id = sqlc.arg('id') OR request_id = sqlc.arg('id'))
LIMIT 1;

-- name: ListLLMAttemptsByRequest :many
SELECT a.attempt_id, a.request_id, a.attempt_no, a.route_group_id, a.revision_id,
       a.provider_id, a.account_id, a.requested_model, a.status, a.error_class, a.status_code,
       a.wrote, a.first_byte_ms, a.latency_ms, a.started_at, a.finished_at, a.backend_trace_id,
       a.continuation, a.matched_policy_ids, a.content_route_source,
       a.content_route_rule_id, a.content_route_confidence,
       coalesce(rg.name, '')::text AS route_group_name,
       coalesce(p.name, '')::text AS provider_name,
       coalesce(ac.account_label, '')::text AS account_label,
       coalesce(u.input_tokens, e.input_tokens) AS input_tokens,
       coalesce(u.output_tokens, e.output_tokens) AS output_tokens,
       coalesce(u.cache_read_tokens, e.cache_read_tokens) AS cache_read_tokens,
       coalesce(u.cache_write_tokens, e.cache_write_tokens) AS cache_write_tokens,
       coalesce(u.cache_write_1h_tokens, e.cache_write_1h_tokens) AS cache_write_1h_tokens,
       coalesce(u.reasoning_tokens, e.reasoning_tokens) AS reasoning_tokens,
       coalesce(u.web_search_requests, e.web_search_requests) AS web_search_requests,
       coalesce(u.cost_amount, e.cost_amount) AS cost_amount,
       coalesce(u.cost_currency, e.cost_currency) AS cost_currency,
       coalesce(u.cost_status, e.cost_status) AS cost_status
FROM llm_attempts a
LEFT JOIN model_route_groups rg ON rg.tenant_id = a.tenant_id AND rg.id = a.route_group_id
LEFT JOIN model_gateway_providers p ON p.tenant_id = a.tenant_id AND p.id = a.provider_id
LEFT JOIN model_gateway_accounts ac ON ac.tenant_id = a.tenant_id AND ac.provider_id = a.provider_id AND ac.id = a.account_id
LEFT JOIN llm_attempt_usage_events u ON u.tenant_id = a.tenant_id AND u.request_id = a.request_id AND u.attempt_id = a.attempt_id
LEFT JOIN llm_usage_events e ON e.tenant_id = a.tenant_id AND e.request_id = a.request_id AND e.attempt_id = a.attempt_id
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.request_id = sqlc.arg('request_id')
ORDER BY a.attempt_no ASC, a.started_at ASC;

-- name: UpsertLLMRequestPayload :exec
INSERT INTO llm_request_payloads (
    request_id, tenant_id, project_id, user_id, occurred_at,
    request_body, response_body, truncated, pii_records, upstream_error_detail, expires_at
) VALUES (
    sqlc.arg('request_id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('user_id'), sqlc.arg('occurred_at'),
    sqlc.narg('request_body'), sqlc.narg('response_body'), sqlc.arg('truncated'), sqlc.arg('pii_records'),
    sqlc.narg('upstream_error_detail'), sqlc.arg('expires_at')
) ON CONFLICT (request_id) DO NOTHING;

-- name: GetLLMRequestPayload :one
SELECT request_id, tenant_id, project_id, user_id, occurred_at,
       request_body, response_body, truncated, pii_records, upstream_error_detail, expires_at, created_at
FROM llm_request_payloads
WHERE tenant_id = sqlc.arg('tenant_id') AND request_id = sqlc.arg('request_id') AND expires_at > now();

-- name: CountLLMRequestPayloadsByInstance :one
SELECT count(*)::bigint
FROM llm_request_payloads p
JOIN llm_usage_events e
  ON e.tenant_id = p.tenant_id AND e.request_id = p.request_id
WHERE p.tenant_id = sqlc.arg('tenant_id')
  AND e.instance_id = sqlc.arg('instance_id')
  AND e.instance_id <> '';

-- name: PruneExpiredLLMRequestPayloads :execrows
DELETE FROM llm_request_payloads t
WHERE t.tenant_id = sqlc.arg('tenant_id')
  AND t.ctid IN (SELECT sub.ctid FROM llm_request_payloads sub WHERE sub.tenant_id = sqlc.arg('tenant_id') AND sub.expires_at <= sqlc.arg('now') LIMIT 5000);

-- name: PruneExpiredLLMRequestPayloadsPlatform :execrows
-- scope: platform 跨租户分批清理过期 D-129 请求正文留存。
DELETE FROM llm_request_payloads
WHERE ctid IN (SELECT sub.ctid FROM llm_request_payloads sub WHERE sub.expires_at <= sqlc.arg('now') LIMIT 5000);

-- name: ClearTenantLLMRequestPayloadFields :execrows
UPDATE llm_request_payloads
SET request_body          = CASE WHEN sqlc.arg('clear_body')::boolean THEN NULL ELSE request_body END,
    response_body         = CASE WHEN sqlc.arg('clear_body')::boolean THEN NULL ELSE response_body END,
    truncated             = CASE WHEN sqlc.arg('clear_body')::boolean THEN false ELSE truncated END,
    pii_records           = CASE WHEN sqlc.arg('clear_pii')::boolean THEN '[]'::jsonb ELSE pii_records END,
    upstream_error_detail = CASE WHEN sqlc.arg('clear_error')::boolean THEN NULL ELSE upstream_error_detail END
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (
    (sqlc.arg('clear_body')::boolean AND (request_body IS NOT NULL OR response_body IS NOT NULL OR truncated))
    OR (sqlc.arg('clear_pii')::boolean AND pii_records <> '[]'::jsonb)
    OR (sqlc.arg('clear_error')::boolean AND upstream_error_detail IS NOT NULL)
  );

-- name: DeleteEmptyTenantLLMRequestPayloads :execrows
DELETE FROM llm_request_payloads
WHERE tenant_id = sqlc.arg('tenant_id')
  AND request_body IS NULL
  AND response_body IS NULL
  AND pii_records = '[]'::jsonb
  AND upstream_error_detail IS NULL;

-- name: ClearAllLLMRequestPayloadFields :execrows
-- scope: platform 平台关闭 D-129 留存开关时跨租户同步物理清除已留存明文预览，防止 TTL 内重开开关复活历史正文
UPDATE llm_request_payloads
SET request_body          = CASE WHEN sqlc.arg('clear_body')::boolean THEN NULL ELSE request_body END,
    response_body         = CASE WHEN sqlc.arg('clear_body')::boolean THEN NULL ELSE response_body END,
    truncated             = CASE WHEN sqlc.arg('clear_body')::boolean THEN false ELSE truncated END,
    pii_records           = CASE WHEN sqlc.arg('clear_pii')::boolean THEN '[]'::jsonb ELSE pii_records END,
    upstream_error_detail = CASE WHEN sqlc.arg('clear_error')::boolean THEN NULL ELSE upstream_error_detail END
WHERE (sqlc.arg('clear_body')::boolean AND (request_body IS NOT NULL OR response_body IS NOT NULL OR truncated))
   OR (sqlc.arg('clear_pii')::boolean AND pii_records <> '[]'::jsonb)
   OR (sqlc.arg('clear_error')::boolean AND upstream_error_detail IS NOT NULL);

-- name: DeleteAllEmptyLLMRequestPayloads :execrows
-- scope: platform 平台关闭 D-129 留存开关时跨租户同步删除已清空的留存空行
DELETE FROM llm_request_payloads
WHERE request_body IS NULL
  AND response_body IS NULL
  AND pii_records = '[]'::jsonb
  AND upstream_error_detail IS NULL;

-- name: LockPlatformD129Retention :exec
-- scope: platform 平台关闭 D-129 留存开关并清库时与在途请求正文写入互斥（D-142）。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.d129_retention:platform', 0));

-- name: LockPlatformD129RetentionShared :exec
-- scope: platform 在途请求写入 D-129 留存正文时持共享锁，并发写入互不阻塞且与平台关闸清库严格串行。
SELECT pg_advisory_xact_lock_shared(hashtextextended('opengent.d129_retention:platform', 0));

-- name: LockTenantD129Retention :exec
-- 租户关闭 D-129 留存开关并清库时与本租户在途请求正文写入互斥（D-142）。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.d129_retention:tenant:' || sqlc.arg('tenant_id')::text, 0));

-- name: LockTenantD129RetentionShared :exec
-- 在途请求写入本租户 D-129 留存正文时持共享锁，与租户关闸清库严格串行。
SELECT pg_advisory_xact_lock_shared(hashtextextended('opengent.d129_retention:tenant:' || sqlc.arg('tenant_id')::text, 0));
