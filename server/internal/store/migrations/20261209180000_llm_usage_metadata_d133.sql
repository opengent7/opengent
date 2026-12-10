-- +goose Up
-- D-133: 扩展 D-076 账本白名单元数据（不含任何正文或凭据）：推理 Token、1h 缓存写 Token、终止原因与流式标记。
ALTER TABLE llm_usage_events
    ADD COLUMN reasoning_tokens bigint,
    ADD COLUMN cache_write_1h_tokens bigint,
    ADD COLUMN stop_reason text,
    ADD COLUMN stream boolean;

ALTER TABLE llm_attempt_usage_events
    ADD COLUMN reasoning_tokens bigint,
    ADD COLUMN cache_write_1h_tokens bigint;

ALTER TABLE llm_usage_hourly
    ADD COLUMN reasoning_tokens bigint NOT NULL DEFAULT 0,
    ADD COLUMN cache_write_1h_tokens bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE llm_usage_hourly
    DROP COLUMN IF EXISTS cache_write_1h_tokens,
    DROP COLUMN IF EXISTS reasoning_tokens;

ALTER TABLE llm_attempt_usage_events
    DROP COLUMN IF EXISTS cache_write_1h_tokens,
    DROP COLUMN IF EXISTS reasoning_tokens;

ALTER TABLE llm_usage_events
    DROP COLUMN IF EXISTS stream,
    DROP COLUMN IF EXISTS stop_reason,
    DROP COLUMN IF EXISTS cache_write_1h_tokens,
    DROP COLUMN IF EXISTS reasoning_tokens;
