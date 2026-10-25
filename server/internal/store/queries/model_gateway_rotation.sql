-- 托管轮换推理 Key（plan-model-gateway-plugins.md §6.1.1，PR E.7）：外部连接的异步操作与托管对象。所有查询都带 tenant_id。

-- name: CreateModelGatewayOperation :one
INSERT INTO model_gateway_operations (id, tenant_id, provider_id, type, requested_by)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('provider_id'), sqlc.arg('type'), sqlc.narg('requested_by'))
RETURNING *;

-- name: GetModelGatewayOperation :one
SELECT * FROM model_gateway_operations WHERE tenant_id = $1 AND id = $2;

-- name: GetActiveModelGatewayOperation :one
-- 连接进行中的操作（同一连接同时只有一个）。
SELECT * FROM model_gateway_operations WHERE tenant_id = $1 AND provider_id = $2 AND status IN ('pending', 'running');

-- name: ListModelGatewayProviderOperations :many
-- 连接的操作，最近的在前（游标：created_at、id）。
SELECT * FROM model_gateway_operations
WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = sqlc.arg('provider_id')
  AND (sqlc.narg('cursor_at')::timestamptz IS NULL OR (created_at, id) < (sqlc.narg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('row_limit');

-- name: StartModelGatewayOperation :one
-- pending → running（phase rotating）；已经开始或结束的操作不变（0 行）。
UPDATE model_gateway_operations
SET status = 'running', phase = 'rotating', started_at = sqlc.arg('started_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'pending'
RETURNING *;

-- name: FinishModelGatewayOperation :one
-- 结束操作（succeeded / failed），只改进行中的操作。
UPDATE model_gateway_operations
SET status = sqlc.arg('status'), phase = 'done', error_code = sqlc.arg('error_code'), warnings = sqlc.arg('warnings')::text[],
    finished_at = sqlc.arg('finished_at'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('pending', 'running')
RETURNING *;

-- name: ListModelGatewayManagedRefs :many
SELECT * FROM model_gateway_managed_refs WHERE tenant_id = $1 AND provider_id = $2 ORDER BY seq;

-- name: CreateModelGatewayManagedRef :one
-- 登记一个托管对象；序号由 NextModelGatewayManagedRefSeq 在同一事务中取得（同一连接同时只有一个进行中的操作，唯一约束兜底）。
INSERT INTO model_gateway_managed_refs (id, tenant_id, provider_id, kind, seq, origin, name, external_id, key_hash, status, operation_id)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('provider_id'), 'backend_token', sqlc.arg('seq'), sqlc.arg('origin'), sqlc.arg('name'),
        sqlc.arg('external_id'), sqlc.arg('key_hash'), sqlc.arg('status'), sqlc.arg('operation_id'))
RETURNING *;

-- name: NextModelGatewayManagedRefSeq :one
SELECT (coalesce(max(seq), 0) + 1)::integer FROM model_gateway_managed_refs WHERE tenant_id = $1 AND provider_id = $2;

-- name: UpdateModelGatewayManagedRef :execrows
UPDATE model_gateway_managed_refs
SET external_id = sqlc.arg('external_id'), key_hash = sqlc.arg('key_hash'), status = sqlc.arg('status'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetModelGatewayInferenceSecretVersion :one
-- 轮换开始时连接推理密钥的版本（密钥 ID 与最近一次修改的时间）：存入新 Key 时只在它没有变化时写入。
SELECT p.inference_secret_id::text AS inference_secret_id, s.updated_at AS secret_updated_at
FROM model_gateway_providers p
JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.inference_secret_id
WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('id');

-- name: LockModelGatewayInferenceSecret :one
-- 存入新 Key 前锁住连接的推理密钥并读出密文与版本：轮换开始时读到的旧 Key 必须仍是它的值（由调用方解密比对）。
SELECT value_enc, updated_at FROM secrets
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND purpose = 'backend_inference'
FOR UPDATE;

-- name: RotateModelGatewaySecretIfUnchanged :execrows
-- 把轮换后的新 Key（密文）写入连接的推理密钥：只在密钥自轮换开始后没有被修改时写入（管理员同时手动修改了 Key 则 0 行）。
UPDATE secrets SET value_enc = sqlc.arg('value_enc'), last4 = sqlc.arg('last4'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND purpose = 'backend_inference'
  AND updated_at = sqlc.arg('updated_at');
