-- name: ListMCPCapabilityAssignments :many
SELECT * FROM capability_assignments
WHERE tenant_id = $1 AND capability_type = 'mcp'
  AND (project_id = '' OR project_id = sqlc.arg('project_id'));

-- name: ListMCPCapabilityAssignmentsByTenant :many
SELECT * FROM capability_assignments
WHERE tenant_id = $1 AND capability_type = 'mcp';

-- name: ListInstanceMCPCapabilityOverrides :many
SELECT * FROM instance_capabilities
WHERE tenant_id = $1 AND instance_id = $2 AND capability_type = 'mcp';

-- name: ListInstanceMCPCapabilityOverridesByInstances :many
SELECT * FROM instance_capabilities
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = ANY(sqlc.arg('instance_ids')::text[])
  AND capability_type = 'mcp';

-- name: ListRuntimeVersionsByIDs :many
SELECT * FROM runtime_versions
WHERE id = ANY(sqlc.arg('ids')::text[]);

-- name: ListRuntimeVersionVariantsByIDs :many
SELECT * FROM runtime_version_variants
WHERE runtime_version_id = ANY(sqlc.arg('runtime_version_ids')::text[])
ORDER BY runtime_version_id, platform;

-- name: ListNodeArchAndClusterByIDs :many
SELECT id, arch, cluster FROM target_nodes
WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant())
  AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListTargetTypesByIDs :many
SELECT id, type FROM execution_targets
WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant())
  AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListTargetNodesArchAndClusterByTargets :many
SELECT target_id, arch, cluster FROM target_nodes
WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant())
  AND target_id = ANY(sqlc.arg('target_ids')::text[]);

-- name: ListProjectModelGatewayDefaultsByIDs :many
SELECT id, model_gateway_defaults FROM projects
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListCustomImagesByIDs :many
SELECT * FROM custom_images
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[]);

-- name: ListEphemeralLeasesByInstances :many
SELECT instance_id, owner_kind, owner_ref_id FROM ephemeral_instance_leases
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = ANY(sqlc.arg('instance_ids')::text[]);

-- name: ListEvalTrialsByIDs :many
SELECT id, route_group_id, requested_model FROM eval_trials
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[]);

-- name: BatchSetInstanceManagedPolicyStateClearRestart :exec
WITH req AS (
    SELECT
        unnest(sqlc.arg('ids')::text[]) AS id,
        unnest(sqlc.arg('desired_digests')::text[]) AS desired_digest,
        unnest(sqlc.arg('applied_digests')::text[]) AS applied_digest
)
UPDATE agent_instances i
SET desired_managed_policy_digest = req.desired_digest,
    applied_managed_policy_digest = req.applied_digest,
    policy_restart_required_at = NULL,
    updated_at = now()
FROM req
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = req.id;

-- name: BatchMarkInstancePolicyRestartRequired :exec
WITH req AS (
    SELECT
        unnest(sqlc.arg('ids')::text[]) AS id,
        unnest(sqlc.arg('desired_digests')::text[]) AS desired_digest
)
UPDATE agent_instances i
SET desired_managed_policy_digest = CASE
        WHEN req.desired_digest <> '' THEN req.desired_digest
        ELSE i.desired_managed_policy_digest
    END,
    policy_restart_required_at = coalesce(i.policy_restart_required_at, now()),
    updated_at = now()
FROM req
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = req.id;
