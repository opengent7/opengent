-- name: DeleteExpiredHTTPIdempotency :exec
DELETE FROM http_idempotency_records
WHERE tenant_id = sqlc.arg('tenant_id') AND user_id = sqlc.arg('user_id')
  AND idempotency_key = sqlc.arg('idempotency_key')
  AND expires_at <= sqlc.arg('now');

-- name: CreateHTTPIdempotency :execrows
INSERT INTO http_idempotency_records
    (tenant_id, user_id, idempotency_key, request_fingerprint, authorization_fingerprint, status, expires_at)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('user_id'), sqlc.arg('idempotency_key'), sqlc.arg('request_fingerprint'), sqlc.arg('authorization_fingerprint'), 'pending', sqlc.arg('expires_at'))
ON CONFLICT DO NOTHING;

-- name: GetHTTPIdempotency :one
SELECT * FROM http_idempotency_records
WHERE tenant_id = sqlc.arg('tenant_id') AND user_id = sqlc.arg('user_id') AND idempotency_key = sqlc.arg('idempotency_key');

-- name: CompleteHTTPIdempotency :execrows
UPDATE http_idempotency_records
SET status = 'completed',
    response_ciphertext = sqlc.arg('response_ciphertext'),
    authorization_fingerprint = COALESCE(NULLIF(sqlc.arg('authorization_fingerprint')::text, ''), authorization_fingerprint),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND user_id = sqlc.arg('user_id')
  AND idempotency_key = sqlc.arg('idempotency_key') AND request_fingerprint = sqlc.arg('request_fingerprint')
  AND status = 'pending';
