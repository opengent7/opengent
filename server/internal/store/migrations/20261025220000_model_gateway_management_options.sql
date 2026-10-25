-- +goose Up
-- 外部连接管理通道的连接选项（产品负责人 2026-10-25 确认第 179、180、182 项，D-083：确认的做法为默认，另一种做法做成开关）。
-- 默认值保持原行为，升级后不变；旧版本不读这些列（滚动升级窗口内旧版本按默认做法执行）。
--
-- 1. reconcile_quota_per_unit（第 179 项，New API）：对账时按后端报告的 QuotaPerUnit 把额度点数换算为美元，与 OpenGent 的估算按 1% 规则
--    比较费用。默认 false（New API 的额度点数不比较费用）。
-- 2. reconcile_scope（第 180 项，New API）：对账读取的后端记录范围。backend_user（默认）读整个后端用户的消费日志；current_token 只读连接
--    当前推理令牌名称的记录（轮换前旧令牌的请求显示为后端缺失）。
-- 3. rotation_delete_original_key（第 182 项）：第一次托管轮换后删除管理员原有的推理 Key。默认 true；false 时原 Key 保留在后端
--    （托管对象标为 detached），只删除 OpenGent 新建的 Key。
ALTER TABLE model_gateway_providers
    ADD COLUMN reconcile_quota_per_unit boolean NOT NULL DEFAULT false,
    ADD COLUMN reconcile_scope text NOT NULL DEFAULT 'backend_user' CHECK (reconcile_scope IN ('backend_user', 'current_token')),
    ADD COLUMN rotation_delete_original_key boolean NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE model_gateway_providers
    DROP COLUMN rotation_delete_original_key,
    DROP COLUMN reconcile_scope,
    DROP COLUMN reconcile_quota_per_unit;
