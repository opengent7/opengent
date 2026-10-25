-- +goose Up
-- 实例详情的事件时间线（GET /instances/{id}/events）按实例读取保留期内的事件。
CREATE INDEX instance_events_tenant_instance_seq ON instance_events (tenant_id, instance_id, seq);

-- +goose Down
DROP INDEX instance_events_tenant_instance_seq;
