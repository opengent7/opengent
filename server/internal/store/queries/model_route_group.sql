-- name: ListModelRouteGroups :many
SELECT * FROM model_route_groups
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id LIMIT sqlc.arg('page_limit');

-- name: GetModelRouteGroup :one
SELECT * FROM model_route_groups WHERE tenant_id = $1 AND id = $2;

-- name: GetModelRouteGroupWithPublishedRevision :one
SELECT sqlc.embed(g),
       r.id AS revision_id,
       r.revision_no AS revision_no,
       r.strategy_snapshot AS revision_strategy_snapshot,
       r.members_snapshot AS revision_members_snapshot
FROM model_route_groups g
LEFT JOIN model_route_revisions r
  ON r.tenant_id = g.tenant_id AND r.route_group_id = g.id AND r.id = g.published_revision_id
WHERE g.tenant_id = $1 AND g.id = $2;

-- name: GetLocalLockTimeout :one
-- 读取当前会话/事务生效的 PostgreSQL lock_timeout 原始配置值（如 '0'、'80ms'、'5s'），供加锁前取较小值并在加锁后精确恢复（D-125a）。
SELECT current_setting('lock_timeout')::text AS raw_setting;

-- name: SetLocalLockTimeout :exec
SELECT set_config('lock_timeout', sqlc.arg('setting')::text, true);

-- name: LockModelRouteGroup :exec
-- 串行化同一路由组的发布、修改、删除与冷却重置（与 store.WithAdvisoryLock 共享同一锁键）。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.model_route_group:' || sqlc.arg('tenant_id')::text || ':' || sqlc.arg('id')::text, 0));

-- name: LockModelRouteGroupsBatch :exec
WITH ordered AS MATERIALIZED (
    SELECT DISTINCT id
    FROM unnest(sqlc.arg('ids')::text[]) AS id
    ORDER BY id
)
SELECT pg_advisory_xact_lock(hashtextextended('opengent.model_route_group:' || sqlc.arg('tenant_id')::text || ':' || ordered.id, 0))
FROM ordered;

-- name: GetModelRouteGroupForUpdate :one
SELECT * FROM model_route_groups WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListModelRouteGroupsForUpdateByIDs :many
SELECT * FROM model_route_groups
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[])
ORDER BY id
FOR UPDATE;

-- name: GetModelRouteGroupPublishedRevisionForShare :one
-- Gateway 在施加冷却清理的瞬间以行级共享锁校验当前已发布版本，同时防御控制面丢锁与滚动升级旧副本仅持行锁发布新版本的竞态（D-125a）。
SELECT published_revision_id FROM model_route_groups WHERE tenant_id = $1 AND id = $2 FOR SHARE;

-- name: ListAllModelRouteGroups :many
SELECT * FROM model_route_groups
WHERE tenant_id = $1
ORDER BY created_at, id;

-- name: LockTenantModelRouteAutoGroups :exec
SELECT pg_advisory_xact_lock(hashtextextended('opengent.model_route_auto:' || sqlc.arg('tenant_id')::text, 0));

-- name: CreateModelRouteGroup :one
INSERT INTO model_route_groups (id, tenant_id, name, model_slug, description, strategy, affinity_mode, sink_mode,
                                first_token_timeout_sec, patience_sec, manual_member_ref, allowed_project_ids,
                                created_by, content_routing, pii_masking_override)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
RETURNING *;

-- name: CreateAutoModelRouteGroup :one
INSERT INTO model_route_groups (id, tenant_id, name, model_slug, description, strategy, affinity_mode, sink_mode,
                                first_token_timeout_sec, patience_sec, manual_member_ref, allowed_project_ids,
                                created_by, content_routing, managed_mode, auto_model_key)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, 'auto', $15)
RETURNING *;

-- name: CreateAutoModelRouteGroupsBatch :many
INSERT INTO model_route_groups (
    id, tenant_id, name, model_slug, description, strategy, affinity_mode, sink_mode,
    first_token_timeout_sec, patience_sec, manual_member_ref, allowed_project_ids,
    created_by, content_routing, managed_mode, auto_model_key
)
SELECT
    unnest(sqlc.arg('ids')::text[]),
    sqlc.arg('tenant_id')::text,
    unnest(sqlc.arg('names')::text[]),
    unnest(sqlc.arg('model_slugs')::text[]),
    '',
    sqlc.arg('strategy')::text,
    sqlc.arg('affinity_mode')::text,
    sqlc.arg('sink_mode')::text,
    0,
    0,
    '',
    string_to_array(unnest(sqlc.arg('allowed_project_ids_csv')::text[]), ','),
    sqlc.narg('created_by')::text,
    '{}'::jsonb,
    'auto',
    unnest(sqlc.arg('auto_model_keys')::text[])
