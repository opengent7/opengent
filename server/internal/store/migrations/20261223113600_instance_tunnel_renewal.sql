-- +goose Up
-- Only the immediately preceding renewal can be recovered. The public leaf
-- binds the reply to the replacement key. No CSR or private key is retained.
CREATE TABLE instance_tunnel_renewals (
    tenant_id       text NOT NULL,
    instance_id     text NOT NULL,
    previous_serial text NOT NULL CHECK (previous_serial <> ''),
    issued_serial   text NOT NULL CHECK (issued_serial <> '' AND issued_serial <> previous_serial),
    certificate_der bytea NOT NULL CHECK (octet_length(certificate_der) > 0),
    recover_until   timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, instance_id),
    FOREIGN KEY (tenant_id, instance_id) REFERENCES agent_instances (tenant_id, id) ON DELETE CASCADE
);

ALTER TABLE instance_tunnel_renewals ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_tunnel_renewals FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_tunnel_renewals_scope ON instance_tunnel_renewals
    USING (app_platform_scope());

-- +goose Down
DROP TABLE instance_tunnel_renewals;
