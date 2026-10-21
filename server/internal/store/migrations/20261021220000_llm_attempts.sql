-- +goose Up
-- 模型网关调用前的持久尝试记录（M6 L 阶段 1，docs/design/plan-model-gateway-plugins.md §5.4、§9 阶段 1 第 5 步）：
-- `/m/` 每次调用上游之前先写一条 dispatching 记录（写不进去就不调用上游，返回 503），尝试结束后改为 succeeded / failed /
-- aborted；同一请求的失败切换是同一 request_id 下的多条记录（attempt_no 从 1 递增）。进程崩溃或写终态失败留下的
-- dispatching 记录由用量汇总周期任务在超过阈值后标为 unknown（待对账，不自动重放、不当作未消费）。
-- 只有元数据：归属、路由组与版本、连接与账户、状态、错误类别、状态码与耗时；不含正文、请求头值与凭据（D-076 / D-078）。
-- 请求终态仍是 llm_usage_events 中的一条事件（其 attempt_id 指向最后一条尝试，终态与最后一条尝试同一事务提交）。
-- 原始记录与 llm_usage_events 一样保留 30 天；除租户外不建外键（同 llm_usage_events）。
CREATE TABLE llm_attempts (
    attempt_id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    request_id text NOT NULL,
    attempt_no integer NOT NULL CHECK (attempt_no >= 1),
    project_id text NOT NULL,
    user_id text NOT NULL,
    instance_id text NOT NULL,
    caller_kind text NOT NULL CHECK (caller_kind IN ('instance', 'virtual_key')),
    target_scope text NOT NULL CHECK (target_scope IN ('tenant', 'platform')),
    route_group_id text NOT NULL,
    revision_id text NOT NULL,
    provider_id text NOT NULL,
    account_id text NOT NULL,
    requested_model text NOT NULL,
    status text NOT NULL CHECK (status IN ('dispatching', 'succeeded', 'failed', 'aborted', 'unknown')),
    error_class text CHECK (error_class IN ('none', 'denied', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream', 'client_aborted', 'internal')),
    -- status_code 是上游的状态码（成功时为写给实例的状态码）；没有拿到上游响应时为空。
    status_code integer CHECK (status_code BETWEEN 100 AND 599),
    -- wrote 表示这次尝试已经向实例写出了字节（此后不再切换）；first_byte_ms 是从发出到写出首字节的耗时。
    wrote boolean NOT NULL DEFAULT false,
    first_byte_ms bigint CHECK (first_byte_ms >= 0),
    latency_ms bigint CHECK (latency_ms >= 0),
    started_at timestamptz NOT NULL,
    finished_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, request_id, attempt_id),
    UNIQUE (tenant_id, request_id, attempt_no),
    -- 终态（succeeded / failed / aborted）必须有结束时间与错误类别；dispatching 没有。unknown 可能是从未写终态的记录。
    CHECK ((status IN ('succeeded', 'failed', 'aborted')) = (finished_at IS NOT NULL AND error_class IS NOT NULL AND latency_ms IS NOT NULL)),
    CHECK ((status = 'succeeded') = (error_class IS NOT DISTINCT FROM 'none'))
);
CREATE INDEX llm_attempts_tenant_started ON llm_attempts (tenant_id, started_at);
-- 扫描 dispatching 的记录（只有很少的行处于这一状态）。
CREATE INDEX llm_attempts_tenant_dispatching ON llm_attempts (tenant_id, started_at) WHERE status = 'dispatching';
ALTER TABLE llm_attempts ENABLE ROW LEVEL SECURITY;
ALTER TABLE llm_attempts FORCE ROW LEVEL SECURITY;
CREATE POLICY llm_attempts_scope ON llm_attempts USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE llm_attempts;
