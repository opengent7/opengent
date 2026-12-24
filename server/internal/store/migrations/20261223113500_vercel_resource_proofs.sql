-- +goose Up
-- Keep recovery metadata separate from user-visible instance revisions.
CREATE TABLE vercel_resource_proofs (
    tenant_id text NOT NULL,
    instance_id text NOT NULL,
    target_id text NOT NULL,
    proof bytea NOT NULL CHECK (octet_length(proof) > 0),
    PRIMARY KEY (tenant_id, instance_id),
    FOREIGN KEY (tenant_id, instance_id) REFERENCES agent_instances (tenant_id, id) ON DELETE CASCADE
);
ALTER TABLE vercel_resource_proofs ENABLE ROW LEVEL SECURITY;
ALTER TABLE vercel_resource_proofs FORCE ROW LEVEL SECURITY;
CREATE POLICY vercel_resource_proofs_scope ON vercel_resource_proofs
    USING (app_platform_scope() OR tenant_id = app_tenant_id())
    WITH CHECK (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM vercel_resource_proofs) THEN
        RAISE EXCEPTION 'Vercel resources still require their ownership proofs';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE vercel_resource_proofs;
