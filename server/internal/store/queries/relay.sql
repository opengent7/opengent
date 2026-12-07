-- name: GetRelaySettings :one
SELECT relay FROM platform_settings WHERE id = 'default';

-- name: SetRelaySettings :one
UPDATE platform_settings SET relay = $1, updated_at = now() WHERE id = 'default' RETURNING relay;

-- name: TenantAllowsRelay :one
SELECT p.allow_relay FROM tenants t JOIN plans p ON p.id = t.plan_id WHERE t.id = $1;

-- name: UpsertRelayCertRenewal :one
-- SPKI 变化时作废已有批准并重置为 pending（request_count = 1），供调用方记新申请审计。
INSERT INTO relay_cert_renewals (id, relay_name, spki_sha256, current_not_after, last_requested_at, requested_by)
VALUES (sqlc.arg('id'), sqlc.arg('relay_name'), sqlc.arg('spki_sha256'), sqlc.narg('current_not_after'), sqlc.arg('requested_at'),
        sqlc.arg('requested_by'))
ON CONFLICT (relay_name) WHERE status IN ('pending', 'approved') DO UPDATE
SET request_count = CASE WHEN relay_cert_renewals.spki_sha256 = excluded.spki_sha256 THEN relay_cert_renewals.request_count + 1 ELSE 1 END,
    last_requested_at = excluded.last_requested_at,
    requested_by = excluded.requested_by,
    current_not_after = coalesce(excluded.current_not_after, relay_cert_renewals.current_not_after),
    status = CASE WHEN relay_cert_renewals.spki_sha256 = excluded.spki_sha256 THEN relay_cert_renewals.status ELSE 'pending' END,
    decided_by = CASE WHEN relay_cert_renewals.spki_sha256 = excluded.spki_sha256 THEN relay_cert_renewals.decided_by END,
    decided_at = CASE WHEN relay_cert_renewals.spki_sha256 = excluded.spki_sha256 THEN relay_cert_renewals.decided_at END,
    spki_sha256 = excluded.spki_sha256,
    updated_at = now()
RETURNING *;

-- name: CloseRelayCertRenewals :execrows
UPDATE relay_cert_renewals
SET status = 'issued', issued_serial = sqlc.arg('issued_serial'), issued_not_after = sqlc.arg('issued_not_after'), updated_at = now()
WHERE relay_name = sqlc.arg('relay_name') AND status IN ('pending', 'approved');

-- name: ListRelayCertRenewals :many
SELECT * FROM relay_cert_renewals
WHERE (NOT sqlc.arg('open_only')::boolean OR status IN ('pending', 'approved'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: DecideRelayCertRenewal :one
UPDATE relay_cert_renewals
SET status = sqlc.arg('status'), decided_by = sqlc.arg('decided_by'), decided_at = sqlc.arg('decided_at'), updated_at = now()
WHERE id = sqlc.arg('id') AND status = 'pending'
RETURNING *;

-- name: GetRelayCertRenewal :one
SELECT * FROM relay_cert_renewals WHERE id = $1;
