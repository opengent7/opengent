-- 沙箱实例的管理开关（D-084，确认事项 106、117、137、145）。

-- name: ClaimInstanceSandboxImage :exec
-- 记录实例当前沙箱运行的镜像与 Runtime 版本（第 145 项）：在沙箱目标上 Ensure 成功后调用；已有记录时不变（沙箱只在创建时
-- 确定镜像，之后的启动只恢复它），重建与回收清除放置时清空。不是沙箱目标时不记录。
UPDATE agent_instances i
SET sandbox_image = i.image, sandbox_runtime_version_id = i.runtime_version_id, updated_at = now()
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('id') AND i.sandbox_image IS NULL
  AND EXISTS (SELECT 1 FROM target_sandbox_configs c WHERE c.tenant_id = i.tenant_id AND c.target_id = i.target_id);

-- name: SetInstanceEgressWarning :exec
-- 保存最近一次出站策略警告（第 117 项，domain.InstanceEgressWarning）。
UPDATE agent_instances SET egress_warning = sqlc.arg('egress_warning'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearInstanceEgressWarning :exec
-- 出站策略重新下发成功后清除警告（没有警告时不改动）。
UPDATE agent_instances SET egress_warning = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND egress_warning IS NOT NULL;

-- name: MarkInstanceSessionWarned :execrows
-- 记录本次会话已提前提醒所有者即将强制重启（第 137 项）：只对仍是同一次运行、本次运行还没有提醒过的实例生效，返回 1 时
-- 由调用方发出提醒（多副本只发一次）。
UPDATE agent_instances SET session_warned_at = sqlc.arg('at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND state = 'running'
  AND state_changed_at = sqlc.arg('state_changed_at')
  AND (session_warned_at IS NULL OR session_warned_at < state_changed_at);

-- name: ListTargetSandboxInstances :many
-- 沙箱目标上可能有沙箱的实例（第 106 项：重新下发出站规则）：不含尚未放置、已回收与正在删除的实例。
SELECT * FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = sqlc.arg('target_id')
  AND state NOT IN ('pending', 'provisioning', 'archived', 'purged', 'deleting')
ORDER BY id;

-- name: ListTunnelEgressTargets :many
-- scope: platform 控制面启动时扫描 tunnel 模式的沙箱目标重新下发出站规则。
-- 出站方式为 tunnel 的沙箱目标（第 106 项：启动时重新下发的自动处理）。跨租户，只在平台作用域中调用。
SELECT c.tenant_id, c.target_id, c.driver
FROM target_sandbox_configs c
WHERE c.egress_mode = 'tunnel'
ORDER BY c.tenant_id, c.target_id;

-- name: SetSandboxInstanceSettings :one
-- 平台的沙箱实例设置（domain.SandboxInstanceSettings），整体替换。
UPDATE platform_settings SET sandbox_instance = $1, updated_at = now() WHERE id = 'default' RETURNING *;
