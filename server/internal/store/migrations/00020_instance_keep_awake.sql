-- +goose Up
-- 休眠、唤醒、重启、保持唤醒（M1b L1，需求文档 §5.3）。
-- 保持唤醒：截止时间之前不因空闲而休眠（§5.3.1 条件 6）。
ALTER TABLE agent_instances ADD COLUMN keep_awake_until timestamptz;
-- 新的操作类型。
ALTER TABLE operations DROP CONSTRAINT operations_type_check;
ALTER TABLE operations ADD CONSTRAINT operations_type_check CHECK (type IN (
    'create', 'start', 'stop', 'delete', 'purge', 'undelete', 'retry', 'hibernate', 'wake', 'restart', 'keep_awake'));

-- +goose Down
ALTER TABLE operations DROP CONSTRAINT operations_type_check;
ALTER TABLE operations ADD CONSTRAINT operations_type_check CHECK (type IN (
    'create', 'start', 'stop', 'delete', 'purge', 'undelete', 'retry'));
ALTER TABLE agent_instances DROP COLUMN keep_awake_until;
