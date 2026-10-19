-- +goose Up
-- GC 先持久化认领，再删除对象；失败重试期间禁止新快照引用已认领的 pack。
ALTER TABLE snapshot_packs ADD COLUMN deleting boolean NOT NULL DEFAULT false;

-- 旧控制器仍可能直接插入引用：在数据库内拒绝已认领的 pack。仅锁 pack，不反向获取实例锁。
-- GC 必须先以单独语句锁定 pack，再重新检查引用，避免等待旧事务时沿用过时的语句快照。
-- +goose StatementBegin
CREATE FUNCTION guard_snapshot_pack_reference() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    claimed boolean;
BEGIN
    SELECT deleting INTO claimed FROM snapshot_packs
    WHERE tenant_id = NEW.tenant_id AND id = NEW.pack_id
    FOR SHARE;
    IF claimed THEN
        RAISE EXCEPTION 'snapshot pack is being deleted' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER snapshot_pack_reference_available
BEFORE INSERT OR UPDATE ON snapshot_pack_refs
FOR EACH ROW EXECUTE FUNCTION guard_snapshot_pack_reference();

-- +goose Down
DROP TRIGGER snapshot_pack_reference_available ON snapshot_pack_refs;
DROP FUNCTION guard_snapshot_pack_reference();
ALTER TABLE snapshot_packs DROP COLUMN deleting;
