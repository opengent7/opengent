-- name: InsertModelRequest :execrows
-- 模型请求终态事件：代换路径（`/p/`）只有元数据，Token / 路由 / 账户为空、usage_status = unknown；模型网关路径（`/m/`，
-- M6 L 阶段 1）另有路由组、发布版本、账户、请求与回答的模型、上游响应 ID 与 Token（D-076 白名单）。
-- 同一请求的终态只记一次（(tenant_id, request_id) 唯一）。attempt_id 是模型网关最后一条尝试（llm_attempts），代换路径为空。
-- 费用（M6 L 阶段 3）：模型网关路径按最终尝试所用目录条目的价格快照估算（cost_status = estimated / unpriced），代换路径为空。
-- 调用方（P1）：caller_kind = instance（实例证书）或 virtual_key（实例外的虚拟 Key，virtual_key_id 指向 Key；没有绑定实例时
-- instance_id 为空字符串）。
INSERT INTO llm_usage_events (
    event_id, event_kind, request_id, attempt_id, tenant_id, project_id, user_id, instance_id, caller_kind, virtual_key_id, target_scope,
    provider_id, route_group_id, revision_id, account_id, requested_model, served_model, backend_request_id,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, web_search_requests,
    usage_status, status, error_class, method, protocol_path, status_code, latency_ms,
    bytes_in, bytes_out, client_aborted, price_snapshot, cost_amount, cost_currency, cost_status, cost_source, occurred_at,
    first_byte_ms, client_protocol
) VALUES (
    sqlc.arg('request_id'), 'request_terminal', sqlc.arg('request_id'), sqlc.narg('attempt_id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'),
    sqlc.arg('user_id'), sqlc.arg('instance_id'), sqlc.arg('caller_kind'), sqlc.narg('virtual_key_id'), sqlc.arg('target_scope'),
    sqlc.narg('provider_id'),
    sqlc.narg('route_group_id'), sqlc.narg('revision_id'), sqlc.narg('account_id'), sqlc.narg('requested_model'),
    sqlc.narg('served_model'), sqlc.narg('backend_request_id'), sqlc.narg('input_tokens'), sqlc.narg('output_tokens'),
    sqlc.narg('cache_read_tokens'), sqlc.narg('cache_write_tokens'), sqlc.narg('web_search_requests'),
    sqlc.arg('usage_status'), sqlc.arg('status'), sqlc.arg('error_class'), sqlc.arg('method'), sqlc.arg('protocol_path'),
    sqlc.arg('status_code'), sqlc.arg('latency_ms'), sqlc.arg('bytes_in'), sqlc.arg('bytes_out'),
    sqlc.arg('client_aborted'), sqlc.narg('price_snapshot'), sqlc.narg('cost_amount'), sqlc.narg('cost_currency'),
    sqlc.narg('cost_status'), sqlc.narg('cost_source'), sqlc.arg('occurred_at'), sqlc.narg('first_byte_ms'),
    sqlc.narg('client_protocol')
) ON CONFLICT (tenant_id, request_id) DO NOTHING;

-- name: LatestModelUsageHour :one
-- 租户最近一个已汇总的小时；汇总从它的前一小时开始重算（覆盖整点附近晚到的事件）。
SELECT max(period_start)::timestamptz AS period_start FROM llm_usage_hourly WHERE tenant_id = $1;

-- name: ListModelUsagePeriods :many
-- 有事件（终态或尝试用量）、需要（重新）汇总的完整小时。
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
-- 标记的、已经结束的小时（早于 until）。
SELECT period_start FROM llm_usage_rollup_marks
WHERE tenant_id = sqlc.arg('tenant_id') AND period_start < sqlc.arg('until')
ORDER BY period_start;

-- name: DeleteModelUsageRollupMark :execrows
-- 重算一个小时之前先删除它的标记（同一事务，在读取事件之前）。
DELETE FROM llm_usage_rollup_marks WHERE tenant_id = sqlc.arg('tenant_id') AND period_start = sqlc.arg('period_start');

