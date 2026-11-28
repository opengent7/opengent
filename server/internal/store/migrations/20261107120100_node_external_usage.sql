-- +goose Up
-- 节点上不由 OpenGent 管理的负载占用的资源（NodeInfo.external），调度时从容量中扣除。
ALTER TABLE target_nodes ADD COLUMN external jsonb NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE target_nodes DROP COLUMN external;
