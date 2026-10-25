-- +goose Up
-- 外部后端上报的实际费用（`用户待确认下.md` 第 202 项，D-083 / D-084 规则：默认不入账，租户安全策略 record_backend_cost 开启后才写入）。
-- 租户管理员对 New API / Sub2API 外部连接同步（或部署配置 model_gateway.backend_cost_sync_interval 的周期同步）时，按后端请求 ID 对上本租户
-- 这个连接的尝试（llm_attempts.backend_trace_id），每条后端记录一行：单独的费用口径 cost_source = backend，原始单位与金额（Sub2API 的
-- actual_cost 与标准费用、New API 的额度点数），能换算时的美元金额，以及该尝试被冲销的目录估算（estimate_amount；账本中的估算不删除、
-- 不改写）。只有请求 / 尝试 ID 与连接，不带成员、项目与实例：只对租户管理员可见，不分摊到成员，不进入 llm_usage_events 与小时汇总。
-- 同一后端请求只有一行（唯一键），重复同步更新数字。与尝试记录一样保留 30 天（按 started_at 清理）。旧版本不读这张表。
CREATE TABLE llm_backend_costs (
    id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    -- 外部连接（mgw_）；连接删除后保留到清理
    provider_id text NOT NULL,
    request_id text NOT NULL,
    attempt_id text NOT NULL,
    backend_trace_id text NOT NULL,
    -- 尝试开始时间（范围筛选与清理）
    started_at timestamptz NOT NULL,
    cost_source text NOT NULL DEFAULT 'backend' CHECK (cost_source = 'backend'),
    raw_unit text NOT NULL CHECK (raw_unit IN ('usd', 'quota_points')),
    -- 原始单位是美元时为 USD
    cost_currency text CHECK (cost_currency IS NULL OR cost_currency = 'USD'),
    -- 实际扣除（Sub2API actual_cost、New API 额度点数），原始单位
    actual_amount numeric,
    -- 标准费用（Sub2API total_cost，美元）
    standard_amount numeric,
    -- 换算为美元的实际扣除（Sub2API 即 actual_amount；New API 按 quota_per_unit 换算，不能换算时为空）
    actual_usd numeric,
    quota_per_unit text,
    -- 被冲销的目录估算（美元，cost_status = estimated 的尝试；没有估算时为空）
    estimate_amount numeric,
    synced_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, provider_id, backend_trace_id)
);
CREATE INDEX llm_backend_costs_started ON llm_backend_costs (tenant_id, started_at DESC, id DESC);
ALTER TABLE llm_backend_costs ENABLE ROW LEVEL SECURITY;
ALTER TABLE llm_backend_costs FORCE ROW LEVEL SECURITY;
CREATE POLICY llm_backend_costs_scope ON llm_backend_costs USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 最近一次同步后端费用的时间（周期同步据此判断是否到期；手动同步同样更新）。
ALTER TABLE model_gateway_providers ADD COLUMN backend_costs_synced_at timestamptz;

-- +goose Down
ALTER TABLE model_gateway_providers DROP COLUMN backend_costs_synced_at;
DROP TABLE llm_backend_costs;
