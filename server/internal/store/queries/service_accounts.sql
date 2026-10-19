-- name: CreateServiceAccountUser :exec
-- 服务账号对应的用户记录：没有密码，不能登录；邮箱使用保留域名 .invalid，不会与真实邮箱冲突。
INSERT INTO users (id, email, name, kind) VALUES (sqlc.arg('id'), sqlc.arg('email'), sqlc.arg('name'), 'service_account');

-- name: SetServiceAccountUser :exec
UPDATE users SET name = sqlc.arg('name'), status = sqlc.arg('status'), updated_at = now()
WHERE id = sqlc.arg('id') AND kind = 'service_account';

-- name: CreateServiceAccount :one
INSERT INTO service_accounts (id, tenant_id, name, description, role, scopes, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: CountServiceAccounts :one
SELECT count(*) FROM service_accounts WHERE tenant_id = $1;

-- name: GetServiceAccount :one
SELECT * FROM service_accounts WHERE tenant_id = $1 AND id = $2;

-- name: LockServiceAccount :one
-- 修改权限和创建 Key 使用同一行锁，等待锁之后才读取当前 scopes。
SELECT * FROM service_accounts WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: UpdateServiceAccount :one
UPDATE service_accounts
SET name = sqlc.arg('name'), description = sqlc.arg('description'), role = sqlc.arg('role'), scopes = sqlc.arg('scopes'),
    status = sqlc.arg('status'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ListServiceAccounts :many
SELECT sa.*,
       coalesce((SELECT array_agg(pm.project_id ORDER BY pm.project_id) FROM project_members pm
                 WHERE pm.tenant_id = sa.tenant_id AND pm.user_id = sa.id), '{}')::text[] AS project_ids,
       (SELECT count(*) FROM api_tokens t WHERE t.user_id = sa.id AND t.revoked_at IS NULL AND t.expires_at > sqlc.arg('now')) AS key_count,
       (SELECT max(t.last_used_at) FROM api_tokens t WHERE t.user_id = sa.id)::timestamptz AS last_used_at
FROM service_accounts sa
WHERE sa.tenant_id = sqlc.arg('tenant_id') AND (sqlc.narg('id')::text IS NULL OR sa.id = sqlc.narg('id'))
ORDER BY sa.created_at, sa.id;

-- name: ListUserProjectIDs :many
SELECT project_id FROM project_members WHERE tenant_id = $1 AND user_id = $2;

-- name: RemoveUserProjectMemberships :exec
DELETE FROM project_members WHERE tenant_id = $1 AND user_id = $2;

-- name: SetApiTokenScopes :exec
-- 服务账号的 scope 修改后同步到它的 Key。
UPDATE api_tokens SET scopes = sqlc.arg('scopes'), updated_at = now() WHERE user_id = sqlc.arg('user_id');

-- name: ExpireApiTokenAt :execrows
-- 轮换：旧 Key 在给定时间失效（已更早过期的保持不变）。
UPDATE api_tokens SET expires_at = least(expires_at, sqlc.arg('at')), updated_at = now()
WHERE user_id = sqlc.arg('user_id') AND id = sqlc.arg('id') AND revoked_at IS NULL AND expires_at > sqlc.arg('now');