RETURNING *;

-- name: UpdateModelRouteGroupDraft :one
UPDATE model_route_groups
SET name = coalesce(sqlc.narg('name'), name),
    model_slug = coalesce(sqlc.narg('model_slug'), model_slug),
    description = coalesce(sqlc.narg('description'), description),
    strategy = coalesce(sqlc.narg('strategy'), strategy),
    affinity_mode = coalesce(sqlc.narg('affinity_mode'), affinity_mode),
    sink_mode = coalesce(sqlc.narg('sink_mode'), sink_mode),
    first_token_timeout_sec = coalesce(sqlc.narg('first_token_timeout_sec'), first_token_timeout_sec),
    patience_sec = coalesce(sqlc.narg('patience_sec'), patience_sec),
    manual_member_ref = coalesce(sqlc.narg('manual_member_ref'), manual_member_ref),
    status = coalesce(sqlc.narg('status'), status),
    allowed_project_ids = coalesce(sqlc.narg('allowed_project_ids')::text[], allowed_project_ids),
    content_routing = coalesce(sqlc.narg('content_routing')::jsonb, content_routing),
    pii_masking_override = coalesce(sqlc.narg('pii_masking_override'), pii_masking_override),
    managed_mode = coalesce(sqlc.narg('managed_mode'), managed_mode),
    auto_model_key = coalesce(sqlc.narg('auto_model_key'), auto_model_key),
    draft_version = draft_version + 1,
    published_draft_version = CASE
        WHEN sqlc.arg('keep_published_clean')::boolean
             AND published_revision_id IS NOT NULL
             AND published_draft_version = draft_version
        THEN draft_version + 1
        ELSE published_draft_version
    END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND (sqlc.narg('expected_version')::bigint IS NULL OR draft_version = sqlc.narg('expected_version')::bigint)
RETURNING *;

-- name: PublishModelRouteGroup :one
-- 切换发布指针（与插入版本在同一事务内）；draft_version 不等于预期版本时不更新任何行（并发发布 409）。
UPDATE model_route_groups
SET published_revision_id = sqlc.arg('revision_id'),
    published_at = sqlc.arg('published_at'),
    status = 'published',
    draft_version = draft_version + 1,
    published_draft_version = draft_version + 1,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND draft_version = sqlc.arg('expected_version')
RETURNING *;

-- name: UpdateModelRouteGroupsDraftBatch :many
WITH req AS (
    SELECT
        unnest(sqlc.arg('ids')::text[]) AS id,
        unnest(sqlc.arg('expected_versions')::bigint[]) AS expected_version,
        unnest(sqlc.arg('version_deltas')::integer[]) AS version_delta,
        unnest(sqlc.arg('set_strategies')::boolean[]) AS set_strategy,
        unnest(sqlc.arg('strategies')::text[]) AS strategy,
        unnest(sqlc.arg('set_statuses')::boolean[]) AS set_status,
        unnest(sqlc.arg('statuses')::text[]) AS status,
        unnest(sqlc.arg('set_manual_member_refs')::boolean[]) AS set_manual_member_ref,
        unnest(sqlc.arg('manual_member_refs')::text[]) AS manual_member_ref,
        unnest(sqlc.arg('set_allowed_project_ids')::boolean[]) AS set_allowed_project_ids,
        unnest(sqlc.arg('allowed_project_ids_json')::text[]) AS allowed_project_ids_json,
        unnest(sqlc.arg('set_content_routings')::boolean[]) AS set_content_routing,
        unnest(sqlc.arg('content_routings')::text[]) AS content_routing,
        unnest(sqlc.arg('keep_published_cleans')::boolean[]) AS keep_published_clean
)
UPDATE model_route_groups g
SET strategy = CASE WHEN req.set_strategy THEN req.strategy ELSE g.strategy END,
    status = CASE WHEN req.set_status THEN req.status ELSE g.status END,
    manual_member_ref = CASE WHEN req.set_manual_member_ref THEN req.manual_member_ref ELSE g.manual_member_ref END,
    allowed_project_ids = CASE
        WHEN req.set_allowed_project_ids THEN ARRAY(SELECT jsonb_array_elements_text(req.allowed_project_ids_json::jsonb))
        ELSE g.allowed_project_ids
    END,
    content_routing = CASE WHEN req.set_content_routing THEN req.content_routing::jsonb ELSE g.content_routing END,
    draft_version = g.draft_version + req.version_delta,
    published_draft_version = CASE
        WHEN req.keep_published_clean
             AND g.published_revision_id IS NOT NULL
             AND g.published_draft_version = g.draft_version
        THEN g.draft_version + req.version_delta
        ELSE g.published_draft_version
    END,
    updated_at = now()
