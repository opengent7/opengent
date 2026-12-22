-- name: ListNodeRecoveryInstances :many
-- 调用方先用 GetNodeByID 解析租户，再在租户作用域事务中执行本查询。
SELECT i.*
FROM agent_instances i
WHERE i.tenant_id = sqlc.arg('tenant_id')
  AND i.node_id = sqlc.arg('node_id')
  AND i.state = 'running'
  AND i.desired_state = 'running'
  AND (i.actual_state = 'stopped' OR (i.actual_state = 'running' AND i.actual_detail = 'identity_missing'))
  AND i.node_recovery_not_before IS NOT NULL
  AND i.node_recovery_not_before <= sqlc.arg('as_of')
  AND EXISTS (
      SELECT 1 FROM target_nodes n
      WHERE (n.tenant_id = i.tenant_id OR n.tenant_id = app_pool_tenant()) AND n.id = i.node_id AND n.firewall_healthy
  )
  AND NOT EXISTS (
      SELECT 1
      FROM operations o
      WHERE o.tenant_id = i.tenant_id
        AND o.instance_id = i.id
        AND o.status IN ('pending', 'running')
  )
ORDER BY i.created_at, i.id
FOR UPDATE OF i;

-- name: AdvanceNodeRecoveryBackoff :exec
-- 与恢复操作在同一事务内推进；连续稳定运行后由实际状态上报清零。
UPDATE agent_instances
SET node_recovery_attempts = sqlc.arg('attempts'),
    node_recovery_not_before = sqlc.arg('not_before'),
    updated_at = sqlc.arg('updated_at')
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND node_id = sqlc.arg('node_id')
  AND (actual_state = 'stopped' OR (actual_state = 'running' AND actual_detail = 'identity_missing'));

-- name: ListNodeInstanceTenants :many
-- scope: identity 节点上报实例状态时按节点 ID 定位承载的租户集合。
SELECT DISTINCT tenant_id FROM agent_instances WHERE node_id = sqlc.arg('node_id') AND state <> 'purged' ORDER BY tenant_id;
