-- name: CreateGatewayTicket :exec
INSERT INTO gateway_tickets (id, tenant_id, instance_id, user_id, session_id, token_hash, purpose, port, expires_at,
    access_kind, grant_id, access_scopes, client_version_state, client_version_parts,
    run_op_id, runtime_id, mutation_seq, policy_generation)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18);

-- name: DeleteExpiredGatewayTickets :exec
DELETE FROM gateway_tickets WHERE tenant_id = $1 AND expires_at < sqlc.arg('before')::timestamptz;

-- name: ConsumeGatewayTicket :one
UPDATE gateway_tickets
SET used_at = sqlc.arg('now')::timestamptz
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = sqlc.arg('instance_id')
  AND token_hash = sqlc.arg('token_hash')
  AND purpose = sqlc.arg('purpose')
  AND port = sqlc.arg('port')
  AND used_at IS NULL
  AND expires_at > sqlc.arg('now')::timestamptz
RETURNING instance_id, user_id, session_id, purpose, port, expires_at,
          access_kind, grant_id, access_scopes, client_version_state, client_version_parts,
          run_op_id, runtime_id, mutation_seq, policy_generation;
