-- +goose Up
ALTER TABLE target_nodes
    ADD COLUMN firewall_healthy boolean NOT NULL DEFAULT true,
    ADD COLUMN firewall_incident_id text NOT NULL DEFAULT '',
    ADD COLUMN firewall_sequence bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE target_nodes
    DROP COLUMN firewall_sequence,
    DROP COLUMN firewall_incident_id,
    DROP COLUMN firewall_healthy;
