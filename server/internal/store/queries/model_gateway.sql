-- name: ListModelGatewayProviders :many
SELECT id, plugin_key, plugin_version, provider_kind, name, conversion,
       upstream_provider, upstream_base_url, upstream_config,
       base_api, chat_base_url, responses_base_url, anthropic_base_url, gemini_base_url,
       models_url, auth_header, fetch_models, backend_version,
       inference_base_url, inference_secret_id, management_base_url, management_secret_id,
       external_scope_ref, status, allowed_project_ids,
       model_sync, auto_disable_missing, disable_on_empty_list, notify_email,
       last_synced_at, last_sync_result, effort_rounding,
       price_rate, count_free, use_first, no_stand_in,
       management_scope, management_identity, management_result, management_checked_at,
       dedicated_attested_by, dedicated_attested_at,
       reconcile_quota_per_unit, reconcile_scope, rotation_delete_original_key, single_upstream_account,
       created_at, updated_at
FROM model_gateway_providers
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id LIMIT sqlc.arg('page_limit');

-- name: GetModelGatewayProvider :one
SELECT * FROM model_gateway_providers WHERE tenant_id = $1 AND id = $2;

-- name: GetModelGatewayProviderForUpdate :one
SELECT * FROM model_gateway_providers WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: GetModelGatewayProviderForShare :one
SELECT * FROM model_gateway_providers WHERE tenant_id = $1 AND id = $2 FOR SHARE;

-- name: ListModelGatewayProvidersForShareByIDs :many
SELECT * FROM model_gateway_providers
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[])
ORDER BY id
FOR SHARE;

-- name: ListModelGatewayProvidersByIDs :many
SELECT * FROM model_gateway_providers
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[])
ORDER BY id;

-- name: CreateModelGatewayProvider :one
INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, plugin_version, provider_kind, name, upstream_provider,
                                     upstream_base_url, upstream_config, base_api, chat_base_url, responses_base_url, anthropic_base_url, gemini_base_url,
                                     models_url, auth_header, fetch_models, backend_version, inference_base_url,
                                     inference_secret_id, management_base_url, management_secret_id, external_scope_ref,
                                     status, allowed_project_ids, created_by, conversion, model_sync, auto_disable_missing)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29)
RETURNING *;

