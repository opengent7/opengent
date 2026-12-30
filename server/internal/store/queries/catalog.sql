-- name: ListAgentDefinitions :many
SELECT * FROM agent_definitions ORDER BY key;

-- name: GetAgentDefinition :one
SELECT * FROM agent_definitions WHERE id = $1 OR key = $1;

-- name: GetAgentDefinitionForUpdate :one
SELECT * FROM agent_definitions WHERE id = $1 OR key = $1 FOR UPDATE;

-- name: UpdateAgentDefinition :one
UPDATE agent_definitions
SET display_name = coalesce(sqlc.narg('display_name'), display_name),
    enabled_by_default = coalesce(sqlc.narg('enabled_by_default'), enabled_by_default),
    version_policy = coalesce(sqlc.narg('version_policy'), version_policy),
    updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ListAgentVersions :many
SELECT * FROM agent_versions WHERE agent_id = $1 ORDER BY created_at DESC, id DESC;

-- name: GetAgentVersion :one
SELECT * FROM agent_versions WHERE agent_id = $1 AND version = $2 FOR UPDATE;

-- name: CreateAgentVersion :one
INSERT INTO agent_versions (id, agent_id, version, compatible_runtime, packages, upstream_published_at)
VALUES ($1, $2, $3, $4, $5, sqlc.narg('upstream_published_at'))
RETURNING *;

-- name: CreateAgentVersionIfNotExists :one
INSERT INTO agent_versions (id, agent_id, version, compatible_runtime, packages, upstream_published_at)
VALUES ($1, $2, $3, $4, $5, sqlc.narg('upstream_published_at'))
ON CONFLICT (agent_id, version) DO NOTHING
RETURNING *;

-- name: CreateAgentVersionsBatchIfNotExists :many
INSERT INTO agent_versions (id, agent_id, version, compatible_runtime, packages, upstream_published_at)
SELECT unnest(sqlc.arg('ids')::text[]),
       sqlc.arg('agent_id')::text,
       unnest(sqlc.arg('versions')::text[]),
       '',
       unnest(sqlc.arg('packages')::text[])::jsonb,
       unnest(sqlc.arg('upstream_published_ats')::timestamptz[])
ON CONFLICT (agent_id, version) DO NOTHING
RETURNING *;

-- name: UpdateAgentVersionStatus :one
UPDATE agent_versions
SET status = sqlc.arg('status'), channel = sqlc.narg('channel'), blocked_reason = sqlc.arg('blocked_reason'),
    released_at = coalesce(released_at, sqlc.narg('released_at')), updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: PublishAgentVersionsBatch :many
UPDATE agent_versions
SET status = sqlc.arg('status'),
    channel = sqlc.narg('channel'),
    released_at = coalesce(released_at, sqlc.narg('released_at')),
    updated_at = now()
WHERE agent_id = sqlc.arg('agent_id')
  AND id = ANY(sqlc.arg('ids')::text[])
RETURNING *;

-- name: ListRuntimeVersions :many
SELECT * FROM runtime_versions ORDER BY created_at DESC, id DESC;

-- name: GetRuntimeVersion :one
SELECT * FROM runtime_versions WHERE version = $1 OR id = $1
ORDER BY (id = $1) DESC LIMIT 1 FOR UPDATE;

-- name: LockRuntimeVersionByID :one
SELECT * FROM runtime_versions WHERE id = $1 FOR UPDATE;

-- name: GetRuntimeVersionForShare :one
SELECT * FROM runtime_versions WHERE id = $1 FOR SHARE;

-- name: LockRuntimeImageRef :exec
-- 按镜像摘要串行化自动登记，避免多副本启动或并发请求竞争导致重复插入或误报冲突。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.runtime_image:' || sqlc.arg('image_ref')::text, 0));

-- name: GetRuntimeVersionByImageRef :one
SELECT * FROM runtime_versions WHERE image_ref = $1 ORDER BY created_at ASC, id ASC LIMIT 1 FOR UPDATE;

-- name: ListRuntimeRegistrationCandidates :many
SELECT * FROM runtime_versions
WHERE image_ref = sqlc.arg('image_ref')
ORDER BY (version = sqlc.arg('alias')::text) DESC, created_at, id
LIMIT 2 FOR UPDATE;

-- name: GetDefaultRuntimeVersion :one
SELECT * FROM runtime_versions WHERE is_default;

-- name: CreateRuntimeVersion :one
INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, min_client_version, agent_constraints, features, installed_clis, manifest_source, cli_order)
VALUES ($1, $2, $3, $4, $5, $6, $7, sqlc.arg('features')::text[], sqlc.arg('installed_clis')::jsonb, sqlc.arg('manifest_source'), COALESCE(sqlc.arg('cli_order')::text[], '{}'::text[]))
RETURNING *;

-- name: GetRuntimeVersionVariant :one
SELECT * FROM runtime_version_variants
WHERE runtime_version_id = $1 AND variant_key = $2 AND platform = $3;

-- name: ListRuntimeVersionVariants :many
SELECT * FROM runtime_version_variants
WHERE runtime_version_id = $1
ORDER BY variant_key, platform;

