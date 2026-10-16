-- Platform maintenance runs only through WithPlatformScope.
-- name: PruneExpiredHTTPIdempotency :execrows
DELETE FROM http_idempotency_records WHERE expires_at <= $1;

-- name: PruneExpiredOIDCStates :exec
DELETE FROM oidc_login_states WHERE expires_at <= $1;
