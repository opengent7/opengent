-- +goose Up
-- 热路径复合索引：对齐实例租户分页、模型网关按供应商最近尝试查询、尝试关联用量事件与按时间倒序分页。
CREATE INDEX agent_instances_tenant_created_id ON agent_instances (tenant_id, created_at, id);
CREATE INDEX llm_attempts_tenant_provider_started ON llm_attempts (tenant_id, provider_id, started_at DESC);
CREATE INDEX llm_usage_events_tenant_attempt ON llm_usage_events (tenant_id, attempt_id) WHERE attempt_id IS NOT NULL;
CREATE INDEX llm_usage_events_tenant_occurred_event ON llm_usage_events (tenant_id, occurred_at DESC, event_id DESC);

-- +goose Down
DROP INDEX IF EXISTS llm_usage_events_tenant_occurred_event;
DROP INDEX IF EXISTS llm_usage_events_tenant_attempt;
DROP INDEX IF EXISTS llm_attempts_tenant_provider_started;
DROP INDEX IF EXISTS agent_instances_tenant_created_id;
