-- +goose Up
ALTER TABLE platform_settings ADD COLUMN verification jsonb NOT NULL DEFAULT '{}'::jsonb;

-- Platform metadata: the instance and tenant IDs deliberately have no cross-scope FK.
CREATE TABLE runtime_verifications (
    id text PRIMARY KEY,
    runtime_version_id text NOT NULL REFERENCES runtime_versions(id),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'passed', 'failed')),
    instance_id text,
    tenant_id text NOT NULL,
    report jsonb NOT NULL DEFAULT '{"checks":[]}'::jsonb,
    error text NOT NULL DEFAULT '',
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz
);
CREATE INDEX runtime_verifications_latest ON runtime_verifications (runtime_version_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX runtime_verifications_in_progress ON runtime_verifications (runtime_version_id) WHERE status IN ('pending', 'running');
CREATE INDEX runtime_verifications_pending ON runtime_verifications (id) WHERE status IN ('pending', 'running');
GRANT SELECT, INSERT, UPDATE, DELETE ON runtime_verifications TO opengent_app;

-- +goose Down
DROP TABLE runtime_verifications;
ALTER TABLE platform_settings DROP COLUMN verification;
