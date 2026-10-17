-- +goose Up
-- 快照与重建的生命周期操作（需求文档 §5.3.7；M2 S4）。
ALTER TABLE operations DROP CONSTRAINT operations_type_check;
ALTER TABLE operations ADD CONSTRAINT operations_type_check CHECK (type IN (
    'create', 'start', 'stop', 'delete', 'purge', 'undelete', 'retry', 'hibernate', 'wake', 'restart', 'keep_awake',
    'snapshot', 'rebuild'));
-- 快照与重建的参数：
--   snapshot_id         本次操作创建的快照（:snapshot 的手动快照、:rebuild 的重建前快照）；
--   restore_snapshot_id 重建后恢复的快照（为空时使用 snapshot_id）；
--   resume_state        操作开始前的实例状态：快照完成后回到该状态（Failed 回到 Stopped），重建从 unavailable 开始时不删除旧节点上的资源；
--   rebuild_target_id   重建到的执行目标（为空表示保持原目标、可换节点）。
ALTER TABLE operations
    ADD COLUMN snapshot_id text REFERENCES snapshots (id) ON DELETE SET NULL,
    ADD COLUMN restore_snapshot_id text REFERENCES snapshots (id) ON DELETE SET NULL,
    ADD COLUMN resume_state text NOT NULL DEFAULT '',
    ADD COLUMN rebuild_target_id text REFERENCES execution_targets (id) ON DELETE SET NULL;
CREATE INDEX operations_snapshot_id ON operations (snapshot_id);
CREATE INDEX operations_restore_snapshot_id ON operations (restore_snapshot_id);
CREATE INDEX operations_rebuild_target_id ON operations (rebuild_target_id);

-- 快照的对象：object_key 是前缀，第 i 段为 <object_key>/<i 的五位十进制>，共 segments 段。
ALTER TABLE snapshots ADD COLUMN segments integer NOT NULL DEFAULT 0 CHECK (segments >= 0);

-- +goose Down
ALTER TABLE snapshots DROP COLUMN segments;
DROP INDEX operations_rebuild_target_id;
DROP INDEX operations_restore_snapshot_id;
DROP INDEX operations_snapshot_id;
ALTER TABLE operations
    DROP COLUMN rebuild_target_id,
    DROP COLUMN resume_state,
    DROP COLUMN restore_snapshot_id,
    DROP COLUMN snapshot_id;
DELETE FROM operations WHERE type IN ('snapshot', 'rebuild');
ALTER TABLE operations DROP CONSTRAINT operations_type_check;
ALTER TABLE operations ADD CONSTRAINT operations_type_check CHECK (type IN (
    'create', 'start', 'stop', 'delete', 'purge', 'undelete', 'retry', 'hibernate', 'wake', 'restart', 'keep_awake'));
