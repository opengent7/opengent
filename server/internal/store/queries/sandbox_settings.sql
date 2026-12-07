-- name: GetSandboxDriverSettings :one
SELECT sandbox_drivers FROM platform_settings WHERE id = 'default';

-- name: SetSandboxDriverSettings :one
UPDATE platform_settings SET sandbox_drivers = $1, updated_at = now() WHERE id = 'default' RETURNING sandbox_drivers;

-- name: SetTargetSandboxSettings :one
UPDATE target_sandbox_configs SET settings = sqlc.arg('settings'), healthy = sqlc.arg('healthy'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = sqlc.arg('target_id')
RETURNING *;
