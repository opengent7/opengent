-- +goose Up
-- D-098：取消成员自助 SSH 机器（D-091–D-093）。成员自己的机器改用本地模式的 SSH 环境，只经模型虚拟 Key 使用平台模型。
-- 产品负责人 2026-11-06 决定直接清除现有成员机器：其上的实例标为已清除（节点上的容器与数据由成员在主机上卸载
-- Node Agent 时清理），进行中的操作失败，再删除机器（节点、令牌与安装记录级联删除，实例的 target_id / node_id 置空）。
-- 向前兼容：execution_targets.owner_id、visibility 的 'owner' 取值与 instance_classes.allow_member_ssh_targets 保留一个版本，
-- 上一版本仍能读写；下一版本删除。
SELECT set_config('app.platform_scope', 'on', true);

UPDATE operations
SET status = 'failed', error_code = 'TARGET_REMOVED', error_message = 'member SSH machines were removed (D-098)',
    started_at = coalesce(started_at, now()), finished_at = now(), updated_at = now()
WHERE status IN ('pending', 'running')
  AND instance_id IN (
    SELECT i.id FROM agent_instances i JOIN execution_targets t ON t.id = i.target_id WHERE t.owner_id IS NOT NULL);

UPDATE agent_instances
SET state = 'purged', desired_state = 'stopped', updated_at = now()
WHERE state <> 'purged'
  AND target_id IN (SELECT id FROM execution_targets WHERE owner_id IS NOT NULL);

DELETE FROM execution_targets WHERE owner_id IS NOT NULL;

-- +goose Down
-- 清除的数据无法恢复；列与约束未改动，无需回退。
SELECT 1;
