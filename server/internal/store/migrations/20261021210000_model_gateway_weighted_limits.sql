-- +goose Up
-- 模型网关阶段 1 的两项遗留（docs/design/plan-model-gateway-plugins.md §9）：
-- 1. 路由组开放 weighted 策略（平滑加权轮转，按成员权重分配请求）；成员权重收紧为 1–100，已有超过 100 的草稿权重按 100 保存。
--    已发布版本的快照不可修改，保持原样（执行路径按快照中的权重计算）。
-- 2. 账户级调度限制：max_concurrency（同时在上游的请求数）与 max_rpm（每分钟请求数）。为空时使用配置
--    model_gateway.account_max_concurrency / account_max_rpm；0 表示不限，与配置的取值含义一致。
-- RLS 不变（只改已有表的列与约束）。
ALTER TABLE model_route_groups DROP CONSTRAINT model_route_groups_strategy_check;
ALTER TABLE model_route_groups ADD CONSTRAINT model_route_groups_strategy_check CHECK (strategy IN ('order', 'weighted'));

SELECT set_config('app.platform_scope', 'on', true);
UPDATE model_route_members SET weight = 100 WHERE weight > 100;
ALTER TABLE model_route_members DROP CONSTRAINT model_route_members_weight_check;
ALTER TABLE model_route_members ADD CONSTRAINT model_route_members_weight_check CHECK (weight BETWEEN 1 AND 100);

ALTER TABLE model_gateway_accounts
    ADD COLUMN max_concurrency integer CHECK (max_concurrency IS NULL OR max_concurrency BETWEEN 0 AND 1000),
    ADD COLUMN max_rpm         integer CHECK (max_rpm IS NULL OR max_rpm BETWEEN 0 AND 10000);

-- +goose Down
ALTER TABLE model_gateway_accounts DROP COLUMN max_rpm, DROP COLUMN max_concurrency;

ALTER TABLE model_route_members DROP CONSTRAINT model_route_members_weight_check;
ALTER TABLE model_route_members ADD CONSTRAINT model_route_members_weight_check CHECK (weight BETWEEN 1 AND 1000);

-- 回退前的版本只认 order：weighted 的草稿改回 order（已发布快照不变，旧版本的路由按快照中的策略执行）。
SELECT set_config('app.platform_scope', 'on', true);
UPDATE model_route_groups SET strategy = 'order' WHERE strategy = 'weighted';
ALTER TABLE model_route_groups DROP CONSTRAINT model_route_groups_strategy_check;
ALTER TABLE model_route_groups ADD CONSTRAINT model_route_groups_strategy_check CHECK (strategy IN ('order'));
