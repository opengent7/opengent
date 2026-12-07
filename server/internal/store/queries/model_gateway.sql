-- 模型网关：自有供应商配置 / 外部连接、账户与模型目录（M6 L 阶段 1，plan-model-gateway-plugins.md §5.1）。

-- name: ListModelGatewayProviders :many
SELECT * FROM model_gateway_providers
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id LIMIT sqlc.arg('page_limit');

-- name: GetModelGatewayProvider :one
SELECT * FROM model_gateway_providers WHERE tenant_id = $1 AND id = $2;

-- name: GetModelGatewayProviderForUpdate :one
SELECT * FROM model_gateway_providers WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: CreateModelGatewayProvider :one
INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, plugin_version, provider_kind, name, upstream_provider,
                                     upstream_base_url, base_api, chat_base_url, responses_base_url, anthropic_base_url,
                                     models_url, auth_header, fetch_models, backend_version, inference_base_url,
                                     inference_secret_id, management_base_url, management_secret_id, external_scope_ref,
                                     status, allowed_project_ids, created_by, conversion, model_sync, auto_disable_missing)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27)
RETURNING *;

-- name: UpdateModelGatewayProvider :one
-- 整体写入合并后的可变字段（service 先合并再校验字段组合）。plugin_key、provider_kind、upstream_provider 不可修改。
UPDATE model_gateway_providers
SET name = sqlc.arg('name'),
    conversion = sqlc.arg('conversion'),
    upstream_base_url = sqlc.arg('upstream_base_url'),
    base_api = sqlc.arg('base_api'),
    chat_base_url = sqlc.arg('chat_base_url'),
    responses_base_url = sqlc.arg('responses_base_url'),
    anthropic_base_url = sqlc.arg('anthropic_base_url'),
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
-- 模型同步的两个开关（确认事项 47）：列表为空时也停用、自动停用时另发邮件。
UPDATE model_gateway_providers
SET disable_on_empty_list = sqlc.arg('disable_on_empty_list'), notify_email = sqlc.arg('notify_email'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetModelGatewayProviderManagementScope :one
-- 连接的管理级别（plan §6.1.1，PR E.3）与探测状态：修改级别、管理凭据、管理地址或隔离范围引用时与连接的其他字段在同一事务中写入，
-- 探测状态复位（pending 或空），身份与后端报告的对外地址清空；探测结果随后由 RecordModelGatewayManagementProbe 写入。
UPDATE model_gateway_providers
SET management_scope = sqlc.arg('management_scope'), management_identity = '', management_result = sqlc.arg('management_result'),
    management_checked_at = NULL, management_backend_key = '', management_grants = '{}', updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: GetModelGatewayManagementProbeState :one
-- 探测开始前的快照：级别、隔离范围引用、管理地址与管理凭据（ID 与最近一次轮换的时间）。RecordModelGatewayManagementProbe 只在这些
-- 都没有变化时写入结果，探测期间被修改的连接由那次修改自己的探测负责。
SELECT p.management_scope, p.external_scope_ref, p.management_base_url, p.management_secret_id::text AS management_secret_id,
       s.updated_at AS secret_updated_at, p.plugin_key, p.inference_host_key, p.management_host_key
FROM model_gateway_providers p
JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.management_secret_id
WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('id');

-- name: RecordModelGatewayManagementProbe :execrows
-- 写入一次级别探测的结果（不改 updated_at：这是状态，不是配置修改）。快照之后连接的级别、引用、管理地址或凭据变了则不写（0 行）。
-- management_backend_key 是 dedicated 级别时后端报告的对外地址的比较键（其他级别为空）；management_grants 是探测另外确认的凭据权限
-- （PR E.7：tokens.issue）。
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
-- 租户管理员对 dedicated 级别的确认（PR E.5）：确认人与时间；离开 dedicated 时两者都清空。
UPDATE model_gateway_providers
SET dedicated_attested_by = sqlc.narg('dedicated_attested_by'), dedicated_attested_at = sqlc.narg('dedicated_attested_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: ModelGatewayBackendSharedAcrossTenants :one
-- scope: platform 校验外部后端地址是否已由其他租户登记。
-- 跨租户唯一性检查（PR E.5，平台作用域、只读事务）：其他租户是否有连接的推理地址、管理地址的主机或后端报告的对外地址落在给定的比较键中。
-- 只返回是否冲突，不返回是哪个租户或哪个连接。
SELECT EXISTS (
    SELECT 1 FROM model_gateway_providers o
    WHERE o.tenant_id <> sqlc.arg('tenant_id')
      AND (o.inference_host_key = ANY(sqlc.arg('keys')::text[]) OR o.management_host_key = ANY(sqlc.arg('keys')::text[])
           OR o.management_backend_key = ANY(sqlc.arg('keys')::text[]))
)::boolean AS shared;

-- name: DisableModelGatewayProviderForDeletion :execrows
-- 删除连接并删除托管 Key（delete_managed_keys，第 331 项）时，在删除后端 Key 之前停用连接：之后的发布不再包含它，新的托管轮换被拒绝；
-- 删除连接失败时连接保持停用（当前 Key 可能已从后端删除），不会带着被删的 Key 继续承接流量。返回是否由启用变为停用。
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

-- name: ModelGatewayProviderInUse :one
-- 连接是否被路由组草稿成员或当前发布版本引用（删除连接、修改外部连接身份前检查，§5.2）。
SELECT EXISTS (
    SELECT 1 FROM model_route_members m WHERE m.tenant_id = sqlc.arg('tenant_id') AND m.provider_id = sqlc.arg('provider_id')
    UNION ALL
    SELECT 1 FROM model_route_groups g
    JOIN model_route_revisions r ON r.tenant_id = g.tenant_id AND r.id = g.published_revision_id
    WHERE g.tenant_id = sqlc.arg('tenant_id')
      AND r.members_snapshot @> jsonb_build_array(jsonb_build_object('provider_id', sqlc.arg('provider_id')::text))
);

-- name: CreateModelGatewaySecret :one
-- 模型网关用途的租户级 api_key 密钥（只经模型网关接口维护，密钥接口看不到）。
INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name, description,
                     value_enc, last4, allowed_project_ids, created_by, purpose)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), 'tenant', '', '', sqlc.arg('name'), 'api_key', '', '', sqlc.arg('description'),
        sqlc.arg('value_enc'), sqlc.arg('last4'), '{}', sqlc.narg('created_by'), sqlc.arg('purpose'))
