-- 模型网关有状态 continuation 的绑定（plan-model-gateway-plugins.md §5.2，D-085）。所有查询都带 tenant_id，只保存与比较响应 ID 的哈希。

-- name: CreateModelContinuationBinding :execrows
-- 登记一次可被继续的回复。同一响应 ID 已有绑定时不改写（上游不应重复使用响应 ID；先登记者有效，其他调用方查不到它）。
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
-- 调用方的有效绑定：同一租户、项目、成员与同一实例（instance）或同一虚拟 Key（virtual_key），且未过期。其他调用方的绑定与不存在相同。
SELECT route_group_id, revision_id, member_index, provider_id, account_id, expires_at
FROM model_continuation_bindings
WHERE tenant_id = sqlc.arg('tenant_id') AND response_hash = sqlc.arg('response_hash')
  AND project_id = sqlc.arg('project_id') AND user_id = sqlc.arg('user_id') AND caller_kind = sqlc.arg('caller_kind')
  AND ((caller_kind = 'instance' AND instance_id = sqlc.arg('caller_id')::text)
       OR (caller_kind = 'virtual_key' AND virtual_key_id = sqlc.arg('caller_id')::text))
  AND expires_at > sqlc.arg('now')::timestamptz;

-- name: DeleteModelContinuationBindingsForProvider :execrows
-- 连接改指向另一个后端（地址或隔离范围变化）或被删除时，明确终止它的 continuation（plan §5.2：不能用原连接 ID 静默指向另一个后端）。
DELETE FROM model_continuation_bindings WHERE tenant_id = sqlc.arg('tenant_id') AND provider_id = sqlc.arg('provider_id');

-- name: PruneModelContinuationBindings :execrows
-- 删除已过期的绑定（控制面的用量清理任务，逐租户）。
DELETE FROM model_continuation_bindings WHERE tenant_id = sqlc.arg('tenant_id') AND expires_at <= sqlc.arg('before')::timestamptz;

-- name: CountActiveModelContinuationsByRevision :many
-- 路由组各发布版本仍有效的 continuation 绑定数（第 189 项，只有计数）：之后带 previous_response_id 的请求仍按这些版本路由。
SELECT revision_id, count(*)::bigint AS active
FROM model_continuation_bindings
WHERE tenant_id = sqlc.arg('tenant_id') AND route_group_id = sqlc.arg('route_group_id')
  AND revision_id = ANY(sqlc.arg('revision_ids')::text[]) AND expires_at > sqlc.arg('now')::timestamptz
GROUP BY revision_id;
