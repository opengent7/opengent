-- +goose Up
-- 长期未用回收与归档（需求文档 §5.3.4；M4 R1、R2）。
--   reclaim_notice_ref  已发提醒针对的"最近活跃时间"：实例再次活跃后与当前值不同，已发提醒作废；
--   reclaim_notice_day  最近一次提醒是到期前几天的提醒；reclaim_notice_at 是发出时间；
--   archive_snapshot_id 归档时的回收快照（恢复时使用）；archive_expires_at 是归档保留期截止时间，过后清除。
ALTER TABLE agent_instances
    ADD COLUMN reclaim_notice_ref timestamptz,
    ADD COLUMN reclaim_notice_day integer,
    ADD COLUMN reclaim_notice_at timestamptz,
    ADD COLUMN archive_snapshot_id text REFERENCES snapshots (id) ON DELETE SET NULL,
    ADD COLUMN archive_expires_at timestamptz;
CREATE INDEX agent_instances_archive_snapshot_id ON agent_instances (archive_snapshot_id);
CREATE INDEX agent_instances_reclaim_candidates ON agent_instances (state) WHERE state IN ('hibernated', 'stopped', 'archived');

ALTER TABLE operations DROP CONSTRAINT operations_type_check;
ALTER TABLE operations ADD CONSTRAINT operations_type_check CHECK (type IN (
    'create', 'start', 'stop', 'delete', 'purge', 'undelete', 'retry', 'hibernate', 'wake', 'restart', 'keep_awake',
    'snapshot', 'rebuild', 'reclaim'));

-- +goose Down
DELETE FROM operations WHERE type = 'reclaim';
ALTER TABLE operations DROP CONSTRAINT operations_type_check;
ALTER TABLE operations ADD CONSTRAINT operations_type_check CHECK (type IN (
    'create', 'start', 'stop', 'delete', 'purge', 'undelete', 'retry', 'hibernate', 'wake', 'restart', 'keep_awake',
    'snapshot', 'rebuild'));
DROP INDEX agent_instances_reclaim_candidates;
DROP INDEX agent_instances_archive_snapshot_id;
ALTER TABLE agent_instances
    DROP COLUMN archive_expires_at,
    DROP COLUMN archive_snapshot_id,
    DROP COLUMN reclaim_notice_at,
    DROP COLUMN reclaim_notice_day,
    DROP COLUMN reclaim_notice_ref;
