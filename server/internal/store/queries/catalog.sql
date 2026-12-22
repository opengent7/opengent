-- name: ListAgentDefinitions :many
SELECT * FROM agent_definitions ORDER BY key;

-- name: GetAgentDefinition :one
SELECT * FROM agent_definitions WHERE id = $1 OR key = $1;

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

-- name: UpdateAgentVersionStatus :one
UPDATE agent_versions
SET status = sqlc.arg('status'), channel = sqlc.narg('channel'), blocked_reason = sqlc.arg('blocked_reason'),
    released_at = coalesce(released_at, sqlc.narg('released_at')), updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ListRuntimeVersions :many
SELECT * FROM runtime_versions ORDER BY created_at DESC, id DESC;

-- name: GetRuntimeVersion :one
SELECT * FROM runtime_versions WHERE version = $1 OR id = $1 FOR UPDATE;

-- name: LockRuntimeImageRef :exec
-- 按镜像摘要串行化自动登记，避免多副本启动或并发请求竞争导致重复插入或误报冲突。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.runtime_image:' || sqlc.arg('image_ref')::text, 0));

-- name: GetRuntimeVersionByImageRef :one
SELECT * FROM runtime_versions WHERE image_ref = $1 ORDER BY created_at ASC, id ASC LIMIT 1;

-- name: GetDefaultRuntimeVersion :one
SELECT * FROM runtime_versions WHERE is_default;

-- name: CreateRuntimeVersion :one
INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, min_client_version, agent_constraints, features, installed_clis, manifest_source, cli_order)
VALUES ($1, $2, $3, $4, $5, $6, $7, sqlc.arg('features')::text[], sqlc.arg('installed_clis')::jsonb, sqlc.arg('manifest_source'), COALESCE(sqlc.arg('cli_order')::text[], '{}'::text[]))
RETURNING *;

-- name: BackfillRuntimeVersionManifestMetadata :one
-- 仅在同 digest 已有记录缺失 installed_clis 或 cli_order 时安全补齐元数据，不覆盖已有非空字段或变更状态。
UPDATE runtime_versions
SET installed_clis = CASE
        WHEN installed_clis = '{}'::jsonb AND sqlc.arg('installed_clis')::jsonb <> '{}'::jsonb
        THEN sqlc.arg('installed_clis')::jsonb
        ELSE installed_clis
    END,
    cli_order = CASE
        WHEN COALESCE(array_length(cli_order, 1), 0) = 0 AND COALESCE(array_length(sqlc.arg('cli_order')::text[], 1), 0) > 0
        THEN sqlc.arg('cli_order')::text[]
        ELSE cli_order
    END,
    updated_at = now()
WHERE id = sqlc.arg('id')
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
