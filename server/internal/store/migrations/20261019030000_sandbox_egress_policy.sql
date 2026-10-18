-- +goose Up
-- 沙箱目标的出站网络层限制由谁执行（M2 U6）：sandbox 为平台在创建沙箱时下发网络策略；cluster 只用于自托管的 OpenSandbox，
-- 平台不下发（OpenSandbox 的 gVisor 运行时不支持网络策略），由管理员在集群中用 NetworkPolicy 限制。
ALTER TABLE target_sandbox_configs ADD COLUMN egress_policy text NOT NULL DEFAULT 'sandbox' CHECK (egress_policy IN ('sandbox', 'cluster'));
ALTER TABLE target_sandbox_configs ADD CONSTRAINT target_sandbox_configs_egress_policy CHECK (egress_policy = 'sandbox' OR driver = 'opensandbox');

-- +goose Down
ALTER TABLE target_sandbox_configs DROP CONSTRAINT target_sandbox_configs_egress_policy;
ALTER TABLE target_sandbox_configs DROP COLUMN egress_policy;
