-- name: GetProjectLLMBudget :one
SELECT * FROM project_llm_budgets
WHERE tenant_id = sqlc.arg('tenant_id') AND project_id = sqlc.arg('project_id');

-- name: UpsertProjectLLMBudget :one
INSERT INTO project_llm_budgets (project_id, tenant_id, budget_usd_daily, budget_usd_monthly, budget_tokens_daily, updated_by, updated_at)
VALUES (
    sqlc.arg('project_id'), sqlc.arg('tenant_id'),
    sqlc.narg('budget_usd_daily'), sqlc.narg('budget_usd_monthly'), sqlc.narg('budget_tokens_daily'),
    sqlc.narg('updated_by'), now()
)
ON CONFLICT (project_id) DO UPDATE SET
    budget_usd_daily = EXCLUDED.budget_usd_daily,
    budget_usd_monthly = EXCLUDED.budget_usd_monthly,
    budget_tokens_daily = EXCLUDED.budget_tokens_daily,
    updated_by = EXCLUDED.updated_by,
    updated_at = now()
WHERE project_llm_budgets.tenant_id = EXCLUDED.tenant_id
RETURNING *;

-- name: GetProjectLLMUsageBudgetWindow :one
SELECT
    coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= sqlc.arg('day_start') AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision AS usd_daily,
    coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= sqlc.arg('month_start') AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision AS usd_monthly,
    coalesce(sum(coalesce(input_tokens, 0) + coalesce(output_tokens, 0) + coalesce(cache_read_tokens, 0) + coalesce(cache_write_tokens, 0)) FILTER (WHERE occurred_at >= sqlc.arg('day_start')), 0)::bigint AS tokens_daily
FROM llm_usage_events
WHERE tenant_id = sqlc.arg('tenant_id')
  AND project_id = sqlc.arg('project_id')
  AND occurred_at >= sqlc.arg('month_start')
  AND (sqlc.narg('before')::timestamptz IS NULL OR occurred_at < sqlc.narg('before')::timestamptz);

-- name: GetVirtualKeyLLMUsageBudgetWindow :one
SELECT
    coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= sqlc.arg('day_start') AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision AS usd_daily,
    coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= sqlc.arg('month_start') AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision AS usd_monthly,
    coalesce(sum(coalesce(input_tokens, 0) + coalesce(output_tokens, 0) + coalesce(cache_read_tokens, 0) + coalesce(cache_write_tokens, 0)) FILTER (WHERE occurred_at >= sqlc.arg('day_start')), 0)::bigint AS tokens_daily
FROM llm_usage_events
WHERE tenant_id = sqlc.arg('tenant_id')
  AND virtual_key_id = sqlc.arg('virtual_key_id')
  AND occurred_at >= sqlc.arg('month_start')
  AND (sqlc.narg('before')::timestamptz IS NULL OR occurred_at < sqlc.narg('before')::timestamptz);

-- name: ListVirtualKeysLLMUsageBudgetWindows :many
SELECT
    virtual_key_id::text AS virtual_key_id,
    coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= sqlc.arg('day_start') AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision AS usd_daily,
    coalesce(sum(cost_amount) FILTER (WHERE occurred_at >= sqlc.arg('month_start') AND cost_status = 'estimated' AND cost_currency = 'USD'), 0)::double precision AS usd_monthly,
    coalesce(sum(coalesce(input_tokens, 0) + coalesce(output_tokens, 0) + coalesce(cache_read_tokens, 0) + coalesce(cache_write_tokens, 0)) FILTER (WHERE occurred_at >= sqlc.arg('day_start')), 0)::bigint AS tokens_daily
FROM llm_usage_events
WHERE tenant_id = sqlc.arg('tenant_id')
  AND virtual_key_id = ANY(sqlc.arg('virtual_key_ids')::text[])
  AND occurred_at >= sqlc.arg('month_start')
GROUP BY virtual_key_id;
