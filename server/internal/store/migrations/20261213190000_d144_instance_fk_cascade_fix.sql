-- +goose Up
-- D-144 修正：ephemeral_instance_leases 与 snapshot_restore_grants 引用 agent_instances 时原为 ON DELETE RESTRICT，
-- 但实例行只在项目/租户删除时随级联物理删除（生命周期删除只把状态置为 purged，且项目删除前要求全部实例已 purged）。
-- RESTRICT 会让曾承载过临时（RuntimeVerification / AgentEval）实例或 Fork 授权的项目永远无法删除（与 BUG-7 同类问题），
-- 且不提供额外保护：Provider 侧清理由租约状态机与审计事件 ephemeralCleanupRequired 记录。统一改为随实例级联删除。
-- 保留 D-144 R2 本意（未完成的清理不得丢失记录）：仅当租约处于 deleting / cleanup_required（Provider 清理未实证）时阻止删除实例行。
ALTER TABLE ephemeral_instance_leases
    DROP CONSTRAINT ephemeral_leases_instance_fk,
    ADD CONSTRAINT ephemeral_leases_instance_fk
        FOREIGN KEY (tenant_id, instance_id) REFERENCES agent_instances (tenant_id, id) ON DELETE CASCADE;

ALTER TABLE snapshot_restore_grants
    DROP CONSTRAINT snapshot_restore_grants_source_instance_id_fkey,
    ADD CONSTRAINT snapshot_restore_grants_source_instance_id_fkey
        FOREIGN KEY (source_instance_id) REFERENCES agent_instances (id) ON DELETE CASCADE,
    DROP CONSTRAINT snapshot_restore_grants_dest_instance_id_fkey,
    ADD CONSTRAINT snapshot_restore_grants_dest_instance_id_fkey
        FOREIGN KEY (dest_instance_id) REFERENCES agent_instances (id) ON DELETE CASCADE;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION agent_instances_prevent_delete_with_unverified_ephemeral_cleanup() RETURNS trigger AS $$
BEGIN
    IF OLD.data_class = 'ephemeral' AND EXISTS (
        SELECT 1 FROM ephemeral_instance_leases l
        WHERE l.tenant_id = OLD.tenant_id
          AND l.instance_id = OLD.id
          AND l.state IN ('deleting', 'cleanup_required')
    ) THEN
        RAISE EXCEPTION 'instance % has an ephemeral lease whose provider cleanup is not verified yet', OLD.id;
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER agent_instances_guard_unverified_ephemeral_cleanup
    BEFORE DELETE ON agent_instances
    FOR EACH ROW
    EXECUTE FUNCTION agent_instances_prevent_delete_with_unverified_ephemeral_cleanup();

-- +goose Down
DROP TRIGGER agent_instances_guard_unverified_ephemeral_cleanup ON agent_instances;
DROP FUNCTION agent_instances_prevent_delete_with_unverified_ephemeral_cleanup();
ALTER TABLE snapshot_restore_grants
    DROP CONSTRAINT snapshot_restore_grants_dest_instance_id_fkey,
    ADD CONSTRAINT snapshot_restore_grants_dest_instance_id_fkey
        FOREIGN KEY (dest_instance_id) REFERENCES agent_instances (id) ON DELETE RESTRICT,
    DROP CONSTRAINT snapshot_restore_grants_source_instance_id_fkey,
    ADD CONSTRAINT snapshot_restore_grants_source_instance_id_fkey
        FOREIGN KEY (source_instance_id) REFERENCES agent_instances (id) ON DELETE RESTRICT;

ALTER TABLE ephemeral_instance_leases
    DROP CONSTRAINT ephemeral_leases_instance_fk,
    ADD CONSTRAINT ephemeral_leases_instance_fk
        FOREIGN KEY (tenant_id, instance_id) REFERENCES agent_instances (tenant_id, id) ON DELETE RESTRICT;