-- name: InsertLLMAttemptUsage :execrows
-- 尝试用量事件（M6 L 阶段 3）：失败切换中被替换的尝试的 Token 与估算费用，与尝试终态同一事务写入。归属与路由从持久的尝试记录
-- 复制（不取调用方的值）；尝试不存在（已清理）时不写。(tenant_id, request_id, attempt_id) 唯一，重复写入忽略。
INSERT INTO llm_attempt_usage_events (
    event_id, tenant_id, request_id, attempt_id, attempt_no, project_id, user_id, instance_id, caller_kind, virtual_key_id,
    target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, served_model, status, error_class,
    usage_status, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, web_search_requests, price_snapshot, cost_amount,
    cost_currency, cost_status, cost_source, occurred_at
)
SELECT a.attempt_id, a.tenant_id, a.request_id, a.attempt_id, a.attempt_no, a.project_id, a.user_id, a.instance_id,
    a.caller_kind, a.virtual_key_id, a.target_scope, a.route_group_id, a.revision_id, a.provider_id, a.account_id,
    a.requested_model, sqlc.narg('served_model'), sqlc.arg('status'), sqlc.arg('error_class'), sqlc.arg('usage_status'),
    sqlc.narg('input_tokens'), sqlc.narg('output_tokens'), sqlc.narg('cache_read_tokens'), sqlc.narg('cache_write_tokens'),
    sqlc.narg('web_search_requests'), sqlc.narg('price_snapshot'), sqlc.narg('cost_amount'), sqlc.narg('cost_currency'),
    sqlc.narg('cost_status'), sqlc.narg('cost_source'), sqlc.arg('occurred_at')
FROM llm_attempts a
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.request_id = sqlc.arg('request_id') AND a.attempt_id = sqlc.arg('attempt_id')
ON CONFLICT (tenant_id, request_id, attempt_id) DO NOTHING;

-- name: ModelUsageForPeriod :many
-- 一小时内的请求按维度合计。target_scope 不是维度：同一实例取最近一条事件的值。费用口径（币种、cost_basis、cost_source、
-- cost_status）是维度：一个事件只有一种口径，因此请求与 Token 不会因口径重复计数；费用统一为 USD。
-- 终态事件（terminal）增加请求数、失败 / 拒绝 / 中止数、耗时、字节与报告了用量的请求数；尝试用量事件只增加尝试数、Token 与费用，
-- 归属该尝试的连接（plan §5.4：失败切换不让各连接的请求数之和大于总数）。尝试数 = 有最后一条尝试的终态 + 尝试用量事件。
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
       coalesce(sum(web_search_requests), 0)::bigint AS web_search_requests,
       coalesce(sum(cost_amount), 0)::numeric AS cost_amount
FROM (
    SELECT true AS terminal, attempt_id IS NOT NULL AS has_attempt, event_id, user_id, project_id, instance_id, provider_id,
           requested_model, served_model, route_group_id, cost_currency, cost_basis, cost_source, cost_status, target_scope,
           status, usage_status, latency_ms, bytes_in, bytes_out, input_tokens, output_tokens, cache_read_tokens,
           cache_write_tokens, web_search_requests, cost_amount, occurred_at
    FROM llm_usage_events
    WHERE tenant_id = sqlc.arg('tenant_id')::text AND occurred_at >= sqlc.arg('period_start')::timestamptz
      AND occurred_at < sqlc.arg('period_end')::timestamptz
    UNION ALL
    SELECT false, true, event_id, user_id, project_id, instance_id, provider_id, requested_model, served_model,
           route_group_id, cost_currency, cost_basis, cost_source, cost_status, target_scope, status, usage_status,
           0::bigint, 0::bigint, 0::bigint, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, web_search_requests, cost_amount,
           occurred_at
    FROM llm_attempt_usage_events
    WHERE tenant_id = sqlc.arg('tenant_id')::text AND occurred_at >= sqlc.arg('period_start')::timestamptz
      AND occurred_at < sqlc.arg('period_end')::timestamptz
) e
GROUP BY user_id, project_id, instance_id, provider_id, requested_model, served_model, route_group_id,
         cost_currency, cost_basis, cost_source, cost_status;

-- name: DeleteModelUsageHour :execrows
-- 汇总按小时整体重算：先删除该小时的全部汇总行，再写入新的合计（同一事务）。维度变化（例如升级后增加的路由组与费用口径）
-- 不会留下旧行，重跑不放大。
DELETE FROM llm_usage_hourly WHERE tenant_id = $1 AND period_start = sqlc.arg('period_start');