-- name: UpsertRuntimeVersionVariant :one
INSERT INTO runtime_version_variants (runtime_version_id, variant_key, platform, image_ref, installed_clis, features)
VALUES ($1, $2, $3, $4, sqlc.arg('installed_clis')::jsonb, COALESCE(sqlc.arg('features')::text[], '{}'::text[]))
ON CONFLICT (runtime_version_id, variant_key, platform) DO UPDATE
SET image_ref = EXCLUDED.image_ref,
    installed_clis = EXCLUDED.installed_clis,
    features = EXCLUDED.features,
    updated_at = now()
RETURNING *;

-- name: UpdateRuntimeVersionStatus :one
UPDATE runtime_versions SET status = $2, blocked_reason = $3, updated_at = now() WHERE id = $1 RETURNING *;

-- name: ClearDefaultRuntimeVersion :exec
UPDATE runtime_versions SET is_default = false, updated_at = now() WHERE is_default;

-- name: SetDefaultRuntimeVersion :one
UPDATE runtime_versions SET is_default = true, updated_at = now() WHERE id = $1 RETURNING *;

-- name: GetRuntimeVersionFeatures :one
SELECT features FROM runtime_versions WHERE id = $1;

-- name: SetRuntimeVersionT3Metadata :one
UPDATE runtime_versions
SET settings_defaults_digest = CASE
        WHEN sqlc.arg('settings_defaults_digest')::text <> '' THEN sqlc.arg('settings_defaults_digest')::text
        ELSE settings_defaults_digest
    END,
    t3_v2_migrations = coalesce(sqlc.narg('t3_v2_migrations')::jsonb, t3_v2_migrations),
    controlled_access_v2 = controlled_access_v2 OR sqlc.arg('controlled_access_v2')::boolean,
    updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ListAllAgentVersions :many
SELECT * FROM agent_versions ORDER BY created_at DESC, id DESC;

-- name: ListTenantAgents :many
SELECT * FROM tenant_agents WHERE tenant_id = $1 ORDER BY agent_id;

-- name: GetTenantAgent :one
SELECT * FROM tenant_agents WHERE tenant_id = $1 AND agent_id = $2 FOR UPDATE;

-- name: UpsertTenantAgent :one
INSERT INTO tenant_agents (tenant_id, agent_id, enabled, pinned_version_id, updated_by, channel, version_range, upgrade_policy)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (tenant_id, agent_id) DO UPDATE
SET enabled = EXCLUDED.enabled, pinned_version_id = EXCLUDED.pinned_version_id, channel = EXCLUDED.channel,
    version_range = EXCLUDED.version_range, upgrade_policy = EXCLUDED.upgrade_policy,
    updated_by = EXCLUDED.updated_by, updated_at = now()
RETURNING *;

-- name: ListTenantAgentConfigsForPreview :many
-- scope: platform 跨租户只读预览指定 Agent 的版本解析结果（超级管理员）。
SELECT t.id AS tenant_id,
       t.slug AS tenant_slug,
       t.name AS tenant_name,
       t.agent_package_policy AS tenant_package_policy,
       coalesce(ta.enabled, false)::boolean AS configured_enabled,
       (ta.agent_id IS NOT NULL)::boolean AS configured,
       coalesce(ta.channel, 'stable')::text AS channel,
       ta.pinned_version_id,
       coalesce(ta.version_range, '')::text AS version_range,
       coalesce(ta.upgrade_policy, 'keep')::text AS upgrade_policy
FROM tenants t
LEFT JOIN tenant_agents ta ON ta.tenant_id = t.id AND ta.agent_id = sqlc.arg('agent_id')
WHERE NOT t.system AND t.status = 'active'
ORDER BY t.slug
LIMIT sqlc.arg('page_limit');

-- name: ListTenantModelProviderTypes :many
SELECT DISTINCT type FROM model_providers WHERE tenant_id = $1 ORDER BY type;

-- name: ApplyRuntimeMetadataEvidence :one
-- 同摘要加锁校验后仅补齐未知值，按读取时的代次提交证据。
UPDATE runtime_versions SET
    manifest_version = sqlc.arg('manifest_version'),
    metadata_sources = sqlc.arg('metadata_sources'),
    controlled_access_v2_known = sqlc.arg('controlled_access_v2_known'),
    controlled_access_v2 = sqlc.arg('controlled_access_v2'),
    installed_clis_known = sqlc.arg('installed_clis_known'),
    installed_clis = sqlc.arg('installed_clis')::jsonb,
    cli_order = sqlc.arg('cli_order')::text[],
    settings_defaults_digest = sqlc.arg('settings_defaults_digest'),
    t3_v2_migrations = sqlc.narg('t3_v2_migrations')::jsonb,
    features = sqlc.arg('features')::text[],
    min_client_version = sqlc.arg('min_client_version'),
    t3_version = sqlc.arg('t3_version'),
    runtime_agent_version = sqlc.arg('runtime_agent_version'),
    metadata_revision = metadata_revision + 1, updated_at = now()
WHERE id = sqlc.arg('id') AND image_ref = sqlc.arg('image_ref')
  AND metadata_revision = sqlc.arg('metadata_revision')
RETURNING *;
