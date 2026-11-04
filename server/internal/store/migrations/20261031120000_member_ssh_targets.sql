-- +goose Up
ALTER TABLE execution_targets ADD COLUMN owner_id text REFERENCES users (id) ON DELETE SET NULL;
ALTER TABLE execution_targets DROP CONSTRAINT execution_targets_visibility_check;
ALTER TABLE execution_targets ADD CONSTRAINT execution_targets_visibility_check
    CHECK (visibility IN ('tenant', 'projects', 'owner'));
CREATE INDEX execution_targets_tenant_owner ON execution_targets (tenant_id, owner_id)
    WHERE owner_id IS NOT NULL;

-- +goose Down
DROP INDEX execution_targets_tenant_owner;
ALTER TABLE execution_targets DROP CONSTRAINT execution_targets_visibility_check;
ALTER TABLE execution_targets ADD CONSTRAINT execution_targets_visibility_check
    CHECK (visibility IN ('tenant', 'projects'));
ALTER TABLE execution_targets DROP COLUMN owner_id;
