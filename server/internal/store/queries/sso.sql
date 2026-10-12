-- name: GetTenantSSOProvider :one
SELECT * FROM tenant_sso_providers WHERE tenant_id = $1;

-- name: UpsertTenantSSOProvider :one
INSERT INTO tenant_sso_providers (id, tenant_id, issuer, client_id, client_secret_enc, client_secret_last4,
                                  groups_claim, role_mappings, default_role, enabled)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (tenant_id) DO UPDATE
SET issuer = EXCLUDED.issuer, client_id = EXCLUDED.client_id, client_secret_enc = EXCLUDED.client_secret_enc,
    client_secret_last4 = EXCLUDED.client_secret_last4, groups_claim = EXCLUDED.groups_claim,
    role_mappings = EXCLUDED.role_mappings, default_role = EXCLUDED.default_role, enabled = EXCLUDED.enabled,
    updated_at = now()
RETURNING *;

-- name: CreateOIDCLoginState :exec
INSERT INTO oidc_login_states (state_hash, tenant_id, code_verifier, nonce, return_to, expires_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ConsumeOIDCLoginState :one
-- 一次性：取出即删除。
DELETE FROM oidc_login_states WHERE state_hash = $1 RETURNING *;

-- name: DeleteExpiredOIDCLoginStates :exec
DELETE FROM oidc_login_states WHERE expires_at < $1;
