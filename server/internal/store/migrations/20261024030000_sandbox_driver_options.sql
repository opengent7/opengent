-- +goose Up
-- M7-1（plan-m7-sandbox-drivers.md 第四节第 3 点）：沙箱目标的驱动枚举增加 vercel 与 daytona（只能 SaaS 托管；驱动通过一致性
-- 测试后才注册，控制面在此之前拒绝创建），并增加按驱动校验的非机密选项 options（Vercel 的 team_id / project_id、Daytona 的
-- region；opensandbox 与 e2b 为空对象）。凭据仍是单个信封加密的密文，不进入 options。
-- 向前兼容：只放宽 CHECK、加带默认值的列；上一版本不读写 options（sqlc 生成的查询列出具体列）。
ALTER TABLE target_sandbox_configs
    ADD COLUMN options jsonb NOT NULL DEFAULT '{}' CONSTRAINT target_sandbox_configs_options_object CHECK (jsonb_typeof(options) = 'object');
ALTER TABLE target_sandbox_configs DROP CONSTRAINT target_sandbox_configs_driver_check;
ALTER TABLE target_sandbox_configs
    ADD CONSTRAINT target_sandbox_configs_driver_check CHECK (driver IN ('opensandbox', 'e2b', 'vercel', 'daytona'));
ALTER TABLE target_sandbox_configs
    ADD CONSTRAINT target_sandbox_configs_saas_only CHECK (driver NOT IN ('vercel', 'daytona') OR hosting = 'saas');

-- +goose Down
-- 回退前删除新驱动的目标（上一版本无法加载它们；目标删除级联到配置）。
DELETE FROM execution_targets WHERE id IN (SELECT target_id FROM target_sandbox_configs WHERE driver IN ('vercel', 'daytona'));
ALTER TABLE target_sandbox_configs DROP CONSTRAINT target_sandbox_configs_saas_only;
ALTER TABLE target_sandbox_configs DROP CONSTRAINT target_sandbox_configs_driver_check;
ALTER TABLE target_sandbox_configs ADD CONSTRAINT target_sandbox_configs_driver_check CHECK (driver IN ('opensandbox', 'e2b'));
ALTER TABLE target_sandbox_configs DROP COLUMN options;
