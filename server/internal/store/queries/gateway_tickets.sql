-- Gateway 一次性票据（M1a 任务 C3）。

-- name: CreateGatewayTicket :exec
INSERT INTO gateway_tickets (id, tenant_id, instance_id, user_id, session_id, token_hash, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: DeleteExpiredGatewayTickets :exec
-- 签发新票据时顺带清理本租户一小时前过期的票据。
DELETE FROM gateway_tickets WHERE tenant_id = $1 AND expires_at < sqlc.arg('before')::timestamptz;

-- name: ConsumeGatewayTicket :one
-- Gateway 兑换票据（平台作用域，按全局唯一的哈希查询）：原子地标记为已使用，只有未使用且未过期的票据成功。
UPDATE gateway_tickets
SET used_at = sqlc.arg('now')::timestamptz
WHERE token_hash = sqlc.arg('token_hash') AND used_at IS NULL AND expires_at > sqlc.arg('now')::timestamptz
RETURNING instance_id, user_id, session_id;
