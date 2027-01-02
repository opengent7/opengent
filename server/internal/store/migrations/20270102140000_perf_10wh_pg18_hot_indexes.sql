-- +goose Up
-- PG18 热路径覆盖索引与局部索引（10WH，全量仅增不改）。
-- 1. GetProjectLLMUsageBudgetWindow / GetVirtualKeyLLMUsageBudgetWindow / ListVirtualKeysLLMUsageBudgetWindows：
--    覆盖预算窗口聚合所需全部列，在只追加的 llm_usage_events 上稳定走 Index Only Scan。
CREATE INDEX IF NOT EXISTS llm_usage_events_tenant_project_budget_cov
    ON llm_usage_events (tenant_id, project_id, occurred_at DESC)
    INCLUDE (cost_amount, cost_status, cost_currency, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens);

CREATE INDEX IF NOT EXISTS llm_usage_events_tenant_vkey_budget_cov
    ON llm_usage_events (tenant_id, virtual_key_id, occurred_at DESC)
    INCLUDE (cost_amount, cost_status, cost_currency, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
    WHERE virtual_key_id IS NOT NULL;

-- 2. ListPlatformAuditLogsPage(tenant_id IS NULL, result = 'failure')：局部键集索引避开全量成功审计行。
CREATE INDEX IF NOT EXISTS audit_logs_failure_created_id
    ON audit_logs (created_at DESC, id DESC)
    WHERE result = 'failure';

-- 3. ListLLMUsageRequests 按 provider_id / route_group_id 筛选的局部键集索引。
CREATE INDEX IF NOT EXISTS llm_usage_events_tenant_provider_occurred_event
    ON llm_usage_events (tenant_id, provider_id, occurred_at DESC, event_id DESC)
    WHERE provider_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS llm_usage_events_tenant_route_group_occurred_event
    ON llm_usage_events (tenant_id, route_group_id, occurred_at DESC, event_id DESC)
    WHERE route_group_id IS NOT NULL;

-- 4. ListDuplicateImageBuildTagWinners / ListUntaggedImageBuilds（每 15 秒巡检）：
--    前者以覆盖局部索引支撑流式 GroupAggregate + LATERAL 消除外排落盘与自连接；后者以极小局部索引直接命中未打标成功构建。
CREATE INDEX IF NOT EXISTS custom_image_builds_tagged_winner
    ON custom_image_builds (
        tenant_id,
        custom_image_id,
        image_tag,
        COALESCE(finished_at, created_at) DESC,
        id DESC
    )
    INCLUDE (image_ref, status)
    WHERE image_tag <> '';

CREATE INDEX IF NOT EXISTS custom_image_builds_untagged_succeeded
    ON custom_image_builds (COALESCE(finished_at, created_at) DESC, id DESC)
    WHERE status = 'succeeded' AND image_tag = '' AND image_ref <> '';

-- 5. agent_instances 周期清扫局部/覆盖索引（跨过交错的 purged/running/applied 实例）：
--    ListTunnelEgressInstances（每 30 秒）、ListReclaimCandidates、ListEnvironmentConfirmingInstances。
CREATE INDEX IF NOT EXISTS agent_instances_tunnel_egress
    ON agent_instances (id)
    INCLUDE (tenant_id, project_id, state)
    WHERE node_id IS NULL AND tunnel_cert_serial <> '';

CREATE INDEX IF NOT EXISTS agent_instances_reclaim_unpinned_id
    ON agent_instances (id)
    WHERE state IN ('hibernated', 'stopped') AND NOT pinned;

CREATE INDEX IF NOT EXISTS agent_instances_environment_confirming
    ON agent_instances (tenant_id, id)
    INCLUDE (environment_id_run_op_id)
    WHERE state = 'running' AND environment_id_status = 'confirming' AND environment_id_run_op_id IS NOT NULL;

-- 6. ListVisibleInstanceEventsAfter SSE 断线续传：按 owner_id / project_id / previous_owner_id 分支直达索引。
CREATE INDEX IF NOT EXISTS instance_events_tenant_owner_seq
    ON instance_events (tenant_id, owner_id, seq)
    INCLUDE (project_id);

CREATE INDEX IF NOT EXISTS instance_events_tenant_project_seq
    ON instance_events (tenant_id, project_id, seq);

CREATE INDEX IF NOT EXISTS instance_events_tenant_prev_owner_seq
    ON instance_events (tenant_id, previous_owner_id, seq)
    WHERE previous_owner_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS instance_events_tenant_prev_owner_seq;
DROP INDEX IF EXISTS instance_events_tenant_project_seq;
DROP INDEX IF EXISTS instance_events_tenant_owner_seq;
DROP INDEX IF EXISTS agent_instances_environment_confirming;
DROP INDEX IF EXISTS agent_instances_reclaim_unpinned_id;
DROP INDEX IF EXISTS agent_instances_tunnel_egress;
DROP INDEX IF EXISTS custom_image_builds_untagged_succeeded;
DROP INDEX IF EXISTS custom_image_builds_tagged_winner;
DROP INDEX IF EXISTS llm_usage_events_tenant_route_group_occurred_event;
DROP INDEX IF EXISTS llm_usage_events_tenant_provider_occurred_event;
DROP INDEX IF EXISTS audit_logs_failure_created_id;
DROP INDEX IF EXISTS llm_usage_events_tenant_vkey_budget_cov;
DROP INDEX IF EXISTS llm_usage_events_tenant_project_budget_cov;