-- name: InsertModelUsageHourly :exec
-- Token 是报告了用量的请求与失败切换中被替换的尝试之和；cost_amount 是 estimated 事件的金额之和（unpriced 为 0）。
INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model, served_model, route_group_id,
    cost_currency, cost_basis, cost_source, cost_status, target_scope, period_start, request_count, failed_count,
    denied_count, aborted_count, latency_ms, bytes_in, bytes_out, usage_reported_count, input_tokens, output_tokens,
    cache_read_tokens, cache_write_tokens, web_search_requests, cost_amount, attempt_count)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('user_id'), sqlc.arg('project_id'), sqlc.arg('instance_id'),
    sqlc.narg('provider_id'), sqlc.narg('model'), sqlc.narg('served_model'), sqlc.narg('route_group_id'), sqlc.narg('cost_currency'),
    sqlc.narg('cost_basis'), sqlc.narg('cost_source'), sqlc.narg('cost_status'), sqlc.arg('target_scope'),
    sqlc.arg('period_start'), sqlc.arg('request_count'), sqlc.arg('failed_count'), sqlc.arg('denied_count'),
    sqlc.arg('aborted_count'), sqlc.arg('latency_ms'), sqlc.arg('bytes_in'), sqlc.arg('bytes_out'),
    sqlc.arg('usage_reported_count'), sqlc.arg('input_tokens'), sqlc.arg('output_tokens'), sqlc.arg('cache_read_tokens'),
    sqlc.arg('cache_write_tokens'), sqlc.arg('web_search_requests'), coalesce(sqlc.narg('cost_amount')::numeric, 0), sqlc.arg('attempt_count'));

-- name: LLMUsageReport :many
-- LLM 用量报表（M6 L 阶段 3）：按分组维度汇总 [since, until) 内的小时汇总，费用统一为 USD。
-- project_ids 非空时只统计这些项目（项目管理员）；user_id 非空时只统计该成员（成员本人）。分组为 day 时按 tz 划分日期。
-- 没有供应商 / 模型 / 路由组的行（例如未路由的拒绝、代换路径没有路由组）的键为空字符串。
SELECT (CASE sqlc.arg('group_by')::text
            WHEN 'project' THEN project_id
            WHEN 'member' THEN user_id
            WHEN 'provider' THEN coalesce(provider_id, '')
            WHEN 'model' THEN coalesce(model, '')
            WHEN 'route_group' THEN coalesce(route_group_id, '')
            WHEN 'day' THEN to_char(period_start AT TIME ZONE sqlc.arg('tz')::text, 'YYYY-MM-DD')
            ELSE '' END)::text AS key,
       (CASE WHEN sqlc.arg('group_by')::text = 'model' THEN coalesce(model, '') ELSE '' END)::text AS requested_model,
       (CASE WHEN sqlc.arg('group_by')::text = 'model' THEN coalesce(served_model, '') ELSE '' END)::text AS served_model,
       coalesce(cost_currency, '')::text AS cost_currency,
       (cost_status IS NOT DISTINCT FROM 'estimated')::boolean AS estimated,
       sum(request_count)::bigint AS request_count, sum(failed_count)::bigint AS failed_count,
       sum(denied_count)::bigint AS denied_count, sum(aborted_count)::bigint AS aborted_count,
       sum(latency_ms)::bigint AS latency_ms, sum(usage_reported_count)::bigint AS usage_reported_count,
       sum(input_tokens)::bigint AS input_tokens, sum(output_tokens)::bigint AS output_tokens,
       sum(cache_read_tokens)::bigint AS cache_read_tokens, sum(cache_write_tokens)::bigint AS cache_write_tokens,
       sum(web_search_requests)::bigint AS web_search_requests,
       sum(cost_amount)::text AS cost_amount, sum(attempt_count)::bigint AS attempt_count
FROM llm_usage_hourly
WHERE tenant_id = sqlc.arg('tenant_id') AND period_start >= sqlc.arg('since') AND period_start < sqlc.arg('until')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('project_ids')::text[] IS NULL OR project_id = ANY(sqlc.narg('project_ids')::text[]))
  AND (sqlc.narg('user_id')::text IS NULL OR user_id = sqlc.narg('user_id'))
