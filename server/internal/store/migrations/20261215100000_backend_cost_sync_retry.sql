-- +goose Up
-- 独立记录后端费用周期同步的最近尝试时间、下次可重试时间与连续失败次数，避免持续失败连接占据队首饿死其余健康连接。
ALTER TABLE model_gateway_providers
    ADD COLUMN backend_costs_attempted_at timestamptz,
    ADD COLUMN backend_costs_next_attempt_at timestamptz,
    ADD COLUMN backend_costs_consecutive_failures integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE model_gateway_providers
    DROP COLUMN backend_costs_consecutive_failures,
    DROP COLUMN backend_costs_next_attempt_at,
    DROP COLUMN backend_costs_attempted_at;
