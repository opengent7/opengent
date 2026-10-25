-- +goose Up
-- 已确认的默认做法改为管理员开关（产品负责人 2026-10-25，第 197、198、228、233 项）。第 197、198 项是租户安全策略
-- （tenants.security_policy，JSONB，缺省取默认值），不需要新列。
-- 1. 实例日志返回前是否替换格式已知的 Key 与令牌（第 228 项，domain.InstanceLogSettings）；默认不替换。
ALTER TABLE platform_settings ADD COLUMN instance_logs jsonb NOT NULL DEFAULT '{}'::jsonb;
-- 2. 是否记住模型供应商最近一次连通性测试的结果并定期自动测试（第 233 项）；默认关闭。周期任务按它挑选租户，所以是独立列。
ALTER TABLE tenants ADD COLUMN model_provider_auto_test boolean NOT NULL DEFAULT false;
CREATE INDEX tenants_model_provider_auto_test ON tenants (id) WHERE model_provider_auto_test;
-- 3. 最近一次测试的结果：只有是否成功、失败分类、耗时与时间（不保存上游正文、地址与 Key）。开关关闭时为空；修改供应商时清除。
ALTER TABLE model_providers
    ADD COLUMN last_test_ok boolean,
    ADD COLUMN last_test_error_class text NOT NULL DEFAULT '',
    ADD COLUMN last_test_latency_ms bigint NOT NULL DEFAULT 0,
    ADD COLUMN last_test_automatic boolean NOT NULL DEFAULT false,
    ADD COLUMN last_tested_at timestamptz;

-- +goose Down
ALTER TABLE model_providers
    DROP COLUMN last_tested_at,
    DROP COLUMN last_test_automatic,
    DROP COLUMN last_test_latency_ms,
    DROP COLUMN last_test_error_class,
    DROP COLUMN last_test_ok;
DROP INDEX tenants_model_provider_auto_test;
ALTER TABLE tenants DROP COLUMN model_provider_auto_test;
ALTER TABLE platform_settings DROP COLUMN instance_logs;
