-- +goose Up
-- 模型网关（`/m/`，M6 L 阶段 1）的请求在事件中带 Token（D-076 白名单，usage_status = complete / partial）；小时汇总补 Token
-- 合计与报告了用量的请求数（usage_status <> 'unknown'）。只加带默认值的列，旧版本的汇总写入不受影响（向前兼容一个版本）。
-- 事件表的 Token、路由、账户与模型列在 20261021120000_llm_usage.sql 中已经存在。
ALTER TABLE llm_usage_hourly
    ADD COLUMN usage_reported_count bigint NOT NULL DEFAULT 0 CHECK (usage_reported_count >= 0),
    ADD COLUMN input_tokens bigint NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    ADD COLUMN output_tokens bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    ADD COLUMN cache_read_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_read_tokens >= 0),
    ADD COLUMN cache_write_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_write_tokens >= 0);

-- +goose Down
ALTER TABLE llm_usage_hourly
    DROP COLUMN cache_write_tokens,
    DROP COLUMN cache_read_tokens,
    DROP COLUMN output_tokens,
    DROP COLUMN input_tokens,
    DROP COLUMN usage_reported_count;
