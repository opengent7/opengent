-- name: CreateModelGatewaySubscriptionSignin :one
INSERT INTO model_gateway_subscription_signins (
    id, tenant_id, provider_id, upstream_provider, flow_kind, enterprise_host, account_label,
    user_code, verification_uri, authorize_url, state_enc, poll_interval_sec,
    status, tos_accepted_by, tos_accepted_at, expires_at, created_by
)
VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('provider_id'), sqlc.arg('upstream_provider'),
    sqlc.arg('flow_kind'), sqlc.arg('enterprise_host'), sqlc.arg('account_label'),
    sqlc.arg('user_code'), sqlc.arg('verification_uri'), sqlc.arg('authorize_url'),
    sqlc.narg('state_enc'), sqlc.arg('poll_interval_sec'),
    'waiting', sqlc.narg('tos_accepted_by'), sqlc.arg('tos_accepted_at'),
    sqlc.arg('expires_at'), sqlc.narg('created_by')
)
RETURNING *;

-- name: GetModelGatewaySubscriptionSignin :one
SELECT * FROM model_gateway_subscription_signins
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetModelGatewaySubscriptionSigninForUpdate :one
SELECT * FROM model_gateway_subscription_signins
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR UPDATE;

-- name: CancelModelGatewaySubscriptionSignin :one
UPDATE model_gateway_subscription_signins
SET status = 'cancelled', user_code = '', state_enc = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'waiting'
RETURNING *;

-- name: CompleteModelGatewaySubscriptionSignin :one
UPDATE model_gateway_subscription_signins
SET status = 'completed', account_id = sqlc.arg('account_id'), user_code = '', state_enc = NULL,
    error_code = '', updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'waiting'
RETURNING *;

-- name: FailModelGatewaySubscriptionSignin :one
UPDATE model_gateway_subscription_signins
SET status = sqlc.arg('status'), error_code = sqlc.arg('error_code'),
    user_code = '', state_enc = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'waiting'
RETURNING *;

-- name: BumpModelGatewaySubscriptionSigninMiss :one
UPDATE model_gateway_subscription_signins
SET miss_count = miss_count + 1, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'waiting'
RETURNING *;

-- name: TouchModelGatewaySubscriptionSignin :exec
UPDATE model_gateway_subscription_signins
SET updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'waiting';

-- name: BumpModelGatewaySubscriptionSigninInterval :exec
UPDATE model_gateway_subscription_signins
SET poll_interval_sec = least(poll_interval_sec + 5, 30), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'waiting';

-- name: LockSubscriptionAccountRefresh :exec
SELECT pg_advisory_xact_lock(hashtext('mg_sub_refresh:' || sqlc.arg('tenant_id')::text || ':' || sqlc.arg('account_id')::text));

-- name: ListWaitingSubscriptionSignins :many
-- scope: platform River 后台轮询等待中的设备码登录记录。
SELECT tenant_id, id, upstream_provider, poll_interval_sec, updated_at, expires_at
FROM model_gateway_subscription_signins
WHERE status = 'waiting' AND flow_kind = 'device_code'
ORDER BY updated_at ASC, id ASC
LIMIT sqlc.arg('page_limit');

-- name: ExpireStaleSubscriptionSignins :execrows
-- scope: platform River 周期清理已过期的等待中登录记录并抹除敏感密文与用户码。
UPDATE model_gateway_subscription_signins
SET status = 'expired', error_code = 'DEVICE_SIGNIN_EXPIRED',
    user_code = '', state_enc = NULL, updated_at = now()
WHERE status = 'waiting' AND expires_at <= sqlc.arg('now')::timestamptz;

-- name: CreateSubscriptionGatewayAccount :one
INSERT INTO model_gateway_accounts (
    id, tenant_id, provider_id, secret_id, external_account_ref, account_label, auth_kind,
    status, plan_type, token_expires_at, token_version, last_error_code,
    quota_snapshot, observed_at, tos_accepted_by, tos_accepted_at, created_by
)
VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('provider_id'), sqlc.narg('secret_id'),
    sqlc.arg('external_account_ref'), sqlc.arg('account_label'), sqlc.arg('auth_kind'),
    sqlc.arg('status'), sqlc.arg('plan_type'), sqlc.narg('token_expires_at'), 1, '',
    sqlc.narg('quota_snapshot'), sqlc.narg('observed_at'),
    sqlc.narg('tos_accepted_by'), sqlc.narg('tos_accepted_at'), sqlc.narg('created_by')
)
RETURNING *;

