-- +goose Up
-- 模型请求账本（M6 L 阶段 0，docs/design/plan-model-gateway-plugins.md §5.4）：Gateway 代换端点每个请求结束后追加一条
-- 元数据事件（不含正文、请求头值与完整路径），按小时汇总到 llm_usage_hourly。原始事件保留 30 天，小时汇总保留 13 个月。
-- Token、费用、路由与模型列留给模型网关（阶段 1 / 3）填写，代换路径为空、usage_status = unknown。
-- 除租户外不建外键：项目、实例、供应商删除后用量归属仍要保留；租户删除时级联删除（同 usage_events）。
CREATE TABLE llm_usage_events (
    event_id text PRIMARY KEY,
    event_kind text NOT NULL CHECK (event_kind = 'request_terminal'),
    request_id text NOT NULL,
    attempt_id text,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id text NOT NULL,
    user_id text NOT NULL,
    instance_id text NOT NULL,
    caller_kind text NOT NULL CHECK (caller_kind IN ('instance', 'virtual_key')),
    target_scope text NOT NULL CHECK (target_scope IN ('tenant', 'platform')),
    virtual_key_id text,
    route_id text,
    route_group_id text,
    revision_id text,
    provider_id text,
    backend_request_id text,
    account_id text,
    requested_model text,
    served_model text,
    input_tokens bigint,
    output_tokens bigint,
    cache_read_tokens bigint,
    cache_write_tokens bigint,
    usage_status text NOT NULL CHECK (usage_status IN ('unknown', 'partial', 'complete')),
    status text NOT NULL CHECK (status IN ('succeeded', 'failed', 'denied', 'aborted')),
    error_class text NOT NULL CHECK (error_class IN ('none', 'denied', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream', 'client_aborted', 'internal')),
    method text NOT NULL CHECK (method IN ('GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD', 'OPTIONS', 'other')),
    protocol_path text NOT NULL CHECK (protocol_path IN ('messages', 'chat_completions', 'responses', 'models', 'embeddings', 'other')),
    status_code integer NOT NULL CHECK (status_code BETWEEN 100 AND 599),
    latency_ms bigint NOT NULL CHECK (latency_ms >= 0),
    bytes_in bigint NOT NULL CHECK (bytes_in >= 0),
    bytes_out bigint NOT NULL CHECK (bytes_out >= 0),
    client_aborted boolean NOT NULL,
    price_snapshot jsonb,
    cost_amount numeric,
    cost_currency text,
    cost_basis text,
    cost_status text CHECK (cost_status IN ('priced', 'unpriced', 'quota', 'estimated')),
    cost_source text,
    raw_amount numeric,
    raw_unit text,
    conversion_rule_version text,
    occurred_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, request_id)
);
CREATE INDEX llm_usage_events_tenant_occurred ON llm_usage_events (tenant_id, occurred_at);
ALTER TABLE llm_usage_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE llm_usage_events FORCE ROW LEVEL SECURITY;
CREATE POLICY llm_usage_events_scope ON llm_usage_events USING (app_platform_scope() OR tenant_id = app_tenant_id());
-- 只追加：除保留期清理外不改写事件；对账更正（阶段 3）以追加事件表示。
REVOKE UPDATE ON llm_usage_events FROM opengent_app;

-- 小时汇总：按 (租户, 成员, 项目, 实例, 供应商, 模型, 小时) 幂等覆盖。request_count 是全部终态请求，failed / denied /
-- aborted 分别计数（互不包含）；latency_ms 是耗时之和（平均值 = latency_ms / request_count）。
CREATE TABLE llm_usage_hourly (
    id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    user_id text NOT NULL,
    project_id text NOT NULL,
    instance_id text NOT NULL,
    provider_id text,
    model text,
    target_scope text NOT NULL CHECK (target_scope IN ('tenant', 'platform')),
    period_start timestamptz NOT NULL,
    request_count bigint NOT NULL CHECK (request_count >= 0),
    failed_count bigint NOT NULL CHECK (failed_count >= 0),
    denied_count bigint NOT NULL CHECK (denied_count >= 0),
    aborted_count bigint NOT NULL CHECK (aborted_count >= 0),
    latency_ms bigint NOT NULL CHECK (latency_ms >= 0),
    bytes_in bigint NOT NULL CHECK (bytes_in >= 0),
    bytes_out bigint NOT NULL CHECK (bytes_out >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (tenant_id, user_id, project_id, instance_id, provider_id, model, period_start)
);
CREATE INDEX llm_usage_hourly_tenant_period ON llm_usage_hourly (tenant_id, period_start);
CREATE INDEX llm_usage_hourly_member_period ON llm_usage_hourly (tenant_id, user_id, period_start);
CREATE INDEX llm_usage_hourly_project_period ON llm_usage_hourly (tenant_id, project_id, period_start);
CREATE INDEX llm_usage_hourly_instance_period ON llm_usage_hourly (tenant_id, instance_id, period_start);
CREATE INDEX llm_usage_hourly_provider_period ON llm_usage_hourly (tenant_id, provider_id, period_start);
ALTER TABLE llm_usage_hourly ENABLE ROW LEVEL SECURITY;
ALTER TABLE llm_usage_hourly FORCE ROW LEVEL SECURITY;
CREATE POLICY llm_usage_hourly_scope ON llm_usage_hourly USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE llm_usage_hourly;
DROP TABLE llm_usage_events;
