-- +goose Up
-- 失败快照静默清扫与延迟删除 2 分钟全局键集游标巡检部分索引（SweepFailedSnapshotCleanups）。
-- 1. ListPendingFailedSnapshotCleanups：仅索引 status = 'failed' 且待清扫对象的快照，避免扫描全量 available 快照。
CREATE INDEX IF NOT EXISTS snapshots_failed_object_cleanup_pending
    ON snapshots (id)
    WHERE status = 'failed' AND object_cleanup_pending;

-- 2. ListDeferredDeleteSnapshots：仅索引已静默清扫且待延迟删行的快照（覆盖 failed/deleting）。
CREATE INDEX IF NOT EXISTS snapshots_deferred_delete_ready
    ON snapshots (id)
    WHERE delete_after_cleanup
      AND NOT object_cleanup_pending
      AND upload_quiesced_at IS NOT NULL
      AND status IN ('failed', 'deleting');

-- +goose Down
DROP INDEX IF EXISTS snapshots_deferred_delete_ready;
DROP INDEX IF EXISTS snapshots_failed_object_cleanup_pending;
