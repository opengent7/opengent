-- +goose Up
-- 已确认的沙箱目标默认行为改为管理员开关（D-083；用户待确认第 99、119 / 126、121 / 130 / 143、129、140 项）。默认值保持原行为；
-- 向前兼容：只加带默认值的列，上一版本不读写它们（sqlc 生成的查询列出具体列）。

-- 平台提供哪些沙箱驱动（超级管理员）：{"hidden_drivers": [...]}，隐藏的驱动不能用于新目标，已有目标照常工作。空对象即提供全部
-- 已注册的驱动。读取时宽松解析（domain.ParseSandboxDriverSettings）。
ALTER TABLE platform_settings ADD COLUMN sandbox_drivers jsonb NOT NULL DEFAULT '{}';

-- 沙箱目标创建后可以修改的设置（租户管理员）：严格账号校验、是否运行自定义镜像，以及 Vercel 的快照保留份数、快照过期天数与
-- 资源配比处理。驱动选项 options 是沙箱的寻址，创建后不能修改；这里的设置可以随时修改。结构随驱动不同、不出现在 SQL 条件中，
-- 放在 JSONB，读取时宽松解析（domain.ParseSandboxTargetSettings，缺少的项按默认值）。
ALTER TABLE target_sandbox_configs
    ADD COLUMN settings jsonb NOT NULL DEFAULT '{}' CONSTRAINT target_sandbox_configs_settings_object CHECK (jsonb_typeof(settings) = 'object');

-- +goose Down
ALTER TABLE target_sandbox_configs DROP COLUMN settings;
ALTER TABLE platform_settings DROP COLUMN sandbox_drivers;