FROM req
WHERE g.tenant_id = sqlc.arg('tenant_id')
  AND g.id = req.id
  AND g.draft_version = req.expected_version
RETURNING g.*;

-- name: PublishModelRouteGroupsBatch :many
WITH req AS (
    SELECT
        unnest(sqlc.arg('ids')::text[]) AS id,
        unnest(sqlc.arg('expected_versions')::bigint[]) AS expected_version,
        unnest(sqlc.arg('revision_ids')::text[]) AS revision_id
)
UPDATE model_route_groups g
SET published_revision_id = req.revision_id,
    published_at = sqlc.arg('published_at')::timestamptz,
    status = 'published',
    draft_version = g.draft_version + 1,
    published_draft_version = g.draft_version + 1,
    updated_at = now()
FROM req
WHERE g.tenant_id = sqlc.arg('tenant_id')
  AND g.id = req.id
  AND g.draft_version = req.expected_version
RETURNING g.*;

-- name: DeleteModelRouteGroup :execrows
DELETE FROM model_route_groups WHERE tenant_id = $1 AND id = $2;

-- name: ListModelRouteMembers :many
SELECT * FROM model_route_members WHERE tenant_id = $1 AND route_group_id = $2 ORDER BY priority;

-- name: ListModelRouteMembersByGroups :many
SELECT * FROM model_route_members
WHERE tenant_id = sqlc.arg('tenant_id')
  AND route_group_id = ANY(sqlc.arg('route_group_ids')::text[])
ORDER BY route_group_id, priority;

-- name: ListAllModelRouteMembers :many
SELECT * FROM model_route_members
WHERE tenant_id = $1
ORDER BY route_group_id, priority;

-- name: DeleteModelRouteMembers :exec
DELETE FROM model_route_members WHERE tenant_id = $1 AND route_group_id = $2;

-- name: DeleteModelRouteMembersByGroups :exec
DELETE FROM model_route_members
WHERE tenant_id = sqlc.arg('tenant_id')
  AND route_group_id = ANY(sqlc.arg('route_group_ids')::text[]);

-- name: CreateModelRouteMember :exec
INSERT INTO model_route_members (id, tenant_id, route_group_id, provider_id, backend_model, backend_route_ref, protocol,
                                 priority, weight, enabled, reasoning_effort)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: CreateModelRouteMembersBatch :exec
INSERT INTO model_route_members (
    id, tenant_id, route_group_id, provider_id, backend_model, backend_route_ref, protocol,
    priority, weight, enabled, reasoning_effort
)
SELECT
    unnest(sqlc.arg('ids')::text[]),
    sqlc.arg('tenant_id'),
    sqlc.arg('route_group_id'),
    unnest(sqlc.arg('provider_ids')::text[]),
    unnest(sqlc.arg('backend_models')::text[]),
    unnest(sqlc.arg('backend_route_refs')::text[]),
    unnest(sqlc.arg('protocols')::text[]),
    unnest(sqlc.arg('priorities')::integer[]),
    unnest(sqlc.arg('weights')::integer[]),
    unnest(sqlc.arg('enableds')::boolean[]),
    unnest(sqlc.arg('reasoning_efforts')::text[]);