-- name: CreateSubscriptionGatewayAccountIfLabelFree :one
INSERT INTO model_gateway_accounts (
    id, tenant_id, provider_id, secret_id, external_account_ref, account_label, auth_kind,
    status, plan_type, token_expires_at, token_version, last_error_code,
    quota_snapshot, observed_at, tos_accepted_by, tos_accepted_at, created_by
)
VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('provider_id'), sqlc.narg('secret_id'),
    sqlc.arg('external_account_ref'), sqlc.arg('account_label'), sqlc.arg('auth_kind'),
    sqlc.arg('status'), sqlc.arg('plan_type'), sqlc.narg('token_expires_at'), 1, '',
    sqlc.narg('quota_snapshot'), sqlc.narg('observed_at'),
    sqlc.narg('tos_accepted_by'), sqlc.narg('tos_accepted_at'), sqlc.narg('created_by')
)
ON CONFLICT (tenant_id, provider_id, account_label) DO NOTHING
RETURNING *;

-- name: FindSubscriptionAccountByExternalRef :one
SELECT sqlc.embed(a), coalesce(s.last4, '')::text AS credential_last4
FROM model_gateway_accounts a
LEFT JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.provider_id = sqlc.arg('provider_id')
  AND a.external_account_ref = sqlc.arg('external_account_ref') AND a.external_account_ref <> ''
ORDER BY a.created_at ASC
LIMIT 1;

-- name: GetModelGatewayAccountByID :one
SELECT sqlc.embed(a), coalesce(s.last4, '')::text AS credential_last4, p.upstream_provider
FROM model_gateway_accounts a
JOIN model_gateway_providers p ON p.tenant_id = a.tenant_id AND p.id = a.provider_id
LEFT JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.id = sqlc.arg('id');

-- name: GetSubscriptionAccountForUpdate :one
SELECT a.*, p.upstream_provider,
       s.value_enc AS secret_value_enc,
       coalesce(s.bound_destination, '')::text AS secret_bound_destination,
       coalesce(s.aad_version, 0)::smallint AS secret_aad_version
FROM model_gateway_accounts a
JOIN model_gateway_providers p ON p.tenant_id = a.tenant_id AND p.id = a.provider_id
LEFT JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.id = sqlc.arg('id')
FOR UPDATE OF a;

-- name: GetSubscriptionAccountQuotaForUpdate :one
SELECT observed_at, quota_snapshot, plan_type
FROM model_gateway_accounts
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR UPDATE;

-- name: UpdateSubscriptionAccountTokenMeta :one
UPDATE model_gateway_accounts
SET status = 'active',
    secret_id = CASE WHEN sqlc.narg('secret_id')::text IS NOT NULL AND sqlc.narg('secret_id')::text <> '' THEN sqlc.narg('secret_id')::text ELSE secret_id END,
    plan_type = CASE WHEN sqlc.arg('plan_type')::text <> '' THEN sqlc.arg('plan_type')::text ELSE plan_type END,
    external_account_ref = CASE WHEN sqlc.arg('external_account_ref')::text <> '' THEN sqlc.arg('external_account_ref')::text ELSE external_account_ref END,
    token_expires_at = sqlc.narg('token_expires_at'),
    token_version = token_version + 1,
    last_error_code = '',
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: UpdateSubscriptionAccountQuota :one
UPDATE model_gateway_accounts
SET quota_snapshot = sqlc.arg('quota_snapshot')::jsonb,
    observed_at = sqlc.arg('observed_at')::timestamptz,
    plan_type = CASE WHEN sqlc.arg('plan_type')::text <> '' THEN sqlc.arg('plan_type')::text ELSE plan_type END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: UpdateSubscriptionAccountQuotaExec :exec
