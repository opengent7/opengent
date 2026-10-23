-- +goose Up
-- 模型目录的定期同步（产品决策 2026-10-23）：管理员按连接开启定期同步与"上游已下线自动停用"。同步只读取上游模型列表，
-- 不自动新增目录条目（"上游有、目录没有"的模型由管理员手工确认后添加）；上游重新出现的模型不自动启用。
ALTER TABLE model_gateway_providers
    ADD COLUMN model_sync text NOT NULL DEFAULT 'off',
    ADD COLUMN auto_disable_missing boolean NOT NULL DEFAULT false,
    -- 最近一次同步尝试的时间与结果：ok 或失败分类（不含上游正文）；从未同步时为空串。
    ADD COLUMN last_synced_at timestamptz,
    ADD COLUMN last_sync_result text NOT NULL DEFAULT '',
    -- 最近一次成功读取的上游模型列表（只有 ID、显示名与上下文长度，最多 500 条）与读取时间；失败时保持上一次的值。
    ADD COLUMN last_sync_models jsonb,
    ADD COLUMN last_sync_models_at timestamptz,
    ADD COLUMN last_sync_truncated boolean NOT NULL DEFAULT false;

ALTER TABLE model_gateway_providers
    ADD CONSTRAINT model_gateway_providers_model_sync_check CHECK (model_sync IN ('off', 'on'));

ALTER TABLE model_gateway_providers
    ADD CONSTRAINT model_gateway_providers_last_sync_result_check CHECK (last_sync_result IN (
        '', 'ok', 'auth', 'rate_limited', 'upstream_http', 'upstream_unreachable', 'timeout', 'bad_request', 'unsupported',
        'unhealthy', 'disabled', 'no_credential', 'no_address', 'plugin_unavailable', 'internal', 'gateway_unavailable'));

-- 周期任务按到期时间挑选开启同步的连接（跨租户，平台作用域）。
CREATE INDEX model_gateway_providers_model_sync_due ON model_gateway_providers (last_synced_at NULLS FIRST, id)
    WHERE model_sync = 'on';

-- 目录条目的停用原因：upstream_missing 表示同步发现上游已没有该模型而自动停用；管理员启用时清空。
ALTER TABLE model_catalog_entries
    ADD COLUMN disabled_reason text NOT NULL DEFAULT '',
    ADD COLUMN disabled_at timestamptz;

ALTER TABLE model_catalog_entries
    ADD CONSTRAINT model_catalog_entries_disabled_reason_check CHECK (disabled_reason IN ('', 'upstream_missing'));

-- +goose Down
ALTER TABLE model_catalog_entries DROP CONSTRAINT model_catalog_entries_disabled_reason_check;
ALTER TABLE model_catalog_entries DROP COLUMN disabled_at, DROP COLUMN disabled_reason;
DROP INDEX model_gateway_providers_model_sync_due;
ALTER TABLE model_gateway_providers DROP CONSTRAINT model_gateway_providers_last_sync_result_check;
ALTER TABLE model_gateway_providers DROP CONSTRAINT model_gateway_providers_model_sync_check;
ALTER TABLE model_gateway_providers
    DROP COLUMN last_sync_truncated,
    DROP COLUMN last_sync_models_at,
    DROP COLUMN last_sync_models,
    DROP COLUMN last_sync_result,
    DROP COLUMN last_synced_at,
    DROP COLUMN auto_disable_missing,
    DROP COLUMN model_sync;
