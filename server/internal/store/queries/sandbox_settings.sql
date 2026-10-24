-- 沙箱目标的管理员开关（D-083；用户待确认第 99、119 / 126、121 / 130 / 143、129、140 项）。

-- name: GetSandboxDriverSettings :one
-- 平台提供哪些沙箱驱动（platform_settings 不启用 RLS，任何作用域都能读取）。
SELECT sandbox_drivers FROM platform_settings WHERE id = 'default';

-- name: SetSandboxDriverSettings :one
-- 整体替换（domain.SandboxDriverSettings 校验后写入）。
UPDATE platform_settings SET sandbox_drivers = $1, updated_at = now() WHERE id = 'default' RETURNING sandbox_drivers;

-- name: SetTargetSandboxSettings :one
-- 修改沙箱目标的可修改设置（整体替换为补齐默认值后的设置）；healthy 按新设置重新判断最近一次校验结果（严格账号校验）。
UPDATE target_sandbox_configs SET settings = sqlc.arg('settings'), healthy = sqlc.arg('healthy'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = sqlc.arg('target_id')
RETURNING *;
