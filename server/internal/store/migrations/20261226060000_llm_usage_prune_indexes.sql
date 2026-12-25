-- +goose Up
-- 平台级批量裁剪（LLMUsageService.PruneUsage）所需的单列时间戳索引（全量仅增不改）。
CREATE INDEX IF NOT EXISTS llm_usage_events_occurred_at
    ON llm_usage_events (occurred_at);

CREATE INDEX IF NOT EXISTS llm_usage_hourly_period_start
    ON llm_usage_hourly (period_start);

CREATE INDEX IF NOT EXISTS llm_attempts_started_at
    ON llm_attempts (started_at);

CREATE INDEX IF NOT EXISTS llm_attempt_usage_events_occurred_at
    ON llm_attempt_usage_events (occurred_at);

CREATE INDEX IF NOT EXISTS llm_backend_costs_started_at
    ON llm_backend_costs (started_at);

CREATE INDEX IF NOT EXISTS model_continuation_bindings_expires_at
    ON model_continuation_bindings (expires_at);

-- +goose Down
DROP INDEX IF EXISTS model_continuation_bindings_expires_at;
DROP INDEX IF EXISTS llm_backend_costs_started_at;
DROP INDEX IF EXISTS llm_attempt_usage_events_occurred_at;
DROP INDEX IF EXISTS llm_attempts_started_at;
DROP INDEX IF EXISTS llm_usage_hourly_period_start;
DROP INDEX IF EXISTS llm_usage_events_occurred_at;