RETURNING *;

-- name: RotateModelGatewaySecret :one
UPDATE secrets SET value_enc = sqlc.arg('value_enc'), last4 = sqlc.arg('last4'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND purpose = sqlc.arg('purpose')
RETURNING *;

-- name: GetModelGatewaySecretLast4 :one
SELECT last4 FROM secrets WHERE tenant_id = $1 AND id = $2 AND purpose <> 'general';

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
-- set_limits 为真时整体替换两个调度限制（为空表示使用配置的默认值）。
UPDATE model_gateway_accounts
SET account_label = coalesce(sqlc.narg('account_label'), account_label),
    status = coalesce(sqlc.narg('status'), status),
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

-- name: FindModelCatalogEntry :one
-- 按 (连接, 后端模型, 后端路由) 查找目录条目（保存路由组成员与发布时校验）。
SELECT * FROM model_catalog_entries
WHERE tenant_id = $1 AND provider_id = $2 AND backend_model = $3 AND backend_route_ref = $4;

-- name: CreateModelCatalogEntry :one
INSERT INTO model_catalog_entries (id, tenant_id, provider_id, backend_model, backend_route_ref, model_slug, display_name,
                                   protocols, context_tokens, source, enabled, created_by, price_snapshot)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, sqlc.narg('price_snapshot'))
RETURNING *;

-- name: UpdateModelCatalogEntry :one
-- 后端模型与后端路由是条目的身份，不可修改（需要指向别的后端时新建条目）。
UPDATE model_catalog_entries
SET model_slug = sqlc.arg('model_slug'),
    display_name = sqlc.arg('display_name'),
    protocols = sqlc.arg('protocols')::text[],
    context_tokens = sqlc.narg('context_tokens'),
    enabled = sqlc.arg('enabled'),
    -- 启用时清除停用原因（自动停用的条目由管理员手工启用）。
    disabled_reason = CASE WHEN sqlc.arg('enabled')::boolean THEN '' ELSE disabled_reason END,
    disabled_at = CASE WHEN sqlc.arg('enabled')::boolean THEN NULL ELSE disabled_at END,
    price_snapshot = sqlc.narg('price_snapshot'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = sqlc.arg('provider_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteModelCatalogEntry :execrows
DELETE FROM model_catalog_entries WHERE tenant_id = $1 AND provider_id = $2 AND id = $3;

-- name: ModelCatalogEntryInUse :one
-- 目录条目是否被路由组草稿成员或当前发布版本引用（删除条目前检查）。
SELECT EXISTS (
    SELECT 1 FROM model_route_members m
    WHERE m.tenant_id = sqlc.arg('tenant_id') AND m.provider_id = sqlc.arg('provider_id')
      AND m.backend_model = sqlc.arg('backend_model') AND m.backend_route_ref = sqlc.arg('backend_route_ref')
    UNION ALL
    SELECT 1 FROM model_route_groups g
    JOIN model_route_revisions r ON r.tenant_id = g.tenant_id AND r.id = g.published_revision_id
    WHERE g.tenant_id = sqlc.arg('tenant_id')
      AND r.members_snapshot @> jsonb_build_array(jsonb_build_object(
          'provider_id', sqlc.arg('provider_id')::text, 'backend_model', sqlc.arg('backend_model')::text,
          'backend_route_ref', sqlc.arg('backend_route_ref')::text))
);

-- name: ListDueModelSyncProviders :many
-- scope: platform 周期任务扫描到期的模型目录同步连接。
-- 到期的定期同步（平台作用域，跨租户）：开启同步、允许拉取模型列表、连接启用、从未同步或上次尝试早于 due_before。
SELECT tenant_id, id FROM model_gateway_providers
WHERE model_sync = 'on' AND fetch_models AND status = 'active'
  AND (last_synced_at IS NULL OR last_synced_at <= sqlc.arg('due_before')::timestamptz)
ORDER BY last_synced_at NULLS FIRST, id
LIMIT sqlc.arg('page_limit');

-- name: RecordModelGatewayProviderSync :one
-- 记录一次同步尝试。models 为空（失败）时保留上一次成功读取的模型列表与时间。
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

-- name: ListModelCatalogBackendModels :many
-- 连接的目录中已有的后端模型（计算"上游有、目录没有"）。
SELECT DISTINCT backend_model FROM model_catalog_entries WHERE tenant_id = $1 AND provider_id = $2;

-- name: AutoDisableModelCatalogEntry :one
-- 上游已没有该模型时自动停用目录条目（只处理仍启用的条目）。
UPDATE model_catalog_entries
SET enabled = false, disabled_reason = 'upstream_missing', disabled_at = sqlc.arg('disabled_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = sqlc.arg('provider_id') AND id = sqlc.arg('id') AND enabled
RETURNING *;
