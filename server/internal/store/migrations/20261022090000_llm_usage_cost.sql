-- +goose Up
-- LLM 用量的费用（M6 L 阶段 3，docs/design/plan-model-gateway-plugins.md §5.4）：模型网关（`/m/`）的终态事件按模型目录条目的
-- 价格快照估算费用（cost_status = estimated，cost_source = catalog_estimate）；没有价格、没有报告用量或缺少缓存价格时为
-- unpriced（金额为空，不是 0）。代换路径（`/p/`）不计费，费用列为空。
-- 小时汇总增加路由组与费用口径（币种、cost_basis、cost_source、cost_status）维度与费用合计；一个事件只有一种口径，因此请求、
-- 尝试与 Token 不会因为口径维度重复计数。汇总按小时整体重算（先删后写，同一事务），重跑与重复事件都不放大。
--
-- 向前兼容：只加可空列与带默认值的列。小时汇总的唯一键换成带新维度的键后，上一版本的汇总写入（ON CONFLICT 旧键）会失败、
-- 不写入任何行；升级完成后新版本重算最近的小时，不丢数据也不重复。事件表的费用列在 20261021120000_llm_usage.sql 中已经存在。
ALTER TABLE llm_usage_events
    ADD CONSTRAINT llm_usage_events_cost_amount_check CHECK (cost_amount IS NULL OR cost_amount >= 0),
    ADD CONSTRAINT llm_usage_events_cost_estimated_check
        CHECK (cost_status IS DISTINCT FROM 'estimated' OR (cost_amount IS NOT NULL AND cost_currency IS NOT NULL));

ALTER TABLE llm_usage_hourly
    ADD COLUMN route_group_id text,
    ADD COLUMN cost_currency text,
    ADD COLUMN cost_basis text,
    ADD COLUMN cost_source text,
    ADD COLUMN cost_status text CHECK (cost_status IN ('priced', 'unpriced', 'quota', 'estimated')),
    ADD COLUMN cost_amount numeric NOT NULL DEFAULT 0 CHECK (cost_amount >= 0);

-- 原唯一键由 PostgreSQL 自动命名（名字被截断），按类型找到后删除。
-- +goose StatementBegin
DO $$
DECLARE c text;
BEGIN
    SELECT conname INTO c FROM pg_constraint WHERE conrelid = 'llm_usage_hourly'::regclass AND contype = 'u';
    IF c IS NOT NULL THEN
        EXECUTE format('ALTER TABLE llm_usage_hourly DROP CONSTRAINT %I', c);
    END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE llm_usage_hourly ADD CONSTRAINT llm_usage_hourly_dims_key UNIQUE NULLS NOT DISTINCT
    (tenant_id, user_id, project_id, instance_id, provider_id, model, route_group_id, cost_currency, cost_basis, cost_source,
     cost_status, period_start);
CREATE INDEX llm_usage_hourly_route_group_period ON llm_usage_hourly (tenant_id, route_group_id, period_start);
CREATE INDEX llm_usage_hourly_model_period ON llm_usage_hourly (tenant_id, model, period_start);

-- +goose Down
-- 回退前把只在新维度上不同的行合并回旧键（表开启了 FORCE RLS，先进入平台作用域才能读写全部租户的行）。
SELECT set_config('app.platform_scope', 'on', true);
CREATE TEMP TABLE llm_usage_hourly_down ON COMMIT DROP AS
SELECT min(id) AS id, tenant_id, user_id, project_id, instance_id, provider_id, model, period_start,
       (array_agg(target_scope ORDER BY updated_at DESC))[1] AS target_scope,
       sum(request_count)::bigint AS request_count, sum(failed_count)::bigint AS failed_count,
       sum(denied_count)::bigint AS denied_count, sum(aborted_count)::bigint AS aborted_count,
       sum(latency_ms)::bigint AS latency_ms, sum(bytes_in)::bigint AS bytes_in, sum(bytes_out)::bigint AS bytes_out,
       sum(usage_reported_count)::bigint AS usage_reported_count, sum(input_tokens)::bigint AS input_tokens,
       sum(output_tokens)::bigint AS output_tokens, sum(cache_read_tokens)::bigint AS cache_read_tokens,
       sum(cache_write_tokens)::bigint AS cache_write_tokens, min(created_at) AS created_at, max(updated_at) AS updated_at
FROM llm_usage_hourly
GROUP BY tenant_id, user_id, project_id, instance_id, provider_id, model, period_start;
DELETE FROM llm_usage_hourly;
ALTER TABLE llm_usage_hourly DROP CONSTRAINT llm_usage_hourly_dims_key;
DROP INDEX llm_usage_hourly_model_period;
DROP INDEX llm_usage_hourly_route_group_period;
ALTER TABLE llm_usage_hourly
    DROP COLUMN cost_amount,
    DROP COLUMN cost_status,
    DROP COLUMN cost_source,
    DROP COLUMN cost_basis,
    DROP COLUMN cost_currency,
    DROP COLUMN route_group_id;
INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model, target_scope, period_start,
    request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out, usage_reported_count,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, created_at, updated_at)
SELECT id, tenant_id, user_id, project_id, instance_id, provider_id, model, target_scope, period_start,
    request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out, usage_reported_count,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, created_at, updated_at
FROM llm_usage_hourly_down;
ALTER TABLE llm_usage_hourly ADD UNIQUE NULLS NOT DISTINCT (tenant_id, user_id, project_id, instance_id, provider_id, model, period_start);
ALTER TABLE llm_usage_events
    DROP CONSTRAINT llm_usage_events_cost_estimated_check,
    DROP CONSTRAINT llm_usage_events_cost_amount_check;
