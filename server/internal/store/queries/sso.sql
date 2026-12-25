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
INSERT INTO oidc_login_states (
    state_hash, tenant_id, code_verifier, nonce, return_to, expires_at, in_app,
    flow_version, browser_binding_hash, initiator_nonce, identity_revision
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: ConsumeOIDCLoginState :one
DELETE FROM oidc_login_states
WHERE tenant_id = sqlc.arg('tenant_id')
  AND state_hash = sqlc.arg('state_hash')
  AND flow_version = 1
  AND status = 'pending_callback'
RETURNING *;

-- name: LockOIDCLoginStateForCallback :one
SELECT * FROM oidc_login_states
WHERE tenant_id = sqlc.arg('tenant_id')
  AND state_hash = sqlc.arg('state_hash')
  AND status = 'pending_callback'
FOR UPDATE;

-- name: DeleteOIDCLoginStateByHash :exec
DELETE FROM oidc_login_states
WHERE tenant_id = sqlc.arg('tenant_id')
  AND state_hash = sqlc.arg('state_hash');

-- name: TransitionOIDCLoginStateToCompletion :one
UPDATE oidc_login_states
SET status = 'pending_completion',
    completion_code_hash = sqlc.arg('completion_code_hash'),
    completion_user_id = sqlc.narg('completion_user_id'),
    completion_kind = sqlc.arg('completion_kind'),
    completion_issuer = sqlc.arg('completion_issuer'),
    completion_subject = sqlc.arg('completion_subject'),
    completion_email = sqlc.arg('completion_email'),
    completion_name = sqlc.arg('completion_name'),
    completion_domain = sqlc.narg('completion_domain'),
    completion_groups = sqlc.arg('completion_groups'),
    expires_at = sqlc.arg('expires_at')
WHERE tenant_id = sqlc.arg('tenant_id')
  AND state_hash = sqlc.arg('state_hash')
  AND status = 'pending_callback'
  AND flow_version = 2
RETURNING *;

-- name: LockOIDCCompletion :one
SELECT * FROM oidc_login_states
WHERE tenant_id = sqlc.arg('tenant_id')
  AND completion_code_hash = sqlc.arg('completion_code_hash')
  AND status = 'pending_completion'
  AND flow_version = 2
FOR UPDATE;

-- name: DeleteExpiredOIDCLoginStates :exec
DELETE FROM oidc_login_states WHERE tenant_id = sqlc.arg('tenant_id') AND expires_at < sqlc.arg('now');

-- name: GetOIDCIdentity :one
SELECT * FROM oidc_identities
WHERE tenant_id = $1 AND issuer = $2 AND subject = $3;

-- name: CreateOIDCIdentity :exec
INSERT INTO oidc_identities (tenant_id, issuer, subject, user_id) VALUES ($1, $2, $3, $4);

-- name: CreateOIDCVerification :exec
INSERT INTO oidc_email_verifications (
    token_hash, tenant_id, issuer, subject, email, name, groups, return_to, expires_at,
    flow_version, browser_binding_hash, initiator_nonce, identity_revision
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);

-- name: GetOIDCVerification :one
-- scope: credential 以邮箱验证链接中的令牌摘要定位。
SELECT * FROM oidc_email_verifications WHERE token_hash = $1;

-- name: LockOIDCVerification :one
-- scope: credential 校验浏览器绑定前先锁定待验证行，绑定不符时不消费邮箱令牌。
SELECT * FROM oidc_email_verifications WHERE token_hash = $1 FOR UPDATE;

-- name: ConsumeOIDCVerification :one
DELETE FROM oidc_email_verifications WHERE tenant_id = $1 AND token_hash = $2 RETURNING *;

-- name: PruneOIDCVerifications :exec
-- scope: platform 定期清理过期的邮箱验证。
DELETE FROM oidc_email_verifications
WHERE token_hash IN (
    SELECT v.token_hash FROM oidc_email_verifications v
    WHERE v.expires_at < $1
    FOR UPDATE SKIP LOCKED
);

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

-- name: GetSSOTenantForShare :one
SELECT * FROM tenants WHERE id = $1 FOR SHARE;

-- name: GetSSOProviderForShare :one
SELECT * FROM tenant_sso_providers WHERE tenant_id = $1 FOR SHARE;

-- name: GetSSOIdentityForShare :one
SELECT * FROM oidc_identities WHERE tenant_id = $1 AND issuer = $2 AND subject = $3 FOR SHARE;

-- name: GetSSOUserForUpdate :one
SELECT * FROM users WHERE id = $1 FOR NO KEY UPDATE;

-- name: GetSSOMembershipForUpdate :one
-- Role synchronization can write this row. Take the write lock immediately.
SELECT * FROM memberships WHERE tenant_id = $1 AND user_id = $2 FOR NO KEY UPDATE;