GROUP BY 1, 2, 3, 4, 5;

-- name: ListLLMUsageRequests :many
-- LLM 请求明细（M6 L，2026-10-23）：[since, until) 内的终态事件，按 (occurred_at, event_id) 倒序游标分页。只有元数据：
-- 不返回账户、上游响应 ID、价格快照与任何正文。project_ids 非空时只看这些项目（项目管理员），user_id 非空时只看该成员。
-- 首字节耗时优先取事件本身（与 latency_ms 同一起点），旧事件回退到最后一条尝试；provider_type 是代换路径（没有路由组）的
-- 单连接模型供应商类型，用于协议无法判断时推断应用。model 同时匹配请求模型与服务模型。
SELECT e.event_id, e.occurred_at, e.project_id, e.user_id, e.requested_model, e.served_model,
       e.input_tokens, e.output_tokens, e.cache_read_tokens, e.web_search_requests, e.usage_status, e.status, e.error_class, e.status_code,
       e.protocol_path, e.client_protocol, e.latency_ms, coalesce(e.first_byte_ms, a.first_byte_ms) AS first_byte_ms,
       e.cost_amount, e.cost_currency, e.cost_status, mp.type AS provider_type,
       ac.attempt_count, fu.failover_count, fu.failover_usage_count, fu.failover_input_tokens, fu.failover_output_tokens,
       fu.failover_cache_read_tokens, fu.failover_cache_write_tokens, fu.failover_web_search_requests, fu.failover_cost_count, fu.failover_cost_amount
