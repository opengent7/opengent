-- name: InsertAuditLog :exec
INSERT INTO audit_logs (id, tenant_id, actor_type, actor_id, actor_role, ip, user_agent, action, resource_type, resource_id, params_digest, result, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);
