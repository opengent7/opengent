-- name: CreateNotification :exec
-- 不用 RETURNING：通知常由他人的操作创建，而 RETURNING 要求新行同时满足只放行接收人本人的读取策略。
INSERT INTO notifications (id, user_id, tenant_id, type, title, body, data, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: ListNotificationsPage :many
SELECT * FROM notifications
WHERE user_id = sqlc.arg('user_id')
  AND (NOT sqlc.arg('unread_only')::boolean OR read_at IS NULL)
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: CountUnreadNotifications :one
SELECT count(*) FROM notifications WHERE user_id = $1 AND read_at IS NULL;

-- name: MarkNotificationRead :execrows
UPDATE notifications SET read_at = coalesce(read_at, sqlc.arg('now')::timestamptz), updated_at = now()
WHERE user_id = sqlc.arg('user_id') AND id = sqlc.arg('id');

-- name: MarkAllNotificationsRead :execrows
UPDATE notifications SET read_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE user_id = sqlc.arg('user_id') AND read_at IS NULL;
