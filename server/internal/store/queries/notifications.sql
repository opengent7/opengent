-- name: CreateNotification :exec
-- 不用 RETURNING：通知常由他人的操作创建，而 RETURNING 要求新行同时满足只放行接收人本人的读取策略。
INSERT INTO notifications (id, user_id, tenant_id, type, title, body, data, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: CreateNotificationsBatch :exec
-- 不用 RETURNING：通知常由他人的操作创建，而 RETURNING 要求新行同时满足只放行接收人本人的读取策略。
INSERT INTO notifications (id, user_id, tenant_id, type, title, body, data, created_at)
SELECT unnest(sqlc.arg('ids')::text[]),
       unnest(sqlc.arg('user_ids')::text[]),
       sqlc.narg('tenant_id')::text,
       sqlc.arg('type')::text,
       unnest(sqlc.arg('titles')::text[]),
       unnest(sqlc.arg('bodies')::text[]),
       unnest(sqlc.arg('data')::jsonb[]),
       sqlc.arg('created_at')::timestamptz;

-- name: ListNotificationsPage :many
-- scope: user 站内通知按用户汇总，跨所属租户。
SELECT * FROM notifications
WHERE user_id = sqlc.arg('user_id')
  AND (NOT sqlc.arg('unread_only')::boolean OR read_at IS NULL)
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: CountUnreadNotifications :one
-- scope: user 站内通知按用户汇总，跨所属租户。
SELECT count(*) FROM notifications WHERE user_id = $1 AND read_at IS NULL;

-- name: MarkNotificationRead :execrows
-- scope: user 站内通知按用户汇总，跨所属租户。
UPDATE notifications SET read_at = coalesce(read_at, sqlc.arg('now')::timestamptz), updated_at = now()
WHERE user_id = sqlc.arg('user_id') AND id = sqlc.arg('id');

-- name: MarkAllNotificationsRead :execrows
-- scope: user 站内通知按用户汇总，跨所属租户。
UPDATE notifications SET read_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE user_id = sqlc.arg('user_id') AND read_at IS NULL;
