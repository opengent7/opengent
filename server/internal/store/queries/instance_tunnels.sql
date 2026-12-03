-- 实例主动隧道（需求文档 §8.8.3；M2 U3）。兑换与连接校验在注册服务与 Tunnel Hub 中进行，没有租户上下文，使用平台作用域；
-- 签发在生命周期控制器中进行（租户作用域）。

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
-- 隧道校验用：实例状态、所在目标与当前证书序列号。
SELECT id, tenant_id, target_id, state, tunnel_cert_serial FROM agent_instances WHERE id = $1;

-- name: SetInstanceTunnelCertSerial :exec
UPDATE agent_instances SET tunnel_cert_serial = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: RenewInstanceTunnelCertSerial :execrows
-- scope: identity 实例以当前证书续期，按证书中的实例 ID 与序列号定位。
-- 证书续期：只有当前证书可以换新，且实例未处于删除流程。
UPDATE agent_instances SET tunnel_cert_serial = sqlc.arg('new_serial'), updated_at = now()
WHERE id = sqlc.arg('id') AND tunnel_cert_serial = sqlc.arg('old_serial') AND tunnel_cert_serial <> ''
  AND state <> ALL (sqlc.arg('closed_states')::text[]);

-- name: GetInstanceCredentialIdentity :one
-- scope: identity 凭据代换与模型网关按实例证书中的实例 ID 校验访问条件。
-- 凭据代换端点（D-057）与模型网关（M6 L）：实例所在租户与项目、所有者与执行目标（模型请求账本的归属）、状态与当前证书序列号，
-- 以及与 Gateway 实例访问（GetInstanceRoute）相同的访问条件：租户与项目状态、所有者的账号与租户成员状态、是否仍是项目成员。
-- 每次模型请求都查询，成员停用、移出项目与项目归档立即生效（不等实例停止完成）。
SELECT i.id, i.tenant_id, i.project_id, i.owner_id, i.target_id, i.state, i.tunnel_cert_serial,
       t.status AS tenant_status,
       p.status AS project_status,
       coalesce(u.status, '')::text AS user_status,
       coalesce(m.status, '')::text AS membership_status,
       (pm.user_id IS NOT NULL)::boolean AS owner_in_project
FROM agent_instances i
JOIN tenants t ON t.id = i.tenant_id
JOIN projects p ON p.tenant_id = i.tenant_id AND p.id = i.project_id
LEFT JOIN users u ON u.id = i.owner_id
LEFT JOIN memberships m ON m.tenant_id = i.tenant_id AND m.user_id = i.owner_id
LEFT JOIN project_members pm ON pm.tenant_id = i.tenant_id AND pm.project_id = i.project_id AND pm.user_id = i.owner_id
WHERE i.id = $1;

-- name: GetSandboxTargetPlatformEntry :one
-- 实例所在沙箱目标当前的平台入口（D-080）；不是沙箱目标时没有行。
SELECT platform_entry FROM target_sandbox_configs WHERE tenant_id = $1 AND target_id = $2;

-- name: ClaimInstancePlatformEntry :one
-- 确定实例沙箱使用的平台入口：已记录时沿用（暂停后恢复、重新拉起同一实例），否则记录给定的入口（目标当前的入口）。
UPDATE agent_instances SET platform_entry = coalesce(platform_entry, sqlc.arg('platform_entry')::text), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING platform_entry::text;

-- name: GetSandboxTargetEgressMode :one
-- 实例所在沙箱目标的出站方式（M7-6）；不是沙箱目标时没有行。
SELECT egress_mode FROM target_sandbox_configs WHERE tenant_id = $1 AND target_id = $2;

-- name: GetInstanceEntryMigration :one
-- 实例所在沙箱目标当前的平台入口与"修改入口后已有实例的处理"，以及实例沙箱记录的入口（确认事项 54）；不是沙箱目标时没有行。
SELECT c.platform_entry AS target_entry, c.platform_entry_migration, coalesce(i.platform_entry, '')::text AS instance_entry
FROM agent_instances i
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
WHERE i.tenant_id = $1 AND i.id = $2;
