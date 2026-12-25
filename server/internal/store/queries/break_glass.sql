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
SELECT g.* FROM break_glass_grants g
WHERE g.tenant_id = sqlc.arg('tenant_id') AND g.instance_id = sqlc.arg('instance_id') AND g.requester_id = sqlc.arg('requester_id')
  AND g.status = 'active' AND g.expires_at > sqlc.arg('now')
  AND (g.kind = 'break_glass' OR EXISTS (
      SELECT 1 FROM project_members pm
      WHERE pm.tenant_id = g.tenant_id AND pm.project_id = g.project_id AND pm.user_id = g.requester_id))
LIMIT 1;

-- name: ExpireBreakGlassGrants :many
-- scope: platform 定期把过期的受控访问授权标为过期。
UPDATE break_glass_grants
SET status = CASE WHEN status = 'active' THEN 'expired' ELSE 'denied' END,
    decided_at = CASE WHEN status = 'pending' THEN sqlc.arg('now') ELSE decided_at END,
    approval_deadline = NULL, updated_at = now()
WHERE (status = 'active' AND expires_at <= sqlc.arg('now')) OR (status = 'pending' AND approval_deadline <= sqlc.arg('now'))
RETURNING *;

-- name: ListBreakGlassSessionsToRevoke :many
-- scope: platform 定期找出需要吊销会话或旧版 Runtime 二次复扫的受控访问授权（按退避公平排队防坏实例饿死批次）。
SELECT g.* FROM break_glass_grants g
WHERE (
    (g.status IN ('expired', 'revoked') AND g.activated_at IS NOT NULL AND NOT g.sessions_revoked)
    OR (g.sessions_revoked AND g.legacy_resweep_after IS NOT NULL AND g.legacy_resweep_after <= now())
)
  AND (g.revoke_next_attempt_at IS NULL OR g.revoke_next_attempt_at <= now())
ORDER BY coalesce(g.revoke_next_attempt_at, g.updated_at) ASC, g.updated_at ASC
LIMIT 100;

-- name: MarkBreakGlassSessionsRevokedWithLegacyResweep :exec
UPDATE break_glass_grants
SET sessions_revoked = true,
    legacy_resweep_after = sqlc.narg('legacy_resweep_after'),
    revoke_next_attempt_at = NULL,
    revoke_attempts = 0,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND status IN ('expired', 'revoked') AND activated_at IS NOT NULL
  AND sessions_revoked = sqlc.arg('expected_revoked')::boolean
  AND (NOT sessions_revoked OR legacy_resweep_after <= now());

-- name: AdvanceBreakGlassRevokeBackoff :exec
UPDATE break_glass_grants
SET revoke_attempts = sqlc.arg('attempts'),
    revoke_next_attempt_at = sqlc.arg('next_attempt_at'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND status IN ('expired', 'revoked') AND activated_at IS NOT NULL
  AND sessions_revoked = sqlc.arg('expected_revoked')::boolean
  AND (NOT sessions_revoked OR legacy_resweep_after <= now())
  AND revoke_attempts = sqlc.arg('attempts')::int - 1;

-- name: ListActiveTenantMemberContacts :many
SELECT u.id, u.email, u.locale FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND m.status = 'active' AND u.status = 'active' AND u.kind = 'human';

-- name: ListActiveBreakGlassGrants :many
-- scope: platform 跨租户按稳定游标发现待复验授权。写入前在租户作用域锁行复核。
SELECT tenant_id, id FROM break_glass_grants
WHERE status = 'active' AND id > sqlc.arg('after_id')
ORDER BY id LIMIT sqlc.arg('max_rows');

-- name: ListDisqualifiedActiveBreakGlassGrants :many
-- scope: platform 跨租户只读预筛不再满足授权条件的活跃授权（严格保守：任何缺失/空值均返回，写入前仍在租户作用域锁行复核）。
SELECT g.tenant_id, g.id
FROM break_glass_grants g
LEFT JOIN agent_instances i ON i.tenant_id = g.tenant_id AND i.id = g.instance_id
LEFT JOIN users req_u ON req_u.id = g.requester_id
LEFT JOIN memberships req_m ON req_m.tenant_id = g.tenant_id AND req_m.user_id = g.requester_id
LEFT JOIN project_members req_pm ON req_pm.tenant_id = g.tenant_id AND req_pm.project_id = g.project_id AND req_pm.user_id = g.requester_id
LEFT JOIN users own_u ON own_u.id = g.owner_id
LEFT JOIN memberships own_m ON own_m.tenant_id = g.tenant_id AND own_m.user_id = g.owner_id
LEFT JOIN project_members own_pm ON own_pm.tenant_id = g.tenant_id AND own_pm.project_id = g.project_id AND own_pm.user_id = g.owner_id
WHERE g.status = 'active'
  AND g.expires_at > sqlc.arg('now')
  AND g.id > sqlc.arg('after_id')
  AND (
      g.id ~ '^bkg_[0-7][0-9a-hjkmnp-tv-z]{25}$'
      AND g.kind IN ('break_glass', 'share')
      AND i.owner_id = g.owner_id
      AND i.project_id = g.project_id
      AND i.state <> 'purged'
      AND req_u.status = 'active'
      AND req_u.kind = 'human'
      AND (
          (
              g.kind = 'break_glass'
              AND (
                  (req_m.user_id IS NULL AND req_u.is_super_admin)
                  OR (
                      req_m.status = 'active'
                      AND (req_m.role = 'tenant_admin' OR req_u.is_super_admin OR req_pm.role = 'project_admin')
                  )
              )
          )
          OR (
              g.kind = 'share'
              AND req_m.status = 'active'
              AND req_pm.user_id IS NOT NULL
              AND own_u.status = 'active'
              AND own_u.kind = 'human'
              AND own_m.status = 'active'
              AND own_pm.user_id IS NOT NULL
          )
      )
  ) IS NOT TRUE
ORDER BY g.id
LIMIT sqlc.arg('max_rows');

-- name: ListInstancesAnyStateByTenantAndIDs :many
-- scope: platform 批量加载指定 (tenant_id, instance_id) 对的实例（含已清除状态）。
WITH req AS (
    SELECT DISTINCT
        unnest(sqlc.arg('tenant_ids')::text[]) AS tenant_id,
        unnest(sqlc.arg('instance_ids')::text[]) AS instance_id
)
SELECT i.*
FROM agent_instances i
JOIN req p ON p.tenant_id = i.tenant_id AND p.instance_id = i.id;
