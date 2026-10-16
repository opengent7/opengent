-- +goose Up
ALTER TABLE target_nodes
    ADD COLUMN firewall_status text NOT NULL DEFAULT 'unknown'
        CHECK (firewall_status IN ('unknown', 'healthy', 'unhealthy'));

ALTER TABLE target_nodes ALTER COLUMN firewall_healthy SET DEFAULT false;

UPDATE target_nodes
SET firewall_status = CASE
        WHEN firewall_sequence > 0 OR firewall_incident_id <> '' THEN
            CASE WHEN firewall_healthy THEN 'healthy' ELSE 'unhealthy' END
        ELSE 'unknown'
    END,
    firewall_healthy = CASE
        WHEN firewall_sequence > 0 OR firewall_incident_id <> '' THEN firewall_healthy
        ELSE false
    END;

-- firewall_healthy 是调度与恢复查询使用的派生列，只能在状态为 healthy 时为 true。
ALTER TABLE target_nodes
    ADD CONSTRAINT target_nodes_firewall_healthy_matches_status
        CHECK (firewall_healthy = (firewall_status = 'healthy'));

ALTER TABLE agent_instances
    ADD COLUMN actual_state_changed_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN node_recovery_attempts integer NOT NULL DEFAULT 0
        CHECK (node_recovery_attempts >= 0),
    ADD COLUMN node_recovery_not_before timestamptz;

UPDATE agent_instances
SET node_recovery_not_before = now() + interval '15 seconds'
WHERE actual_state = 'stopped';

-- +goose Down
ALTER TABLE agent_instances
    DROP COLUMN node_recovery_not_before,
    DROP COLUMN node_recovery_attempts,
    DROP COLUMN actual_state_changed_at;

ALTER TABLE target_nodes
    DROP CONSTRAINT target_nodes_firewall_healthy_matches_status;

-- 上一版本把"没有已知故障"视为健康，且只接受序号更大的上报。未知状态的节点若保持 false，
-- 回滚后不上报或只上报序号 0 的 Agent 会永远不可调度；序号归零让带序号的 Agent 在下一次心跳重新确立真实状态。
UPDATE target_nodes
SET firewall_healthy = true, firewall_sequence = 0
WHERE firewall_status = 'unknown';

ALTER TABLE target_nodes
    DROP COLUMN firewall_status;

ALTER TABLE target_nodes ALTER COLUMN firewall_healthy SET DEFAULT true;
