-- name: CreateEgressRule :one
INSERT INTO egress_rules (id, tenant_id, project_id, domain, cidr, ports, action, expires_at, description, source, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: GetEgressRule :one
SELECT * FROM egress_rules WHERE tenant_id = $1 AND id = $2;

-- name: DeleteEgressRule :execrows
DELETE FROM egress_rules WHERE tenant_id = $1 AND id = $2;

-- name: ListEgressRules :many
-- 租户的出站规则。project_id 为空时只列租户级；include_projects 为真时同时列出全部项目级规则。
SELECT * FROM egress_rules
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (project_id IS NULL
       OR (sqlc.narg('project_id')::text IS NOT NULL AND project_id = sqlc.narg('project_id'))
       OR sqlc.arg('include_projects')::boolean)
ORDER BY project_id NULLS FIRST, created_at, id;

-- name: ListEgressRulesForProjects :many
-- 若干项目适用的规则（租户级 + 这些项目的项目级），生成节点策略时使用。
SELECT * FROM egress_rules
WHERE tenant_id = sqlc.arg('tenant_id') AND (project_id IS NULL OR project_id = ANY(sqlc.arg('project_ids')::text[]));

-- name: ListEgressPresetSettings :many
SELECT * FROM egress_preset_settings WHERE tenant_id = $1;

-- name: SetEgressPresetSetting :exec
INSERT INTO egress_preset_settings (tenant_id, preset, enabled, updated_by) VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, preset) DO UPDATE SET enabled = EXCLUDED.enabled, updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: ListNodeEgressInstances :many
-- 节点上需要出站策略的实例（占用或即将占用计算资源的状态），生成该节点的策略文件（平台作用域的系统任务）。
SELECT id, tenant_id, project_id FROM agent_instances
WHERE node_id = sqlc.arg('node_id') AND state = ANY(sqlc.arg('states')::text[]);

-- name: ListEgressNodes :many
-- 需要下发出站策略的节点：有心跳（cutoff 之后）的节点（平台作用域的系统任务）。
SELECT id, tenant_id, egress_policy_hash FROM target_nodes WHERE last_heartbeat_at > sqlc.arg('cutoff');

-- name: SetNodeEgressPolicyHash :exec
UPDATE target_nodes SET egress_policy_hash = $3 WHERE tenant_id = $1 AND id = $2;

-- name: ListModelProviderBaseURLs :many
SELECT base_url FROM model_providers WHERE tenant_id = $1;
