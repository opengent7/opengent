-- +goose Up
-- 最近一次重建数据保护的结果（D-079，t3code#57；与 image_warning / egress_warning 相同的做法）：重建被拒绝时
-- （rebuild_data_not_protected，reason 为 no_snapshot / confirmation_required / volumes_not_retained）除了经事件流推送，也保存在
-- 实例上，离线的客户端也能提供"从某时刻的快照恢复"；{"code", "reason", "snapshot_id", "snapshot_completed_at", "operation_id",
-- "occurred_at"}。发起新的重建或重建成功时清除。agent_instances 的新列，沿用已有的 RLS / 权限。
ALTER TABLE agent_instances ADD COLUMN rebuild_warning jsonb;

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN rebuild_warning;
