-- 三作用域密钥（M1b G4，需求文档 §6.5）。value_enc 只在下发实例配置时读取。

-- name: CreateSecret :one
INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name, description,
                     value_enc, last4, allowed_project_ids, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING *;

-- name: GetSecret :one
SELECT * FROM secrets WHERE tenant_id = $1 AND id = $2;

-- name: GetSecretForUpdate :one
SELECT * FROM secrets WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListTenantSecrets :many
-- 租户内全部租户级与项目级密钥，以及调用者本人的成员级密钥（租户管理员视图；可见性过滤在 service 层）。
SELECT * FROM secrets
-- 模型网关用途的密钥（purpose <> 'general'）只经模型网关接口维护，不出现在这里。
WHERE tenant_id = sqlc.arg('tenant_id') AND purpose = 'general' AND (scope <> 'user' OR owner_id = sqlc.arg('user_id'))
ORDER BY scope, project_id, name, id;

-- name: UpdateSecret :one
UPDATE secrets
SET name = coalesce(sqlc.narg('name'), name),
    env_name = coalesce(sqlc.narg('env_name'), env_name),
    file_name = coalesce(sqlc.narg('file_name'), file_name),
    description = coalesce(sqlc.narg('description'), description),
    value_enc = coalesce(sqlc.narg('value_enc'), value_enc),
    value_version = CASE WHEN sqlc.narg('value_enc') IS NOT NULL THEN value_version + 1 ELSE value_version END,
    last4 = coalesce(sqlc.narg('last4'), last4),
    allowed_project_ids = coalesce(sqlc.narg('allowed_project_ids')::text[], allowed_project_ids),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteSecret :execrows
DELETE FROM secrets WHERE tenant_id = $1 AND id = $2;

-- name: ListInstanceSecretBindings :many
SELECT s.* FROM instance_secret_bindings b JOIN secrets s ON s.tenant_id = b.tenant_id AND s.id = b.secret_id
WHERE b.tenant_id = $1 AND b.instance_id = $2
ORDER BY s.name, s.id;

-- name: DeleteInstanceSecretBindings :exec
DELETE FROM instance_secret_bindings WHERE tenant_id = $1 AND instance_id = $2;

-- name: AddInstanceSecretBinding :exec
INSERT INTO instance_secret_bindings (tenant_id, instance_id, secret_id) VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING;

-- name: SecretHasBindings :one
SELECT EXISTS (
    SELECT 1 FROM instance_secret_bindings WHERE tenant_id = $1 AND secret_id = $2
);

-- name: SecretUsedByAgentPlugin :one
SELECT EXISTS (
    SELECT 1 FROM agent_plugins
    WHERE tenant_id = sqlc.arg('tenant_id') AND sqlc.arg('secret_id')::text = ANY (secret_ids)
);

-- name: DeleteInstanceUserSecretBindings :exec
-- 转移实例所有权时解除原所有者个人密钥的绑定。
DELETE FROM instance_secret_bindings b
USING secrets s
WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.instance_id = sqlc.arg('instance_id')
  AND s.tenant_id = b.tenant_id AND s.id = b.secret_id AND s.scope = 'user' AND s.owner_id = sqlc.arg('owner_id');
