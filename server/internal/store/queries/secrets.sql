-- name: CreateSecret :one
INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name, description,
                     value_enc, last4, allowed_project_ids, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING *;

-- name: GetSecret :one
SELECT * FROM secrets WHERE tenant_id = $1 AND id = $2;

-- name: ListSecretsByIDs :many
SELECT * FROM secrets WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: GetSecretForUpdate :one
SELECT * FROM secrets WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: GetSecretsForUpdateByIDs :many
-- 按 id 升序加行锁，防止并发绑定不同顺序的密钥集产生死锁。
SELECT * FROM secrets
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[])
ORDER BY id
FOR UPDATE;

-- name: ListTenantSecrets :many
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
    last4 = coalesce(sqlc.narg('last4'), last4),
    allowed_project_ids = coalesce(sqlc.narg('allowed_project_ids')::text[], allowed_project_ids),
    bound_destination = coalesce(sqlc.narg('bound_destination'), bound_destination),
    aad_version = coalesce(sqlc.narg('aad_version'), aad_version),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: UpdateSecretCAS :execrows
UPDATE secrets
SET value_enc = sqlc.arg('value_enc'),
    last4 = coalesce(sqlc.narg('last4'), last4),
    aad_version = sqlc.arg('aad_version'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND bound_destination = sqlc.arg('expected_bound_destination')
  AND updated_at = sqlc.arg('expected_updated_at');

-- name: SetSecretDestinationBinding :exec
UPDATE secrets
SET bound_destination = sqlc.arg('bound_destination'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND bound_destination = '';

-- name: DeleteSecret :execrows
DELETE FROM secrets WHERE tenant_id = $1 AND id = $2;

-- name: ListInstanceSecretBindings :many
SELECT s.* FROM instance_secret_bindings b JOIN secrets s ON s.tenant_id = b.tenant_id AND s.id = b.secret_id
WHERE b.tenant_id = $1 AND b.instance_id = $2
ORDER BY s.name, s.id;

-- name: ListInstanceSecretBindingViews :many
SELECT s.id, s.scope, s.project_id, s.owner_id, s.name, s.type, s.env_name, s.file_name,
       s.description, s.last4, s.allowed_project_ids, s.created_by, s.created_at, s.updated_at, s.purpose
FROM instance_secret_bindings b
JOIN secrets s ON s.tenant_id = b.tenant_id AND s.id = b.secret_id
WHERE b.tenant_id = $1 AND b.instance_id = $2
ORDER BY s.name, s.id;

-- name: DeleteInstanceSecretBindings :exec
DELETE FROM instance_secret_bindings WHERE tenant_id = $1 AND instance_id = $2;

-- name: AddInstanceSecretBinding :exec
INSERT INTO instance_secret_bindings (tenant_id, instance_id, secret_id) VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING;

-- name: AddInstanceSecretBindings :exec
INSERT INTO instance_secret_bindings (tenant_id, instance_id, secret_id)
SELECT sqlc.arg('tenant_id'), sqlc.arg('instance_id'), unnest(sqlc.arg('secret_ids')::text[])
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
DELETE FROM instance_secret_bindings b
USING secrets s
WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.instance_id = sqlc.arg('instance_id')
  AND s.tenant_id = b.tenant_id AND s.id = b.secret_id AND s.scope = 'user' AND s.owner_id = sqlc.arg('owner_id');
