-- name: CreateInvitation :one
INSERT INTO tenant_invitations (id, tenant_id, email, role, project_ids, token_hash, invited_by, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: RevokePendingInvitationsForEmail :exec
UPDATE tenant_invitations SET revoked_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND lower(email) = lower(sqlc.arg('email'))
  AND accepted_at IS NULL AND revoked_at IS NULL;

-- name: ListPendingInvitations :many
SELECT * FROM tenant_invitations
WHERE tenant_id = sqlc.arg('tenant_id') AND accepted_at IS NULL AND revoked_at IS NULL
  AND expires_at > sqlc.arg('now')::timestamptz
ORDER BY created_at, id;

-- name: RevokeInvitation :execrows
UPDATE tenant_invitations SET revoked_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND accepted_at IS NULL AND revoked_at IS NULL;

-- name: GetInvitationByTokenHash :one
-- scope: credential 接受邀请时按邀请令牌摘要定位所属租户。
-- 平台作用域内调用（接受邀请时还不知道租户）；FOR UPDATE 防止同一令牌被并发使用两次。
SELECT i.*, t.name AS tenant_name, t.slug AS tenant_slug, t.status AS tenant_status
FROM tenant_invitations i JOIN tenants t ON t.id = i.tenant_id
WHERE i.token_hash = $1
FOR UPDATE OF i;

-- name: MarkInvitationAccepted :exec
UPDATE tenant_invitations SET accepted_at = sqlc.arg('accepted_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');
