-- name: CreateInstanceTunnelToken :one
INSERT INTO instance_tunnel_tokens (id, tenant_id, instance_id, token_hash, expires_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: LockInstanceTunnelTokenByHash :one
-- scope: credential 以一次性引导令牌的摘要定位实例。
SELECT * FROM instance_tunnel_tokens WHERE token_hash = $1 FOR UPDATE;

-- name: MarkInstanceTunnelTokenUsed :exec
-- scope: credential 兑换引导令牌后标为已使用。
UPDATE instance_tunnel_tokens SET used_at = $2, updated_at = now() WHERE id = $1;

-- name: GetInstanceTunnelIdentity :one
-- scope: identity 隧道连接按证书中的实例 ID 校验状态与当前证书序列号。
SELECT id, tenant_id, target_id, state, tunnel_cert_serial FROM agent_instances WHERE id = $1;

-- name: SetInstanceTunnelCertSerial :exec
UPDATE agent_instances SET tunnel_cert_serial = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: RenewInstanceTunnelCertSerial :execrows
-- scope: identity 实例以当前证书续期，按证书中的实例 ID 与序列号定位。
UPDATE agent_instances SET tunnel_cert_serial = sqlc.arg('new_serial'), updated_at = now()
WHERE id = sqlc.arg('id') AND tunnel_cert_serial = sqlc.arg('old_serial') AND tunnel_cert_serial <> ''
  AND state <> ALL (sqlc.arg('closed_states')::text[]);

-- name: GetInstanceCredentialIdentity :one
-- scope: identity 凭据代换与模型网关按实例证书中的实例 ID 校验访问条件。
-- 每次请求实时校验租户、项目与成员状态，成员停用或项目归档立即生效（不等实例停止）。
SELECT i.id, i.tenant_id, i.project_id, i.owner_id, i.target_id, i.state, i.tunnel_cert_serial,
       t.status AS tenant_status,
       p.status AS project_status,
       coalesce(u.status, '')::text AS user_status,
       coalesce(m.status, '')::text AS membership_status,
       (pm.user_id IS NOT NULL)::boolean AS owner_in_project,
       coalesce(et.tenant_id = app_pool_tenant(), false)::boolean AS on_pool
FROM agent_instances i
JOIN tenants t ON t.id = i.tenant_id
JOIN projects p ON p.tenant_id = i.tenant_id AND p.id = i.project_id
LEFT JOIN execution_targets et ON et.id = i.target_id
LEFT JOIN users u ON u.id = i.owner_id
LEFT JOIN memberships m ON m.tenant_id = i.tenant_id AND m.user_id = i.owner_id
LEFT JOIN project_members pm ON pm.tenant_id = i.tenant_id AND pm.project_id = i.project_id AND pm.user_id = i.owner_id
WHERE i.id = $1;

-- name: GetSandboxTargetPlatformEntry :one
SELECT platform_entry FROM target_sandbox_configs WHERE tenant_id = $1 AND target_id = $2;

-- name: ClaimInstancePlatformEntry :one
UPDATE agent_instances SET platform_entry = coalesce(platform_entry, sqlc.arg('platform_entry')::text), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING platform_entry::text;

-- name: GetSandboxTargetEgressMode :one
SELECT egress_mode FROM target_sandbox_configs WHERE tenant_id = $1 AND target_id = $2;

-- name: GetInstanceEntryMigration :one
SELECT c.platform_entry AS target_entry, c.platform_entry_migration, coalesce(i.platform_entry, '')::text AS instance_entry
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.tenant_id = $1 AND i.id = $2;
