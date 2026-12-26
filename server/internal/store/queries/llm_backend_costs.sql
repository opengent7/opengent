-- name: ListBackendCostAttempts :many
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

-- name: UpsertLLMBackendCostsBatch :exec
INSERT INTO llm_backend_costs (id, tenant_id, provider_id, request_id, attempt_id, backend_trace_id, started_at, raw_unit, cost_currency,
                               actual_amount, standard_amount, actual_usd, quota_per_unit, estimate_amount, synced_at)
SELECT unnest(sqlc.arg('ids')::text[]),
       sqlc.arg('tenant_id')::text,
       sqlc.arg('provider_id')::text,
       unnest(sqlc.arg('request_ids')::text[]),
       unnest(sqlc.arg('attempt_ids')::text[]),
       unnest(sqlc.arg('backend_trace_ids')::text[]),
       unnest(sqlc.arg('started_ats')::timestamptz[]),
       unnest(sqlc.arg('raw_units')::text[]),
       unnest(array_replace(sqlc.arg('cost_currencies')::text[], '', NULL)),
       unnest(sqlc.arg('actual_amounts')::numeric[]),
       unnest(sqlc.arg('standard_amounts')::numeric[]),
       unnest(sqlc.arg('actual_usds')::numeric[]),
       unnest(array_replace(sqlc.arg('quota_per_units')::text[], '', NULL)),
       unnest(sqlc.arg('estimate_amounts')::numeric[]),
       sqlc.arg('synced_at')::timestamptz
ON CONFLICT (tenant_id, provider_id, backend_trace_id) DO UPDATE
SET request_id = excluded.request_id, attempt_id = excluded.attempt_id, started_at = excluded.started_at,
    raw_unit = excluded.raw_unit, cost_currency = excluded.cost_currency, actual_amount = excluded.actual_amount,
    standard_amount = excluded.standard_amount, actual_usd = excluded.actual_usd, quota_per_unit = excluded.quota_per_unit,
    estimate_amount = excluded.estimate_amount, synced_at = excluded.synced_at, updated_at = now();

-- name: TouchModelGatewayBackendCostsSynced :exec
UPDATE model_gateway_providers
SET backend_costs_synced_at = sqlc.arg('synced_at'),
    backend_costs_attempted_at = sqlc.arg('synced_at'),
    backend_costs_next_attempt_at = NULL,
    backend_costs_consecutive_failures = 0
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: RecordModelGatewayBackendCostsFailure :exec
UPDATE model_gateway_providers
SET backend_costs_attempted_at = sqlc.arg('attempted_at'),
    backend_costs_next_attempt_at = sqlc.arg('next_attempt_at'),
    backend_costs_consecutive_failures = backend_costs_consecutive_failures + 1
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListLLMBackendCosts :many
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
DELETE FROM llm_backend_costs t
WHERE t.tenant_id = $1 AND t.ctid IN (SELECT sub.ctid FROM llm_backend_costs sub WHERE sub.tenant_id = $1 AND sub.started_at < sqlc.arg('before') LIMIT 5000);

-- name: PruneLLMBackendCostsPlatform :execrows
-- scope: platform 跨租户分批清理过期外部模型后端成本记录。
DELETE FROM llm_backend_costs
WHERE ctid IN (SELECT sub.ctid FROM llm_backend_costs sub WHERE sub.started_at < sqlc.arg('before') LIMIT 5000);

-- name: ListDueBackendCostProviders :many
-- scope: platform 周期任务扫描到期的外部模型后端成本同步连接。
SELECT p.tenant_id, p.id, p.backend_costs_consecutive_failures FROM model_gateway_providers p
JOIN tenants t ON t.id = p.tenant_id
WHERE t.status = 'active' AND (t.security_policy ->> 'record_backend_cost')::boolean IS TRUE
  AND p.plugin_key IN ('new-api', 'sub2api') AND p.status = 'active' AND p.management_scope <> 'none'
  AND (
      (p.backend_costs_next_attempt_at IS NOT NULL AND p.backend_costs_next_attempt_at <= sqlc.arg('now')::timestamptz)
      OR (p.backend_costs_next_attempt_at IS NULL AND (p.backend_costs_synced_at IS NULL OR p.backend_costs_synced_at <= sqlc.arg('due_before')::timestamptz))
  )
ORDER BY coalesce(p.backend_costs_attempted_at, p.backend_costs_synced_at) NULLS FIRST, p.id
LIMIT sqlc.arg('page_limit');
