-- name: ListTenantProviders :many
SELECT tenant_id, driver, acp_key, enabled, route_protocol_override, default_model, config_overrides, updated_by, updated_at
  FROM tenant_providers
 WHERE tenant_id = $1
 ORDER BY driver, acp_key;

-- name: GetTenantProvider :one
SELECT tenant_id, driver, acp_key, enabled, route_protocol_override, default_model, config_overrides, updated_by, updated_at
  FROM tenant_providers
 WHERE tenant_id = $1 AND driver = $2 AND acp_key = $3;

-- name: UpsertTenantProvider :one
INSERT INTO tenant_providers (tenant_id, driver, acp_key, enabled, route_protocol_override, default_model, config_overrides, updated_by, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (tenant_id, driver, acp_key) DO UPDATE
   SET enabled = EXCLUDED.enabled,
       route_protocol_override = EXCLUDED.route_protocol_override,
       default_model = EXCLUDED.default_model,
       config_overrides = EXCLUDED.config_overrides,
       updated_by = EXCLUDED.updated_by,
       updated_at = now()
RETURNING tenant_id, driver, acp_key, enabled, route_protocol_override, default_model, config_overrides, updated_by, updated_at;
