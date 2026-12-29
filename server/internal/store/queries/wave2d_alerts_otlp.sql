-- name: CreateAlertChannel :one
INSERT INTO alert_channels (
    id, tenant_id, name, channel_type, enabled, events, config_enc, config_meta, created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING *;

-- name: ListAlertChannels :many
SELECT id, tenant_id, name, channel_type, enabled, events, config_meta, created_by, created_at, updated_at
FROM alert_channels
WHERE tenant_id = $1
ORDER BY created_at DESC, id DESC;

-- name: ListEnabledAlertChannelsForEvent :many
SELECT * FROM alert_channels
WHERE tenant_id = $1
  AND enabled = true
  AND (cardinality(events) = 0 OR $2::text = ANY(events))
ORDER BY id;

-- name: GetAlertChannel :one
SELECT * FROM alert_channels
WHERE tenant_id = $1 AND id = $2;

-- name: UpdateAlertChannel :one
UPDATE alert_channels
SET
    name = $3,
    enabled = $4,
    events = $5,
    config_enc = $6,
    config_meta = $7,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: DeleteAlertChannel :execrows
DELETE FROM alert_channels
WHERE tenant_id = $1 AND id = $2;

-- name: InsertAlertDelivery :one
INSERT INTO alert_deliveries (
    id, tenant_id, channel_id, event_type, status, status_code, error_class, attempt_count, delivered_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9
)
RETURNING *;

-- name: UpdateAlertDeliveryResult :exec
UPDATE alert_deliveries
SET
    status = $3,
    status_code = $4,
    error_class = $5,
    attempt_count = $6,
    delivered_at = $7
WHERE tenant_id = $1 AND id = $2;

-- name: ListAlertDeliveries :many
SELECT * FROM alert_deliveries
WHERE tenant_id = $1
  AND (sqlc.narg(channel_id)::text IS NULL OR channel_id = sqlc.narg(channel_id))
ORDER BY created_at DESC, id DESC
LIMIT $2;

-- name: PruneAlertDeliveries :execrows
-- scope: platform 定期清理超出保留期的告警投递历史记录（分批删除）。
DELETE FROM alert_deliveries
WHERE ctid IN (SELECT sub.ctid FROM alert_deliveries sub WHERE sub.created_at < $1 LIMIT 5000);

-- name: CreateTenantOTLPExporter :one
INSERT INTO tenant_otlp_exporters (
    id, tenant_id, name, endpoint, protocol, enabled, headers_enc, headers_meta,
    export_traces, export_metrics, include_bodies, created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
)
RETURNING *;

-- name: ListTenantOTLPExporters :many
SELECT id, tenant_id, name, endpoint, protocol, enabled, headers_meta, export_traces, export_metrics, include_bodies, created_by, created_at, updated_at
FROM tenant_otlp_exporters
WHERE tenant_id = $1
ORDER BY created_at DESC, id DESC;

-- name: ListEnabledTenantOTLPExporters :many
SELECT * FROM tenant_otlp_exporters
WHERE tenant_id = $1 AND enabled = true
ORDER BY id;

-- name: ListEnabledTenantOTLPExportersByTenants :many
SELECT
    e.id,
    e.tenant_id,
    e.endpoint,
    e.headers_enc,
    e.export_traces,
    e.export_metrics,
    e.include_bodies,
    t.security_policy AS tenant_security_policy
FROM tenant_otlp_exporters e
LEFT JOIN tenants t ON t.id = e.tenant_id
WHERE e.tenant_id = ANY($1::text[]) AND e.enabled = true
ORDER BY e.tenant_id, e.id;

-- name: GetTenantOTLPExporter :one
SELECT * FROM tenant_otlp_exporters
WHERE tenant_id = $1 AND id = $2;

-- name: UpdateTenantOTLPExporter :one
UPDATE tenant_otlp_exporters
SET
    name = $3,
    endpoint = $4,
    enabled = $5,
    headers_enc = $6,
    headers_meta = $7,
    export_traces = $8,
    export_metrics = $9,
    include_bodies = $10,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: DeleteTenantOTLPExporter :execrows
DELETE FROM tenant_otlp_exporters
WHERE tenant_id = $1 AND id = $2;