-- name: CreateModelRouteMembersMultiGroupBatch :exec
INSERT INTO model_route_members (
    id, tenant_id, route_group_id, provider_id, backend_model, backend_route_ref, protocol,
    priority, weight, enabled, reasoning_effort
)
SELECT
    unnest(sqlc.arg('ids')::text[]),
    sqlc.arg('tenant_id')::text,
    unnest(sqlc.arg('route_group_ids')::text[]),
    unnest(sqlc.arg('provider_ids')::text[]),
    unnest(sqlc.arg('backend_models')::text[]),
    unnest(sqlc.arg('backend_route_refs')::text[]),
    unnest(sqlc.arg('protocols')::text[]),
    unnest(sqlc.arg('priorities')::integer[]),
    unnest(sqlc.arg('weights')::integer[]),
    unnest(sqlc.arg('enableds')::boolean[]),
    unnest(sqlc.arg('reasoning_efforts')::text[]);

-- name: NextModelRouteRevisionNo :one
SELECT (coalesce(max(revision_no), 0) + 1)::integer FROM model_route_revisions WHERE tenant_id = $1 AND route_group_id = $2;

-- name: NextModelRouteRevisionNosByGroups :many
SELECT route_group_id, (coalesce(max(revision_no), 0) + 1)::integer AS next_revision_no
FROM model_route_revisions
WHERE tenant_id = sqlc.arg('tenant_id')
  AND route_group_id = ANY(sqlc.arg('route_group_ids')::text[])
GROUP BY route_group_id;

-- name: CreateModelRouteRevision :one
INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot,
                                   published_by, published_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: CreateModelRouteRevisionsBatch :exec
INSERT INTO model_route_revisions (
    id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot,
    published_by, published_at
)
SELECT
    unnest(sqlc.arg('ids')::text[]),
    sqlc.arg('tenant_id')::text,
    unnest(sqlc.arg('route_group_ids')::text[]),
    unnest(sqlc.arg('revision_nos')::integer[]),
    unnest(sqlc.arg('strategy_snapshots')::text[])::jsonb,
    unnest(sqlc.arg('members_snapshots')::text[])::jsonb,
    sqlc.narg('published_by')::text,
    sqlc.arg('published_at')::timestamptz;

-- name: ListModelRouteRevisions :many
SELECT * FROM model_route_revisions
WHERE tenant_id = sqlc.arg('tenant_id') AND route_group_id = sqlc.arg('route_group_id')
  AND (sqlc.narg('before_revision_no')::integer IS NULL OR revision_no < sqlc.narg('before_revision_no')::integer)
ORDER BY revision_no DESC LIMIT sqlc.arg('page_limit');

-- name: GetModelRouteRevision :one
SELECT * FROM model_route_revisions WHERE tenant_id = $1 AND route_group_id = $2 AND id = $3;

-- name: ListModelRouteRevisionsByIDs :many
SELECT * FROM model_route_revisions
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListPublishedModelRouteRevisions :many
SELECT r.* FROM model_route_revisions r
JOIN model_route_groups g ON g.tenant_id = r.tenant_id AND g.published_revision_id = r.id
WHERE g.tenant_id = $1 AND g.status = 'published';

-- name: GetPublishedModelRoute :one
SELECT g.id AS route_group_id, g.allowed_project_ids, g.pii_masking_override, r.id AS revision_id, r.strategy_snapshot, r.members_snapshot
FROM model_route_groups g
JOIN model_route_revisions r ON r.tenant_id = g.tenant_id AND r.id = g.published_revision_id
WHERE g.tenant_id = sqlc.arg('tenant_id') AND g.model_slug = sqlc.arg('model_slug') AND g.status = 'published';

-- name: ListModelRouteProviders :many
SELECT p.id, p.name, p.plugin_key, p.provider_kind, p.conversion, p.upstream_provider, p.upstream_base_url, p.upstream_config,
       p.base_api, p.chat_base_url, p.responses_base_url, p.anthropic_base_url, p.gemini_base_url, p.models_url, p.auth_header, p.fetch_models,
       p.inference_base_url, p.status, p.updated_at, p.price_rate, p.count_free, p.use_first, p.no_stand_in,
       p.allowed_project_ids, p.effort_rounding, p.single_upstream_account, p.management_scope, p.management_result,
       (p.dedicated_attested_at IS NOT NULL)::boolean AS dedicated_attested,
       coalesce((SELECT g.allow_dedicated_management FROM model_gateway_plugins g WHERE g.plugin_key = p.plugin_key), false)::boolean AS dedicated_allowed
FROM model_gateway_providers p
WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = ANY(sqlc.arg('provider_ids')::text[]);

