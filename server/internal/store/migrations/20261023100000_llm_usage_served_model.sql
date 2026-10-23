-- +goose Up
-- 小时汇总增加上游实际服务模型（served_model）维度，报表按模型分组时可同时核对请求模型与服务模型。
-- 向前兼容：只加可空列；上一版本的汇总写入不写该列（为空），唯一键仍能区分。已有的小时汇总 served_model 为空，汇总重算后补齐。
ALTER TABLE llm_usage_hourly ADD COLUMN served_model text;
ALTER TABLE llm_usage_hourly DROP CONSTRAINT llm_usage_hourly_dims_key;
ALTER TABLE llm_usage_hourly ADD CONSTRAINT llm_usage_hourly_dims_key UNIQUE NULLS NOT DISTINCT
    (tenant_id, user_id, project_id, instance_id, provider_id, model, served_model, route_group_id, cost_currency,
     cost_basis, cost_source, cost_status, period_start);

-- +goose Down
-- 回退前把只在 served_model 上不同的行合并回旧键（表开启了 FORCE RLS，先进入平台作用域才能读写全部租户的行）。
SELECT set_config('app.platform_scope', 'on', true);
CREATE TEMP TABLE llm_usage_hourly_down ON COMMIT DROP AS
SELECT min(id) AS id, tenant_id, user_id, project_id, instance_id, provider_id, model, route_group_id, cost_currency,
       cost_basis, cost_source, cost_status, period_start,
       (array_agg(target_scope ORDER BY updated_at DESC))[1] AS target_scope,
       sum(request_count)::bigint AS request_count, sum(failed_count)::bigint AS failed_count,
       sum(denied_count)::bigint AS denied_count, sum(aborted_count)::bigint AS aborted_count,
       sum(latency_ms)::bigint AS latency_ms, sum(bytes_in)::bigint AS bytes_in, sum(bytes_out)::bigint AS bytes_out,
       sum(usage_reported_count)::bigint AS usage_reported_count, sum(input_tokens)::bigint AS input_tokens,
       sum(output_tokens)::bigint AS output_tokens, sum(cache_read_tokens)::bigint AS cache_read_tokens,
       sum(cache_write_tokens)::bigint AS cache_write_tokens, sum(cost_amount) AS cost_amount,
       min(created_at) AS created_at, max(updated_at) AS updated_at
FROM llm_usage_hourly
GROUP BY tenant_id, user_id, project_id, instance_id, provider_id, model, route_group_id, cost_currency, cost_basis,
         cost_source, cost_status, period_start;
DELETE FROM llm_usage_hourly;
ALTER TABLE llm_usage_hourly DROP CONSTRAINT llm_usage_hourly_dims_key;
ALTER TABLE llm_usage_hourly DROP COLUMN served_model;
INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, provider_id, model, route_group_id,
    cost_currency, cost_basis, cost_source, cost_status, target_scope, period_start, request_count, failed_count,
    denied_count, aborted_count, latency_ms, bytes_in, bytes_out, usage_reported_count, input_tokens, output_tokens,
    cache_read_tokens, cache_write_tokens, cost_amount, created_at, updated_at)
SELECT id, tenant_id, user_id, project_id, instance_id, provider_id, model, route_group_id, cost_currency, cost_basis,
    cost_source, cost_status, target_scope, period_start, request_count, failed_count, denied_count, aborted_count,
    latency_ms, bytes_in, bytes_out, usage_reported_count, input_tokens, output_tokens, cache_read_tokens,
    cache_write_tokens, cost_amount, created_at, updated_at
FROM llm_usage_hourly_down;
ALTER TABLE llm_usage_hourly ADD CONSTRAINT llm_usage_hourly_dims_key UNIQUE NULLS NOT DISTINCT
    (tenant_id, user_id, project_id, instance_id, provider_id, model, route_group_id, cost_currency, cost_basis, cost_source,
     cost_status, period_start);
