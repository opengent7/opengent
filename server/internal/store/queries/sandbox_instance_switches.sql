-- name: ClaimInstanceSandboxImage :exec
UPDATE agent_instances i
SET sandbox_image = i.image, sandbox_runtime_version_id = i.runtime_version_id, updated_at = now()
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('id') AND i.sandbox_image IS NULL
  AND EXISTS (SELECT 1 FROM target_sandbox_configs c WHERE c.tenant_id = i.tenant_id AND c.target_id = i.target_id);

-- name: SetInstanceEgressWarning :exec
UPDATE agent_instances SET egress_warning = sqlc.arg('egress_warning'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstanceEgressWarning :exec
UPDATE agent_instances SET egress_warning = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND egress_warning IS NOT NULL;

-- name: MarkInstanceSessionWarned :execrows
-- 仅对同一次运行首次标记，返回 1 的副本负责发送提醒（多副本只发一次）。
UPDATE agent_instances SET session_warned_at = sqlc.arg('at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state = 'running'
  AND state_changed_at = sqlc.arg('state_changed_at')
  AND (session_warned_at IS NULL OR session_warned_at < state_changed_at);

-- name: ListTargetSandboxInstances :many
SELECT * FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = sqlc.arg('target_id')
  AND state NOT IN ('pending', 'provisioning', 'archived', 'purged', 'deleting')
ORDER BY id;

-- name: ListTunnelEgressTargets :many
-- scope: platform 控制面启动时扫描 tunnel 模式的沙箱目标重新下发出站规则。
SELECT c.tenant_id, c.target_id, c.driver
FROM target_sandbox_configs c
WHERE c.egress_mode = 'tunnel'
ORDER BY c.tenant_id, c.target_id;

-- name: SetSandboxInstanceSettings :one
UPDATE platform_settings SET sandbox_instance = $1, updated_at = now() WHERE id = 'default' RETURNING *;
