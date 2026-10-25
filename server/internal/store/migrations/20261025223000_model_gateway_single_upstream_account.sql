-- +goose Up
-- 外部连接的“模型在后端只有一个上游账户”确认（产品负责人 2026-10-25 确认第 195 项，D-083 / D-084 规则：默认值保持原行为）。
-- 外部后端在自己的渠道 / 账户之间调度，默认不登记 Responses 的 continuation 绑定；租户管理员确认后端对这个连接的模型只有一个上游
-- 账户时，回复与自有连接一样登记绑定。只对 New API 与 Sub2API 的外部连接开启（service 校验）。默认 false，升级后行为不变；旧版本不读
-- 这一列（旧版本的 Gateway 不为外部连接登记绑定，继续时 CONTINUATION_UNSUPPORTED，与关闭时相同）。
ALTER TABLE model_gateway_providers ADD COLUMN single_upstream_account boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE model_gateway_providers DROP COLUMN single_upstream_account;
