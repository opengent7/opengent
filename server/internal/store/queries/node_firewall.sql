-- name: UpdateNodeFirewallHealth :exec
-- 调用方已由认证节点 ID 解析租户，并持有心跳更新取得的节点行锁。
UPDATE target_nodes
SET firewall_healthy = sqlc.arg('firewall_healthy'),
    firewall_status = sqlc.arg('firewall_status'),
    firewall_incident_id = sqlc.arg('firewall_incident_id'),
    firewall_sequence = sqlc.arg('firewall_sequence'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND (firewall_healthy, firewall_status, firewall_incident_id, firewall_sequence)
      IS DISTINCT FROM (sqlc.arg('firewall_healthy'), sqlc.arg('firewall_status'),
                        sqlc.arg('firewall_incident_id'), sqlc.arg('firewall_sequence'));

-- name: MarkNodeFirewallUnknown :execrows
-- 当前连接没有防火墙健康快照时保持 fail-closed；重复心跳不制造无意义写入。
UPDATE target_nodes
SET firewall_healthy = false, firewall_status = 'unknown', updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND (firewall_healthy OR firewall_status <> 'unknown');

-- name: HasNodeFirewallAuditEvent :one
-- 防火墙转换可能在重连后重放；审计日志是只追加的 episode 事件去重依据。
SELECT EXISTS (
    SELECT 1
    FROM audit_logs
    WHERE tenant_id = sqlc.arg('tenant_id')::text
      AND resource_type = 'node'
      AND resource_id = sqlc.arg('node_id')::text
      AND action = sqlc.arg('action')::text
      AND params_digest->>'incident_id' = sqlc.arg('incident_id')::text
);