-- name: UpdateModelGatewayProvider :one
UPDATE model_gateway_providers
SET plugin_key = sqlc.arg('plugin_key'),
    name = sqlc.arg('name'),
    conversion = sqlc.arg('conversion'),
    upstream_provider = sqlc.arg('upstream_provider'),
    upstream_base_url = sqlc.arg('upstream_base_url'),
    upstream_config = sqlc.arg('upstream_config'),
    base_api = sqlc.arg('base_api'),
    chat_base_url = sqlc.arg('chat_base_url'),
    responses_base_url = sqlc.arg('responses_base_url'),
    anthropic_base_url = sqlc.arg('anthropic_base_url'),
    gemini_base_url = sqlc.arg('gemini_base_url'),
    models_url = sqlc.arg('models_url'),
    auth_header = sqlc.arg('auth_header'),
    fetch_models = sqlc.arg('fetch_models'),
    backend_version = sqlc.arg('backend_version'),
    inference_base_url = sqlc.arg('inference_base_url'),
    inference_secret_id = sqlc.narg('inference_secret_id'),
    management_base_url = sqlc.arg('management_base_url'),
    management_secret_id = sqlc.narg('management_secret_id'),
    external_scope_ref = sqlc.arg('external_scope_ref'),
    status = sqlc.arg('status'),
    allowed_project_ids = sqlc.arg('allowed_project_ids')::text[],
    model_sync = sqlc.arg('model_sync'),
    auto_disable_missing = sqlc.arg('auto_disable_missing'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderSyncOptions :one
UPDATE model_gateway_providers
SET disable_on_empty_list = sqlc.arg('disable_on_empty_list'), notify_email = sqlc.arg('notify_email'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderPricing :one
UPDATE model_gateway_providers
SET price_rate = sqlc.arg('price_rate'), count_free = sqlc.arg('count_free'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderRoutingFlags :one
UPDATE model_gateway_providers
SET use_first = sqlc.arg('use_first'), no_stand_in = sqlc.arg('no_stand_in'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderManagementScope :one
UPDATE model_gateway_providers
SET management_scope = sqlc.arg('management_scope'), management_identity = '', management_result = sqlc.arg('management_result'),
    management_checked_at = NULL, management_backend_key = '', management_grants = '{}', updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: GetModelGatewayManagementProbeState :one
SELECT p.management_scope, p.external_scope_ref, p.management_base_url, p.management_secret_id::text AS management_secret_id,
       s.updated_at AS secret_updated_at, p.plugin_key, p.inference_host_key, p.management_host_key
FROM model_gateway_providers p
JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.management_secret_id
WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('id');

-- name: RecordModelGatewayManagementProbe :execrows
-- 乐观并发回写探测结果（不改 updated_at）：若配置或管理密钥在探测期间已变更则返回 0 行。
UPDATE model_gateway_providers p
SET management_identity = sqlc.arg('management_identity'), management_result = sqlc.arg('management_result'),
    management_checked_at = sqlc.arg('management_checked_at'), management_backend_key = sqlc.arg('management_backend_key'),
    management_grants = sqlc.arg('management_grants')::text[]
WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('id')
  AND p.management_scope = sqlc.arg('management_scope') AND p.external_scope_ref = sqlc.arg('external_scope_ref')
  AND p.management_base_url = sqlc.arg('management_base_url') AND p.management_secret_id = sqlc.arg('management_secret_id')::text
  AND EXISTS (SELECT 1 FROM secrets s WHERE s.tenant_id = p.tenant_id AND s.id = p.management_secret_id
                                       AND s.updated_at = sqlc.arg('secret_updated_at'));

-- name: SetModelGatewayProviderDedicatedAttestation :one
UPDATE model_gateway_providers
SET dedicated_attested_by = sqlc.narg('dedicated_attested_by'), dedicated_attested_at = sqlc.narg('dedicated_attested_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ModelGatewayBackendSharedAcrossTenants :one
-- scope: platform 校验外部后端地址是否已由其他租户登记。
SELECT EXISTS (
    SELECT 1 FROM model_gateway_providers o
    WHERE o.tenant_id <> sqlc.arg('tenant_id')
      AND (o.inference_host_key = ANY(sqlc.arg('keys')::text[]) OR o.management_host_key = ANY(sqlc.arg('keys')::text[])
           OR o.management_backend_key = ANY(sqlc.arg('keys')::text[]))
)::boolean AS shared;

-- name: DisableModelGatewayProviderForDeletion :execrows
-- 删除外部托管 Key 前先停用连接，防止删除失败时仍携带已删 Key 承接流量。
UPDATE model_gateway_providers SET status = 'disabled', updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 'active';

-- name: DeleteModelGatewayProvider :execrows
DELETE FROM model_gateway_providers WHERE tenant_id = $1 AND id = $2;

-- name: EnsureModelGatewayProbeBucket :exec
INSERT INTO model_gateway_probe_buckets (tenant_id, window_start, used_count, updated_at)
VALUES ($1, $2, 0, $2)
ON CONFLICT (tenant_id) DO NOTHING;

-- name: GetModelGatewayProbeBucketForUpdate :one
SELECT tenant_id, window_start, used_count
FROM model_gateway_probe_buckets
WHERE tenant_id = $1
FOR UPDATE;

-- name: UpsertModelGatewayProbeBucket :exec
INSERT INTO model_gateway_probe_buckets (tenant_id, window_start, used_count, updated_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id) DO UPDATE
SET window_start = EXCLUDED.window_start,
    used_count = EXCLUDED.used_count,
    updated_at = EXCLUDED.updated_at
WHERE model_gateway_probe_buckets.tenant_id = $1;

-- name: CreateModelGatewaySecret :one
INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name, description,
                     value_enc, last4, allowed_project_ids, created_by, purpose, bound_destination, aad_version)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), 'tenant', '', '', sqlc.arg('name'), 'api_key', '', '', sqlc.arg('description'),
        sqlc.arg('value_enc'), sqlc.arg('last4'), '{}', sqlc.narg('created_by'), sqlc.arg('purpose'),
        sqlc.arg('bound_destination'), sqlc.arg('aad_version'))
RETURNING *;

-- name: RotateModelGatewaySecret :one
UPDATE secrets
SET value_enc = sqlc.arg('value_enc'),
    last4 = sqlc.arg('last4'),
    bound_destination = sqlc.arg('bound_destination'),
    aad_version = sqlc.arg('aad_version'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND purpose = sqlc.arg('purpose')
RETURNING *;

-- name: GetModelGatewaySecretLast4 :one
SELECT last4 FROM secrets WHERE tenant_id = $1 AND id = $2 AND purpose <> 'general';

-- name: ListModelGatewaySecretLast4ByIDs :many
SELECT id, last4 FROM secrets
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[])
  AND purpose <> 'general';

-- name: DeleteModelGatewaySecret :execrows
DELETE FROM secrets WHERE tenant_id = $1 AND id = $2 AND purpose <> 'general';

-- name: ListModelGatewayAccounts :many
SELECT sqlc.embed(a), coalesce(s.last4, '')::text AS credential_last4
FROM model_gateway_accounts a LEFT JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.provider_id = sqlc.arg('provider_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (a.created_at, a.id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY a.created_at, a.id LIMIT sqlc.arg('page_limit');

-- name: ListModelGatewayAccountSecretIDs :many
SELECT secret_id::text FROM model_gateway_accounts
WHERE tenant_id = $1 AND provider_id = $2 AND secret_id IS NOT NULL ORDER BY secret_id;

-- name: ListModelGatewayAccountsForUpdate :many
SELECT id, secret_id, account_label, auth_kind, status
FROM model_gateway_accounts
WHERE tenant_id = $1 AND provider_id = $2
ORDER BY created_at, id
FOR UPDATE;

-- name: CountModelGatewayAccounts :one
SELECT count(*)::int FROM model_gateway_accounts
WHERE tenant_id = $1 AND provider_id = $2;

-- name: ClearModelGatewayAccountCredential :execrows
UPDATE model_gateway_accounts
SET secret_id = NULL, status = 'disabled', updated_at = now()
WHERE tenant_id = $1 AND provider_id = $2 AND id = $3;

-- name: GetModelGatewayAccount :one
SELECT sqlc.embed(a), coalesce(s.last4, '')::text AS credential_last4
FROM model_gateway_accounts a LEFT JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
WHERE a.tenant_id = $1 AND a.provider_id = $2 AND a.id = $3;

-- name: CreateModelGatewayAccount :one
INSERT INTO model_gateway_accounts (id, tenant_id, provider_id, secret_id, external_account_ref, account_label, auth_kind,
                                    status, created_by, max_concurrency, max_rpm)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: UpdateModelGatewayAccount :one
UPDATE model_gateway_accounts
SET account_label = coalesce(sqlc.narg('account_label'), account_label),
    status = coalesce(sqlc.narg('status'), status),
    secret_id = coalesce(sqlc.narg('secret_id'), secret_id),
    max_concurrency = CASE WHEN sqlc.arg('set_limits')::boolean THEN sqlc.narg('max_concurrency')::integer ELSE max_concurrency END,
    max_rpm = CASE WHEN sqlc.arg('set_limits')::boolean THEN sqlc.narg('max_rpm')::integer ELSE max_rpm END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = sqlc.arg('provider_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteModelGatewayAccount :execrows
DELETE FROM model_gateway_accounts WHERE tenant_id = $1 AND provider_id = $2 AND id = $3;

-- name: ListModelCatalogEntries :many
SELECT * FROM model_catalog_entries
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = sqlc.arg('provider_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id LIMIT sqlc.arg('page_limit');

-- name: GetModelCatalogEntry :one
SELECT * FROM model_catalog_entries WHERE tenant_id = $1 AND provider_id = $2 AND id = $3;

-- name: FindModelCatalogEntryForShare :one
SELECT * FROM model_catalog_entries
WHERE tenant_id = $1 AND provider_id = $2 AND backend_model = $3 AND backend_route_ref = $4
FOR SHARE;

-- name: ListModelCatalogEntriesForShareByKeys :many
WITH req AS (
    SELECT DISTINCT
        unnest(sqlc.arg('provider_ids')::text[]) AS provider_id,
        unnest(sqlc.arg('backend_models')::text[]) AS backend_model,
        unnest(sqlc.arg('backend_route_refs')::text[]) AS backend_route_ref
)
SELECT e.*
FROM model_catalog_entries e
JOIN req
  ON e.provider_id = req.provider_id
 AND e.backend_model = req.backend_model
 AND e.backend_route_ref = req.backend_route_ref
WHERE e.tenant_id = sqlc.arg('tenant_id')
ORDER BY e.id
FOR SHARE OF e;

-- name: ListModelCatalogEntriesByKeys :many
WITH req AS (
    SELECT DISTINCT
        unnest(sqlc.arg('provider_ids')::text[]) AS provider_id,
        unnest(sqlc.arg('backend_models')::text[]) AS backend_model,
        unnest(sqlc.arg('backend_route_refs')::text[]) AS backend_route_ref
)
SELECT e.*
FROM model_catalog_entries e
JOIN req
  ON e.provider_id = req.provider_id
 AND e.backend_model = req.backend_model
 AND e.backend_route_ref = req.backend_route_ref
WHERE e.tenant_id = sqlc.arg('tenant_id')
ORDER BY e.id;

-- name: CreateModelCatalogEntry :one
INSERT INTO model_catalog_entries (id, tenant_id, provider_id, backend_model, backend_route_ref, model_slug, display_name,
                                   protocols, context_tokens, source, enabled, created_by, price_snapshot, price_source)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, sqlc.narg('price_snapshot'), sqlc.arg('price_source'))
RETURNING *;

-- name: CreateModelCatalogEntriesBatch :exec
INSERT INTO model_catalog_entries (
    id, tenant_id, provider_id, backend_model, backend_route_ref, model_slug, display_name,
    protocols, context_tokens, source, enabled, created_by, price_snapshot, price_source
)
SELECT
    unnest(sqlc.arg('ids')::text[]),
    sqlc.arg('tenant_id')::text,
    sqlc.arg('provider_id')::text,
    unnest(sqlc.arg('backend_models')::text[]),
    unnest(sqlc.arg('backend_route_refs')::text[]),
    unnest(sqlc.arg('model_slugs')::text[]),
    unnest(sqlc.arg('display_names')::text[]),
    string_to_array(unnest(sqlc.arg('protocols_csv')::text[]), ','),
    nullif(unnest(sqlc.arg('context_tokens')::integer[]), 0),
    sqlc.arg('source')::text,
    unnest(sqlc.arg('enableds')::boolean[]),
    sqlc.narg('created_by')::text,
    nullif(unnest(sqlc.arg('price_snapshots')::text[]), '')::jsonb,
    unnest(sqlc.arg('price_sources')::text[]);

-- name: UpdateModelCatalogEntry :one
UPDATE model_catalog_entries
SET backend_model = sqlc.arg('backend_model'),
    backend_route_ref = sqlc.arg('backend_route_ref'),
    model_slug = sqlc.arg('model_slug'),
    display_name = sqlc.arg('display_name'),
    protocols = sqlc.arg('protocols')::text[],
    context_tokens = sqlc.narg('context_tokens'),
    enabled = sqlc.arg('enabled'),
    disabled_reason = CASE WHEN sqlc.arg('enabled')::boolean THEN '' ELSE disabled_reason END,
    disabled_at = CASE WHEN sqlc.arg('enabled')::boolean THEN NULL ELSE disabled_at END,
    price_snapshot = sqlc.narg('price_snapshot'),
    price_source = sqlc.arg('price_source'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = sqlc.arg('provider_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteModelCatalogEntry :execrows
DELETE FROM model_catalog_entries WHERE tenant_id = $1 AND provider_id = $2 AND id = $3;

-- name: ListDueModelSyncProviders :many
-- scope: platform 周期任务扫描到期的模型目录同步连接。
SELECT tenant_id, id FROM model_gateway_providers
WHERE model_sync = 'on' AND fetch_models AND status = 'active'
  AND (last_synced_at IS NULL OR last_synced_at <= sqlc.arg('due_before')::timestamptz)
ORDER BY last_synced_at NULLS FIRST, id
LIMIT sqlc.arg('page_limit');

-- name: RecordModelGatewayProviderSync :one
UPDATE model_gateway_providers
SET last_synced_at = sqlc.arg('synced_at'),
    last_sync_result = sqlc.arg('result'),
    last_sync_models = coalesce(sqlc.narg('models')::jsonb, last_sync_models),
    last_sync_models_at = CASE WHEN sqlc.narg('models')::jsonb IS NULL THEN last_sync_models_at ELSE sqlc.arg('synced_at') END,
    last_sync_truncated = CASE WHEN sqlc.narg('models')::jsonb IS NULL THEN last_sync_truncated ELSE sqlc.arg('truncated')::boolean END
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ListModelCatalogEntriesForSync :many
-- 同步比对用的目录条目（锁定，避免与管理员的修改交错）。
SELECT id, backend_model, model_slug, enabled, disabled_reason FROM model_catalog_entries
WHERE tenant_id = $1 AND provider_id = $2
ORDER BY created_at, id
FOR UPDATE;

-- name: ListModelCatalogEntriesForSyncRead :many
-- 只读目录条目，用于 GET /model-sync 计算 addable 与 reappeared。
SELECT id, backend_model, model_slug, enabled, disabled_reason FROM model_catalog_entries
WHERE tenant_id = $1 AND provider_id = $2
ORDER BY created_at, id;

-- name: AutoDisableModelCatalogEntry :one
UPDATE model_catalog_entries
SET enabled = false, disabled_reason = 'upstream_missing', disabled_at = sqlc.arg('disabled_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = sqlc.arg('provider_id') AND id = sqlc.arg('id') AND enabled
RETURNING *;

-- name: AutoDisableModelCatalogEntriesBatch :many
UPDATE model_catalog_entries
SET enabled = false, disabled_reason = 'upstream_missing', disabled_at = sqlc.arg('disabled_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND provider_id = sqlc.arg('provider_id')
  AND id = ANY(sqlc.arg('ids')::text[])
  AND enabled
RETURNING id, backend_model, model_slug;
