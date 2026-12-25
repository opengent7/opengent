-- +goose Up
ALTER TABLE runtime_versions
    ADD COLUMN controlled_access_v2_known boolean NOT NULL DEFAULT false,
    ADD COLUMN installed_clis_known boolean NOT NULL DEFAULT false,
    ADD COLUMN manifest_version text NOT NULL DEFAULT '',
    ADD COLUMN metadata_revision bigint NOT NULL DEFAULT 0,
    ADD COLUMN metadata_sources jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(metadata_sources) = 'object');
UPDATE runtime_versions
SET controlled_access_v2_known = controlled_access_v2,
    installed_clis_known = installed_clis <> '{}'::jsonb
WHERE controlled_access_v2 OR installed_clis <> '{}'::jsonb;
ALTER TABLE runtime_verifications ADD COLUMN metadata_revision bigint NOT NULL DEFAULT 0;
DROP INDEX runtime_verifications_in_progress;
CREATE UNIQUE INDEX runtime_verifications_in_progress
    ON runtime_verifications (runtime_version_id, metadata_revision)
    WHERE custom_image_build_id IS NULL AND status IN ('pending', 'running');
ALTER TABLE runtime_rollouts ADD COLUMN metadata_revision bigint NOT NULL DEFAULT 0;

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM runtime_versions WHERE metadata_revision > 0
        OR (controlled_access_v2_known AND NOT controlled_access_v2)
        OR (installed_clis_known AND installed_clis = '{}'::jsonb) OR manifest_version <> ''
        OR metadata_sources <> '{}'::jsonb) THEN
        RAISE EXCEPTION 'runtime metadata evidence still in use';
    END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE runtime_rollouts DROP COLUMN metadata_revision;
DROP INDEX runtime_verifications_in_progress;
CREATE UNIQUE INDEX runtime_verifications_in_progress
    ON runtime_verifications (runtime_version_id)
    WHERE custom_image_build_id IS NULL AND status IN ('pending', 'running');
ALTER TABLE runtime_verifications DROP COLUMN metadata_revision;
ALTER TABLE runtime_versions DROP COLUMN metadata_sources, DROP COLUMN metadata_revision,
    DROP COLUMN manifest_version, DROP COLUMN installed_clis_known, DROP COLUMN controlled_access_v2_known;
