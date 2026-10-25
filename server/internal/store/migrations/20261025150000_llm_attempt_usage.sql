-- +goose Up
-- 尝试级用量与跨小时更正（M6 L 阶段 3 第 1 / 5 步，docs/design/plan-model-gateway-plugins.md §5.4）。
--
-- 1. llm_attempt_usage_events（只追加，保留 30 天）：模型网关失败切换中被替换的尝试（不是请求最后一条的尝试）各一条用量事件，
--    与该尝试的终态同一事务写入，(tenant_id, request_id, attempt_id) 唯一，重复写入忽略。归属（租户、项目、成员、实例、调用方、
--    路由组与版本、连接与账户、请求模型）由 INSERT … SELECT 从 llm_attempts 复制，不取调用方传入的值；Token、服务模型与按该尝试
--    所用目录条目价格的估算费用来自 Gateway。最后一条尝试的用量仍在请求终态事件（llm_usage_events）上，因此一个尝试的 Token
--    与费用只出现一次。尝试事件不增加业务请求数，只增加尝试数、Token 与费用（§5.4）。
--    单独建表而不是给 llm_usage_events 加 event_kind：终态事件的唯一键 (tenant_id, request_id) 被上一版本的写入
--    （ON CONFLICT (tenant_id, request_id)）依赖，上一版本的汇总也会把同表的尝试事件当成请求计数（向前兼容一个版本）。
-- 2. llm_usage_hourly.attempt_count：上游尝试数 = 带最后一条尝试的终态事件 + 尝试用量事件。上一版本的汇总写入不写这一列（为 0），
--    新版本重算时整小时替换。
-- 3. llm_usage_rollup_marks（跨小时更正）：汇总只自动重算最近已汇总小时的前一小时起的小时；账本行（终态或尝试用量事件）落在
--    更早的小时（写入时数据库时间两小时之前开始的小时）时，在同一事务中标记该小时，汇总任务随后整小时重算（在 30 天原始事件
--    保留期内）；保留期之外的标记只报告、不改写小时汇总。标记以 ON CONFLICT DO UPDATE 写入（持有行锁），汇总先删除标记再读取
--    事件，并发写入不会被漏算。
CREATE TABLE llm_attempt_usage_events (
    event_id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    request_id text NOT NULL,
    attempt_id text NOT NULL,
    attempt_no integer NOT NULL CHECK (attempt_no >= 1),
    project_id text NOT NULL,
    user_id text NOT NULL,
    instance_id text NOT NULL,
    caller_kind text NOT NULL CHECK (caller_kind IN ('instance', 'virtual_key')),
    virtual_key_id text,
    target_scope text NOT NULL CHECK (target_scope IN ('tenant', 'platform')),
    route_group_id text NOT NULL,
    revision_id text NOT NULL,
    provider_id text NOT NULL,
    account_id text NOT NULL,
    requested_model text NOT NULL,
    served_model text,
    status text NOT NULL CHECK (status IN ('succeeded', 'failed', 'aborted')),
    error_class text NOT NULL CHECK (error_class IN ('none', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream', 'client_aborted', 'internal')),
    usage_status text NOT NULL CHECK (usage_status IN ('unknown', 'partial', 'complete')),
    input_tokens bigint CHECK (input_tokens >= 0),
    output_tokens bigint CHECK (output_tokens >= 0),
    cache_read_tokens bigint CHECK (cache_read_tokens >= 0),
    cache_write_tokens bigint CHECK (cache_write_tokens >= 0),
    price_snapshot jsonb,
    cost_amount numeric CHECK (cost_amount IS NULL OR cost_amount >= 0),
    cost_currency text,
    cost_basis text,
    cost_status text CHECK (cost_status IN ('priced', 'unpriced', 'quota', 'estimated')),
    cost_source text,
    occurred_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, request_id, attempt_id),
    -- unknown 时 Token 为空（未知，不是 0）
    CHECK ((usage_status = 'unknown') = (input_tokens IS NULL AND output_tokens IS NULL AND cache_read_tokens IS NULL AND cache_write_tokens IS NULL)),
    CHECK (cost_status IS DISTINCT FROM 'estimated' OR (cost_amount IS NOT NULL AND cost_currency IS NOT NULL))
);
CREATE INDEX llm_attempt_usage_events_tenant_occurred ON llm_attempt_usage_events (tenant_id, occurred_at);
ALTER TABLE llm_attempt_usage_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE llm_attempt_usage_events FORCE ROW LEVEL SECURITY;
CREATE POLICY llm_attempt_usage_events_scope ON llm_attempt_usage_events USING (app_platform_scope() OR tenant_id = app_tenant_id());
REVOKE UPDATE ON llm_attempt_usage_events FROM opengent_app;

ALTER TABLE llm_usage_hourly ADD COLUMN attempt_count bigint NOT NULL DEFAULT 0 CHECK (attempt_count >= 0);

CREATE TABLE llm_usage_rollup_marks (
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    -- 小时的开始（UTC 整点，由应用计算）
    period_start timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, period_start)
);
ALTER TABLE llm_usage_rollup_marks ENABLE ROW LEVEL SECURITY;
ALTER TABLE llm_usage_rollup_marks FORCE ROW LEVEL SECURITY;
CREATE POLICY llm_usage_rollup_marks_scope ON llm_usage_rollup_marks USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE llm_usage_rollup_marks;
ALTER TABLE llm_usage_hourly DROP COLUMN attempt_count;
DROP TABLE llm_attempt_usage_events;