FROM llm_usage_events e
LEFT JOIN llm_attempts a ON a.tenant_id = e.tenant_id AND a.request_id = e.request_id AND a.attempt_id = e.attempt_id
LEFT JOIN model_providers mp ON mp.tenant_id = e.tenant_id AND mp.id = e.provider_id AND e.route_group_id IS NULL
-- 上游尝试数（模型网关路径；代换路径为 0）与失败切换中被替换的尝试的用量（尝试用量事件）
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
           coalesce(sum(u.web_search_requests), 0)::bigint AS failover_web_search_requests,
           count(*) FILTER (WHERE u.cost_status = 'estimated' AND u.cost_currency = 'USD')::bigint AS failover_cost_count,
           coalesce(sum(u.cost_amount) FILTER (WHERE u.cost_status = 'estimated' AND u.cost_currency = 'USD'), 0)::text
               AS failover_cost_amount
    FROM llm_attempt_usage_events u WHERE u.tenant_id = e.tenant_id AND u.request_id = e.request_id
) fu
WHERE e.tenant_id = sqlc.arg('tenant_id') AND e.occurred_at >= sqlc.arg('since') AND e.occurred_at < sqlc.arg('until')
  AND (sqlc.narg('project_id')::text IS NULL OR e.project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('project_ids')::text[] IS NULL OR e.project_id = ANY(sqlc.narg('project_ids')::text[]))
  AND (sqlc.narg('user_id')::text IS NULL OR e.user_id = sqlc.narg('user_id'))
  AND (sqlc.narg('model')::text IS NULL OR e.requested_model = sqlc.narg('model') OR e.served_model = sqlc.narg('model'))
  AND (sqlc.narg('status')::text IS NULL OR e.status = sqlc.narg('status'))
  AND (sqlc.narg('before_occurred_at')::timestamptz IS NULL
       OR (e.occurred_at, e.event_id) < (sqlc.narg('before_occurred_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY e.occurred_at DESC, e.event_id DESC
LIMIT sqlc.arg('page_limit');

-- name: LLMUsageProviderLabels :many
-- 供应商分组的显示名：模型网关连接或单连接模型供应商（代换路径）的名称，只限本租户。不含外部账户标识。
SELECT g.id, g.name FROM model_gateway_providers g WHERE g.tenant_id = sqlc.arg('tenant_id') AND g.id = ANY(sqlc.arg('ids')::text[])
UNION ALL
SELECT p.id, p.name FROM model_providers p WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = ANY(sqlc.arg('ids')::text[]);

-- name: LLMUsageRouteGroupLabels :many
SELECT id, name, model_slug FROM model_route_groups WHERE tenant_id = $1 AND id = ANY(sqlc.arg('ids')::text[]);

-- name: PruneModelUsageEvents :execrows
DELETE FROM llm_usage_events WHERE tenant_id = $1 AND occurred_at < sqlc.arg('before');

-- name: PruneLLMAttemptUsageEvents :execrows
DELETE FROM llm_attempt_usage_events WHERE tenant_id = $1 AND occurred_at < sqlc.arg('before');

-- name: PruneModelUsageHourly :execrows
DELETE FROM llm_usage_hourly WHERE tenant_id = $1 AND period_start < sqlc.arg('before');

-- name: StartLLMAttempt :exec
-- 调用上游之前写入的尝试记录（M6 L 阶段 1）：状态 dispatching，只有归属、路由与账户等元数据。
INSERT INTO llm_attempts (
    attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind, virtual_key_id, target_scope,
    route_group_id, revision_id, provider_id, account_id, requested_model, status, started_at, continuation
) VALUES (
    sqlc.arg('attempt_id'), sqlc.arg('tenant_id'), sqlc.arg('request_id'), sqlc.arg('attempt_no'), sqlc.arg('project_id'),
    sqlc.arg('user_id'), sqlc.arg('instance_id'), sqlc.arg('caller_kind'), sqlc.narg('virtual_key_id'), sqlc.arg('target_scope'),
    sqlc.arg('route_group_id'),
    sqlc.arg('revision_id'), sqlc.arg('provider_id'), sqlc.arg('account_id'), sqlc.arg('requested_model'), 'dispatching',
    sqlc.arg('started_at'), sqlc.arg('continuation')
);

-- name: FinishLLMAttempt :execrows
-- 尝试结束：dispatching（或已被扫描标为 unknown、但进程其实还在并最终拿到了结果）改为终态。已是终态的不再改写。
-- backend_trace_id 是外部后端在响应头报告的请求 ID（PR E.3），没有时为空。
UPDATE llm_attempts SET status = sqlc.arg('status'), error_class = sqlc.arg('error_class'),
    status_code = sqlc.narg('status_code'), wrote = sqlc.arg('wrote'), first_byte_ms = sqlc.narg('first_byte_ms'),
    latency_ms = sqlc.arg('latency_ms'), finished_at = sqlc.arg('finished_at'), backend_trace_id = sqlc.narg('backend_trace_id'),
    updated_at = now()
WHERE tenant_id = $1 AND request_id = sqlc.arg('request_id') AND attempt_id = sqlc.arg('attempt_id')
    AND status IN ('dispatching', 'unknown');

-- name: MarkLLMAttemptsUnknown :execrows
-- 崩溃恢复：开始早于 before 仍为 dispatching 的尝试无法确认结果，标为 unknown（待对账，不重放）。
UPDATE llm_attempts SET status = 'unknown', updated_at = now()
WHERE tenant_id = $1 AND status = 'dispatching' AND started_at < sqlc.arg('before');

-- name: PruneLLMAttempts :execrows
DELETE FROM llm_attempts WHERE tenant_id = $1 AND started_at < sqlc.arg('before');

-- name: ListModelUsageTenants :many
-- 汇总与清理任务逐租户执行（平台作用域只用于列出租户；账本查询都在租户作用域内）。
SELECT id FROM tenants ORDER BY id;

-- name: ListLLMAttemptsForReconciliation :many
-- 对账报告（PR E.6）：一个外部连接在 [since, until) 内开始的尝试，最近的在前，最多 row_limit 条；该尝试是请求的最后一次尝试时带上请求的
-- 用量与估算费用（事件在请求结束时写入，按 occurred_at 的范围走 (tenant_id, occurred_at) 索引，结束可晚于开始 6 小时）。只读。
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
-- 对账报告：后端记录的请求 ID 中，租户账本里有尝试的那些（任何连接、任何时间；llm_attempts_backend_trace 索引）。
SELECT DISTINCT backend_trace_id::text FROM llm_attempts
WHERE tenant_id = sqlc.arg('tenant_id') AND backend_trace_id = ANY(sqlc.arg('trace_ids')::text[]);
