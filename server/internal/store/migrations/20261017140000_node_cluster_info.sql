-- +goose Up
-- K8s / K3s 目标的 Operator 以整个集群为一个节点接入，Hello 中上报集群版本、各节点、StorageClass 与 RuntimeClass
-- （M2 K5）。结构随集群变化且不参与查询条件，保存为 JSONB；Docker 节点为空对象。
ALTER TABLE target_nodes ADD COLUMN cluster jsonb NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE target_nodes DROP COLUMN cluster;
