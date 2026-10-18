-- +goose Up
-- 恢复归档的实例（需求文档 §5.3.4；M4 R3）。
ALTER TABLE operations DROP CONSTRAINT operations_type_check;
ALTER TABLE operations ADD CONSTRAINT operations_type_check CHECK (type IN (
    'create', 'start', 'stop', 'delete', 'purge', 'undelete', 'retry', 'hibernate', 'wake', 'restart', 'keep_awake',
    'snapshot', 'rebuild', 'reclaim', 'restore'));

-- +goose Down
DELETE FROM operations WHERE type = 'restore';
ALTER TABLE operations DROP CONSTRAINT operations_type_check;
ALTER TABLE operations ADD CONSTRAINT operations_type_check CHECK (type IN (
    'create', 'start', 'stop', 'delete', 'purge', 'undelete', 'retry', 'hibernate', 'wake', 'restart', 'keep_awake',
    'snapshot', 'rebuild', 'reclaim'));
