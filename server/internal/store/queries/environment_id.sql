-- name: StartInstanceEnvironmentRun :exec
-- 实例进入 running 的就绪事务中调用（plan-client-instance-environment §6.2）：环境 ID 待重新确认，记下本次运行标识。
UPDATE agent_instances SET environment_id_status = 'confirming', environment_id_run_op_id = sqlc.arg('run_id')
WHERE tenant_id = $1 AND id = $2;

-- name: WriteInstanceEnvironmentStatus :execrows
-- 写回描述符的比较结果：只在实例仍在运行、仍是同一次运行且仍待确认时生效（迟到的写回返回 0）。调用方已持有实例行锁。
UPDATE agent_instances SET environment_id_status = sqlc.arg('status')
WHERE tenant_id = $1 AND id = $2 AND state = 'running'
  AND environment_id_run_op_id = sqlc.arg('run_id') AND environment_id_status = 'confirming';

-- name: ListEnvironmentConfirmingInstances :many
-- scope: platform 后台补采按 (tenant_id, id) 游标分批扫描全部租户中仍待确认环境 ID 的运行实例。
SELECT tenant_id, id, environment_id_run_op_id::text AS run_id FROM agent_instances
WHERE state = 'running' AND environment_id_status = 'confirming' AND environment_id_run_op_id IS NOT NULL
  AND (tenant_id, id) > (sqlc.arg('after_tenant_id')::text, sqlc.arg('after_id')::text)
ORDER BY tenant_id, id
LIMIT sqlc.arg('page_limit');

-- name: ResetInstanceEnvironmentRuns :execrows
-- scope: platform 发布命令 complete：所有实例重置为待确认并更换运行标识，旧版本写下的确认结果因此作废。
UPDATE agent_instances SET environment_id_status = 'confirming', environment_id_run_op_id = sqlc.arg('run_id')
WHERE state <> 'purged';

-- name: GetEnvironmentIDRollout :one
-- 环境 ID 发布闸门（platform_settings 没有租户 RLS，任何作用域都能读取）。
SELECT environment_id_rollout FROM platform_settings WHERE id = 'default';

-- name: SetEnvironmentIDRollout :exec
-- 调用方已持有 LockPlatformSettings 行锁。
UPDATE platform_settings SET environment_id_rollout = sqlc.arg('rollout'), updated_at = now() WHERE id = 'default';

-- name: ShareEnvironmentIDRollout :one
-- 写回前以共享锁读取闸门：发布命令以 LockPlatformSettings（FOR UPDATE）切换，写回事务在其提交前等待，提交后读到新值。
-- 锁顺序与发布命令一致（先 platform_settings、后实例行），不会互相死锁。
SELECT environment_id_rollout FROM platform_settings WHERE id = 'default' FOR SHARE;
