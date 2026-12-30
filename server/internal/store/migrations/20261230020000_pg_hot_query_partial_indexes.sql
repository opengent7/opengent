-- +goose Up
-- 热路径调度容量核算与 LLM 用量 / 评测查询局部覆盖索引（10WH，全量仅增不改）。
-- 1. ListSchedulableNodes / GetPlacedNodeCapacity：按 (tenant_id, node_id, state) 覆盖已放置实例，
--    以 WHERE node_id IS NOT NULL 确保对任意 running_states 参数及预编译通用计划（Call #6+）均稳定走 Index Only Scan。
CREATE INDEX IF NOT EXISTS agent_instances_tenant_node_claimed
    ON agent_instances (tenant_id, node_id, state)
    INCLUDE (id, cpu_millis, memory_bytes)
    WHERE node_id IS NOT NULL;

-- 2. SummarizeInstanceLLMLedgerForEval / CountLLMRequestPayloadsByInstance：排除 instance_id = '' 的虚拟 Key 流量。
CREATE INDEX IF NOT EXISTS llm_usage_events_tenant_instance
    ON llm_usage_events (tenant_id, instance_id)
    WHERE instance_id <> '';

-- 3. SummarizeInstanceLLMAttemptsForEval：仅索引 mTLS 实例调用尝试（caller_kind = 'instance'），覆盖 attempt_no 实现 Index Only Scan。
CREATE INDEX IF NOT EXISTS llm_attempts_tenant_instance
    ON llm_attempts (tenant_id, instance_id)
    INCLUDE (attempt_no)
    WHERE caller_kind = 'instance';

-- 4. ListLLMUsageRequests 按非成功状态 / 非 none 错误类别分页：局部键集索引，避开绝大多数成功请求。
CREATE INDEX IF NOT EXISTS llm_usage_events_tenant_non_ok_status
    ON llm_usage_events (tenant_id, status, occurred_at DESC, event_id DESC)
    WHERE status <> 'succeeded';

CREATE INDEX IF NOT EXISTS llm_usage_events_tenant_error_class
    ON llm_usage_events (tenant_id, error_class, occurred_at DESC, event_id DESC)
    WHERE error_class <> 'none';

-- +goose Down
DROP INDEX IF EXISTS llm_usage_events_tenant_error_class;
DROP INDEX IF EXISTS llm_usage_events_tenant_non_ok_status;
DROP INDEX IF EXISTS llm_attempts_tenant_instance;
DROP INDEX IF EXISTS llm_usage_events_tenant_instance;
DROP INDEX IF EXISTS agent_instances_tenant_node_claimed;
