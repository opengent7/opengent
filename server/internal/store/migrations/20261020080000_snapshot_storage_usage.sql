-- +goose Up
-- 快照存储计量（M5 P3 遗留，需求文档 §6.9）：控制面在每次用量汇总时按实例记录对象存储中的快照字节数（v1 整体包、
-- v2 索引与 pack，去重后的实际占用），小时汇总为 snapshot_storage_gib_hours（与卷用量相同的平均值口径）。
ALTER TABLE usage_events DROP CONSTRAINT usage_events_kind_check;
ALTER TABLE usage_events ADD CONSTRAINT usage_events_kind_check
    CHECK (kind IN ('running', 'wake', 'storage', 'snapshot_storage'));
ALTER TABLE usage_records DROP CONSTRAINT usage_records_metric_check;
ALTER TABLE usage_records ADD CONSTRAINT usage_records_metric_check CHECK (metric IN (
    'instance_running_seconds', 'vcpu_seconds', 'memory_gib_seconds', 'storage_gib_hours', 'wake_count',
    'snapshot_storage_gib_hours'));

-- +goose Down
DELETE FROM usage_records WHERE metric = 'snapshot_storage_gib_hours';
DELETE FROM usage_events WHERE kind = 'snapshot_storage';
ALTER TABLE usage_records DROP CONSTRAINT usage_records_metric_check;
ALTER TABLE usage_records ADD CONSTRAINT usage_records_metric_check CHECK (metric IN (
    'instance_running_seconds', 'vcpu_seconds', 'memory_gib_seconds', 'storage_gib_hours', 'wake_count'));
ALTER TABLE usage_events DROP CONSTRAINT usage_events_kind_check;
ALTER TABLE usage_events ADD CONSTRAINT usage_events_kind_check CHECK (kind IN ('running', 'wake', 'storage'));
