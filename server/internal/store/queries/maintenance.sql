-- name: PruneExpiredHTTPIdempotency :execrows
-- scope: platform 定期清理过期的幂等记录（分批删除）。
DELETE FROM http_idempotency_records
WHERE ctid IN (SELECT sub.ctid FROM http_idempotency_records sub WHERE sub.expires_at <= $1 LIMIT 5000);

-- name: PruneExpiredOIDCStates :exec
-- scope: platform 定期清理过期的 OIDC 登录状态。
DELETE FROM oidc_login_states WHERE expires_at <= $1;
