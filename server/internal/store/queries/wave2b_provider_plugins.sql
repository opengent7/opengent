-- name: ListTenantProviderPlugins :many
SELECT id, tenant_id, spec, package_name, resolved_version, package_digest,
       provider_id, display_name, website, default_npm, default_api_url,
       status, last_error, auth_methods, plugin_options_schema, plugin_options,
       discovered_models, capabilities, installed_at, synced_at, updated_at
FROM model_gateway_provider_plugins
WHERE tenant_id = $1
ORDER BY installed_at DESC, id DESC;

-- name: GetTenantProviderPlugin :one
SELECT id, tenant_id, spec, package_name, resolved_version, package_digest,
       provider_id, display_name, website, default_npm, default_api_url,
       status, last_error, auth_methods, plugin_options_schema, plugin_options,
       discovered_models, capabilities, installed_at, synced_at, updated_at
FROM model_gateway_provider_plugins
WHERE tenant_id = $1 AND id = $2;

-- name: ListTenantProviderPluginsByIDs :many
SELECT id, tenant_id, spec, package_name, resolved_version, package_digest,
       provider_id, display_name, website, default_npm, default_api_url,
       status, last_error, auth_methods, plugin_options_schema, plugin_options,
       discovered_models, capabilities, installed_at, synced_at, updated_at
FROM model_gateway_provider_plugins
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: GetTenantProviderPluginBySpec :one
SELECT id, tenant_id, spec, package_name, resolved_version, package_digest,
       provider_id, display_name, website, default_npm, default_api_url,
       status, last_error, auth_methods, plugin_options_schema, plugin_options,
       discovered_models, capabilities, installed_at, synced_at, updated_at
FROM model_gateway_provider_plugins
WHERE tenant_id = $1 AND spec = $2;

-- name: CreateTenantProviderPlugin :one
INSERT INTO model_gateway_provider_plugins (
    id, tenant_id, spec, package_name, resolved_version, package_digest,
    provider_id, display_name, website, default_npm, default_api_url,
    status, last_error, auth_methods, plugin_options_schema, plugin_options,
    discovered_models, capabilities, synced_at
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10, $11,
    $12, $13, $14, $15, $16,
    $17, $18, $19
)
RETURNING id, tenant_id, spec, package_name, resolved_version, package_digest,
          provider_id, display_name, website, default_npm, default_api_url,
          status, last_error, auth_methods, plugin_options_schema, plugin_options,
          discovered_models, capabilities, installed_at, synced_at, updated_at;

-- name: UpdateTenantProviderPluginSync :one
UPDATE model_gateway_provider_plugins
SET package_name = $3,
    resolved_version = $4,
    package_digest = $5,
    provider_id = $6,
    display_name = $7,
    website = $8,
    default_npm = $9,
    default_api_url = $10,
    status = $11,
    last_error = $12,
    auth_methods = $13,
    plugin_options_schema = $14,
    discovered_models = $15,
    capabilities = $16,
    synced_at = $17,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, spec, package_name, resolved_version, package_digest,
          provider_id, display_name, website, default_npm, default_api_url,
          status, last_error, auth_methods, plugin_options_schema, plugin_options,
          discovered_models, capabilities, installed_at, synced_at, updated_at;

-- name: UpdateTenantProviderPluginConfig :one
UPDATE model_gateway_provider_plugins
SET status = $3,
    plugin_options = $4,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, spec, package_name, resolved_version, package_digest,
          provider_id, display_name, website, default_npm, default_api_url,
          status, last_error, auth_methods, plugin_options_schema, plugin_options,
          discovered_models, capabilities, installed_at, synced_at, updated_at;

-- name: DeleteTenantProviderPlugin :execrows
DELETE FROM model_gateway_provider_plugins
WHERE tenant_id = $1 AND id = $2;

-- name: CountProvidersUsingMagpiePlugin :one
SELECT count(*)::bigint
FROM model_gateway_providers
WHERE tenant_id = sqlc.arg('tenant_id')
  AND upstream_provider = 'magpie_plugin'
  AND upstream_config->>'plugin_id' = sqlc.arg('plugin_id')::text;

-- name: ListProvidersUsingMagpiePlugin :many
SELECT *
FROM model_gateway_providers
WHERE tenant_id = sqlc.arg('tenant_id')
  AND upstream_provider = 'magpie_plugin'
  AND upstream_config->>'plugin_id' = sqlc.arg('plugin_id')::text
ORDER BY id
FOR UPDATE;

-- name: ListAllInstalledProviderPlugins :many
-- scope: platform 平台关闭社区订阅插件委托或调整白名单时跨租户扫描已安装插件并在同事务内禁用及清除 OAuth 凭据。
SELECT id, tenant_id, spec, package_name, resolved_version, package_digest,
       provider_id, display_name, website, default_npm, default_api_url,
       status, last_error, auth_methods, plugin_options_schema, plugin_options,
       discovered_models, capabilities, installed_at, synced_at, updated_at
FROM model_gateway_provider_plugins
ORDER BY tenant_id, id
FOR UPDATE;

-- name: DisableTenantProviderPlugin :execrows
UPDATE model_gateway_provider_plugins
SET status = 'disabled',
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status <> 'disabled';

-- name: DisableModelGatewayProviderByPlugin :execrows
UPDATE model_gateway_providers
SET status = 'disabled',
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND upstream_provider = 'magpie_plugin'
  AND upstream_config->>'plugin_id' = sqlc.arg('plugin_id')::text
  AND status <> 'disabled';

-- name: DeleteOAuthAccountsForMagpiePluginReturningSecrets :many
DELETE FROM model_gateway_accounts a
USING model_gateway_providers p
WHERE a.tenant_id = sqlc.arg('tenant_id')
  AND p.tenant_id = a.tenant_id
  AND p.id = a.provider_id
  AND p.upstream_provider = 'magpie_plugin'
  AND p.upstream_config->>'plugin_id' = sqlc.arg('plugin_id')::text
  AND a.auth_kind = 'oauth_subscription'
RETURNING a.id, coalesce(a.secret_id, '')::text AS secret_id;
