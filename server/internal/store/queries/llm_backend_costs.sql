-- 外部后端上报的实际费用（第 202 项，租户安全策略 record_backend_cost）。全部在租户作用域内读写；到期连接的列表用平台作用域。

-- name: ListBackendCostAttempts :many
-- 同步：本租户一个外部连接在 [since, until) 内开始、后端请求 ID 在 trace_ids 中的尝试，带该尝试的目录估算（请求的最后一条尝试取终态事件，
-- 失败切换中被替换的尝试取尝试用量事件）。只读。
SELECT a.attempt_id, a.request_id, a.backend_trace_id::text AS backend_trace_id, a.started_at,
       e.cost_status AS final_cost_status, e.cost_currency AS final_cost_currency, e.cost_amount AS final_cost_amount,
       u.cost_status AS replaced_cost_status, u.cost_currency AS replaced_cost_currency, u.cost_amount AS replaced_cost_amount
FROM llm_attempts a
LEFT JOIN llm_usage_events e ON e.tenant_id = a.tenant_id AND e.request_id = a.request_id AND e.attempt_id = a.attempt_id
LEFT JOIN llm_attempt_usage_events u ON u.tenant_id = a.tenant_id AND u.request_id = a.request_id AND u.attempt_id = a.attempt_id
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.provider_id = sqlc.arg('provider_id')
  AND a.backend_trace_id = ANY(sqlc.arg('trace_ids')::text[])
  AND a.started_at >= sqlc.arg('since')::timestamptz AND a.started_at < sqlc.arg('until')::timestamptz
ORDER BY a.started_at, a.attempt_id;

-- name: UpsertLLMBackendCost :exec
-- 同一后端请求只有一行：重复同步更新金额与同步时间（不重复计算）。
INSERT INTO llm_backend_costs (id, tenant_id, provider_id, request_id, attempt_id, backend_trace_id, started_at, raw_unit, cost_currency,
                               actual_amount, standard_amount, actual_usd, quota_per_unit, estimate_amount, synced_at)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('provider_id'), sqlc.arg('request_id'), sqlc.arg('attempt_id'),
        sqlc.arg('backend_trace_id'), sqlc.arg('started_at'), sqlc.arg('raw_unit'), sqlc.narg('cost_currency'),
        sqlc.narg('actual_amount')::numeric, sqlc.narg('standard_amount')::numeric, sqlc.narg('actual_usd')::numeric,
        sqlc.narg('quota_per_unit'), sqlc.narg('estimate_amount')::numeric, sqlc.arg('synced_at'))
ON CONFLICT (tenant_id, provider_id, backend_trace_id) DO UPDATE
SET request_id = excluded.request_id, attempt_id = excluded.attempt_id, started_at = excluded.started_at,
    raw_unit = excluded.raw_unit, cost_currency = excluded.cost_currency, actual_amount = excluded.actual_amount,
    standard_amount = excluded.standard_amount, actual_usd = excluded.actual_usd, quota_per_unit = excluded.quota_per_unit,
    estimate_amount = excluded.estimate_amount, synced_at = excluded.synced_at, updated_at = now();

-- name: TouchModelGatewayBackendCostsSynced :exec
UPDATE model_gateway_providers SET backend_costs_synced_at = sqlc.arg('synced_at')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListLLMBackendCosts :many
-- 报表（租户管理员）：按尝试开始时间倒序的游标分页，provider_id 为空表示全部连接。
SELECT c.id, c.provider_id, coalesce(p.name, c.provider_id)::text AS provider_name, c.request_id, c.attempt_id, c.backend_trace_id,
       c.started_at, c.raw_unit, c.cost_currency, c.actual_amount, c.standard_amount, c.actual_usd, c.quota_per_unit, c.estimate_amount,
       c.synced_at
FROM llm_backend_costs c
LEFT JOIN model_gateway_providers p ON p.tenant_id = c.tenant_id AND p.id = c.provider_id
WHERE c.tenant_id = sqlc.arg('tenant_id')
  AND c.started_at >= sqlc.arg('since')::timestamptz AND c.started_at < sqlc.arg('until')::timestamptz
  AND (sqlc.narg('provider_id')::text IS NULL OR c.provider_id = sqlc.narg('provider_id'))
  AND (sqlc.narg('cursor_at')::timestamptz IS NULL OR (c.started_at, c.id) < (sqlc.narg('cursor_at')::timestamptz, sqlc.narg('cursor_id')::text))
ORDER BY c.started_at DESC, c.id DESC
LIMIT sqlc.arg('row_limit');

-- name: SumLLMBackendCosts :many
-- 报表的合计：按连接与原始单位（不同单位不相加）。
SELECT c.provider_id, coalesce(max(p.name), c.provider_id)::text AS provider_name, c.raw_unit, count(*)::bigint AS record_count,
       sum(c.actual_amount)::numeric AS actual_amount, sum(c.standard_amount)::numeric AS standard_amount,
       sum(c.actual_usd)::numeric AS actual_usd, sum(c.estimate_amount)::numeric AS estimate_amount
FROM llm_backend_costs c
LEFT JOIN model_gateway_providers p ON p.tenant_id = c.tenant_id AND p.id = c.provider_id
WHERE c.tenant_id = sqlc.arg('tenant_id')
  AND c.started_at >= sqlc.arg('since')::timestamptz AND c.started_at < sqlc.arg('until')::timestamptz
  AND (sqlc.narg('provider_id')::text IS NULL OR c.provider_id = sqlc.narg('provider_id'))
GROUP BY c.provider_id, c.raw_unit
ORDER BY c.provider_id, c.raw_unit;

-- name: PruneLLMBackendCosts :execrows
DELETE FROM llm_backend_costs WHERE tenant_id = $1 AND started_at < sqlc.arg('before');

-- name: ListDueBackendCostProviders :many
-- scope: platform 周期任务扫描到期的外部模型后端成本同步连接。
-- 周期同步（平台作用域，跨租户）：租户安全策略开启了 record_backend_cost、租户有效、New API / Sub2API 外部连接启用且申请了管理级别，
-- 从未同步或上次同步早于 due_before。
SELECT p.tenant_id, p.id FROM model_gateway_providers p
JOIN tenants t ON t.id = p.tenant_id
WHERE t.status = 'active' AND (t.security_policy ->> 'record_backend_cost')::boolean IS TRUE
  AND p.plugin_key IN ('new-api', 'sub2api') AND p.status = 'active' AND p.management_scope <> 'none'
  AND (p.backend_costs_synced_at IS NULL OR p.backend_costs_synced_at <= sqlc.arg('due_before')::timestamptz)
ORDER BY p.backend_costs_synced_at NULLS FIRST, p.id
LIMIT sqlc.arg('page_limit');
