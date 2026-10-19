-- +goose Up
-- 恢复来源独立于短生命周期 operation；失败、重试和服务重启不能解除数据保护。
CREATE UNIQUE INDEX snapshots_tenant_instance_id ON snapshots (tenant_id, instance_id, id);
CREATE TABLE instance_recoveries (
    instance_id text PRIMARY KEY REFERENCES agent_instances (id),
    tenant_id text NOT NULL REFERENCES tenants (id),
    project_id text NOT NULL REFERENCES projects (id),
    -- NULL 只用于升级前已经丢失来源的恢复任务：仍须阻止把部分恢复卷当成完整数据。
    snapshot_id text,
    backup_snapshot_id text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, instance_id, snapshot_id) REFERENCES snapshots (tenant_id, instance_id, id),
    FOREIGN KEY (tenant_id, instance_id, backup_snapshot_id) REFERENCES snapshots (tenant_id, instance_id, id)
);
CREATE UNIQUE INDEX instance_recoveries_tenant_instance ON instance_recoveries (tenant_id, instance_id);
CREATE INDEX instance_recoveries_project_id ON instance_recoveries (project_id);
CREATE INDEX instance_recoveries_tenant_project ON instance_recoveries (tenant_id, project_id);
CREATE INDEX instance_recoveries_snapshot_id ON instance_recoveries (snapshot_id);
CREATE INDEX instance_recoveries_backup_snapshot_id ON instance_recoveries (backup_snapshot_id);
ALTER TABLE instance_recoveries ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_recoveries FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_recoveries_scope ON instance_recoveries USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 只回填已经进入销毁/恢复阶段且尚未完成恢复的旧操作。数据已恢复后的 configure/await_ready 不再属于恢复中。
INSERT INTO instance_recoveries (instance_id, tenant_id, project_id, snapshot_id, backup_snapshot_id)
SELECT i.id, i.tenant_id, i.project_id, source.id, backup.id
FROM agent_instances i
JOIN LATERAL (
    SELECT o.* FROM operations o
    WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.type IN ('rebuild', 'restore')
      AND o.status <> 'succeeded'
      AND o.phase IN ('rebuild_delete', 'await_rebuild_delete', 'schedule', 'ensure', 'await_ensure', 'restore', 'await_restore')
      AND NOT EXISTS (
          SELECT 1 FROM operations completed
          WHERE completed.tenant_id = i.tenant_id AND completed.instance_id = i.id
            AND (completed.created_at, completed.id) > (o.created_at, o.id)
            AND completed.type IN ('rebuild', 'restore')
            -- 旧版本可能将部分恢复卷另存为 B 并成功恢复 B；只有同一原来源恢复成功才解除 A 的保护。
            AND coalesce(completed.restore_snapshot_id, completed.snapshot_id) = coalesce(o.restore_snapshot_id, o.snapshot_id)
            -- 普通启动成功不能证明部分恢复卷已恢复完整。恢复后阶段由 restored 事务与 Starting 状态原子提交。
            AND (completed.status = 'succeeded' OR completed.phase IN (
                'configure', 'revoke_sessions_before_configure', 'await_ready', 'drain_before_stop',
                'revoke_sessions_before_stop', 'stop', 'await_stop', 'stop_with_pending_session_revoke',
                'await_stop_with_pending_session_revoke'
            ))
      )
    -- 重复失败可能已产生新的部分数据快照；保留最初未完成恢复的来源。
    ORDER BY o.created_at, o.id LIMIT 1
) op ON true
LEFT JOIN snapshots source ON source.tenant_id = i.tenant_id AND source.instance_id = i.id
    AND source.id = coalesce(op.restore_snapshot_id, op.snapshot_id) AND source.status = 'available'
LEFT JOIN snapshots backup ON backup.tenant_id = i.tenant_id AND backup.instance_id = i.id
    AND backup.id = op.snapshot_id AND backup.status = 'available'
-- 失败后停止、软删除、启动甚至自动归档都不能解除保护；只有显式完成永久清除的实例排除。
WHERE i.state <> 'purged';

-- +goose Down
DROP TABLE instance_recoveries;
DROP INDEX snapshots_tenant_instance_id;
