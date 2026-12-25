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
-- 混合小时汇总 + 原始尾部预算窗口：
-- 1. 仅当 month_start 与 day_start 均按 UTC 整点对齐，且本租户已存在 llm_usage_hourly 行时启用小时汇总；
-- 2. 水位线 watermark 取 (max(period_start) - 1h)、(date_trunc('hour', now(), 'UTC') - 2h) 与 date_trunc('hour', before, 'UTC')
--    三者的最小值（不低于 month_start），确保：
--    - 闭合 RollupTenant 重算边界与 MarkLateModelUsageHour 两小时门槛之间的窗口；
--    - 不包含 before 所在不完整小时的后续事件；
-- 3. [month_start, watermark) 内的脏标记小时（llm_usage_rollup_marks）从小时汇总排除并回退到原始事件逐小时范围扫描，
--    保证零漏算、零重算且避免单个历史脏标记拉回整月扫描。
WITH wm AS MATERIALIZED (
    SELECT
        coalesce(
            CASE
                WHEN date_trunc('hour', sqlc.arg('month_start')::timestamptz, 'UTC') = sqlc.arg('month_start')::timestamptz
                 AND date_trunc('hour', sqlc.arg('day_start')::timestamptz, 'UTC') = sqlc.arg('day_start')::timestamptz
                THEN (
                    SELECT
                        CASE
                            WHEN max(h.period_start) IS NULL THEN NULL::timestamptz
                            ELSE GREATEST(
                                sqlc.arg('month_start')::timestamptz,
                                LEAST(
                                    max(h.period_start) - interval '1 hour',
                                    date_trunc('hour', now(), 'UTC') - interval '2 hours',
                                    coalesce(date_trunc('hour', sqlc.narg('before')::timestamptz, 'UTC'), 'infinity'::timestamptz)
                                )
                            )
                        END
                    FROM llm_usage_hourly h
                    WHERE h.tenant_id = sqlc.arg('tenant_id')
                )
                ELSE NULL::timestamptz
            END,
            sqlc.arg('month_start')::timestamptz
        ) AS watermark
),
dirty_hours AS MATERIALIZED (
    SELECT m.period_start
    FROM llm_usage_rollup_marks m
    WHERE m.tenant_id = sqlc.arg('tenant_id')
      AND m.period_start >= sqlc.arg('month_start')::timestamptz
      AND m.period_start < (SELECT watermark FROM wm)
),
hourly_part AS (
    SELECT
        coalesce(sum(h.cost_amount) FILTER (WHERE h.period_start >= sqlc.arg('day_start')::timestamptz AND h.cost_status = 'estimated' AND h.cost_currency = 'USD'), 0)::numeric AS usd_daily,
        coalesce(sum(h.cost_amount) FILTER (WHERE h.period_start >= sqlc.arg('month_start')::timestamptz AND h.cost_status = 'estimated' AND h.cost_currency = 'USD'), 0)::numeric AS usd_monthly,
        coalesce(sum(h.input_tokens + h.output_tokens + h.cache_read_tokens + h.cache_write_tokens) FILTER (WHERE h.period_start >= sqlc.arg('day_start')::timestamptz), 0)::bigint AS tokens_daily
    FROM llm_usage_hourly h
    WHERE h.tenant_id = sqlc.arg('tenant_id')
      AND h.project_id = sqlc.arg('project_id')
      AND h.period_start >= sqlc.arg('month_start')::timestamptz
      AND h.period_start < (SELECT watermark FROM wm)
      AND NOT EXISTS (
          SELECT 1 FROM dirty_hours d WHERE d.period_start = h.period_start
      )
),
dirty_raw_part AS (
    SELECT
        coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= sqlc.arg('day_start')::timestamptz AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::numeric AS usd_daily,
        coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= sqlc.arg('month_start')::timestamptz AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::numeric AS usd_monthly,
        coalesce(sum(coalesce(e.input_tokens, 0) + coalesce(e.output_tokens, 0) + coalesce(e.cache_read_tokens, 0) + coalesce(e.cache_write_tokens, 0)) FILTER (WHERE e.occurred_at >= sqlc.arg('day_start')::timestamptz), 0)::bigint AS tokens_daily
    FROM dirty_hours d
    JOIN llm_usage_events e
      ON e.tenant_id = sqlc.arg('tenant_id')
     AND e.project_id = sqlc.arg('project_id')
     AND e.occurred_at >= d.period_start
     AND e.occurred_at < d.period_start + interval '1 hour'
     AND (sqlc.narg('before')::timestamptz IS NULL OR e.occurred_at < sqlc.narg('before')::timestamptz)
),
tail_raw_part AS (
    SELECT
        coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= sqlc.arg('day_start')::timestamptz AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::numeric AS usd_daily,
        coalesce(sum(e.cost_amount) FILTER (WHERE e.occurred_at >= sqlc.arg('month_start')::timestamptz AND e.cost_status = 'estimated' AND e.cost_currency = 'USD'), 0)::numeric AS usd_monthly,
        coalesce(sum(coalesce(e.input_tokens, 0) + coalesce(e.output_tokens, 0) + coalesce(e.cache_read_tokens, 0) + coalesce(e.cache_write_tokens, 0)) FILTER (WHERE e.occurred_at >= sqlc.arg('day_start')::timestamptz), 0)::bigint AS tokens_daily
    FROM llm_usage_events e
    WHERE e.tenant_id = sqlc.arg('tenant_id')
      AND e.project_id = sqlc.arg('project_id')
      AND e.occurred_at >= (SELECT watermark FROM wm)
      AND (sqlc.narg('before')::timestamptz IS NULL OR e.occurred_at < sqlc.narg('before')::timestamptz)
)
SELECT
    (hourly_part.usd_daily + dirty_raw_part.usd_daily + tail_raw_part.usd_daily)::double precision AS usd_daily,
    (hourly_part.usd_monthly + dirty_raw_part.usd_monthly + tail_raw_part.usd_monthly)::double precision AS usd_monthly,
    (hourly_part.tokens_daily + dirty_raw_part.tokens_daily + tail_raw_part.tokens_daily)::bigint AS tokens_daily
FROM hourly_part, dirty_raw_part, tail_raw_part;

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