-- name: ListModelRouteCatalogEntries :many
SELECT id, provider_id, backend_model, backend_route_ref, protocols, context_tokens, price_snapshot
FROM model_catalog_entries
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = ANY(sqlc.arg('provider_ids')::text[]) AND enabled;

-- name: ListEnabledCatalogEntriesForAutoGroups :many
SELECT e.id, e.provider_id, e.backend_model, e.backend_route_ref, e.model_slug, e.display_name, e.protocols,
       p.name AS provider_name, p.provider_kind, p.plugin_key, p.upstream_provider, p.upstream_base_url,
       p.upstream_config, p.base_api, p.chat_base_url, p.responses_base_url, p.anthropic_base_url, p.gemini_base_url, p.models_url, p.auth_header,
       p.inference_base_url, p.allowed_project_ids
FROM model_catalog_entries e
JOIN model_gateway_providers p ON p.tenant_id = e.tenant_id AND p.id = e.provider_id
WHERE e.tenant_id = sqlc.arg('tenant_id')
  AND e.enabled
  AND p.status = 'active'
  AND (
    p.provider_kind = 'external_connector'
    OR EXISTS (
      SELECT 1 FROM model_gateway_accounts a
      WHERE a.tenant_id = p.tenant_id AND a.provider_id = p.id
        AND a.status = 'active' AND a.secret_id IS NOT NULL
    )
  )
ORDER BY p.created_at, p.id, e.backend_model;

-- name: ListModelRouteAccounts :many
SELECT id, provider_id, auth_kind, external_account_ref, plan_type, quota_snapshot, token_version, token_expires_at, max_concurrency, max_rpm
FROM model_gateway_accounts
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = ANY(sqlc.arg('provider_ids')::text[])
  AND status = 'active' AND secret_id IS NOT NULL
ORDER BY provider_id, created_at, id;

-- name: ListModelRouteAccountsForHealth :many
SELECT id, provider_id, account_label, auth_kind, plan_type, quota_snapshot, token_expires_at, last_error_code, status, (secret_id IS NOT NULL)::boolean AS has_credential, max_concurrency, max_rpm
FROM model_gateway_accounts
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = ANY(sqlc.arg('provider_ids')::text[])
ORDER BY provider_id, created_at, id;

-- name: GetModelGatewayAccountCredential :one
SELECT s.id AS secret_id, s.value_enc, s.bound_destination, s.aad_version, s.updated_at AS secret_updated_at, p.updated_at, a.auth_kind, a.external_account_ref, a.token_version, a.token_expires_at, p.upstream_provider
FROM model_gateway_accounts a
JOIN model_gateway_providers p ON p.tenant_id = a.tenant_id AND p.id = a.provider_id
JOIN secrets s ON s.tenant_id = a.tenant_id AND s.id = a.secret_id
WHERE a.tenant_id = sqlc.arg('tenant_id') AND a.provider_id = sqlc.arg('provider_id') AND a.id = sqlc.arg('account_id')
  AND a.status = 'active' AND p.status = 'active' AND s.purpose IN ('upstream_credential', 'upstream_oauth');

-- name: GetModelGatewayConnectionCredential :one
SELECT s.id AS secret_id, s.value_enc, s.bound_destination, s.aad_version, p.updated_at
FROM model_gateway_providers p
JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.inference_secret_id
WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('provider_id')
  AND p.provider_kind = 'external_connector' AND p.status = 'active' AND s.purpose = 'backend_inference';

-- name: GetModelGatewayManagementCredential :one
SELECT s.id AS secret_id, s.value_enc, s.bound_destination, s.aad_version, p.management_base_url, p.external_scope_ref
FROM model_gateway_providers p
JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.management_secret_id
WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('provider_id')
  AND p.provider_kind = 'external_connector' AND p.status = 'active' AND s.purpose = 'backend_management';

-- name: GetModelGatewayCleanupCredential :one
-- 允许停用状态：供删除连接前清理托管 Key 使用（停用先于清理）。
SELECT s.id AS secret_id, s.value_enc, s.bound_destination, s.aad_version, p.management_base_url, p.external_scope_ref
FROM model_gateway_providers p
JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.management_secret_id
WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('provider_id')
  AND p.provider_kind = 'external_connector' AND s.purpose = 'backend_management';
