-- +goose Up
-- 租户删除（需求文档 §6.8.2，P1；M5 T1）：进入删除宽限期时记下原状态，恢复时回到原状态；到期后由清除任务删除租户数据。
ALTER TABLE tenants ADD COLUMN status_before_delete text CHECK (status_before_delete IN ('active', 'suspended'));
CREATE INDEX tenants_deleting ON tenants (delete_after) WHERE status = 'deleting';

-- +goose Down
DROP INDEX tenants_deleting;
ALTER TABLE tenants DROP COLUMN status_before_delete;
