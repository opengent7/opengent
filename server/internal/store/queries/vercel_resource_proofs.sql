-- name: LoadVercelResourceProof :one
-- A missing proof is valid only on an existing Vercel placement. Never
-- overwrite recovery evidence belonging to an earlier target.
SELECT p.proof FROM agent_instances i
JOIN execution_targets t ON t.tenant_id = i.tenant_id AND t.id = i.target_id AND t.type = 'sandbox'
JOIN projects pr ON pr.tenant_id = i.tenant_id AND pr.id = i.project_id
JOIN memberships m ON m.tenant_id = i.tenant_id AND m.user_id = i.owner_id
JOIN target_sandbox_configs c ON c.tenant_id = i.tenant_id AND c.target_id = i.target_id
LEFT JOIN vercel_resource_proofs p ON p.tenant_id = i.tenant_id AND p.instance_id = i.id
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = sqlc.arg('instance_id')
    AND i.target_id = sqlc.arg('target_id')::text AND i.state <> 'purged' AND c.driver = 'vercel'
    AND (p.target_id IS NULL OR p.target_id = i.target_id)
FOR SHARE OF i, t, c;

-- name: CreateVercelResourceProof :execrows
INSERT INTO vercel_resource_proofs (tenant_id, instance_id, target_id, proof)
VALUES ($1, $2, $3, $4) ON CONFLICT (tenant_id, instance_id) DO NOTHING;

-- name: ReplaceVercelResourceProof :execrows
UPDATE vercel_resource_proofs SET proof = sqlc.arg('next_proof')
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
    AND target_id = sqlc.arg('target_id') AND proof = sqlc.arg('previous_proof');

-- name: DeleteVercelResourceProof :execrows
DELETE FROM vercel_resource_proofs
WHERE tenant_id = $1 AND instance_id = $2 AND target_id = $3 AND proof = $4;
