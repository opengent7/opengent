-- +goose Up
-- 将原 e2b 兼容驱动拆分为独立驱动：e2b（标准 E2B 协议：E2B 云与 E2B Embed）、cubesandbox（腾讯云 CubeSandbox，仅自托管）
-- 与 space（Perplexity SPACE，仅自托管），消除运行时方言探测与能力声明失真。
-- 向前兼容：仅扩展 driver CHECK 并将新自托管驱动纳入 target_sandbox_configs_hosting 约束，不影响既有驱动与列结构。
ALTER TABLE target_sandbox_configs DROP CONSTRAINT target_sandbox_configs_driver_check;
ALTER TABLE target_sandbox_configs
    ADD CONSTRAINT target_sandbox_configs_driver_check CHECK (driver IN ('opensandbox', 'e2b', 'cubesandbox', 'space', 'vercel', 'daytona'));
ALTER TABLE target_sandbox_configs DROP CONSTRAINT target_sandbox_configs_hosting;
ALTER TABLE target_sandbox_configs
    ADD CONSTRAINT target_sandbox_configs_hosting CHECK (driver NOT IN ('opensandbox', 'cubesandbox', 'space') OR hosting = 'self-hosted');

-- +goose Down
-- 回退前删除新驱动的目标（上一版本无法加载它们；目标删除级联到配置）。
DELETE FROM execution_targets WHERE id IN (SELECT target_id FROM target_sandbox_configs WHERE driver IN ('cubesandbox', 'space'));
ALTER TABLE target_sandbox_configs DROP CONSTRAINT target_sandbox_configs_hosting;
ALTER TABLE target_sandbox_configs
    ADD CONSTRAINT target_sandbox_configs_hosting CHECK (driver <> 'opensandbox' OR hosting = 'self-hosted');
ALTER TABLE target_sandbox_configs DROP CONSTRAINT target_sandbox_configs_driver_check;
ALTER TABLE target_sandbox_configs
    ADD CONSTRAINT target_sandbox_configs_driver_check CHECK (driver IN ('opensandbox', 'e2b', 'vercel', 'daytona'));
