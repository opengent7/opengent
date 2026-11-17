-- name: CreateBreakGlassGrant :one
INSERT INTO break_glass_grants (
    id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, duration_minutes, include_filesystem,
    approval_mode, status, approval_deadline, activated_at, expires_at, kind
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('instance_id'), sqlc.arg('owner_id'),
    sqlc.arg('requester_id'), sqlc.arg('reason'), sqlc.arg('duration_minutes'), sqlc.arg('include_filesystem'),
    sqlc.arg('approval_mode'), sqlc.arg('status'), sqlc.narg('approval_deadline'), sqlc.narg('activated_at'), sqlc.narg('expires_at'),
    sqlc.arg('kind')
)
RETURNING *;

-- name: GetBreakGlassGrant :one
SELECT * FROM break_glass_grants WHERE tenant_id = $1 AND id = $2;

-- name: GetBreakGlassGrantForUpdate :one
SELECT * FROM break_glass_grants WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListBreakGlassGrants :many
-- 可见范围：all 为真时全部（租户管理员）；否则为申请人或所有者是本人、或实例在所管理的项目中的授权。
SELECT g.* FROM break_glass_grants g
WHERE g.tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.arg('all')::boolean
       OR g.requester_id = sqlc.arg('user_id') OR g.owner_id = sqlc.arg('user_id')
       OR g.project_id = ANY(sqlc.arg('managed_project_ids')::text[]))
  AND (sqlc.narg('instance_id')::text IS NULL OR g.instance_id = sqlc.narg('instance_id'))
  AND (sqlc.narg('status')::text IS NULL OR g.status = sqlc.narg('status'))
  AND (sqlc.narg('kind')::text IS NULL OR g.kind = sqlc.narg('kind'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (g.created_at, g.id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY g.created_at DESC, g.id DESC
LIMIT sqlc.arg('page_limit');

-- name: DecideBreakGlassGrant :one
UPDATE break_glass_grants
SET status = sqlc.arg('status'), decided_at = sqlc.arg('now'), decided_by = sqlc.narg('decided_by'),
    approval_deadline = NULL, activated_at = sqlc.narg('activated_at'), expires_at = sqlc.narg('expires_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'pending'
RETURNING *;

-- name: RevokeBreakGlassGrant :one
UPDATE break_glass_grants
SET status = 'revoked', revoked_at = sqlc.arg('now'), revoked_by = sqlc.arg('revoked_by'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('pending', 'active')
RETURNING *;

-- name: GetActiveBreakGlassGrant :one
-- Gateway 授权：申请人持有该实例生效中且未到期的授权；只读分享另要求被分享人仍是该项目的成员。
SELECT g.* FROM break_glass_grants g
WHERE g.tenant_id = sqlc.arg('tenant_id') AND g.instance_id = sqlc.arg('instance_id') AND g.requester_id = sqlc.arg('requester_id')
  AND g.status = 'active' AND g.expires_at > sqlc.arg('now')
  AND (g.kind = 'break_glass' OR EXISTS (
      SELECT 1 FROM project_members pm
      WHERE pm.tenant_id = g.tenant_id AND pm.project_id = g.project_id AND pm.user_id = g.requester_id))
LIMIT 1;

-- name: ExpireBreakGlassGrants :many
-- scope: platform 定期把过期的受控访问授权标为过期。
-- 回收（平台作用域）：生效中已到期的改为 expired；等待审批已超时的改为 denied（自动拒绝）。
UPDATE break_glass_grants
SET status = CASE WHEN status = 'active' THEN 'expired' ELSE 'denied' END,
    decided_at = CASE WHEN status = 'pending' THEN sqlc.arg('now') ELSE decided_at END,
    approval_deadline = NULL, updated_at = now()
WHERE (status = 'active' AND expires_at <= sqlc.arg('now')) OR (status = 'pending' AND approval_deadline <= sqlc.arg('now'))
RETURNING *;

-- name: ListBreakGlassSessionsToRevoke :many
-- scope: platform 定期找出需要吊销会话的受控访问授权。
-- 已结束（到期、吊销）但还没有请求实例吊销会话的授权（平台作用域）。
SELECT g.* FROM break_glass_grants g
WHERE g.status IN ('expired', 'revoked') AND g.activated_at IS NOT NULL AND NOT g.sessions_revoked
ORDER BY g.updated_at
LIMIT 100;

-- name: MarkBreakGlassSessionsRevoked :exec
UPDATE break_glass_grants SET sessions_revoked = true WHERE tenant_id = $1 AND id = $2;

-- name: ListActiveTenantMemberContacts :many
-- 租户全体有效成员（不含服务账号），用于全员通知。
SELECT u.id, u.email, u.locale FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND m.status = 'active' AND u.status = 'active' AND u.kind = 'human';
