-- 公网中继的平台设置与证书续期申请（D-080；确认事项 34/53、49、54 的管理员开关）。

-- name: GetRelaySettings :one
SELECT relay FROM platform_settings WHERE id = 'default';

-- name: SetRelaySettings :one
-- 整体替换中继设置（domain.RelaySettings 校验后写入）。
UPDATE platform_settings SET relay = $1, updated_at = now() WHERE id = 'default' RETURNING relay;

-- name: TenantAllowsRelay :one
-- 租户的套餐是否允许选择公网中继（platform_entry_chooser = by_plan 时使用）。
SELECT p.allow_relay FROM tenants t JOIN plans p ON p.id = t.plan_id WHERE t.id = $1;

-- name: UpsertRelayCertRenewal :one
-- 登记中继的续期请求（cert_renewal = manual）：没有未结束的申请时新建 pending；已有时累计请求次数。中继的私钥（SPKI）变化时
-- 已有的批准作废，回到 pending，请求次数从 1 重新计（service 据此写一条新的申请审计）。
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
-- 中继证书已签发（在线续期或 opengent-server relay sign）：结束该中继未结束的申请。
UPDATE relay_cert_renewals
SET status = 'issued', issued_serial = sqlc.arg('issued_serial'), issued_not_after = sqlc.arg('issued_not_after'), updated_at = now()
WHERE relay_name = sqlc.arg('relay_name') AND status IN ('pending', 'approved');

-- name: ListRelayCertRenewals :many
-- 续期申请（新的在前）；open_only 只列出未结束的申请。
SELECT * FROM relay_cert_renewals
WHERE (NOT sqlc.arg('open_only')::boolean OR status IN ('pending', 'approved'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: DecideRelayCertRenewal :one
-- 超级管理员批准或驳回待确认的申请；不是 pending 时没有行。
UPDATE relay_cert_renewals
SET status = sqlc.arg('status'), decided_by = sqlc.arg('decided_by'), decided_at = sqlc.arg('decided_at'), updated_at = now()
WHERE id = sqlc.arg('id') AND status = 'pending'
RETURNING *;

-- name: GetRelayCertRenewal :one
SELECT * FROM relay_cert_renewals WHERE id = $1;
