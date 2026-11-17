-- Platform maintenance runs only through WithPlatformScope.
-- name: PruneExpiredHTTPIdempotency :execrows
-- scope: platform 定期清理过期的幂等记录。
DELETE FROM http_idempotency_records WHERE expires_at <= $1;

-- name: PruneExpiredOIDCStates :exec
-- scope: platform 定期清理过期的 OIDC 登录状态。
DELETE FROM oidc_login_states WHERE expires_at <= $1;
