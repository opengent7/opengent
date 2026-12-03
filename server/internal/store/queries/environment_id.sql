-- name: StartInstanceEnvironmentRun :exec
-- 实例进入 running 时重置环境 ID 为待确认并记下本次运行标识（plan-client-instance-environment §6.2）。
UPDATE agent_instances
SET environment_id_status = 'confirming', environment_id_run_op_id = sqlc.arg('run_id'), updated_at = now()
WHERE tenant_id = $1 AND id = $2;

-- name: EnterInstanceRunning :one
-- 实例就绪进入 running 时原子更新状态与环境 ID 运行标识，避免先发出携带上一次运行确认结果的中间事件。
UPDATE agent_instances
SET state = 'running', status_reason = '', status_message = '',
    environment_id_status = 'confirming', environment_id_run_op_id = sqlc.arg('run_id'),
    state_changed_at = now(), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: WriteInstanceEnvironmentStatus :execrows
-- 写回描述符的比较结果：只在实例仍在运行、仍是同一次运行且仍待确认时生效（迟到的写回返回 0）。调用方已持有实例行锁。
UPDATE agent_instances
SET environment_id_status = sqlc.arg('status'), updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND state = 'running'
  AND environment_id_run_op_id = sqlc.arg('run_id') AND environment_id_status = 'confirming';

-- name: ListEnvironmentConfirmingInstances :many
-- scope: platform 后台补采按 (tenant_id, id) 游标分批扫描全部租户中仍待确认环境 ID 的运行实例。
SELECT tenant_id, id, environment_id_run_op_id::text AS run_id FROM agent_instances
WHERE state = 'running' AND environment_id_status = 'confirming' AND environment_id_run_op_id IS NOT NULL
  AND (tenant_id, id) > (sqlc.arg('after_tenant_id')::text, sqlc.arg('after_id')::text)
ORDER BY tenant_id, id
LIMIT sqlc.arg('page_limit');

-- name: SuppressEnvironmentEvents :exec
-- 发布命令批量重置实例环境确认状态时抑制逐行触发器事件，统一发送 environment.resync。
SELECT set_config('app.suppress_environment_events', 'on', true);

-- name: ResetInstanceEnvironmentRuns :execrows
-- scope: platform 发布命令 complete：所有实例重置为待确认并更换运行标识，旧版本写下的确认结果因此作废。
UPDATE agent_instances
SET environment_id_status = 'confirming', environment_id_run_op_id = sqlc.arg('run_id'), updated_at = now()
WHERE state <> 'purged';

-- name: TouchInstanceEnvironmentRollout :exec
-- scope: platform 发布命令 pending：推进未清理实例的 revision 与 updated_at，使回滚前的在途响应或旧副本无法按版本号覆盖回滚后的状态。
UPDATE agent_instances
SET updated_at = now()
WHERE state <> 'purged';

-- name: GetEnvironmentIDRollout :one
-- 环境 ID 发布闸门（platform_settings 没有租户 RLS，任何作用域都能读取）。
SELECT environment_id_rollout FROM platform_settings WHERE id = 'default';

-- name: GetEnvironmentIDRolloutState :one
-- 读取环境 ID 发布闸门与最近一次闸门切换的事件水位（续传早于该水位的 SSE 流必须 resync）。
SELECT environment_id_rollout, environment_id_resync_seq FROM platform_settings WHERE id = 'default';

-- name: SetEnvironmentIDRollout :exec
-- 调用方已持有 LockPlatformSettings 行锁；推进事件序列并记录切换水位，确保重连的客户端丢弃切换前（seq <= 水位）的事件积压，先收到 resync（重载列表与告警历史）再补发切换后的有界可见事件。
UPDATE platform_settings
SET environment_id_rollout = sqlc.arg('rollout'),
    environment_id_resync_seq = nextval(pg_get_serial_sequence('instance_events', 'seq')),
    updated_at = now()
WHERE id = 'default';

-- name: NotifyEnvironmentRolloutChanged :exec
-- 发布闸门实际切换时通知所有在线事件流发出 resync，携带本次切换水位 seq 供已在 Open 阶段发出同轮 resync 的流去重。
SELECT pg_notify('og_events', jsonb_build_object('type', 'environment.resync', 'seq', environment_id_resync_seq)::text)
FROM platform_settings WHERE id = 'default';

-- name: ShareEnvironmentIDRollout :one
-- 写回前以共享锁读取闸门：发布命令以 LockPlatformSettings（FOR UPDATE）切换，写回事务在其提交前等待，提交后读到新值。
-- 锁顺序与发布命令一致（先 platform_settings、后实例行），不会互相死锁。
SELECT environment_id_rollout FROM platform_settings WHERE id = 'default' FOR SHARE;
