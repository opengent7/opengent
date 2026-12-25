-- name: CreateModelContinuationBinding :execrows
-- 同一响应 ID 已有绑定时不改写（先登记者有效，防止其他调用方覆盖）。
INSERT INTO model_continuation_bindings (
    id, tenant_id, project_id, user_id, caller_kind, instance_id, virtual_key_id, response_hash, route_group_id, revision_id,
    member_index, provider_id, account_id, expires_at, created_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('user_id'), sqlc.arg('caller_kind'),
    sqlc.narg('instance_id'), sqlc.narg('virtual_key_id'), sqlc.arg('response_hash'), sqlc.arg('route_group_id'),
    sqlc.arg('revision_id'), sqlc.arg('member_index'), sqlc.arg('provider_id'), sqlc.arg('account_id'), sqlc.arg('expires_at'),
    sqlc.arg('created_at')
)
ON CONFLICT (tenant_id, response_hash) DO NOTHING;

-- name: GetModelContinuationBinding :one
SELECT route_group_id, revision_id, member_index, provider_id, account_id, expires_at
FROM model_continuation_bindings
WHERE tenant_id = sqlc.arg('tenant_id') AND response_hash = sqlc.arg('response_hash')
  AND project_id = sqlc.arg('project_id') AND user_id = sqlc.arg('user_id') AND caller_kind = sqlc.arg('caller_kind')
  AND ((caller_kind = 'instance' AND instance_id = sqlc.arg('caller_id')::text)
       OR (caller_kind = 'virtual_key' AND virtual_key_id = sqlc.arg('caller_id')::text))
  AND expires_at > sqlc.arg('now')::timestamptz;

-- name: DeleteModelContinuationBindingsForProvider :execrows
DELETE FROM model_continuation_bindings WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = sqlc.arg('provider_id');

-- name: PruneModelContinuationBindings :execrows
DELETE FROM model_continuation_bindings t
WHERE t.tenant_id = sqlc.arg('tenant_id')
  AND t.ctid IN (SELECT sub.ctid FROM model_continuation_bindings sub WHERE sub.tenant_id = sqlc.arg('tenant_id') AND sub.expires_at <= sqlc.arg('before')::timestamptz LIMIT 5000);

-- name: PruneModelContinuationBindingsPlatform :execrows
-- scope: platform 跨租户分批清理过期续答绑定记录。
DELETE FROM model_continuation_bindings
WHERE ctid IN (SELECT sub.ctid FROM model_continuation_bindings sub WHERE sub.expires_at <= sqlc.arg('before')::timestamptz LIMIT 5000);

-- name: CountActiveModelContinuationsByRevision :many
SELECT revision_id, count(*)::bigint AS active
FROM model_continuation_bindings
WHERE tenant_id = sqlc.arg('tenant_id') AND route_group_id = sqlc.arg('route_group_id')
  AND revision_id = ANY(sqlc.arg('revision_ids')::text[]) AND expires_at > sqlc.arg('now')::timestamptz
GROUP BY revision_id;
