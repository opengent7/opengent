-- 三级配额的管理（M1b 任务 G3）。

-- name: SetMemberQuotaDefaults :exec
UPDATE tenants SET member_quota_defaults = $2, updated_at = now() WHERE id = $1;

-- name: SetProjectQuota :execrows
UPDATE projects SET quota_overrides = sqlc.arg('quota_overrides'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetMembershipQuota :one
SELECT quota_overrides FROM memberships WHERE tenant_id = $1 AND user_id = $2;

-- name: SetMembershipQuota :execrows
UPDATE memberships SET quota_overrides = sqlc.arg('quota_overrides'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND user_id = sqlc.arg('user_id');