UPDATE model_gateway_accounts
SET quota_snapshot = sqlc.arg('quota_snapshot')::jsonb,
    observed_at = sqlc.arg('observed_at')::timestamptz,
    plan_type = CASE WHEN sqlc.arg('plan_type')::text <> '' THEN sqlc.arg('plan_type')::text ELSE plan_type END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: MarkSubscriptionAccountError :one
UPDATE model_gateway_accounts
SET status = 'error',
    last_error_code = sqlc.arg('error_code'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ListDueSubscriptionTokenRefreshes :many
-- scope: platform River 周期刷新即将到期的原生订阅 OAuth 令牌。
SELECT a.tenant_id, a.provider_id, a.id, p.upstream_provider
FROM model_gateway_accounts a
JOIN model_gateway_providers p ON p.tenant_id = a.tenant_id AND p.id = a.provider_id
WHERE a.status = 'active'
  AND a.auth_kind IN ('device_code', 'oauth_subscription')
  AND a.secret_id IS NOT NULL
  AND p.status = 'active'
  AND p.upstream_provider IN ('chatgpt', 'copilot')
  AND a.token_expires_at IS NOT NULL
  AND a.token_expires_at <= sqlc.arg('refresh_before')::timestamptz
ORDER BY a.token_expires_at ASC, a.id ASC
LIMIT sqlc.arg('page_limit');

-- name: ListDueSubscriptionQuotaRefreshes :many
-- scope: platform River 周期刷新活跃原生订阅账户的额度窗口。
SELECT a.tenant_id, a.provider_id, a.id, p.upstream_provider
FROM model_gateway_accounts a
JOIN model_gateway_providers p ON p.tenant_id = a.tenant_id AND p.id = a.provider_id
WHERE a.status = 'active'
  AND a.auth_kind IN ('device_code', 'oauth_subscription')
  AND a.secret_id IS NOT NULL
  AND p.status = 'active'
  AND p.upstream_provider IN ('chatgpt', 'copilot')
  AND (a.observed_at IS NULL OR a.observed_at <= sqlc.arg('observed_before')::timestamptz)
ORDER BY a.observed_at ASC NULLS FIRST, a.id ASC
LIMIT sqlc.arg('page_limit');

-- name: ListTenantSubscriptionOAuthAccountSecrets :many
SELECT a.id AS account_id, a.provider_id, a.secret_id::text AS secret_id
FROM model_gateway_accounts a
JOIN model_gateway_providers p ON p.tenant_id = a.tenant_id AND p.id = a.provider_id
WHERE a.tenant_id = sqlc.arg('tenant_id')
  AND p.upstream_provider IN ('chatgpt', 'copilot')
  AND a.secret_id IS NOT NULL
ORDER BY a.id;

-- name: DisableTenantSubscriptionProviders :execrows
UPDATE model_gateway_providers
SET status = 'disabled', updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND upstream_provider IN ('chatgpt', 'copilot')
  AND status <> 'disabled';

-- name: ClearTenantSubscriptionAccountCredentials :execrows
UPDATE model_gateway_accounts a
SET secret_id = NULL, status = 'disabled', token_expires_at = NULL,
    last_error_code = 'SUBSCRIPTION_PROVIDER_DISABLED', updated_at = now()
FROM model_gateway_providers p
WHERE a.tenant_id = sqlc.arg('tenant_id')
  AND p.tenant_id = a.tenant_id AND p.id = a.provider_id
  AND p.upstream_provider IN ('chatgpt', 'copilot')
  AND (a.secret_id IS NOT NULL OR a.status <> 'disabled');

-- name: CancelTenantWaitingSubscriptionSignins :execrows
UPDATE model_gateway_subscription_signins
SET status = 'cancelled', user_code = '', state_enc = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND status = 'waiting';

-- name: ListAllTenantsWithSubscriptionProviders :many
-- scope: platform 平台关闭 allow_subscription_providers 时按租户遍历同事务停用并清库。
SELECT DISTINCT tenant_id FROM model_gateway_providers
WHERE upstream_provider IN ('chatgpt', 'copilot')
ORDER BY tenant_id;
