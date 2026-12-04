-- +goose Up
-- 模型网关 Phase 3（D-122）：路由组可选的内容路由策略（规则意图路由与自有连接决策模型配置），默认为空对象，
-- 发布时随 strategy_snapshot 一起写入不可变发布版本；需同时开启租户安全策略 model_gateway_content_routing 才生效。

ALTER TABLE model_route_groups
    ADD COLUMN content_routing jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE model_route_groups
    DROP COLUMN content_routing;
