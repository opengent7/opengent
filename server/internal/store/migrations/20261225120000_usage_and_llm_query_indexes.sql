-- +goose Up
-- 查询与汇总热路径增量索引（10WH PR 2）：
-- 1. ListLLMUsageRequests(retried_only=true)：仅索引二次重试尝试，避免对未重试请求做全量扫描与 LATERAL 探测。
-- 2. UsageForPeriod：拆分已结束运行区间查询，配合现有 usage_events_running_open 避免 30 天全表扫描。
-- 3. DailyWakeDuration / PlatformDailyWakeDuration：覆盖 wake 终态操作，消除 operations 全表扫描。
CREATE INDEX llm_attempts_tenant_retry_started
    ON llm_attempts (tenant_id, started_at DESC, request_id)
    WHERE attempt_no = 2;

CREATE INDEX usage_events_running_ended
    ON usage_events (ended_at)
    WHERE kind = 'running' AND ended_at IS NOT NULL;

CREATE INDEX operations_wake_daily
    ON operations (tenant_id, finished_at)
    INCLUDE (created_at, status, error_code, project_id)
    WHERE type = 'wake' AND status IN ('succeeded', 'failed');

-- +goose Down
DROP INDEX IF EXISTS operations_wake_daily;
DROP INDEX IF EXISTS usage_events_running_ended;
DROP INDEX IF EXISTS llm_attempts_tenant_retry_started;
