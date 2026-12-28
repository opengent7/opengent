-- name: CreateInstanceTunnelToken :one
INSERT INTO instance_tunnel_tokens (id, tenant_id, instance_id, token_hash, expires_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: LookupInstanceTunnelTokenMetaByHash :one
-- scope: credential 无锁预读引导令牌归属实例与角色，供事务按 ② instance -> ③a/⑤ -> ⑦ token 正向加锁。
SELECT id, tenant_id, instance_id, token_role, intent_id, placement_id
FROM instance_tunnel_tokens WHERE token_hash = $1;

-- name: LockInstanceTunnelTokenByHash :one
-- scope: credential 以一次性引导令牌的摘要定位实例。
SELECT * FROM instance_tunnel_tokens WHERE token_hash = $1 FOR UPDATE;

-- name: MarkInstanceTunnelTokenUsed :exec
-- scope: credential 兑换引导令牌后标为已使用。
UPDATE instance_tunnel_tokens SET used_at = $2, updated_at = now() WHERE id = $1;

-- name: GetInstanceTunnelIdentity :one
-- scope: identity 隧道连接按证书中的实例 ID 校验状态与当前证书序列号。
SELECT id, tenant_id, target_id, node_id, state, data_generation, tunnel_cert_serial, tunnel_cert_v1_serial, active_migration_id
FROM agent_instances WHERE id = $1;

-- name: LockInstanceTunnelIdentity :one
-- scope: identity 注册、续期及恢复均按已验证的实例 ID 锁定同一行，再检查当前证书与实例状态。
SELECT id, tenant_id, target_id, node_id, state, data_generation, data_owner_op_id, data_dispatched, data_verified,
       tunnel_cert_serial, tunnel_cert_v1_serial, active_migration_id, winning_create_attempt_seq, creation_closed, updated_at
FROM agent_instances WHERE id = $1 FOR UPDATE;

-- name: SetInstanceTunnelCertSerial :exec
UPDATE agent_instances SET tunnel_cert_serial = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: SetInstanceTunnelCertSerialV1 :exec
UPDATE agent_instances
SET tunnel_cert_serial = $3, tunnel_cert_v1_serial = $3, updated_at = now()
WHERE tenant_id = $1 AND id = $2;

-- name: RenewInstanceTunnelCertSerial :execrows
-- scope: identity 实例以当前证书续期，按证书中的实例 ID 与序列号定位。
UPDATE agent_instances SET tunnel_cert_serial = sqlc.arg('new_serial'), updated_at = now()
WHERE id = sqlc.arg('id') AND tunnel_cert_serial = sqlc.arg('old_serial') AND tunnel_cert_serial <> ''
  AND state <> ALL (sqlc.arg('closed_states')::text[]);

-- name: RenewInstanceTunnelCertSerialV1 :execrows
-- scope: identity N 版续期同步更新 tunnel_cert_serial 与 tunnel_cert_v1_serial。
UPDATE agent_instances
SET tunnel_cert_serial = sqlc.arg('new_serial'),
    tunnel_cert_v1_serial = sqlc.arg('new_serial'),
    updated_at = now()
WHERE id = sqlc.arg('id') AND tunnel_cert_serial = sqlc.arg('old_serial') AND tunnel_cert_serial <> ''
  AND state <> ALL (sqlc.arg('closed_states')::text[]);

-- name: SaveInstanceTunnelRenewal :exec
INSERT INTO instance_tunnel_renewals (tenant_id, instance_id, previous_serial, issued_serial, certificate_der, recover_until)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('instance_id'), sqlc.arg('previous_serial'), sqlc.arg('issued_serial'),
        sqlc.arg('certificate_der'), LEAST(sqlc.arg('recover_until')::timestamptz, clock_timestamp() + interval '90 seconds'))
ON CONFLICT (tenant_id, instance_id) DO UPDATE
SET previous_serial = EXCLUDED.previous_serial, issued_serial = EXCLUDED.issued_serial,
    certificate_der = EXCLUDED.certificate_der, recover_until = EXCLUDED.recover_until;

-- name: GetInstanceTunnelRenewal :one
SELECT certificate_der, recover_until, issued_at FROM instance_tunnel_renewals
WHERE tenant_id = $1 AND instance_id = $2 AND previous_serial = $3 AND issued_serial = $4
  AND recover_until > clock_timestamp();

-- name: ClearInstanceTunnelRenewal :exec
DELETE FROM instance_tunnel_renewals WHERE tenant_id = $1 AND instance_id = $2;

-- name: GetInstanceCredentialIdentity :one
-- scope: identity 凭据代换与模型网关按实例证书中的实例 ID 校验访问条件。
-- 每次请求实时校验租户、项目与成员状态，成员停用或项目归档立即生效（不等实例停止）。
SELECT i.id, i.tenant_id, i.project_id, i.owner_id, i.target_id, i.node_id, i.state, i.data_generation,
       i.tunnel_cert_serial, i.tunnel_cert_v1_serial, i.capability_revocation_pending,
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

-- name: ListInstanceCredentialIdentitiesByIDs :many
-- scope: identity 凭据代换与模型网关按实例证书中的实例 ID 批量校验访问条件。
-- 每次轮询实时校验租户、项目与成员状态，成员停用或项目归档立即生效（不等实例停止）。
SELECT i.id, i.tenant_id, i.project_id, i.owner_id, i.target_id, i.node_id, i.state, i.data_generation,
       i.tunnel_cert_serial, i.tunnel_cert_v1_serial, i.capability_revocation_pending,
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
WHERE i.id = ANY($1::text[]);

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

-- name: ListInstanceTunnelIdentitiesByIDs :many
-- scope: identity 批量校验已连接实例隧道的当前状态、证书序列号与拓扑绑定。
SELECT i.id, i.target_id, i.node_id, i.state, i.data_generation,
       i.tunnel_cert_serial, i.tunnel_cert_v1_serial,
       p.id AS active_placement_id,
       p.target_id AS active_placement_target_id,
       p.data_generation AS active_placement_data_generation
FROM agent_instances i
LEFT JOIN sandbox_instance_placements p
  ON p.tenant_id = i.tenant_id AND p.instance_id = i.id AND p.role = 'active' AND p.finished_at IS NULL
WHERE i.id = ANY(sqlc.arg('ids')::text[]);
