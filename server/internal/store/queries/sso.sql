-- name: GetTenantSSOProvider :one
SELECT * FROM tenant_sso_providers WHERE tenant_id = $1;

-- name: UpsertTenantSSOProvider :one
INSERT INTO tenant_sso_providers (id, tenant_id, issuer, client_id, client_secret_enc, client_secret_last4,
                                  groups_claim, role_mappings, default_role, enabled, protocol, org_id, agent_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (tenant_id) DO UPDATE
SET issuer = EXCLUDED.issuer, client_id = EXCLUDED.client_id, client_secret_enc = EXCLUDED.client_secret_enc,
    client_secret_last4 = EXCLUDED.client_secret_last4, groups_claim = EXCLUDED.groups_claim,
    role_mappings = EXCLUDED.role_mappings, default_role = EXCLUDED.default_role, enabled = EXCLUDED.enabled,
    protocol = EXCLUDED.protocol, org_id = EXCLUDED.org_id, agent_id = EXCLUDED.agent_id,
    updated_at = now()
RETURNING *;

-- name: CreateOIDCLoginState :exec
INSERT INTO oidc_login_states (state_hash, tenant_id, code_verifier, nonce, return_to, expires_at, in_app)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ConsumeOIDCLoginState :one
-- 一次性：取出即删除。
DELETE FROM oidc_login_states WHERE tenant_id = sqlc.arg('tenant_id') AND state_hash = sqlc.arg('state_hash') RETURNING *;

-- name: DeleteExpiredOIDCLoginStates :exec
DELETE FROM oidc_login_states WHERE tenant_id = sqlc.arg('tenant_id') AND expires_at < sqlc.arg('now');

-- name: GetOIDCIdentity :one
SELECT * FROM oidc_identities
WHERE tenant_id = $1 AND issuer = $2 AND subject = $3;

-- name: CreateOIDCIdentity :exec
INSERT INTO oidc_identities (tenant_id, issuer, subject, user_id) VALUES ($1, $2, $3, $4);

-- name: CreateOIDCVerification :exec
INSERT INTO oidc_email_verifications (token_hash, tenant_id, issuer, subject, email, name, groups, return_to, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetOIDCVerification :one
-- scope: credential 以邮箱验证链接中的令牌摘要定位。
-- 匿名验证入口先由不透明令牌解析租户；仅在显式平台作用域调用，随后按租户消费。
SELECT * FROM oidc_email_verifications WHERE token_hash = $1;

-- name: ConsumeOIDCVerification :one
DELETE FROM oidc_email_verifications WHERE tenant_id = $1 AND token_hash = $2 RETURNING *;

-- name: PruneOIDCVerifications :exec
-- scope: platform 定期清理过期的邮箱验证。
-- 全平台过期清理，仅由平台作用域维护事务调用。
DELETE FROM oidc_email_verifications WHERE expires_at < $1;

-- name: DeleteOIDCVerificationsForSubject :exec
DELETE FROM oidc_email_verifications
WHERE tenant_id = $1 AND issuer = $2 AND subject = $3;

-- name: LockOIDCSubject :exec
SELECT pg_advisory_xact_lock(hashtextextended(
    'opengent.oidc_subject:' || sqlc.arg('tenant_id')::text || ':' || sqlc.arg('issuer')::text || ':' || sqlc.arg('subject')::text,
    0
));

-- name: LockOIDCEmail :exec
SELECT pg_advisory_xact_lock(hashtext('opengent.oidc_email:' || sqlc.arg('email')::text));
